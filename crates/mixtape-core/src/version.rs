//! Compile-time `MIXTAPE_VERSION` stamping and strict pure-Rust semantic version parsing
//! and ordering (no I/O, no external dependencies).

use std::cmp::Ordering;
use std::fmt;

/// Compile-time version of this Mixtape build, preferring `MIXTAPE_VERSION` (stamped by
/// release builds from the `v*` git tag) and falling back to `CARGO_PKG_VERSION`.
///
/// Any surrounding whitespace and a single leading `v` or `V` are stripped.
#[must_use]
pub fn current_version() -> &'static str {
    resolve_version(option_env!("MIXTAPE_VERSION"), env!("CARGO_PKG_VERSION"))
}

/// Pure helper backing [`current_version`] for deterministic testing.
#[must_use]
pub fn resolve_version<'a>(stamped: Option<&'a str>, fallback: &'a str) -> &'a str {
    stamped
        .map(str::trim)
        .map(|v| {
            v.strip_prefix('v')
                .or_else(|| v.strip_prefix('V'))
                .unwrap_or(v)
        })
        .filter(|v| !v.is_empty())
        .unwrap_or(fallback)
}

/// Strips surrounding whitespace and a single optional leading `v`/`V` for consistent
/// display version strings (`"0.1.5"`).
#[must_use]
pub fn normalize_version_display(raw: &str) -> String {
    let trimmed = raw.trim();
    trimmed
        .strip_prefix('v')
        .or_else(|| trimmed.strip_prefix('V'))
        .unwrap_or(trimmed)
        .to_owned()
}

/// Strict numeric `MAJOR.MINOR.PATCH` semantic version with optional pre-release identifier.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SemVer {
    pub major: u64,
    pub minor: u64,
    pub patch: u64,
    pub pre: Option<String>,
}

impl fmt::Display for SemVer {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}.{}.{}", self.major, self.minor, self.patch)?;
        if let Some(pre) = &self.pre {
            write!(f, "-{pre}")?;
        }
        Ok(())
    }
}

/// Parses a strict `MAJOR.MINOR.PATCH[-prerelease][+build]` version string, stripping an
/// optional single leading `v` or `V`.
///
/// Rejects whitespace, control characters, missing or extra core components, empty
/// identifiers, leading zeros on multi-digit numeric core or numeric pre-release
/// identifiers (per `SemVer` 2.0), and invalid pre-release/build characters.
#[must_use]
pub fn parse_semver(raw: &str) -> Option<SemVer> {
    if raw.is_empty() || raw.chars().any(|c| c.is_control() || c.is_whitespace()) {
        return None;
    }
    let without_v = raw
        .strip_prefix('v')
        .or_else(|| raw.strip_prefix('V'))
        .unwrap_or(raw);
    let (without_build, build) = match without_v.split_once('+') {
        Some((head, b)) => (head, Some(b)),
        None => (without_v, None),
    };
    if let Some(b) = build
        && (b.is_empty()
            || !b.split('.').all(|id| {
                !id.is_empty() && id.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'-')
            }))
    {
        return None;
    }
    let (core, pre) = match without_build.split_once('-') {
        Some((c, p)) => (c, Some(p)),
        None => (without_build, None),
    };
    if let Some(p) = pre
        && (p.is_empty() || !p.split('.').all(is_valid_prerelease_id))
    {
        return None;
    }
    let mut parts = core.split('.');
    let major = parse_numeric_part(parts.next()?)?;
    let minor = parse_numeric_part(parts.next()?)?;
    let patch = parse_numeric_part(parts.next()?)?;
    if parts.next().is_some() {
        return None;
    }
    Some(SemVer {
        major,
        minor,
        patch,
        pre: pre.map(str::to_owned),
    })
}

fn is_valid_prerelease_id(id: &str) -> bool {
    if id.is_empty() || !id.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'-') {
        return false;
    }
    if id.bytes().all(|b| b.is_ascii_digit()) {
        return !(id.len() > 1 && id.starts_with('0'));
    }
    true
}

fn parse_numeric_part(part: &str) -> Option<u64> {
    if part.is_empty() || !part.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    if part.len() > 1 && part.starts_with('0') {
        return None;
    }
    part.parse::<u64>().ok()
}

fn cmp_prerelease(a: &str, b: &str) -> Ordering {
    let mut a_ids = a.split('.');
    let mut b_ids = b.split('.');
    loop {
        match (a_ids.next(), b_ids.next()) {
            (None, None) => return Ordering::Equal,
            (None, Some(_)) => return Ordering::Less,
            (Some(_), None) => return Ordering::Greater,
            (Some(ai), Some(bi)) => {
                let ord = match (parse_numeric_part(ai), parse_numeric_part(bi)) {
                    (Some(an), Some(bn)) => an.cmp(&bn),
                    (Some(_), None) => Ordering::Less,
                    (None, Some(_)) => Ordering::Greater,
                    (None, None) => ai.cmp(bi),
                };
                if ord != Ordering::Equal {
                    return ord;
                }
            }
        }
    }
}

impl Ord for SemVer {
    fn cmp(&self, other: &Self) -> Ordering {
        (self.major, self.minor, self.patch)
            .cmp(&(other.major, other.minor, other.patch))
            .then_with(|| match (&self.pre, &other.pre) {
                (None, None) => Ordering::Equal,
                (None, Some(_)) => Ordering::Greater,
                (Some(_), None) => Ordering::Less,
                (Some(a), Some(b)) => cmp_prerelease(a, b),
            })
    }
}

