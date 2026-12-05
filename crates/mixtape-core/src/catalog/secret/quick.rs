//! Cheap substring tests the scanners run before a check, to skip lines the check can't
//! match. Each reads bytes once and allocates nothing.

/// A set of ASCII needles found in either case, with a table of the bytes they can start
/// with, so most positions are passed over with one lookup.
#[derive(Debug)]
pub(crate) struct Needles<const N: usize> {
    words: [&'static str; N],
    starts: [bool; 256],
}

impl<const N: usize> Needles<N> {
    /// `words` are ASCII, lower case and not empty.
    pub(crate) const fn new(words: [&'static str; N]) -> Self {
        let mut starts = [false; 256];
        let mut i = 0;
        while i < N {
            let first = words[i].as_bytes()[0];
            starts[first as usize] = true;
            starts[first.to_ascii_uppercase() as usize] = true;
            i += 1;
        }
        Self { words, starts }
    }

    /// Whether `hay` holds any of the needles, ASCII letters in either case.
    pub(crate) fn in_text(&self, hay: &str) -> bool {
        let h = hay.as_bytes();
        (0..h.len()).any(|i| {
            self.starts[usize::from(h[i])]
                && self.words.iter().any(|w| {
                    h.get(i..i + w.len())
                        .is_some_and(|s| s.eq_ignore_ascii_case(w.as_bytes()))
                })
        })
    }
}

/// Whether `text`, with every whitespace character (`char::is_whitespace`) taken out,
/// holds `needle`, without building that text. `needle` is ASCII, at least two bytes, and
/// has no repeated character (true of every caller's), so after a mismatch the only place
/// a match can restart is the character just read.
pub(crate) fn contains_squashed(text: &str, needle: &str) -> bool {
    let want = needle.as_bytes();
    debug_assert!(
        want.len() >= 2
            && needle.is_ascii()
            && want
                .iter()
                .enumerate()
                .all(|(i, c)| !want[i + 1..].contains(c))
    );
    let b = text.as_bytes();
    let mut at = 0;
    let mut i = 0;
    while i < b.len() {
        let x = b[i];
        if x.is_ascii() {
            i += 1;
            // The ASCII characters `char::is_whitespace` counts (it includes \x0B, which
            // `u8::is_ascii_whitespace` doesn't).
            if matches!(x, b' ' | b'\t' | b'\n' | 0x0B | 0x0C | b'\r') {
                continue;
            }
            if x == want[at] {
                at += 1;
                if at == want.len() {
                    return true;
                }
            } else {
                at = usize::from(x == want[0]);
            }
        } else {
            // A wider character: skipped if it's whitespace, and never part of the needle.
            let c = text[i..].chars().next().unwrap_or(' ');
            i += c.len_utf8();
            if !c.is_whitespace() {
                at = 0;
            }
        }
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn needles_are_found_in_either_case_and_nowhere_else() {
        const N: Needles<3> = Needles::new(["hook", "bearer ", "pw"]);
        for (hay, found) in [
            ("a WebHook here", true),
            ("BEARER x", true),
            ("bearer", false),
            ("DB_PW", true),
            ("p w", false),
            ("hoo", false),
            ("ünïcödé hoök", false),
            ("", false),
        ] {
            assert_eq!(N.in_text(hay), found, "{hay}");
        }
    }
}
