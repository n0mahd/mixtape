//! Where each browser keeps its profiles and cookie store, on Linux and macOS, and which
//! of them are on this machine.
//!
//! Firefox and its forks list profiles in `profiles.ini`; each keeps `cookies.sqlite`.
//! Chromium browsers list profiles in `Local State` (`profile.info_cache`, falling back to
//! `Default`); each keeps `Network/Cookies` (or `Cookies` before that move), encrypted
//! with a key from the OS keyring ([`Keyring`]).

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};

use mixtape_core::cookies::{
    Browser, BrowserFamily, DiscoveredCookieDomain, MAX_DISCOVERED_COOKIE_DOMAINS,
    normalize_discovered_cookie_domain, normalize_domain, rule_matches,
};
use zeroize::Zeroizing;

/// Which OS's paths to use.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Os {
    Linux,
    MacOs,
}

impl Os {
    /// The OS this build runs on.
    #[must_use]
    pub const fn here() -> Self {
        if cfg!(target_os = "macos") {
            Self::MacOs
        } else {
            Self::Linux
        }
    }
}

/// Where a Chromium browser's Safe Storage password is kept.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Keyring {
    /// Candidate macOS Keychain `(service, account)` pairs tried in order.
    pub macos: &'static [(&'static str, &'static str)],
    /// Candidate `application` attributes `secret-tool` tries in order on Linux.
    pub linux_apps: &'static [&'static str],
    /// Candidate KDE `KWallet` `(folder, entry)` pairs tried in order on Linux.
    pub kwallet: &'static [(&'static str, &'static str)],
}

/// The folders (relative to the home) a browser's profiles may live in, on `os`.
#[must_use]
pub fn roots(browser: Browser, os: Os) -> &'static [&'static str] {
    use Browser as B;
    match (browser, os) {
        (B::Firefox, Os::Linux) => &[
            ".mozilla/firefox",
            ".config/mozilla/firefox",
            "snap/firefox/common/.mozilla/firefox",
            ".var/app/org.mozilla.firefox/.mozilla/firefox",
        ],
        (B::Firefox, Os::MacOs) => &["Library/Application Support/Firefox"],
        (B::Zen, Os::Linux) => &[".zen", ".config/zen"],
        (B::Zen, Os::MacOs) => &["Library/Application Support/zen"],
        (B::LibreWolf, Os::Linux) => &[".librewolf"],
        (B::LibreWolf, Os::MacOs) => &["Library/Application Support/librewolf"],
        (B::Floorp, Os::Linux) => &[".floorp"],
        (B::Floorp, Os::MacOs) => &["Library/Application Support/Floorp"],
        (B::Chrome, Os::Linux) => &[".config/google-chrome"],
        (B::Chrome, Os::MacOs) => &["Library/Application Support/Google/Chrome"],
        (B::Chromium, Os::Linux) => &[".config/chromium"],
        (B::Chromium, Os::MacOs) => &["Library/Application Support/Chromium"],
        (B::Brave, Os::Linux) => &[".config/BraveSoftware/Brave-Browser"],
        (B::Brave, Os::MacOs) => &["Library/Application Support/BraveSoftware/Brave-Browser"],
        (B::Edge, Os::Linux) => &[".config/microsoft-edge"],
        (B::Edge, Os::MacOs) => &["Library/Application Support/Microsoft Edge"],
        (B::Arc, Os::MacOs) => &["Library/Application Support/Arc/User Data"],
        (B::Dia, Os::MacOs) => &["Library/Application Support/Dia/User Data"],
        (B::Arc | B::Dia, Os::Linux) | (B::Safari, _) => &[],
        (B::Ardia, Os::Linux) => &[".local/share/ardia-gpui/Chromium", ".config/Ardia"],
        (B::Ardia, Os::MacOs) => &["Library/Application Support/Ardia"],
    }
}

