//! The headers every artifact answer carries, by where it is served, and the
//! fetch-metadata gate in front of the hub's preview.
//!
//! | Header | Hub preview `/a/…` | Public domain | Share link `/s/…` |
//! |---|---|---|---|
//! | `Content-Security-Policy` | `sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors 'self'` | none (the domain is the site's own origin) | the same sandbox, `frame-ancestors 'none'` |
//! | `X-Frame-Options` | `SAMEORIGIN` | none | `DENY` |
//! | `X-Content-Type-Options` | `nosniff` | `nosniff` | `nosniff` |
//! | `Referrer-Policy` | `strict-origin-when-cross-origin` | `strict-origin-when-cross-origin` | `no-referrer` (the token is in the path) |
//! | `X-Robots-Tag` | `noindex, nofollow` | the site's own, if it sets one | `noindex, nofollow` |
//! | `Cross-Origin-Resource-Policy` | `same-origin` | none | `same-origin` |
//! | `Permissions-Policy` | camera, microphone, geolocation off | the same | the same |
//!
//! The sandbox never grants `allow-same-origin`: an artifact's script runs in an opaque
//! origin, so it can't read the hub's cookies or storage, call the hub as the owner, or
//! reach another artifact's share link. Answers carry [`ArtifactResponse`], so the hub's
//! own `security_headers` leaves these alone; the artifact's page in the hub carries
//! [`FramesSelf`], which adds only `frame-src 'self'` to the hub's policy.

use axum::http::{HeaderMap, HeaderValue, header};

/// Where an artifact is served.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Surface {
    /// The owner's preview inside the hub, `/a/<site>/…`.
    Hub,
    /// A public artifact on a custom domain, through the public listener.
    Dedicated,
    /// A share link, `/s/<token>/…` on the share host.
    SharedPath,
}

/// Marks an artifact answer: the hub's `security_headers` must not replace its headers.
#[derive(Clone, Copy, Debug)]
pub struct ArtifactResponse;

/// Marks the hub page that frames an artifact's preview: the hub's policy plus
/// `frame-src 'self'`, and nothing else changed.
#[derive(Clone, Copy, Debug)]
pub struct FramesSelf;

pub const SANDBOX_HUB: &str =
    "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors 'self'";
pub const SANDBOX_SHARED: &str =
    "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors 'none'";
const PERMISSIONS: &str = "camera=(), microphone=(), geolocation=(), interest-cohort=()";

/// Sets the surface's headers on an answer (see the table above).
pub fn apply(surface: Surface, h: &mut HeaderMap) {
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    h.insert("permissions-policy", HeaderValue::from_static(PERMISSIONS));
    match surface {
        Surface::Hub => {
            h.insert(
                header::CONTENT_SECURITY_POLICY,
                HeaderValue::from_static(SANDBOX_HUB),
            );
            h.insert(
                header::X_FRAME_OPTIONS,
                HeaderValue::from_static("SAMEORIGIN"),
            );
            h.insert(
                header::REFERRER_POLICY,
                HeaderValue::from_static("strict-origin-when-cross-origin"),
            );
            h.insert(
                "x-robots-tag",
                HeaderValue::from_static("noindex, nofollow"),
            );
            h.insert(
                "cross-origin-resource-policy",
                HeaderValue::from_static("same-origin"),
            );
            h.insert(
                header::STRICT_TRANSPORT_SECURITY,
                HeaderValue::from_static("max-age=31536000"),
            );
        }
        Surface::Dedicated => {
            h.insert(
                header::REFERRER_POLICY,
                HeaderValue::from_static("strict-origin-when-cross-origin"),
            );
        }
        Surface::SharedPath => {
            h.insert(
                header::CONTENT_SECURITY_POLICY,
                HeaderValue::from_static(SANDBOX_SHARED),
            );
            h.insert(header::X_FRAME_OPTIONS, HeaderValue::from_static("DENY"));
            h.insert(
                header::REFERRER_POLICY,
                HeaderValue::from_static("no-referrer"),
            );
            h.insert(
                "x-robots-tag",
                HeaderValue::from_static("noindex, nofollow"),
            );
            h.insert(
                "cross-origin-resource-policy",
                HeaderValue::from_static("same-origin"),
            );
        }
    }
}

/// The fetch-metadata gate for the hub's preview: only the hub's own pages (or an address
/// typed into the bar) may load an artifact there. A request another site starts, even
/// one on the same site (another `*.ts.net` name), is refused; a client that sends no
/// fetch metadata (an old browser, curl) is let through, as the hub's other pages do.
#[must_use]
pub fn check(headers: &HeaderMap) -> bool {
    match headers.get("sec-fetch-site").and_then(|v| v.to_str().ok()) {
        None | Some("same-origin" | "none") => true,
        Some(_) => false,
    }
}

/// Whether a request is a navigation that may get the site's SPA fallback.
#[must_use]
pub fn wants_html(headers: &HeaderMap) -> bool {
    if let Some(dest) = headers.get("sec-fetch-dest").and_then(|v| v.to_str().ok()) {
        return matches!(dest, "document" | "iframe" | "frame");
    }
    headers
        .get(header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|a| a.contains("text/html"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn h(pairs: &[(&'static str, &'static str)]) -> HeaderMap {
        let mut m = HeaderMap::new();
        for (k, v) in pairs {
            m.insert(*k, HeaderValue::from_static(v));
        }
        m
    }

    #[test]
    fn the_gate_admits_only_the_hub_itself() {
        assert!(check(&h(&[])));
        assert!(check(&h(&[("sec-fetch-site", "same-origin")])));
        assert!(check(&h(&[("sec-fetch-site", "none")])));
        assert!(!check(&h(&[("sec-fetch-site", "cross-site")])));
        assert!(!check(&h(&[("sec-fetch-site", "same-site")])));
    }

    #[test]
    fn no_surface_ever_allows_same_origin() {
        for s in [Surface::Hub, Surface::Dedicated, Surface::SharedPath] {
            let mut m = HeaderMap::new();
            apply(s, &mut m);
            let csp = m
                .get(header::CONTENT_SECURITY_POLICY)
                .map_or("", |v| v.to_str().unwrap());
            assert!(!csp.contains("allow-same-origin"), "{s:?}");
            assert_eq!(m["x-content-type-options"], "nosniff");
        }
    }

    #[test]
    fn navigations_are_told_apart() {
        assert!(wants_html(&h(&[("sec-fetch-dest", "iframe")])));
        assert!(!wants_html(&h(&[("sec-fetch-dest", "script")])));
        assert!(wants_html(&h(&[("accept", "text/html,*/*")])));
        assert!(!wants_html(&h(&[("accept", "*/*")])));
    }
}
