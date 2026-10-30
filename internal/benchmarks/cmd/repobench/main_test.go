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

package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"znkr.io/diff/internal/benchdata"
)

func variantNames(vs []benchVariant) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.name
	}
	return out
}

func TestSelectVariants(t *testing.T) {
	def, err := selectVariants(&config{})
	if err != nil {
		t.Fatalf("default selectVariants failed: %v", err)
	}
	for _, want := range []string{"znkr", "znkr-indent", "go-internal", "udiff", "znkr-minimal"} {
		if !slices.Contains(variantNames(def), want) {
			t.Errorf("default variants %v missing %q", variantNames(def), want)
		}
	}

	all, err := selectVariants(&config{variants: "all"})
	if err != nil {
		t.Fatalf("all selectVariants failed: %v", err)
	}
	for _, want := range []string{"znkr", "znkr-indent", "znkr-fast", "go-internal", "diffmatchpatch", "godebug", "mb0", "udiff", "znkr-minimal"} {
		if !slices.Contains(variantNames(all), want) {
			t.Errorf("all variants %v missing %q", variantNames(all), want)
		}
	}

	custom, err := selectVariants(&config{variants: "udiff, znkr, udiff, go-internal", prefix: "p-"})
	if err != nil {
		t.Fatalf("custom selectVariants failed: %v", err)
	}
	wantCustom := []string{"udiff", "p-znkr", "go-internal"}
	if !slices.Equal(variantNames(custom), wantCustom) {
		t.Errorf("custom variants = %v, want %v", variantNames(custom), wantCustom)
	}

	znkrOnly, err := selectVariants(&config{znkrOnly: true, prefix: "p-"})
	if err != nil {
		t.Fatalf("znkrOnly selectVariants failed: %v", err)
	}
	wantZnkr := []string{"p-znkr", "p-znkr-indent", "p-znkr-minimal"}
	if !slices.Equal(variantNames(znkrOnly), wantZnkr) {
		t.Errorf("znkrOnly variants = %v, want %v", variantNames(znkrOnly), wantZnkr)
	}

	if _, err := selectVariants(&config{znkrOnly: true, variants: "all"}); err == nil {
		t.Error("expected error when combining -znkr-only and -variants")
	}
	if _, err := selectVariants(&config{variants: "nonexistent"}); err == nil {
		t.Error("expected error for unknown variant")
	}
}

func TestMeasureFileAllVariants(t *testing.T) {
	variants, err := selectVariants(&config{variants: "all"})
	if err != nil {
		t.Fatalf("selectVariants(all): %v", err)
	}
	oldStr := "alpha\nbeta\ngamma\ndelta\n"
	newStr := "alpha\nbeta2\ngamma\nepsilon\n"
	rng := rand.New(rand.NewPCG(1, 2))
	best := make([]int64, len(variants))
	eds := make([]int, len(variants))

	measureFile(variants, rng, oldStr, newStr, []byte(oldStr), []byte(newStr), best, eds)
	for i, v := range variants {
		if best[i] < 0 {
			t.Errorf("variant %q did not run on small input", v.name)
		}
		if eds[i] != 4 {
			t.Errorf("variant %q edits = %d, want 4", v.name, eds[i])
		}
	}

	largeX := strings.Repeat("line of text\n", 4000)
	largeY := largeX + "extra\n"
	measureFile(variants, rng, largeX, largeY, []byte(largeX), []byte(largeY), best, eds)
	for i, v := range variants {
		if v.maxSize > 0 && len(largeX)+len(largeY) > v.maxSize {
			if best[i] != -1 {
				t.Errorf("%q should skip >%dB input, got best=%d", v.name, v.maxSize, best[i])
			}
		} else if best[i] < 0 {
			t.Errorf("variant %q unexpectedly skipped >64KiB input", v.name)
		}
	}
}

func TestWeightedPercentile(t *testing.T) {
	samples := []weightedSample{
		{ns: 300, reps: 1},
		{ns: 100, reps: 5},
		{ns: 200, reps: 4},
	}
	if got := weightedPercentile(samples, 50); got != 100 {
		t.Errorf("p50 = %v, want 100", got)
	}
	if got := weightedPercentile(samples, 90); got != 200 {
		t.Errorf("p90 = %v, want 200", got)
	}
	if got := weightedPercentile(samples, 99); got != 300 {
		t.Errorf("p99 = %v, want 300", got)
	}
}

func TestRunCorpus(t *testing.T) {
	oldData := []byte("alpha\nbeta\ngamma\n")
	newData := []byte("alpha\nbeta2\ngamma\ndelta\n")
	sha := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}

	tmp := t.TempDir()
	manifestPath := filepath.Join(tmp, "corpus.json")
	m := benchdata.Manifest{
		Version: 1,
		Repos:   map[string]string{"demo": "org/repo"},
		Entries: []benchdata.ManifestEntry{
			{
				ID:             "000",
				Stratum:        "tiny",
				Repo:           "demo",
				Parent:         "p1",
				Commit:         "c1",
				File:           "a.txt",
				StratumTotal:   10,
				StratumSamples: 1,
				N:              1,
				M:              2,
				DMin:           3,
				OldBytes:       len(oldData),
				NewBytes:       len(newData),
				OldSHA256:      sha(oldData),
				NewSHA256:      sha(newData),
			},
		},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	_, key, err := benchdata.LoadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(benchdata.CachePath(cacheDir, key))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, data := range map[string][]byte{"000.x": oldData, "000.y": newData} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ZNKR_DIFF_BENCHDATA", cacheDir)
	csvPath := filepath.Join(tmp, "corpus.csv")
	if err := runCorpus(&config{
		corpus:   true,
		manifest: manifestPath,
		variants: "znkr,go-internal,udiff",
		bench:    csvPath,
	}); err != nil {
		t.Fatalf("runCorpus failed: %v", err)
	}
	out, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d CSV lines, want 4:\n%s", len(lines), out)
	}
}
