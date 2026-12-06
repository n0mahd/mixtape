//! Which file a request path gets, in one fixed order:
//!
//! 1. the site's redirects;
//! 2. the exact file (a `.html` file under clean URLs redirects instead, step 3);
//! 3. clean URLs: `/x.html` → 308 `/x`; `/x` → `x.html` (then `x.md`); `/d/` →
//!    `d/index.html` (then `d/index.md`);
//! 4. `/d` → 308 `/d/` when `d/` has an index;
//! 5. the SPA fallback, for navigations only (a missing script stays a 404);
//! 6. `404.html`, with status 404;
//! 7. a directory listing, when the config turns them on.
//!
//! A Markdown file resolves as [`Resolution::Markdown`], which the server renders unless
//! the request asks for `?raw`.

use std::collections::BTreeMap;

use super::{FileEntry, FilePath, SiteConfig, percent_decode};

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Resolution {
    File {
        path: FilePath,
        status: u16,
    },
    Markdown(FilePath),
    Redirect {
        status: u16,
        location: String,
    },
    /// The folder's own path, `""` for the root.
    Listing(String),
    /// Not found, with the site's `404.html` when it has one.
    NotFound(Option<FilePath>),
}

fn file(files: &BTreeMap<FilePath, FileEntry>, p: &str) -> Option<FilePath> {
    let fp = FilePath::new(p).ok()?;
    files.contains_key(&fp).then_some(fp)
}

fn found(fp: FilePath, status: u16) -> Resolution {
    if fp.extension() == "md" && status == 200 {
        Resolution::Markdown(fp)
    } else {
        Resolution::File { path: fp, status }
    }
}

fn index_of(files: &BTreeMap<FilePath, FileEntry>, dir: &str) -> Option<FilePath> {
    ["index.html", "index.htm", "index.md"]
        .iter()
        .find_map(|name| file(files, &format!("{dir}{name}")))
}

/// Resolves `path` (the URL path, still percent-encoded, starting with `/`) against a
/// version's files and config. `wants_html`: the request is a navigation (a document),
/// so the SPA fallback may answer it.
#[must_use]
pub fn resolve(
    files: &BTreeMap<FilePath, FileEntry>,
    config: &SiteConfig,
    path: &str,
    wants_html: bool,
) -> Resolution {
    let not_found = || Resolution::NotFound(file(files, "404.html"));
    let Some(decoded) = percent_decode(path) else {
        return not_found();
    };
    if !decoded.starts_with('/') {
        return not_found();
    }
    // 1. Redirects.
    for r in &config.redirects {
        if let Some(caps) = r.from.matches(&decoded) {
            return Resolution::Redirect {
                status: r.status,
                location: caps.apply(&r.to),
            };
        }
    }
    let rel = &decoded[1..];
    if rel.split('/').any(|s| s == "." || s == "..") || rel.contains('\\') {
        return not_found();
    }
    // 2. The exact file.
    if !rel.is_empty()
        && !rel.ends_with('/')
        && let Some(fp) = file(files, rel)
    {
        {
            let ext = fp.extension();
            if config.clean_urls && (ext == "html" || ext == "htm") {
                // 3a. `/x.html` → `/x`, `/d/index.html` → `/d/`.
                let stem = rel.rsplit_once('.').map_or(rel, |(s, _)| s);
                let location = match stem.strip_suffix("index") {
                    Some(dir) if dir.is_empty() || dir.ends_with('/') => format!("/{dir}"),
                    _ => format!("/{stem}"),
                };
                return Resolution::Redirect {
                    status: 308,
                    location,
                };
            }
            return found(fp, 200);
        }
    }
    // 3. Clean URLs and folder indexes.
    if rel.is_empty() || rel.ends_with('/') {
        if let Some(fp) = index_of(files, rel) {
            return found(fp, 200);
        }
    } else {
        if config.clean_urls {
            for ext in ["html", "htm", "md"] {
                if let Some(fp) = file(files, &format!("{rel}.{ext}")) {
                    return found(fp, 200);
                }
            }
        }
        // 4. `/d` → `/d/` when the folder has an index.
        if index_of(files, &format!("{rel}/")).is_some() {
            return Resolution::Redirect {
                status: 308,
                location: format!("/{rel}/"),
            };
        }
    }
    // 5. The SPA fallback, for navigations.
    if wants_html
        && let Some(fb) = &config.fallback
        && files.contains_key(fb)
    {
        return Resolution::File {
            path: fb.clone(),
            status: 200,
        };
    }
    // 6. The site's 404 page.
    if let Some(p) = file(files, "404.html") {
        return Resolution::NotFound(Some(p));
    }
    // 7. A listing of a folder that has files.
    if config.listing {
        let dir = if rel.is_empty() || rel.ends_with('/') {
            rel.to_owned()
        } else {
            format!("{rel}/")
        };
        let has = dir.is_empty() || files.keys().any(|k| k.as_str().starts_with(&dir));
        if has {
            if !rel.is_empty() && !rel.ends_with('/') {
                return Resolution::Redirect {
                    status: 308,
                    location: format!("/{dir}"),
                };
            }
            return Resolution::Listing(dir);
        }
    }
    Resolution::NotFound(None)
}

