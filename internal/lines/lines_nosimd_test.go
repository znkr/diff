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

//go:build !go1.28

package lines

import "testing"

func TestByteFreqCRLF(t *testing.T) {
	if byteFreq['\r'] == 0 {
		t.Fatalf("byteFreq['\\r'] = 0, want > 0 so CRLF lines do not select CR as rarest byte")
	}
	if byteFreq['\r'] <= byteFreq['Q'] {
		t.Fatalf("byteFreq['\\r'] = %d, want > byteFreq['Q'] = %d", byteFreq['\r'], byteFreq['Q'])
	}
}
