package btdby4_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/italoalmeida0/btdby4"
)

var benchMsg = btdby4.AnthropicRequest{
	System: "You are a helpful assistant.",
	Tools: []btdby4.AnthropicTool{
		{Name: "get_weather", Description: "Get the current weather", InputSchema: map[string]any{"type": "object"}},
	},
	Messages: []btdby4.AnthropicMessage{
		{Role: "user", Content: "weather in SP?"},
		{Role: "assistant", Content: []any{
			map[string]any{"type": "text", "text": "checking now"},
			map[string]any{"type": "tool_use", "id": "t1", "name": "get_weather", "input": map[string]any{"city": "SP"}},
		}},
		{Role: "user", Content: []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "sunny 25C"},
		}},
	},
}

func makeBenchPNG1280x720Base64() string {
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	for y := 0; y < 720; y++ {
		for x := 0; x < 1280; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8((x * 7) ^ y), G: uint8((y * 13) ^ x), B: uint8((x + y) * 3), A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func makeLargeChatJSON(nMsgs, nTools int) []byte {
	msgs := make([]map[string]any, 0, nMsgs)
	for i := 0; i < nMsgs; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{
			"role":    role,
			"content": fmt.Sprintf("Turn %d: %s", i, strings.Repeat("The quick brown fox jumps over the lazy dog in Go and TypeScript. ", 8)),
		})
	}
	tools := make([]map[string]any, 0, nTools)
	for i := 0; i < nTools; i++ {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        fmt.Sprintf("tool_%d", i),
				"description": fmt.Sprintf("Execute workspace operation number %d safely with structured parameters.", i),
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "Target file path"},
						"content": map[string]any{"type": "string", "description": "File content payload"},
					},
					"required": []string{"path"},
				},
			},
		})
	}
	raw, _ := json.Marshal(map[string]any{
		"system":   strings.Repeat("You are an expert software engineering assistant. Follow all workspace conventions. ", 25),
		"messages": msgs,
		"tools":    tools,
	})
	return raw
}

func BenchmarkCountText(b *testing.B) {
	text := strings.Repeat("We know what we are, but know not what we may be. ", 20)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := btdby4.CountText(text); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCountTextLargeCached(b *testing.B) {
	text := strings.Repeat("func handleRequest(ctx context.Context, req *Request) (*Response, error) { return nil, nil }\n", 1000)
	if _, err := btdby4.CountText(text); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := btdby4.CountText(text); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCountTextParallel(b *testing.B) {
	texts := make([]string, 32)
	for i := range texts {
		texts[i] = fmt.Sprintf("msg-%d: %s", i, strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20))
		_, _ = btdby4.CountText(texts[i])
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if _, err := btdby4.CountText(texts[i&31]); err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
}

func BenchmarkCountAnthropicRequest(b *testing.B) {
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := btdby4.CountAnthropicRequest(benchMsg, btdby4.Options{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCountChatRequestJSON(b *testing.B) {
	raw := makeLargeChatJSON(40, 10)
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := btdby4.CountChatRequestJSON(raw, btdby4.Options{Tight: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCountImageBase64PNG(b *testing.B) {
	b64 := makeBenchPNG1280x720Base64()
	if got := btdby4.CountImageBase64(b64); got <= 0 {
		b.Fatalf("expected positive image tokens, got %d", got)
	}
	b.SetBytes(int64(len(b64)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := btdby4.CountImageBase64(b64); got <= 0 {
			b.Fatal("bad count")
		}
	}
}

func BenchmarkKvLookupHit(b *testing.B) {
	raw := makeLargeChatJSON(40, 10)
	btdby4.KvClear("bench-hit")
	if _, err := btdby4.KvLookup(raw, "chat", "bench-hit", btdby4.Options{Tight: true}); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := btdby4.KvLookup(raw, "chat", "bench-hit", btdby4.Options{Tight: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkKvStatsSnapshot(b *testing.B) {
	btdby4.KvClear("")
	for i := 0; i < 100; i++ {
		raw := []byte(fmt.Sprintf(`{"system":"sys","messages":[{"role":"user","content":"branch %d"},{"role":"assistant","content":"reply %d"}]}`, i, i))
		if _, err := btdby4.KvLookup(raw, "chat", "bench-stats", btdby4.Options{Tight: true}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = btdby4.KvStatsSnapshot()
	}
}
