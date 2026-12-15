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
	"runtime"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/parallel"
	"znkr.io/diff/internal/rvecs"
)

// solverInt coordinates the diff solver cascade over preprocessed dense
// integer IDs:
//
//  1. Trivial shortcuts (0xM, Nx0, 1x1, and 1xN / Nx1 single-element scans)
//  2. Linear-space Myers for near-square subproblems (|N - M| < 4)
//  3. Potential-Guided Bidirectional Myers-Wu for asymmetric subproblems
//  4. Bit-Parallel LCS with Hirschberg divide-and-conquer when Myers or Wu
//     hits its crossover threshold, routing low-edit Hirschberg leaves back to
//     Myers/Wu.
//
// Separating solverInt from myersInt and bitLCS keeps the frontier and
// bit-vector engines pure (free of result-vector indirection or cross-engine
// callbacks) and avoids heap-allocating solver state.
type solverInt struct {
	x, y       []int
	xidx, yidx []int
	rx, ry     rvecs.Vec
	numIDs     int
	costDiag   int
	maxDiag    int
	myers      myersInt
	bitLCS     bitLCS
}

func (s *solverInt) init(x, y, xidx, yidx []int, rx, ry rvecs.Vec, numIDs, totalDiag int) {
	s.x, s.y = x, y
	s.xidx, s.yidx = xidx, yidx
	s.rx, s.ry = rx, ry
	s.numIDs = numIDs
	s.costDiag = totalDiag
	s.maxDiag = totalDiag
}

func (s *solverInt) release() {
	s.myers.release()
	s.bitLCS.release()
}

// solve trims any common prefix/suffix of b and solves the remaining
// subproblem, lazily preparing Myers v-arrays only if a non-trivial graph
// search is needed.
func (s *solverInt) solve(b block.Block, optimal bool) {
	s.solveTrimmed(trimBounds(s.x, s.y, b), optimal)
}

// solveTrimmed solves an already prefix/suffix-trimmed block b.
func (s *solverInt) solveTrimmed(b block.Block, optimal bool) {
	if markTrivialIndexed(s.rx, s.ry, s.xidx, s.yidx, b) {
		return
	}
	N, M := b.X1-b.X0, b.Y1-b.Y0
	if N == 1 || M == 1 {
		markSingleIndexed(s.rx, s.ry, s.x, s.y, s.xidx, s.yidx, b)
		return
	}
	s.myers.prepare(s.x, s.y, b, s.maxDiag, s.costDiag)

	costLim := uint64(s.myers.costLimit)
	allowBitLCS := s.numIDs > 0 && min(N, M) <= int(bitLCSPosMask) &&
		(optimal || uint64(N)*uint64(M) <= costLim*costLim*bitLCSDefaultAreaFactor)

	if N-M >= 4 {
		r := s.myers.splitWu(b, optimal, allowBitLCS)
		switch r.outcome {
		case splitSubseq:
			markSubseqIndexed(s.rx, s.x, s.y, s.xidx, b)
		case splitTryBitLCS:
			s.solveBitLCS(b, M, optimal, runtime.GOMAXPROCS(0) > 1)
		default:
			s.solve(b.Before(r.mid.X0, r.mid.Y0), r.opt0)
			s.solve(b.After(r.mid.X1, r.mid.Y1), r.opt1)
		}
		return
	}

	if M-N >= 4 {
		s.myers.swapXY()
		r := s.myers.splitWu(b.Swap(), optimal, allowBitLCS)
		s.myers.swapXY()
		switch r.outcome {
		case splitSubseq:
			markSubseqIndexed(s.ry, s.y, s.x, s.yidx, b.Swap())
		case splitTryBitLCS:
			s.solveBitLCS(b, N, optimal, runtime.GOMAXPROCS(0) > 1)
		default:
			mid := r.mid.Swap()
			s.solve(b.Before(mid.X0, mid.Y0), r.opt0)
			s.solve(b.After(mid.X1, mid.Y1), r.opt1)
		}
		return
	}

	r := s.myers.splitMyers(b, optimal, allowBitLCS)
	if r.outcome == splitTryBitLCS {
		s.solveBitLCS(b, min(N, M), optimal, runtime.GOMAXPROCS(0) > 1)
		return
	}
	s.solve(b.Before(r.mid.X0, r.mid.Y0), r.opt0)
	s.solve(b.After(r.mid.X1, r.mid.Y1), r.opt1)
}

