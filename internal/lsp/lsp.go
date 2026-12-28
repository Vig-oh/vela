// Package lsp implements a zero-dependency stdio JSON-RPC 2.0 Language Server
// for Vela providing live diagnostics, hover (types + effects + docs),
// go-to-definition, document symbols, and canonical formatting.
package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"vela/internal/ast"
	"vela/internal/diag"
	vfmt "vela/internal/fmt"
	"vela/internal/resolve"
	"vela/internal/span"
	"vela/internal/typecheck"
	"vela/internal/types"
)

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
}

type docState struct {
	uri     string
	path    string
	text    string
	file    *span.File
	ast     *ast.File
	checked *typecheck.CheckResult
}

// Server holds open document states for an LSP session.
type Server struct {
	in   *bufio.Reader
	out  io.Writer
	docs map[string]*docState
}

// Run starts the Vela LSP over the provided input/output streams.
func Run(in io.Reader, out io.Writer) error {
	s := &Server{
		in:   bufio.NewReader(in),
		out:  out,
		docs: map[string]*docState{},
	}
	for {
		body, err := s.readMsg()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		var msg rpcMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}
		if s.handle(msg) {
			return nil
		}
	}
}

func (s *Server) readMsg() ([]byte, error) {
	contentLen := 0
	for {
		line, err := s.in.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			val := strings.TrimSpace(line[len("content-length:"):])
			contentLen, _ = strconv.Atoi(val)
		}
	}
	if contentLen <= 0 {
		return nil, io.EOF
	}
	buf := make([]byte, contentLen)
	_, err := io.ReadFull(s.in, buf)
	return buf, err
}

func (s *Server) writeMsg(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	fmt.Fprintf(s.out, "Content-Length: %d\r\n\r\n%s", len(data), data)
}

func (s *Server) handle(msg rpcMessage) bool {
	switch msg.Method {
	case "initialize":
		s.writeMsg(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result": map[string]any{
				"capabilities": map[string]any{
					"textDocumentSync":           1, // Full
					"hoverProvider":              true,
					"definitionProvider":         true,
					"documentSymbolProvider":     true,
					"documentFormattingProvider": true,
				},
				"serverInfo": map[string]any{"name": "vela-lsp", "version": "1.0.0"},
			},
		})
	case "initialized":
		// Notification, no response.
	case "shutdown":
		s.writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": nil})
	case "exit":
		return true
	case "textDocument/didOpen":
		var p struct {
			TextDocument struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.analyze(p.TextDocument.URI, p.TextDocument.Text)
		}
	case "textDocument/didChange":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			ContentChanges []struct {
				Text string `json:"text"`
			} `json:"contentChanges"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && len(p.ContentChanges) > 0 {
			s.analyze(p.TextDocument.URI, p.ContentChanges[len(p.ContentChanges)-1].Text)
		}
	case "textDocument/didSave":
		// Diagnostics are already refreshed on didOpen/didChange.
	case "textDocument/didClose":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			delete(s.docs, p.TextDocument.URI)
			s.writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params": map[string]any{
					"uri":         p.TextDocument.URI,
					"diagnostics": []any{},
				},
			})
		}
	case "textDocument/hover":
		s.handleHover(msg)
	case "textDocument/definition":
		s.handleDefinition(msg)
	case "textDocument/documentSymbol":
		s.handleSymbols(msg)
	case "textDocument/formatting":
		s.handleFormatting(msg)
	default:
		// Reply cleanly to unknown requests so clients never hang waiting on a response.
		if len(msg.ID) > 0 && string(msg.ID) != "null" {
			s.writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"error": map[string]any{
					"code":    -32601,
					"message": "method not found: " + msg.Method,
				},
			})
		}
	}
	return false
}

func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	if u.Scheme == "file" {
		return u.Path
	}
	return uri
}

func pathToURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func (s *Server) analyze(uri, text string) {
	path := uriToPath(uri)
	var bag diag.Bag
	prog := resolve.LoadSource(path, text, &bag)
	var checked *typecheck.CheckResult
	var file *span.File
	var astFile *ast.File
	if prog != nil && prog.Entry != nil {
		file = prog.Entry.File
		astFile = prog.Entry.AST
		checked = typecheck.Check(prog, &bag)
	}
	s.docs[uri] = &docState{
		uri:     uri,
		path:    path,
		text:    text,
		file:    file,
		ast:     astFile,
		checked: checked,
	}

	lspDiags := make([]map[string]any, 0, len(bag.Items))
	for _, d := range bag.Items {
		if len(d.Labels) == 0 || d.Labels[0].Span.Zero() {
			continue
		}
		sp := d.Labels[0].Span
		// Only attach diagnostics belonging to the open file under its URI.
		if sp.File != nil && sp.File.Name != path {
			continue
		}
		start := sp.StartPos()
		end := sp.EndPos()
		sev := 1 // Error
		if d.Severity == diag.Warning {
			sev = 2
		} else if d.Severity == diag.Note {
			sev = 3
		}
		message := d.Message
		if d.Hint != "" {
			message += "\ntry this: " + d.Hint
		}
		endLine := end.Line - 1
		endCol := end.Col - 1
		if endLine == start.Line-1 && endCol <= start.Col-1 {
			endCol = start.Col
		}
		lspDiags = append(lspDiags, map[string]any{
			"range": map[string]any{
				"start": map[string]int{"line": max(0, start.Line-1), "character": max(0, start.Col-1)},
				"end":   map[string]int{"line": max(0, endLine), "character": max(0, endCol)},
			},
			"severity": sev,
			"code":     d.Code,
			"source":   "vela",
			"message":  message,
		})
	}
	s.writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/publishDiagnostics",
		"params": map[string]any{
			"uri":         uri,
			"diagnostics": lspDiags,
		},
	})
}

func (s *Server) findSymbol(uri string, line, col int, forHover bool) (typecheck.SymbolInfo, bool) {
	ds, ok := s.docs[uri]
	if !ok || ds.checked == nil {
		return typecheck.SymbolInfo{}, false
	}
	bestSize := 1 << 30
	var best typecheck.SymbolInfo
	found := false
	for sp, info := range ds.checked.SymbolsByPos {
		if sp.Zero() || sp.File.Name != ds.path {
			continue
		}
		st := sp.StartPos()
		en := sp.EndPos()
		// For multi-line declaration spans (like fn bodies), only match the header line.
		if forHover && en.Line > st.Line && line+1 != st.Line {
			continue
		}
		if line+1 >= st.Line && line+1 <= en.Line {
			if (line+1 != st.Line || col+1 >= st.Col) && (line+1 != en.Line || col+1 <= en.Col) {
				size := sp.End - sp.Start
				if size < bestSize {
					bestSize = size
					best = info
					found = true
				}
			}
		}
	}
	return best, found
}

func (s *Server) handleHover(msg rpcMessage) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"position"`
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return
	}
	info, ok := s.findSymbol(p.TextDocument.URI, p.Position.Line, p.Position.Character, true)
	if !ok {
		s.writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": nil})
		return
	}
	md := fmt.Sprintf("```vela\n%s: %s\n```", info.Name, types.Pretty(info.Type))
	if info.Doc != "" {
		md += "\n\n" + info.Doc
	}
	s.writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"result": map[string]any{
			"contents": map[string]any{"kind": "markdown", "value": md},
		},
	})
}

