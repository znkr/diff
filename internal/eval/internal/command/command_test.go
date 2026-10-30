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

package command

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestFlagInheritance(t *testing.T) {
	flagA := StringFlag("a", "defA", "flag a")
	flagB := IntFlag("b", 10, "flag b")

	var gotA string
	var gotB int

	parent := Command{
		Name:  "parent",
		Short: "parent command",
		Flags: []Flag{flagA, flagB},
		Children: []Command{
			{
				Name:  "child",
				Short: "child command",
				Flags: []Flag{flagA, flagB},
				Run: func(ctx context.Context, _ *Env, _ []string) error {
					gotA = GetFlag(ctx, flagA)
					gotB = GetFlag(ctx, flagB)
					return nil
				},
			},
		},
	}

	tests := []struct {
		name  string
		args  []string
		wantA string
		wantB int
	}{
		{
			name:  "defaults",
			args:  []string{"child"},
			wantA: "defA",
			wantB: 10,
		},
		{
			name:  "inherited_from_parent",
			args:  []string{"-a", "fromParent", "-b", "42", "child"},
			wantA: "fromParent",
			wantB: 42,
		},
		{
			name:  "child_overrides_parent",
			args:  []string{"-a", "fromParent", "-b", "42", "child", "-a", "fromChild"},
			wantA: "fromChild",
			wantB: 42,
		},
		{
			name:  "child_only",
			args:  []string{"child", "-b", "7"},
			wantA: "defA",
			wantB: 7,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotA, gotB = "", 0
			if err := parent.Execute(context.Background(), &Env{}, tc.args); err != nil {
				t.Fatalf("Execute(%v) = %v", tc.args, err)
			}
			if gotA != tc.wantA || gotB != tc.wantB {
				t.Fatalf("got (a=%q, b=%d), want (a=%q, b=%d)", gotA, gotB, tc.wantA, tc.wantB)
			}
		})
	}
}

func TestHasFlag(t *testing.T) {
	flagA := StringFlag("a", "defA", "flag a")
	flagB := IntFlag("b", 10, "flag b")

	if HasFlag(context.Background(), flagA) {
		t.Fatal("HasFlag(Background, flagA) = true, want false")
	}

	var hasA, hasB bool
	parent := Command{
		Name:  "parent",
		Short: "parent command",
		Flags: []Flag{flagA, flagB},
		Children: []Command{
			{
				Name:  "child",
				Short: "child command",
				Flags: []Flag{flagA, flagB},
				Run: func(ctx context.Context, _ *Env, _ []string) error {
					hasA = HasFlag(ctx, flagA)
					hasB = HasFlag(ctx, flagB)
					return nil
				},
			},
		},
	}

	tests := []struct {
		name     string
		args     []string
		wantHasA bool
		wantHasB bool
	}{
		{
			name:     "none_set",
			args:     []string{"child"},
			wantHasA: false,
			wantHasB: false,
		},
		{
			name:     "explicit_default_value",
			args:     []string{"child", "-a", "defA"},
			wantHasA: true,
			wantHasB: false,
		},
		{
			name:     "inherited_from_parent",
			args:     []string{"-b", "10", "child"},
			wantHasA: false,
			wantHasB: true,
		},
		{
			name:     "both_set",
			args:     []string{"-a", "", "child", "-b", "7"},
			wantHasA: true,
			wantHasB: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hasA, hasB = false, false
			if err := parent.Execute(context.Background(), &Env{}, tc.args); err != nil {
				t.Fatalf("Execute(%v) = %v", tc.args, err)
			}
			if hasA != tc.wantHasA || hasB != tc.wantHasB {
				t.Fatalf("got (hasA=%v, hasB=%v), want (hasA=%v, hasB=%v)", hasA, hasB, tc.wantHasA, tc.wantHasB)
			}
		})
	}
}

