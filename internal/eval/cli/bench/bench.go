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

// Package bench implements `eval bench [repos|corpus|micro|all]`.
package bench

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"go/version"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/flags"
	"znkr.io/diff/internal/eval/internal/impls"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
)

var (
	flagOut         = command.StringFlag("out", "", "write diff timings to this CSV file")
	flagVariants    = command.StringListFlag("variants", nil, "variants to run: default, all, znkr, or comma-separated names")
	flagCount       = command.IntFlag("count", 5, "iterations (-count) for Go microbenchmarks")
	flagBenchTimeMS = command.IntFlag("benchtime-ms", 250, "target benchtime in ms for Go microbenchmarks")
)

var (
	reposFlags  = []command.Flag{flags.ResultsDir, flags.ReposDir, flags.Repo, flags.Go, flags.CC, flags.Sample, flags.MaxFiles, flags.MaxFilesPerCommit, flags.Seed, flagOut, flagVariants}
	corpusFlags = []command.Flag{flags.ResultsDir, flags.ReposDir, flags.Manifest, flags.Go, flags.CC, flags.Seed, flagOut, flagVariants}
	microFlags  = []command.Flag{flags.ResultsDir, flags.Go, flags.CC, flagCount, flagBenchTimeMS}
	allFlags    = []command.Flag{flags.ResultsDir, flags.ReposDir, flags.Manifest, flags.Go, flags.CC, flags.Sample, flags.MaxFiles, flags.MaxFilesPerCommit, flags.Seed, flagVariants, flagCount, flagBenchTimeMS}
)

// Command returns the `bench` command.
func Command() command.Command {
	return command.Command{
		Name:         "bench",
		Synopsis:     "[repos|corpus|micro|all]",
		Short:        "Run benchmarks into results/ (default: all).",
		Long:         "Selects implementations via -variants, using named sets (default, all, znkr) or comma-separated variant names such as -variants znkr or -variants znkr,imara-hist (bench repos defaults to default; bench corpus defaults to all).",
		DefaultChild: "all",
		Flags:        allFlags,
		Children: []command.Command{
			{
				Name:  "repos",
				Short: "Run equal-weighted multi-repository evaluation (eval_*.csv).",
				Flags: reposFlags,
				Run:   func(ctx context.Context, e *command.Env, _ []string) error { return runRepos(ctx, e, true) },
			},
			{
				Name:  "corpus",
				Short: "Run 10k-weighted stratified corpus across all Go/Rust/C variants.",
				Flags: corpusFlags,
				Run:   func(ctx context.Context, e *command.Env, _ []string) error { return runCorpus(ctx, e, true) },
			},
			{
				Name:  "micro",
				Short: "Run textdiff and generic slice microbenchmarks.",
				Flags: microFlags,
				Run:   func(ctx context.Context, e *command.Env, _ []string) error { return runMicro(ctx, e, true) },
			},
			{
				Name:  "all",
				Short: "Run repos, corpus, and micro.",
				Flags: allFlags,
				Run:   runAll,
			},
		},
	}
}

func reexecWithFFI(ctx context.Context, e *command.Env) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	bin := filepath.Join(paths.BuildDir, "eval")
	if _, err := os.Stat(bin); err != nil {
		return fmt.Errorf("missing %s (run `go run . setup build` first): %w", bin, err)
	}
	cmd := exec.CommandContext(ctx, bin, os.Args[1:]...)
	cmd.Stdout = e.Stdout
	cmd.Stderr = e.Stderr
	return cmd.Run()
}

func runAll(ctx context.Context, e *command.Env, _ []string) error {
	if !impls.HasFFI {
		return reexecWithFFI(ctx, e)
	}
	if err := writeMeta(ctx, e, metaAll); err != nil {
		return err
	}
	for _, fn := range []func(context.Context, *command.Env, bool) error{
		runRepos,
		runCorpus,
		runMicro,
	} {
		if err := fn(ctx, e, false); err != nil {
			return err
		}
	}
	return nil
}

func selectVariants(tags []string) ([]impls.Variant, error) {
	variants, err := impls.SelectVariants(tags)
	if err != nil {
		return nil, command.Usagef("invalid -variants %q: %v", strings.Join(tags, ","), err)
	}
	return variants, nil
}

