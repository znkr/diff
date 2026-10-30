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

package main

import (
	"testing"
	"unsafe"

	"github.com/aymanbagabas/go-udiff"
	gointernal "github.com/rogpeppe/go-internal/diff"
	"znkr.io/diff"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/textdiff"
)

func countParsedEdits(tb testing.TB, name string, patch []byte) int {
	tb.Helper()
	// ParseLenient is needed because udiff writes hunks that overlap in y.
	p, err := textdiff.ParsePatch(patch, textdiff.ParseLenient())
	if err != nil {
		tb.Fatalf("%s wrote a malformed diff: %v", name, err)
	}
	edits := 0
	for _, f := range p.Files {
		for _, h := range f.Hunks {
			for _, e := range h.Edits {
				if e.Op != diff.Match {
					edits++
				}
			}
		}
	}
	return edits
}

// BenchmarkCorpus benchmarks each Go diff implementation across the stratified
// evaluation corpus.
func BenchmarkCorpus(b *testing.B) {
	impls := []struct {
		name string
		diff func(x, y []byte) []byte
	}{
		{
			name: "znkr",
			diff: func(x, y []byte) []byte {
				return textdiff.Unified(x, y, textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y"))
			},
		},
		{
			name: "znkr-minimal",
			diff: func(x, y []byte) []byte {
				return textdiff.Unified(x, y, diff.Minimal(), textdiff.IndentHeuristic(), textdiff.UnifiedHeader("x", "y"))
			},
		},
		{
			name: "go-internal",
			diff: func(x, y []byte) []byte {
				return gointernal.Diff("x", x, "y", y)
			},
		},
		{
			name: "udiff",
			diff: func(x, y []byte) []byte {
				sx := unsafe.String(unsafe.SliceData(x), len(x))
				sy := unsafe.String(unsafe.SliceData(y), len(y))
				return []byte(udiff.Unified("x", "y", sx, sy))
			},
		},
	}

	src := benchdata.Corpus(b)
	for _, impl := range impls {
		b.Run("impl="+impl.name, func(b *testing.B) {
			benchdata.Run(b, benchdata.Options{}, func(x, y []byte) {
				_ = impl.diff(x, y)
			})

			totEdits := 0
			totOpt := 0
			for i := range src {
				e := &src[i]
				totEdits += e.Reps * countParsedEdits(b, impl.name, impl.diff(e.X, e.Y))
				totOpt += e.Reps * e.DMin
			}
			b.ReportMetric(float64(totEdits), "edits")
			if totOpt > 0 {
				b.ReportMetric(100*float64(totEdits-totOpt)/float64(totOpt), "excess-%")
			}
		})
	}
}
