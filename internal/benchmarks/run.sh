#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
FFI_DIR="$SCRIPT_DIR/ffi"
BUILD_DIR="$SCRIPT_DIR/build"
RESULTS_DIR="${RESULTS_DIR:-$SCRIPT_DIR/results}"
if [ "$(uname -s)" = "Darwin" ]; then
    CACHE_DIR="$HOME/Library/Caches/znkr.io-diff"
else
    CACHE_DIR="${XDG_CACHE_HOME:-$HOME/.cache}/znkr.io-diff"
fi
REPOS_DIR="${REPOS_DIR:-$CACHE_DIR/repos}"

GO_BIN="${GO_BIN:-go}"
# Benchmarks run on the newest Go build, release candidates included. The
# go.dev release feed lists builds newest first.
if [ -z "${GOTOOLCHAIN:-}" ]; then
    GOTOOLCHAIN="$(curl -fsSL 'https://go.dev/dl/?mode=json&include=all' |
        python3 -c 'import json, sys; print(json.load(sys.stdin)[0]["version"])')"
    export GOTOOLCHAIN
fi
CC_BIN="${CC:-cc}"
SAMPLE_COMMITS="${SAMPLE_COMMITS:-1000}"
MAX_FILES="${MAX_FILES:-1000}"
SEED="${SEED:-42}"
SYNTH_COUNT="${SYNTH_COUNT:-5}"
SYNTH_TARGET_MS="${SYNTH_TARGET_MS:-250}"

cmd_build() {
    mkdir -p "$BUILD_DIR"
    echo "==> [build] Preparing libgit2 deps/xdiff..."
    if [ ! -d "$BUILD_DIR/libgit2/deps/xdiff" ]; then
        rm -rf "$BUILD_DIR/libgit2"
        git clone --depth=1 --filter=blob:none --sparse https://github.com/libgit2/libgit2.git "$BUILD_DIR/libgit2"
        git -C "$BUILD_DIR/libgit2" sparse-checkout set deps/xdiff
    fi

    echo "==> [build] Compiling C xdiff unity build (-O3 -march=native)..."
    rm -rf "$BUILD_DIR/xdiff_src"
    mkdir -p "$BUILD_DIR/xdiff_src"
    cp "$BUILD_DIR/libgit2/deps/xdiff/"*.c "$BUILD_DIR/libgit2/deps/xdiff/"*.h "$BUILD_DIR/xdiff_src/"
    cp "$FFI_DIR/xdiff/git-xdiff.h" "$BUILD_DIR/xdiff_src/git-xdiff.h"
    cp "$FFI_DIR/xdiff/xdiff_eval.c" "$BUILD_DIR/xdiff_src/xdiff_eval.c"

    cat > "$BUILD_DIR/xdiff_src/xdiff_unity.c" <<'EOF'
#include "xdiff_eval.c"
#include "xutils.c"
#include "xprepare.c"
#include "xemit.c"
#include "xdiffi.c"
#include "xhistogram.c"
#define fall_back_to_classic_diff xpatience_fall_back_to_classic_diff
#include "xpatience.c"
#undef fall_back_to_classic_diff
EOF
    "$CC_BIN" -O3 -march=native -I"$BUILD_DIR/xdiff_src" -c "$BUILD_DIR/xdiff_src/xdiff_unity.c" -o "$BUILD_DIR/xdiff_src/xdiff_unity.o"
    rm -f "$BUILD_DIR/libxdiff_eval.a"
    ar rcs "$BUILD_DIR/libxdiff_eval.a" "$BUILD_DIR/xdiff_src/xdiff_unity.o"

    echo "==> [build] Compiling Rust eval libraries (imara-diff, similar) (-C target-cpu=native, lto=fat)..."
    RUSTFLAGS="-C target-cpu=native" CARGO_TARGET_DIR="$BUILD_DIR/cargo_rust" \
        cargo build --release --manifest-path "$FFI_DIR/rust/Cargo.toml"
    cp "$BUILD_DIR/cargo_rust/release/librust_eval.a" "$BUILD_DIR/librust_eval.a"
    if [ "$(uname -s)" = "Darwin" ] && command -v objcopy >/dev/null 2>&1; then
        objcopy --remove-section=__LLVM,__bitcode --remove-section=__LLVM,__cmdline "$BUILD_DIR/librust_eval.a"
    fi

    echo "==> [build] Compiling Go repobench binary (-tags ffi) with $($GO_BIN version)..."
    (cd "$SCRIPT_DIR" && "$GO_BIN" build -tags ffi -o "$BUILD_DIR/repobench" ./cmd/repobench)
    echo "==> [build] Done."
}

