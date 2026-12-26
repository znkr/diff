// Copyright 2025 Florian Zenker (flo@znkr.io)
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package textdiff provides functions to efficiently compare text line-by-line.
//
// This package is specialized for text comparison and provides unified diff
// output like the Unix diff command. The main functions are [Hunks] for grouped
// changes, [Edits] for individual changes, and [Unified] for standard diff
// format output. [AppendUnified] and [WriteUnified] write the same output to a
// buffer or an [io.Writer].
//
// Performance: Typical runtime (~98% of real-world diffs) is linear in the
// input size O(B). Worst-case complexity is O(B + N^1.5 log N) time and O(N)
// working space (plus up to O(B) for formatted output in [Unified] and
// [AppendUnified]), where B is the total input byte length and N is the total
// number of lines in x and y. With [diff.Minimal], worst-case time complexity
// is O(B + ND) where D is the number of line edits.
package textdiff

import (
	"io"
	"math"
	"slices"
	"strconv"

	"znkr.io/diff"
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/impl"
	"znkr.io/diff/internal/indentheuristic"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/mem"
	"znkr.io/diff/internal/pool"
	"znkr.io/diff/internal/rvecs"
)

// Edit describes a single edit of a line-by-line diff.
//
// Line includes its trailing '\n', except for the final line of an input that
// does not end in '\n'.
//
//   - For Match, Line contains the matching line. LineNoX and LineNoY contain
//     the respective line numbers (zero-based) in the input.
//   - For Delete, Line contains the deleted line from x. LineNoX contains the
//     line number in x and LineNoY is -1.
//   - For Insert, Line contains the inserted line from y. LineNoY contains the
//     line number in y and LineNoX is -1.
type Edit[T string | []byte] struct {
	Op               diff.Op
	LineNoX, LineNoY int
	Line             T
}

// Hunk describes a sequence of consecutive edits. Line ranges are zero-based
// and half-open: [LineNoX, EndLineNoX) in x and [LineNoY, EndLineNoY) in y.
type Hunk[T string | []byte] struct {
	// Half-open line range [LineNoX, EndLineNoX) in x (zero-based).
	LineNoX, EndLineNoX int
	// Half-open line range [LineNoY, EndLineNoY) in y (zero-based).
	LineNoY, EndLineNoY int
	// Edits to transform x lines [LineNoX, EndLineNoX) to y lines
	// [LineNoY, EndLineNoY).
	Edits []Edit[T]
}

// Hunks compares the lines in x and y and returns the changes necessary to
// convert from one to the other.
//
// The output is a sequence of hunks that each describe a number of consecutive
// edits. Hunks include a number of matching lines before the first and after
// the last change. The number of lines can be configured using [diff.Context].
//
// If x and y are identical, the output has length zero.
//
// The Line of each edit is a subslice of x or y, so it changes when a []byte
// input does.
//
// The following options are supported: [diff.Context], [diff.Minimal],
// [IndentHeuristic]
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func Hunks[T string | []byte](x, y T, opts ...Option) []Hunk[T] {
	cfg := config.FromDiffOptions(opts, config.Context|config.Minimal|config.Fast|config.IndentHeuristic)
	d := diffLines(x, y, cfg)
	defer d.release()
	return hunks(&d, cfg)
}

func hunks[T string | []byte](d *lineDiff[T], cfg config.Diff) []Hunk[T] {
	rx, ry := d.rx, d.ry
	var buf [16]rvecs.Hunk
	hs := rvecs.AppendHunks(buf[:0], rx, ry, cfg.Context)
	if len(hs) == 0 {
		return nil
	}
	// Count the edits to preallocate the return values.
	nedits := 0
	for _, hunk := range hs {
		nedits += hunk.Edits
	}

	eout := make([]Edit[T], nedits)
	hout := make([]Hunk[T], len(hs))
	xin, yin := d.xin, d.yin
	ei := 0
	for hi, hunk := range hs {
		eStart := ei
		ei = fillLineEdits(eout, ei, rx, ry, xin, yin, &d.x, &d.y, hunk.Block)
		hout[hi] = Hunk[T]{
			LineNoX:    hunk.X0,
			EndLineNoX: hunk.X1,
			LineNoY:    hunk.Y0,
			EndLineNoY: hunk.Y1,
			Edits:      eout[eStart:ei:ei],
		}
	}
	return hout
}

