//! Proposals from paired machines (decision "Hub proposals storage and cross-machine memory return"):
//! what a machine asks the owner to bring into Mixtape. mxtp sends Claude Code's notes
//! Mixtape lacks (`mixtape-client::memory_return`), and Local Mixtape sends skills,
//! subagents and hooks found there (`mixtape-client::bring`).
//!
//! A proposal changes nothing by itself. The hub checks it with the rules both ends share
//! ([`mixtape_core::proposal::check`]) and the one key detector
//! ([`mixtape_core::catalog::secret`]), refuses it if it breaks one, and keeps it aside in
//! `<state>/proposals.json` (0600), out of git, until the signed-in owner brings it in or
//! declines it (`proposal_review`). Then its files are dropped and only the small
//! [`Status`] the machine asks about stays, for a while. A machine's token reaches only
//! its own proposals.

use std::collections::{BTreeMap, BTreeSet};
use std::path::Path;
use std::sync::Mutex;

use axum::Json;
use axum::body::Body;
use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use base64::Engine as _;
use mixtape_core::catalog::secret::secret_line;
use mixtape_core::proposal::{self, Kind, NewProposal, State as Stage, Status};
use serde::{Deserialize, Serialize};

use crate::AppState;
use crate::clients::Client;
use crate::json_store::JsonFile;

/// The file in the hub's state folder.
pub(crate) const FILE: &str = "proposals.json";
/// `client_id` prefix for agent-staged proposals (MCP `/gateway/mixtape` and OAuth `/mcp`),
/// exempt from `forget_unpaired` and bounded separately by [`proposal::MAX_OPEN_AGENT`].
pub(crate) const AGENT_CLIENT_PREFIX: &str = "agent:";
/// Decided proposals whose status is kept for machines to read, at most.
pub(crate) const KEEP_DECIDED: usize = 100;
/// How long a decided proposal's status is kept (30 days).
pub(crate) const KEEP_DECIDED_FOR: u64 = 30 * 24 * 60 * 60;
/// The file is never read past this (every waiting proposal at its largest, base64).
const MAX_FILE: u64 = (proposal::MAX_OPEN as u64) * (proposal::MAX_BODY as u64);

/// Which repository a [`Kind::Edit`] proposal targets (`Knowledge` by default).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "repo", content = "project", rename_all = "kebab-case")]
pub(crate) enum EditTarget {
    #[default]
    Knowledge,
    PublicSkills,
    Project(mixtape_core::kernel::Slug),
}

/// Optional metadata carried by an agent-staged proposal.
#[derive(Clone, Debug, Default)]
pub(crate) struct AgentStageMeta {
    pub hook_base: Option<String>,
    pub summary: Option<String>,
    pub edit_target: Option<EditTarget>,
    pub edit_base: Option<BTreeMap<String, Option<String>>>,
}

/// One proposal as the hub keeps it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Stored {
    /// The hub's own id for it (32 hex digits), used in the owner's pages.
    pub id: String,
    /// The paired client that sent it, and who that is.
    pub client_id: String,
    pub machine: String,
    pub user: String,
    /// Seconds since the Unix epoch.
    pub received_at: u64,
    pub state: Stage,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub decided_at: Option<u64>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub note: String,
    /// True when staged by an agent via MCP (`propose_hook` / `propose_edit`) rather than a paired machine sync.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub agent_proposed: bool,
    /// For a hook proposal editing an existing hook: the live hook's [`hook_files::Loaded::base`]
    /// fingerprint at submission time, so approval refuses concurrent edits cleanly.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub hook_base: Option<String>,
    /// Short human-readable rationale for a staged edit proposal (e.g. from `propose_edit`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub summary: Option<String>,
    /// Which repository a [`Kind::Edit`] proposal targets (`None` means Knowledge).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub edit_target: Option<EditTarget>,
    /// Per-file SHA-256 hex digest at staging time (`None` for a net-new file), keyed by the
    /// proposal's logical file path.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub edit_base: Option<BTreeMap<String, Option<String>>>,
    /// What the machine or agent sent. Once decided, its files are dropped.
    pub proposal: NewProposal,
}

impl Stored {
    /// Whether this proposal was staged by an agent (MCP `/gateway/mixtape` or OAuth `/mcp`)
    /// rather than a paired machine's `mxtp` client.
    pub(crate) fn is_agent(&self) -> bool {
        self.agent_proposed || self.client_id.starts_with(AGENT_CLIENT_PREFIX)
    }

