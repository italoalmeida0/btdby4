package btdby4

// KvCacheProvider is a high-performance simulation of a real LLM
// prefix/KV cache, designed to run inside both native Go services and
// the WASM gateway build.
//
// Input:  request payload + protocol + namespace string.
// The namespace isolates entries the way real providers do, e.g.
// "provider|model|api-key" assembled by the gateway and passed in
// ready to use (it is used directly as the map key).
//
// Output: how many tokens hit the cache, how many were fresh, and
// how many were newly written — so the gateway can bill/estimate
// cached input even when the provider does not report it.
//
// Internals:
//   - one prefix trie (tree) per namespace, so many conversations /
//     branches can coexist under the same key;
//   - one node per content block/part in canonical KV order
//     (system/instructions, tools in order, then messages/items in
//     order, each expanded block-by-block), mimicking real KV order;
//   - first hash mismatch ends the prefix, the rest is fresh —
//     exactly like a real prefix cache invalidation;
//   - block identity is FNV-1a 64 (fast, no alloc), nodes store only
//     {hash, tokens}, never raw text;
//   - configurable sliding TTL (default 10 minutes, refreshed on hit),
//     enforced per-node on lookup and collected on sweep/stats;
//   - global memory cap (default 400MB) with automatic LRU eviction.

import (
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	json "github.com/goccy/go-json"

	"github.com/italoalmeida0/btdby4/codec"
)

// Management limits. Defaults: TTL 10min, 400MB. Override once via
// KvInit(ttlSeconds, maxMB) — e.g. KvInit(600, 400).
const (
	kvDefaultTTLMillis = int64(10 * 60 * 1000)
	kvDefaultMaxBytes  = int64(400 * 1024 * 1024)
	// kvTargetRatio is the fill level eviction aims for after overflow.
	kvTargetRatio = 0.95
	// kvNodeBytes approximates one trie node cost:
	// hash(8) + tokens(8) + lastAccess(8) + map entry/child overhead.
	kvNodeBytes = int64(128)
	// kvEntryBytes is the full per-node accounting unit (node + parent map edge).
	kvEntryBytes = kvNodeBytes + 8
	// kvSweepEvery triggers an opportunistic expired+overflow sweep.
	kvSweepEvery = 128
)

// KvBlock is one canonical position of the prefix: the FNV-1a hash
// identifying the block content plus its content tokens (no safety
// margin — margin is folded back proportionally at the end so that
// total == cached + fresh always holds).
type KvBlock struct {
	Hash   uint64
	Tokens int
}

// KvResult is the per-request simulation outcome.
type KvResult struct {
	Total        int       `json:"total"`
	Cached       int       `json:"cached"`
	Fresh        int       `json:"fresh"`
	Written      int       `json:"written"`
	Hit          bool      `json:"hit"`
	HitRatio     float64   `json:"hit_ratio"`
	PrefixBlocks int       `json:"prefix_blocks"`
	TotalBlocks  int       `json:"total_blocks"`
	Breakdown    Breakdown `json:"breakdown"`
}

// KvStats is a global introspection snapshot for the gateway.
type KvStats struct {
	Namespaces int   `json:"namespaces"`
	Nodes      int64 `json:"nodes"`
	Branches   int64 `json:"branches"`
	Tokens     int64 `json:"tokens"`
	Bytes      int64 `json:"bytes"`
	MaxBytes   int64 `json:"max_bytes"`
	// AvailableBytes is MaxBytes - Bytes (clamped at zero): how much
	// cache memory is still free before LRU eviction kicks in.
	AvailableBytes int64 `json:"available_bytes"`
	// TTLSeconds is the configured sliding TTL (KvInit, default 600).
	TTLSeconds int64 `json:"ttl_seconds"`
}

// KvConfig reports the effective tunables (for kvInit echo / stats).
type KvConfig struct {
	TTLSeconds       int64 `json:"ttl_seconds"`
	MaxMB            int64 `json:"max_mb"`
	SeparateProtocol bool  `json:"separate_protocol"`
}

// KvConfigSnapshot returns the effective config.
func KvConfigSnapshot() KvConfig {
	kvMu.Lock()
	defer kvMu.Unlock()
	return KvConfig{
		TTLSeconds:       kvTTLMillis / 1000,
		MaxMB:            kvMaxBytes / (1024 * 1024),
		SeparateProtocol: kvSeparateProtocol,
	}
}

// kvNode is one trie node. The root has Hash 0 and Tokens 0.
type kvNode struct {
	hash       uint64
	tokens     int
	lastAccess int64
	children   map[uint64]*kvNode
}

// kvNamespace is one prefix tree.
type kvNamespace struct {
	root       *kvNode
	lastAccess int64
	nodeCount  int64
	tokenSum   int64
	byteSum    int64
}

var kvMu sync.Mutex
var kvStore = make(map[string]*kvNamespace)
var kvTotalNodes int64
var kvTotalTokens int64
var kvTotalBytes int64
var kvCalls int64

// Tunables set by KvInit (defaults above). Zero/negative keeps default.
var kvTTLMillis = kvDefaultTTLMillis
var kvMaxBytes = kvDefaultMaxBytes

// kvSeparateProtocol controls keying: true (default) keys by
// protocol + "\x00" + namespace; false keys by namespace only.
var kvSeparateProtocol = true

// KvInit configures the cache: ttlSeconds (default 600 = 10min) and
// maxMB (default 400). Call once at startup; zero/negative keeps the
// default for that field. It also clears existing entries, since TTL
// and size class are global.
func KvInit(ttlSeconds int64, maxMB int64) {
	kvMu.Lock()
	defer kvMu.Unlock()
	if ttlSeconds > 0 {
		kvTTLMillis = ttlSeconds * 1000
	} else {
		kvTTLMillis = kvDefaultTTLMillis
	}
	if maxMB > 0 {
		kvMaxBytes = maxMB * 1024 * 1024
	} else {
		kvMaxBytes = kvDefaultMaxBytes
	}
	kvStore = make(map[string]*kvNamespace)
	kvTotalNodes, kvTotalTokens, kvTotalBytes = 0, 0, 0
}

// KvSetSeparateProtocol toggles protocol-scoped keying. Default true:
// protocol + namespace form the key. When false, only namespace keys
// the entries (same hash in different protocols shares the prefix).
func KvSetSeparateProtocol(separate bool) {
	kvMu.Lock()
	defer kvMu.Unlock()
	kvSeparateProtocol = separate
}

// kvNormalizeProtocol maps supported protocol names and aliases to one
// canonical protocol string ("anthropic", "chat", or "responses").
func kvNormalizeProtocol(protocol string) (string, error) {
	switch protocol {
	case "anthropic", "anthropic-messages", "claude":
		return "anthropic", nil
	case "chat", "chat-completions", "openai-chat", "openai":
		return "chat", nil
	case "responses", "openai-responses", "response":
		return "responses", nil
	default:
		return "", errUnknownProtocol(protocol)
	}
}

// kvKey builds the store key honoring kvSeparateProtocol.
// Caller must hold kvMu.
func kvKey(protocol, namespace string) string {
	if canon, err := kvNormalizeProtocol(protocol); err == nil {
		protocol = canon
	}
	if namespace == "" {
		namespace = "default"
	}
	if kvSeparateProtocol {
		return protocol + "\x00" + namespace
	}
	return namespace
}

