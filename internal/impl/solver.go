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

import "znkr.io/diff/internal/rvecs"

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

// solve trims any common prefix/suffix of [smin, smax) x [tmin, tmax) and
// solves the remaining subproblem, lazily preparing Myers v-arrays only if a
// non-trivial graph search is needed.
func (s *solverInt) solve(smin, smax, tmin, tmax int, optimal bool) {
	smin, smax, tmin, tmax = trimBounds(s.x, s.y, smin, smax, tmin, tmax)
	s.solveTrimmed(smin, smax, tmin, tmax, optimal)
}

// solveTrimmed solves an already prefix/suffix-trimmed subproblem [smin, smax)
// x [tmin, tmax).
func (s *solverInt) solveTrimmed(smin, smax, tmin, tmax int, optimal bool) {
	if markTrivialIndexed(s.rx, s.ry, s.xidx, s.yidx, smin, smax, tmin, tmax) {
		return
	}
	s.myers.prepare(s.x, s.y, smin, smax, tmin, tmax, s.maxDiag, s.costDiag)
	s.compareTrimmed(smin, smax, tmin, tmax, optimal)
}

// compare recursively solves a sub-rectangle within an already-prepared
// myersInt workspace.
func (s *solverInt) compare(smin, smax, tmin, tmax int, optimal bool) {
	smin, smax, tmin, tmax = trimBounds(s.x, s.y, smin, smax, tmin, tmax)
	s.compareTrimmed(smin, smax, tmin, tmax, optimal)
}

func (s *solverInt) compareTrimmed(smin, smax, tmin, tmax int, optimal bool) {
	if markTrivialIndexed(s.rx, s.ry, s.xidx, s.yidx, smin, smax, tmin, tmax) {
		return
	}

	s0, s1, t0, t1, opt0, opt1 := s.myers.split(smin, smax, tmin, tmax, optimal)
	s.compare(smin, s0, tmin, t0, opt0)
	s.compare(s1, smax, t1, tmax, opt1)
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

// solve trims any common prefix/suffix of [smin, smax) x [tmin, tmax) and
// solves the remaining subproblem.
func (s *solverFunc[T]) solve(smin, smax, tmin, tmax int, optimal bool, eq func(a, b T) bool) {
	smin, smax, tmin, tmax = trimBoundsEq(s.x, s.y, smin, smax, tmin, tmax, eq)
	s.solveTrimmed(smin, smax, tmin, tmax, optimal, eq)
}

// solveTrimmed solves an already prefix/suffix-trimmed subproblem [smin, smax)
// x [tmin, tmax).
func (s *solverFunc[T]) solveTrimmed(smin, smax, tmin, tmax int, optimal bool, eq func(a, b T) bool) {
	if markTrivial(s.rx, s.ry, smin, smax, tmin, tmax) {
		return
	}
	s.myers.prepare(s.x, s.y, smin, smax, tmin, tmax)
	s.compareTrimmed(smin, smax, tmin, tmax, optimal, eq)
}

func (s *solverFunc[T]) compare(smin, smax, tmin, tmax int, optimal bool, eq func(a, b T) bool) {
	smin, smax, tmin, tmax = trimBoundsEq(s.x, s.y, smin, smax, tmin, tmax, eq)
	s.compareTrimmed(smin, smax, tmin, tmax, optimal, eq)
}

func (s *solverFunc[T]) compareTrimmed(smin, smax, tmin, tmax int, optimal bool, eq func(a, b T) bool) {
	if markTrivial(s.rx, s.ry, smin, smax, tmin, tmax) {
		return
	}
	s0, s1, t0, t1, opt0, opt1 := s.myers.split(smin, smax, tmin, tmax, optimal, eq)
	s.compare(smin, s0, tmin, t0, opt0, eq)
	s.compare(s1, smax, t1, tmax, opt1, eq)
}

// markTrivial marks the edits of a trimmed range [smin, smax) x [tmin, tmax)
// in rx and ry if one side is empty or the range is 1x1, and reports whether
// it did.
func markTrivial(rx, ry rvecs.Vec, smin, smax, tmin, tmax int) bool {
	switch {
	case smin == smax:
		ry.SetRange(tmin, tmax)
		return true
	case tmin == tmax:
		rx.SetRange(smin, smax)
		return true
	case smax-smin == 1 && tmax-tmin == 1:
		// Trimming guarantees the two elements differ.
		rx.Set(smin)
		ry.Set(tmin)
		return true
	default:
		return false
	}
}

// markTrivialIndexed is like [markTrivial] but marks xidx[i] and yidx[j] for
// positions i and j in the range.
func markTrivialIndexed(rx, ry rvecs.Vec, xidx, yidx []int, smin, smax, tmin, tmax int) bool {
	switch {
	case smin == smax:
		ry.SetSorted(yidx[tmin:tmax])
		return true
	case tmin == tmax:
		rx.SetSorted(xidx[smin:smax])
		return true
	case smax-smin == 1 && tmax-tmin == 1:
		// Trimming guarantees the two elements differ.
		rx.Set(xidx[smin])
		ry.Set(yidx[tmin])
		return true
	default:
		return false
	}
}