func (s *Server) handleDefinition(msg rpcMessage) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"position"`
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return
	}
	info, ok := s.findSymbol(p.TextDocument.URI, p.Position.Line, p.Position.Character, true)
	if !ok || info.DefSpan.Zero() || info.DefSpan.File == nil || !filepath.IsAbs(info.DefSpan.File.Name) {
		s.writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": nil})
		return
	}
	st := info.DefSpan.StartPos()
	en := info.DefSpan.EndPos()
	s.writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"result": map[string]any{
			"uri": pathToURI(info.DefSpan.File.Name),
			"range": map[string]any{
				"start": map[string]int{"line": max(0, st.Line-1), "character": max(0, st.Col-1)},
				"end":   map[string]int{"line": max(0, en.Line-1), "character": max(0, en.Col-1)},
			},
		},
	})
}

func (s *Server) handleSymbols(msg rpcMessage) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return
	}
	syms := make([]map[string]any, 0)
	ds, ok := s.docs[p.TextDocument.URI]
	if !ok || ds.ast == nil {
		s.writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": syms})
		return
	}
	for _, d := range ds.ast.Decls {
		var name string
		kind := 12 // Function
		switch x := d.(type) {
		case *ast.FnDecl:
			name = x.Name
			kind = 12
		case *ast.TypeDecl:
			name = x.Name
			kind = 23 // Struct
		case *ast.TraitDecl:
			name = x.Name
			kind = 11 // Interface
		case *ast.EffectDecl:
			name = x.Name
			kind = 11
		case *ast.TestDecl:
			name = "test: " + x.Name
			kind = 12
		default:
			continue
		}
		sp := d.GetSpan()
		st := sp.StartPos()
		en := sp.EndPos()
		r := map[string]any{
			"start": map[string]int{"line": max(0, st.Line-1), "character": max(0, st.Col-1)},
			"end":   map[string]int{"line": max(0, en.Line-1), "character": max(0, en.Col-1)},
		}
		syms = append(syms, map[string]any{
			"name":           name,
			"kind":           kind,
			"range":          r,
			"selectionRange": r,
		})
	}
	s.writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": syms})
}

func (s *Server) handleFormatting(msg rpcMessage) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return
	}
	ds, ok := s.docs[p.TextDocument.URI]
	if !ok {
		s.writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": []any{}})
		return
	}
	formatted, bag := vfmt.Format(ds.path, ds.text)
	if bag.HasErrors() || formatted == ds.text {
		s.writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": []any{}})
		return
	}
	lines := strings.Count(ds.text, "\n")
	lastNL := strings.LastIndex(ds.text, "\n")
	endChar := len(ds.text)
	if lastNL >= 0 {
		endChar = len(ds.text) - lastNL - 1
	}
	s.writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"result": []map[string]any{
			{
				"range": map[string]any{
					"start": map[string]int{"line": 0, "character": 0},
					"end":   map[string]int{"line": lines, "character": endChar},
				},
				"newText": formatted,
			},
		},
	})
}
