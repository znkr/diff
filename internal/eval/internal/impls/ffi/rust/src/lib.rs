use std::cell::RefCell;
use std::fmt::Write;
use std::hint::black_box;
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::slice;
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

thread_local! {
    static REUSED_INPUT: RefCell<imara_diff::InternedInput<&'static str>> =
        RefCell::new(imara_diff::InternedInput::default());
    static REUSED_OUT: RefCell<String> = RefCell::new(String::new());
}

struct ClearGuard<'a>(&'a mut imara_diff::InternedInput<&'static str>);

impl Drop for ClearGuard<'_> {
    fn drop(&mut self) {
        self.0.clear();
    }
}

fn eval_imara(
    old_str: &str,
    new_str: &str,
    alg: imara_diff::Algorithm,
    postprocess: bool,
) -> (i64, i64) {
    // SAFETY: ClearGuard clears input on drop (including unwind), so 'static
    // borrows never outlive this call.
    let old_static: &'static str = unsafe { std::mem::transmute(old_str) };
    let new_static: &'static str = unsafe { std::mem::transmute(new_str) };

    REUSED_INPUT.with(|cell_in| {
        REUSED_OUT.with(|cell_out| {
            let mut input_ref = cell_in.borrow_mut();
            let guard = ClearGuard(&mut input_ref);
            let input = &mut *guard.0;
            let mut out = cell_out.borrow_mut();

            input.clear();
            out.clear();

            let t0 = Instant::now();
            input.update_before(imara_diff::TokenSource::tokenize(&black_box(old_static)));
            input.update_after(imara_diff::TokenSource::tokenize(&black_box(new_static)));
            let mut diff = imara_diff::Diff::compute(alg, input);
            if postprocess {
                diff.postprocess_lines(input);
            }
            let _ = write!(
                out,
                "{}",
                diff.unified_diff(
                    &imara_diff::BasicLineDiffPrinter(&input.interner),
                    imara_diff::UnifiedDiffConfig::default(),
                    input,
                )
            );
            black_box(out.as_str());
            let dt = t0.elapsed().as_nanos() as i64;
            let edits = count_edits(&out);
            (dt, edits)
        })
    })
}

fn eval_similar(old_str: &str, new_str: &str, alg: similar::Algorithm) -> (i64, i64) {
    REUSED_OUT.with(|cell_out| {
        let mut out = cell_out.borrow_mut();
        out.clear();

        let t0 = Instant::now();
        let diff = similar::TextDiff::configure()
            .algorithm(alg)
            .diff_lines(black_box(old_str), black_box(new_str));
        let _ = write!(out, "{}", diff.unified_diff().context_radius(3));
        black_box(out.as_str());
        let dt = t0.elapsed().as_nanos() as i64;
        let edits = count_edits(&out);
        (dt, edits)
    })
}

unsafe fn ptr_to_str<'a>(ptr: *const u8, len: usize) -> Option<&'a str> {
    let bytes = if len == 0 {
        &[]
    } else if ptr.is_null() {
        return None;
    } else {
        slice::from_raw_parts(ptr, len)
    };
    std::str::from_utf8(bytes).ok()
}

#[no_mangle]
pub unsafe extern "C" fn imara_eval_unified(
    old_ptr: *const u8,
    old_len: usize,
    new_ptr: *const u8,
    new_len: usize,
    algorithm: i32,
    postprocess: i32,
    out_edits: *mut i64,
) -> i64 {
    let res = catch_unwind(AssertUnwindSafe(|| {
        let alg = match algorithm {
            0 => imara_diff::Algorithm::Histogram,
            1 => imara_diff::Algorithm::Myers,
            2 => imara_diff::Algorithm::MyersMinimal,
            _ => return None,
        };
        let (Some(old_str), Some(new_str)) =
            (ptr_to_str(old_ptr, old_len), ptr_to_str(new_ptr, new_len))
        else {
            return None;
        };
        Some(eval_imara(old_str, new_str, alg, postprocess != 0))
    }));
    match res {
        Ok(Some((dt, edits))) => {
            if !out_edits.is_null() {
                *out_edits = edits;
            }
            dt
        }
        _ => {
            if !out_edits.is_null() {
                *out_edits = -1;
            }
            -1
        }
    }
}

#[no_mangle]
pub unsafe extern "C" fn similar_eval_unified(
    old_ptr: *const u8,
    old_len: usize,
    new_ptr: *const u8,
    new_len: usize,
    algorithm: i32,
    out_edits: *mut i64,
) -> i64 {
    let res = catch_unwind(AssertUnwindSafe(|| {
        let alg = match algorithm {
            0 => similar::Algorithm::Myers,
            1 => similar::Algorithm::Patience,
            _ => return None,
        };
        let (Some(old_str), Some(new_str)) =
            (ptr_to_str(old_ptr, old_len), ptr_to_str(new_ptr, new_len))
        else {
            return None;
        };
        Some(eval_similar(old_str, new_str, alg))
    }));
    match res {
        Ok(Some((dt, edits))) => {
            if !out_edits.is_null() {
                *out_edits = edits;
            }
            dt
        }
        _ => {
            if !out_edits.is_null() {
                *out_edits = -1;
            }
            -1
        }
    }
}
