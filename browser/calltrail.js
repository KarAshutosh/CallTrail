/**
 * Calltrail in a web page or a worker. Nothing is sent anywhere: the files stay in the page.
 * Needs wasm_exec.js (from Go, made by the same build) to be loaded first. Use it in a worker, because a scan blocks.
 *
 *   const scan = await loadCalltrail(wasmBytes);
 *   const graph = scan(files, languages, rules);   // [[path, Uint8Array]], [[name, Uint8Array]], text
 */
export async function loadCalltrail(wasm) {
  const go = new globalThis.Go();
  const ready = new Promise((done) => { globalThis.calltrailReady = done; });
  const { instance } = await WebAssembly.instantiate(wasm, go.importObject);
  go.run(instance);
  await ready;
  return (files, languages, rules = '') => {
    const out = globalThis.calltrailScan(files, languages, rules);
    if (typeof out === 'string') throw new Error(out);
    return JSON.parse(new TextDecoder().decode(out));
  };
}
