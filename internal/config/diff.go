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

// Package config provides shared configuration mechanisms for packages in this
// module.
//
// This package is an implementation detail; the configuration surface for users
// is provided via diff.Option and diff.ApplyOption.
package config

// Mode describes the mode of the diff algorithm.
type Mode int

const (
	// Limit the cost for large inputs with many differences by applying
	// heuristics that reduce the time complexity at the cost of non-minimal
	// diffs.
	ModeDefault Mode = iota

	// Find a minimal diff irrespective of the cost.
	ModeMinimal

	// Find a diff as fast as possible.
	ModeFast
)

// Diff collects all configurable parameters for comparison functions in this
// module.
type Diff struct {
	// Context is the number of matches to include as a prefix and postfix for
	// hunks returned.
	Context int

	// Diff algorithm mode.
	Mode Mode

	// If set, textdiff applies indent heuristics.
	IndentHeuristic bool

	// Unified diff output configuration.
	Unified *Unified

	// If set, internal/myers will always use the anchoring heuristic. This
	// configuration is not exposed via an option API; its main use is for
	// testing.
	ForceAnchoringHeuristic bool
}

// Unified configures the output of textdiff.Unified, textdiff.AppendUnified
// and textdiff.WriteUnified.
type Unified struct {
	// If HasHeader is true, the output starts with the file header
	// "--- HeaderX" and "+++ HeaderY".
	HasHeader        bool
	HeaderX, HeaderY string

	// Color escape sequences. The zero value disables colors.
	Color ColorConfig
}

type ColorConfig struct {
	Reset                 string
	FileHeader            string
	HunkHeader            string
	Match, Delete, Insert string
}

// DefaultDiff is the default diff configuration.
var DefaultDiff = Diff{
	Context:                 3,
	Mode:                    ModeDefault,
	IndentHeuristic:         false,
	ForceAnchoringHeuristic: false,
}

// DiffFlag describes a single diff config entry. This is used to detect if
// options are passed to a function that does not support them.
type DiffFlag int

const (
	Context DiffFlag = 1 << iota
	Minimal
	Fast
	IndentHeuristic
	TerminalColors
	UnifiedHeader
)

// DiffOption is the mechanism used to expose diff configuration to users.
type DiffOption func(*Diff) DiffFlag

// FromDiffOptions creates a Diff configuration from a set of options.
func FromDiffOptions(opts []DiffOption, allowed DiffFlag) Diff {
	if len(opts) == 0 {
		return DefaultDiff
	}
	cfg := DefaultDiff
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		flag := opt(&cfg)
		if flag & ^allowed != 0 {
			panic("Option " + printFlag(flag) + " not allowed here")
		}
	}
	if cfg.Mode != ModeDefault && cfg.ForceAnchoringHeuristic {
		panic("ForceAnchoringHeuristic may only be set for ModeDefault")
	}
	return cfg
}

func printFlag(flag DiffFlag) string {
	switch flag {
	case Context:
		return "diff.Context"
	case Minimal:
		return "diff.Minimal"
	case Fast:
		return "diff.Fast"
	case IndentHeuristic:
		return "textdiff.IndentHeuristic"
	case TerminalColors:
		return "textdiff.TerminalColors"
	case UnifiedHeader:
		return "textdiff.UnifiedHeader"
	default:
		panic("never reached")
	}
}
