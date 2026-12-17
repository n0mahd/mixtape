//! Cookie sync's pure rules and store port (decision 0110): which browser a machine reads,
//! what a cookie's metadata may be, which cookies the owner's policy keeps, and the
//! vault-absent [`port::CookieStore`] port that the hub implements.
//!
//! Nothing here ever holds a cookie's value. Values live only in the hub's vault
//! (`mixtape-keystore`'s `Vault`, sealed by `mixtape-web::cookies::seal`) and in
//! `Secret<String>` on the wire, so a type in this module can be logged, shown on a page or
//! written to `index.json` without leaking a session.

pub mod port;

use serde::{Deserialize, Serialize};

/// The cookie protocol spoken on `/api/cookies/*`.
pub const PROTOCOL: u32 = 1;
/// The longest `name` + `value`, in bytes (what browsers keep).
pub const MAX_VALUE: usize = 4096;
/// The longest cookie name, in bytes.
pub const MAX_NAME: usize = 256;
/// The longest cookie path, in bytes.
pub const MAX_PATH: usize = 1024;
/// The longest domain, in bytes (DNS's limit).
pub const MAX_DOMAIN: usize = 253;
/// The most cookies one push may carry.
pub const MAX_COOKIES_PER_PUSH: usize = 5000;
/// The most domains one push may name (cookies and seen together).
pub const MAX_DOMAINS: usize = 2000;
/// The largest request body `/api/cookies/sync` reads.
pub const MAX_BODY: usize = 4 << 20;
/// Maximum number of discovered browser cookie domains reported per machine.
pub const MAX_DISCOVERED_COOKIE_DOMAINS: usize = 200;

/// Internal, non-routable, or private tailnet TLDs/suffixes that browser discovery never surfaces.
const DISCOVERY_INTERNAL_SUFFIXES: &[&str] = &[
    "local",
    "internal",
    "lan",
    "home",
    "corp",
    "intranet",
    "arpa",
    "onion",
    "invalid",
    "localdomain",
    "ts.net",
];

/// Common two-label public/hosting suffixes where the registrable site sits one label above
/// (e.g. `bbc.co.uk`, `app.vercel.app`, `alice.github.io`).
const TWO_LABEL_PUBLIC_SUFFIXES: &[&str] = &[
    "co.uk",
    "org.uk",
    "ac.uk",
    "gov.uk",
    "com.au",
    "net.au",
    "org.au",
    "gov.au",
    "co.jp",
    "ne.jp",
    "or.jp",
    "go.jp",
    "co.nz",
    "co.za",
    "com.br",
    "com.cn",
    "com.mx",
    "co.kr",
    "com.sg",
    "com.hk",
    "com.tw",
    "co.in",
    "com.tr",
    "com.ar",
    "co.il",
    "com.pl",
    "com.ua",
    "gc.ca",
    "gov.ca",
    "github.io",
    "pages.dev",
    "vercel.app",
    "netlify.app",
    "workers.dev",
    "fly.dev",
    "web.app",
    "firebaseapp.com",
    "herokuapp.com",
    "onrender.com",
];

/// Default sensitive domains (banking, payments, brokerages, password managers, identity
/// providers, tax, and health) that zero-decryption browser discovery NEVER surfaces.
/// An owner can still explicitly type any allowed site into the allowlist form if desired.
const DEFAULT_BLOCKED_COOKIE_DOMAINS: &[&str] = &[
    // Banking, cards & brokerages
    "chase.com",
    "bankofamerica.com",
    "wellsfargo.com",
    "citi.com",
    "citibank.com",
    "capitalone.com",
    "usbank.com",
    "pnc.com",
    "tdbank.com",
    "td.com",
    "schwab.com",
    "fidelity.com",
    "vanguard.com",
    "morganstanley.com",
    "goldmansachs.com",
    "americanexpress.com",
    "amex.com",
    "discover.com",
    "ally.com",
    "sofi.com",
    "chime.com",
    "mercury.com",
    "brex.com",
    "ramp.com",
    "hsbc.com",
    "barclays.co.uk",
    "lloydsbank.co.uk",
    "natwest.com",
    "monzo.com",
    "revolut.com",
    "wise.com",
    "paypal.com",
    "venmo.com",
    "cash.app",
    "stripe.com",
    "plaid.com",
    "robinhood.com",
    "coinbase.com",
    "kraken.com",
    "binance.com",
    "interactivebrokers.com",
    "etrade.com",
    "wealthfront.com",
    "betterment.com",
    "intuit.com",
    "turbotax.com",
    "creditkarma.com",
    "experian.com",
    "equifax.com",
    "transunion.com",
    // Password managers, email vaults & SSO/identity providers
    "1password.com",
    "1password.eu",
    "1password.ca",
    "bitwarden.com",
    "bitwarden.eu",
    "lastpass.com",
    "dashlane.com",
    "nordpass.com",
    "proton.me",
    "protonmail.com",
    "okta.com",
    "auth0.com",
    "duosecurity.com",
    "duo.com",
    "yubico.com",
    "login.gov",
    "id.me",
    // Health
    "mychart.com",
    "healthcare.gov",
];

/// One domain discovered read-only (zero decryption) from a machine's local browser
/// cookie stores. Carries ONLY the normalized domain name and which browser(s) hold
/// cookies for it — never cookie names, counts, paths, or values.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DiscoveredCookieDomain {
    /// Normalized site domain (lowercase ASCII, no leading dot, no `www.`, non-IP,
    /// non-localhost, not on the default sensitive-domain blocklist).
    pub domain: String,
    /// Browsers on this machine whose cookie store holds at least one non-partitioned
    /// cookie for `domain` (sorted and deduplicated).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub browsers: Vec<Browser>,
}

/// The kinds of cookie store a browser keeps.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum BrowserFamily {
    /// `cookies.sqlite`, plain values.
    Firefox,
    /// `Cookies`, values encrypted with the OS keyring's key; injected through CDP.
    Chromium,
    /// iOS/macOS Safari, pushed site-by-site from the Mixtape Safari Web Extension.
    Safari,
}

