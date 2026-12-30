/* Web Worker hosting vela.wasm so long loops can be terminated without freezing the tab. */
importScripts("wasm_exec.js");

const go = new Go();
let ready = false;

self.onVelaReady = (version) => {
  ready = true;
  self.postMessage({ type: "ready", version });
};

async function init() {
  try {
    let instance;
    if (WebAssembly.instantiateStreaming) {
      try {
        const res = await WebAssembly.instantiateStreaming(fetch("vela.wasm"), go.importObject);
        instance = res.instance;
      } catch (_err) {
        const bytes = await (await fetch("vela.wasm")).arrayBuffer();
        const res = await WebAssembly.instantiate(bytes, go.importObject);
        instance = res.instance;
      }
    } else {
      const bytes = await (await fetch("vela.wasm")).arrayBuffer();
      const res = await WebAssembly.instantiate(bytes, go.importObject);
      instance = res.instance;
    }
    go.run(instance);
  } catch (err) {
    self.postMessage({ type: "init_error", error: String(err) });
  }
}

self.onmessage = (ev) => {
  const { id, action, code } = ev.data || {};
  if (!ready) {
    self.postMessage({ type: "result", id, action, payload: { ok: false, err: "WASM runtime not ready yet" } });
    return;
  }
  try {
    let payload;
    switch (action) {
      case "run":
        payload = self.velaRun(code);
        break;
      case "check":
        payload = self.velaCheck(code);
        break;
      case "test":
        payload = self.velaTest(code);
        break;
      case "format":
        payload = self.velaFormat(code);
        break;
      case "disasm":
        payload = self.velaDisasm(code);
        break;
      default:
        payload = { ok: false, err: `unknown action: ${action}` };
    }
    self.postMessage({ type: "result", id, action, payload });
  } catch (err) {
    self.postMessage({ type: "result", id, action, payload: { ok: false, err: String(err) } });
  }
};

init();