// countChatToolFast counts a tool given its pre-marshaled params string
// (avoids marshaling twice when the KV path already needs the string
// for hashing).
func countChatToolFast(t ChatTool, pStr string) (int, error) {
	total := 0
	n, err := codec.FastCountNoErr(t.Function.Name)
	if err != nil {
		return 0, err
	}
	total += n
	if t.Function.Description != "" {
		n, err := codec.FastCountNoErr(t.Function.Description)
		if err != nil {
			return 0, err
		}
		total += n
	}
	if t.Function.Parameters != nil {
		n, err := codec.FastCountNoErr(pStr)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// kvCountChatRequest counts + linearizes a decoded chat request in ONE walk.
// Blocks are emitted in real KV prefix order: system -> tools -> messages.
// Breakdown is identical to CountChatRequest.
func kvCountChatRequest(req ChatRequest, opts Options) (Breakdown, []KvBlock, error) {
	var out Breakdown
	var sysBlocks []KvBlock
	if req.System != nil {
		sysBlocks = kvAppendTextValue(sysBlocks, "sys", "", req.System, opts)
		sum := 0
		for _, b := range sysBlocks {
			sum += b.Tokens
		}
		out.System = sum
	}

	var toolBlocks []KvBlock
	out.ByTool = make([]int, 0, len(req.Tools))
	for _, t := range req.Tools {
		pStr := ""
		if t.Function.Parameters != nil {
			pStr = jsonString(t.Function.Parameters)
		}
		n, err := countChatToolFast(t, pStr)
		if err != nil {
			return out, nil, err
		}
		h := kvHashNew()
		h = kvHashStr(h, "tool")
		h = kvHashSep(h)
		h = kvHashStr(h, t.Function.Name)
		h = kvHashSep(h)
		h = kvHashStr(h, t.Function.Description)
		h = kvHashSep(h)
		h = kvHashStr(h, pStr)
		h = kvHashInt(h, n)
		toolBlocks = append(toolBlocks, KvBlock{Hash: h, Tokens: n})
		out.ByTool = append(out.ByTool, n)
		out.Tools += n
	}

	out.ByMessage = make([]int, len(req.Messages))
	var byImg []int
	var msgBlocks []KvBlock
	for i, m := range req.Messages {
		before := len(msgBlocks)
		prevImgs := out.Images
		prevCnt := out.ImageCount
		msgBlocks = kvAppendChatMessageCount(msgBlocks, m, opts, &out)
		n := 0
		for _, b := range msgBlocks[before:] {
			n += b.Tokens
		}
		out.ByMessage[i] = n
		out.Messages += n
		if out.ImageCount > prevCnt {
			if byImg == nil {
				byImg = make([]int, len(req.Messages))
			}
			byImg[i] = out.Images - prevImgs
		}
	}
	out.ByMessageImages = byImg

	out.TextTokens = out.System + out.Messages + out.Tools - out.Images
	out.Total = out.System + out.Messages + out.Tools
	applySafetyMargin(&out, opts, len(req.Messages), len(req.Tools), out.ImageCount)

	blocks := make([]KvBlock, 0, len(sysBlocks)+len(toolBlocks)+len(msgBlocks))
	blocks = append(blocks, sysBlocks...)
	blocks = append(blocks, toolBlocks...)
	blocks = append(blocks, msgBlocks...)
	return out, blocks, nil
}

// KvLookup is the atomic check+update: it walks the namespace trie
// with the linearized blocks, reports cached/fresh, then commits the
// miss suffix as a new branch so the next request can hit it.
// Old branches stay alive until TTL/eviction — N conversations can
// coexist under one namespace.
func KvLookup(raw []byte, protocol, namespace string, opts Options) (KvResult, error) {
	var out KvResult
	canonProto, err := kvNormalizeProtocol(protocol)
	if err != nil {
		return out, err
	}
	blocks, bd, err := kvLinearize(raw, canonProto, opts)
	if err != nil {
		return out, err
	}
	out.Breakdown = bd
	out.Total = bd.Total
	out.TotalBlocks = len(blocks)

	contentTotal := 0
	for _, b := range blocks {
		contentTotal += b.Tokens
	}

	now := time.Now().UnixMilli()

	kvMu.Lock()
	defer kvMu.Unlock()

	key := kvKey(canonProto, namespace)
	ns := kvStore[key]
	if ns == nil {
		ns = &kvNamespace{root: &kvNode{lastAccess: now}}
		kvStore[key] = ns
	} else if now-ns.lastAccess > kvTTLMillis {
		// Namespace idle beyond TTL: all entries expired. Drop the
		// whole trie at once instead of relying on the lazy sweep.
		kvTotalNodes -= ns.nodeCount
		kvTotalTokens -= ns.tokenSum
		kvTotalBytes -= ns.byteSum
		ns = &kvNamespace{root: &kvNode{lastAccess: now}}
		kvStore[key] = ns
	}

	// Walk the trie following block hashes.
	node := ns.root
	hitBlocks := 0
	hitTokens := 0
	hitPath := make([]*kvNode, 0, len(blocks)+1)
	hitPath = append(hitPath, node)
	missFrom := len(blocks)
	for i, b := range blocks {
		next := node.children[b.Hash]
		if next == nil {
			missFrom = i
			break
		}
		// Lazy per-node TTL check: prune expired branches instead of
		// resurrecting stale entries in an otherwise active namespace.
		if now-next.lastAccess > kvTTLMillis {
			nn, tt, bb := kvSubtreeCounts(next)
			delete(node.children, b.Hash)
			ns.nodeCount -= nn
			ns.tokenSum -= tt
			ns.byteSum -= bb
			kvTotalNodes -= nn
			kvTotalTokens -= tt
			kvTotalBytes -= bb
			missFrom = i
			break
		}
		// Same hash must mean same content. On a (practically
		// impossible) FNV collision with different token counts the
		// prefix ends here instead of corrupting accounting.
		if next.tokens != b.Tokens {
			missFrom = i
			break
		}
		hitBlocks++
		hitTokens += next.tokens
		node = next
		hitPath = append(hitPath, node)
	}

	// Sliding TTL: refresh the whole hit path (root included).
	for _, n := range hitPath {
		n.lastAccess = now
	}
	ns.lastAccess = now

	// Commit the miss suffix as a new branch.
	for _, b := range blocks[missFrom:] {
		next := &kvNode{hash: b.Hash, tokens: b.Tokens, lastAccess: now}
		if node.children == nil {
			node.children = make(map[uint64]*kvNode)
		}
		node.children[b.Hash] = next
		node = next
		ns.nodeCount++
		ns.tokenSum += int64(b.Tokens)
		ns.byteSum += kvEntryBytes
		kvTotalNodes++
		kvTotalTokens += int64(b.Tokens)
		kvTotalBytes += kvEntryBytes
	}

	// Split the billable total (content + safety margin) proportionally
	// to the content prefix ratio, so identical repeats report
	// cached == total / fresh == 0 and total == cached + fresh holds.
	// Empty-content requests (contentTotal == 0) never report a cache hit.
	cached := 0
	if contentTotal > 0 {
		cached = int(float64(out.Total)*float64(hitTokens)/float64(contentTotal) + 0.5)
		if hitTokens == contentTotal {
			cached = out.Total
		}
		if cached > out.Total {
			cached = out.Total
		}
	}
	fresh := out.Total - cached
	if fresh < 0 {
		fresh = 0
	}

	out.Cached = cached
	out.Fresh = fresh
	out.Written = fresh
	out.Hit = cached > 0
	if out.Total > 0 {
		out.HitRatio = float64(cached) / float64(out.Total)
	}
	out.PrefixBlocks = hitBlocks

	kvCalls++
	if kvCalls%kvSweepEvery == 0 || kvTotalBytes > kvMaxBytes {
		kvSweepLocked(now)
		kvEvictLocked()
	}
	return out, nil
}

// KvStatsSnapshot returns a global snapshot (nodes/tokens/bytes are tracked
// incrementally; branches are counted by traversal as leaf nodes).
// It also runs the opportunistic maintenance (expiry sweep + memory-cap
// eviction), so a 1-minute polling loop doubles as the janitor: idle
// namespaces are collected even without traffic on them.
func KvStatsSnapshot() KvStats {
	kvMu.Lock()
	defer kvMu.Unlock()
	now := time.Now().UnixMilli()
	kvSweepLocked(now)
	kvEvictLocked()
	var branches int64
	for _, ns := range kvStore {
		branches += kvCountLeaves(ns.root)
	}
	avail := kvMaxBytes - kvTotalBytes
	if avail < 0 {
		avail = 0
	}
	return KvStats{
		Namespaces:     len(kvStore),
		Nodes:          kvTotalNodes,
		Branches:       branches,
		Tokens:         kvTotalTokens,
		Bytes:          kvTotalBytes,
		MaxBytes:       kvMaxBytes,
		AvailableBytes: avail,
		TTLSeconds:     kvTTLMillis / 1000,
	}
}

// KvClear removes one namespace, or everything when namespace == "".
// With protocol separation on (default), pass the plain namespace and
// all its protocol scopes are cleared; use KvClearProtocol for a
// single protocol scope.
func KvClear(namespace string) {
	kvMu.Lock()
	defer kvMu.Unlock()
	if namespace == "" {
		kvStore = make(map[string]*kvNamespace)
		kvTotalNodes, kvTotalTokens, kvTotalBytes = 0, 0, 0
		return
	}
	for _, key := range []string{namespace, "anthropic\x00" + namespace, "chat\x00" + namespace, "responses\x00" + namespace} {
		if ns := kvStore[key]; ns != nil {
			kvTotalNodes -= ns.nodeCount
			kvTotalTokens -= ns.tokenSum
			kvTotalBytes -= ns.byteSum
			delete(kvStore, key)
		}
	}
}

// KvClearProtocol removes a single protocol scope of a namespace.
func KvClearProtocol(protocol, namespace string) {
	kvMu.Lock()
	defer kvMu.Unlock()
	key := kvKey(protocol, namespace)
	if ns := kvStore[key]; ns != nil {
		kvTotalNodes -= ns.nodeCount
		kvTotalTokens -= ns.tokenSum
		kvTotalBytes -= ns.byteSum
		delete(kvStore, key)
	}
}

// kvCountLeaves counts leaf nodes (branch tips) of one trie.
func kvCountLeaves(n *kvNode) int64 {
	if n == nil {
		return 0
	}
	if len(n.children) == 0 {
		return 1
	}
	var c int64
	for _, ch := range n.children {
		c += kvCountLeaves(ch)
	}
	return c
}

// kvSubtreeCounts sums nodes/tokens/bytes of a subtree including root.
func kvSubtreeCounts(n *kvNode) (nodes, tokens, bytes int64) {
	if n == nil {
		return 0, 0, 0
	}
	nodes = 1
	tokens = int64(n.tokens)
	bytes = kvEntryBytes
	for _, ch := range n.children {
		nn, tt, bb := kvSubtreeCounts(ch)
		nodes += nn
		tokens += tt
		bytes += bb
	}
	return nodes, tokens, bytes
}

// kvSweepLocked prunes expired subtrees in-place with zero map allocations.
// A parent is always at least as fresh as its children (hits refresh the
// whole path), so an expired parent implies an expired subtree — prune it whole.
func kvSweepLocked(now int64) {
	for name, ns := range kvStore {
		if now-ns.lastAccess > kvTTLMillis {
			kvTotalNodes -= ns.nodeCount
			kvTotalTokens -= ns.tokenSum
			kvTotalBytes -= ns.byteSum
			delete(kvStore, name)
			continue
		}
		kvSweepNode(ns.root, now, ns)
		if ns.nodeCount <= 0 && len(ns.root.children) == 0 {
			delete(kvStore, name)
		}
	}
}

func kvSweepNode(n *kvNode, now int64, ns *kvNamespace) {
	if len(n.children) == 0 {
		return
	}
	for h, ch := range n.children {
		if now-ch.lastAccess > kvTTLMillis {
			nn, tt, bb := kvSubtreeCounts(ch)
			ns.nodeCount -= nn
			ns.tokenSum -= tt
			ns.byteSum -= bb
			kvTotalNodes -= nn
			kvTotalTokens -= tt
			kvTotalBytes -= bb
			delete(n.children, h)
			continue
		}
		kvSweepNode(ch, now, ns)
	}
}

// kvEvictLocked enforces the global memory cap with LRU eviction towards
// 95% of the limit: whole oldest namespaces first, then oldest leaf
// branches inside the remaining namespace(s) if a single entry alone
// still overflows. Token counts are kept for stats only.
func kvTargetBytes() int64 {
	return int64(float64(kvMaxBytes) * kvTargetRatio)
}

func kvEvictLocked() {
	if kvTotalBytes <= kvMaxBytes {
		return
	}
	targetBytes := kvTargetBytes()
	for kvTotalBytes > targetBytes {
		if len(kvStore) == 0 {
			break
		}
		if len(kvStore) > 1 {
			oldest := ""
			var oldestTs int64
			first := true
			for name, ns := range kvStore {
				if first || ns.lastAccess < oldestTs {
					oldest, oldestTs, first = name, ns.lastAccess, false
				}
			}
			if ns := kvStore[oldest]; ns != nil {
				kvTotalNodes -= ns.nodeCount
				kvTotalTokens -= ns.tokenSum
				kvTotalBytes -= ns.byteSum
				delete(kvStore, oldest)
				continue
			}
			break
		}
		// Single namespace overflow: prune oldest leaf branches in waves until
		// total bytes drop to or below targetBytes.
		progressed := false
		for name, ns := range kvStore {
			if kvPruneOldestLeaves(name, ns, targetBytes) {
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
}

// kvPruneOldestLeaves collects all current leaves in a single pass, sorts them
// by lastAccess ascending, and removes oldest leaves until kvTotalBytes <=
// targetBytes (or this leaf wave is exhausted). Returns true if any node was
// removed so the caller may run another wave for newly-exposed parent leaves.
func kvPruneOldestLeaves(name string, ns *kvNamespace, targetBytes int64) bool {
	type victim struct {
		parent *kvNode
		hash   uint64
		node   *kvNode
	}
	var leaves []victim
	var walk func(n, parent *kvNode, h uint64)
	walk = func(n, parent *kvNode, h uint64) {
		if len(n.children) == 0 {
			if parent != nil {
				leaves = append(leaves, victim{parent: parent, hash: h, node: n})
			}
			return
		}
		for chHash, ch := range n.children {
			walk(ch, n, chHash)
		}
	}
	walk(ns.root, nil, 0)
	if len(leaves) == 0 {
		if ns.nodeCount <= 0 {
			delete(kvStore, name)
		}
		return false
	}
	sort.Slice(leaves, func(i, j int) bool {
		if leaves[i].node.lastAccess != leaves[j].node.lastAccess {
			return leaves[i].node.lastAccess < leaves[j].node.lastAccess
		}
		return leaves[i].hash < leaves[j].hash
	})
	removed := false
	for _, v := range leaves {
		if kvTotalBytes <= targetBytes {
			break
		}
		leaf := v.parent.children[v.hash]
		if leaf == nil {
			continue
		}
		delete(v.parent.children, v.hash)
		ns.nodeCount--
		ns.tokenSum -= int64(leaf.tokens)
		ns.byteSum -= kvEntryBytes
		kvTotalNodes--
		kvTotalTokens -= int64(leaf.tokens)
		kvTotalBytes -= kvEntryBytes
		removed = true
		if ns.nodeCount <= 0 {
			delete(kvStore, name)
			return true
		}
	}
	return removed
}

// kvLinearize parses the payload by protocol and flattens it into the
// canonical block sequence, alongside the standard Breakdown (which
// carries the safety margin). Block token sums match
// System+Messages+Tools of the Breakdown.
func kvLinearize(raw []byte, protocol string, opts Options) ([]KvBlock, Breakdown, error) {
	canon, err := kvNormalizeProtocol(protocol)
	if err != nil {
		return nil, Breakdown{}, err
	}
	switch canon {
	case "anthropic":
		var req AnthropicRequest
		if err := json.UnmarshalNoEscape(raw, &req); err != nil {
			return nil, Breakdown{}, err
		}
		bd, blocks, err := kvCountAnthropicRequest(req, opts)
		if err != nil {
			return nil, bd, err
		}
		return blocks, bd, nil
	case "chat":
		var req ChatRequest
		if err := json.UnmarshalNoEscape(raw, &req); err != nil {
			return nil, Breakdown{}, err
		}
		bd, blocks, err := kvCountChatRequest(req, opts)
		if err != nil {
			return nil, bd, err
		}
		return blocks, bd, nil
	case "responses":
		var req ResponsesRequest
		if err := json.UnmarshalNoEscape(raw, &req); err != nil {
			return nil, Breakdown{}, err
		}
		bd, blocks, err := kvCountResponsesRequest(req, opts)
		if err != nil {
			return nil, bd, err
		}
		return blocks, bd, nil
	default:
		return nil, Breakdown{}, errUnknownProtocol(protocol)
	}
}

// --- FNV-1a helpers (fast, no alloc beyond the hashed strings) ---

func kvHashNew() uint64 { return 14695981039346656037 }

func kvHashStr(h uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

func kvHashBytes(h uint64, b []byte) uint64 {
	for _, c := range b {
		h ^= uint64(c)
		h *= 1099511628211
	}
	return h
}

func kvHashSep(h uint64) uint64 {
	h ^= 0xFF
	h *= 1099511628211
	return h
}

func kvHashInt(h uint64, n int) uint64 {
	v := uint64(n)
	for i := 0; i < 8; i++ {
		h ^= uint64(byte(v >> (8 * i)))
		h *= 1099511628211
	}
	return h
}

// kvHashSample hashes a bounded O(1) fingerprint (length + head/mid/tail
// samples) of a large binary/base64 string so megabyte payloads are
// distinguished reliably without scanning or allocating megabytes.
func kvHashSample(h uint64, s string) uint64 {
	n := len(s)
	h = kvHashInt(h, n)
	h = kvHashSep(h)
	if n <= 192 {
		return kvHashStr(h, s)
	}
	h = kvHashStr(h, s[:64])
	h = kvHashSep(h)
	mid := n/2 - 32
	h = kvHashStr(h, s[mid:mid+64])
	h = kvHashSep(h)
	return kvHashStr(h, s[n-64:])
}

func kvHashBytesSample(h uint64, b []byte) uint64 {
	n := len(b)
	h = kvHashInt(h, n)
	h = kvHashSep(h)
	if n <= 192 {
		return kvHashBytes(h, b)
	}
	h = kvHashBytes(h, b[:64])
	h = kvHashSep(h)
	mid := n/2 - 32
	h = kvHashBytes(h, b[mid:mid+64])
	h = kvHashSep(h)
	return kvHashBytes(h, b[n-64:])
}

// --- Anthropic linearization ---

func kvAnthropicBlocks(req AnthropicRequest, opts Options) []KvBlock {
	_, blocks, err := kvCountAnthropicRequest(req, opts)
	if err != nil {
		return nil
	}
	return blocks
}

// kvCountAnthropicRequest counts + linearizes a decoded Anthropic request
// in ONE walk. Blocks are emitted in real KV prefix order:
// system -> tools -> messages. Breakdown is identical to CountAnthropicRequest.
func kvCountAnthropicRequest(req AnthropicRequest, opts Options) (Breakdown, []KvBlock, error) {
	var out Breakdown
	var sysBlocks []KvBlock
	if req.System != nil {
		sysBlocks = kvAppendTextValue(sysBlocks, "sys", "", req.System, opts)
		sum := 0
		for _, b := range sysBlocks {
			sum += b.Tokens
		}
		out.System = sum
	}

	var toolBlocks []KvBlock
	out.ByTool = make([]int, 0, len(req.Tools))
	for _, t := range req.Tools {
		schemaStr := ""
		if t.InputSchema != nil {
			schemaStr = jsonString(t.InputSchema)
		}
		n, err := countToolFast(t, schemaStr)
		if err != nil {
			return out, nil, err
		}
		h := kvHashNew()
		h = kvHashStr(h, "tool")
		h = kvHashSep(h)
		h = kvHashStr(h, t.Name)
		h = kvHashSep(h)
		h = kvHashStr(h, t.Description)
		h = kvHashSep(h)
		h = kvHashStr(h, schemaStr)
		h = kvHashInt(h, n)
		toolBlocks = append(toolBlocks, KvBlock{Hash: h, Tokens: n})
		out.ByTool = append(out.ByTool, n)
		out.Tools += n
	}

	out.ByMessage = make([]int, len(req.Messages))
	var byImg []int
	var msgBlocks []KvBlock
	for i, m := range req.Messages {
		var n, imgs, imgCount int
		msgBlocks, n, imgs, imgCount = kvAppendAnthropicMessageCount(msgBlocks, m, opts)
		out.ByMessage[i] = n
		out.Messages += n
		out.Images += imgs
		out.ImageCount += imgCount
		if imgCount > 0 {
			if byImg == nil {
				byImg = make([]int, len(req.Messages))
			}
			byImg[i] = imgs
		}
	}
	out.ByMessageImages = byImg

	out.TextTokens = out.System + out.Messages + out.Tools - out.Images
	out.Total = out.System + out.Messages + out.Tools
	applySafetyMargin(&out, opts, len(req.Messages), len(req.Tools), out.ImageCount)

	blocks := make([]KvBlock, 0, len(sysBlocks)+len(toolBlocks)+len(msgBlocks))
	blocks = append(blocks, sysBlocks...)
	blocks = append(blocks, toolBlocks...)
	blocks = append(blocks, msgBlocks...)
	return out, blocks, nil
}

// countToolFast counts a tool given its pre-marshaled schema string
// (avoids marshaling twice when the KV path needs it for hashing).
func countToolFast(t AnthropicTool, schemaStr string) (int, error) {
	total := 0
	n, err := codec.FastCountNoErr(t.Name)
	if err != nil {
		return 0, err
	}
	total += n
	if t.Description != "" {
		n, err := codec.FastCountNoErr(t.Description)
		if err != nil {
			return 0, err
		}
		total += n
	}
	if t.InputSchema != nil {
		n, err := codec.FastCountNoErr(schemaStr)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// kvAppendAnthropicMessageCount appends blocks and returns
// (blocks, tokens, images, imageCount).
func kvAppendAnthropicMessageCount(out []KvBlock, m AnthropicMessage, opts Options) ([]KvBlock, int, int, int) {
	role := m.Role
	switch c := m.Content.(type) {
	case nil:
		return out, 0, 0, 0
	case string:
		n, _ := codec.FastCountNoErr(c)
		h := kvHashNew()
		h = kvHashStr(h, "msg")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, c)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	case []any:
		total, imgToks, imgCount := 0, 0, 0
		for _, b := range c {
			bm, ok := b.(map[string]any)
			if !ok {
				s := jsonString(b)
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, "blk")
				h = kvHashSep(h)
				h = kvHashStr(h, role)
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				out = append(out, KvBlock{Hash: h, Tokens: n})
				total += n
				continue
			}
			var n, it, cnt int
			out, n, it, cnt = kvAppendAnthropicBlockCount(out, role, bm, opts)
			total += n
			imgToks += it
			imgCount += cnt
		}
		return out, total, imgToks, imgCount
	default:
		s := jsonString(c)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "msg")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	}
}

func kvAppendAnthropicBlockCount(out []KvBlock, role string, bm map[string]any, opts Options) ([]KvBlock, int, int, int) {
	typ, _ := bm["type"].(string)
	switch typ {
	case "text":
		s := strField(bm, "text")
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "text")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	case "image":
		if opts.IgnoreImages {
			h := kvHashNew()
			h = kvHashStr(h, "image")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, "ignored")
			h = kvHashInt(h, 0)
			return append(out, KvBlock{Hash: h, Tokens: 0}), 0, 0, 0
		}
		it, h := kvCountAndHashImageSource(role, bm["source"])
		return append(out, KvBlock{Hash: h, Tokens: it}), it, it, 1
	case "document":
		return kvAppendAnthropicDocumentCount(out, role, bm, opts)
	case "tool_use":
		name := strField(bm, "name")
		var inputStr string
		hasInput := false
		if in, ok := bm["input"]; ok {
			inputStr = jsonString(in)
			hasInput = true
		}
		nName, _ := codec.FastCountNoErr(name)
		n := nName
		if hasInput {
			nIn, _ := codec.FastCountNoErr(inputStr)
			n += nIn
		}
		h := kvHashNew()
		h = kvHashStr(h, "tool_use")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, name)
		h = kvHashSep(h)
		h = kvHashStr(h, inputStr)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	case "tool_result":
		return kvAppendToolResultCount(out, role, bm["content"], opts)
	case "thinking":
		s := strField(bm, "thinking")
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "thinking")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	case "redacted_thinking":
		d, _ := bm["data"].(string)
		n := 0
		if d != "" {
			n = EstimateThinkingTokens(d)
		}
		h := kvHashNew()
		h = kvHashStr(h, "redacted")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, d)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	default:
		s := jsonString(bm)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "blk")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, typ)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	}
}

