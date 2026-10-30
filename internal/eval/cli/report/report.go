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
	"path/filepath"

	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/env"
	"znkr.io/diff/internal/eval/internal/repos"
	"znkr.io/diff/internal/eval/internal/ui"
)

var flagResultsDir = command.StringFlag("results-dir", "", "directory containing benchmark results")

var reportFlags = []command.Flag{flagResultsDir}

// Command returns the `report` command.
func Command() command.Command {
	return command.Command{
		Name:     "report",
		Synopsis: "[table|notebook|all]",
		Short:    "Render Markdown summary tables and/or regenerate plots/perf_report.ipynb (default: all).",
		Flags:    reportFlags,
		Run:      runAll,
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

func resolveResultsDir(ctx context.Context, paths repos.Paths) string {
	if d := command.GetFlag(ctx, flagResultsDir); d != "" {
		return d
	}
	return paths.ResultsDir
}

func runAll(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unknown report subcommand %q (want: table | notebook | all)", args[0])
	}
	if err := runTable(ctx, e, nil); err != nil {
		return err
	}
	return runNotebook(ctx, e, nil)
}

func runTable(ctx context.Context, _ *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	return repos.RunCmd("", nil, "python3", filepath.Join(paths.EvalDir, "analyze.py"),
		"--results-dir", resolveResultsDir(ctx, paths),
		"--repos-json", filepath.Join(paths.EvalDir, "repos.json"),
	)
}

func runNotebook(ctx context.Context, e *env.Env, args []string) error {
	if len(args) > 0 {
		return command.Usagef("unexpected arguments: %v", args)
	}
	paths, err := repos.ResolvePaths()
	if err != nil {
		return err
	}
	resultsDir := resolveResultsDir(ctx, paths)
	nb := filepath.Join(paths.RepoRoot, "plots", "perf_report.ipynb")
	extraEnv := []string{
		"RESULTS_DIR=" + resultsDir,
		"REPOS_JSON=" + filepath.Join(paths.EvalDir, "repos.json"),
	}
	task := ui.Start(e.Stdout, "report notebook", 0)
	task.SetDetail("plots/perf_report.ipynb")
	if err := repos.RunCmdQuiet("", extraEnv, "python3", "-m", "nbconvert", "--to", "notebook", "--execute", "--inplace", nb); err != nil {
		return task.Fail(err)
	}
	task.Done("plots/perf_report.ipynb")
	return nil
}
