//! The owner's side of proposals (`proposals`): what paired machines sent, shown on Memory
//! (notes, `#from-machines`) and on the From your machines page (every kind), the lines
//! on Home's To review, and **Bring in** and **Decline**.
//!
//! Both need a passkey session, its CSRF token and this origin (`change::authorise`), and
//! a read-only hub has neither. Bring in is an ordinary change through the one commit
//! pipeline, then the usual save-and-send answer: background sync may send a clean note,
//! skill or subagent; a hook or an edit carries `Mixtape-Change: proposal`, so it always
//! waits for a passkey tap. Nothing here pushes or signs by itself.

use std::collections::{BTreeMap, HashSet};

use axum::Form;
use axum::extract::{Path, State};
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::Scope;
use mixtape_core::proposal::{self, Kind, State as Stage};
use mixtape_core::scan::{self, Format};
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_fs::library::{Tree, TreeFile};
use serde::Deserialize;

use crate::AppState;
use crate::auth::safe_next;
use crate::change::{self, ChangeError, Owner};
use crate::import::{Plan, Write};
use crate::proposals::Stored;
use crate::views::{Notice, Risk};

/// One waiting proposal, as the owner reviews it.
#[derive(Debug, Clone)]
pub struct Row {
    pub id: String,
    /// "note", "skill", "subagent", "hook" or "edit".
    pub kind: &'static str,
    /// A note's or subagent's file, otherwise the item's name.
    pub title: String,
    /// The project a note belongs to; empty for Global.
    pub project: String,
    /// Human-readable project or scope badge shown on the summary row (e.g. `alpha` or `Global`
    /// for notes so multiple `MEMORY.md` rows are always clearly disambiguated).
    pub scope_label: String,
    pub machine: String,
    /// Where the machine found it (`~/...`).
    pub found: String,
    /// Where it goes in Knowledge.
    pub dest: String,
    /// From a markdown file's frontmatter.
    pub description: String,
    /// The main markdown file, rendered and sanitised.
    pub preview_html: String,
    /// Other text files, shown as text (askama escapes them).
    pub code: Vec<(String, String)>,
    /// Files that aren't text, by path.
    pub binary: Vec<String>,
    pub risk: Risk,
    /// Mixtape holds the same text already: Bring in only marks it done.
    pub same: bool,
    /// Mixtape holds other text at that path, which Bring in replaces.
    pub replaces: bool,
    /// Why it can't be brought in as it is; empty when it can.
    pub blocked: String,
    /// A hook or an edit: bringing it in always waits for a passkey tap.
    pub needs_tap: bool,
}

/// The proposals one page shows.
#[derive(Debug, Default)]
pub struct FromMachines {
    pub rows: Vec<Row>,
    /// Where Bring in and Decline come back to.
    pub back: String,
    /// The page lists every kind (not only notes): the From your machines page.
    pub all: bool,
}

fn split_frontmatter(text: &str) -> (&str, &str) {
    let Some(rest) = text.strip_prefix("---\n") else {
        return ("", text);
    };
    match rest.find("\n---\n") {
        Some(end) => (&rest[..end], &rest[end + 5..]),
        None => ("", text),
    }
}

fn description(frontmatter: &str) -> String {
    frontmatter
        .lines()
        .find_map(|l| l.strip_prefix("description:"))
        .map_or_else(String::new, |d| d.trim().trim_matches('"').to_owned())
}

/// What Knowledge holds now at `rel`: None when nothing.
fn held(s: &AppState, rel: &str) -> Option<Vec<u8>> {
    let at = s.sources.knowledge.join(rel);
    std::fs::symlink_metadata(&at)
        .ok()
        .filter(std::fs::Metadata::is_file)
        .and_then(|_| std::fs::read(&at).ok())
}

fn exists(s: &AppState, rel: &str) -> bool {
    std::fs::symlink_metadata(s.sources.knowledge.join(rel)).is_ok()
}

/// The Knowledge path of a one-file proposal's file.
fn file_rel(p: &proposal::NewProposal) -> String {
    let dest = proposal::destination(p);
    let file = p.files.first().map_or("", |f| f.path.as_str());
    if dest.is_empty() {
        file.to_owned()
    } else {
        format!("{dest}/{file}")
    }
}

