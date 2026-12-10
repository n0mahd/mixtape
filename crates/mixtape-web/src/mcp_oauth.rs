//! Optional Remote MCP over OAuth 2.1 + PKCE (`S256`) + RFC 9728 / RFC 8414 / RFC 7591.
//!
//! Lets cloud and desktop chat apps (`ChatGPT` Desktop Work, Claude Desktop Enterprise)
//! connect privately to `<hub>/mcp` over Cloudflare Tunnel or Mixtape Relay, strictly
//! gated by the owner's passkey consent.
//!
//! Security properties:
//! - Public discovery (`/.well-known/oauth-*`), dynamic client registration
//!   (`/oauth/register`), token exchange (`/oauth/token`), and `/mcp` work without session
//!   cookies or Tailscale headers; `/mcp` enforces its own opaque bearer token and returns
//!   RFC 9728 `401 WWW-Authenticate`.
//! - `/oauth/authorize` strictly requires the signed-in owner passkey session (and CSRF +
//!   same-origin on `POST`), never auto-redirects on invalid `client_id` or `redirect_uri`,
//!   and mandates PKCE `S256`.
//! - Only 256-bit SHA-256 hashes of access and refresh tokens (`crate::auth::stored_key`)
//!   are persisted in `<state_dir>/oauth-tokens.json` (mode `0600`). Refresh tokens rotate
//!   atomically on every use; replaying a rotated refresh token immediately revokes the
//!   entire grant family.

use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::Mutex;

use askama::Template;
use axum::Router;
use axum::body::Bytes;
use axum::extract::{DefaultBodyLimit, Path as AxumPath, Query, Request, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::response::{Html, IntoResponse, Redirect, Response};
use axum::routing::{get, post};
use base64::Engine as _;
use mixtape_signer::Url;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};

use crate::auth::{self, RATE_WINDOW};
use crate::change::Owner;
use crate::compress::NoCompress;
use crate::edit::{CsrfForm, writer};
use crate::views::Page;
use crate::{AppError, AppState};

pub(crate) const SCOPE_READ: &str = "mixtape:read";
pub(crate) const SCOPE_WRITE: &str = "mixtape:write";

const MAX_CLIENTS: usize = 64;
const MAX_GRANTS: usize = 128;
const MAX_REDIRECT_URIS: usize = 8;
const MAX_CLIENT_NAME_CHARS: usize = 128;
const MAX_REDIRECT_URI_BYTES: usize = 2048;
const MAX_STATE_BYTES: usize = 512;
const MAX_REGISTER_BODY: usize = 16 * 1024;
const MAX_TOKEN_BODY: usize = 16 * 1024;
const MAX_PENDING_CODES: usize = 64;
const MAX_ROTATED_HISTORY: usize = 64;

const CODE_TTL_SECS: u64 = 60;
const ACCESS_TOKEN_TTL_SECS: u64 = 3_600;
const REFRESH_TOKEN_TTL_SECS: u64 = 30 * 24 * 3_600;
const LAST_USED_EVERY_SECS: u64 = 60;

const LIMIT_OAUTH_REGISTER: usize = 30;
const LIMIT_OAUTH_TOKEN: usize = 120;

const ACCESS_PREFIX: &str = "mxtp_at_";
const REFRESH_PREFIX: &str = "mxtp_rt_";
const CLIENT_PREFIX: &str = "mxtp_cli_";

/// Response extension permitting `form-action 'self' <origin>` on `GET /oauth/authorize`
/// for a strictly validated OAuth redirect origin (browsers apply `form-action` to 303
/// redirects resulting from form submissions).
#[derive(Clone, Debug)]
pub(crate) struct FormActionOrigin(pub String);

/// Granted OAuth scope for a connected app.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub(crate) enum OAuthScope {
    ReadOnly,
    ReadWrite,
}

impl OAuthScope {
    #[must_use]
    pub(crate) const fn can_write(self) -> bool {
        matches!(self, Self::ReadWrite)
    }

    #[must_use]
    pub(crate) const fn as_oauth_str(self) -> &'static str {
        match self {
            Self::ReadOnly => "mixtape:read",
            Self::ReadWrite => "mixtape:read mixtape:write",
        }
    }

    #[must_use]
    pub(crate) const fn ui_label(self) -> &'static str {
        match self {
            Self::ReadOnly => "Read only",
            Self::ReadWrite => "Read & write",
        }
    }
}

/// Registered OAuth 2.1 public client (RFC 7591).
#[derive(Clone, Debug, Serialize, Deserialize)]
struct ClientRecord {
    client_id: String,
    client_name: String,
    redirect_uris: Vec<String>,
    created: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    last_used: Option<u64>,
}

/// Active OAuth 2.1 token grant persisted in `<state_dir>/oauth-tokens.json` (`0600`).
/// Holds ONLY 256-bit SHA-256 digests (`auth::stored_key`), never plaintext tokens.
#[derive(Clone, Debug, Serialize, Deserialize)]
struct GrantRecord {
    id: String,
    client_id: String,
    client_name: String,
    scope: OAuthScope,
    created: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    last_used: Option<u64>,
    access_token_hash: String,
    access_expires_at: u64,
    refresh_token_hash: String,
    refresh_expires_at: u64,
    /// SHA-256 hashes of previously rotated refresh tokens for this grant family.
    /// Replaying any hash in this list immediately revokes the entire grant.
    #[serde(default)]
    previous_refresh_hashes: Vec<String>,
}

/// Single-use authorization code held in memory only (60-second TTL).
#[derive(Clone, Debug)]
struct AuthCodeEntry {
    client_id: String,
    client_name: String,
    redirect_uri: String,
    code_challenge: String,
    scope: OAuthScope,
    resource: Option<String>,
    expires_at: u64,
}

/// Public metadata for one connected app shown in Settings → Connected apps.
#[derive(Clone, Debug)]
pub(crate) struct ConnectedAppRow {
    pub id: String,
    pub name: String,
    pub scope_label: &'static str,
    pub created: String,
    pub last_used: String,
}

/// Authenticated OAuth grant resolved from a Bearer access token on `/mcp`.
#[derive(Clone, Debug)]
struct AuthedGrant {
    client_name: String,
    scope: OAuthScope,
}

/// OAuth 2.1 state owned by [`crate::edit::Writer`].
pub struct OAuthStore {
    clients_path: PathBuf,
    tokens_path: PathBuf,
    clients: Mutex<Vec<ClientRecord>>,
    grants: Mutex<Vec<GrantRecord>>,
    /// Keyed by `auth::stored_key(code)` so raw codes aren't held in map keys.
    codes: Mutex<HashMap<String, AuthCodeEntry>>,
}

