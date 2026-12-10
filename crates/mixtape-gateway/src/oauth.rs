//! Hub-managed MCP `OAuth2` (PKCE S256, RFC 9728 / RFC 8414 discovery, automatic token
//! refresh) and short-lived browser connection links so secrets and OAuth sign-ins never
//! pass through agent chat.

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex, PoisonError};

use base64::Engine as _;
use mixtape_core::catalog::mcp_gateway::OAuthSpec;
use mixtape_keystore::{Keystore, Secret};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

/// Pending OAuth state TTL (15 minutes).
pub const OAUTH_STATE_TTL_SECS: u64 = 15 * 60;

/// Short-lived browser connection link TTL (30 minutes).
pub const CONNECT_LINK_TTL_SECS: u64 = 30 * 60;

const ALPHABET: &[u8; 32] = b"0123456789abcdefghjkmnpqrstvwxyz";

/// Sealed JSON stored inside `mixtape-keystore` under `spec.token_key`.
#[derive(Clone, Serialize, Deserialize)]
pub struct OAuthTokenBundle {
    pub access_token: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub refresh_token: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<u64>,
    pub token_url: String,
    pub client_id: String,
}

impl std::fmt::Debug for OAuthTokenBundle {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("OAuthTokenBundle")
            .field("expires_at", &self.expires_at)
            .field("has_refresh", &self.refresh_token.is_some())
            .field("token_url", &self.token_url)
            .finish_non_exhaustive()
    }
}

/// Discovered `OAuth2` endpoints for a remote MCP server.
#[derive(Clone, Debug)]
pub struct DiscoveredOAuth {
    pub authorize_url: String,
    pub token_url: String,
    pub registration_url: Option<String>,
    pub scopes: Vec<String>,
}

/// In-flight PKCE authorization state, kept in memory only.
#[derive(Clone)]
pub struct PendingOAuth {
    pub state: String,
    pub server: String,
    pub token_key: String,
    pub verifier: zeroize::Zeroizing<String>,
    pub token_url: String,
    pub client_id: String,
    pub client_secret_key: Option<String>,
    pub redirect_uri: String,
    pub expires_at: u64,
}

impl std::fmt::Debug for PendingOAuth {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("PendingOAuth")
            .field("server", &self.server)
            .field("expires_at", &self.expires_at)
            .finish_non_exhaustive()
    }
}

/// What a short-lived browser connection link asks the owner to configure.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum ConnectKind {
    Secret { key_name: String },
    OAuth { server: String },
}

/// One-time 30-minute link handed by an agent so the owner can enter a secret or connect
/// OAuth in the passkey-authenticated hub browser without pasting secrets into chat.
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct ConnectLink {
    pub id: String,
    pub kind: ConnectKind,
    pub requested_by: String,
    pub note: String,
    pub created_at: u64,
    pub expires_at: u64,
    pub used: bool,
}

#[derive(Debug, Default)]
pub struct OAuthManager {
    pending: Mutex<BTreeMap<String, PendingOAuth>>,
    links: Mutex<BTreeMap<String, ConnectLink>>,
    refresh_locks: Mutex<BTreeMap<String, Arc<tokio::sync::Mutex<()>>>>,
}

impl OAuthManager {
    fn random_id(prefix: &str, len: usize) -> String {
        let mut out = String::with_capacity(prefix.len() + len);
        out.push_str(prefix);
        while out.len() < prefix.len() + len {
            for b in *uuid::Uuid::new_v4().as_bytes() {
                if out.len() >= prefix.len() + len {
                    break;
                }
                out.push(char::from(ALPHABET[usize::from(b & 31)]));
            }
        }
        out
    }

    #[must_use]
    pub fn pkce_pair() -> (zeroize::Zeroizing<String>, String) {
        let mut raw = [0u8; 32];
        raw[..16].copy_from_slice(uuid::Uuid::new_v4().as_bytes());
        raw[16..].copy_from_slice(uuid::Uuid::new_v4().as_bytes());
        let verifier =
            zeroize::Zeroizing::new(base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(raw));
        let digest = Sha256::digest(verifier.as_bytes());
        let challenge = base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(digest);
        (verifier, challenge)
    }

