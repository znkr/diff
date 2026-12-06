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

// myersInt holds the diagonal frontier workspace for linear-space Myers and
// Potential-Guided Bidirectional Myers-Wu over dense integer slices.
// Result-vector marking is owned by [solverInt].
//
// Kept separate from [myersFunc] so the integer sweep helpers compile without
// generic/callback overhead or inner-loop stack spills on amd64 and arm64.
type myersInt struct {
	x, y      []int
	vf, vb    []int
	v0        int
	costLimit int
}

// prepare configures m to search sub-blocks of b, sizing the frontier buffer for at least
// max(minDiag, diagonals) so repeated anchor active do not re-allocate while
// keeping vf/vb tightly sliced to the active block.
func (m *myersInt) prepare(x, y []int, b block.Block, minDiag, costDiag int) {
	diagonals := b.Size()
	vlen := diagonals + 3
	m.vf, m.vb = allocFrontierBuf(m.vf, vlen, 2*(max(minDiag, diagonals)+3))
	m.x = x
	m.y = y
	m.v0 = (b.Y1 - b.X0) + 1
	if m.costLimit == 0 {
		m.costLimit = myersCostLimit(max(costDiag, diagonals))
	}
}

func (m *myersInt) release() {
	pool.Ints.Put(m.vf)
	m.vf = nil
	m.vb = nil
}

func (m *myersInt) swapXY() {
	m.x, m.y = m.y, m.x
	m.v0 = len(m.vf) - 1 - m.v0
}

// splitMyers splits b using symmetric bidirectional Myers. Both ranges of b
// must be non-empty with no common prefix or suffix.
func (m *myersInt) splitMyers(b block.Block, optimal bool) splitResult {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	N, M := smax-smin, tmax-tmin
	x, y := m.x[:smax], m.y[:tmax]
	xb, yb := m.x[smin:], m.y[tmin:]
	vf, vb := m.vf, m.vb
	v0 := m.v0

	kmin, kmax := smin-tmax, smax-tmin
	fmid, bmid := smin-tmin, smax-tmax
	fmin, fmax := fmid, fmid
	bmin, bmax := bmid, bmid
	odd := (N-M)%2 != 0
	smin1 := smin + 1

	vf[v0+fmid] = smin
	vb[v0+bmid] = smax
	nextGoodDiag := goodDiagCostLimit
	for d := 1; ; d++ {
		fmin = stepFrontierLo(vf, v0, fmin, kmin, math.MinInt)
		fmax = stepFrontierHi(vf, v0, fmax, kmax, math.MinInt)
		myersSweepForward(x, y, vf[v0+fmin-1:v0+fmax+2], fmin-1)
		if odd {
			if ovLo, ovHi := max(fmin, bmin), min(fmax, bmax); ovLo <= ovHi {
				if mid, found := myersFindOverlapForward(vf, vb, v0, ovLo, ovHi); found {
					return splitResult{mid: mid, opt0: true, opt1: true}
				}
			}
		}

		bmin = stepFrontierLo(vb, v0, bmin, kmin, math.MaxInt)
		bmax = stepFrontierHi(vb, v0, bmax, kmax, math.MaxInt)
		myersSweepBackward(xb, yb, vb[v0+bmin-1:v0+bmax+2], bmin-1-fmid, smin1)
		if !odd {
			if ovLo, ovHi := max(bmin, fmin), min(bmax, fmax); ovLo <= ovHi {
				if mid, found := myersFindOverlapBackward(vb, vf, v0, ovLo, ovHi); found {
					return splitResult{mid: mid, opt0: true, opt1: true}
				}
			}
		}

		if optimal {
			continue
		}

		// Heuristic (GOOD_DIAGONAL): Once d reaches goodDiagCostLimit, scan for
		// a long diagonal to split the search space. When no diagonal exceeds
		// the 4*d progress threshold, skip the next 15 steps to avoid scanning
		// the frontier on every step of dissimilar inputs.
		if d >= nextGoodDiag {
			r, ok, anyProgress := myersGoodDiagonal(vf, vb, v0, fmin, fmax, bmin, bmax, fmid, bmid, b, d)
			if ok {
				return r
			}
			if !anyProgress {
				nextGoodDiag = d + 16
			}
		}

		// Heuristic (TOO_EXPENSIVE): Abort the search once d reaches costLimit.
		if d >= m.costLimit {
			return myersTooExpensive(vf, vb, v0, fmin, fmax, bmin, bmax, b)
		}
	}
}

