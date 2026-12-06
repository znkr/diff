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

package config_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/textdiff"
)

func TestFromDiffOptions(t *testing.T) {
	tests := []struct {
		name string
		opts []config.DiffOption
		want config.Diff
	}{
		{
			name: "default",
			opts: nil,
			want: config.DefaultDiff,
		},
		{
			name: "context",
			opts: []config.DiffOption{
				diff.Context(5),
			},
			want: config.Diff{
				Context:         5,
				Mode:            config.DefaultDiff.Mode,
				IndentHeuristic: config.DefaultDiff.IndentHeuristic,
			},
		},
		{
			name: "minimal",
			opts: []config.DiffOption{
				diff.Minimal(),
			},
			want: config.Diff{
				Context:         config.DefaultDiff.Context,
				Mode:            config.ModeMinimal,
				IndentHeuristic: config.DefaultDiff.IndentHeuristic,
			},
		},
		{
			name: "minimal-context",
			opts: []config.DiffOption{
				diff.Minimal(),
				diff.Context(5),
			},
			want: config.Diff{
				Context:         5,
				Mode:            config.ModeMinimal,
				IndentHeuristic: config.DefaultDiff.IndentHeuristic,
			},
		},
		{
			name: "context-override",
			opts: []config.DiffOption{
				diff.Context(5),
				diff.Minimal(),
				diff.Context(1),
			},
			want: config.Diff{
				Context:         1,
				Mode:            config.ModeMinimal,
				IndentHeuristic: config.DefaultDiff.IndentHeuristic,
			},
		},
		{
			name: "everything",
			opts: []config.DiffOption{
				diff.Context(5),
				diff.Minimal(),
				textdiff.IndentHeuristic(),
			},
			want: config.Diff{
				Context:         5,
				Mode:            config.ModeMinimal,
				IndentHeuristic: true,
			},
		},
		{
			name: "fast-aliases-default",
			opts: []config.DiffOption{
				diff.Minimal(),
				diff.Fast(),
			},
			want: config.Diff{
				Context:         config.DefaultDiff.Context,
				Mode:            config.ModeDefault,
				IndentHeuristic: config.DefaultDiff.IndentHeuristic,
			},
		},
		{
			name: "nil-options-ignored",
			opts: []config.DiffOption{
				nil,
				diff.Context(2),
				nil,
				diff.Minimal(),
				nil,
			},
			want: config.Diff{
				Context:         2,
				Mode:            config.ModeMinimal,
				IndentHeuristic: config.DefaultDiff.IndentHeuristic,
			},
		},
		{
			name: "unified-header-last-wins",
			opts: []config.DiffOption{
				textdiff.UnifiedHeader("old1", "new1"),
				textdiff.UnifiedHeader("old2", "new2"),
			},
			want: config.Diff{
				Context: config.DefaultDiff.Context,
				Mode:    config.DefaultDiff.Mode,
				Unified: &config.Unified{
					HasHeader: true,
					HeaderX:   "old2",
					HeaderY:   "new2",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := config.FromDiffOptions(tt.opts, config.Context|config.Minimal|config.Fast|config.IndentHeuristic|config.UnifiedHeader)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("FromDiffOptions(...) result are different [-want,+got]:\n%s", diff)
			}
		})
	}
}