/// A browser mxtp or the Safari extension can read cookies from or inject them into.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Browser {
    Firefox,
    Zen,
    LibreWolf,
    Floorp,
    Chrome,
    Chromium,
    Brave,
    Edge,
    Arc,
    Dia,
    Ardia,
    Safari,
}

impl Browser {
    /// Every browser, in the order pages list them.
    pub const ALL: [Self; 12] = [
        Self::Chrome,
        Self::Chromium,
        Self::Brave,
        Self::Edge,
        Self::Arc,
        Self::Dia,
        Self::Ardia,
        Self::Firefox,
        Self::Zen,
        Self::LibreWolf,
        Self::Floorp,
        Self::Safari,
    ];

    /// Which cookie store it keeps.
    #[must_use]
    pub const fn family(self) -> BrowserFamily {
        match self {
            Self::Firefox | Self::Zen | Self::LibreWolf | Self::Floorp => BrowserFamily::Firefox,
            Self::Chrome
            | Self::Chromium
            | Self::Brave
            | Self::Edge
            | Self::Arc
            | Self::Dia
            | Self::Ardia => BrowserFamily::Chromium,
            Self::Safari => BrowserFamily::Safari,
        }
    }

    /// Its name as people write it: "Chrome", "`LibreWolf`", "Safari".
    #[must_use]
    pub const fn name(self) -> &'static str {
        match self {
            Self::Firefox => "Firefox",
            Self::Zen => "Zen",
            Self::LibreWolf => "LibreWolf",
            Self::Floorp => "Floorp",
            Self::Chrome => "Chrome",
            Self::Chromium => "Chromium",
            Self::Brave => "Brave",
            Self::Edge => "Edge",
            Self::Arc => "Arc",
            Self::Dia => "Dia",
            Self::Ardia => "Ardia",
            Self::Safari => "Safari",
        }
    }

    /// Its id on the wire and in forms: "chrome", "librewolf", "safari".
    #[must_use]
    pub const fn slug(self) -> &'static str {
        match self {
            Self::Firefox => "firefox",
            Self::Zen => "zen",
            Self::LibreWolf => "librewolf",
            Self::Floorp => "floorp",
            Self::Chrome => "chrome",
            Self::Chromium => "chromium",
            Self::Brave => "brave",
            Self::Edge => "edge",
            Self::Arc => "arc",
            Self::Dia => "dia",
            Self::Ardia => "ardia",
            Self::Safari => "safari",
        }
    }

    /// The browser with this slug.
    #[must_use]
    pub fn from_slug(slug: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|b| b.slug() == slug)
    }
}

/// A cookie's `SameSite` attribute.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum SameSite {
    #[default]
    Unspecified,
    None,
    Lax,
    Strict,
}

impl SameSite {
    /// "Lax", or "" when unspecified.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Unspecified => "",
            Self::None => "None",
            Self::Lax => "Lax",
            Self::Strict => "Strict",
        }
    }
}

/// What the owner lets one machine do with cookies. Reading cookies (`Source` / `Both`)
/// also needs the machine's own local consent (`Consent::source`): two keys, one on the hub
/// and one on the machine. Receiving cookies (`Sink` / `Both`) is hub-controlled and only
/// ever injects into Mixtape's dedicated sink browser over UID-checked CDP.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Role {
    #[default]
    Off,
    /// Its browser's cookies are read and sent to the hub.
    Source,
    /// The hub's kept cookies are injected into its browser.
    Sink,
    Both,
}

impl Role {
    #[must_use]
    pub const fn sources(self) -> bool {
        matches!(self, Self::Source | Self::Both)
    }

    #[must_use]
    pub const fn sinks(self) -> bool {
        matches!(self, Self::Sink | Self::Both)
    }

    #[must_use]
    pub const fn slug(self) -> &'static str {
        match self {
            Self::Off => "off",
            Self::Source => "source",
            Self::Sink => "sink",
            Self::Both => "both",
        }
    }

    #[must_use]
    pub fn from_slug(slug: &str) -> Option<Self> {
        [Self::Off, Self::Source, Self::Sink, Self::Both]
            .into_iter()
            .find(|r| r.slug() == slug)
    }
}

/// What a machine's owner agreed to on that machine (`mxtp cookies enable`), reported with
/// every sync. `source` is the mandatory local key for browser cookie capture (the hub's
/// role alone never starts capture); `sink` is retained for wire/config compatibility while
/// sinks are controlled from the hub.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Consent {
    #[serde(default)]
    pub source: bool,
    #[serde(default)]
    pub sink: bool,
}

/// What a policy does with a domain no rule names.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Mode {
    /// Only domains the owner kept sync. With no rules, nothing does.
    #[default]
    Allowlist,
    /// Every domain syncs unless the owner revoked it.
    Blocklist,
}

/// A rule's decision.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Verdict {
    Keep,
    Revoke,
}

/// Where a domain stands, for the pages.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Status {
    Kept,
    Revoked,
    NotSynced,
}

impl Status {
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Kept => "Synced",
            Self::Revoked => "Blocked",
            Self::NotSynced => "Not synced",
        }
    }

    #[must_use]
    pub const fn slug(self) -> &'static str {
        match self {
            Self::Kept => "kept",
            Self::Revoked => "revoked",
            Self::NotSynced => "not",
        }
    }
}

/// Which cookie: a browser keeps one value per domain, name and path.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
pub struct CookieKey {
    /// Normalized ([`normalize_domain`]): lowercase, no leading dot.
    pub domain: String,
    pub name: String,
    pub path: String,
}

/// Which scheme originally set a cookie (Chromium's `source_scheme` column).
///
/// Preserved across sync so `secure = false` cookies originally set over HTTPS (such as
/// `.google.com` `SID`/`HSID`/`APISID`/`SIDCC`) retain `sourceScheme = "Secure"` when
/// injected over CDP instead of being downgraded by Schemeful `SameSite`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SourceScheme {
    #[default]
    Unspecified,
    NonSecure,
    Secure,
}

