//! Bring in a server whose config holds a key, from an agent on the hub's machine: one
//! confirmed step that stores the key in the hub's keystore, adds the server to `mcp.toml`
//! as a hub or remote server naming the key, and removes the server's entry from the
//! agent's own file, keeping a copy of that file with the key taken out.
//!
//! The confirmation page (`GET /mcp/bring-in/key`) names each of those steps and holds no
//! value. Confirming (`POST`) needs the passkey session, its CSRF token and a fresh tap
//! (`bring_in_key`), and reads the agent's file again: it must hold the bytes the page was
//! made from (their SHA-256 travels with the form), checked once before anything moves and
//! again just before the agent's file is rewritten.

use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _};
use std::path::PathBuf;

use askama::Template;
use axum::Form;
use axum::extract::{Query, State};
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_core::kernel::{HarnessKind, Scope};
use mixtape_fs::bring_key::{self, Plan};
use serde::Deserialize;

use crate::change::{ChangeError, Owner, respond};
use crate::mcp::{GATEWAY_AGENTS, change_file, current, field};
use crate::views::Page;
use crate::{AppError, AppState};

/// The confirmation action for moving a key in from an agent's file.
pub(crate) const CONFIRM_BRING_IN_KEY: &str = "bring_in_key";

/// The agent and file a request names, checked against the files Mixtape reads: never a
/// path the browser chose.
fn located(agent: &str, file: &str) -> Option<(HarnessKind, &'static str)> {
    mixtape_harness::mcp::OUTSIDE_FILES
        .into_iter()
        .find(|(k, rel)| k.id() == agent && format!("~/{rel}") == file)
}

/// The agent's file as it is now; None for a link, a folder or a missing file.
fn read(s: &AppState, rel: &str) -> Option<Vec<u8>> {
    let path = s.sources.home.join(rel);
    let meta = std::fs::symlink_metadata(&path).ok()?;
    (meta.is_file() && meta.len() <= 16 * 1024 * 1024)
        .then(|| std::fs::read(&path).ok())
        .flatten()
}

/// Whether a key-held server can be moved in, for the Outside Mixtape list.
/// Returns `Ok(manual_cleanup)` where `None` means Mixtape also removes the original entry
/// and `Some(msg)` gives the manual cleanup guidance when Mixtape leaves the agent file alone.
pub(crate) fn movable(
    s: &AppState,
    kind: HarnessKind,
    file: &str,
    name: &str,
) -> Result<Option<String>, String> {
    let (kind, rel) = located(kind.id(), file).ok_or("not a file Mixtape reads")?;
    let bytes = read(s, rel).ok_or("can't be read")?;
    bring_key::plan(kind, rel, &bytes, name)
        .map(|p| p.manual_cleanup)
        .map_err(|e| e.0)
}

#[derive(Template)]
#[template(path = "mcp_bring_key.html")]
struct BringKeyPage {
    page: Page,
    agent: String,
    agent_name: &'static str,
    file: String,
    name: String,
    kind: &'static str,
    key_field: String,
    entry: String,
    removes_original: bool,
    manual_cleanup: String,
    copy_at: String,
    /// What the agent has afterwards, in words.
    after: String,
    hash: String,
    base: String,
}

#[derive(Debug, Deserialize)]
pub(crate) struct Which {
    #[serde(default)]
    agent: String,
    #[serde(default)]
    file: String,
    #[serde(default)]
    name: String,
}

/// Where the copy of the agent's old file goes: the hub's state folder, by date.
fn copy_path(s: &AppState, rel: &str) -> Option<PathBuf> {
    let w = s.writer.as_ref()?;
    let day = crate::edit::day(crate::clients::now());
    Some(w.state_dir.join("brought-in").join(day).join(rel))
}

fn after_words(kind: HarnessKind, name: &str) -> String {
    if GATEWAY_AGENTS.contains(&kind) {
        format!(
            "{} on this machine then reaches {name} through the hub's gateway, once mxtp runs.",
            kind.display_name()
        )
    } else {
        format!(
            "{} can't reach servers through the hub's gateway, so it won't have {name} afterwards.",
            kind.display_name()
        )
    }
}

