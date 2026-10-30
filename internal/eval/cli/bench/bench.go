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
	"encoding/csv"
	"encoding/json"
	"fmt"
	"go/version"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/env"
	"znkr.io/diff/internal/eval/internal/impls"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
)

var (
	flagResultsDir        = command.StringFlag("results-dir", "", "directory for benchmark outputs")
	flagReposDir          = command.StringFlag("repos-dir", "", "directory of local bare <repo>.git clones")
	flagGo                = command.StringFlag("go", "go", "Go toolchain binary")
	flagCC                = command.StringFlag("cc", "", "C compiler binary (default: $CC or cc)")
	flagRepo              = command.StringFlag("repo", "", "single repository path (in bench repos)")
	flagManifest          = command.StringFlag("manifest", "", "path to corpus.json")
	flagSample            = command.IntFlag("sample", 1000, "commits sampled per repository")
	flagMaxFiles          = command.IntFlag("max-files", 400, "max files per repository")
	flagMaxFilesPerCommit = command.IntFlag("max-files-per-commit", 2, "max files per commit")
	flagSeed              = command.Uint64Flag("seed", 42, "RNG seed")
	flagOut               = command.StringFlag("out", "", "write diff timings to this CSV file")
	flagVariants          = command.StringFlag("variants", "", "variants to run: default, all, or comma-separated names")
	flagZnkrOnly          = command.BoolFlag("znkr-only", false, "run only znkr variants")
	flagPrefix            = command.StringFlag("prefix", "", "optional prefix for znkr variant names")
	flagCount             = command.IntFlag("count", 5, "iterations (-count) for Go microbenchmarks")
	flagBenchTimeMS       = command.IntFlag("benchtime-ms", 250, "target benchtime in ms for Go microbenchmarks")
)

var (
	reposFlags  = []command.Flag{flagResultsDir, flagReposDir, flagRepo, flagGo, flagCC, flagSample, flagMaxFiles, flagMaxFilesPerCommit, flagSeed, flagOut, flagVariants, flagZnkrOnly, flagPrefix}
	corpusFlags = []command.Flag{flagResultsDir, flagReposDir, flagManifest, flagGo, flagCC, flagSeed, flagOut, flagVariants, flagZnkrOnly, flagPrefix}
	microFlags  = []command.Flag{flagResultsDir, flagGo, flagCC, flagCount, flagBenchTimeMS}
	allFlags    = []command.Flag{flagResultsDir, flagReposDir, flagManifest, flagGo, flagCC, flagSample, flagMaxFiles, flagMaxFilesPerCommit, flagSeed, flagVariants, flagZnkrOnly, flagPrefix, flagCount, flagBenchTimeMS}
)

