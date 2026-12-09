//! The Artifacts switch: `mixtape/artifacts.toml` in the knowledge repo (`enabled = true`),
//! read once per snapshot generation and changed as one commit like any other setting.
//! Off, every artifact page and public route answers 404; nothing is deleted.
//!
//! Also manages UI-configured public listener settings persisted atomically at
//! `<state_dir>/artifacts/public.json` (mode `0600`, parent dir `0700`, no symlinks) when
//! `hub.toml` does not explicitly set `artifact_bind` or `artifact_public_url`.

use std::net::{IpAddr, SocketAddr};
use std::os::unix::fs::{DirBuilderExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::sync::Arc;

use mixtape_core::artifacts::{ARTIFACTS_FILE, ArtifactsSettings, Domain, DomainName, valid_host};
use mixtape_core::catalog::edit::RepoKind;
use serde::{Deserialize, Serialize};

use super::ArtifactConfig;
use crate::AppState;
use crate::change::{self, Actor, ChangeError, Outcome, RepoChange};

const PUBLIC_SETTINGS_FILE: &str = "public.json";
const MAX_PUBLIC_SETTINGS_BYTES: u64 = 64 * 1024;

/// Reads the file; missing or unreadable means off.
fn read(s: &AppState) -> ArtifactsSettings {
    std::fs::read_to_string(s.sources.knowledge.join(ARTIFACTS_FILE))
        .ok()
        .and_then(|t| toml::from_str::<ArtifactsSettings>(&t).ok())
        .unwrap_or_default()
}

/// Whether Artifacts is on: the hub has a store and the switch says so.
pub(crate) fn enabled(s: &AppState) -> bool {
    if s.artifacts.is_none() {
        return false;
    }
    let generation = s.slices.generation();
    let mut cached = s
        .artifact_rt
        .settings
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    if let Some((g, on)) = *cached
        && g == generation
    {
        return on;
    }
    let on = read(s).enabled;
    *cached = Some((generation, on));
    on
}

/// Turns Artifacts on or off, as one commit to the knowledge repo.
pub(crate) async fn set_enabled(
    s: &AppState,
    actor: Actor<'_>,
    on: bool,
) -> Result<Outcome, ChangeError> {
    let root = s.sources.knowledge.clone();
    let message = if on {
        "Turn Artifacts on"
    } else {
        "Turn Artifacts off"
    };
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(ARTIFACTS_FILE)],
        message: message.to_owned(),
    }];
    let apply: change::Apply = Box::new(move || {
        let dir = root.join("mixtape");
        match std::fs::symlink_metadata(&dir) {
            Ok(m) if !m.is_dir() => return Err("mixtape/ isn't a folder.".to_owned()),
            Ok(_) => {}
            Err(_) => std::fs::create_dir_all(&dir).map_err(|e| e.to_string())?,
        }
        let text =
            toml::to_string(&ArtifactsSettings { enabled: on }).map_err(|e| e.to_string())?;
        mixtape_fs::atomic::write_atomic(&root.join(ARTIFACTS_FILE), text.as_bytes(), Some(0o644))
            .map_err(|e| e.to_string())
    });
    let out = change::commit_as(s, actor, repos, apply).await;
    *s.artifact_rt
        .settings
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) = None;
    out
}

// ---------------------------------------------------------------- UI public-listener settings

/// UI-managed public serving settings stored at `<state_dir>/artifacts/public.json`.
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub(crate) struct PersistedPublicConfig {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub bind: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub public_url: Option<String>,
}

/// Path to `<state_dir>/artifacts/public.json`.
#[must_use]
pub(crate) fn public_settings_path(state_dir: &Path) -> PathBuf {
    state_dir.join("artifacts").join(PUBLIC_SETTINGS_FILE)
}

