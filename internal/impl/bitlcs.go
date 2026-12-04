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
	"math/bits"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/parallel"
	"znkr.io/diff/internal/pool"
)

// Tagged idMap encoding used by bitLCS.split (every entry returns to 0 after
// each split):
//   - 0: absent from x
//   - 1 .. (1<<30)-1: symbol occurring multiple times in x and at least once
//     in y, mapped to dense row index v - 1
//   - (1<<30) .. (1<<31)-1: symbol seen once in x at position v & bitLCSPosMask,
//     not yet seen in y
//   - 1<<31: symbol seen multiple times in x, not yet seen in y
//   - (3<<30) .. 0xFFFFFFFF: common singleton (seen once in x at position
//     v & bitLCSPosMask and at least once in y)
const (
	bitLCSPosMask      uint32 = (1 << 30) - 1
	bitLCSSingleTag    uint32 = 1 << 30
	bitLCSMultiSeenX   uint32 = 1 << 31
	bitLCSCommonSingle uint32 = (1 << 31) | (1 << 30)
)

// bitLCS holds reusable scratch buffers for bit-parallel LCS splits.
type bitLCS struct {
	idMap []uint32 // tagged local symbol map; all entries are 0 between splits
	words []uint64 // scratch for sfwd, sbwd, peRange, and dense pe
}

// release returns pooled scratch slices to their pools.
func (b *bitLCS) release() {
	if b.idMap != nil {
		pool.Uint32s.Put(b.idMap)
		b.idMap = nil
	}
	if b.words != nil {
		pool.Uint64s.Put(b.words)
		b.words = nil
	}
}

// allocWords returns a slice of need uint64s backed by b.words, growing the
// buffer from pool.Uint64s if needed.
func (b *bitLCS) allocWords(need int) []uint64 {
	if cap(b.words) < need {
		pool.Uint64s.Put(b.words)
		b.words = pool.Uint64s.GetUncleared(need)
	}
	return b.words[:need]
}

// shouldBailMyers reports whether symmetric Myers on b should hand off to
// bit-parallel LCS given edit distance d and forward/backward midpoint progress
// fwdMidS and bwdMidS.
func shouldBailMyers(d int, b block.Block, fwdMidS, bwdMidS int) bool {
	N, M := b.X1-b.X0, b.Y1-b.Y0
	if min(N, M) < bitLCSMinSide {
		return false
	}
	// Early probes at d == 32 (small blocks only, to avoid false bailout on
	// large low-D diffs) and d == 64: extrapolate total d from center progress
	// so high-churn blocks hand off before paying O(d^2).
	if (d == 32 && N <= 256) || d == 64 {
		fp := max(0, fwdMidS-b.X0)
		bp := max(0, b.X1-bwdMidS)
		cov := fp + bp
		minEst := bitLCSProjMinD
		maxCov := N >> 2
		if d == 32 {
			minEst = 64
			maxCov = N >> 1
		}
		if cov < maxCov {
			estD := min(uint64(N)+uint64(M), uint64(d)*uint64(N)/uint64(max(1, cov)))
			if estD >= uint64(minEst) && estD*estD >= uint64(N)*uint64(M)/bitLCSProjMyersFactor {
				return true
			}
		}
	}
	// Unconditional safety net once actual frontier work crosses Bit-LCS cost.
	return d >= bitLCSMinCost && uint64(d)*uint64(d) >= uint64(N)*uint64(M)/bitLCSMyersFactor
}

