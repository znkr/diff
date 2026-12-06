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

// myersInt holds the diagonal frontier workspace for linear-space Myers over
// dense integer slices. Result-vector marking is owned by [solverInt].
type myersInt struct {
	x, y      []int
	vf, vb    []int
	vBuf      []int
	v0        int
	costLimit int
}

// prepare configures m to search sub-rectangles of x[b.X0:b.X1] vs y[b.Y0:b.Y1],
// sizing vBuf for at least max(minDiag, diagonals) so repeated anchor active do
// not re-allocate while keeping vf/vb tightly sliced to the active block.
func (m *myersInt) prepare(x, y []int, b block.Block, minDiag, costDiag int) {
	diagonals := b.Size()
	vlen := diagonals + 3
	needCap := 2 * (max(minDiag, diagonals) + 3)
	if cap(m.vBuf) < needCap {
		if m.vBuf != nil {
			pool.Ints.Put(m.vBuf[:cap(m.vBuf)])
		}
		m.vBuf = pool.Ints.Get(needCap)
	}
	buf := m.vBuf[:2*vlen]
	m.x = x
	m.y = y
	m.vf = buf[:vlen]
	m.vb = buf[vlen:]
	m.v0 = (b.Y1 - b.X0) + 1
	if m.costLimit == 0 {
		m.costLimit = myersCostLimit(max(costDiag, diagonals))
	}
}

func (m *myersInt) release() {
	if m.vBuf != nil {
		pool.Ints.Put(m.vBuf[:cap(m.vBuf)])
		m.vBuf = nil
	}
}

// split finds the endpoints of a, potentially empty, sequence of diagonals in
// the middle of an optimal or heuristic path from (smin, tmin) to (smax, tmax).
//
// Important: x[smin:smax] and y[tmin:tmax] must not have a common prefix or
// suffix and must both be non-empty.
func (m *myersInt) split(smin, smax, tmin, tmax int, optimal bool) (s0, s1, t0, t1 int, opt0, opt1 bool) {
	N, M := smax-smin, tmax-tmin
	vf, vb := m.vf, m.vb
	v0 := m.v0

	kmin, kmax := smin-tmax, smax-tmin
	fmid, bmid := smin-tmin, smax-tmax
	fmin, fmax := fmid, fmid
	bmin, bmax := bmid, bmid
	odd := (N-M)%2 != 0

	vf[v0+fmid] = smin
	vb[v0+bmid] = smax
	for d := 1; ; d++ {
		fmin = stepFrontierLo(vf, v0, fmin, kmin, math.MinInt)
		fmax = stepFrontierHi(vf, v0, fmax, kmax, math.MinInt)
		fs0, fs1, ft0, ft1, flongest, found := m.forward(fmin, fmax, bmin, bmax, smax, tmax, odd)
		if found {
			return fs0, fs1, ft0, ft1, true, true
		}

		bmin = stepFrontierLo(vb, v0, bmin, kmin, math.MaxInt)
		bmax = stepFrontierHi(vb, v0, bmax, kmax, math.MaxInt)
		bs0, bs1, bt0, bt1, blongest, found := m.backward(bmin, bmax, fmin, fmax, smin, tmin, !odd)
		if found {
			return bs0, bs1, bt0, bt1, true, true
		}

		if optimal {
			continue
		}

		// Heuristic (GOOD_DIAGONAL): If we're over the cost limit for this
		// heuristic, accept a good diagonal to split the search space.
		if max(flongest, blongest) >= goodDiagMinLen && d >= goodDiagCostLimit {
			if s0, s1, t0, t1, opt0, opt1, ok := myersGoodDiagonal(vf, vb, v0, fmin, fmax, bmin, bmax, fmid, bmid, smin, smax, tmin, tmax, d); ok {
				return s0, s1, t0, t1, opt0, opt1
			}
		}

		// Heuristic (TOO_EXPENSIVE): Abort the search once d reaches costLimit.
		if d >= m.costLimit {
			return myersTooExpensive(vf, vb, v0, fmin, fmax, bmin, bmax, smin, smax, tmin, tmax)
		}
	}
}

func (m *myersInt) forward(fmin, fmax, bmin, bmax, smax, tmax int, check bool) (s0, s1, t0, t1, longest int, found bool) {
	x, y := m.x[:smax], m.y[:tmax]
	lo, hi := m.v0+fmin-1, m.v0+fmax+2
	wf := m.vf[lo:hi]
	wb := m.vb[lo:hi][:len(wf)]
	for w := 1; w < len(wf)-1; w += 2 {
		k := fmin - 1 + w
		s := max(wf[w-1]+1, wf[w+1])
		t := s - k

		s0, t0 := s, t
		for uint(s) < uint(len(x)) && uint(t) < uint(len(y)) && x[s] == y[t] {
			s++
			t++
		}
		longest = max(longest, s-s0)
		wf[w] = s

		if check && bmin <= k && k <= bmax && s >= wb[w] {
			return s0, s, t0, t, longest, true
		}
	}
	return 0, 0, 0, 0, longest, false
}

func (m *myersInt) backward(bmin, bmax, fmin, fmax, smin, tmin int, check bool) (s0, s1, t0, t1, longest int, found bool) {
	xb, yb := m.x[smin:], m.y[tmin:]
	lo, hi := m.v0+bmin-1, m.v0+bmax+2
	wb := m.vb[lo:hi]
	wf := m.vf[lo:hi][:len(wb)]
	for w := 1; w < len(wb)-1; w += 2 {
		k := bmin - 1 + w
		s := min(wb[w-1], wb[w+1]-1)
		t := s - k

		s0, t0 := s, t
		i, j := s-smin, t-tmin
		for uint(i-1) < uint(len(xb)) && uint(j-1) < uint(len(yb)) && xb[i-1] == yb[j-1] {
			i--
			j--
		}
		s, t = i+smin, j+tmin
		longest = max(longest, s0-s)
		wb[w] = s

		if check && fmin <= k && k <= fmax && s <= wf[w] {
			return s, s0, t, t0, longest, true
		}
	}
	return 0, 0, 0, 0, longest, false
}
