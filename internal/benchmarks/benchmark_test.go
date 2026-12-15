package benchmarks

import (
	"testing"

	"znkr.io/diff"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/textdiff"
)

func countParsedEdits(tb testing.TB, impl Impl, x, y []byte) int {
	tb.Helper()
	// ParseLenient is needed because udiff writes hunks that overlap in y.
	p, err := textdiff.ParsePatch(impl.Diff(x, y), textdiff.ParseLenient())
	if err != nil {
		tb.Fatalf("%s wrote a malformed diff: %v", impl.Name, err)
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
	src := benchdata.Corpus(b)
	for _, impl := range Impls {
		// Skip implementations with a size cap so every reported benchmark runs
		// the same full corpus.
		if impl.MaxSize > 0 {
			continue
		}
		b.Run("impl="+impl.Name, func(b *testing.B) {
			benchdata.Run(b, benchdata.Options{}, func(x, y []byte) {
				_ = impl.Diff(x, y)
			})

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
