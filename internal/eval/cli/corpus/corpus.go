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

// Package corpus implements `eval corpus <fetch|sample|extract>`.
package corpus

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/txtar"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/env"
	"znkr.io/diff/internal/eval/internal/git"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
)

var (
	flagResultsDir      = command.StringFlag("results-dir", "", "directory containing eval_*.csv results")
	flagReposDir        = command.StringFlag("repos-dir", "", "directory of local bare <repo>.git clones")
	flagOut             = command.StringFlag("out", "", "output path for corpus.json (default: internal/eval/corpus.json)")
	flagManifest        = command.StringFlag("manifest", "", "path to corpus.json (default: internal/eval/corpus.json)")
	flagCacheDir        = command.StringFlag("cache-dir", "", "local cache directory (default: $ZNKR_DIFF_BENCHDATA or user cache dir)")
	flagWorkers         = command.IntFlag("workers", 12, "number of concurrent download workers")
	flagForce           = command.BoolFlag("force", false, "re-download even if already cached")
	flagQuiet           = command.BoolFlag("quiet", false, "suppress progress output")
	flagRepo            = command.StringFlag("repo", "", "single repository path for extract")
	flagExtractManifest = command.StringFlag("extract-manifest", "", "CSV file (commit_id,file,out_path) for extract")
	flagRepoLabel       = command.StringFlag("repo-label", "", "repository label written into extracted txtar fixtures")
)

// Command returns the `corpus` command.
func Command() command.Command {
	return command.Command{
		Name:     "corpus",
		Synopsis: "<fetch|sample|extract>",
		Short:    "Fetch, sample, or extract the benchmark corpus.",
		Children: []command.Command{
			{
				Name:  "fetch",
				Short: "Download and SHA-256-verify the corpus into the local cache.",
				Flags: []command.Flag{flagManifest, flagCacheDir, flagReposDir, flagWorkers, flagForce, flagQuiet},
				Run:   runFetch,
			},
			{
				Name:  "sample",
				Short: "Deterministically regenerate corpus.json from eval_*.csv.",
				Flags: []command.Flag{flagResultsDir, flagReposDir, flagOut},
				Run:   runSample,
			},
			{
				Name:  "extract",
				Short: "Extract txtar fixtures listed in a CSV manifest.",
				Flags: []command.Flag{flagRepo, flagExtractManifest, flagRepoLabel},
				Run:   runExtract,
			},
		},
	}
}

func runFetch(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	mpath := command.GetFlag(ctx, flagManifest)
	if mpath == "" {
		mpath = paths.Manifest
	}
	quiet := command.GetFlag(ctx, flagQuiet)
	var task *ui.Task
	var logf func(string, ...any)
	if !quiet {
		task = ui.Start(e.Stderr, "corpus fetch", 0)
		task.SetDetail(filepath.Base(mpath))
		logf = func(format string, args ...any) {
			task.Logf("  "+format, args...)
		}
	}

	corpusPath, err := benchdata.Fetch(ctx, benchdata.FetchOptions{
		ManifestPath: mpath,
		CacheDir:     command.GetFlag(ctx, flagCacheDir),
		ReposDir:     command.GetFlag(ctx, flagReposDir),
		Workers:      command.GetFlag(ctx, flagWorkers),
		Force:        command.GetFlag(ctx, flagForce),
		Logf:         logf,
	})
	if err != nil {
		if task != nil {
			return task.Fail(err)
		}
		return err
	}
	if task != nil {
		task.Done(corpusPath)
	}
	return nil
}

type stratumSpec struct {
	id      string
	samples int
}

var strataSpec = []stratumSpec{
	{"tiny_lt16k", 24},
	{"tiny_16k_64k", 20},
	{"tiny_64k_256k", 18},
	{"tiny_256k_1m", 14},
	{"tiny_gt1m", 8},
	{"med_s_sparse", 22},
	{"med_s_dense", 16},
	{"med_l_sparse", 14},
	{"med_l_dense", 10},
	{"1k_small", 14},
	{"1k_sparse", 36},
	{"1k_mod", 18},
	{"1k_heavy", 6},
	{"10k_sparse_lo", 12},
	{"10k_sparse_hi", 14},
	{"10k_mod", 7},
	{"10k_heavy", 3},
	{"100k_plus", 8},
}

