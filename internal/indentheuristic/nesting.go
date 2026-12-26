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
	"sync"

	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/mem"
)

const (
	// maxLineScan caps per-line byte scanning so pathological minified lines
	// stay strictly O(1).
	maxLineScan = 512
)

// Nesting holds per-boundary straddle counts and per-line opener/closer flags
// produced by the unified O(W) structural stack matcher.
type Nesting struct {
	DelimStraddle   []int32
	IndentStraddle  []int32
	IsOpener        []bool
	IsExplicitClose []bool
	Spans           [][2]int // populated only when recordSpans is true
}

// lineMeta holds minimal per-line indent and trimmed slice (24 bytes) kept
// during a slider window pass. Richer Case-C lexical properties are computed
// lazily only for lines that actually reach Case C in Pass 2.
type lineMeta struct {
	trim   mem.UnsafeString
	indent int16 // -1 if blank
}

// delimLUT marks bytes that can participate in Pass-1 structural delimiters
// ({ } ( ) [ ] / * < % -). All other bytes (~95% of source code) skip in a
// single table load without entering the switch.
var delimLUT = [256]uint8{
	'{': 1,
	'}': 1,
	'(': 1,
	')': 1,
	'[': 1,
	']': 1,
	'/': 1,
	'*': 1,
	'<': 1,
	'%': 1,
	'-': 1,
}

// sliderScratch holds pooled scratch buffers reused across all ambiguous
// sliders in an Apply call, avoiding both heap allocations and large stack
// zeroing on every slider.
type sliderScratch struct {
	meta            []lineMeta
	prevNB          []int32
	nextInd         []int16
	dDiff           []int32
	iDiff           []int32
	delimOpened     []bool
	minDelimClosed  []int32
	delimStraddle   []int32
	indentStraddle  []int32
	isOpener        []bool
	isExplicitClose []bool
	topMeas         []splitMeasure
	botMeas         []splitMeasure
	cDel            []int32
	cInd            []int32
	brStacks        [3][]brOpen
	tagStack        []tagOpen
	puncStack       []puncOpen
	fenceStack      []fenceEntry
	indStack        []brOpen
}

var scratchPool = sync.Pool{
	New: func() any { return new(sliderScratch) },
}

func (sc *sliderScratch) ensureWin(n int) {
	if cap(sc.meta) < n {
		c := max(n, 128)
		sc.meta = make([]lineMeta, n, c)
		sc.prevNB = make([]int32, n, c)
		sc.nextInd = make([]int16, n, c)
		sc.dDiff = make([]int32, n+2, c+2)
		sc.iDiff = make([]int32, n+2, c+2)
		sc.delimOpened = make([]bool, n, c)
		sc.minDelimClosed = make([]int32, n, c)
		sc.delimStraddle = make([]int32, n+1, c+1)
		sc.indentStraddle = make([]int32, n+1, c+1)
		sc.isOpener = make([]bool, n, c)
		sc.isExplicitClose = make([]bool, n, c)
	} else {
		sc.meta = sc.meta[:n]
		sc.prevNB = sc.prevNB[:n]
		sc.nextInd = sc.nextInd[:n]
		sc.dDiff = sc.dDiff[:n+2]
		sc.iDiff = sc.iDiff[:n+2]
		sc.delimOpened = sc.delimOpened[:n]
		sc.minDelimClosed = sc.minDelimClosed[:n]
		sc.delimStraddle = sc.delimStraddle[:n+1]
		sc.indentStraddle = sc.indentStraddle[:n+1]
		sc.isOpener = sc.isOpener[:n]
		sc.isExplicitClose = sc.isExplicitClose[:n]
		clear(sc.dDiff)
		clear(sc.iDiff)
		clear(sc.delimOpened)
		clear(sc.isOpener)
		clear(sc.isExplicitClose)
	}
}

