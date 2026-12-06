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

package impl

import (
	"hash/maphash"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/blockmatch"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/rvecs"
)

// Diff compares the contents of x and y and returns the changes necessary to
// convert from one to the other.
func Diff[T comparable](x, y []T, cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(len(x), len(y))
	s := sliceDiff[T]{x: x, y: y, cfg: cfg}

	b := trimBounds(x, y, block.Make(0, 0, len(x), len(y)))
	if cfg.Mode != config.ModeMinimal &&
		b.X1-b.X0 >= blockmatch.MinInput && b.Y1-b.Y0 >= blockmatch.MinInput {
		if _, isInt := any(x).([]int); !isInt || b.Size() > 16384 {
			var activeBuf [33]block.Block
			if active, ok := blockmatch.AppendActive(activeBuf[:0], x, y, b, blockmatch.DefaultOptions); ok {
				solveBlocks(rx, ry, s, active, parallelBlockMinElems)
				return rx, ry
			}
		}
	}

	s.solveBlock(rx, ry, b)
	return rx, ry
}

// DiffLines compares the lines of x and y within each active block of active
// (as returned by [lines.AppendSplit]), leaving all lines outside the active
// blocks marked unchanged. Each block in active must already have its common
// prefix and suffix lines trimmed.
func DiffLines(x, y *lines.Lines, active []block.Block, cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(x.Len(), y.Len())
	solveBlocks(rx, ry, lineDiff{x: x, y: y, cfg: cfg}, active, parallelBlockMinElems)
	return rx, ry
}

// DiffFunc compares the contents of x and y and returns the changes necessary
// to convert from one to the other.
//
// Note that this function has generally worse performance than [Diff] for diffs
// with many changes.
func DiffFunc[T any](x, y []T, eq func(a, b T) bool, cfg config.Config) (rx, ry rvecs.Vec) {
	if eq == nil {
		panic("diff: nil equality function")
	}
	rx, ry = rvecs.Make(len(x), len(y))
	s := funcDiff[T]{x: x, y: y, eq: eq, cfg: cfg}

	b := trimBoundsEq(x, y, block.Make(0, 0, len(x), len(y)), eq)
	if cfg.Mode != config.ModeMinimal && b.X1-b.X0 >= blockmatch.MinInput && b.Y1-b.Y0 >= blockmatch.MinInput {
		var activeBuf [33]block.Block
		// Without preprocessing or Bit-LCS, skipping smaller unchanged blocks
		// pays off earlier than in Diff.
		if active, ok := blockmatch.AppendActiveFunc(activeBuf[:0], x, y, b, eq, blockmatch.Options{MinBlock: 24, MinSkip: 48}); ok {
			// Solve blocks serially to avoid concurrent calls to user-provided eq.
			for _, blk := range active {
				s.solveBlock(rx, ry, blk)
			}
			return rx, ry
		}
	}

	s.solveBlock(rx, ry, b)
	return rx, ry
}

// DiffHash compares the contents of x and y with h and returns the changes
// necessary to convert from one to the other.
func DiffHash[T any](x, y []T, h maphash.Hasher[T], cfg config.Config) (rx, ry rvecs.Vec) {
	if h == nil {
		panic("diff: nil hasher")
	}
	rx, ry = rvecs.Make(len(x), len(y))
	s := hashDiff[T]{x: x, y: y, h: h, cfg: cfg}

	b := trimBoundsEq(x, y, block.Make(0, 0, len(x), len(y)), h.Equal)
	if cfg.Mode != config.ModeMinimal &&
		b.X1-b.X0 >= blockmatch.MinInput && b.Y1-b.Y0 >= blockmatch.MinInput {
		var activeBuf [33]block.Block
		if active, ok := blockmatch.AppendActiveFunc(activeBuf[:0], x, y, b, h.Equal, blockmatch.DefaultOptions); ok {
			// Solve blocks serially to avoid concurrent calls to user-provided h.
			for _, blk := range active {
				s.solveBlock(rx, ry, blk)
			}
			return rx, ry
		}
	}

	s.solveBlock(rx, ry, b)
	return rx, ry
}
