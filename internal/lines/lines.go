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

// Package lines splits text into line-boundary byte offsets, using SIMD prefix,
// suffix, and interior unchanged-block skipping to leave unchanged spans
// unsplit until their individual line offsets are requested.
package lines

import (
	"runtime"

	"znkr.io/diff/internal/bitset"
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/mem"
	"znkr.io/diff/internal/parallel"
	"znkr.io/diff/internal/pool"
)

// Lines holds an input and its line boundaries. Each line includes its newline
// character.
type Lines struct {
	// s is the input, without a copy if it's a []byte. Lines holds a string
	// instead of having a type parameter for the input, because generic code
	// converts a []byte with a type switch on every call, and the diff reads
	// every line several times.
	s mem.UnsafeString

	// b holds byte offsets of line boundaries (len == n+1, or nil when empty).
	// Line i is s[b[i]:b[i+1]].
	b []int

	// valid has one bit per boundary in [0, n] when interior blocks were
	// skipped. Bit i is set when b[i] holds a valid offset; bits 0, n, and
	// every active-span boundary are always set. When valid is empty, lo..hi
	// is the single valid boundary interval [lo, hi] (0..n when eagerly split).
	valid bitset.Vec
	// lo, hi track the single computed boundary interval [lo, hi] when valid is
	// empty, or cache the widest active span as a fast path when valid is
	// non-empty.
	lo, hi int
}

// SplitOne returns the lines of s. The result must only be used while s is not
// modified. Call [Lines.Release] when the result is no longer needed.
func SplitOne[T string | []byte](s T) Lines { return splitEager(mem.Of(s)) }

// SkipMode controls which unchanged regions [AppendSplit] skips.
type SkipMode uint8

const (
	// SkipEdges skips only common prefix and suffix lines.
	SkipEdges SkipMode = iota
	// SkipInterior skips common prefix, suffix, and large unchanged interior
	// blocks.
	SkipInterior
)

// AppendSplit splits x and y into lines, skipping unchanged regions according
// to skip, appends the remaining active line blocks to dst, and returns the
// split lines and updated slice. The results must only be used while x and y
// are not modified. Call [Lines.Release] on both results when they are no
// longer needed.
func AppendSplit[T string | []byte](dst []block.Block, x, y T, skip SkipMode) (xl, yl Lines, active []block.Block) {
	xs, ys := mem.Of(x), mem.Of(y)
	prefix, suffix := trim(xs, ys)

	nx := len(xs) - prefix.bytes - suffix.bytes
	ny := len(ys) - prefix.bytes - suffix.bytes
	var matched []byteBlock
	if skip == SkipInterior && nx >= byteBlockMinInput && ny >= byteBlockMinInput {
		var matchedBuf [32]byteBlock
		if m, sb := findInteriorBlocks(matchedBuf[:0], string(xs), string(ys), block.Make(0, 0, len(xs), len(ys)).Trim(prefix.bytes, suffix.bytes)); sb >= byteMinSkip {
			matched = m
		}
	}

	if len(matched) == 0 && prefix.bytes+suffix.bytes == 0 {
		xl, yl = splitEagerPair(xs, ys, int64(nx)+int64(ny))
		if b := block.Make(0, 0, xl.Len(), yl.Len()).Trim(prefix.lines, suffix.lines); !b.Empty() {
			dst = append(dst, b)
		}
		return xl, yl, dst
	}

	var spanBuf [33]block.Block
	var spans []block.Block
	if len(matched)+1 <= len(spanBuf) {
		spans = spanBuf[:len(matched)+1]
	} else {
		spans = make([]block.Block, len(matched)+1)
	}
	skipped := spanSize{
		bytes: prefix.bytes + suffix.bytes,
		lines: prefix.lines + suffix.lines,
	}
	for _, mb := range matched {
		skipped.bytes += mb.X1 - mb.X0
		skipped.lines += mb.lines
	}
	sp := lazySplitter{
		prefix:  prefix,
		suffix:  suffix,
		matched: matched,
		skipped: skipped,
		active:  spans,
	}
	xl, yl = sp.splitPair(xs, ys)
	for _, g := range spans {
		if !g.Empty() {
			dst = append(dst, g)
		}
	}
	return xl, yl, dst
}