impl PartialOrd for SemVer {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

/// Returns `true` iff both `current` and `candidate` parse as valid semver strings and
/// `candidate` is strictly newer than `current` (equal or older tags never offer a downgrade).
#[must_use]
pub fn is_newer(current: &str, candidate: &str) -> bool {
    match (parse_semver(current), parse_semver(candidate)) {
        (Some(cur), Some(cand)) => cand > cur,
        _ => false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn resolve_version_prefers_non_empty_stamped_and_strips_v() {
        assert_eq!(resolve_version(None, "0.1.0"), "0.1.0");
        assert_eq!(resolve_version(Some(""), "0.1.0"), "0.1.0");
        assert_eq!(resolve_version(Some("   "), "0.1.0"), "0.1.0");
        assert_eq!(resolve_version(Some("v"), "0.1.0"), "0.1.0");
        assert_eq!(resolve_version(Some("v0.1.4"), "0.1.0"), "0.1.4");
        assert_eq!(
            resolve_version(Some(" V0.2.0-rc.1 "), "0.1.0"),
            "0.2.0-rc.1"
        );
        assert_eq!(resolve_version(Some("0.1.5"), "0.1.0"), "0.1.5");
        assert_ne!(current_version(), "");
        assert!(parse_semver(current_version()).is_some());
    }

    #[test]
    fn semver_ordering_and_no_downgrade() {
        assert!(is_newer("0.1.3", "0.1.4"));
        assert!(is_newer("v0.1.3", "v0.1.4"));
        assert!(is_newer("0.1.9", "0.1.10"));
        assert!(is_newer("0.1.4-rc.1", "0.1.4-rc.2"));
        assert!(is_newer("0.1.4-rc.2", "0.1.4-rc.10"));
        assert!(is_newer("0.1.4-rc.1", "0.1.4"));
        assert!(is_newer("0.1.4-alpha", "0.1.4-alpha.1"));
        assert!(is_newer("0.1.4-1", "0.1.4-alpha"));

        // Equal or older never offer an update (no downgrade).
        assert!(!is_newer("0.1.4", "0.1.4"));
        assert!(!is_newer("v0.1.4", "0.1.4+build.7"));
        assert!(!is_newer("0.1.4", "0.1.3"));
        assert!(!is_newer("0.1.10", "0.1.9"));
        assert!(!is_newer("0.1.4", "0.1.4-rc.1"));

        // Malformed versions fail closed.
        assert!(!is_newer("0.1.3", "latest"));
        assert!(!is_newer("0.1.3", "0.1"));
        assert!(!is_newer("0.1.3", "0.1.4.1"));
        assert!(!is_newer("0.1.3", "vv0.1.4"));
        assert!(!is_newer("0.1.3", "0.1.4 "));
        assert!(!is_newer("0.1.3", "0.1.4-"));
        assert!(!is_newer("0.1.3", "0.1.4+"));
        assert!(!is_newer("0.1.3", "0.1.4-rc..1"));
        assert!(!is_newer("bad", "0.1.4"));
    }

    #[test]
    fn semver_display_and_normalize() {
        let v = parse_semver("v1.2.3-rc.1+abc").unwrap();
        assert_eq!(v.to_string(), "1.2.3-rc.1");
        assert_eq!(normalize_version_display(" v0.1.5 "), "0.1.5");
        assert_eq!(normalize_version_display("V0.1.5"), "0.1.5");
    }

    #[test]
    fn semver_rejects_leading_zeros_per_semver_2() {
        // Multi-digit numeric core components with leading zeros are invalid.
        for bad in [
            "01.2.3",
            "1.02.3",
            "1.2.03",
            "00.0.0",
            "v01.2.3",
            "1.0.0-01",
            "1.0.0-00",
            "1.0.0-rc.01",
            "1.0.0-alpha.007",
        ] {
            assert!(
                parse_semver(bad).is_none(),
                "expected leading-zero semver {bad:?} to be rejected"
            );
        }

        // Single-digit zero, alphanumeric pre-release IDs starting with 0, and build metadata
        // with leading zeros remain valid per SemVer 2.0.
        assert_eq!(
            parse_semver("0.0.0"),
            Some(SemVer {
                major: 0,
                minor: 0,
                patch: 0,
                pre: None,
            })
        );
        assert_eq!(
            parse_semver("1.0.0-0"),
            Some(SemVer {
                major: 1,
                minor: 0,
                patch: 0,
                pre: Some("0".to_owned()),
            })
        );
        assert_eq!(
            parse_semver("1.0.0-rc.0"),
            Some(SemVer {
                major: 1,
                minor: 0,
                patch: 0,
                pre: Some("rc.0".to_owned()),
            })
        );
        assert_eq!(
            parse_semver("1.0.0-01a"),
            Some(SemVer {
                major: 1,
                minor: 0,
                patch: 0,
                pre: Some("01a".to_owned()),
            })
        );
        assert_eq!(
            parse_semver("1.0.0+001"),
            Some(SemVer {
                major: 1,
                minor: 0,
                patch: 0,
                pre: None,
            })
        );

        // Eq and Ord agree for every valid parsed pair.
        let a = parse_semver("1.0.0-1").unwrap();
        let b = parse_semver("1.0.0-01a").unwrap();
        assert_ne!(a, b);
        assert_eq!(a.cmp(&b), Ordering::Less);
    }
}
