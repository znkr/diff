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

// Package benchdata provides benchmark inputs from the stratified evaluation
// corpus.
package benchdata

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// CorpusEntry holds a stratified real-world diff from the evaluation corpus
// along with its stratum metadata and integer multiplicity Reps. Summing Reps
// across each stratum reproduces its eval count.
type CorpusEntry struct {
	ID         string
	Stratum    string
	Repo       string
	File       string
	Weight     float64
	Reps       int
	N, M, DMin int
	X, Y       []byte
}

var (
	corpusOnce    sync.Once
	corpusEntries []CorpusEntry
	corpusErr     error
)

func manifestPath(tb testing.TB) string {
	tb.Helper()
	path, err := defaultManifestPath()
	if err != nil {
		tb.Fatal(err)
	}
	return path
}

func defaultManifestPath() (string, error) {
	// Tests run in the directory of their package, which works with -trimpath,
	// unlike the path of this source file.
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	r, err := RepoRoot(wd)
	if err != nil {
		return "", err
	}
	return filepath.Join(r, "internal/eval/corpus.json"), nil
}

// LoadCorpus ensures that the corpus described by opts.ManifestPath is cached
// locally and returns its entries. If opts.ManifestPath is empty, it resolves
// internal/eval/corpus.json from the current working directory.
func LoadCorpus(ctx context.Context, opts FetchOptions) ([]CorpusEntry, error) {
	if opts.ManifestPath == "" {
		var err error
		opts.ManifestPath, err = defaultManifestPath()
		if err != nil {
			return nil, err
		}
	}
	corpusPath, err := Fetch(ctx, opts)
	if err != nil {
		return nil, err
	}
	return loadCachedCorpus(opts.ManifestPath, corpusPath)
}

// Corpus returns the stratified real-world evaluation corpus described by
// internal/eval/corpus.json, downloading and SHA-256-verifying it into
// the local user cache on first use. Callers must not modify the returned slice.
func Corpus(tb testing.TB) []CorpusEntry {
	tb.Helper()
	path := manifestPath(tb)
	corpusOnce.Do(func() {
		corpusEntries, corpusErr = LoadCorpus(context.Background(), FetchOptions{
			ManifestPath: path,
			Logf:         tb.Logf,
		})
	})
	if corpusErr != nil {
		tb.Fatalf("benchdata: %v (run `(cd internal/eval && go run . corpus fetch)` to populate the local cache)", corpusErr)
	}
	return corpusEntries
}

// Options configures Run and RunLines.
type Options struct {
	// MaxSize, if positive, restricts the benchmark to entries with
	// len(X)+len(Y) <= MaxSize.
	MaxSize int

	// Filter, if non-nil, restricts the benchmark to entries for which it
	// returns true.
	Filter func(CorpusEntry) bool

	// Parallel distributes each sweep across GOMAXPROCS goroutines.
	Parallel bool
}

func (o Options) matches(e CorpusEntry) bool {
	if o.MaxSize > 0 && len(e.X)+len(e.Y) > o.MaxSize {
		return false
	}
	if o.Filter != nil && !o.Filter(e) {
		return false
	}
	return true
}

type bytePair struct{ x, y []byte }
type linePair struct{ x, y []string }

// Run calls fn on each pair of the stratified evaluation corpus, expanded by
// Reps and shuffled in a fixed pseudorandom order, and reports per-pair ns/op,
// B/op, allocs/op, and MB/s.
func Run(b *testing.B, opts Options, fn func(x, y []byte)) {
	b.Helper()
	items, totalBytes := prepareItems(Corpus(b), opts, func(e CorpusEntry) bytePair {
		return bytePair{x: e.X, y: e.Y}
	})
	runItems(b, items, totalBytes, opts, func(p bytePair) {
		fn(p.x, p.y)
	})
}

// RunLines splits each corpus entry on "\n" before expanding and shuffling,
// then calls fn on each pair of line slices and reports per-pair ns/op, B/op,
// allocs/op, and MB/s.
func RunLines(b *testing.B, opts Options, fn func(x, y []string)) {
	b.Helper()
	items, totalBytes := prepareItems(Corpus(b), opts, func(e CorpusEntry) linePair {
		return linePair{
			x: strings.SplitAfter(string(e.X), "\n"),
			y: strings.SplitAfter(string(e.Y), "\n"),
		}
	})
	runItems(b, items, totalBytes, opts, func(p linePair) {
		fn(p.x, p.y)
	})
}

