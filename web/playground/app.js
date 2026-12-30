(() => {
  const RUN_TIMEOUT_MS = 15000;

  const editor = document.getElementById("code-editor");
  const lineNums = document.getElementById("line-numbers");
  const select = document.getElementById("example-select");
  const versionBadge = document.getElementById("version-badge");
  const statusText = document.getElementById("status-text");
  const btnRun = document.getElementById("btn-run");
  const btnTest = document.getElementById("btn-test");
  const btnFormat = document.getElementById("btn-format");
  const btnStop = document.getElementById("btn-stop");
  const btnShare = document.getElementById("btn-share");

  const panels = {
    output: document.getElementById("panel-output"),
    tests: document.getElementById("panel-tests"),
    effects: document.getElementById("panel-effects"),
    disasm: document.getElementById("panel-disasm"),
  };

  let examples = [];
  let worker = null;
  let workerReady = false;
  let reqId = 0;
  let activeReq = null;
  let timeoutHandle = null;

  function setStatus(msg, kind = "") {
    statusText.textContent = msg;
    statusText.className = "status" + (kind ? ` ${kind}` : "");
  }

  function setButtonsEnabled(enabled) {
    btnRun.disabled = !enabled;
    btnTest.disabled = !enabled;
    btnFormat.disabled = !enabled;
  }

  function showTab(name) {
    document.querySelectorAll(".tab").forEach((t) => {
      t.classList.toggle("active", t.dataset.tab === name);
    });
    Object.entries(panels).forEach(([k, el]) => {
      el.classList.toggle("active", k === name);
    });
  }

  function updateLineNumbers() {
    const count = editor.value.split("\n").length;
    const out = [];
    for (let i = 1; i <= count; i++) out.push(String(i));
    lineNums.textContent = out.join("\n");
  }

  function utf8ToBase64Url(str) {
    const bytes = new TextEncoder().encode(str);
    let bin = "";
    for (const b of bytes) bin += String.fromCharCode(b);
    return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function base64UrlToUtf8(b64) {
    const pad = b64.replace(/-/g, "+").replace(/_/g, "/");
    const bin = atob(pad + "=".repeat((4 - (pad.length % 4)) % 4));
    const bytes = Uint8Array.from(bin, (c) => c.charCodeAt(0));
    return new TextDecoder().decode(bytes);
  }

  function loadCodeFromHash() {
    const hash = window.location.hash || "";
    const m = hash.match(/code=([A-Za-z0-9\-_]+)/);
    if (!m) return null;
    try {
      return base64UrlToUtf8(m[1]);
    } catch (_err) {
      return null;
    }
  }

  function spawnWorker() {
    if (worker) {
      worker.terminate();
      worker = null;
    }
    workerReady = false;
    setButtonsEnabled(false);
    btnStop.classList.add("hidden");
    setStatus("Loading WASM…");

    worker = new Worker("worker.js");
    worker.onmessage = (ev) => {
      const msg = ev.data || {};
      if (msg.type === "ready") {
        workerReady = true;
        versionBadge.textContent = `v${msg.version}`;
        setButtonsEnabled(true);
        setStatus("Ready", "ok");
        return;
      }
      if (msg.type === "init_error") {
        setStatus("WASM load failed", "err");
        panels.output.textContent =
          "Failed to load vela.wasm.\n" +
          "Serve this directory over HTTP (e.g. `python3 -m http.server`) and ensure vela.wasm + wasm_exec.js are present.\n\n" +
          msg.error;
        panels.output.classList.add("is-error");
        return;
      }
      if (msg.type === "result" && msg.id === activeReq) {
        clearTimeout(timeoutHandle);
        timeoutHandle = null;
        activeReq = null;
        btnStop.classList.add("hidden");
        setButtonsEnabled(true);
        handleResult(msg.action, msg.payload || {});
      }
    };
    worker.onerror = (err) => {
      clearTimeout(timeoutHandle);
      activeReq = null;
      btnStop.classList.add("hidden");
      setStatus("Worker error", "err");
      panels.output.textContent = String(err.message || err);
      panels.output.classList.add("is-error");
    };
  }

  function runAction(action) {
    if (!workerReady) return;
    if (activeReq !== null) return;
    activeReq = ++reqId;
    setButtonsEnabled(false);
    btnStop.classList.remove("hidden");
    setStatus(`Running ${action}…`);

    timeoutHandle = setTimeout(() => {
      if (activeReq === null) return;
      activeReq = null;
      timeoutHandle = null;
      panels.output.textContent = `Execution stopped after ${RUN_TIMEOUT_MS / 1000}s timeout (browser protection).`;
      panels.output.classList.add("is-error");
      showTab("output");
      spawnWorker();
      setStatus("Timed out (restarted VM)", "err");
    }, RUN_TIMEOUT_MS);

    worker.postMessage({ id: activeReq, action, code: editor.value });
  }

  function handleResult(action, res) {
    const ms = typeof res.elapsedMs === "number" ? `${res.elapsedMs.toFixed(1)}ms` : "";
    if (action === "format") {
      if (res.ok) {
        editor.value = res.formatted;
        updateLineNumbers();
        setStatus("Formatted", "ok");
      } else {
        panels.output.textContent = res.diags || res.err || "Format failed.";
        panels.output.classList.add("is-error");
        showTab("output");
        setStatus("Format error", "err");
      }
      return;
    }

    if (res.effects !== undefined) {
      panels.effects.textContent = res.effects || "(no top-level functions)";
    }

    if (action === "run") {
      const chunks = [];
      if (res.stdout) chunks.push(res.stdout);
      if (res.diags) chunks.push(res.diags);
      if (res.err) chunks.push(`runtime error: ${res.err}`);
      panels.output.textContent = chunks.join(chunks.length > 1 ? "\n" : "") || "(no output)";
      panels.output.classList.toggle("is-error", !res.ok);
      showTab("output");
      setStatus(res.ok ? `OK (${ms})` : `Error (${ms})`, res.ok ? "ok" : "err");
      return;
    }

    if (action === "test") {
      const chunks = [];
      if (res.stdout) chunks.push(res.stdout);
      if (res.diags) chunks.push(res.diags);
      if (res.err) chunks.push(`runtime error: ${res.err}`);
      panels.tests.textContent = chunks.join("\n") || "(no tests)";
      panels.tests.classList.toggle("is-error", !res.ok);
      showTab("tests");
      setStatus(res.ok ? `Tests passed (${ms})` : `Tests failed (${ms})`, res.ok ? "ok" : "err");
      return;
    }

    if (action === "disasm") {
      panels.disasm.textContent = res.ok ? (res.disasm || "(empty)") : (res.diags || res.err || "Compile error");
      panels.disasm.classList.toggle("is-error", !res.ok);
      showTab("disasm");
      setStatus(res.ok ? `Disassembled (${ms})` : `Error (${ms})`, res.ok ? "ok" : "err");
    }
  }

  document.querySelectorAll(".tab").forEach((tab) => {
    tab.addEventListener("click", () => {
      const name = tab.dataset.tab;
      showTab(name);
      if (name === "disasm" && workerReady) {
        runAction("disasm");
      } else if (name === "effects" && workerReady && !panels.effects.textContent) {
        runAction("check");
      }
    });
  });

  btnRun.addEventListener("click", () => runAction("run"));
  btnTest.addEventListener("click", () => runAction("test"));
  btnFormat.addEventListener("click", () => runAction("format"));
  btnStop.addEventListener("click", () => {
    clearTimeout(timeoutHandle);
    timeoutHandle = null;
    activeReq = null;
    spawnWorker();
    setStatus("Stopped (restarted VM)", "err");
  });

  btnShare.addEventListener("click", async () => {
    const encoded = utf8ToBase64Url(editor.value);
    const url = `${window.location.origin}${window.location.pathname}#code=${encoded}`;
    window.history.replaceState(null, "", `#code=${encoded}`);
    try {
      await navigator.clipboard.writeText(url);
      setStatus("Share URL copied!", "ok");
    } catch (_err) {
      setStatus("URL updated in address bar", "ok");
    }
  });

  editor.addEventListener("input", updateLineNumbers);
  editor.addEventListener("scroll", () => {
    lineNums.scrollTop = editor.scrollTop;
  });
  editor.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === "Enter") {
      e.preventDefault();
      runAction("run");
    } else if (e.key === "Tab") {
      e.preventDefault();
      const start = editor.selectionStart;
      const end = editor.selectionEnd;
      editor.value = editor.value.slice(0, start) + "    " + editor.value.slice(end);
      editor.selectionStart = editor.selectionEnd = start + 4;
      updateLineNumbers();
    }
  });

  select.addEventListener("change", () => {
    const ex = examples.find((item) => item.id === select.value);
    if (!ex) return;
    editor.value = ex.code;
    updateLineNumbers();
    panels.output.textContent = "";
    panels.tests.textContent = "";
    panels.effects.textContent = "";
    panels.disasm.textContent = "";
    if (workerReady) runAction("run");
  });

  async function boot() {
    try {
      const res = await fetch("examples.json");
      examples = await res.json();
    } catch (_err) {
      examples = [{ id: "hello", title: "Hello World", code: "fn main():\n    println(\"hello, vela!\")\n" }];
    }
    examples.forEach((ex) => {
      const opt = document.createElement("option");
      opt.value = ex.id;
      opt.textContent = ex.title;
      select.appendChild(opt);
    });
    const shared = loadCodeFromHash();
    if (shared !== null) {
      editor.value = shared;
    } else if (examples.length > 0) {
      editor.value = examples[0].code;
    }
    updateLineNumbers();
    spawnWorker();
  }

  boot();
})();
