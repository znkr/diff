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

package textdiff

import (
	"math/rand/v2"
	"testing"

	"znkr.io/diff"
	"znkr.io/diff/internal/benchdata"
)

// BenchmarkMixed runs Unified with the indent heuristic on the stratified
// 10-repository evaluation corpus (or only pairs under 64 KiB), reproducing
// the empirical 10k eval suite distribution. Unique corpus entries are visited
// in a fixed pseudorandom order and each entry is executed e.Reps times to
// preserve exact stratum weights without thrashing L3 cache across 150+ MB.
// The -io variants copy the inputs fresh on every call, like reading from files.
func BenchmarkMixed(b *testing.B) {
	allEntries := benchdata.Corpus(b)
	for _, c := range []struct {
		name    string
		maxSize int
		copy    bool
		opts    []Option
	}{
		{"all", 1 << 30, false, []Option{IndentHeuristic()}},
		{"all-io", 1 << 30, true, []Option{IndentHeuristic()}},
		{"all-minimal", 1 << 30, false, []Option{diff.Minimal(), IndentHeuristic()}},
		{"small", 64 << 10, false, []Option{IndentHeuristic()}},
		{"small-io", 64 << 10, true, []Option{IndentHeuristic()}},
	} {
		b.Run(c.name, func(b *testing.B) {
			var entries []benchdata.CorpusEntry
			totalDiffs := 0
			for i := range allEntries {
				e := allEntries[i]
				if len(e.X)+len(e.Y) <= c.maxSize {
					entries = append(entries, e)
					totalDiffs += e.Reps
				}
			}
			rand.New(rand.NewPCG(1, 2)).Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
			b.ReportAllocs()
			for b.Loop() {
				for i := range entries {
					e := &entries[i]
					for range e.Reps {
						x, y := e.X, e.Y
						if c.copy {
							x, y = append([]byte(nil), x...), append([]byte(nil), y...)
						}
						_ = Unified(x, y, c.opts...)
					}
				}
			}
			b.ReportMetric(float64(totalDiffs), "diffs/op")
		})
	}
	b.Run("all-parallel", func(b *testing.B) {
		ps := benchdata.All(b, 1<<30)
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			i := rand.IntN(len(ps))
			for pb.Next() {
				p := ps[i%len(ps)]
				_ = Unified(p.X, p.Y, IndentHeuristic())
				i++
			}
		})
	})
}

// BenchmarkBuckets breaks down the stratified 10-repository corpus by trimmed
// line-count bucket (N+M), matching the bucket table of the 10k eval suite.
func BenchmarkBuckets(b *testing.B) {
	allEntries := benchdata.Corpus(b)
	for _, bucket := range []struct {
		name   string
		lo, hi int
	}{
		{"0-99", 0, 99},
		{"100-999", 100, 999},
		{"1k-9.9k", 1000, 9999},
		{"10k-99k", 10000, 99999},
		{"100k+", 100000, 1 << 30},
	} {
		b.Run(bucket.name, func(b *testing.B) {
			var entries []benchdata.CorpusEntry
			totalDiffs := 0
			for i := range allEntries {
				e := allEntries[i]
				nm := e.N + e.M
				if nm >= bucket.lo && nm <= bucket.hi {
					entries = append(entries, e)
					totalDiffs += e.Reps
				}
			}
			rand.New(rand.NewPCG(1, 2)).Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
			b.ReportAllocs()
			for b.Loop() {
				for i := range entries {
					e := &entries[i]
					for range e.Reps {
						_ = Unified(e.X, e.Y, IndentHeuristic())
					}
				}
			}
			b.ReportMetric(float64(totalDiffs), "diffs/op")
		})
	}
}
