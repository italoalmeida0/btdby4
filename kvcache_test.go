package btdby4

import (
	json "github.com/goccy/go-json"
	"testing"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestKvIdenticalRepeatFullHit(t *testing.T) {
	KvClear("")
	payload := map[string]any{
		"system": "You are helpful.",
		"messages": []any{
			map[string]any{"role": "user", "content": "hello world"},
		},
	}
	raw := mustJSON(t, payload)
	r1, err := KvLookup(raw, "chat", "openai|m|k", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r1.Cached != 0 || r1.Fresh != r1.Total || r1.Hit {
		t.Fatalf("first call should be full miss: %+v", r1)
	}
	r2, err := KvLookup(raw, "chat", "openai|m|k", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Cached != r2.Total || r2.Fresh != 0 || !r2.Hit {
		t.Fatalf("repeat should be full hit: %+v", r2)
	}
	if r2.Cached+r2.Fresh != r2.Total {
		t.Fatalf("invariant broken: %+v", r2)
	}
}

func TestKvConversationContinuation(t *testing.T) {
	KvClear("")
	base := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "first question here"},
		},
	}
	r1, _ := KvLookup(mustJSON(t, base), "chat", "ns1", Options{Tight: true})
	if r1.Cached != 0 {
		t.Fatalf("expected miss, got %+v", r1)
	}
	extended := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "first question here"},
			map[string]any{"role": "user", "content": "second question here"},
		},
	}
	r2, err := KvLookup(mustJSON(t, extended), "chat", "ns1", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.PrefixBlocks != 1 || r2.TotalBlocks != 2 {
		t.Fatalf("expected 1/2 prefix blocks, got %+v", r2)
	}
	if r2.Cached <= 0 || r2.Fresh <= 0 {
		t.Fatalf("expected partial hit, got %+v", r2)
	}
	if r2.Cached+r2.Fresh != r2.Total {
		t.Fatalf("invariant broken: %+v", r2)
	}
}

