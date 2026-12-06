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

package lines

import (
	"strings"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/blockmatch"
	"znkr.io/diff/internal/mem"
)

const (
	// byteMinBlock is the minimum byte length of a kept unchanged interior block.
	byteMinBlock = 2048

	// byteMinSkip is the minimum total skipped bytes required to commit
	// interior-block splitting in [AppendSplit].
	byteMinSkip = 2048

	// byteBlockMinInput is the minimum per-side trimmed byte length before
	// [AppendSplit] searches for interior blocks.
	byteBlockMinInput = 4096

	byteNeedleLen = 48

	byteScale = 64
)

// pickNeedle returns a probe start in [pos, x1-byteNeedleLen], preferring
// distinct non-whitespace, non-punctuation bytes at start, middle, and end,
// or -1 if fewer than byteNeedleLen bytes remain.
func pickNeedle(xs string, pos, x1 int) int {
	limit := min(pos+512, x1-byteNeedleLen)
	const (
		half = byteNeedleLen >> 1
		last = byteNeedleLen - 1
	)
	for i := pos; i < limit; i++ {
		c := xs[i]
		if c > ' ' && c != '/' && c != '*' && c != '{' && c != '}' && c != '(' && c != ')' && c != ':' && c != '"' {
			c1 := xs[i+half]
			c2 := xs[i+last]
			if c1 > ' ' && c2 > ' ' && c != c1 && c != c2 {
				return i
			}
		}
	}
	if pos+byteNeedleLen <= x1 {
		return pos
	}
	return -1
}

// byteBlock is a line-aligned identical byte block between xs and ys together
// with its line count.
type byteBlock struct {
	block.Block
	lines int
}

// byteProbe holds the inputs and tracked unaligned match length for searching
// ys for the needle xs[x : x+byteNeedleLen] within b.
type byteProbe struct {
	xs, ys    string
	b         block.Block
	x         int
	maxRawLen int
}

// expandMin expands a needle match at (p.x, y) within p.b to whole lines ending
// in '\n'. It returns the aligned block, the unaligned end in p.ys, and whether
// the aligned block is at least minBlock bytes. On failure it updates
// p.maxRawLen with the unaligned match length.
func (p *byteProbe) expandMin(y, minBlock int) (byteBlock, int, bool) {
	back := commonSuffix(p.xs[p.b.X0:p.x], p.ys[p.b.Y0:y])
	fwd := commonPrefix(p.xs[p.x+byteNeedleLen:p.b.X1], p.ys[y+byteNeedleLen:p.b.Y1])
	nlines := back.lines + strings.Count(p.xs[p.x:p.x+byteNeedleLen], "\n") + fwd.lines
	x0, y0 := p.x-back.bytes, y-back.bytes
	x1, y1 := p.x+byteNeedleLen+fwd.bytes, y+byteNeedleLen+fwd.bytes
	rawY1 := y1
	rawLen := x1 - x0
	if nlines == 0 || rawLen < minBlock {
		p.maxRawLen = max(p.maxRawLen, rawLen)
		return byteBlock{}, y1, false
	}

	// Snap start forward to a line start in both inputs.
	if !isLineStartAt(mem.UnsafeString(p.xs), x0) || !isLineStartAt(mem.UnsafeString(p.ys), y0) {
		i := strings.IndexByte(p.xs[x0:x1], '\n')
		x0 += i + 1
		y0 += i + 1
		nlines--
		if nlines == 0 {
			p.maxRawLen = max(p.maxRawLen, rawLen)
			return byteBlock{}, y1, false
		}
	}
	// Snap end backward to a newline so the block ends cleanly on a line boundary.
	if p.xs[x1-1] != '\n' {
		i := strings.LastIndexByte(p.xs[x0:x1], '\n')
		x1 = x0 + i + 1
		y1 = y0 + i + 1
	}
	if x1-x0 < minBlock {
		p.maxRawLen = max(p.maxRawLen, rawLen)
		return byteBlock{}, rawY1, false
	}
	return byteBlock{Block: block.Make(x0, y0, x1, y1), lines: nlines}, y1, true
}