// shouldBailWu reports whether bidirectional Myers-Wu on b (with N - M = delta)
// should hand off to bit-parallel LCS given iteration q and forward/backward
// band progress fwdBandT and bwdBandT.
func shouldBailWu(q, delta int, b block.Block, fwdBandT, bwdBandT int) bool {
	N, M := b.X1-b.X0, b.Y1-b.Y0
	if M < bitLCSMinSide {
		return false
	}
	work := uint64(q) * (uint64(delta) + uint64(q))
	// Early probes at power-of-two iterations extrapolate total q from band
	// progress (starting earlier when a wide band makes each pass expensive).
	// Skip q == 8 on narrow bands: localized edge edits yield tiny coverage at
	// q == 8 and wildly overestimate P on large inputs. Gate q == 2 and q == 4
	// on spent work so large-M, low-P diffs do not bail prematurely into an
	// unbounded Bit-LCS pass.
	if q == 16 || (((q == 4 && delta >= 512) || (q == 2 && delta >= 4096)) && work >= uint64(N)*uint64(M)/(bitLCSWorkFactor*4)) {
		fp := max(0, fwdBandT-b.Y0)
		bp := max(0, b.Y1-bwdBandT)
		if cov := fp + bp; cov < M>>2 {
			estQ := min(uint64(M), uint64(q)*uint64(M)/uint64(max(1, cov)))
			estWork := estQ * (uint64(delta) + estQ)
			if (estQ >= bitLCSProjMinQ || estWork >= uint64(bitLCSProjMinQ)*uint64(bitLCSProjMinQ)*2) &&
				estWork >= uint64(N)*uint64(M)/bitLCSProjFactor {
				return true
			}
		}
	}
	// Unconditional safety net once actual frontier work crosses Bit-LCS cost.
	return (q >= bitLCSMinP || work >= uint64(bitLCSMinP)*uint64(bitLCSMinP)*8) &&
		(q&15) == 0 && work >= uint64(N)*uint64(M)/bitLCSWorkFactor
}

// bitLCSAnchorBound returns a lower bound on LCS(x, y) computed from the common
// singletons tagged in idMap.
func bitLCSAnchorBound(x, y []int, idMap []uint32, maxAnchors int) int {
	capN := min(len(y), max(maxAnchors*2, 64))
	scratch := pool.Ints.GetUncleared(4 * capN)
	defer pool.Ints.Put(scratch)
	px := scratch[0:0:capN]
	py := scratch[capN : capN : 2*capN]
	for j, e := range y {
		if v := idMap[e]; v >= bitLCSCommonSingle {
			if len(px) == capN {
				break
			}
			px = append(px, int(v&bitLCSPosMask))
			py = append(py, j)
		}
	}
	sel := szymanskiLIS(px, scratch[2*capN:2*capN:3*capN], scratch[3*capN:3*capN+len(px)])
	lcs := 0
	cx, cy := 0, 0
	for _, idx := range sel {
		ax, ay := px[idx], py[idx]
		if ax < cx || ay < cy {
			continue
		}
		m := extendAnchor(x, y, cx, cy, ax, ay, len(x), len(y))
		lcs += m.X1 - m.X0
		cx, cy = m.X1, m.Y1
	}
	return lcs
}