    pub(crate) fn status(&self) -> Status {
        Status {
            key: self.proposal.key.clone(),
            kind: self.proposal.kind,
            name: self.proposal.name.clone(),
            state: self.state,
            at: self.decided_at.unwrap_or(self.received_at),
            note: self.note.clone(),
        }
    }

    /// Its files, decoded: path, bytes and whether it runs.
    pub(crate) fn files(&self) -> Result<Vec<(String, Vec<u8>, bool)>, String> {
        decode(&self.proposal)
    }

    /// The repository a [`Kind::Edit`] proposal targets (defaults to Knowledge).
    pub(crate) fn target_repo(&self) -> EditTarget {
        self.edit_target.clone().unwrap_or_default()
    }
}

/// SHA-256 hex digest of `bytes`.
pub(crate) fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::{Digest as _, Sha256};
    let digest = Sha256::digest(bytes);
    let mut hex = String::with_capacity(64);
    for b in digest {
        use std::fmt::Write as _;
        let _ = write!(&mut hex, "{b:02x}");
    }
    hex
}

/// SHA-256 hex digest of a regular file at `root.join(rel)`, or `None` when the file does
/// not exist yet. Refuses symlinks and non-regular files.
pub(crate) fn file_hash(root: &Path, rel: &str) -> Result<Option<String>, String> {
    let path = root.join(rel);
    match std::fs::symlink_metadata(&path) {
        Ok(meta) if meta.file_type().is_symlink() => Err(format!(
            "{rel} is a symlink and cannot be updated via a proposal."
        )),
        Ok(meta) if meta.is_file() => {
            let bytes = std::fs::read(&path).map_err(|e| format!("Couldn't read {rel}: {e}."))?;
            Ok(Some(sha256_hex(&bytes)))
        }
        Ok(_) => Err(format!("{rel} is not a regular file.")),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(format!("Couldn't inspect {rel}: {e}.")),
    }
}

/// Maps a logical [`Kind::Edit`] path onto the actual relative path inside `target`.
pub(crate) fn resolve_edit_repo_path(
    target: &EditTarget,
    logical_path: &str,
) -> Result<String, String> {
    proposal::check_path(logical_path).map_err(|e| e.to_string())?;
    match target {
        EditTarget::Knowledge => Ok(logical_path.to_owned()),
        EditTarget::PublicSkills => {
            let rest = logical_path.strip_prefix("skills/").ok_or_else(|| {
                format!("Public skill edits must be under skills/<name>/..., not {logical_path:?}.")
            })?;
            let (slug, file) = rest.split_once('/').ok_or_else(|| {
                format!("Public skill edit path {logical_path:?} must name a file inside a skill folder.")
            })?;
            mixtape_core::kernel::Slug::new(slug)
                .map_err(|_| format!("Invalid skill slug {slug:?} in {logical_path:?}."))?;
            if file.is_empty() {
                return Err(format!("Invalid file path {logical_path:?}."));
            }
            Ok(rest.to_owned())
        }
        EditTarget::Project(_) => {
            if matches!(logical_path, "AGENTS.md" | "CLAUDE.md") {
                return Ok(logical_path.to_owned());
            }
            if let Some(rest) = logical_path.strip_prefix("skills/") {
                let (slug, file) = rest.split_once('/').ok_or_else(|| {
                    format!("Project skill edit path {logical_path:?} must name a file inside a skill folder.")
                })?;
                mixtape_core::kernel::Slug::new(slug)
                    .map_err(|_| format!("Invalid skill slug {slug:?} in {logical_path:?}."))?;
                if file.is_empty() {
                    return Err(format!("Invalid file path {logical_path:?}."));
                }
                return Ok(format!(".agents/skills/{rest}"));
            }
            Err(format!(
                "Project edits may change only AGENTS.md, CLAUDE.md, or skills/<name>/..., not {logical_path:?}."
            ))
        }
    }
}

