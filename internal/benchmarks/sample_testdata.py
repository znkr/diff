#!/usr/bin/env python3
"""Stratified real-world corpus manifest generator for internal/benchmarks/corpus.json.

Reads per-repo eval_<repo>.csv files from the 10-repository evaluation suite,
partitions the corpus into 17 byte-aligned structural strata using purely
intrinsic diff features (old/new byte sizes, trimmed lines N+M, minimal edit
distance D_min, and Wu parameter P_min — with zero solver timing input), and
deterministically writes internal/benchmarks/corpus.json containing:

  - repos:    mapping from short repo name to GitHub owner/repo slug.
  - entries:  261 repo-balanced real-world diffs spanning all 17 strata and
              all 10 repositories, with parent/commit SHAs and SHA-256 digests.

No third-party source files are written into git. Run
`go run ./internal/cmd/fetchbenchdata` (or run any corpus benchmark) to
download and SHA-256-verify the files into the local user cache.
"""

import argparse
import csv
import hashlib
import json
import os
import subprocess
from collections import defaultdict


# 17 byte-aligned structural strata matching the empirical 10k eval distribution:
# (order_num, stratum_id, target_corpus_samples, description)
STRATA_SPEC = [
    (1,  "pure_add_del",  12, "Pure file addition or deletion (old=0 or new=0)"),
    (2,  "tiny_lt16k",    24, "Tiny diff (N+M<=99) in small file (<16 KiB)"),
    (3,  "tiny_16k_64k",  20, "Tiny diff (N+M<=99) in 16-64 KiB file"),
    (4,  "tiny_gt64k",    14, "Tiny diff (N+M<=99) in large file (>64 KiB)"),
    (5,  "med_s_sparse",  24, "Medium trim (100-999), <=64 KiB, sparse/P=0"),
    (6,  "med_s_dense",   16, "Medium trim (100-999), <=64 KiB, dense"),
    (7,  "med_l_sparse",  12, "Medium trim (100-999), >64 KiB, sparse/P=0"),
    (8,  "med_l_dense",   10, "Medium trim (100-999), >64 KiB, dense"),
    (9,  "1k_small",      16, "1k-9.9k trimmed lines, <=64 KiB"),
    (10, "1k_sparse",     40, "1k-9.9k trimmed lines, >64 KiB, sparse (<5%)"),
    (11, "1k_mod",        18, "1k-9.9k trimmed lines, >64 KiB, moderate (5-25%)"),
    (12, "1k_heavy",       6, "1k-9.9k trimmed lines, >64 KiB, heavy (>=25%)"),
    (13, "10k_sparse_lo", 12, "10k-99.9k trimmed lines, sparse (<5%), D<200"),
    (14, "10k_sparse_hi", 16, "10k-99.9k trimmed lines, sparse (<5%), D>=200"),
    (15, "10k_mod",        7, "10k-99.9k trimmed lines, moderate (5-25%)"),
    (16, "10k_heavy",      3, "10k-99.9k trimmed lines, heavy (>=25%)"),
    (17, "100k_plus",     11, "100k+ trimmed lines (generated/snapshot files)"),
]

STRATA_ORDER = [s[1] for s in STRATA_SPEC]
STRATA_ALLOC = {s[1]: s[2] for s in STRATA_SPEC}