/// Extracts the hub's own host (lowercased, without port) from `origin`.
pub(crate) fn host_from_origin(origin: &str) -> Option<String> {
    if let Ok(url) = mixtape_signer::Url::parse(origin)
        && let Some(h) = url.host_str()
    {
        let h = h.trim_matches(['[', ']']).trim_end_matches('.');
        if !h.is_empty() {
            return Some(h.to_ascii_lowercase());
        }
    }
    let rest = origin.split_once("://").map_or(origin, |(_, r)| r);
    let host = rest
        .split(['/', '?', '#'])
        .next()
        .unwrap_or_default()
        .split(':')
        .next()
        .unwrap_or_default()
        .trim_end_matches('.');
    (!host.is_empty()).then(|| host.to_ascii_lowercase())
}

/// Validates a UI-supplied `bind` address: must parse as `SocketAddr`, bind strictly to
/// loopback (`127.0.0.1` or `::1`), and use an unprivileged port (`>= 1024`).
///
/// Non-loopback binds and privileged ports remain `hub.toml`-only.
pub(crate) fn validate_ui_bind(raw: &str) -> Result<SocketAddr, String> {
    let trimmed = raw.trim();
    let addr: SocketAddr = trimmed.parse().map_err(|_| {
        "Enter a loopback IP:port address such as 127.0.0.1:8787 or [::1]:8787.".to_owned()
    })?;
    if !addr.ip().is_loopback() {
        return Err(
            "From the web UI, the public listener can only bind to loopback (127.0.0.1 or [::1]). Put a reverse proxy or tunnel in front of it, or set artifact_bind in hub.toml for another address."
                .to_owned(),
        );
    }
    if addr.port() < 1024 {
        return Err(
            "Choose a port of 1024 or higher (for example 127.0.0.1:8787). Privileged ports below 1024 cannot be set from the web UI."
                .to_owned(),
        );
    }
    Ok(addr)
}

/// Whether `host` collides with an existing custom domain `domain`, matching
/// [`super::domains::reserved`]: rejects an exact match or a domain under `host`,
/// while allowing a share host (e.g. `share.example.org`) to coexist with a parent
/// wildcard (`*.example.org`, since the public listener checks the share host first).
fn collides_with_domain(host: &str, domain: &DomainName) -> bool {
    let base = domain.base();
    base == host || base.ends_with(&format!(".{host}"))
}

/// Validates a UI-supplied optional `public_url` (`https://<valid-host>[:port]`).
///
/// Empty input clears the share-link address (custom domains still work without one).
/// Rejects non-HTTPS schemes, paths, queries, fragments, credentials, whitespace,
/// localhost/IP-literal hosts, the hub's own host, and collisions with custom domains.
pub(crate) fn validate_ui_public_url(
    raw: &str,
    hub_host: Option<&str>,
    domains: &[Domain],
) -> Result<Option<String>, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Ok(None);
    }
    if trimmed.chars().any(char::is_whitespace) {
        return Err("Share-link address cannot contain spaces.".to_owned());
    }
    if trimmed.contains('?') || trimmed.contains('#') {
        return Err(
            "Share-link address must be an origin only (https://share.example.org), with no query or fragment."
                .to_owned(),
        );
    }
    if trimmed.contains('@') {
        return Err("Share-link address cannot include a username or password.".to_owned());
    }
    let url = mixtape_signer::Url::parse(trimmed).map_err(|_| {
        "Enter a full HTTPS address such as https://share.example.org (or leave blank).".to_owned()
    })?;
    if url.scheme() != "https" {
        return Err(
            "Share-link address must start with https:// (for example https://share.example.org)."
                .to_owned(),
        );
    }
    if !url.username().is_empty() || url.password().is_some() {
        return Err("Share-link address cannot include a username or password.".to_owned());
    }
    if url.query().is_some() || url.fragment().is_some() {
        return Err(
            "Share-link address must be an origin only (https://share.example.org), with no query or fragment."
                .to_owned(),
        );
    }
    if url.path() != "/" {
        return Err(
            "Share-link address cannot include a path. Use only the host, such as https://share.example.org."
                .to_owned(),
        );
    }
    let Some(host_raw) = url.host_str() else {
        return Err("Share-link address must include a hostname.".to_owned());
    };
    let host = host_raw
        .trim_matches(['[', ']'])
        .trim_end_matches('.')
        .to_ascii_lowercase();
    if host.parse::<IpAddr>().is_ok()
        || host == "localhost"
        || host.ends_with(".localhost")
        || !valid_host(&host)
    {
        return Err(
            "Share-link address must use a domain name, not localhost or an IP address (for example https://share.example.org)."
                .to_owned(),
        );
    }
    if url.port() == Some(0) {
        return Err("Share-link address port must be between 1 and 65535.".to_owned());
    }
    if let Some(hub) = hub_host.filter(|h| !h.is_empty())
        && (host == hub || host.ends_with(&format!(".{hub}")))
    {
        return Err(format!(
            "Share-link address cannot use the hub's own host ({hub}). Pick a separate domain such as share.example.org."
        ));
    }
    if let Some(clash) = domains
        .iter()
        .find(|d| collides_with_domain(&host, &d.name))
    {
        return Err(format!(
            "That address conflicts with custom domain {}. Choose a different host or remove the custom domain first.",
            clash.name.display()
        ));
    }
    let normalized = match url.port() {
        Some(port) => format!("https://{host}:{port}"),
        None => format!("https://{host}"),
    };
    Ok(Some(normalized))
}

