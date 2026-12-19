package btdby4_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/italoalmeida0/btdby4"
)

func encodeTestPNG(t *testing.T, w, h int, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: seed + byte(x), G: seed + byte(y), B: seed ^ byte(x+y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodeTestJPEGWithLargeEXIF(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Inject a 4KB APP1 (EXIF-like) marker right after SOI (0xFF 0xD8) so SOF
	// lies well past the first 176 base64 chars.
	exifPayload := bytes.Repeat([]byte("EXIF"), 1024)
	segLen := len(exifPayload) + 2
	var out bytes.Buffer
	out.Write(raw[:2])
	out.Write([]byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen & 0xFF)})
	out.Write(exifPayload)
	out.Write(raw[2:])
	return out.Bytes()
}

func encodeTestGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeWebPVP8Lossy(w, h int) []byte {
	b := make([]byte, 30)
	copy(b[0:4], "RIFF")
	binary.LittleEndian.PutUint32(b[4:8], 22)
	copy(b[8:12], "WEBP")
	copy(b[12:16], "VP8 ")
	binary.LittleEndian.PutUint32(b[16:20], 10)
	b[20] = 0x00 // keyframe bit 0 == 0
	b[23], b[24], b[25] = 0x9d, 0x01, 0x2a
	binary.LittleEndian.PutUint16(b[26:28], uint16(w))
	binary.LittleEndian.PutUint16(b[28:30], uint16(h))
	return b
}

func makeWebPVP8LLossless(w, h int) []byte {
	b := make([]byte, 25)
	copy(b[0:4], "RIFF")
	binary.LittleEndian.PutUint32(b[4:8], 17)
	copy(b[8:12], "WEBP")
	copy(b[12:16], "VP8L")
	binary.LittleEndian.PutUint32(b[16:20], 5)
	b[20] = 0x2f
	bits := uint32(w-1) | (uint32(h-1) << 14)
	binary.LittleEndian.PutUint32(b[21:25], bits)
	return b
}

func makeWebPVP8XExtended(w, h int) []byte {
	b := make([]byte, 30)
	copy(b[0:4], "RIFF")
	binary.LittleEndian.PutUint32(b[4:8], 22)
	copy(b[8:12], "WEBP")
	copy(b[12:16], "VP8X")
	binary.LittleEndian.PutUint32(b[16:20], 10)
	wm1 := uint32(w - 1)
	hm1 := uint32(h - 1)
	b[24], b[25], b[26] = byte(wm1), byte(wm1>>8), byte(wm1>>16)
	b[27], b[28], b[29] = byte(hm1), byte(hm1>>8), byte(hm1>>16)
	return b
}

