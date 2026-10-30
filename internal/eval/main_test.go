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

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"znkr.io/diff/internal/eval/internal/command"
)

func TestCommandTreeValid(t *testing.T) {
	if err := root.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestHelpAndUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	e := &command.Env{Stdout: &stdout, Stderr: &stderr, Getenv: func(string) string { return "" }}

	if code := run(context.Background(), e, nil); code != 0 {
		t.Fatalf("run(nil) = %d, want 0", code)
	}
	for _, want := range []string{"setup", "validate", "bench", "report", "corpus", "help"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("usage missing %q:\n%s", want, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"bench", "-h"}); code != 0 {
		t.Fatalf("run(bench -h) = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "repos") || !strings.Contains(stdout.String(), "corpus") {
		t.Errorf("bench help missing subcommands:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"bench", "repos", "-h"}); code != 0 {
		t.Fatalf("run(bench repos -h) = %d, want 0", code)
	}
	for _, want := range []string{"eval bench repos", "-repo", "-out"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("bench repos help missing %q:\n%s", want, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"help", "corpus", "fetch"}); code != 0 {
		t.Fatalf("run(help corpus fetch) = %d, want 0", code)
	}
	for _, want := range []string{"eval corpus fetch", "-cache-dir", "-workers"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("help corpus fetch missing %q:\n%s", want, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"bogus"}); code != 2 {
		t.Fatalf("run(bogus) = %d, want 2", code)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"-h"}); code != 0 {
		t.Fatalf("run(-h) = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "eval —") {
		t.Errorf("run(-h) missing root header:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"corpus"}); code != 2 {
		t.Fatalf("run(corpus) = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "usage: corpus") {
		t.Errorf("run(corpus) stderr = %q, want usage message", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"corpus", "bogus"}); code != 2 {
		t.Fatalf("run(corpus bogus) = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "unknown corpus subcommand") {
		t.Errorf("run(corpus bogus) stderr = %q, want unknown subcommand", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"-bogus"}); code != 2 {
		t.Fatalf("run(-bogus) = %d, want 2", code)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), e, []string{"bench", "-bogus"}); code != 2 {
		t.Fatalf("run(bench -bogus) = %d, want 2", code)
	}
}
