//! Page frame, navigation chrome, scope resolution, and shared choice widgets.

use mixtape_core::distribution::ProjectView;
use mixtape_core::kernel::{Scope, Slug};

use super::Snapshot;
use crate::icons;

/// The distinct spectral stripe a section wears (`documents/design.md`): the five brand
/// cassette colours for Skills, Instructions, Memory, Hooks, and MCP, followed by indigo
/// for Subagents and magenta for Cookies. Sections like Machines and Artifacts have none.
#[must_use]
pub fn stripe(section: &str) -> &'static str {
    match section {
        "/board" => "board",
        "/skills" => "skills",
        "/subagents" => "subagents",
        "/instructions" => "instructions",
        "/memory" => "memory",
        "/hooks" => "hooks",
        "/mcp" => "mcp",
        "/cookies" => "cookies",
        _ => "",
    }
}

#[derive(Debug, Clone)]
pub struct NavItem {
    /// The brand stripe this section wears (`documents/design.md`), or "" for none.
    pub stripe: &'static str,
    pub icon: &'static str,
    pub label: &'static str,
    pub href: String,
    pub active: bool,
    /// The divider before it: the first section without a stripe.
    pub sep: bool,
    /// Optional quiet amber badge count (shown only when > 0, e.g. Board Needs you).
    pub badge: usize,
}

#[derive(Debug, Clone)]
pub struct Choice {
    pub value: String,
    pub label: String,
    pub checked: bool,
    pub disabled: bool,
}

/// What every page's frame shows.
#[derive(Debug, Clone, Default)]
#[allow(clippy::struct_excessive_bools)] // independent template frame flags
pub struct Page {
    pub title: String,
    pub section: &'static str,
    pub totals: String,
    pub hub: String,
    pub nav: Vec<NavItem>,
    pub problems: usize,
    /// The scope this page shows: `global` or a project name.
    pub scope: String,
    pub scopes: Vec<Choice>,
    pub show_scope: bool,
    pub machines: Vec<Choice>,
    /// Passkey sign-in is set up on this hub.
    pub can_sign_in: bool,
    pub signed_in: bool,
    /// The session's CSRF token, for forms that change something.
    pub csrf: String,
    /// The edit page for what this page shows, if it can be edited.
    pub edit_href: Option<String>,
    /// The parent list/page for sub-pages (e.g. a memory note goes back to Memory).
    pub back_href: Option<String>,
    /// A one-line notice, such as "Saved and committed as …".
    pub flash: String,
    /// Shown once per session, such as "A passkey was added: …".
    pub notice: String,
    /// A button the notice offers, such as Send for a save that didn't reach the machines.
    pub flash_action: Option<&'static str>,
    /// After sending: what else the update changed, as one line with an expand.
    pub flash_more: Option<OthersView>,
    /// Background sync for the transport bar's sync key (Synced, Syncing…, Paused). Only
    /// a signed-in owner on a hub that can sign gets one, so a visitor can't tell whether
    /// the hub holds a live delegation.
    pub sync: Option<crate::delegation::SyncState>,
    /// Item detail page (skill, memory note, instruction, subagent, artifact): uses calm
    /// Inter heading instead of uppercase slab display type.
    pub is_detail: bool,
    /// Standalone passkey-only mode (no Tailscale).
    pub passkey_only: bool,
    /// Current hub UI state generation on safe signed-in `GET` pages, emitted on
    /// `<body data-ui-gen="...">`. Omitted on `POST`-rendered HTML and wizard/review/editor pages.
    pub ui_gen: Option<u64>,
    /// Outside hooks reported by other paired machines (populated on `/hooks` only).
    pub remote_outside_hooks: Vec<super::RemoteOutsideHookRow>,
}

/// "3 notes and 1 skill changed outside Mixtape", and what they are.
#[derive(Clone, Debug)]
pub struct OthersView {
    pub line: String,
    pub names: Vec<String>,
}

impl OthersView {
    pub(crate) fn of(others: &crate::review::Others) -> Option<Self> {
        Some(Self {
            line: others.line()?,
            names: others.names(),
        })
    }
}

/// The scope a list page shows: Global, a specific registered project, or All (Global
/// plus every registered project, on Skills and Instructions when projects exist).
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ViewScope {
    All,
    Global,
    Project(Slug),
}

