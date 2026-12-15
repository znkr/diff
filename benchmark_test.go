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

func benchCorpusLines(b *testing.B, maxSize int) []lineEntry {
	b.Helper()
	entries := benchdata.Corpus(b)
	ps := make([]lineEntry, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		if len(e.X)+len(e.Y) > maxSize {
			continue
		}
		ps = append(ps, lineEntry{
			x:    strings.SplitAfter(string(e.X), "\n"),
			y:    strings.SplitAfter(string(e.Y), "\n"),
			reps: e.Reps,
		})
	}
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
	return ps
}

func benchmarkGenericCorpus(b *testing.B, run func(x, y []string)) {
	for _, c := range []struct {
		name    string
		maxSize int
	}{
		{"all", 1 << 30},
		{"small", 64 << 10},
	} {
		b.Run(c.name, func(b *testing.B) {
			ps := benchCorpusLines(b, c.maxSize)
			b.ReportAllocs()
			for b.Loop() {
				for i := range ps {
					p := &ps[i]
					for range p.reps {
						run(p.x, p.y)
					}
				}
			}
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