// split returns an optimal Hirschberg split xSplit in [0, len(x)] paired with
// yMid = len(y)/2, along with fwdLCS = LCS(x[:xSplit], y[:yMid]) and
// bwdLCS = LCS(x[xSplit:], y[yMid:]), such that fwdLCS + bwdLCS == LCS(x, y).
// When x and y are disjoint (LCS == 0) or anchor expansion proves x is a
// subsequence of y (LCS == len(x)), split returns (0, 0, 0) or (0, 0, len(x))
// without computing a midpoint. pBound must satisfy pBound >= len(x) - LCS(x, y).
func (b *bitLCS) split(numIDs int, x, y []int, pBound int, allowPar bool) (xSplit, fwdLCS, bwdLCS int) {
	if b.idMap == nil {
		b.idMap = pool.Uint32s.Get(numIDs)
	}
	idMap := b.idMap

	for i, e := range x {
		if idMap[e] == 0 {
			idMap[e] = bitLCSSingleTag | uint32(i)
		} else {
			idMap[e] = bitLCSMultiSeenX
		}
	}
	K, singles := 0, 0
	for _, e := range y {
		v := idMap[e]
		if v == bitLCSMultiSeenX {
			K++
			idMap[e] = uint32(K)
		} else if v >= bitLCSSingleTag && v < bitLCSMultiSeenX {
			idMap[e] = v | bitLCSMultiSeenX
			singles++
		}
	}
	if K == 0 && singles == 0 {
		for _, e := range x {
			idMap[e] = 0
		}
		return 0, 0, 0
	}

	W := (len(x) + 63) >> 6
	if pBound >= len(x) && W >= 8 && singles >= 8 {
		lcsLow := bitLCSAnchorBound(x, y, idMap, singles)
		if lcsLow >= len(x) {
			for _, e := range x {
				idMap[e] = 0
			}
			return 0, 0, len(x)
		}
		pBound = min(pBound, len(x)-lcsLow)
	}
	yMid := len(y) / 2
	yRem := len(y) - yMid
	Wf := min(W, ((max(0, yMid-1)+pBound)>>6)+1)
	Wb := min(W, ((max(0, yRem-1)+pBound)>>6)+1)
	Wpe := max(Wf, Wb)

	need := uint64(2*W) + uint64(K) + uint64(K)*uint64(Wpe)
	if need > bitLCSMaxWords {
		active := K + singles
		if numIDs > 4096 && numIDs > 2*(active+1) {
			// Compact common symbols into 0..active-1 (with dummy sentinel at
			// active) so splitStrip allocates and probes a cache-resident pm
			// table rather than sizing pm to uncompacted numIDs.
			xyBuf := pool.Ints.GetUncleared(len(x) + len(y))
			defer pool.Ints.Put(xyBuf)
			xLoc, yLoc := xyBuf[:len(x)], xyBuf[len(x):]
			nextID := uint32(K)
			for i, e := range x {
				if v := idMap[e]; v >= 1 && v <= uint32(K) {
					xLoc[i] = int(v - 1)
				} else if v >= bitLCSCommonSingle {
					nextID++
					idMap[e] = nextID
					xLoc[i] = int(nextID - 1)
				} else {
					idMap[e] = 0
					xLoc[i] = active
				}
			}
			for j, e := range y {
				if v := idMap[e]; v > 0 {
					yLoc[j] = int(v - 1)
				} else {
					yLoc[j] = active
				}
			}
			for _, e := range x {
				idMap[e] = 0
			}
			return b.splitStripWords(active+1, xLoc, yLoc, W, Wf, Wb, allowPar, true)
		}
		for _, e := range x {
			idMap[e] = 0
		}
		return b.splitStrip(numIDs, x, y, W, Wf, Wb, allowPar)
	}

	parWork := uint64(Wf)*uint64(yMid) + uint64(Wb)*uint64(yRem)
	if K == 0 {
		// Singleton-only runs update one word per element of y rather than Wf/Wb words.
		parWork = uint64(len(y))
	}
	parNeed := uint64(2*W) + uint64(2*K) + uint64(K)*uint64(Wf+Wb)
	par := allowPar && parWork >= 65536 && parNeed <= bitLCSMaxWords
	if par {
		need = parNeed
	}
	words := b.allocWords(int(need))
	sfwd, sbwd := words[:W], words[W:2*W]
	n1 := len(x) - 1

	if par {
		peRangeFwd := words[2*W : 2*W+K]
		peRangeBwd := words[2*W+K : 2*W+2*K]
		peFwd := words[2*W+2*K : 2*W+2*K+K*Wf]
		peBwd := words[2*W+2*K+K*Wf : need]
		parallel.Run(
			func() {
				bitLCSBuildAndRun(x, y[:yMid], idMap, sfwd, peFwd, peRangeFwd, W, Wf, K, n1, pBound, false)
			},
			func() {
				bitLCSBuildAndRun(x, y[yMid:], idMap, sbwd, peBwd, peRangeBwd, W, Wb, K, n1, pBound, true)
			},
		)
	} else {
		peRange := words[2*W : 2*W+K]
		pe := words[2*W+K : need]
		bitLCSBuildAndRun(x, y[:yMid], idMap, sfwd, pe[:K*Wf], peRange, W, Wf, K, n1, pBound, false)
		bitLCSBuildAndRun(x, y[yMid:], idMap, sbwd, pe[:K*Wb], peRange, W, Wb, K, n1, pBound, true)
	}

	for _, e := range x {
		idMap[e] = 0
	}
	return bitLCSFindSplit(len(x), sfwd, sbwd)
}