// Release returns the memory of l to a pool. The caller must not use l after
// Release.
func (l *Lines) Release() {
	if l.b != nil {
		pool.Ints.Put(l.b)
		l.b = nil
	}
	l.valid.Release()
	l.lo, l.hi = 0, 0
}

// Len returns the number of lines.
func (l *Lines) Len() int { return max(0, len(l.b)-1) }

// Line returns line i. The result shares memory with the input of l.
func (l *Lines) Line(i int) mem.UnsafeString {
	if i < l.lo || i >= l.hi {
		l.ensureLine(i)
	}
	return l.s[l.b[i]:l.b[i+1]]
}

// Size returns the number of bytes in lines [i, j).
func (l *Lines) Size(i, j int) int {
	if i == j {
		if uint(i) > uint(l.Len()) {
			panic("lines: line index out of range")
		}
		return 0
	}
	if i < 0 || i > j || j > l.Len() {
		panic("lines: line index out of range")
	}
	if i < l.lo || j > l.hi {
		l.ensureEndpoints(i, j)
	}
	return l.b[j] - l.b[i]
}

// Offsets returns the underlying input string and byte boundary offsets
// offs[0 : hi-lo+1] for lines [lo, hi) (or nil if lo == hi). Line lo+k is
// src[offs[k]:offs[k+1]] for 0 <= k < hi-lo.
func (l *Lines) Offsets(lo, hi int) (src mem.UnsafeString, offs []int) {
	if lo == hi {
		if uint(lo) > uint(l.Len()) {
			panic("lines: line index out of range")
		}
		return l.s, nil
	}
	if lo < 0 || lo > hi || hi > l.Len() {
		panic("lines: line index out of range")
	}
	if lo < l.lo || hi > l.hi {
		l.ensureRange(lo, hi)
	}
	return l.s, l.b[lo : hi+1]
}

// ActiveOffsets is [Lines.Offsets] for a range [lo, hi) whose line boundaries
// are already materialized (such as an active block returned by [AppendSplit]).
// It never mutates l and is safe for concurrent calls without synchronization.
// It panics if any boundary in [lo, hi] is not materialized.
func (l *Lines) ActiveOffsets(lo, hi int) (src mem.UnsafeString, offs []int) {
	if lo == hi {
		if uint(lo) > uint(l.Len()) {
			panic("lines: line index out of range")
		}
		return l.s, nil
	}
	if lo < 0 || lo > hi || hi > l.Len() {
		panic("lines: line index out of range")
	}
	if lo < l.lo || hi > l.hi {
		if l.valid.Len() == 0 || !l.valid.AllSet(lo, hi+1) {
			panic("lines: active range not materialized")
		}
	}
	return l.s, l.b[lo : hi+1]
}

// ensureLine computes any missing boundaries for line i. It panics if i is out
// of range.
func (l *Lines) ensureLine(i int) {
	if i < 0 || i >= l.Len() {
		panic("lines: line index out of range")
	}
	if l.valid.Len() == 0 {
		l.extendInterval(i, i+1)
		return
	}
	if !l.valid.Get(i) {
		l.fillBoundary(i)
	}
	if !l.valid.Get(i + 1) {
		l.fillBoundary(i + 1)
	}
}

// ensureEndpoints computes any missing boundaries at i and j. It panics if
// i > j or either index is out of range.
func (l *Lines) ensureEndpoints(i, j int) {
	if i > j || uint(i) > uint(l.Len()) || uint(j) > uint(l.Len()) {
		panic("lines: line index out of range")
	}
	if l.valid.Len() == 0 {
		l.extendInterval(i, j)
		return
	}
	if !l.valid.Get(i) {
		l.fillBoundary(i)
	}
	if !l.valid.Get(j) {
		l.fillBoundary(j)
	}
}

// ensureRange computes all missing boundaries in [lo, hi]. It panics if lo > hi
// or either index is out of range.
func (l *Lines) ensureRange(lo, hi int) {
	if lo > hi || uint(lo) > uint(l.Len()) || uint(hi) > uint(l.Len()) {
		panic("lines: line index out of range")
	}
	if l.valid.Len() == 0 {
		l.extendInterval(lo, hi)
		return
	}
	for p := lo; p <= hi; {
		if l.valid.AllSet(p, hi+1) {
			return
		}
		p = l.valid.NextClear(p)
		left := l.valid.PrevSet(p)
		right := l.valid.NextSet(p)
		reqHi := min(hi, right-1)
		l.fillGap(left, p, reqHi, right)
		p = reqHi + 1
	}
}

