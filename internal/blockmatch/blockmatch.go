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

// Package blockmatch finds non-crossing unchanged interior blocks between two
// sequences and splits the surrounding range into active sub-blocks.
package blockmatch

import "znkr.io/diff/internal/block"

const (
	// MinInput is the minimum per-side length required before [AppendActive] or
	// [AppendActiveFunc] searches for unchanged interior blocks.
	MinInput = 512

	needleLen = 4
)

// Options configures thresholds for [AppendActive] and [AppendActiveFunc].
type Options struct {
	// MinBlock is the minimum length of a kept unchanged interior block.
	MinBlock int
	// MinSkip is the minimum total number of skipped elements required to
	// report active sub-blocks.
	MinSkip int
}

// DefaultOptions is the default [Options] for [AppendActive] and
// [AppendActiveFunc].
var DefaultOptions = Options{
	MinBlock: 64,
	MinSkip:  128,
}

func sliceScanConfig(b block.Block) ScanConfig {
	minNM := min(b.X1-b.X0, b.Y1-b.Y0)
	return ScanConfig{
		Scale:        1,
		NeedleLen:    needleLen,
		MaxHitMisses: 3,
		BaseBudget:   minNM / 4,
		HitBudget:    minNM / 3,
	}
}

// AppendActive searches b for unchanged interior blocks between x and y. If
// skipped elements meet opts.MinSkip, AppendActive appends the remaining
// non-empty active sub-blocks of b to dst in increasing order and returns the
// updated slice and true; otherwise it returns dst unchanged and false.
func AppendActive[T comparable](dst []block.Block, x, y []T, b block.Block, opts Options) ([]block.Block, bool) {
	if b.X1-b.X0 < MinInput || b.Y1-b.Y0 < MinInput {
		return dst, false
	}
	cfg := sliceScanConfig(b)
	if xs, ok := any(x).([]string); ok {
		m := stringMatcher{sliceMatcher[string]{x: xs, y: any(y).([]string), minBlock: opts.MinBlock}}
		cfg.Pick = m.pick
		cfg.Search = m.search
	} else {
		m := sliceMatcher[T]{x: x, y: y, minBlock: opts.MinBlock}
		cfg.Pick = m.pick
		cfg.Search = m.search
	}
	return appendActive(dst, b, opts.MinSkip, cfg)
}

// AppendActiveFunc behaves like [AppendActive], comparing elements with eq.
func AppendActiveFunc[T any](dst []block.Block, x, y []T, b block.Block, eq func(a, b T) bool, opts Options) ([]block.Block, bool) {
	if b.X1-b.X0 < MinInput || b.Y1-b.Y0 < MinInput {
		return dst, false
	}
	m := funcMatcher[T]{x: x, y: y, minBlock: opts.MinBlock, eq: eq}
	cfg := sliceScanConfig(b)
	cfg.Pick = m.pick
	cfg.Search = m.search
	return appendActive(dst, b, opts.MinSkip, cfg)
}

func appendActive(dst []block.Block, b block.Block, minSkip int, cfg ScanConfig) ([]block.Block, bool) {
	matched := dst[len(dst):]
	for hit := range Scan(b, cfg) {
		matched = append(matched, hit)
	}
	if skippedElems(matched) < minSkip {
		return dst, false
	}
	inverted := invertBlocks(b, matched)
	if len(dst) == 0 {
		return inverted, true
	}
	return append(dst, inverted...), true
}

// sliceMatcher probes and expands matching blocks between two comparable slices.
type sliceMatcher[T comparable] struct {
	x, y     []T
	minBlock int
}

// pick returns a probe start in [pos, x1-needleLen], preferring a
// non-repetitive 4-element window, or -1 if fewer than needleLen elements remain.
func (m sliceMatcher[T]) pick(pos, x1 int) int {
	limit := min(pos+32, x1-needleLen)
	for i := pos; i < limit; i++ {
		a, b := m.x[i], m.x[i+1]
		if a != b && a != m.x[i+2] && b != m.x[i+3] {
			return i
		}
	}
	if pos+needleLen <= x1 {
		return pos
	}
	return -1
}

func (m sliceMatcher[T]) expand(b block.Block, px, py, minBlock int) (block.Block, int, int, bool) {
	x0, y0 := px, py
	for x0 > b.X0 && y0 > b.Y0 && m.x[x0-1] == m.y[y0-1] {
		x0--
		y0--
	}
	x1, y1 := px+needleLen, py+needleLen
	for x1 < b.X1 && y1 < b.Y1 && m.x[x1] == m.y[y1] {
		x1++
		y1++
	}
	if x1-x0 < minBlock {
		return block.Block{}, y0, y1, false
	}
	return block.Make(x0, y0, x1, y1), y0, y1, true
}

