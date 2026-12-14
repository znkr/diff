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

package lines

import "znkr.io/diff/internal/mem"

// CommonPrefixLines returns the number of consecutive complete lines at the
// start of a and b that are identical. Both a and b must begin and end on line
// boundaries.
func CommonPrefixLines(a, b mem.UnsafeString) int {
	p := commonPrefix(string(a), string(b))
	if p.bytes > 0 && p.bytes == len(a) && p.bytes == len(b) && a[p.bytes-1] != '\n' {
		return p.lines + 1
	}
	return p.lines
}