impl ViewScope {
    /// Query value for URLs and `<select>` options: `"all"`, `"global"`, or a project slug.
    #[must_use]
    pub fn key(&self) -> String {
        match self {
            Self::All => "all".to_owned(),
            Self::Global => "global".to_owned(),
            Self::Project(p) => p.to_string(),
        }
    }

    #[must_use]
    pub fn project(&self) -> Option<&Slug> {
        match self {
            Self::Project(p) => Some(p),
            Self::All | Self::Global => None,
        }
    }

    #[must_use]
    pub const fn is_all(&self) -> bool {
        matches!(self, Self::All)
    }

    #[must_use]
    pub fn as_scope(&self) -> Scope {
        match self {
            Self::Project(p) => Scope::Project(p.clone()),
            Self::All | Self::Global => Scope::Global,
        }
    }
}

impl From<&Scope> for ViewScope {
    fn from(scope: &Scope) -> Self {
        match scope {
            Scope::Global => Self::Global,
            Scope::Project(p) => Self::Project(p.clone()),
        }
    }
}

/// The scope a request asked for, if it names a known project; otherwise global.
#[must_use]
pub fn resolve_scope(snap: &Snapshot, asked: &str) -> Scope {
    snap.projects
        .iter()
        .find(|p| p.project.as_str() == asked)
        .map_or(Scope::Global, |p| Scope::Project(p.project.clone()))
}

/// Like [`resolve_scope`], plus `"all"` when registered projects exist.
#[must_use]
pub fn resolve_view_scope(snap: &Snapshot, asked: &str) -> ViewScope {
    if asked == "all" && !snap.projects.is_empty() {
        return ViewScope::All;
    }
    ViewScope::from(&resolve_scope(snap, asked))
}

impl Page {
    /// `section` is the nav path; `scoped` pages carry the scope in links and show the picker.
    #[must_use]
    #[allow(clippy::too_many_arguments)]
    #[allow(clippy::too_many_lines)] // one struct literal, field by field
    pub fn new(
        section: &'static str,
        title: impl Into<String>,
        hub: &str,
        others: &[String],
        clients: &[crate::clients::Client],
        (projects, problems): (&[ProjectView], usize),
        scope: &Scope,
        scoped: bool,
    ) -> Self {
        Self::new_scoped(
            section,
            title,
            hub,
            others,
            clients,
            (projects, problems),
            &ViewScope::from(scope),
            scoped,
        )
    }

    /// [`Page::new`] with a [`ViewScope`] (supporting `"all"` on Skills and Instructions
    /// when registered projects exist).
    #[must_use]
    #[allow(clippy::too_many_arguments)]
    #[allow(clippy::too_many_lines)] // one struct literal, field by field
    pub fn new_scoped(
        section: &'static str,
        title: impl Into<String>,
        hub: &str,
        others: &[String],
        clients: &[crate::clients::Client],
        (projects, problems): (&[ProjectView], usize),
        scope: &ViewScope,
        scoped: bool,
    ) -> Self {
        let supports_all = |path: &str| matches!(path, "/skills" | "/instructions");
        let key = if scope.is_all() && (projects.is_empty() || !supports_all(section)) {
            "global".to_owned()
        } else {
            scope.key()
        };
        let carry = |href: &str, scoped_page: bool| {
            if !scoped_page || key == "global" || (key == "all" && !supports_all(href)) {
                href.to_owned()
            } else {
                format!("{href}?scope={key}")
            }
        };
        let items = [
            ("Skills", "/skills", true),
            ("Instructions", "/instructions", true),
            ("Memory", "/memory", true),
            ("Hooks", "/hooks", false),
            ("MCP", "/mcp", false),
            ("Machines", "/machines", false),
        ];
        let nav: Vec<NavItem> = items
            .into_iter()
            .map(|(label, href, scoped_page)| NavItem {
                stripe: stripe(href),
                icon: icons::section(label),
                label,
                href: carry(href, scoped_page),
                active: href == section,
                sep: href == "/machines",
                badge: 0,
            })
            .collect();
        let title = title.into();
        let back_href = nav
            .iter()
            .find(|n| n.active && n.label != title)
            .map(|n| n.href.clone());
        let mut scope_choices = Vec::new();
        if !projects.is_empty() && supports_all(section) {
            scope_choices.push(Choice {
                value: "all".into(),
                label: "All".into(),
                checked: key == "all",
                disabled: false,
            });
        }
        scope_choices.push(Choice {
            value: "global".into(),
            label: "Global".into(),
            checked: key == "global",
            disabled: false,
        });
        scope_choices.extend(projects.iter().map(|p| Choice {
            value: p.project.to_string(),
            label: p.project.to_string(),
            checked: p.project.as_str() == key,
            disabled: false,
        }));
        let mut machines = vec![Choice {
            value: hub.to_owned(),
            label: hub.to_owned(),
            checked: true,
            disabled: false,
        }];
        let mut names: Vec<String> = others
            .iter()
            .filter(|m| !m.eq_ignore_ascii_case(hub))
            .cloned()
            .collect();
        for c in clients {
            if !c.machine.eq_ignore_ascii_case(hub)
                && !names.iter().any(|n| n.eq_ignore_ascii_case(&c.machine))
            {
                names.push(c.machine.clone());
            }
        }
        machines.extend(names.into_iter().map(|m| {
            let is_paired = clients.iter().any(|c| c.machine.eq_ignore_ascii_case(&m));
            Choice {
                label: if is_paired {
                    format!("{m} (paired)")
                } else {
                    format!("{m} (not paired)")
                },
                value: m,
                checked: false,
                disabled: true,
            }
        }));
        Self {
            title,
            section,
            totals: String::new(),
            hub: hub.to_owned(),
            nav,
            problems,
            scope: key,
            scopes: scope_choices,
            show_scope: scoped,
            machines,
            back_href,
            ..Self::default()
        }
    }

