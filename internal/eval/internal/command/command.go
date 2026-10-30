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
	"flag"
	"fmt"
	"io"
	"strings"

	"znkr.io/diff/internal/eval/internal/env"
)

// Command is the metadata and entry point for one eval (sub)command, and a node
// in the command tree.
type Command struct {
	Name     string    // invocation name, e.g. "bench"
	Synopsis string    // argument form for help, e.g. "[repos|corpus|...]"
	Short    string    // one-line description
	Hidden   bool      // omitted from usage
	Flags    []Flag    // parsed by Execute, read in Run with GetFlag
	Children []Command // subcommands

	// Run executes the command. Its Flags are parsed before Run is called:
	// their values are in ctx, read with GetFlag, and args holds the remaining
	// positionals.
	Run func(ctx context.Context, e *env.Env, args []string) error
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

// VisibleChildren returns c's non-hidden children in declaration order.
func (c Command) VisibleChildren() []Command {
	var out []Command
	for _, ch := range c.Children {
		if !ch.Hidden {
			out = append(out, ch)
		}
	}
	return out
}

func (c Command) childList() string {
	names := make([]string, 0, len(c.Children))
	for _, ch := range c.VisibleChildren() {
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
//   - child names are unique within each command;
//   - every command has a Run, or children to dispatch to;
//   - every visible command has a Short.
func (c Command) Validate() error {
	if c.Run == nil && len(c.Children) == 0 {
		return fmt.Errorf("command %q: not runnable (no Run and no children)", c.Name)
	}
	if !c.Hidden && c.Short == "" {
		return fmt.Errorf("command %q: visible but has no Short", c.Name)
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
	return nil
}

// Parse parses c's flags from args and returns a context carrying their values
// and the remaining positionals. Parsing stops at the first non-flag argument.
// A parse error is a *UsageError; for -h it wraps flag.ErrHelp.
func (c Command) Parse(ctx context.Context, args []string) (context.Context, []string, error) {
	fs := flag.NewFlagSet(c.Name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	getters := make([]func() any, len(c.Flags))
	for i, f := range c.Flags {
		getters[i] = f.define(fs)
	}
	if err := fs.Parse(args); err != nil {
		return ctx, nil, &UsageError{Err: err}
	}
	if len(c.Flags) > 0 {
		values := make(map[Flag]any, len(c.Flags))
		for i, f := range c.Flags {
			values[f] = getters[i]()
		}
		ctx = context.WithValue(ctx, flagValuesKey{}, values)
	}
	return ctx, fs.Args(), nil
}

// Execute parses c's flags and dispatches. If the first remaining argument
// names a child, Execute recurses into it; otherwise it calls c.Run with the
// remaining arguments.
func (c Command) Execute(ctx context.Context, e *env.Env, args []string) error {
	ctx, rest, err := c.Parse(ctx, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		if child, ok := c.Child(rest[0]); ok {
			return child.Execute(ctx, e, rest[1:])
		}
	}
	if c.Run == nil {
		if len(rest) > 0 {
			return Usagef("unknown %s subcommand %q (want: %s)", c.Name, rest[0], c.childList())
		}
		return Usagef("usage: %s <%s>", c.Name, c.childList())
	}
	return c.Run(ctx, e, rest)
}

// Flag is a flag definition: a name, a default, and a usage string.
type Flag interface {
	Name() string
	Usage() string
	define(fs *flag.FlagSet) func() any
}

// FlagDef is the typed Flag returned by flag constructors.
type FlagDef[T any] struct {
	name, usage string
	def         T
	reg         func(fs *flag.FlagSet) func() any
}

func (f *FlagDef[T]) Name() string                       { return f.name }
func (f *FlagDef[T]) Usage() string                      { return f.usage }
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

type flagValuesKey struct{}