// myersSweepForward advances wf across odd indices (step 2), where index w maps
// to diagonal k0+w and neighbors w-1 and w+1 lie in wf.
//
// Keep out-of-line: inlining into splitMyers merges its state into the loop
// frame, adding inner-loop stack reloads on AMD64 and slowing ARM64.
//
//go:noinline
func myersSweepForward(x, y, wf []int, k0 int) {
	wEnd := len(wf) - 1
	for w := 1; w < wEnd; w += 2 {
		s := max(wf[w-1]+1, wf[w+1])
		t := s - (k0 + w)
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && x[s] == y[t] {
			s++
			t++
		}
		wf[w] = s
	}
}

// myersSweepBackward advances wb across odd indices (step 2), where xb =
// x[smin:], yb = y[tmin:], smin1 = smin+1, and index w maps to diagonal offset
// k0+w.
//
// Keep out-of-line; see [myersSweepForward].
//
//go:noinline
func myersSweepBackward(xb, yb, wb []int, k0, smin1 int) {
	// Shift i by smin1 so xb[i] is x[s-1]; decrementing past 0 wraps uint(i)
	// >= uint(len(xb)), stopping at smin with one unsigned check per axis.
	wEnd := len(wb) - 1
	for w := 1; w < wEnd; w += 2 {
		i := min(wb[w-1], wb[w+1]-1) - smin1
		j := i - (k0 + w)
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && xb[i] == yb[j] {
			i--
			j--
		}
		wb[w] = i + smin1
	}
}

// splitWu splits b (with b.X1-b.X0 >= b.Y1-b.Y0 >= 2) using Potential-Guided
// Bidirectional Myers-Wu. It returns outcome [splitSubseq] when P == 0. Both
// ranges of b must have no common prefix or suffix.
func (m *myersInt) splitWu(b block.Block, optimal bool) splitResult {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	delta := (smax - smin) - (tmax - tmin)
	x, y := m.x[:smax], m.y[:tmax]
	xb, yb := m.x[smin:], m.y[tmin:]
	vf, vb := m.vf, m.vb
	v0 := m.v0
	fmid, bmid := smin-tmin, smax-tmax
	kmin, kmax := smin-tmax, smax-tmin
	smin1 := smin + 1

	wuInitBandForward(x, y, vf[v0+fmid:v0+bmid+1], fmid, smin)
	if vf[v0+bmid] == smax {
		return splitResult{outcome: splitSubseq}
	}
	wuInitBandBackward(xb, yb, vb[v0+fmid:v0+bmid+1], delta, smin1, smax)

	vf[v0+fmid-1] = wuNegInf
	vf[v0+bmid+1] = wuNegInf
	vb[v0+fmid-1] = wuPosInf
	vb[v0+bmid+1] = wuPosInf

	const goodDiagBudget = uint64(goodDiagCostLimit) * uint64(goodDiagCostLimit)
	tooExpBudget := uint64(m.costLimit) * uint64(m.costLimit) / 2

	flmin, frmax := fmid, bmid
	blmin, brmax := fmid, bmid
	for q := 1; ; q++ {
		// Phase 1: Odd forward pass c_f = 2q - 1 (outside band only).
		flmin = stepFrontierLo(vf, v0, flmin, kmin, wuNegInf)
		frmax = stepFrontierHi(vf, v0, frmax, kmax, wuNegInf)
		if flmin <= fmid-1 {
			wuSweepOuterForward(x, y, vf[v0+flmin-1:v0+fmid+1], flmin-1)
		}
		if bmid+1 <= frmax {
			wuSweepOuterForward(x, y, vf[v0+bmid:v0+frmax+2], bmid)
		}

		// Phase 2: Odd backward pass c_b = 2q - 1 (outside band; P = 2q - 1).
		blmin = stepFrontierLo(vb, v0, blmin, kmin, wuPosInf)
		brmax = stepFrontierHi(vb, v0, brmax, kmax, wuPosInf)
		if blmin <= fmid-1 {
			lo, hi := v0+blmin-1, v0+fmid+1
			if w := wuSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], blmin-1-fmid, smin1); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, blmin-1+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}
		if bmid+1 <= brmax {
			lo, hi := v0+bmid, v0+brmax+2
			if w := wuSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], bmid-fmid, smin1); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, bmid+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}

		// Phase 3: Even forward pass c_f = 2q (outside + band; P = 2q - 1).
		// Any path visiting an even-offset outside diagonal at (2q, 2q - 2)
		// entered it via a +1 step from an odd-offset outside neighbor at
		// (2q - 1, 2q - 1), which was caught in Phase 2.
		flmin = stepFrontierLo(vf, v0, flmin, kmin, wuNegInf)
		frmax = stepFrontierHi(vf, v0, frmax, kmax, wuNegInf)
		if flmin <= fmid-2 {
			wuSweepOuterForward(x, y, vf[v0+flmin-1:v0+fmid], flmin-1)
		}
		if bmid+2 <= frmax {
			wuSweepOuterForward(x, y, vf[v0+bmid+1:v0+frmax+2], bmid+1)
		}
		if w := wuSweepBandForward(x, y, vf[v0+fmid-1:v0+bmid+2], vb[v0+fmid-1:v0+bmid+2], fmid-1); w >= 0 {
			return splitResult{mid: wuBandSplitForward(m.x, m.y, b, vf, v0, fmid-1+w), opt0: optimal, opt1: optimal}
		}

		// Phase 4: Even backward pass c_b = 2q (outside + band, checks P = 2q).
		blmin = stepFrontierLo(vb, v0, blmin, kmin, wuPosInf)
		brmax = stepFrontierHi(vb, v0, brmax, kmax, wuPosInf)
		if blmin <= fmid-2 {
			lo, hi := v0+blmin-1, v0+fmid
			if w := wuSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], blmin-1-fmid, smin1); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, blmin-1+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}
		if bmid+2 <= brmax {
			lo, hi := v0+bmid+1, v0+brmax+2
			if w := wuSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], bmid+1-fmid, smin1); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, bmid+1+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}
		if w := wuSweepBandBackward(xb, yb, vb[v0+fmid-1:v0+bmid+2], vf[v0+fmid-1:v0+bmid+2], delta, smin1); w >= 0 {
			return splitResult{mid: wuBandSplitBackward(m.x, m.y, b, vb, v0, fmid-1+w), opt0: optimal, opt1: optimal}
		}

		if !optimal {
			wuCells := 2 * uint64(q) * (uint64(delta) + 2*uint64(q))
			if wuCells >= goodDiagBudget {
				prevCells := 2 * uint64(q-1) * (uint64(delta) + 2*uint64(q-1))
				if prevCells < goodDiagBudget || (q&3) == 0 {
					eqInt := func(a, b int) bool { return a == b }
					if r, ok := wuGoodDiagonal(m.x, m.y, b, vf, vb, v0, flmin, frmax, blmin, brmax, fmid, bmid, goodDiagMagic*max(q, 16), eqInt); ok {
						return r
					}
				}
			}
			if wuCells >= tooExpBudget {
				return wuTooExpensive(vf, vb, v0, flmin, frmax, blmin, brmax, fmid, bmid, b)
			}
		}
	}
}