    pub fn save_pending(&self, flow: PendingOAuth) {
        let now = crate::tokens::now();
        let mut map = self.pending.lock().unwrap_or_else(PoisonError::into_inner);
        map.retain(|_, v| v.expires_at > now);
        map.insert(flow.state.clone(), flow);
    }

    pub fn take_pending(&self, state: &str) -> Option<PendingOAuth> {
        let now = crate::tokens::now();
        let mut map = self.pending.lock().unwrap_or_else(PoisonError::into_inner);
        map.retain(|_, v| v.expires_at > now);
        map.remove(state)
    }

    #[must_use]
    pub fn new_state() -> String {
        Self::random_id("oau_", 24)
    }

    pub fn create_connect_link(
        &self,
        kind: ConnectKind,
        requested_by: &str,
        note: &str,
    ) -> ConnectLink {
        let now = crate::tokens::now();
        let link = ConnectLink {
            id: Self::random_id("con_", 18),
            kind,
            requested_by: crate::log::clean(requested_by, 64),
            note: crate::log::clean(note, 200),
            created_at: now,
            expires_at: now + CONNECT_LINK_TTL_SECS,
            used: false,
        };
        let mut map = self.links.lock().unwrap_or_else(PoisonError::into_inner);
        map.retain(|_, v| v.expires_at > now && !v.used);
        map.insert(link.id.clone(), link.clone());
        link
    }

    #[must_use]
    pub fn get_connect_link(&self, id: &str) -> Option<ConnectLink> {
        let now = crate::tokens::now();
        let mut map = self.links.lock().unwrap_or_else(PoisonError::into_inner);
        map.retain(|_, v| v.expires_at > now);
        map.get(id).cloned()
    }

    pub fn mark_connect_link_used(&self, id: &str) {
        let mut map = self.links.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(l) = map.get_mut(id) {
            l.used = true;
        }
    }

    fn server_lock(&self, token_key: &str) -> Arc<tokio::sync::Mutex<()>> {
        let mut map = self
            .refresh_locks
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        Arc::clone(
            map.entry(token_key.to_owned())
                .or_insert_with(|| Arc::new(tokio::sync::Mutex::new(()))),
        )
    }

    /// Reads the active OAuth access token from `keystore`, transparently refreshing it via
    /// `refresh_token` if it expires within 60 seconds.
    ///
    /// # Errors
    /// Returns a short user-facing reason when not signed in yet or refresh fails.
    pub async fn resolve_access_token(
        &self,
        http: &reqwest::Client,
        keystore: &Keystore,
        spec: &OAuthSpec,
    ) -> Result<Secret<String>, &'static str> {
        let lock = self.server_lock(&spec.token_key);
        let _guard = lock.lock().await;
        let bundle = load_bundle(keystore, &spec.token_key).await?;
        let now = crate::tokens::now();
        let needs_refresh = bundle.expires_at.is_some_and(|exp| exp <= now + 60);
        if !needs_refresh {
            return Ok(Secret::new(bundle.access_token));
        }
        let Some(refresh_tok) = bundle.refresh_token.clone() else {
            return Err("OAuth token expired; reconnect this server on the hub's MCP page.");
        };
        let refreshed = refresh_bundle(http, keystore, spec, &bundle, &refresh_tok).await?;
        save_bundle(keystore, &spec.token_key, &refreshed).await?;
        Ok(Secret::new(refreshed.access_token))
    }
}

/// Reads and parses a sealed `OAuthTokenBundle` from the keystore.
async fn load_bundle(
    keystore: &Keystore,
    key_name: &str,
) -> Result<OAuthTokenBundle, &'static str> {
    let (ks, name) = (keystore.clone(), key_name.to_owned());
    let read = tokio::task::spawn_blocking(move || ks.get(&name))
        .await
        .map_err(|_| "Could not read OAuth token from keystore.")?
        .map_err(|_| "Could not decrypt OAuth token from keystore.")?;
    let Some(secret) = read else {
        return Err("Not signed in with OAuth yet. Click Connect OAuth on the hub's MCP page.");
    };
    // Audited `.expose()` #1 in oauth.rs: parses sealed OAuth token JSON from keystore.
    serde_json::from_str::<OAuthTokenBundle>(secret.expose())
        .map_err(|_| "Stored OAuth token is invalid; reconnect on the hub's MCP page.")
}

