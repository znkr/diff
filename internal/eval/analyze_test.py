#!/usr/bin/env python3
"""Unit tests for analyze.py."""

import contextlib
import csv
import io
import json
import tempfile
import unittest
from pathlib import Path

import analyze


def _write_eval_csv(path, rows):
    fields = [
        "commit_id",
        "file",
        "variant",
        "N",
        "M",
        "D",
        "duration_ns",
        "old_bytes",
        "new_bytes",
        "old_lines",
        "new_lines",
    ]
    with Path(path).open("w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=fields)
        w.writeheader()
        for r in rows:
            w.writerow(r)


def _row(cid, fname, variant, dur_ns, d=10, n=50, m=50, old_b=1000, new_b=1000, old_l=50, new_l=50):
    return {
        "commit_id": cid,
        "file": fname,
        "variant": variant,
        "N": n,
        "M": m,
        "D": d,
        "duration_ns": dur_ns,
        "old_bytes": old_b,
        "new_bytes": new_b,
        "old_lines": old_l,
        "new_lines": new_l,
    }


class TestMathHelpers(unittest.TestCase):
    def test_bca_interval_basic(self):
        boot = sorted(float(i) for i in range(1, 101))
        jack = [50.0 + (i - 5) * 0.1 for i in range(10)]
        lo, hi = analyze._bca_interval(50.5, boot, jack, alpha=0.05)
        self.assertLessEqual(lo, 50.5)
        self.assertGreaterEqual(hi, 50.5)
        self.assertLess(lo, hi)

    def test_bca_interval_negative_denom_guard(self):
        # Extreme skew in jackknife values produces large positive acceleration a,
        # which makes 1 - a*(z0 + z_hi) <= 0. Guarding denom <= 1e-9 prevents
        # tail inversion (lo > hi or collapsed upper bound).
        boot = sorted(float(i) for i in range(1, 201))
        # One huge outlier in jackknife gives large negative/positive acceleration.
        jack = [100.0] * 19 + [-10000.0]
        lo, hi = analyze._bca_interval(100.0, boot, jack, alpha=0.05)
        self.assertLess(lo, hi)
        self.assertGreater(hi, 150.0)


class TestBoundaryMeanAndTrimmedOrder(unittest.TestCase):
    def _build_eval_data(self):
        # Build keys in descending duration order in common_keys so that
        # filtering common_keys (unsorted) puts the *smallest* files at the
        # tail, whereas filtering kept_all (score-sorted ascending) puts the
        # *largest* kept files at the tail.
        records = {}
        common_keys = []
        # 20 files in repoA (all modified), durations descending in insertion order:
        # file_00 is the outlier (1_000_000 ns), file_01..file_19 are 19_000..1_000 ns.
        for i in range(20):
            cid = f"c{i:02d}"
            key = ("repoA", cid, f"f{i:02d}.go")
            if i == 0:
                tz, ti = 1_000_000, 2_000_000
            else:
                tz = (20 - i) * 1_000
                ti = tz * 2
            records[key] = {
                "znkr": analyze.EvalRow(50, 50, 10, tz, 1000, 1000, 100, 100),
                "imara-hist": analyze.EvalRow(50, 50, 10, ti, 1000, 1000, 100, 100),
                "znkr-minimal": analyze.EvalRow(50, 50, 10, tz, 1000, 1000, 100, 100),
            }
            common_keys.append(key)
        # Add 2 pure-add files so modified_only_summary has non-zero add/del.
        for j in range(2):
            key = ("repoA", f"add{j}", f"add{j}.go")
            records[key] = {
                "znkr": analyze.EvalRow(10, 10, 10, 500, 0, 500, 0, 10),
                "imara-hist": analyze.EvalRow(10, 10, 10, 1000, 0, 500, 0, 10),
                "znkr-minimal": analyze.EvalRow(10, 10, 10, 500, 0, 500, 0, 10),
            }
            common_keys.append(key)
        return analyze.EvalData(
            records=records,
            variants=["znkr", "imara-hist", "znkr-minimal"],
            repos=["repoA"],
            common_keys=common_keys,
        )

    def test_boundary_mean_uses_upper_tail_of_kept_sorted(self):
        ev = self._build_eval_data()
        # 22 total keys; floor(0.95 * 22) = 20 kept, 2 outliers (f01.go, f00.go).
        kept, outliers = analyze.trimmed_partition(ev, quantile=0.95)
        self.assertEqual(len(outliers), 2)
        self.assertEqual(outliers[-1][2], "f00.go")
        # The top 5 of kept (ascending score order) are 14_000..18_000 ns (mean 16_000).
        mean_z = analyze._boundary_mean(ev.records, kept, "znkr", 5)
        self.assertAlmostEqual(mean_z, 16_000.0)

    def test_domain_summaries_preserve_score_order(self):
        ev = self._build_eval_data()
        kept, outliers = analyze.trimmed_partition(ev, quantile=0.95)
        # Compute expected CI directly from score-sorted modified keys.
        mod_set = {k for k in ev.common_keys if ev.records[k]["znkr"].old_bytes > 0}
        mod_kept = [k for k in kept if k in mod_set]
        mod_out = [k for k in outliers if k in mod_set]
        expected_mod = analyze.total_ratio_ci(ev, "imara-hist", mod_kept, trimmed_outliers=mod_out)

        _, rows, _, n_add_del = analyze.modified_only_summary(ev, quantile=0.95)
        self.assertEqual(n_add_del, 2)
        imara_row = [r for r in rows if r[0] == "imara-hist"][0]
        self.assertIn(f"(±{expected_mod['hw_pct']:.1f}%)", imara_row[2])

        # repo_summary should match score-sorted kept for repoA.
        expected_repo = analyze.total_ratio_ci(ev, "imara-hist", kept, trimmed_outliers=outliers)
        _, _, _, plot_recs = analyze.repo_summary(ev, [{"name": "repoA", "language": "Go"}], quantile=0.95)
        imara_rec = [r for r in plot_recs if r["variant"] == "imara-hist"][0]
        self.assertAlmostEqual(imara_rec["factor_hw_pct"], expected_repo["hw_pct"], places=6)

        # change_ratio_summary should match score-sorted kept for the 20-60% bucket
        # (N+M=100, old_lines+new_lines=200 => change_ratio=0.50).
        buckets = analyze.change_ratio_summary(ev, quantile=0.95)
        b_20_60 = [b for b in buckets if b["label"] == "20–60%"][0]
        self.assertAlmostEqual(
            b_20_60["metrics"]["imara-hist"]["p995_hw_pct"],
            expected_mod["hw_pct"],
            places=6,
        )


class TestMicroBenchmarks(unittest.TestCase):
    def test_load_go_bench_and_micro_summary_per_diff(self):
        td_txt = "\n".join([
            "goos: darwin",
            "goarch: arm64",
            "BenchmarkMixed/all-10          100   12000 ns/op   4096 B/op   12 allocs/op",
            "BenchmarkMixed/all-10          100   14000 ns/op   4096 B/op   12 allocs/op",
            "BenchmarkMixed/small-10        200    3000 ns/op   1024 B/op    4 allocs/op",
            "BenchmarkMixed/all-parallel-10 500    2500 ns/op   4096 B/op   12 allocs/op",
            "BenchmarkBuckets/0-99-10       300     800 ns/op    512 B/op    2 allocs/op",
        ])
        gen_txt = "\n".join([
            "BenchmarkGeneric/0-99-10       300     900 ns/op    512 B/op    3 allocs/op",
            "BenchmarkGenericHash/0-99-10   300    1800 ns/op    512 B/op    3 allocs/op",
            "BenchmarkGenericFunc/0-99-10   300    2700 ns/op    512 B/op    3 allocs/op",
        ])
        with tempfile.TemporaryDirectory() as td:
            td_path = Path(td) / "micro_textdiff.txt"
            gen_path = Path(td) / "micro_generic.txt"
            td_path.write_text(td_txt)
            gen_path.write_text(gen_txt)

            micro_td = analyze.load_go_bench(td_path)
            micro_gen = analyze.load_go_bench(gen_path)
            self.assertIsNone(micro_td["BenchmarkMixed/all"]["diffs"])
            self.assertEqual(len(micro_td["BenchmarkMixed/all"]["ns"]), 2)

            (td_hdr, td_rows, _), (gen_hdr, gen_rows, _), plot = analyze.micro_summary(micro_td, micro_gen)
            self.assertEqual(td_hdr, ["Benchmark", "Mode", "Time / diff", "Bytes / diff", "Allocs / diff"])
            by_name = {r[0]: r for r in td_rows}
            self.assertEqual(by_name["Mixed/all"][1], "sequential")
            self.assertEqual(by_name["Mixed/all"][2], "13.0µs")
            self.assertEqual(by_name["Mixed/small"][1], "sequential")
            self.assertEqual(by_name["Mixed/all-parallel"][1], "parallel")
            self.assertEqual(by_name["Buckets/0-99"][1], "sequential")

            self.assertEqual(gen_hdr, ["Bucket (N + M)", "Hunks (comparable)", "HunksHash", "HunksFunc (no hash/anchor)"])
            self.assertEqual(len(gen_rows), 1)
            self.assertEqual(gen_rows[0][0], "0-99")
            self.assertIn("900ns/diff", gen_rows[0][1])
            self.assertIn("2.00x", gen_rows[0][2])
            self.assertIn("3.0x", gen_rows[0][3])
            self.assertEqual(plot["inputs"], ["0-99"])


class TestCustomVariantsAndDiffReport(unittest.TestCase):
    def test_load_eval_without_znkr_minimal(self):
        with tempfile.TemporaryDirectory() as td:
            res = Path(td)
            _write_eval_csv(
                res / "eval_demo.csv",
                [
                    _row("c1", "a.go", "znkr", 1000, d=10),
                    _row("c1", "a.go", "imara-hist", 2000, d=12),
                ],
            )
            ev = analyze.load_eval(res, [{"name": "demo", "language": "Go"}])
            self.assertEqual(len(ev.common_keys), 1)
            self.assertIsNone(ev.d_min(ev.common_keys[0]))
            _, rows, _ = analyze.overall_summary(ev)
            self.assertEqual(len(rows), 2)
            self.assertEqual(rows[0][-1], "—")
            _, err_rows, _ = analyze.excess_edits_summary(ev)
            self.assertEqual(err_rows, [])

    def test_load_eval_and_diff_report_with_prefixed_variant_and_edit_regression(self):
        with tempfile.TemporaryDirectory() as td:
            base_dir = Path(td) / "base"
            cand_dir = Path(td) / "cand"
            base_dir.mkdir()
            cand_dir.mkdir()
            repos_json = Path(td) / "repos.json"
            repos_json.write_text(json.dumps([{"name": "demo", "language": "Go"}]))

            _write_eval_csv(
                base_dir / "eval_demo.csv",
                [
                    _row("c1", "a.go", "cand-znkr", 1000, d=10),
                    _row("c2", "b.go", "cand-znkr", 2000, d=20),
                ],
            )
            _write_eval_csv(
                cand_dir / "eval_demo.csv",
                [
                    _row("c1", "a.go", "cand-znkr", 1100, d=14),
                    _row("c2", "b.go", "cand-znkr", 1900, d=20),
                ],
            )

            base_ev = analyze.load_eval(base_dir, [{"name": "demo"}])
            self.assertEqual(len(base_ev.common_keys), 2)

            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                analyze.print_diff_report(base_dir, cand_dir, repos_json, variant="cand-znkr")
            out = buf.getvalue()
            self.assertIn("Paired A/B Comparison (`cand-znkr`: cand / base across 2 shared diffs", out)
            self.assertIn("Total Edits (D)", out)
            self.assertIn("1 worse / 0 better", out)
            self.assertIn("Edit-Count Regressions", out)
            self.assertIn("a.go", out)


class TestExcessEditsAndSizeBucket(unittest.TestCase):
    def test_excess_edits_uses_exact_equality_not_le(self):
        records = {
            ("r", "c1", "a.go"): {
                "znkr": analyze.EvalRow(10, 10, 10, 100, 100, 100, 10, 10),
                "znkr-minimal": analyze.EvalRow(10, 10, 10, 100, 100, 100, 10, 10),
            },
            # Buggy d < d_min must NOT be counted as Minimal.
            ("r", "c2", "b.go"): {
                "znkr": analyze.EvalRow(10, 10, 8, 100, 100, 100, 10, 10),
                "znkr-minimal": analyze.EvalRow(10, 10, 10, 100, 100, 100, 10, 10),
            },
        }
        ev = analyze.EvalData(
            records=records,
            variants=["znkr", "znkr-minimal"],
            repos=["r"],
            common_keys=list(records.keys()),
        )
        _, rows, _ = analyze.excess_edits_summary(ev)
        self.assertEqual(len(rows), 1)
        # Only 1 of 2 files has d == d_min (50.00%, not 100.00%).
        self.assertEqual(rows[0][1], "50.00%")

    def test_size_bucket_summary_reports_trimmed_and_all_counts(self):
        records = {}
        keys = []
        for i in range(10):
            key = ("r", f"c{i}", f"f{i}.go")
            dur = 1_000_000 if i == 9 else 1000
            records[key] = {
                "znkr": analyze.EvalRow(20, 20, 10, dur, 100, 100, 20, 20),
                "znkr-minimal": analyze.EvalRow(20, 20, 10, dur, 100, 100, 20, 20),
            }
            keys.append(key)
        ev = analyze.EvalData(
            records=records,
            variants=["znkr", "znkr-minimal"],
            repos=["r"],
            common_keys=keys,
        )
        hdr, rows, _ = analyze.size_bucket_summary(ev, quantile=0.9)
        self.assertEqual(hdr[1], "Files (p99.5 / all)")
        self.assertEqual(rows[0][1], "9 / 10")


class TestMemoizationAndSharedHelpers(unittest.TestCase):
    def _sample_eval(self):
        records = {}
        keys = []
        for i in range(10):
            key = ("repoA", f"commit{i:04d}abcdef", f"f{i}.go")
            tz = 500_000 if i == 9 else 10_000 * (i + 1)
            ti = 250_000 if i == 9 else tz * 2
            records[key] = {
                "znkr": analyze.EvalRow(20, 20, 12 if i == 9 else 10, tz, 2048, 2048, 100, 100),
                "imara-hist": analyze.EvalRow(20, 20, 10, ti, 2048, 2048, 100, 100),
                "znkr-minimal": analyze.EvalRow(20, 20, 10, tz, 2048, 2048, 100, 100),
            }
            keys.append(key)
        return analyze.EvalData(
            records=records,
            variants=["znkr", "imara-hist", "znkr-minimal"],
            repos=["repoA"],
            common_keys=keys,
        )

    def test_eval_data_caches_aggregates(self):
        ev = self._sample_eval()
        c1 = analyze._repo_commit_counts(ev)
        c2 = analyze._repo_commit_counts(ev)
        self.assertIs(c1, c2)
        self.assertEqual(c1, {"repoA": 10})

        f1 = analyze._repo_file_counts(ev)
        f2 = analyze._repo_file_counts(ev)
        self.assertIs(f1, f2)
        self.assertEqual(f1, {"repoA": 10})

        p90_1 = analyze.trimmed_partition(ev, quantile=0.9)
        p90_2 = analyze.trimmed_partition(ev, quantile=0.9)
        p80 = analyze.trimmed_partition(ev, quantile=0.8)
        self.assertIs(p90_1, p90_2)
        self.assertEqual(len(p90_1[1]), 1)
        self.assertEqual(len(p80[1]), 2)

        o1 = analyze.overall_plot_data(ev, quantile=0.9)
        o2 = analyze.overall_plot_data(ev, quantile=0.9)
        self.assertIs(o1, o2)

    def test_overall_and_uncertainty_match_plot_data(self):
        ev = self._sample_eval()
        items, _, _ = analyze.overall_plot_data(ev, quantile=0.9)
        by_var = {it["variant"]: it for it in items}

        _, ov_rows, _ = analyze.overall_summary(ev, quantile=0.9)
        imara_ov = [r for r in ov_rows if r[0] == "imara-hist"][0]
        it = by_var["imara-hist"]
        self.assertEqual(imara_ov[1], analyze.fmt_ns(it["p995_tot_ns"]))
        self.assertEqual(imara_ov[2], f"{it['p995_factor']:.2f}x [{it['p995_lo']:.2f}x, {it['p995_hi']:.2f}x]")
        self.assertEqual(imara_ov[3], f"{it['file_gm']:.2f}x [{it['file_gm_lo']:.2f}x, {it['file_gm_hi']:.2f}x]")
        self.assertEqual(imara_ov[4], f"{it['raw_factor']:.2f}x")

        _, unc_rows, _ = analyze.uncertainty_summary(ev, iters=100, quantile=0.9)
        imara_unc = [r for r in unc_rows if r[0] == "imara-hist"][0]
        self.assertIn(f"{it['p995_factor']:.2f}x [{it['p995_lo']:.2f}x, {it['p995_hi']:.2f}x]", imara_unc[1])

    def test_file_row_tables(self):
        ev = self._sample_eval()
        _, loss_rows, _, n_losses = analyze.worst_losses_table(ev, min_znkr_us=50.0)
        self.assertEqual(n_losses, 1)
        self.assertEqual(loss_rows[0][:5], ["repoA", "commit0009", "f9.go", "2.0 KiB", 40])

        _, top_out_tbl, n_out = analyze.outlier_summary(ev, quantile=0.9)
        self.assertEqual(n_out, 1)
        self.assertEqual(top_out_tbl[1][0][:5], ["repoA", "commit0009", "f9.go", "2.0 KiB", 40])

        slow_tbl, bloat_tbl, _ = analyze.tail_audit(ev, top_n=1)
        self.assertEqual(slow_tbl[1][0][:5], ["repoA", "commit0009", "f9.go", "2.0 KiB", 40])
        self.assertEqual(bloat_tbl[1][0][:5], ["repoA", "commit0009", "f9.go", "2.0 KiB", 40])


if __name__ == "__main__":
    unittest.main()