func runRepos(ctx context.Context, e *command.Env, emitMeta bool) error {
	if !impls.HasFFI {
		return reexecWithFFI(ctx, e)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	sampleCfg := flags.SampleConfigFrom(ctx)
	outCSV := command.GetFlag(ctx, flagOut)
	tags := []string{"default"}
	if command.HasFlag(ctx, flagVariants) {
		tags = command.GetFlag(ctx, flagVariants)
	}
	variants, err := selectVariants(tags)
	if err != nil {
		return err
	}

	if sampleCfg.Repo != "" {
		if outCSV == "" {
			return command.Usagef("-out is required when -repo is set")
		}
		_, err := benchSingleRepo(ctx, e, sampleCfg, outCSV, variants, nil)
		return err
	}
	if emitMeta {
		if err := writeMeta(ctx, e, metaRepos); err != nil {
			return err
		}
	}

	resultsDir := flags.ResolvePath(ctx, flags.ResultsDir, paths.ResultsDir)
	reposDir := flags.ResolvePath(ctx, flags.ReposDir, paths.ReposDir)
	if err := os.MkdirAll(resultsDir, 0o755); err != nil {
		return err
	}
	repoList, err := repos.Load(paths.EvalDir)
	if err != nil {
		return err
	}

	task := ui.Start(e, "bench repos", int64(len(repoList)))
	defer task.Stop()
	evaluated := 0
	for _, repo := range repoList {
		if err := ctx.Err(); err != nil {
			return task.Fail(err)
		}
		target := filepath.Join(reposDir, repo.Name+".git")
		if info, err := os.Stat(target); err != nil || !info.IsDir() {
			task.Warnf("skip %s (missing %s)", repo.Name, target)
			task.Add(1)
			continue
		}
		task.SetDetail(repo.Name)
		cfg := sampleCfg
		cfg.Repo = target
		csvPath := filepath.Join(resultsDir, fmt.Sprintf("eval_%s.csv", repo.Name))
		summary, err := benchSingleRepo(ctx, e, cfg, csvPath, variants, task.Warnf)
		if err != nil {
			return task.Fail(fmt.Errorf("evaluating %s: %w", repo.Name, err))
		}
		task.Item(repo.Name, summary)
		evaluated++
		task.Add(1)
		runtime.GC()
		debug.FreeOSMemory()
	}
	task.Done(fmt.Sprintf("%d/%d repositories -> %s", evaluated, len(repoList), resultsDir))
	return nil
}

func writeBenchCSV(outCSV string, header []string, fn func(w *csv.Writer) error) (retErr error) {
	f, err := os.Create(outCSV)
	if err != nil {
		return fmt.Errorf("creating bench file: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && retErr == nil {
			retErr = fmt.Errorf("closing bench csv: %w", cerr)
		}
	}()
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		return fmt.Errorf("writing csv header: %w", err)
	}

	runtime.GC()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := fn(w); err != nil {
		return err
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("flushing bench csv: %w", err)
	}
	return nil
}

func measureAndWrite(variants []impls.Variant, rng *rand.Rand, oldStr, newStr string, warnf func(string, ...any), writeRow func(v impls.Variant, r impls.Result) error) error {
	results := impls.MeasureFile(variants, rng, oldStr, newStr)
	for i, v := range variants {
		r := results[i]
		if r.Err != nil {
			warnf("%v", r.Err)
			continue
		}
		if r.Skipped {
			continue
		}
		if err := writeRow(v, r); err != nil {
			return fmt.Errorf("writing csv row: %w", err)
		}
	}
	return nil
}

