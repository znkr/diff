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

package report

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"znkr.io/diff/internal/eval/internal/command"
)

func TestCommandValid(t *testing.T) {
	if err := Command().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestUnexpectedArgs(t *testing.T) {
	cmd := Command()
	for _, args := range [][]string{
		{"bogus"},
		{"table", "extra"},
		{"notebook", "extra"},
		{"all", "extra"},
	} {
		err := cmd.Execute(context.Background(), &command.Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, args)
		if err == nil {
			t.Errorf("Execute(%v) = nil, want *command.UsageError", args)
			continue
		}
		if _, ok := errors.AsType[*command.UsageError](err); !ok {
			t.Errorf("Execute(%v) error = %T (%v), want *command.UsageError", args, err, err)
		}
	}
}

func TestCheckPrereqs(t *testing.T) {
	t.Run("missing_python3", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		err := checkPrereqs(t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "python3") {
			t.Fatalf("checkPrereqs() = %v, want error mentioning python3", err)
		}
	})

	// Create a fake python3 binary in a temp PATH so remaining subtests do not
	// depend on system python3.
	binDir := t.TempDir()
	fakePython := filepath.Join(binDir, "python3")
	if err := os.WriteFile(fakePython, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	t.Run("missing_results_dir", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		err := checkPrereqs(missing)
		if err == nil || !strings.Contains(err.Error(), "run 'go run . bench' first") {
			t.Fatalf("checkPrereqs(missing) = %v, want bench hint", err)
		}
	})

	t.Run("results_dir_is_file", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		err := checkPrereqs(f)
		if err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("checkPrereqs(file) = %v, want not-a-directory error", err)
		}
	})

	t.Run("valid", func(t *testing.T) {
		if err := checkPrereqs(t.TempDir()); err != nil {
			t.Fatalf("checkPrereqs(valid) = %v, want nil", err)
		}
	})
}
