//! Where the client keeps its files, its pairing (`client.toml`) and its trust state
//! (`state.json`).

use std::fmt;
use std::path::{Path, PathBuf};

use std::collections::BTreeMap;

use mixtape_core::release::{ClientBuild, OwnerKey, ProjectRef, Source};
use serde::{Deserialize, Serialize};

use crate::fsx;

/// How to pair, for every message that says this login isn't paired.
pub const HOW_TO_PAIR: &str = "To pair, choose Pair on the hub's Machines page and run the command it shows on this machine, or run `mxtp pair <hub-url> <code>`.";

/// Why the pairing or trust file can't be read: a missing one means this login was never
/// paired (or is missing one of the two files), which deserves plain words naming the
/// missing path rather than bare "No such file or directory".
fn unpaired(path: &Path, e: &std::io::Error) -> String {
    if e.kind() == std::io::ErrorKind::NotFound {
        format!(
            "this login isn't paired with a hub yet. Missing {}. {HOW_TO_PAIR}",
            path.display()
        )
    } else {
        format!("can't read {}: {e}", path.display())
    }
}

/// Every path the client uses, derived from the login's home folder.
#[derive(Clone, Debug)]
pub struct Paths {
    pub home: PathBuf,
    /// `~/.config/mixtape/client.toml`
    pub config: PathBuf,
    /// `~/.config/mixtape/cli.toml`
    pub cli: PathBuf,
    /// `~/.local/state/mixtape-client/state.json`
    pub state: PathBuf,
    /// `~/.local/share/mixtape/sources`: one local copy per release source.
    pub sources: PathBuf,
    /// `~/.local/share/mixtape/builtin-skills`: skills mxtp carries itself, such as the
    /// `mixtape` skill that tells agents how to use Mixtape ([`crate::builtin`]).
    pub builtin_skills: PathBuf,
    /// `~/.local/share/mixtape/builtin-t3-themes`: legacy staging folder from older builds
    /// that symlinked built-in T3 Code themes ([`crate::builtin_t3`]).
    pub builtin_t3_themes: PathBuf,
    /// `~/.local/state/mixtape-client/replaced`: copies of what mxtp replaced or removed
    /// when what took its place doesn't hold the same bytes, by UTC date ([`crate::keep`]).
    pub replaced: PathBuf,
    /// `~/.local/state/mixtape-client/last-update.json`: what the last run that changed
    /// something did, for Local Mixtape ([`crate::last`]).
    pub last_update: PathBuf,
    /// `~/.local/state/mixtape-client/ui`: Local Mixtape's address while it runs ([`crate::ui`]).
    pub ui: PathBuf,
    /// `~/.local/state/mixtape-client/outbox`: proposals waiting to reach the hub
    /// ([`crate::outbox`]).
    pub outbox: PathBuf,
    /// `~/.config/mixtape/overrides.toml`: what is turned off on this machine only
    /// ([`crate::overrides`]).
    pub overrides: PathBuf,
    /// `~/.local/share/mixtape/builtin-hooks`: the wrappers of hooks mxtp carries
    /// itself, such as the Artifacts nudge ([`crate::builtin_artifacts`]).
    pub builtin_hooks: PathBuf,
    /// `~/.local/share/mixtape/artifacts`: this machine's copy of the hub's Artifacts
    /// ([`crate::artifacts::mirror`]).
    pub artifacts: PathBuf,
    /// `~/.cache/mixtape-client/preview`: checkouts of an update not applied yet, to show
    /// what it would change ([`crate::preview`]).
    pub preview: PathBuf,
    /// `~/.local/state/mixtape-client/t3-overlay-key.bin`: persistent 32-byte ML-DSA-44
    /// seed (mode `0600`) for `mxtp t3-overlay` ([`crate::t3_overlay`]).
    pub t3_overlay_key: PathBuf,
    /// `~/.local/state/mixtape-client/dream.lock`: exclusive non-overlapping lock held
    /// while a Memory Dreaming pass runs ([`crate::dream`]).
    pub dream_lock: PathBuf,
    /// `~/.local/state/mixtape-client/dream-last-attempt`: Unix timestamp of the last
    /// scheduled dreaming attempt, enforcing failure backoff ([`crate::dream`]).
    pub dream_last_attempt: PathBuf,
    /// `~/.local/state/mixtape-client/dream-last-check`: Unix timestamp of the last
    /// background due-check spawn, throttling idle sync passes ([`crate::dream`]).
    pub dream_last_check: PathBuf,
}

impl Paths {
    #[must_use]
    pub fn new(home: &Path) -> Self {
        Self {
            home: home.to_path_buf(),
            config: home.join(".config/mixtape/client.toml"),
            cli: home.join(".config/mixtape/cli.toml"),
            state: home.join(".local/state/mixtape-client/state.json"),
            sources: home.join(".local/share/mixtape/sources"),
            builtin_skills: home.join(".local/share/mixtape/builtin-skills"),
            builtin_t3_themes: home.join(".local/share/mixtape/builtin-t3-themes"),
            replaced: home.join(".local/state/mixtape-client/replaced"),
            last_update: home.join(".local/state/mixtape-client/last-update.json"),
            ui: home.join(".local/state/mixtape-client/ui"),
            outbox: home.join(".local/state/mixtape-client/outbox"),
            overrides: home.join(".config/mixtape/overrides.toml"),
            builtin_hooks: home.join(".local/share/mixtape/builtin-hooks"),
            artifacts: home.join(".local/share/mixtape/artifacts"),
            preview: home.join(".cache/mixtape-client/preview"),
            t3_overlay_key: home.join(".local/state/mixtape-client/t3-overlay-key.bin"),
            dream_lock: home.join(".local/state/mixtape-client/dream.lock"),
            dream_last_attempt: home.join(".local/state/mixtape-client/dream-last-attempt"),
            dream_last_check: home.join(".local/state/mixtape-client/dream-last-check"),
        }
    }
}