func benchSingleRepo(ctx context.Context, e *command.Env, cfg repos.SampleConfig, outCSV string, variants []impls.Variant, warnf func(string, ...any)) (string, error) {
	standalone := warnf == nil
	if standalone {
		warnf = func(format string, args ...any) {
			fmt.Fprintf(e.Stderr, "warning: "+format+"\n", args...)
		}
	}
	collected, err := repos.CollectChanges(ctx, cfg)
	if err != nil {
		return "", err
	}
	repoName := strings.TrimSuffix(filepath.Base(cfg.Repo), ".git")
	if cfg.MaxFiles > 0 && len(collected) < cfg.MaxFiles {
		warnf("%s: collected %d files, fewer than -max-files=%d", repoName, len(collected), cfg.MaxFiles)
	}

	var task *ui.Task
	if standalone {
		task = ui.Start(e, "bench "+repoName, int64(len(collected)))
		defer task.Stop()
		warnf = task.Warnf
	}

	seenCommits := make(map[string]struct{}, len(collected))
	rng := rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x517cc1b727220a95))
	header := []string{"commit_id", "file", "variant", "N", "M", "D", "duration_ns", "old_bytes", "new_bytes", "old_lines", "new_lines"}
	if err := writeBenchCSV(outCSV, header, func(w *csv.Writer) error {
		for _, ch := range collected {
			if err := ctx.Err(); err != nil {
				return err
			}
			N, M := trimmedLines(ch.Old, ch.New)
			oldLines, newLines := countLines(ch.Old), countLines(ch.New)
			if err := measureAndWrite(variants, rng, ch.Old, ch.New, warnf, func(v impls.Variant, r impls.Result) error {
				return w.Write([]string{
					ch.CommitID, ch.Filename, v.Name,
					strconv.Itoa(N), strconv.Itoa(M), strconv.Itoa(r.Edits), strconv.FormatInt(r.Duration.Nanoseconds(), 10),
					strconv.Itoa(len(ch.Old)), strconv.Itoa(len(ch.New)),
					strconv.Itoa(oldLines), strconv.Itoa(newLines),
				})
			}); err != nil {
				return err
			}
			seenCommits[ch.CommitID] = struct{}{}
			if task != nil {
				task.Add(1)
			}
		}
		return nil
	}); err != nil {
		if task != nil {
			return "", task.Fail(err)
		}
		return "", err
	}

	summary := fmt.Sprintf("%d files, %d commits (%s)", len(collected), len(seenCommits), runtime.Version())
	if task != nil {
		task.Done(summary)
	}
	return summary, nil
}

func runCorpus(ctx context.Context, e *command.Env, emitMeta bool) error {
	if !impls.HasFFI {
		return reexecWithFFI(ctx, e)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	manifest := flags.ResolvePath(ctx, flags.Manifest, paths.Manifest)
	reposDir := flags.ResolvePath(ctx, flags.ReposDir, paths.ReposDir)
	tags := []string{"all"}
	if command.HasFlag(ctx, flagVariants) {
		tags = command.GetFlag(ctx, flagVariants)
	}
	seed := command.GetFlag(ctx, flags.Seed)
	outCSV := command.GetFlag(ctx, flagOut)

	if outCSV == "" {
		if emitMeta {
			if err := writeMeta(ctx, e, metaCorpus); err != nil {
				return err
			}
		}
		resultsDir := flags.ResolvePath(ctx, flags.ResultsDir, paths.ResultsDir)
		if err := os.MkdirAll(resultsDir, 0o755); err != nil {
			return err
		}
		outCSV = filepath.Join(resultsDir, fmt.Sprintf("corpus_%s.csv", corpusTag(tags)))
	}

	return benchCorpusDirect(ctx, e, manifest, reposDir, outCSV, tags, seed)
}

var corpusTagNonIdent = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func corpusTag(tags []string) string {
	if len(tags) == 0 {
		return "all"
	}
	tag := strings.Trim(corpusTagNonIdent.ReplaceAllString(strings.Join(tags, "_"), "_"), "_")
	if tag == "" {
		return "custom"
	}
	return tag
}

func benchCorpusDirect(ctx context.Context, e *command.Env, manifest, reposDir, outCSV string, tags []string, seed uint64) error {
	variants, err := selectVariants(tags)
	if err != nil {
		return err
	}
	entries, err := benchdata.LoadCorpus(ctx, benchdata.FetchOptions{
		ManifestPath: manifest,
		ReposDir:     reposDir,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(e.Stderr, format+"\n", args...)
		},
	})
	if err != nil {
		return fmt.Errorf("loading corpus: %v", err)
	}

	task := ui.Start(e, "bench corpus", int64(len(entries)))
	defer task.Stop()
	rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
	totalReps := 0
	header := []string{"id", "repo", "file", "stratum", "reps", "variant", "N", "M", "D", "D_min", "duration_ns", "old_bytes", "new_bytes", "old_lines", "new_lines"}
	if err := writeBenchCSV(outCSV, header, func(w *csv.Writer) error {
		for i := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			ent := &entries[i]
			totalReps += ent.Reps
			task.SetDetail(ent.Stratum)
			oldStr := unsafe.String(unsafe.SliceData(ent.X), len(ent.X))
			newStr := unsafe.String(unsafe.SliceData(ent.Y), len(ent.Y))
			oldLines, newLines := countLines(oldStr), countLines(newStr)
			if err := measureAndWrite(variants, rng, oldStr, newStr, task.Warnf, func(v impls.Variant, r impls.Result) error {
				return w.Write([]string{
					ent.ID, ent.Repo, ent.File, ent.Stratum, strconv.Itoa(ent.Reps), v.Name,
					strconv.Itoa(ent.N), strconv.Itoa(ent.M), strconv.Itoa(r.Edits), strconv.Itoa(ent.DMin),
					strconv.FormatInt(r.Duration.Nanoseconds(), 10), strconv.Itoa(len(ent.X)), strconv.Itoa(len(ent.Y)),
					strconv.Itoa(oldLines), strconv.Itoa(newLines),
				})
			}); err != nil {
				return err
			}
			task.Add(1)
		}
		return nil
	}); err != nil {
		return task.Fail(err)
	}
	task.Done(fmt.Sprintf("%d entries (%d weighted files) -> %s (%s)", len(entries), totalReps, outCSV, runtime.Version()))
	return nil
}

