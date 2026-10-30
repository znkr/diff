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

// Package setup implements `eval setup [clone|build|all]`.
package setup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"

	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/env"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
)

var (
	flagGo                = command.StringFlag("go", "go", "Go toolchain binary")
	flagCC                = command.StringFlag("cc", "", "C compiler binary (default: $CC or cc)")
	flagReposDir          = command.StringFlag("repos-dir", "", "directory of local bare <repo>.git clones")
	flagManifest          = command.StringFlag("manifest", "", "path to corpus.json")
	flagSample            = command.IntFlag("sample", 1000, "commits sampled per repository")
	flagMaxFiles          = command.IntFlag("max-files", 400, "max files per repository")
	flagMaxFilesPerCommit = command.IntFlag("max-files-per-commit", 2, "max files per commit")
	flagSeed              = command.Uint64Flag("seed", 42, "RNG seed")
)

var buildFlags = []command.Flag{flagGo, flagCC}
var cloneFlags = []command.Flag{flagReposDir, flagManifest, flagSample, flagMaxFiles, flagMaxFilesPerCommit, flagSeed}
var allFlags = append(append([]command.Flag(nil), buildFlags...), cloneFlags...)

// Command returns the `setup` command.
func Command() command.Command {
	return command.Command{
		Name:     "setup",
		Synopsis: "[clone|build|all]",
		Short:    "Build FFI libraries/binary and clone benchmark repositories (default: all).",
		Flags:    allFlags,
		Run:      runAll,
		Children: []command.Command{
			{
				Name:  "build",
				Short: "Compile C xdiff, Rust libraries, and build/eval (-tags ffi).",
				Flags: buildFlags,
				Run:   runBuild,
			},
			{
				Name:  "clone",
				Short: "Clone and prefetch the 25 bare repositories and corpus cache.",
				Flags: cloneFlags,
				Run:   runClone,
			},
			{
				Name:  "all",
				Short: "Run build and clone.",
				Flags: allFlags,
				Run:   runAll,
			},
		},
	}
}

func runAll(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unknown setup subcommand %q (want: build | clone | all)", args[0])
	}
	if err := runBuild(ctx, e, nil); err != nil {
		return err
	}
	return runClone(ctx, e, nil)
}