/// `GET /mcp/bring-in/key`: the confirmation page.
pub(crate) async fn review(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<Which>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    if w.auth.session(&headers).is_none() {
        return Ok(Redirect::to("/signin?next=/mcp").into_response());
    }
    let Some((kind, rel)) = located(&q.agent, &q.file) else {
        return Err(AppError::NotFound);
    };
    let Some(bytes) = read(&s, rel) else {
        return Err(AppError::Bad("That agent's file can't be read.".into()));
    };
    let plan: Plan = bring_key::plan(kind, rel, &bytes, &q.name).map_err(|e| AppError::Bad(e.0))?;
    let snap = s.snapshot().await?;
    let title = format!("Import {}", q.name);
    let mut page = s.page(&headers, "/mcp", title, &snap, &Scope::Global, false);
    "MCP server".clone_into(&mut page.totals);
    let copy_at = if plan.removes_original {
        copy_path(&s, rel).map_or_else(String::new, |p| s.sources.display(&p))
    } else {
        String::new()
    };
    let entry = format!("[servers.{}]\n{}", q.name, plan.entry);
    crate::change::render_html(BringKeyPage {
        page,
        agent: kind.id().to_owned(),
        agent_name: kind.display_name(),
        file: q.file.clone(),
        name: q.name.clone(),
        kind: plan.kind,
        key_field: plan.key_field,
        entry,
        removes_original: plan.removes_original,
        manual_cleanup: plan.manual_cleanup.unwrap_or_default(),
        copy_at,
        after: after_words(kind, &q.name),
        hash: plan.file_hash,
        base: current(&s).1,
    })
}

/// Writes `bytes` to `path` (0600) in new folders (0700); never over an existing file.
fn keep_copy(path: &std::path::Path, bytes: &[u8]) -> std::io::Result<PathBuf> {
    use std::io::Write as _;
    if let Some(dir) = path.parent() {
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(dir)?;
    }
    let mut at = path.to_path_buf();
    for n in 1.. {
        match std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&at)
        {
            Ok(mut f) => {
                f.write_all(bytes)?;
                f.sync_all()?;
                return Ok(at);
            }
            Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists && n < 100 => {
                at = path.with_extension(format!("{n}"));
            }
            Err(e) => return Err(e),
        }
    }
    unreachable!()
}

/// Replaces the agent's file with `bytes`, keeping its permissions, only if it still holds
/// `was`.
fn rewrite(path: &std::path::Path, was: &[u8], bytes: &[u8]) -> Result<(), String> {
    let now = std::fs::read(path).map_err(|e| e.to_string())?;
    if now != was {
        return Err("it changed meanwhile".to_owned());
    }
    // No mode given: the new file keeps the agent's file's own permissions.
    mixtape_fs::atomic::write_atomic(path, bytes, None).map_err(|e| e.to_string())
}

/// `POST /mcp/bring-in/key`: moves the key in.
#[allow(
    clippy::too_many_lines,
    reason = "one confirmed step, each part named in order"
)]
pub(crate) async fn confirm(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let refuse = |msg: &str| ChangeError::Refused(msg.to_owned()).into_response(&headers);
    let form = &owner.body.0;
    if !owner.use_grant(&headers, field(form, "grant"), CONFIRM_BRING_IN_KEY) {
        return Ok(refuse("Confirm with your passkey to move the key."));
    }
    let (agent, file, name) = (
        field(form, "agent"),
        field(form, "file"),
        field(form, "name"),
    );
    let Some((kind, rel)) = located(agent, file) else {
        return Ok(refuse(
            "Mixtape doesn't manage that file, so nothing was changed.",
        ));
    };
    let Some(gw) = s.gateway.clone() else {
        return Err(AppError::NotFound);
    };
    let Some(was) = read(&s, rel) else {
        return Ok(refuse(
            "Could not read that config file anymore — refresh the page and try again.",
        ));
    };
    let plan = match bring_key::plan(kind, rel, &was, name) {
        Ok(p) if p.file_hash == field(form, "hash") => p,
        Ok(_) => {
            return Ok(refuse(
                "The agent's file changed since you opened this page, so nothing was moved. Reload and try again.",
            ));
        }
        Err(e) => return Ok(refuse(&e.0)),
    };
    if gw.keystore().has(name) {
        return Ok(refuse(&format!(
            "A key named {name} is already stored. Remove it under Secrets first, or rename the server in the agent."
        )));
    }
    let key = match bring_key::take_key(kind, &was, name, &plan) {
        Ok(k) => k,
        Err(e) => return Ok(refuse(&e.0)),
    };
    let edit_plan = if plan.removes_original {
        let new_file = match bring_key::without_entry(kind, &was, name) {
            Ok(b) => b,
            Err(e) => return Ok(refuse(&e.0)),
        };
        let copy = bring_key::without_key(kind, &was, &key, name);
        Some((new_file, copy))
    } else {
        None
    };
    if bring_key::holds(&plan.entry.to_string(), &key) {
        return Ok(refuse(
            "The new mcp.toml entry would hold the key, so nothing was moved. Move it by hand.",
        ));
    }
    // 1. The key goes into the keystore.
    if let Err(e) = gw.keystore().set(name, &key) {
        tracing::warn!("bring in {name}: key not stored: {e}");
        return Ok(refuse(
            "Could not save the secret in the hub keystore, so your agent config was left untouched.",
        ));
    }
    drop(key);
    // 2. The server goes into mcp.toml, naming the key.
    let entry = plan.entry.clone();
    let target = name.to_owned();
    let outcome = change_file(
        &s,
        crate::change::Actor::Owner {
            headers: &headers,
            csrf: field(form, "csrf"),
        },
        field(form, "base"),
        format!("Bring the MCP server {name} into Mixtape, its key in the hub's keystore"),
        Box::new(move |text| {
            mixtape_fs::mcp::add_gateway_server(text, &target, entry).map_err(|e| e.0)
        }),
    )
    .await;
    let outcome = match outcome {
        Ok(o) => o,
        Err(e) => {
            // Nothing else moved: the stored key goes again.
            let _ = gw.keystore().remove(name);
            return Ok(e.into_response(&headers));
        }
    };
    // 3. For editable agent configs (Pi, Antigravity, Codex): keep a redacted copy and
    // remove the entry. For read-only configs (Claude Code, OpenCode, Cursor, Gemini, …),
    // leave the file untouched; the owner cleans up manually.
    if let Some((new_file, copy)) = edit_plan {
        let path = s.sources.home.join(rel);
        let kept = copy_path(&s, rel).map(|p| keep_copy(&p, &copy));
        match kept {
            Some(Ok(_)) => {
                if let Err(why) = rewrite(&path, &was, &new_file) {
                    tracing::warn!("bring in {name}: {} not edited: {why}", file);
                    return Ok(refuse(&format!(
                        "{name} is in mcp.toml and its key is stored, but {file} changed meanwhile; remove the old entry in {} yourself.",
                        kind.display_name()
                    )));
                }
            }
            _ => {
                return Ok(refuse(&format!(
                    "{name} is in mcp.toml and its key is stored, but {file} couldn't be backed up; remove the old entry in {} yourself.",
                    kind.display_name()
                )));
            }
        }
    }
    tracing::warn!("brought in {name} from {file}; its key is in the keystore");
    Ok(respond(&s, &headers, &outcome, &format!("/mcp#server-{name}")).await)
}

