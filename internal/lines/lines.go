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

// Package lines splits inputs into lines and represents each line by its
// boundaries: offsets into the input.
package lines

import (
	"math/bits"
	"runtime"
	"sync"
	"unsafe"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/mem"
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
	b []int // line i is s[b[i]:b[i+1]]

	// b[lo:hi+1] are computed. Split doesn't compute the boundaries of the
	// common prefix and suffix, because splitting them is most of the work for
	// a large input with few changes. extend computes them when a line is read:
	// context lines of hunks, lines the indent heuristic compares (a change can
	// slide any distance into the prefix or suffix), and every line in Edits.
	lo, hi int
}

// SplitOne returns the lines of s. The result must only be used while s is not
// modified. Call [Lines.Release] when the result is no longer needed.
func SplitOne[T string | []byte](s T) Lines { return splitLines(mem.Of(s), 0, 0, 0, 0) }

// Split splits x and y into lines, skipping common prefix and suffix lines and
// returning the remaining active line blocks appended to dst. The results must
// only be used while x and y are not modified. Call [Lines.Release] on both
// results when they are no longer needed.
func Split[T string | []byte](x, y T, dst []block.Block) (xl, yl Lines, active []block.Block) {
	xs, ys := mem.Of(x), mem.Of(y)
	prefix, suffix := trim(xs, ys)
	xl, yl = splitBlock(xs, ys, prefix, suffix)
	if b := block.Make(0, 0, xl.Len(), yl.Len()).Trim(prefix.lines, suffix.lines); !b.Empty() {
		dst = append(dst, b)
	}
	return xl, yl, dst
}

// Release returns the memory of l to a pool. The caller must not use l after
// Release.
func (l *Lines) Release() { pool.Ints.Put(l.b) }

// Len returns the number of lines.
func (l *Lines) Len() int { return len(l.b) - 1 }

// Line returns line i. The result shares memory with the input of l.
func (l *Lines) Line(i int) mem.UnsafeString {
	if i < l.lo || i >= l.hi {
		l.extend(i, i+1)
	}
	return l.s[l.b[i]:l.b[i+1]]
}

// At returns line i like [Lines.Line], but without computing its boundaries, so
// that it inlines. Line i must be one whose boundaries are already computed: a
// line inside an active block of [Split].
func (l *Lines) At(i int) mem.UnsafeString { return l.s[l.b[i]:l.b[i+1]] }

// Span returns the offsets of the first byte of line i and of the byte after it
// in the input.
func (l *Lines) Span(i int) (start, end int) {
	if i < l.lo || i >= l.hi {
		l.extend(i, i+1)
	}
	return l.b[i], l.b[i+1]
}

// Size returns the number of bytes in lines [i, j).
func (l *Lines) Size(i, j int) int {
	if i == j {
		return 0
	}
	if i < l.lo || j > l.hi {
		l.extend(i, j)
	}
	return l.b[j] - l.b[i]
}

// Raw returns the underlying input string and line boundary offsets slice.
func (l *Lines) Raw() (mem.UnsafeString, []int) { return l.s, l.b }

// CommonPrefixLines returns the number of consecutive complete lines at the
// start of a and b that are identical. Both a and b must begin and end on line
// boundaries.
func CommonPrefixLines(a, b mem.UnsafeString) int {
	p := commonPrefix(string(a), string(b))
	if p.bytes > 0 && p.bytes == len(a) && p.bytes == len(b) && a[p.bytes-1] != '\n' {
		return p.lines + 1
	}
	return p.lines
}

// extend computes the boundaries b[i:j+1] and all boundaries between them and
// the computed ones.
func (l *Lines) extend(i, j int) {
	_, _ = l.b[i], l.b[j] // panic if out of range
	for i < l.lo {
		// The lines before lo are in the common prefix, so line lo-1 ends with
		// a newline.
		l.b[l.lo-1] = l.s[:l.b[l.lo]-1].LastIndexByte('\n') + 1
		l.lo--
	}
	for j > l.hi {
		m := l.s[l.b[l.hi]:].IndexByte('\n') + 1
		if m == 0 {
			m = len(l.s) - l.b[l.hi] // last line without a newline
		}
		l.b[l.hi+1] = l.b[l.hi] + m
		l.hi++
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
		// commonSuffix counts '\n' bytes; add the final line if it has no trailing newline.
		suffix.lines++
	}
	return prefix, suffix
}