impl std::fmt::Debug for OAuthStore {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("OAuthStore").finish_non_exhaustive()
    }
}

impl OAuthStore {
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let clients_path = state_dir.join("oauth-clients.json");
        let tokens_path = state_dir.join("oauth-tokens.json");
        let clients = std::fs::read(&clients_path)
            .ok()
            .and_then(|b| serde_json::from_slice::<Vec<ClientRecord>>(&b).ok())
            .unwrap_or_default();
        let grants = std::fs::read(&tokens_path)
            .ok()
            .and_then(|b| serde_json::from_slice::<Vec<GrantRecord>>(&b).ok())
            .unwrap_or_default();
        Self {
            clients_path,
            tokens_path,
            clients: Mutex::new(clients),
            grants: Mutex::new(grants),
            codes: Mutex::new(HashMap::new()),
        }
    }

    fn save_clients(&self, list: &[ClientRecord]) -> Result<(), String> {
        let bytes = serde_json::to_vec_pretty(list).map_err(|e| e.to_string())?;
        mixtape_fs::atomic::write_private(&self.clients_path, &bytes).map_err(|e| e.to_string())
    }

    fn save_grants(&self, list: &[GrantRecord]) -> Result<(), String> {
        let bytes = serde_json::to_vec_pretty(list).map_err(|e| e.to_string())?;
        mixtape_fs::atomic::write_private(&self.tokens_path, &bytes).map_err(|e| e.to_string())
    }

    fn register_client(
        &self,
        name: String,
        redirect_uris: Vec<String>,
    ) -> Result<ClientRecord, String> {
        let now = crate::clients::now();
        let client_id = format!("{CLIENT_PREFIX}{}", &random_hex_32()?[..24]);
        let record = ClientRecord {
            client_id,
            client_name: name,
            redirect_uris,
            created: now,
            last_used: None,
        };
        let active_client_ids: std::collections::HashSet<String> = self.grants.lock().map_or_else(
            |_| std::collections::HashSet::new(),
            |g| g.iter().map(|x| x.client_id.clone()).collect(),
        );
        let mut clients = self
            .clients
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        while clients.len() >= MAX_CLIENTS {
            // Prefer pruning the oldest unused client (no active grants), falling back to
            // the oldest client overall if all clients have grants.
            let prune_idx = clients
                .iter()
                .enumerate()
                .filter(|(_, c)| !active_client_ids.contains(&c.client_id))
                .min_by_key(|(_, c)| c.last_used.unwrap_or(c.created))
                .or_else(|| {
                    clients
                        .iter()
                        .enumerate()
                        .min_by_key(|(_, c)| c.last_used.unwrap_or(c.created))
                })
                .map(|(i, _)| i);
            match prune_idx {
                Some(idx) => {
                    clients.remove(idx);
                }
                None => break,
            }
        }
        clients.push(record.clone());
        self.save_clients(&clients)?;
        Ok(record)
    }

    fn find_client(&self, client_id: &str) -> Option<ClientRecord> {
        let clients = self
            .clients
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        clients.iter().find(|c| c.client_id == client_id).cloned()
    }

    fn touch_client(&self, client_id: &str, now: u64) {
        let mut clients = self
            .clients
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(c) = clients.iter_mut().find(|c| c.client_id == client_id) {
            c.last_used = Some(now);
            if let Err(e) = self.save_clients(&clients) {
                tracing::warn!("couldn't update oauth client last_used: {e}");
            }
        }
    }

    fn mint_code(&self, entry: AuthCodeEntry) -> Result<String, &'static str> {
        let code = random_hex_32()?;
        let key = auth::stored_key(&code);
        let now = crate::clients::now();
        let mut codes = self
            .codes
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        codes.retain(|_, v| v.expires_at > now);
        while codes.len() >= MAX_PENDING_CODES {
            let Some(oldest) = codes
                .iter()
                .min_by_key(|(_, v)| v.expires_at)
                .map(|(k, _)| k.clone())
            else {
                break;
            };
            codes.remove(&oldest);
        }
        codes.insert(key, entry);
        Ok(code)
    }

    /// Atomically burns (removes) an authorization code on first lookup, even if later
    /// PKCE or redirect checks fail.
    fn burn_code(&self, code: &str) -> Option<AuthCodeEntry> {
        if code.len() != 64 || !code.bytes().all(|b| b.is_ascii_hexdigit()) {
            return None;
        }
        let key = auth::stored_key(code);
        let mut codes = self
            .codes
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        codes.remove(&key)
    }

    fn issue_grant(
        &self,
        client_id: &str,
        client_name: String,
        scope: OAuthScope,
    ) -> Result<(String, String), String> {
        let now = crate::clients::now();
        let access_raw = format!("{ACCESS_PREFIX}{}", random_hex_32()?);
        let refresh_raw = format!("{REFRESH_PREFIX}{}", random_hex_32()?);
        let id = random_hex_32()?[..16].to_owned();
        let record = GrantRecord {
            id,
            client_id: client_id.to_owned(),
            client_name,
            scope,
            created: now,
            last_used: None,
            access_token_hash: auth::stored_key(&access_raw),
            access_expires_at: now.saturating_add(ACCESS_TOKEN_TTL_SECS),
            refresh_token_hash: auth::stored_key(&refresh_raw),
            refresh_expires_at: now.saturating_add(REFRESH_TOKEN_TTL_SECS),
            previous_refresh_hashes: Vec::new(),
        };
        let mut grants = self
            .grants
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        grants.retain(|g| g.refresh_expires_at > now);
        while grants.len() >= MAX_GRANTS {
            let Some(oldest) = grants
                .iter()
                .enumerate()
                .min_by_key(|(_, g)| g.last_used.unwrap_or(g.created))
                .map(|(i, _)| i)
            else {
                break;
            };
            grants.remove(oldest);
        }
        grants.push(record);
        self.save_grants(&grants)?;
        drop(grants);
        self.touch_client(client_id, now);
        Ok((access_raw, refresh_raw))
    }

    /// Rotates a refresh token atomically. If a previously rotated refresh token is
    /// replayed, immediately revokes the entire grant family.
    fn rotate_refresh_token(
        &self,
        refresh_token: &str,
        client_id: &str,
    ) -> Result<(String, String, OAuthScope), &'static str> {
        if !is_valid_prefixed_token(refresh_token, REFRESH_PREFIX) {
            return Err("invalid_grant");
        }
        let presented_hash = auth::stored_key(refresh_token);
        let now = crate::clients::now();
        let mut grants = self
            .grants
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);

        // 1. Replay detection across every grant's rotated refresh-token history.
        let mut replayed_idx = None;
        for (i, g) in grants.iter().enumerate() {
            for prev in &g.previous_refresh_hashes {
                if auth::same_secret(prev, &presented_hash) {
                    replayed_idx = Some(i);
                }
            }
        }
        if let Some(idx) = replayed_idx {
            let revoked = grants.remove(idx);
            let _ = self.save_grants(&grants);
            tracing::warn!(
                grant_id = %revoked.id,
                client = %revoked.client_name,
                "OAuth refresh token replay detected; revoked entire grant family"
            );
            return Err("invalid_grant");
        }

        // 2. Constant-time scan for the active refresh token hash.
        let mut found_idx = None;
        for (i, g) in grants.iter().enumerate() {
            if auth::same_secret(&g.refresh_token_hash, &presented_hash) {
                found_idx = Some(i);
            }
        }
        let Some(idx) = found_idx else {
            return Err("invalid_grant");
        };
        if grants[idx].client_id != client_id || now >= grants[idx].refresh_expires_at {
            return Err("invalid_grant");
        }

        let new_access = format!("{ACCESS_PREFIX}{}", random_hex_32()?);
        let new_refresh = format!("{REFRESH_PREFIX}{}", random_hex_32()?);
        let new_access_hash = auth::stored_key(&new_access);
        let new_refresh_hash = auth::stored_key(&new_refresh);
        let scope = grants[idx].scope;

        let grant = &mut grants[idx];
        let old_refresh_hash = std::mem::replace(&mut grant.refresh_token_hash, new_refresh_hash);
        grant.previous_refresh_hashes.push(old_refresh_hash);
        if grant.previous_refresh_hashes.len() > MAX_ROTATED_HISTORY {
            let excess = grant.previous_refresh_hashes.len() - MAX_ROTATED_HISTORY;
            grant.previous_refresh_hashes.drain(0..excess);
        }
        grant.access_token_hash = new_access_hash;
        grant.access_expires_at = now.saturating_add(ACCESS_TOKEN_TTL_SECS);
        grant.refresh_expires_at = now.saturating_add(REFRESH_TOKEN_TTL_SECS);
        grant.last_used = Some(now);

        self.save_grants(&grants).map_err(|_| "server_error")?;
        Ok((new_access, new_refresh, scope))
    }

    fn authenticate_access_token(&self, token: &str) -> Option<AuthedGrant> {
        if !is_valid_prefixed_token(token, ACCESS_PREFIX) {
            return None;
        }
        let hash = auth::stored_key(token);
        let now = crate::clients::now();
        let mut grants = self
            .grants
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let mut matched_idx = None;
        for (i, g) in grants.iter().enumerate() {
            if auth::same_secret(&g.access_token_hash, &hash) {
                matched_idx = Some(i);
            }
        }
        let idx = matched_idx?;
        if now >= grants[idx].access_expires_at {
            return None;
        }
        let out = AuthedGrant {
            client_name: grants[idx].client_name.clone(),
            scope: grants[idx].scope,
        };
        if grants[idx]
            .last_used
            .is_none_or(|t| now.saturating_sub(t) >= LAST_USED_EVERY_SECS)
        {
            grants[idx].last_used = Some(now);
            let _ = self.save_grants(&grants);
        }
        Some(out)
    }

    /// Revokes a connected app grant by id. Immediately invalidates both its access and
    /// refresh tokens.
    pub(crate) fn revoke_grant(&self, id: &str) -> Result<bool, String> {
        let mut grants = self
            .grants
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let before = grants.len();
        grants.retain(|g| g.id != id);
        let removed = grants.len() != before;
        if removed {
            self.save_grants(&grants)?;
        }
        Ok(removed)
    }

    /// Lists connected apps for Settings → Connected apps, newest first.
    #[must_use]
    pub(crate) fn list_connected_apps(&self) -> Vec<ConnectedAppRow> {
        let now = crate::clients::now();
        let grants = self
            .grants
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let mut active: Vec<&GrantRecord> = grants
            .iter()
            .filter(|g| g.refresh_expires_at > now)
            .collect();
        active.sort_by_key(|a| std::cmp::Reverse(a.created));
        active
            .into_iter()
            .map(|g| ConnectedAppRow {
                id: g.id.clone(),
                name: g.client_name.clone(),
                scope_label: g.scope.ui_label(),
                created: crate::edit::day(g.created),
                last_used: g
                    .last_used
                    .map_or_else(|| "never".to_owned(), crate::edit::day),
            })
            .collect()
    }
}

