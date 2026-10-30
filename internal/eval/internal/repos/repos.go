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

// Package repos provides shared repository layout, deterministic commit/file
// sampling, and subprocess helpers used across eval subcommands.
package repos

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/eval/internal/git"
)

// Spec describes one repository in repos.json.
type Spec struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Depth int    `json:"depth"`
}

// Paths holds the resolved workspace and default output directories.
type Paths struct {
	RepoRoot   string
	EvalDir    string
	FFIDir     string
	BuildDir   string
	ResultsDir string
	ReposDir   string
	Manifest   string
}

// ResolvePaths locates the repository root from the current working directory
// and resolves default eval directories.
func ResolvePaths() (Paths, error) {
	wd, err := os.Getwd()
	if err != nil {
		return Paths{}, err
	}
	repoRoot, err := benchdata.RepoRoot(wd)
	if err != nil {
		return Paths{}, fmt.Errorf("locating repo root: %w", err)
	}
	evalDir := filepath.Join(repoRoot, "internal", "eval")
	cacheBase, err := os.UserCacheDir()
	if err != nil {
		cacheBase = os.TempDir()
	}
	return Paths{
		RepoRoot:   repoRoot,
		EvalDir:    evalDir,
		FFIDir:     filepath.Join(evalDir, "internal", "impls", "ffi"),
		BuildDir:   filepath.Join(evalDir, "build"),
		ResultsDir: filepath.Join(evalDir, "results"),
		ReposDir:   filepath.Join(cacheBase, "znkr.io-diff", "repos"),
		Manifest:   filepath.Join(evalDir, "corpus.json"),
	}, nil
}

// Load reads and parses repos.json from evalDir.
func Load(evalDir string) ([]Spec, error) {
	data, err := os.ReadFile(filepath.Join(evalDir, "repos.json"))
	if err != nil {
		return nil, err
	}
	var repos []Spec
	if err := json.Unmarshal(data, &repos); err != nil {
		return nil, err
	}
	return repos, nil
}

// SampleConfig controls deterministic commit and file sampling.
type SampleConfig struct {
	Repo              string
	Sample            int
	MaxFiles          int
	MaxFilesPerCommit int
	Seed              uint64
}

// Change holds one sampled modified text file diff.
type Change struct {
	CommitID string
	Filename string
	Old, New string
}

// IsZeroOID reports whether id is a non-empty all-zero git object ID.
func IsZeroOID(id string) bool {
	if len(id) == 0 {
		return false
	}
	for i := range len(id) {
		if id[i] != '0' {
			return false
		}
	}
	return true
}

// IsBinaryOrNonUTF8 reports whether s contains a NUL byte or invalid UTF-8.
func IsBinaryOrNonUTF8(s string) bool {
	if strings.IndexByte(s, 0) >= 0 {
		return true
	}
	return !utf8.ValidString(s)
}

// SampleCommits drops the oldest commit (in case of a shallow boundary) and
// deterministically samples up to sample commits.
func SampleCommits(commitIDs []string, sample int, seed uint64) []string {
	if len(commitIDs) > 1 {
		commitIDs = commitIDs[:len(commitIDs)-1]
	}
	if sample > 0 && sample < len(commitIDs) {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		rng.Shuffle(len(commitIDs), func(i, j int) {
			commitIDs[i], commitIDs[j] = commitIDs[j], commitIDs[i]
		})
		commitIDs = commitIDs[:sample]
	}
	return commitIDs
}