func makeBMPInfo(w, h int32) []byte {
	b := make([]byte, 54)
	b[0], b[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(b[14:18], 40)
	binary.LittleEndian.PutUint32(b[18:22], uint32(w))
	binary.LittleEndian.PutUint32(b[22:26], uint32(h))
	return b
}

func makeBMPCore(w, h uint16) []byte {
	b := make([]byte, 26)
	b[0], b[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(b[14:18], 12)
	binary.LittleEndian.PutUint16(b[18:20], w)
	binary.LittleEndian.PutUint16(b[20:22], h)
	return b
}

func TestImageFormatsAndBase64Variants(t *testing.T) {
	pngBytes := encodeTestPNG(t, 640, 480, 1)
	jpgBytes := encodeTestJPEGWithLargeEXIF(t, 800, 600)
	gifBytes := encodeTestGIF(t, 320, 240)
	vp8Bytes := makeWebPVP8Lossy(1280, 720)
	vp8lBytes := makeWebPVP8LLossless(1024, 768)
	vp8xBytes := makeWebPVP8XExtended(1920, 1080)
	bmpPos := makeBMPInfo(500, 400)
	bmpTopDown := makeBMPInfo(500, -400)
	bmpCore := makeBMPCore(256, 128)

	cases := []struct {
		name string
		raw  []byte
		w, h int
	}{
		{"png", pngBytes, 640, 480},
		{"jpeg_exif_4kb", jpgBytes, 800, 600},
		{"gif", gifBytes, 320, 240},
		{"webp_vp8", vp8Bytes, 1280, 720},
		{"webp_vp8l", vp8lBytes, 1024, 768},
		{"webp_vp8x", vp8xBytes, 1920, 1080},
		{"bmp_info", bmpPos, 500, 400},
		{"bmp_topdown", bmpTopDown, 500, 400},
		{"bmp_core", bmpCore, 256, 128},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := btdby4.CountImageSize(tc.w, tc.h)
			if want <= 0 {
				t.Fatalf("invalid want %d", want)
			}
			if got := btdby4.CountImageBytes(tc.raw); got != want {
				t.Errorf("CountImageBytes = %d, want %d", got, want)
			}
			std := base64.StdEncoding.EncodeToString(tc.raw)
			if got := btdby4.CountImageBase64(std); got != want {
				t.Errorf("CountImageBase64(std) = %d, want %d", got, want)
			}
			if got := btdby4.CountImageBase64("data:image/test;base64," + std); got != want {
				t.Errorf("CountImageBase64(data-uri) = %d, want %d", got, want)
			}
			unpadded := base64.RawStdEncoding.EncodeToString(tc.raw)
			if got := btdby4.CountImageBase64(unpadded); got != want {
				t.Errorf("CountImageBase64(unpadded) = %d, want %d", got, want)
			}
			urlSafe := base64.RawURLEncoding.EncodeToString(tc.raw)
			if got := btdby4.CountImageBase64(urlSafe); got != want {
				t.Errorf("CountImageBase64(url-safe) = %d, want %d", got, want)
			}
			wrapped := " \n " + std[:16] + "\r\n" + std[16:] + " \t"
			if got := btdby4.CountImageBase64(wrapped); got != want {
				t.Errorf("CountImageBase64(wrapped) = %d, want %d", got, want)
			}
		})
	}

	// Corrupt VP8X / PNG / BMP headers must return 0 instead of mis-parsing garbage dimensions.
	corruptVP8X := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X-corrupt"), make([]byte, 64)...)
	if got := btdby4.CountImageBytes(corruptVP8X); got != 0 {
		t.Errorf("CountImageBytes(corruptVP8X) = %d, want 0", got)
	}
	corruptVP8XReserved := makeWebPVP8XExtended(640, 480)
	corruptVP8XReserved[21] = 0x55
	if got := btdby4.CountImageBytes(corruptVP8XReserved); got != 0 {
		t.Errorf("CountImageBytes(corruptVP8XReserved) = %d, want 0", got)
	}
	corruptBMP := makeBMPInfo(500, 400)
	binary.LittleEndian.PutUint32(corruptBMP[14:18], 99999)
	if got := btdby4.CountImageBytes(corruptBMP); got != 0 {
		t.Errorf("CountImageBytes(corruptBMP) = %d, want 0", got)
	}
}

func TestCountImageSizeExtremeDimensions(t *testing.T) {
	if got := btdby4.CountImageSize(0, 0); got != 0 {
		t.Errorf("0x0 = %d, want 0", got)
	}
	if got := btdby4.CountImageSize(-100, 100); got != 0 {
		t.Errorf("-100x100 = %d, want 0", got)
	}
	if got := btdby4.CountImageSize(1, 1); got != 1 {
		t.Errorf("1x1 = %d, want 1", got)
	}
	if got := btdby4.CountImageSize(1568, 1); got != 56 {
		t.Errorf("1568x1 = %d, want 56", got)
	}
	if got := btdby4.CountImageSize(1569, 1); got != 56 {
		t.Errorf("1569x1 = %d, want 56", got)
	}
	if got := btdby4.CountImageSize(1_000_000_000, 1); got != 56 {
		t.Errorf("1e9x1 = %d, want 56", got)
	}
	if got := btdby4.CountImageSize(math.MaxInt32, math.MaxInt32); got <= 0 || got > 1568 {
		t.Errorf("MaxInt32 square = %d, want in (0, 1568]", got)
	}
}

