//go:build js && wasm

package main

import (
	"fmt"
	"math"
	"syscall/js"

	json "github.com/goccy/go-json"

	"github.com/italoalmeida0/btdby4"
)

const maxWasmImageBytes = 256 * 1024 * 1024

func jsonErr(msg string) string {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return string(b)
}

// safeFunc wraps a js.Func callback with panic recovery so malformed JS inputs
// can never terminate the long-lived Go WebAssembly runtime.
func safeFunc(fallback any, fn func(this js.Value, args []js.Value) any) js.Func {
	return js.FuncOf(func(this js.Value, args []js.Value) (ret any) {
		defer func() {
			if r := recover(); r != nil {
				if fb, ok := fallback.(string); ok && len(fb) > 0 && fb[0] == '{' {
					ret = jsonErr(fmt.Sprintf("internal error: %v", r))
				} else {
					ret = fallback
				}
			}
		}()
		return fn(this, args)
	})
}

func argString(args []js.Value, idx int) (string, bool) {
	if idx >= len(args) {
		return "", false
	}
	v := args[idx]
	if v.Type() != js.TypeString {
		return "", false
	}
	return v.String(), true
}

func argBool(args []js.Value, idx int, def bool) bool {
	if idx >= len(args) {
		return def
	}
	v := args[idx]
	if v.IsNull() || v.IsUndefined() {
		return def
	}
	return v.Truthy()
}

func argInt(args []js.Value, idx int, def int) int {
	if idx >= len(args) {
		return def
	}
	v := args[idx]
	if v.Type() != js.TypeNumber {
		return def
	}
	f := v.Float()
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return def
	}
	if f > float64(math.MaxInt32) {
		return math.MaxInt32
	}
	if f < float64(math.MinInt32) {
		return math.MinInt32
	}
	return int(f)
}

func argOptions(args []js.Value, tightIdx, ignoreIdx int) btdby4.Options {
	return btdby4.Options{
		Tight:        argBool(args, tightIdx, false),
		IgnoreImages: argBool(args, ignoreIdx, false),
	}
}

func countText(this js.Value, args []js.Value) any {
	str, ok := argString(args, 0)
	if !ok {
		return 0
	}
	n, _ := btdby4.CountText(str)
	return n
}

func estimateThinkingTokens(this js.Value, args []js.Value) any {
	str, ok := argString(args, 0)
	if !ok {
		return 0
	}
	return btdby4.EstimateThinkingTokens(str)
}

func countImageSize(this js.Value, args []js.Value) any {
	if len(args) < 2 {
		return 0
	}
	w := argInt(args, 0, 0)
	h := argInt(args, 1, 0)
	return btdby4.CountImageSize(w, h)
}

func countImageBase64(this js.Value, args []js.Value) any {
	str, ok := argString(args, 0)
	if !ok {
		return 0
	}
	return btdby4.CountImageBase64(str)
}

func countImageBytes(this js.Value, args []js.Value) any {
	if len(args) == 0 || args[0].Type() != js.TypeObject || args[0].IsNull() {
		return 0
	}
	src := args[0]
	bl := src.Get("byteLength")
	if bl.Type() != js.TypeNumber {
		return 0
	}
	length := int(bl.Float())
	if length <= 0 || length > maxWasmImageBytes {
		return 0
	}
	buf := make([]byte, length)
	copied := js.CopyBytesToGo(buf, src)
	if copied <= 0 {
		return 0
	}
	return btdby4.CountImageBytes(buf[:copied])
}

// --- OpenAI Chat ---

func countChatRequestJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountChatRequestJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countChatTotalQuick(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return -1
	}
	b, err := btdby4.CountChatRequestJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return -1
	}
	return b.Total
}

func countChatMessageJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountChatMessageJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countChatPartJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountChatPartJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countChatToolJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return -1
	}
	n, err := btdby4.CountChatToolJSON([]byte(jsonStr))
	if err != nil {
		return -1
	}
	return n
}

// --- Anthropic Messages ---

func countAnthropicRequestJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountAnthropicRequestJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countAnthropicTotalQuick(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return -1
	}
	b, err := btdby4.CountAnthropicRequestJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return -1
	}
	return b.Total
}

func countAnthropicMessageJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountAnthropicMessageJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countAnthropicBlockJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountAnthropicBlockJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countAnthropicToolJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return -1
	}
	n, err := btdby4.CountAnthropicToolJSON([]byte(jsonStr))
	if err != nil {
		return -1
	}
	return n
}

// --- OpenAI Responses API ---

func countResponsesRequestJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountResponsesRequestJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countResponsesTotalQuick(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return -1
	}
	b, err := btdby4.CountResponsesRequestJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return -1
	}
	return b.Total
}

func countResponsesItemJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountResponsesItemJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countResponsesPartJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return jsonErr("missing json payload")
	}
	b, err := btdby4.CountResponsesPartJSON([]byte(jsonStr), argOptions(args, 1, 2))
	if err != nil {
		return jsonErr(err.Error())
	}
	res, _ := json.Marshal(b)
	return string(res)
}

