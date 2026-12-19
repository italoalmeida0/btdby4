import initBTDby4, { getBTDby4, isBTDby4Initialized } from "./index.js";

function assert(cond: unknown, msg: string): asserts cond {
  if (!cond) {
    throw new Error(`Assertion failed: ${msg}`);
  }
}

function assertEqual<T>(actual: T, expected: T, label: string): void {
  if (actual !== expected) {
    throw new Error(`Assertion failed (${label}): got ${JSON.stringify(actual)}, want ${JSON.stringify(expected)}`);
  }
}

function assertThrows(fn: () => unknown, label: string): void {
  let threw = false;
  try {
    fn();
  } catch {
    threw = true;
  }
  if (!threw) {
    throw new Error(`Assertion failed (${label}): expected function to throw`);
  }
}

function makeWebPVP8L(w: number, h: number): Uint8Array {
  const b = new Uint8Array(25);
  b.set([0x52, 0x49, 0x46, 0x46, 17, 0, 0, 0, 0x57, 0x45, 0x42, 0x50, 0x56, 0x50, 0x38, 0x4c, 5, 0, 0, 0, 0x2f], 0);
  const bits = ((w - 1) & 0x3fff) | (((h - 1) & 0x3fff) << 14);
  new DataView(b.buffer).setUint32(21, bits, true);
  return b;
}

function makeBMPInfo(w: number, h: number): Uint8Array {
  const b = new Uint8Array(54);
  b[0] = 0x42; // B
  b[1] = 0x4d; // M
  const dv = new DataView(b.buffer);
  dv.setUint32(14, 40, true);
  dv.setInt32(18, w, true);
  dv.setInt32(22, h, true);
  return b;
}

function toBase64(bytes: Uint8Array): string {
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]!);
  return btoa(bin);
}

console.log("==================================================");
console.log("  BTDby4 WASM - Universal Multiplatform Test");
console.log("==================================================");
console.log(`Runtime:       ${typeof Bun !== "undefined" ? "Bun " + Bun.version : "Node.js " + process.version}`);
console.log(`OS Platform:   ${process.platform}`);
console.log(`Architecture:  ${process.arch}\n`);

// 0. Init lifecycle & retry after failed init
assertEqual(isBTDby4Initialized(), false, "uninitialized before init");
assertThrows(() => getBTDby4(), "getBTDby4 before init");

let failedInit = false;
try {
  await initBTDby4(new URL("file:///nonexistent/btdby4-does-not-exist.wasm"));
} catch {
  failedInit = true;
}
assert(failedInit, "failed init must reject");
assertEqual(isBTDby4Initialized(), false, "still uninitialized after failed init");

// Retry with valid file:// URL must succeed (verifies initPromise reset + file:// URL handling).
const startTime = performance.now();
const estimator = await initBTDby4(new URL("btdby4.wasm", import.meta.url));
console.log(`==> Initialized in ${(performance.now() - startTime).toFixed(2)}ms`);
assertEqual(isBTDby4Initialized(), true, "initialized after retry");
assert(getBTDby4() === estimator, "getBTDby4 returns singleton");
assert((await initBTDby4()) === estimator, "second init returns cached singleton");

// 1. Text & Thinking
assertEqual(estimator.countText("hello world"), 2, "countText hello world");
assertEqual(estimator.countText(""), 0, "countText empty");
assertEqual(estimator.countText("We know what we are, but know not what we may be."), 14, "countText prose");
assertEqual(estimator.estimateThinkingTokens(""), 0, "estimateThinkingTokens empty");

const fernet100 = "A".repeat(1636);
assertEqual(estimator.estimateThinkingTokens(fernet100), 100, "estimateThinkingTokens fernet ~100");

// 2. Image Helpers (PNG, WebP, BMP, DataView / subarray)
assertEqual(estimator.countImageSize(1920, 1080), 1560, "countImageSize 1920x1080");
assertEqual(estimator.countImageSize(1024, 768), 1036, "countImageSize 1024x768");
assertEqual(estimator.countImageSize(0, 0), 0, "countImageSize 0x0");
assertEqual(estimator.countImageSize(-50, 100), 0, "countImageSize negative");

const png1x1 = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";
assertEqual(estimator.countImageBase64(png1x1), 1, "countImageBase64 1x1 PNG");
assertEqual(estimator.countImageBase64("!!!"), 0, "countImageBase64 invalid");

const webp1024 = makeWebPVP8L(1024, 768);
assertEqual(estimator.countImageBytes(webp1024), 1036, "countImageBytes WebP VP8L");
assertEqual(estimator.countImageBase64(toBase64(webp1024)), 1036, "countImageBase64 WebP VP8L");