// searchRange scans p.ys[lo:hi] for p.xs[p.x:p.x+byteNeedleLen] and expands
// matches within p.b, incrementing *falseHits on failed expansions until it
// reaches 4.
func (p *byteProbe) searchRange(lo, hi, minBlock int, falseHits *int) (byteBlock, bool) {
	lo = max(lo, p.b.Y0)
	hi = min(hi, p.b.Y1)
	if hi-lo < byteNeedleLen {
		return byteBlock{}, false
	}
	needle := p.xs[p.x : p.x+byteNeedleLen]
	off := lo
	for *falseHits < 4 && off+byteNeedleLen <= hi {
		idx := indexString(p.ys[off:hi], needle)
		if idx < 0 {
			return byteBlock{}, false
		}
		y := off + idx
		hit, rawY1, ok := p.expandMin(y, minBlock)
		if ok {
			return hit, true
		}
		*falseHits++
		off = max(y+byteNeedleLen, rawY1)
	}
	return byteBlock{}, false
}

// searchWindow searches p.ys[center-maxDist : center+maxDist] outward from
// center for p.xs[p.x : p.x+byteNeedleLen] and expands matches within p.b.
func (p *byteProbe) searchWindow(center, maxDist int) (byteBlock, blockmatch.ProbeStatus) {
	lo := max(p.b.Y0, center-maxDist)
	hi := min(p.b.Y1, center+maxDist)
	if hi-lo < byteNeedleLen {
		return byteBlock{}, blockmatch.ProbeMiss
	}

	// Distance-scaled acceptance threshold (Kalman-style innovation gate):
	// exact/near on-diagonal hits accept shorter blocks (512B), while wider
	// local shifts and endWindow (maxDist > 2048) require longer matches.
	centerMin := 512
	nearMin := 1024
	outerMin := 1536
	if maxDist > blockmatch.BaseTinyWin*byteScale {
		centerMin = byteMinBlock
		nearMin = byteMinBlock
		outerMin = byteMinBlock
	}

	falseHits := 0
	rLo := max(lo, center)
	lEnd := min(hi, center)
	if center >= lo && center+byteNeedleLen <= hi {
		if p.ys[center:center+byteNeedleLen] == p.xs[p.x:p.x+byteNeedleLen] {
			hit, rawY1, ok := p.expandMin(center, centerMin)
			if ok {
				return hit, blockmatch.ProbeHit
			}
			falseHits = 1
			rLo = max(center+byteNeedleLen, rawY1)
		} else {
			rLo = center + 1
		}
	}

	// Search a tight band around center first so nearby matches beat distant
	// periodic hits, then search the remaining right and left wings.
	const nearDist = 512
	if nearR := min(hi, center+nearDist+byteNeedleLen-1); rLo+byteNeedleLen <= nearR {
		if hit, ok := p.searchRange(rLo, nearR, nearMin, &falseHits); ok {
			return hit, blockmatch.ProbeHit
		}
		if falseHits >= 4 {
			return byteBlock{}, blockmatch.ProbeRepeated
		}
		rLo = max(rLo, nearR-byteNeedleLen+1)
	}
	if nearL := max(lo, center-nearDist); nearL < lEnd {
		if hit, ok := p.searchRange(nearL, min(hi, lEnd+byteNeedleLen-1), nearMin, &falseHits); ok {
			return hit, blockmatch.ProbeHit
		}
		if falseHits >= 4 {
			return byteBlock{}, blockmatch.ProbeRepeated
		}
		lEnd = nearL
	}
	if rLo+byteNeedleLen <= hi {
		if hit, ok := p.searchRange(rLo, hi, outerMin, &falseHits); ok {
			return hit, blockmatch.ProbeHit
		}
		if falseHits >= 4 {
			return byteBlock{}, blockmatch.ProbeRepeated
		}
	}
	if lo < lEnd {
		if hit, ok := p.searchRange(lo, min(hi, lEnd+byteNeedleLen-1), outerMin, &falseHits); ok {
			return hit, blockmatch.ProbeHit
		}
	}
	if falseHits >= 2 {
		return byteBlock{}, blockmatch.ProbeRepeated
	}
	const smallMatchMin = 256
	if p.maxRawLen >= smallMatchMin {
		return byteBlock{}, blockmatch.ProbeLocalMatch
	}
	return byteBlock{}, blockmatch.ProbeMiss
}

