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

package impls

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/aymanbagabas/go-udiff"
	godebug "github.com/kylelemons/godebug/diff"
	mb0 "github.com/mb0/diff"
	gointernal "github.com/rogpeppe/go-internal/diff"
	"github.com/sergi/go-diff/diffmatchpatch"
	"znkr.io/diff"
	"znkr.io/diff/textdiff"
)

// Variant describes one benchmarkable diff implementation.
type Variant struct {
	Name    string
	Tags    []string
	MaxSize int
	Run     func(old, new string, samples []time.Duration) (n int, edits int)
}

// AllVariants returns all Go and (when built with -tags ffi) C/Rust variants.
func AllVariants() []Variant {
	variants := []Variant{
		{
			Name: "znkr",
			Tags: []string{"default", "znkr"},
			Run:  benchmarkZnkr(),
		},
		{
			Name: "znkr-indent",
			Tags: []string{"default", "znkr"},
			Run:  benchmarkZnkr(textdiff.IndentHeuristic()),
		},
		{
			Name: "znkr-minimal",
			Tags: []string{"default", "znkr"},
			Run:  benchmarkZnkr(diff.Minimal()),
		},
		{
			Name: "go-internal",
			Tags: []string{"default"},
			Run:  benchmarkGoInternal(),
		},
		{
			Name:    "diffmatchpatch",
			MaxSize: 64 << 10,
			Run:     benchmarkDMP(),
		},
		{
			Name:    "godebug",
			MaxSize: 64 << 10,
			Run:     benchmarkGodebug(),
		},
		{
			Name:    "mb0",
			MaxSize: 64 << 10,
			Run:     benchmarkMb0(),
		},
		{
			Name: "udiff",
			Tags: []string{"default"},
			Run:  benchmarkUdiff(),
		},
	}
	variants = append(variants, ffiVariants()...)
	return variants
}

// SelectVariants returns the variants matching any name or tag in tags
// ("default", "znkr"), or all variants when tags is empty or contains "all".
func SelectVariants(tags []string) ([]Variant, error) {
	if len(tags) == 0 || slices.Contains(tags, "all") {
		return AllVariants(), nil
	}

	matched := make(map[string]bool, len(tags))
	for _, t := range tags {
		matched[t] = false
	}

	var out []Variant
	for _, v := range AllVariants() {
		keep := false
		if _, ok := matched[v.Name]; ok {
			matched[v.Name] = true
			keep = true
		}
		for _, tag := range v.Tags {
			if _, ok := matched[tag]; ok {
				matched[tag] = true
				keep = true
			}
		}
		if keep {
			out = append(out, v)
		}
	}

	for _, t := range tags {
		if !matched[t] {
			return nil, fmt.Errorf("unknown variant %q", t)
		}
	}
	return out, nil
}

// Result holds the timing and edit count of one variant on one file.
type Result struct {
	Duration time.Duration
	Edits    int
	Skipped  bool
	Err      error
}

// MeasureFile runs each variant in shuffled order with 1 warmup call followed
// by a fixed number of timed calls (5 for <=64 KiB, 3 for >64 KiB) and returns
// a Result per variant with its median duration and edit count. Variants
// exceeding MaxSize set Skipped; variants failing all draws set Err.
func MeasureFile(variants []Variant, rng *rand.Rand, old, new string) []Result {
	totalLen := len(old) + len(new)
	results := make([]Result, len(variants))
	var orderBuf [32]int
	var order []int
	if len(variants) <= len(orderBuf) {
		order = orderBuf[:len(variants)]
	} else {
		order = make([]int, len(variants))
	}
	for i := range order {
		order[i] = i
	}
	if rng != nil {
		rng.Shuffle(len(order), func(a, b int) {
			order[a], order[b] = order[b], order[a]
		})
	}

	draws := 5
	if totalLen > 64<<10 {
		draws = 3
	}
	var samples [5]time.Duration
	for _, i := range order {
		v := variants[i]
		if v.MaxSize > 0 && totalLen > v.MaxSize {
			results[i] = Result{Skipped: true}
			continue
		}
		n, ed := v.Run(old, new, samples[:draws])
		if n > 0 {
			slices.Sort(samples[:n])
			var median time.Duration
			if n%2 == 0 {
				median = (samples[n/2-1] + samples[n/2]) / 2
			} else {
				median = samples[n/2]
			}
			results[i] = Result{Duration: median, Edits: ed}
		} else {
			results[i] = Result{Err: fmt.Errorf("variant %s failed on all %d draws (size=%d)", v.Name, draws, totalLen)}
		}
	}
	return results
}