// Test subarray with non-zero byteOffset and DataView
const paddedBuf = new ArrayBuffer(128);
const paddedU8 = new Uint8Array(paddedBuf);
const bmp = makeBMPInfo(500, -400);
paddedU8.set(bmp, 16);
const subView = new Uint8Array(paddedBuf, 16, bmp.length);
const dataView = new DataView(paddedBuf, 16, bmp.length);
const wantBmp = estimator.countImageSize(500, 400);
assertEqual(estimator.countImageBytes(subView), wantBmp, "countImageBytes subarray Uint8Array BMP");
assertEqual(estimator.countImageBytes(dataView), wantBmp, "countImageBytes DataView BMP");

// 3. OpenAI Chat (including reasoning_content, multimodal tool msg, safety_margin, image_margin)
const chatPayload = {
  system: "You are a helpful coding assistant.",
  messages: [
    { role: "user", content: "Write a high-performance token estimator." },
    { role: "assistant", reasoning_content: "thinking carefully", content: "Here is BTDby4!" },
    {
      role: "tool",
      tool_call_id: "call_1",
      content: [
        { type: "text", text: "screenshot" },
        { type: "image_url", image_url: { url: "data:image/webp;base64," + toBase64(webp1024) } },
      ],
    },
  ],
  tools: [
    {
      type: "function",
      function: {
        name: "search_code",
        description: "Search for code patterns",
        parameters: { type: "object", properties: { q: { type: "string" } } },
      },
    },
  ],
};
const chatJson = JSON.stringify(chatPayload);
const chatDefault = estimator.countChatRequest(chatJson);
const chatNoImg = estimator.countChatRequest(chatJson, { ignoreImages: true });
assertEqual(chatDefault.image_count, 1, "chat image_count");
assertEqual(chatDefault.images, 1036, "chat webp images");
assertEqual(chatDefault.image_margin, 1100, "chat image_margin");
assertEqual(
  chatDefault.total - chatDefault.images - (chatDefault.image_margin ?? 0),
  chatNoImg.total,
  "chat single-pass total without images matches ignoreImages",
);
assertEqual(chatNoImg.image_count, 0, "chat ignoreImages zeroes image_count");
assertEqual(chatDefault.by_message_images?.length, 3, "chat by_message_images len");
assertEqual(chatDefault.by_message_images?.[2], 1036, "chat by_message_images[2]");
assertEqual(estimator.countChatTotal(chatJson), chatDefault.total, "countChatTotal matches breakdown");
assert(estimator.countChatMessage(JSON.stringify(chatPayload.messages[0])).tokens > 0, "countChatMessage");
assertEqual(estimator.countChatPart(JSON.stringify({ type: "text", text: "hello world" })).tokens, 2, "countChatPart");
assert(estimator.countChatTool(JSON.stringify(chatPayload.tools[0])) > 0, "countChatTool");

// 4. Anthropic Messages (including document block)
const anthropicPayload = {
  system: "You are Claude.",
  messages: [
    {
      role: "user",
      content: [
        { type: "text", text: "Analyze this document." },
        { type: "document", source: { type: "text", media_type: "text/plain", data: "hello world" } },
      ],
    },
  ],
  tools: [
    { name: "calc", description: "Calculator", input_schema: { type: "object" } },
  ],
};
const anthJson = JSON.stringify(anthropicPayload);
const anthTight = estimator.countAnthropicRequest(anthJson, { tight: true });
assertEqual(estimator.countAnthropicTotal(anthJson, { tight: true }), anthTight.total, "countAnthropicTotal");
assertEqual(estimator.countAnthropicBlock(JSON.stringify({ type: "text", text: "hello world" })).tokens, 2, "countAnthropicBlock");
assert(estimator.countAnthropicMessage(JSON.stringify(anthropicPayload.messages[0])).tokens > 2, "countAnthropicMessage");
assert(estimator.countAnthropicTool(JSON.stringify(anthropicPayload.tools[0])) > 0, "countAnthropicTool");

// 5. OpenAI Responses (EasyInputMessage without type + string content + image)
const responsesPayload = {
  instructions: "Be concise.",
  input: [
    {
      role: "user",
      content: [
        { type: "input_text", text: "Describe image" },
        { type: "input_image", image_url: "data:image/webp;base64," + toBase64(webp1024) },
      ],
    },
    { type: "message", role: "assistant", content: "Looks good." },
  ],
  tools: [{ type: "function", name: "tool1", description: "test" }],
};
const respJson = JSON.stringify(responsesPayload);
const respTight = estimator.countResponsesRequest(respJson, { tight: true });
assertEqual(respTight.image_count, 1, "responses EasyInputMessage image_count");
assertEqual(respTight.images, 1036, "responses EasyInputMessage images");
assertEqual(estimator.countResponsesTotal(respJson, { tight: true }), respTight.total, "countResponsesTotal");
assertEqual(estimator.countResponsesItem(JSON.stringify({ role: "user", content: "hello world" })).tokens, 2, "EasyInputMessage string content");
assertEqual(estimator.countResponsesPart(JSON.stringify({ type: "input_text", text: "hello world" })).tokens, 2, "countResponsesPart");
assert(estimator.countResponsesTool(JSON.stringify(responsesPayload.tools[0])) > 0, "countResponsesTool");