// splitStrip computes the same Hirschberg split as split using 64-element
// strips of x so working memory stays linear in numIDs + len(y).
func (b *bitLCS) splitStrip(numIDs int, x, y []int, W, Wf, Wb int, allowPar bool) (xSplit, fwdLCS, bwdLCS int) {
	return b.splitStripWords(numIDs, x, y, W, Wf, Wb, allowPar, false)
}

// splitStripWords runs the 64-element strip Hirschberg split over a pm table of
// length pmSize. When skipLast is true, pm[pmSize-1] is a dummy sentinel for
// unmatched symbols and is kept 0.
func (b *bitLCS) splitStripWords(pmSize int, x, y []int, W, Wf, Wb int, allowPar, skipLast bool) (xSplit, fwdLCS, bwdLCS int) {
	words := b.allocWords(2 * W)
	sfwd, sbwd := words[:W], words[W:2*W]

	yMid := len(y) / 2
	yRem := len(y) - yMid
	par := allowPar && uint64(Wf)*uint64(yMid)+uint64(Wb)*uint64(yRem) >= 16384
	// Round pm up to a power of two so bitLCSStrip* can mask indices to
	// eliminate per-element bounds checks.
	pmPow2 := 1 << bits.Len(uint(max(pmSize-1, 0)))

	if par {
		pm := pool.Uint64s.Get(2 * pmPow2)
		defer pool.Uint64s.Put(pm)
		carry := pool.Bytes.GetUncleared(len(y))
		defer pool.Bytes.Put(carry)

		parallel.Run(
			func() {
				bitLCSRunStrip(sfwd, x, y[:yMid], pm[:pmPow2], pmSize, carry[:yMid], Wf, false, skipLast)
			},
			func() {
				bitLCSRunStrip(sbwd, x, y[yMid:], pm[pmPow2:], pmSize, carry[yMid:], Wb, true, skipLast)
			},
		)
	} else {
		pm := pool.Uint64s.Get(pmPow2)
		defer pool.Uint64s.Put(pm)
		carry := pool.Bytes.GetUncleared(max(yMid, yRem))
		defer pool.Bytes.Put(carry)

		bitLCSRunStrip(sfwd, x, y[:yMid], pm, pmSize, carry[:yMid], Wf, false, skipLast)
		bitLCSRunStrip(sbwd, x, y[yMid:], pm, pmSize, carry[:yRem], Wb, true, skipLast)
	}

	return bitLCSFindSplit(len(x), sfwd, sbwd)
}

// bitLCSRunStrip computes the inverted LCS difference bit-vector for x against
// y in 64-element strips of x (reversing both x and y when rev is true) and
// writes the result to out. Words at index >= wLimit are filled with all 1s.
func bitLCSRunStrip(out []uint64, x, y []int, pm []uint64, pmSize int, carry []byte, wLimit int, rev, skipLast bool) {
	lenX, lenY := len(x), len(y)
	n1 := lenX - 1
	carry = carry[:lenY]
	clear(carry)
	for w := range wLimit {
		lo := w << 6
		hi := min(lo+64, lenX)
		if !rev {
			for i := lo; i < hi; i++ {
				pm[x[i]] |= 1 << uint(i-lo)
			}
			if skipLast {
				pm[pmSize-1] = 0
			}
			out[w] = bitLCSStripForward(y, pm, carry)
			for i := lo; i < hi; i++ {
				pm[x[i]] = 0
			}
		} else {
			for ri := lo; ri < hi; ri++ {
				pm[x[n1-ri]] |= 1 << uint(ri-lo)
			}
			if skipLast {
				pm[pmSize-1] = 0
			}
			out[w] = bitLCSStripBackward(y, pm, carry)
			for ri := lo; ri < hi; ri++ {
				pm[x[n1-ri]] = 0
			}
		}
	}
	for w := wLimit; w < len(out); w++ {
		out[w] = ^uint64(0)
	}
}