/// Admin CLI credentials for managing machines on a remote hub (`~/.config/mixtape/cli.toml`).
/// Kept separate from `client.toml` so ordinary sync logins stay unprivileged.
#[derive(Clone, Serialize, Deserialize)]
pub struct CliConfig {
    /// The hub's origin, such as `https://hub.example.ts.net:7443`.
    pub hub: String,
    pub token: String,
}

impl fmt::Debug for CliConfig {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("CliConfig")
            .field("hub", &self.hub)
            .field("token", &"<hidden>")
            .finish()
    }
}

impl CliConfig {
    /// # Errors
    /// The file is missing or isn't valid TOML.
    pub fn load(path: &Path) -> Result<Self, String> {
        let text = std::fs::read_to_string(path).map_err(|e| {
            format!(
                "can't read {}: {e}. Create a CLI token in Settings → CLI tokens, then run `mxtp login <hub-url>`.",
                path.display()
            )
        })?;
        toml::from_str(&text).map_err(|e| format!("{} isn't valid: {e}", path.display()))
    }

    /// # Errors
    /// The file couldn't be written.
    pub fn save(&self, path: &Path) -> Result<(), String> {
        let mut text = toml::to_string(self).map_err(|e| e.to_string())?;
        // Preserve any optional `[t3]` section already written to `client.toml`.
        if let Ok(t3) = T3Config::load(path)
            && !t3.is_default()
        {
            #[derive(Serialize)]
            struct OnlyT3<'a> {
                t3: &'a T3Config,
            }
            if let Ok(extra) = toml::to_string(&OnlyT3 { t3: &t3 }) {
                if !text.ends_with('\n') {
                    text.push('\n');
                }
                text.push('\n');
                text.push_str(&extra);
            }
        }
        fsx::write_private(path, text.as_bytes())
            .map_err(|e| format!("can't write {}: {e}", path.display()))
    }
}

/// What pairing gave this login. The token is a secret, so `Debug` hides it.
#[derive(Clone, Serialize, Deserialize)]
pub struct Config {
    /// The hub's origin, such as `https://mixtape.example.ts.net`.
    pub hub: String,
    pub client_id: String,
    pub token: String,
    pub machine: String,
    /// Folders that older setups linked skills to (such as `~/Knowledge/skills`).
    /// Links into them count as Mixtape's, so mxtp may repoint them. `~/` is the home.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub adopt: Vec<String>,
    /// Folders whose direct children are the owner's project checkouts. `~/` is the home.
    #[serde(default = "default_project_roots")]
    pub project_roots: Vec<String>,
    /// The owner's own checkout of the knowledge repo (such as `~/Knowledge`), which
    /// Claude Code's per-repo memory folders link into, so new notes reach git through the
    /// owner's sync. Unset: the first `adopt` folder inside such a checkout.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub memory_store: Option<String>,
    /// Cookie sync's local consent (`[cookies]`, decision 0110): this machine's own key of
    /// the two. The hub's role alone never starts capture or injection.
    #[serde(default, skip_serializing_if = "CookiesConfig::is_default")]
    pub cookies: CookiesConfig,
    /// Whether this machine keeps a copy of the hub's Artifacts, and how much room it may
    /// take (`[artifacts]`).
    #[serde(default, skip_serializing_if = "ArtifactsConfig::is_default")]
    pub artifacts: ArtifactsConfig,
    /// Opt-in local consent for executing queued Live Work Board remote actions from the
    /// hub (`mxtp board remote-actions enable`). Strictly `false` by default.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub board_remote_actions: bool,
}

/// The CDP port a sink injects through unless `client.toml` says otherwise.
pub const DEFAULT_CDP_PORT: u16 = 9223;

/// `[cookies]` in `client.toml`: what this machine's owner agreed to here
/// (`mxtp cookies enable`), the browser `DevTools` port a sink injects through, and
/// which browser profiles a source reads (`firefox:default-release`, `chrome:Default`, or
/// a bare browser for its default profile; empty lets the hub's pick or the most recently
/// used one decide).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub struct CookiesConfig {
    #[serde(default)]
    pub source: bool,
    #[serde(default)]
    pub sink: bool,
    #[serde(default = "default_cdp_port")]
    pub cdp_port: u16,
    #[serde(default)]
    pub browsers: Vec<String>,
}

const fn default_cdp_port() -> u16 {
    DEFAULT_CDP_PORT
}

impl Default for CookiesConfig {
    fn default() -> Self {
        Self {
            source: false,
            sink: false,
            cdp_port: DEFAULT_CDP_PORT,
            browsers: Vec::new(),
        }
    }
}

impl CookiesConfig {
    #[must_use]
    pub fn is_default(&self) -> bool {
        *self == Self::default()
    }

    /// Either key turned on here: cookie sync has something to do on this machine.
    #[must_use]
    pub const fn active(&self) -> bool {
        self.source || self.sink
    }

    /// The local half of the two keys, as the hub hears it.
    #[must_use]
    pub const fn consent(&self) -> mixtape_core::cookies::Consent {
        mixtape_core::cookies::Consent {
            source: self.source,
            sink: self.sink,
        }
    }
}

/// `[artifacts]` in `client.toml`: the mirror of the hub's Artifacts under
/// `~/.local/share/mixtape/artifacts` ([`crate::artifacts::mirror`]). It only runs while
/// Artifacts is on in the signed update.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct ArtifactsConfig {
    /// Keep a copy of every live and preview version. On unless turned off.
    pub mirror: bool,
    /// The most room the copy may take, in MiB; versions past it are left out, newest kept.
    pub max_mb: u64,
}

impl Default for ArtifactsConfig {
    fn default() -> Self {
        Self {
            mirror: true,
            max_mb: 2048,
        }
    }
}

impl ArtifactsConfig {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }

    /// `max_mb` in bytes.
    #[must_use]
    pub fn max_bytes(&self) -> u64 {
        self.max_mb.saturating_mul(1024 * 1024)
    }
}

