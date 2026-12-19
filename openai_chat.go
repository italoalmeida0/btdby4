package btdby4

import (
	"runtime"
	"strings"
	"sync"

	json "github.com/goccy/go-json"

	"github.com/italoalmeida0/btdby4/codec"
)

type ChatMessage struct {
	Role             string         `json:"role"`
	Content          any            `json:"content,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	Refusal          string         `json:"refusal,omitempty"`
	ToolCalls        []ChatToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	Name             string         `json:"name,omitempty"`
}

type ChatToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function ChatFunction `json:"function"`
}

type ChatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type ChatTool struct {
	Type     string          `json:"type,omitempty"`
	Function ChatFunctionDef `json:"function"`
}

type ChatFunctionDef struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
	Strict      bool   `json:"strict,omitempty"`
}

type ChatRequest struct {
	System   any           `json:"system,omitempty"`
	Messages []ChatMessage `json:"messages"`
	Tools    []ChatTool    `json:"tools,omitempty"`
}

// CountChatRequest counts a full Chat Completions request.
func CountChatRequest(req ChatRequest, opts Options) (Breakdown, error) {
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
		if err := countChatMessagesParallel(req.Messages, opts, out.ByMessage, byImg, &out.Messages, &out.Images, &out.ImageCount); err != nil {
			return out, err
		}
		if out.ImageCount > 0 {
			out.ByMessageImages = byImg
		}
	} else {
		var byImg []int
		for i, m := range req.Messages {
			n, imgs, cnt, err := countChatMessage(m, opts)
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
		n, err := countChatTool(t)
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

// CountChatRequestJSON counts a full request from raw JSON.
func CountChatRequestJSON(raw []byte, opts Options) (Breakdown, error) {
	var req ChatRequest
	if err := json.UnmarshalNoEscape(raw, &req); err != nil {
		return Breakdown{}, err
	}
	return CountChatRequest(req, opts)
}

// CountChatMessage counts a single message.
func CountChatMessage(msg ChatMessage, opts Options) (BlockBreakdown, error) {
	var out BlockBreakdown
	tokens, images, cnt, err := countChatMessage(msg, opts)
	if err != nil {
		return out, err
	}
	out.Tokens = tokens
	out.Images = images
	out.TextTokens = tokens - images
	out.ImageCount = cnt
	return out, nil
}

// CountChatMessageJSON counts a single message from raw JSON.
func CountChatMessageJSON(raw []byte, opts Options) (BlockBreakdown, error) {
	var msg ChatMessage
	if err := json.UnmarshalNoEscape(raw, &msg); err != nil {
		return BlockBreakdown{}, err
	}
	return CountChatMessage(msg, opts)
}

// CountChatPart counts a single content part.
func CountChatPart(part map[string]any, opts Options) (BlockBreakdown, error) {
	var out BlockBreakdown
	tokens, images, cnt, err := countChatPart(part, opts)
	if err != nil {
		return out, err
	}
	out.Tokens = tokens
	out.Images = images
	out.TextTokens = tokens - images
	out.ImageCount = cnt
	return out, nil
}

// CountChatPartJSON counts a single content part from raw JSON.
func CountChatPartJSON(raw []byte, opts Options) (BlockBreakdown, error) {
	var part map[string]any
	if err := json.UnmarshalNoEscape(raw, &part); err != nil {
		return BlockBreakdown{}, err
	}
	return CountChatPart(part, opts)
}

// CountChatTool counts a tool definition.
func CountChatTool(tool ChatTool) (int, error) {
	return countChatTool(tool)
}

// CountChatToolJSON counts a tool definition from raw JSON.
func CountChatToolJSON(raw []byte) (int, error) {
	var tool ChatTool
	if err := json.UnmarshalNoEscape(raw, &tool); err != nil {
		return 0, err
	}
	return countChatTool(tool)
}

func countChatMessagesParallel(msgs []ChatMessage, opts Options, byMsg, byImg []int, totalMsgs, totalImgs, totalImgCount *int) error {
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
				n, imgs, cnt, err := countChatMessage(msgs[i], opts)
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

func countChatMessage(m ChatMessage, opts Options) (tokens, images, imgCount int, err error) {
	extra := 0
	if m.ReasoningContent != "" {
		n, err := codec.FastCountNoErr(m.ReasoningContent)
		if err != nil {
			return 0, 0, 0, err
		}
		extra += n
	}
	if m.Refusal != "" {
		n, err := codec.FastCountNoErr(m.Refusal)
		if err != nil {
			return 0, 0, 0, err
		}
		extra += n
	}

	if m.ToolCallID != "" {
		switch c := m.Content.(type) {
		case nil:
			return extra, 0, 0, nil
		case string:
			n, err := codec.FastCountNoErr(c)
			return extra + n, 0, 0, err
		case []any:
			n, imgToks, imgCnt, err := countChatParts(c, opts)
			return extra + n, imgToks, imgCnt, err
		default:
			n, err := codec.FastCountNoErr(jsonString(c))
			return extra + n, 0, 0, err
		}
	}

	switch c := m.Content.(type) {
	case nil:
		return extra + countChatToolCalls(m.ToolCalls), 0, 0, nil
	case string:
		n, err := codec.FastCountNoErr(c)
		if err != nil {
			return 0, 0, 0, err
		}
		return extra + n + countChatToolCalls(m.ToolCalls), 0, 0, nil
	case []any:
		n, imgToks, imgCnt, err := countChatParts(c, opts)
		if err != nil {
			return 0, 0, 0, err
		}
		return extra + n + countChatToolCalls(m.ToolCalls), imgToks, imgCnt, nil
	default:
		n, err := codec.FastCountNoErr(jsonString(c))
		if err != nil {
			return 0, 0, 0, err
		}
		return extra + n + countChatToolCalls(m.ToolCalls), 0, 0, nil
	}
}

func countChatParts(parts []any, opts Options) (tokens, images, imgCount int, err error) {
	for _, b := range parts {
		bm, ok := b.(map[string]any)
		if !ok {
			n, err := codec.FastCountNoErr(jsonString(b))
			if err != nil {
				return 0, 0, 0, err
			}
			tokens += n
			continue
		}
		n, it, cnt, err := countChatPart(bm, opts)
		if err != nil {
			return 0, 0, 0, err
		}
		tokens += n
		images += it
		imgCount += cnt
	}
	return tokens, images, imgCount, nil
}

func countChatToolCalls(calls []ChatToolCall) int {
	total := 0
	for _, tc := range calls {
		n, _ := codec.FastCountNoErr(tc.Function.Name)
		total += n
		n, _ = codec.FastCountNoErr(tc.Function.Arguments)
		total += n
	}
	return total
}

func countChatPart(bm map[string]any, opts Options) (tokens, images, imgCount int, err error) {
	typ, _ := bm["type"].(string)
	switch typ {
	case "text":
		n, err := codec.FastCountNoErr(strField(bm, "text"))
		return n, 0, 0, err
	case "reasoning_content":
		s := strField(bm, "text")
		if s == "" {
			s = strField(bm, "reasoning_content")
		}
		n, err := codec.FastCountNoErr(s)
		return n, 0, 0, err
	case "refusal":
		s := strField(bm, "refusal")
		if s == "" {
			s = strField(bm, "text")
		}
		n, err := codec.FastCountNoErr(s)
		return n, 0, 0, err
	case "image_url":
		if opts.IgnoreImages {
			return 0, 0, 0, nil
		}
		var url string
		if inner, ok := bm["image_url"].(map[string]any); ok {
			url, _ = inner["url"].(string)
		} else {
			url, _ = bm["url"].(string)
		}
		it := countChatImageURL(url)
		return it, it, 1, nil
	case "file":
		return countChatFile(bm), 0, 0, nil
	case "input_audio":
		return countChatAudio(bm)
	default:
		n, err := codec.FastCountNoErr(jsonString(bm))
		return n, 0, 0, err
	}
}

func countChatFile(bm map[string]any) int {
	total := 0
	src := bm
	if inner, ok := bm["file"].(map[string]any); ok {
		src = inner
	}
	if name := strField(src, "filename"); name != "" {
		total += codec.FastCount(name)
	}
	if fd := strField(src, "file_data"); fd != "" {
		total += estimateBase64DocumentTokens(fd, "")
	}
	return total
}

func countChatImageURL(url string) int {
	if url == "" {
		return 0
	}
	if idx := strings.Index(url, ";base64,"); idx >= 0 {
		return CountImageBase64(url[idx+8:])
	}
	return estimateImageURLTokens()
}

func countChatAudio(bm map[string]any) (int, int, int, error) {
	if inner, ok := bm["input_audio"].(map[string]any); ok {
		if d, ok := inner["data"].(string); ok && d != "" {
			return estimateBase64AudioTokens(d), 0, 0, nil
		}
	}
	n, err := codec.FastCountNoErr(jsonString(bm))
	return n, 0, 0, err
}

func countChatTool(t ChatTool) (int, error) {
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
		n, err := codec.FastCountNoErr(jsonString(t.Function.Parameters))
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}
