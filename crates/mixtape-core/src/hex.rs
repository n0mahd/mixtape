//! Canonical hex encoding, decoding, and validation primitives.

const LOWER_HEX: &[u8; 16] = b"0123456789abcdef";

const fn nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

/// Encodes `bytes` as lowercase hexadecimal.
#[must_use]
pub fn hex_encode(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(LOWER_HEX[(b >> 4) as usize] as char);
        out.push(LOWER_HEX[(b & 0x0f) as usize] as char);
    }
    out
}

/// Decodes a hex string of exact byte length `N` (case-insensitive ASCII hex).
#[must_use]
pub fn hex_decode_array<const N: usize>(s: &str) -> Option<[u8; N]> {
    let bytes = s.as_bytes();
    let (pairs, rem) = bytes.as_chunks::<2>();
    if pairs.len() != N || !rem.is_empty() {
        return None;
    }
    let mut out = [0u8; N];
    for (slot, &[hi, lo]) in out.iter_mut().zip(pairs) {
        *slot = (nibble(hi)? << 4) | nibble(lo)?;
    }
    Some(out)
}

/// Decodes a 64-character ASCII hex string into 32 bytes (e.g., a SHA-256 digest).
#[must_use]
pub fn hex_decode_32(s: &str) -> Option<[u8; 32]> {
    hex_decode_array::<32>(s)
}

/// Returns `true` if `s` has exact length `len` and consists solely of lowercase ASCII
/// hex digits (`0-9`, `a-f`).
#[must_use]
pub fn is_hex(s: &str, len: usize) -> bool {
    s.len() == len
        && s.bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

/// Returns `true` if `s` has exact length `len` and consists solely of ASCII hex digits
/// (either case: `0-9`, `a-f`, `A-F`).
#[must_use]
pub fn is_ascii_hex(s: &str, len: usize) -> bool {
    s.len() == len && s.bytes().all(|b| b.is_ascii_hexdigit())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn encode_and_decode_round_trip() {
        let bytes = [
            0x00, 0x01, 0x0f, 0x10, 0xab, 0xcd, 0xef, 0xff, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc,
            0xde, 0xf0, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0xfe, 0xdc, 0xba, 0x98,
            0x76, 0x54, 0x32, 0x10,
        ];
        let encoded = hex_encode(&bytes);
        assert_eq!(encoded.len(), 64);
        assert!(is_hex(&encoded, 64));
        assert!(is_ascii_hex(&encoded, 64));
        assert_eq!(hex_decode_32(&encoded), Some(bytes));
        assert_eq!(hex_decode_32(&encoded.to_ascii_uppercase()), Some(bytes));
        assert!(!is_hex(&encoded.to_ascii_uppercase(), 64));
        assert!(is_ascii_hex(&encoded.to_ascii_uppercase(), 64));
    }

    #[test]
    fn decode_rejects_bad_length_and_non_hex() {
        assert_eq!(hex_decode_32(""), None);
        assert_eq!(hex_decode_32(&"a".repeat(63)), None);
        assert_eq!(hex_decode_32(&"a".repeat(65)), None);
        assert_eq!(hex_decode_32(&format!("{}zz", "a".repeat(62))), None);
        assert_eq!(hex_decode_array::<2>("+1ab"), None);
    }
}
