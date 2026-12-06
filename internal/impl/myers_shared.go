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

import "math"

// myersCostLimit sets the TOO_EXPENSIVE cost limit to the approximate square
// root of diagonals, bounded below by [minCostLimit].
func myersCostLimit(diagonals int) int {
	costLimit := 1
	for i := diagonals; i != 0; i >>= 2 {
		costLimit <<= 1
	}
	return max(minCostLimit, costLimit)
}

// fwdPrevDiag reconstructs the length of the trailing diagonal ending at (s, t)
// on forward diagonal k from the preceding (d-1)-frontier entry in vf.
func fwdPrevDiag(vf []int, v0, k, s, t int) int {
	k0 := k + v0
	pk := k - 1
	if vf[k0-1] < vf[k0+1] {
		pk = k + 1
	}
	ps := vf[pk+v0]
	return min(s-ps, t-(ps-pk))
}

// bwdPrevDiag reconstructs the length of the leading diagonal starting at (s, t)
// on backward diagonal k from the preceding (d-1)-frontier entry in vb.
func bwdPrevDiag(vb []int, v0, k, s, t int) int {
	k0 := k + v0
	pk := k + 1
	if vb[k0-1] < vb[k0+1] {
		pk = k - 1
	}
	ps := vb[pk+v0]
	return min(ps-s, (ps-pk)-t)
}

// stepFrontierLo expands a lower diagonal frontier by 1 (initializing the
// outer sentinel) until it hits limit, then contracts it by 1 to stay inside
// the edit grid while preserving diagonal parity.
func stepFrontierLo(v []int, v0, cur, limit, sentinel int) int {
	if cur > limit {
		cur--
		v[v0+cur-1] = sentinel
		return cur
	}
	return cur + 1
}

// stepFrontierHi is the upper-bound analog of [stepFrontierLo].
func stepFrontierHi(v []int, v0, cur, limit, sentinel int) int {
	if cur < limit {
		cur++
		v[v0+cur+1] = sentinel
		return cur
	}
	return cur - 1
}

// myersGoodDiagonal scans the active forward and backward Myers frontiers for
// an interior diagonal of length >= goodDiagMinLen maximizing progress toward
// the center once d >= goodDiagCostLimit.
func myersGoodDiagonal(vf, vb []int, v0, fmin, fmax, bmin, bmax, fmid, bmid, smin, smax, tmin, tmax, d int) (s0, s1, t0, t1 int, opt0, opt1, ok bool) {
	bestV := goodDiagMagic * d
	for k := fmin; k <= fmax; k += 2 {
		s := vf[k+v0]
		t := s - k
		if s < smin || smax <= s || t < tmin || tmax <= t {
			continue
		}
		v := (s - smin) + (t - tmin) - max(fmid-k, k-fmid)
		if v <= bestV {
			continue
		}
		if diag := fwdPrevDiag(vf, v0, k, s, t); diag >= goodDiagMinLen {
			bestV, ok = v, true
			s0, s1, t0, t1, opt0, opt1 = s-diag, s, t-diag, t, true, false
		}
	}
	for k := bmin; k <= bmax; k += 2 {
		s := vb[k+v0]
		t := s - k
		if s < smin || smax <= s || t < tmin || tmax <= t {
			continue
		}
		v := (smax - s) + (tmax - t) - max(bmid-k, k-bmid)
		if v <= bestV {
			continue
		}
		if diag := bwdPrevDiag(vb, v0, k, s, t); diag >= goodDiagMinLen {
			bestV, ok = v, true
			s0, s1, t0, t1, opt0, opt1 = s, s+diag, t, t+diag, false, true
		}
	}
	return
}

// myersTooExpensive picks the furthest-reaching interior forward or backward
// Myers frontier endpoint once d >= costLimit.
func myersTooExpensive(vf, vb []int, v0, fmin, fmax, bmin, bmax, smin, smax, tmin, tmax int) (s0, s1, t0, t1 int, opt0, opt1 bool) {
	fbest, fbestk := math.MinInt, math.MinInt
	for k := fmin; k <= fmax; k += 2 {
		s := vf[k+v0]
		t := s - k
		if smin <= s && s < smax && tmin <= t && t < tmax && fbest < s+t {
			fbest, fbestk = s+t, k
		}
	}
	bbest, bbestk := math.MaxInt, math.MaxInt
	for k := bmin; k <= bmax; k += 2 {
		s := vb[k+v0]
		t := s - k
		if smin <= s && s < smax && tmin <= t && t < tmax && s+t < bbest {
			bbest, bbestk = s+t, k
		}
	}
	if fbest != math.MinInt && (smax+tmax)-bbest < fbest-(smin+tmin) {
		s := vf[fbestk+v0]
		t := s - fbestk
		diag := fwdPrevDiag(vf, v0, fbestk, s, t)
		return s - diag, s, t - diag, t, true, false
	}
	if bbest != math.MaxInt {
		s := vb[bbestk+v0]
		t := s - bbestk
		diag := bwdPrevDiag(vb, v0, bbestk, s, t)
		return s, s + diag, t, t + diag, false, true
	}
	panic("no best path found")
}