// ---------------------------------------------------------------- crypto & validation helpers

fn random_hex_32() -> Result<String, &'static str> {
    let mut bytes = [0u8; 32];
    getrandom::fill(&mut bytes).map_err(|_| "OS randomness unavailable")?;
    let mut out = String::with_capacity(64);
    for b in bytes {
        use std::fmt::Write as _;
        let _ = write!(out, "{b:02x}");
    }
    Ok(out)
}

fn is_valid_prefixed_token(tok: &str, prefix: &str) -> bool {
    tok.strip_prefix(prefix)
        .is_some_and(|hex| hex.len() == 64 && hex.bytes().all(|b| b.is_ascii_hexdigit()))
}

fn sanitize_client_name(raw: &str) -> String {
    let cleaned: String = raw
        .chars()
        .filter(|c| !c.is_control())
        .take(MAX_CLIENT_NAME_CHARS)
        .collect::<String>()
        .trim()
        .to_owned();
    if cleaned.is_empty() {
        "MCP App".to_owned()
    } else {
        cleaned
    }
}

/// Safe machine label for `gateway-log.jsonl` (`oauth:<name>`).
fn audit_machine_label(client_name: &str) -> String {
    let clean: String = client_name
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.' | ' ') {
                c
            } else {
                '-'
            }
        })
        .take(48)
        .collect::<String>()
        .trim()
        .to_owned();
    let label = if clean.is_empty() {
        "app".to_owned()
    } else {
        clean
    };
    format!("oauth:{label}")
}

