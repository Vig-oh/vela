// Package span tracks source files, byte offsets, and line/column mappings.
package span

import (
	"fmt"
	"sort"
	"strings"
)

// File holds the contents and precomputed line start offsets of a source file.
type File struct {
	Name      string
	Content   string
	lineStart []int
}

// NewFile creates a File and indexes all newline offsets.
func NewFile(name, content string) *File {
	starts := []int{0}
	for i := 0; i < len(content); i++ {
		if content[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &File{
		Name:      name,
		Content:   content,
		lineStart: starts,
	}
}

// Span represents a half-open byte range [Start, End) within a File.
type Span struct {
	File  *File
	Start int
	End   int
}

// Zero returns true if the span has no associated file.
func (s Span) Zero() bool { return s.File == nil }

// Merge returns the smallest span covering both a and b (assuming same file).
func Merge(a, b Span) Span {
	if a.File == nil {
		return b
	}
	if b.File == nil {
		return a
	}
	start := a.Start
	if b.Start < start {
		start = b.Start
	}
	end := a.End
	if b.End > end {
		end = b.End
	}
	return Span{File: a.File, Start: start, End: end}
}

// Text returns the exact source substring covered by the span.
func (s Span) Text() string {
	if s.File == nil {
		return ""
	}
	start := clamp(s.Start, 0, len(s.File.Content))
	end := clamp(s.End, start, len(s.File.Content))
	return s.File.Content[start:end]
}

// Pos is a 1-based line and column coordinate.
type Pos struct {
	Line int
	Col  int
}

// Position converts a byte offset to a 1-based Line:Col position.
func (f *File) Position(offset int) Pos {
	if f == nil {
		return Pos{Line: 1, Col: 1}
	}
	offset = clamp(offset, 0, len(f.Content))
	idx := sort.Search(len(f.lineStart), func(i int) bool {
		return f.lineStart[i] > offset
	}) - 1
	if idx < 0 {
		idx = 0
	}
	return Pos{Line: idx + 1, Col: offset - f.lineStart[idx] + 1}
}

// StartPos returns the 1-based start position of s.
func (s Span) StartPos() Pos { return s.File.Position(s.Start) }

// EndPos returns the 1-based end position of s.
func (s Span) EndPos() Pos { return s.File.Position(s.End) }

// LineCount returns the total number of lines in the file.
func (f *File) LineCount() int { return len(f.lineStart) }

// LineText returns the 1-based line content without trailing newline/CR.
func (f *File) LineText(line int) string {
	if f == nil || line < 1 || line > len(f.lineStart) {
		return ""
	}
	start := f.lineStart[line-1]
	end := len(f.Content)
	if line < len(f.lineStart) {
		end = f.lineStart[line] - 1
	}
	text := f.Content[start:end]
	return strings.TrimSuffix(text, "\r")
}

// String formats the span location as file:line:col.
func (s Span) String() string {
	if s.File == nil {
		return "<unknown>"
	}
	p := s.StartPos()
	return fmt.Sprintf("%s:%d:%d", s.File.Name, p.Line, p.Col)
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
