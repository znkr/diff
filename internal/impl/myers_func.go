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

// myersFunc is the diagonal frontier workspace for linear-space Myers and
// Potential-Guided Bidirectional Myers-Wu over arbitrary slices compared via a
// custom eq predicate ([DiffFunc]), coordinated by [solverFunc].
//
// Kept separate from [myersInt] so the integer sweep helpers compile without
// generic/callback overhead or inner-loop stack spills on amd64 and arm64.
type myersFunc[T any] struct {
	x, y      []T
	vf, vb    []int
	v0        int
	costLimit int
}

func (m *myersFunc[T]) prepare(x, y []T, b block.Block) {
	diagonals := b.Size()
	vlen := diagonals + 3
	if cap(m.vf) < 2*vlen {
		m.vf, m.vb = allocFrontierBuf(m.vf, vlen, 2*vlen)
	} else {
		buf := m.vf[:2*vlen]
		m.vf, m.vb = buf[:vlen], buf[vlen:]
	}
	m.x = x
	m.y = y
	m.v0 = (b.Y1 - b.X0) + 1
	if m.costLimit == 0 {
		m.costLimit = myersCostLimit(diagonals)
	}
}

func (m *myersFunc[T]) release() {
	pool.Ints.Put(m.vf)
	m.vf = nil
	m.vb = nil
}

func (m *myersFunc[T]) swapXY() {
	m.x, m.y = m.y, m.x
	m.v0 = len(m.vf) - 1 - m.v0
}

// splitMyers splits b using symmetric bidirectional Myers. Both ranges of b
// must be non-empty with no common prefix or suffix.
func (m *myersFunc[T]) splitMyers(b block.Block, optimal bool, eq func(x, y T) bool) splitResult {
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
		myersFuncSweepForward(x, y, vf[v0+fmin-1:v0+fmax+2], fmin-1, eq)
		if odd {
			if ovLo, ovHi := max(fmin, bmin), min(fmax, bmax); ovLo <= ovHi {
				if mid, found := myersFindOverlapForward(vf, vb, v0, ovLo, ovHi); found {
					return splitResult{mid: mid, opt0: true, opt1: true}
				}
			}
		}

		bmin = stepFrontierLo(vb, v0, bmin, kmin, math.MaxInt)
		bmax = stepFrontierHi(vb, v0, bmax, kmax, math.MaxInt)
		myersFuncSweepBackward(xb, yb, vb[v0+bmin-1:v0+bmax+2], bmin-1-fmid, smin1, eq)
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

		// Heuristic (GOOD_DIAGONAL): Skip ahead when no diagonal exceeds 4*d
		// progress.
		if d >= nextGoodDiag {
			r, ok, anyProgress := myersGoodDiagonal(vf, vb, v0, fmin, fmax, bmin, bmax, fmid, bmid, b, d)
			if ok {
				return r
			}
			if !anyProgress {
				nextGoodDiag = d + 16
			}
		}
		if d >= m.costLimit {
			return myersTooExpensive(vf, vb, v0, fmin, fmax, bmin, bmax, b)
		}
	}
}

// myersFuncSweepForward advances wf across odd indices (step 2), where index w
// maps to diagonal k0+w and neighbors w-1 and w+1 lie in wf.
//
// Keep out-of-line so each sweep uses a smaller spill frame around eq calls.
//
//go:noinline
func myersFuncSweepForward[T any](x, y []T, wf []int, k0 int, eq func(x, y T) bool) {
	wEnd := len(wf) - 1
	for w := 1; w < wEnd; w += 2 {
		s := max(wf[w-1]+1, wf[w+1])
		t := s - (k0 + w)
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && eq(x[s], y[t]) {
			s++
			t++
		}
		wf[w] = s
	}
}

// myersFuncSweepBackward advances wb across odd indices (step 2), where xb =
// x[smin:], yb = y[tmin:], smin1 = smin+1, and index w maps to diagonal offset
// k0+w.
//
// Keep out-of-line; see [myersFuncSweepForward].
//
//go:noinline
func myersFuncSweepBackward[T any](xb, yb []T, wb []int, k0, smin1 int, eq func(x, y T) bool) {
	wEnd := len(wb) - 1
	for w := 1; w < wEnd; w += 2 {
		i := min(wb[w-1], wb[w+1]-1) - smin1
		j := i - (k0 + w)
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && eq(xb[i], yb[j]) {
			i--
			j--
		}
		wb[w] = i + smin1
	}
}