// OrderCommitFiles filters out newly added/deleted files and archive/object
// files, sorts deterministically by path, and shuffles when maxPerCommit > 0.
func OrderCommitFiles(files []git.FileDiff, maxPerCommit int, seed uint64, commitIdx int) []git.FileDiff {
	out := make([]git.FileDiff, 0, len(files))
	for _, f := range files {
		if IsZeroOID(f.OldID) || IsZeroOID(f.NewID) {
			continue
		}
		if strings.HasSuffix(f.Name, ".zip") || strings.HasSuffix(f.Name, ".syso") {
			continue
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b git.FileDiff) int { return strings.Compare(a.Name, b.Name) })
	if maxPerCommit > 0 && len(out) > 1 {
		rng := rand.New(rand.NewPCG(seed^0x2545f4914f6cdd1d, uint64(commitIdx+1)))
		rng.Shuffle(len(out), func(i, j int) {
			out[i], out[j] = out[j], out[i]
		})
	}
	return out
}

// CollectChanges deterministically samples modified text diffs from cfg.Repo,
// prefetching blobs in waves on partial clones, and closes git before returning.
func CollectChanges(cfg SampleConfig) ([]Change, error) {
	repo, err := git.Open(cfg.Repo)
	if err != nil {
		return nil, fmt.Errorf("opening git repository: %v", err)
	}
	defer repo.Close()

	commitIDs, err := repo.RevList()
	if err != nil {
		return nil, fmt.Errorf("reading rev-list: %v", err)
	}
	commitIDs = SampleCommits(commitIDs, cfg.Sample, cfg.Seed)

	type commitCandidates struct {
		cid   string
		files []git.FileDiff
	}

	var collected []Change
	if cfg.MaxFiles > 0 {
		collected = make([]Change, 0, cfg.MaxFiles)
	}
	isPartial := repo.IsPartial()
	for cidx := 0; cidx < len(commitIDs) && (cfg.MaxFiles <= 0 || len(collected) < cfg.MaxFiles); {
		waveTarget := 1
		if isPartial {
			if cfg.MaxFiles > 0 {
				rem := cfg.MaxFiles - len(collected)
				waveTarget = rem + max(64, rem/4)
			} else {
				waveTarget = 1000
			}
		}

		var wave []commitCandidates
		var prefetchOIDs []string
		waveFiles := 0
		for cidx < len(commitIDs) && (len(wave) == 0 || waveFiles < waveTarget) {
			cid := commitIDs[cidx]
			rawFiles, err := repo.DiffTreeRaw(cid)
			cidx++
			if err != nil {
				continue
			}
			files := OrderCommitFiles(rawFiles, cfg.MaxFilesPerCommit, cfg.Seed, cidx-1)
			if len(files) == 0 {
				continue
			}
			wave = append(wave, commitCandidates{cid: cid, files: files})
			take := len(files)
			if cfg.MaxFilesPerCommit > 0 && take > cfg.MaxFilesPerCommit {
				take = cfg.MaxFilesPerCommit
			}
			waveFiles += take
			if isPartial {
				limit := len(files)
				if cfg.MaxFilesPerCommit > 0 {
					limit = min(len(files), cfg.MaxFilesPerCommit+1)
				}
				for _, f := range files[:limit] {
					prefetchOIDs = append(prefetchOIDs, f.OldID, f.NewID)
				}
			}
		}

		if isPartial && len(prefetchOIDs) > 0 {
			if err := repo.PrefetchBlobs(prefetchOIDs); err != nil {
				fmt.Fprintf(os.Stderr, "warning: prefetch blobs failed (falling back to lazy fetch): %v\n", err)
			}
		}

		for _, cc := range wave {
			if cfg.MaxFiles > 0 && len(collected) >= cfg.MaxFiles {
				break
			}
			cid, files := cc.cid, cc.files
			if cfg.MaxFilesPerCommit <= 0 {
				batch := make([]Change, len(files))
				var wg sync.WaitGroup
				for i, f := range files {
					wg.Add(1)
					idx, fname := i, f.Name
					repo.Read([]string{f.OldID, f.NewID}, func(res []string) {
						batch[idx] = Change{CommitID: cid, Filename: fname, Old: res[0], New: res[1]}
						wg.Done()
					})
				}
				wg.Wait()
				for _, ch := range batch {
					if ch.Old == "" || ch.New == "" || ch.Old == ch.New || IsBinaryOrNonUTF8(ch.Old) || IsBinaryOrNonUTF8(ch.New) {
						continue
					}
					collected = append(collected, ch)
					if cfg.MaxFiles > 0 && len(collected) >= cfg.MaxFiles {
						break
					}
				}
				continue
			}

			emitted := 0
			for pos := 0; pos < len(files) && emitted < cfg.MaxFilesPerCommit; {
				if cfg.MaxFiles > 0 && len(collected) >= cfg.MaxFiles {
					break
				}
				need := cfg.MaxFilesPerCommit - emitted
				end := min(len(files), pos+need)
				chunk := files[pos:end]
				pos = end

				batch := make([]Change, len(chunk))
				var wg sync.WaitGroup
				for i, f := range chunk {
					wg.Add(1)
					idx, fname := i, f.Name
					repo.Read([]string{f.OldID, f.NewID}, func(res []string) {
						batch[idx] = Change{CommitID: cid, Filename: fname, Old: res[0], New: res[1]}
						wg.Done()
					})
				}
				wg.Wait()
				for _, ch := range batch {
					if ch.Old == "" || ch.New == "" || ch.Old == ch.New || IsBinaryOrNonUTF8(ch.Old) || IsBinaryOrNonUTF8(ch.New) {
						continue
					}
					collected = append(collected, ch)
					emitted++
					if emitted >= cfg.MaxFilesPerCommit || (cfg.MaxFiles > 0 && len(collected) >= cfg.MaxFiles) {
						break
					}
				}
			}
		}
	}
	return collected, nil
}