/// Default loopback port for `mxtp t3-overlay`.
pub const DEFAULT_T3_OVERLAY_PORT: u16 = 47391;

/// Optional `[t3]` section in `client.toml` controlling the T3 Code overlay proxy
/// (`mxtp t3-overlay` and automatic startup inside `mxtp daemon`).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct T3Config {
    /// Start the T3 Code overlay server automatically alongside `mxtp daemon`.
    pub overlay: bool,
    /// Loopback port for the T3 Code overlay server (default `47391`).
    pub overlay_port: u16,
}

impl Default for T3Config {
    fn default() -> Self {
        Self {
            overlay: false,
            overlay_port: DEFAULT_T3_OVERLAY_PORT,
        }
    }
}

impl T3Config {
    #[must_use]
    pub fn is_default(&self) -> bool {
        *self == Self::default()
    }

    /// Parses the optional `[t3]` table from a `client.toml` string.
    ///
    /// # Errors
    /// If `text` isn't valid TOML or has an invalid `[t3]` section.
    pub fn parse_str(text: &str) -> Result<Self, String> {
        #[derive(Deserialize, Default)]
        struct ClientT3 {
            #[serde(default)]
            t3: T3Config,
        }
        let parsed: ClientT3 = toml::from_str(text).map_err(|e| format!("isn't valid: {e}"))?;
        if parsed.t3.overlay_port == 0 {
            return Err("isn't valid: [t3].overlay_port must be between 1 and 65535".to_owned());
        }
        Ok(parsed.t3)
    }

    /// Reads the optional `[t3]` table from `client.toml`. Returns [`Self::default`] when
    /// the file or `[t3]` section is absent.
    ///
    /// # Errors
    /// The file exists and isn't valid TOML or has an invalid `[t3]` section.
    pub fn load(path: &Path) -> Result<Self, String> {
        let text = match std::fs::read_to_string(path) {
            Ok(t) => t,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Self::default()),
            Err(e) => return Err(format!("can't read {}: {e}", path.display())),
        };
        Self::parse_str(&text).map_err(|e| format!("{} {e}", path.display()))
    }

    /// Atomically updates `[t3]` in `client.toml` while preserving all other keys, sections,
    /// and comments verbatim. Writes nothing if the resulting bytes are unchanged.
    ///
    /// # Errors
    /// If `path` is a symlink/non-regular file, holds invalid TOML, sets `overlay_port = 0`,
    /// or cannot be written privately.
    pub fn update(path: &Path, change: impl FnOnce(&mut Self)) -> Result<Self, String> {
        let (existed, existing) = match std::fs::symlink_metadata(path) {
            Ok(meta) => {
                if meta.file_type().is_symlink() {
                    return Err(format!(
                        "{} is a symlink; refusing to modify it",
                        path.display()
                    ));
                }
                if !meta.file_type().is_file() {
                    return Err(format!(
                        "{} is not a regular file; refusing to modify it",
                        path.display()
                    ));
                }
                let text = std::fs::read_to_string(path)
                    .map_err(|e| format!("can't read {}: {e}", path.display()))?;
                (true, text)
            }
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => (false, String::new()),
            Err(e) => return Err(format!("can't inspect {}: {e}", path.display())),
        };
        let mut t3 = if existed {
            Self::parse_str(&existing).map_err(|e| format!("{} {e}", path.display()))?
        } else {
            Self::default()
        };
        change(&mut t3);
        if t3.overlay_port == 0 {
            return Err("[t3].overlay_port must be between 1 and 65535".to_owned());
        }
        let next = rewrite_t3_toml(&existing, &t3)?;
        if (!existed && next.is_empty()) || (existed && next == existing) {
            return Ok(t3);
        }
        fsx::write_private(path, next.as_bytes())
            .map_err(|e| format!("can't write {}: {e}", path.display()))?;
        Ok(t3)
    }
}

enum TomlHeader<'a> {
    Table(&'a str),
    Array,
}

/// Parses a TOML `[table]` or `[[array]]` section header line.
fn toml_section_header(line: &str) -> Option<TomlHeader<'_>> {
    let trimmed = line.trim_start();
    if let Some(rest) = trimmed.strip_prefix("[[") {
        let end = rest.find("]]")?;
        let after = rest[end + 2..].trim();
        if !after.is_empty() && !after.starts_with('#') {
            return None;
        }
        return Some(TomlHeader::Array);
    }
    let rest = trimmed.strip_prefix('[')?;
    let end = rest.find(']')?;
    let after = rest[end + 1..].trim();
    if !after.is_empty() && !after.starts_with('#') {
        return None;
    }
    Some(TomlHeader::Table(rest[..end].trim()))
}

fn is_t3_header(header: &str) -> bool {
    matches!(header, "t3" | "\"t3\"" | "'t3'")
}

/// Returns the bare key name on a TOML `key = value` line (trimmed), if any.
fn toml_assignment_key(line: &str) -> Option<&str> {
    let trimmed = line.trim_start();
    if trimmed.is_empty() || trimmed.starts_with('#') || trimmed.starts_with('[') {
        return None;
    }
    let (key, _) = trimmed.split_once('=')?;
    Some(key.trim())
}

