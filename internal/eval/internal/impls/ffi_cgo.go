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

//go:build ffi

package impls

/*
#cgo LDFLAGS: ${SRCDIR}/../../build/libxdiff_eval.a ${SRCDIR}/../../build/librust_eval.a -lm -lpthread -ldl
#include <stdint.h>
#include <stddef.h>

#define XDF_NEED_MINIMAL (1 << 0)
#define XDF_PATIENCE_DIFF (1 << 14)
#define XDF_HISTOGRAM_DIFF (1 << 15)
#define XDF_INDENT_HEURISTIC (1 << 23)

#define IMARA_ALG_HISTOGRAM 0
#define IMARA_ALG_MYERS 1
#define IMARA_ALG_MYERS_MINIMAL 2

#define SIMILAR_ALG_MYERS 0
#define SIMILAR_ALG_PATIENCE 1

int benchmark_xdiff(const char *old_ptr, size_t old_len,
                    const char *new_ptr, size_t new_len,
                    unsigned long flags,
                    int draws, int64_t *out_ns, int64_t *out_edits);

int32_t benchmark_imara(const uint8_t *old_ptr, size_t old_len,
                        const uint8_t *new_ptr, size_t new_len,
                        int32_t algorithm,
                        int32_t postprocess,
                        int32_t draws,
                        int64_t *out_ns,
                        int64_t *out_edits);

int32_t benchmark_similar(const uint8_t *old_ptr, size_t old_len,
                          const uint8_t *new_ptr, size_t new_len,
                          int32_t algorithm,
                          int32_t draws,
                          int64_t *out_ns,
                          int64_t *out_edits);
*/
import "C"

import (
	"time"
	"unsafe"
)

// HasFFI reports whether the binary was built with C/Rust FFI support.
const HasFFI = true

func cPtr[T any](s string) *T {
	if len(s) == 0 {
		return nil
	}
	return (*T)(unsafe.Pointer(unsafe.StringData(s)))
}

func imaraVariant(name string, alg, postprocess C.int32_t, tags ...string) Variant {
	return Variant{
		Name: name,
		Tags: tags,
		Run: func(old, new string, samples []time.Duration) (int, int) {
			if len(samples) == 0 {
				return 0, 0
			}
			var ed C.int64_t
			n := C.benchmark_imara(
				cPtr[C.uint8_t](old), C.size_t(len(old)),
				cPtr[C.uint8_t](new), C.size_t(len(new)),
				alg, postprocess,
				C.int32_t(len(samples)), (*C.int64_t)(unsafe.Pointer(&samples[0])), &ed,
			)
			return int(n), int(ed)
		},
	}
}

func similarVariant(name string, alg C.int32_t, tags ...string) Variant {
	return Variant{
		Name: name,
		Tags: tags,
		Run: func(old, new string, samples []time.Duration) (int, int) {
			if len(samples) == 0 {
				return 0, 0
			}
			var ed C.int64_t
			n := C.benchmark_similar(
				cPtr[C.uint8_t](old), C.size_t(len(old)),
				cPtr[C.uint8_t](new), C.size_t(len(new)),
				alg,
				C.int32_t(len(samples)), (*C.int64_t)(unsafe.Pointer(&samples[0])), &ed,
			)
			return int(n), int(ed)
		},
	}
}

func xdiffVariant(name string, flags C.ulong, tags ...string) Variant {
	return Variant{
		Name: name,
		Tags: tags,
		Run: func(old, new string, samples []time.Duration) (int, int) {
			if len(samples) == 0 {
				return 0, 0
			}
			var ed C.int64_t
			n := C.benchmark_xdiff(
				cPtr[C.char](old), C.size_t(len(old)),
				cPtr[C.char](new), C.size_t(len(new)),
				flags,
				C.int(len(samples)), (*C.int64_t)(unsafe.Pointer(&samples[0])), &ed,
			)
			return int(n), int(ed)
		},
	}
}

func ffiVariants() []Variant {
	return []Variant{
		imaraVariant("imara-hist", C.IMARA_ALG_HISTOGRAM, 0, "default"),
		imaraVariant("imara-hist-indent", C.IMARA_ALG_HISTOGRAM, 1, "default"),
		imaraVariant("imara-myers", C.IMARA_ALG_MYERS, 0),
		imaraVariant("imara-minimal", C.IMARA_ALG_MYERS_MINIMAL, 0),
		similarVariant("similar", C.SIMILAR_ALG_MYERS, "default"),
		similarVariant("similar-patience", C.SIMILAR_ALG_PATIENCE),
		xdiffVariant("xdiff-hist", C.XDF_HISTOGRAM_DIFF, "default"),
		xdiffVariant("xdiff-hist-indent", C.XDF_HISTOGRAM_DIFF|C.XDF_INDENT_HEURISTIC, "default"),
		xdiffVariant("xdiff-myers", 0),
		xdiffVariant("xdiff-minimal", C.XDF_NEED_MINIMAL),
		xdiffVariant("xdiff-patience", C.XDF_PATIENCE_DIFF),
	}
}
