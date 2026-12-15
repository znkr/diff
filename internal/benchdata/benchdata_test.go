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

	"github.com/google/go-cmp/cmp"
)

func TestManifest(t *testing.T) {
	m, key, err := loadManifest(manifestPath(t))
	if err != nil {
		t.Fatalf("loadManifest: %v", err)
	}
	if len(key) != 16 {
		t.Fatalf("unexpected cache key %q", key)
	}
	if len(m.Entries) == 0 {
		t.Fatal("manifest has no entries")
	}

	type stratumMeta struct {
		total   int
		samples int
		seen    int
	}
	ids := make(map[string]struct{}, len(m.Entries))
	strata := make(map[string]*stratumMeta)
	for _, e := range m.Entries {
		if e.ID == "" {
			t.Fatal("entry has empty id")
		}
		if _, dup := ids[e.ID]; dup {
			t.Fatalf("duplicate entry id %q", e.ID)
		}
		ids[e.ID] = struct{}{}

		if _, ok := m.Repos[e.Repo]; !ok {
			t.Fatalf("entry %s references unknown repo %q", e.ID, e.Repo)
		}
		if len(e.OldSHA256) != 64 || len(e.NewSHA256) != 64 {
			t.Fatalf("entry %s has invalid sha256 length", e.ID)
		}
		if e.StratumTotal <= 0 || e.StratumSamples <= 0 {
			t.Fatalf("entry %s has invalid stratum counts (%d, %d)", e.ID, e.StratumTotal, e.StratumSamples)
		}
		sm, ok := strata[e.Stratum]
		if !ok {
			sm = &stratumMeta{total: e.StratumTotal, samples: e.StratumSamples}
			strata[e.Stratum] = sm
		} else if sm.total != e.StratumTotal || sm.samples != e.StratumSamples {
			t.Fatalf("entry %s has inconsistent stratum %q counts (%d, %d), want (%d, %d)",
				e.ID, e.Stratum, e.StratumTotal, e.StratumSamples, sm.total, sm.samples)
		}
		sm.seen++
	}
	for name, sm := range strata {
		if sm.seen != sm.samples {
			t.Fatalf("stratum %q has %d entries, want stratum_samples=%d", name, sm.seen, sm.samples)
		}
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
	m := manifest{
		Version: 1,
		Repos:   map[string]string{"demo": "org/repo"},
		Entries: []manifestEntry{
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
		baseURL:      srv.URL,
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
		baseURL:      srv.URL,
	}); err != nil {
		t.Fatalf("cached Fetch failed: %v", err)
	}
}

func TestRunItems(t *testing.T) {
	// runItems executes all items on every b.N iteration and divides ns/op,
	// B/op, and allocs/op by len(items) so metrics are reported per item.
	const (
		numItems   = 100
		allocBytes = 64
		totalBytes = 1000
	)

	// Each item holds the byte count that the benchmark callback allocates.
	sizes := make([]int, numItems)
	for i := range sizes {
		sizes[i] = allocBytes
	}

	tests := []struct {
		name string
		opts Options
	}{
		{name: "seq"},
		{name: "parallel", opts: Options{Parallel: true}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := testing.Benchmark(func(b *testing.B) {
				runItems(b, sizes, totalBytes, tt.opts, func(n int) {
					// Using the non-constant length n forces a heap allocation
					// (1 alloc, allocBytes B/op) so the test can check per-item
					// allocation metrics.
					_ = make([]byte, n)
				})
			})
			if res.N == 0 {
				t.Fatal("expected positive iteration count")
			}
			if got := res.AllocsPerOp(); got != 1 {
				t.Fatalf("AllocsPerOp() = %d, want 1", got)
			}
			if got := res.AllocedBytesPerOp(); got != allocBytes {
				t.Fatalf("AllocedBytesPerOp() = %d, want %d", got, allocBytes)
			}
			if res.Bytes != totalBytes {
				t.Fatalf("Bytes = %d, want %d", res.Bytes, totalBytes)
			}
			rawNs := float64(res.T.Nanoseconds()) / float64(res.N)
			gotNs, ok := res.Extra["ns/op"]
			if !ok {
				t.Fatal("missing ns/op override")
			}
			wantNs := rawNs / numItems
			if diff := gotNs - wantNs; diff < -1e-6 || diff > 1e-6 {
				t.Fatalf("Extra[ns/op] = %v, want %v", gotNs, wantNs)
			}
		})
	}
}

func TestPrepareItems(t *testing.T) {
	entries := []CorpusEntry{
		{ID: "tiny", Reps: 3, N: 1, M: 1, X: make([]byte, 2), Y: make([]byte, 3)},       // 5 bytes, N+M=2
		{ID: "small", Reps: 2, N: 5, M: 5, X: make([]byte, 4), Y: make([]byte, 6)},      // 10 bytes, N+M=10
		{ID: "large", Reps: 1, N: 50, M: 50, X: make([]byte, 20), Y: make([]byte, 30)}, // 50 bytes, N+M=100
	}

	tests := []struct {
		name string
		opts Options
		want map[string]int
	}{
		{
			name: "all",
			want: map[string]int{"tiny": 3, "small": 2, "large": 1},
		},
		{
			name: "maxSize",
			opts: Options{MaxSize: 10},
			want: map[string]int{"tiny": 3, "small": 2},
		},
		{
			name: "filter",
			opts: Options{Filter: func(e CorpusEntry) bool { return e.N+e.M >= 10 }},
			want: map[string]int{"small": 2, "large": 1},
		},
		{
			name: "maxSize_and_filter",
			opts: Options{
				MaxSize: 10,
				Filter:  func(e CorpusEntry) bool { return e.N+e.M >= 10 },
			},
			want: map[string]int{"small": 2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			items, gotBytes := prepareItems(entries, tt.opts, func(e CorpusEntry) string {
				return e.ID
			})
			got := make(map[string]int)
			for _, id := range items {
				got[id]++
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Fatalf("counts mismatch (-want +got):\n%s", diff)
			}
			var wantBytes int64
			for _, e := range entries {
				wantBytes += int64(got[e.ID]) * int64(len(e.X)+len(e.Y))
			}
			if gotBytes != wantBytes {
				t.Fatalf("totalBytes = %d, want %d", gotBytes, wantBytes)
			}
		})
	}
}
