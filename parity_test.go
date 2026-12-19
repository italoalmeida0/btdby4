package btdby4_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/italoalmeida0/btdby4"
)

func TestGoWasmParity(t *testing.T) {
	wasmDir, err := filepath.Abs("wasm")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wasmDir, "btdby4.wasm")); err != nil {
		t.Skip("wasm/btdby4.wasm not built")
	}
	runtimeBin := ""
	var runtimeArgs []string
	if p, err := exec.LookPath("bun"); err == nil {
		runtimeBin = p
		runtimeArgs = []string{"-e"}
	} else if p, err := exec.LookPath("node"); err == nil {
		runtimeBin = p
		runtimeArgs = []string{"--input-type=module", "-e"}
	} else {
		t.Skip("neither bun nor node available for Go-vs-WASM parity test")
	}

	pngB64 := base64.StdEncoding.EncodeToString(encodeTestPNG(t, 640, 480, 11))
	webpB64 := base64.StdEncoding.EncodeToString(makeWebPVP8LLossless(1024, 768))
	bmpB64 := base64.StdEncoding.EncodeToString(makeBMPInfo(500, -400))
	fernet100 := "A"
	for len(fernet100) < 1636 {
		fernet100 += fernet100
	}
	fernet100 = fernet100[:1636]

	anthRaw := []byte(fmt.Sprintf(`{
		"system": "You are an expert software engineer.",
		"tools": [
			{"name": "read", "description": "Read file contents", "input_schema": {"type": "object", "properties": {"path": {"type": "string"}}}}
		],
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "Inspect this screenshot and document."},
				{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": %q}},
				{"type": "document", "title": "Notes", "source": {"type": "text", "media_type": "text/plain", "data": "Important design details."}}
			]},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "Checking layout and structure."},
				{"type": "redacted_thinking", "data": %q},
				{"type": "tool_use", "id": "tu1", "name": "read", "input": {"path": "main.go"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "tu1", "content": [
					{"type": "text", "text": "package main"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/webp", "data": %q}}
				]}
			]}
		]
	}`, pngB64, fernet100, webpB64))

	chatRaw := []byte(fmt.Sprintf(`{
		"system": "You are a helpful coding assistant.",
		"tools": [
			{"type": "function", "function": {"name": "search", "description": "Search code", "parameters": {"type": "object", "properties": {"q": {"type": "string"}}}}}
		],
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "Look at this BMP"},
				{"type": "image_url", "image_url": {"url": "data:image/bmp;base64,%s"}}
			]},
			{"role": "assistant", "reasoning_content": "Examining image", "refusal": "", "content": "Found it.", "tool_calls": [
				{"id": "c1", "type": "function", "function": {"name": "search", "arguments": "{\"q\":\"btdby4\"}"}}
			]},
			{"role": "tool", "tool_call_id": "c1", "content": [
				{"type": "text", "text": "matched 3 files"},
				{"type": "image_url", "image_url": {"url": "data:image/png;base64,%s"}}
			]}
		]
	}`, bmpB64, pngB64))

	respRaw := []byte(fmt.Sprintf(`{
		"instructions": "Be concise and accurate.",
		"tools": [
			{"type": "function", "name": "lookup", "description": "Lookup symbol", "parameters": {"type": "object"}}
		],
		"input": [
			{"role": "user", "content": [
				{"type": "input_text", "text": "Analyze this WebP"},
				{"type": "input_image", "image_url": "data:image/webp;base64,%s"}
			]},
			{"type": "reasoning", "summary": [{"type": "summary_text", "text": "Thinking through options"}], "encrypted_content": %q},
			{"type": "message", "role": "assistant", "content": "Here is the summary."},
			{"type": "function_call", "name": "lookup", "arguments": "{\"name\":\"FastCount\"}"},
			{"type": "function_call_output", "call_id": "fc1", "output": [
				{"type": "input_text", "text": "found in codec/fast.go"},
				{"type": "input_image", "image_url": {"url": "data:image/png;base64,%s"}}
			]}
		]
	}`, webpB64, fernet100, pngB64))

	type parityVector struct {
		TextHello      int              `json:"text_hello"`
		TextUnicode    int              `json:"text_unicode"`
		ThinkFernet    int              `json:"think_fernet"`
		ImgPNG         int              `json:"img_png"`
		ImgWebP        int              `json:"img_webp"`
		ImgBMP         int              `json:"img_bmp"`
		AnthDefault    btdby4.Breakdown `json:"anth_default"`
		AnthTight      btdby4.Breakdown `json:"anth_tight"`
		AnthNoImg      btdby4.Breakdown `json:"anth_no_img"`
		ChatDefault    btdby4.Breakdown `json:"chat_default"`
		ChatTight      btdby4.Breakdown `json:"chat_tight"`
		ChatNoImg      btdby4.Breakdown `json:"chat_no_img"`
		RespDefault    btdby4.Breakdown `json:"resp_default"`
		RespTight      btdby4.Breakdown `json:"resp_tight"`
		RespNoImg      btdby4.Breakdown `json:"resp_no_img"`
		KvAnthTurn1    btdby4.KvResult  `json:"kv_anth_turn1"`
		KvAnthTurn2    btdby4.KvResult  `json:"kv_anth_turn2"`
		KvChatTurn1    btdby4.KvResult  `json:"kv_chat_turn1"`
		KvChatTurn2    btdby4.KvResult  `json:"kv_chat_turn2"`
	}

	anthTurn1 := []byte(`{"system":"sys","tools":[{"name":"t1","description":"d1"}],"messages":[{"role":"user","content":"hello"}]}`)
	anthTurn2 := []byte(`{"system":"sys","tools":[{"name":"t1","description":"d1"}],"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"next"}]}`)
	chatTurn1 := []byte(`{"system":"sys","tools":[{"type":"function","function":{"name":"t1","description":"d1"}}],"messages":[{"role":"user","content":"hello"}]}`)
	chatTurn2 := []byte(`{"system":"sys","tools":[{"type":"function","function":{"name":"t1","description":"d1"}}],"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"next"}]}`)

	var goVec parityVector
	goVec.TextHello, _ = btdby4.CountText("We know what we are, but know not what we may be.")
	goVec.TextUnicode, _ = btdby4.CountText("こんにちは世界 🚀 São Paulo 123456")
	goVec.ThinkFernet = btdby4.EstimateThinkingTokens(fernet100)
	goVec.ImgPNG = btdby4.CountImageBase64(pngB64)
	goVec.ImgWebP = btdby4.CountImageBase64(webpB64)
	goVec.ImgBMP = btdby4.CountImageBase64(bmpB64)
	goVec.AnthDefault, _ = btdby4.CountAnthropicRequestJSON(anthRaw, btdby4.Options{})
	goVec.AnthTight, _ = btdby4.CountAnthropicRequestJSON(anthRaw, btdby4.Options{Tight: true})
	goVec.AnthNoImg, _ = btdby4.CountAnthropicRequestJSON(anthRaw, btdby4.Options{IgnoreImages: true})
	goVec.ChatDefault, _ = btdby4.CountChatRequestJSON(chatRaw, btdby4.Options{})
	goVec.ChatTight, _ = btdby4.CountChatRequestJSON(chatRaw, btdby4.Options{Tight: true})
	goVec.ChatNoImg, _ = btdby4.CountChatRequestJSON(chatRaw, btdby4.Options{IgnoreImages: true})
	goVec.RespDefault, _ = btdby4.CountResponsesRequestJSON(respRaw, btdby4.Options{})
	goVec.RespTight, _ = btdby4.CountResponsesRequestJSON(respRaw, btdby4.Options{Tight: true})
	goVec.RespNoImg, _ = btdby4.CountResponsesRequestJSON(respRaw, btdby4.Options{IgnoreImages: true})

	btdby4.KvClear("parity-ns")
	goVec.KvAnthTurn1, _ = btdby4.KvLookup(anthTurn1, "anthropic", "parity-ns", btdby4.Options{})
	goVec.KvAnthTurn2, _ = btdby4.KvLookup(anthTurn2, "anthropic", "parity-ns", btdby4.Options{})
	goVec.KvChatTurn1, _ = btdby4.KvLookup(chatTurn1, "chat", "parity-ns", btdby4.Options{})
	goVec.KvChatTurn2, _ = btdby4.KvLookup(chatTurn2, "chat", "parity-ns", btdby4.Options{})

	inputPayload, err := json.Marshal(map[string]string{
		"png":        pngB64,
		"webp":       webpB64,
		"bmp":        bmpB64,
		"fernet":     fernet100,
		"anth":       string(anthRaw),
		"chat":       string(chatRaw),
		"resp":       string(respRaw),
		"anth_turn1": string(anthTurn1),
		"anth_turn2": string(anthTurn2),
		"chat_turn1": string(chatTurn1),
		"chat_turn2": string(chatTurn2),
	})
	if err != nil {
		t.Fatal(err)
	}

	script := `
import initBTDby4 from "./index.js";
const fs = await import("node:fs");
const inp = JSON.parse(fs.readFileSync(0, "utf8"));
const b = await initBTDby4();
b.kvClear("parity-ns");
const out = {
  text_hello: b.countText("We know what we are, but know not what we may be."),
  text_unicode: b.countText("こんにちは世界 🚀 São Paulo 123456"),
  think_fernet: b.estimateThinkingTokens(inp.fernet),
  img_png: b.countImageBase64(inp.png),
  img_webp: b.countImageBase64(inp.webp),
  img_bmp: b.countImageBase64(inp.bmp),
  anth_default: b.countAnthropicRequest(inp.anth),
  anth_tight: b.countAnthropicRequest(inp.anth, { tight: true }),
  anth_no_img: b.countAnthropicRequest(inp.anth, { ignoreImages: true }),
  chat_default: b.countChatRequest(inp.chat),
  chat_tight: b.countChatRequest(inp.chat, { tight: true }),
  chat_no_img: b.countChatRequest(inp.chat, { ignoreImages: true }),
  resp_default: b.countResponsesRequest(inp.resp),
  resp_tight: b.countResponsesRequest(inp.resp, { tight: true }),
  resp_no_img: b.countResponsesRequest(inp.resp, { ignoreImages: true }),
  kv_anth_turn1: b.kvCache(inp.anth_turn1, "anthropic", "parity-ns"),
  kv_anth_turn2: b.kvCache(inp.anth_turn2, "anthropic", "parity-ns"),
  kv_chat_turn1: b.kvCache(inp.chat_turn1, "chat", "parity-ns"),
  kv_chat_turn2: b.kvCache(inp.chat_turn2, "chat", "parity-ns"),
};
process.stdout.write(JSON.stringify(out));
`
	cmd := exec.Command(runtimeBin, append(runtimeArgs, script)...)
	cmd.Dir = wasmDir
	cmd.Stdin = bytes.NewReader(inputPayload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("WASM parity runner failed (%v): stderr=%s", err, stderr.String())
	}

	var wasmVec parityVector
	if err := json.Unmarshal(stdout.Bytes(), &wasmVec); err != nil {
		t.Fatalf("failed to parse WASM parity JSON: %v\nstdout=%s", err, stdout.String())
	}

	if !reflect.DeepEqual(goVec, wasmVec) {
		gJSON, _ := json.MarshalIndent(goVec, "", "  ")
		wJSON, _ := json.MarshalIndent(wasmVec, "", "  ")
		t.Fatalf("Go vs WASM parity mismatch!\n=== Go ===\n%s\n=== WASM ===\n%s", gJSON, wJSON)
	}
}
