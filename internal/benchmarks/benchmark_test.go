package benchmarks

import (
	"math/rand/v2"
	"testing"

	"znkr.io/diff"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/textdiff"
)

func countParsedEdits(tb testing.TB, impl Impl, x, y []byte) int {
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
// 10-repository evaluation corpus (weighted to match the 10k eval suite).
func BenchmarkCorpus(b *testing.B) {
	src := benchdata.Corpus(b)
	entries := make([]benchdata.CorpusEntry, len(src))
	copy(entries, src)
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })

	for _, impl := range Impls {
		if impl.MaxSize > 0 {
			continue
		}
		b.Run("impl="+impl.Name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for i := range entries {
					e := &entries[i]
					for range e.Reps {
						_ = impl.Diff(e.X, e.Y)
					}
				}
			}
			b.StopTimer()

			totEdits := 0
			totOpt := 0
			for i := range entries {
				e := &entries[i]
				totEdits += e.Reps * countParsedEdits(b, impl, e.X, e.Y)
				totOpt += e.Reps * e.DMin
			}
			b.ReportMetric(float64(totEdits), "edits")
			if totOpt > 0 {
				b.ReportMetric(100*float64(totEdits-totOpt)/float64(totOpt), "err-%")
			}
		})
	}
}