/// The files and folders directly inside `dir` (`""` for the root), folders first, for
/// a listing: `(name, is_folder)`.
#[must_use]
pub fn listing(files: &BTreeMap<FilePath, FileEntry>, dir: &str) -> Vec<(String, bool)> {
    let mut folders = std::collections::BTreeSet::new();
    let mut names = Vec::new();
    for k in files.keys() {
        let Some(rest) = k.as_str().strip_prefix(dir) else {
            continue;
        };
        match rest.split_once('/') {
            Some((folder, _)) => {
                folders.insert(folder.to_owned());
            }
            None => names.push(rest.to_owned()),
        }
    }
    folders
        .into_iter()
        .map(|f| (f, true))
        .chain(names.into_iter().map(|n| (n, false)))
        .collect()
}

#[cfg(test)]
mod tests {
    use super::super::config::{Pattern, Redirect};
    use super::super::{BlobId, FileEntry};
    use super::*;

    fn site(paths: &[&str]) -> BTreeMap<FilePath, FileEntry> {
        paths
            .iter()
            .map(|p| {
                let fp = FilePath::new(p).unwrap();
                (
                    fp.clone(),
                    FileEntry {
                        path: fp,
                        blob: BlobId([0; 32]),
                        size: 0,
                        mime: String::new(),
                    },
                )
            })
            .collect()
    }

    fn f(p: &str) -> Resolution {
        Resolution::File {
            path: FilePath::new(p).unwrap(),
            status: 200,
        }
    }

    fn redirect(to: &str) -> Resolution {
        Resolution::Redirect {
            status: 308,
            location: to.to_owned(),
        }
    }

    #[test]
    fn the_order_is_fixed() {
        let files = site(&[
            "index.html",
            "about.html",
            "app.js",
            "docs/index.md",
            "guide/index.html",
            "notes.md",
            "a b.txt",
        ]);
        let mut cfg = SiteConfig::default();
        cfg.redirects.push(Redirect {
            from: Pattern::new("/app.js").unwrap(),
            to: "/new.js".into(),
            status: 301,
        });
        let r = |p: &str| resolve(&files, &cfg, p, true);
        // 1. Redirects beat even an exact file.
        assert_eq!(
            r("/app.js"),
            Resolution::Redirect {
                status: 301,
                location: "/new.js".into()
            }
        );
        // 2./3. Exact, clean URLs, indexes.
        assert_eq!(r("/"), f("index.html"));
        assert_eq!(r("/about"), f("about.html"));
        assert_eq!(r("/about.html"), redirect("/about"));
        assert_eq!(r("/index.html"), redirect("/"));
        assert_eq!(r("/guide/index.html"), redirect("/guide/"));
        assert_eq!(r("/guide/"), f("guide/index.html"));
        assert_eq!(
            r("/docs/"),
            Resolution::Markdown(FilePath::new("docs/index.md").unwrap())
        );
        assert_eq!(
            r("/notes"),
            Resolution::Markdown(FilePath::new("notes.md").unwrap())
        );
        assert_eq!(r("/a%20b.txt"), f("a b.txt"));
        // 4. Folder without its slash.
        assert_eq!(r("/guide"), redirect("/guide/"));
        // Not found, no 404 page.
        assert_eq!(r("/nope"), Resolution::NotFound(None));
        assert_eq!(r("/%2e%2e/etc/passwd"), Resolution::NotFound(None));
        assert_eq!(r("/a%zz"), Resolution::NotFound(None));
    }

    #[test]
    fn without_clean_urls_html_is_served_as_is() {
        let files = site(&["about.html", "d/index.html"]);
        let cfg = SiteConfig {
            clean_urls: false,
            ..SiteConfig::default()
        };
        assert_eq!(resolve(&files, &cfg, "/about.html", true), f("about.html"));
        assert_eq!(
            resolve(&files, &cfg, "/about", true),
            Resolution::NotFound(None)
        );
        assert_eq!(resolve(&files, &cfg, "/d/", true), f("d/index.html"));
    }

    #[test]
    fn fallback_only_for_navigations_then_404_then_listing() {
        let files = site(&["index.html", "404.html", "assets/a.js"]);
        let mut cfg = SiteConfig {
            fallback: FilePath::new("index.html").ok(),
            ..SiteConfig::default()
        };
        assert_eq!(resolve(&files, &cfg, "/route/x", true), f("index.html"));
        assert_eq!(
            resolve(&files, &cfg, "/missing.js", false),
            Resolution::NotFound(Some(FilePath::new("404.html").unwrap()))
        );
        cfg.fallback = None;
        cfg.listing = true;
        let no404 = site(&["assets/a.js", "assets/b/c.css"]);
        assert_eq!(
            resolve(&no404, &cfg, "/assets/", true),
            Resolution::Listing("assets/".into())
        );
        assert_eq!(resolve(&no404, &cfg, "/assets", true), redirect("/assets/"));
        assert_eq!(
            listing(&no404, "assets/"),
            vec![("b".into(), true), ("a.js".into(), false)]
        );
        assert_eq!(
            resolve(&no404, &cfg, "/zzz/", true),
            Resolution::NotFound(None)
        );
    }
}