type sampleCandidate struct {
	repo       string
	commitID   string
	file       string
	n, m, d    int
	oldBytes   int
	newBytes   int
	totalBytes int
	stratum    string
}

func classifyStratum(rec sampleCandidate) string {
	nm := rec.n + rec.m
	d := rec.d
	diff := rec.n - rec.m
	if diff < 0 {
		diff = -diff
	}
	p := max(0, (d-diff)/2)
	totB := rec.totalBytes
	dens := float64(d) / float64(max(1, nm))

	if nm <= 99 {
		switch {
		case totB <= 16384:
			return "tiny_lt16k"
		case totB <= 65536:
			return "tiny_16k_64k"
		case totB <= 262144:
			return "tiny_64k_256k"
		case totB <= 1048576:
			return "tiny_256k_1m"
		default:
			return "tiny_gt1m"
		}
	}
	if nm <= 999 {
		if totB <= 65536 {
			if p == 0 || dens < 0.10 {
				return "med_s_sparse"
			}
			return "med_s_dense"
		}
		if p == 0 || dens < 0.10 {
			return "med_l_sparse"
		}
		return "med_l_dense"
	}
	if nm <= 9999 {
		switch {
		case totB <= 65536:
			return "1k_small"
		case dens < 0.05:
			return "1k_sparse"
		case dens < 0.25:
			return "1k_mod"
		default:
			return "1k_heavy"
		}
	}
	if nm <= 99999 {
		switch {
		case dens < 0.05:
			if d < 200 {
				return "10k_sparse_lo"
			}
			return "10k_sparse_hi"
		case dens < 0.25:
			return "10k_mod"
		default:
			return "10k_heavy"
		}
	}
	return "100k_plus"
}

func loadSampleCandidates(resultsDir string, repoNames []string) ([]sampleCandidate, error) {
	var all []sampleCandidate
	for _, rname := range repoNames {
		csvPath := filepath.Join(resultsDir, "eval_"+rname+".csv")
		f, err := os.Open(csvPath)
		if err != nil {
			return nil, fmt.Errorf("opening %s (run `go run . bench repos` first): %w", csvPath, err)
		}
		r := csv.NewReader(f)
		hdr, err := r.Read()
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("reading header of %s: %w", csvPath, err)
		}
		col := make(map[string]int, len(hdr))
		for i, h := range hdr {
			col[h] = i
		}
		for {
			row, err := r.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				f.Close()
				return nil, fmt.Errorf("reading %s: %w", csvPath, err)
			}
			if row[col["variant"]] != "znkr-minimal" {
				continue
			}
			n, err := strconv.Atoi(row[col["N"]])
			if err != nil {
				f.Close()
				return nil, err
			}
			m, err := strconv.Atoi(row[col["M"]])
			if err != nil {
				f.Close()
				return nil, err
			}
			d, err := strconv.Atoi(row[col["D"]])
			if err != nil {
				f.Close()
				return nil, err
			}
			ob, err := strconv.Atoi(row[col["old_bytes"]])
			if err != nil {
				f.Close()
				return nil, err
			}
			nb, err := strconv.Atoi(row[col["new_bytes"]])
			if err != nil {
				f.Close()
				return nil, err
			}
			rec := sampleCandidate{
				repo:       rname,
				commitID:   row[col["commit_id"]],
				file:       row[col["file"]],
				n:          n,
				m:          m,
				d:          d,
				oldBytes:   ob,
				newBytes:   nb,
				totalBytes: ob + nb,
			}
			rec.stratum = classifyStratum(rec)
			all = append(all, rec)
		}
		f.Close()
	}
	return all, nil
}