func TestBreakdownSinglePassImageHelpers(t *testing.T) {
	pngB64 := base64.StdEncoding.EncodeToString(encodeTestPNG(t, 640, 480, 7))
	webpB64 := base64.StdEncoding.EncodeToString(makeWebPVP8LLossless(300, 200))

	anthReq := btdby4.AnthropicRequest{
		System: "You are helpful.",
		Tools: []btdby4.AnthropicTool{
			{Name: "inspect", Description: "Inspect image", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		Messages: []btdby4.AnthropicMessage{
			{Role: "user", Content: "no image here"},
			{Role: "user", Content: []any{
				map[string]any{"type": "text", "text": "describe"},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": pngB64}},
			}},
			{Role: "user", Content: []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": []any{
					map[string]any{"type": "text", "text": "shot"},
					map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/webp", "data": webpB64}},
				}},
			}},
		},
	}

	for _, tight := range []bool{false, true} {
		bd, err := btdby4.CountAnthropicRequest(anthReq, btdby4.Options{Tight: tight})
		if err != nil {
			t.Fatal(err)
		}
		noImg, err := btdby4.CountAnthropicRequest(anthReq, btdby4.Options{Tight: tight, IgnoreImages: true})
		if err != nil {
			t.Fatal(err)
		}
		if bd.TotalWithoutImages() != noImg.Total {
			t.Fatalf("tight=%v: TotalWithoutImages()=%d != IgnoreImages Total=%d", tight, bd.TotalWithoutImages(), noImg.Total)
		}
		if bd.ImageTotal() != bd.Total-noImg.Total {
			t.Fatalf("tight=%v: ImageTotal()=%d != diff=%d", tight, bd.ImageTotal(), bd.Total-noImg.Total)
		}
		if len(bd.ByMessageImages) != 3 {
			t.Fatalf("ByMessageImages len = %d, want 3", len(bd.ByMessageImages))
		}
		if bd.ByMessageImages[0] != 0 || bd.ByMessageImages[1] != btdby4.CountImageSize(640, 480) || bd.ByMessageImages[2] != btdby4.CountImageSize(300, 200) {
			t.Fatalf("unexpected ByMessageImages: %v", bd.ByMessageImages)
		}
		if noImg.ImageCount != 0 || noImg.Images != 0 || noImg.ImageMargin != 0 || noImg.ByMessageImages != nil {
			t.Fatalf("IgnoreImages breakdown should zero image fields: %+v", noImg)
		}
	}

	// Verify RawMessage fast path equals unmarshaled map[string]any, and []byte image data matches base64.
	pngRaw := encodeTestPNG(t, 640, 480, 7)
	anthRawBytes := btdby4.AnthropicRequest{
		Tools: []btdby4.AnthropicTool{
			{Name: "t", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`)},
		},
		Messages: []btdby4.AnthropicMessage{
			{Role: "assistant", Content: []any{
				map[string]any{"type": "tool_use", "name": "t", "input": json.RawMessage(`{"x":"hello"}`)},
			}},
			{Role: "user", Content: []any{
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": pngRaw}},
			}},
		},
	}
	anthMap := btdby4.AnthropicRequest{
		Tools: []btdby4.AnthropicTool{
			{Name: "t", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string"}}}},
		},
		Messages: []btdby4.AnthropicMessage{
			{Role: "assistant", Content: []any{
				map[string]any{"type": "tool_use", "name": "t", "input": map[string]any{"x": "hello"}},
			}},
			{Role: "user", Content: []any{
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": pngB64}},
			}},
		},
	}
	b1, _ := btdby4.CountAnthropicRequest(anthRawBytes, btdby4.Options{})
	b2, _ := btdby4.CountAnthropicRequest(anthMap, btdby4.Options{})
	if b1.Total != b2.Total || b1.Images != b2.Images || b1.Tools != b2.Tools {
		t.Fatalf("RawMessage/[]byte fast path mismatch: %+v vs %+v", b1, b2)
	}
}

func TestResponsesEasyInputMessageAndMultimodalOutput(t *testing.T) {
	pngB64 := base64.StdEncoding.EncodeToString(encodeTestPNG(t, 1280, 720, 3))
	dataURL := "data:image/png;base64," + pngB64
	wantImg := btdby4.CountImageSize(1280, 720)
	wantTxt, _ := btdby4.CountText("Transcribe this screenshot")

	// EasyInputMessage WITHOUT "type": "message" + image_url string.
	raw := []byte(fmt.Sprintf(`{
		"instructions": "Be concise.",
		"input": [
			{
				"role": "user",
				"content": [
					{"type": "input_text", "text": "Transcribe this screenshot"},
					{"type": "input_image", "image_url": %q}
				]
			},
			{
				"type": "message",
				"role": "assistant",
				"content": "Done."
			},
			{
				"role": "user",
				"content": "Follow up string"
			},
			{
				"type": "function_call_output",
				"call_id": "c1",
				"output": [
					{"type": "input_text", "text": "tool result"},
					{"type": "input_image", "image_url": {"url": %q}}
				]
			}
		]
	}`, dataURL, dataURL))

	bd, err := btdby4.CountResponsesRequestJSON(raw, btdby4.Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if bd.ImageCount != 2 {
		t.Fatalf("expected ImageCount=2 (EasyInputMessage + function_call_output), got %d (bd=%+v)", bd.ImageCount, bd)
	}
	if bd.Images != 2*wantImg {
		t.Fatalf("expected Images=%d, got %d", 2*wantImg, bd.Images)
	}
	if bd.ByMessage[0] != wantTxt+wantImg {
		t.Fatalf("EasyInputMessage ByMessage[0]=%d, want %d (must not tokenize base64 as text!)", bd.ByMessage[0], wantTxt+wantImg)
	}
	doneTok, _ := btdby4.CountText("Done.")
	if bd.ByMessage[1] != doneTok {
		t.Fatalf("string content message ByMessage[1]=%d, want %d", bd.ByMessage[1], doneTok)
	}
	followTok, _ := btdby4.CountText("Follow up string")
	if bd.ByMessage[2] != followTok {
		t.Fatalf("EasyInputMessage string ByMessage[2]=%d, want %d", bd.ByMessage[2], followTok)
	}
	// Verify KV path matches CountResponsesRequestJSON identically.
	btdby4.KvClear("resp-parity")
	kv, err := btdby4.KvLookup(raw, "responses", "resp-parity", btdby4.Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(kv.Breakdown, bd) {
		t.Fatalf("KV Breakdown != CountResponsesRequestJSON:\nkv=%+v\nbd=%+v", kv.Breakdown, bd)
	}
}

func TestDocumentAndChatMultimodalAndReasoningFields(t *testing.T) {
	// 200KB base64 PDF should NOT blow up to 150K+ fake BPE tokens.
	fakePDFRaw := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte{0xab, 0xcd, 0xef, 0x12}, 50_000)...)
	pdfB64 := base64.StdEncoding.EncodeToString(fakePDFRaw)
	txtB64 := base64.StdEncoding.EncodeToString([]byte("hello world from plain text document"))
	wantPlainDoc, _ := btdby4.CountText("hello world from plain text document")

	anthRaw := []byte(fmt.Sprintf(`{
		"messages": [
			{"role": "user", "content": [
				{"type": "document", "title": "Spec", "source": {"type": "base64", "media_type": "application/pdf", "data": %q}},
				{"type": "document", "source": {"type": "base64", "media_type": "text/plain", "data": %q}},
				{"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "inline doc"}}
			]}
		]
	}`, pdfB64, txtB64))
	anthBD, err := btdby4.CountAnthropicRequestJSON(anthRaw, btdby4.Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if anthBD.Total < wantPlainDoc+100 || anthBD.Total > 5000 {
		t.Fatalf("expected realistic PDF+text document token count, got %d", anthBD.Total)
	}
	btdby4.KvClear("doc-parity")
	anthKV, err := btdby4.KvLookup(anthRaw, "anthropic", "doc-parity", btdby4.Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(anthKV.Breakdown, anthBD) {
		t.Fatalf("Anthropic doc KV mismatch: %+v vs %+v", anthKV.Breakdown, anthBD)
	}

	// OpenAI Chat: reasoning_content, refusal, multimodal tool message, file, audio.
	pngB64 := base64.StdEncoding.EncodeToString(encodeTestPNG(t, 200, 100, 9))
	audioB64 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x55}, 32_000))
	chatRaw := []byte(fmt.Sprintf(`{
		"messages": [
			{"role": "assistant", "reasoning_content": "step by step thought", "refusal": "cannot comply", "content": "answer"},
			{"role": "tool", "tool_call_id": "call_1", "content": [
				{"type": "text", "text": "captured screen"},
				{"type": "image_url", "image_url": {"url": "data:image/png;base64,%s"}}
			]},
			{"role": "user", "content": [
				{"type": "file", "file": {"filename": "report.pdf", "file_data": "data:application/pdf;base64,%s"}},
				{"type": "input_audio", "input_audio": {"data": %q, "format": "mp3"}}
			]}
		]
	}`, pngB64, pdfB64, audioB64))
	chatBD, err := btdby4.CountChatRequestJSON(chatRaw, btdby4.Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if chatBD.ImageCount != 1 || chatBD.Images != btdby4.CountImageSize(200, 100) {
		t.Fatalf("multimodal chat tool image failed: %+v", chatBD)
	}
	if chatBD.Total > 5000 {
		t.Fatalf("file/audio base64 should not blow up BPE: got %d", chatBD.Total)
	}
	rTok, _ := btdby4.CountText("step by step thought")
	refTok, _ := btdby4.CountText("cannot comply")
	ansTok, _ := btdby4.CountText("answer")
	if chatBD.ByMessage[0] != rTok+refTok+ansTok {
		t.Fatalf("chat reasoning_content+refusal ByMessage[0]=%d, want %d", chatBD.ByMessage[0], rTok+refTok+ansTok)
	}
	chatKV, err := btdby4.KvLookup(chatRaw, "chat", "chat-parity", btdby4.Options{Tight: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(chatKV.Breakdown, chatBD) {
		t.Fatalf("Chat KV mismatch: %+v vs %+v", chatKV.Breakdown, chatBD)
	}
}

func TestParallelMatchesKVAcrossAllProtocols(t *testing.T) {
	pngB64 := base64.StdEncoding.EncodeToString(encodeTestPNG(t, 128, 128, 2))
	dataURL := "data:image/png;base64," + pngB64

	// 40 messages (>32 parallel threshold) across all 3 protocols.
	var anthMsgs []btdby4.AnthropicMessage
	var chatMsgs []btdby4.ChatMessage
	var respItems []any
	for i := 0; i < 40; i++ {
		if i%10 == 0 {
			anthMsgs = append(anthMsgs, btdby4.AnthropicMessage{Role: "user", Content: []any{
				map[string]any{"type": "text", "text": fmt.Sprintf("msg %d", i)},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": pngB64}},
			}})
			chatMsgs = append(chatMsgs, btdby4.ChatMessage{Role: "user", Content: []any{
				map[string]any{"type": "text", "text": fmt.Sprintf("msg %d", i)},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
			}})
			respItems = append(respItems, map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "input_text", "text": fmt.Sprintf("msg %d", i)},
				map[string]any{"type": "input_image", "image_url": dataURL},
			}})
		} else {
			txt := fmt.Sprintf("Turn %d message text for parallel verification.", i)
			anthMsgs = append(anthMsgs, btdby4.AnthropicMessage{Role: "user", Content: txt})
			chatMsgs = append(chatMsgs, btdby4.ChatMessage{Role: "user", Content: txt})
			respItems = append(respItems, map[string]any{"role": "user", "content": txt})
		}
	}

	ar := btdby4.AnthropicRequest{System: "sys", Messages: anthMsgs}
	arRaw, _ := json.Marshal(ar)
	aPar, _ := btdby4.CountAnthropicRequest(ar, btdby4.Options{})
	aKV, _ := btdby4.KvLookup(arRaw, "anthropic", "par-a", btdby4.Options{})
	if !reflect.DeepEqual(aPar, aKV.Breakdown) {
		t.Fatalf("Anthropic parallel != KV:\npar=%+v\nkv=%+v", aPar, aKV.Breakdown)
	}

	cr := btdby4.ChatRequest{System: "sys", Messages: chatMsgs}
	crRaw, _ := json.Marshal(cr)
	cPar, _ := btdby4.CountChatRequest(cr, btdby4.Options{})
	cKV, _ := btdby4.KvLookup(crRaw, "chat", "par-c", btdby4.Options{})
	if !reflect.DeepEqual(cPar, cKV.Breakdown) {
		t.Fatalf("Chat parallel != KV:\npar=%+v\nkv=%+v", cPar, cKV.Breakdown)
	}

	rr := btdby4.ResponsesRequest{Instructions: "sys", Input: respItems}
	rrRaw, _ := json.Marshal(rr)
	rPar, _ := btdby4.CountResponsesRequest(rr, btdby4.Options{})
	rKV, _ := btdby4.KvLookup(rrRaw, "responses", "par-r", btdby4.Options{})
	if !reflect.DeepEqual(rPar, rKV.Breakdown) {
		t.Fatalf("Responses parallel != KV:\npar=%+v\nkv=%+v", rPar, rKV.Breakdown)
	}
}

func TestConcurrencyStress(t *testing.T) {
	btdby4.KvInit(600, 16)
	defer btdby4.KvInit(0, 0)

	pngB64 := base64.StdEncoding.EncodeToString(encodeTestPNG(t, 64, 64, 5))
	chatRaw := []byte(fmt.Sprintf(`{"system":"sys","messages":[{"role":"user","content":"hello concurrent world %s"}]}`, strings.Repeat("abc ", 20)))

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ns := fmt.Sprintf("tenant\x00%d", id%3)
			for i := 0; i < 60; i++ {
				if i%15 == 0 {
					btdby4.KvSetSeparateProtocol(i%30 == 0)
				}
				if _, err := btdby4.KvLookup(chatRaw, "openai", ns, btdby4.Options{Tight: true}); err != nil {
					t.Errorf("KvLookup err: %v", err)
				}
				if i%10 == 0 {
					_ = btdby4.KvStatsSnapshot()
					_ = btdby4.KvConfigSnapshot()
				}
				if i%25 == 0 {
					btdby4.KvClearProtocol("chat", ns)
				}
				_, _ = btdby4.CountText(fmt.Sprintf("concurrent-%d-%d: %s", id, i, strings.Repeat("token ", 20)))
				_ = btdby4.CountImageBase64(pngB64)
			}
		}(g)
	}
	wg.Wait()
	btdby4.KvSetSeparateProtocol(true)
}