/// Everything about a cookie but its value. Its flags are the browser's own, one bool
/// each, as every cookie store keeps them.
#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CookieMeta {
    #[serde(flatten)]
    pub key: CookieKey,
    /// Set without a `Domain` attribute: sent to that host only, not its subdomains.
    #[serde(default)]
    pub host_only: bool,
    #[serde(default)]
    pub secure: bool,
    #[serde(default)]
    pub http_only: bool,
    #[serde(default)]
    pub same_site: SameSite,
    /// Unix seconds; None for a session cookie.
    #[serde(default)]
    pub expires: Option<i64>,
    /// The site may bind it to the device it was made on ([`may_be_device_bound`]), so it
    /// may not work anywhere else.
    #[serde(default)]
    pub bound_hint: bool,
    /// Which scheme originally created the cookie (for Schemeful `SameSite` on
    /// `secure = false` cookies).
    #[serde(default)]
    pub source_scheme: SourceScheme,
}

/// One rule: `"github.com"` matches `github.com` and every `*.github.com`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Rule {
    pub pattern: String,
    pub verdict: Verdict,
}

/// The owner's cookie policy. Its `version` goes up with every change, so a machine can
/// ask for it only when it moved.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Policy {
    #[serde(default)]
    pub mode: Mode,
    #[serde(default)]
    pub rules: Vec<Rule>,
    /// Single cookies the owner revoked.
    #[serde(default)]
    pub revoked: Vec<CookieKey>,
    #[serde(default)]
    pub version: u64,
}

/// What a sink must remove from the cookies it injected.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Tombstone {
    Cookie(CookieKey),
    Domain(String),
    All,
}

/// A domain a source machine has cookies for, and how many. Never a name or value.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct SeenDomain {
    pub domain: String,
    pub cookies: u32,
}

/// Why a Chromium browser's OS keyring password couldn't be read on a source machine.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum KeyringIssue {
    /// Linux: neither `secret-tool` nor `kwallet-query` is installed.
    ToolMissing,
    /// Linux: keyring tool ran but found no unlocked Safe Storage password.
    Unavailable,
    /// macOS: Keychain lookup was denied or timed out.
    KeychainDenied,
}

/// What a source machine says about reading its browser, for the Cookies page.
/// Counts and safe enums only — never a domain, cookie name, path or value.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SourceStatus {
    /// No supported browser with a cookie store was found for the selected browser(s).
    #[serde(default)]
    pub no_browsers: bool,
    /// How many encrypted cookies couldn't be decrypted with the available keyring keys.
    #[serde(default)]
    pub undecryptable: u32,
    /// Why a Chromium keyring password couldn't be read, if any lookup failed.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub keyring_issue: Option<KeyringIssue>,
    /// Unix seconds of the last successful read from a browser profile.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub read_at: Option<i64>,
}

/// What a sink machine says about its browser, for the Cookies page.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct SinkStatus {
    pub browser: Browser,
    /// The browser was running (and reachable) when mxtp last tried.
    #[serde(default)]
    pub open: bool,
    /// Unix seconds of the last injection.
    #[serde(default)]
    pub injected_at: Option<i64>,
    /// The loopback CDP port this sink checks (default 9223 when omitted by older clients).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cdp_port: Option<u16>,
}

/// What `GET /api/cookies/policy` answers a machine (and `POST /api/cookies/sync`
/// carries): whether cookie sync is on, what the owner lets this machine do, and the
/// policy a source filters with before anything leaves the machine. The hard blocks are
/// the hub's own host and session cookie name, refused whatever the policy says.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct PolicyAnswer {
    pub protocol: u32,
    pub enabled: bool,
    pub role: Role,
    /// The browser the owner picked for this machine to read as a source; None lets
    /// mxtp pick the one it finds.
    #[serde(default)]
    pub browser: Option<Browser>,
    pub policy: Policy,
    #[serde(default)]
    pub hard_block_hosts: Vec<String>,
    #[serde(default)]
    pub hard_block_names: Vec<String>,
}

/// Why a cookie or domain was refused. No variant carries a value.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum CookieError {
    #[error("that isn't a valid domain")]
    BadDomain,
    #[error("an IP address or loopback host can't have synced cookies")]
    IpLiteral,
    #[error(
        "a cookie name is 1 to {MAX_NAME} bytes without spaces, ';', '=' or control characters"
    )]
    BadName,
    #[error(
        "a cookie path starts with '/', is at most {MAX_PATH} bytes and has no control characters"
    )]
    BadPath,
    #[error("a cookie's name and value together are at most {MAX_VALUE} bytes")]
    TooLong,
    #[error("a SameSite=None cookie must be Secure")]
    InsecureSameSiteNone,
    #[error("a __Secure- or __Host- cookie on {0} doesn't meet its prefix's rules")]
    BadPrefix(String),
}

fn is_ctl(c: char) -> bool {
    c.is_ascii_control() || c == '\u{7f}'
}

/// A domain as cookie sync keys it: lowercase ASCII (punycode for others), at most one
/// leading dot taken off (whether a cookie is host-only is kept apart), 1 to 253 bytes of
/// letter-digit-hyphen labels of 1 to 63 bytes. IP addresses and loopback names are
/// refused: their cookies mean nothing on another machine.
///
/// # Errors
/// [`CookieError::IpLiteral`] for an address or `localhost`, else
/// [`CookieError::BadDomain`].
pub fn normalize_domain(raw: &str) -> Result<String, CookieError> {
    if raw.starts_with('[') || raw.contains(':') {
        return Err(CookieError::IpLiteral);
    }
    let d = raw.strip_prefix('.').unwrap_or(raw);
    if d.is_empty() || d.len() > MAX_DOMAIN || !d.is_ascii() {
        return Err(CookieError::BadDomain);
    }
    let d = d.to_ascii_lowercase();
    let labels: Vec<&str> = d.split('.').collect();
    for l in &labels {
        let ok = !l.is_empty()
            && l.len() <= 63
            && l.bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
            && !l.starts_with('-')
            && !l.ends_with('-');
        if !ok {
            return Err(CookieError::BadDomain);
        }
    }
    // A last label of digits is an IPv4 address in some spelling (1.2.3.4, 127.1, 0x7f…).
    let last = labels.last().copied().unwrap_or_default();
    if last.bytes().all(|b| b.is_ascii_digit()) || d.parse::<std::net::Ipv4Addr>().is_ok() {
        return Err(CookieError::IpLiteral);
    }
    if d == "localhost" || d.ends_with(".localhost") {
        return Err(CookieError::IpLiteral);
    }
    Ok(d)
}

