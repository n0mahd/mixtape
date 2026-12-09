//! The hub's router as `mixtape-hub` serves it, for tests that send requests directly.

use axum::extract::connect_info::MockConnectInfo;
use mixtape_tailscale::{Peer, Serve};
use mixtape_web::{Access, AppState, router};

/// The router admitting `login`, with every request arriving as if tailscaled (a
/// stand-in user id) made the connection. `tests/suite/peer.rs` covers real connections.
pub fn hub(state: AppState, login: &str) -> axum::Router {
    let tailscaled = 4242;
    router(
        state,
        Access::new(vec![login.to_owned()], Serve::new(tailscaled)),
    )
    .layer(MockConnectInfo(Peer::with_uid(tailscaled)))
}