/// Where a Chromium browser's Safe Storage password is kept; None for Firefox's family.
#[must_use]
pub const fn keyring(browser: Browser) -> Option<Keyring> {
    use Browser as B;
    const fn k(
        macos: &'static [(&'static str, &'static str)],
        linux_apps: &'static [&'static str],
        kwallet: &'static [(&'static str, &'static str)],
    ) -> Keyring {
        Keyring {
            macos,
            linux_apps,
            kwallet,
        }
    }
    match browser {
        B::Chrome => Some(k(
            &[("Chrome Safe Storage", "Chrome")],
            &["chrome"],
            &[("Chrome Keys", "Chrome Safe Storage")],
        )),
        B::Chromium => Some(k(
            &[("Chromium Safe Storage", "Chromium")],
            &["chromium"],
            &[("Chromium Keys", "Chromium Safe Storage")],
        )),
        B::Brave => Some(k(
            &[("Brave Safe Storage", "Brave")],
            &["brave"],
            &[("Brave Keys", "Brave Safe Storage")],
        )),
        B::Edge => Some(k(
            &[("Microsoft Edge Safe Storage", "Microsoft Edge")],
            &["edge"],
            &[("Microsoft Edge Keys", "Microsoft Edge Safe Storage")],
        )),
        B::Arc => Some(k(&[("Arc Safe Storage", "Arc")], &[], &[])),
        B::Dia => Some(k(&[("Dia Safe Storage", "Dia")], &[], &[])),
        // Ardia embeds Chromium and may store its Safe Storage password under either
        // its own name or Chromium's.
        B::Ardia => Some(k(
            &[
                ("Ardia Safe Storage", "Ardia"),
                ("Chromium Safe Storage", "Chromium"),
            ],
            &["ardia", "chromium"],
            &[
                ("Ardia Keys", "Ardia Safe Storage"),
                ("Chromium Keys", "Chromium Safe Storage"),
            ],
        )),
        B::Firefox | B::Zen | B::LibreWolf | B::Floorp | B::Safari => None,
    }
}

/// One browser profile with a cookie store on this machine.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Profile {
    pub browser: Browser,
    /// Firefox: the profile's `Name=`; Chromium: its folder (`Default`, `Profile 1`).
    pub name: String,
    /// The profile's folder.
    pub dir: PathBuf,
    /// Its cookie database.
    pub db: PathBuf,
    /// Firefox: marked default in `profiles.ini`; Chromium: the `Default` folder.
    pub default: bool,
}

impl Profile {
    /// `browser:profile`, as `[cookies] browsers` names it.
    #[must_use]
    pub fn spec(&self) -> String {
        format!("{}:{}", self.browser.slug(), self.name)
    }

    /// When its cookie store (or its WAL) last changed.
    #[must_use]
    pub fn modified(&self) -> Option<std::time::SystemTime> {
        [self.db.clone(), super::sqlite::wal_path(&self.db)]
            .iter()
            .filter_map(|p| std::fs::metadata(p).ok()?.modified().ok())
            .max()
    }
}

/// `profiles.ini`'s profiles: (name, folder, default).
fn firefox_profiles(root: &Path) -> Vec<(String, PathBuf, bool)> {
    let ini = root.join("profiles.ini");
    let Ok(bytes) = mixtape_fs::safe_path::read_bounded_regular(&ini, 1 << 20) else {
        return Vec::new();
    };
    let Ok(text) = String::from_utf8(bytes) else {
        return Vec::new();
    };
    let mut out: Vec<(String, PathBuf, bool)> = Vec::new();
    let mut install_default: Option<String> = None;
    let mut section = String::new();
    let (mut name, mut path, mut relative, mut default) = (None::<String>, None, true, false);
    let mut flush = |section: &str,
                     name: &mut Option<String>,
                     path: &mut Option<String>,
                     relative: &mut bool,
                     default: &mut bool| {
        if section.starts_with("Profile")
            && let Some(p) = path.take()
        {
            let dir = if *relative {
                root.join(&p)
            } else {
                PathBuf::from(&p)
            };
            let n = name.take().unwrap_or_else(|| {
                dir.file_name()
                    .map_or_default(|f| f.to_string_lossy().into_owned())
            });
            out.push((n, dir, *default));
        }
        *name = None;
        *path = None;
        *relative = true;
        *default = false;
    };
    for line in text.lines() {
        let line = line.trim();
        if let Some(s) = line.strip_prefix('[').and_then(|l| l.strip_suffix(']')) {
            flush(&section, &mut name, &mut path, &mut relative, &mut default);
            s.clone_into(&mut section);
            continue;
        }
        let Some((k, v)) = line.split_once('=') else {
            continue;
        };
        let (k, v) = (k.trim(), v.trim());
        match k {
            "Name" => name = Some(v.to_owned()),
            "Default" if section.starts_with("Install") => install_default = Some(v.to_owned()),
            "Path" => path = Some(v.to_owned()),
            "IsRelative" => relative = v != "0",
            "Default" => default = v == "1",
            _ => {}
        }
    }
    flush(&section, &mut name, &mut path, &mut relative, &mut default);
    // An `[Install…]` section's Default= names the profile that install opens.
    if let Some(d) = install_default {
        let dir = root.join(&d);
        if out.iter().any(|(_, p, _)| *p == dir || p.ends_with(&d)) {
            for (_, p, is_default) in &mut out {
                *is_default = *p == dir || p.ends_with(&d);
            }
        }
    }
    out
}

