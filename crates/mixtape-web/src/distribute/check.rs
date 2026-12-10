//! Pre-send check and review pages (`/send/review`, `/send/review/{id}`, `/send/check`),
//! Local Mixtape's `/api/pending` endpoint, and the `/releases` redirect.

use axum::Json;
use axum::extract::{Form, Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Redirect, Response};
use serde::Serialize;

use super::send::{Built, build_pending, next_or_settings, review_href};
use crate::change::Owner;
use crate::edit::writer;
use crate::{AppError, AppState};

crate::change::csrf_form! {
    pub(crate) struct ReviewForm {
        #[serde(default)]
        next: String,
        #[serde(default)]
        back: String,
    }
}

/// Send without the page's script: builds the update and opens its check page, which
/// works as a plain page (the passkey tap itself needs JavaScript).
pub(crate) async fn review_build(
    State(s): State<AppState>,
    Owner {
        w,
        session,
        body: Form(f),
    }: Owner<Form<ReviewForm>>,
) -> Result<Response, AppError> {
    let next = next_or_settings(&f.next);
    let back = next_or_settings(&f.back);
    match build_pending(&s, &w, session, next, back.clone()).await? {
        Built::Nothing(_) => Ok(Redirect::to("/settings?flash=nothing#updates").into_response()),
        Built::Kept { id, .. } => Ok(Redirect::to(&review_href(&id)).into_response()),
    }
}

/// The check page's section numerals, in order of the sections shown.
const SECTION_NUMS: [&str; 5] = ["I", "II", "III", "IV", "V"];

/// The check page: each new or changed hook in full, read from exactly the commits the
/// update pins, with Send (the passkey tap) and Not now.
pub(crate) async fn review_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let Some(session) = w.session_id(&headers) else {
        return Ok(Redirect::to("/signin?next=/settings").into_response());
    };
    let found = w.pending.lock().ok().and_then(|mut map| {
        let p = map.get_mut(&id).filter(|p| p.usable_by(&session))?;
        p.shown = true;
        Some(p.clone())
    });
    let Some(p) = found else {
        return Ok(Redirect::to("/settings#updates").into_response());
    };
    let frame = s.frame().await?;
    let mut page = s.page_frame(&headers, "/settings", "Check before sending", &frame);
    page.totals = format!("Update {}", p.number);
    let mut page = crate::SendReviewPage {
        page,
        code: mixtape_core::release::check_code(&p.digest),
        id,
        next: p.next.clone(),
        back: p.back.clone(),
        hooks: p.review.hooks.clone(),
        mcp: p.review.mcp.clone(),
        keys: p.review.keys.clone(),
        trusted: p.review.trusted.clone(),
        builds: p.review.builds.clone(),
        others: crate::views::OthersView::of(&p.review.others),
        flagged: p
            .review
            .flagged
            .iter()
            .map(|f| crate::FlaggedFileView {
                name: f.name.clone(),
                risk: crate::views::Risk::of(&f.flags),
            })
            .collect(),
        builds_num: "",
        hooks_num: "",
        mcp_num: "",
        flagged_num: "",
    };
    let mut n = usize::from(!page.keys.is_empty() || !page.trusted.is_empty());
    if !page.builds.is_empty() {
        page.builds_num = SECTION_NUMS[n];
        n += 1;
    }
    if page.show_hooks() {
        page.hooks_num = SECTION_NUMS[n];
        n += 1;
    }
    page.mcp_num = SECTION_NUMS[n];
    if !page.mcp.is_empty() {
        n += 1;
    }
    page.flagged_num = SECTION_NUMS[n];
    crate::change::render_html(page)
}

/// The newest update waiting for the owner's tap, as Local Mixtape reads it with a
/// machine's token: its number, its exact manifest bytes and their check code. Reading it
/// gives no power: only a passkey tap in the owner's session signs it.
#[derive(Serialize)]
struct PendingView {
    number: u64,
    /// The manifest bytes, base64url without padding, exactly as they would be signed.
    manifest: String,
    code: String,
}

pub(crate) async fn api_pending(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.clients.authenticate(&headers).is_none() {
        return Ok((StatusCode::UNAUTHORIZED, "Unknown client token.\n").into_response());
    }
    let now = std::time::Instant::now();
    let newest = w.pending.lock().ok().and_then(|map| {
        map.values()
            .filter(|p| p.expires > now)
            .max_by_key(|p| p.expires)
            .cloned()
    });
    Ok(match newest {
        Some(p) => Json(PendingView {
            number: p.number,
            manifest: mixtape_signer::b64url(&p.bytes),
            code: mixtape_core::release::check_code(&p.digest),
        })
        .into_response(),
        None => StatusCode::NO_CONTENT.into_response(),
    })
}

/// Where Local Mixtape sends the owner to check an update on a machine before sending it:
/// a button that builds the update and always opens its check page.
pub(crate) async fn check_page(
    State(s): State<AppState>,
    _signed_in: crate::change::SignedIn,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let frame = s.frame().await?;
    let page = s.page_frame(&headers, "/settings", "Check on a machine", &frame);
    crate::change::render_html(crate::SendCheckPage { page })
}

/// The old Releases page lives in Settings now.
pub(crate) async fn releases_moved() -> Redirect {
    Redirect::to("/settings#updates")
}