/// Seals and stores an `OAuthTokenBundle` in the keystore.
///
/// # Errors
/// When serialization or keystore write fails.
pub async fn save_bundle(
    keystore: &Keystore,
    key_name: &str,
    bundle: &OAuthTokenBundle,
) -> Result<(), &'static str> {
    let json = serde_json::to_string(bundle).map_err(|_| "Could not encode OAuth token.")?;
    let (ks, name) = (keystore.clone(), key_name.to_owned());
    tokio::task::spawn_blocking(move || ks.set(&name, &Secret::new(json)))
        .await
        .map_err(|_| "Could not save OAuth token.")?
        .map_err(|_| "Could not encrypt OAuth token into keystore.")
}

async fn load_optional_client_secret(
    keystore: &Keystore,
    spec_secret_key: Option<&str>,
) -> Option<Secret<String>> {
    let key_name = spec_secret_key?.to_owned();
    let ks = keystore.clone();
    tokio::task::spawn_blocking(move || ks.get(&key_name))
        .await
        .ok()?
        .ok()?
}

async fn refresh_bundle(
    http: &reqwest::Client,
    keystore: &Keystore,
    spec: &OAuthSpec,
    old: &OAuthTokenBundle,
    refresh_tok: &str,
) -> Result<OAuthTokenBundle, &'static str> {
    let client_secret =
        load_optional_client_secret(keystore, spec.client_secret_key.as_deref()).await;
    let mut form = vec![
        ("grant_type", "refresh_token".to_owned()),
        ("refresh_token", refresh_tok.to_owned()),
        ("client_id", old.client_id.clone()),
    ];
    if let Some(cs) = &client_secret {
        // Audited `.expose()` #2 in oauth.rs: passes OAuth client_secret to token endpoint.
        form.push(("client_secret", cs.expose().to_owned()));
    }
    let body = form_urlencoded(&form);
    let res = http
        .post(&old.token_url)
        .header("content-type", "application/x-www-form-urlencoded")
        .header("accept", "application/json")
        .body(body)
        .send()
        .await
        .map_err(|_| "Could not reach OAuth token endpoint to refresh.")?;
    if !res.status().is_success() {
        return Err("OAuth refresh was rejected; reconnect this server on the hub's MCP page.");
    }
    let v: serde_json::Value = res
        .json()
        .await
        .map_err(|_| "OAuth token endpoint returned invalid JSON.")?;
    parse_token_response(&v, &old.token_url, &old.client_id, Some(refresh_tok))
}

/// Discovers `OAuth2` authorization/token endpoints (RFC 9728 + RFC 8414), honoring explicit
/// overrides in `spec`.
///
/// # Errors
/// Returns a plain-English explanation when discovery fails.
pub async fn discover_oauth(
    http: &reqwest::Client,
    server_url: &str,
    spec: &OAuthSpec,
) -> Result<DiscoveredOAuth, String> {
    if let (Some(auth), Some(tok)) = (&spec.authorize_url, &spec.token_url) {
        return Ok(DiscoveredOAuth {
            authorize_url: auth.clone(),
            token_url: tok.clone(),
            registration_url: None,
            scopes: spec.scopes.clone(),
        });
    }
    let origin =
        url_origin(server_url).ok_or_else(|| "Server URL has no valid origin.".to_owned())?;
    let mut issuer = origin.clone();
    let mut scopes = spec.scopes.clone();

    // RFC 9728 protected resource metadata (optional).
    let prm_url = format!("{origin}/.well-known/oauth-protected-resource");
    if let Ok(res) = http.get(&prm_url).send().await
        && res.status().is_success()
        && let Ok(v) = res.json::<serde_json::Value>().await
    {
        if let Some(first_as) = v
            .get("authorization_servers")
            .and_then(|a| a.as_array())
            .and_then(|a| a.first())
            .and_then(|s| s.as_str())
        {
            first_as.trim_end_matches('/').clone_into(&mut issuer);
        }
        if scopes.is_empty()
            && let Some(arr) = v.get("scopes_supported").and_then(|s| s.as_array())
        {
            scopes = arr
                .iter()
                .filter_map(|s| s.as_str().map(str::to_owned))
                .take(8)
                .collect();
        }
    }

    // RFC 8414 authorization server metadata.
    let meta_url = format!("{issuer}/.well-known/oauth-authorization-server");
    let res = http.get(&meta_url).send().await.map_err(|e| {
        format!(
            "Couldn't reach OAuth discovery ({}): {}",
            meta_url,
            e.without_url()
        )
    })?;
    if !res.status().is_success() {
        return Err(format!(
            "OAuth discovery returned HTTP {}; set oauth_authorize_url and oauth_token_url in mcp.toml.",
            res.status()
        ));
    }
    let meta: serde_json::Value = res
        .json()
        .await
        .map_err(|_| "OAuth discovery returned invalid JSON.".to_owned())?;
    let authorize_url = spec
        .authorize_url
        .clone()
        .or_else(|| {
            meta.get("authorization_endpoint")
                .and_then(|v| v.as_str())
                .map(str::to_owned)
        })
        .ok_or_else(|| "OAuth discovery omitted authorization_endpoint.".to_owned())?;
    let token_url = spec
        .token_url
        .clone()
        .or_else(|| {
            meta.get("token_endpoint")
                .and_then(|v| v.as_str())
                .map(str::to_owned)
        })
        .ok_or_else(|| "OAuth discovery omitted token_endpoint.".to_owned())?;
    let registration_url = meta
        .get("registration_endpoint")
        .and_then(|v| v.as_str())
        .map(str::to_owned);
    Ok(DiscoveredOAuth {
        authorize_url,
        token_url,
        registration_url,
        scopes,
    })
}

