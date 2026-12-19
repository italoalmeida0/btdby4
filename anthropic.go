package btdby4

import (
	"runtime"
	"sync"

	json "github.com/goccy/go-json"

	"github.com/italoalmeida0/btdby4/codec"
)

type AnthropicRequest struct {
	System   any                `json:"system,omitempty"`
	Messages []AnthropicMessage `json:"messages"`
	Tools    []AnthropicTool    `json:"tools,omitempty"`
}

type AnthropicMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type AnthropicTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"input_schema,omitempty"`
}

type Breakdown struct {
	System          int   `json:"system"`
	Messages        int   `json:"messages"`
	Tools           int   `json:"tools"`
	Images          int   `json:"images"`
	ByMessage       []int `json:"by_message,omitempty"`
	ByMessageImages []int `json:"by_message_images,omitempty"`
	ByTool          []int `json:"by_tool,omitempty"`
	TextTokens      int   `json:"text_tokens"`
	SafetyMargin    int   `json:"safety_margin,omitempty"`
	ImageMargin     int   `json:"image_margin,omitempty"`
	Total           int   `json:"total"`
	ImageCount      int   `json:"image_count"`
}

// ImageTotal returns the total token contribution of images in Total,
// including both visual tile tokens (Images) and the image portion of
// the safety margin (ImageMargin). Matches bd.Total - noImg.Total in O(1)
// without a second counting pass with Options{IgnoreImages: true}.
func (b Breakdown) ImageTotal() int {
	return b.Images + b.ImageMargin
}

// TotalWithoutImages returns what Total would be with Options{IgnoreImages: true}
// (same Tight setting), computed in O(1) without recounting.
func (b Breakdown) TotalWithoutImages() int {
	n := b.Total - b.Images - b.ImageMargin
	if n < 0 {
		return 0
	}
	return n
}

type BlockBreakdown struct {
	Tokens     int `json:"tokens"`
	Images     int `json:"images"`
	TextTokens int `json:"text_tokens"`
	ImageCount int `json:"image_count"`
}

// CountAnthropicRequest counts a full Anthropic Messages request.
func CountAnthropicRequest(req AnthropicRequest, opts Options) (Breakdown, error) {
	var out Breakdown

	if req.System != nil {
		n, err := countTextValue(req.System)
		if err != nil {
			return out, err
		}
		out.System = n
	}

	out.ByMessage = make([]int, len(req.Messages))
	if len(req.Messages) >= 32 && runtime.GOMAXPROCS(0) > 1 {
		byImg := make([]int, len(req.Messages))
		if err := countMessagesParallel(req.Messages, opts, out.ByMessage, byImg, &out.Messages, &out.Images, &out.ImageCount); err != nil {
			return out, err
		}
		if out.ImageCount > 0 {
			out.ByMessageImages = byImg
		}
	} else {
		var byImg []int
		for i, m := range req.Messages {
			n, imgs, cnt, err := countMessage(m, opts)
			if err != nil {
				return out, err
			}
			out.ByMessage[i] = n
			out.Messages += n
			out.Images += imgs
			out.ImageCount += cnt
			if cnt > 0 {
				if byImg == nil {
					byImg = make([]int, len(req.Messages))
				}
				byImg[i] = imgs
			}
		}
		out.ByMessageImages = byImg
	}

	out.ByTool = make([]int, 0, len(req.Tools))
	for _, t := range req.Tools {
		n, err := countTool(t)
		if err != nil {
			return out, err
		}
		out.ByTool = append(out.ByTool, n)
		out.Tools += n
	}

	out.TextTokens = out.System + out.Messages + out.Tools - out.Images
	out.Total = out.System + out.Messages + out.Tools
	applySafetyMargin(&out, opts, len(req.Messages), len(req.Tools), out.ImageCount)
	return out, nil
}

func countMessagesParallel(msgs []AnthropicMessage, opts Options, byMsg, byImg []int, totalMsgs, totalImgs, totalImgCount *int) error {
	var wg sync.WaitGroup
	workers := runtime.GOMAXPROCS(0)
	if workers > len(msgs) {
		workers = len(msgs)
	}
	if workers < 1 {
		workers = 1
	}
	chunk := (len(msgs) + workers - 1) / workers
	msgSums := make([]int, workers)
	imgSums := make([]int, workers)
	cntSums := make([]int, workers)
	errs := make([]error, workers)
	for w := 0; w < workers; w++ {
		start := w * chunk
		end := start + chunk
		if end > len(msgs) {
			end = len(msgs)
		}
		if start >= end {
			break
		}
		wg.Add(1)
		go func(w, start, end int) {
			defer wg.Done()
			ms, is, cs := 0, 0, 0
			for i := start; i < end; i++ {
				n, imgs, cnt, err := countMessage(msgs[i], opts)
				if err != nil {
					errs[w] = err
					return
				}
				byMsg[i] = n
				byImg[i] = imgs
				ms += n
				is += imgs
				cs += cnt
			}
			msgSums[w] = ms
			imgSums[w] = is
			cntSums[w] = cs
		}(w, start, end)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	for w := range msgSums {
		*totalMsgs += msgSums[w]
		*totalImgs += imgSums[w]
		*totalImgCount += cntSums[w]
	}
	return nil
}

// CountAnthropicRequestJSON counts a full request from raw JSON.
func CountAnthropicRequestJSON(raw []byte, opts Options) (Breakdown, error) {
	var req AnthropicRequest
	if err := json.UnmarshalNoEscape(raw, &req); err != nil {
		return Breakdown{}, err
	}
	return CountAnthropicRequest(req, opts)
}

// CountAnthropicBlock counts a single content block.
func CountAnthropicBlock(block map[string]any, opts Options) (BlockBreakdown, error) {
	var out BlockBreakdown
	tokens, images, cnt, err := countContentBlock(block, opts)
	if err != nil {
		return out, err
	}
	out.Tokens = tokens
	out.Images = images
	out.TextTokens = tokens - images
	out.ImageCount = cnt
	return out, nil
}

// CountAnthropicBlockJSON counts a single content block from raw JSON.
func CountAnthropicBlockJSON(raw []byte, opts Options) (BlockBreakdown, error) {
	var block map[string]any
	if err := json.UnmarshalNoEscape(raw, &block); err != nil {
		return BlockBreakdown{}, err
	}
	return CountAnthropicBlock(block, opts)
}

// CountAnthropicMessage counts a single message.
func CountAnthropicMessage(msg AnthropicMessage, opts Options) (BlockBreakdown, error) {
	var out BlockBreakdown
	tokens, images, cnt, err := countMessage(msg, opts)
	if err != nil {
		return out, err
	}
	out.Tokens = tokens
	out.Images = images
	out.TextTokens = tokens - images
	out.ImageCount = cnt
	return out, nil
}

// CountAnthropicMessageJSON counts a single message from raw JSON.
func CountAnthropicMessageJSON(raw []byte, opts Options) (BlockBreakdown, error) {
	var msg AnthropicMessage
	if err := json.UnmarshalNoEscape(raw, &msg); err != nil {
		return BlockBreakdown{}, err
	}
	return CountAnthropicMessage(msg, opts)
}

// CountAnthropicTool counts a tool definition.
func CountAnthropicTool(tool AnthropicTool) (int, error) {
	return countTool(tool)
}

// CountAnthropicToolJSON counts a tool definition from raw JSON.
func CountAnthropicToolJSON(raw []byte) (int, error) {
	var tool AnthropicTool
	if err := json.UnmarshalNoEscape(raw, &tool); err != nil {
		return 0, err
	}
	return countTool(tool)
}

func countMessage(m AnthropicMessage, opts Options) (tokens, images, imgCount int, err error) {
	switch c := m.Content.(type) {
	case nil:
		return 0, 0, 0, nil
	case string:
		n, err := codec.FastCountNoErr(c)
		return n, 0, 0, err
	case []any:
		total, imgToks, imgCnt := 0, 0, 0
		for _, b := range c {
			bm, ok := b.(map[string]any)
			if !ok {
				n, err := codec.FastCountNoErr(jsonString(b))
				if err != nil {
					return 0, 0, 0, err
				}
				total += n
				continue
			}
			n, it, cnt, err := countContentBlock(bm, opts)
			if err != nil {
				return 0, 0, 0, err
			}
			total += n
			imgToks += it
			imgCnt += cnt
		}
		return total, imgToks, imgCnt, nil
	default:
		n, err := codec.FastCountNoErr(jsonString(c))
		return n, 0, 0, err
	}
}

func countContentBlock(bm map[string]any, opts Options) (tokens, images, imgCount int, err error) {
	typ, _ := bm["type"].(string)
	switch typ {
	case "text":
		n, err := codec.FastCountNoErr(strField(bm, "text"))
		return n, 0, 0, err
	case "image":
		if opts.IgnoreImages {
			return 0, 0, 0, nil
		}
		it := countImageSource(bm["source"])
		return it, it, 1, nil
	case "document":
		return countAnthropicDocument(bm, opts)
	case "tool_use":
		total := 0
		n, err := codec.FastCountNoErr(strField(bm, "name"))
		if err != nil {
			return 0, 0, 0, err
		}
		total += n
		if in, ok := bm["input"]; ok {
			n, err := codec.FastCountNoErr(jsonString(in))
			if err != nil {
				return 0, 0, 0, err
			}
			total += n
		}
		return total, 0, 0, nil
	case "tool_result":
		return countToolResult(bm["content"], opts)
	case "thinking":
		n, err := codec.FastCountNoErr(strField(bm, "thinking"))
		return n, 0, 0, err
	case "redacted_thinking":
		if d, ok := bm["data"].(string); ok && d != "" {
			return EstimateThinkingTokens(d), 0, 0, nil
		}
		return 0, 0, 0, nil
	default:
		n, err := codec.FastCountNoErr(jsonString(bm))
		return n, 0, 0, err
	}
}

func countAnthropicDocument(bm map[string]any, opts Options) (tokens, images, imgCount int, err error) {
	total := 0
	if title := strField(bm, "title"); title != "" {
		total += codec.FastCount(title)
	}
	if ctx := strField(bm, "context"); ctx != "" {
		total += codec.FastCount(ctx)
	}
	src, ok := bm["source"].(map[string]any)
	if !ok {
		return total, 0, 0, nil
	}
	srcType := strField(src, "type")
	switch srcType {
	case "text":
		total += codec.FastCount(strField(src, "data"))
		return total, 0, 0, nil
	case "content":
		n, imgs, cnt, err := countToolResult(src["content"], opts)
		if err != nil {
			return 0, 0, 0, err
		}
		return total + n, imgs, cnt, nil
	case "base64":
		total += estimateBase64DocumentTokens(strField(src, "data"), strField(src, "media_type"))
		return total, 0, 0, nil
	case "url":
		return total, 0, 0, nil
	default:
		if d := strField(src, "data"); d != "" {
			total += estimateBase64DocumentTokens(d, strField(src, "media_type"))
			return total, 0, 0, nil
		}
		return total, 0, 0, nil
	}
}

func countToolResult(c any, opts Options) (tokens, images, imgCount int, err error) {
	switch t := c.(type) {
	case nil:
		return 0, 0, 0, nil
	case string:
		n, err := codec.FastCountNoErr(t)
		return n, 0, 0, err
	case []any:
		total, imgToks, imgCnt := 0, 0, 0
		for _, b := range t {
			bm, ok := b.(map[string]any)
			if !ok {
				n, err := codec.FastCountNoErr(jsonString(b))
				if err != nil {
					return 0, 0, 0, err
				}
				total += n
				continue
			}
			n, it, cnt, err := countContentBlock(bm, opts)
			if err != nil {
				return 0, 0, 0, err
			}
			total += n
			imgToks += it
			imgCnt += cnt
		}
		return total, imgToks, imgCnt, nil
	default:
		n, err := codec.FastCountNoErr(jsonString(c))
		return n, 0, 0, err
	}
}

func countTool(t AnthropicTool) (int, error) {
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
		n, err := codec.FastCountNoErr(jsonString(t.InputSchema))
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func countTextValue(v any) (int, error) {
	switch t := v.(type) {
	case nil:
		return 0, nil
	case string:
		return codec.FastCountNoErr(t)
	case []any:
		total := 0
		for _, b := range t {
			if bm, ok := b.(map[string]any); ok && bm["type"] == "text" {
				n, err := codec.FastCountNoErr(strField(bm, "text"))
				if err != nil {
					return 0, err
				}
				total += n
			} else {
				n, err := codec.FastCountNoErr(jsonString(b))
				if err != nil {
					return 0, err
				}
				total += n
			}
		}
		return total, nil
	default:
		if m, ok := v.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				return codec.FastCountNoErr(s)
			}
		}
		return codec.FastCountNoErr(jsonString(v))
	}
}

func countImageSource(src any) int {
	sm, ok := src.(map[string]any)
	if !ok {
		return 0
	}
	if b, ok := sm["data"].([]byte); ok && len(b) > 0 {
		return CountImageBytes(b)
	}
	if d, ok := sm["data"].(string); ok && d != "" {
		return CountImageBase64(d)
	}
	if u, ok := sm["url"].(string); ok && u != "" {
		return countChatImageURL(u)
	}
	return 0
}

func strField(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}