func kvAppendAnthropicDocumentCount(out []KvBlock, role string, bm map[string]any, opts Options) ([]KvBlock, int, int, int) {
	title := strField(bm, "title")
	ctx := strField(bm, "context")
	metaToks := 0
	if title != "" {
		metaToks += codec.FastCount(title)
	}
	if ctx != "" {
		metaToks += codec.FastCount(ctx)
	}
	src, ok := bm["source"].(map[string]any)
	if !ok {
		h := kvHashNew()
		h = kvHashStr(h, "document")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, title)
		h = kvHashSep(h)
		h = kvHashStr(h, ctx)
		h = kvHashInt(h, metaToks)
		return append(out, KvBlock{Hash: h, Tokens: metaToks}), metaToks, 0, 0
	}
	srcType := strField(src, "type")
	if srcType == "content" {
		if metaToks > 0 {
			h := kvHashNew()
			h = kvHashStr(h, "docmeta")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, title)
			h = kvHashSep(h)
			h = kvHashStr(h, ctx)
			h = kvHashInt(h, metaToks)
			out = append(out, KvBlock{Hash: h, Tokens: metaToks})
		}
		var n, imgs, cnt int
		out, n, imgs, cnt = kvAppendToolResultCount(out, role+"|document", src["content"], opts)
		return out, metaToks + n, imgs, cnt
	}
	data := strField(src, "data")
	mediaType := strField(src, "media_type")
	url := strField(src, "url")
	docToks := 0
	switch srcType {
	case "text":
		docToks = codec.FastCount(data)
	case "base64":
		docToks = estimateBase64DocumentTokens(data, mediaType)
	case "url":
		docToks = 0
	default:
		if data != "" {
			docToks = estimateBase64DocumentTokens(data, mediaType)
		}
	}
	total := metaToks + docToks
	h := kvHashNew()
	h = kvHashStr(h, "document")
	h = kvHashSep(h)
	h = kvHashStr(h, role)
	h = kvHashSep(h)
	h = kvHashStr(h, srcType)
	h = kvHashSep(h)
	h = kvHashStr(h, mediaType)
	h = kvHashSep(h)
	h = kvHashStr(h, title)
	h = kvHashSep(h)
	h = kvHashStr(h, ctx)
	h = kvHashSep(h)
	if srcType == "url" {
		h = kvHashStr(h, url)
	} else {
		h = kvHashSample(h, data)
	}
	h = kvHashInt(h, total)
	return append(out, KvBlock{Hash: h, Tokens: total}), total, 0, 0
}

