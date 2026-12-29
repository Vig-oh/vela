'use strict';

const cp = require('child_process');
const fs = require('fs');
const os = require('os');
const path = require('path');
const vscode = require('vscode');

/**
 * Minimal zero-dependency stdio JSON-RPC 2.0 client for `vela lsp`.
 * Uses raw byte Buffers so UTF-8 Content-Length framing is always exact.
 */
class VelaLSPClient {
  constructor(binaryPath, outputChannel, onDiagnostics) {
    this.binaryPath = binaryPath;
    this.output = outputChannel;
    this.onDiagnostics = onDiagnostics;
    this.proc = null;
    this.buffer = Buffer.alloc(0);
    this.nextId = 1;
    this.pending = new Map();
    this.disposed = false;
    this.restarts = 0;
  }

  start() {
    if (this.proc || this.disposed) return;
    this.output.appendLine(`[vela-lsp] starting: ${this.binaryPath} lsp`);
    this.proc = cp.spawn(this.binaryPath, ['lsp'], {
      stdio: ['pipe', 'pipe', 'pipe'],
    });

    this.proc.stdout.on('data', (chunk) => this._onData(chunk));
    this.proc.stderr.on('data', (chunk) => {
      this.output.appendLine(`[vela-lsp stderr] ${chunk.toString('utf8').trimEnd()}`);
    });
    this.proc.on('error', (err) => {
      this.output.appendLine(`[vela-lsp error] ${err.message}`);
      this._rejectAll(err);
      this.proc = null;
    });
    this.proc.on('exit', (code, signal) => {
      this.output.appendLine(`[vela-lsp] exited (code=${code}, signal=${signal})`);
      this._rejectAll(new Error(`vela lsp exited (${code})`));
      this.proc = null;
      if (!this.disposed && this.restarts < 3) {
        this.restarts += 1;
        setTimeout(() => {
          this.start();
          if (this.proc) {
            this.initialize().then(() => {
              for (const doc of vscode.workspace.textDocuments) {
                if (doc.languageId === 'vela') this.didOpen(doc);
              }
            }).catch(() => {});
          }
        }, 400);
      }
    });
  }

  _rejectAll(err) {
    for (const [, entry] of this.pending) {
      entry.reject(err);
    }
    this.pending.clear();
  }

  _send(payload) {
    if (!this.proc || !this.proc.stdin.writable) return false;
    const body = Buffer.from(JSON.stringify(payload), 'utf8');
    const header = Buffer.from(`Content-Length: ${body.length}\r\n\r\n`, 'ascii');
    this.proc.stdin.write(Buffer.concat([header, body]));
    return true;
  }

  notify(method, params) {
    this._send({ jsonrpc: '2.0', method, params });
  }

  request(method, params) {
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      if (!this._send({ jsonrpc: '2.0', id, method, params })) {
        reject(new Error('vela lsp process is not running'));
        return;
      }
      const timer = setTimeout(() => {
        if (this.pending.has(id)) {
          this.pending.delete(id);
          reject(new Error(`LSP request timed out: ${method}`));
        }
      }, 5000);
      this.pending.set(id, {
        resolve: (val) => { clearTimeout(timer); resolve(val); },
        reject: (err) => { clearTimeout(timer); reject(err); },
      });
    });
  }

  _onData(chunk) {
    this.buffer = Buffer.concat([this.buffer, chunk]);
    while (true) {
      const headerEnd = this.buffer.indexOf('\r\n\r\n');
      if (headerEnd === -1) return;
      const headerText = this.buffer.slice(0, headerEnd).toString('ascii');
      const match = /Content-Length:\s*(\d+)/i.exec(headerText);
      if (!match) {
        this.buffer = this.buffer.slice(headerEnd + 4);
        continue;
      }
      const contentLen = parseInt(match[1], 10);
      const totalLen = headerEnd + 4 + contentLen;
      if (this.buffer.length < totalLen) return;
      const body = this.buffer.slice(headerEnd + 4, totalLen).toString('utf8');
      this.buffer = this.buffer.slice(totalLen);
      let msg;
      try {
        msg = JSON.parse(body);
      } catch (err) {
        this.output.appendLine(`[vela-lsp] invalid JSON: ${err.message}`);
        continue;
      }
      this._handleMessage(msg);
    }
  }

  _handleMessage(msg) {
    if (msg.id !== undefined && this.pending.has(msg.id)) {
      const entry = this.pending.get(msg.id);
      this.pending.delete(msg.id);
      if (msg.error) entry.reject(new Error(msg.error.message || 'LSP error'));
      else entry.resolve(msg.result);
      return;
    }
    if (msg.method === 'textDocument/publishDiagnostics' && msg.params) {
      this.onDiagnostics(msg.params.uri, msg.params.diagnostics || []);
    }
  }

  async initialize() {
    this.start();
    const res = await this.request('initialize', {
      processId: process.pid,
      rootUri: vscode.workspace.workspaceFolders?.[0]?.uri?.toString() || null,
      capabilities: {},
    });
    this.notify('initialized', {});
    this.restarts = 0;
    return res;
  }

  didOpen(doc) {
    this.notify('textDocument/didOpen', {
      textDocument: {
        uri: doc.uri.toString(),
        languageId: doc.languageId,
        version: doc.version,
        text: doc.getText(),
      },
    });
  }

  didChange(doc) {
    this.notify('textDocument/didChange', {
      textDocument: { uri: doc.uri.toString(), version: doc.version },
      contentChanges: [{ text: doc.getText() }],
    });
  }

  didClose(doc) {
    this.notify('textDocument/didClose', {
      textDocument: { uri: doc.uri.toString() },
    });
  }

  async stop() {
    this.disposed = true;
    if (!this.proc) return;
    try {
      await this.request('shutdown', null);
      this.notify('exit', null);
    } catch {
      // Ignore errors during teardown.
    }
    const p = this.proc;
    this.proc = null;
    setTimeout(() => {
      try { p.kill(); } catch {}
    }, 150);
  }
}