// wuInitBandForward populates wf (diagonals fmid..bmid) for the base forward
// pass (c_f = 0) by sweeping horizontal steps left-to-right across the band.
//
// Keep out-of-line; see [myersSweepForward].
//
//go:noinline
func wuInitBandForward(x, y, wf []int, fmid, smin int) {
	if len(wf) == 0 {
		return
	}
	prevS := smin
	wf[0] = prevS
	k := fmid + 1
	for w := 1; w < len(wf); w++ {
		s := prevS + 1
		t := s - k
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && x[s] == y[t] {
			s++
			t++
		}
		wf[w] = s
		prevS = s
		k++
	}
}

// wuInitBandBackward populates wb (diagonals fmid..bmid) for the base backward
// pass (c_b = 0) by sweeping horizontal steps right-to-left across the band,
// where xb = x[smin:], yb = y[tmin:], smin1 = smin+1, and kHi = bmid - fmid.
//
// Keep out-of-line; see [myersSweepForward].
//
//go:noinline
func wuInitBandBackward(xb, yb, wb []int, kHi, smin1, smax int) {
	if len(wb) == 0 {
		return
	}
	prevS := smax
	wb[len(wb)-1] = prevS
	k := kHi - 1
	for w := len(wb) - 2; w >= 0; w-- {
		i := prevS - 1 - smin1
		j := i - k
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && xb[i] == yb[j] {
			i--
			j--
		}
		s := i + smin1
		wb[w] = s
		prevS = s
		k--
	}
}

// wuSweepBandForward advances wf[1:len(wf)-1] (step 1, left-to-right) for an
// even forward pass (c_f = 2q), returning the first index w where
// wf[w] >= wb[w]
// or -1 if none overlaps.
//
// Keep out-of-line; see [myersSweepForward].
//
//go:noinline
func wuSweepBandForward(x, y, wf, wb []int, k0 int) int {
	if len(wf) == 0 || len(wb) < len(wf) {
		return -1
	}
	wb = wb[:len(wf)]
	prevS := wf[0]
	wEnd := len(wf) - 1
	k := k0 + 1
	for w := 1; w < wEnd; w++ {
		a := prevS + 1
		if a > len(x) {
			a = wuNegInf
		}
		b := wf[w+1]
		if b-k > len(y) {
			b = wuNegInf
		}
		s := max(a, b)
		if s < 0 {
			wf[w] = wuNegInf
			prevS = wuNegInf
			k++
			continue
		}
		t := s - k
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && x[s] == y[t] {
			s++
			t++
		}
		wf[w] = s
		if s >= wb[w] {
			return w
		}
		prevS = s
		k++
	}
	return -1
}

