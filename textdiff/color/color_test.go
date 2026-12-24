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

package color_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/textdiff"
	"znkr.io/diff/textdiff/color"
)

func TestColorOptions(t *testing.T) {
	tests := []struct {
		name string
		opts []textdiff.Option
		want config.ColorConfig
	}{
		{
			name: "defaults",
			opts: []textdiff.Option{textdiff.TerminalColors()},
			want: config.ColorConfig{
				Reset:      "\033[m",
				FileHeader: "\033[1m",
				HunkHeader: "\033[36m",
				Match:      "",
				Delete:     "\033[31m",
				Insert:     "\033[32m",
			},
		},
		{
			name: "custom_and_disable_and_nil",
			opts: []textdiff.Option{
				textdiff.TerminalColors(
					nil,
					color.FileHeaders(),
					color.HunkHeaders(1, 33),
					color.Matches(90),
					color.Deletes(38, 2, 255, 100, 100, 48, 2, 40, 10, 10), // >32 bytes SGR sequence
					color.Inserts(32),
					color.Inserts(1, 92), // last one wins
				),
			},
			want: config.ColorConfig{
				Reset:      "\033[m",
				FileHeader: "",
				HunkHeader: "\033[1;33m",
				Match:      "\033[90m",
				Delete:     "\033[38;2;255;100;100;48;2;40;10;10m",
				Insert:     "\033[1;92m",
			},
		},
		{
			name: "repeated_terminal_colors_last_wins",
			opts: []textdiff.Option{
				textdiff.TerminalColors(color.Deletes(35), color.Matches(90)),
				textdiff.TerminalColors(color.Inserts(34)),
			},
			want: config.ColorConfig{
				Reset:      "\033[m",
				FileHeader: "\033[1m",
				HunkHeader: "\033[36m",
				Match:      "",
				Delete:     "\033[31m",
				Insert:     "\033[34m",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.FromDiffOptions(tt.opts, config.TerminalColors)
			if cfg.Unified == nil {
				t.Fatal("cfg.Unified == nil, want non-nil")
			}
			if diff := cmp.Diff(tt.want, cfg.Unified.Color); diff != "" {
				t.Errorf("ColorConfig mismatch (-want, +got):\n%s", diff)
			}
		})
	}
}
