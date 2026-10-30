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

// Package setup implements `eval setup [build|clone|all]`.
package setup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/flags"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
)

var buildFlags = []command.Flag{flags.Go, flags.CC}
var cloneFlags = []command.Flag{flags.ReposDir, flags.Manifest, flags.Sample, flags.MaxFiles, flags.MaxFilesPerCommit, flags.Seed}
var allFlags = append(append([]command.Flag(nil), buildFlags...), cloneFlags...)

// Command returns the `setup` command.
func Command() command.Command {
	return command.Command{
		Name:         "setup",
		Synopsis:     "[build|clone|all]",
		Short:        "Build FFI libraries/binary and clone benchmark repositories (default: all).",
		DefaultChild: "all",
		Flags:        allFlags,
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

func runAll(ctx context.Context, e *command.Env, _ []string) error {
	if err := runBuild(ctx, e, nil); err != nil {
		return err
	}
	return runClone(ctx, e, nil)
}

const libgit2Commit = "afcf1052359f287da1c424a22f638c0813c2ca1c"

func runBuild(ctx context.Context, e *command.Env, _ []string) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	goBin := command.GetFlag(ctx, flags.Go)
	ccBin := flags.ResolveCC(ctx, e)

	for _, tool := range []string{"git", ccBin, "ar", "cargo", goBin} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("required tool %q not found in PATH: %w", tool, err)
		}
	}

	if err := os.MkdirAll(paths.BuildDir, 0o755); err != nil {
		return err
	}

	task := ui.Start(e, "setup build", 4)
	defer task.Stop()

	task.SetDetail("libgit2 xdiff")
	libgit2Dir := filepath.Join(paths.BuildDir, "libgit2")
	xdiffDeps := filepath.Join(libgit2Dir, "deps", "xdiff")
	haveLibgit2 := false
	if _, err := os.Stat(xdiffDeps); err == nil {
		if repos.CmdFirstLine(ctx, "git", "-C", libgit2Dir, "rev-parse", "HEAD") == libgit2Commit {
			haveLibgit2 = true
		}
	}
	if !haveLibgit2 {
		_ = os.RemoveAll(libgit2Dir)
		if err := os.MkdirAll(libgit2Dir, 0o755); err != nil {
			return task.Fail(err)
		}
		for _, args := range [][]string{
			{"init", "-q"},
			{"remote", "add", "origin", "https://github.com/libgit2/libgit2.git"},
			{"sparse-checkout", "set", "deps/xdiff"},
			{"fetch", "--depth=1", "--filter=blob:none", "origin", libgit2Commit},
			{"checkout", "-q", "FETCH_HEAD"},
		} {
			if err := repos.RunCmdQuiet(ctx, libgit2Dir, nil, "git", args...); err != nil {
				_ = os.RemoveAll(libgit2Dir)
				return task.Fail(fmt.Errorf("fetching libgit2 %s: %w", libgit2Commit[:10], err))
			}
		}
		task.Item("libgit2", "fetched deps/xdiff @ "+libgit2Commit[:10])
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
			if err := copyFile(m, filepath.Join(xdiffSrc, filepath.Base(m))); err != nil {
				return task.Fail(err)
			}
		}
	}
	for _, f := range []string{"git-xdiff.h", "xdiff.c"} {
		if err := copyFile(filepath.Join(paths.FFIDir, "xdiff", f), filepath.Join(xdiffSrc, f)); err != nil {
			return task.Fail(err)
		}
	}
	const unityC = `#include "xdiff.c"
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
	if err := repos.RunCmdQuiet(ctx, "", nil, ccBin, "-std=c11", "-fPIC", "-O3", "-march=native", "-I"+xdiffSrc, "-c", unityPath, "-o", unityObj); err != nil {
		return task.Fail(fmt.Errorf("compiling xdiff: %w", err))
	}
	xdiffLib := filepath.Join(paths.BuildDir, "libxdiff_eval.a")
	_ = os.Remove(xdiffLib)
	if err := repos.RunCmdQuiet(ctx, "", nil, "ar", "rcs", xdiffLib, unityObj); err != nil {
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
	if err := repos.RunCmdQuiet(ctx, "", cargoEnv, "cargo", "build", "--release", "--locked",
		"--manifest-path", filepath.Join(paths.FFIDir, "rust", "Cargo.toml")); err != nil {
		return task.Fail(fmt.Errorf("building rust eval: %w", err))
	}
	rustLib := filepath.Join(paths.BuildDir, "librust_eval.a")
	if err := copyFile(filepath.Join(cargoDir, "release", "librust_eval.a"), rustLib); err != nil {
		return task.Fail(err)
	}
	if runtime.GOOS == "darwin" {
		if objcopy := findLLVMObjcopy(ctx); objcopy != "" {
			if err := repos.RunCmdQuiet(ctx, "", nil, objcopy, "--remove-section=__LLVM,__bitcode", "--remove-section=__LLVM,__cmdline", rustLib); err != nil {
				return task.Fail(fmt.Errorf("stripping bitcode from librust_eval.a: %w", err))
			}
		}
	}
	task.Item("rust", "librust_eval.a (imara-diff, similar)")
	task.Add(1)

	goVer := repos.CmdFirstLine(ctx, goBin, "version")
	task.SetDetail("Go eval (-tags ffi)")
	outBin := filepath.Join(paths.BuildDir, "eval")
	if err := repos.RunCmdQuiet(ctx, paths.EvalDir, []string{"CC=" + ccBin}, goBin, "build", "-tags", "ffi", "-o", outBin, "."); err != nil {
		return task.Fail(fmt.Errorf("building eval: %w", err))
	}
	task.Item("eval", outBin)
	task.Add(1)
	task.Done(goVer)
	return nil
}

func findLLVMObjcopy(ctx context.Context) string {
	if p, err := exec.LookPath("llvm-objcopy"); err == nil {
		return p
	}
	p, err := exec.LookPath("objcopy")
	if err != nil {
		return ""
	}
	out, err := exec.CommandContext(ctx, p, "--version").Output()
	if err != nil {
		return ""
	}
	if strings.Contains(strings.ToLower(string(out)), "llvm") {
		return p
	}
	return ""
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func prefetchStampKey(ctx context.Context, target string, cfg repos.SampleConfig) string {
	head := repos.CmdFirstLine(ctx, "git", "-C", target, "rev-parse", "HEAD")
	if head == "" {
		return ""
	}
	return fmt.Sprintf("head=%s sample=%d maxFiles=%d maxFilesPerCommit=%d seed=%d\n",
		head, cfg.Sample, cfg.MaxFiles, cfg.MaxFilesPerCommit, cfg.Seed)
}

func cloneAndPrefetchRepo(ctx context.Context, reposDir string, baseCfg repos.SampleConfig, repo repos.Spec) (string, error) {
	target := filepath.Join(reposDir, repo.Name+".git")
	cloned := false
	info, err := os.Stat(target)
	if err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("%s exists and is not a directory", target)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("checking %s: %w", target, err)
	} else {
		tmpDir, err := os.MkdirTemp(reposDir, repo.Name+".tmp-*")
		if err != nil {
			return "", fmt.Errorf("creating temp dir for %s: %w", repo.Name, err)
		}
		defer os.RemoveAll(tmpDir)
		tmpRepo := filepath.Join(tmpDir, "repo")
		if err := repos.RunCmdQuiet(ctx, "", nil, "git", "clone", "--bare", "--single-branch", "--no-tags",
			"--filter=blob:none", fmt.Sprintf("--depth=%d", repo.Depth), repo.URL, tmpRepo); err != nil {
			return "", fmt.Errorf("cloning %s: %w", repo.Name, err)
		}
		if err := os.Rename(tmpRepo, target); err != nil {
			return "", fmt.Errorf("finalizing clone %s: %w", repo.Name, err)
		}
		cloned = true
	}

	stampPath := filepath.Join(target, ".eval-prefetched")
	wantStamp := prefetchStampKey(ctx, target, baseCfg)
	if wantStamp != "" {
		if got, err := os.ReadFile(stampPath); err == nil && string(got) == wantStamp {
			return "cached", nil
		}
	}

	cfg := baseCfg
	cfg.Repo = target
	n, err := repos.StreamChanges(ctx, cfg, nil)
	if err != nil {
		return "", fmt.Errorf("prefetching eval blobs for %s: %w", repo.Name, err)
	}
	if wantStamp != "" {
		if err := os.WriteFile(stampPath, []byte(wantStamp), 0o644); err != nil {
			return "", fmt.Errorf("writing prefetch stamp for %s: %w", repo.Name, err)
		}
	}
	if cloned {
		return fmt.Sprintf("cloned, %d sampled diffs ready", n), nil
	}
	return fmt.Sprintf("prefetched %d sampled diffs", n), nil
}

func runClone(ctx context.Context, e *command.Env, _ []string) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	reposDir := flags.ResolvePath(ctx, flags.ReposDir, paths.ReposDir)
	manifest := flags.ResolvePath(ctx, flags.Manifest, paths.Manifest)
	baseCfg := flags.SampleConfigFrom(ctx)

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

	task := ui.Start(e, "setup clone", int64(len(repoList)+1))
	defer task.Stop()
	var (
		wg       sync.WaitGroup
		errCount atomic.Int64
	)
	for range workers {
		wg.Go(func() {
			for repo := range jobs {
				if ctx.Err() != nil {
					return
				}
				task.SetDetail(repo.Name)
				summary, err := cloneAndPrefetchRepo(ctx, reposDir, baseCfg, repo)
				if err != nil {
					task.Errorf("%s: %v", repo.Name, err)
					errCount.Add(1)
				} else {
					task.Item(repo.Name, summary)
				}
				task.Add(1)
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return task.Fail(err)
	}
	if n := errCount.Load(); n > 0 {
		return task.Fail(fmt.Errorf("%d repositories failed", n))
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