impl CookieMeta {
    /// Checks the metadata and the length of the value it comes with (`value_len`; the
    /// value itself never reaches this crate).
    ///
    /// # Errors
    /// The first rule it breaks.
    pub fn validate(&self, value_len: usize) -> Result<(), CookieError> {
        let k = &self.key;
        if k.domain.len() > MAX_DOMAIN || normalize_domain(&k.domain)? != k.domain {
            return Err(CookieError::BadDomain);
        }
        let name_ok = !k.name.is_empty()
            && k.name.len() <= MAX_NAME
            && !k
                .name
                .chars()
                .any(|c| is_ctl(c) || c == ';' || c == '=' || c.is_whitespace());
        if !name_ok {
            return Err(CookieError::BadName);
        }
        let path_ok = k.path.starts_with('/')
            && k.path.len() <= MAX_PATH
            && !k.path.chars().any(|c| is_ctl(c) || c == ';');
        if !path_ok {
            return Err(CookieError::BadPath);
        }
        if k.name.len().saturating_add(value_len) > MAX_VALUE {
            return Err(CookieError::TooLong);
        }
        if self.same_site == SameSite::None && !self.secure {
            return Err(CookieError::InsecureSameSiteNone);
        }
        let lower = k.name.to_ascii_lowercase();
        let secure_prefix = lower.starts_with("__secure-") && !self.secure;
        let host_prefix =
            lower.starts_with("__host-") && (!self.secure || !self.host_only || k.path != "/");
        if secure_prefix || host_prefix {
            return Err(CookieError::BadPrefix(k.domain.clone()));
        }
        Ok(())
    }
}

/// A rule's pattern as it is compared: lowercase, no `*.` or leading dot.
fn pattern_of(pattern: &str) -> String {
    let p = pattern.trim();
    let p = p.strip_prefix("*.").unwrap_or(p);
    let p = p.strip_prefix('.').unwrap_or(p);
    p.to_ascii_lowercase()
}

fn within(domain: &str, host: &str) -> bool {
    !host.is_empty()
        && (domain == host
            || (domain.len() > host.len()
                && domain.ends_with(host)
                && domain.as_bytes()[domain.len() - host.len() - 1] == b'.'))
}

/// Whether `pattern` (`"github.com"`, `"*.github.com"` or `".github.com"`) covers
/// `domain`: the domain itself or any subdomain of it.
#[must_use]
pub fn rule_matches(pattern: &str, domain: &str) -> bool {
    within(&domain.to_ascii_lowercase(), &pattern_of(pattern))
}

impl Policy {
    /// What happens to one cookie. In order: a hard-blocked host (that host or under it) or
    /// cookie name is always revoked, whatever the rules say; then a single cookie the
    /// owner revoked; then the most specific matching rule (the longest pattern; a revoke
    /// wins a tie); then the mode (an allowlist revokes, a blocklist keeps).
    #[must_use]
    pub fn decides(
        &self,
        key: &CookieKey,
        hard_block_hosts: &[&str],
        hard_block_names: &[&str],
    ) -> Verdict {
        let domain = key.domain.to_ascii_lowercase();
        if hard_block_hosts
            .iter()
            .any(|h| within(&domain, &h.to_ascii_lowercase()))
            || hard_block_names
                .iter()
                .any(|n| n.eq_ignore_ascii_case(&key.name))
        {
            return Verdict::Revoke;
        }
        if self.revoked.iter().any(|r| {
            r.domain.eq_ignore_ascii_case(&domain) && r.name == key.name && r.path == key.path
        }) {
            return Verdict::Revoke;
        }
        self.rule_for(&domain).unwrap_or(match self.mode {
            Mode::Allowlist => Verdict::Revoke,
            Mode::Blocklist => Verdict::Keep,
        })
    }

    /// The most specific rule's verdict for `domain`, if any rule matches it.
    #[must_use]
    pub fn rule_for(&self, domain: &str) -> Option<Verdict> {
        self.rules
            .iter()
            .filter(|r| rule_matches(&r.pattern, domain))
            .max_by_key(|r| (pattern_of(&r.pattern).len(), r.verdict == Verdict::Revoke))
            .map(|r| r.verdict)
    }

    /// Whether any domain can match this policy.
    ///
    /// In [`Mode::Allowlist`], returns `false` when there are no [`Verdict::Keep`] rules so
    /// a source machine does not even open or decrypt its browser cookie store.
    #[must_use]
    pub fn may_keep_any(&self) -> bool {
        self.mode == Mode::Blocklist || self.rules.iter().any(|r| r.verdict == Verdict::Keep)
    }

    /// Whether `domain` may be observed or stored in `seen` under this policy.
    ///
    /// Hard-blocked hosts are never observed. In [`Mode::Allowlist`], only domains whose
    /// status is [`Status::Kept`] (matching an active `Keep` rule and not revoked) may be
    /// observed, so non-allowlisted browsing history never leaves a source or enters hub
    /// state. In [`Mode::Blocklist`], any non-hard-blocked domain may be observed.
    #[must_use]
    pub fn may_observe(&self, domain: &str, hard_block_hosts: &[&str]) -> bool {
        let domain = domain.to_ascii_lowercase();
        if hard_block_hosts
            .iter()
            .any(|h| within(&domain, &h.to_ascii_lowercase()))
        {
            return false;
        }
        match self.mode {
            Mode::Allowlist => self.domain_status(&domain, hard_block_hosts) == Status::Kept,
            Mode::Blocklist => true,
        }
    }

