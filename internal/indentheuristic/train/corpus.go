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
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// sliderRecord is a single human-rated slider from Michael Haggerty's
// diff-slider-tools corpus (cached as gzipped JSONL).
type sliderRecord struct {
	Repo        string   `json:"repo"`
	OldRef      string   `json:"old_ref"`
	NewRef      string   `json:"new_ref"`
	Path        string   `json:"path"`
	Prefix      string   `json:"prefix"`
	CanonLine   int      `json:"canon_line"`
	HumanShifts []int    `json:"human_shifts"`
	Lines       []string `json:"lines"`
	WindowStart int      `json:"window_start"`
	FileLen     int      `json:"file_len"`
	GroupStart  int      `json:"group_start"`
	GroupEnd    int      `json:"group_end"`
	MinEnd      int      `json:"min_end"`
}

func (r *sliderRecord) groupLen() int { return r.GroupEnd - r.GroupStart }

func (r *sliderRecord) minCandidateEnd() int {
	return max(r.MinEnd, r.GroupEnd-r.groupLen()-1, r.GroupEnd-100)
}

func (r *sliderRecord) acceptsEnd(end int) bool {
	return slices.Contains(r.HumanShifts, end-r.GroupEnd)
}

type sourceFile struct {
	Repo string
	Path string
	Data []byte
}

// holdoutRepos lists the 9 repositories reserved for blind out-of-sample
// validation during development (20 exploration repos vs 9 holdout repos).
var holdoutRepos = map[string]bool{
	"ant":        true,
	"corefx":     true,
	"couchdb":    true,
	"docker":     true,
	"gitflow":    true,
	"ipython":    true,
	"magit":      true,
	"nodejs":     true,
	"tensorflow": true,
}

func defaultCacheDir() (string, error) {
	if env := os.Getenv("ZNKR_DIFF_READABILITY_CACHE"); env != "" {
		return env, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "znkr.io-diff", "readability"), nil
}

func loadSliderCache(path string) ([]sliderRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	var recs []sliderRecord
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		var r sliderRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("decode slider record: %w", err)
		}
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return recs, nil
}

// fileLangFamily maps a file path extension to its syntactic family for
// Leave-One-Language-Family-Out (LOLFO) validation.
func fileLangFamily(path string) string {
	ext := strings.ToLower(filepath.Ext(filepath.Base(path)))
	switch ext {
	case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".m", ".mm",
		".go", ".rs", ".java", ".cs", ".swift", ".scala", ".kt", ".kts",
		".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".es6",
		".php", ".css", ".scss", ".less", ".pl", ".pm", ".t", ".zig", ".dart", ".json":
		return "c-brace"
	case ".py", ".pyi", ".hs", ".lhs", ".yml", ".yaml", ".coffee", ".pug", ".jade", ".haml", ".sass", ".nim":
		return "indent"
	case ".rb", ".rake", ".gemspec", ".erb", ".sh", ".bash", ".zsh", ".ksh", ".lua", ".ex", ".exs", ".jl", ".f90", ".f95":
		return "keyword-end"
	default:
		return "other"
	}
}

// isStrictGenerated reports whether path/data is unmistakably machine-generated
// or minified (exact generated filename suffixes, minified lines, or codegen
// banners in the first 5 non-empty lines). Hand-written vendored libraries are
// not excluded.
func isStrictGenerated(path string, data []byte) bool {
	lp := strings.ToLower(path)
	base := filepath.Base(lp)
	if strings.HasSuffix(base, ".min.js") || strings.HasSuffix(base, ".min.css") ||
		strings.HasSuffix(base, ".pb.go") || strings.HasSuffix(base, "_pb2.py") ||
		strings.HasSuffix(base, ".g.cs") || strings.HasSuffix(base, ".designer.cs") ||
		strings.HasSuffix(base, ".generated.go") || strings.HasSuffix(base, "_gen.go") ||
		strings.HasSuffix(base, ".po") || strings.HasSuffix(base, ".pot") ||
		base == "configure" || base == "package-lock.json" ||
		base == "yarn.lock" || base == "cargo.lock" || base == "go.sum" ||
		strings.Contains(base, ".bundle.") {
		return true
	}
	linesChecked := 0
	for ln := range bytes.SplitSeq(data, []byte{'\n'}) {
		tr := bytes.ToLower(bytes.TrimSpace(ln))
		if len(tr) == 0 {
			continue
		}
		linesChecked++
		if linesChecked > 5 {
			break
		}
		if bytes.Contains(tr, []byte("code generated")) ||
			bytes.Contains(tr, []byte("do not edit")) ||
			bytes.Contains(tr, []byte("generated by")) ||
			bytes.Contains(tr, []byte("automatically generated")) ||
			bytes.Contains(tr, []byte("@generated")) ||
			bytes.Contains(tr, []byte("this file was generated")) {
			return true
		}
	}
	nLines, maxLen := 0, 0
	for ln := range bytes.SplitSeq(data, []byte{'\n'}) {
		nLines++
		if len(ln) > maxLen {
			maxLen = len(ln)
		}
	}
	if maxLen > 2000 && len(data)/max(1, nLines) > 200 {
		return true
	}
	if nLines <= 5 && len(data) > 4000 {
		return true
	}
	return false
}