func (sc *sliderScratch) ensureCands(nCand int) {
	if cap(sc.topMeas) < nCand {
		c := max(nCand, 32)
		sc.topMeas = make([]splitMeasure, nCand, c)
		sc.botMeas = make([]splitMeasure, nCand, c)
		sc.cDel = make([]int32, nCand, c)
		sc.cInd = make([]int32, nCand, c)
	} else {
		sc.topMeas = sc.topMeas[:nCand]
		sc.botMeas = sc.botMeas[:nCand]
		sc.cDel = sc.cDel[:nCand]
		sc.cInd = sc.cInd[:nCand]
	}
}

func isAlnumByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func fnv1aLower(s mem.UnsafeString) uint64 {
	var h uint64 = 14695981039346656037
	for i := range len(s) {
		h ^= uint64(lowerByte(s[i]))
		h *= 1099511628211
	}
	if h == 0 {
		h = 1
	}
	return h
}

func fnv1aExact(s mem.UnsafeString) uint64 {
	var h uint64 = 14695981039346656037
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	if h == 0 {
		h = 1
	}
	return h
}

func trimSpaceUnsafe(s mem.UnsafeString) mem.UnsafeString {
	lo, hi := 0, len(s)
	for lo < hi && (s[lo] == ' ' || s[lo] == '\t' || s[lo] == '\r' || s[lo] == '\n' || s[lo] == '\f' || s[lo] == '\v') {
		lo++
	}
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t' || s[hi-1] == '\r' || s[hi-1] == '\n' || s[hi-1] == '\f' || s[hi-1] == '\v') {
		hi--
	}
	return s[lo:hi]
}

func isPunctOnlyClose(tr mem.UnsafeString) bool {
	if len(tr) == 0 {
		return false
	}
	hasClose := false
	for i := range len(tr) {
		switch tr[i] {
		case '}', ')', ']':
			hasClose = true
		case ',', ';', ' ', '\t':
		default:
			return false
		}
	}
	return hasClose
}

// trimIndentLine computes indentation and right-trimmed slice in one tight
// pass without touching the middle bytes of the line.
func trimIndentLine(raw mem.UnsafeString) lineMeta {
	if len(raw) > maxLineScan {
		raw = raw[:maxLineScan]
	}
	ind := 0
	first := -1
	for j := range len(raw) {
		switch raw[j] {
		case ' ':
			ind++
		case '\t':
			ind += 8 - ind%8
		case '\n', '\r', '\f', '\v':
		default:
			first = j
			goto gotFirst
		}
		if ind >= maxIndent {
			ind = maxIndent
		}
	}
gotFirst:
	if first < 0 {
		return lineMeta{indent: -1}
	}
	hi := len(raw)
	for hi > first && (raw[hi-1] == ' ' || raw[hi-1] == '\t' || raw[hi-1] == '\r' || raw[hi-1] == '\n' || raw[hi-1] == '\f' || raw[hi-1] == '\v') {
		hi--
	}
	if hi == first {
		return lineMeta{indent: -1}
	}
	return lineMeta{trim: raw[first:hi], indent: int16(ind)}
}

func firstWordBounds(tr mem.UnsafeString) (ws, we int, single bool) {
	k := 0
	if len(tr) > 0 && !isAlnumByte(tr[0]) {
		k = 1
		for k < len(tr) && (tr[k] == ' ' || tr[k] == '\t') {
			k++
		}
	}
	if k < len(tr) && ((tr[k] >= 'a' && tr[k] <= 'z') || (tr[k] >= 'A' && tr[k] <= 'Z')) {
		ws = k
		for k < len(tr) && isAlnumByte(tr[k]) {
			k++
		}
		we = k
		if we-ws <= 12 {
			rest := trimSpaceUnsafe(tr[we:])
			if len(rest) == 0 || rest == ";" || rest == "," || rest == "." {
				single = true
			}
		}
	}
	return ws, we, single
}

func isWordReversalLower(a, b mem.UnsafeString) bool {
	if len(a) < 2 || len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lowerByte(a[i]) != lowerByte(b[len(b)-1-i]) {
			return false
		}
	}
	return true
}