func (m sliceMatcher[T]) search(b block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus) {
	y0, maxY := b.Y0, b.Y1-needleLen
	if maxY < y0 || minDist > maxDist {
		return block.Block{}, ProbeMiss
	}
	e0, e1, e2, e3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	isTiny := minDist == 0 && maxDist <= baseTinyWin
	centerMin := m.minBlock
	bandMin := m.minBlock
	if isTiny {
		centerMin = max(8, m.minBlock/4)
		bandMin = max(8, m.minBlock/2)
	}
	falseHits := 0
	maxRawLen := 0
	if minDist == 0 {
		if cy >= y0 && cy <= maxY && m.y[cy] == e0 && m.y[cy+1] == e1 && m.y[cy+2] == e2 && m.y[cy+3] == e3 {
			hit, rawY0, rawY1, ok := m.expand(b, px, cy, centerMin)
			if ok {
				return hit, ProbeHit
			}
			maxRawLen = max(maxRawLen, rawY1-rawY0)
			falseHits++
		}
		minDist = 1
		if minDist > maxDist {
			if isTiny && maxRawLen >= centerMin {
				return block.Block{}, ProbeLocalMatch
			}
			return block.Block{}, ProbeMiss
		}
	}

	bands, n := searchBands(b, cy, minDist, maxDist)
	for _, band := range bands[:n] {
		win := m.y[band.lo : band.hi+needleLen]
		scan := win[:len(win)-(needleLen-1)]
		if !band.reverse {
			for i := 0; i < len(scan); i++ {
				if scan[i] == e0 && win[i+1] == e1 && win[i+2] == e2 && win[i+3] == e3 {
					hit, rawY0, rawY1, ok := m.expand(b, px, band.lo+i, bandMin)
					if ok {
						return hit, ProbeHit
					}
					maxRawLen = max(maxRawLen, rawY1-rawY0)
					if falseHits++; falseHits >= 4 {
						return block.Block{}, ProbeRepeated
					}
					if next := rawY1 - band.lo - 1; next > i {
						i = next
					}
				}
			}
		} else {
			for i := len(scan) - 1; i >= 0; i-- {
				if scan[i] == e0 && win[i+1] == e1 && win[i+2] == e2 && win[i+3] == e3 {
					hit, rawY0, rawY1, ok := m.expand(b, px, band.lo+i, bandMin)
					if ok {
						return hit, ProbeHit
					}
					maxRawLen = max(maxRawLen, rawY1-rawY0)
					if falseHits++; falseHits >= 4 {
						return block.Block{}, ProbeRepeated
					}
					if next := rawY0 - band.lo; next < i {
						i = next
					}
				}
			}
		}
	}
	if falseHits >= 2 {
		return block.Block{}, ProbeRepeated
	}
	if isTiny && maxRawLen >= centerMin {
		return block.Block{}, ProbeLocalMatch
	}
	return block.Block{}, ProbeMiss
}

// stringMatcher specializes [sliceMatcher] for string slices by filtering
// candidates on the length and trailing byte of the longest probe string.
type stringMatcher struct {
	sliceMatcher[string]
}

// bestProbeOffset returns the index in [0, 4) of the longest string among
// s0..s3.
func bestProbeOffset(s0, s1, s2, s3 string) int {
	best, bestLen := 0, len(s0)
	if len(s1) > bestLen {
		best, bestLen = 1, len(s1)
	}
	if len(s2) > bestLen {
		best, bestLen = 2, len(s2)
	}
	if len(s3) > bestLen {
		best = 3
	}
	return best
}