// Edits compares the lines in x and y and returns the changes necessary to
// convert from one to the other.
//
// Edits returns edits for every line in the input. If x and y are identical,
// the output will consist of a match edit for every input line.
//
// The Line of each edit is a subslice of x or y, so it changes when a []byte
// input does.
//
// The following options are supported: [diff.Minimal], [IndentHeuristic]
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func Edits[T string | []byte](x, y T, opts ...Option) []Edit[T] {
	cfg := config.FromDiffOptions(opts, config.Minimal|config.Fast|config.IndentHeuristic)
	d := diffLines(x, y, cfg)
	defer d.release()
	return edits(&d)
}

func edits[T string | []byte](d *lineDiff[T]) []Edit[T] {
	rx, ry := d.rx, d.ry
	nedits := rvecs.EditsLen(rx, ry)
	if nedits == 0 {
		return nil
	}

	n, m := rx.Len()-1, ry.Len()-1
	eout := make([]Edit[T], nedits)
	fillLineEdits(eout, 0, rx, ry, d.xin, d.yin, &d.x, &d.y, block.Make(0, 0, n, m))
	return eout
}

func fillLineEdits[T string | []byte](eout []Edit[T], ei int, rx, ry rvecs.Vec, xin, yin T, xl, yl *lines.Lines, b block.Block) int {
	start := ei
	for c := rvecs.NewCursor(b); c.Step(rx, ry); {
		if c.S0 < c.S1 {
			_, offs := xl.Offsets(c.S0, c.S1)
			for k := range c.S1 - c.S0 {
				eout[ei] = Edit[T]{Op: diff.Delete, Line: xin[offs[k]:offs[k+1]], LineNoX: c.S0 + k, LineNoY: -1}
				ei++
			}
		}
		if c.T0 < c.T1 {
			_, offs := yl.Offsets(c.T0, c.T1)
			for k := range c.T1 - c.T0 {
				eout[ei] = Edit[T]{Op: diff.Insert, Line: yin[offs[k]:offs[k+1]], LineNoX: -1, LineNoY: c.T0 + k}
				ei++
			}
		}
		if c.MK > 0 {
			_, offs := xl.Offsets(c.MS, c.MS+c.MK)
			for k := range c.MK {
				eout[ei] = Edit[T]{Op: diff.Match, Line: xin[offs[k]:offs[k+1]], LineNoX: c.MS + k, LineNoY: c.MT + k}
				ei++
			}
		}
	}
	if bs, ok := any(eout[start:ei]).([]Edit[[]byte]); ok {
		for i := range bs {
			bs[i].Line = slices.Clip(bs[i].Line)
		}
	}
	return ei
}

const (
	prefixMatch  = ' '
	prefixDelete = '-'
	prefixInsert = '+'
)

const missingNewline = "\n\\ No newline at end of file\n"

// Unified compares the lines in x and y and returns the changes necessary to
// convert from one to the other in unified format. If x and y are identical, it
// returns the zero value ("" or nil).
//
// The following options are supported: [diff.Context], [diff.Minimal],
// [IndentHeuristic], [TerminalColors], [UnifiedHeader]
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func Unified[T string | []byte](x, y T, opts ...Option) T {
	out, _ := formatUnified(nil, nil, x, y, opts)
	return mem.Own[T](out)
}

// AppendUnified is [Unified], but it appends the output to dst and returns the
// extended buffer. If x and y are identical, it returns dst.
//
// The following options are supported: [diff.Context], [diff.Minimal],
// [IndentHeuristic], [TerminalColors], [UnifiedHeader]
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func AppendUnified[T string | []byte](dst []byte, x, y T, opts ...Option) []byte {
	out, _ := formatUnified(dst, nil, x, y, opts)
	return out
}

