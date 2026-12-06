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
//! | `Cross-Origin-Resource-Policy` | `same-origin`; `cross-origin` under a preview grant | none | `cross-origin` |
//! | `Access-Control-Allow-Origin` | `null` under a preview grant, asked from `null` | none | `null`, asked from `null` |
//! | `Cache-Control` | `private, no-store` | the site's own, else by version | `private, no-store` |
//! | `Permissions-Policy` | camera, microphone, geolocation off | the same | the same |
//!
//! The sandbox never grants `allow-same-origin`: an artifact's script runs in an opaque
//! origin, so it can't read the hub's cookies or storage, call the hub as the owner, or
//! reach another artifact's share link. Answers carry [`ArtifactResponse`], so the hub's
//! own `security_headers` leaves these alone; the artifact's page in the hub carries
//! [`FramesSelf`], which adds only `frame-src 'self'` to the hub's policy.
//!
//! Because that origin is opaque, a preview's own stylesheet, script, image or
//! `fetch('./data.json')` reaches the hub as `Sec-Fetch-Site: cross-site` from `Origin:
//! null`, exactly as another site's would. So the hub's preview is served two ways
//! ([`hub_request`]): `/a/<site>/…` takes only a navigation the hub itself starts (or a
//! client without fetch metadata) and sends a browser on to `/a/~<grant>/<site>/…`, where
//! a grant signed for that one site ([`super::share::make_preview_grant`]) admits the
//! sandbox's subresources and nothing from a real web origin. A hub page's `<script
//! src="/a/…">` is refused either way. A share link's token is the same kind of
//! capability, so its files are open to the sandbox too ([`open_to_sandbox`]).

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
                HeaderValue::from_static("cross-origin"),
            );
        }
    }
}

/// Opens an answer to the sandboxed page that asked for it: `cross-origin` resource
/// policy, so the browser hands a no-cors stylesheet, script or image to the opaque
/// origin, and `Access-Control-Allow-Origin: null` when the request came from one, so its
/// `fetch` can read the answer. Never with credentials. Only for a request that already
/// holds a capability in its path (a preview grant, a share token).
pub fn open_to_sandbox(req: &HeaderMap, h: &mut HeaderMap) {
    h.insert(
        "cross-origin-resource-policy",
        HeaderValue::from_static("cross-origin"),
    );
    if req.get(header::ORIGIN).is_some_and(|o| o == "null") {
        h.insert(
            header::ACCESS_CONTROL_ALLOW_ORIGIN,
            HeaderValue::from_static("null"),
        );
    }
    h.append(header::VARY, HeaderValue::from_static("Origin"));
}

/// What the hub's preview does with a request.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum HubAdmit {
    /// Serve it as it is.
    Serve,
    /// Serve it, opened to the sandbox ([`open_to_sandbox`]): it holds a grant.
    ServeToSandbox,
    /// A navigation from the hub without a grant: send it to the granted address.
    Grant,
    /// Refuse it.
    Refuse,
}

