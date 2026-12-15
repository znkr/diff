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
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// manifest describes the stratified benchmark corpus recorded in
// internal/benchmarks/corpus.json.
type manifest struct {
	Version int               `json:"version"`
	Repos   map[string]string `json:"repos"`
	Entries []manifestEntry   `json:"entries"`
}

// manifestEntry describes one diff in the stratified corpus.
type manifestEntry struct {
	ID             string `json:"id"`
	Stratum        string `json:"stratum"`
	Repo           string `json:"repo"`
	Parent         string `json:"parent"`
	Commit         string `json:"commit"`
	File           string `json:"file"`
	StratumTotal   int    `json:"stratum_total"`
	StratumSamples int    `json:"stratum_samples"`
	N              int    `json:"n"`
	M              int    `json:"m"`
	DMin           int    `json:"d_min"`
	OldBytes       int    `json:"old_bytes"`
	NewBytes       int    `json:"new_bytes"`
	OldSHA256      string `json:"old_sha256"`
	NewSHA256      string `json:"new_sha256"`
}

// loadManifest reads and parses corpus.json and returns the manifest together
// with a 16-hex-character content hash used as the local cache key.
func loadManifest(path string) (*manifest, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", fmt.Errorf("parsing %s: %w", path, err)
	}
	if m.Version != 1 {
		return nil, "", fmt.Errorf("unsupported corpus manifest version %d", m.Version)
	}
	sum := sha256.Sum256(raw)
	key := hex.EncodeToString(sum[:8])
	return &m, key, nil
}

// defaultCacheDir returns the default local cache directory for downloaded
// benchmark data ($ZNKR_DIFF_BENCHDATA, or <UserCacheDir>/znkr.io-diff/benchdata).
func defaultCacheDir() (string, error) {
	if env := os.Getenv("ZNKR_DIFF_BENCHDATA"); env != "" {
		return env, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "znkr.io-diff", "benchdata"), nil
}

// cachePath returns the corpus archive path for the given cache directory and
// manifest cache key.
func cachePath(cacheDir, key string) string {
	return filepath.Join(cacheDir, "corpus-"+key+".tar.gz")
}

// FetchOptions configures [Fetch].
type FetchOptions struct {
	ManifestPath string               // Path to corpus.json (default: repo internal/benchmarks/corpus.json).
	CacheDir     string               // Local cache directory (default: $ZNKR_DIFF_BENCHDATA or user cache dir).
	ReposDir     string               // Optional directory with bare <repo>.git clones (default: $ZNKR_DIFF_REPOS_DIR).
	Workers      int                  // Concurrent download workers (default: 12).
	Force        bool                 // Re-download even if cache is present.
	Logf         func(string, ...any) // Optional progress logger.
	baseURL      string               // Override raw GitHub base URL in tests.
}

type blobKey struct {
	repo string
	ref  string
	file string
}

type blobReq struct {
	key    blobKey
	slug   string
	size   int
	sha256 string
}