func runMicro(ctx context.Context, e *command.Env, emitMeta bool) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	if emitMeta {
		if err := writeMeta(ctx, e, metaMicro); err != nil {
			return err
		}
	}
	resultsDir := flags.ResolvePath(ctx, flags.ResultsDir, paths.ResultsDir)
	goBin := command.GetFlag(ctx, flags.Go)
	count := command.GetFlag(ctx, flagCount)
	benchTimeMS := command.GetFlag(ctx, flagBenchTimeMS)

	if err := os.MkdirAll(resultsDir, 0o755); err != nil {
		return err
	}
	tdOut := filepath.Join(resultsDir, "micro_textdiff.txt")
	genOut := filepath.Join(resultsDir, "micro_generic.txt")
	task := ui.Start(e, "bench micro", 2)
	defer task.Stop()
	task.SetDetail("textdiff (Mixed/Buckets)")
	if err := runCmdToFile(ctx, paths.RepoRoot, tdOut,
		goBin, "test", "-run=^$", "-bench=^Benchmark(Mixed|Buckets)$", "-benchmem",
		fmt.Sprintf("-benchtime=%dms", benchTimeMS),
		fmt.Sprintf("-count=%d", count),
		"./textdiff",
	); err != nil {
		return task.Fail(err)
	}
	task.Item("textdiff", filepath.Base(tdOut))
	task.Add(1)
	task.SetDetail("generic (Hunks/Hash/Func)")
	if err := runCmdToFile(ctx, paths.RepoRoot, genOut,
		goBin, "test", "-run=^$", "-bench=^BenchmarkGeneric", "-benchmem",
		fmt.Sprintf("-benchtime=%dms", benchTimeMS),
		fmt.Sprintf("-count=%d", count),
		".",
	); err != nil {
		return task.Fail(err)
	}
	task.Item("generic", filepath.Base(genOut))
	task.Add(1)
	task.Done(fmt.Sprintf("%s, %s", filepath.Base(tdOut), filepath.Base(genOut)))
	return nil
}

func parseGoSIMD(goVer, goExp string) bool {
	for tok := range strings.SplitSeq(goExp, ",") {
		switch strings.TrimSpace(tok) {
		case "simd":
			return true
		case "nosimd":
			return false
		}
	}
	for tok := range strings.FieldsSeq(goVer) {
		if lang := version.Lang(tok); lang != "" {
			return version.Compare(lang, "go1.28") >= 0
		}
	}
	return false
}

func detectGoBuildSIMD(binPath, goVer, envGoExp string) bool {
	if bi, err := buildinfo.ReadFile(binPath); err == nil {
		goExp := ""
		for _, s := range bi.Settings {
			if s.Key == "GOEXPERIMENT" {
				goExp = s.Value
				break
			}
		}
		return parseGoSIMD(bi.GoVersion, goExp)
	}
	return parseGoSIMD(goVer, envGoExp)
}

func detectCPUModel(ctx context.Context) string {
	if runtime.GOOS == "darwin" {
		if s := repos.CmdFirstLine(ctx, "sysctl", "-n", "machdep.cpu.brand_string"); s != "" {
			return s
		}
	}
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range bytes.SplitSeq(data, []byte{'\n'}) {
			s := string(line)
			if strings.HasPrefix(strings.ToLower(s), "model name") {
				if _, after, ok := strings.Cut(s, ":"); ok {
					if v := strings.TrimSpace(after); v != "" {
						return v
					}
				}
			}
		}
	}
	return runtime.GOARCH
}

type metaScope uint8

const (
	metaRepos metaScope = 1 << iota
	metaCorpus
	metaMicro
	metaAll = metaRepos | metaCorpus | metaMicro
)

