package benchmarks

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/aymanbagabas/go-udiff"
	godebug "github.com/kylelemons/godebug/diff"
	mb0 "github.com/mb0/diff"
	gointernal "github.com/rogpeppe/go-internal/diff"
	"github.com/sergi/go-diff/diffmatchpatch"
	"znkr.io/diff"
	"znkr.io/diff/textdiff"
)

type Impl struct {
	Name    string
	Diff    func(x, y []byte) []byte
	MaxSize int // If >0, skip inputs with len(x)+len(y) > MaxSize.
}

var Impls = []Impl{
	{
		Name: "znkr",
		Diff: func(x, y []byte) []byte {
			return textdiff.Unified(x, y, textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y"))
		},
	},
	{
		Name: "znkr-minimal",
		Diff: func(x, y []byte) []byte {
			return textdiff.Unified(x, y, diff.Minimal(), textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y"))
		},
	},
	{
		Name: "znkr-fast",
		Diff: func(x, y []byte) []byte {
			return textdiff.Unified(x, y, diff.Fast(), textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y"))
		},
	},
	{
		Name: "go-internal",
		Diff: func(x, y []byte) []byte {
			return gointernal.Diff("x", x, "y", y)
		},
	},
	{
		Name: "diffmatchpatch",
		Diff: func(x, y []byte) []byte {
			return appendDMP(nil, string(x), string(y))
		},
	},
	{
		Name:    "godebug",
		MaxSize: 64 << 10,
		Diff: func(x, y []byte) []byte {
			return appendGodebug(nil, godebug.Diff(string(x), string(y)))
		},
	},
	{
		Name: "mb0",
		Diff: func(x, y []byte) []byte {
			return appendMb0(nil, x, y)
		},
	},
	{
		Name: "udiff",
		Diff: func(x, y []byte) []byte {
			return []byte(udiff.Unified("x", "y", string(x), string(y)))
		},
	},
}

func appendDMP(dst []byte, x, y string) []byte {
	dmp := diffmatchpatch.New()
	rx, ry, lineArray := dmp.DiffLinesToRunes(x, y)
	diffs := dmp.DiffMainRunes(rx, ry, false)
	diffs = dmp.DiffCharsToLines(diffs, lineArray)

	counts := make([]int, len(diffs))
	hasChange := false
	for i, d := range diffs {
		counts[i] = countLinesStr(d.Text)
		if d.Type != diffmatchpatch.DiffEqual && counts[i] > 0 {
			hasChange = true
		}
	}
	if !hasChange {
		return dst
	}

	aPos := make([]int, len(diffs)+1)
	bPos := make([]int, len(diffs)+1)
	for k, d := range diffs {
		aPos[k+1], bPos[k+1] = aPos[k], bPos[k]
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			aPos[k+1] += counts[k]
			bPos[k+1] += counts[k]
		case diffmatchpatch.DiffDelete:
			aPos[k+1] += counts[k]
		case diffmatchpatch.DiffInsert:
			bPos[k+1] += counts[k]
		}
	}

	dst = append(dst, "--- x\n+++ y\n"...)
	const ctx = 3
	for i := 0; i < len(diffs); {
		for i < len(diffs) && (diffs[i].Type == diffmatchpatch.DiffEqual || counts[i] == 0) {
			i++
		}
		if i == len(diffs) {
			break
		}
		j := i + 1
		for j < len(diffs) {
			if diffs[j].Type != diffmatchpatch.DiffEqual {
				j++
				continue
			}
			eqEnd, eqLines := j, 0
			for eqEnd < len(diffs) && diffs[eqEnd].Type == diffmatchpatch.DiffEqual {
				eqLines += counts[eqEnd]
				eqEnd++
			}
			if eqEnd == len(diffs) || eqLines > 2*ctx {
				break
			}
			j = eqEnd
		}
		lead := 0
		if i > 0 && diffs[i-1].Type == diffmatchpatch.DiffEqual {
			lead = min(ctx, counts[i-1])
		}
		trail := 0
		if j < len(diffs) && diffs[j].Type == diffmatchpatch.DiffEqual {
			trail = min(ctx, counts[j])
		}
		a0, b0 := aPos[i]-lead, bPos[i]-lead
		a1, b1 := aPos[j]+trail, bPos[j]+trail
		aLen, bLen := a1-a0, b1-b0
		aStart, bStart := a0+1, b0+1
		if aLen == 0 {
			aStart = a0
		}
		if bLen == 0 {
			bStart = b0
		}
		dst = appendHunkHeader(dst, aStart, aLen, bStart, bLen)
		if lead > 0 {
			dst = appendTailLinesStr(dst, ' ', diffs[i-1].Text, counts[i-1]-lead)
		}
		for _, d := range diffs[i:j] {
			var prefix byte
			switch d.Type {
			case diffmatchpatch.DiffInsert:
				prefix = '+'
			case diffmatchpatch.DiffDelete:
				prefix = '-'
			case diffmatchpatch.DiffEqual:
				prefix = ' '
			}
			dst = appendLinesStr(dst, prefix, d.Text)
		}
		if trail > 0 {
			dst = appendHeadLinesStr(dst, ' ', diffs[j].Text, trail)
		}
		i = j
	}
	return dst
}

func appendMb0(dst, x, y []byte) []byte {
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

	dst = append(dst, "--- x\n+++ y\n"...)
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

// appendGodebug wraps the full-file diff output of godebug.Diff as a single
// unified hunk.
func appendGodebug(dst []byte, raw string) []byte {
	if len(raw) == 0 {
		return dst
	}
	var n, m int
	for line := range strings.Lines(raw) {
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
	dst = append(dst, "--- x\n+++ y\n"...)
	dst = appendHunkHeader(dst, min(n, 1), n, min(m, 1), m)
	dst = append(dst, raw...)
	if raw[len(raw)-1] != '\n' {
		dst = append(dst, '\n')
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

func appendLinesStr(dst []byte, prefix byte, s string) []byte {
	for line := range strings.Lines(s) {
		dst = append(dst, prefix)
		dst = append(dst, line...)
		if len(line) == 0 || line[len(line)-1] != '\n' {
			dst = append(dst, '\n')
		}
	}
	return dst
}

func appendHeadLinesStr(dst []byte, prefix byte, s string, n int) []byte {
	for line := range strings.Lines(s) {
		if n == 0 {
			break
		}
		dst = append(dst, prefix)
		dst = append(dst, line...)
		if len(line) == 0 || line[len(line)-1] != '\n' {
			dst = append(dst, '\n')
		}
		n--
	}
	return dst
}

func appendTailLinesStr(dst []byte, prefix byte, s string, skip int) []byte {
	off := 0
	for range skip {
		i := strings.IndexByte(s[off:], '\n')
		if i < 0 {
			return dst
		}
		off += i + 1
	}
	return appendLinesStr(dst, prefix, s[off:])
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

type mb0lines struct {
	x [][]byte
	y [][]byte
}

func (d mb0lines) Equal(i, j int) bool { return bytes.Equal(d.x[i], d.y[j]) }