func TestKvBranching(t *testing.T) {
	KvClear("")
	mk := func(second string) []byte {
		return mustJSON(t, map[string]any{
			"system": "sys",
			"messages": []any{
				map[string]any{"role": "user", "content": "hello"},
				map[string]any{"role": "user", "content": second},
			},
		})
	}
	if _, err := KvLookup(mk("branch A text"), "chat", "nsB", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	rB, err := KvLookup(mk("branch B text"), "chat", "nsB", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	// sys + hello hit, branch B fresh.
	if rB.PrefixBlocks != 2 || rB.TotalBlocks != 3 {
		t.Fatalf("expected 2/3 prefix blocks, got %+v", rB)
	}
	// Re-query A: must still hit fully (branch preserved).
	rA, err := KvLookup(mk("branch A text"), "chat", "nsB", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if rA.Fresh != 0 {
		t.Fatalf("branch A should still be cached: %+v", rA)
	}
	st := KvStatsSnapshot()
	if st.Branches < 2 {
		t.Fatalf("expected >=2 branches, got %+v", st)
	}
}

func TestKvNamespaceIsolation(t *testing.T) {
	KvClear("")
	payload := mustJSON(t, map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "same text"}},
	})
	if _, err := KvLookup(payload, "chat", "nsA", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	r, err := KvLookup(payload, "chat", "nsB", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Hit {
		t.Fatalf("different namespace must miss: %+v", r)
	}
}

func TestKvProtocolSeparation(t *testing.T) {
	KvClear("")
	payload := mustJSON(t, map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "same text"}},
	})
	if _, err := KvLookup(payload, "chat", "ns", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	// Default: protocol is part of the key - same namespace, different protocol = miss.
	r, err := KvLookup(payload, "anthropic", "ns", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Hit {
		t.Fatalf("different protocol must miss by default: %+v", r)
	}
	// Same protocol = hit.
	r2, err := KvLookup(payload, "chat", "ns", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Hit {
		t.Fatalf("same protocol must hit: %+v", r2)
	}
	// Disabled: keying by namespace only - responses lands on the plain "ns"
	// key while chat already wrote "chat\x00ns". The point is only to
	// assert no protocol-prefixed key is created.
	KvSetSeparateProtocol(false)
	defer KvSetSeparateProtocol(true)
	if _, err := KvLookup(payload, "responses", "ns", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	st := KvStatsSnapshot()
	for key := range kvStore {
		if key == "responses\x00ns" {
			t.Fatalf("separation off must not create protocol key, got %+v", st)
		}
	}
}

func TestKvInit(t *testing.T) {
	KvInit(60, 10)
	cfg := KvConfigSnapshot()
	if cfg.TTLSeconds != 60 || cfg.MaxMB != 10 {
		t.Fatalf("bad config: %+v", cfg)
	}
	KvInit(0, 0) // back to defaults
	cfg = KvConfigSnapshot()
	if cfg.TTLSeconds != 600 || cfg.MaxMB != 400 {
		t.Fatalf("bad default: %+v", cfg)
	}
}

func TestKvTTLExpiry(t *testing.T) {
	KvInit(1, 400) // TTL 1s
	defer KvInit(0, 0)
	payload := mustJSON(t, map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "ttl probe"}},
	})
	if _, err := KvLookup(payload, "chat", "ttl", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	r, err := KvLookup(payload, "chat", "ttl", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Fresh != 0 {
		t.Fatalf("immediate repeat must hit: %+v", r)
	}
	// Simulate an idle-beyond-TTL namespace without actually sleeping.
	kvMu.Lock()
	kvStore[kvKey("chat", "ttl")].lastAccess -= 2000
	kvMu.Unlock()
	r2, err := KvLookup(payload, "chat", "ttl", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Cached != 0 || r2.Fresh != r2.Total {
		t.Fatalf("expired namespace must full-miss: %+v", r2)
	}
}

func TestKvAnthropicAndResponses(t *testing.T) {
	KvClear("")
	a := mustJSON(t, map[string]any{
		"system":   "sys",
		"messages": []any{map[string]any{"role": "user", "content": "hi there"}},
	})
	if _, err := KvLookup(a, "anthropic", "a", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	r, err := KvLookup(a, "anthropic", "a", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Fresh != 0 {
		t.Fatalf("anthropic repeat should hit: %+v", r)
	}
	rp := mustJSON(t, map[string]any{
		"instructions": "be nice",
		"input": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "hello"}}},
		},
		"tools": []any{map[string]any{"type": "function", "name": "f", "description": "d"}},
	})
	if _, err := KvLookup(rp, "responses", "r", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	r2, err := KvLookup(rp, "responses", "r", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Fresh != 0 {
		t.Fatalf("responses repeat should hit: %+v", r2)
	}
}

func TestKvUnknownProtocol(t *testing.T) {
	if _, err := KvLookup([]byte(`{}`), "nope", "x", Options{}); err == nil {
		t.Fatal("expected error")
	}
}

func TestKvBlockTokenSumMatchesBreakdown(t *testing.T) {
	payload := map[string]any{
		"system": "You are helpful.",
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "hello"},
				map[string]any{"type": "text", "text": "world"},
			}},
			map[string]any{"role": "assistant", "content": "ok"},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "f", "description": "d"}},
		},
	}
	raw := mustJSON(t, payload)
	blocks, bd, err := kvLinearize(raw, "chat", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, b := range blocks {
		sum += b.Tokens
	}
	if sum != bd.System+bd.Messages+bd.Tools {
		t.Fatalf("block sum %d != breakdown %d (bd=%+v)", sum, bd.System+bd.Messages+bd.Tools, bd)
	}
}

