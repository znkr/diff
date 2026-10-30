#ifdef __APPLE__
#define _DARWIN_C_SOURCE
#else
#define _POSIX_C_SOURCE 200809L
#endif
#include <limits.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include "xdiff.h"

typedef struct {
	char *data;
	size_t len;
	size_t cap;
} eval_buf_t;

static int eval_out_cb(void *priv, mmbuffer_t *mb, int nbuf) {
	eval_buf_t *b = (eval_buf_t *)priv;
	size_t total = 0;
	for (int i = 0; i < nbuf; i++) {
		if (mb[i].size < 0) return -1;
		size_t sz = (size_t)mb[i].size;
		if (sz > SIZE_MAX - total) return -1;
		total += sz;
	}
	if (total > SIZE_MAX - b->len) return -1;
	size_t need = b->len + total;
	if (need > b->cap) {
		size_t ncap = b->cap ? b->cap : 4096;
		while (ncap < need) {
			if (ncap > SIZE_MAX / 2) {
				ncap = need;
				break;
			}
			ncap *= 2;
		}
		char *ndata = realloc(b->data, ncap);
		if (!ndata) return -1;
		b->data = ndata;
		b->cap = ncap;
	}
	for (int i = 0; i < nbuf; i++) {
		if (mb[i].size > 0) {
			memcpy(b->data + b->len, mb[i].ptr, (size_t)mb[i].size);
			b->len += (size_t)mb[i].size;
		}
	}
	return 0;
}

static int64_t eval_count_edits(const char *data, size_t len) {
	int64_t edits = 0;
	size_t i = 0;
	int in_hunk = 0;
	while (i < len) {
		size_t start = i;
		while (i < len && data[i] != '\n') i++;
		size_t line_len = i - start;
		if (i < len && data[i] == '\n') i++;
		if (line_len >= 2 && data[start] == '@' && data[start + 1] == '@') {
			in_hunk = 1;
		} else if (in_hunk && line_len > 0) {
			if (data[start] == '+' || data[start] == '-') edits++;
		}
	}
	return edits;
}

static inline int64_t mono_ns(void) {
#ifdef __APPLE__
	return (int64_t)clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
#else
	struct timespec ts;
	if (clock_gettime(CLOCK_MONOTONIC, &ts) != 0) {
		return -1;
	}
	return (int64_t)ts.tv_sec * 1000000000LL + (int64_t)ts.tv_nsec;
#endif
}

int benchmark_xdiff(const char *old_ptr, size_t old_len,
                    const char *new_ptr, size_t new_len,
                    unsigned long flags,
                    int draws, int64_t *out_ns, int64_t *out_edits) {
	if (draws <= 0 || !out_ns ||
	    old_len > (size_t)LONG_MAX || new_len > (size_t)LONG_MAX) {
		if (out_edits) *out_edits = -1;
		return -1;
	}
	mmfile_t mf1 = {(char *)old_ptr, (long)old_len};
	mmfile_t mf2 = {(char *)new_ptr, (long)new_len};
	xpparam_t xpp = {0};
	xpp.flags = flags;
	xdemitconf_t xecfg = {0};
	xecfg.ctxlen = 3;
	eval_buf_t buf = {0};
	xdemitcb_t ecb = {0};
	ecb.priv = &buf;
	ecb.out_line = eval_out_cb;

	if (xdl_diff(&mf1, &mf2, &xpp, &xecfg, &ecb) != 0) {
		free(buf.data);
		if (out_edits) *out_edits = -1;
		return -1;
	}

	for (int i = 0; i < draws; i++) {
		buf.len = 0;
		int64_t t0 = mono_ns();
		int rc = xdl_diff(&mf1, &mf2, &xpp, &xecfg, &ecb);
		int64_t t1 = mono_ns();
		if (rc != 0 || t0 < 0 || t1 < 0) {
			free(buf.data);
			if (out_edits) *out_edits = -1;
			return -1;
		}
		out_ns[i] = t1 - t0;
	}

	if (out_edits) {
		*out_edits = eval_count_edits(buf.data, buf.len);
	}
	free(buf.data);
	return draws;
}