func runDraws(samples []time.Duration, fn func() time.Duration) int {
	if len(samples) == 0 {
		return 0
	}
	_ = fn()
	n := 0
	for range len(samples) {
		d := fn()
		if d < 0 {
			continue
		}
		samples[n] = d
		n++
	}
	return n
}

// benchmarkZnkr returns an eval runner for textdiff.AppendUnified with opts,
// reusing a per-file output buffer across warmup and timed draws.
func benchmarkZnkr(opts ...textdiff.Option) func(old, new string, samples []time.Duration) (int, int) {
	return func(old, new string, samples []time.Duration) (int, int) {
		var buf []byte
		n := runDraws(samples, func() time.Duration {
			buf = buf[:0]
			t0 := time.Now()
			buf = textdiff.AppendUnified(buf, old, new, opts...)
			return time.Since(t0)
		})
		return n, countUnifiedEditsBytes(buf)
	}
}

func benchmarkGoInternal() func(old, new string, samples []time.Duration) (int, int) {
	return func(old, new string, samples []time.Duration) (int, int) {
		oldBytes, newBytes := []byte(old), []byte(new)
		var u []byte
		n := runDraws(samples, func() time.Duration {
			t0 := time.Now()
			u = gointernal.Diff("x", oldBytes, "y", newBytes)
			return time.Since(t0)
		})
		return n, countUnifiedEditsBytes(u)
	}
}

func benchmarkDMP() func(old, new string, samples []time.Duration) (int, int) {
	return func(old, new string, samples []time.Duration) (int, int) {
		var buf []byte
		n := runDraws(samples, func() time.Duration {
			buf = buf[:0]
			t0 := time.Now()
			buf = appendDMP(buf, old, new)
			return time.Since(t0)
		})
		return n, countUnifiedEditsBytes(buf)
	}
}

func benchmarkGodebug() func(old, new string, samples []time.Duration) (int, int) {
	return func(old, new string, samples []time.Duration) (int, int) {
		var u string
		n := runDraws(samples, func() time.Duration {
			t0 := time.Now()
			u = godebug.Diff(old, new)
			return time.Since(t0)
		})
		return n, countRawEdits(u)
	}
}

func benchmarkMb0() func(old, new string, samples []time.Duration) (int, int) {
	return func(old, new string, samples []time.Duration) (int, int) {
		oldBytes, newBytes := []byte(old), []byte(new)
		var buf []byte
		n := runDraws(samples, func() time.Duration {
			buf = buf[:0]
			t0 := time.Now()
			buf = appendMb0(buf, oldBytes, newBytes)
			return time.Since(t0)
		})
		return n, countUnifiedEditsBytes(buf)
	}
}

func benchmarkUdiff() func(old, new string, samples []time.Duration) (int, int) {
	return func(old, new string, samples []time.Duration) (int, int) {
		var u string
		n := runDraws(samples, func() time.Duration {
			t0 := time.Now()
			u = udiff.Unified("x", "y", old, new)
			return time.Since(t0)
		})
		return n, countUnifiedEdits(u)
	}
}

func countUnifiedEditsBytes(u []byte) int {
	return countUnifiedEdits(unsafe.String(unsafe.SliceData(u), len(u)))
}

