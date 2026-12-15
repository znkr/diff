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
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
)

// Pair holds the inputs of a diff.
type Pair struct{ X, Y []byte }

// CorpusEntry holds a stratified real-world diff from the evaluation corpus
// along with its stratum metadata and integer multiplicity Reps. Summing Reps
// across each stratum reproduces its eval count.
type CorpusEntry struct {
	ID             string
	Stratum        string
	Repo           string
	File           string
	Weight         float64
	StratumTotal   int
	StratumSamples int
	Reps           int
	N, M, DMin     int
	X, Y           []byte
}

var (
	corpusOnce    sync.Once
	corpusEntries []CorpusEntry
	corpusErr     error
)

// ManifestPath returns the path to internal/benchmarks/corpus.json.
func ManifestPath(tb testing.TB) string {
	tb.Helper()
	return filepath.Join(root(tb), "internal/benchmarks/corpus.json")
}

// Corpus returns the stratified real-world evaluation corpus described by
// internal/benchmarks/corpus.json, downloading and SHA-256-verifying it into
// the local user cache on first use. Callers must not modify the returned slice.
func Corpus(tb testing.TB) []CorpusEntry {
	tb.Helper()
	ensureLoaded(tb)
	return corpusEntries
}

// LoadCorpus ensures that the corpus described by opts.ManifestPath is cached
// locally and returns its entries. If opts.ManifestPath is empty, it resolves
// internal/benchmarks/corpus.json from the current working directory.
func LoadCorpus(ctx context.Context, opts FetchOptions) ([]CorpusEntry, error) {
	if opts.ManifestPath == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		r, err := RepoRoot(wd)
		if err != nil {
			return nil, err
		}
		opts.ManifestPath = filepath.Join(r, "internal/benchmarks/corpus.json")
	}
	corpusPath, err := Fetch(ctx, opts)
	if err != nil {
		return nil, err
	}
	return loadCachedCorpus(opts.ManifestPath, corpusPath)
}

func ensureLoaded(tb testing.TB) {
	tb.Helper()
	manifestPath := ManifestPath(tb)
	corpusOnce.Do(func() {
		corpusEntries, corpusErr = LoadCorpus(context.Background(), FetchOptions{
			ManifestPath: manifestPath,
			Logf:         tb.Logf,
		})
	})
	if corpusErr != nil {
		tb.Fatalf("benchdata: %v (run `go run ./internal/cmd/fetchbenchdata` to populate the local cache)", corpusErr)
	}
}

// All returns the stratified evaluation corpus filtered to pairs with at most
// maxSize bytes (len(X)+len(Y) <= maxSize), expanded by each entry's exact
// stratum multiplicity Reps and shuffled in a fixed pseudorandom order.
func All(tb testing.TB, maxSize int) []Pair {
	tb.Helper()
	entries := Corpus(tb)
	n := 0
	for i := range entries {
		if len(entries[i].X)+len(entries[i].Y) <= maxSize {
			n += entries[i].Reps
		}
	}
	ps := make([]Pair, 0, n)
	for i := range entries {
		e := &entries[i]
		if len(e.X)+len(e.Y) > maxSize {
			continue
		}
		p := Pair{X: e.X, Y: e.Y}
		for range e.Reps {
			ps = append(ps, p)
		}
	}
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
	return ps
}

func loadCachedCorpus(manifestPath, corpusPath string) ([]CorpusEntry, error) {
	m, _, err := LoadManifest(manifestPath)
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
			ID:             me.ID,
			Stratum:        me.Stratum,
			Repo:           me.Repo,
			File:           me.File,
			Weight:         float64(me.StratumTotal) / float64(me.StratumSamples),
			StratumTotal:   me.StratumTotal,
			StratumSamples: me.StratumSamples,
			Reps:           reps,
			N:              me.N,
			M:              me.M,
			DMin:           me.DMin,
			X:              xb,
			Y:              yb,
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

// root returns the root directory of the repository: the closest directory at
// or above the working directory with the go.mod file of module znkr.io/diff.
func root(tb testing.TB) string {
	tb.Helper()
	// The inputs are in separate modules, so that the module znkr.io/diff
	// doesn't include them. Tests run in the directory of their package, which
	// works with -trimpath, unlike the path of this source file.
	dir, err := os.Getwd()
	if err != nil {
		tb.Fatal(err)
	}
	r, err := RepoRoot(dir)
	if err != nil {
		tb.Fatal(err)
	}
	return r
}

var moduleLine = regexp.MustCompile(`(?m)^module znkr\.io/diff\s*$`)