func prepareItems[T any](entries []CorpusEntry, opts Options, convert func(CorpusEntry) T) ([]T, int64) {
	n := 0
	for i := range entries {
		if opts.matches(entries[i]) {
			n += entries[i].Reps
		}
	}
	items := make([]T, 0, n)
	var totalBytes int64
	for i := range entries {
		e := entries[i]
		if !opts.matches(e) {
			continue
		}
		item := convert(e)
		totalBytes += int64(e.Reps) * int64(len(e.X)+len(e.Y))
		for range e.Reps {
			items = append(items, item)
		}
	}
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(items), func(i, j int) {
		items[i], items[j] = items[j], items[i]
	})
	return items, totalBytes
}

func runItems[T any](b *testing.B, items []T, totalBytes int64, opts Options, fn func(T)) {
	b.Helper()
	if len(items) == 0 {
		return
	}
	b.ReportAllocs()
	b.SetBytes(totalBytes)
	var m1, m2 runtime.MemStats
	if opts.Parallel {
		procs := runtime.GOMAXPROCS(0)
		var next atomic.Int64
		var wg sync.WaitGroup
		worker := func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= len(items) {
					return
				}
				fn(items[i])
			}
		}
		runtime.ReadMemStats(&m1)
		for b.Loop() {
			next.Store(0)
			wg.Add(procs)
			for range procs {
				go worker()
			}
			wg.Wait()
		}
	} else {
		runtime.ReadMemStats(&m1)
		for b.Loop() {
			for i := range items {
				fn(items[i])
			}
		}
	}
	runtime.ReadMemStats(&m2)
	ops := float64(b.N) * float64(len(items))
	if ops == 0 {
		return
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/ops, "ns/op")
	b.ReportMetric(math.Round(float64(m2.TotalAlloc-m1.TotalAlloc)/ops), "B/op")
	b.ReportMetric(math.Round(float64(m2.Mallocs-m1.Mallocs)/ops), "allocs/op")
}

func loadCachedCorpus(manifestPath, corpusPath string) ([]CorpusEntry, error) {
	m, _, err := loadManifest(manifestPath)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(corpusPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	blobs := make(map[string][]byte, len(m.Entries)*2)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		blobs[hdr.Name] = data
	}

	entries := make([]CorpusEntry, 0, len(m.Entries))
	stratumSeen := make(map[string]int)
	for _, me := range m.Entries {
		xb, ok := blobs[me.ID+".x"]
		if !ok {
			return nil, fmt.Errorf("missing %s.x in %s", me.ID, corpusPath)
		}
		yb, ok := blobs[me.ID+".y"]
		if !ok {
			return nil, fmt.Errorf("missing %s.y in %s", me.ID, corpusPath)
		}
		if len(xb) != me.OldBytes || len(yb) != me.NewBytes {
			return nil, fmt.Errorf("entry %s size mismatch: got (%d, %d), want (%d, %d)",
				me.ID, len(xb), len(yb), me.OldBytes, me.NewBytes)
		}

		if me.StratumSamples <= 0 {
			return nil, fmt.Errorf("entry %s has invalid stratum_samples %d", me.ID, me.StratumSamples)
		}
		idxInStratum := stratumSeen[me.Stratum]
		stratumSeen[me.Stratum] = idxInStratum + 1
		// Distribute non-divisible remainder evenly across sorted quantiles
		// (Bresenham spacing) so extra weight is not concentrated on small files.
		reps := ((idxInStratum+1)*me.StratumTotal)/me.StratumSamples -
			(idxInStratum*me.StratumTotal)/me.StratumSamples

		entries = append(entries, CorpusEntry{
			ID:      me.ID,
			Stratum: me.Stratum,
			Repo:    me.Repo,
			File:    me.File,
			Weight:  float64(me.StratumTotal) / float64(me.StratumSamples),
			Reps:    reps,
			N:       me.N,
			M:       me.M,
			DMin:    me.DMin,
			X:       xb,
			Y:       yb,
		})
	}
	return entries, nil
}

// RepoRoot returns the root directory of the znkr.io/diff repository, walking
// up from dir until go.mod for module znkr.io/diff is found.
func RepoRoot(dir string) (string, error) {
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && moduleLine.Match(data) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("benchdata: can't find the repository of module znkr.io/diff")
		}
		dir = parent
	}
}

var moduleLine = regexp.MustCompile(`(?m)^module znkr\.io/diff\s*$`)