// splitWu splits b (with b.X1-b.X0 >= b.Y1-b.Y0 >= 2) using Potential-Guided
// Bidirectional Myers-Wu. It returns outcome [splitSubseq] when P == 0. Both
// ranges of b must have no common prefix or suffix.
func (m *myersFunc[T]) splitWu(b block.Block, optimal bool, eq func(x, y T) bool) splitResult {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	delta := (smax - smin) - (tmax - tmin)
	x, y := m.x[:smax], m.y[:tmax]
	xb, yb := m.x[smin:], m.y[tmin:]
	vf, vb := m.vf, m.vb
	v0 := m.v0
	fmid, bmid := smin-tmin, smax-tmax
	kmin, kmax := smin-tmax, smax-tmin
	smin1 := smin + 1

	wuFuncInitBandForward(x, y, vf[v0+fmid:v0+bmid+1], fmid, smin, eq)
	if vf[v0+bmid] == smax {
		return splitResult{outcome: splitSubseq}
	}
	wuFuncInitBandBackward(xb, yb, vb[v0+fmid:v0+bmid+1], delta, smin1, smax, eq)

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
			wuFuncSweepOuterForward(x, y, vf[v0+flmin-1:v0+fmid+1], flmin-1, eq)
		}
		if bmid+1 <= frmax {
			wuFuncSweepOuterForward(x, y, vf[v0+bmid:v0+frmax+2], bmid, eq)
		}

		// Phase 2: Odd backward pass c_b = 2q - 1 (outside band; P = 2q - 1).
		blmin = stepFrontierLo(vb, v0, blmin, kmin, wuPosInf)
		brmax = stepFrontierHi(vb, v0, brmax, kmax, wuPosInf)
		if blmin <= fmid-1 {
			lo, hi := v0+blmin-1, v0+fmid+1
			if w := wuFuncSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], blmin-1-fmid, smin1, eq); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, blmin-1+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}
		if bmid+1 <= brmax {
			lo, hi := v0+bmid, v0+brmax+2
			if w := wuFuncSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], bmid-fmid, smin1, eq); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, bmid+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}

		// Phase 3: Even forward pass c_f = 2q (outside + band; P = 2q - 1).
		flmin = stepFrontierLo(vf, v0, flmin, kmin, wuNegInf)
		frmax = stepFrontierHi(vf, v0, frmax, kmax, wuNegInf)
		if flmin <= fmid-2 {
			wuFuncSweepOuterForward(x, y, vf[v0+flmin-1:v0+fmid], flmin-1, eq)
		}
		if bmid+2 <= frmax {
			wuFuncSweepOuterForward(x, y, vf[v0+bmid+1:v0+frmax+2], bmid+1, eq)
		}
		if w := wuFuncSweepBandForward(x, y, vf[v0+fmid-1:v0+bmid+2], vb[v0+fmid-1:v0+bmid+2], fmid-1, eq); w >= 0 {
			return splitResult{mid: wuFuncBandSplitForward(m.x, m.y, b, vf, v0, fmid-1+w, eq), opt0: optimal, opt1: optimal}
		}

		// Phase 4: Even backward pass c_b = 2q (outside + band, checks P = 2q).
		blmin = stepFrontierLo(vb, v0, blmin, kmin, wuPosInf)
		brmax = stepFrontierHi(vb, v0, brmax, kmax, wuPosInf)
		if blmin <= fmid-2 {
			lo, hi := v0+blmin-1, v0+fmid
			if w := wuFuncSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], blmin-1-fmid, smin1, eq); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, blmin-1+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}
		if bmid+2 <= brmax {
			lo, hi := v0+bmid+1, v0+brmax+2
			if w := wuFuncSweepOuterBackward(xb, yb, vb[lo:hi], vf[lo:hi], bmid+1-fmid, smin1, eq); w >= 0 {
				return splitResult{mid: wuOuterSplitBackward(vb, v0, bmid+1+w, smin, tmin), opt0: optimal, opt1: optimal}
			}
		}
		if w := wuFuncSweepBandBackward(xb, yb, vb[v0+fmid-1:v0+bmid+2], vf[v0+fmid-1:v0+bmid+2], delta, smin1, eq); w >= 0 {
			return splitResult{mid: wuFuncBandSplitBackward(m.x, m.y, b, vb, v0, fmid-1+w, eq), opt0: optimal, opt1: optimal}
		}

		if !optimal {
			wuCells := 2 * uint64(q) * (uint64(delta) + 2*uint64(q))
			if wuCells >= goodDiagBudget {
				prevCells := 2 * uint64(q-1) * (uint64(delta) + 2*uint64(q-1))
				if prevCells < goodDiagBudget || (q&3) == 0 {
					if r, ok := wuGoodDiagonal(m.x, m.y, b, vf, vb, v0, flmin, frmax, blmin, brmax, fmid, bmid, goodDiagMagic*max(q, 16), eq); ok {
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

// wuFuncInitBandForward populates wf (diagonals fmid..bmid) for the base
// forward pass (c_f = 0) by sweeping horizontal steps left-to-right.
//
// Keep out-of-line; see [myersFuncSweepForward].
//
//go:noinline
func wuFuncInitBandForward[T any](x, y []T, wf []int, fmid, smin int, eq func(x, y T) bool) {
	if len(wf) == 0 {
		return
	}
	prevS := smin
	wf[0] = prevS
	k := fmid + 1
	for w := 1; w < len(wf); w++ {
		s := prevS + 1
		t := s - k
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && eq(x[s], y[t]) {
			s++
			t++
		}
		wf[w] = s
		prevS = s
		k++
	}
}

// wuFuncInitBandBackward populates wb (diagonals fmid..bmid) for the base
// backward pass (c_b = 0) by sweeping horizontal steps right-to-left.
//
// Keep out-of-line; see [myersFuncSweepForward].
//
//go:noinline
func wuFuncInitBandBackward[T any](xb, yb []T, wb []int, kHi, smin1, smax int, eq func(x, y T) bool) {
	if len(wb) == 0 {
		return
	}
	prevS := smax
	wb[len(wb)-1] = prevS
	k := kHi - 1
	for w := len(wb) - 2; w >= 0; w-- {
		i := prevS - 1 - smin1
		j := i - k
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && eq(xb[i], yb[j]) {
			i--
			j--
		}
		s := i + smin1
		wb[w] = s
		prevS = s
		k--
	}
}

// wuFuncSweepBandForward advances wf[1:len(wf)-1] (step 1, left-to-right) for
// an even forward pass (c_f = 2q), returning the first index w where
// wf[w] >= wb[w], or -1 if none overlaps.
//
// Keep out-of-line; see [myersFuncSweepForward].
//
//go:noinline
func wuFuncSweepBandForward[T any](x, y []T, wf, wb []int, k0 int, eq func(x, y T) bool) int {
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
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && eq(x[s], y[t]) {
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

// wuFuncSweepBandBackward advances wb[1:len(wb)-1] (step 1, right-to-left) for
// an even backward pass (c_b = 2q), returning the first index w where
// wb[w] <= wf[w], or -1 if none overlaps.
//
// Keep out-of-line; see [myersFuncSweepForward].
//
//go:noinline
func wuFuncSweepBandBackward[T any](xb, yb []T, wb, wf []int, kHi, smin1 int, eq func(x, y T) bool) int {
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
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && eq(xb[i], yb[j]) {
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

// wuFuncSweepOuterForward advances wf across odd indices (step 2) outside the
// band.
//
// Keep out-of-line; see [myersFuncSweepForward].
//
//go:noinline
func wuFuncSweepOuterForward[T any](x, y []T, wf []int, k0 int, eq func(x, y T) bool) {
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
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && eq(x[s], y[t]) {
			s++
			t++
		}
		wf[w] = s
	}
}

// wuFuncSweepOuterBackward advances wb across odd indices (step 2) outside the
// band and returns the first index w where wb[w] <= wf[w], or -1 if none
// overlaps.
//
// Keep out-of-line; see [myersFuncSweepForward].
//
//go:noinline
func wuFuncSweepOuterBackward[T any](xb, yb []T, wb, wf []int, k0, smin1 int, eq func(x, y T) bool) int {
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
		for uint(i) < uint(len(xb)) && uint(j) < uint(len(yb)) && eq(xb[i], yb[j]) {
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

// wuFuncBandSplitForward constructs the split block for a forward Wu overlap at
// band diagonal k by extending backward across matching elements on diagonal k.
func wuFuncBandSplitForward[T any](x, y []T, b block.Block, vf []int, v0, k int, eq func(a, b T) bool) block.Block {
	s := vf[v0+k]
	s0, t0 := s, s-k
	for s0 > b.X0 && t0 > b.Y0 && eq(x[s0-1], y[t0-1]) {
		s0--
		t0--
	}
	return wuOverlapSplitForward(s0, s, k, b.X1, b.Y1, vf[v0+k-1]+1 == b.X1)
}

// wuFuncBandSplitBackward constructs the split block for a backward Wu overlap
// at band diagonal k by extending forward across matching elements on diagonal
// k.
func wuFuncBandSplitBackward[T any](x, y []T, b block.Block, vb []int, v0, k int, eq func(a, b T) bool) block.Block {
	s := vb[v0+k]
	s1, t1 := s, s-k
	for s1 < b.X1 && t1 < b.Y1 && eq(x[s1], y[t1]) {
		s1++
		t1++
	}
	return wuOverlapSplitBackward(s, s1, k, b.X0, b.Y0, vb[v0+k+1]-1 == b.X0)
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