    /// Where a whole domain stands: a hard-blocked host or a revoking rule is
    /// [`Status::Revoked`]; a keeping rule (or a blocklist) [`Status::Kept`]; otherwise
    /// [`Status::NotSynced`].
    #[must_use]
    pub fn domain_status(&self, domain: &str, hard_block_hosts: &[&str]) -> Status {
        let domain = domain.to_ascii_lowercase();
        if hard_block_hosts
            .iter()
            .any(|h| within(&domain, &h.to_ascii_lowercase()))
        {
            return Status::Revoked;
        }
        match (self.rule_for(&domain), self.mode) {
            (Some(Verdict::Revoke), _) => Status::Revoked,
            (Some(Verdict::Keep), _) | (None, Mode::Blocklist) => Status::Kept,
            (None, Mode::Allowlist) => Status::NotSynced,
        }
    }
}

/// Google's short-lived session-timestamp cookies, which Device Bound Session Credentials
/// may tie to the machine that made them: synced elsewhere they may simply not work.
#[must_use]
pub fn may_be_device_bound(domain: &str, name: &str) -> bool {
    matches!(name, "__Secure-1PSIDTS" | "__Secure-3PSIDTS")
        && within(&domain.to_ascii_lowercase(), "google.com")
}

/// A Firefox `moz_cookies.expiry` as Unix seconds. Firefox stores seconds, but some builds
/// wrote milliseconds; zero or less is a session cookie.
#[must_use]
pub const fn firefox_expiry(raw: i64) -> Option<i64> {
    if raw <= 0 {
        None
    } else if raw > 100_000_000_000 {
        Some(raw / 1000)
    } else {
        Some(raw)
    }
}

/// A Chromium `expires_utc` (microseconds since 1601) as Unix seconds; None for a session
/// cookie (`has_expires` false, or no time).
#[must_use]
pub const fn chromium_expiry(us_since_1601: i64, has_expires: bool) -> Option<i64> {
    if !has_expires || us_since_1601 <= 0 {
        None
    } else {
        Some(us_since_1601 / 1_000_000 - 11_644_473_600)
    }
}

/// Whether the cookie had expired by `now_unix`. A session cookie never has.
#[must_use]
pub fn expired(meta: &CookieMeta, now_unix: i64) -> bool {
    meta.expires.is_some_and(|e| e <= now_unix)
}

/// Whether `domain` is on the default sensitive-domain blocklist (banking, payments,
/// brokerages, password managers, SSO/identity providers, government/military TLDs, or
/// banking-named hosts) and must never be surfaced by browser cookie discovery.
#[must_use]
pub fn is_sensitive_cookie_domain(domain: &str) -> bool {
    let d = domain.trim().strip_prefix('.').unwrap_or(domain.trim());
    if d.is_empty() {
        return true;
    }
    let lower = d.to_ascii_lowercase();
    if DEFAULT_BLOCKED_COOKIE_DOMAINS
        .iter()
        .any(|blocked| within(&lower, blocked))
    {
        return true;
    }
    let labels: Vec<&str> = lower.split('.').collect();
    if let Some(&tld) = labels.last()
        && matches!(tld, "gov" | "mil")
    {
        return true;
    }
    if labels.len() >= 2 && labels[labels.len() - 2] == "gov" {
        return true;
    }
    // Any label with a hyphen-delimited bank/banking/creditunion token (e.g. `bank.com`,
    // `private-bank.example`, `onlinebanking.test`).
    labels.iter().any(|label| {
        *label == "bank"
            || *label == "banking"
            || *label == "creditunion"
            || *label == "onlinebanking"
            || label
                .split('-')
                .any(|part| matches!(part, "bank" | "banking" | "creditunion"))
    })
}

/// Collapses a normalized multi-label hostname to its clean registrable site domain
/// (matching Mixtape's allowlist model where `"github.com"` covers `*.github.com`).
fn registrable_site_domain(normalized: &str) -> String {
    let stripped = port::strip_www(normalized.to_owned());
    let labels: Vec<&str> = stripped.split('.').collect();
    if labels.len() <= 2 {
        return stripped;
    }
    let last_two = format!("{}.{}", labels[labels.len() - 2], labels[labels.len() - 1]);
    if TWO_LABEL_PUBLIC_SUFFIXES.contains(&last_two.as_str()) {
        format!("{}.{last_two}", labels[labels.len() - 3])
    } else {
        last_two
    }
}

/// Normalizes and validates a raw browser cookie host for zero-decryption discovery.
///
/// Rejects invalid hostnames, IPs, `localhost`, single-label/internal hosts, `.ts.net`
/// tailnet hosts, secret-shaped strings, and any domain on the default sensitive-domain
/// blocklist ([`is_sensitive_cookie_domain`]).
#[must_use]
pub fn normalize_discovered_cookie_domain(raw: &str) -> Option<String> {
    let trimmed = raw.trim();
    if trimmed.is_empty()
        || trimmed.chars().any(|c| c.is_control() || c.is_whitespace())
        || crate::catalog::secret::looks_secret(trimmed)
        || crate::catalog::secret::key_like_name(trimmed)
    {
        return None;
    }
    let normalized = normalize_domain(trimmed).ok()?;
    if !normalized.contains('.') {
        return None;
    }
    if DISCOVERY_INTERNAL_SUFFIXES
        .iter()
        .any(|suffix| within(&normalized, suffix))
    {
        return None;
    }
    // Check sensitivity both before and after collapsing subdomains so e.g. `bank.example.com`
    // and `sub.chase.com` are both excluded.
    if is_sensitive_cookie_domain(&normalized) {
        return None;
    }
    let site = registrable_site_domain(&normalized);
    if !site.contains('.')
        || site.len() > MAX_DOMAIN
        || DISCOVERY_INTERNAL_SUFFIXES
            .iter()
            .any(|suffix| within(&site, suffix))
        || is_sensitive_cookie_domain(&site)
        || crate::catalog::secret::looks_secret(&site)
        || crate::catalog::secret::key_like_name(&site)
    {
        return None;
    }
    Some(site)
}