// bitLCSStripForward scans y forward for one 64-element strip of x, updating
// per-element carries in place and returning the final strip word. len(pm) must
// be a power of two >= the maximum symbol ID + 1.
//
// Kept out of line so the inner loop does not spill against bitLCSRunStrip's
// outer-loop state on amd64.
//
//go:noinline
func bitLCSStripForward(y []int, pm []uint64, carry []byte) uint64 {
	if len(carry) < len(y) || len(pm) == 0 {
		return ^uint64(0)
	}
	carry = carry[:len(y)]
	mask := uint(len(pm) - 1)
	vw := ^uint64(0)
	for j, e := range y {
		u := vw & pm[uint(e)&mask]
		sum, c := bits.Add64(vw, u, uint64(carry[j]))
		carry[j] = byte(c)
		vw = sum | (vw ^ u)
	}
	return vw
}

// bitLCSStripBackward scans y in reverse for one 64-element strip of x,
// updating per-element carries in place and returning the final strip word.
// len(pm) must be a power of two >= the maximum symbol ID + 1.
//
// Kept out of line so the inner loop does not spill against bitLCSRunStrip's
// outer-loop state on amd64.
//
//go:noinline
func bitLCSStripBackward(y []int, pm []uint64, carry []byte) uint64 {
	if len(carry) < len(y) || len(pm) == 0 {
		return ^uint64(0)
	}
	carry = carry[:len(y)]
	mask := uint(len(pm) - 1)
	vw := ^uint64(0)
	for j := len(y) - 1; j >= 0; j-- {
		u := vw & pm[uint(y[j])&mask]
		sum, c := bits.Add64(vw, u, uint64(carry[j]))
		carry[j] = byte(c)
		vw = sum | (vw ^ u)
	}
	return vw
}

// bitLCSBuildAndRun builds the match-bitmask table pe for the active prefix
// (or reversed suffix when rev is true) of x and computes the inverted LCS
// difference bit-vector S over y.
func bitLCSBuildAndRun(x, y []int, idMap []uint32, S, pe, peRange []uint64, W, wLim, K, n1, pBound int, rev bool) {
	if K > 0 {
		clear(pe)
		bitLCSBuildPe(x, idMap, pe, peRange, wLim, n1, rev)
	}
	for i := wLim; i < W; i++ {
		S[i] = ^uint64(0)
	}
	bitLCSRun(S[:wLim], pe, peRange, wLim, n1, y, idMap, pBound, rev)
}

// bitLCSBuildPe populates the dense match-bitmask table pe and each symbol's
// active word span in peRange for the active prefix (or reversed suffix when
// rev is true) of x.
//
// Kept out of line so bitLCSBuildAndRun's arguments to bitLCSRun stay out of
// live registers during table construction.
//
//go:noinline
func bitLCSBuildPe(x []int, idMap []uint32, pe, peRange []uint64, wLim, n1 int, rev bool) {
	// Pack each symbol's active word span as wLo | (wHi+1)<<32.
	unset := uint64(wLim)
	for id := range peRange {
		peRange[id] = unset
	}
	xLim := min(len(x), wLim<<6)
	if !rev {
		for ri, e := range x[:xLim] {
			if v := idMap[e]; v >= 1 && v < bitLCSSingleTag {
				id := int(v - 1)
				wi := uint64(ri >> 6)
				pe[id*wLim+int(wi)] |= 1 << (uint(ri) & 63)
				r := peRange[id]
				if r == unset {
					peRange[id] = wi | ((wi + 1) << 32)
				} else {
					peRange[id] = uint64(uint32(r)) | ((wi + 1) << 32)
				}
			}
		}
		return
	}
	for ri := range xLim {
		e := x[n1-ri]
		if v := idMap[e]; v >= 1 && v < bitLCSSingleTag {
			id := int(v - 1)
			wi := uint64(ri >> 6)
			pe[id*wLim+int(wi)] |= 1 << (uint(ri) & 63)
			r := peRange[id]
			if r == unset {
				peRange[id] = wi | ((wi + 1) << 32)
			} else {
				peRange[id] = uint64(uint32(r)) | ((wi + 1) << 32)
			}
		}
	}
}