/// Why `stored` can't be brought in as it is, if it can't.
fn blocked(s: &AppState, stored: &Stored) -> Option<String> {
    let p = &stored.proposal;
    match p.kind {
        Kind::Skill | Kind::Hook if exists(s, &proposal::destination(p)) => Some(format!(
            "Mixtape has a {} called {} already. Decline this, or rename it on {} and send it again.",
            p.kind.word(),
            p.name,
            stored.machine
        )),
        Kind::Edit => {
            let base = p.base.as_ref()?;
            let head = mixtape_git::Repo::open(&s.sources.knowledge)
                .and_then(|r| r.head())
                .map_or_else(|_| String::new(), |(commit, _)| commit);
            (head != base.as_str()).then(|| {
                format!(
                    "Mixtape changed since {} made this edit. Decline it and make it again there.",
                    stored.machine
                )
            })
        }
        _ => None,
    }
}

fn row(s: &AppState, stored: &Stored) -> Row {
    let p = &stored.proposal;
    let files = stored.files().unwrap_or_default();
    let main = match p.kind {
        Kind::Skill => Some("SKILL.md".to_owned()),
        Kind::Note | Kind::Subagent => p.files.first().map(|f| f.path.clone()),
        Kind::Hook | Kind::Edit => None,
    };
    let mut flags = Vec::new();
    let mut code = Vec::new();
    let mut binary = Vec::new();
    let mut preview_html = String::new();
    let mut desc = String::new();
    let several = files.len() > 1;
    for (path, bytes, _) in &files {
        let Ok(text) = std::str::from_utf8(bytes) else {
            binary.push(path.clone());
            continue;
        };
        flags.extend(
            scan::scan(text, Format::of(path))
                .into_iter()
                .map(|f| if several { f.in_file(path) } else { f }),
        );
        if main.as_deref() == Some(path.as_str()) {
            let (front, body) = split_frontmatter(text);
            desc = description(front);
            preview_html = crate::markdown::render(
                &Untrusted::new(Markdown(body.to_owned())),
                &HashSet::new(),
            );
        } else {
            code.push((path.clone(), text.to_owned()));
        }
    }
    let one_file = matches!(p.kind, Kind::Note | Kind::Subagent);
    let now = one_file.then(|| held(s, &file_rel(p))).flatten();
    let incoming = files.first().map(|(_, b, _)| b.as_slice());
    let same = one_file && now.is_some() && now.as_deref() == incoming;
    let goes_to = if one_file {
        file_rel(p)
    } else {
        proposal::destination(p)
    };
    let project = p
        .project
        .as_ref()
        .map_or_else(String::new, ToString::to_string);
    let scope_label = if p.kind == Kind::Note {
        if !project.is_empty() {
            project.clone()
        } else if p.found.contains(".claude/projects/") {
            crate::import::claude_project_label(&p.found, &s.sources.home)
        } else {
            "Global".to_owned()
        }
    } else {
        project.clone()
    };
    Row {
        id: stored.id.clone(),
        kind: p.kind.word(),
        title: if one_file {
            p.files
                .first()
                .map_or_else(|| p.name.clone(), |f| f.path.clone())
        } else {
            p.name.clone()
        },
        project,
        scope_label,
        machine: stored.machine.clone(),
        found: p.found.clone(),
        dest: if goes_to.is_empty() {
            "Knowledge".to_owned()
        } else {
            goes_to
        },
        description: desc,
        preview_html,
        code,
        binary,
        risk: Risk::of(&flags),
        same,
        replaces: one_file && now.is_some() && !same,
        blocked: blocked(s, stored).unwrap_or_default(),
        needs_tap: matches!(p.kind, Kind::Hook | Kind::Edit),
    }
}

/// The paired clients, and the waiting proposals of those still paired (proposals of a
/// machine removed since are dropped here, files and all).
fn waiting(s: &AppState) -> Vec<Stored> {
    let Some(w) = &s.writer else {
        return Vec::new();
    };
    let clients = w.clients.list();
    w.proposals.forget_unpaired(&clients, crate::clients::now());
    w.proposals.waiting(&clients)
}