def classify_stratum(rec):
    ob, nb = rec["old_bytes"], rec["new_bytes"]
    if ob == 0 or nb == 0:
        return "pure_add_del"
    nm = rec["N"] + rec["M"]
    d = rec["D"]
    p = max(0, (d - abs(rec["N"] - rec["M"])) // 2)
    tot_b = ob + nb
    dens = d / max(1, nm)
    if nm <= 99:
        if tot_b < 16384:
            return "tiny_lt16k"
        if tot_b <= 65536:
            return "tiny_16k_64k"
        return "tiny_gt64k"
    if nm <= 999:
        if tot_b <= 65536:
            return "med_s_sparse" if (p == 0 or dens < 0.10) else "med_s_dense"
        return "med_l_sparse" if (p == 0 or dens < 0.10) else "med_l_dense"
    if nm <= 9999:
        if tot_b <= 65536:
            return "1k_small"
        if dens < 0.05:
            return "1k_sparse"
        if dens < 0.25:
            return "1k_mod"
        return "1k_heavy"
    if nm <= 99999:
        if dens < 0.05:
            return "10k_sparse_lo" if d < 200 else "10k_sparse_hi"
        if dens < 0.25:
            return "10k_mod"
        return "10k_heavy"
    return "100k_plus"


def load_all_candidates(results_dir, repo_names):
    all_recs = []
    for rname in repo_names:
        csv_path = os.path.join(results_dir, f"eval_{rname}.csv")
        if not os.path.isfile(csv_path):
            raise SystemExit(f"missing {csv_path}; run `./run.sh eval` first")
        with open(csv_path, newline="") as f:
            for row in csv.DictReader(f):
                if row["variant"] != "znkr-minimal":
                    continue
                rec = {
                    "repo": rname,
                    "commit_id": row["commit_id"],
                    "file": row["file"],
                    "N": int(row["N"]),
                    "M": int(row["M"]),
                    "D": int(row["D"]),
                    "old_bytes": int(row["old_bytes"]),
                    "new_bytes": int(row["new_bytes"]),
                    "old_lines": int(row["old_lines"]),
                    "new_lines": int(row["new_lines"]),
                }
                rec["total_bytes"] = rec["old_bytes"] + rec["new_bytes"]
                rec["stratum"] = classify_stratum(rec)
                all_recs.append(rec)
    return all_recs


def read_repo_meta(repo_path, items):
    """Fetch (parent_id, old_sha256, new_sha256, old_len, new_len) for each (commit_id, file)."""
    by_commit = defaultdict(set)
    for cid, fname in items:
        by_commit[cid].add(fname)

    parents = {}
    sha_pairs = {}
    shas_needed = set()
    for cid, fnames in by_commit.items():
        parent = subprocess.run(
            ["git", "--git-dir", repo_path, "rev-parse", f"{cid}^"],
            capture_output=True,
            text=True,
            check=True,
        ).stdout.strip()
        parents[cid] = parent

        dt = subprocess.run(
            ["git", "--git-dir", repo_path, "diff-tree", "--no-commit-id", "-r", "--raw", "-z", cid],
            capture_output=True,
            check=True,
        ).stdout
        parts = dt.split(b"\0")
        i = 0
        while i + 1 < len(parts):
            meta = parts[i].decode("utf-8", "replace")
            path = parts[i + 1].decode("utf-8", "replace")
            i += 2
            if path in fnames:
                toks = meta.lstrip(":").split()
                old_sha, new_sha = toks[2], toks[3]
                sha_pairs[(cid, path)] = (old_sha, new_sha)
                if set(old_sha) != {"0"}:
                    shas_needed.add(old_sha)
                if set(new_sha) != {"0"}:
                    shas_needed.add(new_sha)

    blobs = {}
    if shas_needed:
        sha_list = sorted(shas_needed)
        proc = subprocess.Popen(
            ["git", "--git-dir", repo_path, "cat-file", "--batch"],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
        )
        proc.stdin.write(("\n".join(sha_list) + "\n").encode("ascii"))
        proc.stdin.close()
        out = proc.stdout
        for sha in sha_list:
            header = out.readline().decode("ascii").strip()
            parts = header.split()
            if len(parts) < 3 or parts[1] != "blob":
                raise RuntimeError(f"unexpected cat-file header for {sha}: {header!r}")
            sz = int(parts[2])
            data = out.read(sz)
            nl = out.read(1)
            if len(data) != sz or nl != b"\n":
                raise RuntimeError(f"truncated blob read for {sha}")
            blobs[sha] = data
        if proc.wait() != 0:
            raise RuntimeError("git cat-file --batch failed")

    result = {}
    for cid, fname in items:
        if (cid, fname) not in sha_pairs:
            raise RuntimeError(f"file {fname!r} not found in commit {cid} of {repo_path}")
        old_sha, new_sha = sha_pairs[(cid, fname)]
        xb = b"" if set(old_sha) == {"0"} else blobs[old_sha]
        yb = b"" if set(new_sha) == {"0"} else blobs[new_sha]
        # Verify parent:<file> and commit:<file> resolve identically to diff-tree blobs.
        parent = parents[cid]
        if xb:
            got_x = subprocess.run(
                ["git", "--git-dir", repo_path, "cat-file", "blob", f"{parent}:{fname}"],
                capture_output=True,
                check=True,
            ).stdout
            assert got_x == xb, f"parent blob mismatch for {cid} {fname}"
        if yb:
            got_y = subprocess.run(
                ["git", "--git-dir", repo_path, "cat-file", "blob", f"{cid}:{fname}"],
                capture_output=True,
                check=True,
            ).stdout
            assert got_y == yb, f"commit blob mismatch for {cid} {fname}"
        result[(cid, fname)] = (
            parent,
            hashlib.sha256(xb).hexdigest(),
            hashlib.sha256(yb).hexdigest(),
            len(xb),
            len(yb),
        )
    return result


def select_corpus(by_s):
    """Deterministic repo-balanced quantile sampling within each of the 17 strata."""
    selected = []
    for s in STRATA_ORDER:
        ks = sorted(
            by_s[s],
            key=lambda r: (
                r["repo"],
                r["N"] + r["M"],
                r["D"],
                r["total_bytes"],
                r["commit_id"],
                r["file"],
            ),
        )
        cnt = min(len(ks), STRATA_ALLOC[s])
        if cnt == 0:
            continue
        for i in range(cnt):
            rec = ks[int((i + 0.5) * len(ks) / cnt)]
            selected.append((rec, len(ks), cnt))
    return selected


def github_slug(url):
    return url.removeprefix("https://github.com/").removesuffix(".git")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--results-dir", required=True)
    ap.add_argument("--repos-json", required=True)
    ap.add_argument("--repos-dir", required=True)
    ap.add_argument("--out", required=True)
    args = ap.parse_args()

    repos_list = json.load(open(args.repos_json))
    repo_slugs = {r["name"]: github_slug(r["url"]) for r in repos_list}
    repo_names = [r["name"] for r in repos_list]

    all_recs = load_all_candidates(args.results_dir, repo_names)
    by_s = defaultdict(list)
    for r in all_recs:
        by_s[r["stratum"]].append(r)

    corpus_sel = select_corpus(by_s)

    needed_by_repo = defaultdict(set)
    for rec, _, _ in corpus_sel:
        needed_by_repo[rec["repo"]].add((rec["commit_id"], rec["file"]))

    meta_cache = {}
    for rname, items in sorted(needed_by_repo.items()):
        rpath = os.path.join(args.repos_dir, f"{rname}.git")
        fetched = read_repo_meta(rpath, sorted(items))
        for k, v in fetched.items():
            meta_cache[(rname, k[0], k[1])] = v

    entries = []
    for idx, (rec, stot, scnt) in enumerate(corpus_sel):
        parent, old_sha256, new_sha256, ob, nb = meta_cache[(rec["repo"], rec["commit_id"], rec["file"])]
        assert ob == rec["old_bytes"] and nb == rec["new_bytes"]
        entries.append({
            "id": f"{idx:03d}",
            "stratum": rec["stratum"],
            "repo": rec["repo"],
            "parent": parent,
            "commit": rec["commit_id"],
            "file": rec["file"],
            "stratum_total": stot,
            "stratum_samples": scnt,
            "n": rec["N"],
            "m": rec["M"],
            "d_min": rec["D"],
            "old_bytes": ob,
            "new_bytes": nb,
            "old_sha256": old_sha256,
            "new_sha256": new_sha256,
        })

    out_path = args.out
    os.makedirs(os.path.dirname(os.path.abspath(out_path)), exist_ok=True)
    manifest = {
        "version": 1,
        "repos": repo_slugs,
        "entries": entries,
    }
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(manifest, f, indent=2)
        f.write("\n")

    print(
        f"Wrote {out_path} ({os.path.getsize(out_path):,} bytes): "
        f"{len(entries)} corpus entries across {len(STRATA_SPEC)} strata"
    )


if __name__ == "__main__":
    main()
