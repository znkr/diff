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

package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/repos"
)

func TestCommandMetadataAndArgs(t *testing.T) {
	cmd := Command()
	if err := cmd.Validate(); err != nil {
		t.Fatalf("Command().Validate(): %v", err)
	}
	if cmd.Synopsis != "[build|clone|all]" {
		t.Errorf("Synopsis = %q, want %q", cmd.Synopsis, "[build|clone|all]")
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown_subcommand", []string{"bogus"}, "unknown setup subcommand"},
		{"build_extra_arg", []string{"build", "extra"}, "unexpected arguments"},
		{"clone_extra_arg", []string{"clone", "extra"}, "unexpected arguments"},
		{"all_extra_arg", []string{"all", "extra"}, "unexpected arguments"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			e := &command.Env{Stdout: &stdout, Stderr: &stderr, Getenv: func(string) string { return "" }}
			err := cmd.Execute(context.Background(), e, tc.args)
			if err == nil {
				t.Fatalf("Execute(%v) = nil, want usage error", tc.args)
			}
			var ue *command.UsageError
			if !errors.As(err, &ue) {
				t.Fatalf("Execute(%v) error = %T (%v), want *command.UsageError", tc.args, err, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestRunBuildPrechecksTools(t *testing.T) {
	var stdout, stderr bytes.Buffer
	e := &command.Env{Stdout: &stdout, Stderr: &stderr, Getenv: func(string) string { return "" }}
	err := Command().Execute(context.Background(), e, []string{"build", "-go", "nonexistent-go-binary-for-test"})
	if err == nil {
		t.Fatal("Execute(build -go nonexistent) = nil, want error")
	}
	if !strings.Contains(err.Error(), "nonexistent-go-binary-for-test") {
		t.Errorf("error = %q, want missing tool name", err.Error())
	}
}

func TestCloneAndPrefetchRepoNonDirTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "demo.git")
	if err := os.WriteFile(target, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := cloneAndPrefetchRepo(context.Background(), dir, repos.SampleConfig{}, repos.Spec{
		Name:  "demo",
		URL:   "https://example.invalid/demo.git",
		Depth: 1,
	})
	if err == nil {
		t.Fatal("cloneAndPrefetchRepo succeeded when target is a regular file, want error")
	}
	if !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("error = %q, want 'not a directory'", err.Error())
	}
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")

	want := strings.Repeat("0123456789abcdef\n", 4096)
	if err := os.WriteFile(src, []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pre-populate dst with longer content to verify truncation.
	if err := os.WriteFile(dst, []byte(want+"trailing-garbage"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copyFile: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("copyFile content len = %d, want %d", len(got), len(want))
	}

	if err := copyFile(filepath.Join(dir, "missing"), dst); err == nil {
		t.Fatal("copyFile(missing) = nil, want error")
	}
}