/// Tracks whether we are inside a multi-line TOML string (`"""` or `'''`) across lines.
fn advance_toml_multiline(line: &str, state: &mut Option<&'static [u8]>) {
    let bytes = line.as_bytes();
    let mut i = 0;
    let mut in_single_quote = false;
    let mut in_double_quote = false;
    while i < bytes.len() {
        if let Some(delim) = *state {
            if delim == b"\"\"\"" && bytes[i] == b'\\' {
                i += 2;
                continue;
            }
            if bytes[i..].starts_with(delim) {
                *state = None;
                i += 3;
                continue;
            }
            i += 1;
            continue;
        }
        if in_double_quote {
            if bytes[i] == b'\\' {
                i += 2;
                continue;
            }
            if bytes[i] == b'"' {
                in_double_quote = false;
            }
            i += 1;
            continue;
        }
        if in_single_quote {
            if bytes[i] == b'\'' {
                in_single_quote = false;
            }
            i += 1;
            continue;
        }
        if bytes[i] == b'#' {
            break;
        }
        if bytes[i..].starts_with(b"\"\"\"") {
            *state = Some(b"\"\"\"");
            i += 3;
        } else if bytes[i..].starts_with(b"'''") {
            *state = Some(b"'''");
            i += 3;
        } else if bytes[i] == b'"' {
            in_double_quote = true;
            i += 1;
        } else if bytes[i] == b'\'' {
            in_single_quote = true;
            i += 1;
        } else {
            i += 1;
        }
    }
}

/// Finds the `[t3]` table line range `(start, end)` and any root-level `t3.overlay*` dotted lines.
fn scan_t3_locations(raw_lines: &[&str]) -> (Option<(usize, usize)>, Vec<usize>) {
    let mut ml_state: Option<&'static [u8]> = None;
    let mut t3_range: Option<(usize, usize)> = None;
    let mut in_root = true;
    let mut root_dotted_lines: Vec<usize> = Vec::new();

    for (idx, line) in raw_lines.iter().enumerate() {
        let was_multiline = ml_state.is_some();
        if !was_multiline {
            if let Some(header) = toml_section_header(line) {
                in_root = false;
                if let Some((start, end)) = t3_range
                    && end == usize::MAX
                {
                    t3_range = Some((start, idx));
                }
                if let TomlHeader::Table(name) = header
                    && is_t3_header(name)
                    && t3_range.is_none()
                {
                    t3_range = Some((idx, usize::MAX));
                }
            } else if in_root
                && let Some(k) = toml_assignment_key(line)
                && matches!(k, "t3.overlay" | "t3.overlay_port")
            {
                root_dotted_lines.push(idx);
            }
        }
        advance_toml_multiline(line, &mut ml_state);
    }
    if let Some((start, end)) = t3_range
        && end == usize::MAX
    {
        t3_range = Some((start, raw_lines.len()));
    }
    (t3_range, root_dotted_lines)
}

/// Emits the updated `[t3]` section (or drops it when `desired` is default with no extra content).
fn append_updated_t3_section(
    out_lines: &mut Vec<String>,
    raw_lines: &[&str],
    start: usize,
    end: usize,
    desired: &T3Config,
) {
    let mut body_end = end;
    while body_end > start + 1 && raw_lines[body_end - 1].trim().is_empty() {
        body_end -= 1;
    }
    let trailing_blanks = &raw_lines[body_end..end];
    let body = &raw_lines[start + 1..body_end];

    let has_other_content = body.iter().any(|l| {
        !l.trim().is_empty() && !matches!(toml_assignment_key(l), Some("overlay" | "overlay_port"))
    });

    if desired.is_default() && !has_other_content {
        while out_lines.last().is_some_and(|l| l.trim().is_empty()) {
            out_lines.pop();
        }
        if end < raw_lines.len() && !out_lines.is_empty() {
            out_lines.push(String::new());
        }
        return;
    }

    out_lines.push(raw_lines[start].to_owned());
    let mut wrote_overlay = false;
    let mut wrote_port = false;
    for line in body {
        match toml_assignment_key(line) {
            Some("overlay") => {
                if !wrote_overlay {
                    out_lines.push(format!("overlay = {}", desired.overlay));
                    wrote_overlay = true;
                }
            }
            Some("overlay_port") => {
                if !wrote_port {
                    out_lines.push(format!("overlay_port = {}", desired.overlay_port));
                    wrote_port = true;
                }
            }
            _ => out_lines.push((*line).to_owned()),
        }
    }
    if !wrote_overlay {
        out_lines.push(format!("overlay = {}", desired.overlay));
    }
    if !wrote_port && desired.overlay_port != DEFAULT_T3_OVERLAY_PORT {
        out_lines.push(format!("overlay_port = {}", desired.overlay_port));
    }
    for blank in trailing_blanks {
        out_lines.push((*blank).to_owned());
    }
}

/// Rewrites only the `[t3]` section of `existing` TOML while preserving all other sections,
/// keys, and comments verbatim. Validates the result with `toml` before returning.
pub(crate) fn rewrite_t3_toml(existing: &str, desired: &T3Config) -> Result<String, String> {
    if desired.overlay_port == 0 {
        return Err("[t3].overlay_port must be between 1 and 65535".to_owned());
    }
    if !existing.trim().is_empty() {
        toml::from_str::<toml::Table>(existing)
            .map_err(|e| format!("client.toml isn't valid TOML: {e}"))?;
    }

    let raw_lines: Vec<&str> = existing.lines().collect();
    let (t3_range, root_dotted_lines) = scan_t3_locations(&raw_lines);

    let mut out_lines: Vec<String> = Vec::with_capacity(raw_lines.len() + 4);
    if let Some((start, end)) = t3_range {
        for (i, line) in raw_lines[..start].iter().enumerate() {
            if !root_dotted_lines.contains(&i) {
                out_lines.push((*line).to_owned());
            }
        }
        append_updated_t3_section(&mut out_lines, &raw_lines, start, end, desired);
        for line in &raw_lines[end..] {
            out_lines.push((*line).to_owned());
        }
    } else {
        for (i, line) in raw_lines.iter().enumerate() {
            if !root_dotted_lines.contains(&i) {
                out_lines.push((*line).to_owned());
            }
        }
        if !desired.is_default() {
            while out_lines.last().is_some_and(|l| l.trim().is_empty()) {
                out_lines.pop();
            }
            if !out_lines.is_empty() {
                out_lines.push(String::new());
            }
            out_lines.push("[t3]".to_owned());
            out_lines.push(format!("overlay = {}", desired.overlay));
            if desired.overlay_port != DEFAULT_T3_OVERLAY_PORT {
                out_lines.push(format!("overlay_port = {}", desired.overlay_port));
            }
        }
    }

    let mut rendered = out_lines.join("\n");
    if !rendered.is_empty() {
        rendered.push('\n');
    }

    if !rendered.trim().is_empty() {
        toml::from_str::<toml::Table>(&rendered)
            .map_err(|e| format!("internal error: generated invalid client.toml: {e}"))?;
        let parsed = T3Config::parse_str(&rendered)
            .map_err(|e| format!("internal error: generated invalid [t3] config: {e}"))?;
        if parsed != *desired {
            return Err("internal error: updated [t3] config did not round-trip".to_owned());
        }
    }
    Ok(rendered)
}