func countUnifiedEdits(u string) int {
	edits := 0
	inHunk := false
	for line := range strings.Lines(u) {
		if strings.HasPrefix(line, "@@") {
			inHunk = true
		} else if inHunk && len(line) > 0 && (line[0] == '+' || line[0] == '-') {
			edits++
		}
	}
	return edits
}

func countRawEdits(u string) int {
	edits := 0
	for line := range strings.Lines(u) {
		if len(line) > 0 && (line[0] == '+' || line[0] == '-') {
			edits++
		}
	}
	return edits
}

func appendDMP(dst []byte, x, y string) []byte {
	dmp := diffmatchpatch.New()
	rx, ry, lineArray := dmp.DiffLinesToRunes(x, y)
	diffs := dmp.DiffMainRunes(rx, ry, false)
	diffs = dmp.DiffCharsToLines(diffs, lineArray)

	counts := make([]int, len(diffs))
	hasChange := false
	for i, d := range diffs {
		counts[i] = countLinesStr(d.Text)
		if d.Type != diffmatchpatch.DiffEqual && counts[i] > 0 {
			hasChange = true
		}
	}
	if !hasChange {
		return dst
	}

	aPos := make([]int, len(diffs)+1)
	bPos := make([]int, len(diffs)+1)
	for k, d := range diffs {
		aPos[k+1], bPos[k+1] = aPos[k], bPos[k]
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			aPos[k+1] += counts[k]
			bPos[k+1] += counts[k]
		case diffmatchpatch.DiffDelete:
			aPos[k+1] += counts[k]
		case diffmatchpatch.DiffInsert:
			bPos[k+1] += counts[k]
		}
	}

	dst = append(dst, "--- x\n+++ y\n"...)
	const ctx = 3
	for i := 0; i < len(diffs); {
		for i < len(diffs) && (diffs[i].Type == diffmatchpatch.DiffEqual || counts[i] == 0) {
			i++
		}
		if i == len(diffs) {
			break
		}
		j := i + 1
		for j < len(diffs) {
			if diffs[j].Type != diffmatchpatch.DiffEqual {
				j++
				continue
			}
			eqEnd, eqLines := j, 0
			for eqEnd < len(diffs) && diffs[eqEnd].Type == diffmatchpatch.DiffEqual {
				eqLines += counts[eqEnd]
				eqEnd++
			}
			if eqEnd == len(diffs) || eqLines > 2*ctx {
				break
			}
			j = eqEnd
		}
		lead := 0
		if i > 0 && diffs[i-1].Type == diffmatchpatch.DiffEqual {
			lead = min(ctx, counts[i-1])
		}
		trail := 0
		if j < len(diffs) && diffs[j].Type == diffmatchpatch.DiffEqual {
			trail = min(ctx, counts[j])
		}
		a0, b0 := aPos[i]-lead, bPos[i]-lead
		a1, b1 := aPos[j]+trail, bPos[j]+trail
		aLen, bLen := a1-a0, b1-b0
		aStart, bStart := a0+1, b0+1
		if aLen == 0 {
			aStart = a0
		}
		if bLen == 0 {
			bStart = b0
		}
		dst = appendHunkHeader(dst, aStart, aLen, bStart, bLen)
		if lead > 0 {
			dst = appendTailLinesStr(dst, ' ', diffs[i-1].Text, counts[i-1]-lead)
		}
		for _, d := range diffs[i:j] {
			var prefix byte
			switch d.Type {
			case diffmatchpatch.DiffInsert:
				prefix = '+'
			case diffmatchpatch.DiffDelete:
				prefix = '-'
			case diffmatchpatch.DiffEqual:
				prefix = ' '
			}
			dst = appendLinesStr(dst, prefix, d.Text, -1)
		}
		if trail > 0 {
			dst = appendLinesStr(dst, ' ', diffs[j].Text, trail)
		}
		i = j
	}
	return dst
}