func kvAppendToolResultCount(out []KvBlock, role string, c any, opts Options) ([]KvBlock, int, int, int) {
	switch t := c.(type) {
	case nil:
		return out, 0, 0, 0
	case string:
		n, _ := codec.FastCountNoErr(t)
		h := kvHashNew()
		h = kvHashStr(h, "tool_result")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, t)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	case []any:
		total, imgToks, imgCount := 0, 0, 0
		for _, b := range t {
			bm, ok := b.(map[string]any)
			if !ok {
				s := jsonString(b)
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, "tool_result")
				h = kvHashSep(h)
				h = kvHashStr(h, role)
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				out = append(out, KvBlock{Hash: h, Tokens: n})
				total += n
				continue
			}
			var n, it, cnt int
			out, n, it, cnt = kvAppendAnthropicBlockCount(out, role+"|tool_result", bm, opts)
			total += n
			imgToks += it
			imgCount += cnt
		}
		return out, total, imgToks, imgCount
	default:
		s := jsonString(c)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "tool_result")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	}
}

// kvAppendTextValue flattens system/instruction values with the same
// token math as countTextValue.
func kvAppendTextValue(out []KvBlock, kind, role string, v any, opts Options) []KvBlock {
	switch t := v.(type) {
	case nil:
		return out
	case string:
		n, _ := codec.FastCountNoErr(t)
		h := kvHashNew()
		h = kvHashStr(h, kind)
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, t)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	case []any:
		for _, b := range t {
			if bm, ok := b.(map[string]any); ok && bm["type"] == "text" {
				s := strField(bm, "text")
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, kind)
				h = kvHashSep(h)
				h = kvHashStr(h, role)
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				out = append(out, KvBlock{Hash: h, Tokens: n})
			} else {
				s := jsonString(b)
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, kind)
				h = kvHashSep(h)
				h = kvHashStr(h, role)
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				out = append(out, KvBlock{Hash: h, Tokens: n})
			}
		}
		return out
	default:
		if m, ok := v.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, kind)
				h = kvHashSep(h)
				h = kvHashStr(h, role)
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				return append(out, KvBlock{Hash: h, Tokens: n})
			}
		}
		s := jsonString(v)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, kind)
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	}
}

