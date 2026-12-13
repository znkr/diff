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
				solveBlocks(rx, ry, active, parallelBlockMinElems, s)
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
	solveBlocks(rx, ry, active, parallelBlockMinElems, lineDiff{x: *x, y: *y, cfg: cfg})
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
		if active, ok := blockmatch.AppendActiveFunc(activeBuf[:0], x, y, b, eq, blockmatch.Options{MinBlock: 24, MinSkip: 48}); ok {
			solveBlocks(rx, ry, active, 512, s)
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
			solveBlocks(rx, ry, active, parallelBlockMinElems, s)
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

	totalDiag := b.Size()
	var s solverInt
	s.init(p.x0, p.y0, p.xidx, p.yidx, rx, ry, len(p.counts), totalDiag)

	switch cfg.Mode {
	case config.ModeMinimal:
		s.solveTrimmed(b, true)

	case config.ModeDefault:
		// Heuristic (ANCHORING): If the input is large and contains unique 1:1
		// anchors within the trimmed block, try splitting at a non-crossing
		// anchor chain (after fast-pathing pure subsequences).
		nanchors := 0
		if cfg.ForceAnchoringHeuristic || (p.nanchors > 0 && totalDiag > anchoringHeuristicMinInputLen) {
			if !cfg.ForceAnchoringHeuristic {
				N, M := b.X1-b.X0, b.Y1-b.Y0
				if N-M >= 2 && isSubseq(p.x0[b.X0:b.X1], p.y0[b.Y0:b.Y1]) {
					markSubseqIndexed(rx, p.x0, p.y0, p.xidx, b)
					break
				}
				if M-N >= 2 && isSubseq(p.y0[b.Y0:b.Y1], p.x0[b.X0:b.X1]) {
					markSubseqIndexed(ry, p.y0, p.x0, p.yidx, b.Swap())
					break
				}
			}
			nanchors = activeAnchors(b, p)
		}
		if nanchors > 0 || cfg.ForceAnchoringHeuristic {
			active, matched := splitAtAnchors(b, nanchors, p.counts, p.x0, p.y0)
			if cfg.ForceAnchoringHeuristic || acceptAnchorSplit(b, active, matched) {
				s.maxDiag = maxBlockDiag(active)
				for _, a := range active {
					s.solveTrimmed(a, false)
				}
				blockPool.Put(active)
			} else {
				blockPool.Put(active)
				s.solveTrimmed(b, false)
			}
		} else {
			s.solveTrimmed(b, false)
		}

	default:
		s.release()
		panic(fmt.Sprintf("unknown mode: %v", cfg.Mode))
	}
	s.release()
}

// acceptAnchorSplit reports whether splitting b into active (matching matched
// elements) meaningfully reduces work without forcing excessive edit skew.
//
// For any split, sum_i |N_i - M_i| >= |N - M| by the triangle inequality, so
// skewPenalty = sum_i |N_i - M_i| - |N - M| is the exact lower bound on extra
// edits forced purely by diagonal excursion. Aligning matched elements saves at
// most 2*matched edits, so requiring skewPenalty <= 2*matched rejects
// degenerate corner anchors (even when sparse or expanded) while still
// accepting real multi-hunk splits and well-aligned splits (skewPenalty == 0)
// that cut DP area by at least 2x.
func acceptAnchorSplit(b block.Block, active []block.Block, matched int) bool {
	if matched <= 0 {
		return false
	}
	N, M := b.X1-b.X0, b.Y1-b.Y0
	origDelta := N - M
	if origDelta < 0 {
		origDelta = -origDelta
	}
	origArea := uint64(N) * uint64(M)
	var sumArea uint64
	sumDelta := 0
	for _, a := range active {
		an, am := a.X1-a.X0, a.Y1-a.Y0
		sumArea += uint64(an) * uint64(am)
		d := an - am
		if d < 0 {
			d = -d
		}
		sumDelta += d
	}
	skewPenalty := sumDelta - origDelta
	if skewPenalty > 2*matched {
		return false
	}
	return matched*64 >= N+M || (skewPenalty == 0 && sumArea*2 <= origArea)
}

// activeAnchors returns the number of unique 1:1 anchors remaining inside the
// trimmed block b. Because common prefixes and suffixes stripped from p.x0 and
// p.y0 contain matching 1:1 elements on both sides, counting anchors in
// p.x0[b.X0:b.X1] is exact.
func activeAnchors(b block.Block, p *preprocessed) int {
	n := p.nanchors
	if n == 0 || (b.X0 == 0 && b.X1 == len(p.x0)) {
		return n
	}
	if b.X0+(len(p.x0)-b.X1) <= b.X1-b.X0 {
		for _, e := range p.x0[:b.X0] {
			if p.counts[e] == countAnchor {
				n--
			}
		}
		for _, e := range p.x0[b.X1:] {
			if p.counts[e] == countAnchor {
				n--
			}
		}
		return n
	}
	n = 0
	for _, e := range p.x0[b.X0:b.X1] {
		if p.counts[e] == countAnchor {
			n++
		}
	}
	return n
}

// isSubseq reports whether b is a subsequence of a, stopping early once the
// remaining elements of a cannot match the remaining elements of b.
func isSubseq(a, b []int) bool {
	if len(b) == 0 {
		return true
	}
	remSkip := len(a) - len(b)
	if remSkip < 0 {
		return false
	}
	j := 0
	for _, e := range a {
		if e == b[j] {
			j++
			if j == len(b) {
				return true
			}
		} else {
			remSkip--
			if remSkip < 0 {
				return false
			}
		}
	}
	return false
}

type sliceDiff[T comparable] struct {
	x, y []T
	cfg  config.Config
}

func (d sliceDiff[T]) solveBlock(rx, ry rvecs.Vec, b block.Block) {
	if markTrivial(rx, ry, b) {
		return
	}
	if b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1 {
		markSingle(rx, ry, b, func(s, t int) bool { return d.x[s] == d.y[t] })
		return
	}
	p := preprocess(rx, ry, b, d.x, d.y)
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
	if b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1 {
		markSingle(rx, ry, b, func(s, t int) bool { return d.h.Equal(d.x[s], d.y[t]) })
		return
	}
	p := preprocessHash(rx, ry, b, d.x, d.y, d.h)
	diffInt(rx, ry, &p, d.cfg)
	p.release()
}

type lineDiff struct {
	x, y lines.Lines
	cfg  config.Config
}

func (d lineDiff) solveBlock(rx, ry rvecs.Vec, b block.Block) {
	if markTrivial(rx, ry, b) {
		return
	}
	xs, xb := d.x.Offsets(b.X0, b.X1)
	ys, yb := d.y.Offsets(b.Y0, b.Y1)
	if b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1 {
		markSingle(rx, ry, b, func(s, t int) bool {
			si, ti := s-b.X0, t-b.Y0
			return xs[xb[si]:xb[si+1]] == ys[yb[ti]:yb[ti+1]]
		})
		return
	}
	p := preprocessLines(rx, ry, b, xs, ys, xb, yb)
	diffInt(rx, ry, &p, d.cfg)
	p.release()
}