/// `Local State`'s profile folders, or `Default` when it lists none.
/// Reads ONLY `profile.info_cache` folder names (never `os_crypt` or encryption keys).
fn chromium_profiles(root: &Path) -> Vec<String> {
    let listed: Vec<String> =
        mixtape_fs::safe_path::read_bounded_regular(&root.join("Local State"), 4 << 20)
            .ok()
            .and_then(|b| serde_json::from_slice::<serde_json::Value>(&b).ok())
            .and_then(|v| {
                v.get("profile")?
                    .get("info_cache")?
                    .as_object()
                    .map(|m| m.keys().cloned().collect())
            })
            .unwrap_or_default();
    if listed.is_empty() {
        vec!["Default".to_owned()]
    } else {
        listed
    }
}

/// A Chromium profile's cookie store: `Network/Cookies`, else `Cookies`.
fn chromium_db(dir: &Path) -> Option<PathBuf> {
    [dir.join("Network").join("Cookies"), dir.join("Cookies")]
        .into_iter()
        .find(|p| p.is_file())
}

/// Every profile of `browser` with a cookie store under `home`.
#[must_use]
pub fn profiles_of(home: &Path, browser: Browser, os: Os) -> Vec<Profile> {
    let mut out: Vec<Profile> = Vec::new();
    for rel in roots(browser, os) {
        let root = home.join(rel);
        if !root.is_dir() {
            continue;
        }
        match browser.family() {
            BrowserFamily::Firefox => {
                for (name, dir, default) in firefox_profiles(&root) {
                    let db = dir.join("cookies.sqlite");
                    if db.is_file() && !out.iter().any(|p| p.db == db) {
                        out.push(Profile {
                            browser,
                            name,
                            dir,
                            db,
                            default,
                        });
                    }
                }
            }
            BrowserFamily::Chromium => {
                for name in chromium_profiles(&root) {
                    if name.contains('/') || name.contains("..") {
                        continue;
                    }
                    let dir = root.join(&name);
                    if let Some(db) = chromium_db(&dir)
                        && !out.iter().any(|p| p.db == db)
                    {
                        out.push(Profile {
                            browser,
                            default: name == "Default",
                            name,
                            dir,
                            db,
                        });
                    }
                }
            }
            BrowserFamily::Safari => {}
        }
    }
    out
}

/// Every browser profile with a cookie store under `home`.
#[must_use]
pub fn all(home: &Path, os: Os) -> Vec<Profile> {
    Browser::ALL
        .into_iter()
        .flat_map(|b| profiles_of(home, b, os))
        .collect()
}

/// The profile a browser opens by default: the one marked so, else the most recently
/// used.
fn default_of(mut profiles: Vec<Profile>) -> Option<Profile> {
    if let Some(i) = profiles.iter().position(|p| p.default) {
        return Some(profiles.swap_remove(i));
    }
    profiles.into_iter().max_by_key(Profile::modified)
}

/// The profiles a source reads: those `[cookies] browsers` names (`browser` for its
/// default profile, `browser:profile` for one by name); else the hub's pick's default
/// profile; else the default profile of the browser used most recently.
///
/// # Errors
/// A spec names no known browser, or no such profile is on this machine.
pub fn select(
    home: &Path,
    os: Os,
    specs: &[String],
    hub_pick: Option<Browser>,
) -> Result<Vec<Profile>, String> {
    let mut out: Vec<Profile> = Vec::new();
    for spec in specs {
        let (slug, name) = match spec.split_once(':') {
            Some((b, n)) => (b, Some(n)),
            None => (spec.as_str(), None),
        };
        let browser = Browser::from_slug(&slug.to_ascii_lowercase())
            .ok_or_else(|| format!("{slug:?} isn't a browser mxtp knows"))?;
        let found = profiles_of(home, browser, os);
        let pick = match name {
            Some(n) => found
                .into_iter()
                .find(|p| p.name == n || p.dir.file_name().is_some_and(|f| f == n)),
            None => default_of(found),
        };
        let p = pick.ok_or_else(|| format!("no {spec} profile with cookies on this machine"))?;
        if !out.iter().any(|o| o.db == p.db) {
            out.push(p);
        }
    }
    if !out.is_empty() {
        return Ok(out);
    }
    if let Some(b) = hub_pick {
        return default_of(profiles_of(home, b, os))
            .map(|p| vec![p])
            .ok_or_else(|| format!("the hub picked {}, which has no profile here", b.name()));
    }
    let newest = all(home, os).into_iter().max_by_key(Profile::modified);
    let Some(newest) = newest else {
        return Ok(Vec::new());
    };
    Ok(default_of(profiles_of(home, newest.browser, os)).map_or_default(|p| vec![p]))
}