/// Memory's From your machines: notes, those of `scope`'s project only on a project page.
pub(crate) fn for_memory(s: &AppState, scope: &Scope) -> FromMachines {
    let rows = waiting(s)
        .iter()
        .filter(|p| p.proposal.kind == Kind::Note)
        .filter(|p| {
            scope
                .project()
                .is_none_or(|slug| p.proposal.project.as_ref() == Some(slug))
        })
        .map(|p| row(s, p))
        .collect();
    let back = match scope.project() {
        Some(p) => format!("/memory?scope={p}#from-machines"),
        None => "/memory#from-machines".to_owned(),
    };
    FromMachines {
        rows,
        back,
        all: false,
    }
}

/// Every waiting proposal, notes included.
pub(crate) fn for_page(s: &AppState) -> FromMachines {
    FromMachines {
        rows: waiting(s).iter().map(|p| row(s, p)).collect(),
        back: "/proposals".to_owned(),
        all: true,
    }
}

/// Home's To review lines: per machine, its notes (to Memory) and everything else (to the
/// From your machines page).
pub(crate) fn home_notices(s: &AppState) -> Vec<Notice> {
    let mut by_machine: BTreeMap<String, (usize, BTreeMap<&'static str, usize>)> = BTreeMap::new();
    for p in waiting(s) {
        let entry = by_machine.entry(p.machine.clone()).or_default();
        if p.proposal.kind == Kind::Note {
            entry.0 += 1;
        } else {
            *entry.1.entry(p.proposal.kind.word()).or_default() += 1;
        }
    }
    let mut out = Vec::new();
    for (machine, (notes, others)) in by_machine {
        if notes > 0 {
            out.push(Notice {
                text: if notes == 1 {
                    format!("1 note from {machine} waits to come in")
                } else {
                    format!("{notes} notes from {machine} wait to come in")
                },
                href: "/memory#from-machines".to_owned(),
                action: "Review",
                category: crate::views::NoticeCategory::Incoming,
            });
        }
        let total: usize = others.values().sum();
        if total > 0 {
            let what = match (others.len(), total) {
                (1, 1) => format!("1 {}", others.keys().next().copied().unwrap_or("item")),
                (1, n) => format!("{n} {}s", others.keys().next().copied().unwrap_or("item")),
                (_, n) => format!("{n} items"),
            };
            let verb = if total == 1 { "waits" } else { "wait" };
            out.push(Notice {
                text: format!("{what} from {machine} {verb} for you"),
                href: "/proposals".to_owned(),
                action: "Review",
                category: crate::views::NoticeCategory::Incoming,
            });
        }
    }
    out
}

/// Notes currently waiting in `From your machines`, used to suppress duplicate rows in
/// `Outside Mixtape` and keep counts consistent with Home's To review.
#[derive(Debug, Default, Clone)]
pub struct PendingNotes {
    project_files: HashSet<(String, String)>,
    found_paths: HashSet<String>,
    stray_files: BTreeMap<String, HashSet<String>>,
}

impl PendingNotes {
    /// Whether an outside note for `project` (`shown_folder`/`file`) already has a waiting
    /// proposal in `From your machines`.
    #[must_use]
    pub fn contains(&self, project: &str, file: &str, shown_folder: &str) -> bool {
        self.project_files
            .contains(&(project.to_owned(), file.to_owned()))
            || self.found_paths.contains(&format!("{shown_folder}/{file}"))
    }

    /// How many distinct note files inside an unregistered `.claude/projects/<key>/memory`
    /// folder already have waiting proposals.
    #[must_use]
    pub fn stray_count(&self, key: &str) -> usize {
        self.stray_files.get(key).map_or(0, HashSet::len)
    }

    /// Records one pending note proposal (project slug if any, filename, and `found` path).
    pub fn insert(&mut self, project: Option<&str>, file: &str, found: &str) {
        if let Some(proj) = project {
            self.project_files
                .insert((proj.to_owned(), file.to_owned()));
        }
        if !found.is_empty() {
            self.found_paths.insert(found.to_owned());
            if let Some(rest) = found.split_once(".claude/projects/").map(|(_, r)| r)
                && let Some((key, tail)) = rest.split_once('/')
                && !key.is_empty()
            {
                let name = tail.rsplit('/').next().unwrap_or(file);
                if !name.is_empty() {
                    self.stray_files
                        .entry(key.to_owned())
                        .or_default()
                        .insert(name.to_owned());
                }
            }
        }
    }
}

/// Every waiting note proposal currently in `From your machines`.
pub(crate) fn pending_notes(s: &AppState) -> PendingNotes {
    let mut out = PendingNotes::default();
    for stored in waiting(s) {
        if stored.proposal.kind != Kind::Note {
            continue;
        }
        let file = stored
            .proposal
            .files
            .first()
            .map_or(stored.proposal.name.as_str(), |f| f.path.as_str());
        out.insert(
            stored
                .proposal
                .project
                .as_ref()
                .map(ToString::to_string)
                .as_deref(),
            file,
            &stored.proposal.found,
        );
    }
    out
}

/// Clients whose machines return their notes, so Home's "aren't in Mixtape yet" line
/// about them would only repeat what their proposals say.
pub(crate) fn returning(s: &AppState) -> Vec<String> {
    s.writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.proposals.returning())
}