func runBuild(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	goBin := command.GetFlag(ctx, flagGo)
	ccBin := command.GetFlag(ctx, flagCC)
	if ccBin == "" {
		ccBin = e.Getenv("CC")
	}
	if ccBin == "" {
		ccBin = "cc"
	}

	if err := os.MkdirAll(paths.BuildDir, 0o755); err != nil {
		return err
	}

	task := ui.Start(e.Stdout, "setup build", 4)

	task.SetDetail("libgit2 xdiff")
	libgit2Dir := filepath.Join(paths.BuildDir, "libgit2")
	xdiffDeps := filepath.Join(libgit2Dir, "deps", "xdiff")
	if _, err := os.Stat(xdiffDeps); err != nil {
		_ = os.RemoveAll(libgit2Dir)
		if err := repos.RunCmdQuiet("", nil, "git", "clone", "--depth=1", "--filter=blob:none", "--sparse",
			"https://github.com/libgit2/libgit2.git", libgit2Dir); err != nil {
			return task.Fail(fmt.Errorf("cloning libgit2: %w", err))
		}
		if err := repos.RunCmdQuiet("", nil, "git", "-C", libgit2Dir, "sparse-checkout", "set", "deps/xdiff"); err != nil {
			return task.Fail(fmt.Errorf("sparse-checkout deps/xdiff: %w", err))
		}
		task.Item("libgit2", "fetched deps/xdiff")
	} else {
		task.Item("libgit2", "cached")
	}
	task.Add(1)

	task.SetDetail("C xdiff (-O3 -march=native)")
	xdiffSrc := filepath.Join(paths.BuildDir, "xdiff_src")
	_ = os.RemoveAll(xdiffSrc)
	if err := os.MkdirAll(xdiffSrc, 0o755); err != nil {
		return task.Fail(err)
	}
	for _, pat := range []string{"*.c", "*.h"} {
		matches, err := filepath.Glob(filepath.Join(xdiffDeps, pat))
		if err != nil {
			return task.Fail(err)
		}
		for _, m := range matches {
			if err := repos.CopyFile(m, filepath.Join(xdiffSrc, filepath.Base(m))); err != nil {
				return task.Fail(err)
			}
		}
	}
	for _, f := range []string{"git-xdiff.h", "xdiff_eval.c"} {
		if err := repos.CopyFile(filepath.Join(paths.FFIDir, "xdiff", f), filepath.Join(xdiffSrc, f)); err != nil {
			return task.Fail(err)
		}
	}
	const unityC = `#include "xdiff_eval.c"
#include "xutils.c"
#include "xprepare.c"
#include "xemit.c"
#include "xdiffi.c"
#include "xhistogram.c"
#define fall_back_to_classic_diff xpatience_fall_back_to_classic_diff
#include "xpatience.c"
#undef fall_back_to_classic_diff
`
	unityPath := filepath.Join(xdiffSrc, "xdiff_unity.c")
	unityObj := filepath.Join(xdiffSrc, "xdiff_unity.o")
	if err := os.WriteFile(unityPath, []byte(unityC), 0o644); err != nil {
		return task.Fail(err)
	}
	if err := repos.RunCmdQuiet("", nil, ccBin, "-O3", "-march=native", "-I"+xdiffSrc, "-c", unityPath, "-o", unityObj); err != nil {
		return task.Fail(fmt.Errorf("compiling xdiff: %w", err))
	}
	xdiffLib := filepath.Join(paths.BuildDir, "libxdiff_eval.a")
	_ = os.Remove(xdiffLib)
	if err := repos.RunCmdQuiet("", nil, "ar", "rcs", xdiffLib, unityObj); err != nil {
		return task.Fail(fmt.Errorf("archiving libxdiff_eval.a: %w", err))
	}
	task.Item("xdiff", "libxdiff_eval.a (-O3 -march=native)")
	task.Add(1)

	task.SetDetail("Rust (imara-diff, similar)")
	cargoDir := filepath.Join(paths.BuildDir, "cargo_rust")
	cargoEnv := []string{
		"RUSTFLAGS=-C target-cpu=native",
		"CARGO_TARGET_DIR=" + cargoDir,
	}
	if err := repos.RunCmdQuiet("", cargoEnv, "cargo", "build", "--release",
		"--manifest-path", filepath.Join(paths.FFIDir, "rust", "Cargo.toml")); err != nil {
		return task.Fail(fmt.Errorf("building rust eval: %w", err))
	}
	rustLib := filepath.Join(paths.BuildDir, "librust_eval.a")
	if err := repos.CopyFile(filepath.Join(cargoDir, "release", "librust_eval.a"), rustLib); err != nil {
		return task.Fail(err)
	}
	if runtime.GOOS == "darwin" {
		if objcopy, err := exec.LookPath("objcopy"); err == nil {
			if err := repos.RunCmdQuiet("", nil, objcopy, "--remove-section=__LLVM,__bitcode", "--remove-section=__LLVM,__cmdline", rustLib); err != nil {
				return task.Fail(fmt.Errorf("stripping bitcode from librust_eval.a: %w", err))
			}
		}
	}
	task.Item("rust", "librust_eval.a (imara-diff, similar)")
	task.Add(1)

	goVer := repos.CmdFirstLine(goBin, "version")
	task.SetDetail("Go eval (-tags ffi)")
	outBin := filepath.Join(paths.BuildDir, "eval")
	if err := repos.RunCmdQuiet(paths.EvalDir, nil, goBin, "build", "-tags", "ffi", "-o", outBin, "."); err != nil {
		return task.Fail(fmt.Errorf("building eval: %w", err))
	}
	task.Item("eval", outBin)
	task.Add(1)
	task.Done(goVer)
	return nil
}