/// Strictly validates an OAuth 2.1 `redirect_uri`:
/// - Absolute URL, no fragment (`#`), no userinfo, no control chars or whitespace.
/// - Scheme must be `https`, OR `http` ONLY for exact loopback (`localhost`, `127.0.0.1`, `[::1]`).
pub(crate) fn validate_redirect_uri(raw: &str) -> Result<String, &'static str> {
    if raw.is_empty() || raw.len() > MAX_REDIRECT_URI_BYTES {
        return Err("redirect_uri is empty or too long.");
    }
    if raw.bytes().any(|b| b <= 0x20 || b == 0x7f) {
        return Err("redirect_uri must not contain whitespace or control characters.");
    }
    if raw.contains('#') {
        return Err("redirect_uri must not contain a fragment (#).");
    }
    let parsed = Url::parse(raw).map_err(|_| "redirect_uri must be a valid absolute URL.")?;
    if parsed.cannot_be_a_base() || parsed.fragment().is_some() {
        return Err("redirect_uri must be an absolute URL without a fragment.");
    }
    if !parsed.username().is_empty() || parsed.password().is_some() {
        return Err("redirect_uri must not contain userinfo.");
    }
    // Reject raw `@` in the authority portion even when username is empty (e.g. `https://@host`).
    if let Some(after_scheme) = raw.split_once("://").map(|(_, rest)| rest) {
        let authority = after_scheme.split(['/', '?']).next().unwrap_or("");
        if authority.contains('@') {
            return Err("redirect_uri must not contain userinfo.");
        }
    }
    match parsed.scheme() {
        "https" => {
            if parsed.host().is_none() {
                return Err("https redirect_uri must include a host.");
            }
            Ok(raw.to_owned())
        }
        "http" => {
            let parsed_host = parsed.host_str().unwrap_or("");
            let loopback_host = parsed_host.eq_ignore_ascii_case("localhost")
                || parsed_host == "127.0.0.1"
                || parsed_host == "[::1]";
            if !loopback_host {
                return Err(
                    "Plain http redirect_uri is only allowed for loopback (localhost, 127.0.0.1, [::1]).",
                );
            }
            // Reject obfuscated IP forms (like octal/hex 0177.0.0.1 or 0x7f000001) by checking
            // the raw authority host text matches one of the three canonical loopback spellings.
            let authority = raw
                .strip_prefix("http://")
                .or_else(|| raw.strip_prefix("HTTP://"))
                .and_then(|rest| rest.split(['/', '?']).next())
                .unwrap_or("");
            let raw_host = if let Some(rest) = authority.strip_prefix('[') {
                rest.split_once(']')
                    .map_or_default(|(ip, _)| format!("[{ip}]"))
            } else {
                authority.split(':').next().unwrap_or("").to_owned()
            };
            if !(raw_host.eq_ignore_ascii_case("localhost")
                || raw_host == "127.0.0.1"
                || raw_host == "[::1]")
            {
                return Err(
                    "Plain http redirect_uri must use exact loopback host localhost, 127.0.0.1, or [::1].",
                );
            }
            Ok(raw.to_owned())
        }
        _ => Err("redirect_uri must use https (or http for loopback only)."),
    }
}

fn valid_code_challenge(s: &str) -> bool {
    (43..=128).contains(&s.len())
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
}

fn valid_code_verifier(s: &str) -> bool {
    (43..=128).contains(&s.len())
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'.' | b'_' | b'~'))
}

fn pkce_s256_matches(verifier: &str, challenge: &str) -> bool {
    if !valid_code_verifier(verifier) || !valid_code_challenge(challenge) {
        return false;
    }
    let digest = Sha256::digest(verifier.as_bytes());
    let computed = base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(digest);
    auth::same_secret(&computed, challenge)
}

fn parse_requested_scope(raw: &str) -> Result<OAuthScope, &'static str> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Ok(OAuthScope::ReadWrite);
    }
    let mut read = false;
    let mut write = false;
    for tok in trimmed.split_ascii_whitespace() {
        match tok {
            SCOPE_READ => read = true,
            SCOPE_WRITE => write = true,
            _ => return Err("Unknown OAuth scope requested."),
        }
    }
    if write {
        Ok(OAuthScope::ReadWrite)
    } else if read {
        Ok(OAuthScope::ReadOnly)
    } else {
        Ok(OAuthScope::ReadWrite)
    }
}

fn expected_resource(origin: &str) -> String {
    format!("{}/mcp", origin.trim_end_matches('/'))
}

fn resource_matches(origin: &str, resource: &str) -> bool {
    let trimmed = resource.trim();
    if trimmed.is_empty() {
        return true;
    }
    trimmed.trim_end_matches('/') == expected_resource(origin)
}

fn redirect_origin(uri: &str) -> String {
    Url::parse(uri).map_or_default(|u| u.origin().ascii_serialization())
}

fn append_redirect_params(base: &str, params: &[(&str, &str)]) -> Result<String, &'static str> {
    let mut url = Url::parse(base).map_err(|_| "Invalid redirect_uri.")?;
    {
        let mut pairs = url.query_pairs_mut();
        for (k, v) in params {
            pairs.append_pair(k, v);
        }
    }
    Ok(url.into())
}

fn oauth_json(status: StatusCode, value: &Value) -> Response {
    let body = serde_json::to_vec(value).unwrap_or_else(|_| b"{}".to_vec());
    let mut res = (
        status,
        [
            (header::CONTENT_TYPE, "application/json"),
            (header::CACHE_CONTROL, "no-store"),
            (header::PRAGMA, "no-cache"),
        ],
        body,
    )
        .into_response();
    res.extensions_mut().insert(NoCompress);
    res
}

fn oauth_error(status: StatusCode, code: &str, description: &str) -> Response {
    oauth_json(
        status,
        &json!({
            "error": code,
            "error_description": description,
        }),
    )
}

// ---------------------------------------------------------------- router & public exemptions

/// Whether a `/mcp` request is intended for the Remote MCP OAuth endpoint rather than the
/// Hub's browser MCP servers page (`GET /mcp`).
///
/// - Any non-GET/HEAD method (`POST`, `DELETE`, etc.) is always Remote MCP.
/// - `GET /mcp` with an `Authorization` header (e.g. Bearer token) is Remote MCP.
/// - `GET /mcp` with an explicit MCP `Accept` header (`text/event-stream` or
///   `application/json`, without `text/html`) is Remote MCP.
/// - Plain browser `GET /mcp` (`Accept: text/html` or no `Accept`/`Authorization` headers)
///   serves the Hub's MCP Servers UI page behind `require_login`.
#[must_use]
pub(crate) fn is_remote_mcp_request(method: &Method, headers: &HeaderMap) -> bool {
    if !matches!(*method, Method::GET | Method::HEAD) {
        return true;
    }
    if headers.contains_key(header::AUTHORIZATION) {
        return true;
    }
    headers
        .get(header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|accept| {
            let lower = accept.to_ascii_lowercase();
            !lower.contains("text/html")
                && (lower.contains("text/event-stream") || lower.contains("application/json"))
        })
}

