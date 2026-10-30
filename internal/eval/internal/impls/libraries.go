package impls

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aymanbagabas/go-udiff"
	godebug "github.com/kylelemons/godebug/diff"
	mb0 "github.com/mb0/diff"
	gointernal "github.com/rogpeppe/go-internal/diff"
	"github.com/sergi/go-diff/diffmatchpatch"
	"znkr.io/diff"
	"znkr.io/diff/textdiff"
)

// reuseBuf is the shared single-threaded output buffer reused across calls in
// eval by implementations that support appending to a caller buffer.
var reuseBuf = make([]byte, 0, 64<<10)

type Impl struct {
	Name      string
	Diff      func(x, y []byte) []byte
	ParseOpts []textdiff.ParseOption // Options of ParseUnified that reads the output of Diff.
	MaxSize   int                    // If >0, skip inputs with len(x)+len(y) > MaxSize.

	// BenchmarkFn times one single-threaded diff call in the library's native
	// input type (with output-buffer reuse where supported) and returns
	// (durationNs, editCount).
	BenchmarkFn func(old, new string, oldBytes, newBytes []byte) (int64, int)
}

// BenchmarkZnkr returns a single-threaded eval runner for textdiff.AppendUnified
// with opts, reusing an output buffer across calls.
func BenchmarkZnkr(opts ...textdiff.Option) func(old, new string, oldBytes, newBytes []byte) (int64, int) {
	buf := make([]byte, 0, 64<<10)
	return func(old, new string, _, _ []byte) (int64, int) {
		t0 := time.Now()
		buf = textdiff.AppendUnified(buf[:0], old, new, opts...)
		dt := time.Since(t0).Nanoseconds()
		return dt, countUnifiedEditsBytes(buf)
	}
}

