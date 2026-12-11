//! The hook editor's pages: New hook and Edit hook, for Global hooks
//! (`<knowledge>/hooks/<name>/`, decision 0011). Each handler checks the passkey session
//! and CSRF token, turns the form into a [`HookInput`], calls [`crate::hook_ops`] and
//! renders; the commit goes through [`crate::change::commit_change`]. **Preview** shows the
//! `hook.toml` that would be saved and the result of the secret check, and saves nothing.
//!
//! Project hooks (`<repo>/.agents/hooks`) are edited in their repo; their rows have no
//! Edit button.

use askama::Template;
use axum::extract::{Form, Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_core::catalog::HookEvent;
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_fs::hook_files::{self, Fields};

use crate::change::{
    ChangeError, Owner, SignedIn, commit_change, csrf_form, render_html_status, respond,
};
use crate::edit::wants_json;
use crate::hook_ops::{self, HookInput};
use crate::mcp::{AgentChoice, agent, field};
use crate::views::Page;
use crate::{AppError, AppState};

/// The script a new hook starts with.
const STARTER: &str = "#!/bin/sh\n# Reads the agent's event as JSON on stdin.\n# Exit 0 to allow, exit 2 to block (the message on stderr goes to the agent).\nexit 0\n";

/// One of the five events, as the form offers it.
pub(crate) struct EventChoice {
    pub id: &'static str,
    pub label: &'static str,
    pub checked: bool,
}

/// What Preview shows: the manifest as it would be saved and what the checks say.
pub(crate) struct Preview {
    /// Empty when the fields can't make a manifest (the problem says why).
    pub manifest: String,
    pub problems: Vec<String>,
}

/// One parsed hook in a multi-hook paste, with a 1-click "Load into form" button.
pub(crate) struct ImportChoice {
    pub index: usize,
    pub name: String,
    pub event_label: &'static str,
    pub matcher: String,
    pub command_preview: String,
    pub selected: bool,
    pub has_warnings: bool,
}

/// Preview banner shown right after importing a JSON / command snippet into `/hooks/new`.
pub(crate) struct ImportBanner {
    pub format: &'static str,
    pub summary: String,
    pub notes: Vec<String>,
    pub warnings: Vec<String>,
}

/// Collapsible "Import from JSON or command" panel state on `/hooks/new`.
#[derive(Default)]
pub(crate) struct ImportPanel {
    pub open: bool,
    pub snippet: String,
    pub error: String,
    pub banner: Option<ImportBanner>,
    pub choices: Vec<ImportChoice>,
}

/// The form's values, as typed or as loaded.
pub(crate) struct HookForm {
    /// Creating a hook (the name and script file are typed), not editing one.
    pub new: bool,
    pub name: String,
    pub action: String,
    pub description: String,
    pub events: Vec<EventChoice>,
    pub matcher: String,
    pub run: String,
    pub timeout: String,
    /// `all` or `only`.
    pub mode: String,
    pub agents: Vec<AgentChoice>,
    pub script: String,
    pub base: String,
    /// Whether the hook is enabled on machines (only edited on existing hooks).
    pub enabled: bool,
    /// Carried from the manifest and shown, never typed.
    pub machines: String,
    pub replaces: String,
    pub error: String,
    pub preview: Option<Preview>,
    pub import: ImportPanel,
    pub max_description: usize,
    pub max_timeout: u32,
}

#[derive(Template)]
#[template(path = "hook_form.html")]
struct HookFormPage {
    page: Page,
    f: HookForm,
    send_on_save: bool,
}

/// The event's name as a button says it.
const fn event_label(e: HookEvent) -> &'static str {
    match e {
        HookEvent::SessionStart => "Session start",
        HookEvent::UserPrompt => "User prompt",
        HookEvent::PreToolUse => "Before a tool",
        HookEvent::PostToolUse => "After a tool",
        HookEvent::Stop => "Agent stops",
    }
}

