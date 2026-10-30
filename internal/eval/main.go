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
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"znkr.io/diff/internal/eval/cli/bench"
	"znkr.io/diff/internal/eval/cli/corpus"
	"znkr.io/diff/internal/eval/cli/help"
	"znkr.io/diff/internal/eval/cli/report"
	"znkr.io/diff/internal/eval/cli/setup"
	"znkr.io/diff/internal/eval/cli/validate"
	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/env"
)

var root = command.Command{
	Name:     "eval",
	Synopsis: "<command> [args]",
	Short:    "benchmarks, correctness validation, and reports for znkr.io/diff",
	Children: []command.Command{
		setup.Command(),
		validate.Command(),
		bench.Command(),
		report.Command(),
		corpus.Command(),
	},
}

func init() {
	root.Children = append(root.Children, help.Command(func() command.Command { return root }))
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("eval: ")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, env.New(), os.Args[1:])
	stop()
	os.Exit(code)
}

func run(ctx context.Context, e *env.Env, args []string) int {
	ctx, rest, err := root.Parse(ctx, args)
	var name string
	switch {
	case errors.Is(err, flag.ErrHelp), err == nil && len(rest) == 0:
		_, _ = io.WriteString(e.Stdout, help.Usage(root))
		return 0
	case err != nil:
		fmt.Fprintln(e.Stderr, "eval:", err)
		return 2
	default:
		name, rest = rest[0], rest[1:]
	}

	c, ok := root.Child(name)
	if !ok {
		fmt.Fprintf(e.Stderr, "eval: unknown command %q\n\n%s", name, help.Usage(root))
		return 2
	}
	if err := c.Execute(ctx, e, rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if out, herr := help.ForCommand(root, name); herr == nil {
				_, _ = io.WriteString(e.Stdout, out)
				return 0
			}
		}
		fmt.Fprintln(e.Stderr, "eval:", err)
		if _, ok := errors.AsType[*command.UsageError](err); ok {
			return 2
		}
		return 1
	}
	return 0
}