// WriteUnified is [Unified], but it writes the output to w. It buffers the
// output and writes it in chunks of about 32 KiB, so w doesn't need to be
// buffered. If x and y are identical, it doesn't write anything. It stops at
// the first error from w and returns it. WriteUnified panics if w is nil.
//
// The following options are supported: [diff.Context], [diff.Minimal],
// [IndentHeuristic], [TerminalColors], [UnifiedHeader]
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func WriteUnified[T string | []byte](w io.Writer, x, y T, opts ...Option) error {
	if w == nil {
		panic("textdiff: nil writer")
	}
	buf := pool.Bytes.GetUncleared(flushSize)
	out := buf[:0]
	// An io.Writer must not retain the slice it's given, so the buffer can go
	// back to the pool even if formatUnified or w.Write panics.
	defer func() {
		pool.Bytes.Put(out)
		if cap(out) != cap(buf) {
			pool.Bytes.Put(buf)
		}
	}()
	var err error
	out, err = formatUnified(out, w, x, y, opts)
	if err == nil && len(out) > 0 {
		_, err = w.Write(out)
	}
	return err
}

// flushSize is the number of buffered bytes at which WriteUnified writes to its
// writer.
const flushSize = 32 << 10

// formatUnified appends the changes necessary to convert x into y in unified
// format to dst and returns the extended buffer. If w is not nil, it writes the
// buffer to w and empties it whenever it holds at least flushSize bytes, and
// returns the first error from w.
func formatUnified[T string | []byte](dst []byte, w io.Writer, x, y T, opts []Option) ([]byte, error) {
	flushAt := math.MaxInt
	if w != nil {
		flushAt = flushSize
	}

	cfg := config.FromDiffOptions(opts, config.Context|config.Minimal|config.Fast|config.IndentHeuristic|config.TerminalColors|config.UnifiedHeader)

	d := diffLines(x, y, cfg)
	defer d.release()
	xlines, ylines, rx, ry := &d.x, &d.y, d.rx, d.ry
	// Only the last line of an input can be missing its newline character.
	xMissingNewline := len(x) > 0 && x[len(x)-1] != '\n'
	yMissingNewline := len(y) > 0 && y[len(y)-1] != '\n'

	var hbuf [16]rvecs.Hunk
	hs := rvecs.AppendHunks(hbuf[:0], rx, ry, cfg.Context)
	if len(hs) == 0 {
		return dst, nil
	}

	var unified config.Unified
	if cfg.Unified != nil {
		unified = *cfg.Unified
	}
	colors := unified.Color

	var lx, ly fileLabel
	if unified.HasHeader {
		lx, ly = scanLabel(unified.HeaderX), scanLabel(unified.HeaderY)
	}
	colorLen := func(c string) int {
		if c == "" {
			return 0
		}
		return len(c) + len(colors.Reset)
	}

	// Precompute output buffer size when dst does not already have room for a
	// full flush chunk (e.g., Unified and AppendUnified). Accumulate in uint64
	// so large colored diffs on 32-bit platforms cannot overflow signed int.
	b := dst
	if cap(dst)-len(dst) < flushAt {
		var n uint64
		flushLim := uint64(flushAt)
		if unified.HasHeader {
			n += 2*uint64(len("--- \n")+colorLen(colors.FileHeader)) + uint64(lx.size) + uint64(ly.size)
		}
		hunkColorLen := uint64(colorLen(colors.HunkHeader))
		delColorLen := uint64(colorLen(colors.Delete))
		insColorLen := uint64(colorLen(colors.Insert))
		matchColorLen := uint64(colorLen(colors.Match))
		for _, h := range hs {
			n += uint64(len("@@ - + @@\n")+rangeLen(h.X0, h.X1)+rangeLen(h.Y0, h.Y1)) + hunkColorLen
			for c := rvecs.NewCursor(h.Block); c.Step(rx, ry); {
				if c.S0 < c.S1 {
					n += uint64(c.S1-c.S0)*(1+delColorLen) + uint64(xlines.Size(c.S0, c.S1))
				}
				if c.T0 < c.T1 {
					n += uint64(c.T1-c.T0)*(1+insColorLen) + uint64(ylines.Size(c.T0, c.T1))
				}
				if c.MK > 0 {
					n += uint64(c.MK)*(1+matchColorLen) + uint64(xlines.Size(c.MS, c.MS+c.MK))
				}
			}
			if n >= flushLim {
				break
			}
		}
		if n < flushLim {
			last := hs[len(hs)-1]
			if xMissingNewline && last.X1 == xlines.Len() {
				n += uint64(len(missingNewline))
			}
			if yMissingNewline && last.Y1 == ylines.Len() {
				n += uint64(len(missingNewline))
			}
		}
		b = slices.Grow(dst, int(min(n, flushLim)))
	}

	// Format output.
	if unified.HasHeader {
		b = appendFileHeader(b, "--- ", lx, colors)
		b = appendFileHeader(b, "+++ ", ly, colors)
	}
	appendRun := func(b []byte, prefix byte, l *lines.Lines, s, e int, color string, missingNL bool) ([]byte, error) {
		src, offs := l.Offsets(s, e)
		start := offs[0]
		if color == "" {
			for _, next := range offs[1:] {
				b = append(b, prefix)
				b = append(b, src[start:next]...)
				start = next
				if len(b) >= flushAt {
					var err error
					if b, err = flush(w, b); err != nil {
						return b, err
					}
				}
			}
		} else {
			for _, next := range offs[1:] {
				line := src[start:next]
				start = next
				b = append(b, color...)
				b = append(b, prefix)
				if len(line) >= 2 && line[len(line)-2] == '\r' && line[len(line)-1] == '\n' {
					b = append(b, line[:len(line)-2]...)
					b = append(b, colors.Reset...)
					b = append(b, '\r', '\n')
				} else if len(line) > 0 && line[len(line)-1] == '\n' {
					b = append(b, line[:len(line)-1]...)
					b = append(b, colors.Reset...)
					b = append(b, '\n')
				} else {
					b = append(b, line...)
					b = append(b, colors.Reset...)
				}
				if len(b) >= flushAt {
					var err error
					if b, err = flush(w, b); err != nil {
						return b, err
					}
				}
			}
		}
		if missingNL && e == l.Len() {
			b = append(b, missingNewline...)
		}
		return b, nil
	}
	var err error
	for _, h := range hs {
		b = append(b, colors.HunkHeader...)
		b = append(b, "@@ -"...)
		b = appendRange(b, h.X0, h.X1)
		b = append(b, " +"...)
		b = appendRange(b, h.Y0, h.Y1)
		b = append(b, " @@"...)
		if colors.HunkHeader != "" {
			b = append(b, colors.Reset...)
		}
		b = append(b, '\n')
		for c := rvecs.NewCursor(h.Block); c.Step(rx, ry); {
			if c.S0 < c.S1 {
				if b, err = appendRun(b, prefixDelete, xlines, c.S0, c.S1, colors.Delete, xMissingNewline); err != nil {
					return b, err
				}
			}
			if c.T0 < c.T1 {
				if b, err = appendRun(b, prefixInsert, ylines, c.T0, c.T1, colors.Insert, yMissingNewline); err != nil {
					return b, err
				}
			}
			if c.MK > 0 {
				if b, err = appendRun(b, prefixMatch, xlines, c.MS, c.MS+c.MK, colors.Match, xMissingNewline); err != nil {
					return b, err
				}
			}
		}
	}
	return b, nil
}

