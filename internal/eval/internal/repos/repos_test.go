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

package repos

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"znkr.io/diff/internal/eval/internal/git"
)

func TestIsBinaryOrNonUTF8(t *testing.T) {
	tests := []struct {
		s    string
		want bool
	}{
		{"hello\nworld\n", false},
		{"hello\x00world", true},
		{"invalid\xffutf8", true},
	}
	for _, tc := range tests {
		if got := isBinaryOrNonUTF8(tc.s); got != tc.want {
			t.Errorf("isBinaryOrNonUTF8(%q) = %v, want %v", tc.s, got, tc.want)
		}
	}
}

func TestSampleCommits(t *testing.T) {
	input := []string{"c1", "c2", "c3", "c4", "c5"}
	orig := slices.Clone(input)

	t.Run("sample_zero_preserves_all_without_mutating", func(t *testing.T) {
		got := sampleCommits(input, 0, 42)
		if !slices.Equal(got, orig) {
			t.Fatalf("sampleCommits(sample=0) = %v, want %v", got, orig)
		}
		if !slices.Equal(input, orig) {
			t.Fatalf("input mutated: %v", input)
		}
	})

	t.Run("sample_smaller_truncates_and_is_deterministic", func(t *testing.T) {
		got1 := sampleCommits(input, 3, 42)
		got2 := sampleCommits(input, 3, 42)
		if len(got1) != 3 {
			t.Fatalf("len = %d, want 3", len(got1))
		}
		if !slices.Equal(got1, got2) {
			t.Fatalf("non-deterministic: %v vs %v", got1, got2)
		}
		if !slices.Equal(input, orig) {
			t.Fatalf("input mutated: %v", input)
		}
	})

	t.Run("sample_ge_len_shuffles_and_keeps_all", func(t *testing.T) {
		many := []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9", "c10"}
		manyOrig := slices.Clone(many)
		got := sampleCommits(many, 100, 42)
		if len(got) != len(manyOrig) {
			t.Fatalf("len = %d, want %d", len(got), len(manyOrig))
		}
		if slices.Equal(got, manyOrig) {
			t.Fatalf("expected shuffled order when sample >= len, got unchanged %v", got)
		}
		sorted := slices.Clone(got)
		slices.Sort(sorted)
		wantSorted := slices.Clone(manyOrig)
		slices.Sort(wantSorted)
		if !slices.Equal(sorted, wantSorted) {
			t.Fatalf("elements differ: got %v, want %v", sorted, wantSorted)
		}
		if !slices.Equal(many, manyOrig) {
			t.Fatalf("input mutated: %v", many)
		}
	})
}

func TestOrderCommitFiles(t *testing.T) {
	files := []git.FileDiff{
		{Name: "b.go", OldID: "111", NewID: "222"},
		{Name: "added.go", OldID: "", NewID: "222"},
		{Name: "deleted.go", OldID: "111", NewID: ""},
		{Name: "chmod.go", OldID: "111", NewID: "111"},
		{Name: "archive.zip", OldID: "111", NewID: "222"},
		{Name: "a.go", OldID: "111", NewID: "222"},
	}
	got := orderCommitFiles(files, 0, 42, 0)
	var names []string
	for _, f := range got {
		names = append(names, f.Name)
	}
	want := []string{"a.go", "b.go"}
	if !slices.Equal(names, want) {
		t.Fatalf("orderCommitFiles = %v, want %v", names, want)
	}
}

func TestCmdFirstLineIgnoresStderr(t *testing.T) {
	got := CmdFirstLine(context.Background(), "sh", "-c", "echo warning >&2; echo first-line; echo second-line")
	if got != "first-line" {
		t.Fatalf("CmdFirstLine = %q, want %q", got, "first-line")
	}
}

func runGit(t *testing.T, dir string, args ...string) {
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
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStreamChangesAndCollectChanges(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")

	// Root commit with 3 text files and 1 binary file.
	writeFile(t, filepath.Join(dir, "a.txt"), "a1\n")
	writeFile(t, filepath.Join(dir, "b.txt"), "b1\n")
	writeFile(t, filepath.Join(dir, "c.txt"), "c1\n")
	writeFile(t, filepath.Join(dir, "bin.dat"), "abc\x00def")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "root")

	// Commit 1: modify a.txt, b.txt, and bin.dat (binary must be skipped).
	writeFile(t, filepath.Join(dir, "a.txt"), "a2\n")
	writeFile(t, filepath.Join(dir, "b.txt"), "b2\n")
	writeFile(t, filepath.Join(dir, "bin.dat"), "abc\x00xyz")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "mod a b bin")

	// Commit 2: add new.txt only (added files are filtered out).
	writeFile(t, filepath.Join(dir, "new.txt"), "new\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "add new")

	// Commit 3: modify c.txt.
	writeFile(t, filepath.Join(dir, "c.txt"), "c2\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "mod c")

	cfg := SampleConfig{Repo: dir, Seed: 42}

	var streamed []Change
	n, err := StreamChanges(context.Background(), cfg, func(ch Change) {
		streamed = append(streamed, ch)
	})
	if err != nil {
		t.Fatalf("StreamChanges: %v", err)
	}
	if n != 3 || len(streamed) != 3 {
		t.Fatalf("StreamChanges count = %d (len %d), want 3", n, len(streamed))
	}

	collected, err := CollectChanges(context.Background(), cfg)
	if err != nil {
		t.Fatalf("CollectChanges: %v", err)
	}
	if !slices.Equal(streamed, collected) {
		t.Fatalf("StreamChanges != CollectChanges:\nstreamed:  %+v\ncollected: %+v", streamed, collected)
	}

	// Nil callback still counts and validates without retaining changes.
	nilCount, err := StreamChanges(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("StreamChanges(nil fn): %v", err)
	}
	if nilCount != 3 {
		t.Fatalf("StreamChanges(nil fn) count = %d, want 3", nilCount)
	}

	// Respects MaxFilesPerCommit and MaxFiles.
	limitedCfg := SampleConfig{Repo: dir, MaxFiles: 2, MaxFilesPerCommit: 1, Seed: 42}
	limitedCount, err := StreamChanges(context.Background(), limitedCfg, nil)
	if err != nil {
		t.Fatalf("StreamChanges(limited): %v", err)
	}
	if limitedCount != 2 {
		t.Fatalf("StreamChanges(limited) count = %d, want 2", limitedCount)
	}
}
