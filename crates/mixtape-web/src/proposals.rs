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

use std::path::{Path, PathBuf};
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

/// The file in the hub's state folder.
pub(crate) const FILE: &str = "proposals.json";
/// Decided proposals whose status is kept for machines to read, at most.
pub(crate) const KEEP_DECIDED: usize = 100;
/// How long a decided proposal's status is kept (30 days).
pub(crate) const KEEP_DECIDED_FOR: u64 = 30 * 24 * 60 * 60;
/// The file is never read past this (every waiting proposal at its largest, base64).
const MAX_FILE: u64 = (proposal::MAX_OPEN as u64) * (proposal::MAX_BODY as u64);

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
    /// What the machine sent. Once decided, its files are dropped.
    pub proposal: NewProposal,
}

impl Stored {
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
    path: Option<PathBuf>,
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
        let Ok(text) = std::str::from_utf8(bytes) else {
            if matches!(p.kind, Kind::Note | Kind::Subagent) {
                return Err(format!("{path} isn't text"));
            }
            continue;
        };
        if let Some(line) = secret_line(text) {
            return Err(format!(
                "{path} looks like it holds a key (line {line}); take it out and send it again"
            ));
        }
    }
    Ok(())
}

impl Proposals {
    /// Opens `<state>/proposals.json`; a missing, damaged or oversized file is an empty list.
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let path = state_dir.join(FILE);
        Self {
            list: Mutex::new(read(&path)),
            path: Some(path),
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
        let Some(path) = &self.path else {
            return Ok(());
        };
        if list.is_empty() {
            return match std::fs::remove_file(path) {
                Err(e) if e.kind() != std::io::ErrorKind::NotFound => Err(e.to_string()),
                _ => Ok(()),
            };
        }
        crate::delegation::write_private_json(path, &*list)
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
            proposal: p,
        };
        let status = stored.status();
        let mut next = list.clone();
        next.push(stored);
        self.save(&mut next, now).map_err(Refusal::Failed)?;
        *list = next;
        Ok((status, true))
    }

    /// What became of `client_id`'s proposals, oldest first.
    pub(crate) fn of_client(&self, client_id: &str) -> Vec<Status> {
        self.lock()
            .iter()
            .filter(|s| s.client_id == client_id)
            .map(Stored::status)
            .collect()
    }

    /// Proposals waiting for the owner from clients still paired, oldest first.
    pub(crate) fn waiting(&self, paired: &[Client]) -> Vec<Stored> {
        self.lock()
            .iter()
            .filter(|s| s.state == Stage::Waiting && paired.iter().any(|c| c.id == s.client_id))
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
    /// and all. Writes only when there were some.
    pub(crate) fn forget_unpaired(&self, paired: &[Client], now: u64) {
        let mut list = self.lock();
        if list
            .iter()
            .all(|s| paired.iter().any(|c| c.id == s.client_id))
        {
            return;
        }
        let mut next: Vec<Stored> = list
            .iter()
            .filter(|s| paired.iter().any(|c| c.id == s.client_id))
            .cloned()
            .collect();
        match self.save(&mut next, now) {
            Ok(()) => *list = next,
            Err(e) => tracing::warn!("couldn't drop unpaired machines' proposals: {e}"),
        }
    }
}

fn read(path: &Path) -> Vec<Stored> {
    use std::io::Read as _;
    let mut bytes = Vec::new();
    let read = std::fs::File::open(path).and_then(|f| f.take(MAX_FILE + 1).read_to_end(&mut bytes));
    if read.is_err() || bytes.len() as u64 > MAX_FILE {
        return Vec::new();
    }
    serde_json::from_slice(&bytes).unwrap_or_default()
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
}