// Impls lists the Go diff implementations compared by [BenchmarkCorpus].
// "znkr" and "znkr-minimal" enable IndentHeuristic and UnifiedHeader to match
// Go libraries (such as go-internal and udiff) that emit file headers; by
// contrast, eval compares raw "znkr" separately from "znkr-indent" without
// file headers to isolate indent-heuristic overhead against C/Rust FFI engines.
var Impls = []Impl{
	{
		Name: "znkr",
		Diff: func(x, y []byte) []byte {
			return textdiff.Unified(x, y, textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y"))
		},
		BenchmarkFn: BenchmarkZnkr(textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y")),
	},
	{
		Name: "znkr-minimal",
		Diff: func(x, y []byte) []byte {
			return textdiff.Unified(x, y, diff.Minimal(), textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y"))
		},
		BenchmarkFn: BenchmarkZnkr(diff.Minimal(), textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y")),
	},
	{
		Name: "go-internal",
		Diff: func(x, y []byte) []byte {
			return gointernal.Diff("x", x, "y", y)
		},
		BenchmarkFn: func(_, _ string, oldBytes, newBytes []byte) (int64, int) {
			t0 := time.Now()
			u := gointernal.Diff("x", oldBytes, "y", newBytes)
			dt := time.Since(t0).Nanoseconds()
			return dt, countUnifiedEditsBytes(u)
		},
	},
	{
		Name:    "diffmatchpatch",
		MaxSize: 64 << 10,
		Diff: func(x, y []byte) []byte {
			return appendDMP(nil, string(x), string(y))
		},
		BenchmarkFn: func(old, new string, _, _ []byte) (int64, int) {
			t0 := time.Now()
			reuseBuf = appendDMP(reuseBuf[:0], old, new)
			dt := time.Since(t0).Nanoseconds()
			return dt, countUnifiedEditsBytes(reuseBuf)
		},
		ParseOpts: []textdiff.ParseOption{textdiff.ParseHeaderless()},
	},
	{
		Name:    "godebug",
		MaxSize: 64 << 10,
		Diff: func(x, y []byte) []byte {
			return hunk([]byte(godebug.Diff(string(x), string(y))))
		},
		BenchmarkFn: func(old, new string, _, _ []byte) (int64, int) {
			t0 := time.Now()
			u := godebug.Diff(old, new)
			dt := time.Since(t0).Nanoseconds()
			return dt, countRawEdits(u)
		},
		ParseOpts: []textdiff.ParseOption{textdiff.ParseHeaderless()},
	},
	{
		Name:    "mb0",
		MaxSize: 64 << 10,
		Diff: func(x, y []byte) []byte {
			return appendMb0(nil, x, y)
		},
		BenchmarkFn: func(_, _ string, oldBytes, newBytes []byte) (int64, int) {
			t0 := time.Now()
			reuseBuf = appendMb0(reuseBuf[:0], oldBytes, newBytes)
			dt := time.Since(t0).Nanoseconds()
			return dt, countUnifiedEditsBytes(reuseBuf)
		},
		ParseOpts: []textdiff.ParseOption{textdiff.ParseHeaderless()},
	},
	{
		Name: "udiff",
		Diff: func(x, y []byte) []byte {
			return []byte(udiff.Unified("x", "y", string(x), string(y)))
		},
		BenchmarkFn: func(old, new string, _, _ []byte) (int64, int) {
			t0 := time.Now()
			u := udiff.Unified("x", "y", old, new)
			dt := time.Since(t0).Nanoseconds()
			return dt, countUnifiedEdits(u)
		},
		// udiff writes hunks that overlap in y.
		ParseOpts: []textdiff.ParseOption{textdiff.ParseLenient()},
	},
}

func countUnifiedEditsBytes(u []byte) int {
	edits := 0
	inHunk := false
	for line := range bytes.Lines(u) {
		if bytes.HasPrefix(line, []byte("@@")) {
			inHunk = true
		} else if inHunk && len(line) > 0 && (line[0] == '+' || line[0] == '-') {
			edits++
		}
	}
	return edits
}

func countUnifiedEdits(u string) int {
	edits := 0
	inHunk := false
	for line := range strings.Lines(u) {
		if strings.HasPrefix(line, "@@") {
			inHunk = true
		} else if inHunk && len(line) > 0 && (line[0] == '+' || line[0] == '-') {
			edits++
		}
	}
	return edits
}

func countRawEdits(u string) int {
	edits := 0
	for line := range strings.Lines(u) {
		if len(line) > 0 && (line[0] == '+' || line[0] == '-') {
			edits++
		}
	}
	return edits
}

func appendDMP(dst []byte, x, y string) []byte {
	dmp := diffmatchpatch.New()
	rx, ry, lineArray := dmp.DiffLinesToRunes(x, y)
	diffs := dmp.DiffMainRunes(rx, ry, false)
	diffs = dmp.DiffCharsToLines(diffs, lineArray)

	hasChange := false
	for _, d := range diffs {
		if d.Type != diffmatchpatch.DiffEqual {
			hasChange = true
			break
		}
	}
	if !hasChange {
		return dst
	}

	// Count lines for a single unified header up front so we never re-scan or
	// re-copy the formatted output.
	var n, m int
	for _, d := range diffs {
		c := countLinesStr(d.Text)
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			n += c
			m += c
		case diffmatchpatch.DiffDelete:
			n += c
		case diffmatchpatch.DiffInsert:
			m += c
		}
	}
	dst = appendHunkHeader(dst, min(n, 1), n, min(m, 1), m)
	for _, d := range diffs {
		var prefix byte
		switch d.Type {
		case diffmatchpatch.DiffInsert:
			prefix = '+'
		case diffmatchpatch.DiffDelete:
			prefix = '-'
		case diffmatchpatch.DiffEqual:
			prefix = ' '
		}
		for line := range strings.Lines(d.Text) {
			dst = append(dst, prefix)
			dst = append(dst, line...)
			if len(line) == 0 || line[len(line)-1] != '\n' {
				dst = append(dst, '\n')
			}
		}
	}
	return dst
}

func appendMb0(dst []byte, x, y []byte) []byte {
	d := mb0lines{
		x: bytes.SplitAfter(x, []byte("\n")),
		y: bytes.SplitAfter(y, []byte("\n")),
	}
	if len(d.x) > 0 && len(d.x[len(d.x)-1]) == 0 {
		d.x = d.x[:len(d.x)-1]
	}
	if len(d.y) > 0 && len(d.y[len(d.y)-1]) == 0 {
		d.y = d.y[:len(d.y)-1]
	}
	changes := mb0.Diff(len(d.x), len(d.y), d)
	if len(changes) == 0 {
		return dst
	}

	const ctx = 3
	for i := 0; i < len(changes); {
		j := i + 1
		for j < len(changes) && changes[j].A-(changes[j-1].A+changes[j-1].Del) <= 2*ctx {
			j++
		}
		a0 := max(0, changes[i].A-ctx)
		b0 := max(0, changes[i].B-ctx)
		last := changes[j-1]
		a1 := min(len(d.x), last.A+last.Del+ctx)
		b1 := min(len(d.y), last.B+last.Ins+ctx)

		aLen, bLen := a1-a0, b1-b0
		aStart, bStart := a0+1, b0+1
		if aLen == 0 {
			aStart = a0
		}
		if bLen == 0 {
			bStart = b0
		}
		dst = appendHunkHeader(dst, aStart, aLen, bStart, bLen)

		a := a0
		for _, ch := range changes[i:j] {
			for a < ch.A {
				dst = appendLineBytes(dst, ' ', d.x[a])
				a++
			}
			for k := range ch.Del {
				dst = appendLineBytes(dst, '-', d.x[ch.A+k])
				a++
			}
			for k := range ch.Ins {
				dst = appendLineBytes(dst, '+', d.y[ch.B+k])
			}
		}
		for a < a1 {
			dst = appendLineBytes(dst, ' ', d.x[a])
			a++
		}
		i = j
	}
	return dst
}

func appendLineBytes(dst []byte, prefix byte, line []byte) []byte {
	dst = append(dst, prefix)
	dst = append(dst, line...)
	if len(line) == 0 || line[len(line)-1] != '\n' {
		dst = append(dst, '\n')
	}
	return dst
}

func appendHunkHeader(dst []byte, aStart, aLen, bStart, bLen int) []byte {
	dst = append(dst, "@@ -"...)
	dst = strconv.AppendInt(dst, int64(aStart), 10)
	if aLen != 1 {
		dst = append(dst, ',')
		dst = strconv.AppendInt(dst, int64(aLen), 10)
	}
	dst = append(dst, " +"...)
	dst = strconv.AppendInt(dst, int64(bStart), 10)
	if bLen != 1 {
		dst = append(dst, ',')
		dst = strconv.AppendInt(dst, int64(bLen), 10)
	}
	return append(dst, " @@\n"...)
}

func countLinesStr(s string) int {
	if len(s) == 0 {
		return 0
	}
	n := strings.Count(s, "\n")
	if s[len(s)-1] != '\n' {
		n++
	}
	return n
}

// hunk returns body, a diff of every line of x and y, as one hunk of a unified
// diff.
func hunk(body []byte) []byte {
	if len(body) == 0 {
		return nil
	}
	// godebug ends body with a context line without a newline.
	if body[len(body)-1] != '\n' {
		body = append(body, '\n')
	}
	var n, m int
	for line := range bytes.Lines(body) {
		switch line[0] {
		case ' ':
			n++
			m++
		case '-':
			n++
		case '+':
			m++
		}
	}
	header := fmt.Appendf(nil, "@@ -%d,%d +%d,%d @@\n", min(n, 1), n, min(m, 1), m)
	return append(header, body...)
}

type mb0lines struct {
	x [][]byte
	y [][]byte
}

func (d mb0lines) Equal(i, j int) bool { return bytes.Equal(d.x[i], d.y[j]) }