fn events(checked: Option<HookEvent>) -> Vec<EventChoice> {
    HookEvent::ALL
        .into_iter()
        .map(|e| EventChoice {
            id: e.id(),
            label: event_label(e),
            checked: Some(e) == checked,
        })
        .collect()
}

fn agents(chosen: &[HarnessKind]) -> Vec<AgentChoice> {
    hook_files::hook_harnesses()
        .into_iter()
        .map(|k| AgentChoice {
            agent: agent(k),
            checked: chosen.contains(&k),
        })
        .collect()
}

fn blank(name: &str, new: bool) -> HookForm {
    HookForm {
        new,
        name: name.to_owned(),
        action: if new {
            "/hooks/new".to_owned()
        } else {
            format!("/hooks/global/{name}/edit")
        },
        description: String::new(),
        events: events(Some(HookEvent::PreToolUse)),
        matcher: String::new(),
        run: "run.sh".to_owned(),
        timeout: String::new(),
        mode: "all".to_owned(),
        agents: agents(&[]),
        script: STARTER.to_owned(),
        base: String::new(),
        enabled: true,
        machines: String::new(),
        replaces: String::new(),
        error: String::new(),
        preview: None,
        import: ImportPanel::default(),
        max_description: hook_files::MAX_DESCRIPTION,
        max_timeout: hook_files::MAX_TIMEOUT,
    }
}

/// The form as typed, kept for showing it again after a refusal or a preview.
fn typed(form: &[(String, String)], new: bool, name: &str) -> HookForm {
    let blank = blank(name, new);
    let run = if new {
        field(form, "run").trim().to_owned()
    } else {
        blank.run.clone()
    };
    let mode = if field(form, "mode") == "only" {
        "only"
    } else {
        "all"
    };
    let enabled = if field(form, "has_enabled") == "1" {
        form.iter()
            .any(|(k, v)| k == "enabled" && matches!(v.as_str(), "1" | "on" | "true"))
    } else {
        true
    };
    HookForm {
        events: events(field(form, "event").parse::<HookEvent>().ok()),
        description: field(form, "description").to_owned(),
        matcher: field(form, "matcher").to_owned(),
        run,
        timeout: field(form, "timeout").trim().to_owned(),
        mode: mode.to_owned(),
        agents: agents(&chosen(form)),
        script: field(form, "script").to_owned(),
        base: field(form, "base").to_owned(),
        enabled,
        ..blank
    }
}

fn chosen(form: &[(String, String)]) -> Vec<HarnessKind> {
    hook_files::hook_harnesses()
        .into_iter()
        .filter(|k| {
            form.iter()
                .any(|(key, _)| key == &format!("agent-{}", k.id()))
        })
        .collect()
}

/// The form as a [`HookInput`], or why it can't be one. A matcher typed for an event that
/// has no tool is dropped: the field is hidden for those events.
fn input_of(
    form: &[(String, String)],
    run: &str,
    default_enabled: bool,
) -> Result<HookInput, String> {
    let event = field(form, "event")
        .parse::<HookEvent>()
        .map_err(|_| "Pick when the hook runs.".to_owned())?;
    let matcher = Some(field(form, "matcher").trim().to_owned())
        .filter(|m| !m.is_empty() && event.takes_matcher());
    let timeout = match field(form, "timeout").trim() {
        "" => None,
        t => Some(t.parse::<u32>().map_err(|_| {
            format!(
                "The timeout is a whole number of seconds, from 1 to {}.",
                hook_files::MAX_TIMEOUT
            )
        })?),
    };
    let harnesses = if field(form, "mode") == "only" {
        let picked = chosen(form);
        if picked.is_empty() {
            return Err("Pick at least one agent, or choose Every agent.".to_owned());
        }
        Some(picked)
    } else {
        None
    };
    let enabled = if field(form, "has_enabled") == "1" {
        form.iter()
            .any(|(k, v)| k == "enabled" && matches!(v.as_str(), "1" | "on" | "true"))
    } else {
        default_enabled
    };
    Ok(HookInput {
        fields: Fields {
            description: field(form, "description").to_owned(),
            event,
            matcher,
            run: run.to_owned(),
            timeout,
            harnesses,
            replaces: None,
            machines: None,
            enabled,
        },
        script: field(form, "script").to_owned(),
    })
}

