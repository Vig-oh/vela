package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
)

func encodeMsg(v any) []byte {
	b, _ := json.Marshal(v)
	return []byte(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(b), b))
}

func readAllMsgs(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	r := bufio.NewReader(bytes.NewReader(data))
	var out []map[string]any
	for {
		contentLen := 0
		for {
			line, err := r.ReadString('\n')
			if err == io.EOF {
				return out
			}
			if err != nil {
				t.Fatal(err)
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				contentLen, _ = strconv.Atoi(strings.TrimSpace(line[len("content-length:"):]))
			}
		}
		buf := make([]byte, contentLen)
		if _, err := io.ReadFull(r, buf); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(buf, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
}

func TestLSPFullSession(t *testing.T) {
	uri := "file:///tmp/vela_lsp_demo.vela"
	badSrc := "/// Adds two ints\nfn add(a: Int, b: Int) -> Int = \"oops\"\n"
	goodSrc := "/// Adds two ints\nfn add(a: Int, b: Int) -> Int = a+b\n\nfn main():\n    let x = add(1, 2)\n    println(x)\n"

	var in bytes.Buffer
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri, "text": badSrc},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uri},
		"contentChanges": []map[string]any{{"text": goodSrc}},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "textDocument/hover", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": 4, "character": 13},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "textDocument/definition", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": 4, "character": 13},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "textDocument/documentSymbol", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 5, "method": "textDocument/formatting", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didClose", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 6, "method": "shutdown", "params": nil}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "method": "exit", "params": nil}))

	var out bytes.Buffer
	if err := Run(&in, &out); err != nil {
		t.Fatalf("LSP Run error: %v", err)
	}
	msgs := readAllMsgs(t, out.Bytes())
	if len(msgs) < 8 {
		t.Fatalf("expected >= 8 LSP messages, got %d: %+v", len(msgs), msgs)
	}

	// Find diagnostic messages and verify bad -> error, fixed -> empty.
	var diagCounts []int
	var gotHover, gotDef, gotSyms, gotFmt bool
	for _, m := range msgs {
		if m["method"] == "textDocument/publishDiagnostics" {
			ds := m["params"].(map[string]any)["diagnostics"].([]any)
			diagCounts = append(diagCounts, len(ds))
		}
		if id, ok := m["id"].(float64); ok {
			switch int(id) {
			case 2:
				res, _ := m["result"].(map[string]any)
				if res != nil && strings.Contains(res["contents"].(map[string]any)["value"].(string), "add:") {
					gotHover = true
				}
			case 3:
				res, _ := m["result"].(map[string]any)
				if res != nil && res["uri"] == uri {
					gotDef = true
				}
			case 4:
				syms, _ := m["result"].([]any)
				if len(syms) == 2 {
					gotSyms = true
				}
			case 5:
				edits, _ := m["result"].([]any)
				if len(edits) == 1 && strings.Contains(edits[0].(map[string]any)["newText"].(string), "a + b") {
					gotFmt = true
				}
			}
		}
	}
	if len(diagCounts) != 3 || diagCounts[0] == 0 || diagCounts[1] != 0 || diagCounts[2] != 0 {
		t.Errorf("unexpected diagnostic progression (want [>0, 0, 0]): %v", diagCounts)
	}
	if !gotHover {
		t.Errorf("hover did not return 'add:' info")
	}
	if !gotDef {
		t.Errorf("definition did not jump to %s", uri)
	}
	if !gotSyms {
		t.Errorf("documentSymbol did not return 2 symbols")
	}
	if !gotFmt {
		t.Errorf("formatting did not normalize 'a+b' to 'a + b'")
	}
}

func TestLSPUTF16ColumnsAndVersion(t *testing.T) {
	uri := "file:///tmp/vela_lsp_utf16.vela"
	// On line 2: `    let x = f("čćđ", ` is 21 UTF-16 code units (24 UTF-8 bytes),
	// so `"oops"` starts at UTF-16 column 21.
	src := "fn f(a: String, b: Int) -> Int = b\nfn main():\n    let x = f(\"čćđ\", \"oops\")\n"

	var in bytes.Buffer
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri, "text": src},
	}}))
	// Hover on `f` at line 2, char 12; also check `initialize` version == "1.2.0".
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "textDocument/hover", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": 2, "character": 12},
	}}))
	in.Write(encodeMsg(map[string]any{"jsonrpc": "2.0", "method": "exit", "params": nil}))

	var out bytes.Buffer
	if err := Run(&in, &out); err != nil {
		t.Fatalf("LSP Run error: %v", err)
	}
	msgs := readAllMsgs(t, out.Bytes())
	gotVer := false
	gotDiagCol := -1
	for _, m := range msgs {
		if id, ok := m["id"].(float64); ok && int(id) == 1 {
			res := m["result"].(map[string]any)
			si := res["serverInfo"].(map[string]any)
			if si["version"] == "1.2.0" {
				gotVer = true
			}
		}
		if m["method"] == "textDocument/publishDiagnostics" {
			ds := m["params"].(map[string]any)["diagnostics"].([]any)
			if len(ds) > 0 {
				rng := ds[0].(map[string]any)["range"].(map[string]any)
				gotDiagCol = int(rng["start"].(map[string]any)["character"].(float64))
			}
		}
	}
	if !gotVer {
		t.Errorf("expected serverInfo.version == 1.2.0")
	}
	if gotDiagCol != 21 {
		t.Errorf("expected UTF-16 diagnostic start col 21 for \"oops\", got %d", gotDiagCol)
	}
}