cmd_clone() {
    mkdir -p "$REPOS_DIR"
    echo "==> [clone] Ensuring repositories from repos.json exist in $REPOS_DIR..."
    python3 - "$SCRIPT_DIR/repos.json" "$REPOS_DIR" <<'PY'
import json, os, subprocess, sys
repos = json.load(open(sys.argv[1]))
rdir = sys.argv[2]
for r in repos:
    target = os.path.join(rdir, f"{r['name']}.git")
    if os.path.isdir(target):
        print(f"  [ok] {r['name']} ({target})")
        continue
    print(f"  [clone] {r['name']} <- {r['url']} (depth={r['depth']})")
    subprocess.run([
        "git", "clone", "--bare", "--single-branch", "--no-tags",
        f"--depth={r['depth']}", r["url"], target
    ], check=True)
PY
}

cmd_eval() {
    mkdir -p "$RESULTS_DIR"
    echo "==> [eval] Running equal-weighted eval (-sample $SAMPLE_COMMITS -max-files $MAX_FILES -seed $SEED)..."
    python3 - "$SCRIPT_DIR/repos.json" "$REPOS_DIR" "$BUILD_DIR/repobench" "$RESULTS_DIR" "$SAMPLE_COMMITS" "$MAX_FILES" "$SEED" <<'PY'
import json, os, subprocess, sys
repos = json.load(open(sys.argv[1]))
rdir, binpath, outdir, sample, maxf, seed = sys.argv[2:8]
for r in repos:
    target = os.path.join(rdir, f"{r['name']}.git")
    if not os.path.isdir(target):
        print(f"  [skip] missing repo {target}", file=sys.stderr)
        continue
    outcsv = os.path.join(outdir, f"eval_{r['name']}.csv")
    subprocess.run([
        binpath,
        "-repo", target,
        "-sample", sample,
        "-max-files", maxf,
        "-seed", seed,
        "-bench", outcsv,
    ], check=True)
PY
}

cmd_fetch() {
    echo "==> [fetch] Ensuring stratified corpus is cached locally..."
    (cd "$REPO_ROOT" && "$GO_BIN" run ./internal/cmd/fetchbenchdata -repos-dir "$REPOS_DIR")
}

cmd_corpus() {
    mkdir -p "$RESULTS_DIR"
    local variants="${VARIANTS:-all}"
    echo "==> [corpus] Running repobench -corpus -variants $variants..."
    "$BUILD_DIR/repobench" \
        -corpus \
        -manifest "$SCRIPT_DIR/corpus.json" \
        -repos-dir "$REPOS_DIR" \
        -variants "$variants" \
        -bench "$RESULTS_DIR/corpus_${variants//,/_}.csv" \
        | tee "$RESULTS_DIR/corpus_${variants//,/_}.md"
}

cmd_synth() {
    cmd_fetch
    mkdir -p "$RESULTS_DIR"
    echo "==> [synth] Running Go comparison benchmark (BenchmarkCorpus)..."
    (cd "$REPO_ROOT/internal/benchmarks" && \
        "$GO_BIN" test -run=^$ -bench='^BenchmarkCorpus$' -benchtime="${SYNTH_TARGET_MS}ms" -count="$SYNTH_COUNT" . \
        | tee "$RESULTS_DIR/synth_go.txt")
}