/// Sanitizes, deduplicates, sorts, and caps a list of discovered browser cookie domains
/// before persisting on the hub or displaying in UI.
#[must_use]
pub fn sanitize_discovered_cookie_domains(
    raw: Vec<DiscoveredCookieDomain>,
) -> Vec<DiscoveredCookieDomain> {
    let mut by_domain: std::collections::BTreeMap<String, std::collections::BTreeSet<Browser>> =
        std::collections::BTreeMap::new();
    for item in raw {
        let Some(domain) = normalize_discovered_cookie_domain(&item.domain) else {
            continue;
        };
        if !by_domain.contains_key(&domain) && by_domain.len() >= MAX_DISCOVERED_COOKIE_DOMAINS {
            continue;
        }
        let browsers = by_domain.entry(domain).or_default();
        for b in item.browsers.into_iter().take(Browser::ALL.len()) {
            browsers.insert(b);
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

    fn key(domain: &str, name: &str) -> CookieKey {
        CookieKey {
            domain: domain.to_owned(),
            name: name.to_owned(),
            path: "/".to_owned(),
        }
    }

    fn meta(domain: &str, name: &str) -> CookieMeta {
        CookieMeta {
            key: key(domain, name),
            host_only: false,
            secure: true,
            http_only: true,
            same_site: SameSite::Lax,
            expires: Some(2_000_000_000),
            bound_hint: false,
            source_scheme: SourceScheme::Unspecified,
        }
    }

    #[test]
    fn domains_normalize_or_are_refused() {
        let ok = [
            (".GitHub.com", "github.com"),
            ("github.com", "github.com"),
            ("a-b.example.co.uk", "a-b.example.co.uk"),
            ("xn--bcher-kva.example", "xn--bcher-kva.example"),
            ("intranet", "intranet"),
            ("1password.com", "1password.com"),
        ];
        for (raw, want) in ok {
            assert_eq!(normalize_domain(raw).as_deref(), Ok(want), "{raw}");
        }
        let ip = [
            "127.0.0.1",
            "10.0.0.8",
            ".192.168.1.1",
            "127.1",
            "[::1]",
            "::1",
            "fe80::1",
            "localhost",
            "app.localhost",
        ];
        for raw in ip {
            assert_eq!(normalize_domain(raw), Err(CookieError::IpLiteral), "{raw}");
        }
        let long_label = format!("{}.com", "a".repeat(64));
        let long = format!("{}com", "abcdefghi.".repeat(26));
        let bad = [
            "",
            ".",
            "..github.com",
            "github..com",
            "github.com.",
            "-github.com",
            "github-.com",
            "git hub.com",
            "git_hub.com",
            "bücher.example",
            "github.com/path",
            long_label.as_str(),
            long.as_str(),
        ];
        for raw in bad {
            assert_eq!(
                normalize_domain(raw),
                Err(CookieError::BadDomain),
                "{raw:?}"
            );
        }
    }

    #[test]
    fn metadata_is_checked() {
        assert_eq!(meta("github.com", "user_session").validate(40), Ok(()));
        let cases: Vec<(CookieMeta, usize, CookieError)> = vec![
            (meta("GitHub.com", "a"), 1, CookieError::BadDomain),
            (meta("127.0.0.1", "a"), 1, CookieError::IpLiteral),
            (meta("github.com", ""), 1, CookieError::BadName),
            (meta("github.com", "a;b"), 1, CookieError::BadName),
            (meta("github.com", "a=b"), 1, CookieError::BadName),
            (meta("github.com", "a b"), 1, CookieError::BadName),
            (meta("github.com", "a\u{1}"), 1, CookieError::BadName),
            (
                meta("github.com", &"n".repeat(MAX_NAME + 1)),
                1,
                CookieError::BadName,
            ),
            (
                meta("github.com", "abc"),
                MAX_VALUE - 2,
                CookieError::TooLong,
            ),
        ];
        for (m, len, want) in cases {
            assert_eq!(m.validate(len), Err(want), "{:?}", m.key);
        }
        assert_eq!(meta("github.com", "abc").validate(MAX_VALUE - 3), Ok(()));
        let mut m = meta("github.com", "a");
        m.key.path = "nope".into();
        assert_eq!(m.validate(1), Err(CookieError::BadPath));
        m.key.path = format!("/{}", "p".repeat(MAX_PATH));
        assert_eq!(m.validate(1), Err(CookieError::BadPath));
        m.key.path = "/a\nb".into();
        assert_eq!(m.validate(1), Err(CookieError::BadPath));
        let mut m = meta("github.com", "a");
        m.same_site = SameSite::None;
        m.secure = false;
        assert_eq!(m.validate(1), Err(CookieError::InsecureSameSiteNone));
        let mut m = meta("github.com", "__Host-x");
        assert!(matches!(m.validate(1), Err(CookieError::BadPrefix(_))));
        m.host_only = true;
        assert_eq!(m.validate(1), Ok(()));
        let mut m = meta("github.com", "__Secure-x");
        m.secure = false;
        assert!(matches!(m.validate(1), Err(CookieError::BadPrefix(_))));
    }

    #[test]
    fn rules_match_a_domain_and_its_subdomains() {
        let table = [
            ("github.com", "github.com", true),
            ("github.com", "gist.github.com", true),
            ("*.github.com", "a.b.github.com", true),
            (".github.com", "github.com", true),
            ("GitHub.com", "github.com", true),
            ("github.com", "notgithub.com", false),
            ("github.com", "github.com.evil.test", false),
            ("gist.github.com", "github.com", false),
            ("", "github.com", false),
        ];
        for (pattern, domain, want) in table {
            assert_eq!(rule_matches(pattern, domain), want, "{pattern} {domain}");
        }
    }

    #[test]
    fn the_policy_decides_in_order() {
        let hard_hosts = ["hub.example.ts.net"];
        let hard_names = ["__Host-mixtape"];
        let mut p = Policy::default();
        let d = |p: &Policy, k: &CookieKey| p.decides(k, &hard_hosts, &hard_names);
        // An empty allowlist syncs nothing.
        assert_eq!(d(&p, &key("github.com", "s")), Verdict::Revoke);
        p.mode = Mode::Blocklist;
        assert_eq!(d(&p, &key("github.com", "s")), Verdict::Keep);
        // Hard blocks win over a blocklist and over a keeping rule.
        p.rules.push(Rule {
            pattern: "example.ts.net".into(),
            verdict: Verdict::Keep,
        });
        for k in [
            key("hub.example.ts.net", "s"),
            key("x.hub.example.ts.net", "s"),
            key("github.com", "__Host-mixtape"),
            key("github.com", "__host-MIXTAPE"),
        ] {
            assert_eq!(d(&p, &k), Verdict::Revoke, "{k:?}");
        }
        assert_eq!(d(&p, &key("example.ts.net", "s")), Verdict::Keep);
        // Most specific rule wins.
        p.mode = Mode::Allowlist;
        p.rules = vec![
            Rule {
                pattern: "google.com".into(),
                verdict: Verdict::Keep,
            },
            Rule {
                pattern: "ads.google.com".into(),
                verdict: Verdict::Revoke,
            },
        ];
        assert_eq!(d(&p, &key("mail.google.com", "s")), Verdict::Keep);
        assert_eq!(d(&p, &key("x.ads.google.com", "s")), Verdict::Revoke);
        // A revoke wins a tie.
        p.rules.push(Rule {
            pattern: "*.google.com".into(),
            verdict: Verdict::Revoke,
        });
        assert_eq!(d(&p, &key("google.com", "s")), Verdict::Revoke);
        p.rules.pop();
        // A revoked single cookie beats a keeping rule.
        p.revoked.push(key("google.com", "NID"));
        assert_eq!(d(&p, &key("google.com", "NID")), Verdict::Revoke);
        assert_eq!(d(&p, &key("google.com", "SID")), Verdict::Keep);
    }

    #[test]
    fn domain_status_reads_rules_and_mode() {
        let mut p = Policy::default();
        let hard = ["hub.example.ts.net"];
        assert_eq!(p.domain_status("github.com", &hard), Status::NotSynced);
        assert_eq!(
            p.domain_status("hub.example.ts.net", &hard),
            Status::Revoked
        );
        p.rules.push(Rule {
            pattern: "github.com".into(),
            verdict: Verdict::Keep,
        });
        assert_eq!(p.domain_status("gist.github.com", &hard), Status::Kept);
        p.mode = Mode::Blocklist;
        assert_eq!(p.domain_status("gitlab.com", &hard), Status::Kept);
        p.rules[0].verdict = Verdict::Revoke;
        assert_eq!(p.domain_status("github.com", &hard), Status::Revoked);
    }

    #[test]
    fn allowlist_observes_only_kept_domains_and_skips_when_empty() {
        let hard = ["hub.example.ts.net"];
        let mut p = Policy::default();
        assert!(!p.may_keep_any());
        assert!(!p.may_observe("github.com", &hard));
        assert!(!p.may_observe("hub.example.ts.net", &hard));

        // Revoke-only rules in allowlist mode still cannot keep anything.
        p.rules.push(Rule {
            pattern: "bank.com".into(),
            verdict: Verdict::Revoke,
        });
        assert!(!p.may_keep_any());
        assert!(!p.may_observe("bank.com", &hard));

        // Adding a keep rule allows observing that domain and its subdomains only,
        // unless a more specific revoke or hard block overrides it.
        p.rules.push(Rule {
            pattern: "github.com".into(),
            verdict: Verdict::Keep,
        });
        p.rules.push(Rule {
            pattern: "gist.github.com".into(),
            verdict: Verdict::Revoke,
        });
        p.rules.push(Rule {
            pattern: "example.ts.net".into(),
            verdict: Verdict::Keep,
        });
        assert!(p.may_keep_any());
        assert!(p.may_observe("github.com", &hard));
        assert!(p.may_observe("api.github.com", &hard));
        assert!(!p.may_observe("gist.github.com", &hard));
        assert!(!p.may_observe("gitlab.com", &hard));
        assert!(p.may_observe("example.ts.net", &hard));
        assert!(!p.may_observe("hub.example.ts.net", &hard));
        assert!(!p.may_observe("sub.hub.example.ts.net", &hard));

        // Blocklist mode observes any non-hard-blocked domain.
        p.mode = Mode::Blocklist;
        assert!(p.may_keep_any());
        assert!(p.may_observe("gitlab.com", &hard));
        assert!(p.may_observe("bank.com", &hard));
        assert!(!p.may_observe("hub.example.ts.net", &hard));
    }

    #[test]
    fn device_bound_cookies_are_flagged() {
        assert!(may_be_device_bound("google.com", "__Secure-1PSIDTS"));
        assert!(may_be_device_bound(
            "accounts.google.com",
            "__Secure-3PSIDTS"
        ));
        assert!(!may_be_device_bound("google.com", "SID"));
        assert!(!may_be_device_bound("notgoogle.com", "__Secure-1PSIDTS"));
    }

    #[test]
    fn expiries_convert() {
        assert_eq!(firefox_expiry(0), None);
        assert_eq!(firefox_expiry(-5), None);
        assert_eq!(firefox_expiry(1_767_225_600), Some(1_767_225_600));
        assert_eq!(firefox_expiry(1_767_225_600_000), Some(1_767_225_600));
        assert_eq!(chromium_expiry(0, true), None);
        assert_eq!(chromium_expiry(13_411_699_200_000_000, false), None);
        // 2026-01-01T00:00:00Z.
        assert_eq!(
            chromium_expiry(13_411_699_200_000_000, true),
            Some(1_767_225_600)
        );
        let mut m = meta("github.com", "s");
        m.expires = Some(100);
        assert!(expired(&m, 100));
        assert!(!expired(&m, 99));
        m.expires = None;
        assert!(!expired(&m, i64::MAX));
    }

    #[test]
    fn wire_shapes_are_stable() {
        let m = meta("github.com", "s");
        let v = serde_json::to_value(&m).unwrap();
        assert_eq!(v["domain"], "github.com");
        assert_eq!(v["same_site"], "lax");
        let back: CookieMeta = serde_json::from_value(v).unwrap();
        assert_eq!(back, m);
        assert_eq!(
            serde_json::to_value(Tombstone::All).unwrap(),
            serde_json::json!("all")
        );
        assert_eq!(
            serde_json::to_value(Tombstone::Domain("a.com".into())).unwrap(),
            serde_json::json!({ "domain": "a.com" })
        );
        assert_eq!(
            serde_json::to_value(Browser::LibreWolf).unwrap(),
            "librewolf"
        );
        assert_eq!(
            serde_json::to_value(Status::NotSynced).unwrap(),
            "not_synced"
        );
        for b in Browser::ALL {
            assert_eq!(Browser::from_slug(b.slug()), Some(b));
            assert_eq!(
                serde_json::to_value(b).unwrap(),
                serde_json::json!(b.slug())
            );
        }
        assert_eq!(Browser::Zen.family(), BrowserFamily::Firefox);
        assert_eq!(Browser::Ardia.family(), BrowserFamily::Chromium);
    }

    #[test]
    fn source_scheme_defaults_and_round_trips() {
        assert_eq!(SourceScheme::default(), SourceScheme::Unspecified);
        for (scheme, wire) in [
            (SourceScheme::Unspecified, "unspecified"),
            (SourceScheme::NonSecure, "non_secure"),
            (SourceScheme::Secure, "secure"),
        ] {
            let v = serde_json::to_value(scheme).unwrap();
            assert_eq!(v, serde_json::json!(wire));
            assert_eq!(serde_json::from_value::<SourceScheme>(v).unwrap(), scheme);
        }
        // Backwards compatibility: CookieMeta JSON from older hubs/sources without
        // `source_scheme` deserializes to `SourceScheme::Unspecified`.
        let legacy = serde_json::json!({
            "domain": "google.com",
            "name": "SID",
            "path": "/",
            "host_only": false,
            "secure": false,
            "http_only": false,
            "same_site": "unspecified",
            "expires": 2_000_000_000,
            "bound_hint": false
        });
        let back: CookieMeta = serde_json::from_value(legacy).unwrap();
        assert_eq!(back.source_scheme, SourceScheme::Unspecified);
    }

    #[test]
    fn discovered_cookie_domains_normalize_filter_sensitive_and_cap() {
        assert_eq!(
            normalize_discovered_cookie_domain(".GitHub.com").as_deref(),
            Some("github.com")
        );
        assert_eq!(
            normalize_discovered_cookie_domain("www.linear.app").as_deref(),
            Some("linear.app")
        );
        assert_eq!(
            normalize_discovered_cookie_domain("api.gist.github.com").as_deref(),
            Some("github.com")
        );
        assert_eq!(
            normalize_discovered_cookie_domain("news.bbc.co.uk").as_deref(),
            Some("bbc.co.uk")
        );
        assert_eq!(
            normalize_discovered_cookie_domain("sub.myapp.vercel.app").as_deref(),
            Some("myapp.vercel.app")
        );
        // Rejects IPs, localhost, single-label, internal TLDs, tailnet, sensitive/banking/auth,
        // and secret-shaped strings.
        for rejected in [
            "127.0.0.1",
            "[::1]",
            "localhost",
            "app.localhost",
            "intranet",
            "printer.local",
            "router.lan",
            "service.internal",
            "hub.example.ts.net",
            "chase.com",
            "secure.chase.com",
            "bankofamerica.com",
            "1password.com",
            "vault.bitwarden.com",
            "login.okta.com",
            "auth0.com",
            "paypal.com",
            "stripe.com",
            "coinbase.com",
            "irs.gov",
            "service.gov.uk",
            "private-bank.example",
            "bank.example.com",
            "sk-ant-api03-secretvalue12345678901234567890.com",
            "ghp_1234567890abcdefghijklmnopqrstuvwxyz.com",
            "bad\ndomain.com",
        ] {
            assert_eq!(
                normalize_discovered_cookie_domain(rejected),
                None,
                "must reject {rejected:?}"
            );
        }

        // Sanitize deduplicates, merges browsers, filters sensitive, and caps at MAX.
        let mut raw = vec![
            DiscoveredCookieDomain {
                domain: ".www.GitHub.com".to_owned(),
                browsers: vec![Browser::Chrome],
            },
            DiscoveredCookieDomain {
                domain: "api.github.com".to_owned(),
                browsers: vec![Browser::Firefox, Browser::Chrome],
            },
            DiscoveredCookieDomain {
                domain: "chase.com".to_owned(),
                browsers: vec![Browser::Chrome],
            },
        ];
        for i in 0..(MAX_DISCOVERED_COOKIE_DOMAINS + 25) {
            raw.push(DiscoveredCookieDomain {
                domain: format!("site-{i:04}.example"),
                browsers: vec![Browser::Brave],
            });
        }
        let cleaned = sanitize_discovered_cookie_domains(raw);
        assert_eq!(cleaned.len(), MAX_DISCOVERED_COOKIE_DOMAINS);
        let gh = cleaned.iter().find(|d| d.domain == "github.com").unwrap();
        assert_eq!(gh.browsers, vec![Browser::Firefox, Browser::Chrome]);
        assert!(!cleaned.iter().any(|d| d.domain == "chase.com"));
    }
}
