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

// solverInt coordinates diffing over preprocessed dense integer IDs, owning
// the index maps, result vectors, trivial-block shortcuts, and linear-space
// Myers frontier state without heap-allocating solver state.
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
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1

	s0, s1, t0, t1, opt0, opt1 := s.myers.split(smin, smax, tmin, tmax, optimal)
	s.compare(b.Before(s0, t0), opt0)
	s.compare(b.After(s1, t1), opt1)
}

// solverFunc coordinates recursive Myers over arbitrary slices compared with a
// custom eq predicate ([DiffFunc]), keeping myersFunc[T] a pure frontier
// workspace symmetric with solverInt + myersInt.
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
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	s0, s1, t0, t1, opt0, opt1 := s.myers.split(smin, smax, tmin, tmax, optimal, eq)
	s.compare(b.Before(s0, t0), opt0, eq)
	s.compare(b.After(s1, t1), opt1, eq)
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
