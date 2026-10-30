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

// Command eval runs multi-repository benchmarks, correctness validation,
// corpus sampling, and report generation for znkr.io/diff.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"znkr.io/diff/internal/eval/cli/bench"
	"znkr.io/diff/internal/eval/cli/corpus"
	"znkr.io/diff/internal/eval/cli/report"
	"znkr.io/diff/internal/eval/cli/setup"
	"znkr.io/diff/internal/eval/cli/validate"
	"znkr.io/diff/internal/eval/internal/command"
)

func buildRoot() command.Command {
	var r command.Command
	r = command.Command{
		Name:     "eval",
		Synopsis: "<command> [args]",
		Short:    "benchmarks, correctness validation, and reports for znkr.io/diff",
		Children: []command.Command{
			setup.Command(),
			validate.Command(),
			bench.Command(),
			report.Command(),
			corpus.Command(),
			command.HelpCommand(func() command.Command { return r }),
		},
	}
	return r
}

var root = buildRoot()

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, command.NewEnv(), os.Args[1:])
	stop()
	os.Exit(code)
}

func run(ctx context.Context, e *command.Env, args []string) int {
	if len(args) == 0 {
		_, _ = io.WriteString(e.Stdout, command.Usage(root))
		return 0
	}
	if err := root.Execute(ctx, e, args); err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			fmt.Fprintln(e.Stderr, "eval: interrupted")
			return 130
		}
		fmt.Fprintln(e.Stderr, "eval:", err)
		if _, ok := errors.AsType[*command.UsageError](err); ok {
			return 2
		}
		return 1
	}
	return 0
}
