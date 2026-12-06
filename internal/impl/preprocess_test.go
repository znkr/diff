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
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/rvecs"
)

func TestPreprocessLinesMatchesStrings(t *testing.T) {
	cases := []struct {
		name string
		x, y string
	}{
		{
			name: "eof_no_newline_y_prefix_of_x",
			x:    "a\nb\nc\nfoo bar",
			y:    "x\nb\nc\nfoo",
		},
		{
			name: "eof_no_newline_x_prefix_of_y",
			x:    "x\nb\nc\nfoo",
			y:    "a\nb\nc\nfoo bar",
		},
		{
			name: "eof_no_newline_exact",
			x:    "a\nb\nc\nfoo",
			y:    "x\nb\nc\nfoo",
		},
		{
			name: "lockstep_mismatch_hits_elsewhere",
			x:    "p\na\nb\nc\nd\ne\nq\n",
			y:    "r\na\nb\nc\np\nq\n",
		},
		{
			name: "multiple_runs_separated_by_edits",
			x:    "h\nl1\nl2\nl3\nl4\nold\nl5\nl6\nl7\nt\n",
			y:    "h2\nl1\nl2\nl3\nl4\nnew\nl5\nl6\nl7\nt2\n",
		},
		{
			name: "lockstep_same_len_mismatch",
			x:    "p\na\nb\ncccc\nd\n",
			y:    "q\na\nb\nxxxx\nd\n",
		},
	}

	split := func(s string) []string {
		if s == "" {
			return nil
		}
		out := strings.SplitAfter(s, "\n")
		if out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		return out
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			xs, ys := split(tc.x), split(tc.y)
			xl, emptyY, _ := lines.AppendSplit(nil, tc.x, "", lines.SkipEdges)
			defer xl.Release()
			defer emptyY.Release()
			emptyX, yl, _ := lines.AppendSplit(nil, "", tc.y, lines.SkipEdges)
			defer emptyX.Release()
			defer yl.Release()

			b := block.Make(0, 0, len(xs), len(ys))
			rxS, ryS := rvecs.Make(len(xs), len(ys))
			rxL, ryL := rvecs.Make(xl.Len(), yl.Len())
			defer rvecs.Release(&rxS, &ryS)
			defer rvecs.Release(&rxL, &ryL)

			pS := preprocess(rxS, ryS, xs, ys, b)
			defer pS.release()

			xls, xlb := xl.Offsets(0, xl.Len())
			yls, ylb := yl.Offsets(0, yl.Len())
			pL := preprocessLines(rxL, ryL, xls, yls, xlb, ylb, b)
			defer pL.release()

			if !cmp.Equal(pL.x0, pS.x0) || !cmp.Equal(pL.y0, pS.y0) ||
				!cmp.Equal(pL.xidx, pS.xidx) || !cmp.Equal(pL.yidx, pS.yidx) ||
				!cmp.Equal(pL.counts, pS.counts) || pL.nanchors != pS.nanchors ||
				rxL.OnesCount() != rxS.OnesCount() || ryL.OnesCount() != ryS.OnesCount() {
				t.Fatalf("preprocessLines vs preprocessStrings mismatch:\nlines=%+v\nstrings=%+v", pL, pS)
			}
		})
	}
}

func BenchmarkPreprocessLines(b *testing.B) {
	entries := benchdata.Corpus(b)
	type item struct {
		xl, yl lines.Lines
		active []block.Block
		rx, ry rvecs.Vec
	}
	items := make([]item, len(entries))
	for i, e := range entries {
		xl, yl, active := lines.AppendSplit(nil, string(e.X), string(e.Y), lines.SkipEdges)
		rx, ry := rvecs.Make(xl.Len(), yl.Len())
		items[i] = item{xl: xl, yl: yl, active: active, rx: rx, ry: ry}
	}
	defer func() {
		for i := range items {
			items[i].xl.Release()
			items[i].yl.Release()
			rvecs.Release(&items[i].rx, &items[i].ry)
		}
	}()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for i := range items {
			it := &items[i]
			for _, blk := range it.active {
				xs, xoff := it.xl.Offsets(blk.X0, blk.X1)
				ys, yoff := it.yl.Offsets(blk.Y0, blk.Y1)
				p := preprocessLines(it.rx, it.ry, xs, ys, xoff, yoff, blk)
				p.release()
			}
		}
	}
}

func BenchmarkPreprocessStrings(b *testing.B) {
	entries := benchdata.Corpus(b)
	type item struct {
		xs, ys []string
		blk    block.Block
		rx, ry rvecs.Vec
	}
	items := make([]item, len(entries))
	for i, e := range entries {
		xs := strings.SplitAfter(string(e.X), "\n")
		ys := strings.SplitAfter(string(e.Y), "\n")
		blk := trimBounds(xs, ys, block.Make(0, 0, len(xs), len(ys)))
		rx, ry := rvecs.Make(len(xs), len(ys))
		items[i] = item{xs: xs, ys: ys, blk: blk, rx: rx, ry: ry}
	}
	defer func() {
		for i := range items {
			rvecs.Release(&items[i].rx, &items[i].ry)
		}
	}()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for i := range items {
			it := &items[i]
			p := preprocessStrings(it.rx, it.ry, it.xs, it.ys, it.blk)
			p.release()
		}
	}
}

