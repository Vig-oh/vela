// Package diag renders human-centered, multi-span compiler diagnostics with hints.
package diag

import (
	"fmt"
	"os"
	"strings"

	"vela/internal/span"
)

// Severity describes the diagnostic level.
type Severity int

const (
	Error Severity = iota
	Warning
	Note
)

func (s Severity) label() string {
	switch s {
	case Error:
		return "error"
	case Warning:
		return "warning"
	default:
		return "note"
	}
}

// Label attaches a message to a specific source span.
type Label struct {
	Span    span.Span
	Message string
	Primary bool
}

// Diagnostic represents a single structured compiler message.
type Diagnostic struct {
	Severity Severity
	Code     string
	Message  string
	Labels   []Label
	Notes    []string
	Hint     string
}

// Bag collects diagnostics across compiler passes.
type Bag struct {
	Items []Diagnostic
}

// Add appends a diagnostic.
func (b *Bag) Add(d Diagnostic) {
	b.Items = append(b.Items, d)
}

// Errorf adds a primary error diagnostic.
func (b *Bag) Errorf(sp span.Span, code, format string, args ...any) {
	d := Diagnostic{
		Severity: Error,
		Code:     code,
		Message:  fmt.Sprintf(format, args...),
	}
	if !sp.Zero() {
		d.Labels = append(d.Labels, Label{Span: sp, Primary: true})
	}
	b.Items = append(b.Items, d)
}

// ErrorWithLabel adds an error diagnostic with a labeled primary span.
func (b *Bag) ErrorWithLabel(sp span.Span, code, msg, label string) {
	d := Diagnostic{
		Severity: Error,
		Code:     code,
		Message:  msg,
	}
	if !sp.Zero() {
		d.Labels = append(d.Labels, Label{Span: sp, Message: label, Primary: true})
	}
	b.Items = append(b.Items, d)
}

// Warnf adds a warning diagnostic.
func (b *Bag) Warnf(sp span.Span, code, format string, args ...any) {
	d := Diagnostic{
		Severity: Warning,
		Code:     code,
		Message:  fmt.Sprintf(format, args...),
	}
	if !sp.Zero() {
		d.Labels = append(d.Labels, Label{Span: sp, Primary: true})
	}
	b.Items = append(b.Items, d)
}

// HasErrors reports whether any Error diagnostics have been recorded.
func (b *Bag) HasErrors() bool {
	for _, d := range b.Items {
		if d.Severity == Error {
			return true
		}
	}
	return false
}

// ErrorCount returns the number of Error diagnostics.
func (b *Bag) ErrorCount() int {
	n := 0
	for _, d := range b.Items {
		if d.Severity == Error {
			n++
		}
	}
	return n
}

// Merge appends all diagnostics from other into b.
func (b *Bag) Merge(other *Bag) {
	if other == nil {
		return
	}
	b.Items = append(b.Items, other.Items...)
}

// UseColor returns true if ANSI colors should be enabled by default.
func UseColor() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// Render formats a single diagnostic into readable source-snippet text.
func (d Diagnostic) Render(color bool) string {
	var sb strings.Builder

	cReset, cBold, cBlue, cPrimary, cHint := "", "", "", "", ""
	if color {
		cReset = "\x1b[0m"
		cBold = "\x1b[1m"
		cBlue = "\x1b[36m"
		cHint = "\x1b[32m"
		switch d.Severity {
		case Error:
			cPrimary = "\x1b[31m"
		case Warning:
			cPrimary = "\x1b[33m"
		default:
			cPrimary = "\x1b[36m"
		}
	}

	sb.WriteString(cBold + cPrimary + d.Severity.label())
	if d.Code != "" {
		sb.WriteString("[" + d.Code + "]")
	}
	sb.WriteString(cReset + cBold + ": " + d.Message + cReset + "\n")

	for i, lbl := range d.Labels {
		if lbl.Span.Zero() {
			continue
		}
		start := lbl.Span.StartPos()
		end := lbl.Span.EndPos()
		gutterWidth := len(fmt.Sprintf("%d", start.Line))
		if gutterWidth < 2 {
			gutterWidth = 2
		}
		pad := strings.Repeat(" ", gutterWidth)

		arrow := "-->"
		if i > 0 && !lbl.Primary {
			arrow = ":::"
		}
		fmt.Fprintf(&sb, "%s%s%s %s:%d:%d%s\n", pad, cBlue, arrow, lbl.Span.File.Name, start.Line, start.Col, cReset)
		fmt.Fprintf(&sb, "%s %s|%s\n", pad, cBlue, cReset)

		lineText := lbl.Span.File.LineText(start.Line)
		fmt.Fprintf(&sb, "%s%*d |%s %s\n", cBlue, gutterWidth, start.Line, cReset, lineText)

		caretCol := start.Col - 1
		if caretCol < 0 {
			caretCol = 0
		}
		caretLen := 1
		if end.Line == start.Line && end.Col > start.Col {
			caretLen = end.Col - start.Col
		} else if end.Line > start.Line && len(lineText) > caretCol {
			caretLen = len(lineText) - caretCol
		}
		if caretLen < 1 {
			caretLen = 1
		}

		marker := "^"
		colColor := cPrimary
		if !lbl.Primary {
			marker = "-"
			colColor = cBlue
		}
		fmt.Fprintf(&sb, "%s %s|%s %s%s%s%s", pad, cBlue, cReset, strings.Repeat(" ", caretCol), colColor+cBold, strings.Repeat(marker, caretLen), cReset)
		if lbl.Message != "" {
			sb.WriteString(" " + colColor + lbl.Message + cReset)
		}
		sb.WriteString("\n")
	}

	for _, note := range d.Notes {
		fmt.Fprintf(&sb, "  %s= note:%s %s\n", cBlue+cBold, cReset, note)
	}
	if d.Hint != "" {
		fmt.Fprintf(&sb, "  %s= try this:%s %s\n", cHint+cBold, cReset, d.Hint)
	}
	return sb.String()
}

// RenderAll renders every diagnostic in the bag.
func (b *Bag) RenderAll(color bool) string {
	var sb strings.Builder
	for i, d := range b.Items {
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(d.Render(color))
	}
	return sb.String()
}

// Suggest finds the closest candidate name within edit distance <= maxDist.
func Suggest(target string, candidates []string) string {
	best := ""
	bestDist := 3 // suggest only if distance <= 2 (or 1 for very short names)
	if len(target) <= 3 {
		bestDist = 2
	}
	for _, c := range candidates {
		if c == target {
			continue
		}
		d := levenshtein(strings.ToLower(target), strings.ToLower(c))
		if d < bestDist {
			bestDist = d
			best = c
		}
	}
	return best
}

func levenshtein(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}
