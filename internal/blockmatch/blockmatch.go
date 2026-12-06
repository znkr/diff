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
	inverted := b.Invert(matched)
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

type bandMatcher interface {
	minBlockLen() int
	matchAt(px, py int) bool
	expand(b block.Block, px, py, minBlock int) (hit block.Block, rawY0, rawY1 int, ok bool)
	findForward(px, bandLo, start, limit int) int
	findReverse(px, bandLo, start int) int
}

// searchMatcher runs the shared center-and-band probe state machine for any
// matcher implementation.
func searchMatcher[M bandMatcher](m M, b block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus) {
	y0, maxY := b.Y0, b.Y1-needleLen
	if maxY < y0 || minDist > maxDist {
		return block.Block{}, ProbeMiss
	}
	isTiny := minDist == 0 && maxDist <= BaseTinyWin
	centerMin := m.minBlockLen()
	bandMin := centerMin
	if isTiny {
		centerMin = max(8, centerMin/4)
		bandMin = max(8, bandMin/2)
	}
	falseHits := 0
	maxRawLen := 0
	if minDist == 0 {
		if cy >= y0 && cy <= maxY && m.matchAt(px, cy) {
			hit, rawY0, rawY1, ok := m.expand(b, px, cy, centerMin)
			if ok {
				return hit, ProbeHit
			}
			maxRawLen = max(maxRawLen, rawY1-rawY0)
			falseHits++
		}
		minDist = 1
		if minDist > maxDist {
			return block.Block{}, ProbeMiss
		}
	}

	bands, n := searchBands(b, cy, minDist, maxDist)
	for _, band := range bands[:n] {
		limit := band.hi - band.lo + 1
		if !band.reverse {
			for i := 0; i < limit; i++ {
				i = m.findForward(px, band.lo, i, limit)
				if i < 0 {
					break
				}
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
		} else {
			for i := limit - 1; i >= 0; i-- {
				i = m.findReverse(px, band.lo, i)
				if i < 0 {
					break
				}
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
	if falseHits >= 2 {
		return block.Block{}, ProbeRepeated
	}
	if isTiny && maxRawLen >= centerMin {
		return block.Block{}, ProbeLocalMatch
	}
	return block.Block{}, ProbeMiss
}

func (m sliceMatcher[T]) minBlockLen() int { return m.minBlock }

func (m sliceMatcher[T]) matchAt(px, py int) bool {
	return m.y[py] == m.x[px] && m.y[py+1] == m.x[px+1] && m.y[py+2] == m.x[px+2] && m.y[py+3] == m.x[px+3]
}

func (m sliceMatcher[T]) expand(b block.Block, px, py, minBlock int) (block.Block, int, int, bool) {
	hit := b.Expand(m.x, m.y, px, py, needleLen)
	if hit.X1-hit.X0 < minBlock {
		return block.Block{}, hit.Y0, hit.Y1, false
	}
	return hit, hit.Y0, hit.Y1, true
}

func (m sliceMatcher[T]) findForward(px, bandLo, start, limit int) int {
	e0, e1, e2, e3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	win := m.y[bandLo : bandLo+limit+needleLen-1]
	scan := win[:limit]
	for i := start; i < len(scan); i++ {
		if scan[i] == e0 && win[i+1] == e1 && win[i+2] == e2 && win[i+3] == e3 {
			return i
		}
	}
	return -1
}

func (m sliceMatcher[T]) findReverse(px, bandLo, start int) int {
	e0, e1, e2, e3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	win := m.y[bandLo : bandLo+start+needleLen]
	for i := start; i >= 0; i-- {
		if win[i] == e0 && win[i+1] == e1 && win[i+2] == e2 && win[i+3] == e3 {
			return i
		}
	}
	return -1
}

func (m sliceMatcher[T]) search(b block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus) {
	return searchMatcher(m, b, px, cy, minDist, maxDist)
}

// stringMatcher specializes [sliceMatcher] for string slices by filtering
// candidates on the length and bounding bytes of the longest probe string.
type stringMatcher struct {
	sliceMatcher[string]
}

// stringProbe holds the lazily initialized byte filter for a 4-string needle.
type stringProbe struct {
	sliceMatcher[string]
	s0, s1, s2, s3 string
	ready          bool
	best           int
	target         string
	tLen           int
	idx            int
	fb, tb         byte
}

func (p *stringProbe) initFilter() {
	if p.ready {
		return
	}
	p.best = bestProbeOffset(p.s0, p.s1, p.s2, p.s3)
	switch p.best {
	case 0:
		p.target = p.s0
	case 1:
		p.target = p.s1
	case 2:
		p.target = p.s2
	default:
		p.target = p.s3
	}
	p.tLen = len(p.target)
	idx := p.tLen - 1
	if p.target[idx] == '\n' && p.tLen >= 2 {
		idx = p.tLen - 2
	}
	p.idx = idx
	p.fb = p.target[0]
	p.tb = p.target[idx]
	p.ready = true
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

func (p *stringProbe) findForward(_, bandLo, start, limit int) int {
	p.initFilter()
	win := p.y[bandLo : bandLo+limit+needleLen-1]
	scan := win[p.best : limit+p.best]
	for i := start; i < len(scan); i++ {
		v := scan[i]
		if len(v) == p.tLen && v[p.idx] == p.tb && v[0] == p.fb && v == p.target {
			if win[i] == p.s0 && win[i+1] == p.s1 && win[i+2] == p.s2 && win[i+3] == p.s3 {
				return i
			}
		}
	}
	return -1
}

func (p *stringProbe) findReverse(_, bandLo, start int) int {
	p.initFilter()
	win := p.y[bandLo : bandLo+start+needleLen]
	scan := win[p.best : start+1+p.best]
	for i := start; i >= 0; i-- {
		v := scan[i]
		if len(v) == p.tLen && v[p.idx] == p.tb && v[0] == p.fb && v == p.target {
			if win[i] == p.s0 && win[i+1] == p.s1 && win[i+2] == p.s2 && win[i+3] == p.s3 {
				return i
			}
		}
	}
	return -1
}

func (m stringMatcher) search(b block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus) {
	if b.Y1-needleLen < b.Y0 || minDist > maxDist {
		return block.Block{}, ProbeMiss
	}
	s0, s1, s2, s3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	if len(s0)|len(s1)|len(s2)|len(s3) == 0 {
		return searchMatcher(m.sliceMatcher, b, px, cy, minDist, maxDist)
	}
	p := stringProbe{
		sliceMatcher: m.sliceMatcher,
		s0:           s0,
		s1:           s1,
		s2:           s2,
		s3:           s3,
	}
	return searchMatcher(&p, b, px, cy, minDist, maxDist)
}

// funcMatcher probes and expands matching blocks between two slices using eq.
type funcMatcher[T any] struct {
	x, y     []T
	minBlock int
	eq       func(a, b T) bool
}

func (m funcMatcher[T]) minBlockLen() int { return m.minBlock }

func (m funcMatcher[T]) matchAt(px, py int) bool {
	return m.eq(m.y[py], m.x[px]) && m.eq(m.y[py+1], m.x[px+1]) && m.eq(m.y[py+2], m.x[px+2]) && m.eq(m.y[py+3], m.x[px+3])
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
	hit := b.ExpandFunc(m.x, m.y, px, py, needleLen, m.eq)
	if hit.X1-hit.X0 < minBlock {
		return block.Block{}, hit.Y0, hit.Y1, false
	}
	return hit, hit.Y0, hit.Y1, true
}

func (m funcMatcher[T]) findForward(px, bandLo, start, limit int) int {
	e0, e1, e2, e3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	win := m.y[bandLo : bandLo+limit+needleLen-1]
	scan := win[:limit]
	for i := start; i < len(scan); i++ {
		if m.eq(scan[i], e0) && m.eq(win[i+1], e1) && m.eq(win[i+2], e2) && m.eq(win[i+3], e3) {
			return i
		}
	}
	return -1
}

func (m funcMatcher[T]) findReverse(px, bandLo, start int) int {
	e0, e1, e2, e3 := m.x[px], m.x[px+1], m.x[px+2], m.x[px+3]
	win := m.y[bandLo : bandLo+start+needleLen]
	for i := start; i >= 0; i-- {
		if m.eq(win[i], e0) && m.eq(win[i+1], e1) && m.eq(win[i+2], e2) && m.eq(win[i+3], e3) {
			return i
		}
	}
	return -1
}

func (m funcMatcher[T]) search(b block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus) {
	return searchMatcher(m, b, px, cy, minDist, maxDist)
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