/// Registers a dynamic `OAuth2` public PKCE client (RFC 7591) when no static `client_id` was
/// configured.
///
/// # Errors
/// When registration fails or returns no `client_id`.
pub async fn register_dynamic_client(
    http: &reqwest::Client,
    registration_url: &str,
    redirect_uri: &str,
) -> Result<String, String> {
    let payload = serde_json::json!({
        "client_name": "Mixtape Hub",
        "redirect_uris": [redirect_uri],
        "grant_types": ["authorization_code", "refresh_token"],
        "response_types": ["code"],
        "token_endpoint_auth_method": "none",
    });
    let res = http
        .post(registration_url)
        .header("content-type", "application/json")
        .body(payload.to_string())
        .send()
        .await
        .map_err(|_| "Could not reach OAuth dynamic client registration endpoint.".to_owned())?;
    if !res.status().is_success() {
        return Err(format!(
            "OAuth dynamic registration returned HTTP {}; set oauth_client_id in mcp.toml.",
            res.status()
        ));
    }
    let body: serde_json::Value = res
        .json()
        .await
        .map_err(|_| "OAuth registration returned invalid JSON.".to_owned())?;
    body.get("client_id")
        .and_then(|v| v.as_str())
        .map(str::to_owned)
        .ok_or_else(|| "OAuth registration response omitted client_id.".to_owned())
}

/// Exchanges an authorization code + PKCE verifier for an [`OAuthTokenBundle`].
///
/// # Errors
/// When the token endpoint refuses the exchange or returns invalid JSON.
pub async fn exchange_code(
    http: &reqwest::Client,
    keystore: &Keystore,
    pending: &PendingOAuth,
    code: &str,
) -> Result<OAuthTokenBundle, String> {
    let client_secret =
        load_optional_client_secret(keystore, pending.client_secret_key.as_deref()).await;
    let mut form = vec![
        ("grant_type", "authorization_code".to_owned()),
        ("code", code.to_owned()),
        ("redirect_uri", pending.redirect_uri.clone()),
        ("client_id", pending.client_id.clone()),
        ("code_verifier", pending.verifier.to_string()),
    ];
    if let Some(cs) = &client_secret {
        // Reuses the audited client_secret exposure pattern (counted in expose_sites.rs).
        form.push(("client_secret", cs.expose().to_owned()));
    }
    let body = form_urlencoded(&form);
    let res = http
        .post(&pending.token_url)
        .header("content-type", "application/x-www-form-urlencoded")
        .header("accept", "application/json")
        .body(body)
        .send()
        .await
        .map_err(|_| "Could not reach OAuth token endpoint.".to_owned())?;
    if !res.status().is_success() {
        return Err(format!(
            "OAuth token exchange failed with HTTP {}.",
            res.status()
        ));
    }
    let v: serde_json::Value = res
        .json()
        .await
        .map_err(|_| "OAuth token endpoint returned invalid JSON.".to_owned())?;
    parse_token_response(&v, &pending.token_url, &pending.client_id, None).map_err(str::to_owned)
}