func TestDefaultChildAndAcceptArgs(t *testing.T) {
	flagA := StringFlag("a", "def", "flag a")
	var ran string
	var gotA string
	var gotArgs []string

	parent := Command{
		Name:         "parent",
		Short:        "parent command",
		DefaultChild: "all",
		Flags:        []Flag{flagA},
		Children: []Command{
			{
				Name:  "all",
				Short: "run all",
				Flags: []Flag{flagA},
				Run: func(ctx context.Context, _ *Env, _ []string) error {
					ran = "all"
					gotA = GetFlag(ctx, flagA)
					return nil
				},
			},
			{
				Name:       "args",
				Short:      "accepts args",
				AcceptArgs: true,
				Run: func(_ context.Context, _ *Env, args []string) error {
					ran = "args"
					gotArgs = args
					return nil
				},
			},
		},
	}

	if err := parent.Execute(context.Background(), &Env{}, []string{"-a", "val"}); err != nil {
		t.Fatalf("Execute(default child) = %v", err)
	}
	if ran != "all" || gotA != "val" {
		t.Fatalf("got (ran=%q, a=%q), want (all, val)", ran, gotA)
	}

	if err := parent.Execute(context.Background(), &Env{}, []string{"args", "x", "y"}); err != nil {
		t.Fatalf("Execute(accept args) = %v", err)
	}
	if ran != "args" || len(gotArgs) != 2 || gotArgs[0] != "x" || gotArgs[1] != "y" {
		t.Fatalf("got (ran=%q, args=%v), want (args, [x y])", ran, gotArgs)
	}

	for _, args := range [][]string{{"bogus"}, {"all", "extra"}} {
		err := parent.Execute(context.Background(), &Env{}, args)
		if err == nil {
			t.Fatalf("Execute(%v) = nil, want *UsageError", args)
		}
		if _, ok := errors.AsType[*UsageError](err); !ok {
			t.Fatalf("Execute(%v) error = %T, want *UsageError", args, err)
		}
	}
}

func TestHelpFlagRendersSubcommandHelp(t *testing.T) {
	parent := Command{
		Name:  "eval",
		Short: "root",
		Children: []Command{
			{
				Name:  "corpus",
				Short: "corpus command",
				Children: []Command{
					{
						Name:  "fetch",
						Short: "fetch subcommand",
						Run:   func(context.Context, *Env, []string) error { return nil },
					},
				},
			},
		},
	}

	var stdout bytes.Buffer
	if err := parent.Execute(context.Background(), &Env{Stdout: &stdout}, []string{"corpus", "fetch", "-h"}); err != nil {
		t.Fatalf("Execute(corpus fetch -h) = %v", err)
	}
	if !strings.Contains(stdout.String(), "eval corpus fetch — fetch subcommand") {
		t.Fatalf("help output missing header:\n%s", stdout.String())
	}
}

