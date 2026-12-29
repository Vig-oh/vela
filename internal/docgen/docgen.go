// Package docgen renders clean Markdown and standalone HTML API documentation
// from Vela /// doc comments, signatures, and algebraic effect rows.
package docgen

import (
	"fmt"
	"html"
	"strings"

	"vela/internal/ast"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/types"
)

// RenderMarkdown produces Markdown API documentation for a module.
func RenderMarkdown(mod *resolve.Module, checked *typecheck.CheckResult) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Module `%s`\n\n", mod.ID)
	if mod.AST == nil {
		return sb.String()
	}

	var typesList []*ast.TypeDecl
	var effectsList []*ast.EffectDecl
	var traitsList []*ast.TraitDecl
	var fnsList []*ast.FnDecl
	for _, d := range mod.AST.Decls {
		switch x := d.(type) {
		case *ast.TypeDecl:
			if x.Pub {
				typesList = append(typesList, x)
			}
		case *ast.EffectDecl:
			if x.Pub {
				effectsList = append(effectsList, x)
			}
		case *ast.TraitDecl:
			if x.Pub {
				traitsList = append(traitsList, x)
			}
		case *ast.FnDecl:
			if x.Pub {
				fnsList = append(fnsList, x)
			}
		}
	}

	if len(typesList) > 0 {
		sb.WriteString("## Types\n\n")
		for _, td := range typesList {
			tps := ""
			if len(td.TypeParams) > 0 {
				tps = "[" + strings.Join(td.TypeParams, ", ") + "]"
			}
			fmt.Fprintf(&sb, "### `type %s%s`\n\n", td.Name, tps)
			if td.Doc != "" {
				sb.WriteString(td.Doc + "\n\n")
			}
			switch td.Kind {
			case ast.TypeSum:
				sb.WriteString("```vela\ntype " + td.Name + tps + ":\n")
				for _, v := range td.Variants {
					sb.WriteString("    " + v.Name)
					if len(v.Fields) > 0 {
						parts := make([]string, len(v.Fields))
						for i, f := range v.Fields {
							if f.Name != "" {
								parts[i] = f.Name + ": " + astTypeStr(f.Type)
							} else {
								parts[i] = astTypeStr(f.Type)
							}
						}
						sb.WriteString("(" + strings.Join(parts, ", ") + ")")
					}
					sb.WriteByte('\n')
				}
				sb.WriteString("```\n\n")
			case ast.TypeRecord:
				sb.WriteString("```vela\ntype " + td.Name + tps + ":\n")
				for _, f := range td.Fields {
					fmt.Fprintf(&sb, "    %s: %s\n", f.Name, astTypeStr(f.Type))
				}
				sb.WriteString("```\n\n")
			case ast.TypeAlias:
				fmt.Fprintf(&sb, "```vela\ntype %s%s = %s\n```\n\n", td.Name, tps, astTypeStr(td.Target))
			case ast.TypeDistinct:
				fmt.Fprintf(&sb, "```vela\ntype %s%s = distinct %s\n```\n\n", td.Name, tps, astTypeStr(td.Target))
			}
		}
	}

	if len(effectsList) > 0 {
		sb.WriteString("## Effects\n\n")
		for _, ed := range effectsList {
			tps := ""
			if len(ed.TypeParams) > 0 {
				tps = "[" + strings.Join(ed.TypeParams, ", ") + "]"
			}
			fmt.Fprintf(&sb, "### `effect %s%s`\n\n", ed.Name, tps)
			if ed.Doc != "" {
				sb.WriteString(ed.Doc + "\n\n")
			}
			sb.WriteString("```vela\neffect " + ed.Name + tps + ":\n")
			for _, op := range ed.Ops {
				fmt.Fprintf(&sb, "    %s\n", fnSigStr(op, checked, mod.ID))
			}
			sb.WriteString("```\n\n")
		}
	}

	if len(traitsList) > 0 {
		sb.WriteString("## Traits\n\n")
		for _, tr := range traitsList {
			tps := ""
			if len(tr.TypeParams) > 0 {
				tps = "[" + strings.Join(tr.TypeParams, ", ") + "]"
			}
			fmt.Fprintf(&sb, "### `trait %s%s`\n\n", tr.Name, tps)
			if tr.Doc != "" {
				sb.WriteString(tr.Doc + "\n\n")
			}
			if len(tr.Methods) > 0 {
				sb.WriteString("```vela\ntrait " + tr.Name + tps + ":\n")
				for _, m := range tr.Methods {
					fmt.Fprintf(&sb, "    %s\n", fnSigStr(m, checked, mod.ID))
				}
				sb.WriteString("```\n\n")
			}
		}
	}

	if len(fnsList) > 0 {
		sb.WriteString("## Functions\n\n")
		for _, fn := range fnsList {
			sig := fnSigStr(fn, checked, mod.ID)
			fmt.Fprintf(&sb, "### `%s`\n\n```vela\npub %s\n```\n\n", fn.Name, sig)
			if fn.Doc != "" {
				sb.WriteString(fn.Doc + "\n\n")
			}
		}
	}

	return sb.String()
}

