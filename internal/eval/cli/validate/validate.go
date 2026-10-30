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
	"sync"
	"sync/atomic"

	"znkr.io/diff"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/flags"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
	"znkr.io/diff/internal/unixtools"
	"znkr.io/diff/textdiff"
)

// Command returns the `validate` command.
func Command() command.Command {
	return command.Command{
		Name:  "validate",
		Short: "Validate unified diffs and parser against the 10k sampled diffs (or -repo).",
		Flags: []command.Flag{flags.Repo, flags.ReposDir, flags.Sample, flags.MaxFiles, flags.MaxFilesPerCommit, flags.Seed},
		Run:   run,
	}
}

func run(ctx context.Context, e *command.Env, _ []string) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	baseCfg := flags.SampleConfigFrom(ctx)

	type target struct {
		name string
		path string
	}
	var targets []target
	if baseCfg.Repo != "" {
		targets = []target{{path: baseCfg.Repo}}
	} else {
		reposDir := flags.ResolvePath(ctx, flags.ReposDir, paths.ReposDir)
		repoList, err := repos.Load(paths.EvalDir)
		if err != nil {
			return err
		}
		targets = make([]target, len(repoList))
		for i, repo := range repoList {
			targets[i] = target{name: repo.Name, path: filepath.Join(reposDir, repo.Name+".git")}
		}
	}

	var estTotal int64
	if baseCfg.MaxFiles > 0 {
		estTotal = int64(len(targets) * baseCfg.MaxFiles)
	}
	task := ui.Start(e, "validate", estTotal)
	defer task.Stop()
	total := 0
	for _, tgt := range targets {
		if err := ctx.Err(); err != nil {
			return task.Fail(err)
		}
		if tgt.name != "" {
			if _, err := os.Stat(tgt.path); err != nil {
				return task.Fail(fmt.Errorf("missing %s (run `go run . setup clone` first)", tgt.path))
			}
			task.SetDetail(tgt.name)
		}
		cfg := baseCfg
		cfg.Repo = tgt.path
		n, err := validateRepo(ctx, cfg, task)
		if err != nil {
			if tgt.name != "" {
				return task.Fail(fmt.Errorf("%s: %w", tgt.name, err))
			}
			return task.Fail(err)
		}
		total += n
	}
	if len(targets) == 1 && targets[0].name == "" {
		task.Done(fmt.Sprintf("%d diffs, 0 failures", total))
	} else {
		task.Done(fmt.Sprintf("%d diffs across %d repos, 0 failures", total, len(targets)))
	}
	return nil
}

func validateRepo(ctx context.Context, cfg repos.SampleConfig, task *ui.Task) (int, error) {
	changes, err := repos.CollectChanges(ctx, cfg)
	if err != nil {
		return 0, err
	}
	if len(changes) == 0 {
		return 0, fmt.Errorf("no diffs collected from %s", cfg.Repo)
	}

	variants := []struct {
		name string
		opts []diff.Option
	}{
		{"default", nil},
		{"minimal", []diff.Option{diff.Minimal()}},
		{"fast", []diff.Option{diff.Fast()}},
		{"context-0", []diff.Option{diff.Context(0)}},
		{"indent-heuristic", []diff.Option{textdiff.IndentHeuristic()}},
	}

	var idx atomic.Int64
	var failures atomic.Int64
	var wg sync.WaitGroup
	workers := max(1, runtime.GOMAXPROCS(0))
	for range workers {
		wg.Go(func() {
			for {
				if ctx.Err() != nil {
					return
				}
				i := int(idx.Add(1) - 1)
				if i >= len(changes) {
					return
				}
				ch := changes[i]
				shortID := ch.CommitID[:min(10, len(ch.CommitID))]
				for _, v := range variants {
					if ctx.Err() != nil {
						return
					}
					unified := textdiff.Unified(ch.Old, ch.New, v.opts...)
					patched, err := unixtools.PatchContext(ctx, ch.Old, unified)
					if err != nil {
						if ctx.Err() != nil {
							return
						}
						task.Errorf("patch [%s] %s:%s: %v", v.name, shortID, ch.Filename, err)
						failures.Add(1)
						continue
					}
					if patched != ch.New {
						task.Errorf("mismatch [%s] %s:%s", v.name, shortID, ch.Filename)
						failures.Add(1)
						continue
					}
					hunks := textdiff.Hunks(ch.Old, ch.New, v.opts...)
					if err := checkParse(unified, hunks); err != nil {
						task.Errorf("parse [%s] %s:%s: %v", v.name, shortID, ch.Filename, err)
						failures.Add(1)
						continue
					}
					if v.name == "default" {
						oldLabel := "a/" + ch.Filename
						newLabel := "b/" + ch.Filename
						hdrOpts := append(slices.Clone(v.opts), textdiff.UnifiedHeader(oldLabel, newLabel))
						withHeader := textdiff.Unified(ch.Old, ch.New, hdrOpts...)
						if err := checkParsePatch(withHeader, oldLabel, newLabel, hunks); err != nil {
							task.Errorf("parse-patch [%s] %s:%s: %v", v.name, shortID, ch.Filename, err)
							failures.Add(1)
							continue
						}
					}
					got, err := textdiff.ApplyHunks(ch.Old, hunks)
					if err != nil {
						task.Errorf("apply [%s] %s:%s: %v", v.name, shortID, ch.Filename, err)
						failures.Add(1)
						continue
					}
					if got != ch.New {
						task.Errorf("apply mismatch [%s] %s:%s", v.name, shortID, ch.Filename)
						failures.Add(1)
						continue
					}
				}
				task.Add(1)
			}
		})
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return len(changes), err
	}
	if n := failures.Load(); n > 0 {
		return len(changes), fmt.Errorf("%d validation failure(s)", n)
	}
	return len(changes), nil
}

func checkParse(unified string, hunks []textdiff.Hunk[string]) error {
	got, err := textdiff.ParseHunks(unified)
	if err != nil {
		return fmt.Errorf("parsing unified diff: %v", err)
	}
	if len(got) != len(hunks) || (len(got) > 0 && !reflect.DeepEqual(got, hunks)) {
		return fmt.Errorf("parsed hunks differ from Hunks")
	}
	return nil
}

func checkParsePatch(patch, oldLabel, newLabel string, hunks []textdiff.Hunk[string]) error {
	got, err := textdiff.ParsePatch(patch)
	if err != nil {
		return fmt.Errorf("parsing patch: %w", err)
	}
	if len(hunks) == 0 {
		if len(got.Files) != 0 {
			return fmt.Errorf("parsed %d files for empty diff, expected 0", len(got.Files))
		}
		return nil
	}
	if len(got.Files) != 1 {
		return fmt.Errorf("parsed %d files, expected 1", len(got.Files))
	}
	f := got.Files[0]
	if f.X != oldLabel || f.Y != newLabel {
		return fmt.Errorf("parsed labels (%q, %q), want (%q, %q)", f.X, f.Y, oldLabel, newLabel)
	}
	if len(f.Hunks) != len(hunks) || (len(f.Hunks) > 0 && !reflect.DeepEqual(f.Hunks, hunks)) {
		return fmt.Errorf("parsed patch hunks differ from Hunks")
	}
	return nil
}