func TestPreprocessIntsCompact(t *testing.T) {
	cases := []struct {
		name   string
		x, y   []int
		wantOK bool
	}{
		{
			name:   "negative_and_out_of_range_y",
			x:      []int{-50, -40, -50, -10, 20},
			y:      []int{-100, -40, 20, -50, 999, -50},
			wantOK: true,
		},
		{
			name:   "near_min_int",
			x:      []int{math.MinInt, math.MinInt + 5, math.MinInt + 2, math.MinInt},
			y:      []int{math.MinInt + 5, math.MaxInt, math.MinInt, math.MinInt + 99},
			wantOK: true,
		},
		{
			name:   "near_max_int",
			x:      []int{math.MaxInt - 5, math.MaxInt, math.MaxInt - 5},
			y:      []int{math.MinInt, math.MaxInt, math.MaxInt - 5},
			wantOK: true,
		},
		{
			name:   "max_span_boundary_accepted",
			x:      []int{10, 10 + 255},
			y:      []int{10 + 255, 10, 10 + 256},
			wantOK: true,
		},
		{
			name:   "max_span_boundary_rejected",
			x:      []int{10, 10 + 256},
			y:      []int{10, 10 + 256},
			wantOK: false,
		},
		{
			name:   "full_int_range_overflow",
			x:      []int{math.MinInt, math.MaxInt},
			y:      []int{math.MaxInt, math.MinInt},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := block.Make(0, 0, len(tc.x), len(tc.y))
			rxC, ryC := rvecs.Make(len(tc.x), len(tc.y))
			rxH, ryH := rvecs.Make(len(tc.x), len(tc.y))
			defer rvecs.Release(&rxC, &ryC)
			defer rvecs.Release(&rxH, &ryH)

			pC, ok := preprocessIntsCompact(rxC, ryC, tc.x, tc.y, b)
			if ok != tc.wantOK {
				t.Fatalf("preprocessIntsCompact ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			defer pC.release()

			pH := preprocessComparable[int, uint32](rxH, ryH, tc.x, tc.y, b)
			defer pH.release()

			if !cmp.Equal(pC.x0, pH.x0) || !cmp.Equal(pC.y0, pH.y0) ||
				!cmp.Equal(pC.xidx, pH.xidx) || !cmp.Equal(pC.yidx, pH.yidx) ||
				!cmp.Equal(pC.counts, pH.counts) || pC.nanchors != pH.nanchors ||
				rxC.OnesCount() != rxH.OnesCount() || ryC.OnesCount() != ryH.OnesCount() {
				t.Fatalf("compact vs hash mismatch:\ncompact=%+v\nhash=%+v", pC, pH)
			}
		})
	}
}

func BenchmarkPreprocessInts(b *testing.B) {
	cases := []struct {
		name     string
		n, span  int
		editRate int // 1 in editRate elements modified (0 = 20 fixed edits)
	}{
		{"small/span256", 200, 256, 10},
		{"medium/span1024", 4000, 1024, 10},
		{"large/span4096", 50000, 4096, 10},
		{"large/span65535", 50000, 65535, 10},
		{"large/few_edits", 50000, 4096, 0},
	}
	for _, tc := range cases {
		rng := rand.New(rand.NewPCG(11, 22))
		xs := make([]int, tc.n)
		for i := range xs {
			xs[i] = rng.IntN(tc.span)
		}
		// Force full span so compact uses the intended table size.
		xs[0], xs[tc.n-1] = 0, tc.span-1
		ys := append([]int(nil), xs...)
		if tc.editRate > 0 {
			for i := 0; i < tc.n; i += tc.editRate {
				ys[i] = rng.IntN(tc.span + tc.span/4)
			}
		} else {
			for i := 1; i <= 20; i++ {
				ys[i*tc.n/21] = tc.span + i
			}
		}
		blk := block.Make(0, 0, len(xs), len(ys))

		b.Run(tc.name+"/compact", func(b *testing.B) {
			rx, ry := rvecs.Make(len(xs), len(ys))
			defer rvecs.Release(&rx, &ry)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				p, ok := preprocessIntsCompact(rx, ry, xs, ys, blk)
				if !ok {
					b.Fatal("expected compact path")
				}
				p.release()
			}
		})
		b.Run(tc.name+"/hash", func(b *testing.B) {
			rx, ry := rvecs.Make(len(xs), len(ys))
			defer rvecs.Release(&rx, &ry)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				p := preprocessComparable[int, uint32](rx, ry, xs, ys, blk)
				p.release()
			}
		})
	}
}