func wordHasPrefixOrSuffixLower(b, a mem.UnsafeString) bool {
	if len(a) < 2 || len(b) <= len(a) {
		return false
	}
	pref := true
	for i := range len(a) {
		if lowerByte(b[i]) != lowerByte(a[i]) {
			pref = false
			break
		}
	}
	if pref {
		return true
	}
	off := len(b) - len(a)
	for i := range len(a) {
		if lowerByte(b[off+i]) != lowerByte(a[i]) {
			return false
		}
	}
	return true
}

// extractCaseCQuantized lazily computes the 11 quantized (FeatureScale=200)
// Case-C features only when Pass 2 actually reaches Case C.
func extractCaseCQuantized(
	meta []lineMeta,
	prevNB []int32,
	nextInd []int16,
	a, b int,
	qf *[NumCloserFeatures]int32,
) {
	*qf = [NumCloserFeatures]int32{}
	ta, tb := meta[a].trim, meta[b].trim
	if len(ta) == 0 || len(tb) == 0 {
		return
	}

	wsA, weA, _ := firstWordBounds(ta)
	wsB, weB, singleB := firstWordBounds(tb)

	shortPuncB := len(tb) <= 4
	hasOpCallB := false
	for j := range len(tb) {
		c := tb[j]
		if shortPuncB && isAlnumByte(c) {
			shortPuncB = false
		}
		switch c {
		case '=', '(', '[', '.', '"', '\'':
			hasOpCallB = true
		case '-':
			if j+1 < len(tb) && tb[j+1] == '>' {
				hasOpCallB = true
			}
		}
	}

	if shortPuncB {
		qf[0] = FeatureScale
	}
	if singleB {
		qf[1] = FeatureScale
	}
	qf[2] = int32((min(len(tb), 32)*FeatureScale + 16) / 32)
	if hasOpCallB {
		qf[3] = FeatureScale
	}
	lastA := ta[len(ta)-1]
	if lastA == ':' {
		qf[4] = FeatureScale
	} else if isAlnumByte(lastA) {
		qf[5] = FeatureScale
	}
	if weA > wsA && weB > wsB {
		wa := ta[wsA:weA]
		wb := tb[wsB:weB]
		if isWordReversalLower(wa, wb) || wordHasPrefixOrSuffixLower(wb, wa) {
			qf[6] = FeatureScale
		}
	}
	firstA, firstB := ta[0], tb[0]
	if !isAlnumByte(firstA) && firstA == firstB &&
		firstA != '{' && firstA != '}' && firstA != '(' && firstA != ')' {
		qf[7] = FeatureScale
	}
	if b+1 >= len(meta) || meta[b+1].indent < 0 {
		qf[8] = FeatureScale
	}
	if nextInd[b] >= 0 && nextInd[b] < meta[b].indent {
		qf[9] = FeatureScale
	}
	// Exact local dedent consistency without hashing or hash tables: length
	// check rejects >95% of lines in a single integer compare.
	tot, dc := 0, 0
	for k := range len(meta) {
		if len(meta[k].trim) == len(tb) && meta[k].trim == tb {
			tot++
			if p := prevNB[k]; p >= 0 && meta[p].indent > meta[k].indent {
				dc++
			}
		}
	}
	if tot >= 2 {
		qf[10] = int32((dc*FeatureScale + tot/2) / tot)
	}
}

type brOpen struct {
	line   int32
	indent int16
}

type tagOpen struct {
	line   int32
	indent int16
	tagH   uint64
}

type puncOpen struct {
	line int32
	code uint8
}

type fenceEntry struct {
	key    uint64
	line   int32
	indent int16
}

// nextDelimByte scans tr[j:] using a 4-byte unrolled LUT check (zero bounds
// checks, zero spills) and returns the index of the next byte with delimLUT[c]
// != 0, or len(tr) if none.
func nextDelimByte(tr mem.UnsafeString, j int) int {
	n := len(tr)
	for ; j+3 < n; j += 4 {
		b3 := tr[j+3]
		if (delimLUT[tr[j]] | delimLUT[tr[j+1]] | delimLUT[tr[j+2]] | delimLUT[b3]) != 0 {
			break
		}
	}
	for ; j < n; j++ {
		if delimLUT[tr[j]] != 0 {
			return j
		}
	}
	return n
}