func (m stringMatcher) search(b block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus) {
	y0, maxY := b.Y0, b.Y1-needleLen
	if maxY < y0 || minDist > maxDist {
		return block.Block{}, ProbeMiss
	}
	s0, s1, s2, s3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	if len(s0)|len(s1)|len(s2)|len(s3) == 0 {
		return m.sliceMatcher.search(b, px, cy, minDist, maxDist)
	}
	isTiny := minDist == 0 && maxDist <= baseTinyWin
	centerMin := m.minBlock
	bandMin := m.minBlock
	if isTiny {
		centerMin = max(8, m.minBlock/4)
		bandMin = max(8, m.minBlock/2)
	}
	falseHits := 0
	maxRawLen := 0
	if minDist == 0 {
		if cy >= y0 && cy <= maxY && m.y[cy] == s0 && m.y[cy+1] == s1 && m.y[cy+2] == s2 && m.y[cy+3] == s3 {
			hit, rawY0, rawY1, ok := m.expand(b, px, cy, centerMin)
			if ok {
				return hit, ProbeHit
			}
			maxRawLen = max(maxRawLen, rawY1-rawY0)
			falseHits++
		}
		minDist = 1
		if minDist > maxDist {
			if isTiny && maxRawLen >= centerMin {
				return block.Block{}, ProbeLocalMatch
			}
			return block.Block{}, ProbeMiss
		}
	}

	bands, n := searchBands(b, cy, minDist, maxDist)
	if n == 0 {
		if isTiny && maxRawLen >= centerMin {
			return block.Block{}, ProbeLocalMatch
		}
		return block.Block{}, ProbeMiss
	}

	best := bestProbeOffset(s0, s1, s2, s3)
	target := m.x[px+best]
	tLen := len(target)
	idx := tLen - 1
	if target[idx] == '\n' && tLen >= 2 {
		idx = tLen - 2
	}
	tb := target[idx]
	fb := target[0]

	if uint(idx) >= uint(tLen) {
		return block.Block{}, ProbeMiss
	}
	for _, band := range bands[:n] {
		win := m.y[band.lo : band.hi+needleLen]
		scan := win[best : len(win)-(needleLen-1-best)]
		if !band.reverse {
			for i := 0; i < len(scan); i++ {
				v := scan[i]
				if len(v) == tLen && v[idx] == tb && v[0] == fb && v == target {
					if win[i] == s0 && win[i+1] == s1 && win[i+2] == s2 && win[i+3] == s3 {
						hit, rawY0, rawY1, ok := m.expand(b, px, band.lo+i, bandMin)
						if ok {
							return hit, ProbeHit
						}
						maxRawLen = max(maxRawLen, rawY1-rawY0)
						if falseHits++; falseHits >= 4 {
							return block.Block{}, ProbeRepeated
						}
						if next := rawY1 - band.lo - 1; next > i {
							i = next
						}
					}
				}
			}
		} else {
			for i := len(scan) - 1; i >= 0; i-- {
				v := scan[i]
				if len(v) == tLen && v[idx] == tb && v[0] == fb && v == target {
					if win[i] == s0 && win[i+1] == s1 && win[i+2] == s2 && win[i+3] == s3 {
						hit, rawY0, rawY1, ok := m.expand(b, px, band.lo+i, bandMin)
						if ok {
							return hit, ProbeHit
						}
						maxRawLen = max(maxRawLen, rawY1-rawY0)
						if falseHits++; falseHits >= 4 {
							return block.Block{}, ProbeRepeated
						}
						if next := rawY0 - band.lo; next < i {
							i = next
						}
					}
				}
			}
		}
	}
	if falseHits >= 2 {
		return block.Block{}, ProbeRepeated
	}
	if isTiny && maxRawLen >= centerMin {
		return block.Block{}, ProbeLocalMatch
	}
	return block.Block{}, ProbeMiss
}

// funcMatcher probes and expands matching blocks between two slices using eq.
type funcMatcher[T any] struct {
	x, y     []T
	minBlock int
	eq       func(a, b T) bool
}

func (m funcMatcher[T]) pick(pos, x1 int) int {
	limit := min(pos+32, x1-needleLen)
	for i := pos; i < limit; i++ {
		a, b := m.x[i], m.x[i+1]
		if !m.eq(a, b) && !m.eq(a, m.x[i+2]) && !m.eq(b, m.x[i+3]) {
			return i
		}
	}
	if pos+needleLen <= x1 {
		return pos
	}
	return -1
}

func (m funcMatcher[T]) expand(b block.Block, px, py, minBlock int) (block.Block, int, int, bool) {
	x0, y0 := px, py
	for x0 > b.X0 && y0 > b.Y0 && m.eq(m.x[x0-1], m.y[y0-1]) {
		x0--
		y0--
	}
	x1, y1 := px+needleLen, py+needleLen
	for x1 < b.X1 && y1 < b.Y1 && m.eq(m.x[x1], m.y[y1]) {
		x1++
		y1++
	}
	if x1-x0 < minBlock {
		return block.Block{}, y0, y1, false
	}
	return block.Make(x0, y0, x1, y1), y0, y1, true
}