type selectedCandidate struct {
	rec     sampleCandidate
	total   int
	samples int
}

func selectCorpus(byStratum map[string][]sampleCandidate) []selectedCandidate {
	var selected []selectedCandidate
	for _, spec := range strataSpec {
		ks := slices.Clone(byStratum[spec.id])
		slices.SortFunc(ks, func(a, b sampleCandidate) int {
			return cmp.Or(
				cmp.Compare(a.totalBytes, b.totalBytes),
				cmp.Compare(a.n+a.m, b.n+b.m),
				cmp.Compare(a.d, b.d),
				cmp.Compare(a.repo, b.repo),
				cmp.Compare(a.commitID, b.commitID),
				cmp.Compare(a.file, b.file),
			)
		})
		cnt := min(len(ks), spec.samples)
		if cnt == 0 {
			continue
		}
		n := len(ks)
		for i := range cnt {
			lo := (i * n) / cnt
			hi := max(lo+1, ((i+1)*n)/cnt)
			chunk := ks[lo:hi]
			sumB := 0
			for _, c := range chunk {
				sumB += c.totalBytes
			}
			meanB := float64(sumB) / float64(len(chunk))
			best := chunk[0]
			bestDist := math.Abs(float64(best.totalBytes) - meanB)
			for _, c := range chunk[1:] {
				dist := math.Abs(float64(c.totalBytes) - meanB)
				less := dist < bestDist || (dist == bestDist && cmp.Or(
					cmp.Compare(c.totalBytes, best.totalBytes),
					cmp.Compare(c.repo, best.repo),
					cmp.Compare(c.commitID, best.commitID),
					cmp.Compare(c.file, best.file),
				) < 0)
				if less {
					best = c
					bestDist = dist
				}
			}
			selected = append(selected, selectedCandidate{rec: best, total: n, samples: cnt})
		}
	}
	return selected
}

type blobMeta struct {
	parent    string
	oldSHA256 string
	newSHA256 string
	oldLen    int
	newLen    int
}

type commitFileKey struct {
	commitID string
	file     string
}