/// Where project checkouts are looked for unless `client.toml` says otherwise.
#[must_use]
pub fn default_project_roots() -> Vec<String> {
    vec!["~/Projects".to_owned()]
}

/// The unit line that lets the service write to `path` (from
/// [`Config::outside_home_writes`]). The `-` makes a folder that doesn't exist yet no
/// reason for the service to fail.
#[must_use]
pub fn unit_line(path: &str) -> String {
    format!("ReadWritePaths=-{path}")
}

/// `path` as systemd may be given it on a `ReadWritePaths=` line: absolute, not `/`, no
/// `..`, and nothing systemd would read as a separator, quote, escape or specifier
/// (whitespace, control characters, `"`, `'`, `\`, `%`), so a line can't be split or carry
/// another setting.
fn sandbox_path(path: &Path) -> Result<String, String> {
    let shown = path.display();
    let Some(text) = path.to_str() else {
        return Err(format!("{shown} isn't UTF-8"));
    };
    let plain = path.is_absolute()
        && text != "/"
        && !path
            .components()
            .any(|c| matches!(c, std::path::Component::ParentDir));
    let bad = text
        .chars()
        .find(|c| c.is_whitespace() || c.is_control() || matches!(c, '"' | '\'' | '\\' | '%'));
    match (plain, bad) {
        (false, _) => Err(format!("{shown} isn't a plain absolute folder")),
        (true, Some(c)) => Err(format!("{shown} holds {c:?}, which systemd would misread")),
        (true, None) => Ok(text.trim_end_matches('/').to_owned()),
    }
}

/// `~/` is the home; anything else must be absolute.
fn expand(home: &Path, path: &str) -> Option<PathBuf> {
    let p = match path.strip_prefix("~/") {
        Some(rest) => home.join(rest),
        None if path == "~" => home.to_path_buf(),
        None => PathBuf::from(path),
    };
    p.is_absolute().then_some(p)
}

impl fmt::Debug for Config {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Config")
            .field("hub", &self.hub)
            .field("client_id", &self.client_id)
            .field("token", &"<hidden>")
            .field("machine", &self.machine)
            .field("adopt", &self.adopt)
            .field("project_roots", &self.project_roots)
            .field("memory_store", &self.memory_store)
            .field("cookies", &self.cookies)
            .field("artifacts", &self.artifacts)
            .field("board_remote_actions", &self.board_remote_actions)
            .finish()
    }
}

impl Config {
    /// The `adopt` folders as absolute paths.
    #[must_use]
    pub fn adopt_roots(&self, home: &Path) -> Vec<PathBuf> {
        self.adopt.iter().filter_map(|a| expand(home, a)).collect()
    }

    /// The `project_roots` folders as absolute paths.
    #[must_use]
    pub fn project_root_paths(&self, home: &Path) -> Vec<PathBuf> {
        self.project_roots
            .iter()
            .filter_map(|a| expand(home, a))
            .collect()
    }

    /// Folders outside the home that mxtp writes to (`project_roots` and
    /// `memory_store`, links followed). On Linux the service's sandbox
    /// (`ProtectSystem=strict` in `deploy/mxtp.service`) leaves the whole system
    /// read-only but the home, so the unit must name each of these in `ReadWritePaths=`
    /// ([`unit_line`]). Each is its path, or why systemd can't safely be given it.
    #[must_use]
    pub fn outside_home_writes(&self, home: &Path) -> Vec<Result<String, String>> {
        let real_home = std::fs::canonicalize(home).unwrap_or_else(|_| home.to_path_buf());
        let mut out: Vec<Result<String, String>> = Vec::new();
        for path in self
            .project_root_paths(home)
            .into_iter()
            .chain(self.memory_store_path(home))
        {
            let path = std::fs::canonicalize(&path).unwrap_or(path);
            if path.starts_with(home) || path.starts_with(&real_home) {
                continue;
            }
            let one = sandbox_path(&path);
            if !out.contains(&one) {
                out.push(one);
            }
        }
        out
    }

    /// `memory_store` as an absolute path.
    #[must_use]
    pub fn memory_store_path(&self, home: &Path) -> Option<PathBuf> {
        self.memory_store.as_deref().and_then(|m| expand(home, m))
    }

    /// # Errors
    /// The file is missing or isn't a valid config.
    pub fn load(path: &Path) -> Result<Self, String> {
        let text = std::fs::read_to_string(path).map_err(|e| unpaired(path, &e))?;
        toml::from_str(&text).map_err(|e| format!("{} isn't valid: {e}", path.display()))
    }

