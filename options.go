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

package diff

import "znkr.io/diff/internal/config"

// Option configures the behavior of comparison functions. If an option is
// provided multiple times, the last one wins. Passing an option that a function
// does not support panics.
type Option = config.DiffOption

// Context sets the number of unchanged elements to include around each hunk.
// The default is 3. Negative values are clamped to 0.
//
// Context anchors diffs in the surrounding context in addition to position
// information. For example, with Context(2), you'll see 2 unchanged elements
// before and after each group of changes.
//
// Supported by functions that return hunks or unified diffs.
func Context(n int) Option {
	return func(cfg *config.Diff) config.DiffFlag {
		cfg.Context = max(0, n)
		return config.Context
	}
}

// Minimal ensures the diff algorithm finds the shortest possible diff by
// disabling performance heuristics.
//
// By default, the diff functions use heuristics to speed up computation for
// large inputs with many changes, which may produce slightly longer diffs. Use
// this option when you need the absolute shortest diff, at the cost of
// potentially slower performance.
//
// Performance impact: Changes worst-case time complexity from O(N^1.5 log N) to
// O(ND) where N = len(x) + len(y) and D is the number of differences. On
// real-world diffs, Minimal is about 1.3x slower per file on average, 2.5x
// slower in total runtime, and 4x-7x slower in the tail (p99-p99.9).
func Minimal() Option {
	return func(cfg *config.Diff) config.DiffFlag {
		cfg.Mode = config.ModeMinimal
		return config.Minimal
	}
}

// Fast selects the default diff mode.
//
// The option isn't supported by [HunksFunc] and [EditsFunc].
//
// Deprecated: Fast is an alias for the default mode, which is now at least as
// fast while producing smaller diffs; omit this option.
func Fast() Option {
	return func(cfg *config.Diff) config.DiffFlag {
		cfg.Mode = config.ModeDefault
		return config.Fast
	}
}