    /// Adds Subagents to the primary striped section (immediately below MCP, before Cookies
    /// and the Machines divider) while enabled in Settings, wearing indigo (`design.md`).
    pub fn with_subagents(&mut self, enabled: bool) {
        if !enabled || self.nav.iter().any(|n| n.href == "/subagents") {
            return;
        }
        let at = self.nav.iter().position(|n| n.href == "/mcp").map_or_else(
            || {
                self.nav
                    .iter()
                    .position(|n| n.href == "/machines")
                    .unwrap_or(self.nav.len())
            },
            |i| i + 1,
        );
        let active = self.section == "/subagents";
        self.nav.insert(
            at,
            NavItem {
                stripe: stripe("/subagents"),
                icon: icons::section("Subagents"),
                label: "Subagents",
                href: "/subagents".to_owned(),
                active,
                sep: false,
                badge: 0,
            },
        );
        if active && self.title != "Subagents" {
            self.back_href = Some("/subagents".to_owned());
        }
    }

    /// Adds Cookies to the primary striped section (right after MCP/Subagents, before the
    /// divider and Machines) while cookie sync is on, wearing magenta (`design.md`).
    pub fn with_cookies(&mut self, enabled: bool) {
        if !enabled || self.nav.iter().any(|n| n.href == "/cookies") {
            return;
        }
        let at = self
            .nav
            .iter()
            .position(|n| n.href == "/machines")
            .unwrap_or(self.nav.len());
        let active = self.section == "/cookies";
        self.nav.insert(
            at,
            NavItem {
                stripe: stripe("/cookies"),
                icon: icons::section("Cookies"),
                label: "Cookies",
                href: "/cookies".to_owned(),
                active,
                sep: false,
                badge: 0,
            },
        );
        if active && self.title != "Cookies" {
            self.back_href = Some("/cookies".to_owned());
        }
    }

    /// Whether the scope header has more than one selectable (non-disabled) machine.
    #[must_use]
    pub fn has_selectable_machines(&self) -> bool {
        self.machines.iter().filter(|m| !m.disabled).count() > 1
    }

    /// The stripe of the section this page belongs to, sub-pages included: an open row
    /// wears it as its left edge.
    #[must_use]
    pub fn page_stripe(&self) -> &'static str {
        self.nav
            .iter()
            .find(|n| n.active)
            .map_or_else(|| stripe(self.section), |n| n.stripe)
    }

    /// The stripe before the title: only on a section's own page, not its sub-pages.
    #[must_use]
    pub fn title_stripe(&self) -> &'static str {
        if self.back_href.is_some() {
            return "";
        }
        if let Some(n) = self.nav.iter().find(|n| n.active && n.label == self.title) {
            return n.stripe;
        }
        if (self.section == "/cookies" && self.title == "Cookies")
            || (self.section == "/subagents" && self.title == "Subagents")
        {
            return stripe(self.section);
        }
        ""
    }
}
