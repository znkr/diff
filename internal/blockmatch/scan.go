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

package blockmatch

import (
	"iter"

	"znkr.io/diff/internal/block"
)

// ProbeStatus is the result of a [ScanConfig.Search] call.
type ProbeStatus uint8

const (
	// ProbeMiss means no qualifying block was found.
	ProbeMiss ProbeStatus = iota
	// ProbeHit means a qualifying block was found.
	ProbeHit
	// ProbeRepeated means the probe hit repeated false matches; [Scan] retries
	// the initial local search once at a shifted probe position.
	ProbeRepeated
	// ProbeLocalMatch means a unique sub-threshold match occurred near the
	// expected offset; [Scan] skips wider search windows for the current probe.
	ProbeLocalMatch
)

const (
	// BaseTinyWin is the unscaled radius of tier 1's local search window.
	// Multiplied by [ScanConfig.Scale], it gives the maximum distance passed
	// to [ScanConfig.Search] for tier 1 probes.
	BaseTinyWin         = 32
	baseMedWin          = 256
	baseWideWin         = 1024
	baseInitStride      = 4
	baseMissStride      = 32
	baseMaxMissStride   = 512
	baseInitWideDelay   = 64
	baseInitWideStep    = 256
	baseMissEndCooldown = 512
	baseMaxHitBudget    = 32768
)

// ScanConfig configures [Scan]. Pick and Search must be non-nil.
type ScanConfig struct {
	// Scale is the number of indices per logical item (1 when indexing items
	// directly, or the typical width of an item when indexing sub-units such as
	// bytes). Values less than 1 are treated as 1.
	Scale int

	// NeedleLen is the probe length, in the same indices as [Scan]'s block.
	NeedleLen int

	// MaxHitMisses is the number of misses after an accepted block before
	// [Scan] widens its probe spacing.
	MaxHitMisses int

	// BaseBudget and HitBudget limit the search range scanned per window before
	// and after the first accepted block.
	BaseBudget int
	HitBudget  int

	// Pick returns a probe start index in [pos, x1), or -1 if no probe fits.
	Pick func(pos, x1 int) int

	// Search searches eff around cy across distances [minDist, maxDist] for an
	// unchanged block matching the probe at px. When minDist == 0, it searches
	// [cy-maxDist, cy+maxDist]; when minDist > 0, it searches
	// [cy-maxDist, cy-minDist] and [cy+minDist, cy+maxDist]. A returned
	// [ProbeHit] block must lie within eff.
	Search func(eff block.Block, px, cy, minDist, maxDist int) (block.Block, ProbeStatus)
}

// Scan probes b for non-crossing unchanged interior blocks according to cfg
// and yields each accepted block in increasing order immediately before the
// next cfg.Search call.
func Scan(b block.Block, cfg ScanConfig) iter.Seq[block.Block] {
	return func(yield func(block.Block) bool) {
		scan(b, cfg, yield)
	}
}

