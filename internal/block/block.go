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

// Block describes a pair of contiguous element ranges [X0, X1) in x and
// [Y0, Y1) in y (used for both matched blocks and unmatched gap blocks).
type Block struct {
	X0, Y0 int
	X1, Y1 int
}

// Make returns the block covering [x0, x1) in x and [y0, y1) in y.
func Make(x0, y0, x1, y1 int) Block { return Block{X0: x0, Y0: y0, X1: x1, Y1: y1} }

// Size returns the combined length of the X and Y ranges, (b.X1 - b.X0) + (b.Y1 - b.Y0).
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

// Expand extends a known match of length matchLen at (px, py) backward and
// forward across equal elements of x and y within b, returning the resulting
// maximal matching Block.
func Expand[T comparable](x, y []T, b Block, px, py, matchLen int) Block {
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

// ExpandFunc is [Expand] using a custom equality predicate eq.
func ExpandFunc[T any](x, y []T, b Block, px, py, matchLen int, eq func(a, b T) bool) Block {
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

// Invert replaces matched (an ordered, non-crossing chain of blocks within
// outer) in place with the non-empty unmatched gap blocks surrounding them.
// When cap(matched) >= len(matched)+1, no allocation occurs and the returned
// slice starts at index 0 of matched's backing array.
func Invert(outer Block, matched []Block) []Block {
	s := append(matched, Block{})
	w := len(matched)
	cx, cy := outer.X1, outer.Y1
	for i := len(matched) - 1; i >= 0; i-- {
		b := s[i]
		if g := Make(b.X1, b.Y1, cx, cy); !g.Empty() {
			s[w] = g
			w--
		}
		cx, cy = b.X0, b.Y0
	}
	if g := outer.Before(cx, cy); !g.Empty() {
		s[w] = g
		w--
	}
	if w+1 > 0 {
		n := copy(s, s[w+1:])
		return s[:n]
	}
	return s
}