// Command returns the `bench` command.
func Command() command.Command {
	return command.Command{
		Name:     "bench",
		Synopsis: "[repos|corpus|micro|all]",
		Short:    "Run benchmarks into results/ (default: all).",
		Flags:    allFlags,
		Run:      runAll,
		Children: []command.Command{
			{
				Name:  "repos",
				Short: "Run equal-weighted multi-repository evaluation (eval_*.csv).",
				Flags: reposFlags,
				Run:   runRepos,
			},
			{
				Name:  "corpus",
				Short: "Run 10k-weighted stratified corpus across all Go/Rust/C variants.",
				Flags: corpusFlags,
				Run:   runCorpusCmd,
			},
			{
				Name:  "micro",
				Short: "Run textdiff and generic slice microbenchmarks.",
				Flags: microFlags,
				Run:   runMicro,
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

func resolveDir(val, def string) string {
	if val != "" {
		return val
	}
	return def
}

func runAll(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unknown bench subcommand %q (want: repos | corpus | micro | all)", args[0])
	}
	if err := writeMeta(ctx, e); err != nil {
		return err
	}
	for _, fn := range []func(context.Context, *env.Env, bool) error{
		runReposImpl,
		runCorpusImpl,
		runMicroImpl,
	} {
		if err := fn(ctx, e, false); err != nil {
			return err
		}
	}
	return nil
}

func runRepos(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	return runReposImpl(ctx, e, true)
}

func runReposImpl(ctx context.Context, e *env.Env, emitMeta bool) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	sampleCfg := repos.SampleConfig{
		Repo:              command.GetFlag(ctx, flagRepo),
		Sample:            command.GetFlag(ctx, flagSample),
		MaxFiles:          command.GetFlag(ctx, flagMaxFiles),
		MaxFilesPerCommit: command.GetFlag(ctx, flagMaxFilesPerCommit),
		Seed:              command.GetFlag(ctx, flagSeed),
	}
	outCSV := command.GetFlag(ctx, flagOut)
	variantsSpec := command.GetFlag(ctx, flagVariants)
	znkrOnly := command.GetFlag(ctx, flagZnkrOnly)
	prefix := command.GetFlag(ctx, flagPrefix)

	if sampleCfg.Repo != "" {
		if outCSV == "" {
			return command.Usagef("-out is required when -repo is set")
		}
		return benchSingleRepo(e, sampleCfg, outCSV, variantsSpec, znkrOnly, prefix)
	}
	if emitMeta {
		if err := writeMeta(ctx, e); err != nil {
			return err
		}
	}

	resultsDir := resolveDir(command.GetFlag(ctx, flagResultsDir), paths.ResultsDir)
	reposDir := resolveDir(command.GetFlag(ctx, flagReposDir), paths.ReposDir)
	if err := os.MkdirAll(resultsDir, 0o755); err != nil {
		return err
	}
	repoList, err := repos.Load(paths.EvalDir)
	if err != nil {
		return err
	}
	bin := filepath.Join(paths.BuildDir, "eval")
	task := ui.Start(e.Stdout, "bench repos", int64(len(repoList)))
	evaluated := 0
	for _, repo := range repoList {
		target := filepath.Join(reposDir, repo.Name+".git")
		if info, err := os.Stat(target); err != nil || !info.IsDir() {
			task.Warnf("skip %s (missing %s)", repo.Name, target)
			task.Add(1)
			continue
		}
		task.SetDetail(repo.Name)
		csvPath := filepath.Join(resultsDir, fmt.Sprintf("eval_%s.csv", repo.Name))
		cmdArgs := []string{
			"bench", "repos",
			"-repo", target,
			"-sample", strconv.Itoa(sampleCfg.Sample),
			"-max-files", strconv.Itoa(sampleCfg.MaxFiles),
			"-max-files-per-commit", strconv.Itoa(sampleCfg.MaxFilesPerCommit),
			"-seed", strconv.FormatUint(sampleCfg.Seed, 10),
			"-out", csvPath,
		}
		if variantsSpec != "" {
			cmdArgs = append(cmdArgs, "-variants", variantsSpec)
		}
		if znkrOnly {
			cmdArgs = append(cmdArgs, "-znkr-only")
		}
		if prefix != "" {
			cmdArgs = append(cmdArgs, "-prefix", prefix)
		}
		cmd := exec.Command(bin, cmdArgs...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return task.Fail(fmt.Errorf("evaluating %s: %w\n%s", repo.Name, err, strings.TrimSpace(string(out))))
		}
		if line := strings.TrimSpace(string(out)); line != "" {
			// Strip leading "bench <repo>: " prefix from non-TTY child output.
			if _, after, ok := strings.Cut(line, ": "); ok {
				line = after
			}
			task.Item(repo.Name, line)
		}
		evaluated++
		task.Add(1)
	}
	task.Done(fmt.Sprintf("%d/%d repositories -> %s", evaluated, len(repoList), resultsDir))
	return nil
}

func benchSingleRepo(e *env.Env, cfg repos.SampleConfig, outCSV, variantsSpec string, znkrOnly bool, prefix string) error {
	variants, err := impls.SelectVariants(variantsSpec, znkrOnly, prefix)
	if err != nil {
		return err
	}
	collected, err := repos.CollectChanges(cfg)
	if err != nil {
		return err
	}

	outFile, err := os.Create(outCSV)
	if err != nil {
		return fmt.Errorf("creating bench file: %v", err)
	}
	defer outFile.Close()
	w := csv.NewWriter(outFile)
	if err := w.Write([]string{"commit_id", "file", "variant", "N", "M", "D", "duration_ns", "old_bytes", "new_bytes", "old_lines", "new_lines"}); err != nil {
		return fmt.Errorf("writing csv header: %v", err)
	}

	runtime.GC()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	repoName := strings.TrimSuffix(filepath.Base(cfg.Repo), ".git")
	task := ui.Start(e.Stdout, "bench "+repoName, int64(len(collected)))
	seenCommits := make(map[string]struct{}, len(collected))
	rng := rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x517cc1b727220a95))
	best := make([]int64, len(variants))
	eds := make([]int, len(variants))
	for _, ch := range collected {
		N, M := repos.TrimmedLines(ch.Old, ch.New)
		oldLines, newLines := repos.CountLines(ch.Old), repos.CountLines(ch.New)
		oldBytes, newBytes := []byte(ch.Old), []byte(ch.New)

		impls.MeasureFile(variants, rng, ch.Old, ch.New, oldBytes, newBytes, best, eds)

		for i, v := range variants {
			if best[i] >= 0 {
				if err := w.Write([]string{
					ch.CommitID, ch.Filename, v.Name,
					strconv.Itoa(N), strconv.Itoa(M), strconv.Itoa(eds[i]), strconv.FormatInt(best[i], 10),
					strconv.Itoa(len(ch.Old)), strconv.Itoa(len(ch.New)),
					strconv.Itoa(oldLines), strconv.Itoa(newLines),
				}); err != nil {
					return task.Fail(fmt.Errorf("writing csv row: %v", err))
				}
			}
		}
		seenCommits[ch.CommitID] = struct{}{}
		task.Add(1)
	}

	w.Flush()
	if err := w.Error(); err != nil {
		return task.Fail(fmt.Errorf("flushing bench csv: %v", err))
	}
	if err := outFile.Close(); err != nil {
		return task.Fail(fmt.Errorf("closing bench csv: %v", err))
	}
	task.Done(fmt.Sprintf("%d files, %d commits (%s)",
		len(collected), len(seenCommits), runtime.Version()))
	return nil
}

