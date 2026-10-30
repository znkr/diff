use std::fmt::Write;
use std::hint::black_box;
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::slice;
use std::str;
use std::time::Instant;

fn count_edits(unified: &str) -> i64 {
    let mut edits: i64 = 0;
    let mut in_hunk = false;
    for line in unified.lines() {
        if line.starts_with("@@") {
            in_hunk = true;
        } else if in_hunk && (line.starts_with('+') || line.starts_with('-')) {
            edits += 1;
        }
    }
    edits
}

unsafe fn ptr_to_str<'a>(ptr: *const u8, len: usize) -> Option<&'a str> {
    if len == 0 {
        Some("")
    } else if ptr.is_null() || len > isize::MAX as usize {
        None
    } else {
        let bytes = slice::from_raw_parts(ptr, len);
        str::from_utf8(bytes).ok()
    }
}

unsafe fn run_benchmark(
    old_ptr: *const u8,
    old_len: usize,
    new_ptr: *const u8,
    new_len: usize,
    draws: i32,
    out_ns: *mut i64,
    out_edits: *mut i64,
    f: impl FnOnce(&str, &str, &mut String, &mut [i64]) -> bool,
) -> i32 {
    let res = catch_unwind(AssertUnwindSafe(|| {
        if draws <= 0 || out_ns.is_null() {
            return None;
        }
        let (Some(old), Some(new)) =
            (ptr_to_str(old_ptr, old_len), ptr_to_str(new_ptr, new_len))
        else {
            return None;
        };
        let out_slice = slice::from_raw_parts_mut(out_ns, draws as usize);
        let mut out = String::new();
        if !f(old, new, &mut out, out_slice) {
            return None;
        }
        Some(count_edits(&out))
    }));
    match res {
        Ok(Some(edits)) => {
            if !out_edits.is_null() {
                *out_edits = edits;
            }
            draws
        }
        _ => {
            if !out_edits.is_null() {
                *out_edits = -1;
            }
            -1
        }
    }
}

fn benchmark_imara_impl(
    old: &str,
    new: &str,
    out: &mut String,
    out_ns: &mut [i64],
    alg: imara_diff::Algorithm,
    postprocess: bool,
) {
    let mut input = imara_diff::InternedInput::default();
    let mut run_once = |out: &mut String| {
        out.clear();
        let t0 = Instant::now();
        input.clear();
        input.update_before(imara_diff::TokenSource::tokenize(&black_box(old)));
        input.update_after(imara_diff::TokenSource::tokenize(&black_box(new)));
        let mut diff = imara_diff::Diff::compute(alg, &input);
        if postprocess {
            diff.postprocess_lines(&input);
        }
        let _ = write!(
            out,
            "{}",
            diff.unified_diff(
                &imara_diff::BasicLineDiffPrinter(&input.interner),
                imara_diff::UnifiedDiffConfig::default(),
                &input,
            )
        );
        black_box(out.as_str());
        t0.elapsed().as_nanos() as i64
    };

    // Warmup pass populates input and output buffer capacity.
    let _ = run_once(out);
    for slot in out_ns.iter_mut() {
        *slot = run_once(out);
    }
}

fn benchmark_similar_impl(
    old: &str,
    new: &str,
    out: &mut String,
    out_ns: &mut [i64],
    alg: similar::Algorithm,
) {
    let run_once = |out: &mut String| {
        out.clear();
        let t0 = Instant::now();
        let diff = similar::TextDiff::configure()
            .algorithm(alg)
            .diff_lines(black_box(old), black_box(new));
        let _ = write!(out, "{}", diff.unified_diff().context_radius(3));
        black_box(out.as_str());
        t0.elapsed().as_nanos() as i64
    };

    // Warmup pass populates output buffer capacity.
    let _ = run_once(out);
    for slot in out_ns.iter_mut() {
        *slot = run_once(out);
    }
}

#[no_mangle]
pub unsafe extern "C" fn benchmark_imara(
    old_ptr: *const u8,
    old_len: usize,
    new_ptr: *const u8,
    new_len: usize,
    algorithm: i32,
    postprocess: i32,
    draws: i32,
    out_ns: *mut i64,
    out_edits: *mut i64,
) -> i32 {
    run_benchmark(
        old_ptr,
        old_len,
        new_ptr,
        new_len,
        draws,
        out_ns,
        out_edits,
        |old, new, out, out_ns| {
            let alg = match algorithm {
                0 => imara_diff::Algorithm::Histogram,
                1 => imara_diff::Algorithm::Myers,
                2 => imara_diff::Algorithm::MyersMinimal,
                _ => return false,
            };
            benchmark_imara_impl(old, new, out, out_ns, alg, postprocess != 0);
            true
        },
    )
}

#[no_mangle]
pub unsafe extern "C" fn benchmark_similar(
    old_ptr: *const u8,
    old_len: usize,
    new_ptr: *const u8,
    new_len: usize,
    algorithm: i32,
    draws: i32,
    out_ns: *mut i64,
    out_edits: *mut i64,
) -> i32 {
    run_benchmark(
        old_ptr,
        old_len,
        new_ptr,
        new_len,
        draws,
        out_ns,
        out_edits,
        |old, new, out, out_ns| {
            let alg = match algorithm {
                0 => similar::Algorithm::Myers,
                1 => similar::Algorithm::Patience,
                _ => return false,
            };
            benchmark_similar_impl(old, new, out, out_ns, alg);
            true
        },
    )
}