cmd_meta() {
    mkdir -p "$RESULTS_DIR"
    echo "==> [meta] Recording environment and toolchain metadata to $RESULTS_DIR/meta.json..."
    python3 - "$RESULTS_DIR/meta.json" "$GO_BIN" "$CC_BIN" "$REPO_ROOT" "$SAMPLE_COMMITS" "$MAX_FILES" "$SEED" "$SYNTH_COUNT" "$SYNTH_TARGET_MS" <<'PY'
import datetime, json, platform, subprocess, sys

out_path, go_bin, cc_bin, repo_root, sample, maxf, seed, scount, starget = sys.argv[1:10]

def cmd_out(args):
    try:
        return subprocess.check_output(args, stderr=subprocess.STDOUT, text=True).strip().splitlines()[0]
    except Exception:
        return ""

cpu_model = ""
try:
    with open("/proc/cpuinfo") as f:
        for line in f:
            if line.lower().startswith("model name"):
                cpu_model = line.split(":", 1)[1].strip()
                break
except Exception:
    cpu_model = platform.processor()

go_ver = cmd_out([go_bin, "version"])
meta = {
    "timestamp_utc": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "os_arch": f"{platform.system().lower()}/{platform.machine()}",
    "cpu_model": cpu_model,
    "go_version": go_ver,
    "simd_enabled": ("go1.28" in go_ver or "go1.29" in go_ver),
    "gcc_version": cmd_out([cc_bin, "--version"]),
    "rustc_version": cmd_out(["rustc", "--version"]),
    "znkr_commit": cmd_out(["git", "-C", repo_root, "rev-parse", "--short", "HEAD"]),
    "sample_commits": int(sample),
    "max_files": int(maxf),
    "seed": int(seed),
    "synth_count": int(scount),
    "synth_target_ms": int(starget),
}
with open(out_path, "w") as f:
    json.dump(meta, f, indent=2)
print(json.dumps(meta, indent=2))
PY
}

cmd_micro() {
    mkdir -p "$RESULTS_DIR"
    echo "==> [micro] Running Go textdiff (Mixed/Buckets) and generic slice microbenchmarks with $($GO_BIN version)..."
    (cd "$REPO_ROOT" && \
        "$GO_BIN" test -run='^$' -bench='^Benchmark(Mixed|Buckets)$' -benchmem -benchtime="${SYNTH_TARGET_MS}ms" -count="$SYNTH_COUNT" ./textdiff \
        | tee "$RESULTS_DIR/micro_textdiff.txt")
    (cd "$REPO_ROOT" && \
        "$GO_BIN" test -run='^$' -bench='^BenchmarkGeneric' -benchmem -benchtime="${SYNTH_TARGET_MS}ms" -count="$SYNTH_COUNT" . \
        | tee "$RESULTS_DIR/micro_generic.txt")
}

cmd_report() {
    python3 "$SCRIPT_DIR/analyze.py" --results-dir "$RESULTS_DIR" --repos-json "$SCRIPT_DIR/repos.json"
}

cmd_notebook() {
    echo "==> [notebook] Executing plots/perf_report.ipynb against $RESULTS_DIR..."
    RESULTS_DIR="$RESULTS_DIR" REPOS_JSON="$SCRIPT_DIR/repos.json" \
        python3 -m nbconvert --to notebook --execute --inplace "$REPO_ROOT/plots/perf_report.ipynb"
}

cmd_sample() {
    python3 "$SCRIPT_DIR/sample_testdata.py" \
        --results-dir "$RESULTS_DIR" \
        --repos-json "$SCRIPT_DIR/repos.json" \
        --repos-dir "$REPOS_DIR" \
        --out "$SCRIPT_DIR/corpus.json"
}

case "${1:-all}" in
    build)    cmd_build ;;
    clone)    cmd_clone ;;
    meta)     cmd_meta ;;
    eval)     cmd_eval ;;
    corpus)   cmd_corpus ;;
    fetch)    cmd_fetch ;;
    synth)    cmd_synth ;;
    micro)    cmd_micro ;;
    sample)   cmd_sample ;;
    report)   cmd_report ;;
    notebook) cmd_notebook ;;
    all)
        cmd_build
        cmd_clone
        cmd_meta
        cmd_eval
        cmd_corpus
        cmd_synth
        cmd_micro
        cmd_report
        ;;
    *)
        echo "Usage: $0 {build|clone|meta|eval|corpus|fetch|synth|micro|sample|report|notebook|all}" >&2
        exit 1
        ;;
esac