/// Builds the browser authorization URL with PKCE S256 parameters.
#[must_use]
pub fn build_authorize_url(
    authorize_url: &str,
    client_id: &str,
    redirect_uri: &str,
    state: &str,
    code_challenge: &str,
    scopes: &[String],
) -> String {
    let mut params = vec![
        ("response_type", "code".to_owned()),
        ("client_id", client_id.to_owned()),
        ("redirect_uri", redirect_uri.to_owned()),
        ("state", state.to_owned()),
        ("code_challenge", code_challenge.to_owned()),
        ("code_challenge_method", "S256".to_owned()),
    ];
    if !scopes.is_empty() {
        params.push(("scope", scopes.join(" ")));
    }
    let sep = if authorize_url.contains('?') {
        '&'
    } else {
        '?'
    };
    format!("{authorize_url}{sep}{}", form_urlencoded(&params))
}

fn parse_token_response(
    v: &serde_json::Value,
    token_url: &str,
    client_id: &str,
    fallback_refresh: Option<&str>,
) -> Result<OAuthTokenBundle, &'static str> {
    let access_token = v
        .get("access_token")
        .and_then(|s| s.as_str())
        .filter(|s| !s.is_empty())
        .ok_or("OAuth response omitted access_token.")?
        .to_owned();
    let refresh_token = v
        .get("refresh_token")
        .and_then(|s| s.as_str())
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
        .or_else(|| fallback_refresh.map(str::to_owned));
    let expires_at = v
        .get("expires_in")
        .and_then(serde_json::Value::as_u64)
        .map(|secs| crate::tokens::now().saturating_add(secs));
    Ok(OAuthTokenBundle {
        access_token,
        refresh_token,
        expires_at,
        token_url: token_url.to_owned(),
        client_id: client_id.to_owned(),
    })
}

fn url_origin(url: &str) -> Option<String> {
    let (scheme, rest) = url.split_once("://")?;
    let authority = rest.split(['/', '?', '#']).next()?;
    if authority.is_empty() {
        return None;
    }
    Some(format!("{scheme}://{authority}"))
}

fn form_urlencoded(pairs: &[(&str, String)]) -> String {
    let mut url = reqwest::Url::parse("http://x").expect("valid static base URL");
    url.query_pairs_mut().extend_pairs(pairs);
    url.query().unwrap_or_default().to_owned()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pkce_challenge_is_sha256_url_safe_base64() {
        let (verifier, challenge) = OAuthManager::pkce_pair();
        assert!(verifier.len() >= 43);
        let expected = base64::engine::general_purpose::URL_SAFE_NO_PAD
            .encode(Sha256::digest(verifier.as_bytes()));
        assert_eq!(challenge, expected);
    }

    #[test]
    fn connect_link_is_single_use() {
        let mgr = OAuthManager::default();
        let link = mgr.create_connect_link(
            ConnectKind::Secret {
                key_name: "linear".into(),
            },
            "laptop",
            "API key for Linear",
        );
        assert!(link.id.starts_with("con_"));
        assert!(!mgr.get_connect_link(&link.id).unwrap().used);
        mgr.mark_connect_link_used(&link.id);
        assert!(mgr.get_connect_link(&link.id).unwrap().used);
    }

    #[test]
    fn form_urlencoded_and_authorize_url_encode_reserved_chars() {
        let encoded = form_urlencoded(&[
            ("grant_type", "authorization_code".to_owned()),
            ("redirect_uri", "https://hub.example/cb?x=1&y=2".to_owned()),
            ("scope", "read write".to_owned()),
        ]);
        assert_eq!(
            encoded,
            "grant_type=authorization_code&redirect_uri=https%3A%2F%2Fhub.example%2Fcb%3Fx%3D1%26y%3D2&scope=read+write"
        );
        let url = build_authorize_url(
            "https://auth.example/authorize?prompt=consent",
            "cid",
            "https://hub.example/cb",
            "st_1",
            "chal",
            &["read".to_owned(), "write".to_owned()],
        );
        assert!(
            url.starts_with("https://auth.example/authorize?prompt=consent&response_type=code&")
        );
        assert!(url.contains("redirect_uri=https%3A%2F%2Fhub.example%2Fcb"));
        assert!(url.contains("&scope=read+write"));
    }
}