type weightedSample struct {
	ns   int64
	reps int
}

type corpusStats struct {
	files       int
	weightSum   float64
	totalNs     float64
	refTotalNs  float64
	logRatioSum float64
	logWeight   float64
	totalEdits  float64
	totalOpt    float64
	gt5ErrFiles int
	samples     []weightedSample
}

func weightedPercentile(samples []weightedSample, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	slices.SortFunc(sorted, func(a, b weightedSample) int {
		if a.ns < b.ns {
			return -1
		}
		if a.ns > b.ns {
			return 1
		}
		return 0
	})
	total := 0
	for _, s := range sorted {
		total += s.reps
	}
	target := math.Ceil((p / 100.0) * float64(total))
	if target < 1 {
		target = 1
	}
	cum := 0
	for _, s := range sorted {
		cum += s.reps
		if float64(cum) >= target {
			return float64(s.ns)
		}
	}
	return float64(sorted[len(sorted)-1].ns)
}

func fmtDuration(ns float64) string {
	switch {
	case ns >= 1e9:
		return fmt.Sprintf("%.2fs", ns/1e9)
	case ns >= 1e6:
		return fmt.Sprintf("%.2fms", ns/1e6)
	case ns >= 1e3:
		return fmt.Sprintf("%.1fµs", ns/1e3)
	default:
		return fmt.Sprintf("%.0fns", ns)
	}
}

func runCorpusCmd(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	return runCorpusImpl(ctx, e, true)
}

