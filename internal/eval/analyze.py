#!/usr/bin/env python3
"""Load and summarize multi-repo eval, synthetic, and microbenchmark results.

Uses only the Python standard library so it can run directly from the CLI
(go run . report) and be imported by plots/perf_report.ipynb.
"""

import argparse
import csv
import heapq
import json
import math
import random
import re
import statistics
import sys
from collections import defaultdict
from dataclasses import dataclass, field
from pathlib import Path
from typing import NamedTuple

GO_BENCH_NAME_RE = re.compile(r"^(Benchmark\S+?)(?:-\d+)?\s+\d+\s+(.+)$")
GO_BENCH_NS_RE = re.compile(r"([\d.]+)\s+ns/op")
GO_BENCH_DIFFS_RE = re.compile(r"([\d.]+)\s+diffs/op")
GO_BENCH_B_RE = re.compile(r"([\d.]+)\s+B/op")
GO_BENCH_ALLOCS_RE = re.compile(r"([\d.]+)\s+allocs/op")

REPO_COMPARE_VARS = [
    "znkr",
    "imara-hist",
    "similar",
    "xdiff-hist",
    "go-internal",
    "udiff",
    "znkr-minimal",
    "znkr-indent",
    "imara-hist-indent",
    "xdiff-hist-indent",
]

SCALE_VARS = ["znkr", "imara-hist", "similar", "xdiff-hist", "go-internal", "udiff", "znkr-minimal"]

# One canonical primary variant per independent diff engine for symmetric p99.5 ranking.
CANONICAL_TRIM_VARIANTS = ("znkr", "imara-hist", "similar", "xdiff-hist", "go-internal", "udiff")

SIZE_BUCKETS = [
    ("0-99", 0, 99),
    ("100-999", 100, 999),
    ("1k-9.9k", 1000, 9999),
    ("10k-99k", 10000, 99999),
    ("100k+", 100000, 10**12),
]

CORPUS_BYTE_BUCKETS = [
    ("<=16 KiB", 0, 16384),
    ("16-64 KiB", 16385, 65536),
    ("64-256 KiB", 65537, 262144),
    (">256 KiB", 262145, 10**12),
]

WU_P_BUCKETS = [
    ("P = 0 (pure add/del)", 0, 0),
    ("P = 1..5", 1, 5),
    ("P = 6..50", 6, 50),
    ("P = 51..500", 51, 500),
    ("P > 500", 501, 10**12),
]

TRIM_QUANTILE = 0.995

_T_CRIT_95 = {
    1: 12.7062, 2: 4.3027, 3: 3.1824, 4: 2.7764, 5: 2.5706,
    6: 2.4469, 7: 2.3646, 8: 2.3060, 9: 2.2622, 10: 2.2281,
    11: 2.2010, 12: 2.1788, 13: 2.1604, 14: 2.1448, 15: 2.1314,
    16: 2.1199, 17: 2.1098, 18: 2.1009, 19: 2.0930, 20: 2.0860,
    21: 2.0796, 22: 2.0739, 23: 2.0687, 24: 2.0639, 25: 2.0595,
    26: 2.0555, 27: 2.0518, 28: 2.0484, 29: 2.0452, 30: 2.0423,
}


def t_crit_95(df):
    """Two-sided 95% Student-t critical value for df >= 1."""
    if df <= 0:
        return 1.95996
    if df <= 30:
        return _T_CRIT_95[int(df)]
    # Cornish-Fisher expansion accurate to <1e-4 for df > 30.
    z = 1.959963984540054
    return z + (z**3 + z) / (4.0 * df) + (5 * z**5 + 16 * z**3 + 3 * z) / (96.0 * df * df)


def _norm_cdf(x):
    return 0.5 * math.erfc(-x / math.sqrt(2.0))


def _norm_ppf(p):
    """Inverse standard normal CDF (Acklam's rational approximation)."""
    p = min(max(p, 1e-12), 1.0 - 1e-12)
    a = (
        -3.969683028665376e01, 2.209460984245205e02, -2.759285104469687e02,
        1.383577518672690e02, -3.066479806614716e01, 2.506628277459239e00,
    )
    b = (
        -5.447609879822406e01, 1.615858368580409e02, -1.556989798598866e02,
        6.680131188771972e01, -1.328068155288572e01,
    )
    c = (
        -7.784894002430293e-03, -3.223964580411365e-01, -2.400758277161838e00,
        -2.549732539343734e00, 4.374664141464968e00, 2.938163982698783e00,
    )
    d = (
        7.784695709041462e-03, 3.224671290700398e-01,
        2.445134137142996e00, 3.754408661907416e00,
    )
    plow = 0.02425
    phigh = 1.0 - plow
    if p < plow:
        q = math.sqrt(-2.0 * math.log(p))
        return (((((c[0] * q + c[1]) * q + c[2]) * q + c[3]) * q + c[4]) * q + c[5]) / (
            (((d[0] * q + d[1]) * q + d[2]) * q + d[3]) * q + 1.0
        )
    if p > phigh:
        q = math.sqrt(-2.0 * math.log(1.0 - p))
        return -(((((c[0] * q + c[1]) * q + c[2]) * q + c[3]) * q + c[4]) * q + c[5]) / (
            (((d[0] * q + d[1]) * q + d[2]) * q + d[3]) * q + 1.0
        )
    q = p - 0.5
    r = q * q
    return (((((a[0] * r + a[1]) * r + a[2]) * r + a[3]) * r + a[4]) * r + a[5]) * q / (
        (((((b[0] * r + b[1]) * r + b[2]) * r + b[3]) * r + b[4]) * r + 1.0)
    )


def _bca_interval(est, boot_sorted, jack_vals, alpha=0.05):
    """Bias-corrected and accelerated (BCa) 1-alpha bootstrap confidence interval."""
    n_b = len(boot_sorted)
    if n_b == 0:
        return est, est
    less = sum(1 for x in boot_sorted if x < est)
    eq = sum(1 for x in boot_sorted if x == est)
    prop = (less + 0.5 * eq) / n_b
    prop = min(max(prop, 1.0 / (2.0 * n_b)), 1.0 - 1.0 / (2.0 * n_b))
    z0 = _norm_ppf(prop)

    a = 0.0
    if len(jack_vals) >= 2:
        j_mean = sum(jack_vals) / len(jack_vals)
        diffs = [j_mean - x for x in jack_vals]
        num = sum(d**3 for d in diffs)
        den = 6.0 * (sum(d * d for d in diffs) ** 1.5)
        if den > 0:
            a = num / den

    def _adj_p(z_alpha):
        denom = 1.0 - a * (z0 + z_alpha)
        if denom <= 1e-9:
            return _norm_cdf(z_alpha)
        return _norm_cdf(z0 + (z0 + z_alpha) / denom)

    z_lo = _norm_ppf(alpha / 2.0)
    z_hi = _norm_ppf(1.0 - alpha / 2.0)
    p_lo = min(max(_adj_p(z_lo), 0.0), 1.0)
    p_hi = min(max(_adj_p(z_hi), 0.0), 1.0)
    if p_lo > p_hi:
        p_lo, p_hi = p_hi, p_lo
    return percentile(boot_sorted, 100.0 * p_lo), percentile(boot_sorted, 100.0 * p_hi)




def percentile(vals, p):
    """Return the p-th percentile (0..100) using linear interpolation."""
    if not vals:
        return 0.0
    s = sorted(vals)
    pos = (p / 100.0) * (len(s) - 1)
    lo = int(math.floor(pos))
    hi = int(math.ceil(pos))
    if lo == hi:
        return float(s[lo])
    return s[lo] + (s[hi] - s[lo]) * (pos - lo)


def fmt_ns(ns):
    if ns >= 1e9:
        return f"{ns / 1e9:.2f}s"
    if ns >= 1e6:
        return f"{ns / 1e6:.2f}ms"
    if ns >= 1e3:
        return f"{ns / 1e3:.1f}µs"
    return f"{ns:.0f}ns"


def fmt_bytes(b):
    if b >= 1 << 20:
        return f"{b / (1 << 20):.1f} MiB"
    if b >= 1 << 10:
        return f"{b / (1 << 10):.1f} KiB"
    return f"{int(b)} B"


def md_table(headers, rows, left_cols=None):
    """Format headers and row sequences as a GitHub-flavored Markdown table."""
    if left_cols is None:
        left_cols = {0}
    lines = [
        "| " + " | ".join(str(h) for h in headers) + " |",
        "|" + "|".join(":---" if i in left_cols else "---:" for i in range(len(headers))) + "|",
    ]
    for row in rows:
        lines.append("| " + " | ".join(str(cell) for cell in row) + " |")
    return "\n".join(lines)


class EvalRow(NamedTuple):
    N: int
    M: int
    D: int
    duration_ns: int
    old_bytes: int
    new_bytes: int
    old_lines: int
    new_lines: int


