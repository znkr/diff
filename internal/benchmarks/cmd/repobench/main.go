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

// Repobench benchmarks Go, Rust, and C diff implementations on git repository
// history or on the stratified 10-repository corpus, and extracts selected
// diffs from git history as txtar fixtures.
//
// In repository benchmark mode (-repo with -bench), repobench reads non-merge
// commits from -repo (dropping the oldest commit when more than one exists),
// optionally shuffles and caps them with -sample and -seed, and visits changed
// files in sorted filename order per commit up to -max-files. It skips .zip,
// .syso, identical, binary, and non-UTF-8 files. Benchmark output is written as
// CSV with columns:
//
//	commit_id,file,variant,N,M,D,duration_ns,old_bytes,new_bytes,old_lines,new_lines
//
// In corpus benchmark mode (-corpus), repobench loads the stratified corpus
// described by -manifest (default: internal/benchmarks/corpus.json, using
// -repos-dir for offline fetches when set), benchmarks each entry, prints a
// 10k-weighted Markdown summary table to stdout, and optionally writes per-entry
// results to -bench with columns:
//
//	id,repo,file,stratum,reps,variant,N,M,D,D_min,duration_ns,old_bytes,new_bytes,old_lines,new_lines
//
// For each diff in either benchmark mode, repobench shuffles the variant order
// deterministically from -seed, then for each active variant runs one untimed
// warmup call followed by 2 to 5 back-to-back timed calls (stopping after call
// 2 once 10ms have elapsed for that variant), and records the shortest duration
// per variant. N and M are line counts after trimming common prefix and suffix
// bytes, and D is the number of '+' and '-' lines inside unified diff hunks.
//
// Variant selection is controlled by -variants:
//   - default (or empty): znkr, znkr-indent, go-internal, udiff, znkr-minimal,
//     plus imara-hist, imara-hist-indent, xdiff-hist, and xdiff-hist-indent
//     when built with -tags ffi.
//   - all: every registered variant, adding znkr-fast, diffmatchpatch, godebug,
//     and mb0 (inputs up to 64 KiB), and (with -tags ffi) imara-myers,
//     imara-minimal, similar, similar-patience, xdiff-myers, xdiff-minimal, and
//     xdiff-patience.
//   - comma-separated names: only the named variants in the given order.
//
// Passing -znkr-only runs only znkr, znkr-indent, and znkr-minimal. Passing
// -prefix prepends a prefix to the znkr variant names.
//
// In extract mode (-extract-manifest), repobench reads a CSV file with columns
// commit_id,file,out_path (with an optional header row) and writes each diff as
// a txtar archive containing sections x and y and a Source header comment
// labeled by -repo-label (defaulting to the base name of -repo).
//
// Usage, from internal/benchmarks:
//
//	go run ./cmd/repobench -repo <repo> -sample 1000 -max-files 1000 -bench eval.csv
//	go run -tags ffi ./cmd/repobench -corpus -variants all
//	go run -tags ffi ./cmd/repobench -corpus -variants znkr,go-internal,imara-hist,xdiff-hist -bench corpus.csv
//	go run ./cmd/repobench -repo <repo> -extract-manifest manifest.csv
package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"znkr.io/diff"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/benchmarks"
	"znkr.io/diff/internal/git"
	"znkr.io/diff/textdiff"
)

type config struct {
	repo            string
	corpus          bool
	manifest        string
	reposDir        string
	sample          int
	seed            uint64
	maxFiles        int
	bench           string
	variants        string
	znkrOnly        bool
	prefix          string
	extractManifest string
	repoLabel       string
}

type benchVariant struct {
	name      string
	baseName  string
	isDefault bool
	isZnkr    bool
	maxSize   int
	run       func(old, new string, oldBytes, newBytes []byte) (ns int64, edits int)
}

