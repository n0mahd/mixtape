//! Content scanner flags ([`Risk`], [`RiskLine`]).

use std::collections::BTreeSet;

use mixtape_core::scan::Flag;

/// What the content scanner found in one item, as its row and page show it.
#[derive(Debug, Clone, Default)]
pub struct Risk {
    /// A few words for the row: "Script or HTML and 3 more".
    pub summary: String,
    /// One per flag. Each says where a secret is, never what it is.
    pub items: Vec<RiskLine>,
    /// True when this item has scanner flags the owner dismissed for its current SHA-256.
    pub dismissed: bool,
    /// Canonical item key (`crate::flag_acks`) for Dismiss / Restore forms; empty when not
    /// dismissible (e.g. proposals or pre-send review).
    pub ack_key: String,
    /// Same-origin redirect target after Dismiss / Restore on detail pages.
    pub ack_back: String,
}

/// One flag: "Line 6", "Overrides instructions", "Tells the agent …".
#[derive(Debug, Clone)]
pub struct RiskLine {
    pub place: String,
    pub label: &'static str,
    pub reason: String,
}

impl Risk {
    #[must_use]
    pub fn of(flags: &[Flag]) -> Self {
        let mut labels: Vec<&str> = Vec::new();
        for f in flags {
            if !labels.contains(&f.label) {
                labels.push(f.label);
            }
        }
        let summary = match labels.as_slice() {
            [] => String::new(),
            [one] => (*one).to_owned(),
            [first, rest @ ..] => format!("{first} and {} more", rest.len()),
        };
        Self {
            summary,
            items: flags
                .iter()
                .map(|f| RiskLine {
                    place: f.place(),
                    label: f.label,
                    reason: f.reason.clone(),
                })
                .collect(),
            dismissed: false,
            ack_key: String::new(),
            ack_back: String::new(),
        }
    }

    /// Builds a catalog item's [`Risk`], suppressing active flag display when `ack_key` is in
    /// `dismissed_flags` (current content SHA-256 matches the owner's persisted dismissal).
    #[must_use]
    pub fn for_item(
        flags: &[Flag],
        ack_key: String,
        ack_back: String,
        dismissed_flags: &BTreeSet<String>,
    ) -> Self {
        if flags.is_empty() {
            return Self::default();
        }
        if dismissed_flags.contains(&ack_key) {
            return Self {
                summary: String::new(),
                items: Vec::new(),
                dismissed: true,
                ack_key,
                ack_back,
            };
        }
        let mut r = Self::of(flags);
        r.ack_key = ack_key;
        r.ack_back = ack_back;
        r
    }

    /// One line per flag: "Line 6 · Overrides instructions: Tells the agent …".
    #[must_use]
    pub fn lines(&self) -> Vec<String> {
        self.items
            .iter()
            .map(|l| format!("{} · {}: {}", l.place, l.label, l.reason))
            .collect()
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.items.is_empty()
    }
}
