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

// Package help renders eval's top-level usage page and per-command help from
// the command tree.
package help

import (
	"context"
	"io"
	"strings"
	"text/template"
	"unicode/utf8"

	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/env"
)

// Command returns eval's `help` command.
func Command(root func() command.Command) command.Command {
	return command.Command{
		Name:     "help",
		Synopsis: "[<command>]",
		Short:    "Show help for eval or a command.",
		Run: func(_ context.Context, e *env.Env, args []string) error {
			if len(args) == 0 {
				_, err := io.WriteString(e.Stdout, Usage(root()))
				return err
			}
			out, err := ForCommand(root(), args[0])
			if err != nil {
				return err
			}
			_, err = io.WriteString(e.Stdout, out)
			return err
		},
	}
}

var helpFuncs = template.FuncMap{
	"pad": func(width int, s string) string {
		return s + strings.Repeat(" ", width-utf8.RuneCountInString(s))
	},
}

type helpRow struct{ Left, Desc string }

func width(rows []helpRow) int {
	w := 0
	for _, r := range rows {
		if n := utf8.RuneCountInString(r.Left); n > w {
			w = n
		}
	}
	return w
}

var usageTmpl = template.Must(template.New("usage").Funcs(helpFuncs).Parse(
	`{{.Name}} — {{.Short}}

Usage:
  {{.Name}} {{.Synopsis}}

Commands:
{{range .Commands}}  {{pad $.CommandsW .Left}}  {{.Desc}}
{{end}}
Flags:
{{range .Flags}}  {{pad $.FlagsW .Left}}  {{.Desc}}
{{end}}`))

type usageData struct {
	Name      string
	Short     string
	Synopsis  string
	Commands  []helpRow
	CommandsW int
	Flags     []helpRow
	FlagsW    int
}

// Usage returns the top-level help for root.
func Usage(root command.Command) string {
	cmds := commandRows(root.VisibleChildren())
	fl := flagRows(root.Flags)
	fl = append(fl, helpRow{"-h, -help", "Show this help."})
	var b strings.Builder
	must(usageTmpl.Execute(&b, usageData{
		Name:      root.Name,
		Short:     root.Short,
		Synopsis:  root.Synopsis,
		Commands:  cmds,
		CommandsW: width(cmds),
		Flags:     fl,
		FlagsW:    width(fl),
	}))
	return b.String()
}

func commandRows(cmds []command.Command) []helpRow {
	rows := make([]helpRow, 0, len(cmds))
	for _, c := range cmds {
		rows = append(rows, helpRow{c.Signature(), c.Short})
	}
	return rows
}

func flagRows(flags []command.Flag) []helpRow {
	rows := make([]helpRow, 0, len(flags))
	for _, f := range flags {
		rows = append(rows, helpRow{"-" + f.Name(), f.Usage()})
	}
	return rows
}

var commandHelpTmpl = template.Must(template.New("cmdhelp").Funcs(helpFuncs).Parse(
	`{{.Root}} {{.Name}} — {{.Short}}

Usage:
  {{.Root}} {{.Usage}}
{{if .Verbs}}
Subcommands:
{{range .Verbs}}  {{pad $.VerbsW .Left}}  {{.Desc}}
{{end}}{{end}}{{if .Flags}}
Flags:
{{range .Flags}}  {{pad $.FlagsW .Left}}  {{.Desc}}
{{end}}{{end}}`))

type commandHelpData struct {
	Root   string
	Name   string
	Usage  string
	Short  string
	Verbs  []helpRow
	VerbsW int
	Flags  []helpRow
	FlagsW int
}

// ForCommand returns the help for root's child name.
func ForCommand(root command.Command, name string) (string, error) {
	c, ok := root.Child(name)
	if !ok {
		return "", command.Usagef("unknown command %q", name)
	}
	var verbs []helpRow
	for _, ch := range c.VisibleChildren() {
		verbs = append(verbs, helpRow{ch.Signature(), ch.Short})
	}
	fl := flagRows(c.Flags)
	usage := c.Name
	if len(c.Flags) > 0 {
		usage += " [flags]"
	}
	if c.Synopsis != "" {
		usage += " " + c.Synopsis
	}
	var b strings.Builder
	must(commandHelpTmpl.Execute(&b, commandHelpData{
		Root:   root.Name,
		Name:   c.Name,
		Usage:  usage,
		Short:  c.Short,
		Verbs:  verbs,
		VerbsW: width(verbs),
		Flags:  fl,
		FlagsW: width(fl),
	}))
	return b.String(), nil
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