// CountLines returns the number of lines in s.
func CountLines(s string) int {
	n := strings.Count(s, "\n")
	if len(s) > 0 && s[len(s)-1] != '\n' {
		n++
	}
	return n
}

// TrimmedLines returns the line counts of old and new after stripping common
// prefix and suffix lines.
func TrimmedLines(old, new string) (int, int) {
	for len(old) > 0 && len(new) > 0 {
		oi := strings.IndexByte(old, '\n')
		ni := strings.IndexByte(new, '\n')
		ol := len(old)
		if oi >= 0 {
			ol = oi + 1
		}
		nl := len(new)
		if ni >= 0 {
			nl = ni + 1
		}
		if ol != nl || old[:ol] != new[:nl] {
			break
		}
		old = old[ol:]
		new = new[nl:]
	}
	for len(old) > 0 && len(new) > 0 {
		oStart := strings.LastIndexByte(old[:len(old)-1], '\n') + 1
		nStart := strings.LastIndexByte(new[:len(new)-1], '\n') + 1
		if old[oStart:] != new[nStart:] {
			break
		}
		old = old[:oStart]
		new = new[:nStart]
	}
	return CountLines(old), CountLines(new)
}

// RunCmd executes name with args, streaming stdout/stderr to the current process.
func RunCmd(dir string, extraEnv []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// RunCmdTee executes name with args, teeing stdout to both os.Stdout and outPath.
func RunCmdTee(dir, outPath string, name string, args ...string) error {
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout = io.MultiWriter(os.Stdout, f)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// RunCmdQuiet executes name with args without streaming stdout/stderr,
// returning combined output in the error if the command fails.
func RunCmdQuiet(dir string, extraEnv []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w\n%s", err, msg)
		}
		return err
	}
	return nil
}

// RunCmdToFile executes name with args, writing stdout to outPath and
// returning stderr in the error if the command fails.
func RunCmdToFile(dir, outPath string, name string, args ...string) error {
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	var werr strings.Builder
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout = f
	cmd.Stderr = &werr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(werr.String()); msg != "" {
			return fmt.Errorf("%w\n%s", err, msg)
		}
		return err
	}
	return f.Close()
}

// CmdFirstLine executes name with args and returns the first line of output, or
// "" on error.
func CmdFirstLine(name string, args ...string) string {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line
}

// CopyFile copies src to dst with mode 0o644.
func CopyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
