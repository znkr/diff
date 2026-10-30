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

package validate

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
	"znkr.io/diff/textdiff"
)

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

func TestValidateRepo(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	write := func(name, content, msg string) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", name)
		runGit(t, dir, "commit", "-m", msg)
	}
	write("hello.txt", "line 1\nline 2\nline 3\n", "init")
	write("hello.txt", "line 1\nline 2 modified\nline 3\nline 4\n", "edit 1")
	write("hello.txt", "line 1\nline 2 modified\nline 4", "edit 2 without trailing newline")

	var buf bytes.Buffer
	task := ui.Start(&command.Env{Stderr: &buf}, "validate", 0)
	cfg := repos.SampleConfig{
		Repo:              dir,
		Sample:            10,
		MaxFiles:          10,
		MaxFilesPerCommit: 2,
		Seed:              42,
	}
	n, err := validateRepo(context.Background(), cfg, task)
	if err != nil {
		t.Fatalf("validateRepo failed: %v\noutput:\n%s", err, buf.String())
	}
	task.Done("ok")
	if n != 2 {
		t.Fatalf("validateRepo validated %d diffs, want 2", n)
	}
}

func TestValidateRepoZeroDiffsFails(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "only.txt"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "only.txt")
	runGit(t, dir, "commit", "-m", "root only")

	var buf bytes.Buffer
	task := ui.Start(&command.Env{Stderr: &buf}, "validate", 0)
	defer task.Stop()
	cfg := repos.SampleConfig{
		Repo:   dir,
		Sample: 10,
		Seed:   42,
	}
	_, err := validateRepo(context.Background(), cfg, task)
	if err == nil {
		t.Fatal("validateRepo succeeded on 0 diffs, want error")
	}
	if !strings.Contains(err.Error(), "no diffs collected") {
		t.Fatalf("validateRepo error = %v, want 'no diffs collected'", err)
	}
}

func TestCheckParsePatch(t *testing.T) {
	oldText := "a\nb\nc\n"
	newText := "a\nB\nc\n"
	hunks := textdiff.Hunks(oldText, newText)
	patch := textdiff.Unified(oldText, newText, textdiff.UnifiedHeader("a/f.txt", "b/f.txt"))

	if err := checkParsePatch(patch, "a/f.txt", "b/f.txt", hunks); err != nil {
		t.Fatalf("checkParsePatch valid patch: %v", err)
	}
	if err := checkParsePatch(patch, "a/wrong.txt", "b/f.txt", hunks); err == nil {
		t.Fatal("checkParsePatch accepted wrong label, want error")
	}
}
