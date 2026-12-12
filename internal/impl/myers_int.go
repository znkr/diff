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
	v0        int
	costLimit int
}

// prepare configures m to search sub-blocks of b, sizing the frontier buffer
// for at least max(minDiag, diagonals) so repeated anchor active do not
// re-allocate while keeping vf/vb tightly sliced to the active block.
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
