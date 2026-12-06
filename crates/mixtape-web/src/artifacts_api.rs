//! The artifacts API for the CLI and the MCP server (Wave 2B): bearer-token routes under
//! `/api/artifacts/…` that speak [`mixtape_core::artifacts::wire`]. Empty for now; the
//! hub merges it so the next wave adds routes here without touching the router.

use axum::Router;

use crate::AppState;

pub fn routes() -> Router<AppState> {
    Router::new()
}
