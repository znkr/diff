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
	"testing"

	"znkr.io/diff/internal/benchdata"
)

func benchmarkGenericCorpus(b *testing.B, run func(x, y []string)) {
	b.Helper()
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
			opts := benchdata.Options{
				Filter: func(e benchdata.CorpusEntry) bool {
					nm := e.N + e.M
					return nm >= c.lo && nm <= c.hi
				},
			}
			benchdata.RunLines(b, opts, run)
		})
	}
}

// BenchmarkGeneric runs Hunks on []string lines of the stratified evaluation
// corpus.
func BenchmarkGeneric(b *testing.B) {
	benchmarkGenericCorpus(b, func(x, y []string) {
		_ = Hunks(x, y)
	})
}

// BenchmarkGenericFunc runs HunksFunc on []string lines of the stratified
// evaluation corpus.
func BenchmarkGenericFunc(b *testing.B) {
	eq := func(a, b string) bool { return a == b }
	benchmarkGenericCorpus(b, func(x, y []string) {
		_ = HunksFunc(x, y, eq)
	})
}

// BenchmarkGenericHash runs HunksHash with maphash.ComparableHasher on
// []string lines of the stratified evaluation corpus.
func BenchmarkGenericHash(b *testing.B) {
	h := maphash.ComparableHasher[string]{}
	benchmarkGenericCorpus(b, func(x, y []string) {
		_ = HunksHash(x, y, h)
	})
}