/// Loads persisted UI public-listener settings from `<state_dir>/artifacts/public.json`.
///
/// Refuses symlinks, non-regular files, and oversized files; invalid fields are dropped
/// with a warning rather than blocking hub startup.
pub(crate) fn load_public_settings(
    state_dir: &Path,
    hub_host: Option<&str>,
    domains: &[Domain],
) -> PersistedPublicConfig {
    let dir = state_dir.join("artifacts");
    match std::fs::symlink_metadata(&dir) {
        Ok(m) if m.file_type().is_symlink() || !m.is_dir() => {
            tracing::warn!(
                "ignoring {}: artifacts folder is a symlink or not a directory",
                dir.display()
            );
            return PersistedPublicConfig::default();
        }
        Ok(_) => {}
        Err(_) => return PersistedPublicConfig::default(),
    }
    let path = public_settings_path(state_dir);
    let meta = match std::fs::symlink_metadata(&path) {
        Ok(m) => m,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return PersistedPublicConfig::default();
        }
        Err(e) => {
            tracing::warn!("cannot stat {}: {e}", path.display());
            return PersistedPublicConfig::default();
        }
    };
    if meta.file_type().is_symlink() || !meta.is_file() {
        tracing::warn!(
            "ignoring {}: must be a regular file, not a symlink",
            path.display()
        );
        return PersistedPublicConfig::default();
    }
    if meta.len() > MAX_PUBLIC_SETTINGS_BYTES {
        tracing::warn!("ignoring {}: file is unexpectedly large", path.display());
        return PersistedPublicConfig::default();
    }
    let text = match std::fs::read_to_string(&path) {
        Ok(t) => t,
        Err(e) => {
            tracing::warn!("cannot read {}: {e}", path.display());
            return PersistedPublicConfig::default();
        }
    };
    let raw: PersistedPublicConfig = match serde_json::from_str(&text) {
        Ok(v) => v,
        Err(e) => {
            tracing::warn!("cannot parse {}: {e}", path.display());
            return PersistedPublicConfig::default();
        }
    };
    let bind = raw.bind.and_then(|b| match validate_ui_bind(&b) {
        Ok(addr) => Some(addr.to_string()),
        Err(e) => {
            tracing::warn!("ignoring saved artifact bind in {}: {e}", path.display());
            None
        }
    });
    let public_url =
        raw.public_url
            .and_then(|u| match validate_ui_public_url(&u, hub_host, domains) {
                Ok(valid) => valid,
                Err(e) => {
                    tracing::warn!(
                        "ignoring saved artifact public_url in {}: {e}",
                        path.display()
                    );
                    None
                }
            });
    PersistedPublicConfig { bind, public_url }
}