// loadCachedMultiRepoFiles reads up to maxPerRepo evenly-spaced full source
// files from the locally cached bare git repositories (zero network access).
func loadCachedMultiRepoFiles(recs []sliderRecord, cacheDir string, maxPerRepo int) []sourceFile {
	if maxPerRepo <= 0 {
		maxPerRepo = 20
	}
	type blobRef struct {
		repo, path, oldRef string
	}
	byRepo := map[string][]blobRef{}
	seen := map[string]bool{}
	for i := range recs {
		r := &recs[i]
		if r.OldRef == "" {
			continue
		}
		key := r.Repo + "\x00" + r.OldRef
		if seen[key] {
			continue
		}
		seen[key] = true
		byRepo[r.Repo] = append(byRepo[r.Repo], blobRef{r.Repo, r.Path, r.OldRef})
	}
	repos := make([]string, 0, len(byRepo))
	for repo := range byRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)

	var files []sourceFile
	for _, repo := range repos {
		refs := byRepo[repo]
		var chosen []blobRef
		if len(refs) <= maxPerRepo {
			chosen = refs
		} else {
			for k := range maxPerRepo {
				chosen = append(chosen, refs[k*len(refs)/maxPerRepo])
			}
		}
		specs := make([]string, len(chosen))
		for i, pr := range chosen {
			specs[i] = pr.oldRef
		}
		bareDir := filepath.Join(cacheDir, "repos", repo+".git")
		blobs := batchReadLocalBlobs(bareDir, specs)
		for _, pr := range chosen {
			b := blobs[pr.oldRef]
			if len(b) == 0 || len(b) > 512<<10 || isStrictGenerated(pr.path, b) {
				continue
			}
			files = append(files, sourceFile{Repo: repo, Path: pr.path, Data: b})
		}
	}
	return files
}

// loadExtraCloserFiles loads supplementary Explore-only Lisp and HTML files
// from <cacheDir>/extra-repos/*.git when present (zero network access; returns
// nil if extra-repos does not exist).
func loadExtraCloserFiles(cacheDir string, maxPerRepo int) []sourceFile {
	extraDir := filepath.Join(cacheDir, "extra-repos")
	entries, err := os.ReadDir(extraDir)
	if err != nil {
		return nil
	}
	if maxPerRepo <= 0 {
		maxPerRepo = 30
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(e.Name(), ".git") {
			names = append(names, strings.TrimSuffix(e.Name(), ".git"))
		}
	}
	sort.Strings(names)

	var files []sourceFile
	for _, repo := range names {
		if holdoutRepos[repo] {
			continue
		}
		bareDir := filepath.Join(extraDir, repo+".git")
		cmd := exec.Command("git", "--git-dir="+bareDir, "ls-tree", "-r", "--full-tree", "HEAD")
		out, err := cmd.Output()
		if err != nil {
			continue
		}
		type ref struct{ hash, path string }
		var refs []ref
		sc := bufio.NewScanner(bytes.NewReader(out))
		sc.Buffer(make([]byte, 0, 256<<10), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			tab := strings.IndexByte(line, '\t')
			if tab < 0 {
				continue
			}
			fields := strings.Fields(line[:tab])
			if len(fields) < 3 || fields[1] != "blob" {
				continue
			}
			p := line[tab+1:]
			ext := strings.ToLower(filepath.Ext(filepath.Base(p)))
			switch ext {
			case ".el", ".lisp", ".cl", ".html", ".htm":
				refs = append(refs, ref{fields[2], p})
			}
		}
		if len(refs) == 0 {
			continue
		}
		target := maxPerRepo * 3 / 2
		var chosen []ref
		if len(refs) <= target {
			chosen = refs
		} else {
			for k := range target {
				chosen = append(chosen, refs[k*len(refs)/target])
			}
		}
		specs := make([]string, len(chosen))
		for i, r := range chosen {
			specs[i] = r.hash
		}
		blobs := batchReadLocalBlobs(bareDir, specs)
		added := 0
		for _, r := range chosen {
			b := blobs[r.hash]
			if len(b) == 0 || len(b) > 256<<10 || isStrictGenerated(r.path, b) {
				continue
			}
			files = append(files, sourceFile{Repo: repo, Path: r.path, Data: b})
			added++
			if added >= maxPerRepo {
				break
			}
		}
	}
	return files
}