/// Browsers with a profile on this machine, as the hub hears them.
#[must_use]
pub fn installed(home: &Path, os: Os) -> Vec<Browser> {
    let mut out: Vec<Browser> = all(home, os).into_iter().map(|p| p.browser).collect();
    out.sort();
    out.dedup();
    out
}

/// Largest Safari `.binarycookies` file read during zero-decryption domain discovery.
const MAX_BINARYCOOKIES_BYTES: u64 = 32 << 20;
/// Maximum pages / cookies walked in a Safari `.binarycookies` file.
const MAX_BINARYCOOKIES_PAGES: usize = 4096;
const MAX_BINARYCOOKIES_PER_PAGE: usize = 8192;
const MAX_BINARYCOOKIES_TOTAL_RECORDS: usize = 32_768;

/// Relative paths under `home` where macOS Safari keeps `Cookies.binarycookies`.
const SAFARI_BINARYCOOKIES: &[&str] = &[
    "Library/Cookies/Cookies.binarycookies",
    "Library/Containers/com.apple.Safari/Data/Library/Cookies/Cookies.binarycookies",
];

/// Reads ONLY the domain (`url_offset`) C-strings from a Safari `.binarycookies` buffer.
/// Never reads `name_offset`, `path_offset`, or `value_offset`.
fn safari_binarycookies_domains(data: &[u8]) -> Vec<String> {
    if data.len() < 8 || &data[..4] != b"cook" {
        return Vec::new();
    }
    let page_count = usize::try_from(u32::from_be_bytes(
        data[4..8].try_into().unwrap_or_default(),
    ))
    .unwrap_or(0)
    .min(MAX_BINARYCOOKIES_PAGES);
    let sizes_end = match 8usize.checked_add(page_count.saturating_mul(4)) {
        Some(end) if end <= data.len() => end,
        _ => return Vec::new(),
    };
    let mut page_sizes = Vec::with_capacity(page_count);
    for i in 0..page_count {
        let off = 8 + i * 4;
        let sz = usize::try_from(u32::from_be_bytes(
            data[off..off + 4].try_into().unwrap_or_default(),
        ))
        .unwrap_or(0);
        page_sizes.push(sz);
    }
    let mut out = BTreeSet::new();
    let mut total_records = 0usize;
    let mut cursor = sizes_end;
    'pages: for sz in page_sizes {
        let Some(page_end) = cursor.checked_add(sz) else {
            break;
        };
        let Some(page) = data.get(cursor..page_end) else {
            break;
        };
        cursor = page_end;
        if page.len() < 8 || page[..4] != [0x00, 0x00, 0x01, 0x00] {
            continue;
        }
        let n_cookies = usize::try_from(u32::from_le_bytes(
            page[4..8].try_into().unwrap_or_default(),
        ))
        .unwrap_or(0)
        .min(MAX_BINARYCOOKIES_PER_PAGE);
        let offsets_end = match 8usize.checked_add(n_cookies.saturating_mul(4)) {
            Some(end) if end <= page.len() => end,
            _ => continue,
        };
        for i in 0..n_cookies {
            if total_records >= MAX_BINARYCOOKIES_TOTAL_RECORDS {
                break 'pages;
            }
            total_records += 1;
            let off_pos = 8 + i * 4;
            let cookie_off = usize::try_from(u32::from_le_bytes(
                page[off_pos..off_pos + 4].try_into().unwrap_or_default(),
            ))
            .unwrap_or(0);
            // Cookie record header: size(4), unknown(4), flags(4), unknown(4), url_offset(4)...
            // We read ONLY `size` and `url_offset` and never touch name/path/value offsets.
            let Some(hdr) = page.get(cookie_off..cookie_off.saturating_add(20)) else {
                continue;
            };
            let cookie_size =
                usize::try_from(u32::from_le_bytes(hdr[0..4].try_into().unwrap_or_default()))
                    .unwrap_or(0);
            let url_off = usize::try_from(u32::from_le_bytes(
                hdr[16..20].try_into().unwrap_or_default(),
            ))
            .unwrap_or(0);
            if cookie_size == 0 || url_off < 20 || url_off >= cookie_size {
                continue;
            }
            let Some(cookie_slice) = page.get(cookie_off..cookie_off.saturating_add(cookie_size))
            else {
                continue;
            };
            let rest = &cookie_slice[url_off..];
            let nul = rest.iter().position(|&b| b == 0).unwrap_or(rest.len());
            if nul > 0
                && nul <= mixtape_core::cookies::MAX_DOMAIN + 1
                && let Ok(host) = std::str::from_utf8(&rest[..nul])
            {
                out.insert(host.to_owned());
            }
        }
        let _ = offsets_end;
    }
    out.into_iter().collect()
}

