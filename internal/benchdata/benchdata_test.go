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

package benchdata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestManifest(t *testing.T) {
	m, key, err := LoadManifest(ManifestPath(t))
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if len(key) != 16 {
		t.Fatalf("unexpected cache key %q", key)
	}
	if len(m.Repos) != 25 {
		t.Fatalf("got %d repos, want 25", len(m.Repos))
	}
	strataSeen := make(map[string]int)
	strataTotal := make(map[string]int)
	repos := make(map[string]int)
	for _, e := range m.Entries {
		if _, ok := m.Repos[e.Repo]; !ok {
			t.Fatalf("entry %s references unknown repo %q", e.ID, e.Repo)
		}
		if len(e.OldSHA256) != 64 || len(e.NewSHA256) != 64 {
			t.Fatalf("entry %s has invalid sha256 length", e.ID)
		}
		strataSeen[e.Stratum]++
		strataTotal[e.Stratum] = e.StratumTotal
		repos[e.Repo]++
	}
	if len(strataSeen) != 18 {
		t.Fatalf("got %d strata, want 18", len(strataSeen))
	}
	if len(repos) != 25 {
		t.Fatalf("entries span %d repos, want 25", len(repos))
	}
	tot := 0
	for _, n := range strataTotal {
		tot += n
	}
	if tot != 10000 {
		t.Fatalf("sum of stratum_total = %d, want 10000", tot)
	}
}

func TestFetchRoundTrip(t *testing.T) {
	oldData := []byte("alpha\nbeta\ngamma\n")
	newData := []byte("alpha\nbeta2\ngamma\ndelta\n")
	sha := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/repo/parent1/dir/file.txt":
			_, _ = w.Write(oldData)
		case "/org/repo/commit1/dir/file.txt":
			_, _ = w.Write(newData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	manifestPath := filepath.Join(tmp, "corpus.json")
	m := Manifest{
		Version: 1,
		Repos:   map[string]string{"demo": "org/repo"},
		Entries: []ManifestEntry{
			{
				ID:             "000",
				Stratum:        "tiny",
				Repo:           "demo",
				Parent:         "parent1",
				Commit:         "commit1",
				File:           "dir/file.txt",
				StratumTotal:   5,
				StratumSamples: 1,
				N:              1,
				M:              2,
				DMin:           3,
				OldBytes:       len(oldData),
				NewBytes:       len(newData),
				OldSHA256:      sha(oldData),
				NewSHA256:      sha(newData),
			},
			{
				ID:             "001",
				Stratum:        "pure_add",
				Repo:           "demo",
				Parent:         "parent1",
				Commit:         "commit1",
				File:           "dir/file.txt",
				StratumTotal:   2,
				StratumSamples: 1,
				N:              0,
				M:              4,
				DMin:           4,
				OldBytes:       0,
				NewBytes:       len(newData),
				OldSHA256:      sha(nil),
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

	cacheDir := filepath.Join(tmp, "cache")
	corpusPath, err := Fetch(context.Background(), FetchOptions{
		ManifestPath: manifestPath,
		CacheDir:     cacheDir,
		BaseURL:      srv.URL,
		Workers:      2,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	entries, err := loadCachedCorpus(manifestPath, corpusPath)
	if err != nil {
		t.Fatalf("loadCachedCorpus: %v", err)
	}
	if len(entries) != 2 || entries[0].Reps != 5 || entries[1].Reps != 2 {
		t.Fatalf("unexpected entries: %+v", entries)
	}
	if string(entries[0].X) != string(oldData) || string(entries[0].Y) != string(newData) {
		t.Fatalf("entry[0] bytes mismatch")
	}
	if len(entries[1].X) != 0 || string(entries[1].Y) != string(newData) {
		t.Fatalf("entry[1] bytes mismatch")
	}

	// Second Fetch must hit cache without making network requests.
	srv.Close()
	if _, err := Fetch(context.Background(), FetchOptions{
		ManifestPath: manifestPath,
		CacheDir:     cacheDir,
		BaseURL:      srv.URL,
	}); err != nil {
		t.Fatalf("cached Fetch failed: %v", err)
	}
}

func TestCachedCorpusIfPresent(t *testing.T) {
	manifestPath := ManifestPath(t)
	_, key, err := LoadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir, err := DefaultCacheDir()
	if err != nil {
		t.Skip(err)
	}
	corpusPath := CachePath(cacheDir, key)
	if !isCached(corpusPath) {
		t.Skip("local benchdata cache not populated; run `(cd internal/eval && go run . corpus fetch)`")
	}
	entries := Corpus(t)
	totalReps := 0
	for _, e := range entries {
		totalReps += e.Reps
	}
	if totalReps != 10000 {
		t.Fatalf("total Reps = %d, want 10000", totalReps)
	}
	all := All(t, 1<<30)
	if len(all) != 10000 {
		t.Fatalf("len(All) = %d, want 10000", len(all))
	}
}
