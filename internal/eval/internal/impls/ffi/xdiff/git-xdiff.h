#ifndef INCLUDE_git_xdiff_h__
#define INCLUDE_git_xdiff_h__

#include <assert.h>
#include <ctype.h>
#include <limits.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define XDL_UNUSED __attribute__((unused))

#define xdl_malloc(x) malloc(x)
#define xdl_calloc(n, sz) calloc(n, sz)
#define xdl_free(ptr) free(ptr)
#define xdl_realloc(ptr, x) realloc(ptr, x)

#define XDL_BUG(ret, ...) do { \
	fprintf(stderr, "XDL_BUG: " __VA_ARGS__); \
	fprintf(stderr, "\n"); \
	return ret; \
} while(0)

static inline bool xdl_signed_add_overflows(long a, long b)
{
	return (((b) > 0 && (a) > (LONG_MAX - (b))) ||
	        ((b) < 0 && (a) < (LONG_MIN - (b))));
}

static inline bool xdl_st_add_overflow(size_t a, size_t b, size_t *out)
{
	return __builtin_add_overflow(a, b, out);
}

#define xdl_st_add3_overflow(a, b, c, out) \
	(xdl_st_add_overflow((a), (b), (out)) || \
	 xdl_st_add_overflow(*(out), (c), (out)))
#define xdl_st_add4_overflow(a, b, c, d, out) \
	(xdl_st_add3_overflow((a), (b), (c), (out)) || \
	 xdl_st_add_overflow(*(out), (d), (out)))
#define xdl_st_add5_overflow(a, b, c, d, e, out) \
	(xdl_st_add4_overflow((a), (b), (c), (d), (out)) || \
	 xdl_st_add_overflow(*(out), (e), (out)))

typedef struct { int dummy; } xdl_regex_t;
typedef struct { size_t rm_so; size_t rm_eo; } xdl_regmatch_t;

static inline int xdl_regexec_buf(
	const xdl_regex_t *preg, const char *buf, size_t size,
	size_t nmatch, xdl_regmatch_t pmatch[], int eflags)
{
	(void)preg; (void)buf; (void)size; (void)nmatch; (void)pmatch; (void)eflags;
	return -1;
}

#endif