// solveBitLCS marks minimal edits for x[b.X0:b.X1] against y[b.Y0:b.Y1] using
// bit-parallel LCS and Hirschberg divide-and-conquer. It requires
// min(X1-X0, Y1-Y0) <= bitLCSPosMask and pBound >= min(X1-X0, Y1-Y0) - LCS.
func (s *solverInt) solveBitLCS(b block.Block, pBound int, optimal, allowPar bool) {
	x, y := s.x, s.y
	b = trimBounds(x, y, b)
	if markTrivialIndexed(s.rx, s.ry, s.xidx, s.yidx, b) {
		return
	}
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	N, M := smax-smin, tmax-tmin
	if N == 1 || M == 1 {
		markSingleIndexed(s.rx, s.ry, s.x, s.y, s.xidx, s.yidx, b)
		return
	}

	// Pack the shorter side into the bit-vector and split the longer side.
	var sMid, tMid, fwdLCS, bwdLCS int
	if N <= M {
		tMid = tmin + M/2
		sSplit, fl, bl := s.bitLCS.split(s.numIDs, x[smin:smax], y[tmin:tmax], min(pBound, N), allowPar)
		sMid, fwdLCS, bwdLCS = smin+sSplit, fl, bl
	} else {
		sMid = smin + N/2
		tSplit, fl, bl := s.bitLCS.split(s.numIDs, y[tmin:tmax], x[smin:smax], min(pBound, M), allowPar)
		tMid, fwdLCS, bwdLCS = tmin+tSplit, fl, bl
	}
	if s.markKnownLCS(b, fwdLCS+bwdLCS) {
		return
	}

	left := b.Before(sMid, tMid)
	right := b.After(sMid, tMid)

	if allowPar {
		w1 := uint64(sMid-smin) * uint64(tMid-tmin)
		w2 := uint64(smax-sMid) * uint64(tmax-tMid)
		if w1 >= 250_000 && w2 >= 250_000 &&
			fwdLCS > 0 && fwdLCS < min(sMid-smin, tMid-tmin) &&
			bwdLCS > 0 && bwdLCS < min(smax-sMid, tmax-tMid) {
			s.dispatchBitLCSParallel(left, right, fwdLCS, bwdLCS, optimal)
			return
		}
	}

	s.dispatchBitLCSChild(left, fwdLCS, optimal, allowPar)
	s.dispatchBitLCSChild(right, bwdLCS, optimal, allowPar)
}

// markKnownLCS marks edits for b and reports whether its exact LCS length is
// terminal (empty side, lcs == 0, or one side is a subsequence of the other).
func (s *solverInt) markKnownLCS(b block.Block, lcs int) bool {
	switch lcs {
	case 0:
		s.rx.SetSorted(s.xidx[b.X0:b.X1])
		s.ry.SetSorted(s.yidx[b.Y0:b.Y1])
	case b.X1 - b.X0:
		markSubseqIndexed(s.ry, s.y, s.x, s.yidx, b.Swap())
	case b.Y1 - b.Y0:
		markSubseqIndexed(s.rx, s.x, s.y, s.xidx, b)
	default:
		return false
	}
	return true
}

// dispatchBitLCSParallel solves left and right concurrently across two
// goroutines and merges the right side's edits into s.
//
// Outlined so the worker WaitGroup and temporary result vectors do not escape
// solveBitLCS's frame on the sequential path.
//
//go:noinline
func (s *solverInt) dispatchBitLCSParallel(left, right block.Block, fwdLCS, bwdLCS int, optimal bool) {
	rxR, ryR := rvecs.Make(s.rx.Len()-1, s.ry.Len()-1)
	defer rvecs.Release(&rxR, &ryR)

	x, y, xidx, yidx := s.x, s.y, s.xidx, s.yidx
	numIDs, costDiag := s.numIDs, s.costDiag
	parallel.Run(
		func() {
			s.dispatchBitLCSChild(left, fwdLCS, optimal, false)
		},
		func() {
			var sr solverInt
			sr.init(x, y, xidx, yidx, rxR, ryR, numIDs, right.Size())
			sr.costDiag = costDiag
			defer sr.release()
			sr.dispatchBitLCSChild(right, bwdLCS, optimal, false)
		},
	)

	s.rx.OrRange(rxR, s.xidx[right.X0], s.xidx[right.X1-1]+1)
	s.ry.OrRange(ryR, s.yidx[right.Y0], s.yidx[right.Y1-1]+1)
}

