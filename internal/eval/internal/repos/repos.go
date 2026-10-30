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
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

func isBinaryOrNonUTF8(s string) bool {
	return strings.IndexByte(s, 0) >= 0 || !utf8.ValidString(s)
}

func sampleCommits(commitIDs []string, sample int, seed uint64) []string {
	out := slices.Clone(commitIDs)
	if sample > 0 {
		if len(out) > 1 {
			rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
			rng.Shuffle(len(out), func(i, j int) {
				out[i], out[j] = out[j], out[i]
			})
		}
		if sample < len(out) {
			out = out[:sample]
		}
	}
	return out
}

func orderCommitFiles(files []git.FileDiff, maxPerCommit int, seed uint64, commitIdx int) []git.FileDiff {
	out := make([]git.FileDiff, 0, len(files))
	for _, f := range files {
		if f.OldID == "" || f.NewID == "" || f.OldID == f.NewID {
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

// StreamChanges deterministically samples modified text diffs from cfg.Repo,
// prefetching blobs in waves on partial clones, and passes each change to fn
// if non-nil. It returns the number of emitted changes.
func StreamChanges(ctx context.Context, cfg SampleConfig, fn func(Change)) (int, error) {
	repo, err := git.Open(ctx, cfg.Repo)
	if err != nil {
		return 0, fmt.Errorf("opening git repository: %w", err)
	}

	commitIDs, err := repo.RevList(ctx)
	if err != nil {
		return 0, fmt.Errorf("reading rev-list: %w", err)
	}
	commitIDs = sampleCommits(commitIDs, cfg.Sample, cfg.Seed)

	type commitState struct {
		cid     string
		files   []git.FileDiff
		limit   int
		pos     int
		results []Change
	}
	type pendingSpan struct {
		idx      int
		start    int
		end      int
		oidStart int
	}

	const maxDiffBatch = 512
	var (
		cachedDiffs map[string][]git.FileDiff
		cachedEnd   int
		count       int
	)

	diffFiles := func(cidx int) ([]git.FileDiff, error) {
		if cidx >= cachedEnd {
			batchSize := min(len(commitIDs)-cidx, maxDiffBatch)
			if cfg.MaxFiles > 0 {
				rem := cfg.MaxFiles - count
				est := rem
				if cfg.MaxFilesPerCommit > 0 {
					est = (rem + cfg.MaxFilesPerCommit - 1) / cfg.MaxFilesPerCommit
				}
				batchSize = min(batchSize, max(64, est*2))
			}
			batch := commitIDs[cidx : cidx+batchSize]
			var err error
			cachedDiffs, err = repo.DiffTree(ctx, batch)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, fmt.Errorf("diff-tree batch: %w", err)
			}
			cachedEnd = cidx + batchSize
		}
		return cachedDiffs[commitIDs[cidx]], nil
	}

	for cidx := 0; cidx < len(commitIDs); {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		waveTarget := 1000
		if cfg.MaxFiles > 0 {
			rem := cfg.MaxFiles - count
			waveTarget = rem + max(64, rem/4)
		}

		var wave []commitState
		for waveFiles := 0; cidx < len(commitIDs) && (len(wave) == 0 || waveFiles < waveTarget); {
			if err := ctx.Err(); err != nil {
				return count, err
			}
			rawFiles, err := diffFiles(cidx)
			if err != nil {
				return count, err
			}
			cid := commitIDs[cidx]
			files := orderCommitFiles(rawFiles, cfg.MaxFilesPerCommit, cfg.Seed, cidx)
			cidx++
			if len(files) == 0 {
				continue
			}
			limit := len(files)
			if cfg.MaxFilesPerCommit > 0 && limit > cfg.MaxFilesPerCommit {
				limit = cfg.MaxFilesPerCommit
			}
			wave = append(wave, commitState{cid: cid, files: files, limit: limit})
			waveFiles += limit
		}

		for next := 0; next < len(wave); {
			if err := ctx.Err(); err != nil {
				return count, err
			}
			var spans []pendingSpan
			var roundOIDs []string
			for i := next; i < len(wave); i++ {
				cs := &wave[i]
				need := cs.limit - len(cs.results)
				if need <= 0 || cs.pos >= len(cs.files) {
					continue
				}
				end := min(len(cs.files), cs.pos+need)
				oidStart := len(roundOIDs)
				for _, f := range cs.files[cs.pos:end] {
					roundOIDs = append(roundOIDs, f.OldID, f.NewID)
				}
				spans = append(spans, pendingSpan{idx: i, start: cs.pos, end: end, oidStart: oidStart})
				cs.pos = end
			}
			if len(spans) > 0 {
				blobs, err := repo.Read(ctx, roundOIDs)
				if err != nil {
					return count, err
				}
				for _, sp := range spans {
					cs := &wave[sp.idx]
					for i, f := range cs.files[sp.start:sp.end] {
						oldBlob, newBlob := blobs[sp.oidStart+2*i], blobs[sp.oidStart+2*i+1]
						if oldBlob == "" || newBlob == "" || oldBlob == newBlob || isBinaryOrNonUTF8(oldBlob) || isBinaryOrNonUTF8(newBlob) {
							continue
						}
						cs.results = append(cs.results, Change{CommitID: cs.cid, Filename: f.Name, Old: oldBlob, New: newBlob})
					}
				}
			}
			for ; next < len(wave); next++ {
				cs := &wave[next]
				if len(cs.results) < cs.limit && cs.pos < len(cs.files) {
					break
				}
				for _, ch := range cs.results {
					if fn != nil {
						fn(ch)
					}
					count++
					if cfg.MaxFiles > 0 && count >= cfg.MaxFiles {
						return count, nil
					}
				}
				cs.results = nil
			}
		}
	}
	return count, nil
}

// CollectChanges deterministically samples modified text diffs from cfg.Repo,
// prefetching blobs in waves on partial clones.
func CollectChanges(ctx context.Context, cfg SampleConfig) ([]Change, error) {
	var collected []Change
	if cfg.MaxFiles > 0 {
		collected = make([]Change, 0, cfg.MaxFiles)
	}
	if _, err := StreamChanges(ctx, cfg, func(ch Change) {
		collected = append(collected, ch)
	}); err != nil {
		return nil, err
	}
	return collected, nil
}

// RunCmdQuiet executes name with args without streaming stdout/stderr,
// returning combined output in the error if the command fails.
func RunCmdQuiet(ctx context.Context, dir string, extraEnv []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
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

// CmdFirstLine executes name with args and returns the first line of stdout, or
// "" on error.
func CmdFirstLine(ctx context.Context, name string, args ...string) string {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line
}