/// Whether this request is a public OAuth 2.1 discovery / DCR / token endpoint or a
/// self-authenticated Remote MCP request on `/mcp` (bypasses Tailscale and browser
/// session gates).
#[must_use]
pub(crate) fn is_public_endpoint(method: &Method, path: &str, headers: &HeaderMap) -> bool {
    if path.contains("..") {
        return false;
    }
    let read_only = matches!(*method, Method::GET | Method::HEAD);
    if read_only
        && matches!(
            path,
            "/.well-known/oauth-protected-resource"
                | "/.well-known/oauth-protected-resource/mcp"
                | "/.well-known/oauth-authorization-server"
        )
    {
        return true;
    }
    if *method == Method::POST && matches!(path, "/oauth/register" | "/oauth/token") {
        return true;
    }
    if path == "/mcp" && is_remote_mcp_request(method, headers) {
        return true;
    }
    false
}

/// Routes for Remote MCP over OAuth 2.1 and Settings → Connected apps revocation.
/// (`/mcp` itself is wired in `lib.rs` alongside the Hub's `/mcp` UI page.)
pub(crate) fn routes() -> Router<AppState> {
    Router::new()
        .route(
            "/.well-known/oauth-protected-resource",
            get(protected_resource_metadata),
        )
        .route(
            "/.well-known/oauth-protected-resource/mcp",
            get(protected_resource_metadata),
        )
        .route(
            "/.well-known/oauth-authorization-server",
            get(authorization_server_metadata),
        )
        .route(
            "/oauth/register",
            post(register_client).layer(DefaultBodyLimit::max(MAX_REGISTER_BODY)),
        )
        .route("/oauth/authorize", get(authorize_get).post(authorize_post))
        .route(
            "/oauth/token",
            post(token_endpoint).layer(DefaultBodyLimit::max(MAX_TOKEN_BODY)),
        )
        .route("/settings/connected-apps/{id}/revoke", post(revoke_app))
}

/// `GET /mcp`: dispatches MCP Streamable HTTP probes (Bearer auth or JSON/SSE `Accept`)
/// to [`serve_remote_mcp`], and browser requests to the Hub's MCP Servers page.
pub(crate) async fn get_mcp_or_page(State(s): State<AppState>, req: Request) -> Response {
    use axum::handler::Handler as _;
    if is_remote_mcp_request(req.method(), req.headers()) {
        return serve_remote_mcp(State(s), req).await;
    }
    crate::mcp::page.call(req, s).await
}

// ---------------------------------------------------------------- RFC 9728 & RFC 8414 discovery

async fn protected_resource_metadata(State(s): State<AppState>) -> Response {
    let Some(w) = &s.writer else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let origin = w.origin().trim_end_matches('/');
    oauth_json(
        StatusCode::OK,
        &json!({
            "resource": format!("{origin}/mcp"),
            "authorization_servers": [origin],
            "bearer_methods_supported": ["header"],
            "scopes_supported": [SCOPE_READ, SCOPE_WRITE],
        }),
    )
}

async fn authorization_server_metadata(State(s): State<AppState>) -> Response {
    let Some(w) = &s.writer else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let origin = w.origin().trim_end_matches('/');
    oauth_json(
        StatusCode::OK,
        &json!({
            "issuer": origin,
            "authorization_endpoint": format!("{origin}/oauth/authorize"),
            "token_endpoint": format!("{origin}/oauth/token"),
            "registration_endpoint": format!("{origin}/oauth/register"),
            "response_types_supported": ["code"],
            "grant_types_supported": ["authorization_code", "refresh_token"],
            "code_challenge_methods_supported": ["S256"],
            "token_endpoint_auth_methods_supported": ["none"],
            "scopes_supported": [SCOPE_READ, SCOPE_WRITE],
        }),
    )
}

// ---------------------------------------------------------------- RFC 7591 Dynamic Client Registration

#[derive(Deserialize)]
struct RegisterRequest {
    #[serde(default)]
    client_name: String,
    #[serde(default)]
    redirect_uris: Vec<String>,
    #[serde(default)]
    token_endpoint_auth_method: Option<String>,
}

async fn register_client(State(s): State<AppState>, body: Bytes) -> Response {
    let Some(w) = &s.writer else {
        return StatusCode::NOT_FOUND.into_response();
    };
    if !w
        .auth
        .limits
        .allow("oauth_register", LIMIT_OAUTH_REGISTER, RATE_WINDOW)
    {
        return (
            StatusCode::TOO_MANY_REQUESTS,
            [(header::RETRY_AFTER, "60")],
            "Too many registration requests. Wait a minute and try again.\n",
        )
            .into_response();
    }
    let req: RegisterRequest = match serde_json::from_slice(&body) {
        Ok(r) => r,
        Err(_) => {
            return oauth_error(
                StatusCode::BAD_REQUEST,
                "invalid_client_metadata",
                "Request body must be valid JSON.",
            );
        }
    };
    if let Some(method) = req.token_endpoint_auth_method.as_deref()
        && method != "none"
    {
        return oauth_error(
            StatusCode::BAD_REQUEST,
            "invalid_client_metadata",
            "Only public clients (token_endpoint_auth_method = \"none\") are supported.",
        );
    }
    if req.redirect_uris.is_empty() || req.redirect_uris.len() > MAX_REDIRECT_URIS {
        return oauth_error(
            StatusCode::BAD_REQUEST,
            "invalid_redirect_uri",
            "Provide between 1 and 8 valid redirect_uris.",
        );
    }
    let mut validated = Vec::with_capacity(req.redirect_uris.len());
    for uri in &req.redirect_uris {
        match validate_redirect_uri(uri) {
            Ok(clean) => {
                if !validated.contains(&clean) {
                    validated.push(clean);
                }
            }
            Err(why) => {
                return oauth_error(StatusCode::BAD_REQUEST, "invalid_redirect_uri", why);
            }
        }
    }
    let name = sanitize_client_name(&req.client_name);
    match w.oauth.register_client(name, validated) {
        Ok(rec) => oauth_json(
            StatusCode::CREATED,
            &json!({
                "client_id": rec.client_id,
                "client_name": rec.client_name,
                "redirect_uris": rec.redirect_uris,
                "grant_types": ["authorization_code", "refresh_token"],
                "response_types": ["code"],
                "token_endpoint_auth_method": "none",
                "client_id_issued_at": rec.created,
            }),
        ),
        Err(e) => {
            tracing::warn!("failed to persist OAuth client registration: {e}");
            oauth_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "server_error",
                "Could not save client registration.",
            )
        }
    }
}