/// What Preview shows for `input` (with the fields a saved hook carries already in it).
fn preview(input: &HookInput) -> Preview {
    let mut problems = Vec::new();
    let manifest = hook_files::manifest_text(&input.fields).unwrap_or_else(|e| {
        problems.push(e);
        String::new()
    });
    let script = hook_ops::plain_script(&input.script);
    if let Err(e) = hook_files::check_script(&script) {
        problems.push(e);
    }
    if let Err(e) = hook_ops::secret_check(&manifest, &script) {
        problems.push(e);
    }
    Preview { manifest, problems }
}

async fn show(
    s: &AppState,
    headers: &HeaderMap,
    f: HookForm,
    status: StatusCode,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let title = if f.new {
        "New hook".to_owned()
    } else {
        format!("Edit {}", f.name)
    };
    let mut page = s.page(headers, "/hooks", title, &snap, &Scope::Global, false);
    page.totals = if f.new {
        "Global".to_owned()
    } else {
        format!("hooks/{}", f.name)
    };
    let send_on_save = s.writer.is_some();
    render_html_status(
        status,
        HookFormPage {
            page,
            f,
            send_on_save,
        },
    )
}

/// GET /hooks/new
pub(crate) async fn new_form(
    State(s): State<AppState>,
    _signed_in: SignedIn,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    show(&s, &headers, blank("", true), StatusCode::OK).await
}

/// GET /hooks/{scope}/{name}/edit: Global hooks only.
pub(crate) async fn edit_form(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((scope, name)): Path<(String, String)>,
) -> Result<Response, AppError> {
    let name = global(&scope, &name)?;
    let w = crate::edit::writer(&s)?;
    if w.auth.session(&headers).is_none() {
        return Ok(Redirect::to(&crate::auth::signin_href(&format!(
            "/hooks/global/{name}/edit"
        )))
        .into_response());
    }
    let loaded = hook_files::read(&s.sources.knowledge, &name).map_err(AppError::Bad)?;
    let m = &loaded.manifest;
    let mut f = blank(name.as_str(), false);
    f.description.clone_from(&m.description);
    f.events = events(Some(m.event));
    f.matcher = m.matcher.clone().unwrap_or_default();
    f.run.clone_from(&m.run);
    f.timeout = m.timeout.map_or_default(|t| t.to_string());
    if let Some(h) = &m.harnesses {
        "only".clone_into(&mut f.mode);
        f.agents = agents(h);
    }
    f.script = if loaded.script_missing {
        STARTER.to_owned()
    } else {
        loaded.script
    };
    f.base = loaded.base;
    f.enabled = m.enabled;
    f.machines = m.machines.as_ref().map_or_default(|v| v.join(", "));
    f.replaces = m.replaces.clone().unwrap_or_default();
    show(&s, &headers, f, StatusCode::OK).await
}

fn global(scope: &str, name: &str) -> Result<Slug, AppError> {
    if scope != "global" {
        return Err(AppError::NotFound);
    }
    Slug::new(name).map_err(|_| AppError::NotFound)
}

/// A refusal: in place for the page script, or the form again with the reason.
async fn refuse(
    s: &AppState,
    headers: &HeaderMap,
    mut f: HookForm,
    msg: String,
) -> Result<Response, AppError> {
    if wants_json(headers) {
        return Ok(ChangeError::Refused(msg).into_response(headers));
    }
    f.error = msg;
    show(s, headers, f, StatusCode::CONFLICT).await
}