type evalMeta struct {
	TimestampUTC      string `json:"timestamp_utc"`
	OSArch            string `json:"os_arch"`
	CPUModel          string `json:"cpu_model"`
	GoVersion         string `json:"go_version"`
	SIMDEnabled       bool   `json:"simd_enabled"`
	GCCVersion        string `json:"gcc_version"`
	RustcVersion      string `json:"rustc_version"`
	ZnkrCommit        string `json:"znkr_commit"`
	SampleCommits     int    `json:"sample_commits,omitempty"`
	MaxFiles          int    `json:"max_files,omitempty"`
	MaxFilesPerCommit int    `json:"max_files_per_commit,omitempty"`
	Seed              uint64 `json:"seed,omitempty"`
	MicroCount        int    `json:"micro_count,omitempty"`
	MicroTargetMS     int    `json:"micro_target_ms,omitempty"`
}

func mergeMetaFile(outPath string, update func(*evalMeta)) (evalMeta, error) {
	var meta evalMeta
	if existing, err := os.ReadFile(outPath); err == nil {
		_ = json.Unmarshal(existing, &meta)
	}
	update(&meta)
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return evalMeta{}, err
	}
	data = append(data, '\n')
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return evalMeta{}, err
	}
	return meta, nil
}

func writeMeta(ctx context.Context, e *command.Env, scope metaScope) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	resultsDir := flags.ResolvePath(ctx, flags.ResultsDir, paths.ResultsDir)
	goBin := command.GetFlag(ctx, flags.Go)
	ccBin := flags.ResolveCC(ctx, e)

	if err := os.MkdirAll(resultsDir, 0o755); err != nil {
		return err
	}
	outPath := filepath.Join(resultsDir, "meta.json")
	goVer := repos.CmdFirstLine(ctx, goBin, "version")
	commit := repos.CmdFirstLine(ctx, "git", "-C", paths.RepoRoot, "rev-parse", "--short", "HEAD")
	if commit == "" {
		commit = repos.CmdFirstLine(ctx, "jj", "-R", paths.RepoRoot, "log", "-r", "@", "--no-graph", "-T", "commit_id.short()")
	}
	simd := detectGoBuildSIMD(filepath.Join(paths.BuildDir, "eval"), goVer, e.Get("GOEXPERIMENT"))
	cpuModel := detectCPUModel(ctx)
	gccVer := repos.CmdFirstLine(ctx, ccBin, "--version")
	rustcVer := repos.CmdFirstLine(ctx, "rustc", "--version")
	nowUTC := time.Now().UTC().Format("2006-01-02T15:04:05Z")

	meta, err := mergeMetaFile(outPath, func(m *evalMeta) {
		m.TimestampUTC = nowUTC
		m.OSArch = runtime.GOOS + "/" + runtime.GOARCH
		m.CPUModel = cpuModel
		m.GoVersion = goVer
		m.SIMDEnabled = simd
		m.GCCVersion = gccVer
		m.RustcVersion = rustcVer
		m.ZnkrCommit = commit
		if scope&metaRepos != 0 {
			m.SampleCommits = command.GetFlag(ctx, flags.Sample)
			m.MaxFiles = command.GetFlag(ctx, flags.MaxFiles)
			m.MaxFilesPerCommit = command.GetFlag(ctx, flags.MaxFilesPerCommit)
			m.Seed = command.GetFlag(ctx, flags.Seed)
		}
		if scope&metaCorpus != 0 {
			m.Seed = command.GetFlag(ctx, flags.Seed)
		}
		if scope&metaMicro != 0 {
			m.MicroCount = command.GetFlag(ctx, flagCount)
			m.MicroTargetMS = command.GetFlag(ctx, flagBenchTimeMS)
		}
	})
	if err != nil {
		return err
	}
	simdLabel := "no-SIMD"
	if simd {
		simdLabel = "SIMD"
	}
	ui.Info(e, "meta", fmt.Sprintf("%s · %s · %s (%s) · %s -> %s",
		meta.OSArch, cpuModel, goVer, simdLabel, commit, outPath))
	return nil
}

func countLines(s string) int {
	n := strings.Count(s, "\n")
	if len(s) > 0 && s[len(s)-1] != '\n' {
		n++
	}
	return n
}

func trimmedLines(old, new string) (int, int) {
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
	return countLines(old), countLines(new)
}

func runCmdToFile(ctx context.Context, dir, outPath, name string, args ...string) error {
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdout = f
	var werr strings.Builder
	cmd.Stderr = &werr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(werr.String()); msg != "" {
			return fmt.Errorf("%w\n%s", err, msg)
		}
		return err
	}
	return f.Close()
}
