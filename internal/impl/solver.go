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
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/rvecs"
)

// solverInt coordinates the diff solver cascade over preprocessed dense
// integer IDs:
//
//  1. Trivial shortcuts (0xM, Nx0, 1x1, and 1xN / Nx1 single-element scans)
//  2. Linear-space Myers for near-square subproblems (|N - M| < 16)
//  3. Potential-Guided Bidirectional Myers-Wu for asymmetric subproblems
//
// Separating solverInt from myersInt keeps the frontier engine pure (free of
// result-vector indirection) and avoids heap-allocating solver state.
type solverInt struct {
	x, y       []int
	xidx, yidx []int
	rx, ry     rvecs.Vec
	costDiag   int
	maxDiag    int
	myers      myersInt
}

func (s *solverInt) init(x, y, xidx, yidx []int, rx, ry rvecs.Vec, totalDiag int) {
	s.x, s.y = x, y
	s.xidx, s.yidx = xidx, yidx
	s.rx, s.ry = rx, ry
	s.costDiag = totalDiag
	s.maxDiag = totalDiag
}

func (s *solverInt) release() {
	s.myers.release()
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
	if b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1 {
		markSingleIndexed(s.rx, s.ry, s.x, s.y, s.xidx, s.yidx, b)
		return
	}
	s.myers.prepare(s.x, s.y, b, s.maxDiag, s.costDiag)
	s.compareTrimmed(b, optimal)
}

// compare recursively solves a sub-block within an already-prepared myersInt
// workspace.
func (s *solverInt) compare(b block.Block, optimal bool) {
	s.compareTrimmed(trimBounds(s.x, s.y, b), optimal)
}

func (s *solverInt) compareTrimmed(b block.Block, optimal bool) {
	if markTrivialIndexed(s.rx, s.ry, s.xidx, s.yidx, b) {
		return
	}
	N, M := b.X1-b.X0, b.Y1-b.Y0
	if N == 1 || M == 1 {
		markSingleIndexed(s.rx, s.ry, s.x, s.y, s.xidx, s.yidx, b)
		return
	}

	if N-M >= 16 {
		r := s.myers.splitWu(b, optimal)
		if r.outcome == splitSubseq {
			markSubseqIndexed(s.rx, s.x, s.y, s.xidx, b)
			return
		}
		s.compare(b.Before(r.mid.X0, r.mid.Y0), r.opt0)
		s.compare(b.After(r.mid.X1, r.mid.Y1), r.opt1)
		return
	}

	if M-N >= 16 {
		s.myers.swapXY()
		r := s.myers.splitWu(b.Swap(), optimal)
		s.myers.swapXY()
		if r.outcome == splitSubseq {
			markSubseqIndexed(s.ry, s.y, s.x, s.yidx, b.Swap())
			return
		}
		mid := r.mid.Swap()
		s.compare(b.Before(mid.X0, mid.Y0), r.opt0)
		s.compare(b.After(mid.X1, mid.Y1), r.opt1)
		return
	}

	r := s.myers.splitMyers(b, optimal)
	s.compare(b.Before(r.mid.X0, r.mid.Y0), r.opt0)
	s.compare(b.After(r.mid.X1, r.mid.Y1), r.opt1)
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
	if b.X1-b.X0 == 1 || b.Y1-b.Y0 == 1 {
		markSingle(s.rx, s.ry, b, func(i, j int) bool { return eq(s.x[i], s.y[j]) })
		return
	}
	s.myers.prepare(s.x, s.y, b)
	s.compareTrimmed(b, optimal, eq)
}

func (s *solverFunc[T]) compare(b block.Block, optimal bool, eq func(a, b T) bool) {
	s.compareTrimmed(trimBoundsEq(s.x, s.y, b, eq), optimal, eq)
}

func (s *solverFunc[T]) compareTrimmed(b block.Block, optimal bool, eq func(a, b T) bool) {
	if markTrivial(s.rx, s.ry, b) {
		return
	}
	N, M := b.X1-b.X0, b.Y1-b.Y0
	if N == 1 || M == 1 {
		markSingle(s.rx, s.ry, b, func(i, j int) bool { return eq(s.x[i], s.y[j]) })
		return
	}

	if d := N - M; d >= 16 && (optimal || uint64(d)*8 >= uint64(M)) {
		r := s.myers.splitWu(b, optimal, eq)
		if r.outcome == splitSubseq {
			markSubseq(s.rx, s.x, s.y, b, eq)
			return
		}
		s.compare(b.Before(r.mid.X0, r.mid.Y0), r.opt0, eq)
		s.compare(b.After(r.mid.X1, r.mid.Y1), r.opt1, eq)
		return
	}

	if d := M - N; d >= 16 && (optimal || uint64(d)*8 >= uint64(N)) {
		s.myers.swapXY()
		r := s.myers.splitWu(b.Swap(), optimal, eq)
		s.myers.swapXY()
		if r.outcome == splitSubseq {
			markSubseq(s.ry, s.y, s.x, b.Swap(), eq)
			return
		}
		mid := r.mid.Swap()
		s.compare(b.Before(mid.X0, mid.Y0), r.opt0, eq)
		s.compare(b.After(mid.X1, mid.Y1), r.opt1, eq)
		return
	}

	r := s.myers.splitMyers(b, optimal, eq)
	s.compare(b.Before(r.mid.X0, r.mid.Y0), r.opt0, eq)
	s.compare(b.After(r.mid.X1, r.mid.Y1), r.opt1, eq)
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
