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

package diff

import (
	"hash/maphash"
	"math/rand/v2"
	"strings"
	"testing"

	"znkr.io/diff/internal/benchdata"
)

type lineEntry struct {
	x, y []string
	reps int
}

func benchmarkGenericCorpus(b *testing.B, run func(x, y []string)) {
	allEntries := benchdata.Corpus(b)
	for _, c := range []struct {
		name   string
		lo, hi int
	}{
		{"all", 0, 1 << 30},
		{"0-99", 0, 99},
		{"100-999", 100, 999},
		{"1k-9.9k", 1000, 9999},
		{"10k-99k", 10000, 99999},
		{"100k+", 100000, 1 << 30},
	} {
		b.Run(c.name, func(b *testing.B) {
			ps := make([]lineEntry, 0, len(allEntries))
			totalDiffs := 0
			for i := range allEntries {
				e := &allEntries[i]
				nm := e.N + e.M
				if nm < c.lo || nm > c.hi {
					continue
				}
				ps = append(ps, lineEntry{
					x:    strings.SplitAfter(string(e.X), "\n"),
					y:    strings.SplitAfter(string(e.Y), "\n"),
					reps: e.Reps,
				})
				totalDiffs += e.Reps
			}
			rand.New(rand.NewPCG(1, 2)).Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
			b.ReportAllocs()
			for b.Loop() {
				for i := range ps {
					p := &ps[i]
					for range p.reps {
						run(p.x, p.y)
					}
				}
			}
			b.ReportMetric(float64(totalDiffs), "diffs/op")
		})
	}
}

// BenchmarkGeneric runs Hunks on []string lines of the stratified
// 10-repository evaluation corpus.
func BenchmarkGeneric(b *testing.B) {
	benchmarkGenericCorpus(b, func(x, y []string) {
		_ = Hunks(x, y)
	})
}

// BenchmarkGenericFunc runs HunksFunc on []string lines of the stratified
// 10-repository evaluation corpus.
func BenchmarkGenericFunc(b *testing.B) {
	eq := func(a, b string) bool { return a == b }
	benchmarkGenericCorpus(b, func(x, y []string) {
		_ = HunksFunc(x, y, eq)
	})
}

// BenchmarkGenericHash runs HunksHash with maphash.ComparableHasher on
// []string lines of the stratified 10-repository evaluation corpus.
func BenchmarkGenericHash(b *testing.B) {
	h := maphash.ComparableHasher[string]{}
	benchmarkGenericCorpus(b, func(x, y []string) {
		_ = HunksHash(x, y, h)
	})
}
