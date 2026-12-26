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

package indentheuristic

import (
	"math"

	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/mem"
	"znkr.io/diff/internal/rvecs"
)

// Never move a group more than this many lines.
const maxSliding = 100

// Clamp indentation to maxIndent to bound work and prevent integer overflow on
// non-human-readable inputs.
const maxIndent = 200

// Bound consecutive blank-line scans to stay O(1).
const maxBlanks = 20

// Cap structural nesting scan windows so pathological giant hunks stay O(1).
const maxNestingWindow = 1024

// Apply applies the indent heuristic to rx and ry in place.
func Apply(x, y *lines.Lines, rx, ry rvecs.Vec) {
	if rx.NextSet(0) < rx.Len() {
		apply0(x, y, rx, ry) // for deletions
	}
	if ry.NextSet(0) < ry.Len() {
		apply0(y, x, ry, rx) // for insertions
	}
}

// apply0 applies the heuristic to r (either deletions or insertions).
func apply0(l, lo *lines.Lines, r, ro rvecs.Vec) {
	var sc *sliderScratch
	defer func() {
		if sc != nil {
			// Clear unsafe string references before returning to pool.
			clear(sc.meta)
			scratchPool.Put(sc)
		}
	}()

	s, so := newScanner(l, r), newScanner(lo, ro)
	for s.nextGroup() {
		if !so.nextGroup() {
			panic("scanner sync broken")
		}

		if s.groupLen() == 0 {
			if so.groupLen() == 0 {
				// Skip lines unchanged in both inputs.
				n := min(s.r.NextSet(s.end+1)-s.end, so.r.NextSet(so.end+1)-so.end) - 1
				s.start, s.end = s.start+n, s.end+n
				so.start, so.end = so.start+n, so.end+n
			}
			continue
		}

		matchingEnd := -1 // End of group that aligns with other input.
		minEnd := s.end   // Highest line that the group can be shifted to.
		grpLen := 0
		for grpLen != s.groupLen() {
			grpLen = s.groupLen()
			matchingEnd = -1

			// Slide up as much as possible and merge with adjacent groups.
			for s.slideGroupUp() {
				if !so.prevGroup() {
					panic("scanner sync broken")
				}
			}

			minEnd = s.end
			if so.groupLen() > 0 {
				matchingEnd = s.end
			}

			// Slide down as much as possible and merge with adjacent groups.
			for s.slideGroupDown() {
				if !so.nextGroup() {
					panic("scanner sync broken")
				}
				if so.groupLen() > 0 {
					matchingEnd = s.end
				}
			}
		}

		switch {
		case minEnd == s.end:
			// No shifting possible.
		case matchingEnd != -1:
			// Found a matching group, align with it.
			for so.groupLen() == 0 {
				if !s.slideGroupUp() {
					panic("match disappeared")
				}
				if !so.prevGroup() {
					panic("scanner sync broken")
				}
			}
		default:
			// Ambiguous slider: lazily borrow pooled scratch once per file and
			// score all valid shift positions in fixed-point int32 arithmetic.
			if sc == nil {
				sc = scratchPool.Get().(*sliderScratch)
			}
			minCand := max(minEnd, s.end-grpLen-1, s.end-maxSliding)
			bestShift := chooseBestShiftLines(sc, l, minCand, s.end, grpLen, &defaultCloserModel, &defaultSliderModel)

			for s.end > bestShift {
				if !s.slideGroupUp() {
					panic("best shift not found")
				}
				if !so.prevGroup() {
					panic("scanner sync broken")
				}
			}
		}
	}

	if so.nextGroup() {
		panic("scanner sync broken")
	}
}

type scanner struct {
	start int
	end   int
	lines *lines.Lines
	r     rvecs.Vec
}

func newScanner(l *lines.Lines, r rvecs.Vec) scanner {
	return scanner{
		start: -1,
		end:   -1,
		lines: l,
		r:     r,
	}
}

func (s *scanner) groupLen() int { return s.end - s.start }

func (s *scanner) nextGroup() bool {
	if s.end == s.r.Len()-1 {
		return false
	}
	s.start, s.end = s.end+1, s.end+1
	s.end = s.r.NextClear(s.end)
	return true
}

func (s *scanner) prevGroup() bool {
	if s.start == 0 {
		return false
	}
	s.end = s.start - 1
	s.start = s.r.PrevClear(s.end-1) + 1
	return true
}

func (s *scanner) slideGroupDown() bool {
	if s.end < s.r.Len()-1 && s.lines.Line(s.start) == s.lines.Line(s.end) {
		s.r.Clear(s.start)
		s.r.Set(s.end)
		s.start++
		s.end++
		s.end = s.r.NextClear(s.end)
		return true
	}
	return false
}