/// POST /hooks/new: Preview, or create the hook as one commit.
pub(crate) async fn create(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let raw_name = field(&form, "name").trim().to_owned();
    let f = typed(&form, true, &raw_name);
    let Ok(name) = Slug::new(&raw_name) else {
        let msg = "Name it with lowercase letters, digits and single hyphens, such as no-rm (at most 64).";
        return refuse(&s, &headers, f, msg.to_owned()).await;
    };
    let input = match input_of(&form, field(&form, "run").trim(), true) {
        Ok(i) => i,
        Err(msg) => return refuse(&s, &headers, f, msg).await,
    };
    if field(&form, "intent") == "preview" {
        let mut f = f;
        f.preview = Some(preview(&input));
        return show(&s, &headers, f, StatusCode::OK).await;
    }
    let (repos, apply) = match hook_ops::plan_create(&s.sources.knowledge, &name, &input) {
        Ok(p) => p,
        Err(msg) => return refuse(&s, &headers, f, msg).await,
    };
    let csrf = field(&form, "csrf");
    match commit_change(&s, &headers, csrf, repos, apply).await {
        Ok(o) => Ok(respond(&s, &headers, &o, &format!("/hooks#hook-global-{name}")).await),
        Err(ChangeError::Refused(msg)) => refuse(&s, &headers, f, msg).await,
        Err(e) => Ok(e.into_response(&headers)),
    }
}

/// POST /hooks/new/import: Parses a pasted Claude Code, Codex, Gemini CLI, Antigravity JSON
/// snippet or shell command into `/hooks/new` fields without saving anything.
pub(crate) async fn import_snippet(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let snippet = field(&form, "snippet");
    let pick = field(&form, "pick").trim().parse::<usize>().unwrap_or(0);
    let mut f = blank("", true);
    match hook_ops::parse_hook_snippet(snippet) {
        Err(err) => {
            f.import.open = true;
            // Never reflect a secret-bearing, oversized, or NUL-containing paste back in HTML.
            if err.reflect
                && !err.secret
                && snippet.len() as u64 <= hook_files::MAX_BYTES
                && !snippet.contains('\0')
            {
                f.import.snippet = snippet.to_owned();
            }
            f.import.error = err.message;
            show(&s, &headers, f, StatusCode::CONFLICT).await
        }
        Ok(hooks) => {
            let idx = pick.min(hooks.len().saturating_sub(1));
            let total = hooks.len();
            let chosen = &hooks[idx];
            f.name.clone_from(&chosen.name);
            f.description.clone_from(&chosen.description);
            f.events = events(Some(chosen.event));
            f.matcher = chosen.matcher.clone().unwrap_or_default();
            f.run.clone_from(&chosen.run);
            f.timeout = chosen.timeout.map_or_default(|t| t.to_string());
            if let Some(h) = &chosen.harnesses {
                "only".clone_into(&mut f.mode);
                f.agents = agents(h);
            } else {
                "all".clone_into(&mut f.mode);
                f.agents = agents(&[]);
            }
            f.script.clone_from(&chosen.script);

            f.import.snippet = snippet.to_owned();
            f.import.open = total > 1;
            let summary = if total > 1 {
                format!(
                    "Loaded hook {} of {total} ({}) — no secrets found. Review below and click Create.",
                    idx + 1,
                    chosen.name
                )
            } else {
                format!(
                    "Loaded {} into the form — no secrets found. Review below and click Create.",
                    chosen.name
                )
            };
            f.import.banner = Some(ImportBanner {
                format: chosen.format,
                summary,
                notes: chosen.notes.clone(),
                warnings: chosen.warnings.clone(),
            });
            if total > 1 {
                f.import.choices = hooks
                    .iter()
                    .enumerate()
                    .map(|(i, h)| ImportChoice {
                        index: i,
                        name: h.name.clone(),
                        event_label: event_label(h.event),
                        matcher: h.matcher.clone().unwrap_or_default(),
                        command_preview: h.command_preview.clone(),
                        selected: i == idx,
                        has_warnings: !h.warnings.is_empty(),
                    })
                    .collect();
            }
            show(&s, &headers, f, StatusCode::OK).await
        }
    }
}