type filePair struct {
	Repo string
	Path string
	Old  []byte
	New  []byte
}

// loadCachedMultiRepoPairs reads up to maxPerRepo real modified (Old, New) file
// pairs per cached bare repository.
func loadCachedMultiRepoPairs(recs []sliderRecord, cacheDir string, maxPerRepo int) []filePair {
	if maxPerRepo <= 0 {
		maxPerRepo = 20
	}
	type pairRef struct {
		repo, path, oldRef, newRef string
	}
	byRepo := map[string][]pairRef{}
	seen := map[string]bool{}
	for i := range recs {
		r := &recs[i]
		if r.OldRef == "" || r.NewRef == "" {
			continue
		}
		key := r.Repo + "\x00" + r.OldRef + "\x00" + r.NewRef
		if seen[key] {
			continue
		}
		seen[key] = true
		byRepo[r.Repo] = append(byRepo[r.Repo], pairRef{r.Repo, r.Path, r.OldRef, r.NewRef})
	}
	repos := make([]string, 0, len(byRepo))
	for repo := range byRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)

	var pairs []filePair
	for _, repo := range repos {
		refs := byRepo[repo]
		var chosen []pairRef
		if len(refs) <= maxPerRepo {
			chosen = refs
		} else {
			for k := range maxPerRepo {
				chosen = append(chosen, refs[k*len(refs)/maxPerRepo])
			}
		}
		specs := make([]string, 0, 2*len(chosen))
		for _, pr := range chosen {
			specs = append(specs, pr.oldRef, pr.newRef)
		}
		bareDir := filepath.Join(cacheDir, "repos", repo+".git")
		blobs := batchReadLocalBlobs(bareDir, specs)
		for _, pr := range chosen {
			oldB, ok1 := blobs[pr.oldRef]
			newB, ok2 := blobs[pr.newRef]
			if !ok1 || !ok2 || len(oldB) == 0 || len(newB) == 0 || len(oldB) > 512<<10 || len(newB) > 512<<10 {
				continue
			}
			pairs = append(pairs, filePair{Repo: repo, Path: pr.path, Old: oldB, New: newB})
		}
	}
	return pairs
}