// ---------------------------------------------------------------- Bring in, Decline

#[derive(Debug, Default, Deserialize)]
pub(crate) struct DecideForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    back: String,
}

const GONE: &str = "That proposal isn't waiting any more. Reload the page.";

fn back_to(back: &str) -> String {
    let next = safe_next(back);
    if next.starts_with("/memory") || next.starts_with("/proposals") {
        next
    } else {
        "/memory#from-machines".to_owned()
    }
}

fn with_done(next: &str, done: &str) -> String {
    let (path, fragment) = next
        .split_once('#')
        .map_or((next, String::new()), |(p, f)| (p, format!("#{f}")));
    let sep = if path.contains('?') { '&' } else { '?' };
    format!("{path}{sep}done={done}{fragment}")
}

/// The change that brings `stored` into Knowledge.
fn plan(s: &AppState, stored: &Stored) -> Result<Plan, String> {
    crate::proposals::validate(&stored.proposal)?;
    if let Some(why) = blocked(s, stored) {
        return Err(why);
    }
    let p = &stored.proposal;
    let files = stored.files()?;
    let dest = proposal::destination(p);
    let from = &stored.machine;
    let (writes, message) = match p.kind {
        Kind::Note | Kind::Subagent => {
            let (_, bytes, _) = files.into_iter().next().ok_or_else(|| GONE.to_owned())?;
            let rel = file_rel(p);
            let message = match &p.project {
                Some(project) => format!(
                    "Bring Claude Code's note {} on {project} in from {from}",
                    p.files[0].path
                ),
                None => format!("Bring {} {} in from {from}", p.kind.word(), p.name),
            };
            (vec![Write::File { rel, bytes }], message)
        }
        Kind::Skill | Kind::Hook => {
            let tree = Tree {
                files: files
                    .into_iter()
                    .map(|(path, bytes, executable)| TreeFile {
                        rel: path.into(),
                        bytes,
                        executable,
                    })
                    .collect(),
                skipped: Vec::new(),
            };
            let message = format!("Bring {} {} in from {from}", p.kind.word(), p.name);
            (
                vec![Write::Tree {
                    rel: dest,
                    tree,
                    replace: false,
                }],
                message,
            )
        }
        Kind::Edit => {
            let writes = files
                .into_iter()
                .map(|(rel, bytes, executable)| Write::FileMode {
                    rel,
                    bytes,
                    executable,
                })
                .collect();
            (writes, format!("Bring the edit {} in from {from}", p.name))
        }
    };
    // Background sync never sends a hook or an edit a machine proposed: a tap does.
    let message = if matches!(p.kind, Kind::Hook | Kind::Edit) {
        mixtape_git::with_proposal_trailer(&message)
    } else {
        message
    };
    Ok(Plan {
        kind: RepoKind::Knowledge,
        root: s.sources.knowledge.clone(),
        writes,
        message,
    })
}

