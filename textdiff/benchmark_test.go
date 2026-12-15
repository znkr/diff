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
	"testing"

	"znkr.io/diff"
	"znkr.io/diff/internal/benchdata"
)

// BenchmarkMixed runs Unified with the indent heuristic on the stratified
// evaluation corpus (or only pairs under 64 KiB), reproducing the empirical
// eval suite distribution. The -io variants copy the inputs fresh on every
// call, like reading from files.
func BenchmarkMixed(b *testing.B) {
	for _, c := range []struct {
		name      string
		benchOpts benchdata.Options
		copy      bool
		opts      []Option
	}{
		{"all", benchdata.Options{}, false, []Option{IndentHeuristic()}},
		{"all-io", benchdata.Options{}, true, []Option{IndentHeuristic()}},
		{"all-minimal", benchdata.Options{}, false, []Option{diff.Minimal(), IndentHeuristic()}},
		{"small", benchdata.Options{MaxSize: 64 << 10}, false, []Option{IndentHeuristic()}},
		{"small-io", benchdata.Options{MaxSize: 64 << 10}, true, []Option{IndentHeuristic()}},
		{"all-parallel", benchdata.Options{Parallel: true}, false, []Option{IndentHeuristic()}},
	} {
		b.Run(c.name, func(b *testing.B) {
			benchdata.Run(b, c.benchOpts, func(x, y []byte) {
				if c.copy {
					x, y = append([]byte(nil), x...), append([]byte(nil), y...)
				}
				_ = Unified(x, y, c.opts...)
			})
		})
	}
}

// BenchmarkBuckets breaks down the stratified evaluation corpus by trimmed
// line-count bucket (N+M), matching the bucket table of the eval suite.
func BenchmarkBuckets(b *testing.B) {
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
			opts := benchdata.Options{
				Filter: func(e benchdata.CorpusEntry) bool {
					nm := e.N + e.M
					return nm >= bucket.lo && nm <= bucket.hi
				},
			}
			benchdata.Run(b, opts, func(x, y []byte) {
				_ = Unified(x, y, IndentHeuristic())
			})
		})
	}
}
