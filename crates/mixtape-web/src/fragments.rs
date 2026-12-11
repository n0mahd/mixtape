//! The parts of a page a background save changed, sent back in the save's own answer.
//!
//! The page script (`static/optimistic.js`) names, on its POST, the page it is on
//! (`X-Mixtape-Page`), the elements it will draw again (`X-Mixtape-Fragments`, ids) and the
//! skill rows whose drawers it has open (`X-Mixtape-Open`, `<home>/<name>`). After the
//! change, the hub draws that page exactly as a `GET` would (same handler, same session)
//! and puts only those elements into the JSON answer ([`crate::change::Done`]), so the
//! page needs no second, whole-page request. Only the pages that have such forms are drawn
//! here; for anything else the answer carries no fragments and the script reads the page
//! again as before.

use std::collections::BTreeMap;

use axum::body::Body;
use axum::extract::Request;
use axum::http::{HeaderMap, HeaderValue, Method, header};
use axum::routing::get;
use tower::ServiceExt as _;

use crate::AppState;

/// Set on the hub's own drawing of a page for its fragments: the page then leaves
/// one-time things (a notice) for the owner's next real page.
pub(crate) const INTERNAL: &str = "x-mixtape-fragments-render";

/// The rows a page script has open, so their drawers are drawn whole (not lazily).
#[derive(Clone, Debug, Default)]
pub(crate) struct Open(pub Vec<String>);

/// Most elements one answer carries.
const MAX_IDS: usize = 64;
/// Largest page drawn for fragments (a big store's Skills list is well under this).
const MAX_PAGE: usize = 16 * 1024 * 1024;

fn header<'a>(headers: &'a HeaderMap, name: &str) -> &'a str {
    headers
        .get(name)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default()
}

/// An element id or row key as the pages write them.
fn plain(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 200
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'/'))
}

/// What the page script asked for, if anything.
fn wanted(headers: &HeaderMap) -> Option<(String, Vec<String>, Vec<String>)> {
    let page = header(headers, "x-mixtape-page");
    // Only an address on this hub, unchanged by the check that keeps it there.
    if page.is_empty() || crate::auth::safe_next(page) != page {
        return None;
    }
    let ids: Vec<String> = header(headers, "x-mixtape-fragments")
        .split_whitespace()
        .filter(|id| plain(id))
        .take(MAX_IDS)
        .map(ToOwned::to_owned)
        .collect();
    if ids.is_empty() {
        return None;
    }
    let open = header(headers, "x-mixtape-open")
        .split_whitespace()
        .filter(|k| plain(k))
        .take(1000)
        .map(ToOwned::to_owned)
        .collect();
    Some((page.to_owned(), ids, open))
}

/// Draws the page the script is on and returns the elements it asked for, by id. `None`
/// when it asked for nothing, or for a page drawn only by a whole-page read.
pub(crate) async fn render(s: &AppState, headers: &HeaderMap) -> Option<BTreeMap<String, String>> {
    let (page, ids, open) = wanted(headers)?;
    let pages = axum::Router::new()
        .route("/skills", get(crate::skills))
        .route("/skills/updates", get(crate::updates::list))
        .route("/skills/{home}/{name}", get(crate::skill_detail))
        .route("/instructions", get(crate::instructions_manage::list))
        .route(
            "/instructions/{scope}/{file}",
            get(crate::instructions_manage::detail),
        )
        .route("/hooks", get(crate::hooks))
        .route("/cookies", get(crate::cookies::pages::page))
        .route("/browser-signins", get(crate::cookies::pages::page))
        .with_state(s.clone());
    let mut req = Request::builder()
        .method(Method::GET)
        .uri(&page)
        .body(Body::empty())
        .ok()?;
    // The same reader: the session cookie, host, user agent and login header, nothing else.
    for name in [header::COOKIE, header::HOST, header::USER_AGENT] {
        if let Some(v) = headers.get(&name) {
            req.headers_mut().insert(name, v.clone());
        }
    }
    if let Some(v) = headers.get("tailscale-user-login") {
        req.headers_mut().insert("tailscale-user-login", v.clone());
    }
    req.headers_mut()
        .insert(INTERNAL, HeaderValue::from_static("1"));
    req.extensions_mut().insert(Open(open));
    let res = pages.oneshot(req).await.ok()?;
    if !res.status().is_success() {
        return None;
    }
    let bytes = axum::body::to_bytes(res.into_body(), MAX_PAGE).await.ok()?;
    let html = std::str::from_utf8(&bytes).ok()?;
    let found: BTreeMap<String, String> = ids
        .into_iter()
        .filter_map(|id| extract(html, &id).map(|el| (id, el.to_owned())))
        .collect();
    Some(found)
}