/// The waiting proposals as plain records for the CLI and the MCP server: what, from
/// where, where it goes and whether it can come in. Never a file's content.
pub(crate) fn listed(s: &AppState) -> Vec<serde_json::Value> {
    waiting(s)
        .iter()
        .map(|stored| {
            let r = row(s, stored);
            serde_json::json!({
                "id": r.id,
                "kind": r.kind,
                "title": r.title,
                "project": r.project,
                "machine": r.machine,
                "goes_to": r.dest,
                "description": r.description,
                "flags": r.risk.lines(),
                "replaces": r.replaces,
                "same": r.same,
                "blocked": r.blocked,
                "needs_passkey": r.needs_tap,
            })
        })
        .collect()
}

/// Brings waiting proposal `id` into Knowledge as one commit by `actor`, then marks it
/// brought in (its files dropped).
pub(crate) async fn approve_as(
    s: &AppState,
    actor: change::Actor<'_>,
    id: &str,
) -> Result<change::Outcome, ChangeError> {
    actor.authorise(s)?;
    let w = s.writer.clone().ok_or(ChangeError::ReadOnly)?;
    let stored = w
        .proposals
        .get_waiting(id)
        .ok_or_else(|| ChangeError::Refused(GONE.to_owned()))?;
    let plan = plan(s, &stored).map_err(ChangeError::Refused)?;
    let (repos, apply) = crate::import::to_change(vec![plan]);
    let outcome = change::commit_as(s, actor, repos, apply).await?;
    if let Err(e) = w.proposals.decide(
        id,
        Stage::Approved,
        "Brought into Mixtape.",
        crate::clients::now(),
    ) {
        tracing::warn!("brought proposal {id} in but couldn't mark it: {e}");
    }
    tracing::info!(
        "brought a {} from {} into Mixtape",
        stored.proposal.kind.word(),
        stored.machine
    );
    Ok(outcome)
}

/// Marks waiting proposal `id` declined and drops its files; the machine doesn't offer that
/// content again. The caller has checked who asks.
pub(crate) fn decline_checked(s: &AppState, id: &str) -> Result<(), ChangeError> {
    let w = s.writer.clone().ok_or(ChangeError::ReadOnly)?;
    match w.proposals.decide(
        id,
        Stage::Declined,
        "Declined on the hub.",
        crate::clients::now(),
    ) {
        Ok(true) => {
            s.ui_events.bump();
            Ok(())
        }
        Ok(false) => Err(ChangeError::Refused(GONE.to_owned())),
        Err(e) => {
            tracing::warn!("couldn't decline proposal {id}: {e}");
            Err(ChangeError::Refused(
                "The hub couldn't record that. Nothing changed.".to_owned(),
            ))
        }
    }
}

/// `POST /proposals/{id}/approve`: brings it into Knowledge as one commit, marks it
/// brought in (its files dropped), then answers like any save: send it with a tap, or
/// background sync sent it.
pub(crate) async fn approve(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    Form(f): Form<DecideForm>,
) -> Response {
    let actor = change::Actor::Owner {
        headers: &headers,
        csrf: &f.csrf,
    };
    match approve_as(&s, actor, &id).await {
        Ok(outcome) => {
            let next = with_done(&back_to(&f.back), "proposal");
            change::respond(&s, &headers, &outcome, &next).await
        }
        Err(e) => e.into_response(&headers),
    }
}

/// `POST /proposals/{id}/decline`: marks it declined and drops its files. The machine
/// doesn't offer that content again.
pub(crate) async fn decline(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<DecideForm>>,
) -> Response {
    match decline_checked(&s, &id) {
        Ok(()) => Redirect::to(&with_done(&back_to(&f.back), "declined")).into_response(),
        Err(e) => e.into_response(&headers),
    }
}

change::csrf_field!(DecideForm);

#[cfg(test)]
mod tests {
    use super::*;
    use crate::distribute::tests::{LOGIN, ORIGIN, SendHub, call, git};
    use axum::body::Body;
    use axum::http::{Request, StatusCode, header};
    use base64::Engine as _;

    const B64: base64::engine::GeneralPurpose = base64::engine::general_purpose::STANDARD;

