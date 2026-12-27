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

package diff

import (
	"fmt"
	"math"
	"slices"

	"znkr.io/diff/internal/config"
)

// ApplyOption configures [ApplyHunks] and [ApplyHunksFunc]. No options are
// defined yet; the type is provided for forward compatibility so options can be
// added without changing their signatures.
type ApplyOption = config.ApplyOption

// ApplyHunks applies hunks to x at their exact positions and returns the
// resulting slice.
//
// Hunks must be ordered by PosX and must not overlap. Each hunk's Match and
// Delete edits must match the corresponding elements of x. ApplyHunks returns
// an error if any hunk is out of bounds, overlaps a previous hunk, does not
// match x, or has edits inconsistent with its range.
//
// The returned slice does not alias x.
func ApplyHunks[T comparable](x []T, hunks []Hunk[T], opts ...ApplyOption) ([]T, error) {
	return ApplyHunksFunc(x, hunks, func(a, b T) bool { return a == b }, opts...)
}

// ApplyHunksFunc applies hunks to x at their exact positions using eq to check
// element equality and returns the resulting slice.
//
// Hunks must be ordered by PosX and must not overlap. Each hunk's Match and
// Delete edits must match the corresponding elements of x according to eq.
// ApplyHunksFunc returns an error if any hunk is out of bounds, overlaps a
// previous hunk, does not match x, or has edits inconsistent with its range.
//
// The returned slice does not alias x.
func ApplyHunksFunc[T any](x []T, hunks []Hunk[T], eq func(a, b T) bool, opts ...ApplyOption) ([]T, error) {
	_ = config.FromApplyOptions(opts)
	if len(hunks) == 0 {
		return slices.Clone(x), nil
	}

	pos := 0
	outLen := len(x)
	for i, h := range hunks {
		if h.PosX < pos || h.PosX > h.EndX || h.EndX > len(x) {
			return nil, fmt.Errorf("hunk %d: range [%d, %d) invalid for input of length %d at pos %d", i+1, h.PosX, h.EndX, len(x), pos)
		}
		px := h.PosX
		for _, e := range h.Edits {
			switch e.Op {
			case Match, Delete:
				if px >= h.EndX {
					return nil, fmt.Errorf("hunk %d: edits exceed range [%d, %d)", i+1, h.PosX, h.EndX)
				}
				if !eq(x[px], e.X) {
					return nil, fmt.Errorf("hunk %d: element %d is %v, hunk has %v", i+1, px, x[px], e.X)
				}
				if e.Op == Delete {
					outLen--
				}
				px++
			case Insert:
				if outLen == math.MaxInt {
					return nil, fmt.Errorf("hunk %d: output length overflows int", i+1)
				}
				outLen++
			default:
				return nil, fmt.Errorf("hunk %d: unknown edit op %d", i+1, e.Op)
			}
		}
		if px != h.EndX {
			return nil, fmt.Errorf("hunk %d: edits cover %d elements, expected %d", i+1, px-h.PosX, h.EndX-h.PosX)
		}
		pos = h.EndX
	}

	out := make([]T, 0, outLen)
	pos = 0
	for _, h := range hunks {
		out = append(out, x[pos:h.PosX]...)
		px := h.PosX
		for _, e := range h.Edits {
			switch e.Op {
			case Match:
				out = append(out, x[px])
				px++
			case Delete:
				px++
			case Insert:
				out = append(out, e.Y)
			}
		}
		pos = h.EndX
	}
	out = append(out, x[pos:]...)
	return out, nil
}