func main() {
	var cfg config
	flag.StringVar(&cfg.repo, "repo", "", "repository to use for evaluation")
	flag.BoolVar(&cfg.corpus, "corpus", false, "benchmark on the stratified corpus (corpus.json)")
	flag.StringVar(&cfg.manifest, "manifest", "", "path to corpus.json in -corpus mode (default: internal/benchmarks/corpus.json)")
	flag.StringVar(&cfg.reposDir, "repos-dir", "", "optional directory of local bare <repo>.git clones for offline -corpus fetching")
	flag.IntVar(&cfg.sample, "sample", 0, "if >0, sample commits to the value of the flag")
	flag.Uint64Var(&cfg.seed, "seed", 42, "RNG seed for deterministic commit sampling")
	flag.IntVar(&cfg.maxFiles, "max-files", 0, "if >0, cap evaluated text files per repo for equal weighting (in -bench mode)")
	flag.StringVar(&cfg.bench, "bench", "", "write diff timings to this CSV `file`")
	flag.StringVar(&cfg.variants, "variants", "", "variants to run: default, all, or comma-separated names")
	flag.BoolVar(&cfg.znkrOnly, "znkr-only", false, "in benchmark mode, run only znkr variants")
	flag.StringVar(&cfg.prefix, "prefix", "", "optional prefix for znkr variant names in benchmark mode")
	flag.StringVar(&cfg.extractManifest, "extract-manifest", "", "CSV file (commit_id,file,out_path) of diffs to extract as txtar .test fixtures")
	flag.StringVar(&cfg.repoLabel, "repo-label", "", "repository label written into extracted txtar fixture comments")
	flag.Parse()

	if len(flag.CommandLine.Args()) > 0 {
		fmt.Fprintf(os.Stderr, "error: unexpected command line arguments: %v\n", flag.CommandLine.Args())
		os.Exit(1)
	}

	var err error
	switch {
	case cfg.extractManifest != "":
		err = runExtract(&cfg)
	case cfg.corpus:
		if cfg.repo != "" {
			err = fmt.Errorf("-corpus and -repo cannot be combined")
		} else {
			err = runCorpus(&cfg)
		}
	case cfg.bench != "":
		err = runBench(&cfg)
	default:
		err = fmt.Errorf("specify -corpus, -bench, or -extract-manifest")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func countLines(s string) int {
	n := strings.Count(s, "\n")
	if len(s) > 0 && s[len(s)-1] != '\n' {
		n++
	}
	return n
}

func trimmedLines(old, new string) (int, int) {
	for len(old) > 0 && len(new) > 0 && old[0] == new[0] {
		old = old[1:]
		new = new[1:]
	}
	for len(old) > 0 && len(new) > 0 && old[len(old)-1] == new[len(new)-1] {
		old = old[:len(old)-1]
		new = new[:len(new)-1]
	}
	return countLines(old), countLines(new)
}

func isBinaryOrNonUTF8(s string) bool {
	if strings.IndexByte(s, 0) >= 0 {
		return true
	}
	return !utf8.ValidString(s)
}

func sampleCommits(commitIDs []string, sample int, seed uint64) []string {
	if len(commitIDs) > 1 {
		// Drop the oldest commit in case of shallow clones with a grafted boundary.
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

func allVariants(prefix string) []benchVariant {
	variants := []benchVariant{
		{
			name:      prefix + "znkr",
			baseName:  "znkr",
			isDefault: true,
			isZnkr:    true,
			run:       benchmarks.BenchmarkZnkr(),
		},
		{
			name:      prefix + "znkr-indent",
			baseName:  "znkr-indent",
			isDefault: true,
			isZnkr:    true,
			run:       benchmarks.BenchmarkZnkr(textdiff.IndentHeuristic()),
		},
		{
			name:     prefix + "znkr-fast",
			baseName: "znkr-fast",
			isZnkr:   true,
			run:      benchmarks.BenchmarkZnkr(diff.Fast()),
		},
	}
	for _, impl := range benchmarks.Impls {
		if strings.HasPrefix(impl.Name, "znkr") {
			continue
		}
		variants = append(variants, benchVariant{
			name:      impl.Name,
			baseName:  impl.Name,
			isDefault: impl.Name == "go-internal" || impl.Name == "udiff",
			maxSize:   impl.MaxSize,
			run:       impl.BenchmarkFn,
		})
	}
	variants = append(variants, ffiVariants()...)
	variants = append(variants, benchVariant{
		name:      prefix + "znkr-minimal",
		baseName:  "znkr-minimal",
		isDefault: true,
		isZnkr:    true,
		run:       benchmarks.BenchmarkZnkr(diff.Minimal()),
	})
	return variants
}

func selectVariants(cfg *config) ([]benchVariant, error) {
	if cfg.znkrOnly && cfg.variants != "" {
		return nil, fmt.Errorf("-znkr-only and -variants cannot be combined")
	}
	all := allVariants(cfg.prefix)
	if cfg.znkrOnly {
		var out []benchVariant
		for _, v := range all {
			if v.isZnkr && v.isDefault {
				out = append(out, v)
			}
		}
		return out, nil
	}
	spec := strings.TrimSpace(cfg.variants)
	if spec == "" || spec == "default" {
		var out []benchVariant
		for _, v := range all {
			if v.isDefault {
				out = append(out, v)
			}
		}
		return out, nil
	}
	if spec == "all" {
		return all, nil
	}

	byName := make(map[string]benchVariant, len(all)*2)
	names := make([]string, 0, len(all))
	for _, v := range all {
		byName[v.baseName] = v
		byName[v.name] = v
		names = append(names, v.baseName)
	}
	seen := make(map[string]bool)
	var out []benchVariant
	for tok := range strings.SplitSeq(spec, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		v, ok := byName[tok]
		if !ok {
			return nil, fmt.Errorf("unknown variant %q (available: %s)", tok, strings.Join(names, ", "))
		}
		if seen[v.baseName] {
			continue
		}
		seen[v.baseName] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no variants selected (available: %s)", strings.Join(names, ", "))
	}
	return out, nil
}

func measureFile(variants []benchVariant, rng *rand.Rand, old, new string, oldBytes, newBytes []byte, best []int64, eds []int) {
	totalLen := len(old) + len(new)
	var orderBuf [32]int
	var order []int
	if len(variants) <= len(orderBuf) {
		order = orderBuf[:len(variants)]
	} else {
		order = make([]int, len(variants))
	}
	for i := range best {
		best[i] = -1
		order[i] = i
	}
	if rng != nil {
		rng.Shuffle(len(order), func(a, b int) {
			order[a], order[b] = order[b], order[a]
		})
	}

	for _, i := range order {
		v := variants[i]
		if v.maxSize > 0 && totalLen > v.maxSize {
			continue
		}
		// One untimed warmup call followed by back-to-back timed calls gives
		// every variant the same cache warmth without sibling-adjacency bias.
		_, _ = v.run(old, new, oldBytes, newBytes)

		vStart := time.Now()
		for round := 0; round < 5 && (round < 2 || time.Since(vStart) < 10*time.Millisecond); round++ {
			ns, ed := v.run(old, new, oldBytes, newBytes)
			if ns < 0 {
				continue
			}
			if best[i] < 0 || ns < best[i] {
				best[i] = ns
				eds[i] = ed
			}
		}
	}
}

func runBench(cfg *config) error {
	variants, err := selectVariants(cfg)
	if err != nil {
		return err
	}
	repo, err := git.Open(cfg.repo)
	if err != nil {
		return fmt.Errorf("opening git repository: %v", err)
	}

	commitIDs, err := repo.RevList()
	if err != nil {
		repo.Close()
		return fmt.Errorf("reading rev-list: %v", err)
	}
	commitIDs = sampleCommits(commitIDs, cfg.sample, cfg.seed)

	outFile, err := os.Create(cfg.bench)
	if err != nil {
		repo.Close()
		return fmt.Errorf("creating bench file: %v", err)
	}
	defer outFile.Close()
	w := bufio.NewWriter(outFile)
	if _, err := w.WriteString("commit_id,file,variant,N,M,D,duration_ns,old_bytes,new_bytes,old_lines,new_lines\n"); err != nil {
		repo.Close()
		return fmt.Errorf("writing csv header: %v", err)
	}

	type change struct {
		commitID string
		filename string
		old, new string
	}
	// Deterministic collection in sampled commit order with sorted filenames so
	// separate binaries and runs process the exact same file set when -max-files
	// is set.
	changes := make(chan change, 64)
	stopFeed := make(chan struct{})
	var feedDone sync.WaitGroup
	feedDone.Add(1)
	go func() {
		defer func() {
			repo.Close()
			close(changes)
			feedDone.Done()
		}()
		var mu sync.Mutex
		for _, cid := range commitIDs {
			select {
			case <-stopFeed:
				return
			default:
			}
			files, err := repo.DiffTreeRaw(cid)
			if err != nil {
				continue
			}
			var batch []change
			var wg sync.WaitGroup
			for _, f := range files {
				if strings.HasSuffix(f.Name, ".zip") || strings.HasSuffix(f.Name, ".syso") {
					continue
				}
				wg.Add(1)
				fname := f.Name
				repo.Read([]string{f.OldID, f.NewID}, func(res []string) {
					mu.Lock()
					batch = append(batch, change{commitID: cid, filename: fname, old: res[0], new: res[1]})
					mu.Unlock()
					wg.Done()
				})
			}
			wg.Wait()
			slices.SortFunc(batch, func(a, b change) int { return strings.Compare(a.filename, b.filename) })
			for _, ch := range batch {
				select {
				case changes <- ch:
				case <-stopFeed:
					return
				}
			}
		}
	}()

	processed := 0
	tStart := time.Now()
	rng := rand.New(rand.NewPCG(cfg.seed, cfg.seed^0x517cc1b727220a95))
	best := make([]int64, len(variants))
	eds := make([]int, len(variants))
	stopped := false
	for ch := range changes {
		if cfg.maxFiles > 0 && processed >= cfg.maxFiles {
			if !stopped {
				close(stopFeed)
				stopped = true
			}
			continue
		}
		if ch.old == ch.new || isBinaryOrNonUTF8(ch.old) || isBinaryOrNonUTF8(ch.new) {
			continue
		}
		N, M := trimmedLines(ch.old, ch.new)
		oldLines, newLines := countLines(ch.old), countLines(ch.new)
		oldBytes, newBytes := []byte(ch.old), []byte(ch.new)

		measureFile(variants, rng, ch.old, ch.new, oldBytes, newBytes, best, eds)

		for i, v := range variants {
			if best[i] >= 0 {
				if _, err := fmt.Fprintf(w, "%s,%q,%s,%d,%d,%d,%d,%d,%d,%d,%d\n",
					ch.commitID, ch.filename, v.name, N, M, eds[i], best[i],
					len(ch.old), len(ch.new), oldLines, newLines); err != nil {
					if !stopped {
						close(stopFeed)
						stopped = true
					}
					feedDone.Wait()
					return fmt.Errorf("writing csv row: %v", err)
				}
			}
		}
		processed++
	}
	feedDone.Wait()

	if err := w.Flush(); err != nil {
		return fmt.Errorf("flushing bench csv: %v", err)
	}
	if err := outFile.Close(); err != nil {
		return fmt.Errorf("closing bench csv: %v", err)
	}
	fmt.Printf("Bench %s (%s): %d files in %v\n", cfg.repo, runtime.Version(), processed, time.Since(tStart).Round(time.Millisecond))
	return nil
}

type weightedSample struct {
	ns   int64
	reps int
}

type corpusStats struct {
	files       int
	totalNs     int64
	refTotalNs  int64
	totalEdits  int64
	totalOpt    int64
	gt5ErrFiles int
	samples     []weightedSample
}

func weightedPercentile(samples []weightedSample, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := make([]weightedSample, len(samples))
	copy(sorted, samples)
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

func runCorpus(cfg *config) error {
	variants, err := selectVariants(cfg)
	if err != nil {
		return err
	}
	entries, err := benchdata.LoadCorpus(context.Background(), benchdata.FetchOptions{
		ManifestPath: cfg.manifest,
		ReposDir:     cfg.reposDir,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", args...)
		},
	})
	if err != nil {
		return fmt.Errorf("loading corpus: %v", err)
	}

	var (
		outFile *os.File
		w       *bufio.Writer
	)
	if cfg.bench != "" {
		outFile, err = os.Create(cfg.bench)
		if err != nil {
			return fmt.Errorf("creating bench file: %v", err)
		}
		defer outFile.Close()
		w = bufio.NewWriter(outFile)
		if _, err := w.WriteString("id,repo,file,stratum,reps,variant,N,M,D,D_min,duration_ns,old_bytes,new_bytes,old_lines,new_lines\n"); err != nil {
			return fmt.Errorf("writing csv header: %v", err)
		}
	}

	znkrIdx := -1
	for i, v := range variants {
		if v.baseName == "znkr" {
			znkrIdx = i
			break
		}
	}

	stats := make([]corpusStats, len(variants))
	rng := rand.New(rand.NewPCG(cfg.seed, cfg.seed^0x517cc1b727220a95))
	best := make([]int64, len(variants))
	eds := make([]int, len(variants))
	tStart := time.Now()

	for i := range entries {
		e := &entries[i]
		oldStr, newStr := string(e.X), string(e.Y)
		oldLines, newLines := countLines(oldStr), countLines(newStr)

		measureFile(variants, rng, oldStr, newStr, e.X, e.Y, best, eds)

		for vi, v := range variants {
			if best[vi] < 0 {
				continue
			}
			st := &stats[vi]
			st.files += e.Reps
			st.totalNs += int64(e.Reps) * best[vi]
			if znkrIdx >= 0 && best[znkrIdx] >= 0 {
				st.refTotalNs += int64(e.Reps) * best[znkrIdx]
			}
			st.totalEdits += int64(e.Reps) * int64(eds[vi])
			st.totalOpt += int64(e.Reps) * int64(e.DMin)
			if e.DMin > 0 && float64(eds[vi]-e.DMin)/float64(e.DMin) > 0.05 {
				st.gt5ErrFiles += e.Reps
			}
			st.samples = append(st.samples, weightedSample{ns: best[vi], reps: e.Reps})

			if w != nil {
				if _, err := fmt.Fprintf(w, "%s,%s,%q,%s,%d,%s,%d,%d,%d,%d,%d,%d,%d,%d,%d\n",
					e.ID, e.Repo, e.File, e.Stratum, e.Reps, v.name, e.N, e.M, eds[vi], e.DMin, best[vi],
					len(e.X), len(e.Y), oldLines, newLines); err != nil {
					return fmt.Errorf("writing csv row: %v", err)
				}
			}
		}
	}

	if w != nil {
		if err := w.Flush(); err != nil {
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
	fmt.Printf("Corpus benchmark (%s, %d entries weighted to %d files, elapsed %v)\n\n",
		runtime.Version(), len(entries), totalReps, time.Since(tStart).Round(time.Millisecond))
	fmt.Println("| Variant | Files | Total | Factor | p50 | p99 | Edit Err | >5% Err |")
	fmt.Println("|:---|---:|---:|---:|---:|---:|---:|---:|")
	for vi, v := range variants {
		st := &stats[vi]
		if st.files == 0 {
			continue
		}
		factorStr := "—"
		if st.refTotalNs > 0 {
			factorStr = fmt.Sprintf("%.2fx", float64(st.totalNs)/float64(st.refTotalNs))
		}
		errPct := 0.0
		if st.totalOpt > 0 {
			errPct = 100.0 * float64(st.totalEdits-st.totalOpt) / float64(st.totalOpt)
		}
		fmt.Printf("| %s | %d | %s | %s | %s | %s | %+.2f%% | %d |\n",
			v.name,
			st.files,
			fmtDuration(float64(st.totalNs)),
			factorStr,
			fmtDuration(weightedPercentile(st.samples, 50)),
			fmtDuration(weightedPercentile(st.samples, 99)),
			errPct,
			st.gt5ErrFiles,
		)
	}
	return nil
}

func runExtract(cfg *config) error {
	f, err := os.Open(cfg.extractManifest)
	if err != nil {
		return fmt.Errorf("opening extract manifest: %v", err)
	}
	defer f.Close()

	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return fmt.Errorf("reading extract manifest: %v", err)
	}
	repo, err := git.Open(cfg.repo)
	if err != nil {
		return fmt.Errorf("opening git repository: %v", err)
	}
	defer repo.Close()

	label := cfg.repoLabel
	if label == "" {
		label = filepath.Base(cfg.repo)
	}

	extracted := 0
	for idx, row := range rows {
		if idx == 0 && len(row) >= 3 && row[0] == "commit_id" {
			continue
		}
		if len(row) < 3 {
			return fmt.Errorf("manifest row %d: expected commit_id,file,out_path", idx+1)
		}
		cid, fname, outPath := row[0], row[1], row[2]
		files, err := repo.DiffTreeRaw(cid)
		if err != nil {
			return fmt.Errorf("diff-tree %s: %v", cid, err)
		}
		var target *git.FileDiff
		for i := range files {
			if files[i].Name == fname {
				target = &files[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("file %q not found in commit %s", fname, cid)
		}

		var oldData, newData string
		var wg sync.WaitGroup
		wg.Add(1)
		repo.Read([]string{target.OldID, target.NewID}, func(res []string) {
			oldData, newData = res[0], res[1]
			wg.Done()
		})
		wg.Wait()

		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return fmt.Errorf("mkdir for %s: %v", outPath, err)
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Source: %s @ %s (%s)\n", label, cid, fname)
		sb.WriteString("-- x --\n")
		sb.WriteString(oldData)
		if len(oldData) > 0 && oldData[len(oldData)-1] != '\n' {
			sb.WriteByte('\n')
		}
		sb.WriteString("-- y --\n")
		sb.WriteString(newData)
		if len(newData) > 0 && newData[len(newData)-1] != '\n' {
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(outPath, []byte(sb.String()), 0o644); err != nil {
			return fmt.Errorf("writing %s: %v", outPath, err)
		}
		extracted++
	}
	fmt.Printf("Extracted %d fixtures from %s\n", extracted, label)
	return nil
}