func countResponsesToolJSON(this js.Value, args []js.Value) any {
	jsonStr, ok := argString(args, 0)
	if !ok {
		return -1
	}
	n, err := btdby4.CountResponsesToolJSON([]byte(jsonStr))
	if err != nil {
		return -1
	}
	return n
}

// --- KV-Cache provider (prefix simulation) ---

func kvCacheJSON(this js.Value, args []js.Value) any {
	jsonStr, ok0 := argString(args, 0)
	protocol, ok1 := argString(args, 1)
	namespace, ok2 := argString(args, 2)
	if !ok0 || !ok1 || !ok2 {
		return jsonErr("missing json payload, protocol and namespace")
	}
	res, err := btdby4.KvLookup([]byte(jsonStr), protocol, namespace, argOptions(args, 3, 4))
	if err != nil {
		return jsonErr(err.Error())
	}
	out, _ := json.Marshal(res)
	return string(out)
}

func kvStatsJSON(this js.Value, args []js.Value) any {
	res, _ := json.Marshal(btdby4.KvStatsSnapshot())
	return string(res)
}

func kvConfigJSON(this js.Value, args []js.Value) any {
	res, _ := json.Marshal(btdby4.KvConfigSnapshot())
	return string(res)
}

// kvInit(ttlSeconds, maxMB, separateProtocol?). Defaults 600s / 400MB / true.
// Clears existing entries. Returns the effective config as JSON.
func kvInit(this js.Value, args []js.Value) any {
	ttl := int64(argInt(args, 0, 0))
	mb := int64(argInt(args, 1, 0))
	separate := argBool(args, 2, true)
	btdby4.KvInit(ttl, mb)
	btdby4.KvSetSeparateProtocol(separate)
	res, _ := json.Marshal(btdby4.KvConfigSnapshot())
	return string(res)
}

func kvClear(this js.Value, args []js.Value) any {
	ns, _ := argString(args, 0)
	btdby4.KvClear(ns)
	return true
}

func kvClearProtocol(this js.Value, args []js.Value) any {
	protocol, ok0 := argString(args, 0)
	ns, ok1 := argString(args, 1)
	if !ok0 || !ok1 {
		return false
	}
	btdby4.KvClearProtocol(protocol, ns)
	return true
}

func main() {
	obj := js.Global().Get("Object").New()
	obj.Set("countText", safeFunc(0, countText))
	obj.Set("estimateThinkingTokens", safeFunc(0, estimateThinkingTokens))
	obj.Set("countImageSize", safeFunc(0, countImageSize))
	obj.Set("countImageBase64", safeFunc(0, countImageBase64))
	obj.Set("countImageBytes", safeFunc(0, countImageBytes))

	obj.Set("countChatRequestJSON", safeFunc(`{"error":"internal error"}`, countChatRequestJSON))
	obj.Set("countChatTotalQuick", safeFunc(-1, countChatTotalQuick))
	obj.Set("countChatMessageJSON", safeFunc(`{"error":"internal error"}`, countChatMessageJSON))
	obj.Set("countChatPartJSON", safeFunc(`{"error":"internal error"}`, countChatPartJSON))
	obj.Set("countChatToolJSON", safeFunc(-1, countChatToolJSON))

	obj.Set("countAnthropicRequestJSON", safeFunc(`{"error":"internal error"}`, countAnthropicRequestJSON))
	obj.Set("countAnthropicTotalQuick", safeFunc(-1, countAnthropicTotalQuick))
	obj.Set("countAnthropicMessageJSON", safeFunc(`{"error":"internal error"}`, countAnthropicMessageJSON))
	obj.Set("countAnthropicBlockJSON", safeFunc(`{"error":"internal error"}`, countAnthropicBlockJSON))
	obj.Set("countAnthropicToolJSON", safeFunc(-1, countAnthropicToolJSON))

	obj.Set("countResponsesRequestJSON", safeFunc(`{"error":"internal error"}`, countResponsesRequestJSON))
	obj.Set("countResponsesTotalQuick", safeFunc(-1, countResponsesTotalQuick))
	obj.Set("countResponsesItemJSON", safeFunc(`{"error":"internal error"}`, countResponsesItemJSON))
	obj.Set("countResponsesPartJSON", safeFunc(`{"error":"internal error"}`, countResponsesPartJSON))
	obj.Set("countResponsesToolJSON", safeFunc(-1, countResponsesToolJSON))

	obj.Set("kvCacheJSON", safeFunc(`{"error":"internal error"}`, kvCacheJSON))
	obj.Set("kvStatsJSON", safeFunc(`{"error":"internal error"}`, kvStatsJSON))
	obj.Set("kvConfigJSON", safeFunc(`{"error":"internal error"}`, kvConfigJSON))
	obj.Set("kvInit", safeFunc(`{"error":"internal error"}`, kvInit))
	obj.Set("kvClear", safeFunc(false, kvClear))
	obj.Set("kvClearProtocol", safeFunc(false, kvClearProtocol))

	js.Global().Set("__btdby4_wasm_instance", obj)

	select {}
}