/// Writes `<state_dir>/artifacts/public.json` atomically (`0600`), creating the parent
/// folder (`0700`) if needed and refusing symlinks via `symlink_metadata`.
pub(crate) fn save_public_settings(
    state_dir: &Path,
    cfg: &PersistedPublicConfig,
) -> Result<(), String> {
    let dir = state_dir.join("artifacts");
    match std::fs::symlink_metadata(&dir) {
        Ok(m) if m.file_type().is_symlink() || !m.is_dir() => {
            return Err("The artifacts state folder is not a real directory.".to_owned());
        }
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            std::fs::DirBuilder::new()
                .recursive(true)
                .mode(0o700)
                .create(&dir)
                .map_err(|e| format!("Could not create the artifacts state folder: {e}"))?;
            std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700))
                .map_err(|e| format!("Could not secure the artifacts state folder: {e}"))?;
        }
        Err(e) => return Err(format!("Could not check the artifacts state folder: {e}")),
    }
    let path = public_settings_path(state_dir);
    match std::fs::symlink_metadata(&path) {
        Ok(m) if m.file_type().is_symlink() || !m.is_file() => {
            return Err(
                "public.json is a symlink or not a regular file; refusing to overwrite it."
                    .to_owned(),
            );
        }
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("Could not check public.json: {e}")),
    }
    let bytes = serde_json::to_vec_pretty(cfg)
        .map_err(|e| format!("Could not encode public listener settings: {e}"))?;
    mixtape_fs::atomic::write_atomic(&path, &bytes, Some(0o600))
        .map_err(|e| format!("Could not save public listener settings: {e}"))
}

/// What the UI public-listener form asks to do.
#[derive(Debug, Clone)]
pub(crate) enum PublicAction {
    /// Turn on or update bind / share-link settings.
    EnableOrSave { bind: String, public_url: String },
    /// Turn off the public listener.
    Disable,
}

/// Outcome of a live public-listener update.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum PublicUpdateKind {
    Enabled,
    Saved,
    Disabled,
}

struct PlannedPublicUpdate {
    prev_addr: Option<SocketAddr>,
    next_addr: Option<SocketAddr>,
    next_bind: Option<String>,
    next_public_url: Option<String>,
    kind: PublicUpdateKind,
}

fn plan_public_update(
    live: &super::LiveArtifactConfig,
    action: PublicAction,
    hub_host: Option<&str>,
    existing_domains: &[Domain],
) -> Result<PlannedPublicUpdate, String> {
    if live.bind_from_file && live.public_url_from_file {
        return Err(
            "Public listener settings are set in hub.toml. Edit hub.toml and restart the hub to change them."
                .to_owned(),
        );
    }
    let was_listening = live.config.listener();
    let prev_addr: Option<SocketAddr> = live.config.bind.as_deref().and_then(|b| b.parse().ok());
    match action {
        PublicAction::Disable => {
            if live.bind_from_file {
                return Err(
                    "The public listener address is set in hub.toml and cannot be turned off from the web UI."
                        .to_owned(),
                );
            }
            Ok(PlannedPublicUpdate {
                prev_addr,
                next_addr: None,
                next_bind: None,
                next_public_url: live.config.public_url.clone(),
                kind: PublicUpdateKind::Disabled,
            })
        }
        PublicAction::EnableOrSave { bind, public_url } => {
            let (next_addr, next_bind) = if live.bind_from_file {
                let trimmed = bind.trim();
                if !trimmed.is_empty() && live.config.bind.as_deref() != Some(trimmed) {
                    return Err(
                        "The public listener address is set in hub.toml and cannot be changed from the web UI."
                            .to_owned(),
                    );
                }
                (prev_addr, live.config.bind.clone())
            } else {
                let addr = validate_ui_bind(&bind)?;
                (Some(addr), Some(addr.to_string()))
            };

            let next_public_url = if live.public_url_from_file {
                let trimmed = public_url.trim().trim_end_matches('/');
                let current = live
                    .config
                    .public_url
                    .as_deref()
                    .map_or("", |u| u.trim_end_matches('/'));
                if !trimmed.is_empty() && trimmed != current {
                    return Err(
                        "The share-link address is set in hub.toml and cannot be changed from the web UI."
                            .to_owned(),
                    );
                }
                live.config.public_url.clone()
            } else {
                validate_ui_public_url(&public_url, hub_host, existing_domains)?
            };

            let kind = if was_listening {
                PublicUpdateKind::Saved
            } else {
                PublicUpdateKind::Enabled
            };
            Ok(PlannedPublicUpdate {
                prev_addr,
                next_addr,
                next_bind,
                next_public_url,
                kind,
            })
        }
    }
}