// scan runs the 4-tier discovery loop for [Scan], calling yield for each
// accepted block.
//
// State: scan maintains the remaining search region eff (initially b), a probe
// cursor cx along x (initially b.X0), the current diagonal offset
// shift = Y - X (initially b.Y0 - b.X0), and the trailing diagonal offset
// endShift = b.Y1 - b.X1. All base window radii, strides, cooldowns, and
// budget caps are multiplied by scale = max(1, cfg.Scale).
//
// Probe selection: each iteration advances nextX = cx + stride and calls
// cfg.Pick(nextX, b.X1) to choose a probe start px, targeting cy = px + shift
// in y. The loop ends when nextX >= b.X1, cfg.Pick returns -1, or yield
// returns false.
//
// Four-tier search: for each probe px, scan invokes cfg.Search on up to four
// tiers of increasing cost, stopping at the first accepted hit:
//
//  1. Tiny local window: searches [cy-tinyWin, cy+tinyWin] (tinyWin =
//     32*scale, unbudgeted). On [ProbeRepeated], scan picks one shifted probe
//     at px + 4*scale and retries tier 1. On [ProbeLocalMatch], scan skips
//     tiers 2-4 for the current probe so a short local edit does not spend
//     wider search budgets.
//  2. Medium local ring: searches distances [tinyWin+1, win] around cy (up to
//     medWin = 256*scale), bounded by a cumulative budget (cfg.BaseBudget
//     capped at baseMaxHitBudget*scale/2 before the first hit; 2*cfg.HitBudget
//     capped at baseMaxHitBudget*scale after). Runs for the first two misses
//     before any hit; after a hit it runs starting on miss 1 and pauses once
//     consecutive misses exceed cfg.MaxHitMisses while stride < medWin.
//  3. End-aligned window: when |endShift - shift| > tinyWin and consecutive
//     misses reach 2, searches around ey = px + endShift to locate shifted
//     tails after a large insertion or deletion. Probes are spaced by
//     endStep = max(512*scale, (b.X1-b.X0)/8), and the remaining end budget
//     is divided across the remaining probes so early probes do not exhaust it
//     before reaching the tail.
//  4. Wide ring: searches distances [inner+1, dist] around cy up to
//     wideWin = 1024*scale (where inner is medWin if tier 2 ran, or tinyWin
//     otherwise), clipped to eff and clamped by [clampWideDist] to the
//     remaining wide budget. Cooldown starts at cx + 64*scale and advances by
//     wideStep (starting at 256*scale, growing to max(2*wideStep,
//     (b.X1-b.X0)/4) before the first hit, or doubling up to wideWin after).
//
// Acceptance and corridor gate: before yielding a [ProbeHit], [scanner.commit]
// measures how far hitShift = hit.Y0 - hit.X0 lies outside the diagonal
// corridor [min(shift, endShift), max(shift, endShift)]. If excess exceeds
// tinyWin and hit.X1 - hit.X0 <= excess, the hit is rejected to avoid short
// off-diagonal false matches. Accepting a hit yields it, advances
// eff.X0 = hit.X1, eff.Y0 = hit.Y1, and cx = hit.X1 (keeping all subsequent
// hits ordered and non-crossing), updates shift = hit.Y1 - hit.X1, and resets
// stride, misses, and the tier 3/4 cooldowns.
//
// Miss backoff: if no tier yields an accepted hit, [scanner.recordMiss] sets
// cx = nextX, increments misses, and widens stride. After a hit, stride stays
// at 32*scale on miss 1 and 64*scale through miss cfg.MaxHitMisses. Otherwise
// stride doubles from 32*scale through miss 4, then jumps to
// max(512*scale, (eff.X1-cx)/8).
func scan(b block.Block, cfg ScanConfig, yield func(block.Block) bool) {
	scale := max(1, cfg.Scale)
	tinyWin := BaseTinyWin * scale
	initStride := baseInitStride * scale

	sc := scanner{
		cfg:       cfg,
		yield:     yield,
		eff:       b,
		n:         b.X1 - b.X0,
		scale:     scale,
		cx:        b.X0,
		shift:     b.Y0 - b.X0,
		endShift:  b.Y1 - b.X1,
		stride:    initStride,
		nextWideX: b.X0 + baseInitWideDelay*scale,
		nextEndX:  b.X0,
		wideStep:  baseInitWideStep * scale,
	}
	x1 := b.X1

	for !sc.stopped {
		nextX := sc.cx + sc.stride
		if nextX >= x1 {
			break
		}
		px := cfg.Pick(nextX, x1)
		if px < 0 {
			break
		}

		// 1. Tiny local window around shift, with one shifted retry on
		// repetitive boilerplate probes.
		cy := px + sc.shift
		hit, status := cfg.Search(sc.eff, px, cy, 0, tinyWin)
		if status == ProbeHit && sc.commit(hit) {
			continue
		}
		if status == ProbeRepeated && px+initStride < x1 {
			if px2 := cfg.Pick(px+initStride, x1); px2 >= 0 {
				px = px2
				cy = px + sc.shift
				hit, status = cfg.Search(sc.eff, px, cy, 0, tinyWin)
				if status == ProbeHit && sc.commit(hit) {
					continue
				}
			}
		}

		// Skip wider tiers when tier 1 found a unique sub-threshold match near
		// the expected shift.
		if status != ProbeLocalMatch {
			// 2. Budgeted medium local ring around shift.
			ranMed := false
			if win, ok := sc.medWindow(cy); ok {
				ranMed = true
				if hit, st := cfg.Search(sc.eff, px, cy, tinyWin+1, win); st == ProbeHit && sc.commit(hit) {
					continue
				}
			}

			// 3. Budgeted window around endShift when remaining sizes shifted.
			if ey, win, ok := sc.endWindow(px); ok {
				if hit, st := cfg.Search(sc.eff, px, ey, 0, win); st == ProbeHit && sc.commit(hit) {
					continue
				}
			}

			// 4. Budgeted wide ring search.
			if minDist, dist, ok := sc.wideRing(px, cy, ranMed); ok {
				if hit, st := cfg.Search(sc.eff, px, cy, minDist, dist); st == ProbeHit && sc.commit(hit) {
					continue
				}
			}
		}

		sc.recordMiss(nextX)
	}
}