func errUnknownProtocol(protocol string) error {
	return errors.New("btdby4: unknown kv protocol " + protocol + " (want anthropic|chat|responses)")
}

// kvCountAndHashImageSource computes visual tokens AND an O(1) collision-resistant
// KV identity hash in one header decode (never decoding megabytes of pixels and
// never colliding distinct images that share dimensions + length).
func kvCountAndHashImageSource(role string, src any) (tokens int, hash uint64) {
	h := kvHashNew()
	h = kvHashStr(h, "image")
	h = kvHashSep(h)
	h = kvHashStr(h, role)
	h = kvHashSep(h)
	sm, ok := src.(map[string]any)
	if !ok {
		h = kvHashStr(h, "unknown")
		return 0, kvHashInt(h, 0)
	}
	if b, ok := sm["data"].([]byte); ok && len(b) > 0 {
		w, ht, decoded := dimsOfBytes(b)
		if decoded {
			tokens = CountImageSize(w, ht)
			h = kvHashStr(h, "bytes")
			h = kvHashSep(h)
			h = kvHashInt(h, w)
			h = kvHashInt(h, ht)
		} else {
			h = kvHashStr(h, "bytes_raw")
		}
		h = kvHashSep(h)
		h = kvHashBytesSample(h, b)
		return tokens, kvHashInt(h, tokens)
	}
	if d, ok := sm["data"].(string); ok && d != "" {
		w, ht, decoded := dimsOfBase64(d)
		if decoded {
			tokens = CountImageSize(w, ht)
			h = kvHashStr(h, "b64dims")
			h = kvHashSep(h)
			h = kvHashInt(h, w)
			h = kvHashInt(h, ht)
		} else {
			h = kvHashStr(h, "b64")
		}
		h = kvHashSep(h)
		h = kvHashSample(h, d)
		return tokens, kvHashInt(h, tokens)
	}
	if u, ok := sm["url"].(string); ok && u != "" {
		return kvCountAndHashImageURL(role, u)
	}
	h = kvHashStr(h, "empty")
	return 0, kvHashInt(h, 0)
}