const VOID: &[&str] = &[
    "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "source", "track",
    "wbr",
];

/// Whether `rest` starts with tag name `name` followed by the end of a name.
fn names(rest: &str, name: &str) -> bool {
    rest.len() > name.len()
        && rest[..name.len()].eq_ignore_ascii_case(name)
        && matches!(
            rest.as_bytes()[name.len()],
            b' ' | b'\t' | b'\n' | b'\r' | b'>' | b'/'
        )
}

/// The element with `id="<id>"` in a page the hub drew, start tag to end tag. The hub's
/// templates close every element they open and askama escapes every `<` in text and
/// attributes, so counting the element's own name in and out finds its end.
#[must_use]
pub fn extract<'a>(html: &'a str, id: &str) -> Option<&'a str> {
    let needle = format!(" id=\"{id}\"");
    let at = html.find(&needle)?;
    let start = html[..at].rfind('<')?;
    let name_end = html[start + 1..]
        .find(|c: char| c.is_ascii_whitespace() || c == '>' || c == '/')
        .map(|n| start + 1 + n)?;
    let name = &html[start + 1..name_end];
    if name.is_empty() || !name.bytes().all(|b| b.is_ascii_alphanumeric()) {
        return None;
    }
    let open_end = start + html[start..].find('>')? + 1;
    if VOID.iter().any(|v| v.eq_ignore_ascii_case(name)) {
        return Some(&html[start..open_end]);
    }
    let mut depth = 1usize;
    let mut pos = open_end;
    while let Some(off) = html[pos..].find('<') {
        let tag = pos + off;
        let rest = &html[tag + 1..];
        if rest.starts_with("!--") {
            pos = tag + rest.find("-->")? + 4;
            continue;
        }
        if let Some(close) = rest.strip_prefix('/')
            && names(close, name)
        {
            depth -= 1;
            let end = tag + html[tag..].find('>')? + 1;
            if depth == 0 {
                return Some(&html[start..end]);
            }
            pos = end;
            continue;
        }
        if names(rest, name) {
            let end = tag + html[tag..].find('>')? + 1;
            if !html[..end].ends_with("/>") {
                depth += 1;
            }
            pos = end;
            continue;
        }
        pos = tag + 1;
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn an_element_is_cut_out_whole_with_its_nested_namesakes() {
        let html = r#"<ul><li data-row="a"><div class="x" id="place-a"><div>in</div><!-- </div> --><span>t</span></div><div id="foot-a">f</div></li></ul>"#;
        assert_eq!(
            extract(html, "place-a"),
            Some(r#"<div class="x" id="place-a"><div>in</div><!-- </div> --><span>t</span></div>"#)
        );
        assert_eq!(extract(html, "foot-a"), Some(r#"<div id="foot-a">f</div>"#));
        assert_eq!(extract(html, "missing"), None);
        // A prefix of another tag's name is not that tag.
        let html = r#"<s id="k"><span>a</span><s>b</s></s>"#;
        assert_eq!(extract(html, "k"), Some(html));
        let html = r#"<p><input id="v" value="1"> after</p>"#;
        assert_eq!(extract(html, "v"), Some(r#"<input id="v" value="1">"#));
    }

    #[test]
    fn only_plain_ids_and_pages_on_this_hub_are_asked_for() {
        let mut h = HeaderMap::new();
        h.insert(
            "x-mixtape-page",
            HeaderValue::from_static("//evil.test/skills"),
        );
        h.insert(
            "x-mixtape-fragments",
            HeaderValue::from_static("place-private--a"),
        );
        assert!(wanted(&h).is_none());
        h.insert(
            "x-mixtape-page",
            HeaderValue::from_static("/skills?scope=shop"),
        );
        h.insert(
            "x-mixtape-fragments",
            HeaderValue::from_static("place-private--a <script> marks-private--a"),
        );
        h.insert("x-mixtape-open", HeaderValue::from_static("private/a"));
        let (page, ids, open) = wanted(&h).unwrap();
        assert_eq!(page, "/skills?scope=shop");
        assert_eq!(ids, ["place-private--a", "marks-private--a"]);
        assert_eq!(open, ["private/a"]);
    }
}