// bitLCSUpdateRow applies one Crochemore/Hyyrö recurrence step to S using peRow
// and returns the carry out of the highest word.
//
// Kept out of line so the inner carry-chain loop does not spill against
// bitLCSRun's outer-loop state.
//
//go:noinline
func bitLCSUpdateRow(S, peRow []uint64) uint64 {
	n := len(S)
	if len(peRow) < n {
		return 0
	}
	peRow = peRow[:n]
	var c uint64
	for w := 0; w < n-1; w += 2 {
		s1, s0 := S[w+1], S[w]
		u1, u0 := s1&peRow[w+1], s0&peRow[w]
		var sum0, sum1 uint64
		sum0, c = bits.Add64(s0, u0, c)
		sum1, c = bits.Add64(s1, u1, c)
		S[w] = sum0 | (s0 ^ u0)
		S[w+1] = sum1 | (s1 ^ u1)
	}
	if n&1 != 0 {
		last := n - 1
		s0 := S[last]
		u0 := s0 & peRow[last]
		var sum0 uint64
		sum0, c = bits.Add64(s0, u0, c)
		S[last] = sum0 | (s0 ^ u0)
	}
	return c
}

// bitLCSUpdate2Rows applies two consecutive Crochemore/Hyyrö recurrence steps
// (pe0 then pe1) to S in one pass and returns both carries out of the highest
// word.
//
// Kept out of line so the inner carry-chain loop does not spill against
// bitLCSRun's outer-loop state.
//
//go:noinline
func bitLCSUpdate2Rows(S, pe0, pe1 []uint64) (uint64, uint64) {
	n := len(S)
	if len(pe0) < n || len(pe1) < n {
		return 0, 0
	}
	pe0, pe1 = pe0[:n], pe1[:n]
	var c0, c1 uint64
	for w := range n {
		s := S[w]
		u0 := s & pe0[w]
		var sum0 uint64
		sum0, c0 = bits.Add64(s, u0, c0)
		s = sum0 | (s ^ u0)
		u1 := s & pe1[w]
		var sum1 uint64
		sum1, c1 = bits.Add64(s, u1, c1)
		S[w] = sum1 | (s ^ u1)
	}
	return c0, c1
}

// bitLCSUpdate3Rows applies three consecutive Crochemore/Hyyrö recurrence steps
// (pe0, pe1, then pe2) to S in one pass and returns all three carries out of
// the highest word.
//
// Kept out of line so the inner carry-chain loop does not spill against
// bitLCSRun's outer-loop state.
//
//go:noinline
func bitLCSUpdate3Rows(S, pe0, pe1, pe2 []uint64) (uint64, uint64, uint64) {
	n := len(S)
	if len(pe0) < n || len(pe1) < n || len(pe2) < n {
		return 0, 0, 0
	}
	pe0, pe1, pe2 = pe0[:n], pe1[:n], pe2[:n]
	var c0, c1, c2 uint64
	for w := range n {
		s := S[w]
		u0 := s & pe0[w]
		var sum0 uint64
		sum0, c0 = bits.Add64(s, u0, c0)
		s = sum0 | (s ^ u0)
		u1 := s & pe1[w]
		var sum1 uint64
		sum1, c1 = bits.Add64(s, u1, c1)
		s = sum1 | (s ^ u1)
		u2 := s & pe2[w]
		var sum2 uint64
		sum2, c2 = bits.Add64(s, u2, c2)
		S[w] = sum2 | (s ^ u2)
	}
	return c0, c1, c2
}

// bitLCSPropagateCarry propagates a single carry bit into S[start:wCap],
// setting the first 0-bit to 1.
//
// Kept out of line because carry overflow past the active span is rare and
// inlining it at four sites bloats bitLCSRun.
//
//go:noinline
func bitLCSPropagateCarry(S []uint64, start, wCap int) {
	for w := start; w < wCap; w++ {
		if sw := S[w]; sw != ^uint64(0) {
			S[w] = sw | (sw + 1)
			return
		}
	}
}