    /// # Errors
    /// The file couldn't be written.
    pub fn save(&self, path: &Path) -> Result<(), String> {
        let mut text = toml::to_string(self).map_err(|e| e.to_string())?;
        // Preserve any optional `[t3]` section already written to `client.toml`.
        if let Ok(t3) = T3Config::load(path)
            && !t3.is_default()
        {
            #[derive(Serialize)]
            struct OnlyT3<'a> {
                t3: &'a T3Config,
            }
            if let Ok(extra) = toml::to_string(&OnlyT3 { t3: &t3 }) {
                if !text.ends_with('\n') {
                    text.push('\n');
                }
                text.push('\n');
                text.push_str(&extra);
            }
        }
        fsx::write_private(path, text.as_bytes())
            .map_err(|e| format!("can't write {}: {e}", path.display()))
    }

    /// Changes `[cookies]` in the file at `path` and nothing else: the file is read again
    /// just before, so a change made meanwhile (a new pairing) isn't undone.
    ///
    /// # Errors
    /// The file is missing, isn't valid, or couldn't be written.
    pub fn update_cookies(
        path: &Path,
        change: impl FnOnce(&mut CookiesConfig),
    ) -> Result<CookiesConfig, String> {
        let mut config = Self::load(path)?;
        change(&mut config.cookies);
        config.save(path)?;
        Ok(config.cookies)
    }

    /// Atomically updates `board_remote_actions` in `client.toml` while preserving all other
    /// pairing settings and sections.
    ///
    /// # Errors
    /// The file is missing, isn't valid, or couldn't be written.
    pub fn update_board_remote_actions(path: &Path, enabled: bool) -> Result<bool, String> {
        let mut config = Self::load(path)?;
        config.board_remote_actions = enabled;
        config.save(path)?;
        Ok(config.board_remote_actions)
    }
}

/// What the client trusts and has applied, and its last contact with the hub. Changes
/// after a release applied and when contact with the hub breaks or comes back.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct State {
    /// Keys whose signatures this login accepts.
    pub owner_keys: Vec<OwnerKey>,
    pub last_applied: Option<u64>,
    /// SHA-256 (hex) of the last applied manifest, so the same release can be applied
    /// again to fix drift even after it rotated away the key that signed it.
    #[serde(default)]
    pub last_digest: Option<String>,
    /// Projects from the last applied owner-signed release, so a delegated update cannot
    /// add, remove, or repoint project remotes.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub last_projects: Vec<ProjectRef>,
    /// Sources from the last applied owner-signed release, so a delegated update cannot
    /// introduce a new source repo, drop one, or alter a source's remote or metadata.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub last_sources: Vec<Source>,
    /// The mxtp builds the last applied owner-signed release named, so a delegated
    /// update cannot change them ([`crate::scope`]): swapping the client is never routine.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub last_client_builds: BTreeMap<String, ClientBuild>,
    /// Client-side delegation revocation epoch (Unix seconds). Advanced monotonically
    /// whenever an owner-signed release carries `delegations_not_before`; any delegated
    /// release whose delegation was issued before this timestamp is rejected.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub delegations_not_before: Option<u64>,
    /// When a pass last reached the hub, as last written: on the report that ended a run
    /// of failed contacts, and the first time this login reached it. Not rewritten by
    /// every run, so an idle run still writes nothing (decision 0042).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_hub_ok_at: Option<u64>,
    /// A run of failed contacts with the hub that no report has told it about yet: when it
    /// began and why. Written when it begins (or its cause changes), cleared once a report
    /// carrying it reached the hub.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_contact_error: Option<mixtape_core::distribution::ContactError>,
}

impl State {
    /// # Errors
    /// The file is missing or isn't valid.
    pub fn load(path: &Path) -> Result<Self, String> {
        let bytes = std::fs::read(path).map_err(|e| unpaired(path, &e))?;
        serde_json::from_slice(&bytes).map_err(|e| format!("{} isn't valid: {e}", path.display()))
    }

