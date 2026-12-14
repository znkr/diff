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
	"sync"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/mem"
	"znkr.io/diff/internal/rvecs"
)

// Diff compares the contents of x and y and returns the changes necessary to
// convert from one to the other.
func Diff[T comparable](x, y []T, cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(len(x), len(y))

	b := trimBounds(x, y, block.Make(0, 0, len(x), len(y)))
	if markTrivial(rx, ry, b) {
		return
	}
	if cfg.Mode != config.ModeFast && (b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1) {
		markSingle(rx, ry, b, func(s, t int) bool { return x[s] == y[t] })
		return
	}

	// Preprocess x and y to reduce the problem size and to work with integer
	// IDs instead of Ts. This is only possible for comparable types, because
	// assigning IDs hashes and compares Ts.
	p := preprocess(rx, ry, x, y, b)
	diffInt(rx, ry, &p, cfg)
	p.release()
	return rx, ry
}

// DiffLines compares the lines of x and y within each active block of active
// (as returned by [lines.Split]), leaving all lines outside the active blocks
// marked unchanged. Each block in active must already have its common prefix
// and suffix lines trimmed.
func DiffLines(x, y *lines.Lines, active []block.Block, cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(x.Len(), y.Len())
	if len(active) == 0 {
		return rx, ry
	}
	if split := parallelSplit(active, 4096); split > 0 {
		diffLinesParallel(rx, ry, x, y, active, split, cfg)
		return rx, ry
	}
	for _, b := range active {
		xs, xb := x.Offsets(b.X0, b.X1)
		ys, yb := y.Offsets(b.Y0, b.Y1)
		solveLineBlock(rx, ry, b, xs, ys, xb, yb, cfg)
	}
	return rx, ry
}

// DiffFunc compares the contents of x and y and returns the changes necessary
// to convert from one to the other.
//
// Note that this function has generally worse performance than [Diff] for diffs
// with many changes.
func DiffFunc[T any](x, y []T, eq func(a, b T) bool, cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(len(x), len(y))
	var s solverFunc[T]
	s.init(x, y, rx, ry)
	s.solve(block.Make(0, 0, len(x), len(y)), cfg.Mode == config.ModeMinimal, eq)
	s.release()
	return rx, ry
}

// DiffHash compares the contents of x and y with h and returns the changes
// necessary to convert from one to the other.
func DiffHash[T any](x, y []T, h maphash.Hasher[T], cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(len(x), len(y))

	b := trimBoundsEq(x, y, block.Make(0, 0, len(x), len(y)), h.Equal)
	if markTrivial(rx, ry, b) {
		return
	}
	if cfg.Mode != config.ModeFast && (b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1) {
		markSingle(rx, ry, b, func(s, t int) bool { return h.Equal(x[s], y[t]) })
		return
	}

	p := preprocessHash(rx, ry, x, y, b, h)
	diffInt(rx, ry, &p, cfg)
	p.release()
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

func solveLineBlock(rx, ry rvecs.Vec, b block.Block, xs, ys mem.UnsafeString, xb, yb []int, cfg config.Config) {
	if markTrivial(rx, ry, b) {
		return
	}
	if cfg.Mode != config.ModeFast && (b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1) {
		markSingle(rx, ry, b, func(s, t int) bool {
			si, ti := s-b.X0, t-b.Y0
			return xs[xb[si]:xb[si+1]] == ys[yb[ti]:yb[ti+1]]
		})
		return
	}
	p := preprocessLines(rx, ry, xs, ys, xb, yb, b)
	diffInt(rx, ry, &p, cfg)
	p.release()
}

type lineBlockOffsets struct {
	b      block.Block
	xb, yb []int
}

// diffLinesParallel runs the two-goroutine slow path of [DiffLines],
// extracting right-half block offsets up front so callers' stack-allocated
// [lines.Lines] values do not escape to the heap.
//
//go:noinline
func diffLinesParallel(rx, ry rvecs.Vec, x, y *lines.Lines, bs []block.Block, split int, cfg config.Config) {
	right := make([]lineBlockOffsets, len(bs)-split)
	var xs, ys mem.UnsafeString
	for i, b := range bs[split:] {
		var xb, yb []int
		xs, xb = x.Offsets(b.X0, b.X1)
		ys, yb = y.Offsets(b.Y0, b.Y1)
		right[i] = lineBlockOffsets{b: b, xb: xb, yb: yb}
	}
	rxR, ryR := rvecs.Make(rx.Len()-1, ry.Len()-1)
	defer rvecs.Release(&rxR, &ryR)
	var wg sync.WaitGroup
	wg.Go(func() {
		for _, r := range right {
			solveLineBlock(rxR, ryR, r.b, xs, ys, r.xb, r.yb, cfg)
		}
	})
	for _, b := range bs[:split] {
		xs, xb := x.Offsets(b.X0, b.X1)
		ys, yb := y.Offsets(b.Y0, b.Y1)
		solveLineBlock(rx, ry, b, xs, ys, xb, yb, cfg)
	}
	wg.Wait()
	for _, r := range right {
		rx.OrRange(rxR, r.b.X0, r.b.X1)
		ry.OrRange(ryR, r.b.Y0, r.b.Y1)
	}
}