/// The fetch-metadata gate for the hub's preview, `granted` when the path holds a valid
/// grant for the site it names, on `host` (the request's own `Host`).
///
/// Without a grant, only a navigation (`document`, `iframe`, `frame`) the hub's own pages
/// start, or an address typed into the bar, is let in, and sent on to the granted address;
/// a request another site starts, even one on the same site (another `*.ts.net` name), and
/// a hub page's subresource are refused. A client that sends no fetch metadata (an old
/// browser, curl) is served, as the hub's other pages are.
///
/// With a grant, the sandbox's own requests (cross-site, from `Origin: null`) are let in;
/// a request from any real origin but the hub's own is still refused.
#[must_use]
pub fn hub_request(headers: &HeaderMap, granted: bool, host: &str) -> HubAdmit {
    let get = |name: &str| headers.get(name).and_then(|v| v.to_str().ok());
    if granted {
        return match headers.get(header::ORIGIN) {
            None => HubAdmit::ServeToSandbox,
            Some(o) if o == "null" => HubAdmit::ServeToSandbox,
            Some(o) => {
                let o = o.to_str().unwrap_or_default();
                let own = o
                    .strip_prefix("https://")
                    .or_else(|| o.strip_prefix("http://"))
                    .is_some_and(|h| !host.is_empty() && h.eq_ignore_ascii_case(host));
                if own {
                    HubAdmit::ServeToSandbox
                } else {
                    HubAdmit::Refuse
                }
            }
        };
    }
    let Some(site) = get("sec-fetch-site") else {
        return HubAdmit::Serve;
    };
    let navigation = matches!(get("sec-fetch-dest"), Some("document" | "iframe" | "frame"));
    if navigation && matches!(site, "same-origin" | "none") {
        HubAdmit::Grant
    } else {
        HubAdmit::Refuse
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
    fn the_gate_admits_only_the_hub_itself_without_a_grant() {
        let check = |p: &[(&'static str, &'static str)]| hub_request(&h(p), false, "hub.test");
        assert_eq!(check(&[]), HubAdmit::Serve);
        for site in ["same-origin", "none"] {
            for dest in ["document", "iframe", "frame"] {
                assert_eq!(
                    check(&[("sec-fetch-site", site), ("sec-fetch-dest", dest)]),
                    HubAdmit::Grant,
                    "{site} {dest}"
                );
            }
        }
        for (site, dest) in [
            ("same-origin", "script"),
            ("same-origin", "style"),
            ("same-origin", "image"),
            ("same-origin", "empty"),
            ("same-origin", "worker"),
            ("cross-site", "document"),
            ("cross-site", "script"),
            ("same-site", "iframe"),
        ] {
            assert_eq!(
                check(&[("sec-fetch-site", site), ("sec-fetch-dest", dest)]),
                HubAdmit::Refuse,
                "{site} {dest}"
            );
        }
        assert_eq!(
            check(&[("sec-fetch-site", "same-origin")]),
            HubAdmit::Refuse
        );
    }

    #[test]
    fn a_grant_admits_the_sandbox_and_the_hub_but_no_other_origin() {
        let check = |p: &[(&'static str, &'static str)]| hub_request(&h(p), true, "hub.test");
        let sandbox = [
            ("sec-fetch-site", "cross-site"),
            ("sec-fetch-dest", "script"),
        ];
        assert_eq!(check(&sandbox), HubAdmit::ServeToSandbox);
        assert_eq!(
            check(&[("sec-fetch-site", "cross-site"), ("origin", "null")]),
            HubAdmit::ServeToSandbox
        );
        assert_eq!(
            check(&[("origin", "https://hub.test")]),
            HubAdmit::ServeToSandbox
        );
        for o in [
            "https://evil.example",
            "https://hub.test.evil.example",
            "nonsense",
        ] {
            let mut m = h(&[("sec-fetch-site", "cross-site")]);
            m.insert("origin", HeaderValue::from_static(o));
            assert_eq!(hub_request(&m, true, "hub.test"), HubAdmit::Refuse, "{o}");
        }
    }

    #[test]
    fn opened_to_the_sandbox_without_credentials() {
        let mut out = HeaderMap::new();
        apply(Surface::Hub, &mut out);
        assert_eq!(out["cross-origin-resource-policy"], "same-origin");
        open_to_sandbox(&h(&[("origin", "null")]), &mut out);
        assert_eq!(out["cross-origin-resource-policy"], "cross-origin");
        assert_eq!(out["access-control-allow-origin"], "null");
        assert!(!out.contains_key("access-control-allow-credentials"));
        let mut out = HeaderMap::new();
        open_to_sandbox(&h(&[]), &mut out);
        assert!(!out.contains_key("access-control-allow-origin"));
        let mut shared = HeaderMap::new();
        apply(Surface::SharedPath, &mut shared);
        assert_eq!(shared["cross-origin-resource-policy"], "cross-origin");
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