    /// # Errors
    /// The file couldn't be written.
    pub fn save(&self, path: &Path) -> Result<(), String> {
        let mut bytes = serde_json::to_vec_pretty(self).map_err(|e| e.to_string())?;
        bytes.push(b'\n');
        fsx::write_private(path, &bytes).map_err(|e| format!("can't write {}: {e}", path.display()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn config(project_roots: &[&str], memory_store: Option<&str>) -> Config {
        Config {
            hub: "https://hub.example.ts.net".into(),
            client_id: "c".into(),
            token: "t".into(),
            machine: "box".into(),
            adopt: Vec::new(),
            project_roots: project_roots.iter().map(|s| (*s).to_owned()).collect(),
            memory_store: memory_store.map(str::to_owned),
            cookies: CookiesConfig::default(),
            artifacts: ArtifactsConfig::default(),
            board_remote_actions: false,
        }
    }

    #[test]
    fn artifacts_mirror_by_default_and_a_plain_file_stays_plain() {
        let c: Config =
            toml::from_str("hub = \"h\"\nclient_id = \"c\"\ntoken = \"t\"\nmachine = \"m\"\n")
                .unwrap();
        assert!(c.artifacts.mirror);
        assert_eq!(c.artifacts.max_bytes(), 2048 * 1024 * 1024);
        assert!(!toml::to_string(&c).unwrap().contains("artifacts"));
        let off: Config = toml::from_str(
            "hub = \"h\"\nclient_id = \"c\"\ntoken = \"t\"\nmachine = \"m\"\n[artifacts]\nmirror = false\n",
        )
        .unwrap();
        assert!(!off.artifacts.mirror);
        assert_eq!(off.artifacts.max_mb, 2048);
    }

    #[test]
    fn folders_inside_the_home_need_no_unit_line() {
        let home = tempfile::tempdir().unwrap();
        let c = config(&["~/Projects", "~/code"], Some("~/Knowledge"));
        assert_eq!(c.outside_home_writes(home.path()), Vec::new());
    }

    #[test]
    fn folders_outside_the_home_are_named_once() {
        let home = tempfile::tempdir().unwrap();
        let c = config(
            &["~/Projects", "/srv/work", "/srv/work/", "/mnt/repos"],
            Some("/data/notes"),
        );
        assert_eq!(
            c.outside_home_writes(home.path()),
            vec![
                Ok("/srv/work".to_owned()),
                Ok("/mnt/repos".to_owned()),
                Ok("/data/notes".to_owned())
            ]
        );
        assert_eq!(unit_line("/srv/work"), "ReadWritePaths=-/srv/work");
    }

    #[test]
    fn a_link_in_the_home_to_a_folder_outside_counts_as_outside() {
        let home = tempfile::tempdir().unwrap();
        let elsewhere = tempfile::tempdir().unwrap();
        std::os::unix::fs::symlink(elsewhere.path(), home.path().join("Projects")).unwrap();
        let real = std::fs::canonicalize(elsewhere.path()).unwrap();
        assert_eq!(
            config(&["~/Projects"], None).outside_home_writes(home.path()),
            vec![Ok(real.to_str().unwrap().to_owned())]
        );
    }

    #[test]
    fn a_path_systemd_would_misread_is_refused_not_written() {
        let home = tempfile::tempdir().unwrap();
        for bad in [
            "/srv/my work",
            "/srv/work\nExecStart=/bin/evil",
            "/srv/a\tb",
            "/srv/%h",
            "/srv/\"q\"",
            "/srv/back\\slash",
            "/no-such-root-for-mixtape/../etc",
            "/",
        ] {
            let got = config(&[bad], None).outside_home_writes(home.path());
            assert_eq!(got.len(), 1, "{bad:?}");
            assert!(got[0].is_err(), "{bad:?} must be refused: {got:?}");
        }
        // Relative paths aren't project roots at all.
        assert_eq!(
            config(&["srv/work"], None).outside_home_writes(home.path()),
            Vec::new()
        );
    }

    #[test]
    fn cookies_are_off_unless_written_and_kept_through_a_save() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("client.toml");
        config(&["~/Projects"], None).save(&path).unwrap();
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(!text.contains("[cookies]"), "{text}");
        let loaded = Config::load(&path).unwrap();
        assert_eq!(loaded.cookies, CookiesConfig::default());
        assert!(!loaded.cookies.active());
        let got = Config::update_cookies(&path, |c| {
            c.source = true;
            c.browsers = vec!["firefox:default-release".into()];
        })
        .unwrap();
        assert!(got.source && !got.sink);
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(text.contains("[cookies]"), "{text}");
        assert!(text.contains("cdp-port = 9223"), "{text}");
        let again = Config::load(&path).unwrap();
        assert_eq!(again.cookies, got);
        assert_eq!(again.hub, "https://hub.example.ts.net");
        let partial: Config = toml::from_str(
            "hub = \"h\"\nclient_id = \"c\"\ntoken = \"t\"\nmachine = \"m\"\n[cookies]\nsink = true\n",
        )
        .unwrap();
        assert!(partial.cookies.sink && !partial.cookies.source);
        assert_eq!(partial.cookies.cdp_port, DEFAULT_CDP_PORT);
    }

    #[test]
    fn t3_overlay_config_defaults_loads_and_survives_config_save() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("client.toml");
        assert_eq!(T3Config::load(&path).unwrap(), T3Config::default());
        let raw = "hub = \"https://hub.example.ts.net\"\nclient_id = \"c\"\ntoken = \"t\"\nmachine = \"box\"\n\n[t3]\noverlay = true\noverlay_port = 48000\n";
        std::fs::write(&path, raw).unwrap();
        let t3 = T3Config::load(&path).unwrap();
        assert!(t3.overlay);
        assert_eq!(t3.overlay_port, 48000);
        // Config::load ignores [t3] cleanly, and Config::save preserves it.
        let cfg = Config::load(&path).unwrap();
        cfg.save(&path).unwrap();
        assert_eq!(T3Config::load(&path).unwrap(), t3);

        // overlay_port = 0 is rejected.
        std::fs::write(&path, "[t3]\noverlay = true\noverlay_port = 0\n").unwrap();
        assert!(T3Config::load(&path).is_err());
    }

    #[test]
    fn t3_config_update_round_trip_preserves_comments_sections_and_tokens() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("client.toml");
        let original = "\
# Pairing details — keep this comment
hub = \"https://hub.example.ts.net:7443\"
client_id = \"client-1\"
token = \"secret-machine-token-abc\"
machine = \"dev-box\"

[cookies]
# Cookie sync settings
source = true
cdp-port = 9223

[artifacts]
mirror = false
";
        std::fs::write(&path, original).unwrap();

        // Enable with default port.
        let enabled = T3Config::update(&path, |c| {
            c.overlay = true;
        })
        .unwrap();
        assert!(enabled.overlay);
        assert_eq!(enabled.overlay_port, DEFAULT_T3_OVERLAY_PORT);
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;
            let mode = std::fs::metadata(&path).unwrap().permissions().mode() & 0o777;
            assert_eq!(mode, 0o600);
        }
        let after_enable = std::fs::read_to_string(&path).unwrap();
        assert!(after_enable.contains("# Pairing details — keep this comment"));
        assert!(after_enable.contains("# Cookie sync settings"));
        assert!(after_enable.contains("token = \"secret-machine-token-abc\""));
        assert!(after_enable.contains("[cookies]"));
        assert!(after_enable.contains("[artifacts]"));
        assert!(after_enable.contains("[t3]\noverlay = true\n"));
        assert!(!after_enable.contains("overlay_port"));

        // Idempotent second enable keeps exact same text.
        let _ = T3Config::update(&path, |c| {
            c.overlay = true;
        })
        .unwrap();
        assert_eq!(std::fs::read_to_string(&path).unwrap(), after_enable);

        // Update custom port.
        let custom = T3Config::update(&path, |c| {
            c.overlay = true;
            c.overlay_port = 48123;
        })
        .unwrap();
        assert_eq!(custom.overlay_port, 48123);
        let after_custom = std::fs::read_to_string(&path).unwrap();
        assert!(after_custom.contains("overlay_port = 48123"));
        let loaded = Config::load(&path).unwrap();
        assert_eq!(loaded.token, "secret-machine-token-abc");
        assert!(loaded.cookies.source);
        assert!(!loaded.artifacts.mirror);