// flush writes buf to w and returns buf emptied and the error from w.
func flush(w io.Writer, buf []byte) ([]byte, error) {
	_, err := w.Write(buf)
	return buf[:0], err
}

// rangeStart returns the line number that starts the hunk range [lo, hi) in a
// hunk header. Line numbers are 1-based, except that an empty range names the
// line before it, the same as GNU diff.
func rangeStart(lo, hi int) int {
	if lo == hi {
		return lo
	}
	return lo + 1
}

// appendRange appends the hunk range [lo, hi) in a hunk header to b and returns
// the extended buffer. Like GNU diff, it leaves out the line count when the
// count is 1.
func appendRange(b []byte, lo, hi int) []byte {
	if hi-lo == 1 {
		return strconv.AppendInt(b, int64(lo+1), 10)
	}
	b = strconv.AppendInt(b, int64(rangeStart(lo, hi)), 10)
	b = append(b, ',')
	return strconv.AppendInt(b, int64(hi-lo), 10)
}

// rangeLen returns the number of bytes that [appendRange] appends for [lo, hi).
func rangeLen(lo, hi int) int {
	n := numDigits(rangeStart(lo, hi))
	if hi-lo != 1 {
		n += len(",") + numDigits(hi-lo)
	}
	return n
}

// appendFileHeader appends the file header line prefix+l to b and returns the
// extended buffer.
func appendFileHeader(b []byte, prefix string, l fileLabel, colors config.ColorConfig) []byte {
	b = append(b, colors.FileHeader...)
	b = append(b, prefix...)
	if l.quote {
		b = appendQuoted(b, l.text)
	} else {
		b = append(b, l.text...)
	}
	if colors.FileHeader != "" {
		b = append(b, colors.Reset...)
	}
	if l.tab {
		// Like git, write the tab after the reset.
		b = append(b, '\t')
	}
	return append(b, '\n')
}

