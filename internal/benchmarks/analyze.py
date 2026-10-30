#!/usr/bin/env python3
"""Load and summarize multi-repo eval, synthetic, and microbenchmark results.

Uses only the Python standard library so it can run directly from the CLI
(./run.sh report) and be imported by plots/perf_report.ipynb.
"""

import argparse
import csv
import json
import math
import re
import statistics
from collections import defaultdict
from dataclasses import dataclass
from pathlib import Path
from typing import NamedTuple

CORPUS_BENCH_RE = re.compile(
    r"^BenchmarkCorpus/impl=([^/\s]+)-\d+\s+\d+\s+([\d.]+)\s+ns/op\s+([\d.]+)\s+edits"
)
GO_BENCH_NAME_RE = re.compile(r"^(Benchmark\S+)-\d+\s+\d+\s+(.+)$")
GO_BENCH_NS_RE = re.compile(r"([\d.]+)\s+ns/op")
GO_BENCH_DIFFS_RE = re.compile(r"([\d.]+)\s+diffs/op")
GO_BENCH_B_RE = re.compile(r"([\d.]+)\s+B/op")
GO_BENCH_ALLOCS_RE = re.compile(r"([\d.]+)\s+allocs/op")

REPO_COMPARE_VARS = [
    "znkr",
    "imara-hist",
    "xdiff-hist",
    "go-internal",
    "udiff",
    "znkr-minimal",
    "znkr-indent",
    "imara-hist-indent",
    "xdiff-hist-indent",
]

SCALE_VARS = ["znkr", "imara-hist", "xdiff-hist", "go-internal", "udiff", "znkr-minimal"]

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