// 6. KV-Cache: multi-turn tools prefix order, kvConfig, kvClearProtocol, NUL namespace, empty cold miss
const cfg = estimator.kvInit({ ttlSeconds: 300, maxMB: 64, separateProtocol: true });
assertEqual(cfg.ttl_seconds, 300, "kvInit ttl");
assertEqual(cfg.max_mb, 64, "kvInit maxMB");
assertEqual(cfg.separate_protocol, true, "kvInit separateProtocol");
assertEqual(estimator.kvConfig().ttl_seconds, 300, "kvConfig ttl");

const anthT1 = JSON.stringify({
  system: "You are an agent.",
  tools: [
    { name: "read", description: "Read a file" },
    { name: "edit", description: "Edit a file" },
  ],
  messages: [{ role: "user", content: "turn one" }],
});
const anthT2 = JSON.stringify({
  system: "You are an agent.",
  tools: [
    { name: "read", description: "Read a file" },
    { name: "edit", description: "Edit a file" },
  ],
  messages: [
    { role: "user", content: "turn one" },
    { role: "assistant", content: "ok" },
    { role: "user", content: "turn two" },
  ],
});
const nulNs = "key1\x00prov1\x00pk1\x00claude";
const kv1 = estimator.kvCache(anthT1, "anthropic", nulNs, { tight: true });
assertEqual(kv1.cached, 0, "kv1 cold miss");
assertEqual(kv1.fresh, kv1.total, "kv1 all fresh");
const kv2 = estimator.kvCache(anthT2, "anthropic", nulNs, { tight: true });
assertEqual(kv2.prefix_blocks, 4, "kv2 hits sys + 2 tools + msg1 = 4 prefix blocks");
assertEqual(kv2.cached, kv1.total, "kv2 caches all of turn 1 including tools");
assertEqual(kv2.cached + kv2.fresh, kv2.total, "kv2 invariant");

// kvClearProtocol removes only that protocol scope
estimator.kvCache(chatJson, "chat", nulNs, { tight: true });
estimator.kvClearProtocol("anthropic", nulNs);
const kvAnthAfterClear = estimator.kvCache(anthT1, "anthropic", nulNs, { tight: true });
assertEqual(kvAnthAfterClear.cached, 0, "anthropic cleared by kvClearProtocol");
const kvChatStillWarm = estimator.kvCache(chatJson, "chat", nulNs, { tight: true });
assertEqual(kvChatStillWarm.fresh, 0, "chat untouched by kvClearProtocol(anthropic)");

// Empty request on cold cache must NOT report a hit
const emptyKv = estimator.kvCache(JSON.stringify({ messages: [] }), "chat", "empty-ns");
assertEqual(emptyKv.cached, 0, "empty cold request cached=0");
assertEqual(emptyKv.hit, false, "empty cold request hit=false");

// Reset defaults and check stats
estimator.kvInit({ ttlSeconds: 600, maxMB: 400, separateProtocol: true });
const st = estimator.kvStats();
assertEqual(st.nodes, 0, "stats cleared");
assertEqual(st.bytes, 0, "stats bytes zero");

// 7. Panic-safety with malformed JS inputs (WASM runtime MUST survive!)
const rawWasm = (globalThis as Record<string, any>).__btdby4_wasm_instance;
assertEqual(rawWasm.countText(null), 0, "malformed countText(null)");
assertEqual(rawWasm.countText(12345), 0, "malformed countText(number)");
assertEqual(rawWasm.countImageSize("bad", NaN), 0, "malformed countImageSize");
assertEqual(rawWasm.countImageBytes({}), 0, "malformed countImageBytes({})");
assertThrows(() => estimator.countChatRequest("{{{bad json"), "invalid JSON throws");
assertThrows(() => estimator.countChatTotal("{{{bad json"), "invalid JSON total throws");
assertThrows(() => estimator.kvCache("{}", "unknown" as any, "ns"), "unknown protocol throws");
// Confirm WASM runtime is still 100% alive after malformed calls!
assertEqual(estimator.countText("still alive"), 2, "WASM runtime alive after malformed calls");

// 8. Micro-Benchmark
const benchIters = 10000;
const benchStart = performance.now();
for (let i = 0; i < benchIters; i++) {
  estimator.countText("the quick brown fox jumps over the lazy dog");
}
const totalMs = performance.now() - benchStart;
const perOpUs = (totalMs / benchIters) * 1000;
const opsPerSec = Math.round((benchIters / totalMs) * 1000);
console.log(`\nMicro-Benchmark (${benchIters.toLocaleString()} calls): ${totalMs.toFixed(2)}ms (${perOpUs.toFixed(2)}µs/op, ${opsPerSec.toLocaleString()} ops/s)`);
console.log("\nAll BTDby4 WASM tests passed!");