        // Disable resets to default and removes `[t3]` when at default port, leaving everything else intact.
        let disabled = T3Config::update(&path, |c| {
            c.overlay = false;
            c.overlay_port = DEFAULT_T3_OVERLAY_PORT;
        })
        .unwrap();
        assert!(!disabled.overlay);
        let after_disable = std::fs::read_to_string(&path).unwrap();
        assert!(!after_disable.contains("[t3]"), "{after_disable}");
        assert!(after_disable.contains("# Pairing details — keep this comment"));
        assert!(after_disable.contains("token = \"secret-machine-token-abc\""));
        assert!(after_disable.contains("[cookies]"));
        assert!(after_disable.contains("[artifacts]"));

        // Disabling when `[t3]` has a custom port keeps `[t3]` with `overlay = false`.
        T3Config::update(&path, |c| {
            c.overlay = true;
            c.overlay_port = 48200;
        })
        .unwrap();
        let disabled_keep_port = T3Config::update(&path, |c| {
            c.overlay = false;
        })
        .unwrap();
        assert!(!disabled_keep_port.overlay);
        assert_eq!(disabled_keep_port.overlay_port, 48200);
        let after_keep = std::fs::read_to_string(&path).unwrap();
        assert!(after_keep.contains("overlay = false"), "{after_keep}");
        assert!(after_keep.contains("overlay_port = 48200"), "{after_keep}");
    }

    #[test]
    fn t3_config_update_refuses_symlinks_and_handles_missing_file() {
        let tmp = tempfile::tempdir().unwrap();
        let missing = tmp.path().join("client.toml");
        // Disabling when missing writes nothing.
        T3Config::update(&missing, |c| c.overlay = false).unwrap();
        assert!(!missing.exists());

        // Enabling when missing creates a valid private (0600) file.
        T3Config::update(&missing, |c| c.overlay = true).unwrap();
        assert!(T3Config::load(&missing).unwrap().overlay);
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;
            let mode = std::fs::metadata(&missing).unwrap().permissions().mode() & 0o777;
            assert_eq!(mode, 0o600);
        }

        // Symlink is refused.
        let target = tmp.path().join("real.toml");
        std::fs::write(&target, "hub = \"x\"\n").unwrap();
        let link = tmp.path().join("link.toml");
        std::os::unix::fs::symlink(&target, &link).unwrap();
        let err = T3Config::update(&link, |c| c.overlay = true).unwrap_err();
        assert!(err.contains("symlink"), "{err}");
    }

    #[test]
    fn t3_config_update_handles_multibyte_utf8_in_multiline_strings() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("client.toml");
        let raw = "\
hub = \"https://hub.example.ts.net:7443\"
client_id = \"client-1\"
token = \"tok-1\"
machine = \"café—box\"
note_double = \"\"\"
Mixtape — café 🎛️
[t3]
overlay = false
\"\"\"
note_single = '''
Literal — résumé 🚀
[t3]
overlay = false
'''
";
        std::fs::write(&path, raw).unwrap();

        let enabled = T3Config::update(&path, |c| {
            c.overlay = true;
            c.overlay_port = 48111;
        })
        .unwrap();
        assert!(enabled.overlay);
        assert_eq!(enabled.overlay_port, 48111);

        let text = std::fs::read_to_string(&path).unwrap();
        assert!(text.contains("Mixtape — café 🎛️"), "{text}");
        assert!(text.contains("Literal — résumé 🚀"), "{text}");
        let table: toml::Table = toml::from_str(&text).unwrap();
        assert!(
            table["note_double"]
                .as_str()
                .unwrap()
                .contains("[t3]\noverlay = false")
        );
        assert!(
            table["note_single"]
                .as_str()
                .unwrap()
                .contains("[t3]\noverlay = false")
        );
        assert_eq!(T3Config::load(&path).unwrap(), enabled);
    }

    #[test]
    fn t3_config_update_respects_array_of_tables_boundaries_after_t3() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("client.toml");
        let raw = "\
hub = \"https://hub.example.ts.net:7443\"
client_id = \"client-1\"
token = \"tok-1\"
machine = \"box\"

[t3]
overlay = true

[[custom]]
overlay = \"keep-me\"
overlay_port = 9999
";
        std::fs::write(&path, raw).unwrap();

        // Updating `[t3]` must not touch `[[custom]]`.
        let updated = T3Config::update(&path, |c| {
            c.overlay = true;
            c.overlay_port = 48222;
        })
        .unwrap();
        assert_eq!(updated.overlay_port, 48222);
        let after_update = std::fs::read_to_string(&path).unwrap();
        let table: toml::Table = toml::from_str(&after_update).unwrap();
        assert_eq!(table["custom"][0]["overlay"].as_str(), Some("keep-me"));
        assert_eq!(table["custom"][0]["overlay_port"].as_integer(), Some(9999));

        // Disabling `[t3]` (back to default) removes `[t3]` while preserving `[[custom]]` verbatim.
        let disabled = T3Config::update(&path, |c| {
            c.overlay = false;
            c.overlay_port = DEFAULT_T3_OVERLAY_PORT;
        })
        .unwrap();
        assert!(!disabled.overlay);
        let after_disable = std::fs::read_to_string(&path).unwrap();
        assert!(!after_disable.contains("[t3]"), "{after_disable}");
        assert!(after_disable.contains("[[custom]]"), "{after_disable}");
        assert!(
            after_disable.contains("overlay = \"keep-me\""),
            "{after_disable}"
        );
        assert!(
            after_disable.contains("overlay_port = 9999"),
            "{after_disable}"
        );
        let table2: toml::Table = toml::from_str(&after_disable).unwrap();
        assert_eq!(table2["custom"][0]["overlay"].as_str(), Some("keep-me"));
        assert_eq!(table2["custom"][0]["overlay_port"].as_integer(), Some(9999));
    }
}
