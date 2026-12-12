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
	"math"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/pool"
)

// splitResult holds the matching diagonal sequence mid returned by
// [myersInt.splitMyers] or [myersFunc.splitMyers], along with opt0/opt1
// reporting whether the left/right subproblems run in optimal mode.
type splitResult struct {
	mid        block.Block
	opt0, opt1 bool
}

// myersCostLimit sets the TOO_EXPENSIVE cost limit to the approximate square
// root of diagonals, bounded below by [minCostLimit].
func myersCostLimit(diagonals int) int {
	costLimit := 1
	for i := diagonals; i != 0; i >>= 2 {
		costLimit <<= 1
	}
	return max(minCostLimit, costLimit)
}

// myersPrevDiagForward returns the length of the trailing matching diagonal
// ending at (s, t) on forward diagonal k, reconstructed from the preceding
// frontier in vf.
func myersPrevDiagForward(vf []int, v0, k, s, t int) int {
	k0 := k + v0
	pk := k - 1
	if vf[k0-1] < vf[k0+1] {
		pk = k + 1
	}
	ps := vf[pk+v0]
	return min(s-ps, t-(ps-pk))
}

// myersPrevDiagBackward returns the length of the leading matching diagonal
// starting at (s, t) on backward diagonal k, reconstructed from the preceding
// frontier in vb.
func myersPrevDiagBackward(vb []int, v0, k, s, t int) int {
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
// the center once d >= goodDiagCostLimit. It also reports anyProgress, whether
// any interior frontier point exceeded the 4*d progress threshold.
func myersGoodDiagonal(vf, vb []int, v0, fmin, fmax, bmin, bmax, fmid, bmid int, b block.Block, d int) (r splitResult, ok, anyProgress bool) {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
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
		anyProgress = true
		if diag := myersPrevDiagForward(vf, v0, k, s, t); diag >= goodDiagMinLen {
			bestV, ok = v, true
			r = splitResult{mid: block.Make(s-diag, t-diag, s, t), opt0: true}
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
		anyProgress = true
		if diag := myersPrevDiagBackward(vb, v0, k, s, t); diag >= goodDiagMinLen {
			bestV, ok = v, true
			r = splitResult{mid: block.Make(s, t, s+diag, t+diag), opt1: true}
		}
	}
	return
}

// myersTooExpensive picks the furthest-reaching interior forward or backward
// Myers frontier endpoint once d >= costLimit.
func myersTooExpensive(vf, vb []int, v0, fmin, fmax, bmin, bmax int, b block.Block) splitResult {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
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
		diag := myersPrevDiagForward(vf, v0, fbestk, s, t)
		return splitResult{mid: block.Make(s-diag, t-diag, s, t), opt0: true}
	}
	if bbest != math.MaxInt {
		s := vb[bbestk+v0]
		t := s - bbestk
		diag := myersPrevDiagBackward(vb, v0, bbestk, s, t)
		return splitResult{mid: block.Make(s, t, s+diag, t+diag), opt1: true}
	}
	panic("no best path found")
}

// myersFindOverlapForward scans same-parity diagonals in [ovLo, ovHi] (step 2)
// for the first diagonal where vf meets or crosses vb, returning its matching
// diagonal block and reporting whether an overlap was found.
func myersFindOverlapForward(vf, vb []int, v0, ovLo, ovHi int) (block.Block, bool) {
	// Include sentinel neighbors ovLo-1 and ovHi+1 so 1 <= i < len(wf)-1
	// eliminates all in-loop bounds checks and reconstructs sStart from wf.
	lo, hi := v0+ovLo-1, v0+ovHi+2
	wf := vf[lo:hi]
	wb := vb[lo:hi][:len(wf)]
	wEnd := len(wf) - 1
	for i := 1; i < wEnd; i += 2 {
		if wf[i] >= wb[i] {
			k := ovLo - 1 + i
			s := wf[i]
			sStart := max(wf[i-1]+1, wf[i+1])
			return block.Make(sStart, sStart-k, s, s-k), true
		}
	}
	return block.Block{}, false
}

// myersFindOverlapBackward scans same-parity diagonals in [ovLo, ovHi] (step 2)
// for the first diagonal where vb meets or crosses vf, returning its matching
// diagonal block and reporting whether an overlap was found.
func myersFindOverlapBackward(vb, vf []int, v0, ovLo, ovHi int) (block.Block, bool) {
	lo, hi := v0+ovLo-1, v0+ovHi+2
	wb := vb[lo:hi]
	wf := vf[lo:hi][:len(wb)]
	wEnd := len(wb) - 1
	for i := 1; i < wEnd; i += 2 {
		if wb[i] <= wf[i] {
			k := ovLo - 1 + i
			s := wb[i]
			sStart := min(wb[i-1], wb[i+1]-1)
			return block.Make(s, s-k, sStart, sStart-k), true
		}
	}
	return block.Block{}, false
}

// allocFrontierBuf returns vf and vb slices of length vlen backed by buf,
// growing buf from pool.Ints if its capacity is below needCap.
func allocFrontierBuf(buf []int, vlen, needCap int) (vf, vb []int) {
	if cap(buf) < needCap {
		pool.Ints.Put(buf)
		buf = pool.Ints.GetUncleared(needCap)
	}
	buf = buf[:2*vlen]
	return buf[:vlen], buf[vlen:]
}