/// Checks a stored proposal (including project / public-skill `Kind::Edit` targets).
pub(crate) fn validate_stored(stored: &Stored) -> Result<(), String> {
    if stored.proposal.kind != Kind::Edit
        || matches!(stored.edit_target, None | Some(EditTarget::Knowledge))
    {
        validate(&stored.proposal)?;
        if stored.proposal.kind == Kind::Edit {
            check_edit_skill_autostart(&stored.proposal)?;
        }
        return Ok(());
    }
    let p = &stored.proposal;
    let target = stored.target_repo();
    let files = decode(p)?;
    let key_ok = p.key.len() == 32
        && p.key
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
    if !key_ok {
        return Err(proposal::Refused::Key.to_string());
    }
    if p.found.chars().count() > proposal::MAX_FOUND || p.found.chars().any(char::is_control) {
        return Err(proposal::Refused::Found.to_string());
    }
    if p.project.is_some() {
        return Err(proposal::Refused::Project.to_string());
    }
    if p.name.is_empty() || p.name.chars().count() > 120 || p.name.chars().any(char::is_control) {
        return Err(proposal::Refused::Name(p.name.clone()).to_string());
    }
    if p.files.is_empty() {
        return Err(proposal::Refused::Empty.to_string());
    }
    if p.files.len() > proposal::MAX_FILES {
        return Err(proposal::Refused::TooManyFiles.to_string());
    }
    let total_bytes: usize = files.iter().map(|(_, b, _)| b.len()).sum();
    if total_bytes > proposal::MAX_BYTES {
        return Err(proposal::Refused::TooBig.to_string());
    }
    let mut seen = BTreeSet::new();
    for (path, bytes, _) in &files {
        resolve_edit_repo_path(&target, path)?;
        if !seen.insert(path.to_lowercase()) {
            return Err(proposal::Refused::Case(path.clone()).to_string());
        }
        if let Some(rest) = path.strip_prefix("skills/")
            && let Some((_, inner)) = rest.split_once('/')
        {
            let parts: Vec<&str> = inner.split('/').collect();
            if mixtape_harness::skills::starts_by_itself(&parts) {
                return Err(format!(
                    "{path} starts by itself when an agent loads a skill; keep it out of Mixtape"
                ));
            }
        }
        if let Ok(text) = std::str::from_utf8(bytes)
            && let Some(line) = secret_line(text)
        {
            return Err(format!(
                "{path} looks like it holds a key (line {line}); take it out and send it again"
            ));
        }
    }
    Ok(())
}

fn check_edit_skill_autostart(p: &NewProposal) -> Result<(), String> {
    for f in &p.files {
        if let Some(rest) = f.path.strip_prefix("skills/")
            && let Some((_, inner)) = rest.split_once('/')
        {
            let parts: Vec<&str> = inner.split('/').collect();
            if mixtape_harness::skills::starts_by_itself(&parts) {
                return Err(format!(
                    "{} starts by itself when an agent loads a skill; keep it out of Mixtape",
                    f.path
                ));
            }
        }
    }
    Ok(())
}

/// Why a proposal wasn't kept.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum Refusal {
    /// It breaks a rule; the machine shouldn't send it again as it is.
    Rule(String),
    /// Too many are waiting; the machine can try again later.
    Full(String),
    /// The hub couldn't keep it.
    Failed(String),
}

/// The proposals the hub holds.
#[derive(Debug)]
pub struct Proposals {
    /// None on a hub without a state folder, which then keeps none.
    file: Option<JsonFile>,
    list: Mutex<Vec<Stored>>,
}

/// Decodes a proposal's files.
fn decode(p: &NewProposal) -> Result<Vec<(String, Vec<u8>, bool)>, String> {
    p.files
        .iter()
        .map(|f| {
            base64::engine::general_purpose::STANDARD
                .decode(&f.content)
                .map(|b| (f.path.clone(), b, f.executable))
                .map_err(|_| format!("{} isn't valid base64", f.path))
        })
        .collect()
}

/// Checks a proposal with the shared rules, then for keys: a file holding one is refused,
/// saying where, never what. Notes and subagents must be text.
///
/// # Errors
/// What it breaks, in words for the machine's owner.
pub(crate) fn validate(p: &NewProposal) -> Result<(), String> {
    let files = decode(p)?;
    let sizes: Vec<usize> = files.iter().map(|(_, b, _)| b.len()).collect();
    proposal::check(p, &sizes).map_err(|e| e.to_string())?;
    for (path, bytes, _) in &files {
        if p.kind == Kind::Skill {
            let parts: Vec<&str> = path.split('/').collect();
            if mixtape_harness::skills::starts_by_itself(&parts) {
                return Err(format!(
                    "{path} starts by itself when an agent loads a skill; keep it out of Mixtape"
                ));
            }
        }
        let Ok(text) = std::str::from_utf8(bytes) else {
            if matches!(p.kind, Kind::Note | Kind::Subagent | Kind::Instruction) {
                return Err(format!("{path} isn't text"));
            }
            continue;
        };
        if let Some(line) = secret_line(text) {
            return Err(format!(
                "{path} looks like it holds a key (line {line}); take it out and send it again"
            ));
        }
        if p.kind == Kind::Subagent {
            mixtape_fs::subagents::check(&p.name, text)?;
        }
    }
    Ok(())
}

