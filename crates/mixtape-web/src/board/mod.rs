//! Live Work Board on the Hub: ephemeral `<state_dir>/board/` store (never in git or
//! `~/Knowledge`), paired-machine sync & preview endpoints, owner `/board` UI, sandboxed
//! preview serving, and CLI `/api/admin/board*` parity.

pub(crate) mod api;
pub(crate) mod pages;
pub(crate) mod store;

pub(crate) use pages::{NeedsBanner, decorate_nav, needs_banner};
pub(crate) use store::HubBoardStore;

use std::collections::BTreeSet;

use mixtape_core::board::{BoardStore as _, is_valid_machine_id, sanitize_machine_slug};

use crate::AppState;
use crate::clients::Client;

/// Computes a deterministic, collision-free canonical board `machine_id` for a paired client.
///
/// Keeps the clean human-readable `sanitize_machine_slug(&client.machine)` whenever no other
/// paired client maps to the same slug (or when this client is the sole exact case-insensitive
/// match for that slug). When two paired clients would otherwise collide (for example `"my mac"`
/// vs `"my-mac"`, or two accounts on `"ubuntu"`), disambiguates colliding slugs with a short
/// prefix of `client.id`.
#[must_use]
pub(crate) fn canonical_machine_id(all_clients: &[Client], client: &Client) -> String {
    let base = sanitize_machine_slug(&client.machine);
    let colliding: Vec<&Client> = all_clients
        .iter()
        .filter(|c| sanitize_machine_slug(&c.machine) == base)
        .collect();
    if colliding.len() <= 1 {
        return base;
    }

    let exact_matches = colliding
        .iter()
        .filter(|c| c.machine.eq_ignore_ascii_case(&base))
        .count();
    if exact_matches == 1 && client.machine.eq_ignore_ascii_case(&base) {
        return base;
    }

    let candidate = suffixed_machine_slug(&base, &client.id, 6);
    let candidate_taken = all_clients
        .iter()
        .any(|c| c.id != client.id && sanitize_machine_slug(&c.machine) == candidate);
    if !candidate_taken && is_valid_machine_id(&candidate) {
        return candidate;
    }
    let full = suffixed_machine_slug(&base, &client.id, 16);
    if is_valid_machine_id(&full) {
        full
    } else {
        base
    }
}

fn suffixed_machine_slug(base: &str, client_id: &str, suffix_len: usize) -> String {
    let clean_id: String = client_id
        .chars()
        .filter(char::is_ascii_alphanumeric)
        .take(suffix_len)
        .map(|c| c.to_ascii_lowercase())
        .collect();
    if clean_id.is_empty() {
        return base.to_owned();
    }
    let max_base = 64usize.saturating_sub(1 + clean_id.len());
    let trimmed: String = base.chars().take(max_base).collect();
    let trimmed = trimmed.trim_end_matches('-');
    if trimmed.is_empty() {
        clean_id
    } else {
        format!("{trimmed}-{clean_id}")
    }
}

/// Purges ephemeral board reports, previews, pending actions, and recent results for any
/// machine that is no longer paired with this hub.
pub(crate) fn forget_unpaired(s: &AppState) {
    let (Some(w), Some(board)) = (s.writer.as_ref(), s.board.as_ref()) else {
        return;
    };
    let all_clients = w.clients.list();
    let paired: BTreeSet<String> = all_clients
        .iter()
        .map(|c| canonical_machine_id(&all_clients, c))
        .collect();
    for report in board.list_reports() {
        if !paired.contains(&report.machine_id) {
            let _ = board.remove_machine(&report.machine_id);
        }
    }
}