/// POST /hooks/{scope}/{name}/edit: Preview, or save the hook as one commit. The script
/// keeps its file name; `replaces` and `machines` stay as the manifest on disk has them.
pub(crate) async fn save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((scope, name)): Path<(String, String)>,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let name = global(&scope, &name)?;
    let knowledge = &s.sources.knowledge;
    let loaded = match hook_files::read(knowledge, &name) {
        Ok(l) => l,
        Err(msg) => return Ok(ChangeError::Refused(msg).into_response(&headers)),
    };
    let mut f = typed(&form, false, name.as_str());
    f.run.clone_from(&loaded.manifest.run);
    if field(&form, "has_enabled") != "1" {
        f.enabled = loaded.manifest.enabled;
    }
    f.machines = loaded
        .manifest
        .machines
        .as_ref()
        .map_or_default(|v| v.join(", "));
    f.replaces = loaded.manifest.replaces.clone().unwrap_or_default();
    let input = match input_of(&form, &loaded.manifest.run, loaded.manifest.enabled) {
        Ok(i) => i,
        Err(msg) => return refuse(&s, &headers, f, msg).await,
    };
    if field(&form, "intent") == "preview" {
        let carried = HookInput {
            fields: Fields {
                replaces: loaded.manifest.replaces.clone(),
                machines: loaded.manifest.machines.clone(),
                ..input.fields.clone()
            },
            script: input.script.clone(),
        };
        f.preview = Some(preview(&carried));
        return show(&s, &headers, f, StatusCode::OK).await;
    }
    let base = field(&form, "base");
    let (repos, apply) = match hook_ops::plan_edit(knowledge, &name, &input, base) {
        Ok(p) => p,
        Err(msg) => return refuse(&s, &headers, f, msg).await,
    };
    let csrf = field(&form, "csrf");
    match commit_change(&s, &headers, csrf, repos, apply).await {
        Ok(o) => Ok(respond(&s, &headers, &o, &format!("/hooks#hook-global-{name}")).await),
        Err(ChangeError::Refused(msg)) => refuse(&s, &headers, f, msg).await,
        Err(e) => Ok(e.into_response(&headers)),
    }
}

csrf_form! {
    pub(crate) struct ToggleHookForm {
        on: String,
        #[serde(default)]
        back: String,
    }
}

/// POST /hooks/{scope}/{name}/enabled: pause or enable a hook in Mixtape without deleting it.
/// Supports both plain form POST redirect and JSON (`data-optimistic` + `data-send-on-save`).
pub(crate) async fn set_enabled(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((scope, name)): Path<(String, String)>,
    Owner {
        body: Form(form), ..
    }: Owner<Form<ToggleHookForm>>,
) -> Response {
    let enabled = match form.on.as_str() {
        "1" | "true" | "on" => true,
        "0" | "false" | "off" => false,
        _ => {
            return ChangeError::Refused("Choose on or off for this hook.".to_owned())
                .into_response(&headers);
        }
    };
    let (repos, apply) = match hook_ops::plan_set_enabled(&s.sources, &scope, &name, enabled) {
        Ok(p) => p,
        Err(msg) => return ChangeError::Refused(msg).into_response(&headers),
    };
    let fallback = format!("/hooks#hook-{scope}-{name}");
    let next = if form.back.is_empty() {
        fallback
    } else {
        crate::auth::safe_next(&form.back)
    };
    match commit_change(&s, &headers, &form.csrf, repos, apply).await {
        Ok(o) => respond(&s, &headers, &o, &next).await,
        Err(e) => e.into_response(&headers),
    }
}