//go:noinline
func parseAngleDelim(tr mem.UnsafeString, j int, openMir *uint8, openTagH, closeTagH, fenceH *uint64) {
	if j+1 >= len(tr) {
		return
	}
	next := tr[j+1]
	switch next {
	case '%':
		*openMir |= 1 << 3
	case '!':
		if j+3 < len(tr) && tr[j+2] == '-' && tr[j+3] == '-' {
			*openMir |= 1 << 5
		}
	case '/':
		if *closeTagH == 0 {
			k := j + 2
			for k < len(tr) && (isAlnumByte(tr[k]) || tr[k] == '-' || tr[k] == ':') {
				k++
			}
			if k > j+2 && k < len(tr) && (tr[k] == '>' || tr[k] == ' ' || tr[k] == '\t') {
				*closeTagH = fnv1aLower(tr[j+2 : k])
			}
		}
	case '<':
		if *fenceH == 0 {
			k := j + 2
			for k < len(tr) && (tr[k] == '-' || tr[k] == '~' || tr[k] == '\'' || tr[k] == '"' || tr[k] == ' ') {
				k++
			}
			st := k
			allUp := true
			for k < len(tr) && isAlnumByte(tr[k]) {
				if tr[k] >= 'a' && tr[k] <= 'z' {
					allUp = false
				}
				k++
			}
			if allUp && k-st >= 2 && k-st <= 16 {
				*fenceH = fnv1aExact(tr[st:k]) | (1 << 63)
			}
		}
	default:
		if *openTagH == 0 && ((next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z')) {
			prevOK := j == 0 || (!isAlnumByte(tr[j-1]) && tr[j-1] != ')' && tr[j-1] != ']')
			if prevOK {
				k := j + 1
				for k < len(tr) && (isAlnumByte(tr[k]) || tr[k] == '-' || tr[k] == ':') {
					k++
				}
				if k > j+1 && k < len(tr) && (tr[k] == '>' || tr[k] == ' ' || tr[k] == '\t') {
					hasGT := false
					selfOrClosed := false
					for q := k; q < len(tr); q++ {
						if tr[q] == '>' {
							hasGT = true
							if q > 0 && tr[q-1] == '/' {
								selfOrClosed = true
							}
						} else if tr[q] == '<' && q+1 < len(tr) && tr[q+1] == '/' {
							selfOrClosed = true
						}
					}
					if hasGT && !selfOrClosed {
						*openTagH = fnv1aLower(tr[j+1 : k])
					}
				}
			}
		}
	}
}

// runPass1Fused scans meta[0:n] in a single LUT-accelerated byte pass per line
// for self-healing ASCII brackets, 2-byte punctuation mirrors, strict markup
// tags, quote/backtick fences, and ALL-CAPS heredocs.
func runPass1Fused(
	meta []lineMeta,
	sc *sliderScratch,
	dDiff []int32,
	delimOpened []bool,
	minDelimClosed []int32,
	isOpener []bool,
	isExplicitClose []bool,
	recordSpans bool,
	spans *[][2]int,
) {
	n := len(meta)
	addDelim := func(a, b int) {
		if a < 0 || b <= a || b >= n {
			return
		}
		if dDiff != nil {
			dDiff[a+1]++
			dDiff[b+1]--
		}
		delimOpened[a] = true
		if int32(a) < minDelimClosed[b] {
			minDelimClosed[b] = int32(a)
		}
		if isOpener != nil {
			isOpener[a] = true
		}
		if isExplicitClose != nil {
			isExplicitClose[b] = true
		}
		if recordSpans && spans != nil {
			*spans = append(*spans, [2]int{a, b})
		}
	}

	brStacks := &sc.brStacks
	brStacks[0] = brStacks[0][:0]
	brStacks[1] = brStacks[1][:0]
	brStacks[2] = brStacks[2][:0]
	tagStack := sc.tagStack[:0]
	puncStack := sc.puncStack[:0]
	fenceStack := sc.fenceStack[:0]

	for i := range n {
		ind := meta[i].indent
		if ind < 0 {
			continue
		}
		tr := meta[i].trim

		// Self-heal orphaned symmetric fences when indentation dips shallower.
		if len(fenceStack) > 0 {
			for k := len(fenceStack) - 1; k >= 0; k-- {
				if (fenceStack[k].key&(1<<63)) == 0 && ind < fenceStack[k].indent {
					fenceStack = append(fenceStack[:k], fenceStack[k+1:]...)
				}
			}
		}

		// Single LUT-accelerated pass over tr.
		var openMir, closeMir uint8
		var openTagH, closeTagH, fenceH uint64
		nTr := len(tr)
		for j := nextDelimByte(tr, 0); j < nTr; j = nextDelimByte(tr, j+1) {
			c := tr[j]
			kind := -1
			isOpen := false
			switch c {
			case '{':
				if j+1 < nTr && tr[j+1] == '-' {
					openMir |= 1 << 2
				} else if j+1 < nTr && tr[j+1] == '%' {
					openMir |= 1 << 4
				} else {
					kind, isOpen = 0, true
				}
			case '}':
				if j > 0 && tr[j-1] == '-' {
					closeMir |= 1 << 2
				} else if j > 0 && tr[j-1] == '%' {
					closeMir |= 1 << 4
				} else {
					kind, isOpen = 0, false
				}
			case '(':
				if j+1 < nTr && tr[j+1] == '*' {
					openMir |= 1 << 1
				} else {
					kind, isOpen = 1, true
				}
			case ')':
				if j > 0 && tr[j-1] == '*' {
					closeMir |= 1 << 1
				} else {
					kind, isOpen = 1, false
				}
			case '[':
				kind, isOpen = 2, true
			case ']':
				kind, isOpen = 2, false
			case '/':
				if j+1 < nTr && tr[j+1] == '*' {
					openMir |= 1 << 0
				}
			case '*':
				if j+1 < nTr && tr[j+1] == '/' {
					closeMir |= 1 << 0
				}
			case '%':
				if j+1 < nTr && tr[j+1] == '>' {
					closeMir |= 1 << 3
				}
			case '-':
				if j+2 < nTr && tr[j+1] == '-' && tr[j+2] == '>' {
					closeMir |= 1 << 5
				}
			case '<':
				parseAngleDelim(tr, j, &openMir, &openTagH, &closeTagH, &fenceH)
			}
			if kind < 0 {
				continue
			}
			if isOpen {
				brStacks[kind] = append(brStacks[kind], brOpen{line: int32(i), indent: ind})
				continue
			}
			stk := brStacks[kind]
			if len(stk) == 0 {
				continue
			}
			matchIdx := -1
			if int(stk[len(stk)-1].line) == i {
				matchIdx = len(stk) - 1
			} else {
				lo := max(0, len(stk)-8)
				for p := len(stk) - 1; p >= lo; p-- {
					if stk[p].indent == ind {
						matchIdx = p
						break
					}
				}
				if matchIdx < 0 {
					for p := len(stk) - 1; p >= lo; p-- {
						if stk[p].indent <= ind {
							matchIdx = p
							break
						}
					}
				}
				if matchIdx < 0 && i-int(stk[len(stk)-1].line) <= 32 {
					matchIdx = len(stk) - 1
				}
			}
			if matchIdx >= 0 {
				addDelim(int(stk[matchIdx].line), i)
				brStacks[kind] = stk[:matchIdx]
			}
		}

		// Asymmetric 2-byte mirrors.
		if (openMir | closeMir) != 0 {
			for code := range uint8(6) {
				bit := uint8(1) << code
				hasO := (openMir & bit) != 0
				hasC := (closeMir & bit) != 0
				if hasO && !hasC {
					puncStack = append(puncStack, puncOpen{line: int32(i), code: code})
				} else if hasC && !hasO && len(puncStack) > 0 {
					lo := max(0, len(puncStack)-4)
					for p := len(puncStack) - 1; p >= lo; p-- {
						if puncStack[p].code == code {
							addDelim(int(puncStack[p].line), i)
							puncStack = puncStack[:p]
							break
						}
					}
				}
			}
		}

		// Strict slash-mirror markup tags.
		if openTagH != 0 {
			tagStack = append(tagStack, tagOpen{line: int32(i), indent: ind, tagH: openTagH})
		}
		if closeTagH != 0 && len(tagStack) > 0 {
			lo := max(0, len(tagStack)-8)
			for p := len(tagStack) - 1; p >= lo; p-- {
				if tagStack[p].tagH == closeTagH {
					addDelim(int(tagStack[p].line), i)
					tagStack = tagStack[:p]
					break
				}
			}
		}

		// Symmetric quote/backtick fences (`"""`, `'''`, ```` ``` ````).
		if len(tr) >= 3 && (tr[0] == '"' || tr[0] == '\'' || tr[0] == '`') && tr[0] == tr[1] && tr[1] == tr[2] {
			if len(tr) < 6 || !(tr[len(tr)-1] == tr[0] && tr[len(tr)-2] == tr[0] && tr[len(tr)-3] == tr[0]) {
				fenceH = uint64(tr[0])
			}
		}
		if fenceH != 0 {
			if (fenceH & (1 << 63)) != 0 {
				fenceStack = append(fenceStack, fenceEntry{key: fenceH, line: int32(i), indent: ind})
			} else {
				matched := -1
				for p := len(fenceStack) - 1; p >= 0; p-- {
					if fenceStack[p].key == fenceH {
						matched = p
						break
					}
				}
				if matched >= 0 {
					addDelim(int(fenceStack[matched].line), i)
					fenceStack = append(fenceStack[:matched], fenceStack[matched+1:]...)
				} else {
					fenceStack = append(fenceStack, fenceEntry{key: fenceH, line: int32(i), indent: ind})
				}
			}
		}

		// Standalone ALL-CAPS line for heredoc closer (checked only when a
		// heredoc opener is actually active on fenceStack!).
		if len(fenceStack) > 0 && len(tr) >= 2 && len(tr) <= 18 && tr[0] >= 'A' && tr[0] <= 'Z' {
			hi := len(tr)
			for hi > 0 && (tr[hi-1] == ';' || tr[hi-1] == ',') {
				hi--
			}
			if hi >= 2 && hi <= 16 {
				allUp := true
				for j := range hi {
					c := tr[j]
					if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
						allUp = false
						break
					}
				}
				if allUp {
					target := fnv1aExact(tr[:hi]) | (1 << 63)
					for p := len(fenceStack) - 1; p >= 0; p-- {
						if fenceStack[p].key == target {
							addDelim(int(fenceStack[p].line), i)
							fenceStack = append(fenceStack[:p], fenceStack[p+1:]...)
							break
						}
					}
				}
			}
		}
	}

	sc.tagStack = tagStack[:0]
	sc.puncStack = puncStack[:0]
	sc.fenceStack = fenceStack[:0]
}

