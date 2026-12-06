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

// splitOutcome classifies the result of a Myers or Bidirectional Wu split.
type splitOutcome uint8

const (
	// splitMidpoint means mid holds a matching diagonal sequence that splits
	// the block into two strictly smaller subproblems.
	splitMidpoint splitOutcome = iota
	// splitSubseq means P == 0: the shorter side is a subsequence of the
	// longer side, so the remaining edits can be marked in one pass.
	splitSubseq
)

// splitResult holds the outcome of [myersInt.splitMyers], [myersInt.splitWu],
// [myersFunc.splitMyers], or [myersFunc.splitWu]. When outcome is
// [splitMidpoint], mid holds the matching diagonal sequence and opt0/opt1
// report whether the left/right subproblems run in optimal mode.
type splitResult struct {
	mid        block.Block
	opt0, opt1 bool
	outcome    splitOutcome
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
		if smin <= s && s < smax && tmin <= t && t < tmax && (s > smin || t > tmin) && fbest < s+t {
			fbest, fbestk = s+t, k
		}
	}
	bbest, bbestk := math.MaxInt, math.MaxInt
	for k := bmin; k <= bmax; k += 2 {
		s := vb[k+v0]
		t := s - k
		if smin < s && s <= smax && tmin < t && t <= tmax && (s < smax || t < tmax) && s+t < bbest {
			bbest, bbestk = s+t, k
		}
	}
	if fbest != math.MinInt && (bbest == math.MaxInt || (smax+tmax)-bbest < fbest-(smin+tmin)) {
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
	smid, tmid := smin+(smax-smin)/2, tmin+(tmax-tmin)/2
	return splitResult{mid: block.Make(smid, tmid, smid, tmid)}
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

// wuOverlapSplitForward returns a valid split block for a forward Wu overlap
// [sStart, s] on diagonal k, stepping back one incoming edge (horizontal if
// cameFromX, vertical otherwise) if the overlap is an empty diagonal at
// (smax, tmax) so both subproblems shrink strictly.
func wuOverlapSplitForward(sStart, s, k, smax, tmax int, cameFromX bool) block.Block {
	if sStart == smax && sStart-k == tmax {
		if cameFromX {
			return block.Make(smax-1, tmax, smax-1, tmax)
		}
		return block.Make(smax, tmax-1, smax, tmax-1)
	}
	return block.Make(sStart, sStart-k, s, s-k)
}

// wuOverlapSplitBackward returns a valid split block for a backward Wu overlap
// [s, sStart] on diagonal k, stepping forward one incoming edge (horizontal if
// cameFromX, vertical otherwise) if the overlap is an empty diagonal at
// (smin, tmin) so both subproblems shrink strictly.
func wuOverlapSplitBackward(s, sStart, k, smin, tmin int, cameFromX bool) block.Block {
	if sStart == smin && sStart-k == tmin {
		if cameFromX {
			return block.Make(smin+1, tmin, smin+1, tmin)
		}
		return block.Make(smin, tmin+1, smin, tmin+1)
	}
	return block.Make(s, s-k, sStart, sStart-k)
}

// wuOuterSplitBackward constructs the split block for a backward Wu overlap at
// outside-band diagonal k (step-2 sweep, so neighbors k-1 and k+1 hold the
// preceding frontier).
func wuOuterSplitBackward(vb []int, v0, k, smin, tmin int) block.Block {
	a := vb[v0+k+1] - 1
	if vb[v0+k+1] <= smin || vb[v0+k+1] >= wuPosInf {
		a = wuPosInf
	}
	b := vb[v0+k-1]
	if b-k < tmin {
		b = wuPosInf
	}
	return wuOverlapSplitBackward(vb[v0+k], min(a, b), k, smin, tmin, a <= b)
}

// wuTooExpensive scans the active even-pass Wu frontiers (outside and inside
// [bandLo, bandHi]) to pick the furthest-reaching interior forward or backward
// endpoint once cumulative cell work exceeds costLimit^2 / 2, falling back to
// the geometric midpoint if every frontier is already on the grid boundary.
func wuTooExpensive(vf, vb []int, v0, flmin, frmax, blmin, brmax, bandLo, bandHi int, b block.Block) splitResult {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	fbest, fbs, fbt := math.MinInt, 0, 0
	scanFwd := func(lo, hi, step int) {
		for k := lo; k <= hi; k += step {
			s := vf[v0+k]
			t := s - k
			if smin <= s && s < smax && tmin <= t && t < tmax && (s > smin || t > tmin) && s+t > fbest {
				fbest, fbs, fbt = s+t, s, t
			}
		}
	}
	scanFwd(flmin, bandLo-2, 2)
	scanFwd(bandLo, bandHi, 1)
	scanFwd(bandHi+2, frmax, 2)

	bbest, bbs, bbt := math.MaxInt, 0, 0
	scanBwd := func(lo, hi, step int) {
		for k := lo; k <= hi; k += step {
			s := vb[v0+k]
			t := s - k
			if smin < s && s <= smax && tmin < t && t <= tmax && (s < smax || t < tmax) && s+t < bbest {
				bbest, bbs, bbt = s+t, s, t
			}
		}
	}
	scanBwd(blmin, bandLo-2, 2)
	scanBwd(bandLo, bandHi, 1)
	scanBwd(bandHi+2, brmax, 2)

	if fbest != math.MinInt && (bbest == math.MaxInt || (smax+tmax)-bbest < fbest-(smin+tmin)) {
		return splitResult{mid: block.Make(fbs, fbt, fbs, fbt)}
	}
	if bbest != math.MaxInt {
		return splitResult{mid: block.Make(bbs, bbt, bbs, bbt)}
	}
	smid, tmid := smin+(smax-smin)/2, tmin+(tmax-tmin)/2
	return splitResult{mid: block.Make(smid, tmid, smid, tmid)}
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

// wuGoodDiagonal scans the active forward and backward Wu frontiers (outside
// and inside [bandLo, bandHi]) for an interior diagonal of length >= goodDiagMinLen
// maximizing progress once cumulative cell work exceeds goodDiagCostLimit^2.
func wuGoodDiagonal[T any](x, y []T, b block.Block, vf, vb []int, v0, flmin, frmax, blmin, brmax, bandLo, bandHi, minV int, eq func(x, y T) bool) (r splitResult, ok bool) {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	bestV := minV

	scanFwd := func(lo, hi, step int) {
		for k := lo; k <= hi; k += step {
			s := vf[v0+k]
			t := s - k
			if s-smin < goodDiagMinLen || s >= smax || t-tmin < goodDiagMinLen || t >= tmax {
				continue
			}
			v := 2 * min(s-smin, t-tmin)
			if v <= bestV || !eq(x[s-goodDiagMinLen], y[t-goodDiagMinLen]) {
				continue
			}
			ps, pt := s, t
			for ps > smin && pt > tmin && eq(x[ps-1], y[pt-1]) {
				ps--
				pt--
			}
			if s-ps >= goodDiagMinLen {
				bestV = v
				r, ok = splitResult{mid: block.Make(ps, pt, s, t), opt0: true}, true
			}
		}
	}
	scanFwd(flmin, bandLo-2, 2)
	scanFwd(bandLo, bandHi, 1)
	scanFwd(bandHi+2, frmax, 2)

	scanBwd := func(lo, hi, step int) {
		for k := lo; k <= hi; k += step {
			s := vb[v0+k]
			t := s - k
			if s <= smin || smax-s < goodDiagMinLen || t <= tmin || tmax-t < goodDiagMinLen {
				continue
			}
			v := 2 * min(smax-s, tmax-t)
			if v <= bestV || !eq(x[s+goodDiagMinLen-1], y[t+goodDiagMinLen-1]) {
				continue
			}
			ns, nt := s, t
			for ns < smax && nt < tmax && eq(x[ns], y[nt]) {
				ns++
				nt++
			}
			if ns-s >= goodDiagMinLen {
				bestV = v
				r, ok = splitResult{mid: block.Make(s, t, ns, nt), opt1: true}, true
			}
		}
	}
	scanBwd(blmin, bandLo-2, 2)
	scanBwd(bandLo, bandHi, 1)
	scanBwd(bandHi+2, brmax, 2)
	return
}
