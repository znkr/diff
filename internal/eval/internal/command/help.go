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
	"context"
	"io"
	"strings"
	"unicode/utf8"
)

// HelpCommand returns the `help` subcommand for the command tree returned by root.
func HelpCommand(root func() Command) Command {
	return Command{
		Name:       "help",
		Synopsis:   "[<command> [<subcommand>]]",
		Short:      "Show help for eval or a command.",
		AcceptArgs: true,
		Run: func(_ context.Context, e *Env, args []string) error {
			if len(args) == 0 {
				_, err := io.WriteString(e.Stdout, Usage(root()))
				return err
			}
			out, err := ForCommand(root(), args...)
			if err != nil {
				return err
			}
			_, err = io.WriteString(e.Stdout, out)
			return err
		},
	}
}

type helpRow struct{ left, desc string }

func writeSection(b *strings.Builder, title string, rows []helpRow) {
	if len(rows) == 0 {
		return
	}
	w := 0
	for _, r := range rows {
		if n := utf8.RuneCountInString(r.left); n > w {
			w = n
		}
	}
	b.WriteByte('\n')
	b.WriteString(title)
	b.WriteString(":\n")
	for _, r := range rows {
		b.WriteString("  ")
		b.WriteString(r.left)
		b.WriteString(strings.Repeat(" ", w-utf8.RuneCountInString(r.left)+2))
		b.WriteString(r.desc)
		b.WriteByte('\n')
	}
}

func commandRows(cmds []Command) []helpRow {
	rows := make([]helpRow, 0, len(cmds))
	for _, c := range cmds {
		rows = append(rows, helpRow{c.Signature(), c.Short})
	}
	return rows
}

func flagRows(flags []Flag) []helpRow {
	rows := make([]helpRow, 0, len(flags))
	for _, f := range flags {
		desc := f.Usage()
		if def := f.Default(); def != "" && def != "false" && def != "0" {
			desc += " (default " + def + ")"
		}
		rows = append(rows, helpRow{"-" + f.Name(), desc})
	}
	return rows
}

// Usage returns the top-level help for root.
func Usage(root Command) string {
	var b strings.Builder
	b.WriteString(root.Name)
	b.WriteString(" — ")
	b.WriteString(root.Short)
	b.WriteString("\n\nUsage:\n  ")
	b.WriteString(root.Name)
	if root.Synopsis != "" {
		b.WriteByte(' ')
		b.WriteString(root.Synopsis)
	}
	b.WriteByte('\n')
	writeSection(&b, "Commands", commandRows(root.Children))
	fl := append(flagRows(root.Flags), helpRow{"-h, -help", "Show this help."})
	writeSection(&b, "Flags", fl)
	return b.String()
}

// ForCommand returns the help for the command at path under root.
func ForCommand(root Command, path ...string) (string, error) {
	if len(path) == 0 {
		return Usage(root), nil
	}
	c := root
	for i, name := range path {
		ch, ok := c.Child(name)
		if !ok {
			if i == 0 {
				return "", Usagef("unknown command %q", name)
			}
			return "", Usagef("unknown %s subcommand %q", strings.Join(path[:i], " "), name)
		}
		c = ch
	}
	fullPath := append([]string{root.Name}, path...)
	return formatHelp(fullPath, c), nil
}

func formatHelp(path []string, c Command) string {
	if len(path) <= 1 {
		return Usage(c)
	}
	fullName := strings.Join(path, " ")
	var b strings.Builder
	b.WriteString(fullName)
	b.WriteString(" — ")
	b.WriteString(c.Short)
	b.WriteString("\n\nUsage:\n  ")
	b.WriteString(fullName)
	if len(c.Flags) > 0 {
		b.WriteString(" [flags]")
	}
	if c.Synopsis != "" {
		b.WriteByte(' ')
		b.WriteString(c.Synopsis)
	}
	b.WriteByte('\n')
	if c.Long != "" {
		b.WriteByte('\n')
		b.WriteString(strings.TrimSpace(c.Long))
		b.WriteByte('\n')
	}
	writeSection(&b, "Subcommands", commandRows(c.Children))
	writeSection(&b, "Flags", flagRows(c.Flags))
	return b.String()
}