// ---------------------------------------------------------------- Owner Passkey Consent (/oauth/authorize)

#[derive(Template)]
#[template(path = "oauth_authorize.html")]
struct AuthorizePage {
    page: Page,
    error: String,
    client_id: String,
    client_name: String,
    redirect_uri: String,
    redirect_origin: String,
    state: String,
    code_challenge: String,
    code_challenge_method: String,
    resource: String,
    requested_scope: String,
    allow_write: bool,
}

#[derive(Debug, Default, Deserialize)]
struct AuthorizeQuery {
    #[serde(default)]
    client_id: String,
    #[serde(default)]
    redirect_uri: String,
    #[serde(default)]
    response_type: String,
    #[serde(default)]
    code_challenge: String,
    #[serde(default)]
    code_challenge_method: String,
    #[serde(default)]
    scope: String,
    #[serde(default)]
    state: String,
    #[serde(default)]
    resource: String,
}

struct ValidatedAuthRequest {
    client: ClientRecord,
    redirect_uri: String,
    redirect_origin: String,
    code_challenge: String,
    requested_scope: OAuthScope,
    resource: Option<String>,
    state: String,
}

struct RawAuthParams<'a> {
    client_id: &'a str,
    redirect_uri: &'a str,
    response_type: &'a str,
    code_challenge: &'a str,
    code_challenge_method: &'a str,
    scope: &'a str,
    resource: &'a str,
    state: &'a str,
}

fn validate_authorize_params(
    w: &crate::edit::Writer,
    p: &RawAuthParams<'_>,
) -> Result<ValidatedAuthRequest, &'static str> {
    // 1. Validate client_id and exact redirect_uri first (never auto-redirect if invalid!).
    let Some(client) = w.oauth.find_client(p.client_id.trim()) else {
        return Err(
            "This app is not registered with your Mixtape hub. Start connecting again from the app.",
        );
    };
    if !client.redirect_uris.iter().any(|u| u == p.redirect_uri) {
        return Err("The redirect address doesn't match the registered app. Connection refused.");
    }
    // 2. Enforce OAuth 2.1 authorization_code + mandatory PKCE S256.
    if p.response_type != "code" {
        return Err("Unsupported OAuth response_type (only \"code\" is supported).");
    }
    if p.code_challenge_method != "S256" {
        return Err("PKCE with S256 (code_challenge_method=S256) is required.");
    }
    if !valid_code_challenge(p.code_challenge) {
        return Err("Invalid PKCE code_challenge.");
    }
    if !resource_matches(w.origin(), p.resource) {
        return Err("Requested resource does not match this hub's Remote MCP endpoint.");
    }
    let requested_scope = parse_requested_scope(p.scope)?;
    if p.state.len() > MAX_STATE_BYTES || p.state.bytes().any(|b| b.is_ascii_control()) {
        return Err("Invalid OAuth state parameter.");
    }
    let origin = redirect_origin(p.redirect_uri);
    let clean_resource = (!p.resource.trim().is_empty()).then(|| expected_resource(w.origin()));
    Ok(ValidatedAuthRequest {
        client,
        redirect_uri: p.redirect_uri.to_owned(),
        redirect_origin: origin,
        code_challenge: p.code_challenge.to_owned(),
        requested_scope,
        resource: clean_resource,
        state: p.state.to_owned(),
    })
}

async fn render_authorize_error(
    s: &AppState,
    headers: &HeaderMap,
    status: StatusCode,
    message: &str,
) -> Result<Response, AppError> {
    let frame = s.frame().await?;
    let page = s.page_frame(headers, "/settings", "Connect app", &frame);
    let html = AuthorizePage {
        page,
        error: message.to_owned(),
        client_id: String::new(),
        client_name: String::new(),
        redirect_uri: String::new(),
        redirect_origin: String::new(),
        state: String::new(),
        code_challenge: String::new(),
        code_challenge_method: String::new(),
        resource: String::new(),
        requested_scope: String::new(),
        allow_write: false,
    }
    .render()?;
    let mut res = (status, Html(html)).into_response();
    res.extensions_mut().insert(NoCompress);
    Ok(res)
}

async fn authorize_get(
    State(s): State<AppState>,
    headers: HeaderMap,
    uri: axum::http::Uri,
    Query(q): Query<AuthorizeQuery>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.auth.session(&headers).is_none() {
        let target = uri
            .path_and_query()
            .map_or("/oauth/authorize", axum::http::uri::PathAndQuery::as_str);
        return Ok(Redirect::to(&auth::signin_href(target)).into_response());
    }
    let valid = match validate_authorize_params(
        w,
        &RawAuthParams {
            client_id: &q.client_id,
            redirect_uri: &q.redirect_uri,
            response_type: &q.response_type,
            code_challenge: &q.code_challenge,
            code_challenge_method: &q.code_challenge_method,
            scope: &q.scope,
            resource: &q.resource,
            state: &q.state,
        },
    ) {
        Ok(v) => v,
        Err(why) => {
            return render_authorize_error(&s, &headers, StatusCode::BAD_REQUEST, why).await;
        }
    };

    let frame = s.frame().await?;
    let page = s.page_frame(&headers, "/settings", "Connect app", &frame);
    let redirect_origin_hdr = valid.redirect_origin.clone();
    let html = AuthorizePage {
        page,
        error: String::new(),
        client_id: valid.client.client_id,
        client_name: valid.client.client_name,
        redirect_uri: valid.redirect_uri,
        redirect_origin: valid.redirect_origin,
        state: valid.state,
        code_challenge: valid.code_challenge,
        code_challenge_method: "S256".to_owned(),
        resource: valid.resource.unwrap_or_default(),
        requested_scope: valid.requested_scope.as_oauth_str().to_owned(),
        allow_write: valid.requested_scope.can_write(),
    }
    .render()?;
    let mut res = Html(html).into_response();
    res.extensions_mut().insert(NoCompress);
    if !redirect_origin_hdr.is_empty() {
        res.extensions_mut()
            .insert(FormActionOrigin(redirect_origin_hdr));
    }
    Ok(res)
}

