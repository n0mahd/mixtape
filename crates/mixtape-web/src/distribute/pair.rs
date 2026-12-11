//! Owner-side machine pairing and management handlers on `/machines`.

use axum::extract::{Form, Path, State};
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Redirect, Response};

use crate::change::Owner;
use crate::edit::{CsrfForm, Writer};
use crate::install::{PAIRING_TTL, install_command};
use crate::{AppError, AppState};

/// Issues a one-time pairing code and shows the pairing card on `/machines`.
pub(crate) async fn pair_code(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { w, .. }: Owner<Form<CsrfForm>>,
) -> Result<Response, AppError> {
    let code = issue_pairing_code(&w)?;
    let pair_deep_link = crate::qr::pair_uri(w.origin(), &code);
    let pair_qr_svg = crate::qr::svg(&pair_deep_link);
    let pair_command = crate::has_builds(&s).then(|| install_command(w.origin(), &code));
    crate::machines_page(
        &s,
        &headers,
        crate::MachinesView {
            pair_command,
            pair_code: Some(code),
            pair_hub_url: Some(w.origin().to_owned()),
            pair_deep_link: Some(pair_deep_link),
            pair_qr_svg,
            ..Default::default()
        },
    )
    .await
}

pub(super) fn issue_pairing_code(w: &Writer) -> Result<String, AppError> {
    mixtape_signer::setup::issue_pairing(&w.state_dir, PAIRING_TTL)
        .map_err(|e| AppError::Bad(e.to_string()))
}

crate::change::csrf_form! {
    pub(crate) struct MachineNameForm {
        #[serde(default)]
        name: String,
        #[serde(default)]
        confirm: String,
    }
}

/// Removes a tracked machine and unpairs any clients on it.
/// Requires `confirm=1`; without it, re-renders `/machines` with that machine's
/// confirmation open so nothing is forgotten in one stray click.
pub(crate) async fn forget_machine_ui(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<MachineNameForm>>,
) -> Result<Response, AppError> {
    let name = f.name.trim();
    if !name.is_empty() && !name.eq_ignore_ascii_case(&s.hub) {
        if f.confirm != "1" {
            return crate::machines_page(
                &s,
                &headers,
                crate::MachinesView {
                    confirm_forget: Some(name.to_owned()),
                    ..Default::default()
                },
            )
            .await;
        }
        w.machines.remove(name).map_err(AppError::Bad)?;
        w.clients.remove_machine(name).map_err(AppError::Bad)?;
        crate::gateway::forget_unpaired(&s);
        crate::board::forget_unpaired(&s);
        s.ui_events.bump();
    }
    Ok(Redirect::to("/machines").into_response())
}

pub(crate) async fn unpair(
    State(s): State<AppState>,
    Path(id): Path<String>,
    Owner { w, .. }: Owner<Form<CsrfForm>>,
) -> Result<Response, AppError> {
    w.clients.remove(&id).map_err(AppError::Bad)?;
    crate::gateway::forget_unpaired(&s);
    crate::board::forget_unpaired(&s);
    s.ui_events.bump();
    Ok(Redirect::to("/machines").into_response())
}
