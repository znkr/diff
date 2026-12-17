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
	"fmt"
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
	if cfg.Mode != config.ModeMinimal && !cfg.ForceAnchoringHeuristic &&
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
	rx, ry = rvecs.Make(len(x), len(y))
	s := funcDiff[T]{x: x, y: y, eq: eq, optimal: cfg.Mode == config.ModeMinimal}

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
	rx, ry = rvecs.Make(len(x), len(y))
	s := hashDiff[T]{x: x, y: y, h: h, cfg: cfg}

	b := trimBoundsEq(x, y, block.Make(0, 0, len(x), len(y)), h.Equal)
	if cfg.Mode != config.ModeMinimal && !cfg.ForceAnchoringHeuristic &&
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

// diffInt computes the diff of the preprocessed inputs in p in the mode given by
// cfg and records the result in rx and ry.
func diffInt(rx, ry rvecs.Vec, p *preprocessed, cfg config.Config) {
	b := trimBounds(p.x0, p.y0, block.Make(0, 0, len(p.x0), len(p.y0)))
	if markTrivialIndexed(rx, ry, p.xidx, p.yidx, b) {
		return
	}
	if cfg.Mode == config.ModeFast {
		// Fast mode uses patience diff.
		active := splitAtAnchors(p.x0, p.y0, b, p.nanchors, p.counts)
		for _, a := range active {
			rx.SetSorted(p.xidx[a.X0:a.X1])
			ry.SetSorted(p.yidx[a.Y0:a.Y1])
		}
		blockPool.Put(active)
		return
	}

	totalDiag := b.Size()
	var s solverInt
	s.init(p.x0, p.y0, p.xidx, p.yidx, rx, ry, len(p.counts), totalDiag)

	switch cfg.Mode {
	case config.ModeMinimal:
		s.solveTrimmed(b, true)

	case config.ModeDefault:
		// Heuristic (ANCHORING): If the input is too large and we have found
		// anchors, use the anchoring heuristic. This provides a significant
		// performance boost and provides more optimal results than the other
		// heuristics.
		if p.nanchors > 0 && totalDiag > anchoringHeuristicMinInputLen || cfg.ForceAnchoringHeuristic {
			active := splitAtAnchors(p.x0, p.y0, b, p.nanchors, p.counts)
			s.maxDiag = maxBlockDiag(active)
			for _, a := range active {
				s.solveTrimmed(a, false)
			}
			blockPool.Put(active)
		} else {
			s.solveTrimmed(b, false)
		}

	default:
		s.release()
		panic(fmt.Sprintf("unknown mode: %v", cfg.Mode))
	}
	s.release()
}

type sliceDiff[T comparable] struct {
	x, y []T
	cfg  config.Config
}

func (d sliceDiff[T]) solveBlock(rx, ry rvecs.Vec, b block.Block) {
	if markTrivial(rx, ry, b) {
		return
	}
	if d.cfg.Mode != config.ModeFast && (b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1) {
		markSingle(rx, ry, b, func(s, t int) bool { return d.x[s] == d.y[t] })
		return
	}
	p := preprocess(rx, ry, d.x, d.y, b)
	diffInt(rx, ry, &p, d.cfg)
	p.release()
}

type funcDiff[T any] struct {
	x, y    []T
	eq      func(a, b T) bool
	optimal bool
}

func (d funcDiff[T]) solveBlock(rx, ry rvecs.Vec, b block.Block) {
	var s solverFunc[T]
	s.init(d.x, d.y, rx, ry)
	s.solveTrimmed(b, d.optimal, d.eq)
	s.release()
}

type hashDiff[T any] struct {
	x, y []T
	h    maphash.Hasher[T]
	cfg  config.Config
}

func (d hashDiff[T]) solveBlock(rx, ry rvecs.Vec, b block.Block) {
	if markTrivial(rx, ry, b) {
		return
	}
	if d.cfg.Mode != config.ModeFast && (b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1) {
		markSingle(rx, ry, b, func(s, t int) bool { return d.h.Equal(d.x[s], d.y[t]) })
		return
	}
	p := preprocessHash(rx, ry, d.x, d.y, b, d.h)
	diffInt(rx, ry, &p, d.cfg)
	p.release()
}

type lineDiff struct {
	x, y *lines.Lines
	cfg  config.Config
}

func (d lineDiff) solveBlock(rx, ry rvecs.Vec, b block.Block) {
	if markTrivial(rx, ry, b) {
		return
	}
	xs, xb := d.x.ActiveOffsets(b.X0, b.X1)
	ys, yb := d.y.ActiveOffsets(b.Y0, b.Y1)
	if d.cfg.Mode != config.ModeFast && (b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1) {
		markSingle(rx, ry, b, func(s, t int) bool {
			si, ti := s-b.X0, t-b.Y0
			return xs[xb[si]:xb[si+1]] == ys[yb[ti]:yb[ti+1]]
		})
		return
	}
	p := preprocessLines(rx, ry, xs, ys, xb, yb, b)
	diffInt(rx, ry, &p, d.cfg)
	p.release()
}