// splitBlock splits xs and ys into [Lines], computing line boundaries only for
// the active spans between prefix and suffix.
func splitBlock(xs, ys mem.UnsafeString, prefix, suffix spanSize) (Lines, Lines) {
	if (len(xs)-prefix.bytes-suffix.bytes)+(len(ys)-prefix.bytes-suffix.bytes) < 1<<20 || runtime.GOMAXPROCS(0) <= 1 {
		return splitLines(xs, prefix, suffix), splitLines(ys, prefix, suffix)
	}
	var yl Lines
	var wg sync.WaitGroup
	wg.Go(func() {
		yl = splitLines(ys, prefix, suffix)
	})
	xl := splitLines(xs, prefix, suffix)
	wg.Wait()
	return xl, yl
}

// splitLines splits s into [Lines], computing line boundaries only for
// s[prefix.bytes : len(s)-suffix.bytes]. Boundaries in prefix and suffix are
// computed lazily on access.
func splitLines(s mem.UnsafeString, prefix, suffix spanSize) Lines {
	endPos := len(s) - suffix.bytes
	activeBytes := endPos - prefix.bytes
	if activeBytes == 0 {
		// All of s is in the common prefix and suffix; nothing remains to split.
		n := prefix.lines + suffix.lines
		b := pool.Ints.GetUncleared(n + 1)
		b[prefix.lines] = prefix.bytes
		return Lines{s: s, b: b, lo: prefix.lines, hi: prefix.lines}
	}
	// Estimate 1 line per 16 bytes for typical text, floored at 4096 (capped at
	// activeBytes) so inputs up to 4 KiB fit in one pass even if every byte is '\n'.
	est := min(activeBytes, max(activeBytes/16, 4096))
	b := pool.Ints.GetUncleared(prefix.lines + 1 + est + suffix.lines + splitSpanHeadroom)
	b = b[:cap(b)]
	b[prefix.lines] = prefix.bytes
	b, k := splitSpan(b, prefix.lines+1, s, prefix.bytes, endPos, suffix.lines, suffix.bytes == 0)
	hi := k - 1
	b[hi] = endPos
	n := hi + suffix.lines
	return Lines{s: s, b: b[:n+1], lo: prefix.lines, hi: hi}
}

const (
	// splitUnit is the byte stride of lineStarts (64 bytes = 1 uint64 mask).
	splitUnit = 64

	// splitTailMargin is the trailing slot splitSpan reserves beyond
	// reserveTail so an unterminated final line (isEOF) fits without growing.
	splitTailMargin = 1

	// splitSpanHeadroom is the extra capacity splitSpan needs beyond the
	// expected line count to finish without growing near the end of a span.
	splitSpanHeadroom = splitUnit + splitTailMargin
)

// splitSpan appends line end offsets of s[lo:hi] into b starting at index k
// (where b[k-1] == lo), growing b if needed while keeping reserveTail free
// slots at the end. If isEOF is true and hi > lo and s[hi-1] != '\n', it
// appends hi as the final unterminated line boundary.
func splitSpan(b []int, k int, s mem.UnsafeString, lo, hi, reserveTail int, isEOF bool) ([]int, int) {
	spanLen := hi - lo
	if spanLen == 0 {
		return b, k
	}
	span := unsafe.Slice(unsafe.StringData(string(s[lo:hi])), spanLen)

	const unitMask = ^(splitUnit - 1)

	i := 0
	for i+splitUnit <= spanLen {
		avail := len(b) - reserveTail - splitTailMargin - k
		if avail < splitUnit {
			want := (spanLen-i)/16 + splitUnit
			b = pool.Ints.Grow(b[:k], want+reserveTail+splitTailMargin)
			b = b[:cap(b)]
			avail = len(b) - reserveTail - splitTailMargin - k
		}
		n := min((spanLen-i)&unitMask, avail&unitMask)
		k += lineStarts(span[i:i+n], lo+i+1, b[k:k+n])
		i += n
	}
	if rem := spanLen - i; rem > 0 {
		if need := rem + reserveTail + splitTailMargin; need > len(b)-k {
			b = pool.Ints.Grow(b[:k], need)
			b = b[:cap(b)]
		}
		for ; i < spanLen; i++ {
			if span[i] == '\n' {
				b[k] = lo + i + 1
				k++
			}
		}
	}
	if isEOF && span[spanLen-1] != '\n' {
		if need := 1 + reserveTail; need > len(b)-k {
			b = pool.Ints.Grow(b[:k], need)
			b = b[:cap(b)]
		}
		b[k] = hi
		k++
	}
	return b, k
}

func drainMask(dst []int, k, pos int, mask uint64) int {
	for {
		dst[k] = pos + bits.TrailingZeros64(mask)
		k++
		if mask &= mask - 1; mask == 0 {
			return k
		}
	}
}

// isLineStartAt reports whether a line starts at s[i].
func isLineStartAt(s mem.UnsafeString, i int) bool { return i == 0 || s[i-1] == '\n' }