// bitLCSRun writes the inverted LCS difference bit-vector S for x against y
// (scanning both in reverse when rev is true). Bit i of S is 1 iff
// L[i+1] == L[i] and 0 iff L[i+1] == L[i] + 1.
func bitLCSRun(S, pe, peRange []uint64, W, n1 int, y []int, idMap []uint32, pBound int, rev bool) {
	lenY := len(y)
	last := lenY - 1

	if W == 1 {
		s := ^uint64(0)
		if !rev {
			for step := range lenY {
				v := idMap[y[step]]
				if v == 0 {
					continue
				}
				var mask uint64
				if v >= bitLCSCommonSingle {
					pos := int(v & bitLCSPosMask)
					if pos >= 64 {
						continue
					}
					mask = uint64(1) << uint(pos)
				} else {
					mask = pe[v-1]
				}
				u := s & mask
				s = (s + u) | (s ^ u)
			}
		} else {
			for step := last; step >= 0; step-- {
				v := idMap[y[step]]
				if v == 0 {
					continue
				}
				var mask uint64
				if v >= bitLCSCommonSingle {
					pos := n1 - int(v&bitLCSPosMask)
					if pos >= 64 {
						continue
					}
					mask = uint64(1) << uint(pos)
				} else {
					mask = pe[v-1]
				}
				u := s & mask
				s = (s + u) | (s ^ u)
			}
		}
		S[0] = s
		return
	}

	S = S[:W]
	for i := range S {
		S[i] = ^uint64(0)
	}
	wZero := 0
	for step := 0; step < lenY; {
		var e0 int
		if rev {
			e0 = y[last-step]
		} else {
			e0 = y[step]
		}
		v := idMap[e0]
		if v == 0 {
			step++
			continue
		}
		wCap := min(W, ((step+pBound)>>6)+1)
		touchedZero := false
		if v >= bitLCSCommonSingle {
			pos := int(v & bitLCSPosMask)
			if rev {
				pos = n1 - pos
			}
			w0 := pos >> 6
			if w0 >= wZero && w0 < wCap {
				mask := uint64(1) << (uint(pos) & 63)
				s := S[w0]
				if u := s & mask; u != 0 {
					sum := s + u
					S[w0] = sum | (s ^ u)
					if sum < s {
						bitLCSPropagateCarry(S, w0+1, wCap)
					}
					touchedZero = w0 == wZero
				}
			}
			step++
		} else {
			id0 := int(v - 1)
			rng0 := peRange[id0]
			wLo0 := max(int(uint32(rng0)), wZero)
			wHi0 := min(int(rng0>>32), wCap)

			fused := false
			if step+1 < lenY {
				var e1 int
				if rev {
					e1 = y[last-step-1]
				} else {
					e1 = y[step+1]
				}
				if v1 := idMap[e1]; v1 >= 1 && v1 < bitLCSSingleTag {
					wCap1 := min(W, ((step+1+pBound)>>6)+1)
					wHi0f := min(int(rng0>>32), wCap1)
					id1 := int(v1 - 1)
					rng1 := peRange[id1]
					wLo1 := max(int(uint32(rng1)), wZero)
					wHi1 := min(int(rng1>>32), wCap1)
					if wLo0 < wHi0f && wLo1 < wHi1 {
						wLo, wHi := min(wLo0, wLo1), max(wHi0f, wHi1)
						if wHi-wLo <= (wHi0f-wLo0)+(wHi1-wLo1)-2 {
							if step+2 < lenY {
								var e2 int
								if rev {
									e2 = y[last-step-2]
								} else {
									e2 = y[step+2]
								}
								if v2 := idMap[e2]; v2 >= 1 && v2 < bitLCSSingleTag {
									wCap2 := min(W, ((step+2+pBound)>>6)+1)
									wHi0f2 := min(int(rng0>>32), wCap2)
									wHi1f2 := min(int(rng1>>32), wCap2)
									id2 := int(v2 - 1)
									rng2 := peRange[id2]
									wLo2 := max(int(uint32(rng2)), wZero)
									wHi2 := min(int(rng2>>32), wCap2)
									if wLo2 < wHi2 {
										wLo3 := min(wLo, wLo2)
										wHi3 := max(max(wHi0f2, wHi1f2), wHi2)
										if wHi3-wLo3 <= (wHi-wLo)+(wHi2-wLo2)-2 {
											off0, off1, off2 := id0*W, id1*W, id2*W
											c0, c1, c2 := bitLCSUpdate3Rows(
												S[wLo3:wHi3],
												pe[off0+wLo3:off0+wHi3],
												pe[off1+wLo3:off1+wHi3],
												pe[off2+wLo3:off2+wHi3],
											)
											if c0 != 0 {
												bitLCSPropagateCarry(S, wHi3, wCap2)
											}
											if c1 != 0 {
												bitLCSPropagateCarry(S, wHi3, wCap2)
											}
											if c2 != 0 {
												bitLCSPropagateCarry(S, wHi3, wCap2)
											}
											touchedZero = wLo3 == wZero
											step += 3
											fused = true
										}
									}
								}
							}
							if !fused {
								off0, off1 := id0*W, id1*W
								c0, c1 := bitLCSUpdate2Rows(S[wLo:wHi], pe[off0+wLo:off0+wHi], pe[off1+wLo:off1+wHi])
								if c0 != 0 {
									bitLCSPropagateCarry(S, wHi, wCap1)
								}
								if c1 != 0 {
									bitLCSPropagateCarry(S, wHi, wCap1)
								}
								touchedZero = wLo == wZero
								step += 2
								fused = true
							}
						}
					}
				}
			}
			if !fused {
				if wLo0 < wHi0 {
					off := id0 * W
					c := bitLCSUpdateRow(S[wLo0:wHi0], pe[off+wLo0:off+wHi0])
					if c != 0 {
						bitLCSPropagateCarry(S, wHi0, wCap)
					}
					touchedZero = wLo0 == wZero
				}
				step++
			}
		}
		if touchedZero && S[wZero] == 0 {
			for wZero++; wZero < W && S[wZero] == 0; wZero++ {
			}
			if wZero == W {
				return
			}
		}
	}
}

