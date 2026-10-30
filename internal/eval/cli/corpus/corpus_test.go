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

package corpus

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"znkr.io/diff/internal/eval/internal/command"
)

func TestClassifyStratum(t *testing.T) {
	tests := []struct {
		name string
		rec  sampleCandidate
		want string
	}{
		{"tiny_lt16k", sampleCandidate{n: 10, m: 10, d: 2, totalBytes: 4096}, "tiny_lt16k"},
		{"tiny_gt1m", sampleCandidate{n: 10, m: 10, d: 2, totalBytes: 2 << 20}, "tiny_gt1m"},
		{"med_s_sparse", sampleCandidate{n: 100, m: 100, d: 4, totalBytes: 32768}, "med_s_sparse"},
		{"med_l_dense", sampleCandidate{n: 100, m: 100, d: 100, totalBytes: 128 << 10}, "med_l_dense"},
		{"1k_small", sampleCandidate{n: 1000, m: 1000, d: 20, totalBytes: 32768}, "1k_small"},
		{"1k_heavy", sampleCandidate{n: 1000, m: 1000, d: 800, totalBytes: 128 << 10}, "1k_heavy"},
		{"10k_sparse_lo", sampleCandidate{n: 10000, m: 10000, d: 50, totalBytes: 512 << 10}, "10k_sparse_lo"},
		{"10k_sparse_hi", sampleCandidate{n: 10000, m: 10000, d: 300, totalBytes: 512 << 10}, "10k_sparse_hi"},
		{"100k_plus", sampleCandidate{n: 60000, m: 60000, d: 100, totalBytes: 4 << 20}, "100k_plus"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyStratum(tc.rec); got != tc.want {
				t.Fatalf("classifyStratum = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadSampleCandidatesMissingColumn(t *testing.T) {
	dir := t.TempDir()
	csvContent := "commit_id,file,variant,N,M,old_bytes,new_bytes\nabc,a.go,znkr-minimal,10,10,100,100\n"
	if err := os.WriteFile(filepath.Join(dir, "eval_demo.csv"), []byte(csvContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSampleCandidates(dir, []string{"demo"}); err == nil {
		t.Fatal("expected error for missing D column")
	}
}

func TestLoadSampleCandidatesValid(t *testing.T) {
	dir := t.TempDir()
	csvContent := "commit_id,file,variant,N,M,D,old_bytes,new_bytes\n" +
		"abc,a.go,znkr,10,10,4,100,120\n" +
		"abc,a.go,znkr-minimal,10,10,2,100,120\n"
	if err := os.WriteFile(filepath.Join(dir, "eval_demo.csv"), []byte(csvContent), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := loadSampleCandidates(dir, []string{"demo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].d != 2 || recs[0].totalBytes != 220 {
		t.Fatalf("unexpected records: %+v", recs)
	}
}

func TestSelectCorpusRepsAlignment(t *testing.T) {
	// 100 candidates in tiny_lt16k (spec samples = 24), 5 in 100k_plus (spec samples = 8 -> capped at 5).
	byStratum := make(map[string][]sampleCandidate)
	for i := range 100 {
		byStratum["tiny_lt16k"] = append(byStratum["tiny_lt16k"], sampleCandidate{
			repo:       "demo",
			commitID:   "abc",
			file:       string(rune('a' + i%26)),
			n:          10,
			m:          10,
			d:          2,
			totalBytes: (i + 1) * 100,
			stratum:    "tiny_lt16k",
		})
	}
	for i := range 5 {
		byStratum["100k_plus"] = append(byStratum["100k_plus"], sampleCandidate{
			repo:       "demo",
			commitID:   "def",
			file:       string(rune('a' + i)),
			n:          60000,
			m:          60000,
			d:          100,
			totalBytes: (i + 1) * 100000,
			stratum:    "100k_plus",
		})
	}

	sel1 := selectCorpus(byStratum)
	sel2 := selectCorpus(byStratum)
	if len(sel1) != 24+5 {
		t.Fatalf("len(selectCorpus) = %d, want %d", len(sel1), 24+5)
	}
	for i := range sel1 {
		if sel1[i] != sel2[i] {
			t.Fatalf("selectCorpus not deterministic at %d: %+v != %+v", i, sel1[i], sel2[i])
		}
	}

	// Verify Bresenham reps formula matches exact stratum totals.
	seen := make(map[string]int)
	repSum := make(map[string]int)
	for _, s := range sel1 {
		idx := seen[s.rec.stratum]
		seen[s.rec.stratum] = idx + 1
		reps := ((idx+1)*s.total)/s.samples - (idx*s.total)/s.samples
		if reps < 1 {
			t.Fatalf("stratum %s entry %d has invalid reps %d", s.rec.stratum, idx, reps)
		}
		repSum[s.rec.stratum] += reps
	}
	if repSum["tiny_lt16k"] != 100 {
		t.Fatalf("tiny_lt16k reps sum = %d, want 100", repSum["tiny_lt16k"])
	}
	if repSum["100k_plus"] != 5 {
		t.Fatalf("100k_plus reps sum = %d, want 5", repSum["100k_plus"])
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestReadRepoSampleMetaAndExtract(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	writeCommit := func(name, content, msg string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", name)
		runGit(t, dir, "commit", "-m", msg)
		return runGit(t, dir, "rev-parse", "HEAD")
	}
	c1 := writeCommit("a.txt", "old a\n", "init a")
	c2 := writeCommit("a.txt", "new a\n", "edit a")

	meta, err := readRepoSampleMeta(context.Background(), dir, []commitFileKey{{commitID: c2, file: "a.txt"}})
	if err != nil {
		t.Fatalf("readRepoSampleMeta: %v", err)
	}
	got := meta[commitFileKey{commitID: c2, file: "a.txt"}]
	if got.parent != c1 || got.oldLen != len("old a\n") || got.newLen != len("new a\n") {
		t.Fatalf("unexpected blobMeta: %+v", got)
	}

	outDir := t.TempDir()
	outTxtar := filepath.Join(outDir, "a.txtar")
	manifestPath := filepath.Join(outDir, "extract.csv")
	csvData := "commit_id,file,out_path\n" + c2 + ",a.txt," + outTxtar + "\n"
	if err := os.WriteFile(manifestPath, []byte(csvData), 0o644); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	e := &command.Env{Stderr: &stderr}
	if err := Command().Execute(context.Background(), e, []string{"extract", "-repo", dir, "-extract-manifest", manifestPath, "-repo-label", "demo"}); err != nil {
		t.Fatalf("corpus extract: %v", err)
	}
	raw, err := os.ReadFile(outTxtar)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Source: demo @ " + c2 + " (a.txt)", "old a\n", "new a\n"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("extracted txtar missing %q:\n%s", want, raw)
		}
	}
}