// runNestingScratch executes Pass 1 + Pass 2 over sc.meta[0:n] directly into
// sc's pooled slices. Blocks that already pop strictly before sliderLo cannot
// affect straddle counts or endpoint flags at [sliderLo..n], so their Case-C
// classification is skipped (exact for all queries >= sliderLo).
func runNestingScratch(sc *sliderScratch, closer *CloserModel, sliderLo int, recordSpans bool) [][2]int {
	meta := sc.meta
	n := len(meta)
	if n < 2 {
		return nil
	}
	prevNB := sc.prevNB
	nextInd := sc.nextInd
	dDiff := sc.dDiff
	iDiff := sc.iDiff
	delimOpened := sc.delimOpened
	minDelimClosed := sc.minDelimClosed
	isOpener := sc.isOpener
	isExplicitClose := sc.isExplicitClose

	lastIdx := int32(-1)
	for i := range n {
		prevNB[i] = lastIdx
		minDelimClosed[i] = int32(n)
		if meta[i].indent >= 0 {
			lastIdx = int32(i)
		}
	}
	lastInd := int16(-1)
	for i := n - 1; i >= 0; i-- {
		nextInd[i] = lastInd
		if meta[i].indent >= 0 {
			lastInd = meta[i].indent
		}
	}

	var spans [][2]int
	runPass1Fused(meta, sc, dDiff, delimOpened, minDelimClosed, isOpener, isExplicitClose, recordSpans, &spans)

	addIndent := func(a, b int, explicitClose bool) {
		if a < 0 || b <= a || b >= n {
			return
		}
		iDiff[a+1]++
		iDiff[b+1]--
		isOpener[a] = true
		if explicitClose {
			isExplicitClose[b] = true
		}
		if recordSpans {
			spans = append(spans, [2]int{a, b})
		}
	}

	indStack := sc.indStack[:0]
	var qf [NumCloserFeatures]int32
	for i := range n {
		ind := meta[i].indent
		if ind < 0 {
			continue
		}
		for len(indStack) > 0 && indStack[len(indStack)-1].indent >= ind {
			top := indStack[len(indStack)-1]
			indStack = indStack[:len(indStack)-1]

			if i < sliderLo {
				// Block closed strictly before the slider's candidate range:
				// neither [top.line, prevNB[i]] nor [top.line, i] can straddle
				// any boundary >= sliderLo or touch any hunk endpoint >= sliderLo.
				continue
			}

			if ind < top.indent || nextInd[i] > ind || minDelimClosed[i] < top.line {
				addIndent(int(top.line), int(prevNB[i]), false)
				continue
			}

			// Case C: ind == top.indent && nextInd[i] <= ind.
			isCloser := false
			if closer != nil {
				extractCaseCQuantized(meta, prevNB, nextInd, int(top.line), i, &qf)
				if closer == &defaultCloserModel {
					isCloser = scoreDefaultCloser(&qf) > 0
				} else {
					isCloser = closer.Score(&qf) > 0
				}
			} else {
				tb := meta[i].trim
				shortPunc := len(tb) <= 4
				for j := range len(tb) {
					if isAlnumByte(tb[j]) {
						shortPunc = false
						break
					}
				}
				if shortPunc {
					isCloser = true
				} else {
					wsA, weA, _ := firstWordBounds(meta[top.line].trim)
					wsB, weB, _ := firstWordBounds(tb)
					if weA > wsA && weB > wsB {
						isCloser = isWordReversalLower(meta[top.line].trim[wsA:weA], tb[wsB:weB])
					}
				}
			}
			if isCloser {
				addIndent(int(top.line), i, true)
			} else {
				addIndent(int(top.line), int(prevNB[i]), false)
			}
		}

		if nextInd[i] > ind && !delimOpened[i] {
			indStack = append(indStack, brOpen{line: int32(i), indent: ind})
		}
	}

	lastNB := -1
	for i := n - 1; i >= 0; i-- {
		if meta[i].indent >= 0 {
			lastNB = i
			break
		}
	}
	for len(indStack) > 0 {
		top := indStack[len(indStack)-1]
		indStack = indStack[:len(indStack)-1]
		addIndent(int(top.line), lastNB, false)
	}
	sc.indStack = indStack[:0]

	var dCur, iCur int32
	delimStraddle := sc.delimStraddle
	indentStraddle := sc.indentStraddle
	for p := range n + 1 {
		dCur += dDiff[p]
		iCur += iDiff[p]
		delimStraddle[p] = dCur
		indentStraddle[p] = iCur
	}
	return spans
}