// fullSplitMaxLines is the gap size below which fillGap splits the entire gap
// in one pass rather than scanning from an edge.
const fullSplitMaxLines = 16

// extendInterval extends the single valid interval [l.lo, l.hi] to cover
// [reqLo, reqHi] when valid is empty (edge-only skip).
func (l *Lines) extendInterval(reqLo, reqHi int) {
	if reqLo < l.lo {
		if to := max(reqLo, 1); to < l.lo {
			l.fillBackward(0, to, l.lo)
		}
		l.lo = reqLo
	}
	if reqHi > l.hi {
		n := len(l.b) - 1
		to := min(reqHi, n-1)
		if to > l.hi {
			l.fillForward(l.hi, to, n)
		}
		l.hi = reqHi
	}
}

// fillBoundary computes the missing boundary at i.
func (l *Lines) fillBoundary(i int) {
	l.fillGap(l.valid.PrevSet(i), i, i, l.valid.NextSet(i))
}

// fillGap computes at least the missing boundaries in [reqLo, reqHi] within the
// unsplit gap (left, right), where left and right are valid boundaries.
func (l *Lines) fillGap(left, reqLo, reqHi, right int) {
	gapLines := right - left
	if gapLines <= fullSplitMaxLines || reqHi-reqLo+1 >= gapLines/2 || min(reqHi-left, right-reqLo) >= gapLines/2 {
		l.fillForward(left, right-1, right)
	} else if reqHi-left <= right-reqLo {
		l.fillForward(left, reqHi, right)
	} else {
		l.fillBackward(left, reqLo, right)
	}
}

// fillForward computes boundaries b[left+1 : to+1] between valid endpoints left
// and right, with left < to < right.
func (l *Lines) fillForward(left, to, right int) {
	byteLo, byteHi := l.b[left], l.b[right]
	scanHi := byteHi
	if scanHi > byteLo && l.s[scanHi-1] == '\n' {
		scanHi--
	}
	k := left + 1
	pos := byteLo
	if to-left >= splitUnit && scanHi-pos >= splitUnit {
		span := l.s[byteLo:scanHi]
		spanLen := len(span)
		const unitMask = ^(splitUnit - 1)
		i := 0
		for i+splitUnit <= spanLen {
			avail := to - k + 1
			if avail < splitUnit {
				break
			}
			n := min((spanLen-i)&unitMask, avail&unitMask)
			k += lineStarts(string(span[i:i+n]), byteLo+i+1, l.b[k:k+n])
			i += n
		}
		pos = byteLo + i
	}
	for k <= to {
		m := l.s[pos:scanHi].IndexByte('\n') + 1
		pos += m
		l.b[k] = pos
		k++
	}
	if l.valid.Len() > 0 {
		l.valid.SetRange(left+1, to+1)
	}
}

// fillBackward computes boundaries b[to:from] between valid endpoints left and
// from, with left < to < from.
func (l *Lines) fillBackward(left, to, from int) {
	byteLo := l.b[left]
	pos := l.b[from]
	for k := from - 1; k >= to; k-- {
		end := pos
		if end > byteLo && l.s[end-1] == '\n' {
			end--
		}
		pos = byteLo + l.s[byteLo:end].LastIndexByte('\n') + 1
		l.b[k] = pos
	}
	if l.valid.Len() > 0 {
		l.valid.SetRange(to, from)
	}
}

// spanSize holds the byte length and line count of a text span.
type spanSize struct {
	bytes int
	lines int
}

// trim returns the byte lengths and line counts of the longest
// non-overlapping common prefix and suffix of whole lines in xs and ys,
// leaving the active spans at xs[prefix.bytes:len(xs)-suffix.bytes] and
// ys[prefix.bytes:len(ys)-suffix.bytes].
func trim(xs, ys mem.UnsafeString) (prefix, suffix spanSize) {
	// Compare bytes and count newlines in one pass without splitting lines.
	prefix = commonPrefix(string(xs), string(ys))
	if prefix.bytes > 0 {
		// Trim to the end of the last complete line; prefix.lines already
		// counts only '\n' bytes, so it stays accurate.
		prefix.bytes = xs[:prefix.bytes].LastIndexByte('\n') + 1
	}
	suffix = commonSuffix(string(xs[prefix.bytes:]), string(ys[prefix.bytes:]))
	if suffix.bytes > 0 && !(isLineStartAt(xs, len(xs)-suffix.bytes) && isLineStartAt(ys, len(ys)-suffix.bytes)) {
		// The suffix starts in the middle of a line in x or y. Both have the
		// same bytes after the next newline, so starting after it is a line
		// start in both.
		if i := xs[len(xs)-suffix.bytes:].IndexByte('\n'); i < 0 {
			suffix = spanSize{}
		} else {
			suffix.bytes -= i + 1
			suffix.lines--
		}
	}
	if suffix.bytes > 0 && xs[len(xs)-1] != '\n' {
		// commonSuffix counts '\n' bytes; add the final line if it has no
		// trailing newline.
		suffix.lines++
	}
	return prefix, suffix
}