    fn note_json(key: &str, file: &str, text: &str) -> String {
        serde_json::json!({
            "key": key,
            "kind": "note",
            "name": file.trim_end_matches(".md"),
            "files": [{"path": file, "content": B64.encode(text)}],
            "found": format!("~/.claude/projects/-home-u-Projects-shop/memory/{file}"),
            "project": "shop",
        })
        .to_string()
    }

    fn api(method: &str, token: Option<&str>, body: String) -> Request<Body> {
        let mut r = Request::builder()
            .method(method)
            .uri("/api/proposals")
            .header("tailscale-user-login", LOGIN)
            .header(header::CONTENT_TYPE, "application/json");
        if let Some(t) = token {
            r = r.header(header::AUTHORIZATION, format!("Bearer {t}"));
        }
        r.body(Body::from(body)).unwrap()
    }

    fn form(hub: &SendHub, path: &str, signed_in: bool, csrf: &str) -> Request<Body> {
        let mut r = Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(header::ACCEPT, "application/json");
        if signed_in {
            r = r.header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            );
        }
        r.body(Body::from(format!(
            "csrf={csrf}&back=/memory%23from-machines"
        )))
        .unwrap()
    }

    fn hex(n: usize) -> String {
        format!("{n:032x}")
    }

    /// A hub with laptop paired; its token.
    fn hub() -> (SendHub, String) {
        let hub = SendHub::new();
        let token = hub
            .writer()
            .clients
            .pair("laptop", "me", None)
            .unwrap()
            .token;
        (hub, token)
    }

    #[tokio::test]
    async fn only_a_paired_machine_sends_and_reads_its_own_proposals() {
        let (hub, token) = hub();
        let body = note_json(&hex(1), "staging.md", "Staging resets nightly.\n");
        let (status, _) = call(&hub.app, api("POST", None, body.clone())).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
        let (status, _) = call(&hub.app, api("POST", Some(&"f".repeat(64)), body.clone())).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
        let (status, _) = call(&hub.app, api("GET", None, String::new())).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
        // The owner's session is not a machine.
        let (status, _) = call(&hub.app, hub.get("/api/proposals")).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);

        let (status, kept) = call(&hub.app, api("POST", Some(&token), body.clone())).await;
        assert_eq!(status, StatusCode::CREATED, "{kept}");
        let kept: proposal::Status = serde_json::from_str(&kept).unwrap();
        assert_eq!((kept.kind, kept.state), (Kind::Note, Stage::Waiting));
        let (status, again) = call(&hub.app, api("POST", Some(&token), body)).await;
        assert_eq!(
            status,
            StatusCode::OK,
            "the same key again is the same proposal"
        );
        assert_eq!(
            serde_json::from_str::<proposal::Status>(&again).unwrap(),
            kept
        );

        let other = hub.writer().clients.pair("box", "me", None).unwrap().token;
        let (_, list) = call(&hub.app, api("GET", Some(&other), String::new())).await;
        assert_eq!(list, "[]", "another machine sees none of laptop's");
        let (status, list) = call(&hub.app, api("GET", Some(&token), String::new())).await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(
            serde_json::from_str::<Vec<proposal::Status>>(&list).unwrap(),
            vec![kept]
        );
    }

    #[tokio::test]
    async fn a_key_an_oversized_body_and_a_full_queue_are_refused() {
        let (hub, token) = hub();
        let secret = note_json(
            &hex(1),
            "deploy.md",
            "Deploy\nOPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\n",
        );
        let (status, why) = call(&hub.app, api("POST", Some(&token), secret)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        assert!(
            why.contains("deploy.md looks like it holds a key (line 2)"),
            "{why}"
        );
        assert!(!why.contains("sk-proj"), "never repeated: {why}");
        assert!(!hub.home.join("state").join(crate::proposals::FILE).exists());

        let big = "x".repeat(proposal::MAX_BODY + 1);
        let (status, _) = call(&hub.app, api("POST", Some(&token), big)).await;
        assert_eq!(status, StatusCode::PAYLOAD_TOO_LARGE);
        let (status, _) = call(&hub.app, api("POST", Some(&token), "{".into())).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);

        for i in 0..proposal::MAX_OPEN_PER_LOGIN {
            let body = note_json(&hex(100 + i), &format!("n{i}.md"), "N\n");
            let (status, _) = call(&hub.app, api("POST", Some(&token), body)).await;
            assert_eq!(status, StatusCode::CREATED);
        }
        let body = note_json(&hex(999), "late.md", "Late\n");
        let (status, why) = call(&hub.app, api("POST", Some(&token), body)).await;
        assert_eq!(status, StatusCode::TOO_MANY_REQUESTS, "{why}");
    }

    #[tokio::test]
    async fn bring_in_commits_the_note_and_drops_what_the_hub_kept() {
        let (hub, token) = hub();
        let text = "---\nname: staging\ndescription: Staging resets nightly\n---\nDon't keep data there.\n";
        let (status, _) = call(
            &hub.app,
            api("POST", Some(&token), note_json(&hex(1), "staging.md", text)),
        )
        .await;
        assert_eq!(status, StatusCode::CREATED);
        let id = hub.writer().proposals.waiting(&hub.writer().clients.list())[0]
            .id
            .clone();

        // Memory and Home show it, with its preview.
        let (status, page) = call(&hub.app, hub.get("/memory")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("id=\"from-machines\""), "{page}");
        assert!(page.contains("Staging resets nightly"));
        assert!(page.contains(&format!("/proposals/{id}/approve")));
        let (_, home) = call(&hub.app, hub.get("/")).await;
        assert!(
            home.contains("1 note from laptop waits to come in"),
            "{home}"
        );
        let (_, all) = call(&hub.app, hub.get("/proposals")).await;
        assert!(all.contains("staging.md"));

        // Signed out, or without the session's token: refused, nothing changes.
        let path = format!("/proposals/{id}/approve");
        let before = git(&hub.knowledge, &["rev-parse", "HEAD"]);
        let (status, _) = call(&hub.app, form(&hub, &path, false, &hub.csrf)).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let (status, _) = call(&hub.app, form(&hub, &path, true, "wrong")).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let (status, _) = call(
            &hub.app,
            form(&hub, &format!("/proposals/{id}/decline"), false, &hub.csrf),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(git(&hub.knowledge, &["rev-parse", "HEAD"]), before);

        let (status, body) = call(&hub.app, form(&hub, &path, true, &hub.csrf)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let done: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert_eq!(
            done["send"], false,
            "background sync sends it, never a tap per save: {done}"
        );
        assert!(done["next"].as_str().unwrap().contains("done=proposal"));
        assert_eq!(
            git(&hub.knowledge, &["log", "-1", "--format=%s"]),
            "Bring Claude Code's note staging.md on shop in from laptop"
        );
        assert_eq!(
            git(
                &hub.knowledge,
                &["show", "HEAD:memory/projects/shop/staging.md"]
            ),
            text.trim_end()
        );
        assert!(git(&hub.knowledge, &["log", "-1", "--format=%B"]).contains("Mixtape-Change: hub"));
        let kept =
            std::fs::read_to_string(hub.home.join("state").join(crate::proposals::FILE)).unwrap();
        assert!(
            !kept.contains(&B64.encode(text)),
            "its text is gone from the hub's state"
        );
        let (_, list) = call(&hub.app, api("GET", Some(&token), String::new())).await;
        assert!(list.contains("\"approved\""), "{list}");
        let (_, page) = call(&hub.app, hub.get("/memory")).await;
        assert!(!page.contains("id=\"from-machines\""));
        let (status, _) = call(&hub.app, form(&hub, &path, true, &hub.csrf)).await;
        assert_eq!(status, StatusCode::CONFLICT, "decided once");
    }

    #[tokio::test]
    async fn decline_drops_it_and_a_hook_always_waits_for_a_tap() {
        let (hub, token) = hub();
        let text = "A note to decline.\n";
        call(
            &hub.app,
            api("POST", Some(&token), note_json(&hex(1), "no.md", text)),
        )
        .await;
        let id = hub.writer().proposals.waiting(&hub.writer().clients.list())[0]
            .id
            .clone();
        let before = git(&hub.knowledge, &["rev-parse", "HEAD"]);
        let (status, _) = call(
            &hub.app,
            form(&hub, &format!("/proposals/{id}/decline"), true, &hub.csrf),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(
            git(&hub.knowledge, &["rev-parse", "HEAD"]),
            before,
            "nothing committed"
        );
        let kept =
            std::fs::read_to_string(hub.home.join("state").join(crate::proposals::FILE)).unwrap();
        assert!(!kept.contains(&B64.encode(text)));
        let (_, list) = call(&hub.app, api("GET", Some(&token), String::new())).await;
        assert!(list.contains("\"declined\""), "{list}");
        // Sent again, it stays declined.
        let (status, again) = call(
            &hub.app,
            api("POST", Some(&token), note_json(&hex(1), "no.md", text)),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(again.contains("\"declined\""));

        let hook = serde_json::json!({
            "key": hex(2), "kind": "hook", "name": "guard",
            "files": [
                {"path": "hook.toml", "content": B64.encode("event = \"pre-tool-use\"\nrun = \"run.sh\"\n")},
                {"path": "run.sh", "content": B64.encode("#!/bin/sh\nexit 0\n"), "executable": true},
            ],
            "found": "Claude Code · PreToolUse in ~/.claude/settings.json",
        })
        .to_string();
        let (status, _) = call(&hub.app, api("POST", Some(&token), hook)).await;
        assert_eq!(status, StatusCode::CREATED);
        let id = hub.writer().proposals.waiting(&hub.writer().clients.list())[0]
            .id
            .clone();
        let (_, home) = call(&hub.app, hub.get("/")).await;
        assert!(home.contains("1 hook from laptop waits for you"), "{home}");
        let (status, body) = call(
            &hub.app,
            form(&hub, &format!("/proposals/{id}/approve"), true, &hub.csrf),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let message = git(&hub.knowledge, &["log", "-1", "--format=%B"]);
        assert!(message.contains("Mixtape-Change: proposal"), "{message}");
        assert!(!message.contains("Mixtape-Change: hub"));
        let mode = git(&hub.knowledge, &["ls-files", "-s", "hooks/guard/run.sh"]);
        assert!(mode.starts_with("100755"), "{mode}");
    }

    #[tokio::test]
    async fn a_read_only_hub_takes_no_proposals() {
        let tmp = tempfile::tempdir().unwrap();
        let sources = mixtape_fs::Sources {
            home: tmp.path().to_path_buf(),
            knowledge: tmp.path().to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let app = crate::test_router(
            crate::AppState::new(sources, "hub", Vec::new(), None),
            &[LOGIN],
        );
        let (status, _) = call(
            &app,
            api(
                "POST",
                Some(&"a".repeat(64)),
                note_json(&hex(1), "a.md", "A"),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::NOT_FOUND);
        let r = Request::post(format!("/proposals/{}/approve", hex(1)))
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .body(Body::from("csrf=x"))
            .unwrap();
        let (status, _) = call(&app, r).await;
        assert_eq!(status, StatusCode::NOT_FOUND);
        let (status, page) = call(
            &app,
            Request::get("/memory")
                .header("tailscale-user-login", LOGIN)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(!page.contains("from-machines"));
    }

    #[test]
    fn frontmatter_gives_the_description_and_leaves_the_body() {
        let (front, body) = split_frontmatter(
            "---\nname: staging\ndescription: Staging resets nightly\n---\nDon't.\n",
        );
        assert_eq!(description(front), "Staging resets nightly");
        assert_eq!(body, "Don't.\n");
        assert_eq!(split_frontmatter("No front.\n"), ("", "No front.\n"));
    }

    #[test]
    fn back_stays_on_the_review_pages() {
        assert_eq!(
            back_to("/memory?scope=shop#from-machines"),
            "/memory?scope=shop#from-machines"
        );
        assert_eq!(back_to("/proposals"), "/proposals");
        assert_eq!(back_to("//evil.test"), "/memory#from-machines");
        assert_eq!(back_to("/settings"), "/memory#from-machines");
        assert_eq!(
            with_done("/memory?scope=shop#from-machines", "proposal"),
            "/memory?scope=shop&done=proposal#from-machines"
        );
    }
}