// shouldKeepBitLCSChild reports whether a Hirschberg child of size N x M with
// exact shorter-side edit count p = min(N, M) - lcs should stay in
// bit-parallel LCS rather than returning to Myers/Wu.
func shouldKeepBitLCSChild(N, M, p int) bool {
	minNM, maxNM := min(N, M), max(N, M)
	if minNM < bitLCSChildMinSide || p < bitLCSChildMinP {
		return false
	}
	delta := maxNM - minNM
	if delta < 4 {
		// Near-square children route to symmetric Myers, which meets at d = p
		// and bails unconditionally at d^2 >= N*M/bitLCSMyersFactor.
		return uint64(p)*uint64(p) >= uint64(N)*uint64(M)/bitLCSMyersFactor
	}
	return uint64(p)*(uint64(delta)+uint64(p)/2) >= uint64(N)*uint64(M)/bitLCSChildFactor
}

// dispatchBitLCSChild solves a Hirschberg subproblem b with known exact LCS
// length lcs, staying in bit-parallel LCS or returning to Myers/Wu as cheaper.
func (s *solverInt) dispatchBitLCSChild(b block.Block, lcs int, optimal, allowPar bool) {
	if s.markKnownLCS(b, lcs) {
		return
	}
	N, M := b.X1-b.X0, b.Y1-b.Y0
	p := min(N, M) - lcs
	if shouldKeepBitLCSChild(N, M, p) {
		s.solveBitLCS(b, p, optimal, allowPar)
		return
	}
	s.solve(b, optimal)
}

// solverFunc coordinates recursive Myers and Bidirectional Myers-Wu over
// arbitrary slices compared with a custom eq predicate ([DiffFunc]), keeping
// myersFunc[T] a pure frontier workspace symmetric with solverInt + myersInt.
type solverFunc[T any] struct {
	x, y   []T
	rx, ry rvecs.Vec
	myers  myersFunc[T]
}

func (s *solverFunc[T]) init(x, y []T, rx, ry rvecs.Vec) {
	s.x, s.y = x, y
	s.rx, s.ry = rx, ry
}

func (s *solverFunc[T]) release() {
	s.myers.release()
}

// solve trims any common prefix/suffix of b and solves the remaining
// subproblem.
func (s *solverFunc[T]) solve(b block.Block, optimal bool, eq func(a, b T) bool) {
	s.solveTrimmed(trimBoundsEq(s.x, s.y, b, eq), optimal, eq)
}

// solveTrimmed solves an already prefix/suffix-trimmed block b.
func (s *solverFunc[T]) solveTrimmed(b block.Block, optimal bool, eq func(a, b T) bool) {
	if markTrivial(s.rx, s.ry, b) {
		return
	}
	N, M := b.X1-b.X0, b.Y1-b.Y0
	if N == 1 || M == 1 {
		markSingle(s.rx, s.ry, b, func(i, j int) bool { return eq(s.x[i], s.y[j]) })
		return
	}
	s.myers.prepare(s.x, s.y, b)

	if N-M >= 4 {
		r := s.myers.splitWu(b, optimal, eq)
		if r.outcome == splitSubseq {
			markSubseq(s.rx, s.x, s.y, b, eq)
			return
		}
		s.solve(b.Before(r.mid.X0, r.mid.Y0), r.opt0, eq)
		s.solve(b.After(r.mid.X1, r.mid.Y1), r.opt1, eq)
		return
	}

	if M-N >= 4 {
		s.myers.swapXY()
		r := s.myers.splitWu(b.Swap(), optimal, eq)
		s.myers.swapXY()
		if r.outcome == splitSubseq {
			markSubseq(s.ry, s.y, s.x, b.Swap(), eq)
			return
		}
		mid := r.mid.Swap()
		s.solve(b.Before(mid.X0, mid.Y0), r.opt0, eq)
		s.solve(b.After(mid.X1, mid.Y1), r.opt1, eq)
		return
	}

	r := s.myers.splitMyers(b, optimal, eq)
	s.solve(b.Before(r.mid.X0, r.mid.Y0), r.opt0, eq)
	s.solve(b.After(r.mid.X1, r.mid.Y1), r.opt1, eq)
}