// loadExtraRepoPairs reads modified (Old, New) file pairs from supplementary
// Explore-only bare git repositories under <cacheDir>/extra-repos/*.git when
// present (zero network access; returns nil if extra-repos does not exist).
func loadExtraRepoPairs(cacheDir string, maxPairsPerRepo int) []filePair {
	extraDir := filepath.Join(cacheDir, "extra-repos")
	entries, err := os.ReadDir(extraDir)
	if err != nil {
		return nil
	}
	if maxPairsPerRepo <= 0 {
		maxPairsPerRepo = 200
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(e.Name(), ".git") {
			names = append(names, strings.TrimSuffix(e.Name(), ".git"))
		}
	}
	sort.Strings(names)

	var pairs []filePair
	for _, repo := range names {
		if holdoutRepos[repo] {
			continue
		}
		bareDir := filepath.Join(extraDir, repo+".git")
		cmd := exec.Command("git", "--git-dir="+bareDir, "log", "--no-merges", "--raw", "--no-abbrev", "--no-renames",
			"-n800", "--format=")
		out, err := cmd.Output()
		if err != nil {
			continue
		}
		var extOK func(ext string) bool
		switch {
		case strings.Contains(repo, "html") || strings.HasPrefix(repo, "mdn-"):
			extOK = func(ext string) bool { return ext == ".html" || ext == ".htm" }
		case repo == "projectile" || repo == "flycheck" || repo == "cl-ppcre":
			extOK = func(ext string) bool { return ext == ".el" || ext == ".lisp" || ext == ".cl" }
		case repo == "flask":
			extOK = func(ext string) bool { return ext == ".py" }
		case repo == "rubocop":
			extOK = func(ext string) bool { return ext == ".rb" }
		}

		type ref struct{ oldHash, newHash, path string }
		var refs []ref
		seen := map[string]bool{}
		sc := bufio.NewScanner(bytes.NewReader(out))
		sc.Buffer(make([]byte, 0, 256<<10), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, ":") {
				continue
			}
			tab := strings.IndexByte(line, '\t')
			if tab < 0 {
				continue
			}
			meta := strings.Fields(line[1:tab])
			if len(meta) < 5 || meta[4] != "M" {
				continue
			}
			p := line[tab+1:]
			if extOK != nil {
				ext := strings.ToLower(filepath.Ext(filepath.Base(p)))
				if !extOK(ext) {
					continue
				}
			}
			oldH, newH := meta[2], meta[3]
			key := oldH + "\x00" + newH
			if seen[key] {
				continue
			}
			seen[key] = true
			refs = append(refs, ref{oldH, newH, p})
		}
		if len(refs) == 0 {
			continue
		}
		target := maxPairsPerRepo * 3 / 2
		var chosen []ref
		if len(refs) <= target {
			chosen = refs
		} else {
			for k := range target {
				chosen = append(chosen, refs[k*len(refs)/target])
			}
		}
		specs := make([]string, 0, 2*len(chosen))
		for _, r := range chosen {
			specs = append(specs, r.oldHash, r.newHash)
		}
		blobs := batchReadLocalBlobs(bareDir, specs)
		added := 0
		for _, r := range chosen {
			oldB, ok1 := blobs[r.oldHash]
			newB, ok2 := blobs[r.newHash]
			if !ok1 || !ok2 || len(oldB) == 0 || len(newB) == 0 || len(oldB) > 256<<10 || len(newB) > 256<<10 {
				continue
			}
			if isStrictGenerated(r.path, oldB) {
				continue
			}
			pairs = append(pairs, filePair{Repo: repo, Path: r.path, Old: oldB, New: newB})
			added++
			if added >= maxPairsPerRepo {
				break
			}
		}
	}
	return pairs
}

func batchReadLocalBlobs(bareRepoDir string, specs []string) map[string][]byte {
	out := make(map[string][]byte, len(specs))
	if len(specs) == 0 {
		return out
	}
	if _, err := os.Stat(bareRepoDir); err != nil {
		return out
	}
	var stdinBuf bytes.Buffer
	uniq := make([]string, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for _, s := range specs {
		if s != "" && !seen[s] {
			seen[s] = true
			uniq = append(uniq, s)
			stdinBuf.WriteString(s)
			stdinBuf.WriteByte('\n')
		}
	}
	cmd := exec.Command("git", "-C", bareRepoDir, "cat-file", "--batch")
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	cmd.Stdin = &stdinBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return out
	}
	if err := cmd.Start(); err != nil {
		return out
	}
	br := bufio.NewReaderSize(stdout, 1<<20)
	for _, spec := range uniq {
		hdr, err := br.ReadString('\n')
		if err != nil {
			break
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		if strings.HasSuffix(hdr, " missing") {
			continue
		}
		parts := strings.Fields(hdr)
		if len(parts) < 3 {
			break
		}
		sz, err := strconv.Atoi(parts[2])
		if err != nil || sz < 0 {
			break
		}
		data := make([]byte, sz)
		if _, err := io.ReadFull(br, data); err != nil {
			break
		}
		_, _ = br.ReadByte() // trailing newline after blob
		if parts[1] == "blob" {
			out[spec] = data
		}
	}
	_ = cmd.Wait()
	return out
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	var out []string
	start := 0
	for i := range len(data) {
		if data[i] == '\n' {
			out = append(out, string(data[start:i+1]))
			start = i + 1
		}
	}
	if start < len(data) {
		out = append(out, string(data[start:]))
	}
	return out
}