// escapes holds the letters of the C escapes for '\a' to '\r', in order.
const escapes = "abtnvfr"

// appendQuoted appends label in double quotes with C-style escapes to b and
// returns the extended buffer.
func appendQuoted(b []byte, label string) []byte {
	// strconv.Quote doesn't fit: git and GNU patch don't decode its \x and \u
	// escapes.
	b = append(b, '"')
	for i := range len(label) {
		switch c := label[i]; {
		case '\a' <= c && c <= '\r':
			b = append(b, '\\', escapes[c-'\a'])
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case isControl(c):
			b = append(b, '\\', '0'+c>>6, '0'+c>>3&7, '0'+c&7)
		default:
			b = append(b, c)
		}
	}
	return append(b, '"')
}

// fileLabel is a label of a file header with the layout [appendFileHeader]
// writes it in.
type fileLabel struct {
	text  string
	size  int  // Number of bytes written for text, including quotes and tab.
	quote bool // Reports whether text is written quoted.
	tab   bool // Reports whether text is followed by a tab.
}

// scanLabel returns the layout of label.
func scanLabel(label string) fileLabel {
	// Quote as git does with core.quotePath=false: a control character, '"'
	// or '\\' causes quoting, and a non-ASCII byte does not.
	l := fileLabel{text: label}
	quotedSize := len(`""`)
	for i := range len(label) {
		switch c := label[i]; {
		case c == ' ':
			l.tab = true
			quotedSize++
		case c == '"' || c == '\\', '\a' <= c && c <= '\r':
			l.quote = true
			quotedSize += 2
		case isControl(c):
			l.quote = true
			quotedSize += 4
		default:
			quotedSize++
		}
	}
	l.size = len(label)
	if l.quote {
		l.size = quotedSize
	}
	if l.tab {
		l.size++
	}
	return l
}

// isControl reports whether c is an ASCII control character.
func isControl(c byte) bool {
	return c < 0x20 || c == 0x7f
}

func numDigits(v int) (n int) {
	switch {
	case v < 10:
		return 1
	case v < 100:
		return 2
	case v < 1000:
		return 3
	case v < 10_000:
		return 4
	case v < 100_000:
		return 5
	default:
		for ; v > 0; v /= 10 {
			n++
		}
		return n
	}
}

// lineDiff is the diff of the lines of two inputs.
type lineDiff[T string | []byte] struct {
	xin, yin T // inputs
	x, y     lines.Lines
	rx, ry   rvecs.Vec
}

// diffLines returns the diff of the lines of x and y. Call [lineDiff.release]
// when it's no longer needed.
func diffLines[T string | []byte](x, y T, cfg config.Diff) lineDiff[T] {
	d := lineDiff[T]{xin: x, yin: y}
	var activeBuf [16]block.Block
	var active []block.Block
	skip := lines.SkipInterior
	if cfg.Mode == config.ModeMinimal {
		skip = lines.SkipEdges
	}
	d.x, d.y, active = lines.AppendSplit(activeBuf[:0], x, y, skip)
	d.rx, d.ry = impl.DiffLines(&d.x, &d.y, active, cfg)
	if cfg.IndentHeuristic {
		indentheuristic.Apply(&d.x, &d.y, d.rx, d.ry)
	}
	return d
}

// release returns the memory of d to the pools. d must not be used after
// release.
func (d *lineDiff[T]) release() {
	d.x.Release()
	d.y.Release()
	rvecs.Release(&d.rx, &d.ry)
}