// splitEagerPair splits xs and ys eagerly, using a second goroutine when
// activeBytes is large.
func splitEagerPair(xs, ys mem.UnsafeString, activeBytes int64) (Lines, Lines) {
	if activeBytes < 2<<20 || runtime.GOMAXPROCS(0) <= 1 {
		return splitEager(xs), splitEager(ys)
	}
	var xl, yl Lines
	parallel.Run(
		func() { xl = splitEager(xs) },
		func() { yl = splitEager(ys) },
	)
	return xl, yl
}

// splitEager splits all of s into [Lines].
func splitEager(s mem.UnsafeString) Lines {
	if len(s) == 0 {
		return Lines{s: s}
	}
	// Estimate 1 line per 16 bytes for typical text, floored so the pooled
	// slice starts in the 4 KiB bucket (512 ints) rather than spilling into
	// 64 KiB on 4-64 KiB inputs.
	const minEst = 512 - 1 - splitSpanHeadroom
	est := min(len(s), max(len(s)/16, minEst))
	b := pool.Ints.GetUncleared(est + 1 + splitSpanHeadroom)
	b = b[:1]
	b[0] = 0
	b = appendSplitSpan(b, s, 0, true)
	return Lines{s: s, b: b, lo: 0, hi: len(b) - 1}
}

// lazySplitter holds the shared skip regions and active-block buffer for
// splitting a pair of inputs lazily (len(active) == len(matched)+1).
type lazySplitter struct {
	prefix, suffix spanSize
	matched        []byteBlock
	skipped        spanSize
	active         []block.Block
}

// splitPair splits xs and ys lazily into [Lines] and fills sp.active.
func (sp lazySplitter) splitPair(xs, ys mem.UnsafeString) (Lines, Lines) {
	activeBytes := int64(len(xs)) + int64(len(ys)) - 2*int64(sp.skipped.bytes)
	if activeBytes < 2<<20 || runtime.GOMAXPROCS(0) <= 1 {
		return sp.split(xs, true), sp.split(ys, false)
	}
	// Construct spY with fresh slices so callers' stack-allocated buffers do
	// not escape on the serial path.
	spY := lazySplitter{
		prefix:  sp.prefix,
		suffix:  sp.suffix,
		skipped: sp.skipped,
		active:  make([]block.Block, len(sp.active)),
	}
	if len(sp.matched) > 0 {
		spY.matched = make([]byteBlock, len(sp.matched))
		copy(spY.matched, sp.matched)
	}
	var xl, yl Lines
	parallel.Run(
		func() { xl = sp.split(xs, true) },
		func() { yl = spY.split(ys, false) },
	)
	for i, g := range spY.active {
		sp.active[i].Y0, sp.active[i].Y1 = g.Y0, g.Y1
	}
	return xl, yl
}