#[cfg(test)]
mod tests {
    use axum::body::Body;
    use axum::http::{Request, StatusCode};

    use crate::distribute::tests::{SendHub, call, git};
    use crate::test_repo::files_with;

    // Made up; not a real credential.
    const FAKE: &str = "ghp_000000000000000000000000000000000000";

    fn post(hub: &SendHub, path: &str, body: &str) -> Request<Body> {
        hub.form(path, body)
    }

    fn grant(hub: &SendHub, action: &str) -> String {
        hub.grant(action)
    }

    fn hidden(page: &str, name: &str) -> String {
        let at = page
            .find(&format!("name=\"{name}\" value=\""))
            .unwrap_or_else(|| panic!("no {name}"));
        let rest = &page[at + name.len() + 15..];
        rest[..rest.find('"').unwrap()].to_owned()
    }

    const REVIEW: &str = "/mcp/bring-in/key?agent=pi&file=~%2F.pi%2Fagent%2Fmcp.json&name=github";

    #[tokio::test]
    async fn a_keyed_server_moves_in_one_confirmed_step_and_its_key_is_never_shown() {
        let hub = SendHub::new();
        let pi = hub.home.join(".pi/agent/mcp.json");
        std::fs::create_dir_all(pi.parent().unwrap()).unwrap();
        let file = format!(
            r#"{{"mcpServers": {{"github": {{"command": "github-mcp", "env": {{"GITHUB_TOKEN": "{FAKE}"}}}}, "notes": {{"command": "notes"}}}}}}"#
        );
        std::fs::write(&pi, &file).unwrap();

        let (_, page) = call(&hub.app, hub.get("/mcp")).await;
        assert!(
            page.contains("aria-label=\"Import github with its key\""),
            "{page}"
        );
        assert!(!page.contains(FAKE));

        let (status, review) = call(&hub.app, hub.get(REVIEW)).await;
        assert_eq!(status, StatusCode::OK, "{review}");
        for step in [
            "Store the key",
            "env GITHUB_TOKEN",
            "Save in Mixtape",
            "Preview config entry",
            "GITHUB_TOKEN = &#34;{secret:github}&#34;",
            "Remove",
            "entry from Pi's ~/.pi/agent/mcp.json",
            "Keep a copy",
            "Pi on this machine then reaches github through the hub&#39;s gateway",
        ] {
            assert!(review.contains(step), "{step}: {review}");
        }
        assert!(!review.contains(FAKE));
        let form = |grant: &str| {
            format!(
                "csrf={}&grant={grant}&agent=pi&file=~%2F.pi%2Fagent%2Fmcp.json&name=github&hash={}&base={}",
                hub.csrf,
                hidden(&review, "hash"),
                hidden(&review, "base")
            )
        };
        let gw = hub.state.gateway.as_ref().unwrap();

        // No tap: nothing moves.
        let (status, body) = call(&hub.app, post(&hub, "/mcp/bring-in/key", &form("x"))).await;
        assert_eq!(status, StatusCode::CONFLICT, "{body}");
        assert!(!gw.keystore().has("github"));
        assert_eq!(std::fs::read_to_string(&pi).unwrap(), file);

        // The file changed since the page: nothing moves.
        std::fs::write(&pi, file.replace("notes", "notes2")).unwrap();
        let g = grant(&hub, super::CONFIRM_BRING_IN_KEY);
        let (status, body) = call(&hub.app, post(&hub, "/mcp/bring-in/key", &form(&g))).await;
        assert_eq!(status, StatusCode::CONFLICT, "{body}");
        assert!(
            body.contains("changed since you opened this page"),
            "{body}"
        );
        assert!(!gw.keystore().has("github"));
        std::fs::write(&pi, &file).unwrap();

        let g = grant(&hub, super::CONFIRM_BRING_IN_KEY);
        let (status, body) = call(&hub.app, post(&hub, "/mcp/bring-in/key", &form(&g))).await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
        assert!(!body.contains(FAKE));
        assert_eq!(gw.keystore().get("github").unwrap().unwrap().expose(), FAKE);
        let toml = std::fs::read_to_string(hub.knowledge.join("mcp.toml")).unwrap();
        assert!(
            toml.contains("[servers.github]\nkind = \"hub\"\ncommand = \"github-mcp\"\nenv = { GITHUB_TOKEN = \"{secret:github}\" }"),
            "{toml}"
        );
        let now = std::fs::read_to_string(&pi).unwrap();
        assert!(!now.contains("github") && now.contains("notes"), "{now}");
        let copies = hub.writer().state_dir.join("brought-in");
        let kept = files_with(&copies, "moved to the Mixtape keystore as github");
        assert_eq!(kept.len(), 1, "one copy of the old file is kept");

        // The key is nowhere but the keystore's encrypted file: not in a page, the copy,
        // the knowledge repo or its history, or any other state file.
        assert_eq!(
            files_with(&hub.writer().state_dir, FAKE),
            Vec::<String>::new()
        );
        assert_eq!(files_with(&hub.knowledge, FAKE), Vec::<String>::new());
        assert_eq!(
            files_with(&hub.home.join(".pi"), FAKE),
            Vec::<String>::new()
        );
        let history = git(&hub.knowledge, &["log", "-p", "--all"]);
        assert!(!history.contains(FAKE));
        let (_, page) = call(&hub.app, hub.get("/mcp")).await;
        assert!(!page.contains(FAKE) && page.contains("id=\"key-github\""));
    }