// markTrivial marks the edits of a trimmed block b in rx and ry if one side is
// empty or b is 1x1, and reports whether it did.
func markTrivial(rx, ry rvecs.Vec, b block.Block) bool {
	switch {
	case b.X0 == b.X1:
		ry.SetRange(b.Y0, b.Y1)
		return true
	case b.Y0 == b.Y1:
		rx.SetRange(b.X0, b.X1)
		return true
	case b.X1-b.X0 == 1 && b.Y1-b.Y0 == 1:
		// Trimming guarantees the two elements differ.
		rx.Set(b.X0)
		ry.Set(b.Y0)
		return true
	default:
		return false
	}
}

// markTrivialIndexed is like [markTrivial] but marks xidx[i] and yidx[j] for
// positions i and j in b.
func markTrivialIndexed(rx, ry rvecs.Vec, xidx, yidx []int, b block.Block) bool {
	switch {
	case b.X0 == b.X1:
		ry.SetSorted(yidx[b.Y0:b.Y1])
		return true
	case b.Y0 == b.Y1:
		rx.SetSorted(xidx[b.X0:b.X1])
		return true
	case b.X1-b.X0 == 1 && b.Y1-b.Y0 == 1:
		// Trimming guarantees the two elements differ.
		rx.Set(xidx[b.X0])
		ry.Set(yidx[b.Y0])
		return true
	default:
		return false
	}
}

// markSingle marks the edits of a non-empty, trimmed 1xM or Nx1 block (with
// M >= 2 or N >= 2).
func markSingle(rx, ry rvecs.Vec, b block.Block, eq func(s, t int) bool) {
	if b.X1-b.X0 == 1 {
		for t := b.Y0 + 1; t < b.Y1-1; t++ {
			if eq(b.X0, t) {
				ry.SetRange(b.Y0, t)
				ry.SetRange(t+1, b.Y1)
				return
			}
		}
		rx.Set(b.X0)
		ry.SetRange(b.Y0, b.Y1)
		return
	}
	for s := b.X0 + 1; s < b.X1-1; s++ {
		if eq(s, b.Y0) {
			rx.SetRange(b.X0, s)
			rx.SetRange(s+1, b.X1)
			return
		}
	}
	rx.SetRange(b.X0, b.X1)
	ry.Set(b.Y0)
}

// markSingleIndexed is like [markSingle] but compares dense integer IDs in x
// and y and marks edits through xidx and yidx.
func markSingleIndexed(rx, ry rvecs.Vec, x, y, xidx, yidx []int, b block.Block) {
	if b.X1-b.X0 == 1 {
		needle := x[b.X0]
		for t := b.Y0 + 1; t < b.Y1-1; t++ {
			if y[t] == needle {
				ry.SetSorted(yidx[b.Y0:t])
				ry.SetSorted(yidx[t+1 : b.Y1])
				return
			}
		}
		rx.Set(xidx[b.X0])
		ry.SetSorted(yidx[b.Y0:b.Y1])
		return
	}
	needle := y[b.Y0]
	for s := b.X0 + 1; s < b.X1-1; s++ {
		if x[s] == needle {
			rx.SetSorted(xidx[b.X0:s])
			rx.SetSorted(xidx[s+1 : b.X1])
			return
		}
	}
	rx.SetSorted(xidx[b.X0:b.X1])
	ry.Set(yidx[b.Y0])
}

// markSubseq marks elements of a[blk.X0:blk.X1] that do not match the
// subsequence b[blk.Y0:blk.Y1].
func markSubseq[T any](ra rvecs.Vec, a, b []T, blk block.Block, eq func(x, y T) bool) {
	t := blk.Y0
	for s := blk.X0; s < blk.X1; s++ {
		if t < blk.Y1 && eq(a[s], b[t]) {
			t++
		} else {
			ra.Set(s)
		}
	}
}

// markSubseqIndexed is like [markSubseq] for dense integer IDs, marking edits
// through aidx.
func markSubseqIndexed(ra rvecs.Vec, a, b, aidx []int, blk block.Block) {
	bi := blk.Y0
	for ai := blk.X0; ai < blk.X1; ai++ {
		if bi < blk.Y1 && a[ai] == b[bi] {
			bi++
		} else {
			ra.Set(aidx[ai])
		}
	}
}