// bitLCSFindSplit returns the split index in [0, xLen] maximizing
// LCS(x[:i], y[:m]) + LCS(x[i:], y[m:]) from the forward and backward
// difference bit-vectors sfwd and sbwd, breaking ties closest to xLen/2.
func bitLCSFindSplit(xLen int, sfwd, sbwd []uint64) (bestSplit, bestFwd, bestBwd int) {
	bwd := 0
	for w := range xLen >> 6 {
		bwd += bits.OnesCount64(^sbwd[w])
	}
	if rem := uint(xLen & 63); rem > 0 {
		bwd += bits.OnesCount64((^sbwd[xLen>>6]) & ((uint64(1) << rem) - 1))
	}

	mid := xLen / 2
	fwd := 0
	bestBwd, bestSum, bestDist := bwd, bwd, mid
	n1 := xLen - 1
	for i := 0; i < xLen; {
		end := min(i+64, xLen)
		cnt := uint(end - i)
		fw := ^sfwd[i>>6]
		if cnt < 64 {
			fw &= (uint64(1) << cnt) - 1
		}
		fPop := bits.OnesCount64(fw)
		if fwd+fPop+bwd < bestSum {
			rLo := n1 - (end - 1)
			shift := uint(rLo & 63)
			bw := (^sbwd[rLo>>6]) >> shift
			if shift+cnt > 64 {
				bw |= (^sbwd[(rLo>>6)+1]) << (64 - shift)
			}
			if cnt < 64 {
				bw &= (uint64(1) << cnt) - 1
			}
			fwd += fPop
			bwd -= bits.OnesCount64(bw)
			i = end
			continue
		}
		for ; i < end; i++ {
			fwd += int((fw >> (uint(i) & 63)) & 1)
			ri := n1 - i
			bwd -= int((^sbwd[ri>>6] >> (uint(ri) & 63)) & 1)
			if sum := fwd + bwd; sum >= bestSum {
				d := max((i+1)-mid, mid-(i+1))
				if sum > bestSum || d < bestDist {
					bestSum, bestDist = sum, d
					bestSplit, bestFwd, bestBwd = i+1, fwd, bwd
				}
			}
		}
	}
	return bestSplit, bestFwd, bestBwd
}
