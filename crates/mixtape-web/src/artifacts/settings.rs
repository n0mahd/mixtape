//! The Artifacts switch: `mixtape/artifacts.toml` in the knowledge repo (`enabled = true`),
//! read once per snapshot generation and changed as one commit like any other setting.
//! Off, every artifact page and public route answers 404; nothing is deleted.

use std::path::PathBuf;

use mixtape_core::artifacts::{ARTIFACTS_FILE, ArtifactsSettings};
use mixtape_core::catalog::edit::RepoKind;

use crate::AppState;
use crate::change::{self, Actor, ChangeError, Outcome, RepoChange};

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