// scanner holds the mutable state for one [Scan] pass.
type scanner struct {
	cfg       ScanConfig
	yield     func(block.Block) bool
	stopped   bool
	eff       block.Block
	n         int
	scale     int
	cx        int
	shift     int
	endShift  int
	hits      int
	stride    int
	misses    int
	medUsed   int
	endUsed   int
	wideUsed  int
	nextWideX int
	nextEndX  int
	wideStep  int
}

// commit checks hit against the diagonal corridor, yields it, updates scanner
// state, and reports whether hit was accepted. If yield returns false, commit
// sets s.stopped and returns true.
func (s *scanner) commit(hit block.Block) bool {
	hitShift := hit.Y0 - hit.X0
	loD, hiD := min(s.shift, s.endShift), max(s.shift, s.endShift)
	var excess int
	if hitShift < loD {
		excess = loD - hitShift
	} else if hitShift > hiD {
		excess = hitShift - hiD
	}
	if excess > BaseTinyWin*s.scale && hit.X1-hit.X0 <= excess {
		return false
	}

	if !s.yield(hit) {
		s.stopped = true
		return true
	}
	s.hits++
	s.shift = hit.Y1 - hit.X1
	s.cx = hit.X1
	s.eff.X0 = hit.X1
	s.eff.Y0 = hit.Y1
	s.stride = baseInitStride * s.scale
	s.misses = 0
	s.nextWideX = s.cx + baseInitWideDelay*s.scale
	s.nextEndX = s.cx
	s.wideStep = baseInitWideStep * s.scale
	return true
}

// medWindow returns the outer radius of the medium ring around cy within s.eff
// and reports whether it should run, charging s.medUsed.
func (s *scanner) medWindow(cy int) (int, bool) {
	tinyWin := BaseTinyWin * s.scale
	medWin := baseMedWin * s.scale
	maxBudget := baseMaxHitBudget * s.scale

	var medBudget int
	if s.hits == 0 {
		if s.misses >= 2 {
			return 0, false
		}
		medBudget = min(maxBudget/2, s.cfg.BaseBudget)
	} else {
		if s.misses < 1 || (s.misses > s.cfg.MaxHitMisses && s.stride < medWin) {
			return 0, false
		}
		medBudget = min(maxBudget, 2*s.cfg.HitBudget)
	}
	rem := medBudget - s.medUsed
	if rem <= 0 {
		return 0, false
	}
	win := medWin
	if rem < 2*win {
		win = rem / 2
	}
	if win <= tinyWin {
		return 0, false
	}
	lo := max(s.eff.Y0, cy-win)
	hi := min(s.eff.Y1, cy+win)
	if hi <= lo {
		return 0, false
	}
	s.medUsed += hi - lo
	return win, true
}

// endWindow returns the target center ey and half-window win around s.endShift
// within s.eff and reports whether it should run, charging s.endUsed and
// advancing s.nextEndX.
func (s *scanner) endWindow(px int) (ey, win int, ok bool) {
	tinyWin := BaseTinyWin * s.scale
	medWin := baseMedWin * s.scale
	maxBudget := baseMaxHitBudget * s.scale

	shiftDiff := s.endShift - s.shift
	if shiftDiff < 0 {
		shiftDiff = -shiftDiff
	}
	endBudget := min(maxBudget/4, s.cfg.BaseBudget)
	if s.hits > 0 {
		endBudget = min(maxBudget/2, s.cfg.HitBudget)
	}
	if shiftDiff <= tinyWin || s.misses < 2 || px < s.nextEndX || s.endUsed >= endBudget {
		return 0, 0, false
	}
	ey = px + s.endShift
	if ey < s.eff.Y0-tinyWin/2 || ey > s.eff.Y1-s.cfg.NeedleLen+tinyWin/2 {
		return 0, 0, false
	}
	maxWin := medWin
	if shiftDiff <= medWin {
		maxWin = tinyWin
	}
	// Partition remaining budget across remaining cooldown-spaced probes so
	// early probes do not starve tail matches.
	endStep := max(baseMissEndCooldown*s.scale, s.n/8)
	rem := endBudget - s.endUsed
	remProbes := max(1, (s.eff.X1-px+endStep-1)/endStep)
	win = min(maxWin, max(tinyWin, rem/(2*remProbes)))
	if rem < 2*win {
		win = rem / 2
	}
	s.nextEndX = px + endStep
	if win < tinyWin {
		return 0, 0, false
	}
	lo := max(s.eff.Y0, ey-win)
	hi := min(s.eff.Y1, ey+win)
	if hi <= lo {
		return 0, 0, false
	}
	s.endUsed += hi - lo
	return ey, win, true
}