#[derive(Deserialize)]
struct AuthorizePostForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    client_id: String,
    #[serde(default)]
    redirect_uri: String,
    #[serde(default)]
    code_challenge: String,
    #[serde(default)]
    code_challenge_method: String,
    #[serde(default)]
    requested_scope: String,
    #[serde(default)]
    scope: String,
    #[serde(default)]
    resource: String,
    #[serde(default)]
    state: String,
    #[serde(default)]
    decision: String,
}

crate::change::csrf_field!(AuthorizePostForm);

async fn authorize_post(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w,
        body: axum::Form(f),
        ..
    }: Owner<axum::Form<AuthorizePostForm>>,
) -> Result<Response, AppError> {
    let valid = match validate_authorize_params(
        &w,
        &RawAuthParams {
            client_id: &f.client_id,
            redirect_uri: &f.redirect_uri,
            response_type: "code",
            code_challenge: &f.code_challenge,
            code_challenge_method: &f.code_challenge_method,
            scope: &f.requested_scope,
            resource: &f.resource,
            state: &f.state,
        },
    ) {
        Ok(v) => v,
        Err(why) => {
            return render_authorize_error(&s, &headers, StatusCode::BAD_REQUEST, why).await;
        }
    };

    if f.decision != "allow" {
        let mut params = vec![("error", "access_denied")];
        if !valid.state.is_empty() {
            params.push(("state", valid.state.as_str()));
        }
        let target = append_redirect_params(&valid.redirect_uri, &params)
            .map_err(|e| AppError::Bad(e.to_owned()))?;
        let mut res = Redirect::to(&target).into_response();
        res.extensions_mut().insert(NoCompress);
        return Ok(res);
    }

    let chosen_scope = match f.scope.trim() {
        "read" | SCOPE_READ => OAuthScope::ReadOnly,
        "read_write" | "" => {
            if valid.requested_scope.can_write() {
                OAuthScope::ReadWrite
            } else {
                OAuthScope::ReadOnly
            }
        }
        other => match parse_requested_scope(other) {
            Ok(OAuthScope::ReadWrite) if valid.requested_scope.can_write() => OAuthScope::ReadWrite,
            Ok(_) => OAuthScope::ReadOnly,
            Err(_) => {
                return render_authorize_error(
                    &s,
                    &headers,
                    StatusCode::BAD_REQUEST,
                    "Invalid permission selection.",
                )
                .await;
            }
        },
    };

    let code = w
        .oauth
        .mint_code(AuthCodeEntry {
            client_id: valid.client.client_id,
            client_name: valid.client.client_name,
            redirect_uri: valid.redirect_uri.clone(),
            code_challenge: valid.code_challenge,
            scope: chosen_scope,
            resource: valid.resource,
            expires_at: crate::clients::now().saturating_add(CODE_TTL_SECS),
        })
        .map_err(|e| AppError::Bad(e.to_owned()))?;

    let mut params = vec![("code", code.as_str())];
    if !valid.state.is_empty() {
        params.push(("state", valid.state.as_str()));
    }
    let target = append_redirect_params(&valid.redirect_uri, &params)
        .map_err(|e| AppError::Bad(e.to_owned()))?;
    let mut res = Redirect::to(&target).into_response();
    res.extensions_mut().insert(NoCompress);
    Ok(res)
}

// ---------------------------------------------------------------- Token Endpoint (/oauth/token)

#[derive(Default)]
struct TokenParams {
    grant_type: String,
    code: String,
    redirect_uri: String,
    client_id: String,
    code_verifier: String,
    refresh_token: String,
    resource: String,
}

fn parse_token_params(body: &[u8]) -> TokenParams {
    let mut p = TokenParams::default();
    for (k, v) in form_urlencoded::parse(body) {
        match k.as_ref() {
            "grant_type" => p.grant_type = v.into_owned(),
            "code" => p.code = v.into_owned(),
            "redirect_uri" => p.redirect_uri = v.into_owned(),
            "client_id" => p.client_id = v.into_owned(),
            "code_verifier" => p.code_verifier = v.into_owned(),
            "refresh_token" => p.refresh_token = v.into_owned(),
            "resource" => p.resource = v.into_owned(),
            _ => {}
        }
    }
    p
}

fn exchange_authorization_code(s: &AppState, w: &crate::edit::Writer, p: &TokenParams) -> Response {
    if p.code.is_empty()
        || p.client_id.is_empty()
        || p.redirect_uri.is_empty()
        || p.code_verifier.is_empty()
    {
        // Still burn the code if one was supplied alongside missing params.
        let _ = w.oauth.burn_code(&p.code);
        return oauth_error(
            StatusCode::BAD_REQUEST,
            "invalid_request",
            "code, client_id, redirect_uri, and code_verifier are required.",
        );
    }
    // Atomically burn the authorization code BEFORE checking verifier/client/redirect!
    let Some(entry) = w.oauth.burn_code(&p.code) else {
        return oauth_error(
            StatusCode::BAD_REQUEST,
            "invalid_grant",
            "Authorization code is unknown, expired, or already used.",
        );
    };
    let now = crate::clients::now();
    if now > entry.expires_at
        || entry.client_id != p.client_id
        || entry.redirect_uri != p.redirect_uri
        || !resource_matches(w.origin(), &p.resource)
        || (entry.resource.is_some()
            && !p.resource.trim().is_empty()
            && entry.resource.as_deref() != Some(p.resource.trim().trim_end_matches('/')))
        || !pkce_s256_matches(&p.code_verifier, &entry.code_challenge)
    {
        return oauth_error(
            StatusCode::BAD_REQUEST,
            "invalid_grant",
            "Authorization code verification failed.",
        );
    }
    match w
        .oauth
        .issue_grant(&entry.client_id, entry.client_name, entry.scope)
    {
        Ok((access_token, refresh_token)) => {
            s.ui_events.bump();
            oauth_json(
                StatusCode::OK,
                &json!({
                    "access_token": access_token,
                    "token_type": "Bearer",
                    "expires_in": ACCESS_TOKEN_TTL_SECS,
                    "refresh_token": refresh_token,
                    "scope": entry.scope.as_oauth_str(),
                }),
            )
        }
        Err(e) => {
            tracing::warn!("failed to issue OAuth grant: {e}");
            oauth_error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "server_error",
                "Could not issue OAuth tokens.",
            )
        }
    }
}

