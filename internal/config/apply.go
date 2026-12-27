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

package config

// Apply collects all configurable parameters for apply functions in this
// module.
type Apply struct{}

// DefaultApply is the default apply configuration.
var DefaultApply = Apply{}

// ApplyOption is the mechanism used to expose apply configuration to users.
type ApplyOption func(*Apply)

// FromApplyOptions creates an Apply configuration from a set of options.
func FromApplyOptions(opts []ApplyOption) Apply {
	cfg := DefaultApply
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		opt(&cfg)
	}
	return cfg
}