func (s *scanner) slideGroupUp() bool {
	if s.start > 0 && s.lines.Line(s.start-1) == s.lines.Line(s.end-1) {
		s.r.Set(s.start - 1)
		s.r.Clear(s.end - 1)
		s.end--
		s.start = s.r.PrevClear(s.start-2) + 1
		return true
	}
	return false
}

type splitMeasure struct {
	sof        bool
	eof        bool
	indent     int
	preBlank   int
	preIndent  int
	postBlank  int
	postB      int
	postIndent int
	effIndent  int
}

func getIndent(line mem.UnsafeString) int {
	indent := 0
	for i := range len(line) {
		switch line[i] {
		case ' ':
			indent++
		case '\t':
			indent += 8 - indent%8
		case '\n', '\r', '\f', '\v':
		default:
			return indent
		}
		if indent >= maxIndent {
			return maxIndent
		}
	}
	return -1 // only whitespace
}

func clampIdx(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// measureSplitCached computes whitespace geometry at boundary `split`,
// consulting precomputed meta[i-scanStart].indent whenever i lies inside
// [scanStart, scanEnd) to avoid redundant byte scanning.
func measureSplitCached(
	nLines int,
	windowStart int,
	fileLen int,
	scanStart, scanEnd int,
	meta []lineMeta,
	fallbackIndent func(int) int,
	split int,
) splitMeasure {
	indentAt := func(i int) int {
		if meta != nil && i >= scanStart && i < scanEnd {
			return int(meta[i-scanStart].indent)
		}
		return fallbackIndent(i)
	}

	var m splitMeasure
	if split >= nLines {
		m.eof = windowStart+nLines >= fileLen
		m.indent = -1
	} else {
		m.indent = indentAt(split)
	}

	m.preIndent = -1
	for i := split - 1; i >= 0; i-- {
		ind := indentAt(i)
		if ind != -1 {
			m.preIndent = ind
			break
		}
		m.preBlank++
		if m.preBlank == maxBlanks {
			m.preIndent = 0
			break
		}
	}
	if m.preIndent == -1 && windowStart > 0 && m.preBlank < maxBlanks {
		m.preIndent = 0
	}
	if m.preIndent == -1 && m.preBlank == 0 && windowStart+split == 0 {
		m.sof = true
	}

	m.postIndent = -1
	for i := split + 1; i < nLines; i++ {
		ind := indentAt(i)
		if ind != -1 {
			m.postIndent = ind
			break
		}
		m.postBlank++
		if m.postBlank == maxBlanks {
			m.postIndent = 0
			break
		}
	}
	if m.postIndent == -1 && windowStart+nLines < fileLen && m.postBlank < maxBlanks {
		m.postIndent = 0
	}
	if m.indent == -1 {
		m.postB = 1 + m.postBlank
		m.effIndent = m.postIndent
	} else {
		m.effIndent = m.indent
	}
	return m
}

// scoreAndExtractCandidates runs the unified O(W) nesting pass once over the
// local window and computes the 22 fixed-point features for each candidate
// shift in [minCand..maxCand]. When slider != nil it scores inline and returns
// the winning shift; when dst != nil it stores the quantized features for
// offline training.
func scoreAndExtractCandidates(
	sc *sliderScratch,
	nLines int,
	windowStart int,
	fileLen int,
	l *lines.Lines,
	src []string,
	minCand, maxCand, grpLen int,
	closer *CloserModel,
	slider *SliderModel,
	dst [][NumSliderFeatures]int32,
) int {
	nCand := maxCand - minCand + 1
	if nCand <= 0 {
		return maxCand
	}
	sc.ensureCands(nCand)

	// Run the unified O(W) structural stack once over the local window around
	// the slider so both nesting features and measureSplitCached reuse meta.
	scanStart := max(0, minCand-grpLen-32)
	scanEnd := min(nLines, maxCand+8)
	winLen := scanEnd - scanStart
	hasNesting := winLen >= 2 && winLen <= maxNestingWindow

	var meta []lineMeta
	var delimStraddle, indentStraddle []int32
	var isOpener, isExplicitClose []bool
	if hasNesting {
		sc.ensureWin(winLen)
		meta = sc.meta
		if l != nil {
			fillMetaLines(meta, l, scanStart)
		} else {
			for i := range winLen {
				meta[i] = trimIndentLine(mem.UnsafeString(src[scanStart+i]))
			}
		}
		sliderLo := max(0, minCand-grpLen-scanStart)
		runNestingScratch(sc, closer, sliderLo, false)
		delimStraddle = sc.delimStraddle
		indentStraddle = sc.indentStraddle
		isOpener = sc.isOpener
		isExplicitClose = sc.isExplicitClose
	}

	fallbackIndent := func(i int) int {
		if l != nil {
			return getIndent(l.Line(i))
		}
		return getIndent(mem.UnsafeString(src[i]))
	}
	lineAt := func(i int) mem.UnsafeString {
		if l != nil {
			return l.Line(i)
		}
		return mem.UnsafeString(src[i])
	}

	topMeas := sc.topMeas
	botMeas := sc.botMeas
	cDel := sc.cDel
	cInd := sc.cInd

	minSumEff := math.MaxInt
	var minDel, minInd int32 = math.MaxInt32, math.MaxInt32
	for idx := range nCand {
		shift := minCand + idx
		tm := measureSplitCached(nLines, windowStart, fileLen, scanStart, scanEnd, meta, fallbackIndent, shift-grpLen)
		bm := measureSplitCached(nLines, windowStart, fileLen, scanStart, scanEnd, meta, fallbackIndent, shift)
		topMeas[idx] = tm
		botMeas[idx] = bm
		if s := tm.effIndent + bm.effIndent; s < minSumEff {
			minSumEff = s
		}
		if hasNesting {
			tOff := clampIdx(shift-grpLen-scanStart, 0, winLen)
			bOff := clampIdx(shift-scanStart, 0, winLen)
			cd := delimStraddle[tOff] + delimStraddle[bOff]
			ci := indentStraddle[tOff] + indentStraddle[bOff]
			cDel[idx] = cd
			cInd[idx] = ci
			if cd < minDel {
				minDel = cd
			}
			if ci < minInd {
				minInd = ci
			}
		}
	}
	if !hasNesting {
		minDel, minInd = 0, 0
	}

	bestShift := minCand
	var bestScore int64 = math.MaxInt64
	var qf [NumSliderFeatures]int32

	for idx := range nCand {
		shift := minCand + idx
		top := shift - grpLen
		bot := shift
		tm := topMeas[idx]
		bm := botMeas[idx]
		qf = [NumSliderFeatures]int32{}

		sumEff := tm.effIndent + bm.effIndent
		// min(sumEff-minSumEff, 32) / 8 * 200 == min(sumEff-minSumEff, 32) * 25.
		qf[0] = int32(min(sumEff-minSumEff, 32) * 25)
		if sumEff > minSumEff {
			qf[1] = FeatureScale
		}
		if tm.effIndent >= 0 && bm.effIndent >= 0 {
			diffEff := tm.effIndent - bm.effIndent
			if diffEff < 0 {
				diffEff = -diffEff
			}
			qf[2] = int32(min(diffEff, 32) * 25)
		}
		if tm.sof {
			qf[3] = FeatureScale
		}
		if bm.eof {
			qf[4] = FeatureScale
		}

		topPostB := tm.postB
		botPostB := bm.postB
		if bm.eof {
			botPostB = 0
		}
		topTotB := tm.preBlank + topPostB
		botTotB := bm.preBlank + botPostB
		qf[5] = int32(min(topTotB+botTotB, 10) * FeatureScale)
		if topTotB > 0 && botTotB > 0 {
			qf[6] = FeatureScale
		}
		qf[7] = int32(min(topPostB+botPostB, 10) * FeatureScale)
		if top < nLines && tm.indent == -1 {
			qf[8] = FeatureScale
		}
		if bot > 0 && bot-1 < nLines {
			if hasNesting && bot-1 >= scanStart && bot-1 < scanEnd {
				if meta[bot-1-scanStart].indent == -1 {
					qf[9] = FeatureScale
				}
			} else if fallbackIndent(bot-1) == -1 {
				qf[9] = FeatureScale
			}
		}

		var relOut, relDed int32
		if topTotB == 0 && tm.effIndent != -1 && tm.preIndent != -1 && tm.effIndent < tm.preIndent {
			if tm.postIndent != -1 && tm.postIndent > tm.effIndent {
				relOut++
			} else {
				relDed++
			}
		}
		if botTotB == 0 && bm.effIndent != -1 && bm.preIndent != -1 && bm.effIndent < bm.preIndent {
			if bm.postIndent != -1 && bm.postIndent > bm.effIndent {
				relOut++
			} else {
				relDed++
			}
		}
		qf[10] = relOut * FeatureScale
		qf[11] = relDed * FeatureScale
		if shift == maxCand {
			qf[12] = FeatureScale
		}

		firstIdx, lastIdx := -1, -1
		for k := top; k < bot && k < nLines && k < top+maxBlanks+2; k++ {
			if hasNesting && k >= scanStart && k < scanEnd {
				if meta[k-scanStart].indent >= 0 {
					firstIdx = k
					break
				}
			} else if fallbackIndent(k) >= 0 {
				firstIdx = k
				break
			}
		}
		for k := min(bot, nLines) - 1; k >= top && k >= bot-(maxBlanks+2); k-- {
			if hasNesting && k >= scanStart && k < scanEnd {
				if meta[k-scanStart].indent >= 0 {
					lastIdx = k
					break
				}
			} else if fallbackIndent(k) >= 0 {
				lastIdx = k
				break
			}
		}
		if firstIdx >= 0 {
			var tr mem.UnsafeString
			if hasNesting && firstIdx >= scanStart && firstIdx < scanEnd {
				tr = meta[firstIdx-scanStart].trim
			} else {
				tr = trimSpaceUnsafe(lineAt(firstIdx))
			}
			if isPunctOnlyClose(tr) {
				qf[13] = FeatureScale
			}
		}
		if hasNesting {
			qf[14] = min(cDel[idx]-minDel, 8) * FeatureScale
			if cDel[idx] > minDel {
				qf[15] = FeatureScale
			}
			qf[16] = min(cInd[idx]-minInd, 8) * FeatureScale
			if cInd[idx] > minInd {
				qf[17] = FeatureScale
			}
			if firstIdx >= scanStart && firstIdx < scanEnd {
				wi := firstIdx - scanStart
				if isExplicitClose[wi] {
					qf[18] = FeatureScale
				}
				if isOpener[wi] {
					qf[20] = FeatureScale
				}
			}
			if lastIdx >= scanStart && lastIdx < scanEnd {
				wi := lastIdx - scanStart
				if isExplicitClose[wi] {
					qf[19] = FeatureScale
				}
				if isOpener[wi] {
					qf[21] = FeatureScale
				}
			}
		}

		if dst != nil {
			dst[idx] = qf
		}
		if slider != nil {
			var score int64
			if slider == &defaultSliderModel {
				score = scoreDefaultSlider(&qf)
			} else {
				score = slider.Score(&qf)
			}
			if score <= bestScore {
				bestScore = score
				bestShift = shift
			}
		}
	}
	return bestShift
}

func chooseBestShiftLines(sc *sliderScratch, l *lines.Lines, minCand, maxCand, grpLen int, closer *CloserModel, slider *SliderModel) int {
	if maxCand <= minCand {
		return maxCand
	}
	return scoreAndExtractCandidates(sc, l.Len(), 0, l.Len(), l, nil, minCand, maxCand, grpLen, closer, slider, nil)
}

// ExtractCandidateFeatures returns float64 feature vectors for each candidate
// shift in [minCand..maxCand], scaled directly from the exact quantized int32
// production feature extractor (zero train/inference skew).
func ExtractCandidateFeatures(
	src []string,
	windowStart, fileLen int,
	minCand, maxCand, grpLen int,
	closer *CloserModel,
) [][NumSliderFeatures]float64 {
	nCand := maxCand - minCand + 1
	if nCand <= 0 {
		return nil
	}
	sc := scratchPool.Get().(*sliderScratch)
	defer func() {
		clear(sc.meta)
		scratchPool.Put(sc)
	}()
	qfeats := make([][NumSliderFeatures]int32, nCand)
	scoreAndExtractCandidates(sc, len(src), windowStart, fileLen, nil, src, minCand, maxCand, grpLen, closer, nil, qfeats)
	out := make([][NumSliderFeatures]float64, nCand)
	inv := 1.0 / float64(FeatureScale)
	for i := range nCand {
		for f := range NumSliderFeatures {
			out[i][f] = float64(qfeats[i][f]) * inv
		}
	}
	return out
}

// ChooseBestShift selects the best shift in [minCand..maxCand] using the exact
// production quantized int32 inference path (used by tests and offline eval).
func ChooseBestShift(
	src []string,
	windowStart, fileLen int,
	minCand, maxCand, grpLen int,
	closer *CloserModel,
	slider *SliderModel,
) int {
	if closer == nil {
		closer = &defaultCloserModel
	}
	if slider == nil {
		slider = &defaultSliderModel
	}
	if maxCand <= minCand {
		return maxCand
	}
	sc := scratchPool.Get().(*sliderScratch)
	defer func() {
		clear(sc.meta)
		scratchPool.Put(sc)
	}()
	return scoreAndExtractCandidates(sc, len(src), windowStart, fileLen, nil, src, minCand, maxCand, grpLen, closer, slider, nil)
}
