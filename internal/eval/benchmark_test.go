package main

import (
	"math/rand/v2"
	"testing"

	"znkr.io/diff"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/eval/internal/impls"
	"znkr.io/diff/textdiff"
)

func countParsedEdits(tb testing.TB, impl impls.Impl, x, y []byte) int {
	tb.Helper()
	files, err := textdiff.ParseUnified(impl.Diff(x, y), impl.ParseOpts...)
	if err != nil {
		tb.Fatalf("%s wrote a malformed diff: %v", impl.Name, err)
	}
	edits := 0
	for _, f := range files {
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
	src := benchdata.Corpus(b)
	total := 0
	for i := range src {
		total += src[i].Reps
	}
	// Expand by Reps and shuffle once (matching benchdata.All) so identical
	// pairs are not run consecutively in hot L1 / memorized branch history.
	expanded := make([]*benchdata.CorpusEntry, 0, total)
	for i := range src {
		e := &src[i]
		for range e.Reps {
			expanded = append(expanded, e)
		}
	}
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(expanded), func(i, j int) {
		expanded[i], expanded[j] = expanded[j], expanded[i]
	})

	for _, impl := range impls.Impls {
		if impl.MaxSize > 0 {
			continue
		}
		b.Run("impl="+impl.Name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for _, e := range expanded {
					_ = impl.Diff(e.X, e.Y)
				}
			}
			b.StopTimer()

			totEdits := 0
			totOpt := 0
			for i := range src {
				e := &src[i]
				totEdits += e.Reps * countParsedEdits(b, impl, e.X, e.Y)
				totOpt += e.Reps * e.DMin
			}
			b.ReportMetric(float64(totEdits), "edits")
			if totOpt > 0 {
				b.ReportMetric(100*float64(totEdits-totOpt)/float64(totOpt), "excess-%")
			}
		})
	}
}