func prefetchStampKey(target string, cfg repos.SampleConfig) string {
	head := repos.CmdFirstLine("git", "-C", target, "rev-parse", "HEAD")
	if head == "" {
		return ""
	}
	return fmt.Sprintf("head=%s sample=%d maxFiles=%d maxFilesPerCommit=%d seed=%d\n",
		head, cfg.Sample, cfg.MaxFiles, cfg.MaxFilesPerCommit, cfg.Seed)
}

func cloneAndPrefetchRepo(reposDir string, baseCfg repos.SampleConfig, repo repos.Spec) (string, error) {
	target := filepath.Join(reposDir, repo.Name+".git")
	cloned := false
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		if err := repos.RunCmdQuiet("", nil, "git", "clone", "--bare", "--single-branch", "--no-tags",
			"--filter=blob:none", fmt.Sprintf("--depth=%d", repo.Depth), repo.URL, target); err != nil {
			return "", fmt.Errorf("cloning %s: %w", repo.Name, err)
		}
		cloned = true
	}

	stampPath := filepath.Join(target, ".repobench-prefetched")
	wantStamp := prefetchStampKey(target, baseCfg)
	if wantStamp != "" {
		if got, err := os.ReadFile(stampPath); err == nil && string(got) == wantStamp {
			return "cached", nil
		}
	}

	cfg := baseCfg
	cfg.Repo = target
	changes, err := repos.CollectChanges(cfg)
	if err != nil {
		return "", fmt.Errorf("prefetching eval blobs for %s: %w", repo.Name, err)
	}
	if wantStamp != "" {
		_ = os.WriteFile(stampPath, []byte(wantStamp), 0o644)
	}
	if cloned {
		return fmt.Sprintf("cloned, %d sampled diffs ready", len(changes)), nil
	}
	return fmt.Sprintf("prefetched %d sampled diffs", len(changes)), nil
}

func runClone(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	reposDir := command.GetFlag(ctx, flagReposDir)
	if reposDir == "" {
		reposDir = paths.ReposDir
	}
	manifest := command.GetFlag(ctx, flagManifest)
	if manifest == "" {
		manifest = paths.Manifest
	}
	baseCfg := repos.SampleConfig{
		Sample:            command.GetFlag(ctx, flagSample),
		MaxFiles:          command.GetFlag(ctx, flagMaxFiles),
		MaxFilesPerCommit: command.GetFlag(ctx, flagMaxFilesPerCommit),
		Seed:              command.GetFlag(ctx, flagSeed),
	}

	if err := os.MkdirAll(reposDir, 0o755); err != nil {
		return err
	}
	repoList, err := repos.Load(paths.EvalDir)
	if err != nil {
		return err
	}

	workers := min(len(repoList), min(8, max(1, runtime.GOMAXPROCS(0))))
	jobs := make(chan repos.Spec, len(repoList))
	for _, repo := range repoList {
		jobs <- repo
	}
	close(jobs)

	task := ui.Start(e.Stdout, "setup clone", int64(len(repoList)+1))
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for range workers {
		wg.Go(func() {
			for repo := range jobs {
				task.SetDetail(repo.Name)
				summary, err := cloneAndPrefetchRepo(reposDir, baseCfg, repo)
				mu.Lock()
				if err != nil {
					task.Errorf("%s: %v", repo.Name, err)
					if firstErr == nil {
						firstErr = err
					}
				} else {
					task.Item(repo.Name, summary)
				}
				mu.Unlock()
				task.Add(1)
			}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return task.Fail(firstErr)
	}

	task.SetDetail("corpus cache")
	if _, err := benchdata.Fetch(ctx, benchdata.FetchOptions{
		ManifestPath: manifest,
		ReposDir:     reposDir,
		Logf:         func(format string, args ...any) { task.Item("corpus", fmt.Sprintf(format, args...)) },
	}); err != nil {
		return task.Fail(fmt.Errorf("fetching corpus cache: %w", err))
	}
	task.Add(1)
	task.Done(fmt.Sprintf("%d repositories ready in %s", len(repoList), reposDir))
	return nil
}