// fillMetaLines populates sc.meta[0:winLen] from l.Line(scanStart..scanStart+winLen-1).
func fillMetaLines(meta []lineMeta, l *lines.Lines, scanStart int) {
	for i := range meta {
		meta[i] = trimIndentLine(l.Line(scanStart + i))
	}
}

// MatchNestingStrings runs the unified O(W) structural stack over string lines
// (used by unit tests and the offline trainer).
func MatchNestingStrings(src []string, closer *CloserModel, recordSpans bool) Nesting {
	n := len(src)
	res := Nesting{
		DelimStraddle:   make([]int32, n+1),
		IndentStraddle:  make([]int32, n+1),
		IsOpener:        make([]bool, n),
		IsExplicitClose: make([]bool, n),
	}
	if n < 2 {
		return res
	}
	sc := scratchPool.Get().(*sliderScratch)
	defer func() {
		clear(sc.meta)
		scratchPool.Put(sc)
	}()
	sc.ensureWin(n)
	for i, s := range src {
		sc.meta[i] = trimIndentLine(mem.UnsafeString(s))
	}
	res.Spans = runNestingScratch(sc, closer, 0, recordSpans)
	copy(res.DelimStraddle, sc.delimStraddle)
	copy(res.IndentStraddle, sc.indentStraddle)
	copy(res.IsOpener, sc.isOpener)
	copy(res.IsExplicitClose, sc.isExplicitClose)
	return res
}

