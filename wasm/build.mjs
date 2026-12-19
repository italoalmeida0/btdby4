import { execFileSync } from "node:child_process";
import { copyFileSync, existsSync, statSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const dir = path.dirname(fileURLToPath(import.meta.url));
const wasmOut = path.join(dir, "btdby4.wasm");

console.log("==> Building btdby4.wasm (GOOS=js GOARCH=wasm)...");
execFileSync("go", ["build", "-trimpath", "-ldflags=-s -w", "-o", wasmOut, "."], {
  cwd: dir,
  stdio: "inherit",
  env: { ...process.env, GOOS: "js", GOARCH: "wasm", CGO_ENABLED: "0" },
});

const goroot = execFileSync("go", ["env", "GOROOT"], { encoding: "utf8" }).trim();
const candidates = [
  path.join(goroot, "lib", "wasm", "wasm_exec.js"),
  path.join(goroot, "misc", "wasm", "wasm_exec.js"),
];
const wasmExecSrc = candidates.find((p) => existsSync(p));
if (!wasmExecSrc) {
  throw new Error(`Could not locate wasm_exec.js under GOROOT (${goroot})`);
}
copyFileSync(wasmExecSrc, path.join(dir, "wasm_exec.js"));
console.log(`==> Copied wasm_exec.js from ${wasmExecSrc}`);

const mb = (statSync(wasmOut).size / (1024 * 1024)).toFixed(2);
console.log(`==> WebAssembly build complete: btdby4.wasm (${mb} MB)`);
