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

// Package color provides configuration for coloring unified diffs using ANSI
// escape sequences.
//
// Specifying colors uses [Select Graphic Rendition parameters]. For example,
// the code below presents the hunk header in bold yellow:
//
//	HunkHeaders(1, 33)
//
// This is equivalent to the following raw ANSI sequence: \033[1;33m. Passing
// no parameters disables coloring for that category.
//
// It's the responsibility of the caller to ensure that the parameters are
// correct and supported by the underlying terminal.
//
// [Select Graphic Rendition parameters]:
// https://en.wikipedia.org/wiki/ANSI_escape_code#SGR
package color

import (
	"strconv"

	"znkr.io/diff/internal/config"
)

// An Option configures custom colors in [textdiff.TerminalColors]. If an option
// for the same category is provided multiple times, the last one wins.
//
// [textdiff.TerminalColors]:
// https://pkg.go.dev/znkr.io/diff/textdiff#TerminalColors
type Option func(*config.ColorConfig)

// FileHeaders colors the file header, the "--- " and "+++ " lines written with
// [textdiff.UnifiedHeader].
//
// [textdiff.UnifiedHeader]:
// https://pkg.go.dev/znkr.io/diff/textdiff#UnifiedHeader
func FileHeaders(params ...int) Option {
	code := format(params)
	return func(cc *config.ColorConfig) {
		cc.FileHeader = code
	}
}

// HunkHeaders colors hunk headers, the "@@ ... @@" part of the unified diff.
func HunkHeaders(params ...int) Option {
	code := format(params)
	return func(cc *config.ColorConfig) {
		cc.HunkHeader = code
	}
}

// Matches colors matching lines.
func Matches(params ...int) Option {
	code := format(params)
	return func(cc *config.ColorConfig) {
		cc.Match = code
	}
}

// Deletes colors deleted lines.
func Deletes(params ...int) Option {
	code := format(params)
	return func(cc *config.ColorConfig) {
		cc.Delete = code
	}
}

// Inserts colors inserted lines.
func Inserts(params ...int) Option {
	code := format(params)
	return func(cc *config.ColorConfig) {
		cc.Insert = code
	}
}

func format(params []int) string {
	if len(params) == 0 {
		return ""
	}
	var buf [32]byte
	b := append(buf[:0], "\033["...)
	for i, v := range params {
		if i > 0 {
			b = append(b, ';')
		}
		b = strconv.AppendInt(b, int64(v), 10)
	}
	b = append(b, 'm')
	return string(b)
}
