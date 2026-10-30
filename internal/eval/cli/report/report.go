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

// Package report implements `eval report [table|notebook|all]`.
package report

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/flags"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
)

var reportFlags = []command.Flag{flags.ResultsDir}

// Command returns the `report` command.
func Command() command.Command {
	return command.Command{
		Name:         "report",
		Synopsis:     "[table|notebook|all]",
		Short:        "Render Markdown summary tables and/or regenerate plots/perf_report.ipynb (default: all).",
		DefaultChild: "all",
		Flags:        reportFlags,
		Children: []command.Command{
			{
				Name:  "table",
				Short: "Print Markdown summary tables via analyze.py.",
				Flags: reportFlags,
				Run:   runTable,
			},
			{
				Name:  "notebook",
				Short: "Execute plots/perf_report.ipynb and regenerate plots/*.png.",
				Flags: reportFlags,
				Run:   runNotebook,
			},
			{
				Name:  "all",
				Short: "Run table and notebook.",
				Flags: reportFlags,
				Run:   runAll,
			},
		},
	}
}

func runAll(ctx context.Context, e *command.Env, _ []string) error {
	if err := runTable(ctx, e, nil); err != nil {
		return err
	}
	return runNotebook(ctx, e, nil)
}

func checkPrereqs(resultsDir string) error {
	if _, err := exec.LookPath("python3"); err != nil {
		return fmt.Errorf("python3 not found in PATH: %w (install Python 3 to generate reports)", err)
	}
	info, err := os.Stat(resultsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("results directory %q does not exist (run 'go run . bench' first)", resultsDir)
		}
		return fmt.Errorf("checking results directory %q: %w", resultsDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("results path %q is not a directory", resultsDir)
	}
	return nil
}

func runTable(ctx context.Context, e *command.Env, _ []string) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	resultsDir := flags.ResolvePath(ctx, flags.ResultsDir, paths.ResultsDir)
	if err := checkPrereqs(resultsDir); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "python3", filepath.Join(paths.EvalDir, "analyze.py"),
		"--results-dir", resultsDir,
		"--repos-json", filepath.Join(paths.EvalDir, "repos.json"),
	)
	cmd.Stdout = e.Stdout
	cmd.Stderr = e.Stderr
	return cmd.Run()
}

func runNotebook(ctx context.Context, e *command.Env, _ []string) error {
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	resultsDir := flags.ResolvePath(ctx, flags.ResultsDir, paths.ResultsDir)
	if err := checkPrereqs(resultsDir); err != nil {
		return err
	}
	nb := filepath.Join(paths.RepoRoot, "plots", "perf_report.ipynb")
	extraEnv := []string{
		"RESULTS_DIR=" + resultsDir,
		"REPOS_JSON=" + filepath.Join(paths.EvalDir, "repos.json"),
	}
	task := ui.Start(e, "report notebook", 0)
	defer task.Stop()
	task.SetDetail("plots/perf_report.ipynb")
	if err := repos.RunCmdQuiet(ctx, "", extraEnv, "python3", "-m", "nbconvert", "--to", "notebook", "--execute", "--inplace", nb); err != nil {
		return task.Fail(fmt.Errorf("running nbconvert (install with 'pip install nbconvert jupyter'): %w", err))
	}
	task.Done("plots/perf_report.ipynb")
	return nil
}
