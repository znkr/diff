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

// Package command defines eval's command tree: each command's metadata, flags,
// and entry point.
package command

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"strings"
)

// Command is the metadata and entry point for one eval (sub)command, and a node
// in the command tree.
type Command struct {
	Name         string    // invocation name, e.g. "bench"
	Synopsis     string    // argument form for help, e.g. "[repos|corpus|...]"
	Short        string    // one-line description
	Long         string    // optional extended description for help
	DefaultChild string    // child dispatched when no subcommand is given
	AcceptArgs   bool      // whether Run accepts positional arguments
	Flags        []Flag    // parsed by Execute, read in Run with GetFlag
	Children     []Command // subcommands

	// Run executes the command. Its Flags are parsed before Run is called:
	// their values are in ctx, read with GetFlag, and args holds the remaining
	// positionals.
	Run func(ctx context.Context, e *Env, args []string) error
}

// Child returns the direct child with the given name.
func (c Command) Child(name string) (Command, bool) {
	for _, ch := range c.Children {
		if ch.Name == name {
			return ch, true
		}
	}
	return Command{}, false
}

func (c Command) childList() string {
	names := make([]string, 0, len(c.Children))
	for _, ch := range c.Children {
		names = append(names, ch.Name)
	}
	return strings.Join(names, " | ")
}

// Signature returns the command's name followed by its synopsis.
func (c Command) Signature() string {
	if c.Synopsis == "" {
		return c.Name
	}
	return c.Name + " " + c.Synopsis
}

// Validate returns the first violation of these rules in the tree rooted at c:
//   - every command has a non-empty Name;
//   - flag names are unique within each command;
//   - child names are unique within each command;
//   - every command has a Run, or children to dispatch to;
//   - every command has a Short.
func (c Command) Validate() error {
	if c.Name == "" {
		return errors.New("command has empty Name")
	}
	if c.Run == nil && len(c.Children) == 0 {
		return fmt.Errorf("command %q: not runnable (no Run and no children)", c.Name)
	}
	if c.Short == "" {
		return fmt.Errorf("command %q: has no Short", c.Name)
	}
	seenFlags := make(map[string]bool, len(c.Flags))
	for _, f := range c.Flags {
		if seenFlags[f.Name()] {
			return fmt.Errorf("command %q: duplicate flag %q", c.Name, f.Name())
		}
		seenFlags[f.Name()] = true
	}
	seen := make(map[string]bool, len(c.Children))
	for _, ch := range c.Children {
		if seen[ch.Name] {
			return fmt.Errorf("command %q: duplicate child %q", c.Name, ch.Name)
		}
		seen[ch.Name] = true
		if err := ch.Validate(); err != nil {
			return err
		}
	}
	if c.DefaultChild != "" {
		if _, ok := c.Child(c.DefaultChild); !ok {
			return fmt.Errorf("command %q: default child %q not found", c.Name, c.DefaultChild)
		}
	}
	return nil
}

// Parse parses c's flags from args and returns a context carrying their values
// and the remaining positionals. Parsing stops at the first non-flag argument.
// Explicitly set flags override any inherited values from ctx; unset flags
// preserve inherited values. A parse error is a *UsageError; for -h it wraps
// flag.ErrHelp.
func (c Command) Parse(ctx context.Context, args []string) (context.Context, []string, error) {
	fs := flag.NewFlagSet(c.Name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	byName := make(map[string]Flag, len(c.Flags))
	getters := make(map[string]func() any, len(c.Flags))
	for _, f := range c.Flags {
		byName[f.Name()] = f
		getters[f.Name()] = f.define(fs)
	}
	if err := fs.Parse(args); err != nil {
		return ctx, nil, &UsageError{Err: err}
	}
	if len(c.Flags) > 0 {
		var values map[Flag]any
		if prev, ok := ctx.Value(flagValuesKey{}).(map[Flag]any); ok {
			values = maps.Clone(prev)
		} else {
			values = make(map[Flag]any)
		}
		fs.Visit(func(fl *flag.Flag) {
			if f, ok := byName[fl.Name]; ok {
				values[f] = getters[fl.Name]()
			}
		})
		if len(values) > 0 {
			ctx = context.WithValue(ctx, flagValuesKey{}, values)
		}
	}
	return ctx, fs.Args(), nil
}

// Execute parses c's flags and dispatches. If the first remaining argument
// names a child, Execute recurses into it; if none are given and DefaultChild
// is set, it dispatches to DefaultChild; otherwise it calls c.Run with the
// remaining arguments. Passing -h or -help writes help to e.Stdout and returns
// nil.
func (c Command) Execute(ctx context.Context, e *Env, args []string) error {
	return c.execute(ctx, e, []string{c.Name}, args)
}

func (c Command) execute(ctx context.Context, e *Env, path, args []string) error {
	ctx, rest, err := c.Parse(ctx, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if e != nil && e.Stdout != nil {
				_, werr := io.WriteString(e.Stdout, formatHelp(path, c))
				return werr
			}
			return nil
		}
		return err
	}
	if len(rest) > 0 {
		if child, ok := c.Child(rest[0]); ok {
			return child.execute(ctx, e, append(path, child.Name), rest[1:])
		}
		if len(c.Children) > 0 && !c.AcceptArgs {
			return Usagef("unknown %s subcommand %q (want: %s)", c.Name, rest[0], c.childList())
		}
	} else if c.DefaultChild != "" {
		if child, ok := c.Child(c.DefaultChild); ok {
			return child.execute(ctx, e, append(path, child.Name), nil)
		}
	}
	if c.Run == nil {
		if len(rest) > 0 {
			return Usagef("unknown %s subcommand %q (want: %s)", c.Name, rest[0], c.childList())
		}
		return Usagef("usage: %s <%s>", c.Name, c.childList())
	}
	if len(rest) > 0 && !c.AcceptArgs {
		return Usagef("unexpected arguments: %v", rest)
	}
	return c.Run(ctx, e, rest)
}