func runCorpusImpl(ctx context.Context, e *env.Env, emitMeta bool) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	manifest := resolveDir(command.GetFlag(ctx, flagManifest), paths.Manifest)
	reposDir := resolveDir(command.GetFlag(ctx, flagReposDir), paths.ReposDir)
	variantsSpec := command.GetFlag(ctx, flagVariants)
	if variantsSpec == "" {
		variantsSpec = "all"
	}
	znkrOnly := command.GetFlag(ctx, flagZnkrOnly)
	prefix := command.GetFlag(ctx, flagPrefix)
	seed := command.GetFlag(ctx, flagSeed)
	outCSV := command.GetFlag(ctx, flagOut)

	if outCSV != "" {
		return benchCorpusDirect(ctx, e, manifest, reposDir, outCSV, variantsSpec, znkrOnly, prefix, seed)
	}
	if emitMeta {
		if err := writeMeta(ctx, e); err != nil {
			return err
		}
	}

	resultsDir := resolveDir(command.GetFlag(ctx, flagResultsDir), paths.ResultsDir)
	if err := os.MkdirAll(resultsDir, 0o755); err != nil {
		return err
	}
	bin := filepath.Join(paths.BuildDir, "eval")
	tag := strings.ReplaceAll(variantsSpec, ",", "_")
	csvPath := filepath.Join(resultsDir, fmt.Sprintf("corpus_%s.csv", tag))
	mdPath := filepath.Join(resultsDir, fmt.Sprintf("corpus_%s.md", tag))
	return repos.RunCmdTee("", mdPath, bin, "bench", "corpus",
		"-manifest", manifest,
		"-repos-dir", reposDir,
		"-variants", variantsSpec,
		"-out", csvPath,
	)
}