fn exchange_refresh_token(s: &AppState, w: &crate::edit::Writer, p: &TokenParams) -> Response {
    if p.refresh_token.is_empty() || p.client_id.is_empty() {
        return oauth_error(
            StatusCode::BAD_REQUEST,
            "invalid_request",
            "refresh_token and client_id are required.",
        );
    }
    if !resource_matches(w.origin(), &p.resource) {
        return oauth_error(
            StatusCode::BAD_REQUEST,
            "invalid_target",
            "Requested resource does not match this hub.",
        );
    }
    match w.oauth.rotate_refresh_token(&p.refresh_token, &p.client_id) {
        Ok((access_token, new_refresh_token, scope)) => oauth_json(
            StatusCode::OK,
            &json!({
                "access_token": access_token,
                "token_type": "Bearer",
                "expires_in": ACCESS_TOKEN_TTL_SECS,
                "refresh_token": new_refresh_token,
                "scope": scope.as_oauth_str(),
            }),
        ),
        Err("server_error") => oauth_error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "server_error",
            "Could not rotate OAuth tokens.",
        ),
        Err(_) => {
            s.ui_events.bump();
            oauth_error(
                StatusCode::BAD_REQUEST,
                "invalid_grant",
                "Refresh token is invalid, expired, or revoked.",
            )
        }
    }
}

async fn token_endpoint(State(s): State<AppState>, body: Bytes) -> Response {
    let Some(w) = &s.writer else {
        return StatusCode::NOT_FOUND.into_response();
    };
    if !w
        .auth
        .limits
        .allow("oauth_token", LIMIT_OAUTH_TOKEN, RATE_WINDOW)
    {
        return (
            StatusCode::TOO_MANY_REQUESTS,
            [
                (header::RETRY_AFTER, "60"),
                (header::CACHE_CONTROL, "no-store"),
                (header::PRAGMA, "no-cache"),
            ],
            "Too many token requests. Wait a minute and try again.\n",
        )
            .into_response();
    }

    let p = parse_token_params(&body);
    match p.grant_type.as_str() {
        "authorization_code" => exchange_authorization_code(&s, w, &p),
        "refresh_token" => exchange_refresh_token(&s, w, &p),
        _ => oauth_error(
            StatusCode::BAD_REQUEST,
            "unsupported_grant_type",
            "Only authorization_code and refresh_token grants are supported.",
        ),
    }
}

// ---------------------------------------------------------------- Remote MCP Endpoint (/mcp)

fn unauthorized_mcp(origin: &str, message: &'static str) -> Response {
    let meta = format!(
        "Bearer resource_metadata=\"{}/.well-known/oauth-protected-resource\"",
        origin.trim_end_matches('/')
    );
    let mut res = (StatusCode::UNAUTHORIZED, message).into_response();
    if let Ok(v) = HeaderValue::from_str(&meta) {
        res.headers_mut().insert(header::WWW_AUTHENTICATE, v);
    }
    res.headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    res.extensions_mut().insert(NoCompress);
    res
}

pub(crate) async fn serve_remote_mcp(State(s): State<AppState>, req: Request) -> Response {
    let (Some(w), Some(gw)) = (&s.writer, &s.gateway) else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let (parts, body) = req.into_parts();
    let Some(token) = mixtape_gateway::bearer(&parts.headers) else {
        return unauthorized_mcp(
            w.origin(),
            "Authenticate with an OAuth 2.1 Bearer token for this Mixtape hub.\n",
        );
    };
    let Some(grant) = w.oauth.authenticate_access_token(token) else {
        crate::core_mcp::note(gw, "oauth:unknown", "", Some("unknown or revoked token"));
        return unauthorized_mcp(
            w.origin(),
            "That OAuth access token is unknown, expired, or revoked.\n",
        );
    };
    let Ok(body) = axum::body::to_bytes(body, crate::gateway::BUILTIN_BODY).await else {
        return (
            StatusCode::PAYLOAD_TOO_LARGE,
            "That request is too large.\n",
        )
            .into_response();
    };
    let machine = audit_machine_label(&grant.client_name);
    let mut res = crate::core_mcp::handle_authenticated(
        &s,
        gw,
        &machine,
        grant.scope.can_write(),
        parts.method,
        parts.headers,
        body,
    )
    .await;
    res.headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    res.extensions_mut().insert(NoCompress);
    res
}

// ---------------------------------------------------------------- Settings → Connected apps revocation

async fn revoke_app(
    State(s): State<AppState>,
    AxumPath(id): AxumPath<String>,
    Owner { w, .. }: Owner<axum::Form<CsrfForm>>,
) -> Result<Response, AppError> {
    let revoked = w.oauth.revoke_grant(&id).map_err(AppError::Bad)?;
    if revoked {
        s.ui_events.bump();
        tracing::warn!(grant_id = %id, "connected OAuth app revoked");
    }
    Ok(Redirect::to("/settings?flash=app_revoked#connected-apps").into_response())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn redirect_uri_validation_enforces_oauth21_rules() {
        for ok in [
            "https://chatgpt.com/connector_platform_oauth_redirect",
            "https://claude.ai/api/mcp/auth_callback",
            "http://127.0.0.1:8765/callback",
            "http://[::1]:8765/callback",
            "http://localhost:3000/cb?foo=1",
        ] {
            assert!(
                validate_redirect_uri(ok).is_ok(),
                "expected valid redirect_uri: {ok}"
            );
        }
        for bad in [
            "",
            "javascript:alert(1)",
            "data:text/html,hi",
            "file:///etc/passwd",
            "http://evil.example/cb",
            "http://192.168.1.5/cb",
            "http://0177.0.0.1/cb",
            "http://localhost.evil.com/cb",
            "https://chatgpt.com/cb#frag",
            "https://user:pass@chatgpt.com/cb",
            "https://@chatgpt.com/cb",
            "https://chatgpt.com/cb with space",
            "https://chatgpt.com/cb\nnewline",
            "customscheme://callback",
        ] {
            assert!(
                validate_redirect_uri(bad).is_err(),
                "expected invalid redirect_uri: {bad}"
            );
        }
    }

    #[test]
    fn pkce_s256_verifies_rfc7636_vector() {
        // RFC 7636 Appendix B test vector:
        let verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk";
        let challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";
        assert!(pkce_s256_matches(verifier, challenge));
        assert!(!pkce_s256_matches("too-short", challenge));
        assert!(!pkce_s256_matches(
            "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXl",
            challenge
        ));
    }

    #[test]
    fn audit_machine_label_strips_unsafe_characters() {
        assert_eq!(
            audit_machine_label("ChatGPT Desktop"),
            "oauth:ChatGPT Desktop"
        );
        assert_eq!(
            audit_machine_label("Claude\n\r/Evil"),
            "oauth:Claude---Evil"
        );
    }
}