func TestValidate(t *testing.T) {
	noop := func(context.Context, *Env, []string) error { return nil }

	tests := []struct {
		name    string
		cmd     Command
		wantErr bool
	}{
		{
			name: "valid",
			cmd: Command{
				Name:  "root",
				Short: "root command",
				Flags: []Flag{StringFlag("a", "", "flag a"), IntFlag("b", 1, "flag b")},
				Run:   noop,
			},
		},
		{
			name: "empty_name",
			cmd: Command{
				Short: "no name",
				Run:   noop,
			},
			wantErr: true,
		},
		{
			name: "duplicate_flag",
			cmd: Command{
				Name:  "root",
				Short: "root command",
				Flags: []Flag{StringFlag("a", "", "first"), IntFlag("a", 0, "second")},
				Run:   noop,
			},
			wantErr: true,
		},
		{
			name: "duplicate_child",
			cmd: Command{
				Name:  "root",
				Short: "root command",
				Children: []Command{
					{Name: "sub", Short: "first", Run: noop},
					{Name: "sub", Short: "second", Run: noop},
				},
			},
			wantErr: true,
		},
		{
			name: "not_runnable",
			cmd: Command{
				Name:  "root",
				Short: "no run or children",
			},
			wantErr: true,
		},
		{
			name: "visible_without_short",
			cmd: Command{
				Name: "root",
				Run:  noop,
			},
			wantErr: true,
		},
		{
			name: "missing_default_child",
			cmd: Command{
				Name:         "root",
				Short:        "root command",
				DefaultChild: "missing",
				Children:     []Command{{Name: "sub", Short: "sub", Run: noop}},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cmd.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestFlagDefault(t *testing.T) {
	tests := []struct {
		flag Flag
		want string
	}{
		{BoolFlag("b", false, "bool false"), "false"},
		{BoolFlag("bt", true, "bool true"), "true"},
		{StringFlag("s", "", "empty string"), ""},
		{StringFlag("sg", "go", "go bin"), "go"},
		{IntFlag("i", 1000, "sample"), "1000"},
		{Uint64Flag("u", 42, "seed"), "42"},
		{StringListFlag("l", nil, "empty list"), ""},
		{StringListFlag("ld", []string{"znkr", "udiff"}, "list default"), "znkr,udiff"},
	}
	for _, tc := range tests {
		if got := tc.flag.Default(); got != tc.want {
			t.Errorf("%s.Default() = %q, want %q", tc.flag.Name(), got, tc.want)
		}
	}
}

func TestStringListFlag(t *testing.T) {
	flagV := StringListFlag("v", []string{"default"}, "variants")

	var got []string
	var has bool
	cmd := Command{
		Name:  "run",
		Short: "run command",
		Flags: []Flag{flagV},
		Run: func(ctx context.Context, _ *Env, _ []string) error {
			got = GetFlag(ctx, flagV)
			has = HasFlag(ctx, flagV)
			return nil
		},
	}

	tests := []struct {
		name    string
		args    []string
		want    []string
		wantHas bool
	}{
		{
			name:    "default",
			args:    nil,
			want:    []string{"default"},
			wantHas: false,
		},
		{
			name:    "comma_separated",
			args:    []string{"-v", "znkr,udiff"},
			want:    []string{"znkr", "udiff"},
			wantHas: true,
		},
		{
			name:    "trimmed_and_empty_tokens",
			args:    []string{"-v", " znkr , , udiff , "},
			want:    []string{"znkr", "udiff"},
			wantHas: true,
		},
		{
			name:    "repeated",
			args:    []string{"-v", "znkr", "-v", "udiff"},
			want:    []string{"znkr", "udiff"},
			wantHas: true,
		},
		{
			name:    "repeated_and_comma",
			args:    []string{"-v", "znkr,go-internal", "-v", "udiff"},
			want:    []string{"znkr", "go-internal", "udiff"},
			wantHas: true,
		},
		{
			name:    "empty_value",
			args:    []string{"-v", ""},
			want:    nil,
			wantHas: true,
		},
		{
			name:    "only_commas",
			args:    []string{"-v", ","},
			want:    nil,
			wantHas: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, has = nil, false
			if err := cmd.Execute(context.Background(), &Env{}, tc.args); err != nil {
				t.Fatalf("Execute(%v) = %v", tc.args, err)
			}
			if has != tc.wantHas || !slices.Equal(got, tc.want) {
				t.Fatalf("Execute(%v): got (%v, has=%v), want (%v, has=%v)", tc.args, got, has, tc.want, tc.wantHas)
			}
		})
	}
}

func testRoot() Command {
	noop := func(context.Context, *Env, []string) error { return nil }
	return Command{
		Name:     "eval",
		Synopsis: "<command> [args]",
		Short:    "root description",
		Children: []Command{
			{
				Name:     "bench",
				Synopsis: "[repos|corpus]",
				Short:    "run benchmarks",
				Long:     "Extended help for bench.",
				Flags: []Flag{
					IntFlag("sample", 1000, "commits sampled"),
					StringFlag("go", "go", "Go toolchain"),
					StringFlag("out", "", "output file"),
					BoolFlag("quiet", false, "quiet mode"),
					Uint64Flag("seed", 42, "RNG seed"),
				},
				Run: noop,
				Children: []Command{
					{
						Name:  "repos",
						Short: "benchmark repos",
						Run:   noop,
					},
				},
			},
		},
	}
}

func TestUsage(t *testing.T) {
	out := Usage(testRoot())
	for _, want := range []string{"eval — root description", "bench [repos|corpus]", "-h, -help"} {
		if !strings.Contains(out, want) {
			t.Errorf("Usage missing %q:\n%s", want, out)
		}
	}
}

func TestForCommandDefaultsAndErrors(t *testing.T) {
	root := testRoot()

	out, err := ForCommand(root, "bench")
	if err != nil {
		t.Fatalf("ForCommand(bench) = %v", err)
	}
	for _, want := range []string{
		"eval bench [flags] [repos|corpus]",
		"Extended help for bench.",
		"commits sampled (default 1000)",
		"Go toolchain (default go)",
		"RNG seed (default 42)",
		"repos",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("ForCommand(bench) missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{
		"output file (default",
		"quiet mode (default",
	} {
		if strings.Contains(out, unwanted) {
			t.Errorf("ForCommand(bench) unexpectedly contains %q:\n%s", unwanted, out)
		}
	}

	if _, err := ForCommand(root, "unknown"); err == nil {
		t.Fatal("ForCommand(unknown) = nil, want error")
	} else if _, ok := errors.AsType[*UsageError](err); !ok {
		t.Errorf("ForCommand(unknown) error type = %T, want *UsageError", err)
	}

	if _, err := ForCommand(root, "bench", "unknown"); err == nil {
		t.Fatal("ForCommand(bench, unknown) = nil, want error")
	} else if _, ok := errors.AsType[*UsageError](err); !ok {
		t.Errorf("ForCommand(bench, unknown) error type = %T, want *UsageError", err)
	}
}

func TestHelpCommand(t *testing.T) {
	root := testRoot()
	cmd := HelpCommand(func() Command { return root })

	var stdout bytes.Buffer
	e := &Env{Stdout: &stdout}
	if err := cmd.Execute(context.Background(), e, []string{"bench", "repos"}); err != nil {
		t.Fatalf("help bench repos failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "eval bench repos") {
		t.Errorf("help output missing command header:\n%s", stdout.String())
	}
}