func benchCorpusDirect(ctx context.Context, e *env.Env, manifest, reposDir, outCSV, variantsSpec string, znkrOnly bool, prefix string, seed uint64) error {
	variants, err := impls.SelectVariants(variantsSpec, znkrOnly, prefix)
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

	var (
		outFile *os.File
		w       *csv.Writer
	)
	if outCSV != "" {
		outFile, err = os.Create(outCSV)
		if err != nil {
			return fmt.Errorf("creating bench file: %v", err)
		}
		defer outFile.Close()
		w = csv.NewWriter(outFile)
		if err := w.Write([]string{"id", "repo", "file", "stratum", "reps", "variant", "N", "M", "D", "D_min", "duration_ns", "old_bytes", "new_bytes", "old_lines", "new_lines"}); err != nil {
			return fmt.Errorf("writing csv header: %v", err)
		}
	}

	znkrIdx := -1
	for i, v := range variants {
		if v.BaseName == "znkr" {
			znkrIdx = i
			break
		}
	}

	runtime.GC()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Render progress on stderr so stdout (teed to corpus_*.md) stays clean.
	task := ui.Start(e.Stderr, "bench corpus", int64(len(entries)))
	stats := make([]corpusStats, len(variants))
	rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
	best := make([]int64, len(variants))
	eds := make([]int, len(variants))
	tStart := time.Now()

	for i := range entries {
		ent := &entries[i]
		task.SetDetail(ent.Stratum)
		oldStr, newStr := string(ent.X), string(ent.Y)
		oldLines, newLines := repos.CountLines(oldStr), repos.CountLines(newStr)

		impls.MeasureFile(variants, rng, oldStr, newStr, ent.X, ent.Y, best, eds)

		wt := ent.Weight
		if wt <= 0 {
			wt = float64(ent.Reps)
		}
		for vi, v := range variants {
			if best[vi] < 0 {
				continue
			}
			st := &stats[vi]
			st.files += ent.Reps
			st.weightSum += wt
			st.totalNs += wt * float64(best[vi])
			if znkrIdx >= 0 && best[znkrIdx] >= 0 {
				st.refTotalNs += wt * float64(best[znkrIdx])
				tv := max(int64(1), best[vi])
				tz := max(int64(1), best[znkrIdx])
				st.logRatioSum += wt * math.Log(float64(tv)/float64(tz))
				st.logWeight += wt
			}
			st.totalEdits += wt * float64(eds[vi])
			st.totalOpt += wt * float64(ent.DMin)
			if ent.DMin > 0 && float64(eds[vi]-ent.DMin)/float64(ent.DMin) > 0.05 {
				st.gt5ErrFiles += ent.Reps
			}
			st.samples = append(st.samples, weightedSample{ns: best[vi], reps: ent.Reps})

			if w != nil {
				if err := w.Write([]string{
					ent.ID, ent.Repo, ent.File, ent.Stratum, strconv.Itoa(ent.Reps), v.Name,
					strconv.Itoa(ent.N), strconv.Itoa(ent.M), strconv.Itoa(eds[vi]), strconv.Itoa(ent.DMin),
					strconv.FormatInt(best[vi], 10), strconv.Itoa(len(ent.X)), strconv.Itoa(len(ent.Y)),
					strconv.Itoa(oldLines), strconv.Itoa(newLines),
				}); err != nil {
					return task.Fail(fmt.Errorf("writing csv row: %v", err))
				}
			}
		}
		task.Add(1)
	}
	task.Stop()

	if w != nil {
		w.Flush()
		if err := w.Error(); err != nil {
			return fmt.Errorf("flushing bench csv: %v", err)
		}
		if err := outFile.Close(); err != nil {
			return fmt.Errorf("closing bench csv: %v", err)
		}
	}

	totalReps := 0
	for i := range entries {
		totalReps += entries[i].Reps
	}
	fmt.Fprintf(e.Stdout, "Corpus benchmark (%s, %d entries weighted to %d files, elapsed %v)\n\n",
		runtime.Version(), len(entries), totalReps, time.Since(tStart).Round(time.Millisecond))
	fmt.Fprintln(e.Stdout, "| Variant | Files | Total | Factor | File GM | p50 | p99 | Excess Edits | >5% Excess |")
	fmt.Fprintln(e.Stdout, "|:---|---:|---:|---:|---:|---:|---:|---:|---:|")
	for vi, v := range variants {
		st := &stats[vi]
		if st.files == 0 {
			continue
		}
		factorStr := "—"
		if st.refTotalNs > 0 {
			factorStr = fmt.Sprintf("%.2fx", st.totalNs/st.refTotalNs)
		}
		fgmStr := "—"
		if st.logWeight > 0 {
			fgmStr = fmt.Sprintf("%.2fx", math.Exp(st.logRatioSum/st.logWeight))
		}
		errPct := 0.0
		if st.totalOpt > 0 {
			errPct = 100.0 * (st.totalEdits - st.totalOpt) / st.totalOpt
		}
		fmt.Fprintf(e.Stdout, "| %s | %d | %s | %s | %s | %s | %s | %+.2f%% | %d |\n",
			v.Name,
			st.files,
			fmtDuration(st.totalNs),
			factorStr,
			fgmStr,
			fmtDuration(weightedPercentile(st.samples, 50)),
			fmtDuration(weightedPercentile(st.samples, 99)),
			errPct,
			st.gt5ErrFiles,
		)
	}
	return nil
}

func runMicro(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	return runMicroImpl(ctx, e, true)
}