func (m funcMatcher[T]) search(b block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus) {
	y0, maxY := b.Y0, b.Y1-needleLen
	if maxY < y0 || minDist > maxDist {
		return block.Block{}, ProbeMiss
	}
	e0, e1, e2, e3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	isTiny := minDist == 0 && maxDist <= baseTinyWin
	centerMin := m.minBlock
	bandMin := m.minBlock
	if isTiny {
		centerMin = max(8, m.minBlock/4)
		bandMin = max(8, m.minBlock/2)
	}
	falseHits := 0
	maxRawLen := 0
	if minDist == 0 {
		if cy >= y0 && cy <= maxY && m.eq(m.y[cy], e0) && m.eq(m.y[cy+1], e1) && m.eq(m.y[cy+2], e2) && m.eq(m.y[cy+3], e3) {
			hit, rawY0, rawY1, ok := m.expand(b, px, cy, centerMin)
			if ok {
				return hit, ProbeHit
			}
			maxRawLen = max(maxRawLen, rawY1-rawY0)
			falseHits++
		}
		minDist = 1
		if minDist > maxDist {
			if isTiny && maxRawLen >= centerMin {
				return block.Block{}, ProbeLocalMatch
			}
			return block.Block{}, ProbeMiss
		}
	}

	bands, n := searchBands(b, cy, minDist, maxDist)
	for _, band := range bands[:n] {
		win := m.y[band.lo : band.hi+needleLen]
		scan := win[:len(win)-(needleLen-1)]
		if !band.reverse {
			for i := 0; i < len(scan); i++ {
				if m.eq(scan[i], e0) && m.eq(win[i+1], e1) && m.eq(win[i+2], e2) && m.eq(win[i+3], e3) {
					hit, rawY0, rawY1, ok := m.expand(b, px, band.lo+i, bandMin)
					if ok {
						return hit, ProbeHit
					}
					maxRawLen = max(maxRawLen, rawY1-rawY0)
					if falseHits++; falseHits >= 4 {
						return block.Block{}, ProbeRepeated
					}
					if next := rawY1 - band.lo - 1; next > i {
						i = next
					}
				}
			}
		} else {
			for i := len(scan) - 1; i >= 0; i-- {
				if m.eq(scan[i], e0) && m.eq(win[i+1], e1) && m.eq(win[i+2], e2) && m.eq(win[i+3], e3) {
					hit, rawY0, rawY1, ok := m.expand(b, px, band.lo+i, bandMin)
					if ok {
						return hit, ProbeHit
					}
					maxRawLen = max(maxRawLen, rawY1-rawY0)
					if falseHits++; falseHits >= 4 {
						return block.Block{}, ProbeRepeated
					}
					if next := rawY0 - band.lo; next < i {
						i = next
					}
				}
			}
		}
	}
	if falseHits >= 2 {
		return block.Block{}, ProbeRepeated
	}
	if isTiny && maxRawLen >= centerMin {
		return block.Block{}, ProbeLocalMatch
	}
	return block.Block{}, ProbeMiss
}

type searchBand struct {
	lo, hi  int
	reverse bool
}

// searchBands returns up to four clipped [lo, hi] bands within
// [b.Y0, b.Y1-needleLen] covering [cy+minDist, cy+maxDist] and
// [cy-maxDist, cy-minDist], splitting wide ranges into an inner 1/3 band first.
func searchBands(b block.Block, cy, minDist, maxDist int) (bands [4]searchBand, n int) {
	y0, maxY := b.Y0, b.Y1-needleLen
	if maxDist > 64 && maxDist-minDist > 64 {
		mid := minDist + (maxDist-minDist)/3
		if lo, hi := max(y0, cy+minDist), min(maxY, cy+mid); lo <= hi {
			bands[n] = searchBand{lo: lo, hi: hi}
			n++
		}
		if lo, hi := max(y0, cy-mid), min(maxY, cy-minDist); lo <= hi {
			bands[n] = searchBand{lo: lo, hi: hi, reverse: true}
			n++
		}
		minDist = mid + 1
	}
	if lo, hi := max(y0, cy+minDist), min(maxY, cy+maxDist); lo <= hi {
		bands[n] = searchBand{lo: lo, hi: hi}
		n++
	}
	if lo, hi := max(y0, cy-maxDist), min(maxY, cy-minDist); lo <= hi {
		bands[n] = searchBand{lo: lo, hi: hi, reverse: true}
		n++
	}
	return bands, n
}

func skippedElems(matched []block.Block) int {
	skip := 0
	for _, b := range matched {
		skip += b.X1 - b.X0
	}
	return skip
}

// invertBlocks replaces matched (an ordered, non-crossing chain of blocks
// within outer) in place with the non-empty active blocks surrounding
// them. When cap(matched) >= len(matched)+1, no allocation occurs.
func invertBlocks(outer block.Block, matched []block.Block) []block.Block {
	s := append(matched, block.Block{})
	w := len(matched)
	cx, cy := outer.X1, outer.Y1
	for i := len(matched) - 1; i >= 0; i-- {
		b := s[i]
		if b.X1 < cx || b.Y1 < cy {
			s[w] = block.Make(b.X1, b.Y1, cx, cy)
			w--
		}
		cx, cy = b.X0, b.Y0
	}
	if outer.X0 < cx || outer.Y0 < cy {
		s[w] = block.Make(outer.X0, outer.Y0, cx, cy)
		w--
	}
	return s[w+1:]
}
