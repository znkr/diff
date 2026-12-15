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

// Package rvecs contains functions to work with the result vectors, the
// internal representation that's used by the myers algorithm and is then
// translated to a user facing API. The internal representation is separate from
// the exported representation because it needs to solve a number of different
// problems.
package rvecs

import (
	"znkr.io/diff/internal/bitset"
	"znkr.io/diff/internal/block"
)

// Vec is a result vector: a bit vector with one bit per input element. A set
// bit marks a changed element. The zero value has length 0.
type Vec struct {
	bitset.Vec
}

// Make returns zeroed result vectors for inputs with n and m elements. Each
// vector has one extra element at the end that stays unchanged. Call [Release]
// when they are no longer needed.
func Make(n, m int) (rx, ry Vec) {
	a, b := bitset.MakePair(n+1, m+1)
	return Vec{a}, Vec{b}
}

// Release returns result vectors created by [Make] to the pool and zeroes both
// values. The caller must not use rx or ry after Release.
func Release(rx, ry *Vec) {
	bitset.ReleasePair(&rx.Vec, &ry.Vec)
}

// OrRange merges set bits from other in element range [lo, hi) into v.
func (v Vec) OrRange(other Vec, lo, hi int) {
	v.Vec.OrRange(other.Vec, lo, hi)
}

// EditsLen returns the total number of Delete, Insert, and Match operations
// encoded by valid result vectors rx and ry. Every element of x appears once
// (as Delete or Match) and each set bit in ry adds one Insert.
func EditsLen(rx, ry Vec) int {
	return max(0, rx.Len()-1) + ry.OnesCount()
}

// Cursor steps across consecutive Delete, Insert, and Match runs of rx and ry
// within [X0, X1) x [Y0, Y1).
type Cursor struct {
	s, t       int
	s1, t1     int
	S0, S1     int // Delete run [S0, S1) in x
	T0, T1     int // Insert run [T0, T1) in y
	MS, MT, MK int // Match run [MS, MS+MK) in x and [MT, MT+MK) in y
}

// NewCursor returns a Cursor over b.
func NewCursor(b block.Block) Cursor {
	return Cursor{s: b.X0, t: b.Y0, s1: b.X1, t1: b.Y1}
}

// Step advances c through the next Delete, Insert, and Match runs (any of which
// may be empty) and reports whether any elements remain in this step.
func (c *Cursor) Step(rx, ry Vec) bool {
	s, t, s1, t1 := c.s, c.t, c.s1, c.t1
	if s >= s1 && t >= t1 {
		return false
	}
	ds := s
	if s < s1 && rx.Get(s) {
		s = min(rx.NextClear(s), s1)
	}
	dt := t
	if t < t1 && ry.Get(t) {
		t = min(ry.NextClear(t), t1)
	}
	k := 0
	ms, mt := s, t
	if s < s1 && t < t1 {
		k = min(min(rx.NextSet(s), s1)-s, min(ry.NextSet(t), t1)-t)
		s += k
		t += k
	}
	c.s, c.t = s, t
	c.S0, c.S1 = ds, ms
	c.T0, c.T1 = dt, mt
	c.MS, c.MT, c.MK = ms, mt, k
	return true
}