impl Proposals {
    /// Opens `<state>/proposals.json`; a missing, damaged or oversized file is an empty list.
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let file = JsonFile::new(state_dir.join(FILE)).max_bytes(MAX_FILE);
        Self {
            list: Mutex::new(file.load_or_default()),
            file: Some(file),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Vec<Stored>> {
        self.list
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// Writes `list` after dropping what is no longer kept; the file goes once it holds none.
    fn save(&self, list: &mut Vec<Stored>, now: u64) -> Result<(), String> {
        prune(list, now);
        let Some(file) = &self.file else {
            return Ok(());
        };
        if list.is_empty() {
            return file.remove();
        }
        file.save(&*list)
    }

    /// Keeps a proposal `client` sent. The same key from the same client again is the one
    /// already kept (true: new).
    pub(crate) fn submit(
        &self,
        client: &Client,
        p: NewProposal,
        now: u64,
    ) -> Result<(Status, bool), Refusal> {
        let mut list = self.lock();
        if let Some(s) = list
            .iter()
            .find(|s| s.client_id == client.id && s.proposal.key == p.key)
        {
            return Ok((s.status(), false));
        }
        validate(&p).map_err(Refusal::Rule)?;
        let waiting = |s: &&Stored| s.state == Stage::Waiting;
        let mine = list
            .iter()
            .filter(waiting)
            .filter(|s| s.client_id == client.id)
            .count();
        if mine >= proposal::MAX_OPEN_PER_LOGIN {
            return Err(Refusal::Full(format!(
                "{} proposals from this login are waiting for the owner; it can send more once they decide",
                proposal::MAX_OPEN_PER_LOGIN
            )));
        }
        if list.iter().filter(waiting).count() >= proposal::MAX_OPEN {
            return Err(Refusal::Full(format!(
                "{} proposals are waiting for the owner; try again once they decide",
                proposal::MAX_OPEN
            )));
        }
        let stored = Stored {
            id: uuid::Uuid::new_v4().simple().to_string(),
            client_id: client.id.clone(),
            machine: client.machine.clone(),
            user: client.user.clone(),
            received_at: now,
            state: Stage::Waiting,
            decided_at: None,
            note: String::new(),
            agent_proposed: false,
            hook_base: None,
            summary: None,
            edit_target: None,
            edit_base: None,
            proposal: p,
        };
        let status = stored.status();
        let mut next = list.clone();
        next.push(stored);
        self.save(&mut next, now).map_err(Refusal::Failed)?;
        *list = next;
        Ok((status, true))
    }

    /// Stages an agent-submitted proposal (e.g. `propose_hook` over `/gateway/mixtape` or
    /// remote OAuth `/mcp`) outside git in `<state>/proposals.json` (mode `0600`).
    ///
    /// Carries distinct agent provenance exempt from `forget_unpaired` and enforces the
    /// bounded [`proposal::MAX_OPEN_AGENT`] open cap alongside [`proposal::MAX_OPEN`].
    /// Retrying the exact same waiting proposal key from the same caller returns the
    /// existing waiting proposal (`false`).
    pub(crate) fn submit_agent(
        &self,
        machine: &str,
        p: NewProposal,
        hook_base: Option<String>,
        now: u64,
    ) -> Result<(Stored, bool), Refusal> {
        self.submit_agent_with(
            machine,
            p,
            AgentStageMeta {
                hook_base,
                ..Default::default()
            },
            now,
        )
    }

    /// Stages an agent-submitted proposal (hook or edit) with optional target/base metadata.
    pub(crate) fn submit_agent_with(
        &self,
        machine: &str,
        p: NewProposal,
        meta: AgentStageMeta,
        now: u64,
    ) -> Result<(Stored, bool), Refusal> {
        let client_id = format!("{AGENT_CLIENT_PREFIX}{machine}");
        let mut list = self.lock();
        if let Some(s) = list.iter().find(|s| {
            s.state == Stage::Waiting
                && s.is_agent()
                && s.client_id == client_id
                && s.proposal.key == p.key
        }) {
            return Ok((s.clone(), false));
        }
        let stored = Stored {
            id: uuid::Uuid::new_v4().simple().to_string(),
            client_id,
            machine: machine.to_owned(),
            user: "agent".to_owned(),
            received_at: now,
            state: Stage::Waiting,
            decided_at: None,
            note: String::new(),
            agent_proposed: true,
            hook_base: meta.hook_base,
            summary: meta.summary,
            edit_target: meta.edit_target,
            edit_base: meta.edit_base,
            proposal: p,
        };
        validate_stored(&stored).map_err(Refusal::Rule)?;
        let waiting = |s: &&Stored| s.state == Stage::Waiting;
        let agent_open = list.iter().filter(waiting).filter(|s| s.is_agent()).count();
        if agent_open >= proposal::MAX_OPEN_AGENT {
            return Err(Refusal::Full(format!(
                "{} agent proposals are already waiting for owner review; ask the owner to approve or reject them before proposing more",
                proposal::MAX_OPEN_AGENT
            )));
        }
        if list.iter().filter(waiting).count() >= proposal::MAX_OPEN {
            return Err(Refusal::Full(format!(
                "{} proposals are waiting for the owner; try again once they decide",
                proposal::MAX_OPEN
            )));
        }
        let mut next = list.clone();
        next.push(stored.clone());
        self.save(&mut next, now).map_err(Refusal::Failed)?;
        *list = next;
        Ok((stored, true))
    }

    /// What became of `client_id`'s proposals, oldest first.
    pub(crate) fn of_client(&self, client_id: &str) -> Vec<Status> {
        self.lock()
            .iter()
            .filter(|s| s.client_id == client_id)
            .map(Stored::status)
            .collect()
    }

    /// Proposals waiting for the owner from clients still paired plus agent-staged proposals,
    /// oldest first.
    pub(crate) fn waiting(&self, paired: &[Client]) -> Vec<Stored> {
        self.lock()
            .iter()
            .filter(|s| {
                s.state == Stage::Waiting
                    && (s.is_agent() || paired.iter().any(|c| c.id == s.client_id))
            })
            .cloned()
            .collect()
    }

    /// Clients with a note on record (waiting or decided): their machines return their
    /// notes, so Home needn't say "aren't in Mixtape yet" for them too.
    pub(crate) fn returning(&self) -> Vec<String> {
        let mut ids: Vec<String> = self
            .lock()
            .iter()
            .filter(|s| s.proposal.kind == Kind::Note)
            .map(|s| s.client_id.clone())
            .collect();
        ids.sort();
        ids.dedup();
        ids
    }

    /// A waiting proposal by its id.
    pub(crate) fn get_waiting(&self, id: &str) -> Option<Stored> {
        self.lock()
            .iter()
            .find(|s| s.id == id && s.state == Stage::Waiting)
            .cloned()
    }

    /// Marks a waiting proposal brought in or declined and drops its files. False: it
    /// wasn't waiting (decided meanwhile, or gone).
    pub(crate) fn decide(
        &self,
        id: &str,
        state: Stage,
        note: &str,
        now: u64,
    ) -> Result<bool, String> {
        let mut list = self.lock();
        let mut next = list.clone();
        let Some(s) = next
            .iter_mut()
            .find(|s| s.id == id && s.state == Stage::Waiting)
        else {
            return Ok(false);
        };
        s.state = state;
        s.decided_at = Some(now);
        note.clone_into(&mut s.note);
        s.proposal.files.clear();
        self.save(&mut next, now)?;
        *list = next;
        Ok(true)
    }

    /// Drops the proposals of clients no longer paired (their machine was removed), files
    /// and all, while always retaining agent-staged proposals (bounded by
    /// [`proposal::MAX_OPEN_AGENT`]). Writes only when there were some.
    pub(crate) fn forget_unpaired(&self, paired: &[Client], now: u64) {
        let mut list = self.lock();
        if list
            .iter()
            .all(|s| s.is_agent() || paired.iter().any(|c| c.id == s.client_id))
        {
            return;
        }
        let mut next: Vec<Stored> = list
            .iter()
            .filter(|s| s.is_agent() || paired.iter().any(|c| c.id == s.client_id))
            .cloned()
            .collect();
        match self.save(&mut next, now) {
            Ok(()) => *list = next,
            Err(e) => tracing::warn!("couldn't drop unpaired machines' proposals: {e}"),
        }
    }
}

/// Keeps every waiting proposal and, of the decided ones, the newest [`KEEP_DECIDED`]
/// decided within [`KEEP_DECIDED_FOR`].
fn prune(list: &mut Vec<Stored>, now: u64) {
    let mut decided: Vec<(u64, String)> = list
        .iter()
        .filter(|s| s.state != Stage::Waiting)
        .map(|s| (s.decided_at.unwrap_or(s.received_at), s.id.clone()))
        .filter(|(at, _)| now.saturating_sub(*at) <= KEEP_DECIDED_FOR)
        .collect();
    decided.sort_by(|a, b| b.cmp(a));
    decided.truncate(KEEP_DECIDED);
    list.retain(|s| s.state == Stage::Waiting || decided.iter().any(|(_, id)| *id == s.id));
}

// ---------------------------------------------------------------- the machines' API

fn text(status: StatusCode, msg: &str) -> Response {
    (status, format!("{msg}\n")).into_response()
}

/// `POST /api/proposals`: a paired machine's token, then at most
/// [`proposal::MAX_BODY`] bytes, read before anything is parsed. 201 with its status when
/// kept, 200 when this machine sent that key before, 400 when it breaks a rule, 429 when
/// too many wait.
pub(crate) async fn api_submit(
    State(s): State<AppState>,
    headers: HeaderMap,
    body: Body,
) -> Response {
    let Some(w) = &s.writer else {
        return text(StatusCode::NOT_FOUND, "This hub is read-only.");
    };
    let Some(client) = w.clients.authenticate(&headers) else {
        return text(StatusCode::UNAUTHORIZED, "Unknown client token.");
    };
    let Ok(bytes) = axum::body::to_bytes(body, proposal::MAX_BODY).await else {
        return text(
            StatusCode::PAYLOAD_TOO_LARGE,
            "The proposal is over 2 MB, so the hub didn't read it.",
        );
    };
    let Ok(p) = serde_json::from_slice::<NewProposal>(&bytes) else {
        return text(
            StatusCode::BAD_REQUEST,
            "That isn't a proposal the hub reads.",
        );
    };
    let now = crate::clients::now();
    let writer = std::sync::Arc::clone(w);
    let who = client.clone();
    let outcome = tokio::task::spawn_blocking(move || writer.proposals.submit(&who, p, now))
        .await
        .unwrap_or_else(|_| Err(Refusal::Failed("the hub stopped keeping it".to_owned())));
    match outcome {
        Ok((status, true)) => {
            s.ui_events.bump();
            tracing::info!(
                "kept a proposal from {} ({}): {} {}",
                client.machine,
                client.user,
                status.kind.word(),
                status.name
            );
            (StatusCode::CREATED, Json(status)).into_response()
        }
        Ok((status, false)) => (StatusCode::OK, Json(status)).into_response(),
        Err(Refusal::Rule(why)) => text(StatusCode::BAD_REQUEST, &format!("Refused: {why}.")),
        Err(Refusal::Full(why)) => text(StatusCode::TOO_MANY_REQUESTS, &format!("Not now: {why}.")),
        Err(Refusal::Failed(why)) => {
            tracing::warn!("couldn't keep a proposal: {why}");
            text(
                StatusCode::INTERNAL_SERVER_ERROR,
                "The hub couldn't keep the proposal.",
            )
        }
    }
}

/// `GET /api/proposals`: what became of this machine's own proposals.
pub(crate) async fn api_list(State(s): State<AppState>, headers: HeaderMap) -> Response {
    let Some(w) = &s.writer else {
        return text(StatusCode::NOT_FOUND, "This hub is read-only.");
    };
    let Some(client) = w.clients.authenticate(&headers) else {
        return text(StatusCode::UNAUTHORIZED, "Unknown client token.");
    };
    Json(w.proposals.of_client(&client.id)).into_response()
}

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_core::proposal::File;

    pub(crate) fn note(key: &str, name: &str, text: &str) -> NewProposal {
        NewProposal {
            key: key.to_owned(),
            kind: Kind::Note,
            name: name.to_owned(),
            files: vec![File {
                path: format!("{name}.md"),
                content: base64::engine::general_purpose::STANDARD.encode(text),
                executable: false,
            }],
            base: None,
            found: format!("~/.claude/projects/-home-u-Projects-shop/memory/{name}.md"),
            project: Some(mixtape_core::kernel::Slug::new("shop").unwrap()),
        }
    }

    fn client(id: &str) -> Client {
        serde_json::from_value(serde_json::json!({
            "id": id, "machine": "laptop", "user": "u", "token_hash": "", "paired": 0,
            "last_seen": null, "report": null
        }))
        .unwrap()
    }

    fn hex(n: usize) -> String {
        format!("{n:032x}")
    }

    #[test]
    fn keys_and_unpaired_text_are_refused_without_repeating_them() {
        let secret = note(
            &hex(1),
            "deploy",
            "Deploy with\nOPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\n",
        );
        let why = validate(&secret).unwrap_err();
        assert!(
            why.contains("deploy.md looks like it holds a key (line 2)"),
            "{why}"
        );
        assert!(!why.contains("sk-proj"));
        let mut bad = note(&hex(2), "x", "a");
        bad.files[0].content = "%%%".into();
        assert!(validate(&bad).unwrap_err().contains("base64"));
        let mut binary = note(&hex(3), "bin", "");
        binary.files[0].content = base64::engine::general_purpose::STANDARD.encode([0xff, 0xfe]);
        assert_eq!(validate(&binary).unwrap_err(), "bin.md isn't text");
        let mut path = note(&hex(4), "x", "a");
        path.files[0].path = "../x.md".into();
        assert!(validate(&path).is_err());
        assert_eq!(validate(&note(&hex(5), "fine", "Plain note.\n")), Ok(()));
    }

    #[test]
    fn a_key_sent_twice_is_one_proposal_and_a_login_has_a_limit() {
        let dir = tempfile::tempdir().unwrap();
        let store = Proposals::open(dir.path());
        let laptop = client("c1");
        let (first, new) = store.submit(&laptop, note(&hex(1), "a", "A"), 10).unwrap();
        assert!(new);
        assert_eq!(first.state, Stage::Waiting);
        let (again, new) = store
            .submit(&laptop, note(&hex(1), "a", "changed"), 20)
            .unwrap();
        assert!(!new, "the same key is the same proposal");
        assert_eq!(again, first);
        // Another login may use the same key: its own proposal.
        assert!(
            store
                .submit(&client("c2"), note(&hex(1), "a", "A"), 30)
                .unwrap()
                .1
        );
        for i in 2..=proposal::MAX_OPEN_PER_LOGIN {
            store.submit(&laptop, note(&hex(i), "n", "N"), 40).unwrap();
        }
        let full = store.submit(&laptop, note(&hex(999), "n", "N"), 50);
        assert!(matches!(full, Err(Refusal::Full(_))), "{full:?}");
        assert_eq!(store.of_client("c1").len(), proposal::MAX_OPEN_PER_LOGIN);
        assert_eq!(store.of_client("c2").len(), 1);

        let file = dir.path().join(FILE);
        let mode = std::os::unix::fs::PermissionsExt::mode(
            &std::fs::metadata(&file).unwrap().permissions(),
        );
        assert_eq!(mode & 0o777, 0o600);
        // A restart reads what was kept.
        assert_eq!(
            Proposals::open(dir.path()).of_client("c1").len(),
            proposal::MAX_OPEN_PER_LOGIN
        );
    }

    #[test]
    fn deciding_drops_the_files_and_old_decisions_go() {
        let dir = tempfile::tempdir().unwrap();
        let store = Proposals::open(dir.path());
        let laptop = client("c1");
        store
            .submit(&laptop, note(&hex(1), "a", "Secret-free text\n"), 10)
            .unwrap();
        let id = store.waiting(std::slice::from_ref(&laptop))[0].id.clone();
        assert!(
            store
                .decide(&id, Stage::Declined, "Declined on the hub.", 20)
                .unwrap()
        );
        assert!(
            !store.decide(&id, Stage::Approved, "", 21).unwrap(),
            "decided once"
        );
        assert!(store.get_waiting(&id).is_none());
        let kept = std::fs::read_to_string(dir.path().join(FILE)).unwrap();
        assert!(
            !kept.contains(&base64::engine::general_purpose::STANDARD.encode("Secret-free text\n"))
        );
        let st = &store.of_client("c1")[0];
        assert_eq!((st.state, st.at), (Stage::Declined, 20));
        assert_eq!(store.returning(), vec!["c1".to_owned()]);

        // Thirty days on, the next write forgets it.
        store
            .submit(&laptop, note(&hex(2), "b", "B"), 20 + KEEP_DECIDED_FOR + 1)
            .unwrap();
        assert_eq!(store.of_client("c1").len(), 1);

        // Unpaired: everything of that client goes, and the file with it.
        store.forget_unpaired(&[], 99);
        assert!(store.of_client("c1").is_empty(), "dropped with the machine");
        assert!(!dir.path().join(FILE).exists());
    }

    #[test]
    fn prune_keeps_the_newest_decided_ones() {
        let mut list: Vec<Stored> = (0..KEEP_DECIDED + 5)
            .map(|i| Stored {
                id: hex(i),
                client_id: "c".into(),
                machine: "m".into(),
                user: "u".into(),
                received_at: 0,
                state: Stage::Approved,
                decided_at: Some(i as u64),
                note: String::new(),
                agent_proposed: false,
                hook_base: None,
                summary: None,
                edit_target: None,
                edit_base: None,
                proposal: note(&hex(i), "a", "A"),
            })
            .collect();
        list[0].state = Stage::Waiting;
        prune(&mut list, 1000);
        assert_eq!(list.len(), KEEP_DECIDED + 1, "every waiting one stays");
        assert!(list.iter().any(|s| s.id == hex(0)));
        assert!(
            !list.iter().any(|s| s.id == hex(1)),
            "the oldest decided goes"
        );
    }

    fn hook_proposal(key: &str, name: &str) -> NewProposal {
        NewProposal {
            key: key.to_owned(),
            kind: Kind::Hook,
            name: name.to_owned(),
            files: vec![
                File {
                    path: "hook.toml".to_owned(),
                    content: base64::engine::general_purpose::STANDARD.encode(
                        "description = \"Guard\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n",
                    ),
                    executable: false,
                },
                File {
                    path: "run.sh".to_owned(),
                    content: base64::engine::general_purpose::STANDARD
                        .encode("#!/bin/sh\nexit 0\n"),
                    executable: true,
                },
            ],
            base: None,
            found: "Proposed via MCP propose_hook".to_owned(),
            project: None,
        }
    }

    #[test]
    fn agent_proposals_survive_forget_unpaired_and_enforce_open_cap() {
        let dir = tempfile::tempdir().unwrap();
        let store = Proposals::open(dir.path());
        let laptop = client("c1");
        store.submit(&laptop, note(&hex(1), "a", "A"), 10).unwrap();

        let (oauth_staged, is_new) = store
            .submit_agent(
                "oauth:ChatGPT",
                hook_proposal(&hex(100), "oauth-hook"),
                None,
                15,
            )
            .unwrap();
        assert!(is_new);
        assert!(oauth_staged.is_agent());
        assert_eq!(oauth_staged.client_id, "agent:oauth:ChatGPT");

        // Exact retry from the same caller is idempotent and does not consume another slot.
        let (retry, retry_new) = store
            .submit_agent(
                "oauth:ChatGPT",
                hook_proposal(&hex(100), "oauth-hook"),
                None,
                16,
            )
            .unwrap();
        assert!(!retry_new);
        assert_eq!(retry.id, oauth_staged.id);

        // Unpairing every paired client drops machine proposals but retains agent proposals.
        store.forget_unpaired(&[], 20);
        let waiting = store.waiting(&[]);
        assert_eq!(waiting.len(), 1);
        assert_eq!(waiting[0].id, oauth_staged.id);

        // Enforce strict bounded open cap (MAX_OPEN_AGENT).
        for i in 1..proposal::MAX_OPEN_AGENT {
            store
                .submit_agent(
                    "laptop",
                    hook_proposal(&hex(200 + i), &format!("hook-{i}")),
                    None,
                    30 + i as u64,
                )
                .unwrap();
        }
        let full = store.submit_agent("laptop", hook_proposal(&hex(999), "too-many"), None, 100);
        assert!(matches!(full, Err(Refusal::Full(_))), "{full:?}");

        let file = dir.path().join(FILE);
        let mode = std::os::unix::fs::PermissionsExt::mode(
            &std::fs::metadata(&file).unwrap().permissions(),
        );
        assert_eq!(mode & 0o777, 0o600);
    }
}
