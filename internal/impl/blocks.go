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
	"runtime"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/parallel"
	"znkr.io/diff/internal/pool"
	"znkr.io/diff/internal/rvecs"
)

const parallelBlockMinElems = 32768

var blockPool pool.Slice[block.Block]

// blockSolver diffs a single trimmed active block into rx and ry.
// Implementations are small value types passed as type parameters to
// [solveBlocks] so the serial path does not allocate a closure.
type blockSolver interface {
	solveBlock(rx, ry rvecs.Vec, b block.Block)
}

// solveBlocks calls s.solveBlock for each block in bs and merges the results
// into rx and ry. When bs has at least two blocks totaling at least minElems
// elements, it splits bs across two goroutines. s.solveBlock must be safe for
// concurrent calls and must only set bits within [b.X0, b.X1) of rx and
// [b.Y0, b.Y1) of ry.
func solveBlocks[S blockSolver](rx, ry rvecs.Vec, s S, bs []block.Block, minElems int) {
	if split := parallelSplit(bs, minElems); split > 0 {
		solveBlocksParallel(rx, ry, s, bs, split)
		return
	}
	for _, b := range bs {
		s.solveBlock(rx, ry, b)
	}
}

// parallelSplit returns the split index in [1, len(bs)-1] that best balances
// element counts across bs[:split] and bs[split:], or 0 when bs has fewer than
// two blocks, fewer than minElems elements, or GOMAXPROCS <= 1.
func parallelSplit(bs []block.Block, minElems int) int {
	if len(bs) < 2 || runtime.GOMAXPROCS(0) <= 1 {
		return 0
	}
	total := 0
	for _, b := range bs {
		total += b.Size()
	}
	if total < minElems {
		return 0
	}
	half := total / 2
	sum := 0
	bestSplit := 1
	bestDiff := total + 1
	for i := range len(bs) - 1 {
		sum += bs[i].Size()
		d := sum - half
		if d < 0 {
			d = -d
		}
		if d < bestDiff {
			bestDiff = d
			bestSplit = i + 1
		}
	}
	return bestSplit
}

// splitAtAnchors finds the longest common subsequence of unique anchors in
// x[b.X0:b.X1] and y[b.Y0:b.Y1] (elements e with counts[e] == countAnchor
// occurring once in x and once in y), extends each non-overlapping anchor
// backward and forward into a maximal matching block, and returns the remaining
// active blocks between them.
func splitAtAnchors(x, y []int, b block.Block, nanchors int, counts []byte) ([]block.Block, int) {
	b = trimBounds(x, y, b)
	if b.X0 == b.X1 && b.Y0 == b.Y1 {
		return blockPool.GetUncleared(1)[:0], 0
	}
	if nanchors == 0 || b.X0 == b.X1 || b.Y0 == b.Y1 {
		out := blockPool.GetUncleared(1)
		out[0] = b
		return out, 0
	}

	scratch := pool.Ints.GetUncleared(2*nanchors + len(counts))
	defer pool.Ints.Put(scratch)
	buf := scratch
	var px, py, idx []int
	px, buf = buf[:0:nanchors], buf[nanchors:]
	py, buf = buf[:0:nanchors], buf[nanchors:]
	// idx maps an anchor's ID to its index in y[b.Y0:b.Y1]. Because idx is
	// uncleared, candidate indices are verified with bounds + y[ay] == e.
	idx = buf[:len(counts)]

	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	for j, e := range y[tmin:tmax] {
		if counts[e] == countAnchor {
			idx[e] = tmin + j
		}
	}
	for i, e := range x[smin:smax] {
		if counts[e] == countAnchor {
			if ay := idx[e]; ay >= tmin && ay < tmax && y[ay] == e {
				px = append(px, smin+i)
				py = append(py, ay)
			}
		}
	}
	if len(px) == 0 {
		out := blockPool.GetUncleared(1)
		out[0] = b
		return out, 0
	}

	matched := blockPool.GetUncleared(len(px) + 1)[:0]
	total := 0
	for m := range b.Chain(x, y, px, py) {
		matched = append(matched, m)
		total += m.X1 - m.X0
	}
	return b.Invert(matched), total
}

// maxBlockDiag returns the maximum (X1-X0)+(Y1-Y0) across bs so the Myers
// workspace can be sized once across all anchor blocks.
func maxBlockDiag(bs []block.Block) int {
	m := 0
	for _, b := range bs {
		m = max(m, b.Size())
	}
	return m
}