func kvCountAndHashImageURL(role, url string) (tokens int, hash uint64) {
	h := kvHashNew()
	h = kvHashStr(h, "image")
	h = kvHashSep(h)
	if role != "" {
		h = kvHashStr(h, role)
		h = kvHashSep(h)
	}
	if url == "" {
		h = kvHashStr(h, "empty")
		return 0, kvHashInt(h, 0)
	}
	if idx := strings.Index(url, ";base64,"); idx >= 0 {
		payload := url[idx+8:]
		w, ht, decoded := dimsOfBase64(payload)
		if decoded {
			tokens = CountImageSize(w, ht)
			h = kvHashStr(h, "b64dims")
			h = kvHashSep(h)
			h = kvHashInt(h, w)
			h = kvHashInt(h, ht)
		} else {
			h = kvHashStr(h, "b64")
		}
		h = kvHashSep(h)
		h = kvHashSample(h, payload)
		return tokens, kvHashInt(h, tokens)
	}
	tokens = estimateImageURLTokens()
	h = kvHashStr(h, "url:")
	h = kvHashStr(h, url)
	return tokens, kvHashInt(h, tokens)
}

// --- Chat linearization ---

func kvChatBlocks(req ChatRequest, opts Options) []KvBlock {
	_, blocks, err := kvCountChatRequest(req, opts)
	if err != nil {
		return nil
	}
	return blocks
}

func kvAppendChatMessageCount(out []KvBlock, m ChatMessage, opts Options, acc *Breakdown) []KvBlock {
	role := m.Role
	if m.ReasoningContent != "" {
		n, _ := codec.FastCountNoErr(m.ReasoningContent)
		h := kvHashNew()
		h = kvHashStr(h, "reasoning")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, m.ReasoningContent)
		h = kvHashInt(h, n)
		out = append(out, KvBlock{Hash: h, Tokens: n})
	}
	if m.Refusal != "" {
		n, _ := codec.FastCountNoErr(m.Refusal)
		h := kvHashNew()
		h = kvHashStr(h, "refusal")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, m.Refusal)
		h = kvHashInt(h, n)
		out = append(out, KvBlock{Hash: h, Tokens: n})
	}
	if m.ToolCallID != "" {
		switch c := m.Content.(type) {
		case nil:
			return out
		case string:
			n, _ := codec.FastCountNoErr(c)
			h := kvHashNew()
			h = kvHashStr(h, "toolmsg")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, m.ToolCallID)
			h = kvHashSep(h)
			h = kvHashStr(h, c)
			h = kvHashInt(h, n)
			return append(out, KvBlock{Hash: h, Tokens: n})
		case []any:
			scopedRole := role + "|toolmsg|" + m.ToolCallID
			for _, b := range c {
				bm, ok := b.(map[string]any)
				if !ok {
					s := jsonString(b)
					n, _ := codec.FastCountNoErr(s)
					h := kvHashNew()
					h = kvHashStr(h, "part")
					h = kvHashSep(h)
					h = kvHashStr(h, scopedRole)
					h = kvHashSep(h)
					h = kvHashStr(h, s)
					h = kvHashInt(h, n)
					out = append(out, KvBlock{Hash: h, Tokens: n})
					continue
				}
				out = kvAppendChatPartCount(out, scopedRole, bm, opts, acc)
			}
			return out
		default:
			s := jsonString(c)
			n, _ := codec.FastCountNoErr(s)
			h := kvHashNew()
			h = kvHashStr(h, "toolmsg")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, m.ToolCallID)
			h = kvHashSep(h)
			h = kvHashStr(h, s)
			h = kvHashInt(h, n)
			return append(out, KvBlock{Hash: h, Tokens: n})
		}
	}
	// tool_calls are ordered positions after content, like the wire.
	flushCalls := func(out []KvBlock) []KvBlock {
		for _, tc := range m.ToolCalls {
			nName, _ := codec.FastCountNoErr(tc.Function.Name)
			nArgs, _ := codec.FastCountNoErr(tc.Function.Arguments)
			n := nName + nArgs
			h := kvHashNew()
			h = kvHashStr(h, "tool_call")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, tc.ID)
			h = kvHashSep(h)
			h = kvHashStr(h, tc.Function.Name)
			h = kvHashSep(h)
			h = kvHashStr(h, tc.Function.Arguments)
			h = kvHashInt(h, n)
			out = append(out, KvBlock{Hash: h, Tokens: n})
		}
		return out
	}
	switch c := m.Content.(type) {
	case nil:
		return flushCalls(out)
	case string:
		n, _ := codec.FastCountNoErr(c)
		h := kvHashNew()
		h = kvHashStr(h, "msg")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		if m.Name != "" {
			h = kvHashStr(h, m.Name)
			h = kvHashSep(h)
		}
		h = kvHashStr(h, c)
		h = kvHashInt(h, n)
		out = append(out, KvBlock{Hash: h, Tokens: n})
		return flushCalls(out)
	case []any:
		for _, b := range c {
			bm, ok := b.(map[string]any)
			if !ok {
				s := jsonString(b)
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, "part")
				h = kvHashSep(h)
				h = kvHashStr(h, role)
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				out = append(out, KvBlock{Hash: h, Tokens: n})
				continue
			}
			out = kvAppendChatPartCount(out, role, bm, opts, acc)
		}
		return flushCalls(out)
	default:
		s := jsonString(c)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "msg")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		out = append(out, KvBlock{Hash: h, Tokens: n})
		return flushCalls(out)
	}
}