def geomean(vals):
    """Return the geometric mean of positive numbers, or NaN if empty."""
    if not vals:
        return float("nan")
    return math.exp(sum(math.log(x) for x in vals) / len(vals))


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

    def d_min(self, key):
        return self.records[key]["znkr-minimal"].D

    def p_min(self, key):
        base = self.records[key]["znkr"]
        delta = abs(base.old_lines - base.new_lines)
        return max(0, (self.d_min(key) - delta) // 2)

    def complexity(self, key):
        base = self.records[key]["znkr"]
        return (base.N + base.M) * self.d_min(key)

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
            d_min = vd["znkr-minimal"].D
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
                cols["complexity"].append(trim_lines * d_min)
                cols["P_min"].append(max(0, (d_min - delta) // 2))
        return cols


@dataclass
class CorpusBenchData:
    samples: dict
    edits: dict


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


def weighted_percentile(samples, p):
    """Return the p-th weighted percentile from (value, weight) pairs."""
    if not samples:
        return 0.0
    ordered = sorted(samples, key=lambda x: x[0])
    total = sum(w for _, w in ordered)
    target = max(1, math.ceil((p / 100.0) * total))
    cum = 0
    for val, w in ordered:
        cum += w
        if cum >= target:
            return float(val)
    return float(ordered[-1][0])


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
    common_keys = [k for k, vd in records.items() if "znkr" in vd and "znkr-minimal" in vd]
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


def load_corpus_bench(results_dir):
    results_dir = Path(results_dir)
    samples = defaultdict(list)
    edits = {}
    path = results_dir / "synth_go.txt"
    if path.is_file():
        for line in path.read_text().splitlines():
            cm = CORPUS_BENCH_RE.match(line.strip())
            if cm:
                impl, ns, ed = cm.group(1), float(cm.group(2)), int(float(cm.group(3)))
                samples[impl].append(ns)
                edits[impl] = ed
    return CorpusBenchData(samples=dict(samples), edits=edits)


def load_go_bench(path):
    res = defaultdict(lambda: {"ns": [], "B": [], "allocs": [], "diffs": 1})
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
    rows = [
        ("Timestamp (UTC)", meta.get("timestamp_utc", "—")),
        ("OS / Arch", meta.get("os_arch", "—")),
        ("CPU", meta.get("cpu_model", "—")),
        ("Go Toolchain", meta.get("go_version", "—")),
        ("Go 1.28+ SIMD Enabled", "Yes" if meta.get("simd_enabled") else "No"),
        ("C Compiler", meta.get("gcc_version", "—")),
        ("Rust Compiler", meta.get("rustc_version", "—")),
        ("znkr/diff Commit", meta.get("znkr_commit", "—")),
        (
            "Eval Sampling",
            f"sample={meta.get('sample_commits', '—')}, max_files={meta.get('max_files', '—')}/repo, seed={meta.get('seed', '—')}",
        ),
        ("Methodology", "output buffers reused across Go/Rust/C; native input types; unity C & fat-LTO Rust builds; per-variant warmed bursts in shuffled order"),
    ]
    return headers, rows, {0, 1}


def overall_summary(eval_data):
    records = eval_data.records
    common_keys = eval_data.common_keys
    base_total = sum(records[k]["znkr"].duration_ns for k in common_keys)

    headers = [
        "Variant",
        "Total",
        "Factor",
        "p50",
        "p90",
        "p95",
        "p99",
        "max",
        "Repo GM",
        "File GM",
        "Edit Err",
        "Non-Min %",
        ">5% Err",
    ]
    rows = []
    for v in eval_data.variants:
        keys = [k for k in common_keys if v in records[k]]
        if not keys:
            continue
        durs = [records[k][v].duration_ns for k in keys]
        tot = sum(durs)
        factor = tot / base_total if base_total > 0 else 0.0

        file_ratios = [
            max(1, records[k][v].duration_ns) / max(1, records[k]["znkr"].duration_ns)
            for k in keys
        ]
        file_gm = geomean(file_ratios) if file_ratios else 0.0

        repo_factors = []
        for rname in eval_data.repos:
            rkeys = [k for k in keys if k[0] == rname]
            if not rkeys:
                continue
            rt_v = sum(records[k][v].duration_ns for k in rkeys)
            rt_r = sum(records[k]["znkr"].duration_ns for k in rkeys)
            if rt_r > 0:
                repo_factors.append(rt_v / rt_r)
        repo_gm = geomean(repo_factors) if repo_factors else 1.0

        tot_d = sum(records[k][v].D for k in keys)
        tot_opt = sum(records[k]["znkr-minimal"].D for k in keys)
        err_pct = 100.0 * (tot_d - tot_opt) / tot_opt if tot_opt > 0 else 0.0
        non_min_pct = 100.0 * sum(1 for k in keys if records[k][v].D > records[k]["znkr-minimal"].D) / len(keys)
        gt5 = sum(
            1
            for k in keys
            if (opt := records[k]["znkr-minimal"].D) > 0 and (records[k][v].D - opt) / opt > 0.05
        )

        err_mark = " *" if err_pct > 5.0 else ""
        rows.append([
            v,
            fmt_ns(tot),
            f"{factor:.2f}x",
            fmt_ns(percentile(durs, 50)),
            fmt_ns(percentile(durs, 90)),
            fmt_ns(percentile(durs, 95)),
            fmt_ns(percentile(durs, 99)),
            fmt_ns(max(durs)),
            f"{repo_gm:.2f}x",
            f"{file_gm:.2f}x",
            f"{err_pct:+.2f}%{err_mark}",
            f"{non_min_pct:.2f}%",
            gt5,
        ])
    return headers, rows, {0}


def repo_summary(eval_data, repos_meta):
    records = eval_data.records
    meta_by_name = {r["name"]: r for r in repos_meta}
    compare_vars = [v for v in REPO_COMPARE_VARS if v in eval_data.variants]
    headers = ["Repo", "Language", "Files", "Med Lines", "Med Size", "Med D"] + compare_vars
    rows = []
    plot_records = []

    for rname in eval_data.repos:
        rkeys = [k for k in eval_data.common_keys if k[0] == rname]
        if not rkeys:
            continue
        med_lines = int(percentile([max(records[k]["znkr"].old_lines, records[k]["znkr"].new_lines) for k in rkeys], 50))
        med_bytes = int(percentile([(records[k]["znkr"].old_bytes + records[k]["znkr"].new_bytes) / 2 for k in rkeys], 50))
        med_d = int(percentile([records[k]["znkr-minimal"].D for k in rkeys], 50))
        z_tot = sum(records[k]["znkr"].duration_ns for k in rkeys)

        row = [
            rname,
            meta_by_name.get(rname, {}).get("language", ""),
            len(rkeys),
            med_lines,
            fmt_bytes(med_bytes),
            med_d,
        ]
        for v in compare_vars:
            vkeys = [k for k in rkeys if v in records[k]]
            if not vkeys:
                row.append("—")
                continue
            vt = sum(records[k][v].duration_ns for k in vkeys)
            fac = vt / z_tot if z_tot > 0 else 0.0
            row.append(f"{fmt_ns(vt)} ({fac:.2f}x)")
            plot_records.append({"repo": rname, "variant": v, "factor": fac, "total_ms": vt / 1e6})
        rows.append(row)

    return headers, rows, {0, 1}, plot_records


def wu_p_summary(eval_data):
    records = eval_data.records
    n_files = len(eval_data.common_keys)
    svars = eval_data.scale_variants()
    headers = ["Wu P Bucket", "Files", "Share"] + svars
    rows = []
    for pname, lo, hi in WU_P_BUCKETS:
        bkeys = [k for k in eval_data.common_keys if lo <= eval_data.p_min(k) <= hi]
        if not bkeys:
            continue
        zt = sum(records[k]["znkr"].duration_ns for k in bkeys)
        row = [pname, len(bkeys), f"{100.0 * len(bkeys) / n_files:.1f}%"]
        for v in svars:
            vt = sum(records[k][v].duration_ns for k in bkeys if v in records[k])
            row.append(f"{fmt_ns(vt)} ({vt / zt:.2f}x)" if zt > 0 else "—")
        rows.append(row)
    return headers, rows, {0}


def size_bucket_summary(eval_data):
    records = eval_data.records
    svars = eval_data.scale_variants()
    headers = ["Trimmed N+M", "Files"] + [f"{v} (time / factor / err%)" for v in svars]
    rows = []
    for bname, lo, hi in SIZE_BUCKETS:
        bkeys = [k for k in eval_data.common_keys if lo <= (records[k]["znkr"].N + records[k]["znkr"].M) <= hi]
        if not bkeys:
            continue
        zt = sum(records[k]["znkr"].duration_ns for k in bkeys)
        opt_d = sum(records[k]["znkr-minimal"].D for k in bkeys)
        row = [bname, len(bkeys)]
        for v in svars:
            vkeys = [k for k in bkeys if v in records[k]]
            vt = sum(records[k][v].duration_ns for k in vkeys)
            vd = sum(records[k][v].D for k in vkeys)
            fac = vt / zt if zt > 0 else 0.0
            ep = 100.0 * (vd - opt_d) / opt_d if opt_d > 0 else 0.0
            mark = " *" if ep > 5.0 else ""
            row.append(f"{fmt_ns(vt)} / {fac:.2f}x / {ep:+.2f}%{mark}")
        rows.append(row)
    return headers, rows, {0}


def tail_audit(eval_data, top_n=10):
    records = eval_data.records
    common_keys = eval_data.common_keys
    n_files = len(common_keys)
    svars = eval_data.scale_variants()

    def err_pct(key, variant):
        d_min = records[key]["znkr-minimal"].D
        return 100.0 * (records[key][variant].D - d_min) / d_min if d_min > 0 else 0.0

    # Top slowest diffs for znkr
    slow_keys = sorted(common_keys, key=lambda k: records[k]["znkr"].duration_ns, reverse=True)[:top_n]
    slow_headers = ["repo", "commit", "file", "size", "trim_lines", "P_min", "D_min"] + [f"{v} (ms)" for v in svars] + ["err%"]
    slow_rows = []
    for k in slow_keys:
        repo, cid, fname = k
        z = records[k]["znkr"]
        row = [
            repo,
            cid[:10],
            fname,
            fmt_bytes((z.old_bytes + z.new_bytes) / 2),
            z.N + z.M,
            eval_data.p_min(k),
            eval_data.d_min(k),
        ]
        for v in svars:
            row.append(f"{records[k][v].duration_ns / 1e6:.2f}" if v in records[k] else "—")
        row.append(f"{err_pct(k, 'znkr'):.1f}")
        slow_rows.append(row)

    # All files with >5% edit-script error for znkr
    bloat_keys = sorted(
        (k for k in common_keys if err_pct(k, "znkr") > 5.0),
        key=lambda k: err_pct(k, "znkr"),
        reverse=True,
    )
    bloat_headers = ["repo", "commit", "file", "size", "trim_lines", "D", "D_min", "znkr (ms)", "err%"]
    bloat_rows = []
    for k in bloat_keys:
        repo, cid, fname = k
        z = records[k]["znkr"]
        bloat_rows.append([
            repo,
            cid[:10],
            fname,
            fmt_bytes((z.old_bytes + z.new_bytes) / 2),
            z.N + z.M,
            z.D,
            eval_data.d_min(k),
            f"{z.duration_ns / 1e6:.2f}",
            f"{err_pct(k, 'znkr'):.1f}",
        ])

    # >5% edit-script error summary across heuristic variants
    err_headers = ["Variant", "Files >5% Err", "Share >5%", "p99 Err %", "Max Err %"]
    err_rows = []
    for v in ("znkr", "imara-hist", "xdiff-hist", "go-internal", "udiff"):
        if v not in eval_data.variants:
            continue
        vkeys = [k for k in common_keys if v in records[k]]
        errs = [err_pct(k, v) for k in vkeys]
        gt5 = sum(1 for e in errs if e > 5.0)
        err_rows.append([
            v,
            gt5,
            f"{100.0 * gt5 / n_files:.2f}%",
            f"{percentile(errs, 99):.2f}%",
            f"{max(errs):.1f}%",
        ])

    return (
        (slow_headers, slow_rows, {0, 1, 2}),
        (bloat_headers, bloat_rows, {0, 1, 2}),
        (err_headers, err_rows, {0}),
    )


def corpus_eval_summary(corpus_eval):
    bucket_names = [b[0] for b in CORPUS_BYTE_BUCKETS]
    headers = ["Variant", "Lang", "All 10k"] + bucket_names + ["Edit Err", ">5% Err"]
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
        ref_ns = sum(records[eid][variant].reps * records[eid]["znkr"].duration_ns for eid in eids if "znkr" in records[eid])
        factor = tot_ns / ref_ns if ref_ns > 0 else 0.0
        tot_d = sum(records[eid][variant].reps * records[eid][variant].D for eid in eids)
        tot_opt = sum(records[eid][variant].reps * records[eid][variant].D_min for eid in eids)
        err_pct = 100.0 * (tot_d - tot_opt) / tot_opt if tot_opt > 0 else 0.0
        gt5 = sum(
            records[eid][variant].reps
            for eid in eids
            if records[eid][variant].D_min > 0 and (records[eid][variant].D - records[eid][variant].D_min) / records[eid][variant].D_min > 0.05
        )
        return tot_ns, factor, err_pct, gt5

    computed = []
    for v in corpus_eval.variants:
        eids = [eid for eid in corpus_eval.entry_ids if v in records[eid]]
        if not eids:
            continue
        full_corpus = len(eids) == total_entries
        all_tot_ns, all_factor, err_pct, gt5 = subset_metrics(v, eids)
        if not full_corpus:
            all_tot_ns, all_factor = None, None

        bucket_metrics = {}
        for bname in bucket_names:
            beids = eids_by_bucket[bname]
            if beids and all(v in records[eid] for eid in beids):
                btot, bfac, berr, bgt5 = subset_metrics(v, beids)
                bucket_metrics[bname] = {
                    "total_ns": btot,
                    "factor": bfac,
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
            "buckets": bucket_metrics,
            "err_pct": err_pct,
            "gt5_files": gt5,
            "sort_key": (not full_corpus, v != "znkr", all_factor if all_factor is not None else small_fac, v),
        })

    computed.sort(key=lambda r: r["sort_key"])
    for r in computed:
        all_cell = f"{fmt_ns(r['all_total_ns'])} ({r['all_factor']:.2f}x)" if r["full_corpus"] else "—"
        bcells = []
        for bname in bucket_names:
            bm = r["buckets"][bname]
            if bm is None:
                bcells.append("—")
            else:
                bcells.append(f"{bm['factor']:.2f}x")
        err_mark = " *" if r["err_pct"] > 5.0 else ""
        rows.append([
            r["variant"],
            r["lang"],
            all_cell,
            *bcells,
            f"{r['err_pct']:+.2f}%{err_mark}",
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


def corpus_summary(corpus):
    headers = ["Implementation", "Total", "Factor", "Edits", "Err%"]
    rows = []
    plot_records = []
    if not corpus.samples or "znkr" not in corpus.samples:
        return headers, rows, {0}, plot_records
    znkr_c = statistics.median(corpus.samples["znkr"])
    opt_c = corpus.edits.get("znkr-minimal", 0)
    ordered = sorted(
        corpus.samples,
        key=lambda x: (x != "znkr", x != "znkr-minimal", statistics.median(corpus.samples[x])),
    )
    for impl in ordered:
        med = statistics.median(corpus.samples[impl])
        fac = med / znkr_c if znkr_c > 0 else 0.0
        ed = corpus.edits[impl]
        err = 100.0 * (ed - opt_c) / opt_c if opt_c > 0 else 0.0
        rows.append([impl, fmt_ns(med), f"**{fac:.2f}x**", f"{ed:,}", f"{err:+.2f}%"])
        plot_records.append({"impl": impl, "median_ns": med, "factor": fac, "edits": ed, "err_pct": err})
    return headers, rows, {0}, plot_records


def micro_summary(micro_td, micro_gen):
    td_headers = ["Benchmark", "Diffs", "Total / pass", "Time / diff", "Bytes / diff", "Allocs / diff"]
    td_rows = []
    for name, d in micro_td.items():
        diffs = d.get("diffs", 1)
        med_ns = statistics.median(d["ns"])
        med_b = statistics.median(d["B"])
        med_a = statistics.median(d["allocs"])
        td_rows.append([
            name.removeprefix("Benchmark"),
            f"{diffs:,}" if diffs > 1 else "1 (parallel)",
            fmt_ns(med_ns) if diffs > 1 else "—",
            fmt_ns(med_ns / diffs),
            fmt_bytes(med_b / diffs),
            f"{med_a / diffs:.1f}",
        ])

    inputs = [k.split("/", 1)[1] for k in micro_gen if k.startswith("BenchmarkGeneric/")]
    bucket_names = {b[0] for b in SIZE_BUCKETS}
    plot_inputs = [inp for inp in inputs if inp in bucket_names] or inputs
    gen_headers = ["Bucket (N + M)", "Diffs", "Hunks (comparable)", "HunksHash", "HunksFunc (no hash/anchor)"]
    gen_rows = []
    h_us, hh_us, hf_us = [], [], []
    for inp in inputs:
        d_h = micro_gen.get(f"BenchmarkGeneric/{inp}")
        d_hh = micro_gen.get(f"BenchmarkGenericHash/{inp}")
        d_hf = micro_gen.get(f"BenchmarkGenericFunc/{inp}")
        diffs = d_h.get("diffs", 1) if d_h else 1
        t_h = statistics.median(d_h["ns"]) / diffs if d_h else float("nan")
        t_hh = statistics.median(d_hh["ns"]) / diffs if d_hh else float("nan")
        t_hf = statistics.median(d_hf["ns"]) / diffs if d_hf else float("nan")
        if inp in plot_inputs:
            h_us.append(t_h / 1e3)
            hh_us.append(t_hh / 1e3)
            hf_us.append(t_hf / 1e3)
        gen_rows.append([
            inp,
            f"{diffs:,}",
            f"{fmt_ns(t_h)}/diff ({statistics.median(d_h['allocs']) / diffs:.1f} allocs/diff)" if d_h else "—",
            f"{fmt_ns(t_hh)}/diff ({t_hh / t_h:.2f}x)" if d_hh and d_h else "—",
            f"{fmt_ns(t_hf)}/diff ({t_hf / t_h:.1f}x)" if d_hf and d_h else "—",
        ])

    return (
        (td_headers, td_rows, {0}),
        (gen_headers, gen_rows, {0}),
        {"inputs": plot_inputs, "h_us": h_us, "hh_us": hh_us, "hf_us": hf_us},
    )


def print_report(results_dir, repos_json):
    meta = load_meta(results_dir)
    if meta:
        print("# Environment\n")
        print(md_table(*meta_table(meta)))
        print()

    repos_meta = load_repos(repos_json)
    eval_data = load_eval(results_dir, repos_meta)
    if eval_data.common_keys:
        print(f"# Real-Repository Evaluation ({len(eval_data.common_keys):,} diffs across {len(eval_data.repos)} repositories)\n")
        print("## Overall Summary (Equal-Weighted Multi-Repo Corpus)\n")
        print(md_table(*overall_summary(eval_data)))
        print("\n## Per-Repository Breakdown\n")
        r_headers, r_rows, r_left, _ = repo_summary(eval_data, repos_meta)
        print(md_table(r_headers, r_rows, r_left))
        print("\n## Wu Parameter P Breakdown\n")
        print(md_table(*wu_p_summary(eval_data)))
        print("\n## Trimmed-Size Bucket Breakdown (`N + M` lines)\n")
        print(md_table(*size_bucket_summary(eval_data)))
        _, _, err_tbl = tail_audit(eval_data)
        print("\n## >5% Edit-Script Error Summary\n")
        print(md_table(*err_tbl))
        print()
    else:
        print("No eval_*.csv files found in", results_dir)

    corpus_eval = load_corpus_eval(results_dir)
    ce_headers, ce_rows, ce_left, _ = corpus_eval_summary(corpus_eval)
    if ce_rows:
        print("# All-Algorithm Comparison (10k-Weighted Stratified Corpus, Go / Rust / C)\n")
        print(md_table(ce_headers, ce_rows, ce_left))
        print()

    corpus = load_corpus_bench(results_dir)
    c_headers, c_rows, c_left, _ = corpus_summary(corpus)
    if c_rows:
        print("# 10k-Weighted Stratified Corpus Benchmark (`BenchmarkCorpus`, Go implementations)\n")
        print(md_table(c_headers, c_rows, c_left))
        print()
    elif not ce_rows:
        print("No corpus benchmark outputs found in", results_dir)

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
    ap = argparse.ArgumentParser()
    ap.add_argument("--results-dir", default=str(script_dir / "results"))
    ap.add_argument("--repos-json", default=str(script_dir / "repos.json"))
    args = ap.parse_args()
    print_report(args.results_dir, args.repos_json)


if __name__ == "__main__":
    main()