@dataclass
class EvalData:
    records: dict
    variants: list
    repos: list
    common_keys: list
    _repo_commits: dict = field(default=None, init=False, repr=False, compare=False)
    _repo_files: dict = field(default=None, init=False, repr=False, compare=False)
    _trimmed_cache: dict = field(default_factory=dict, init=False, repr=False, compare=False)
    _overall_cache: dict = field(default_factory=dict, init=False, repr=False, compare=False)

    def d_min(self, key):
        row = self.records[key].get("znkr-minimal")
        return row.D if row is not None else None

    def p_min(self, key):
        d_min = self.d_min(key)
        if d_min is None:
            return None
        base = self.records[key]["znkr"]
        delta = abs(base.old_lines - base.new_lines)
        return max(0, (d_min - delta) // 2)

    def complexity(self, key):
        d_min = self.d_min(key)
        if d_min is None:
            return None
        base = self.records[key]["znkr"]
        return (base.N + base.M) * d_min

    def scale_variants(self):
        return [v for v in SCALE_VARS if v in self.variants]

    def to_columns(self):
        """Return a dict of column lists for constructing a pandas DataFrame."""
        cols = {
            "repo": [],
            "commit_id": [],
            "file": [],
            "variant": [],
            "N": [],
            "M": [],
            "D": [],
            "D_min": [],
            "duration_ns": [],
            "duration_us": [],
            "old_bytes": [],
            "new_bytes": [],
            "total_bytes": [],
            "old_lines": [],
            "new_lines": [],
            "total_lines": [],
            "trim_lines": [],
            "change_ratio": [],
            "complexity": [],
            "P_min": [],
        }
        for key in self.common_keys:
            repo, commit_id, fname = key
            vd = self.records[key]
            d_min_row = vd.get("znkr-minimal")
            d_min = d_min_row.D if d_min_row is not None else None
            for variant, r in vd.items():
                trim_lines = r.N + r.M
                total_bytes = r.old_bytes + r.new_bytes
                total_lines = r.old_lines + r.new_lines
                delta = abs(r.old_lines - r.new_lines)
                change_ratio = min(1.0, max(0.0, trim_lines / total_lines)) if total_lines > 0 else 1.0
                cols["repo"].append(repo)
                cols["commit_id"].append(commit_id)
                cols["file"].append(fname)
                cols["variant"].append(variant)
                cols["N"].append(r.N)
                cols["M"].append(r.M)
                cols["D"].append(r.D)
                cols["D_min"].append(d_min)
                cols["duration_ns"].append(r.duration_ns)
                cols["duration_us"].append(r.duration_ns / 1e3)
                cols["old_bytes"].append(r.old_bytes)
                cols["new_bytes"].append(r.new_bytes)
                cols["total_bytes"].append(total_bytes)
                cols["old_lines"].append(r.old_lines)
                cols["new_lines"].append(r.new_lines)
                cols["total_lines"].append(total_lines)
                cols["trim_lines"].append(trim_lines)
                cols["change_ratio"].append(change_ratio)
                cols["complexity"].append(trim_lines * d_min if d_min is not None else None)
                cols["P_min"].append(max(0, (d_min - delta) // 2) if d_min is not None else None)
        return cols


class CorpusEvalRow(NamedTuple):
    reps: int
    N: int
    M: int
    D: int
    D_min: int
    duration_ns: int
    old_bytes: int
    new_bytes: int
    old_lines: int
    new_lines: int


@dataclass
class CorpusEvalData:
    records: dict
    variants: list
    entry_ids: list


def variant_language(name):
    if name.startswith(("imara-", "similar")):
        return "Rust"
    if name.startswith("xdiff-"):
        return "C"
    return "Go"


def load_meta(results_dir):
    path = Path(results_dir) / "meta.json"
    return json.loads(path.read_text()) if path.is_file() else {}


def load_repos(repos_json):
    path = Path(repos_json)
    return json.loads(path.read_text()) if path.is_file() else []


def load_eval(results_dir, repos_meta):
    results_dir = Path(results_dir)
    records = defaultdict(dict)
    variants = []
    repos = []
    for r in repos_meta:
        name = r["name"]
        path = results_dir / f"eval_{name}.csv"
        if not path.is_file():
            continue
        repos.append(name)
        with path.open(newline="") as f:
            for row in csv.DictReader(f):
                v = row["variant"]
                if v not in variants:
                    variants.append(v)
                key = (name, row["commit_id"], row["file"])
                records[key][v] = EvalRow(
                    N=int(row["N"]),
                    M=int(row["M"]),
                    D=int(row["D"]),
                    duration_ns=int(row["duration_ns"]),
                    old_bytes=int(row["old_bytes"]),
                    new_bytes=int(row["new_bytes"]),
                    old_lines=int(row["old_lines"]),
                    new_lines=int(row["new_lines"]),
                )
    if "znkr" in variants:
        common_keys = [k for k, vd in records.items() if "znkr" in vd]
    else:
        common_keys = list(records.keys())
    return EvalData(records=dict(records), variants=variants, repos=repos, common_keys=common_keys)


def load_corpus_eval(results_dir):
    results_dir = Path(results_dir)
    path = results_dir / "corpus_all.csv"
    records = defaultdict(dict)
    variants = []
    entry_ids = []
    seen_ids = set()
    if path.is_file():
        with path.open(newline="") as f:
            for row in csv.DictReader(f):
                v = row["variant"]
                if v not in variants:
                    variants.append(v)
                eid = row["id"]
                if eid not in seen_ids:
                    seen_ids.add(eid)
                    entry_ids.append(eid)
                records[eid][v] = CorpusEvalRow(
                    reps=int(row["reps"]),
                    N=int(row["N"]),
                    M=int(row["M"]),
                    D=int(row["D"]),
                    D_min=int(row["D_min"]),
                    duration_ns=int(row["duration_ns"]),
                    old_bytes=int(row["old_bytes"]),
                    new_bytes=int(row["new_bytes"]),
                    old_lines=int(row["old_lines"]),
                    new_lines=int(row["new_lines"]),
                )
    return CorpusEvalData(records=dict(records), variants=variants, entry_ids=entry_ids)


def load_go_bench(path):
    res = defaultdict(lambda: {"ns": [], "B": [], "allocs": [], "diffs": None})
    path = Path(path)
    if not path.is_file():
        return {}
    for line in path.read_text().splitlines():
        m = GO_BENCH_NAME_RE.match(line.strip())
        if not m:
            continue
        rest = m.group(2)
        ns_m = GO_BENCH_NS_RE.search(rest)
        b_m = GO_BENCH_B_RE.search(rest)
        a_m = GO_BENCH_ALLOCS_RE.search(rest)
        if not (ns_m and b_m and a_m):
            continue
        entry = res[m.group(1)]
        entry["ns"].append(float(ns_m.group(1)))
        entry["B"].append(float(b_m.group(1)))
        entry["allocs"].append(float(a_m.group(1)))
        d_m = GO_BENCH_DIFFS_RE.search(rest)
        if d_m:
            entry["diffs"] = max(1, int(round(float(d_m.group(1)))))
    return dict(res)


def load_micro(results_dir):
    results_dir = Path(results_dir)
    return (
        load_go_bench(results_dir / "micro_textdiff.txt"),
        load_go_bench(results_dir / "micro_generic.txt"),
    )


def meta_table(meta):
    headers = ["Parameter", "Value"]
    sampling = (
        f"sample={meta.get('sample_commits', '—')}, "
        f"max_files={meta.get('max_files', '—')}/repo, "
        f"max_files_per_commit={meta.get('max_files_per_commit', '—')}, "
        f"seed={meta.get('seed', '—')}"
    )
    rows = [
        ("Timestamp (UTC)", meta.get("timestamp_utc", "—")),
        ("OS / Arch", meta.get("os_arch", "—")),
        ("CPU", meta.get("cpu_model", "—")),
        ("Go Toolchain", meta.get("go_version", "—")),
        ("Go 1.28+ SIMD Enabled", "Yes" if meta.get("simd_enabled") else "No"),
        ("C Compiler", meta.get("gcc_version", "—")),
        ("Rust Compiler", meta.get("rustc_version", "—")),
        ("znkr/diff Commit", meta.get("znkr_commit", "—")),
        ("Eval Sampling", sampling),
        ("Methodology", "output buffers reused across Go/Rust/C; native input types; unity C & fat-LTO Rust builds; per-variant warmed bursts in shuffled order"),
    ]
    return headers, rows, {0, 1}


def _trim_rank_vars(eval_data, keys):
    """Select one canonical variant per independent engine present on all keys."""
    records = eval_data.records
    canonical = [v for v in CANONICAL_TRIM_VARIANTS if all(v in records[k] for k in keys)]
    if len(canonical) >= 2:
        return canonical
    return [v for v in eval_data.variants if all(v in records[k] for k in keys)]


def _repo_commit_counts(eval_data):
    """Total sampled commits C_r per repo across eval_data.common_keys."""
    if eval_data._repo_commits is None:
        by_r = defaultdict(set)
        for k in eval_data.common_keys:
            by_r[k[0]].add(k[1])
        eval_data._repo_commits = {r: len(cs) for r, cs in by_r.items()}
    return eval_data._repo_commits


def _repo_file_counts(eval_data):
    """Total sampled files n_r per repo across eval_data.common_keys."""
    if eval_data._repo_files is None:
        counts = defaultdict(int)
        for k in eval_data.common_keys:
            counts[k[0]] += 1
        eval_data._repo_files = dict(counts)
    return eval_data._repo_files


def _stratified_commit_var(commit_vals_by_repo, repo_C):
    """Exact stratified commit-cluster variance across repos (including C_r - c_r
    zero-contribution commits for domain subsets).

    Returns (var_total, df).
    """
    var_tot = 0.0
    df = 0
    for repo, vals in commit_vals_by_repo.items():
        C_r = max(len(vals), repo_C.get(repo, len(vals)))
        c_r = len(vals)
        if C_r < 2 or c_r == 0:
            continue
        mu_d = sum(vals) / c_r
        ssd = sum((x - mu_d) ** 2 for x in vals)
        if c_r < C_r:
            ssd += c_r * (1.0 - c_r / C_r) * (mu_d ** 2)
        var_tot += (C_r / (C_r - 1)) * ssd
        df += C_r - 1
    return var_tot, df


def trimmed_partition(eval_data, quantile=TRIM_QUANTILE):
    """Split common_keys into (kept_keys, outlier_keys) using a symmetric
    p99.5 cutoff on the geometric-mean runtime across one canonical variant per
    independent engine (znkr, imara-hist, similar, xdiff-hist, go-internal, udiff).

    Weighting each independent engine equally avoids giving multi-mode engines
    extra pull into the trimmed tail, and yields one identical paired file set
    for every variant.
    """
    cached = eval_data._trimmed_cache.get(quantile)
    if cached is not None:
        return cached
    keys = eval_data.common_keys
    if not keys:
        res = ([], [])
    elif quantile >= 1.0 or len(keys) <= 2:
        res = (list(keys), [])
    else:
        records = eval_data.records
        rank_vars = _trim_rank_vars(eval_data, keys)
        scored = []
        for k in keys:
            vd = records[k]
            vs = rank_vars if rank_vars else list(vd.keys())
            score = sum(math.log(max(1, vd[v].duration_ns)) for v in vs) / len(vs)
            scored.append((score, k))
        scored.sort(key=lambda item: (item[0], item[1]))
        cut = max(1, min(len(scored), int(math.floor(quantile * len(scored) + 1e-12))))
        res = ([k for _, k in scored[:cut]], [k for _, k in scored[cut:]])
    eval_data._trimmed_cache[quantile] = res
    return res


def _split_trimmed(keys, kept, outliers, fallback_all=True):
    """Filter score-ordered (kept, outliers) to keys, preserving score order."""
    kset = set(keys)
    tkeys = [k for k in kept if k in kset]
    if tkeys or not fallback_all:
        return tkeys, [k for k in outliers if k in kset]
    return list(keys), []


_FILE_KEY_HEADERS = ["repo", "commit", "file"]
_FILE_META_HEADERS = ["repo", "commit", "file", "size", "trim_lines"]


def _file_key_cols(key):
    return [key[0], key[1][:10], key[2]]


def _file_row_prefix(eval_data, key):
    z = eval_data.records[key]["znkr"]
    return [
        key[0],
        key[1][:10],
        key[2],
        fmt_bytes((z.old_bytes + z.new_bytes) / 2),
        z.N + z.M,
    ]


def _variant_ms_cells(records, key, variants):
    vd = records[key]
    return [f"{vd[v].duration_ns / 1e6:.2f}" if v in vd else "—" for v in variants]


def _fmt_excess_pct(err_pct):
    mark = " *" if err_pct > 5.0 else ""
    return f"{err_pct:+.2f}%{mark}"


def _boundary_mean(records, kept_sorted, variant, n_band):
    """Estimate E[t_v | S = q_alpha] from the upper boundary band of kept_sorted."""
    if not kept_sorted or n_band <= 0:
        return 0.0
    band = [k for k in kept_sorted[-n_band:] if variant in records[k]]
    if not band:
        return 0.0
    return sum(records[k][variant].duration_ns for k in band) / len(band)


def total_time_ci(eval_data, variant, keys, trimmed_outliers=None):
    """Return total duration (ns) and stratified commit-cluster 95% CI.

    When trimmed_outliers is provided (for a p99.5-trimmed sum), adds the
    Winsorized influence-function boundary term (Huber/Stigler) so cutoff
    uncertainty is reflected in the SE.
    """
    records = eval_data.records
    vkeys = [k for k in keys if variant in records[k]]
    if not vkeys:
        return {"tot_ns": 0, "lo_ns": 0.0, "hi_ns": 0.0, "hw_pct": 0.0, "n_files": 0, "n_commits": 0}
    tot = sum(records[k][variant].duration_ns for k in vkeys)
    repo_C = _repo_commit_counts(eval_data)
    repo_N = _repo_file_counts(eval_data)
    n_commits = len({(k[0], k[1]) for k in vkeys})
    if tot <= 0:
        return {"tot_ns": 0, "lo_ns": 0.0, "hi_ns": 0.0, "hw_pct": 0.0, "n_files": len(vkeys), "n_commits": n_commits}

    outliers = [k for k in (trimmed_outliers or ()) if variant in records[k]]
    m_bound = _boundary_mean(records, vkeys, variant, max(5, len(outliers))) if outliers else 0.0

    # Check if each repo present has its full fixed file count (common_keys).
    present_counts = defaultdict(int)
    for k in vkeys:
        present_counts[k[0]] += 1
    for k in outliers:
        present_counts[k[0]] += 1
    is_full_suite = all(present_counts[r] == repo_N.get(r, -1) for r in present_counts)

    by_repo_vals = defaultdict(lambda: defaultdict(float))
    by_repo_cnt = defaultdict(lambda: defaultdict(int))
    repo_sum = defaultdict(float)
    for k in vkeys:
        dur = float(records[k][variant].duration_ns)
        by_repo_vals[k[0]][k[1]] += dur
        by_repo_cnt[k[0]][k[1]] += 1
        repo_sum[k[0]] += dur
    for k in outliers:
        by_repo_vals[k[0]][k[1]] += m_bound
        by_repo_cnt[k[0]][k[1]] += 1
        repo_sum[k[0]] += m_bound

    commit_vals_by_repo = {}
    for repo, cmap in by_repo_vals.items():
        if is_full_suite and repo_N.get(repo, 0) > 0:
            mean_per_file = repo_sum[repo] / repo_N[repo]
            commit_vals_by_repo[repo] = [
                val - mean_per_file * by_repo_cnt[repo][cid]
                for cid, val in cmap.items()
            ]
        else:
            commit_vals_by_repo[repo] = list(cmap.values())

    var_tot, df = _stratified_commit_var(commit_vals_by_repo, repo_C)
    se_log = math.sqrt(var_tot) / tot
    t_val = t_crit_95(df)
    lo = tot * math.exp(-t_val * se_log)
    hi = tot * math.exp(t_val * se_log)
    hw_pct = 100.0 * (hi - lo) / (2.0 * tot)
    return {
        "tot_ns": tot,
        "lo_ns": lo,
        "hi_ns": hi,
        "hw_pct": hw_pct,
        "n_files": len(vkeys),
        "n_commits": n_commits,
    }


def total_ratio_ci(eval_data, variant, keys, ref="znkr", trimmed_outliers=None):
    """Return TotalRatio (sum t_v / sum t_ref) and stratified commit-cluster 95% CI.

    Handles both full-suite and domain/subpopulation subsets (including zero-
    contribution commits), Student-t critical values, and optional Winsorized
    influence-function boundary terms when trimmed_outliers is provided.
    """
    records = eval_data.records
    vkeys = [k for k in keys if variant in records[k] and ref in records[k]]
    if not vkeys:
        return {
            "factor": 0.0,
            "lo": 0.0,
            "hi": 0.0,
            "hw_pct": 0.0,
            "tot_ns": 0,
            "ref_ns": 0,
            "n_files": 0,
            "n_commits": 0,
        }
    tot_v = sum(records[k][variant].duration_ns for k in vkeys)
    tot_r = sum(records[k][ref].duration_ns for k in vkeys)
    n_commits = len({(k[0], k[1]) for k in vkeys})
    if tot_r <= 0 or tot_v <= 0:
        return {
            "factor": 0.0,
            "lo": 0.0,
            "hi": 0.0,
            "hw_pct": 0.0,
            "tot_ns": tot_v,
            "ref_ns": tot_r,
            "n_files": len(vkeys),
            "n_commits": n_commits,
        }
    factor = tot_v / tot_r
    if variant == ref:
        return {
            "factor": 1.0,
            "lo": 1.0,
            "hi": 1.0,
            "hw_pct": 0.0,
            "tot_ns": tot_v,
            "ref_ns": tot_r,
            "n_files": len(vkeys),
            "n_commits": n_commits,
        }

    repo_C = _repo_commit_counts(eval_data)
    outliers = [k for k in (trimmed_outliers or ()) if variant in records[k] and ref in records[k]]
    mv_bound = _boundary_mean(records, vkeys, variant, max(5, len(outliers))) if outliers else 0.0
    mr_bound = _boundary_mean(records, vkeys, ref, max(5, len(outliers))) if outliers else 0.0

    by_repo = defaultdict(lambda: defaultdict(float))
    for k in vkeys:
        u = records[k][variant].duration_ns / tot_v - records[k][ref].duration_ns / tot_r
        by_repo[k[0]][k[1]] += u
    if outliers:
        u_bound = mv_bound / tot_v - mr_bound / tot_r
        for k in outliers:
            by_repo[k[0]][k[1]] += u_bound

    commit_vals_by_repo = {repo: list(cmap.values()) for repo, cmap in by_repo.items()}
    var_log, df = _stratified_commit_var(commit_vals_by_repo, repo_C)
    se = math.sqrt(var_log)
    t_val = t_crit_95(df)
    lo = factor * math.exp(-t_val * se)
    hi = factor * math.exp(t_val * se)
    hw_pct = 100.0 * (hi - lo) / (2.0 * factor)
    return {
        "factor": factor,
        "lo": lo,
        "hi": hi,
        "hw_pct": hw_pct,
        "tot_ns": tot_v,
        "ref_ns": tot_r,
        "n_files": len(vkeys),
        "n_commits": n_commits,
    }


def file_gm_ci(eval_data, variant, keys, ref="znkr"):
    """Return File GM (geometric mean of per-file ratios) and stratified
    commit-cluster 95% CI.

    On full-suite fixed-n_r calls, centers residuals at each repo's mean; on
    domain/subpopulation calls (random repo domain counts n_{r,D}), uses the
    combined ratio linearization centered at the global domain mean across all
    C_r sampled commits per repo.
    """
    records = eval_data.records
    vkeys = [k for k in keys if variant in records[k] and ref in records[k]]
    if not vkeys:
        return {"gm": 0.0, "lo": 0.0, "hi": 0.0, "hw_pct": 0.0, "n_files": 0, "n_commits": 0, "deff": 1.0}
    n = len(vkeys)
    by_repo = defaultdict(list)
    sum_lr = 0.0
    for k in vkeys:
        lr = math.log(max(1, records[k][variant].duration_ns) / max(1, records[k][ref].duration_ns))
        sum_lr += lr
        by_repo[k[0]].append((k[1], lr))
    m_global = sum_lr / n
    gm = math.exp(m_global)
    n_commits = sum(len({cid for cid, _ in pairs}) for pairs in by_repo.values())
    if variant == ref:
        return {"gm": 1.0, "lo": 1.0, "hi": 1.0, "hw_pct": 0.0, "n_files": n, "n_commits": n_commits, "deff": 1.0}

    repo_C = _repo_commit_counts(eval_data)
    repo_N = _repo_file_counts(eval_data)
    is_full_suite = all(len(pairs) == repo_N.get(repo, -1) for repo, pairs in by_repo.items())

    commit_vals_by_repo = {}
    var_file_sum = 0.0
    for repo, pairs in by_repo.items():
        nr = len(pairs)
        center = (sum(lr for _, lr in pairs) / nr) if is_full_suite else m_global
        cmap = defaultdict(float)
        for cid, lr in pairs:
            d = lr - center
            cmap[cid] += d
            var_file_sum += d * d
        commit_vals_by_repo[repo] = list(cmap.values())

    var_sum, df = _stratified_commit_var(commit_vals_by_repo, repo_C)
    se = math.sqrt(var_sum) / n
    t_val = t_crit_95(df)
    lo = gm * math.exp(-t_val * se)
    hi = gm * math.exp(t_val * se)
    hw_pct = 100.0 * (hi - lo) / (2.0 * gm)
    deff = (var_sum / var_file_sum) if var_file_sum > 0 else 1.0
    return {
        "gm": gm,
        "lo": lo,
        "hi": hi,
        "hw_pct": hw_pct,
        "n_files": n,
        "n_commits": n_commits,
        "deff": deff,
    }


def commit_deff(eval_data, variant="imara-hist"):
    """Compute empirical commit-clustering design effect (Var_commit / Var_file)
    for both File GM and p99.5-trimmed TotalRatio."""
    kept, outliers = trimmed_partition(eval_data)
    fgm = file_gm_ci(eval_data, variant, eval_data.common_keys)

    records = eval_data.records
    vkeys = [k for k in kept if variant in records[k] and "znkr" in records[k]]
    tot_v = sum(records[k][variant].duration_ns for k in vkeys)
    tot_r = sum(records[k]["znkr"].duration_ns for k in vkeys)
    if tot_v <= 0 or tot_r <= 0:
        return {"file_gm_deff": fgm["deff"], "p995_deff": 1.0}
    by_repo_file = defaultdict(list)
    by_repo_c = defaultdict(lambda: defaultdict(float))
    for k in vkeys:
        u = records[k][variant].duration_ns / tot_v - records[k]["znkr"].duration_ns / tot_r
        by_repo_file[k[0]].append(u)
        by_repo_c[k[0]][k[1]] += u
    var_f = 0.0
    for vals in by_repo_file.values():
        nf = len(vals)
        if nf < 2:
            continue
        mf = sum(vals) / nf
        var_f += (nf / (nf - 1)) * sum((x - mf) ** 2 for x in vals)
    var_c, _ = _stratified_commit_var({r: list(cm.values()) for r, cm in by_repo_c.items()}, _repo_commit_counts(eval_data))
    return {"file_gm_deff": fgm["deff"], "p995_deff": (var_c / var_f) if var_f > 0 else 1.0}


def repo_cluster_ci(eval_data, variant, ref="znkr", quantile=None, iters=4000, seed=42):
    """Out-of-sample repo-cluster BCa bootstrap 95% CIs for TotalRatio and File GM
    across eval_data.repos.

    When quantile is set (e.g., 0.995), the trimming cutoff is recomputed
    dynamically inside every bootstrap replicate and every jackknife draw so
    cutoff uncertainty is captured accurately. Also returns the empirical
    inter-repo p10..p90 prediction band for a single unseen repository.
    """
    records = eval_data.records
    keys = [k for k in eval_data.common_keys if variant in records[k] and ref in records[k]]
    if not keys:
        return None
    rank_vars = _trim_rank_vars(eval_data, keys) if (quantile is not None and quantile < 1.0) else []

    repo_entries = []
    for rname in eval_data.repos:
        rkeys = [k for k in keys if k[0] == rname]
        if not rkeys:
            continue
        rz = sum(records[k][ref].duration_ns for k in rkeys)
        rv = sum(records[k][variant].duration_ns for k in rkeys)
        if rz <= 0 or rv <= 0:
            continue
        s_lr = sum(
            math.log(max(1, records[k][variant].duration_ns) / max(1, records[k][ref].duration_ns))
            for k in rkeys
        )
        scored_desc = []
        if rank_vars:
            for k in rkeys:
                vd = records[k]
                sc = sum(math.log(max(1, vd[v].duration_ns)) for v in rank_vars) / len(rank_vars)
                scored_desc.append((sc, vd[ref].duration_ns, vd[variant].duration_ns))
            scored_desc.sort(key=lambda t: t[0], reverse=True)
        repo_entries.append({
            "repo": rname,
            "n": len(rkeys),
            "rz": rz,
            "rv": rv,
            "s_lr": s_lr,
            "fgm": math.exp(s_lr / len(rkeys)),
            "scored_desc": scored_desc,
        })

    n_repos = len(repo_entries)
    if n_repos < 2:
        return None

    def _eval_subset(indices):
        tot_n = 0
        sz = 0
        sv = 0
        sn_lr = 0
        s_lr = 0.0
        for i in indices:
            re_i = repo_entries[i]
            tot_n += re_i["n"]
            sz += re_i["rz"]
            sv += re_i["rv"]
            sn_lr += re_i["n"]
            s_lr += re_i["s_lr"]
        fgm = math.exp(s_lr / sn_lr)
        if quantile is not None and quantile < 1.0 and tot_n > 2:
            n_trim = tot_n - max(1, min(tot_n, int(math.floor(quantile * tot_n + 1e-12))))
            if n_trim > 0:
                # Top n_trim items from the resampled repos suffice; each repo
                # contributes at most n_trim items even if drawn repeatedly.
                cands = []
                for i in indices:
                    cands.extend(repo_entries[i]["scored_desc"][:n_trim])
                top_k = heapq.nlargest(n_trim, cands, key=lambda t: t[0])
                tz_drop = sum(t[1] for t in top_k)
                tv_drop = sum(t[2] for t in top_k)
                if sz > tz_drop and sv > tv_drop:
                    sz -= tz_drop
                    sv -= tv_drop
        return (sv / sz), fgm

    all_idx = list(range(n_repos))
    est_fac, est_fgm = _eval_subset(all_idx)

    # Leave-one-repo-out jackknife for BCa acceleration.
    jack_fac = []
    jack_fgm = []
    for drop in range(n_repos):
        sub_idx = [i for i in range(n_repos) if i != drop]
        jf, jg = _eval_subset(sub_idx)
        jack_fac.append(math.log(jf))
        jack_fgm.append(math.log(jg))

    # Common-random-number bootstrap over repos.
    rng = random.Random(seed)
    boot_fac_log = []
    boot_fgm_log = []
    for _ in range(iters):
        draw = [rng.randrange(n_repos) for _ in range(n_repos)]
        bf, bg = _eval_subset(draw)
        boot_fac_log.append(math.log(bf))
        boot_fgm_log.append(math.log(bg))
    boot_fac_log.sort()
    boot_fgm_log.sort()

    def _pack_bca(est, boot_log, jack_log):
        lo_l, hi_l = _bca_interval(math.log(est), boot_log, jack_log)
        lo, hi = math.exp(lo_l), math.exp(hi_l)
        hw = 100.0 * (hi - lo) / (2.0 * est) if est > 0 else 0.0
        return {"est": est, "lo": lo, "hi": hi, "hw_pct": hw}

    # Empirical inter-repo p10..p90 prediction band for a single unseen repo.
    if quantile is not None and quantile < 1.0:
        kept, _ = trimmed_partition(eval_data, quantile=quantile)
        kept_set = set(kept)
        repo_facs = []
        for re_i in repo_entries:
            rname = re_i["repo"]
            tkeys = [k for k in keys if k[0] == rname and k in kept_set]
            if tkeys:
                tz = sum(records[k][ref].duration_ns for k in tkeys)
                tv = sum(records[k][variant].duration_ns for k in tkeys)
                if tz > 0 and tv > 0:
                    repo_facs.append(tv / tz)
    else:
        repo_facs = [re_i["rv"] / re_i["rz"] for re_i in repo_entries]
    repo_fgms = [re_i["fgm"] for re_i in repo_entries]

    return {
        "n_repos": n_repos,
        "total_ratio": _pack_bca(est_fac, boot_fac_log, jack_fac),
        "file_gm": _pack_bca(est_fgm, boot_fgm_log, jack_fgm),
        "repo_fac_p10_p90": (percentile(repo_facs, 10), percentile(repo_facs, 90)) if repo_facs else (est_fac, est_fac),
        "repo_fgm_p10_p90": (percentile(repo_fgms, 10), percentile(repo_fgms, 90)) if repo_fgms else (est_fgm, est_fgm),
    }


def overall_plot_data(eval_data, quantile=TRIM_QUANTILE):
    """Structured overall measurements (p99.5-trimmed TotalRatio, File GM, and
    raw TotalRatio) with commit-cluster 95% CIs for plotting."""
    cached = eval_data._overall_cache.get(quantile)
    if cached is not None:
        return cached
    kept, outliers = trimmed_partition(eval_data, quantile=quantile)
    records = eval_data.records
    common_keys = eval_data.common_keys
    items = []
    for v in eval_data.variants:
        if not any(v in records[k] for k in common_keys):
            continue
        tr_trim = total_ratio_ci(eval_data, v, kept, trimmed_outliers=outliers)
        tr_raw = total_ratio_ci(eval_data, v, common_keys)
        fgm = file_gm_ci(eval_data, v, common_keys)
        tt_trim = total_time_ci(eval_data, v, kept, trimmed_outliers=outliers)
        out_ns = sum(records[k][v].duration_ns for k in outliers if v in records[k])
        items.append({
            "variant": v,
            "p995_factor": tr_trim["factor"],
            "p995_lo": tr_trim["lo"],
            "p995_hi": tr_trim["hi"],
            "p995_hw_pct": tr_trim["hw_pct"],
            "p995_tot_ns": tt_trim["tot_ns"],
            "p995_tot_lo_ns": tt_trim["lo_ns"],
            "p995_tot_hi_ns": tt_trim["hi_ns"],
            "file_gm": fgm["gm"],
            "file_gm_lo": fgm["lo"],
            "file_gm_hi": fgm["hi"],
            "file_gm_hw_pct": fgm["hw_pct"],
            "raw_factor": tr_raw["factor"],
            "raw_lo": tr_raw["lo"],
            "raw_hi": tr_raw["hi"],
            "raw_hw_pct": tr_raw["hw_pct"],
            "raw_tot_ns": tr_raw["tot_ns"],
            "outlier_tot_ns": out_ns,
            "n_trimmed": len(kept),
            "n_outliers": len(outliers),
        })
    res = (items, kept, outliers)
    eval_data._overall_cache[quantile] = res
    return res


def overall_summary(eval_data, quantile=TRIM_QUANTILE):
    records = eval_data.records
    common_keys = eval_data.common_keys
    items, _, _ = overall_plot_data(eval_data, quantile=quantile)

    headers = [
        "Variant",
        "p99.5 Total",
        "p99.5 Factor (95% CI)",
        "File GM (95% CI)",
        "Raw Factor",
        "p50",
        "p90",
        "p95",
        "p99",
        "p99.5",
        "p99.9",
        "max",
        "Excess Edits",
        "Non-Min %",
        ">5% Excess",
    ]
    rows = []
    for it in items:
        v = it["variant"]
        keys = [k for k in common_keys if v in records[k]]
        durs = [records[k][v].duration_ns for k in keys]

        min_keys = [k for k in keys if "znkr-minimal" in records[k]]
        if min_keys:
            tot_d = sum(records[k][v].D for k in min_keys)
            tot_opt = sum(records[k]["znkr-minimal"].D for k in min_keys)
            err_pct = 100.0 * (tot_d - tot_opt) / tot_opt if tot_opt > 0 else 0.0
            non_min_pct = 100.0 * sum(1 for k in min_keys if records[k][v].D > records[k]["znkr-minimal"].D) / len(min_keys)
            gt5 = sum(
                1
                for k in min_keys
                if (opt := records[k]["znkr-minimal"].D) > 0 and (records[k][v].D - opt) / opt > 0.05
            )
            err_cell = _fmt_excess_pct(err_pct)
            non_min_cell = f"{non_min_pct:.2f}%"
        else:
            err_cell = "—"
            non_min_cell = "—"
            gt5 = "—"

        if v == "znkr":
            p995_fac_cell = "1.00x"
            fgm_cell = "1.00x"
            raw_fac_cell = "1.00x"
        else:
            p995_fac_cell = f"{it['p995_factor']:.2f}x [{it['p995_lo']:.2f}x, {it['p995_hi']:.2f}x]"
            fgm_cell = f"{it['file_gm']:.2f}x [{it['file_gm_lo']:.2f}x, {it['file_gm_hi']:.2f}x]"
            raw_fac_cell = f"{it['raw_factor']:.2f}x"
        rows.append([
            v,
            fmt_ns(it["p995_tot_ns"]),
            p995_fac_cell,
            fgm_cell,
            raw_fac_cell,
            fmt_ns(percentile(durs, 50)),
            fmt_ns(percentile(durs, 90)),
            fmt_ns(percentile(durs, 95)),
            fmt_ns(percentile(durs, 99)),
            fmt_ns(percentile(durs, 99.5)),
            fmt_ns(percentile(durs, 99.9)),
            fmt_ns(max(durs)),
            err_cell,
            non_min_cell,
            gt5,
        ])
    return headers, rows, {0}


def uncertainty_summary(eval_data, iters=4000, seed=42, quantile=TRIM_QUANTILE):
    """Return commit-cluster (within-suite), BCa repo-cluster (out-of-sample
    suite mean), and empirical inter-repo p10..p90 (single unseen repo) ranges."""
    items, _, _ = overall_plot_data(eval_data, quantile=quantile)

    headers = [
        "Variant",
        "p99.5 Factor (Commit 95% CI)",
        "File GM (Commit 95% CI)",
        "Raw Factor (Commit 95% CI)",
        "p99.5 Repo 95% CI",
        "Inter-Repo p10–p90 (p99.5 / File GM)",
    ]
    rows = []
    for it in items:
        v = it["variant"]
        if v == "znkr":
            continue
        # Share common random numbers across all variants.
        rc_trim = repo_cluster_ci(eval_data, v, quantile=quantile, iters=iters, seed=seed)

        def _fmt_ci(est, lo, hi, hw):
            return f"{est:.2f}x [{lo:.2f}x, {hi:.2f}x] (±{hw:.1f}%)"

        if rc_trim:
            d = rc_trim["total_ratio"]
            rc_str = f"[{d['lo']:.2f}x, {d['hi']:.2f}x] (±{d['hw_pct']:.1f}%)"
            fp10, fp90 = rc_trim["repo_fac_p10_p90"]
            gp10, gp90 = rc_trim["repo_fgm_p10_p90"]
            pred_str = f"{fp10:.1f}–{fp90:.1f}x / {gp10:.1f}–{gp90:.1f}x"
        else:
            rc_str = "—"
            pred_str = "—"

        rows.append([
            v,
            _fmt_ci(it["p995_factor"], it["p995_lo"], it["p995_hi"], it["p995_hw_pct"]),
            _fmt_ci(it["file_gm"], it["file_gm_lo"], it["file_gm_hi"], it["file_gm_hw_pct"]),
            _fmt_ci(it["raw_factor"], it["raw_lo"], it["raw_hi"], it["raw_hw_pct"]),
            rc_str,
            pred_str,
        ])
    return headers, rows, {0}


def modified_only_summary(eval_data, quantile=TRIM_QUANTILE):
    """Compare all changes vs modified-only files (old_bytes > 0 and new_bytes > 0)."""
    records = eval_data.records
    common_keys = eval_data.common_keys
    mod_keys = [
        k for k in common_keys
        if records[k]["znkr"].old_bytes > 0 and records[k]["znkr"].new_bytes > 0
    ]
    n_add_del = len(common_keys) - len(mod_keys)
    kept_all, out_all = trimmed_partition(eval_data, quantile=quantile)
    mod_kept, mod_out = _split_trimmed(mod_keys, kept_all, out_all, fallback_all=False)

    headers = [
        "Variant",
        "All p99.5 Factor",
        "Modified-Only p99.5 Factor",
        "All File GM",
        "Modified-Only File GM",
    ]
    rows = []
    for v in eval_data.variants:
        if v == "znkr" or not any(v in records[k] for k in common_keys):
            continue
        ta = total_ratio_ci(eval_data, v, kept_all, trimmed_outliers=out_all)
        tm = total_ratio_ci(eval_data, v, mod_kept, trimmed_outliers=mod_out)
        fa = file_gm_ci(eval_data, v, common_keys)
        fm = file_gm_ci(eval_data, v, mod_keys)
        rows.append([
            v,
            f"{ta['factor']:.2f}x (±{ta['hw_pct']:.1f}%)",
            f"{tm['factor']:.2f}x (±{tm['hw_pct']:.1f}%)",
            f"{fa['gm']:.2f}x (±{fa['hw_pct']:.1f}%)",
            f"{fm['gm']:.2f}x (±{fm['hw_pct']:.1f}%)",
        ])
    return headers, rows, {0}, n_add_del


def per_change_summary(eval_data):
    """Per-change paired speedup distribution (t_other / t_znkr) across all eval diffs."""
    records = eval_data.records
    common_keys = eval_data.common_keys
    headers = ["Variant", "File GM (95% CI)", "Faster %", "Tied %", "Slower %", "p10", "p50", "p90", "Min", "Max"]
    rows = []
    for v in eval_data.variants:
        if v == "znkr":
            continue
        ratios = [
            max(1, records[k][v].duration_ns) / max(1, records[k]["znkr"].duration_ns)
            for k in common_keys
            if v in records[k]
        ]
        if not ratios:
            continue
        fgm = file_gm_ci(eval_data, v, common_keys)
        n = len(ratios)
        faster_pct = 100.0 * sum(1 for r in ratios if r > 1.0) / n
        tied_pct = 100.0 * sum(1 for r in ratios if r == 1.0) / n
        slower_pct = 100.0 * sum(1 for r in ratios if r < 1.0) / n
        rows.append([
            v,
            f"{fgm['gm']:.2f}x (±{fgm['hw_pct']:.1f}%)",
            f"{faster_pct:.1f}%",
            f"{tied_pct:.1f}%",
            f"{slower_pct:.1f}%",
            f"{percentile(ratios, 10):.2f}x",
            f"{percentile(ratios, 50):.2f}x",
            f"{percentile(ratios, 90):.2f}x",
            f"{min(ratios):.2f}x",
            f"{max(ratios):.2f}x",
        ])
    return headers, rows, {0}


def worst_losses_table(eval_data, ref_var="imara-hist", min_znkr_us=50.0, top_n=10):
    """List up to top_n slowest non-trivial diffs (znkr >= min_znkr_us) where
    znkr is slower than ref_var (t_ref / t_znkr < 1.0), ordered by worst ratio."""
    records = eval_data.records
    min_ns = int(min_znkr_us * 1e3)
    losses = []
    for k in eval_data.common_keys:
        vd = records[k]
        if ref_var not in vd:
            continue
        tz = vd["znkr"].duration_ns
        tr = vd[ref_var].duration_ns
        if tz >= min_ns and tr < tz:
            losses.append((tr / max(1, tz), k))
    losses.sort(key=lambda item: item[0])
    headers = [*_FILE_META_HEADERS, "P_min", "D_min", "znkr (ms)", f"{ref_var} (ms)", "ratio"]
    rows = []
    for ratio, k in losses[:top_n]:
        z = records[k]["znkr"]
        r = records[k][ref_var]
        p_min = eval_data.p_min(k)
        d_min = eval_data.d_min(k)
        rows.append([
            *_file_row_prefix(eval_data, k),
            p_min if p_min is not None else "—",
            d_min if d_min is not None else "—",
            f"{z.duration_ns / 1e6:.2f}",
            f"{r.duration_ns / 1e6:.2f}",
            f"{ratio:.2f}x",
        ])
    return headers, rows, {0, 1, 2}, len(losses)


def repo_summary(eval_data, repos_meta, quantile=TRIM_QUANTILE):
    records = eval_data.records
    kept, outliers = trimmed_partition(eval_data, quantile=quantile)
    kept_by_repo = defaultdict(list)
    for k in kept:
        kept_by_repo[k[0]].append(k)
    out_by_repo = defaultdict(list)
    for k in outliers:
        out_by_repo[k[0]].append(k)
    meta_by_name = {r["name"]: r for r in repos_meta}
    compare_vars = [v for v in REPO_COMPARE_VARS if v in eval_data.variants]
    headers = ["Repo", "Language", "Files", "Commits", "Outliers", "Med Lines", "Med Size", "Med D"] + compare_vars
    rows = []
    plot_records = []

    for rname in eval_data.repos:
        rkeys = [k for k in eval_data.common_keys if k[0] == rname]
        if not rkeys:
            continue
        tkeys = kept_by_repo[rname]
        okeys = out_by_repo[rname]
        if not tkeys:
            tkeys = rkeys
            okeys = []
        n_commits = len({k[1] for k in rkeys})
        n_outliers = len(okeys)
        med_lines = int(percentile([max(records[k]["znkr"].old_lines, records[k]["znkr"].new_lines) for k in rkeys], 50))
        med_bytes = int(percentile([(records[k]["znkr"].old_bytes + records[k]["znkr"].new_bytes) / 2 for k in rkeys], 50))
        min_ds = [records[k]["znkr-minimal"].D for k in rkeys if "znkr-minimal" in records[k]]
        med_d = int(percentile(min_ds, 50)) if min_ds else "—"

        row = [
            rname,
            meta_by_name.get(rname, {}).get("language", ""),
            len(rkeys),
            n_commits,
            n_outliers,
            med_lines,
            fmt_bytes(med_bytes),
            med_d,
        ]
        for v in compare_vars:
            vkeys_all = [k for k in rkeys if v in records[k]]
            if not vkeys_all:
                row.append("—")
                continue
            tr_trim = total_ratio_ci(eval_data, v, tkeys, trimmed_outliers=okeys)
            tr_raw = total_ratio_ci(eval_data, v, rkeys)
            fgm = file_gm_ci(eval_data, v, rkeys)
            if v == "znkr":
                row.append(fmt_ns(tr_trim["tot_ns"]))
            else:
                row.append(f"{tr_trim['factor']:.1f}x / {fgm['gm']:.1f}x")
            plot_records.append({
                "repo": rname,
                "variant": v,
                "factor": tr_trim["factor"],
                "factor_lo": tr_trim["lo"],
                "factor_hi": tr_trim["hi"],
                "factor_hw_pct": tr_trim["hw_pct"],
                "raw_factor": tr_raw["factor"],
                "file_gm": fgm["gm"],
                "file_gm_lo": fgm["lo"],
                "file_gm_hi": fgm["hi"],
                "file_gm_hw_pct": fgm["hw_pct"],
                "total_ms": tr_trim["tot_ns"] / 1e6,
                "raw_total_ms": tr_raw["tot_ns"] / 1e6,
                "n_outliers": n_outliers,
            })
        rows.append(row)

    return headers, rows, {0, 1}, plot_records


def change_ratio_summary(eval_data, quantile=TRIM_QUANTILE):
    """Per trimmed change-ratio bucket metrics using p99.5-trimmed TotalRatio
    and File GM with exact domain commit-cluster 95% CIs.

    Separates pure additions/deletions (when present) from modified-file span
    buckets so 60–100% reflects genuine dense rewrites.
    """
    records = eval_data.records
    kept, outliers = trimmed_partition(eval_data, quantile=quantile)
    svars = [v for v in eval_data.scale_variants() if v != "znkr"]

    pure_keys = [
        k for k in eval_data.common_keys
        if records[k]["znkr"].old_bytes == 0 or records[k]["znkr"].new_bytes == 0
    ]
    mod_keys = [
        k for k in eval_data.common_keys
        if records[k]["znkr"].old_bytes > 0 and records[k]["znkr"].new_bytes > 0
    ]

    groups = []
    if len(pure_keys) >= 5:
        groups.append(("Pure Add/Del", pure_keys))
    ratio_bins = [
        ("< 1%", 0.0, 0.01),
        ("1–5%", 0.01, 0.05),
        ("5–20%", 0.05, 0.20),
        ("20–60%", 0.20, 0.60),
        ("60–100%", 0.60, 1.01),
    ]
    for label, lo, hi in ratio_bins:
        bkeys = []
        for k in mod_keys:
            r = records[k]["znkr"]
            tot_lines = r.old_lines + r.new_lines
            cr = min(1.0, max(0.0, (r.N + r.M) / tot_lines)) if tot_lines > 0 else 1.0
            if lo <= cr < hi:
                bkeys.append(k)
        if len(bkeys) >= 5:
            groups.append((label, bkeys))

    buckets = []
    for label, bkeys in groups:
        tkeys, okeys = _split_trimmed(bkeys, kept, outliers)
        metrics = {}
        for v in svars:
            tr_trim = total_ratio_ci(eval_data, v, tkeys, trimmed_outliers=okeys)
            tr_raw = total_ratio_ci(eval_data, v, bkeys)
            fgm = file_gm_ci(eval_data, v, bkeys)
            metrics[v] = {
                "p995_factor": tr_trim["factor"],
                "p995_lo": tr_trim["lo"],
                "p995_hi": tr_trim["hi"],
                "p995_hw_pct": tr_trim["hw_pct"],
                "raw_factor": tr_raw["factor"],
                "file_gm": fgm["gm"],
                "file_gm_lo": fgm["lo"],
                "file_gm_hi": fgm["hi"],
                "file_gm_hw_pct": fgm["hw_pct"],
            }
        buckets.append({
            "label": label,
            "n_files": len(bkeys),
            "n_trimmed": len(tkeys),
            "n_outliers": len(bkeys) - len(tkeys),
            "metrics": metrics,
        })
    return buckets


def wu_p_summary(eval_data, quantile=TRIM_QUANTILE):
    records = eval_data.records
    kept, outliers = trimmed_partition(eval_data, quantile=quantile)
    min_keys = [k for k in eval_data.common_keys if "znkr-minimal" in records[k]]
    n_files = len(min_keys)
    svars = eval_data.scale_variants()
    headers = ["Wu P Bucket", "Files", "Share"] + svars
    rows = []
    if not min_keys:
        return headers, rows, {0}
    for pname, lo, hi in WU_P_BUCKETS:
        bkeys = [k for k in min_keys if lo <= eval_data.p_min(k) <= hi]
        if not bkeys:
            continue
        tkeys, _ = _split_trimmed(bkeys, kept, outliers)
        row = [pname, len(bkeys), f"{100.0 * len(bkeys) / n_files:.1f}%"]
        for v in svars:
            vkeys = [k for k in tkeys if v in records[k]]
            if not vkeys:
                row.append("—")
                continue
            vt = sum(records[k][v].duration_ns for k in vkeys)
            vz = sum(records[k]["znkr"].duration_ns for k in vkeys)
            row.append(f"{fmt_ns(vt)} ({vt / vz:.2f}x)" if vz > 0 else "—")
        rows.append(row)
    return headers, rows, {0}


def size_bucket_summary(eval_data, quantile=TRIM_QUANTILE):
    records = eval_data.records
    kept, outliers = trimmed_partition(eval_data, quantile=quantile)
    svars = eval_data.scale_variants()
    headers = ["Trimmed N+M", "Files (p99.5 / all)"] + [f"{v} (p99.5 time / factor / excess%)" for v in svars]
    rows = []
    for bname, lo, hi in SIZE_BUCKETS:
        bkeys = [k for k in eval_data.common_keys if lo <= (records[k]["znkr"].N + records[k]["znkr"].M) <= hi]
        if not bkeys:
            continue
        tkeys, _ = _split_trimmed(bkeys, kept, outliers)
        row = [bname, f"{len(tkeys)} / {len(bkeys)}"]
        for v in svars:
            vkeys_all = [k for k in bkeys if v in records[k]]
            vkeys_t = [k for k in tkeys if v in records[k]]
            if not vkeys_all or not vkeys_t:
                row.append("—")
                continue
            vt = sum(records[k][v].duration_ns for k in vkeys_t)
            vz = sum(records[k]["znkr"].duration_ns for k in vkeys_t)
            fac = vt / vz if vz > 0 else 0.0
            # Excess edits are always computed over 100% of files (never trimmed).
            min_keys = [k for k in vkeys_all if "znkr-minimal" in records[k]]
            if min_keys:
                vd = sum(records[k][v].D for k in min_keys)
                vopt = sum(records[k]["znkr-minimal"].D for k in min_keys)
                ep = 100.0 * (vd - vopt) / vopt if vopt > 0 else 0.0
                ep_str = _fmt_excess_pct(ep)
            else:
                ep_str = "—"
            row.append(f"{fmt_ns(vt)} / {fac:.2f}x / {ep_str}")
        rows.append(row)
    return headers, rows, {0}


def outlier_summary(eval_data, top_n=10, quantile=TRIM_QUANTILE):
    """Summarize the top (1 - quantile) extreme diffs excluded from p99.5-trimmed totals."""
    records = eval_data.records
    kept, outliers = trimmed_partition(eval_data, quantile=quantile)
    svars = eval_data.scale_variants()

    share_headers = ["Variant", "p99.5 Total", "Outlier Tail", "Tail Share", "Tail Factor"]
    share_rows = []
    z_out = sum(records[k]["znkr"].duration_ns for k in outliers) if outliers else 0
    for v in eval_data.variants:
        if not any(v in records[k] for k in eval_data.common_keys):
            continue
        v_kept = sum(records[k][v].duration_ns for k in kept if v in records[k])
        v_out = sum(records[k][v].duration_ns for k in outliers if v in records[k])
        v_raw = v_kept + v_out
        pct = 100.0 * v_out / v_raw if v_raw > 0 else 0.0
        tfac = f"{v_out / z_out:.2f}x" if z_out > 0 else "—"
        share_rows.append([v, fmt_ns(v_kept), fmt_ns(v_out), f"{pct:.1f}%", tfac])

    top_headers = [*_FILE_META_HEADERS, "D_min"] + [f"{v} (ms)" for v in svars]
    top_rows = []
    for k in reversed(outliers[-top_n:]):
        d_min = eval_data.d_min(k)
        top_rows.append([
            *_file_row_prefix(eval_data, k),
            d_min if d_min is not None else "—",
            *_variant_ms_cells(records, k, svars),
        ])

    return (
        (share_headers, share_rows, {0}),
        (top_headers, top_rows, {0, 1, 2}),
        len(outliers),
    )


def excess_edits_summary(eval_data):
    """Per-file excess-edit bounds across heuristic variants (untrimmed)."""
    records = eval_data.records
    common_keys = eval_data.common_keys
    headers = [
        "Variant",
        "Minimal",
        "<1% Excess",
        "<5% Excess",
        "<10% Excess",
        "Files >5%",
        "p99 Excess",
        "Max Excess",
    ]
    rows = []
    for v in CANONICAL_TRIM_VARIANTS:
        if v not in eval_data.variants:
            continue
        vkeys = [k for k in common_keys if v in records[k] and "znkr-minimal" in records[k]]
        if not vkeys:
            continue
        n = len(vkeys)
        errs = []
        exact = 0
        for k in vkeys:
            d = records[k][v].D
            d_min = records[k]["znkr-minimal"].D
            if d == d_min:
                exact += 1
            errs.append(100.0 * (d - d_min) / d_min if d_min > 0 else 0.0)
        lt1 = sum(1 for e in errs if e < 1.0)
        lt5 = sum(1 for e in errs if e < 5.0)
        lt10 = sum(1 for e in errs if e < 10.0)
        gt5 = sum(1 for e in errs if e > 5.0)
        rows.append([
            v,
            f"{100.0 * exact / n:.2f}%",
            f"{100.0 * lt1 / n:.2f}%",
            f"{100.0 * lt5 / n:.2f}%",
            f"{100.0 * lt10 / n:.2f}%",
            gt5,
            f"{percentile(errs, 99):.2f}%",
            f"{max(errs):.1f}%",
        ])
    return headers, rows, {0}


def tail_audit(eval_data, top_n=10):
    records = eval_data.records
    common_keys = eval_data.common_keys
    svars = eval_data.scale_variants()

    def excess_pct(key, variant):
        d_min = eval_data.d_min(key)
        if d_min is None:
            return None
        return 100.0 * (records[key][variant].D - d_min) / d_min if d_min > 0 else 0.0

    # Top slowest diffs for znkr
    slow_keys = sorted(common_keys, key=lambda k: records[k]["znkr"].duration_ns, reverse=True)[:top_n]
    slow_headers = [*_FILE_META_HEADERS, "P_min", "D_min"] + [f"{v} (ms)" for v in svars] + ["excess%"]
    slow_rows = []
    for k in slow_keys:
        p_min = eval_data.p_min(k)
        d_min = eval_data.d_min(k)
        ep = excess_pct(k, "znkr")
        slow_rows.append([
            *_file_row_prefix(eval_data, k),
            p_min if p_min is not None else "—",
            d_min if d_min is not None else "—",
            *_variant_ms_cells(records, k, svars),
            f"{ep:.1f}" if ep is not None else "—",
        ])

    # All files with >5% excess edits for znkr
    bloat_keys = sorted(
        (k for k in common_keys if (ep := excess_pct(k, "znkr")) is not None and ep > 5.0),
        key=lambda k: excess_pct(k, "znkr"),
        reverse=True,
    )
    bloat_headers = [*_FILE_META_HEADERS, "D", "D_min", "znkr (ms)", "excess%"]
    bloat_rows = []
    for k in bloat_keys:
        z = records[k]["znkr"]
        bloat_rows.append([
            *_file_row_prefix(eval_data, k),
            z.D,
            eval_data.d_min(k),
            f"{z.duration_ns / 1e6:.2f}",
            f"{excess_pct(k, 'znkr'):.1f}",
        ])

    err_tbl = excess_edits_summary(eval_data)

    return (
        (slow_headers, slow_rows, {0, 1, 2}),
        (bloat_headers, bloat_rows, {0, 1, 2}),
        err_tbl,
    )


def corpus_eval_summary(corpus_eval):
    bucket_names = [b[0] for b in CORPUS_BYTE_BUCKETS]
    headers = ["Variant", "Lang", "All 10k", "File GM"] + bucket_names + ["Excess Edits", ">5% Excess"]
    rows = []
    plot_data = {"buckets": []}
    if not corpus_eval.entry_ids:
        return headers, rows, {0, 1}, plot_data

    records = corpus_eval.records
    total_entries = len(corpus_eval.entry_ids)

    eids_by_bucket = {bname: [] for bname in bucket_names}
    files_by_bucket = {bname: 0 for bname in bucket_names}
    for eid in corpus_eval.entry_ids:
        if not records[eid]:
            continue
        sample_row = next(iter(records[eid].values()))
        sz = sample_row.old_bytes + sample_row.new_bytes
        for bname, lo, hi in CORPUS_BYTE_BUCKETS:
            if lo <= sz <= hi:
                eids_by_bucket[bname].append(eid)
                files_by_bucket[bname] += sample_row.reps
                break

    def subset_metrics(variant, eids):
        tot_ns = sum(records[eid][variant].reps * records[eid][variant].duration_ns for eid in eids)
        shared_ns = sum(records[eid][variant].reps * records[eid][variant].duration_ns for eid in eids if "znkr" in records[eid])
        ref_ns = sum(records[eid][variant].reps * records[eid]["znkr"].duration_ns for eid in eids if "znkr" in records[eid])
        factor = shared_ns / ref_ns if ref_ns > 0 else 0.0
        w_sum = 0
        w_log = 0.0
        for eid in eids:
            if "znkr" in records[eid]:
                reps = records[eid][variant].reps
                w_sum += reps
                w_log += reps * math.log(max(1, records[eid][variant].duration_ns) / max(1, records[eid]["znkr"].duration_ns))
        file_gm = math.exp(w_log / w_sum) if w_sum > 0 else 0.0
        tot_d = sum(records[eid][variant].reps * records[eid][variant].D for eid in eids)
        tot_opt = sum(records[eid][variant].reps * records[eid][variant].D_min for eid in eids)
        err_pct = 100.0 * (tot_d - tot_opt) / tot_opt if tot_opt > 0 else 0.0
        gt5 = sum(
            records[eid][variant].reps
            for eid in eids
            if records[eid][variant].D_min > 0 and (records[eid][variant].D - records[eid][variant].D_min) / records[eid][variant].D_min > 0.05
        )
        return tot_ns, factor, file_gm, err_pct, gt5

    computed = []
    for v in corpus_eval.variants:
        eids = [eid for eid in corpus_eval.entry_ids if v in records[eid]]
        if not eids:
            continue
        full_corpus = len(eids) == total_entries
        all_tot_ns, all_factor, all_fgm, err_pct, gt5 = subset_metrics(v, eids)
        if not full_corpus:
            all_tot_ns, all_factor, all_fgm = None, None, None

        bucket_metrics = {}
        for bname in bucket_names:
            beids = eids_by_bucket[bname]
            if beids and all(v in records[eid] for eid in beids):
                btot, bfac, bfgm, berr, bgt5 = subset_metrics(v, beids)
                bucket_metrics[bname] = {
                    "total_ns": btot,
                    "factor": bfac,
                    "file_gm": bfgm,
                    "err_pct": berr,
                    "gt5_files": bgt5,
                }
            else:
                bucket_metrics[bname] = None

        small_fac = (
            bucket_metrics["16-64 KiB"]["factor"]
            if bucket_metrics.get("16-64 KiB")
            else (bucket_metrics["<=16 KiB"]["factor"] if bucket_metrics.get("<=16 KiB") else float("inf"))
        )
        computed.append({
            "variant": v,
            "lang": variant_language(v),
            "full_corpus": full_corpus,
            "all_total_ns": all_tot_ns,
            "all_factor": all_factor,
            "all_file_gm": all_fgm,
            "buckets": bucket_metrics,
            "err_pct": err_pct,
            "gt5_files": gt5,
            "sort_key": (not full_corpus, v != "znkr", all_factor if all_factor is not None else small_fac, v),
        })

    computed.sort(key=lambda r: r["sort_key"])
    for r in computed:
        all_cell = f"{fmt_ns(r['all_total_ns'])} ({r['all_factor']:.2f}x)" if r["full_corpus"] else "—"
        fgm_cell = f"{r['all_file_gm']:.2f}x" if r["full_corpus"] else "—"
        bcells = []
        for bname in bucket_names:
            bm = r["buckets"][bname]
            if bm is None:
                bcells.append("—")
            else:
                bcells.append(f"{bm['factor']:.2f}x")
        rows.append([
            r["variant"],
            r["lang"],
            all_cell,
            fgm_cell,
            *bcells,
            _fmt_excess_pct(r["err_pct"]),
            f"{r['gt5_files']:,}",
        ])

    for bname in bucket_names:
        entries = []
        skipped = []
        for r in computed:
            bm = r["buckets"][bname]
            if bm is None:
                skipped.append({
                    "variant": r["variant"],
                    "lang": r["lang"],
                    "skipped": True,
                    "skip_reason": "skipped (>64 KiB cap)",
                })
                continue
            entries.append({
                "variant": r["variant"],
                "lang": r["lang"],
                "factor": bm["factor"],
                "file_gm": bm["file_gm"],
                "total_ns": bm["total_ns"],
                "err_pct": bm["err_pct"],
                "skipped": False,
            })
        entries.sort(key=lambda x: (x["variant"] != "znkr", x["factor"], x["variant"]))
        skipped.sort(key=lambda x: x["variant"])
        entries.extend(skipped)
        if entries:
            plot_data["buckets"].append({
                "name": bname,
                "files": files_by_bucket[bname],
                "entries": entries,
            })

    return headers, rows, {0, 1}, plot_data


def micro_summary(micro_td, micro_gen):
    td_headers = ["Benchmark", "Mode", "Time / diff", "Bytes / diff", "Allocs / diff"]
    td_rows = []
    for name, d in micro_td.items():
        divisor = d["diffs"] if d.get("diffs") else 1
        med_ns = statistics.median(d["ns"])
        med_b = statistics.median(d["B"])
        med_a = statistics.median(d["allocs"])
        mode = "parallel" if "parallel" in name.lower() else "sequential"
        td_rows.append([
            name.removeprefix("Benchmark"),
            mode,
            fmt_ns(med_ns / divisor),
            fmt_bytes(med_b / divisor),
            f"{med_a / divisor:.1f}",
        ])

    inputs = [k.split("/", 1)[1] for k in micro_gen if k.startswith("BenchmarkGeneric/")]
    bucket_names = {b[0] for b in SIZE_BUCKETS}
    plot_inputs = [inp for inp in inputs if inp in bucket_names] or inputs
    gen_headers = ["Bucket (N + M)", "Hunks (comparable)", "HunksHash", "HunksFunc (no hash/anchor)"]
    gen_rows = []
    h_us, hh_us, hf_us = [], [], []
    for inp in inputs:
        d_h = micro_gen.get(f"BenchmarkGeneric/{inp}")
        d_hh = micro_gen.get(f"BenchmarkGenericHash/{inp}")
        d_hf = micro_gen.get(f"BenchmarkGenericFunc/{inp}")
        div_h = d_h["diffs"] if (d_h and d_h.get("diffs")) else 1
        div_hh = d_hh["diffs"] if (d_hh and d_hh.get("diffs")) else 1
        div_hf = d_hf["diffs"] if (d_hf and d_hf.get("diffs")) else 1
        t_h = statistics.median(d_h["ns"]) / div_h if d_h else float("nan")
        t_hh = statistics.median(d_hh["ns"]) / div_hh if d_hh else float("nan")
        t_hf = statistics.median(d_hf["ns"]) / div_hf if d_hf else float("nan")
        if inp in plot_inputs:
            h_us.append(t_h / 1e3)
            hh_us.append(t_hh / 1e3)
            hf_us.append(t_hf / 1e3)
        gen_rows.append([
            inp,
            f"{fmt_ns(t_h)}/diff ({statistics.median(d_h['allocs']) / div_h:.1f} allocs/diff)" if d_h else "—",
            f"{fmt_ns(t_hh)}/diff ({t_hh / t_h:.2f}x)" if d_hh and d_h and t_h > 0 else "—",
            f"{fmt_ns(t_hf)}/diff ({t_hf / t_h:.1f}x)" if d_hf and d_h and t_h > 0 else "—",
        ])

    return (
        (td_headers, td_rows, {0, 1}),
        (gen_headers, gen_rows, {0}),
        {"inputs": plot_inputs, "h_us": h_us, "hh_us": hh_us, "hf_us": hf_us},
    )


def print_diff_report(base_dir, cand_dir, repos_json, variant="znkr", quantile=TRIM_QUANTILE):
    """Paired A/B regression report comparing cand vs base on identical eval diffs.

    Computes paired cand/base File GM, frozen-baseline p99.5 TotalRatio, explicit
    Tail-50 ratio (preventing tail regressions from hiding behind trimming),
    percentile shifts, and top regressed files.
    """
    repos_meta = load_repos(repos_json)
    base_data = load_eval(base_dir, repos_meta)
    cand_data = load_eval(cand_dir, repos_meta)

    shared_keys = [
        k for k in base_data.records
        if k in cand_data.records and variant in base_data.records[k] and variant in cand_data.records[k]
    ]
    if not shared_keys:
        print(f"No shared {variant!r} diffs found between {base_dir} and {cand_dir}.")
        return

    # Construct a synthetic paired EvalData with variants "base" and "cand".
    paired_records = {}
    paired_repos = []
    seen_repos = set()
    for k in shared_keys:
        if k[0] not in seen_repos:
            seen_repos.add(k[0])
            paired_repos.append(k[0])
        paired_records[k] = {
            "base": base_data.records[k][variant],
            "cand": cand_data.records[k][variant],
        }
    paired = EvalData(
        records=paired_records,
        variants=["base", "cand"],
        repos=paired_repos,
        common_keys=shared_keys,
    )

    # Freeze the baseline p99.5 partition so regressions cannot escape into the tail.
    base_for_trim = EvalData(
        records=base_data.records,
        variants=base_data.variants,
        repos=paired_repos,
        common_keys=shared_keys,
    )
    kept, outliers = trimmed_partition(base_for_trim, quantile=quantile)

    fgm = file_gm_ci(paired, "cand", shared_keys, ref="base")
    tr_p995 = total_ratio_ci(paired, "cand", kept, ref="base", trimmed_outliers=outliers)
    tr_raw = total_ratio_ci(paired, "cand", shared_keys, ref="base")
    tr_tail = total_ratio_ci(paired, "cand", outliers, ref="base") if outliers else None

    b_durs = [paired_records[k]["base"].duration_ns for k in shared_keys]
    c_durs = [paired_records[k]["cand"].duration_ns for k in shared_keys]

    def _pct_delta(ratio):
        return f"{(ratio - 1.0) * 100.0:+.2f}%"

    print(f"# Paired A/B Comparison (`{variant}`: cand / base across {len(shared_keys):,} shared diffs in {len(paired_repos)} repos)\n")
    print("Values < 1.00x (negative %) mean `cand` is faster than `base`.\n")

    sum_headers = ["Metric", "Base", "Cand", "Ratio (cand/base)", "Delta", "Commit-Cluster 95% CI"]
    sum_rows = [
        [
            "File GM (all diffs)",
            "—",
            "—",
            f"{fgm['gm']:.4f}x",
            _pct_delta(fgm["gm"]),
            f"[{fgm['lo']:.4f}x, {fgm['hi']:.4f}x] (±{fgm['hw_pct']:.2f}%)",
        ],
        [
            f"p99.5 Total (frozen {len(kept):,} diffs)",
            fmt_ns(tr_p995["ref_ns"]),
            fmt_ns(tr_p995["tot_ns"]),
            f"{tr_p995['factor']:.4f}x",
            _pct_delta(tr_p995["factor"]),
            f"[{tr_p995['lo']:.4f}x, {tr_p995['hi']:.4f}x] (±{tr_p995['hw_pct']:.2f}%)",
        ],
        [
            f"Outlier Tail ({len(outliers):,} diffs)",
            fmt_ns(tr_tail["ref_ns"]) if tr_tail else "—",
            fmt_ns(tr_tail["tot_ns"]) if tr_tail else "—",
            f"{tr_tail['factor']:.4f}x" if tr_tail else "—",
            _pct_delta(tr_tail["factor"]) if tr_tail else "—",
            f"[{tr_tail['lo']:.4f}x, {tr_tail['hi']:.4f}x]" if tr_tail else "—",
        ],
        [
            "Raw Total (100% diffs)",
            fmt_ns(tr_raw["ref_ns"]),
            fmt_ns(tr_raw["tot_ns"]),
            f"{tr_raw['factor']:.4f}x",
            _pct_delta(tr_raw["factor"]),
            f"[{tr_raw['lo']:.4f}x, {tr_raw['hi']:.4f}x] (±{tr_raw['hw_pct']:.2f}%)",
        ],
    ]
    for q in (50, 95, 99):
        bq, cq = percentile(b_durs, q), percentile(c_durs, q)
        rq = cq / bq if bq > 0 else 1.0
        sum_rows.append([f"p{q}", fmt_ns(bq), fmt_ns(cq), f"{rq:.3f}x", _pct_delta(rq), "—"])
    bm, cm = max(b_durs), max(c_durs)
    rm = cm / bm if bm > 0 else 1.0
    sum_rows.append(["max", fmt_ns(bm), fmt_ns(cm), f"{rm:.3f}x", _pct_delta(rm), "—"])

    base_tot_d = sum(paired_records[k]["base"].D for k in shared_keys)
    cand_tot_d = sum(paired_records[k]["cand"].D for k in shared_keys)
    d_ratio = cand_tot_d / base_tot_d if base_tot_d > 0 else 1.0
    d_worse = [k for k in shared_keys if paired_records[k]["cand"].D > paired_records[k]["base"].D]
    d_better = [k for k in shared_keys if paired_records[k]["cand"].D < paired_records[k]["base"].D]
    sum_rows.append([
        "Total Edits (D)",
        f"{base_tot_d:,}",
        f"{cand_tot_d:,}",
        f"{d_ratio:.4f}x",
        _pct_delta(d_ratio),
        f"{len(d_worse)} worse / {len(d_better)} better",
    ])
    print(md_table(sum_headers, sum_rows))

    if d_worse:
        d_worse_sorted = sorted(
            d_worse,
            key=lambda k: paired_records[k]["cand"].D - paired_records[k]["base"].D,
            reverse=True,
        )[:10]
        d_headers = [*_FILE_KEY_HEADERS, "base D", "cand D", "delta", "ratio"]
        d_rows = []
        for k in d_worse_sorted:
            db = paired_records[k]["base"].D
            dc = paired_records[k]["cand"].D
            d_rows.append([
                *_file_key_cols(k), db, dc,
                f"+{dc - db}", f"{dc / max(1, db):.2f}x",
            ])
        print("\n## Edit-Count Regressions (`cand D > base D`)\n")
        print(md_table(d_headers, d_rows, {0, 1, 2}))

    def _regression_rows(keys):
        rows = []
        for k in keys:
            tb = paired_records[k]["base"].duration_ns
            tc = paired_records[k]["cand"].duration_ns
            if tc <= tb:
                break
            rows.append([
                *_file_key_cols(k), fmt_ns(tb), fmt_ns(tc),
                f"+{fmt_ns(tc - tb)}", f"{tc / max(1, tb):.2f}x",
            ])
        return rows

    abs_headers = [*_FILE_KEY_HEADERS, "base", "cand", "delta", "ratio"]
    by_abs = sorted(
        shared_keys,
        key=lambda k: paired_records[k]["cand"].duration_ns - paired_records[k]["base"].duration_ns,
        reverse=True,
    )[:10]
    abs_rows = _regression_rows(by_abs)
    if abs_rows:
        print("\n## Top Absolute Regressions (`cand - base`)\n")
        print(md_table(abs_headers, abs_rows, {0, 1, 2}))

    rel_keys = sorted(
        (k for k in shared_keys if paired_records[k]["base"].duration_ns >= 20_000),
        key=lambda k: paired_records[k]["cand"].duration_ns / max(1, paired_records[k]["base"].duration_ns),
        reverse=True,
    )[:10]
    rel_rows = _regression_rows(rel_keys)
    if rel_rows:
        print("\n## Top Relative Regressions (`base >= 20µs`)\n")
        print(md_table(abs_headers, rel_rows, {0, 1, 2}))
    print()


def print_report(results_dir, repos_json):
    meta = load_meta(results_dir)
    if meta:
        print("# Environment\n")
        print(md_table(*meta_table(meta)))
        print()

    repos_meta = load_repos(repos_json)
    eval_data = load_eval(results_dir, repos_meta)
    if eval_data.common_keys and "znkr" in eval_data.variants:
        kept, outliers = trimmed_partition(eval_data)
        deff_info = commit_deff(eval_data)
        print(
            f"# Real-Repository Evaluation ({len(eval_data.common_keys):,} diffs across {len(eval_data.repos)} repositories; "
            f"p99.5 trimmed: {len(kept):,} diffs, {len(outliers):,} extreme outliers; "
            f"DEFF: File GM {deff_info['file_gm_deff']:.2f}, p99.5 {deff_info['p995_deff']:.2f})\n"
        )
        print("## Overall Summary (p99.5-Trimmed TotalRatio & File GM)\n")
        print(md_table(*overall_summary(eval_data)))
        print("\n## Uncertainty Summary (95% Confidence Intervals & Inter-Repo p10–p90)\n")
        print(md_table(*uncertainty_summary(eval_data)))
        mod_h, mod_r, mod_l, n_add_del = modified_only_summary(eval_data)
        if n_add_del > 0:
            print(f"\n## All Changes vs Modified-Only ({n_add_del:,} pure add/del diffs)\n")
            print(md_table(mod_h, mod_r, mod_l))
        print("\n## Per-Change Speedup Distribution (`t_other / t_znkr`)\n")
        print(md_table(*per_change_summary(eval_data)))
        loss_h, loss_r, loss_l, n_losses = worst_losses_table(eval_data)
        if n_losses > 0:
            print(f"\n## Worst Relative Losses vs `imara-hist` (`znkr >= 50µs`, {n_losses} total)\n")
            print(md_table(loss_h, loss_r, loss_l))
        print("\n## Per-Repository Breakdown (`Globally p99.5-Trimmed Factor / File GM`)\n")
        r_headers, r_rows, r_left, _ = repo_summary(eval_data, repos_meta)
        print(md_table(r_headers, r_rows, r_left))
        share_tbl, top_out_tbl, n_out = outlier_summary(eval_data)
        if n_out > 0:
            print(f"\n## Trimmed Top 0.5% Outlier Tail ({n_out:,} diffs)\n")
            print(md_table(*share_tbl))
            print("\n### Top 10 Trimmed Outliers\n")
            print(md_table(*top_out_tbl))
        wu_tbl = wu_p_summary(eval_data)
        if wu_tbl[1]:
            print("\n## Wu Parameter P Breakdown (p99.5-Trimmed)\n")
            print(md_table(*wu_tbl))
        print("\n## Trimmed-Size Bucket Breakdown (`N + M` lines)\n")
        print(md_table(*size_bucket_summary(eval_data)))
        slow_tbl, bloat_tbl, err_tbl = tail_audit(eval_data)
        print("\n## Top 10 Slowest Diffs for `znkr`\n")
        print(md_table(*slow_tbl))
        if err_tbl[1]:
            print("\n## Excess Edits Summary\n")
            print(md_table(*err_tbl))
        if bloat_tbl[1]:
            print("\n### Files with >5% Excess Edits for `znkr`\n")
            print(md_table(*bloat_tbl))
        print()
    elif eval_data.common_keys:
        print(
            f"No 'znkr' baseline variant found in {results_dir} "
            f"(variants: {', '.join(eval_data.variants)}); use 'analyze.py diff --variant <v>'."
        )
    else:
        print("No eval_*.csv files found in", results_dir)

    corpus_eval = load_corpus_eval(results_dir)
    ce_headers, ce_rows, ce_left, _ = corpus_eval_summary(corpus_eval)
    if ce_rows:
        print("# All-Algorithm Comparison (10k-Weighted Stratified Corpus, Go / Rust / C)\n")
        print(md_table(ce_headers, ce_rows, ce_left))
        print()

    micro_td, micro_gen = load_micro(results_dir)
    if micro_td or micro_gen:
        td_tbl, gen_tbl, _ = micro_summary(micro_td, micro_gen)
        print("# Go Microbenchmarks\n")
        if micro_td:
            print("## textdiff\n")
            print(md_table(*td_tbl))
            print()
        if micro_gen:
            print("## Generic Slice APIs\n")
            print(md_table(*gen_tbl))
            print()


def main():
    script_dir = Path(__file__).resolve().parent
    if len(sys.argv) >= 2 and sys.argv[1] == "diff":
        ap = argparse.ArgumentParser(prog="analyze.py diff")
        ap.add_argument("--base", required=True, help="Baseline eval results directory")
        ap.add_argument("--cand", required=True, help="Candidate eval results directory")
        ap.add_argument("--repos-json", default=str(script_dir / "repos.json"))
        ap.add_argument("--variant", default="znkr", help="Variant to compare (default: znkr)")
        args = ap.parse_args(sys.argv[2:])
        print_diff_report(args.base, args.cand, args.repos_json, variant=args.variant)
        return

    ap = argparse.ArgumentParser()
    ap.add_argument("--results-dir", default=str(script_dir / "results"))
    ap.add_argument("--repos-json", default=str(script_dir / "repos.json"))
    args = ap.parse_args()
    print_report(args.results_dir, args.repos_json)


if __name__ == "__main__":
    main()