function resolveVelaBinary() {
  const configured = vscode.workspace.getConfiguration('vela').get('executablePath', 'vela');
  if (configured && configured !== 'vela' && fs.existsSync(configured)) {
    return configured;
  }
  const candidates = [
    configured || 'vela',
    path.join(os.homedir(), '.local', 'bin', 'vela'),
  ];
  for (const c of candidates) {
    if (path.isAbsolute(c) && fs.existsSync(c)) return c;
    if (!path.isAbsolute(c)) {
      const envPath = (process.env.PATH || '').split(path.delimiter);
      for (const dir of envPath) {
        const full = path.join(dir, c);
        if (fs.existsSync(full)) return full;
      }
    }
  }
  return configured || 'vela';
}

function shellQuote(arg) {
  return `'${String(arg).replace(/'/g, `'\\''`)}'`;
}

function toVscodeRange(r) {
  return new vscode.Range(
    new vscode.Position(r.start.line, r.start.character),
    new vscode.Position(r.end.line, r.end.character)
  );
}

function toVscodeSeverity(sev) {
  if (sev === 2) return vscode.DiagnosticSeverity.Warning;
  if (sev === 3) return vscode.DiagnosticSeverity.Information;
  if (sev === 4) return vscode.DiagnosticSeverity.Hint;
  return vscode.DiagnosticSeverity.Error;
}

let client = null;
let terminal = null;
const changeTimers = new Map();

function runInTerminal(cmdText) {
  if (!terminal || terminal.exitStatus !== undefined) {
    terminal = vscode.window.createTerminal('Vela');
  }
  terminal.show(true);
  terminal.sendText(cmdText);
}

function activate(context) {
  const output = vscode.window.createOutputChannel('Vela Language Server');
  const diagnostics = vscode.languages.createDiagnosticCollection('vela');
  context.subscriptions.push(output, diagnostics);

  const handleDiagnostics = (uriStr, items) => {
    const uri = vscode.Uri.parse(uriStr);
    if (!items || items.length === 0) {
      diagnostics.delete(uri);
      return;
    }
    const list = items.map((d) => {
      const diag = new vscode.Diagnostic(toVscodeRange(d.range), d.message, toVscodeSeverity(d.severity));
      diag.source = d.source || 'vela';
      if (d.code) diag.code = d.code;
      return diag;
    });
    diagnostics.set(uri, list);
  };

  const startClient = async () => {
    if (!vscode.workspace.getConfiguration('vela').get('enableLSP', true)) return;
    if (client) {
      await client.stop();
      client = null;
    }
    const bin = resolveVelaBinary();
    client = new VelaLSPClient(bin, output, handleDiagnostics);
    try {
      await client.initialize();
      for (const doc of vscode.workspace.textDocuments) {
        if (doc.languageId === 'vela') client.didOpen(doc);
      }
    } catch (err) {
      output.appendLine(`[vela-lsp] failed to initialize: ${err.message}`);
    }
  };

  startClient();

  context.subscriptions.push(
    vscode.workspace.onDidOpenTextDocument((doc) => {
      if (doc.languageId === 'vela' && client) client.didOpen(doc);
    }),
    vscode.workspace.onDidChangeTextDocument((e) => {
      const doc = e.document;
      if (doc.languageId !== 'vela' || !client) return;
      const key = doc.uri.toString();
      if (changeTimers.has(key)) clearTimeout(changeTimers.get(key));
      changeTimers.set(key, setTimeout(() => {
        changeTimers.delete(key);
        if (client) client.didChange(doc);
      }, 80));
    }),
    vscode.workspace.onDidCloseTextDocument((doc) => {
      if (doc.languageId === 'vela') {
        const key = doc.uri.toString();
        if (changeTimers.has(key)) {
          clearTimeout(changeTimers.get(key));
          changeTimers.delete(key);
        }
        diagnostics.delete(doc.uri);
        if (client) client.didClose(doc);
      }
    }),
    vscode.languages.registerHoverProvider('vela', {
      async provideHover(doc, position) {
        if (!client) return null;
        try {
          const res = await client.request('textDocument/hover', {
            textDocument: { uri: doc.uri.toString() },
            position: { line: position.line, character: position.character },
          });
          if (!res || !res.contents) return null;
          const value = typeof res.contents === 'string' ? res.contents : res.contents.value;
          return new vscode.Hover(new vscode.MarkdownString(value));
        } catch {
          return null;
        }
      },
    }),
    vscode.languages.registerDefinitionProvider('vela', {
      async provideDefinition(doc, position) {
        if (!client) return null;
        try {
          const res = await client.request('textDocument/definition', {
            textDocument: { uri: doc.uri.toString() },
            position: { line: position.line, character: position.character },
          });
          if (!res || !res.uri || !res.range) return null;
          return new vscode.Location(vscode.Uri.parse(res.uri), toVscodeRange(res.range));
        } catch {
          return null;
        }
      },
    }),
    vscode.languages.registerDocumentSymbolProvider('vela', {
      async provideDocumentSymbols(doc) {
        if (!client) return [];
        try {
          const res = await client.request('textDocument/documentSymbol', {
            textDocument: { uri: doc.uri.toString() },
          });
          if (!Array.isArray(res)) return [];
          return res.map((s) => new vscode.DocumentSymbol(
            s.name,
            '',
            Math.max(0, (s.kind || 12) - 1),
            toVscodeRange(s.range),
            toVscodeRange(s.selectionRange || s.range)
          ));
        } catch {
          return [];
        }
      },
    }),
    vscode.languages.registerDocumentFormattingEditProvider('vela', {
      async provideDocumentFormattingEdits(doc) {
        if (!client) return [];
        try {
          const res = await client.request('textDocument/formatting', {
            textDocument: { uri: doc.uri.toString() },
            options: { tabSize: 4, insertSpaces: true },
          });
          if (!Array.isArray(res)) return [];
          return res.map((edit) => vscode.TextEdit.replace(toVscodeRange(edit.range), edit.newText));
        } catch {
          return [];
        }
      },
    }),
    vscode.commands.registerCommand('vela.runFile', async () => {
      const ed = vscode.window.activeTextEditor;
      if (!ed) return;
      await ed.document.save();
      const bin = resolveVelaBinary();
      runInTerminal(`${shellQuote(bin)} run ${shellQuote(ed.document.fileName)}`);
    }),
    vscode.commands.registerCommand('vela.testFile', async () => {
      const ed = vscode.window.activeTextEditor;
      if (!ed) return;
      await ed.document.save();
      const bin = resolveVelaBinary();
      runInTerminal(`${shellQuote(bin)} test ${shellQuote(ed.document.fileName)}`);
    }),
    vscode.commands.registerCommand('vela.buildNative', async () => {
      const ed = vscode.window.activeTextEditor;
      if (!ed) return;
      await ed.document.save();
      const bin = resolveVelaBinary();
      const file = ed.document.fileName;
      const out = file.replace(/\.vela$/, '');
      runInTerminal(`${shellQuote(bin)} build ${shellQuote(file)} -o ${shellQuote(out)} --release`);
    }),
    vscode.commands.registerCommand('vela.restartServer', () => startClient())
  );
}

async function deactivate() {
  for (const timer of changeTimers.values()) clearTimeout(timer);
  changeTimers.clear();
  if (client) {
    await client.stop();
    client = null;
  }
}

module.exports = { activate, deactivate };
