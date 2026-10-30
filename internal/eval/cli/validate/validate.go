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

// Package validate implements `eval validate`.
package validate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"znkr.io/diff"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/env"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
	"znkr.io/diff/internal/unixtools"
	"znkr.io/diff/textdiff"
)

var (
	flagRepo              = command.StringFlag("repo", "", "single repository path (default: all 25 repos in repos.json)")
	flagReposDir          = command.StringFlag("repos-dir", "", "directory of local bare <repo>.git clones")
	flagSample            = command.IntFlag("sample", 1000, "commits sampled per repository")
	flagMaxFiles          = command.IntFlag("max-files", 400, "max files per repository")
	flagMaxFilesPerCommit = command.IntFlag("max-files-per-commit", 2, "max files per commit")
	flagSeed              = command.Uint64Flag("seed", 42, "RNG seed")
)

// Command returns the `validate` command.
func Command() command.Command {
	return command.Command{
		Name:  "validate",
		Short: "Validate unified diffs and parser against the 10k sampled diffs (or -repo).",
		Flags: []command.Flag{flagRepo, flagReposDir, flagSample, flagMaxFiles, flagMaxFilesPerCommit, flagSeed},
		Run:   run,
	}
}

func run(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	baseCfg := repos.SampleConfig{
		Repo:              command.GetFlag(ctx, flagRepo),
		Sample:            command.GetFlag(ctx, flagSample),
		MaxFiles:          command.GetFlag(ctx, flagMaxFiles),
		MaxFilesPerCommit: command.GetFlag(ctx, flagMaxFilesPerCommit),
		Seed:              command.GetFlag(ctx, flagSeed),
	}

	if baseCfg.Repo != "" {
		task := ui.Start(e.Stdout, "validate", int64(baseCfg.MaxFiles))
		n, err := validateRepo(baseCfg, task)
		if err != nil {
			return task.Fail(err)
		}
		task.Done(fmt.Sprintf("%d diffs, 0 failures", n))
		return nil
	}

	reposDir := command.GetFlag(ctx, flagReposDir)
	if reposDir == "" {
		reposDir = paths.ReposDir
	}
	repoList, err := repos.Load(paths.EvalDir)
	if err != nil {
		return err
	}
	var estTotal int64
	if baseCfg.MaxFiles > 0 {
		estTotal = int64(len(repoList) * baseCfg.MaxFiles)
	}
	task := ui.Start(e.Stdout, "validate", estTotal)
	total := 0
	for _, repo := range repoList {
		repoPath := filepath.Join(reposDir, repo.Name+".git")
		if _, err := os.Stat(repoPath); err != nil {
			return task.Fail(fmt.Errorf("missing %s (run `go run . setup clone` first)", repoPath))
		}
		task.SetDetail(repo.Name)
		cfg := baseCfg
		cfg.Repo = repoPath
		n, err := validateRepo(cfg, task)
		if err != nil {
			return task.Fail(fmt.Errorf("%s: %w", repo.Name, err))
		}
		total += n
	}
	task.Done(fmt.Sprintf("%d diffs across %d repos, 0 failures", total, len(repoList)))
	return nil
}

func validateRepo(cfg repos.SampleConfig, task *ui.Task) (int, error) {
	changes, err := repos.CollectChanges(cfg)
	if err != nil {
		return 0, err
	}
	if cfg.MaxFiles <= 0 {
		task.SetTotal(int64(len(changes)))
	}

	variants := []struct {
		name string
		opts []diff.Option
	}{
		{"default", nil},
		{"minimal", []diff.Option{diff.Minimal()}},
		{"indent-heuristic", []diff.Option{textdiff.IndentHeuristic()}},
	}

	var idx atomic.Int64
	var failures atomic.Int64
	var wg sync.WaitGroup
	workers := max(1, runtime.GOMAXPROCS(0))
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(idx.Add(1) - 1)
				if i >= len(changes) {
					return
				}
				ch := changes[i]
				for _, v := range variants {
					unified := textdiff.Unified(ch.Old, ch.New, v.opts...)
					patched, err := unixtools.Patch(ch.Old, unified)
					if err != nil {
						task.Errorf("patch [%s] %s:%s: %v", v.name, ch.CommitID[:10], ch.Filename, err)
						failures.Add(1)
						continue
					}
					if patched != ch.New {
						task.Errorf("mismatch [%s] %s:%s", v.name, ch.CommitID[:10], ch.Filename)
						failures.Add(1)
						continue
					}
					hunks := textdiff.Hunks(ch.Old, ch.New, v.opts...)
					if err := checkParse(unified, hunks); err != nil {
						task.Errorf("parse [%s] %s:%s: %v", v.name, ch.CommitID[:10], ch.Filename, err)
						failures.Add(1)
						continue
					}
					if got, err := applyHunks(ch.Old, hunks); err != nil || got != ch.New {
						task.Errorf("apply [%s] %s:%s: %v", v.name, ch.CommitID[:10], ch.Filename, err)
						failures.Add(1)
						continue
					}
				}
				task.Add(1)
			}
		}()
	}
	wg.Wait()

	if n := failures.Load(); n > 0 {
		return len(changes), fmt.Errorf("%d validation failure(s)", n)
	}
	return len(changes), nil
}

func checkParse(unified string, hunks []textdiff.Hunk[string]) error {
	files, err := textdiff.ParseUnified(unified, textdiff.ParseHeaderless())
	if err != nil {
		return fmt.Errorf("parsing unified diff: %v", err)
	}
	var got []textdiff.Hunk[string]
	if len(files) == 1 {
		got = files[0].Hunks
	}
	if len(got) != len(hunks) || (len(got) > 0 && !reflect.DeepEqual(got, hunks)) {
		return fmt.Errorf("parsed hunks differ from Hunks")
	}
	return nil
}

func applyHunks(x string, hunks []textdiff.Hunk[string]) (string, error) {
	xl := slices.Collect(strings.Lines(x))
	var b strings.Builder
	pos := 0
	for _, h := range hunks {
		if h.LineNoX < pos || h.LineNoX > h.EndLineNoX || h.EndLineNoX > len(xl) {
			return "", fmt.Errorf("hunk range [%d, %d) invalid for file of %d lines at pos %d", h.LineNoX, h.EndLineNoX, len(xl), pos)
		}
		b.WriteString(strings.Join(xl[pos:h.LineNoX], ""))
		for _, e := range h.Edits {
			if e.Op != diff.Insert {
				if e.LineNoX < 0 || e.LineNoX >= len(xl) {
					return "", fmt.Errorf("edit line %d out of range for file of %d lines", e.LineNoX, len(xl))
				}
				if xl[e.LineNoX] != e.Line {
					return "", fmt.Errorf("line %d is %q, hunk has %q", e.LineNoX, xl[e.LineNoX], e.Line)
				}
			}
			if e.Op != diff.Delete {
				b.WriteString(e.Line)
			}
		}
		pos = h.EndLineNoX
	}
	b.WriteString(strings.Join(xl[pos:], ""))
	return b.String(), nil
}