func TestKvToolsPrefixOrderMultiTurn(t *testing.T) {
	KvClear("")
	// Anthropic: Turn 1 has sys + 2 tools + msg1; Turn 2 adds msg2.
	// Tools sit BEFORE messages in KV prefix order, so sys + 2 tools + msg1 = 4 blocks MUST hit!
	anthTurn := func(msgs []any) []byte {
		return mustJSON(t, map[string]any{
			"system": "You are an agent.",
			"tools": []any{
				map[string]any{"name": "read", "description": "Read a file", "input_schema": map[string]any{"type": "object"}},
				map[string]any{"name": "write", "description": "Write a file", "input_schema": map[string]any{"type": "object"}},
			},
			"messages": msgs,
		})
	}
	t1Msgs := []any{map[string]any{"role": "user", "content": "turn one"}}
	t2Msgs := []any{
		map[string]any{"role": "user", "content": "turn one"},
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": "turn two"},
	}
	r1, err := KvLookup(anthTurn(t1Msgs), "anthropic", "tools-anth", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := KvLookup(anthTurn(t2Msgs), "anthropic", "tools-anth", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.PrefixBlocks != 4 || r2.TotalBlocks != 6 {
		t.Fatalf("anthropic tools prefix order broken: got PrefixBlocks=%d TotalBlocks=%d (want 4/6)", r2.PrefixBlocks, r2.TotalBlocks)
	}
	if r2.Cached != r1.Total {
		t.Fatalf("anthropic turn 2 should cache all of turn 1 (%d), got cached=%d", r1.Total, r2.Cached)
	}

	// OpenAI Chat: same invariant — sys + 2 tools + msg1 = 4 blocks hit on turn 2.
	chatTurn := func(msgs []any) []byte {
		return mustJSON(t, map[string]any{
			"system": "You are an agent.",
			"tools": []any{
				map[string]any{"type": "function", "function": map[string]any{"name": "read", "description": "Read a file"}},
				map[string]any{"type": "function", "function": map[string]any{"name": "write", "description": "Write a file"}},
			},
			"messages": msgs,
		})
	}
	c1, err := KvLookup(chatTurn(t1Msgs), "chat", "tools-chat", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := KvLookup(chatTurn(t2Msgs), "chat", "tools-chat", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if c2.PrefixBlocks != 4 || c2.TotalBlocks != 6 {
		t.Fatalf("chat tools prefix order broken: got PrefixBlocks=%d TotalBlocks=%d (want 4/6)", c2.PrefixBlocks, c2.TotalBlocks)
	}
	if c2.Cached != c1.Total {
		t.Fatalf("chat turn 2 should cache all of turn 1 (%d), got cached=%d", c1.Total, c2.Cached)
	}
}

func TestKvProtocolAliasNormalizationAndClear(t *testing.T) {
	KvClear("")
	payload := mustJSON(t, map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "alias check"}},
	})
	if _, err := KvLookup(payload, "openai", "alias-ns", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	r, err := KvLookup(payload, "chat", "alias-ns", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Hit || r.Fresh != 0 {
		t.Fatalf("canonical 'chat' must hit entry written via 'openai' alias: %+v", r)
	}
	// KvClear must remove entries written via aliases too.
	KvClear("alias-ns")
	st := KvStatsSnapshot()
	if st.Nodes != 0 || st.Bytes != 0 || st.Namespaces != 0 {
		t.Fatalf("KvClear failed to clean alias-written namespace: %+v", st)
	}
}

func TestKvPerNodeLazyTTLExpiration(t *testing.T) {
	KvInit(1, 400) // 1s TTL
	defer KvInit(0, 0)
	mk := func(second string) []byte {
		return mustJSON(t, map[string]any{
			"system": "shared sys",
			"messages": []any{
				map[string]any{"role": "user", "content": second},
			},
		})
	}
	if _, err := KvLookup(mk("branch-old"), "chat", "node-ttl", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := KvLookup(mk("branch-fresh"), "chat", "node-ttl", Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	// Age ONLY the leaf node for branch-old past TTL while keeping namespace + root + branch-fresh alive.
	kvMu.Lock()
	ns := kvStore[kvKey("chat", "node-ttl")]
	for _, sysNode := range ns.root.children {
		var oldest *kvNode
		for _, leaf := range sysNode.children {
			if oldest == nil || leaf.hash < oldest.hash {
				oldest = leaf
			}
		}
		if oldest != nil {
			oldest.lastAccess -= 5000
		}
	}
	kvMu.Unlock()

	// Query both branches: exactly one must miss at depth 1 (leaf expired) and one must fully hit.
	rOld, _ := KvLookup(mk("branch-old"), "chat", "node-ttl", Options{Tight: true})
	rFresh, _ := KvLookup(mk("branch-fresh"), "chat", "node-ttl", Options{Tight: true})
	misses := 0
	if rOld.Fresh > 0 {
		misses++
	}
	if rFresh.Fresh > 0 {
		misses++
	}
	if misses != 1 {
		t.Fatalf("expected exactly 1 expired leaf miss and 1 fresh hit, got old=%+v fresh=%+v", rOld, rFresh)
	}
}

func TestKvSingleNamespaceEvictionAndZeroByteLeak(t *testing.T) {
	// Set a tiny cap via internal state (e.g. 8KB) to force single-namespace leaf pruning waves.
	KvInit(600, 1)
	defer KvInit(0, 0)
	kvMu.Lock()
	kvMaxBytes = 8 * 1024
	kvMu.Unlock()

	for i := 0; i < 120; i++ {
		raw := mustJSON(t, map[string]any{
			"system": "shared-root",
			"messages": []any{
				map[string]any{"role": "user", "content": "branch-" + string(rune('A'+i%26)) + "-" + string(rune('0'+i/26))},
				map[string]any{"role": "assistant", "content": "reply-" + string(rune('A'+i%26)) + "-" + string(rune('0'+i/26))},
			},
		})
		if _, err := KvLookup(raw, "chat", "single-ns", Options{Tight: true}); err != nil {
			t.Fatal(err)
		}
	}
	st := KvStatsSnapshot()
	if st.Bytes > st.MaxBytes {
		t.Fatalf("single-namespace eviction failed to honor MaxBytes: bytes=%d max=%d", st.Bytes, st.MaxBytes)
	}

	// Clear and verify ZERO leaked bytes/nodes/tokens.
	KvClear("single-ns")
	st2 := KvStatsSnapshot()
	if st2.Bytes != 0 || st2.Nodes != 0 || st2.Tokens != 0 || st2.Namespaces != 0 {
		t.Fatalf("byte/node accounting leaked after eviction + clear: %+v", st2)
	}
}

func TestKvEmptyRequestColdMissAndNullByteNamespace(t *testing.T) {
	KvClear("")
	// Empty messages with default safety margin (Total=0) or blank message (Total=12):
	// cold cache MUST NOT report a hit.
	for _, raw := range [][]byte{
		[]byte(`{"messages":[]}`),
		[]byte(`{"messages":[{"role":"user","content":""}]}`),
	} {
		r, err := KvLookup(raw, "chat", "empty-cold", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Cached != 0 || r.Hit {
			t.Fatalf("empty request on cold cache must not hit: raw=%s res=%+v", string(raw), r)
		}
	}

	// Namespaces containing NUL bytes (gateway composite keys) stay cleanly isolated.
	body := mustJSON(t, map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "hello nul namespace"}},
	})
	ns1 := "key1\x00provA\x00pk1\x00modelX"
	ns2 := "key1\x00provB\x00pk1\x00modelX"
	if _, err := KvLookup(body, "chat", ns1, Options{Tight: true}); err != nil {
		t.Fatal(err)
	}
	r2, err := KvLookup(body, "chat", ns2, Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Hit {
		t.Fatalf("distinct NUL-separated namespaces must not collide: %+v", r2)
	}
	KvClear(ns1)
	r1After, _ := KvLookup(body, "chat", ns1, Options{Tight: true})
	if r1After.Hit {
		t.Fatalf("cleared NUL namespace should miss: %+v", r1After)
	}
}

func TestKvDistinctImagesSameDimsAndLenDoNotCollide(t *testing.T) {
	KvClear("")
	// Build two fake PNG buffers with IDENTICAL 640x480 IHDR and IDENTICAL total byte length,
	// differing only in the middle pixel payload.
	mkFakePNG := func(midByte byte) string {
		buf := make([]byte, 4096)
		copy(buf[0:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
		buf[11] = 13
		copy(buf[12:16], "IHDR")
		buf[18], buf[19] = 0x02, 0x80 // width = 640
		buf[22], buf[23] = 0x01, 0xe0 // height = 480
		for i := 1000; i < 3000; i++ {
			buf[i] = midByte
		}
		// Encode via raw base64 helper from standard library.
		const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
		var out []byte
		for i := 0; i < len(buf); i += 3 {
			v := uint32(buf[i]) << 16
			if i+1 < len(buf) {
				v |= uint32(buf[i+1]) << 8
			}
			if i+2 < len(buf) {
				v |= uint32(buf[i+2])
			}
			out = append(out, alpha[(v>>18)&63], alpha[(v>>12)&63])
			if i+1 < len(buf) {
				out = append(out, alpha[(v>>6)&63])
			} else {
				out = append(out, '=')
			}
			if i+2 < len(buf) {
				out = append(out, alpha[v&63])
			} else {
				out = append(out, '=')
			}
		}
		return string(out)
	}
	imgA := mkFakePNG(0x11)
	imgB := mkFakePNG(0x99)
	mkReq := func(b64 string) []byte {
		return mustJSON(t, map[string]any{
			"messages": []any{
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": b64}},
				}},
			},
		})
	}
	r1, err := KvLookup(mkReq(imgA), "anthropic", "img-col", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r1.Breakdown.Images != CountImageSize(640, 480) {
		t.Fatalf("expected 640x480 image tokens, got %+v", r1.Breakdown)
	}
	r2, err := KvLookup(mkReq(imgB), "anthropic", "img-col", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Hit || r2.Cached != 0 {
		t.Fatalf("distinct images with same dims+length must NOT collide in KV cache: %+v", r2)
	}
}

func TestKvResponsesMultiReasoningBlockSumParity(t *testing.T) {
	makeEnv := func(rawBytes int, seed byte) string {
		alpha := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
		n := rawBytes * 4 / 3
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = alpha[(i+int(seed))%len(alpha)]
		}
		return string(buf)
	}
	raw := mustJSON(t, map[string]any{
		"instructions": "Think carefully.",
		"input": []any{
			map[string]any{"type": "reasoning", "encrypted_content": makeEnv(1500, 1)},
			map[string]any{"type": "reasoning", "encrypted_content": makeEnv(1800, 2)},
			map[string]any{"role": "user", "content": "solve x+1=2"},
		},
	})
	blocks, bd, err := kvLinearize(raw, "responses", Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, b := range blocks {
		sum += b.Tokens
	}
	if sum != bd.System+bd.Messages+bd.Tools {
		t.Fatalf("multi-reasoning block sum %d != breakdown content %d", sum, bd.System+bd.Messages+bd.Tools)
	}
}