func runMicroImpl(ctx context.Context, e *env.Env, emitMeta bool) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	if emitMeta {
		if err := writeMeta(ctx, e); err != nil {
			return err
		}
	}
	resultsDir := resolveDir(command.GetFlag(ctx, flagResultsDir), paths.ResultsDir)
	goBin := command.GetFlag(ctx, flagGo)
	count := command.GetFlag(ctx, flagCount)
	benchTimeMS := command.GetFlag(ctx, flagBenchTimeMS)

	if err := os.MkdirAll(resultsDir, 0o755); err != nil {
		return err
	}
	tdOut := filepath.Join(resultsDir, "micro_textdiff.txt")
	genOut := filepath.Join(resultsDir, "micro_generic.txt")
	task := ui.Start(e.Stdout, "bench micro", 2)
	task.SetDetail("textdiff (Mixed/Buckets)")
	if err := repos.RunCmdToFile(paths.RepoRoot, tdOut,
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
	if err := repos.RunCmdToFile(paths.RepoRoot, genOut,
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

func parseGoSIMD(goVer string) bool {
	for tok := range strings.FieldsSeq(goVer) {
		if lang := version.Lang(tok); lang != "" {
			return version.Compare(lang, "go1.28") >= 0
		}
	}
	return false
}

func detectCPUModel() string {
	if runtime.GOOS == "darwin" {
		if s := repos.CmdFirstLine("sysctl", "-n", "machdep.cpu.brand_string"); s != "" {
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

func writeMeta(ctx context.Context, e *env.Env) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	resultsDir := resolveDir(command.GetFlag(ctx, flagResultsDir), paths.ResultsDir)
	goBin := command.GetFlag(ctx, flagGo)
	ccBin := command.GetFlag(ctx, flagCC)
	if ccBin == "" {
		ccBin = e.Getenv("CC")
	}
	if ccBin == "" {
		ccBin = "cc"
	}

	if err := os.MkdirAll(resultsDir, 0o755); err != nil {
		return err
	}
	outPath := filepath.Join(resultsDir, "meta.json")
	goVer := repos.CmdFirstLine(goBin, "version")
	commit := repos.CmdFirstLine("git", "-C", paths.RepoRoot, "rev-parse", "--short", "HEAD")
	if commit == "" {
		commit = repos.CmdFirstLine("jj", "-R", paths.RepoRoot, "log", "-r", "@", "--no-graph", "-T", "commit_id.short()")
	}
	simd := parseGoSIMD(goVer)
	cpuModel := detectCPUModel()
	meta := struct {
		TimestampUTC      string `json:"timestamp_utc"`
		OSArch            string `json:"os_arch"`
		CPUModel          string `json:"cpu_model"`
		GoVersion         string `json:"go_version"`
		SIMDEnabled       bool   `json:"simd_enabled"`
		GCCVersion        string `json:"gcc_version"`
		RustcVersion      string `json:"rustc_version"`
		ZnkrCommit        string `json:"znkr_commit"`
		SampleCommits     int    `json:"sample_commits"`
		MaxFiles          int    `json:"max_files"`
		MaxFilesPerCommit int    `json:"max_files_per_commit"`
		Seed              uint64 `json:"seed"`
		SynthCount        int    `json:"synth_count"`
		SynthTargetMS     int    `json:"synth_target_ms"`
	}{
		TimestampUTC:      time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		OSArch:            runtime.GOOS + "/" + runtime.GOARCH,
		CPUModel:          cpuModel,
		GoVersion:         goVer,
		SIMDEnabled:       simd,
		GCCVersion:        repos.CmdFirstLine(ccBin, "--version"),
		RustcVersion:      repos.CmdFirstLine("rustc", "--version"),
		ZnkrCommit:        commit,
		SampleCommits:     command.GetFlag(ctx, flagSample),
		MaxFiles:          command.GetFlag(ctx, flagMaxFiles),
		MaxFilesPerCommit: command.GetFlag(ctx, flagMaxFilesPerCommit),
		Seed:              command.GetFlag(ctx, flagSeed),
		SynthCount:        command.GetFlag(ctx, flagCount),
		SynthTargetMS:     command.GetFlag(ctx, flagBenchTimeMS),
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return err
	}
	simdLabel := "no-SIMD"
	if simd {
		simdLabel = "SIMD"
	}
	ui.Info(e.Stdout, "meta", fmt.Sprintf("%s · %s · %s (%s) · %s -> %s",
		meta.OSArch, cpuModel, goVer, simdLabel, commit, outPath))
	return nil
}