// Flag is a flag definition: a name, a default, and a usage string.
type Flag interface {
	Name() string
	Usage() string
	Default() string
	define(fs *flag.FlagSet) func() any
}

// FlagDef is the typed Flag returned by flag constructors.
type FlagDef[T any] struct {
	name, usage string
	def         T
	reg         func(fs *flag.FlagSet) func() any
}

func (f *FlagDef[T]) Name() string  { return f.name }
func (f *FlagDef[T]) Usage() string { return f.usage }
func (f *FlagDef[T]) Default() string {
	if s, ok := any(f.def).([]string); ok {
		return strings.Join(s, ",")
	}
	return fmt.Sprint(f.def)
}
func (f *FlagDef[T]) define(fs *flag.FlagSet) func() any { return f.reg(fs) }

// BoolFlag returns a boolean flag.
func BoolFlag(name string, def bool, usage string) *FlagDef[bool] {
	f := &FlagDef[bool]{name: name, usage: usage, def: def}
	f.reg = func(fs *flag.FlagSet) func() any {
		p := fs.Bool(name, def, usage)
		return func() any { return *p }
	}
	return f
}

// StringFlag returns a string flag.
func StringFlag(name, def, usage string) *FlagDef[string] {
	f := &FlagDef[string]{name: name, usage: usage, def: def}
	f.reg = func(fs *flag.FlagSet) func() any {
		p := fs.String(name, def, usage)
		return func() any { return *p }
	}
	return f
}

// IntFlag returns an integer flag.
func IntFlag(name string, def int, usage string) *FlagDef[int] {
	f := &FlagDef[int]{name: name, usage: usage, def: def}
	f.reg = func(fs *flag.FlagSet) func() any {
		p := fs.Int(name, def, usage)
		return func() any { return *p }
	}
	return f
}

// Uint64Flag returns a uint64 flag.
func Uint64Flag(name string, def uint64, usage string) *FlagDef[uint64] {
	f := &FlagDef[uint64]{name: name, usage: usage, def: def}
	f.reg = func(fs *flag.FlagSet) func() any {
		p := fs.Uint64(name, def, usage)
		return func() any { return *p }
	}
	return f
}

// StringListFlag returns a string-slice flag. Values may be comma-separated or
// passed by repeating the flag; surrounding whitespace is trimmed and empty
// elements are skipped.
func StringListFlag(name string, def []string, usage string) *FlagDef[[]string] {
	f := &FlagDef[[]string]{name: name, usage: usage, def: def}
	f.reg = func(fs *flag.FlagSet) func() any {
		var v stringListValue
		fs.Var(&v, name, usage)
		return func() any { return v.vals }
	}
	return f
}

type stringListValue struct {
	vals []string
}

func (v *stringListValue) String() string {
	if v == nil {
		return ""
	}
	return strings.Join(v.vals, ",")
}

func (v *stringListValue) Set(s string) error {
	for tok := range strings.SplitSeq(s, ",") {
		if tok = strings.TrimSpace(tok); tok != "" {
			v.vals = append(v.vals, tok)
		}
	}
	return nil
}

// GetFlag returns the parsed value of f from ctx, or f's default if ctx holds
// no value for f.
func GetFlag[T any](ctx context.Context, f *FlagDef[T]) T {
	if values, ok := ctx.Value(flagValuesKey{}).(map[Flag]any); ok {
		if v, ok := values[f]; ok {
			return v.(T)
		}
	}
	return f.def
}

// HasFlag reports whether f was explicitly set in ctx.
func HasFlag[T any](ctx context.Context, f *FlagDef[T]) bool {
	if values, ok := ctx.Value(flagValuesKey{}).(map[Flag]any); ok {
		_, ok = values[f]
		return ok
	}
	return false
}

type flagValuesKey struct{}