/// Reads distinct raw hostnames from one SQLite cookie database without decrypting,
/// touching OS keychains, or reading `value` / `encrypted_value` columns. Refuses symlinks.
fn read_sqlite_hosts_only(home: &Path, profile: &Profile) -> Vec<String> {
    if !mixtape_fs::safe_path::check_no_symlinks_along(home, &profile.db, false).unwrap_or(false) {
        return Vec::new();
    }
    let Ok(db) = super::sqlite::Db::open_no_symlinks(&profile.db) else {
        return Vec::new();
    };
    let (table_name, host_col_name, partition_col_name) = match profile.browser.family() {
        BrowserFamily::Chromium => ("cookies", "host_key", Some("top_frame_site_key")),
        BrowserFamily::Firefox => ("moz_cookies", "host", Some("originAttributes")),
        BrowserFamily::Safari => return Vec::new(),
    };
    let Ok(table) = db.table(table_name) else {
        return Vec::new();
    };
    let Some(host_col) = table.col(host_col_name) else {
        return Vec::new();
    };
    let partition_col = partition_col_name.and_then(|name| table.col(name));
    db.column_texts(&table, host_col, partition_col)
        .unwrap_or_default()
}

/// Zero-decryption, domain-names-only discovery across every supported browser under `home`.
///
/// **Strict privacy invariant:** NEVER decrypts cookies, NEVER accesses OS keychains /
/// Secret Service / `KWallet` / macOS Keychain / DPAPI / `Local State` encryption keys, and
/// NEVER reads `value` or `encrypted_value` columns. Refuses symlinks along every path,
/// normalizes domains to clean site names, excludes internal/localhost/IP/secret-shaped
/// strings, excludes every domain matching `blocked_hosts` (Hub host, hard blocks, and
/// revoked rules) and the default sensitive-domain blocklist, and caps the result at
/// [`MAX_DISCOVERED_COOKIE_DOMAINS`].
#[must_use]
pub fn discover_domains(
    home: &Path,
    os: Os,
    blocked_hosts: &[&str],
) -> Vec<DiscoveredCookieDomain> {
    let mut by_domain: BTreeMap<String, BTreeSet<Browser>> = BTreeMap::new();
    let mut record = |raw_host: &str, browser: Browser| {
        if let Ok(raw_norm) = normalize_domain(raw_host.trim())
            && blocked_hosts
                .iter()
                .any(|blocked| !blocked.is_empty() && rule_matches(blocked, &raw_norm))
        {
            return;
        }
        let Some(site) = normalize_discovered_cookie_domain(raw_host) else {
            return;
        };
        if blocked_hosts
            .iter()
            .any(|blocked| !blocked.is_empty() && rule_matches(blocked, &site))
        {
            return;
        }
        by_domain.entry(site).or_default().insert(browser);
    };

    for profile in all(home, os) {
        for raw_host in read_sqlite_hosts_only(home, &profile) {
            record(&raw_host, profile.browser);
        }
    }

    if os == Os::MacOs {
        for rel in SAFARI_BINARYCOOKIES {
            let path = home.join(rel);
            if !mixtape_fs::safe_path::check_no_symlinks_along(home, &path, false).unwrap_or(false)
            {
                continue;
            }
            let Ok(raw) =
                mixtape_fs::safe_path::read_bounded_regular(&path, MAX_BINARYCOOKIES_BYTES)
            else {
                continue;
            };
            let buf = Zeroizing::new(raw);
            for raw_host in safari_binarycookies_domains(&buf) {
                record(&raw_host, Browser::Safari);
            }
        }
    }

    by_domain
        .into_iter()
        .take(MAX_DISCOVERED_COOKIE_DOMAINS)
        .map(|(domain, browsers)| DiscoveredCookieDomain {
            domain,
            browsers: browsers.into_iter().collect(),
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn touch(p: &Path) {
        std::fs::create_dir_all(p.parent().unwrap()).unwrap();
        std::fs::write(p, b"").unwrap();
    }

    #[test]
    fn firefox_profiles_come_from_profiles_ini() {
        let home = tempfile::tempdir().unwrap();
        let root = home.path().join(".mozilla/firefox");
        touch(&root.join("abc.default-release/cookies.sqlite"));
        touch(&root.join("xyz.work/cookies.sqlite"));
        std::fs::create_dir_all(root.join("nothing.here")).unwrap();
        std::fs::write(
            root.join("profiles.ini"),
            "[Install4F96D1932A9F858E]\nDefault=abc.default-release\nLocked=1\n\n[Profile1]\nName=work\nIsRelative=1\nPath=xyz.work\n\n[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\n\n[Profile2]\nName=empty\nIsRelative=1\nPath=nothing.here\nDefault=1\n\n[General]\nStartWithLastProfile=1\n",
        )
        .unwrap();
        let found = profiles_of(home.path(), Browser::Firefox, Os::Linux);
        let names: Vec<&str> = found.iter().map(|p| p.name.as_str()).collect();
        assert_eq!(names, ["work", "default-release"]);
        assert!(found[1].default && !found[0].default);
        let picked = select(home.path(), Os::Linux, &["firefox".into()], None).unwrap();
        assert_eq!(picked[0].name, "default-release");
        let picked = select(home.path(), Os::Linux, &["firefox:work".into()], None).unwrap();
        assert_eq!(picked[0].spec(), "firefox:work");
        assert!(select(home.path(), Os::Linux, &["firefox:nope".into()], None).is_err());
        assert!(select(home.path(), Os::Linux, &["netscape".into()], None).is_err());
        assert_eq!(installed(home.path(), Os::Linux), [Browser::Firefox]);
    }

    #[test]
    fn chromium_profiles_come_from_local_state() {
        let home = tempfile::tempdir().unwrap();
        let root = home
            .path()
            .join("Library/Application Support/BraveSoftware/Brave-Browser");
        touch(&root.join("Default/Network/Cookies"));
        touch(&root.join("Profile 1/Cookies"));
        std::fs::write(
            root.join("Local State"),
            r#"{"profile":{"info_cache":{"Default":{},"Profile 1":{},"../escape":{}}}}"#,
        )
        .unwrap();
        let found = profiles_of(home.path(), Browser::Brave, Os::MacOs);
        assert_eq!(found.len(), 2);
        let d = found.iter().find(|p| p.name == "Default").unwrap();
        assert!(d.db.ends_with("Default/Network/Cookies") && d.default);
        let p1 = found.iter().find(|p| p.name == "Profile 1").unwrap();
        assert!(p1.db.ends_with("Profile 1/Cookies"));
        // Linux paths don't see a macOS layout.
        assert_eq!(profiles_of(home.path(), Browser::Brave, Os::Linux), []);
        // No Local State: Default alone.
        let root = home.path().join(".config/chromium");
        touch(&root.join("Default/Network/Cookies"));
        let found = profiles_of(home.path(), Browser::Chromium, Os::Linux);
        assert_eq!(found.len(), 1);
        // The hub's pick, when the config names none.
        let p = select(home.path(), Os::Linux, &[], Some(Browser::Chromium)).unwrap();
        assert_eq!(p[0].browser, Browser::Chromium);
        assert!(select(home.path(), Os::Linux, &[], Some(Browser::Edge)).is_err());
    }

    #[test]
    fn every_chromium_browser_has_a_keyring_entry() {
        for b in Browser::ALL {
            assert_eq!(
                keyring(b).is_some(),
                b.family() == BrowserFamily::Chromium,
                "{b:?}"
            );
            if b.family() != BrowserFamily::Safari {
                assert!(!roots(b, Os::MacOs).is_empty(), "{b:?} has a macOS home");
            }
        }
        assert_eq!(
            keyring(Browser::Chrome).unwrap().macos[0].0,
            "Chrome Safe Storage"
        );
    }

    fn build_binarycookies(records: &[(&str, &str, &str)]) -> Vec<u8> {
        let mut page = Vec::new();
        page.extend_from_slice(&[0x00, 0x00, 0x01, 0x00]);
        page.extend_from_slice(&u32::try_from(records.len()).unwrap().to_le_bytes());
        let header_size = 8 + records.len() * 4 + 4;
        let mut cookies_buf = Vec::new();
        let mut offsets = Vec::new();
        for &(domain, name, value) in records {
            offsets.push(u32::try_from(header_size + cookies_buf.len()).unwrap());
            let url_off: u32 = 48;
            let name_off: u32 = url_off + u32::try_from(domain.len()).unwrap() + 1;
            let path_off: u32 = name_off + u32::try_from(name.len()).unwrap() + 1;
            let value_off: u32 = path_off + 2; // "/\0"
            let size: u32 = value_off + u32::try_from(value.len()).unwrap() + 1;
            let mut rec = Vec::with_capacity(size as usize);
            rec.extend_from_slice(&size.to_le_bytes());
            rec.extend_from_slice(&0u32.to_le_bytes());
            rec.extend_from_slice(&0u32.to_le_bytes());
            rec.extend_from_slice(&0u32.to_le_bytes());
            rec.extend_from_slice(&url_off.to_le_bytes());
            rec.extend_from_slice(&name_off.to_le_bytes());
            rec.extend_from_slice(&path_off.to_le_bytes());
            rec.extend_from_slice(&value_off.to_le_bytes());
            rec.extend_from_slice(&[0u8; 16]); // end header + dates
            rec.extend_from_slice(domain.as_bytes());
            rec.push(0);
            rec.extend_from_slice(name.as_bytes());
            rec.push(0);
            rec.extend_from_slice(b"/\0");
            rec.extend_from_slice(value.as_bytes());
            rec.push(0);
            assert_eq!(rec.len(), size as usize);
            cookies_buf.extend_from_slice(&rec);
        }
        for off in offsets {
            page.extend_from_slice(&off.to_le_bytes());
        }
        page.extend_from_slice(&0u32.to_le_bytes());
        page.extend_from_slice(&cookies_buf);

        let mut out = Vec::new();
        out.extend_from_slice(b"cook");
        out.extend_from_slice(&1u32.to_be_bytes());
        out.extend_from_slice(&u32::try_from(page.len()).unwrap().to_be_bytes());
        out.extend_from_slice(&page);
        out
    }

    #[test]
    #[allow(clippy::too_many_lines)]
    fn discover_domains_reads_hosts_only_with_zero_decryption_and_refuses_symlinks() {
        let home = tempfile::tempdir().unwrap();

        // 1. Chromium DB with encrypted v11 blobs (no keyring!), sensitive/blocked/partitioned/localhost rows.
        let chrome_dir = home.path().join(".config/google-chrome/Default/Network");
        std::fs::create_dir_all(&chrome_dir).unwrap();
        let chrome_db = chrome_dir.join("Cookies");
        let chrome_sql = "\
CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT);\n\
INSERT INTO cookies VALUES ('.github.com', '', 'sid', '', X'763131deadbeefcafebabe0011223344', '/');\n\
INSERT INTO cookies VALUES ('api.github.com', '', 'api', '', X'76313100112233445566778899aabbcc', '/');\n\
INSERT INTO cookies VALUES ('www.linear.app', '', 'lin', '', X'76313100112233445566778899aabbcc', '/');\n\
INSERT INTO cookies VALUES ('.chase.com', '', 'bnk', '', X'76313100112233445566778899aabbcc', '/');\n\
INSERT INTO cookies VALUES ('.1password.com', '', 'pw', '', X'76313100112233445566778899aabbcc', '/');\n\
INSERT INTO cookies VALUES ('.blocked-by-hub.example', '', 'x', '', X'76313100112233445566778899aabbcc', '/');\n\
INSERT INTO cookies VALUES ('partitioned.example', 'https://other.example', 'p', '', X'76313100112233445566778899aabbcc', '/');\n\
INSERT INTO cookies VALUES ('localhost', '', 'l', 'v', X'', '/');\n\
INSERT INTO cookies VALUES ('127.0.0.1', '', 'i', 'v', X'', '/');";
        let Ok(out) = std::process::Command::new("sqlite3")
            .arg(&chrome_db)
            .arg(chrome_sql)
            .output()
        else {
            return;
        };
        assert!(
            out.status.success(),
            "{}",
            String::from_utf8_lossy(&out.stderr)
        );

        // 2. Firefox DB with github.com + notion.so + container row + bank.
        let ff_root = home.path().join(".mozilla/firefox");
        let ff_prof = ff_root.join("abc.default-release");
        std::fs::create_dir_all(&ff_prof).unwrap();
        std::fs::write(
            ff_root.join("profiles.ini"),
            "[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\nDefault=1\n",
        )
        .unwrap();
        let ff_db = ff_prof.join("cookies.sqlite");
        let ff_sql = "\
CREATE TABLE moz_cookies (originAttributes TEXT, name TEXT, value TEXT, host TEXT, path TEXT);\n\
INSERT INTO moz_cookies VALUES ('', 'sid', 'secret-plain-value', '.github.com', '/');\n\
INSERT INTO moz_cookies VALUES ('', 'tok', 'another-secret', 'www.notion.so', '/');\n\
INSERT INTO moz_cookies VALUES ('^userContextId=1', 'c', 'x', 'container.example', '/');\n\
INSERT INTO moz_cookies VALUES ('', 'b', 'x', 'private-bank.example', '/');";
        let out = std::process::Command::new("sqlite3")
            .arg(&ff_db)
            .arg(ff_sql)
            .output()
            .unwrap();
        assert!(
            out.status.success(),
            "{}",
            String::from_utf8_lossy(&out.stderr)
        );

        // 3. Symlinked Brave DB pointing at an outside SQLite file must be refused.
        let outside = tempfile::tempdir().unwrap();
        let outside_db = outside.path().join("Cookies");
        let out = std::process::Command::new("sqlite3")
            .arg(&outside_db)
            .arg("CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB); INSERT INTO cookies VALUES ('symlink-escaped.example', '', 's', 'v', X'');")
            .output()
            .unwrap();
        assert!(out.status.success());
        let brave_dir = home
            .path()
            .join(".config/BraveSoftware/Brave-Browser/Default/Network");
        std::fs::create_dir_all(&brave_dir).unwrap();
        std::os::unix::fs::symlink(&outside_db, brave_dir.join("Cookies")).unwrap();

        let discovered = discover_domains(home.path(), Os::Linux, &["blocked-by-hub.example"]);
        let map: BTreeMap<String, Vec<Browser>> = discovered
            .into_iter()
            .map(|d| (d.domain, d.browsers))
            .collect();
        assert_eq!(
            map.get("github.com").map(Vec::as_slice),
            Some(&[Browser::Firefox, Browser::Chrome][..])
        );
        assert_eq!(
            map.get("linear.app").map(Vec::as_slice),
            Some(&[Browser::Chrome][..])
        );
        assert_eq!(
            map.get("notion.so").map(Vec::as_slice),
            Some(&[Browser::Firefox][..])
        );
        for excluded in [
            "chase.com",
            "1password.com",
            "blocked-by-hub.example",
            "partitioned.example",
            "container.example",
            "private-bank.example",
            "symlink-escaped.example",
            "localhost",
            "127.0.0.1",
        ] {
            assert!(
                !map.contains_key(excluded),
                "{excluded} must never be discovered: {map:?}"
            );
        }

        // 4. Safari .binarycookies domain-only parsing on macOS.
        let mac_home = tempfile::tempdir().unwrap();
        let safari_dir = mac_home.path().join("Library/Cookies");
        std::fs::create_dir_all(&safari_dir).unwrap();
        let bin = build_binarycookies(&[
            (".figma.com", "sid", "safari-secret-value"),
            (".paypal.com", "sid", "bank-secret"),
        ]);
        std::fs::write(safari_dir.join("Cookies.binarycookies"), bin).unwrap();
        let mac_found = discover_domains(mac_home.path(), Os::MacOs, &[]);
        assert_eq!(mac_found.len(), 1);
        assert_eq!(mac_found[0].domain, "figma.com");
        assert_eq!(mac_found[0].browsers, vec![Browser::Safari]);
    }
}
