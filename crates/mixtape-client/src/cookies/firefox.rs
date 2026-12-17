//! Firefox's cookie store (`cookies.sqlite`, `moz_cookies`), shared by its forks. Values
//! are plain. A cookie with origin attributes (a container's, or a partitioned one) is
//! left out: it belongs to that context, not to the site.

use std::path::Path;

use mixtape_core::cookies::{CookieKey, CookieMeta, SameSite, SourceScheme};

use super::chromium::Kind;
use super::sqlite::Db;
use super::{Cookie, Harvest};

/// Every cookie in the Firefox store at `path`.
///
/// # Errors
/// The store can't be read.
pub fn read(path: &Path) -> Result<Harvest, String> {
    read_matching(path, |_| true)
}

/// Cookies in the Firefox store at `path` whose normalized domain satisfies `allow_domain`.
/// Non-matching rows are skipped before reading their cookie values.
///
/// # Errors
/// The store can't be read.
pub fn read_matching(path: &Path, allow_domain: impl Fn(&str) -> bool) -> Result<Harvest, String> {
    let db = Db::open(path).map_err(|e| e.to_string())?;
    let t = db.table("moz_cookies").map_err(|e| e.to_string())?;
    let c = |n: &str| t.col(n);
    let (host, name, value, cpath, expiry) =
        (c("host"), c("name"), c("value"), c("path"), c("expiry"));
    let (secure, http_only, same_site, raw_same_site, origin) = (
        c("isSecure"),
        c("isHttpOnly"),
        c("sameSite"),
        c("rawSameSite"),
        c("originAttributes"),
    );
    let schema = db.user_version();
    let rows = db.rows(&t).map_err(|e| e.to_string())?;
    let mut out = Harvest {
        schema,
        ..Harvest::default()
    };
    for row in &rows {
        if !row.at(origin).bytes().is_empty() {
            out.skipped += 1;
            continue;
        }
        let Some(raw_host) = row.at(host).text() else {
            out.skipped += 1;
            continue;
        };
        let Ok(domain) = mixtape_core::cookies::normalize_domain(raw_host) else {
            out.skipped += 1;
            continue;
        };
        if !allow_domain(&domain) {
            out.skipped += 1;
            continue;
        }
        let is_secure = row.at(secure).int().is_some_and(|v| v != 0);
        // 0 is None only when the site said so (rawSameSite, where kept) and the cookie is
        // Secure, as a SameSite=None cookie must be; otherwise no attribute was set.
        let raw_unset = raw_same_site.is_some_and(|_| row.at(raw_same_site).int() == Some(0));
        let same_site = match row.at(same_site).int() {
            Some(0) if is_secure && !raw_unset => SameSite::None,
            Some(1) => SameSite::Lax,
            Some(2) => SameSite::Strict,
            _ => SameSite::Unspecified,
        };
        let meta = CookieMeta {
            key: CookieKey {
                domain: domain.clone(),
                name: row.at(name).text().unwrap_or_default().to_owned(),
                path: row.at(cpath).text().unwrap_or("/").to_owned(),
            },
            host_only: !raw_host.starts_with('.'),
            secure: is_secure,
            http_only: row.at(http_only).int().is_some_and(|v| v != 0),
            same_site,
            expires: mixtape_core::cookies::firefox_expiry(row.at(expiry).int().unwrap_or(0)),
            bound_hint: false,
            source_scheme: SourceScheme::Unspecified,
        };
        *out.kinds.entry(Kind::Plain).or_default() += 1;
        match Cookie::new(meta, row.at(value).bytes()) {
            Some(c) => out.cookies.push(c),
            None => out.skipped += 1,
        }
    }
    Ok(out)
}