/// Validates and applies a UI public-listener change live, persisting to `public.json`
/// atomically and rolling back the listener if disk persistence fails.
pub(crate) async fn apply_public_settings(
    s: &AppState,
    action: PublicAction,
) -> Result<PublicUpdateKind, String> {
    let Some(w) = s.writer.as_ref() else {
        return Err("This hub is read-only.".to_owned());
    };
    let Some(st) = s.artifacts.clone() else {
        return Err("This hub has no artifact store.".to_owned());
    };
    let _guard = s.artifact_rt.public_change.lock().await;
    let live = s.artifact_rt.live_config();
    let hub_host = host_from_origin(w.origin());
    let st_domains = Arc::clone(&st);
    let existing_domains = super::blocking(move || st_domains.domains())
        .await
        .map_err(|e| format!("Could not read custom domains: {e}"))?;

    let plan = plan_public_update(&live, action, hub_host.as_deref(), &existing_domains)?;
    let listener_changed = plan.prev_addr != plan.next_addr;
    let control = s.artifact_rt.listener_control();

    // 1. Apply the live listener change FIRST so a bind error leaves the old listener running
    //    and writes nothing to disk.
    if listener_changed && let Some(ctrl) = control.as_ref() {
        ctrl.apply(s.clone(), plan.next_addr).await?;
    }

    // 2. Persist UI-managed fields atomically. If disk write fails, roll back the listener.
    let to_persist = PersistedPublicConfig {
        bind: if live.bind_from_file {
            None
        } else {
            plan.next_bind.clone()
        },
        public_url: if live.public_url_from_file {
            None
        } else {
            plan.next_public_url.clone()
        },
    };
    let state_dir = w.state_dir.clone();
    let persist_res =
        tokio::task::spawn_blocking(move || save_public_settings(&state_dir, &to_persist))
            .await
            .unwrap_or_else(|_| {
                Err("Saving public listener settings stopped unexpectedly.".to_owned())
            });

    if let Err(err) = persist_res {
        if listener_changed
            && let Some(ctrl) = control.as_ref()
            && let Err(rollback_err) = ctrl.apply(s.clone(), plan.prev_addr).await
        {
            tracing::error!(
                "failed to roll back public artifact listener to {:?} after persist error ({err}): {rollback_err}",
                plan.prev_addr
            );
            if let Err(stop_err) = ctrl.apply(s.clone(), None).await {
                tracing::error!(
                    "failed to stop newly bound public artifact listener during rollback: {stop_err}"
                );
            }
            let mut cleared = live.config.clone();
            cleared.bind = None;
            s.artifact_rt.set_config(cleared);
        }
        return Err(err);
    }

    // 3. Commit the new live config in memory.
    s.artifact_rt.set_config(ArtifactConfig {
        bind: plan.next_bind,
        public_url: plan.next_public_url,
        dns_resolver: live.config.dns_resolver,
    });
    s.ui_events.bump();

    Ok(plan.kind)
}

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_core::artifacts::{DomainStatus, DomainTarget};

    fn domain(name: &str) -> Domain {
        Domain {
            name: DomainName::parse(name).unwrap(),
            challenge: "abc".into(),
            status: DomainStatus::Active,
            target: DomainTarget::AllPublic,
            checked_at: None,
        }
    }

    #[test]
    fn ui_bind_accepts_only_loopback_unprivileged_ports() {
        assert_eq!(
            validate_ui_bind("127.0.0.1:8787").unwrap().to_string(),
            "127.0.0.1:8787"
        );
        assert_eq!(
            validate_ui_bind(" [::1]:8787 ").unwrap().to_string(),
            "[::1]:8787"
        );
        assert_eq!(
            validate_ui_bind("127.0.0.1:1024").unwrap().to_string(),
            "127.0.0.1:1024"
        );
        for bad in [
            "",
            "localhost:8787",
            "0.0.0.0:8787",
            "[::]:8787",
            "192.168.1.10:8787",
            "10.0.0.5:8787",
            "127.0.0.1:80",
            "127.0.0.1:443",
            "127.0.0.1:1023",
            "127.0.0.1:0",
            "[::1]:80",
        ] {
            assert!(validate_ui_bind(bad).is_err(), "should reject {bad:?}");
        }
    }

    #[test]
    fn ui_public_url_enforces_https_origin_and_no_collisions() {
        let domains = vec![domain("docs.example.org"), domain("*.sites.example.org")];
        assert_eq!(
            validate_ui_public_url("", Some("hub.example.org"), &domains).unwrap(),
            None
        );
        assert_eq!(
            validate_ui_public_url(
                "  https://Share.Example.org/  ",
                Some("hub.example.org"),
                &domains
            )
            .unwrap(),
            Some("https://share.example.org".to_owned())
        );
        assert_eq!(
            validate_ui_public_url(
                "https://share.example.org:8443",
                Some("hub.example.org"),
                &domains
            )
            .unwrap(),
            Some("https://share.example.org:8443".to_owned())
        );
        // A share host under a parent wildcard (`*.example.org`) is allowed, matching
        // `domains::reserved` (the public listener checks the share host before custom domains).
        let wildcard_parent = vec![domain("*.example.org")];
        assert_eq!(
            validate_ui_public_url(
                "https://share.example.org",
                Some("hub.example.org"),
                &wildcard_parent
            )
            .unwrap(),
            Some("https://share.example.org".to_owned())
        );
        for bad in [
            "http://share.example.org",
            "https://share.example.org/path",
            "https://share.example.org?a=1",
            "https://share.example.org#frag",
            "https://user:pass@share.example.org",
            "https://share.example.org extra",
            "https://localhost",
            "https://foo.localhost",
            "https://127.0.0.1",
            "https://192.168.1.5",
            "https://[::1]:8443",
            "https://hub.example.org",
            "https://sub.hub.example.org",
            "https://docs.example.org",
            "https://sites.example.org",
            "https://example.org",
            "share.example.org",
        ] {
            assert!(
                validate_ui_public_url(bad, Some("hub.example.org"), &domains).is_err(),
                "should reject {bad:?}"
            );
        }
    }

    #[test]
    fn public_json_saves_mode_0600_and_refuses_symlinks() {
        let tmp = tempfile::tempdir().unwrap();
        let cfg = PersistedPublicConfig {
            bind: Some("127.0.0.1:8787".into()),
            public_url: Some("https://share.example.org".into()),
        };
        save_public_settings(tmp.path(), &cfg).unwrap();
        let dir = tmp.path().join("artifacts");
        let file = public_settings_path(tmp.path());
        assert_eq!(
            std::fs::metadata(&dir).unwrap().permissions().mode() & 0o777,
            0o700
        );
        assert_eq!(
            std::fs::metadata(&file).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert_eq!(
            load_public_settings(tmp.path(), Some("hub.example.org"), &[]),
            cfg
        );

        // Symlink at public.json is refused on both load and save.
        std::fs::remove_file(&file).unwrap();
        let target = tmp.path().join("elsewhere.json");
        std::fs::write(&target, r#"{"bind":"127.0.0.1:9999"}"#).unwrap();
        std::os::unix::fs::symlink(&target, &file).unwrap();
        assert_eq!(
            load_public_settings(tmp.path(), Some("hub.example.org"), &[]),
            PersistedPublicConfig::default()
        );
        assert!(save_public_settings(tmp.path(), &cfg).is_err());
    }
}