func appendMb0(dst []byte, x, y []byte) []byte {
	d := mb0lines{
		x: bytes.SplitAfter(x, []byte("\n")),
		y: bytes.SplitAfter(y, []byte("\n")),
	}
	if len(d.x) > 0 && len(d.x[len(d.x)-1]) == 0 {
		d.x = d.x[:len(d.x)-1]
	}
	if len(d.y) > 0 && len(d.y[len(d.y)-1]) == 0 {
		d.y = d.y[:len(d.y)-1]
	}
	changes := mb0.Diff(len(d.x), len(d.y), d)
	if len(changes) == 0 {
		return dst
	}

	dst = append(dst, "--- x\n+++ y\n"...)
	const ctx = 3
	for i := 0; i < len(changes); {
		j := i + 1
		for j < len(changes) && changes[j].A-(changes[j-1].A+changes[j-1].Del) <= 2*ctx {
			j++
		}
		a0 := max(0, changes[i].A-ctx)
		b0 := max(0, changes[i].B-ctx)
		last := changes[j-1]
		a1 := min(len(d.x), last.A+last.Del+ctx)
		b1 := min(len(d.y), last.B+last.Ins+ctx)

		aLen, bLen := a1-a0, b1-b0
		aStart, bStart := a0+1, b0+1
		if aLen == 0 {
			aStart = a0
		}
		if bLen == 0 {
			bStart = b0
		}
		dst = appendHunkHeader(dst, aStart, aLen, bStart, bLen)

		a := a0
		for _, ch := range changes[i:j] {
			for a < ch.A {
				dst = appendLineBytes(dst, ' ', d.x[a])
				a++
			}
			for k := range ch.Del {
				dst = appendLineBytes(dst, '-', d.x[ch.A+k])
				a++
			}
			for k := range ch.Ins {
				dst = appendLineBytes(dst, '+', d.y[ch.B+k])
			}
		}
		for a < a1 {
			dst = appendLineBytes(dst, ' ', d.x[a])
			a++
		}
		i = j
	}
	return dst
}

func appendLineBytes(dst []byte, prefix byte, line []byte) []byte {
	dst = append(dst, prefix)
	dst = append(dst, line...)
	if len(line) == 0 || line[len(line)-1] != '\n' {
		dst = append(dst, "\n\\ No newline at end of file\n"...)
	}
	return dst
}

func appendHunkHeader(dst []byte, aStart, aLen, bStart, bLen int) []byte {
	dst = append(dst, "@@ -"...)
	dst = strconv.AppendInt(dst, int64(aStart), 10)
	if aLen != 1 {
		dst = append(dst, ',')
		dst = strconv.AppendInt(dst, int64(aLen), 10)
	}
	dst = append(dst, " +"...)
	dst = strconv.AppendInt(dst, int64(bStart), 10)
	if bLen != 1 {
		dst = append(dst, ',')
		dst = strconv.AppendInt(dst, int64(bLen), 10)
	}
	return append(dst, " @@\n"...)
}

// appendLinesStr appends up to limit lines from s (all lines if limit < 0),
// each prefixed with prefix.
func appendLinesStr(dst []byte, prefix byte, s string, limit int) []byte {
	for line := range strings.Lines(s) {
		if limit == 0 {
			break
		}
		dst = append(dst, prefix)
		dst = append(dst, line...)
		if len(line) == 0 || line[len(line)-1] != '\n' {
			dst = append(dst, "\n\\ No newline at end of file\n"...)
		}
		if limit > 0 {
			limit--
		}
	}
	return dst
}

func appendTailLinesStr(dst []byte, prefix byte, s string, skip int) []byte {
	off := 0
	for range skip {
		i := strings.IndexByte(s[off:], '\n')
		if i < 0 {
			return dst
		}
		off += i + 1
	}
	return appendLinesStr(dst, prefix, s[off:], -1)
}

func countLinesStr(s string) int {
	n := strings.Count(s, "\n")
	if len(s) > 0 && s[len(s)-1] != '\n' {
		n++
	}
	return n
}

type mb0lines struct {
	x [][]byte
	y [][]byte
}

func (d mb0lines) Equal(i, j int) bool { return bytes.Equal(d.x[i], d.y[j]) }