func readRepoSampleMeta(repoPath string, items []commitFileKey) (map[commitFileKey]blobMeta, error) {
	repo, err := git.Open(repoPath)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", repoPath, err)
	}
	defer repo.Close()

	byCommit := make(map[string]map[string]struct{})
	for _, it := range items {
		if byCommit[it.commitID] == nil {
			byCommit[it.commitID] = make(map[string]struct{})
		}
		byCommit[it.commitID][it.file] = struct{}{}
	}

	parents := make(map[string]string, len(byCommit))
	oidPairs := make(map[commitFileKey][2]string, len(items))
	for cid, fnames := range byCommit {
		parent, err := repo.Parent(cid)
		if err != nil {
			return nil, fmt.Errorf("rev-parse %s^ in %s: %w", cid, repoPath, err)
		}
		parents[cid] = parent

		files, err := repo.DiffTreeRaw(cid)
		if err != nil {
			return nil, fmt.Errorf("diff-tree %s in %s: %w", cid, repoPath, err)
		}
		for _, f := range files {
			if _, ok := fnames[f.Name]; ok {
				oidPairs[commitFileKey{cid, f.Name}] = [2]string{f.OldID, f.NewID}
			}
		}
	}

	result := make(map[commitFileKey]blobMeta, len(items))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, it := range items {
		oids, ok := oidPairs[it]
		if !ok {
			return nil, fmt.Errorf("file %q not found in commit %s of %s", it.file, it.commitID, repoPath)
		}
		parent := parents[it.commitID]
		// Verify parent:<file> and commit:<file> resolve to the same blob OIDs
		// as diff-tree without re-fetching blobs.
		if !repos.IsZeroOID(oids[0]) {
			gotOID, err := repo.RevParse(parent + ":" + it.file)
			if err != nil || gotOID != oids[0] {
				return nil, fmt.Errorf("parent OID mismatch for %s %s: got %q (%v), want %s", it.commitID, it.file, gotOID, err, oids[0])
			}
		}
		if !repos.IsZeroOID(oids[1]) {
			gotOID, err := repo.RevParse(it.commitID + ":" + it.file)
			if err != nil || gotOID != oids[1] {
				return nil, fmt.Errorf("commit OID mismatch for %s %s: got %q (%v), want %s", it.commitID, it.file, gotOID, err, oids[1])
			}
		}

		wg.Add(1)
		item := it
		repo.Read([]string{oids[0], oids[1]}, func(res []string) {
			defer wg.Done()
			xb, yb := res[0], res[1]
			oldSum := sha256.Sum256([]byte(xb))
			newSum := sha256.Sum256([]byte(yb))
			mu.Lock()
			result[item] = blobMeta{
				parent:    parent,
				oldSHA256: hex.EncodeToString(oldSum[:]),
				newSHA256: hex.EncodeToString(newSum[:]),
				oldLen:    len(xb),
				newLen:    len(yb),
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	return result, nil
}

func githubSlug(url string) string {
	s := strings.TrimPrefix(url, "https://github.com/")
	return strings.TrimSuffix(s, ".git")
}

func runSample(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	resultsDir := command.GetFlag(ctx, flagResultsDir)
	if resultsDir == "" {
		resultsDir = paths.ResultsDir
	}
	reposDir := command.GetFlag(ctx, flagReposDir)
	if reposDir == "" {
		reposDir = paths.ReposDir
	}
	outPath := command.GetFlag(ctx, flagOut)
	if outPath == "" {
		outPath = paths.Manifest
	}

	repoList, err := repos.Load(paths.EvalDir)
	if err != nil {
		return err
	}
	repoSlugs := make(map[string]string, len(repoList))
	repoNames := make([]string, len(repoList))
	for i, rp := range repoList {
		repoSlugs[rp.Name] = githubSlug(rp.URL)
		repoNames[i] = rp.Name
	}

	allRecs, err := loadSampleCandidates(resultsDir, repoNames)
	if err != nil {
		return err
	}
	byStratum := make(map[string][]sampleCandidate)
	for _, rec := range allRecs {
		byStratum[rec.stratum] = append(byStratum[rec.stratum], rec)
	}

	corpusSel := selectCorpus(byStratum)

	neededByRepo := make(map[string]map[commitFileKey]struct{})
	for _, s := range corpusSel {
		if neededByRepo[s.rec.repo] == nil {
			neededByRepo[s.rec.repo] = make(map[commitFileKey]struct{})
		}
		neededByRepo[s.rec.repo][commitFileKey{s.rec.commitID, s.rec.file}] = struct{}{}
	}

	type repoKey struct {
		repo     string
		commitID string
		file     string
	}
	metaCache := make(map[repoKey]blobMeta, len(corpusSel))
	sortedRepos := make([]string, 0, len(neededByRepo))
	for rname := range neededByRepo {
		sortedRepos = append(sortedRepos, rname)
	}
	slices.Sort(sortedRepos)

	task := ui.Start(e.Stdout, "corpus sample", int64(len(sortedRepos)))
	for _, rname := range sortedRepos {
		task.SetDetail(rname)
		items := make([]commitFileKey, 0, len(neededByRepo[rname]))
		for k := range neededByRepo[rname] {
			items = append(items, k)
		}
		slices.SortFunc(items, func(a, b commitFileKey) int {
			return cmp.Or(cmp.Compare(a.commitID, b.commitID), cmp.Compare(a.file, b.file))
		})
		rpath := filepath.Join(reposDir, rname+".git")
		fetched, err := readRepoSampleMeta(rpath, items)
		if err != nil {
			return task.Fail(err)
		}
		for k, v := range fetched {
			metaCache[repoKey{rname, k.commitID, k.file}] = v
		}
		task.Add(1)
	}

	entries := make([]benchdata.ManifestEntry, len(corpusSel))
	for idx, s := range corpusSel {
		meta := metaCache[repoKey{s.rec.repo, s.rec.commitID, s.rec.file}]
		if meta.oldLen != s.rec.oldBytes || meta.newLen != s.rec.newBytes {
			return fmt.Errorf("byte size mismatch for %s %s %s: got (%d,%d), want (%d,%d)",
				s.rec.repo, s.rec.commitID, s.rec.file, meta.oldLen, meta.newLen, s.rec.oldBytes, s.rec.newBytes)
		}
		entries[idx] = benchdata.ManifestEntry{
			ID:             fmt.Sprintf("%03d", idx),
			Stratum:        s.rec.stratum,
			Repo:           s.rec.repo,
			Parent:         meta.parent,
			Commit:         s.rec.commitID,
			File:           s.rec.file,
			StratumTotal:   s.total,
			StratumSamples: s.samples,
			N:              s.rec.n,
			M:              s.rec.m,
			DMin:           s.rec.d,
			OldBytes:       meta.oldLen,
			NewBytes:       meta.newLen,
			OldSHA256:      meta.oldSHA256,
			NewSHA256:      meta.newSHA256,
		}
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	manifest := benchdata.Manifest{
		Version: 1,
		Repos:   repoSlugs,
		Entries: entries,
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return err
	}
	if err := os.WriteFile(outPath, []byte(buf.String()), 0o644); err != nil {
		return task.Fail(err)
	}
	task.Done(fmt.Sprintf("%d entries across %d strata -> %s", len(entries), len(strataSpec), outPath))
	return nil
}

func runExtract(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	repoPath := command.GetFlag(ctx, flagRepo)
	manifestPath := command.GetFlag(ctx, flagExtractManifest)
	if repoPath == "" || manifestPath == "" {
		return command.Usagef("usage: eval corpus extract -repo <path> -extract-manifest <csv>")
	}
	f, err := os.Open(manifestPath)
	if err != nil {
		return fmt.Errorf("opening extract manifest: %v", err)
	}
	defer f.Close()

	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return fmt.Errorf("reading extract manifest: %v", err)
	}
	repo, err := git.Open(repoPath)
	if err != nil {
		return fmt.Errorf("opening git repository: %v", err)
	}
	defer repo.Close()

	label := command.GetFlag(ctx, flagRepoLabel)
	if label == "" {
		label = filepath.Base(repoPath)
	}

	task := ui.Start(e.Stdout, "corpus extract", int64(len(rows)))
	extracted := 0
	for idx, row := range rows {
		if idx == 0 && len(row) >= 3 && row[0] == "commit_id" {
			task.Add(1)
			continue
		}
		if len(row) < 3 {
			return task.Fail(fmt.Errorf("manifest row %d: expected commit_id,file,out_path", idx+1))
		}
		cid, fname, outPath := row[0], row[1], row[2]
		task.SetDetail(fname)
		files, err := repo.DiffTreeRaw(cid)
		if err != nil {
			return task.Fail(fmt.Errorf("diff-tree %s: %v", cid, err))
		}
		var target *git.FileDiff
		for i := range files {
			if files[i].Name == fname {
				target = &files[i]
				break
			}
		}
		if target == nil {
			return task.Fail(fmt.Errorf("file %q not found in commit %s", fname, cid))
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
			return task.Fail(fmt.Errorf("mkdir for %s: %v", outPath, err))
		}
		ar := &txtar.Archive{
			Comment: fmt.Appendf(nil, "Source: %s @ %s (%s)\n", label, cid, fname),
			Files: []txtar.File{
				{Name: "x", Data: []byte(oldData)},
				{Name: "y", Data: []byte(newData)},
			},
		}
		if err := os.WriteFile(outPath, txtar.Format(ar), 0o644); err != nil {
			return task.Fail(fmt.Errorf("writing %s: %v", outPath, err))
		}
		extracted++
		task.Add(1)
	}
	task.Done(fmt.Sprintf("%d fixtures from %s", extracted, label))
	return nil
}