// HarvestCaseCSamples extracts Case-C closer-vs-sibling training features and
// labels from a parsed file's AST span endpoints using the exact same Pass-1
// filter and feature extraction used at runtime.
func HarvestCaseCSamples(src []string, astEnds map[int]map[int]bool) (feats [][NumCloserFeatures]float64, labels []float64) {
	n := len(src)
	if n < 4 {
		return nil, nil
	}
	sc := scratchPool.Get().(*sliderScratch)
	defer func() {
		clear(sc.meta)
		scratchPool.Put(sc)
	}()
	sc.ensureWin(n)
	for i, s := range src {
		sc.meta[i] = trimIndentLine(mem.UnsafeString(s))
	}
	meta := sc.meta
	prevNB := sc.prevNB
	nextInd := sc.nextInd
	minDelimClosed := sc.minDelimClosed
	delimOpened := sc.delimOpened
	lastIdx := int32(-1)
	for i := range n {
		prevNB[i] = lastIdx
		minDelimClosed[i] = int32(n)
		if meta[i].indent >= 0 {
			lastIdx = int32(i)
		}
	}
	lastInd := int16(-1)
	for i := n - 1; i >= 0; i-- {
		nextInd[i] = lastInd
		if meta[i].indent >= 0 {
			lastInd = meta[i].indent
		}
	}
	runPass1Fused(meta, sc, nil, delimOpened, minDelimClosed, nil, nil, false, nil)

	var stk []brOpen
	var qf [NumCloserFeatures]int32
	for i := range n {
		ind := meta[i].indent
		if ind < 0 {
			continue
		}
		for len(stk) > 0 && stk[len(stk)-1].indent >= ind {
			top := stk[len(stk)-1]
			stk = stk[:len(stk)-1]
			if ind != top.indent || nextInd[i] > ind || minDelimClosed[i] < top.line {
				continue
			}
			ends := astEnds[int(top.line)]
			if ends == nil {
				continue
			}
			p := int(prevNB[i])
			hasClose := ends[i]
			hasSibling := p > int(top.line) && ends[p]
			if hasClose == hasSibling {
				continue
			}
			extractCaseCQuantized(meta, prevNB, nextInd, int(top.line), i, &qf)
			var fv [NumCloserFeatures]float64
			for f := range NumCloserFeatures {
				fv[f] = float64(qf[f]) / float64(FeatureScale)
			}
			feats = append(feats, fv)
			if hasClose {
				labels = append(labels, 1.0)
			} else {
				labels = append(labels, 0.0)
			}
		}
		if nextInd[i] > ind && !delimOpened[i] {
			stk = append(stk, brOpen{line: int32(i), indent: ind})
		}
	}
	return feats, labels
}