func kvAppendChatPartCount(out []KvBlock, role string, bm map[string]any, opts Options, acc *Breakdown) []KvBlock {
	typ, _ := bm["type"].(string)
	switch typ {
	case "text":
		s := strField(bm, "text")
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "text")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	case "reasoning_content":
		s := strField(bm, "text")
		if s == "" {
			s = strField(bm, "reasoning_content")
		}
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "reasoning")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	case "refusal":
		s := strField(bm, "refusal")
		if s == "" {
			s = strField(bm, "text")
		}
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "refusal")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	case "image_url":
		if opts.IgnoreImages {
			h := kvHashNew()
			h = kvHashStr(h, "image")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, "ignored")
			h = kvHashInt(h, 0)
			return append(out, KvBlock{Hash: h, Tokens: 0})
		}
		var url string
		if inner, ok := bm["image_url"].(map[string]any); ok {
			url, _ = inner["url"].(string)
		} else {
			url, _ = bm["url"].(string)
		}
		it, h := kvCountAndHashImageURL(role, url)
		acc.Images += it
		acc.ImageCount++
		return append(out, KvBlock{Hash: h, Tokens: it})
	case "file":
		src := bm
		if inner, ok := bm["file"].(map[string]any); ok {
			src = inner
		}
		name := strField(src, "filename")
		fd := strField(src, "file_data")
		n := countChatFile(bm)
		h := kvHashNew()
		h = kvHashStr(h, "file")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, name)
		h = kvHashSep(h)
		h = kvHashSample(h, fd)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	case "input_audio":
		var data string
		if inner, ok := bm["input_audio"].(map[string]any); ok {
			data, _ = inner["data"].(string)
		}
		var n int
		h := kvHashNew()
		h = kvHashStr(h, "audio")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		if data != "" {
			n = estimateBase64AudioTokens(data)
			h = kvHashSample(h, data)
		} else {
			s := jsonString(bm)
			n, _ = codec.FastCountNoErr(s)
			h = kvHashStr(h, s)
		}
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	default:
		s := jsonString(bm)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "part")
		h = kvHashSep(h)
		h = kvHashStr(h, role)
		h = kvHashSep(h)
		h = kvHashStr(h, typ)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	}
}

// --- Responses linearization ---

func kvResponsesBlocks(req ResponsesRequest, opts Options) []KvBlock {
	_, blocks, err := kvCountResponsesRequest(req, opts)
	if err != nil {
		return nil
	}
	return blocks
}

// kvCountResponsesRequest counts + linearizes a decoded Responses request
// in ONE walk. Blocks are emitted in real KV prefix order:
// instructions -> tools -> input. Breakdown is identical to CountResponsesRequest.
func kvCountResponsesRequest(req ResponsesRequest, opts Options) (Breakdown, []KvBlock, error) {
	var out Breakdown
	var think thinkingAccumulator
	var sys []KvBlock
	if req.Instructions != nil {
		sys = kvAppendResponsesText(sys, "sys", req.Instructions, opts)
		sum := 0
		for _, b := range sys {
			sum += b.Tokens
		}
		out.System = sum
	}
	var tools []KvBlock
	var toolsTotal int
	out.ByTool = make([]int, 0, len(req.Tools))
	for _, t := range req.Tools {
		paramStr := ""
		if t.Parameters != nil {
			paramStr = jsonString(t.Parameters)
		}
		n, err := countResponsesToolFast(t, paramStr)
		if err != nil {
			return out, nil, err
		}
		h := kvHashNew()
		h = kvHashStr(h, "tool")
		h = kvHashSep(h)
		h = kvHashStr(h, t.Type)
		h = kvHashSep(h)
		h = kvHashStr(h, t.Name)
		h = kvHashSep(h)
		h = kvHashStr(h, t.Description)
		h = kvHashSep(h)
		h = kvHashStr(h, paramStr)
		h = kvHashInt(h, n)
		tools = append(tools, KvBlock{Hash: h, Tokens: n})
		out.ByTool = append(out.ByTool, n)
		toolsTotal += n
	}
	var input []KvBlock
	items, ok := req.Input.([]any)
	if !ok {
		if req.Input != nil {
			input = kvAppendResponsesText(input, "in", req.Input, opts)
			sum := 0
			for _, b := range input {
				sum += b.Tokens
			}
			out.Messages = sum
			out.ByMessage = []int{sum}
		}
		out.Tools = toolsTotal
		applyThinking(&out, req, &think, nil)
		return finishResponsesFused(&out, req, opts, sys, tools, input)
	}
	out.ByMessage = make([]int, len(items))
	var byImg []int
	firstEncIdx := -1
	for i, raw := range items {
		it, ok := raw.(map[string]any)
		if !ok {
			s := jsonString(raw)
			n, _ := codec.FastCountNoErr(s)
			h := kvHashNew()
			h = kvHashStr(h, "item")
			h = kvHashSep(h)
			h = kvHashStr(h, s)
			h = kvHashInt(h, n)
			input = append(input, KvBlock{Hash: h, Tokens: n})
			out.ByMessage[i] = n
			out.Messages += n
			continue
		}
		var n, imgs, cnt, encIdx int
		input, n, imgs, cnt, encIdx = kvAppendResponsesItemCount(input, it, opts, &think)
		if encIdx >= 0 && firstEncIdx < 0 {
			firstEncIdx = encIdx
		}
		out.ByMessage[i] = n
		out.Messages += n
		out.Images += imgs
		out.ImageCount += cnt
		if cnt > 0 {
			if byImg == nil {
				byImg = make([]int, len(items))
			}
			byImg[i] = imgs
		}
	}
	out.ByMessageImages = byImg
	out.Tools = toolsTotal
	var firstEncBlock *KvBlock
	if firstEncIdx >= 0 && firstEncIdx < len(input) {
		firstEncBlock = &input[firstEncIdx]
	}
	applyThinking(&out, req, &think, firstEncBlock)
	return finishResponsesFused(&out, req, opts, sys, tools, input)
}

func finishResponsesFused(out *Breakdown, req ResponsesRequest, opts Options, sys, tools, input []KvBlock) (Breakdown, []KvBlock, error) {
	out.TextTokens = out.System + out.Messages + out.Tools - out.Images
	out.Total = out.System + out.Messages + out.Tools
	applySafetyMargin(out, opts, len(out.ByMessage), len(req.Tools), out.ImageCount)
	blocks := make([]KvBlock, 0, len(sys)+len(tools)+len(input))
	blocks = append(blocks, sys...)
	blocks = append(blocks, tools...)
	blocks = append(blocks, input...)
	return *out, blocks, nil
}

func countResponsesToolFast(t ResponsesTool, paramStr string) (int, error) {
	if t.Type != "function" {
		return codec.FastCountNoErr(jsonString(t))
	}
	total := 0
	n, err := codec.FastCountNoErr(t.Name)
	if err != nil {
		return 0, err
	}
	total += n
	if t.Description != "" {
		n, err := codec.FastCountNoErr(t.Description)
		if err != nil {
			return 0, err
		}
		total += n
	}
	if t.Parameters != nil {
		n, err := codec.FastCountNoErr(paramStr)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func kvAppendResponsesText(out []KvBlock, kind string, v any, opts Options) []KvBlock {
	switch t := v.(type) {
	case nil:
		return out
	case string:
		n, _ := codec.FastCountNoErr(t)
		h := kvHashNew()
		h = kvHashStr(h, kind)
		h = kvHashSep(h)
		h = kvHashStr(h, t)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	case []any:
		for _, p := range t {
			out = kvAppendResponsesText(out, kind, p, opts)
		}
		return out
	default:
		if m, ok := v.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, kind)
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				return append(out, KvBlock{Hash: h, Tokens: n})
			}
		}
		s := jsonString(v)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, kind)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n})
	}
}