    #[tokio::test]
    async fn claude_codes_own_file_is_never_edited() {
        let hub = SendHub::new();
        let claude_path = hub.home.join(".claude.json");
        let original = format!(
            r#"{{"mcpServers": {{"github": {{"command": "gh-mcp", "env": {{"GITHUB_TOKEN": "{FAKE}"}}}}}}}}"#
        );
        std::fs::write(&claude_path, &original).unwrap();
        let (_, page) = call(&hub.app, hub.get("/mcp")).await;
        assert!(
            page.contains("Mixtape never edits ~/.claude.json"),
            "{page}"
        );
        assert!(
            page.contains("aria-label=\"Import github with its key\""),
            "{page}"
        );
        assert!(!page.contains(FAKE));

        let (status, review) = call(
            &hub.app,
            hub.get("/mcp/bring-in/key?agent=claude-code&file=~%2F.claude.json&name=github"),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{review}");
        assert!(
            review.contains("Mixtape never edits ~/.claude.json"),
            "{review}"
        );
        assert!(!review.contains("Keep a copy"), "{review}");
        assert!(!review.contains(FAKE));

        let g = grant(&hub, super::CONFIRM_BRING_IN_KEY);
        let body = format!(
            "csrf={}&grant={g}&agent=claude-code&file=~%2F.claude.json&name=github&hash={}&base={}",
            hub.csrf,
            hidden(&review, "hash"),
            hidden(&review, "base")
        );
        let (status, resp) = call(&hub.app, post(&hub, "/mcp/bring-in/key", &body)).await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{resp}");
        let gw = hub.state.gateway.as_ref().unwrap();
        assert_eq!(gw.keystore().get("github").unwrap().unwrap().expose(), FAKE);
        let toml = std::fs::read_to_string(hub.knowledge.join("mcp.toml")).unwrap();
        assert!(
            toml.contains("GITHUB_TOKEN = \"{secret:github}\""),
            "{toml}"
        );
        assert!(!toml.contains(FAKE));
        // ~/.claude.json must NEVER be modified by Mixtape.
        assert_eq!(std::fs::read_to_string(&claude_path).unwrap(), original);
    }
}