// solveBlocksParallel runs the two-goroutine slow path of [solveBlocks].
//
// Outlined via go:noinline so [solveBlocks] stays inlineable and the heap
// allocations for wg and the goroutine closure occur only on the parallel path.
//
//go:noinline
func solveBlocksParallel[S blockSolver](rx, ry rvecs.Vec, s S, bs []block.Block, split int) {
	// Cap parallelism at two goroutines to limit dispatch and scratch-pool
	// overhead and leave headroom for concurrent callers and parallel Bit-LCS.
	// Copy bs[split:] so callers' stack-allocated block buffers do not escape.
	right := make([]block.Block, len(bs)-split)
	copy(right, bs[split:])
	rxR, ryR := rvecs.Make(rx.Len()-1, ry.Len()-1)
	defer rvecs.Release(&rxR, &ryR)
	parallel.Run(
		func() {
			for _, b := range bs[:split] {
				s.solveBlock(rx, ry, b)
			}
		},
		func() {
			for _, b := range right {
				s.solveBlock(rxR, ryR, b)
			}
		},
	)
	for _, b := range right {
		rx.OrRange(rxR, b.X0, b.X1)
		ry.OrRange(ryR, b.Y0, b.Y1)
	}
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
	p := preprocess(rx, ry, d.x, d.y, b)
	solveInt(rx, ry, &p, d.cfg)
	p.release()
}

type funcDiff[T any] struct {
	x, y []T
	eq   func(a, b T) bool
	cfg  config.Config
}

func (d funcDiff[T]) solveBlock(rx, ry rvecs.Vec, b block.Block) {
	var s solverFunc[T]
	s.init(d.x, d.y, rx, ry)
	defer s.release()
	switch d.cfg.Mode {
	case config.ModeMinimal:
		s.solveTrimmed(b, true, d.eq)
	case config.ModeDefault:
		s.solveTrimmed(b, false, d.eq)
	default:
		panic(fmt.Sprintf("unknown mode: %v", d.cfg.Mode))
	}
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
	p := preprocessHash(rx, ry, d.x, d.y, b, d.h)
	defer p.release()
	solveInt(rx, ry, &p, d.cfg)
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
	if b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1 {
		markSingle(rx, ry, b, func(s, t int) bool {
			si, ti := s-b.X0, t-b.Y0
			return xs[xb[si]:xb[si+1]] == ys[yb[ti]:yb[ti+1]]
		})
		return
	}
	p := preprocessLines(rx, ry, xs, ys, xb, yb, b)
	solveInt(rx, ry, &p, d.cfg)
	p.release()
}

// solveInt computes the diff of the preprocessed inputs in p in the mode given
// by cfg and records the result in rx and ry.
func solveInt(rx, ry rvecs.Vec, p *preprocessed, cfg config.Config) {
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
		if p.nanchors > 0 && totalDiag > anchoringHeuristicMinInputLen {
			if isSubseq(p.x0[b.X0:b.X1], p.y0[b.Y0:b.Y1]) {
				markSubseqIndexed(rx, p.x0, p.y0, p.xidx, b)
				break
			}
			if isSubseq(p.y0[b.Y0:b.Y1], p.x0[b.X0:b.X1]) {
				markSubseqIndexed(ry, p.y0, p.x0, p.yidx, b.Swap())
				break
			}
			if nanchors := activeAnchors(p, b); nanchors > 0 {
				active, matched := splitAtAnchors(p.x0, p.y0, b, nanchors, p.counts)
				if acceptAnchorSplit(b, active, matched) {
					s.maxDiag = maxBlockDiag(active)
					for _, a := range active {
						s.solveTrimmed(a, false)
					}
					blockPool.Put(active)
					break
				}
				blockPool.Put(active)
			}
		}
		s.solveTrimmed(b, false)

	default:
		s.release()
		panic(fmt.Sprintf("unknown mode: %v", cfg.Mode))
	}
	s.release()
}

// isSubseq reports whether b is a subsequence of a, scanning from both ends
// and stopping once the remaining elements of a cannot cover b.
func isSubseq(a, b []int) bool {
	remSkip := len(a) - len(b)
	if remSkip < 0 {
		return false
	}
	i0, i1 := 0, len(a)
	j0, j1 := 0, len(b)
	for j0 < j1 {
		if a[i0] == b[j0] {
			i0++
			j0++
		} else {
			i0++
			remSkip--
			if remSkip < 0 {
				return false
			}
		}
		if j0 == j1 {
			return true
		}
		if a[i1-1] == b[j1-1] {
			i1--
			j1--
		} else {
			i1--
			remSkip--
			if remSkip < 0 {
				return false
			}
		}
	}
	return true
}

// activeAnchors returns the number of unique 1:1 anchors remaining inside the
// trimmed block b. Because common prefixes and suffixes stripped from p.x0 and
// p.y0 contain matching 1:1 elements on both sides, counting anchors in
// p.x0[b.X0:b.X1] is exact.
func activeAnchors(p *preprocessed, b block.Block) int {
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

// acceptAnchorSplit reports whether splitting b into active (matching matched
// elements) meaningfully reduces work without forcing excessive edit skew.
//
// Because matched elements contribute equally to X and Y, sum_i (N_i - M_i) =
// N - M, so sum_i |N_i - M_i| >= |N - M| by the triangle inequality. Thus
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
	if uint64(skewPenalty) > 2*uint64(matched) {
		return false
	}
	return uint64(matched)*64 >= uint64(N)+uint64(M) || (skewPenalty == 0 && sumArea <= origArea/2)
}
