//! Live Work Board on the Hub: ephemeral `<state_dir>/board/` store (never in git or
//! `~/Knowledge`), paired-machine sync & preview endpoints, owner `/board` UI, sandboxed
//! preview serving, and CLI `/api/admin/board*` parity.

pub(crate) mod api;
pub(crate) mod pages;
pub(crate) mod store;

pub(crate) use pages::{NeedsBanner, decorate_nav, needs_banner};
pub(crate) use store::HubBoardStore;

use std::collections::BTreeSet;

use mixtape_core::board::{BoardStore as _, sanitize_machine_slug};

use crate::AppState;

/// Purges ephemeral board reports, previews, pending actions, and recent results for any
/// machine that is no longer paired with this hub.
pub(crate) fn forget_unpaired(s: &AppState) {
    let (Some(w), Some(board)) = (s.writer.as_ref(), s.board.as_ref()) else {
        return;
    };
    let paired: BTreeSet<String> = w
        .clients
        .list()
        .into_iter()
        .map(|c| sanitize_machine_slug(&c.machine))
        .collect();
    for report in board.list_reports() {
        if !paired.contains(&report.machine_id) {
            let _ = board.remove_machine(&report.machine_id);
        }
    }
}