// wideRing returns the inner and outer radii [minDist, dist] of the wide ring
// around cy within s.eff and reports whether it should run, charging s.wideUsed
// and advancing s.nextWideX. When ranMed is false, minDist starts immediately
// past the tiny window.
func (s *scanner) wideRing(px, cy int, ranMed bool) (minDist, dist int, ok bool) {
	tinyWin := BaseTinyWin * s.scale
	medWin := baseMedWin * s.scale
	wideWin := baseWideWin * s.scale
	maxBudget := baseMaxHitBudget * s.scale

	wideBudget := min(maxBudget/4, s.cfg.BaseBudget)
	if s.hits > 0 {
		wideBudget = min(maxBudget, max(wideWin/2, s.cfg.HitBudget))
	}
	if px < s.nextWideX || s.wideUsed >= wideBudget {
		return 0, 0, false
	}
	inner := medWin
	if !ranMed {
		inner = tinyWin
	}
	dist = min(wideWin, max(0, cy-s.eff.Y0, s.eff.Y1-cy))
	if dist > inner {
		var span int
		dist, span = clampWideDist(s.eff.Y0, s.eff.Y1-s.cfg.NeedleLen, cy, inner, dist, wideBudget-s.wideUsed)
		if dist > inner && span >= tinyWin {
			s.wideUsed += span
			ok = true
		}
	}
	s.nextWideX = px + s.wideStep
	if s.hits == 0 {
		s.wideStep = max(s.wideStep*2, s.n/4)
	} else if s.wideStep < wideWin {
		s.wideStep *= 2
	}
	if !ok {
		return 0, 0, false
	}
	return inner + 1, dist, true
}

// recordMiss advances s.cx to nextX and updates s.misses and s.stride after a
// probe finds no accepted block.
func (s *scanner) recordMiss(nextX int) {
	missStride := baseMissStride * s.scale
	s.misses++
	s.cx = nextX
	if s.hits > 0 && s.misses <= s.cfg.MaxHitMisses {
		if s.misses == 1 {
			s.stride = missStride
		} else {
			s.stride = 2 * missStride
		}
	} else if s.misses <= 4 {
		s.stride = missStride << (s.misses - 1)
	} else {
		s.stride = max(baseMaxMissStride*s.scale, (s.eff.X1-s.cx)/8)
	}
}

// clampWideDist clamps dist so the ring [cy-dist, cy-inner-1] and
// [cy+inner+1, cy+dist] clipped to [y0, maxY] spans at most rem positions.
// It returns the clamped dist and exact scanned span.
func clampWideDist(y0, maxY, cy, inner, dist, rem int) (int, int) {
	rStart := max(y0, cy+inner+1)
	rEnd := min(maxY, cy+dist)
	rSpan := max(0, rEnd-rStart+1)
	lStart := max(y0, cy-dist)
	lEnd := min(maxY, cy-inner-1)
	lSpan := max(0, lEnd-lStart+1)
	span := rSpan + lSpan
	if span <= rem {
		return dist, span
	}
	if rSpan == 0 {
		return cy - (lEnd - rem + 1), rem
	}
	if lSpan == 0 {
		return (rStart + rem - 1) - cy, rem
	}
	if min(rSpan, lSpan) <= rem/2 {
		return inner + rem - min(rSpan, lSpan), rem
	}
	return inner + rem/2, 2 * (rem / 2)
}