// RenderHTML produces a standalone styled HTML documentation page for a module.
func RenderHTML(mod *resolve.Module, checked *typecheck.CheckResult) string {
	md := RenderMarkdown(mod, checked)
	var body strings.Builder
	inCode := false
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "```") {
			if !inCode {
				body.WriteString("<pre><code>")
				inCode = true
			} else {
				body.WriteString("</code></pre>\n")
				inCode = false
			}
			continue
		}
		if inCode {
			body.WriteString(html.EscapeString(line) + "\n")
			continue
		}
		switch {
		case strings.HasPrefix(line, "# "):
			body.WriteString("<h1>" + html.EscapeString(line[2:]) + "</h1>\n")
		case strings.HasPrefix(line, "## "):
			body.WriteString("<h2>" + html.EscapeString(line[3:]) + "</h2>\n")
		case strings.HasPrefix(line, "### "):
			body.WriteString("<h3>" + html.EscapeString(line[4:]) + "</h3>\n")
		case strings.TrimSpace(line) != "":
			body.WriteString("<p>" + html.EscapeString(line) + "</p>\n")
		}
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Vela Docs — %s</title>
<style>
  :root { color-scheme: dark; }
  body { font-family: ui-sans-serif, system-ui, sans-serif; max-width: 820px; margin: 2.5rem auto; padding: 0 1.5rem; background: #0f1117; color: #e6edf3; line-height: 1.6; }
  h1 { border-bottom: 1px solid #30363d; padding-bottom: 0.5rem; color: #79c0ff; }
  h2 { margin-top: 2.2rem; color: #d2a8ff; border-bottom: 1px solid #21262d; padding-bottom: 0.25rem; }
  h3 { margin-top: 1.4rem; color: #ffa657; }
  pre { background: #161b22; border: 1px solid #30363d; border-radius: 8px; padding: 1rem; overflow-x: auto; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.92rem; }
  p { color: #c9d1d9; }
</style>
</head>
<body>
%s
</body>
</html>
`, html.EscapeString(mod.ID), body.String())
}

// GenerateFromFile loads, checks, and renders docs for a file path.
func GenerateFromFile(path string, asHTML bool) (string, *diag.Bag) {
	var bag diag.Bag
	prog := resolve.LoadFile(path, &bag)
	if bag.HasErrors() || prog == nil {
		return "", &bag
	}
	checked := typecheck.Check(prog, &bag)
	if asHTML {
		return RenderHTML(prog.Entry, checked), &bag
	}
	return RenderMarkdown(prog.Entry, checked), &bag
}

func fnSigStr(fn *ast.FnDecl, checked *typecheck.CheckResult, modID string) string {
	var ps []string
	for _, p := range fn.Params {
		s := p.Name
		if p.Type != nil {
			s += ": " + astTypeStr(p.Type)
		}
		ps = append(ps, s)
	}
	tps := ""
	if len(fn.TypeParams) > 0 {
		tps = "[" + strings.Join(fn.TypeParams, ", ") + "]"
	}
	sig := fmt.Sprintf("fn %s%s(%s)", fn.Name, tps, strings.Join(ps, ", "))
	if fn.ReturnType != nil {
		sig += " -> " + astTypeStr(fn.ReturnType)
	}
	if fn.Effects != nil {
		var es []string
		for _, r := range fn.Effects.Effects {
			name := r.Name
			if len(r.Args) > 0 {
				ap := make([]string, len(r.Args))
				for i, a := range r.Args {
					ap[i] = astTypeStr(a)
				}
				name += "[" + strings.Join(ap, ", ") + "]"
			}
			es = append(es, name)
		}
		if fn.Effects.Rest != "" {
			sig += " ! {" + strings.Join(es, ", ") + " | " + fn.Effects.Rest + "}"
		} else if len(es) == 1 {
			sig += " ! " + es[0]
		} else {
			sig += " ! {" + strings.Join(es, ", ") + "}"
		}
	} else if checked != nil {
		if info, ok := checked.Functions[modID+"."+fn.Name]; ok && info.Effects != nil {
			r := types.PruneRow(info.Effects)
			if len(r.Effects) > 0 {
				sig += " ! " + types.FormatRow(r)
			}
		}
	}
	return sig
}

func astTypeStr(t ast.TypeExpr) string {
	if t == nil {
		return "_"
	}
	switch x := t.(type) {
	case *ast.NamedType:
		if len(x.Args) == 0 {
			return x.Name
		}
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			parts[i] = astTypeStr(a)
		}
		return x.Name + "[" + strings.Join(parts, ", ") + "]"
	case *ast.OptType:
		return astTypeStr(x.Inner) + "?"
	case *ast.TupleType:
		parts := make([]string, len(x.Elems))
		for i, el := range x.Elems {
			parts[i] = astTypeStr(el)
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *ast.FnType:
		parts := make([]string, len(x.Params))
		for i, p := range x.Params {
			parts[i] = astTypeStr(p)
		}
		out := "fn(" + strings.Join(parts, ", ") + ") -> " + astTypeStr(x.Ret)
		if x.Effects != nil {
			var es []string
			for _, r := range x.Effects.Effects {
				name := r.Name
				if len(r.Args) > 0 {
					ap := make([]string, len(r.Args))
					for j, a := range r.Args {
						ap[j] = astTypeStr(a)
					}
					name += "[" + strings.Join(ap, ", ") + "]"
				}
				es = append(es, name)
			}
			if x.Effects.Rest != "" {
				out += " ! {" + strings.Join(es, ", ") + " | " + x.Effects.Rest + "}"
			} else if len(es) == 1 {
				out += " ! " + es[0]
			} else if len(es) > 1 {
				out += " ! {" + strings.Join(es, ", ") + "}"
			}
		}
		return out
	}
	return "_"
}