// Fetch ensures that the corpus archive described by opts.ManifestPath exists
// in the local cache, downloading and SHA-256-verifying any missing files from
// local bare repos (if available) or raw.githubusercontent.com. If
// opts.ManifestPath is empty, it resolves internal/benchmarks/corpus.json from
// the current working directory.
func Fetch(ctx context.Context, opts FetchOptions) (corpusPath string, err error) {
	manifestPath := opts.ManifestPath
	if manifestPath == "" {
		manifestPath, err = defaultManifestPath()
		if err != nil {
			return "", err
		}
	}
	m, key, err := loadManifest(manifestPath)
	if err != nil {
		return "", err
	}
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir, err = defaultCacheDir()
		if err != nil {
			return "", fmt.Errorf("resolving cache dir: %w", err)
		}
	}
	corpusPath = cachePath(cacheDir, key)
	if !opts.Force {
		if _, err := os.Stat(corpusPath); err == nil {
			return corpusPath, nil
		}
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}

	reposDir := opts.ReposDir
	if reposDir == "" {
		reposDir = os.Getenv("ZNKR_DIFF_REPOS_DIR")
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = 12
	}
	baseURL := opts.baseURL
	if baseURL == "" {
		baseURL = "https://raw.githubusercontent.com"
	}
	client := &http.Client{
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        workers * 2,
			MaxIdleConnsPerHost: workers * 2,
			IdleConnTimeout:     30 * time.Second,
		},
	}
	defer client.CloseIdleConnections()

	// Collect all unique non-empty blobs across corpus entries.
	reqMap := make(map[blobKey]blobReq)
	addReq := func(repo, ref, file string, size int, wantSHA string) error {
		if size == 0 {
			return nil
		}
		slug, ok := m.Repos[repo]
		if !ok {
			return fmt.Errorf("unknown repo %q in manifest", repo)
		}
		k := blobKey{repo: repo, ref: ref, file: file}
		if prev, exists := reqMap[k]; exists {
			if prev.sha256 != wantSHA || prev.size != size {
				return fmt.Errorf("conflicting digest for %v", k)
			}
			return nil
		}
		reqMap[k] = blobReq{key: k, slug: slug, size: size, sha256: wantSHA}
		return nil
	}
	for _, e := range m.Entries {
		if err := addReq(e.Repo, e.Parent, e.File, e.OldBytes, e.OldSHA256); err != nil {
			return "", err
		}
		if err := addReq(e.Repo, e.Commit, e.File, e.NewBytes, e.NewSHA256); err != nil {
			return "", err
		}
	}

	reqs := make([]blobReq, 0, len(reqMap))
	for _, r := range reqMap {
		reqs = append(reqs, r)
	}
	if opts.Logf != nil {
		opts.Logf("benchdata: fetching %d blobs into %s ...", len(reqs), cacheDir)
	}

	blobs := make(map[blobKey][]byte, len(reqs))
	var mu sync.Mutex
	var done atomic.Int64

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ch := make(chan blobReq, len(reqs))
	for _, r := range reqs {
		ch <- r
	}
	close(ch)

	var firstErr error
	var errOnce sync.Once
	setErr := func(e error) {
		errOnce.Do(func() {
			firstErr = e
			cancel()
		})
	}

	var wg sync.WaitGroup
	for range min(workers, max(1, len(reqs))) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range ch {
				if ctx.Err() != nil {
					return
				}
				data, err := fetchBlob(ctx, client, baseURL, reposDir, r)
				if err != nil {
					setErr(err)
					return
				}
				mu.Lock()
				blobs[r.key] = data
				mu.Unlock()
				n := done.Add(1)
				if opts.Logf != nil && (n%100 == 0 || int(n) == len(reqs)) {
					opts.Logf("benchdata: fetched %d/%d blobs", n, len(reqs))
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return "", firstErr
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	getBlob := func(repo, ref, file string, size int) []byte {
		if size == 0 {
			return nil
		}
		return blobs[blobKey{repo: repo, ref: ref, file: file}]
	}

	if err := writeCorpusArchive(corpusPath, m, getBlob); err != nil {
		return "", err
	}
	return corpusPath, nil
}

func fetchBlob(ctx context.Context, client *http.Client, baseURL, reposDir string, r blobReq) ([]byte, error) {
	// Fast offline path: read from local bare clone if present.
	if reposDir != "" {
		gitDir := filepath.Join(reposDir, r.key.repo+".git")
		if fi, err := os.Stat(gitDir); err == nil && fi.IsDir() {
			cmd := exec.CommandContext(ctx, "git", "--git-dir", gitDir, "cat-file", "blob", r.key.ref+":"+r.key.file)
			data, err := cmd.Output()
			if err == nil {
				if err := verifyBlob(data, r); err == nil {
					return data, nil
				}
			} else if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}

	// Build raw.githubusercontent.com URL with per-segment path escaping.
	segs := strings.Split(r.key.file, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	rawURL := fmt.Sprintf("%s/%s/%s/%s", strings.TrimRight(baseURL, "/"), r.slug, r.key.ref, strings.Join(segs, "/"))

	var lastErr error
	for attempt := range 4 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(1<<attempt) * 250 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("GET %s: %w", rawURL, err)
			continue
		}
		data, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("GET %s: HTTP %d", rawURL, resp.StatusCode)
			if resp.StatusCode == http.StatusNotFound {
				return nil, lastErr
			}
			continue
		}
		if readErr != nil {
			lastErr = fmt.Errorf("reading %s: %w", rawURL, readErr)
			continue
		}
		if err := verifyBlob(data, r); err != nil {
			return nil, fmt.Errorf("%s: %w", rawURL, err)
		}
		return data, nil
	}
	return nil, lastErr
}

func verifyBlob(data []byte, r blobReq) error {
	if len(data) != r.size {
		return fmt.Errorf("size mismatch: got %d, want %d", len(data), r.size)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != r.sha256 {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", got, r.sha256)
	}
	return nil
}

func writeCorpusArchive(corpusPath string, m *manifest, getBlob func(repo, ref, file string, size int) []byte) error {
	f, err := os.CreateTemp(filepath.Dir(corpusPath), ".corpus-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			os.Remove(tmp)
		}
	}()

	gz, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
	if err != nil {
		f.Close()
		return err
	}
	tw := tar.NewWriter(gz)

	writeEntry := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(data)),
		}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	for _, e := range m.Entries {
		xb := getBlob(e.Repo, e.Parent, e.File, e.OldBytes)
		yb := getBlob(e.Repo, e.Commit, e.File, e.NewBytes)
		if err := writeEntry(e.ID+".x", xb); err != nil {
			tw.Close()
			gz.Close()
			f.Close()
			return err
		}
		if err := writeEntry(e.ID+".y", yb); err != nil {
			tw.Close()
			gz.Close()
			f.Close()
			return err
		}
	}

	if err := tw.Close(); err != nil {
		gz.Close()
		f.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, corpusPath); err != nil {
		return err
	}
	tmp = ""
	return nil
}
