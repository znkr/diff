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

package bench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseGoSIMD(t *testing.T) {
	tests := []struct {
		name  string
		goVer string
		goExp string
		want  bool
	}{
		{"go1.26_no_exp", "go version go1.26.2 darwin/arm64", "", false},
		{"go1.27_no_exp", "go version go1.27.0 linux/amd64", "", false},
		{"go1.28_no_exp", "go version go1.28.0 darwin/arm64", "", true},
		{"go1.29_no_exp", "go version go1.29.1 linux/amd64", "", true},
		{"go1.26_exp_simd", "go version go1.26.2 darwin/arm64", "simd", true},
		{"go1.26_exp_multi_simd", "go version go1.26.2 darwin/arm64", "arenas,simd,rangefunc", true},
		{"go1.28_exp_nosimd", "go version go1.28.0 darwin/arm64", "nosimd", false},
		{"invalid_version", "unknown toolchain", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseGoSIMD(tc.goVer, tc.goExp); got != tc.want {
				t.Fatalf("parseGoSIMD(%q, %q) = %v, want %v", tc.goVer, tc.goExp, got, tc.want)
			}
		})
	}
}

func TestMergeMetaFilePreservesOtherSubcommands(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "meta.json")

	// First: bench repos with non-default flags.
	_, err := mergeMetaFile(outPath, func(m *evalMeta) {
		m.GoVersion = "go1.26.2"
		m.SampleCommits = 500
		m.MaxFiles = 200
		m.MaxFilesPerCommit = 3
		m.Seed = 99
	})
	if err != nil {
		t.Fatalf("first mergeMetaFile: %v", err)
	}

	// Second: bench micro updates only micro fields, leaving repos fields intact.
	got, err := mergeMetaFile(outPath, func(m *evalMeta) {
		m.MicroCount = 7
		m.MicroTargetMS = 400
	})
	if err != nil {
		t.Fatalf("second mergeMetaFile: %v", err)
	}
	if got.SampleCommits != 500 || got.MaxFiles != 200 || got.MaxFilesPerCommit != 3 || got.Seed != 99 {
		t.Fatalf("repos fields clobbered: %+v", got)
	}
	if got.MicroCount != 7 || got.MicroTargetMS != 400 {
		t.Fatalf("micro fields not updated: %+v", got)
	}

	// Verify on-disk JSON uses micro_* keys and not stale synth_* keys.
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "synth_") {
		t.Fatalf("meta.json contains stale synth_ key:\n%s", raw)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["micro_count"] != float64(7) || decoded["micro_target_ms"] != float64(400) {
		t.Fatalf("unexpected micro keys in meta.json: %v", decoded)
	}
	if decoded["max_files"] != float64(200) || decoded["seed"] != float64(99) {
		t.Fatalf("unexpected repos keys in meta.json: %v", decoded)
	}
}

func TestCorpusTag(t *testing.T) {
	tests := []struct {
		name string
		tags []string
		want string
	}{
		{"nil", nil, "all"},
		{"empty", []string{}, "all"},
		{"all", []string{"all"}, "all"},
		{"default", []string{"default"}, "default"},
		{"znkr", []string{"znkr"}, "znkr"},
		{"multiple", []string{"znkr", "udiff"}, "znkr_udiff"},
		{"hyphenated", []string{"znkr", "imara-hist"}, "znkr_imara-hist"},
		{"underscores", []string{"___"}, "custom"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := corpusTag(tc.tags); got != tc.want {
				t.Fatalf("corpusTag(%q) = %q, want %q", tc.tags, got, tc.want)
			}
		})
	}
}

func TestSelectVariants(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		got, err := selectVariants(nil)
		if err != nil {
			t.Fatalf("selectVariants(nil) error = %v", err)
		}
		if len(got) == 0 {
			t.Fatal("selectVariants(nil) returned empty slice")
		}
	})

	t.Run("valid", func(t *testing.T) {
		got, err := selectVariants([]string{"znkr", "udiff"})
		if err != nil {
			t.Fatalf("selectVariants([znkr udiff]) error = %v", err)
		}
		if len(got) != 4 || got[0].Name != "znkr" || got[3].Name != "udiff" {
			t.Fatalf("selectVariants([znkr udiff]) = %v, want [znkr znkr-indent znkr-minimal udiff]", got)
		}
	})

	t.Run("unknown_name", func(t *testing.T) {
		_, err := selectVariants([]string{"nonexistent"})
		if err == nil {
			t.Fatal("expected error for unknown variant name")
		}
		for _, want := range []string{"invalid -variants", "nonexistent"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), want)
			}
		}
	})
}

func TestCountLines(t *testing.T) {
	tests := []struct {
		s    string
		want int
	}{
		{"", 0},
		{"a", 1},
		{"a\n", 1},
		{"a\nb", 2},
		{"a\nb\n", 2},
	}
	for _, tc := range tests {
		if got := countLines(tc.s); got != tc.want {
			t.Errorf("countLines(%q) = %d, want %d", tc.s, got, tc.want)
		}
	}
}

func TestTrimmedLines(t *testing.T) {
	tests := []struct {
		name         string
		old, new     string
		wantN, wantM int
	}{
		{"equal", "a\nb\nc\n", "a\nb\nc\n", 0, 0},
		{"middle_change", "a\nb\nc\n", "a\nX\nc\n", 1, 1},
		{"insert_only", "a\nb\n", "a\nX\nY\nb\n", 0, 2},
		{"trailing_newline_diff", "a\nb", "a\nb\n", 1, 1},
		{"shared_suffix_no_newline", "b", "a\nb", 0, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			n, m := trimmedLines(tc.old, tc.new)
			if n != tc.wantN || m != tc.wantM {
				t.Fatalf("trimmedLines = (%d, %d), want (%d, %d)", n, m, tc.wantN, tc.wantM)
			}
		})
	}
}
