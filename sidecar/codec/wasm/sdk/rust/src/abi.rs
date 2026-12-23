//! The C ABI over linear memory: `alloc`/`free`, and the packed `u64`
//! every export and byte-returning import uses.
//!
//! There is no custom allocator. `alloc` is `Vec::with_capacity` with the
//! buffer forgotten, and `free` is `Vec::from_raw_parts` dropped, so the
//! bytes the host writes and the bytes a codec returns come from the same
//! global allocator as everything else in the module. One allocator means
//! one accounting the `memory_limit_pages` cap applies to.
//!
//! The pointer casts below are 32-bit by construction of the ABI. They
//! compile on a 64-bit host so a plug-in crate can `cargo test` its codec
//! there, but nothing on the host calls them: the pointer-taking exports
//! only make sense inside a wasm32 instance.

/// Packs a region into the `(ptr << 32) | len` the ABI returns.
pub fn pack(ptr: u32, len: u32) -> u64 {
    ((ptr as u64) << 32) | (len as u64)
}

/// The inverse of `pack`.
pub fn unpack(packed: u64) -> (u32, u32) {
    ((packed >> 32) as u32, packed as u32)
}

/// Allocates `len` bytes the host will write; the `alloc` export.
pub fn alloc(len: u32) -> u32 {
    let mut buf = Vec::<u8>::with_capacity(len as usize);
    let ptr = buf.as_mut_ptr();
    std::mem::forget(buf);
    ptr as usize as u32
}

/// Releases a region of `len` bytes that `alloc` or `give` handed out;
/// the `free` export.
///
/// # Safety
/// `ptr` must come from `alloc(len)` or from a `give` of `len` bytes, and
/// must not be freed twice. The host holds that contract.
pub unsafe fn free(ptr: u32, len: u32) {
    drop(Vec::from_raw_parts(ptr as usize as *mut u8, 0, len as usize));
}

/// Hands `bytes` to the host as a packed region the host frees with
/// `free(ptr, len)`. Empty bytes are the packed `0`, which the ABI reads
/// as "no output".
pub fn give(bytes: Vec<u8>) -> u64 {
    if bytes.is_empty() {
        return 0;
    }
    // into_boxed_slice makes capacity == len, which `free` relies on to
    // rebuild the Vec with the layout the allocator handed out.
    let boxed = bytes.into_boxed_slice();
    let len = boxed.len() as u32;
    let ptr = Box::into_raw(boxed) as *mut u8 as usize as u32;
    pack(ptr, len)
}

/// Takes ownership of a region a host import returned. The host allocated
/// it through our `alloc`, so the buffer is a Vec of `len` bytes and
/// dropping it is the `free` the ABI asks for.
///
/// # Safety
/// `packed` must be the untouched return value of a host import.
pub unsafe fn take(packed: u64) -> Vec<u8> {
    let (ptr, len) = unpack(packed);
    if packed == 0 {
        return Vec::new();
    }
    Vec::from_raw_parts(ptr as usize as *mut u8, len as usize, len as usize)
}

/// Views the region the host passed to an export, without copying. The
/// host frees it after the export returns, so the slice must not outlive
/// the call.
///
/// # Safety
/// `(ptr, len)` must be the arguments of the export in progress.
pub unsafe fn borrow<'a>(ptr: u32, len: u32) -> &'a [u8] {
    if len == 0 {
        return &[];
    }
    std::slice::from_raw_parts(ptr as usize as *const u8, len as usize)
}

/// Standard base64 with padding, as RewriteResult carries its bytes.
/// Written out here: it is twenty lines, and the SDK's dependency list
/// is part of what a plug-in author audits.
pub fn base64(bytes: &[u8]) -> String {
    const ALPHABET: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(bytes.len().div_ceil(3) * 4);
    for chunk in bytes.chunks(3) {
        let n = (u32::from(chunk[0]) << 16)
            | (chunk.get(1).copied().map_or(0, u32::from) << 8)
            | chunk.get(2).copied().map_or(0, u32::from);
        out.push(ALPHABET[(n >> 18) as usize & 63] as char);
        out.push(ALPHABET[(n >> 12) as usize & 63] as char);
        out.push(if chunk.len() > 1 { ALPHABET[(n >> 6) as usize & 63] as char } else { '=' });
        out.push(if chunk.len() > 2 { ALPHABET[n as usize & 63] as char } else { '=' });
    }
    out
}

/// The inverse of `base64`. `None` for text that is not standard base64
/// with padding.
pub fn from_base64(text: &str) -> Option<Vec<u8>> {
    let text = text.as_bytes();
    if text.len() % 4 != 0 {
        return None;
    }

    let mut out = Vec::with_capacity(text.len() / 4 * 3);
    let last = text.len() / 4;
    for (i, chunk) in text.chunks(4).enumerate() {
        let pad = chunk.iter().rev().take_while(|c| **c == b'=').count();
        if pad > 2 || (pad > 0 && i + 1 != last) {
            return None;
        }

        let mut n = 0u32;
        for c in &chunk[..4 - pad] {
            n = (n << 6) | sextet(*c)?;
        }
        n <<= 6 * pad;

        // Bits the padding drops must be zero.
        if n & ((1 << (8 * pad)) - 1) != 0 {
            return None;
        }
        out.extend_from_slice(&n.to_be_bytes()[1..4 - pad]);
    }
    Some(out)
}

fn sextet(c: u8) -> Option<u32> {
    let n = match c {
        b'A'..=b'Z' => c - b'A',
        b'a'..=b'z' => c - b'a' + 26,
        b'0'..=b'9' => c - b'0' + 52,
        b'+' => 62,
        b'/' => 63,
        _ => return None,
    };
    Some(u32::from(n))
}