// wuSweepBandBackward advances wb[1:len(wb)-1] (step 1, right-to-left) for an
// even backward pass (c_b = 2q), returning the first index w where
// wb[w] <= wf[w]
// or -1 if none overlaps.
//
// Keep out-of-line; see [myersSweepForward].
//
//go:noinline
func wuSweepBandBackward(xb, yb, wb, wf []int, kHi, smin1 int) int {
	if len(wb) == 0 || len(wf) < len(wb) {
		return -1
	}
	wf = wf[:len(wb)]
	prevS := wb[len(wb)-1]
	k := kHi
	for w := len(wb) - 2; w >= 1; w-- {
		a := prevS - 1
		if prevS < smin1 || prevS >= wuPosInf {
			a = wuPosInf
		}
		b := wb[w-1]
		if (b-smin1)-k < -1 {
			b = wuPosInf
		}
		s := min(a, b)
		if s >= wuPosInf {
			wb[w] = wuPosInf
			prevS = wuPosInf
			k--
			continue
		}
		i := s - smin1
		j := i - k
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && xb[i] == yb[j] {
			i--
			j--
		}
		s = i + smin1
		wb[w] = s
		if s <= wf[w] {
			return w
		}
		prevS = s
		k--
	}
	return -1
}

// wuSweepOuterForward advances wf across odd indices (step 2) outside the band,
// where index w maps to diagonal k0+w and neighbors w-1 and w+1 lie in wf.
//
// Keep out-of-line; see [myersSweepForward].
//
//go:noinline
func wuSweepOuterForward(x, y, wf []int, k0 int) {
	wEnd := len(wf) - 1
	for w := 1; w < wEnd; w += 2 {
		k := k0 + w
		a := wf[w-1] + 1
		if a > len(x) {
			a = wuNegInf
		}
		b := wf[w+1]
		if b-k > len(y) {
			b = wuNegInf
		}
		s := max(a, b)
		if s < 0 {
			wf[w] = wuNegInf
			continue
		}
		t := s - k
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && x[s] == y[t] {
			s++
			t++
		}
		wf[w] = s
	}
}

// wuSweepOuterBackward advances wb across odd indices (step 2) outside the
// band and returns the first index w where wb[w] <= wf[w], or -1 if none
// overlaps.
//
// Keep out-of-line; see [myersSweepForward].
//
//go:noinline
func wuSweepOuterBackward(xb, yb, wb, wf []int, k0, smin1 int) int {
	if len(wf) < len(wb) {
		return -1
	}
	wf = wf[:len(wb)]
	wEnd := len(wb) - 1
	for w := 1; w < wEnd; w += 2 {
		k := k0 + w
		a := wb[w+1] - 1
		if wb[w+1] < smin1 || wb[w+1] >= wuPosInf {
			a = wuPosInf
		}
		b := wb[w-1]
		if (b-smin1)-k < -1 {
			b = wuPosInf
		}
		s := min(a, b)
		if s >= wuPosInf {
			wb[w] = wuPosInf
			continue
		}
		i := s - smin1
		j := i - k
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && xb[i] == yb[j] {
			i--
			j--
		}
		s = i + smin1
		wb[w] = s
		if s <= wf[w] {
			return w
		}
	}
	return -1
}

// wuBandSplitForward constructs the split block for a forward Wu overlap at
// band diagonal k by extending backward across matching elements on diagonal k.
func wuBandSplitForward(x, y []int, b block.Block, vf []int, v0, k int) block.Block {
	s := vf[v0+k]
	s0, t0 := s, s-k
	for s0 > b.X0 && t0 > b.Y0 && x[s0-1] == y[t0-1] {
		s0--
		t0--
	}
	return wuOverlapSplitForward(s0, s, k, b.X1, b.Y1, vf[v0+k-1]+1 == b.X1)
}

// wuBandSplitBackward constructs the split block for a backward Wu overlap at
// band diagonal k by extending forward across matching elements on diagonal k.
func wuBandSplitBackward(x, y []int, b block.Block, vb []int, v0, k int) block.Block {
	s := vb[v0+k]
	s1, t1 := s, s-k
	for s1 < b.X1 && t1 < b.Y1 && x[s1] == y[t1] {
		s1++
		t1++
	}
	return wuOverlapSplitBackward(s, s1, k, b.X0, b.Y0, vb[v0+k+1]-1 == b.X0)
}