// split splits s into [Lines], computing line boundaries only for the active
// spans between sp.prefix, sp.matched, and sp.suffix, and filling the X or Y
// coordinates of sp.active.
func (sp lazySplitter) split(s mem.UnsafeString, isX bool) Lines {
	endPos := len(s) - sp.suffix.bytes
	activeBytes := len(s) - sp.skipped.bytes
	est := sp.skipped.lines
	if activeBytes > 0 {
		// Estimate 1 line per 16 bytes for typical text, floored so the pooled
		// slice starts in the 4 KiB bucket (512 ints) rather than spilling into
		// 64 KiB on 4-64 KiB inputs.
		const minEst = 512 - 1 - splitSpanHeadroom
		est += min(activeBytes, max(activeBytes/16, minEst))
	}
	b := pool.Ints.GetUncleared(est + 1 + splitSpanHeadroom)
	b = b[:cap(b)]
	b[0] = 0

	line := sp.prefix.lines
	pos := sp.prefix.bytes
	for i := 0; ; i++ {
		lo, isEOF := endPos, sp.suffix.bytes == 0
		if i < len(sp.matched) {
			isEOF = false
			if isX {
				lo = sp.matched[i].X0
			} else {
				lo = sp.matched[i].Y0
			}
		}
		b[line] = pos
		spanLo := line
		if lo > pos {
			b = appendSplitSpan(b[:line+1], s[pos:lo], pos, isEOF)
			line = len(b) - 1
			b = b[:cap(b)]
		}
		if isX {
			sp.active[i].X0, sp.active[i].X1 = spanLo, line
		} else {
			sp.active[i].Y0, sp.active[i].Y1 = spanLo, line
		}
		if i == len(sp.matched) {
			break
		}
		hi := sp.matched[i].Y1
		if isX {
			hi = sp.matched[i].X1
		}
		nextLine := line + sp.matched[i].lines
		if nextLine+1+splitSpanHeadroom > len(b) {
			b = pool.Ints.Grow(b[:line+1], sp.matched[i].lines+1+splitSpanHeadroom)
			b = b[:cap(b)]
		}
		line = nextLine
		pos = hi
	}

	n := line + sp.suffix.lines
	if n+1 > len(b) {
		b = pool.Ints.Grow(b[:line+1], sp.suffix.lines)
		b = b[:cap(b)]
	}
	b[n] = len(s)
	b = b[:n+1]

	if len(sp.matched) == 0 {
		g := sp.active[0]
		lo, hi := g.Y0, g.Y1
		if isX {
			lo, hi = g.X0, g.X1
		}
		return Lines{s: s, b: b, lo: lo, hi: hi}
	}
	valid := bitset.Make(n + 1)
	valid.Set(0)
	valid.Set(n)
	lo, hi := 0, 0
	for _, g := range sp.active {
		a, c := g.Y0, g.Y1
		if isX {
			a, c = g.X0, g.X1
		}
		valid.SetRange(a, c+1)
		if c-a > hi-lo {
			lo, hi = a, c
		}
	}
	return Lines{s: s, b: b, lo: lo, hi: hi, valid: valid}
}

const (
	// splitUnit is the byte stride of lineStarts (64 bytes = 1 uint64 mask).
	splitUnit = 64

	// splitTailMargin is the trailing slot appendSplitSpan reserves so an
	// unterminated final line (isEOF) fits without growing.
	splitTailMargin = 1

	// splitSpanHeadroom is the extra capacity appendSplitSpan needs beyond the
	// expected line count to finish without growing near the end of a span.
	splitSpanHeadroom = splitUnit + splitTailMargin
)

// appendSplitSpan appends line end offsets of span (starting at byte offset
// base in the input) to dst, growing dst via [pool.Ints] if needed. If isEOF
// is true and span is non-empty without a trailing '\n', it appends
// base+len(span) as the final unterminated line boundary.
func appendSplitSpan(dst []int, span mem.UnsafeString, base int, isEOF bool) []int {
	spanLen := len(span)
	if spanLen == 0 {
		return dst
	}

	const unitMask = ^(splitUnit - 1)
	k := len(dst)
	b := dst[:cap(dst)]

	i := 0
	for i+splitUnit <= spanLen {
		avail := len(b) - splitTailMargin - k
		if avail < splitUnit {
			want := (spanLen-i)/16 + splitUnit
			b = pool.Ints.Grow(b[:k], want+splitTailMargin)
			b = b[:cap(b)]
			avail = len(b) - splitTailMargin - k
		}
		n := min((spanLen-i)&unitMask, avail&unitMask)
		k += lineStarts(string(span[i:i+n]), base+i+1, b[k:k+n])
		i += n
	}
	if rem := spanLen - i; rem > 0 {
		if need := rem + splitTailMargin; need > len(b)-k {
			b = pool.Ints.Grow(b[:k], need)
			b = b[:cap(b)]
		}
		for ; i < spanLen; i++ {
			if span[i] == '\n' {
				b[k] = base + i + 1
				k++
			}
		}
	}
	if isEOF && span[spanLen-1] != '\n' {
		b[k] = base + spanLen
		k++
	}
	return b[:k]
}
