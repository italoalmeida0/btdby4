if (typeof globalThis !== "undefined" && !globalThis.crypto) {
  try {
    const cryptoMod = "node:crypto";
    const nodeCrypto = await import(cryptoMod);
    globalThis.crypto = nodeCrypto.webcrypto || nodeCrypto.default?.webcrypto || nodeCrypto.default;
  } catch {}
}