// searchRing searches p.ys outward from y across [y-maxDist, y-minDist] and
// [y+minDist, y+maxDist] for a block matching p.xs[p.x : p.x+byteNeedleLen].
func (p *byteProbe) searchRing(y, minDist, maxDist int) (byteBlock, blockmatch.ProbeStatus) {
	if minDist > maxDist {
		return byteBlock{}, blockmatch.ProbeMiss
	}
	rFalse := 0
	// Start byteNeedleLen before y+minDist to cover needle starts near the right
	// edge that searchWindow could not reach within [center-maxDist, center+maxDist).
	if hit, ok := p.searchRange(y+minDist-byteNeedleLen, y+maxDist, byteMinBlock, &rFalse); ok {
		return hit, blockmatch.ProbeHit
	}
	lo := max(p.b.Y0, y-maxDist)
	lEnd := min(p.b.Y1-byteNeedleLen+1, y-minDist+1)
	if lEnd <= lo {
		return byteBlock{}, blockmatch.ProbeMiss
	}
	lFalse := 0
	if mid := max(lo, y-minDist-4096); mid < lEnd {
		if hit, ok := p.searchRange(mid, lEnd+byteNeedleLen-1, byteMinBlock, &lFalse); ok {
			return hit, blockmatch.ProbeHit
		}
		lEnd = mid
	}
	if lo < lEnd {
		if hit, ok := p.searchRange(lo, lEnd+byteNeedleLen-1, byteMinBlock, &lFalse); ok {
			return hit, blockmatch.ProbeHit
		}
	}
	return byteBlock{}, blockmatch.ProbeMiss
}

// findInteriorBlocks finds non-crossing identical line-aligned byte blocks
// inside b, returning the blocks and their total byte count.
func findInteriorBlocks(dst []byteBlock, xs, ys string, b block.Block) ([]byteBlock, int) {
	if b.X1-b.X0 < byteBlockMinInput || b.Y1-b.Y0 < byteBlockMinInput {
		return nil, 0
	}
	// Bail out on single-line inputs (such as large minified or hex-array files)
	// where no line-aligned interior block can exist.
	const nlProbe = 65536
	if strings.IndexByte(xs[b.X0:min(b.X1, b.X0+nlProbe)], '\n') < 0 {
		mid := b.X0 + (b.X1-b.X0)/2
		if strings.IndexByte(xs[mid:min(b.X1, mid+nlProbe)], '\n') < 0 {
			return nil, 0
		}
	}

	matched := dst[:0]
	var lastLines int
	m := b.Y1 - b.Y0
	minNM := min(b.X1-b.X0, m)
	cfg := blockmatch.ScanConfig{
		Scale:        byteScale,
		NeedleLen:    byteNeedleLen,
		MaxHitMisses: 6,
		BaseBudget:   minNM / 2,
		HitBudget:    m,
		Pick:         func(pos, x1 int) int { return pickNeedle(xs, pos, x1) },
		Search: func(eff block.Block, px, cy, minDist, maxDist int) (block.Block, blockmatch.ProbeStatus) {
			p := byteProbe{xs: xs, ys: ys, b: eff, x: px}
			var hit byteBlock
			var status blockmatch.ProbeStatus
			if minDist == 0 {
				hit, status = p.searchWindow(cy, maxDist)
			} else {
				hit, status = p.searchRing(cy, minDist, maxDist)
			}
			lastLines = hit.lines
			return hit.Block, status
		},
	}
	for hit := range blockmatch.Scan(b, cfg) {
		matched = append(matched, byteBlock{Block: hit, lines: lastLines})
	}

	if len(matched) == 0 {
		return nil, 0
	}
	skipBytes := 0
	for _, mb := range matched {
		skipBytes += mb.X1 - mb.X0
	}
	return matched, skipBytes
}
