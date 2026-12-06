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

// Package block defines 2D element-range blocks [X0, X1) x [Y0, Y1) along with
// maximal match expansion and in-place matched-to-gap block inversion.
package block

import (
	"iter"

	"znkr.io/diff/internal/pool"
)

// Block describes a pair of contiguous element ranges [X0, X1) in x and
// [Y0, Y1) in y (used for both matched blocks and unmatched gap blocks).
type Block struct {
	X0, Y0 int
	X1, Y1 int
}

// Make returns the block covering [x0, x1) in x and [y0, y1) in y.
func Make(x0, y0, x1, y1 int) Block { return Block{X0: x0, Y0: y0, X1: x1, Y1: y1} }

// Size returns the combined length of the X and Y ranges:
// (b.X1 - b.X0) + (b.Y1 - b.Y0).
func (b Block) Size() int { return (b.X1 - b.X0) + (b.Y1 - b.Y0) }

// Empty reports whether both ranges of b are empty.
func (b Block) Empty() bool { return b.X0 >= b.X1 && b.Y0 >= b.Y1 }

// Trim returns b with prefix elements removed from the start and suffix
// elements removed from the end of both ranges.
func (b Block) Trim(prefix, suffix int) Block {
	return Block{X0: b.X0 + prefix, Y0: b.Y0 + prefix, X1: b.X1 - suffix, Y1: b.Y1 - suffix}
}

// Before returns the sub-block of b ending at (x, y).
func (b Block) Before(x, y int) Block { return Block{X0: b.X0, Y0: b.Y0, X1: x, Y1: y} }

// After returns the sub-block of b starting at (x, y).
func (b Block) After(x, y int) Block { return Block{X0: x, Y0: y, X1: b.X1, Y1: b.Y1} }

// Swap returns b with its X and Y ranges exchanged.
func (b Block) Swap() Block { return Block{X0: b.Y0, Y0: b.X0, X1: b.Y1, Y1: b.X1} }

// Expand extends a known equal run of length matchLen starting at (px, py)
// backward and forward across equal elements of x and y within b, returning
// the resulting maximal matching Block.
//
// The caller guarantees that x[px:px+matchLen] equals y[py:py+matchLen] and
// lies within b; Expand does not re-compare those elements and scans backward
// from (px, py) and forward from (px+matchLen, py+matchLen).
func (b Block) Expand[T comparable](x, y []T, px, py, matchLen int) Block {
	x0, y0 := px, py
	for x0 > b.X0 && y0 > b.Y0 && x[x0-1] == y[y0-1] {
		x0--
		y0--
	}
	x1, y1 := px+matchLen, py+matchLen
	for x1 < b.X1 && y1 < b.Y1 && x[x1] == y[y1] {
		x1++
		y1++
	}
	return Make(x0, y0, x1, y1)
}

// ExpandFunc is [Block.Expand] using a custom equality predicate eq.
func (b Block) ExpandFunc[T any](x, y []T, px, py, matchLen int, eq func(a, b T) bool) Block {
	x0, y0 := px, py
	for x0 > b.X0 && y0 > b.Y0 && eq(x[x0-1], y[y0-1]) {
		x0--
		y0--
	}
	x1, y1 := px+matchLen, py+matchLen
	for x1 < b.X1 && y1 < b.Y1 && eq(x[x1], y[y1]) {
		x1++
		y1++
	}
	return Make(x0, y0, x1, y1)
}

// Chain turns candidate anchor points (px[i], py[i]) within b into an ordered,
// non-overlapping sequence of matched blocks in x and y.
//
// Each pair (px[i], py[i]) is a single-element match with x[px[i]] == y[py[i]],
// ordered so px is strictly increasing and len(py) >= len(px). Because matched
// blocks cannot cross, Chain first selects a longest subsequence of anchors in
// which py is also strictly increasing. It then expands each selected anchor
// via [Block.Expand] (with matchLen 1) within the portion of b after the
// previous yielded block, skipping any anchor already covered by an earlier
// expansion.
//
// The yielded blocks lie within b, are non-empty, and are strictly ordered in
// both X and Y, so collecting them produces valid input for [Block.Invert].
func (b Block) Chain[T comparable](x, y []T, px, py []int) iter.Seq[Block] {
	return func(yield func(Block) bool) {
		cx, cy := b.X0, b.Y0
		for i := range szymanskiLIS(py[:len(px)]) {
			ax, ay := px[i], py[i]
			if ax < cx || ay < cy {
				continue
			}
			m := b.After(cx, cy).Expand(x, y, ax, ay, 1)
			if !yield(m) {
				return
			}
			cx, cy = m.X1, m.Y1
			if cx >= b.X1 || cy >= b.Y1 {
				break
			}
		}
	}
}

// szymanskiLIS yields the indices of a longest strictly increasing subsequence
// of vals in increasing order (Szymanski, Princeton TR #170, 1975).
func szymanskiLIS(vals []int) iter.Seq[int] {
	return func(yield func(int) bool) {
		n := len(vals)
		if n == 0 {
			return
		}
		scratch := pool.Ints.GetUncleared(2 * n)
		defer pool.Ints.Put(scratch)
		t := scratch[:0:n]
		l := scratch[n : 2*n]
		lastK := 0
		for i, v := range vals {
			if len(t) == 0 || v > t[len(t)-1] {
				lastK = len(t)
				t = append(t, v)
				l[i] = len(t)
			} else {
				var k int
				if lastK+1 < len(t) && v > t[lastK] && v <= t[lastK+1] {
					k = lastK + 1
				} else {
					lo, hi := 0, len(t)
					for lo < hi {
						mid := int(uint(lo+hi) >> 1)
						if t[mid] < v {
							lo = mid + 1
						} else {
							hi = mid
						}
					}
					k = lo
				}
				t[k] = v
				lastK = k
				l[i] = k + 1
			}
		}
		// Taking the last i with l[i] == rem for each rem produces a strictly
		// increasing value sequence: for the chosen i, some j < i has
		// l[j] == rem-1 and vals[j] < vals[i]. The last i' < i with
		// l[i'] == rem-1 satisfies i' >= j, so vals[i'] >= vals[i] > vals[j]
		// would force j < i' and thus l[i'] >= rem, a contradiction.
		rem := len(t)
		for i := n - 1; i >= 0 && rem > 0; i-- {
			if l[i] == rem {
				rem--
				t[rem] = i
			}
		}
		for _, i := range t {
			if !yield(i) {
				return
			}
		}
	}
}

// Invert replaces matched (an ordered, non-crossing chain of blocks within b)
// in place with the non-empty unmatched gap blocks surrounding them. When
// cap(matched) >= len(matched)+1, no allocation occurs and the returned slice
// starts at index 0 of matched's backing array.
func (b Block) Invert(matched []Block) []Block {
	s := append(matched, Block{})
	w := len(matched)
	cx, cy := b.X1, b.Y1
	for i := len(matched) - 1; i >= 0; i-- {
		m := s[i]
		if g := Make(m.X1, m.Y1, cx, cy); !g.Empty() {
			s[w] = g
			w--
		}
		cx, cy = m.X0, m.Y0
	}
	if g := b.Before(cx, cy); !g.Empty() {
		s[w] = g
		w--
	}
	if w+1 > 0 {
		n := copy(s, s[w+1:])
		return s[:n]
	}
	return s
}