func kvAppendResponsesItemCount(out []KvBlock, it map[string]any, opts Options, acc *thinkingAccumulator) ([]KvBlock, int, int, int, int) {
	if isResponsesMessageItem(it) {
		role := strField(it, "role")
		switch c := it["content"].(type) {
		case nil:
			return out, 0, 0, 0, -1
		case string:
			n, _ := codec.FastCountNoErr(c)
			h := kvHashNew()
			h = kvHashStr(h, "msg")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, c)
			h = kvHashInt(h, n)
			return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0, -1
		case []any:
			total, imgToks, imgCount := 0, 0, 0
			for _, raw := range c {
				p, ok := raw.(map[string]any)
				if !ok {
					s := jsonString(raw)
					n, _ := codec.FastCountNoErr(s)
					h := kvHashNew()
					h = kvHashStr(h, "msgpart")
					h = kvHashSep(h)
					h = kvHashStr(h, role)
					h = kvHashSep(h)
					h = kvHashStr(h, s)
					h = kvHashInt(h, n)
					out = append(out, KvBlock{Hash: h, Tokens: n})
					total += n
					continue
				}
				var n, it2, cnt int
				out, n, it2, cnt = kvAppendResponsesPartCount(out, role, p, opts)
				total += n
				imgToks += it2
				imgCount += cnt
			}
			return out, total, imgToks, imgCount, -1
		default:
			s := jsonString(c)
			n, _ := codec.FastCountNoErr(s)
			h := kvHashNew()
			h = kvHashStr(h, "msg")
			h = kvHashSep(h)
			h = kvHashStr(h, role)
			h = kvHashSep(h)
			h = kvHashStr(h, s)
			h = kvHashInt(h, n)
			return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0, -1
		}
	}
	typ, _ := it["type"].(string)
	switch typ {
	case "function_call":
		name := strField(it, "name")
		args := strField(it, "arguments")
		nName, _ := codec.FastCountNoErr(name)
		nArgs, _ := codec.FastCountNoErr(args)
		n := nName + nArgs
		h := kvHashNew()
		h = kvHashStr(h, "function_call")
		h = kvHashSep(h)
		h = kvHashStr(h, name)
		h = kvHashSep(h)
		h = kvHashStr(h, args)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0, -1
	case "function_call_output":
		callID := strField(it, "call_id")
		switch o := it["output"].(type) {
		case nil:
			return out, 0, 0, 0, -1
		case string:
			n, _ := codec.FastCountNoErr(o)
			h := kvHashNew()
			h = kvHashStr(h, "function_call_output")
			h = kvHashSep(h)
			h = kvHashStr(h, callID)
			h = kvHashSep(h)
			h = kvHashStr(h, o)
			h = kvHashInt(h, n)
			return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0, -1
		case []any:
			total, imgToks, imgCount := 0, 0, 0
			scope := "fn_out|" + callID
			for _, raw := range o {
				p, ok := raw.(map[string]any)
				if !ok {
					s := jsonString(raw)
					n, _ := codec.FastCountNoErr(s)
					h := kvHashNew()
					h = kvHashStr(h, "fn_out_part")
					h = kvHashSep(h)
					h = kvHashStr(h, scope)
					h = kvHashSep(h)
					h = kvHashStr(h, s)
					h = kvHashInt(h, n)
					out = append(out, KvBlock{Hash: h, Tokens: n})
					total += n
					continue
				}
				var n, it2, cnt int
				out, n, it2, cnt = kvAppendResponsesPartCount(out, scope, p, opts)
				total += n
				imgToks += it2
				imgCount += cnt
			}
			return out, total, imgToks, imgCount, -1
		default:
			s := jsonString(o)
			n, _ := codec.FastCountNoErr(s)
			h := kvHashNew()
			h = kvHashStr(h, "function_call_output")
			h = kvHashSep(h)
			h = kvHashStr(h, callID)
			h = kvHashSep(h)
			h = kvHashStr(h, s)
			h = kvHashInt(h, n)
			return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0, -1
		}
	case "reasoning":
		total := 0
		encIdx := -1
		for _, raw := range asAnyArr(it["summary"]) {
			if p, ok := raw.(map[string]any); ok {
				s := strField(p, "text")
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, "summary")
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				out = append(out, KvBlock{Hash: h, Tokens: n})
				total += n
			}
		}
		for _, raw := range asAnyArr(it["content"]) {
			if p, ok := raw.(map[string]any); ok {
				s := strField(p, "text")
				n, _ := codec.FastCountNoErr(s)
				h := kvHashNew()
				h = kvHashStr(h, "reasoning_content")
				h = kvHashSep(h)
				h = kvHashStr(h, s)
				h = kvHashInt(h, n)
				out = append(out, KvBlock{Hash: h, Tokens: n})
				total += n
			}
		}
		if enc, ok := it["encrypted_content"].(string); ok && enc != "" {
			if acc != nil {
				acc.add(enc)
			}
			th := singleEnvelopeEstimate(enc)
			h := kvHashNew()
			h = kvHashStr(h, "encrypted")
			h = kvHashSep(h)
			h = kvHashStr(h, enc)
			h = kvHashInt(h, th)
			encIdx = len(out)
			out = append(out, KvBlock{Hash: h, Tokens: th})
			total += th
		}
		return out, total, 0, 0, encIdx
	default:
		s := jsonString(it)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "item")
		h = kvHashSep(h)
		h = kvHashStr(h, typ)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0, -1
	}
}

func kvAppendResponsesPartCount(out []KvBlock, scope string, part map[string]any, opts Options) ([]KvBlock, int, int, int) {
	pt, _ := part["type"].(string)
	switch pt {
	case "input_text", "output_text", "text", "reasoning_text", "reasoning_content", "summary_text":
		s := strField(part, "text")
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "text")
		h = kvHashSep(h)
		h = kvHashStr(h, scope)
		h = kvHashSep(h)
		h = kvHashStr(h, pt)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	case "refusal":
		s := strField(part, "refusal")
		if s == "" {
			s = strField(part, "text")
		}
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "refusal")
		h = kvHashSep(h)
		h = kvHashStr(h, scope)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	case "input_image":
		if opts.IgnoreImages {
			h := kvHashNew()
			h = kvHashStr(h, "image")
			h = kvHashSep(h)
			h = kvHashStr(h, scope)
			h = kvHashSep(h)
			h = kvHashStr(h, "ignored")
			h = kvHashInt(h, 0)
			return append(out, KvBlock{Hash: h, Tokens: 0}), 0, 0, 0
		}
		url := extractResponsesImageURL(part)
		it, h := kvCountAndHashImageURL(scope, url)
		return append(out, KvBlock{Hash: h, Tokens: it}), it, it, 1
	case "input_file":
		name := strField(part, "filename")
		fd := strField(part, "file_data")
		n := 0
		if name != "" {
			n += codec.FastCount(name)
		}
		if fd != "" {
			n += estimateBase64DocumentTokens(fd, "")
		}
		h := kvHashNew()
		h = kvHashStr(h, "input_file")
		h = kvHashSep(h)
		h = kvHashStr(h, scope)
		h = kvHashSep(h)
		h = kvHashStr(h, name)
		h = kvHashSep(h)
		h = kvHashSample(h, fd)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	default:
		s := jsonString(part)
		n, _ := codec.FastCountNoErr(s)
		h := kvHashNew()
		h = kvHashStr(h, "part")
		h = kvHashSep(h)
		h = kvHashStr(h, scope)
		h = kvHashSep(h)
		h = kvHashStr(h, pt)
		h = kvHashSep(h)
		h = kvHashStr(h, s)
		h = kvHashInt(h, n)
		return append(out, KvBlock{Hash: h, Tokens: n}), n, 0, 0
	}
}
