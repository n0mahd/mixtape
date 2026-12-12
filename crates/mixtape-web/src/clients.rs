//! Paired machines: each client (mxtp, one per machine and OS account) has its own
//! token, kept here only as a hash, and its last report.

use std::sync::Mutex;

use axum::http::{HeaderMap, header};
use mixtape_core::distribution::{
    MAX_OUTSIDE_HOOKS_PER_HARNESS, MAX_OUTSIDE_INSTRUCTIONS_PER_HARNESS,
    MAX_OUTSIDE_MCP_PER_HARNESS, MAX_OUTSIDE_MEMORY, MAX_OUTSIDE_SKILLS,
    MAX_OUTSIDE_SUBAGENTS_PER_HARNESS, PROTOCOL_HEADER, PROTOCOL_VERSION, Report,
    sanitize_discovered_cookie_domains, sanitize_missing_requires, sanitize_outside_hook,
    sanitize_outside_instruction, sanitize_outside_mcp, sanitize_outside_memory,
    sanitize_outside_skill, sanitize_outside_subagent,
};
use serde::{Deserialize, Serialize};

use crate::json_store::JsonFile;

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct Client {
    pub id: String,
    pub machine: String,
    pub user: String,
    token_hash: String,
    /// Seconds since the Unix epoch.
    pub paired: u64,
    pub last_seen: Option<u64>,
    pub report: Option<Report>,
    /// The mxtp build it last ran, such as `0.1.0`: from its report, or from the
    /// `User-Agent: mxtp/<version>` (or legacy `mixtaped/<version>`) of its last request. Absent
    /// until it has been in touch since the hub learned to keep it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_version: Option<String>,
    /// The protocol that build speaks ([`PROTOCOL_VERSION`]); absent for builds from
    /// before protocol 2, which don't say.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub protocol_version: Option<u32>,
    /// The `last_seen` in `clients.json` now; the one above can be newer, in memory only.
    #[serde(skip)]
    saved_seen: Option<u64>,
}

impl Client {
    /// Its mxtp build is older than this hub's protocol (or hasn't said which it speaks), so
    /// it refuses an update signed under a never-expiring delegation until it is updated.
    #[must_use]
    pub fn needs_newer_client(&self) -> bool {
        self.protocol_version.unwrap_or(1) < PROTOCOL_VERSION
    }
}

/// Which mxtp build a request came from, as its headers say.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Build {
    /// From `User-Agent: mxtp/<version>` (or legacy `mixtaped/<version>`), which every client sends.
    pub version: Option<String>,
    /// From `X-Mixtape-Protocol`, which only protocol 2 and later send.
    pub protocol: Option<u32>,
}

impl Build {
    #[must_use]
    pub fn of(headers: &HeaderMap) -> Self {
        let text = |name: &str| headers.get(name).and_then(|v| v.to_str().ok());
        Self {
            version: text(header::USER_AGENT.as_str())
                .and_then(|ua| {
                    ua.strip_prefix("mxtp/")
                        .or_else(|| ua.strip_prefix("mixtaped/"))
                })
                .and_then(version_text),
            protocol: text(PROTOCOL_HEADER).and_then(|p| p.trim().parse().ok()),
        }
    }
}

/// A version as a client states it, kept only if it looks like one (`0.1.0`,
/// `1.2.3-rc.1+abc`), at most 32 characters.
fn version_text(raw: &str) -> Option<String> {
    let v = raw.split_whitespace().next()?;
    let ok = !v.is_empty()
        && v.len() <= 32
        && v.starts_with(|c: char| c.is_ascii_digit())
        && v.chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '-' | '+'));
    ok.then(|| v.to_owned())
}

/// A client checking in with nothing new rewrites `clients.json` at most this often
/// (seconds), so mxtp's every-minute run isn't a disk write on the hub each time. A
/// hub restart can lose up to this much of `last_seen`.
const SEEN_EVERY: u64 = 60;

/// Bounds and secret-redacts any `hooks_outside` and `mcp_outside` entries on an incoming
/// client report before persisting to `clients.json`, enforcing
/// [`MAX_OUTSIDE_HOOKS_PER_HARNESS`] and [`MAX_OUTSIDE_MCP_PER_HARNESS`] per
/// [`mixtape_core::kernel::HarnessKind`] across the entire report (even if a client sends
/// duplicate `HarnessReport` entries for the same harness kind).
fn sanitize_report(mut report: Report) -> Report {
    let mut seen_hooks_per_harness: std::collections::BTreeMap<
        mixtape_core::kernel::HarnessKind,
        usize,
    > = std::collections::BTreeMap::new();
    let mut seen_mcp_per_harness: std::collections::BTreeMap<
        mixtape_core::kernel::HarnessKind,
        usize,
    > = std::collections::BTreeMap::new();
    let mut seen_subagents_per_harness: std::collections::BTreeMap<
        mixtape_core::kernel::HarnessKind,
        usize,
    > = std::collections::BTreeMap::new();
    let mut seen_instructions_per_harness: std::collections::BTreeMap<
        mixtape_core::kernel::HarnessKind,
        usize,
    > = std::collections::BTreeMap::new();
    for h in &mut report.harnesses {
        let count = seen_hooks_per_harness.entry(h.kind).or_insert(0);
        let remaining = MAX_OUTSIDE_HOOKS_PER_HARNESS.saturating_sub(*count);
        let sanitized: Vec<_> = std::mem::take(&mut h.hooks_outside)
            .into_iter()
            .take(remaining)
            .map(sanitize_outside_hook)
            .collect();
        *count += sanitized.len();
        h.hooks_outside = sanitized;

        let mcp_count = seen_mcp_per_harness.entry(h.kind).or_insert(0);
        let mcp_remaining = MAX_OUTSIDE_MCP_PER_HARNESS.saturating_sub(*mcp_count);
        let mcp_sanitized: Vec<_> = std::mem::take(&mut h.mcp_outside)
            .into_iter()
            .filter_map(sanitize_outside_mcp)
            .take(mcp_remaining)
            .collect();
        *mcp_count += mcp_sanitized.len();
        h.mcp_outside = mcp_sanitized;

        let sub_count = seen_subagents_per_harness.entry(h.kind).or_insert(0);
        let sub_remaining = MAX_OUTSIDE_SUBAGENTS_PER_HARNESS.saturating_sub(*sub_count);
        let sub_sanitized: Vec<_> = std::mem::take(&mut h.subagents_outside)
            .into_iter()
            .filter_map(sanitize_outside_subagent)
            .take(sub_remaining)
            .collect();
        *sub_count += sub_sanitized.len();
        h.subagents_outside = sub_sanitized;

        let instr_count = seen_instructions_per_harness.entry(h.kind).or_insert(0);
        let instr_remaining = MAX_OUTSIDE_INSTRUCTIONS_PER_HARNESS.saturating_sub(*instr_count);
        let instr_sanitized: Vec<_> = std::mem::take(&mut h.instructions_outside)
            .into_iter()
            .filter_map(sanitize_outside_instruction)
            .take(instr_remaining)
            .collect();
        *instr_count += instr_sanitized.len();
        h.instructions_outside = instr_sanitized;
    }
    report.outside = std::mem::take(&mut report.outside)
        .into_iter()
        .filter_map(sanitize_outside_skill)
        .take(MAX_OUTSIDE_SKILLS)
        .collect();
    report.missing_requires = sanitize_missing_requires(report.missing_requires);
    report.memory_outside = std::mem::take(&mut report.memory_outside)
        .into_iter()
        .filter_map(sanitize_outside_memory)
        .take(MAX_OUTSIDE_MEMORY)
        .collect();
    report.cookie_domains_discovered =
        sanitize_discovered_cookie_domains(std::mem::take(&mut report.cookie_domains_discovered));
    report
}

/// The same report apart from when it was made.
fn same_report(a: &Report, b: &Report) -> bool {
    a.release == b.release
        && a.harnesses == b.harnesses
        && a.problems == b.problems
        && a.outside == b.outside
        && a.kept_edits == b.kept_edits
        && a.last_contact_error == b.last_contact_error
        && a.missing_requires == b.missing_requires
        && a.memory_outside == b.memory_outside
        && a.cookie_domains_discovered == b.cookie_domains_discovered
}

/// A client just paired: its id, its token (shown once, never stored) and the machine
/// name the hub knows it by, which can differ from the one asked for (see
/// [`Clients::pair`]).
#[derive(Debug)]
pub struct Paired {
    pub id: String,
    pub token: String,
    pub machine: String,
}

/// Whether `token` could be a client token at all.
fn plausible(token: &str) -> bool {
    token.len() == 64 && token.bytes().all(|b| b.is_ascii_hexdigit())
}

/// `machine`, or `machine-2`, `machine-3`… when a client of `user` already has it (names
/// compared ignoring ASCII case, as the Machines page groups them), kept within 64
/// characters.
fn free_name(list: &[Client], machine: &str, user: &str) -> String {
    let taken = |name: &str| {
        list.iter()
            .any(|c| c.user == user && c.machine.eq_ignore_ascii_case(name))
    };
    if !taken(machine) {
        return machine.to_owned();
    }
    // More clients than this under one name and account can't be told apart anyway.
    (2..=10_000)
        .map(|n: u32| {
            let suffix = format!("-{n}");
            let base: String = machine.chars().take(64 - suffix.len()).collect();
            format!("{}{suffix}", base.trim_end_matches('-'))
        })
        .find(|name| !taken(name))
        .unwrap_or_else(|| machine.to_owned())
}

#[derive(Debug)]
pub struct Clients {
    file: JsonFile,
    list: Mutex<Vec<Client>>,
    /// Told each client whose token stops working, so its wake stream ends.
    wake: Option<crate::events::Wake>,
}

#[must_use]
pub fn now() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn clean(text: &str, max: usize) -> String {
    text.chars()
        .filter(|c| !c.is_control())
        .take(max)
        .collect::<String>()
        .trim()
        .to_owned()
}

impl Clients {
    #[must_use]
    pub fn open(state_dir: &std::path::Path) -> Self {
        let file = JsonFile::new(state_dir.join("clients.json"));
        let mut list: Vec<Client> = file.load_or_default();
        for c in &mut list {
            c.saved_seen = c.last_seen;
        }
        Self {
            file,
            list: Mutex::new(list),
            wake: None,
        }
    }

    /// The same clients, telling `wake` of each one removed or replaced.
    #[must_use]
    pub fn waking(self, wake: crate::events::Wake) -> Self {
        Self {
            wake: Some(wake),
            ..self
        }
    }

    /// Ends the wake streams of clients that are gone.
    fn gone(&self, ids: &[String]) {
        if let Some(wake) = &self.wake {
            for id in ids {
                wake.unpaired(id);
            }
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Vec<Client>> {
        self.list
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn save(&self, list: &mut [Client]) -> Result<(), String> {
        self.file.save(&*list)?;
        for c in list {
            c.saved_seen = c.last_seen;
        }
        Ok(())
    }

    /// Registers a machine and returns its id, token and the name it is known by.
    ///
    /// `replaces` is the token of the client this login was paired as before, sent by
    /// `mxtp pair` when it pairs again with the same hub: that client (and only that
    /// one) is replaced, so a machine pairing again doesn't leave its old entry behind. No
    /// other client is ever removed. A different machine and account that arrives under a
    /// name already paired for that account (images and installers leave many machines
    /// called `ubuntu`, `debian` or `raspberrypi`) is kept beside it as `ubuntu-2`,
    /// `ubuntu-3` and so on, never in its place (decision "Machine identity on pairing").
    ///
    /// # Errors
    /// If the list can't be saved.
    pub fn pair(
        &self,
        machine: &str,
        user: &str,
        replaces: Option<&str>,
    ) -> Result<Paired, String> {
        let machine = clean(machine, 64);
        let user = clean(user, 64);
        if machine.is_empty() || user.is_empty() {
            return Err("machine and user are required".to_owned());
        }
        let token = crate::auth::token();
        let id = crate::auth::token()[..16].to_owned();
        let mut list = self.lock();
        let mut gone = Vec::new();
        if let Some(old) = replaces.filter(|t| plausible(t)) {
            let old = mixtape_fs::edit::content_hash(old);
            list.retain(|c| {
                let same = crate::auth::same_secret(&c.token_hash, &old);
                if same {
                    gone.push(c.id.clone());
                }
                !same
            });
        }
        let machine = free_name(&list, &machine, &user);
        list.push(Client {
            id: id.clone(),
            machine: machine.clone(),
            user,
            token_hash: mixtape_fs::edit::content_hash(&token),
            paired: now(),
            last_seen: None,
            report: None,
            client_version: None,
            protocol_version: None,
            saved_seen: None,
        });
        self.save(&mut list)?;
        self.gone(&gone);
        Ok(Paired { id, token, machine })
    }

    /// The client behind a request's `Authorization: Bearer` token.
    #[must_use]
    pub fn authenticate(&self, headers: &HeaderMap) -> Option<Client> {
        let token = headers
            .get(header::AUTHORIZATION)?
            .to_str()
            .ok()?
            .strip_prefix("Bearer ")?
            .trim();
        if !plausible(token) {
            return None;
        }
        let hash = mixtape_fs::edit::content_hash(token);
        self.lock()
            .iter()
            .find(|c| crate::auth::same_secret(&c.token_hash, &hash))
            .cloned()
    }

    /// Records a client's report (and that it was seen), and which mxtp build it runs: the
    /// report's word for it, else its request's headers (`build`). When nothing but the
    /// time moved (no report, or the same one again, from the same build), `clients.json`
    /// is rewritten at most once a minute per client; the newer time stays in memory in
    /// between.
    ///
    /// # Errors
    /// If the list can't be saved.
    pub fn record(&self, id: &str, report: Option<Report>, build: &Build) -> Result<(), String> {
        self.record_at(id, report, build, now()).map(|_| ())
    }

    /// Like [`Self::record`], also returning whether the report or client build actually
    /// changed (so callers can notify live UIs without firing on idle heartbeats).
    pub(crate) fn record_news(
        &self,
        id: &str,
        report: Option<Report>,
        build: &Build,
    ) -> Result<bool, String> {
        self.record_at(id, report, build, now())
    }

    fn record_at(
        &self,
        id: &str,
        report: Option<Report>,
        build: &Build,
        now: u64,
    ) -> Result<bool, String> {
        let report = report.map(sanitize_report);
        let mut list = self.lock();
        let Some(client) = list.iter_mut().find(|c| c.id == id) else {
            return Err("unknown client".to_owned());
        };
        let mut news = report.as_ref().is_some_and(|r| {
            client
                .report
                .as_ref()
                .is_none_or(|old| !same_report(old, r))
        });
        let mut heard = build.clone();
        if let Some(r) = &report {
            if let Some(v) = r.client_version.as_deref().and_then(version_text) {
                heard.version = Some(v);
            }
            if r.protocol_version.is_some() {
                heard.protocol = r.protocol_version;
            }
        }
        // Only a request that names its build says which protocol it speaks (an older
        // build says nothing, which is protocol 1).
        if heard.version.is_some()
            && (client.client_version != heard.version || client.protocol_version != heard.protocol)
        {
            client.client_version = heard.version;
            client.protocol_version = heard.protocol;
            news = true;
        }
        client.last_seen = Some(now);
        if report.is_some() {
            client.report = report;
        }
        let recent = client
            .saved_seen
            .is_some_and(|t| now.saturating_sub(t) < SEEN_EVERY);
        if !news && recent {
            return Ok(false);
        }
        self.save(&mut list).map(|()| news)
    }

    /// Clears any discovered browser cookie domains from stored client reports (called when
    /// Cookie Sync is turned off so disabled features retain zero browser discovery data).
    ///
    /// # Errors
    /// If the client list can't be saved.
    pub fn clear_cookie_domains_discovered(&self) -> Result<(), String> {
        let mut list = self.lock();
        let mut changed = false;
        for c in list.iter_mut() {
            if let Some(r) = c.report.as_mut()
                && !r.cookie_domains_discovered.is_empty()
            {
                r.cookie_domains_discovered.clear();
                changed = true;
            }
        }
        if changed {
            self.save(&mut list)?;
        }
        Ok(())
    }

    /// Forgets a machine; its token stops working.
    ///
    /// # Errors
    /// If the list can't be saved.
    pub fn remove(&self, id: &str) -> Result<(), String> {
        let mut list = self.lock();
        list.retain(|c| c.id != id);
        self.save(&mut list)?;
        self.gone(&[id.to_owned()]);
        Ok(())
    }

    /// Forgets every paired client on `machine` (case-insensitive); their tokens stop working.
    /// Returns how many clients were removed.
    ///
    /// # Errors
    /// If the list can't be saved.
    pub fn remove_machine(&self, machine: &str) -> Result<usize, String> {
        let mut list = self.lock();
        let gone: Vec<String> = list
            .iter()
            .filter(|c| c.machine.eq_ignore_ascii_case(machine))
            .map(|c| c.id.clone())
            .collect();
        list.retain(|c| !c.machine.eq_ignore_ascii_case(machine));
        if !gone.is_empty() {
            self.save(&mut list)?;
            self.gone(&gone);
        }
        Ok(gone.len())
    }

    #[must_use]
    pub fn list(&self) -> Vec<Client> {
        self.lock().clone()
    }

    /// Whether client `id` is still paired.
    #[must_use]
    pub fn knows(&self, id: &str) -> bool {
        self.lock().iter().any(|c| c.id == id)
    }
}

/// Checks a machine name (hostname-style label, no spaces or shell metacharacters).
///
/// # Errors
/// A plain message when the name is empty or contains disallowed characters.
pub fn validate_machine_name(text: &str) -> Result<String, String> {
    let name = text.trim();
    if name.is_empty() {
        return Err("Type a machine name, such as laptop.".to_owned());
    }
    if name.len() > 64 {
        return Err("Machine names can be at most 64 characters.".to_owned());
    }
    let mut chars = name.chars();
    let ok = chars.next().is_some_and(|c| c.is_ascii_alphanumeric())
        && chars.all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '-' | '_'));
    if ok {
        Ok(name.to_owned())
    } else {
        Err(format!(
            "\"{name}\" isn't a valid machine name. Use letters, digits, dots, hyphens or underscores."
        ))
    }
}

#[derive(Debug)]
struct MachinesState {
    persisted: bool,
    names: Vec<String>,
}

/// Tracked machine names (shown on `/machines` even before pairing), persisted in
/// `<state_dir>/machines.json` and seeded once from `hub.toml`'s `machines` list.
#[derive(Debug)]
pub struct Machines {
    file: JsonFile,
    state: Mutex<MachinesState>,
}

impl Machines {
    #[must_use]
    pub fn open(state_dir: &std::path::Path) -> Self {
        let file = JsonFile::new(state_dir.join("machines.json"));
        let state = match file.load_optional::<Vec<String>>() {
            Some(names) => MachinesState {
                persisted: true,
                names,
            },
            None => MachinesState {
                persisted: false,
                names: Vec::new(),
            },
        };
        Self {
            file,
            state: Mutex::new(state),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, MachinesState> {
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn save(&self, names: &[String]) -> Result<(), String> {
        self.file.save(names)
    }

    /// Seeds the list from `hub.toml` if `machines.json` has not been created yet.
    pub fn seed(&self, initial: &[String]) {
        let mut state = self.lock();
        if state.persisted || !state.names.is_empty() {
            return;
        }
        for raw in initial {
            if let Ok(name) = validate_machine_name(raw)
                && !state.names.iter().any(|n| n.eq_ignore_ascii_case(&name))
            {
                state.names.push(name);
            }
        }
    }

    #[must_use]
    pub fn list(&self) -> Vec<String> {
        self.lock().names.clone()
    }

    /// Adds a machine name to the tracked list.
    ///
    /// # Errors
    /// If the name is invalid or the file can't be saved.
    pub fn add(&self, raw: &str) -> Result<String, String> {
        let name = validate_machine_name(raw)?;
        let mut state = self.lock();
        if let Some(existing) = state
            .names
            .iter()
            .find(|n| n.eq_ignore_ascii_case(&name))
            .cloned()
        {
            return Ok(existing);
        }
        state.names.push(name.clone());
        self.save(&state.names)?;
        state.persisted = true;
        Ok(name)
    }

    /// Removes a machine name (case-insensitive) from the tracked list.
    ///
    /// # Errors
    /// If the file can't be saved.
    pub fn remove(&self, name: &str) -> Result<bool, String> {
        let mut state = self.lock();
        let before = state.names.len();
        state.names.retain(|n| !n.eq_ignore_ascii_case(name));
        let removed = state.names.len() != before;
        if removed {
            self.save(&state.names)?;
            state.persisted = true;
        }
        Ok(removed)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::HeaderValue;

    #[test]
    fn tokens_identify_clients_and_stay_hashed() {
        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let Paired { id, token, .. } = clients.pair("box", "me", None).unwrap();
        let on_disk = std::fs::read_to_string(tmp.path().join("clients.json")).unwrap();
        assert!(!on_disk.contains(&token));
        let mut h = HeaderMap::new();
        h.insert(
            header::AUTHORIZATION,
            HeaderValue::from_str(&format!("Bearer {token}")).unwrap(),
        );
        assert_eq!(clients.authenticate(&h).unwrap().id, id);
        h.insert(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer nope"),
        );
        assert!(clients.authenticate(&h).is_none());
        // Pairing again, proven by the old token, replaces it.
        let Paired { token: token2, .. } = clients.pair("box", "me", Some(&token)).unwrap();
        h.insert(
            header::AUTHORIZATION,
            HeaderValue::from_str(&format!("Bearer {token}")).unwrap(),
        );
        assert!(clients.authenticate(&h).is_none());
        h.insert(
            header::AUTHORIZATION,
            HeaderValue::from_str(&format!("Bearer {token2}")).unwrap(),
        );
        assert!(clients.authenticate(&h).is_some());
        assert_eq!(Clients::open(tmp.path()).list().len(), 1);
        assert_eq!(clients.remove_machine("BOX").unwrap(), 1);
        assert!(clients.list().is_empty());
    }

    fn bearer(token: &str) -> HeaderMap {
        let mut h = HeaderMap::new();
        h.insert(
            header::AUTHORIZATION,
            HeaderValue::from_str(&format!("Bearer {token}")).unwrap(),
        );
        h
    }

    #[test]
    fn two_machines_with_one_name_both_stay_paired() {
        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let first = clients.pair("ubuntu", "verify", None).unwrap();
        assert_eq!(first.machine, "ubuntu");
        // Another machine from the same image: kept beside the first, never in its place.
        let second = clients.pair("ubuntu", "verify", None).unwrap();
        assert_eq!(second.machine, "ubuntu-2");
        let third = clients.pair("Ubuntu", "verify", None).unwrap();
        assert_eq!(third.machine, "Ubuntu-3", "names compare ignoring case");
        for p in [&first, &second, &third] {
            assert_eq!(clients.authenticate(&bearer(&p.token)).unwrap().id, p.id);
        }
        // Another account on a machine of that name is that machine's second login.
        assert_eq!(
            clients.pair("ubuntu", "other", None).unwrap().machine,
            "ubuntu"
        );

        // The second machine pairing again replaces only itself, and keeps its name.
        let again = clients
            .pair("ubuntu", "verify", Some(&second.token))
            .unwrap();
        assert_eq!(again.machine, "ubuntu-2");
        assert!(clients.authenticate(&bearer(&second.token)).is_none());
        assert!(clients.authenticate(&bearer(&first.token)).is_some());
        assert!(clients.authenticate(&bearer(&third.token)).is_some());
        let names: Vec<String> = Clients::open(tmp.path())
            .list()
            .into_iter()
            .map(|c| format!("{}/{}", c.machine, c.user))
            .collect();
        assert_eq!(
            names,
            [
                "ubuntu/verify",
                "Ubuntu-3/verify",
                "ubuntu/other",
                "ubuntu-2/verify"
            ]
        );

        // A token that matches no client replaces nothing; a malformed one is ignored.
        let stranger = clients
            .pair("ubuntu", "verify", Some(&"0".repeat(64)))
            .unwrap();
        assert_eq!(stranger.machine, "ubuntu-4");
        clients
            .pair("ubuntu", "verify", Some("not a token"))
            .unwrap();
        assert_eq!(clients.list().len(), 6);
    }

    #[test]
    fn a_long_name_keeps_its_suffix_within_64_characters() {
        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let long = "a".repeat(70);
        assert_eq!(
            clients.pair(&long, "me", None).unwrap().machine,
            "a".repeat(64)
        );
        let second = clients.pair(&long, "me", None).unwrap().machine;
        assert_eq!(second, format!("{}-2", "a".repeat(62)));
    }

    #[test]
    fn checking_in_with_nothing_new_writes_at_most_once_a_minute() {
        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let Paired { id, .. } = clients.pair("box", "me", None).unwrap();
        let on_disk = || Clients::open(tmp.path()).list()[0].clone();
        let report = |at, problems: &[&str]| Report {
            release: Some(1),
            at,
            problems: problems.iter().map(|p| (*p).to_owned()).collect(),
            ..Report::default()
        };
        let none = Build::default();
        let t = 1_000_000;

        // Two release GETs within a minute: one write. The second time is still seen.
        clients.record_at(&id, None, &none, t).unwrap();
        clients.record_at(&id, None, &none, t + 30).unwrap();
        assert_eq!(on_disk().last_seen, Some(t));
        assert_eq!(clients.list()[0].last_seen, Some(t + 30));

        // A first report is news; the same report a little later isn't.
        clients
            .record_at(&id, Some(report(t + 31, &[])), &none, t + 31)
            .unwrap();
        assert_eq!(on_disk().last_seen, Some(t + 31));
        clients
            .record_at(&id, Some(report(t + 40, &[])), &none, t + 40)
            .unwrap();
        assert_eq!(on_disk().last_seen, Some(t + 31));
        assert_eq!(clients.list()[0].report.as_ref().unwrap().at, t + 40);

        // A report that says something new is written at once.
        clients
            .record_at(&id, Some(report(t + 45, &["broken"])), &none, t + 45)
            .unwrap();
        assert_eq!(on_disk().report.unwrap().problems, ["broken"]);

        // A minute after the last write, the time is written again.
        clients.record_at(&id, None, &none, t + 104).unwrap();
        assert_eq!(on_disk().last_seen, Some(t + 45));
        clients.record_at(&id, None, &none, t + 105).unwrap();
        assert_eq!(on_disk().last_seen, Some(t + 105));
    }

    #[test]
    fn the_build_a_machine_runs_is_kept_and_an_older_one_is_named() {
        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let old = clients.pair("laptop", "me", None).unwrap();
        let new = clients.pair("box", "me", None).unwrap();
        let silent = clients.pair("pi", "me", None).unwrap();
        let headers = |ua: &str, protocol: Option<&str>| {
            let mut h = HeaderMap::new();
            h.insert(header::USER_AGENT, HeaderValue::from_str(ua).unwrap());
            if let Some(p) = protocol {
                h.insert(PROTOCOL_HEADER, HeaderValue::from_str(p).unwrap());
            }
            h
        };
        // A legacy mixtaped build names its version in its user agent and nothing else.
        clients
            .record(&old.id, None, &Build::of(&headers("mixtaped/0.0.9", None)))
            .unwrap();
        // A current mxtp build also says its protocol, in its headers and its report.
        clients
            .record(&new.id, None, &Build::of(&headers("mxtp/0.1.0", Some("2"))))
            .unwrap();
        let on_disk = |id: &str| {
            Clients::open(tmp.path())
                .list()
                .into_iter()
                .find(|c| c.id == id)
                .unwrap()
        };
        let laptop = on_disk(&old.id);
        assert_eq!(laptop.client_version.as_deref(), Some("0.0.9"));
        assert_eq!(laptop.protocol_version, None);
        assert!(laptop.needs_newer_client());
        let boxed = on_disk(&new.id);
        assert_eq!(
            (boxed.client_version.as_deref(), boxed.protocol_version),
            (Some("0.1.0"), Some(2))
        );
        assert!(!boxed.needs_newer_client());
        assert!(
            on_disk(&silent.id).needs_newer_client(),
            "unknown counts as older"
        );

        // Updated on the laptop: its report says so, and it drops off the list.
        let report = Report {
            protocol_version: Some(PROTOCOL_VERSION),
            client_version: Some("0.1.0".to_owned()),
            ..Report::default()
        };
        clients
            .record(&old.id, Some(report), &Build::default())
            .unwrap();
        assert_eq!(on_disk(&old.id).protocol_version, Some(2));
        assert!(!on_disk(&old.id).needs_newer_client());

        // Something that isn't a version is never kept.
        assert_eq!(Build::of(&headers("mxtp/<script>", None)).version, None);
        assert_eq!(Build::of(&headers("curl/8.0", Some("x"))), Build::default());
        // A clients.json from before keeps loading.
        let before = r#"[{"id":"c","machine":"m","user":"u","token_hash":"x","paired":0,"last_seen":null,"report":null}]"#;
        std::fs::write(tmp.path().join("clients.json"), before).unwrap();
        let loaded = Clients::open(tmp.path()).list();
        assert_eq!(loaded[0].client_version, None);
        assert!(loaded[0].needs_newer_client());
    }

    #[test]
    fn machines_seed_add_and_remove_persist() {
        let tmp = tempfile::tempdir().unwrap();
        let m = Machines::open(tmp.path());
        m.seed(&["laptop".to_owned(), "server".to_owned()]);
        assert_eq!(m.list(), vec!["laptop", "server"]);
        assert!(m.add("bad name").is_err());
        assert!(m.add("-bad").is_err());
        assert_eq!(m.add("workstation").unwrap(), "workstation");
        // Duplicate (case-insensitive) returns existing name without duplicating.
        assert_eq!(m.add("LAPTOP").unwrap(), "laptop");
        assert_eq!(m.list(), vec!["laptop", "server", "workstation"]);
        // Removing persists across reloads and stops re-seeding from hub.toml.
        assert!(m.remove("SERVER").unwrap());
        let reloaded = Machines::open(tmp.path());
        reloaded.seed(&["laptop".to_owned(), "server".to_owned()]);
        assert_eq!(reloaded.list(), vec!["laptop", "workstation"]);
    }

    #[test]
    fn duplicate_harness_reports_cannot_exceed_outside_hooks_cap_per_kind() {
        use mixtape_core::distribution::{HarnessReport, OutsideHookSummary};
        use mixtape_core::kernel::HarnessKind;

        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let Paired { id, .. } = clients.pair("laptop", "me", None).unwrap();

        let make_harness = |kind: HarnessKind, start: usize, count: usize| HarnessReport {
            kind,
            present: true,
            skills_from_mixtape: 0,
            skills_outside: 0,
            broken: 0,
            instructions: "missing".to_owned(),
            instructions_outside: Vec::new(),
            hooks_managed: 0,
            hooks_outside: (start..(start + count))
                .map(|i| OutsideHookSummary {
                    key: format!("hook:~/.claude/settings.json#{i:012x}"),
                    event: "PreToolUse".to_owned(),
                    matcher: Some("Bash".to_owned()),
                    command: format!("my-tool --api-key secretvalue{i}"),
                    config: "~/.claude/settings.json".to_owned(),
                    name: format!("hook-{i}"),
                    timeout: None,
                    tool_owner: None,
                    blocked: None,
                })
                .collect(),
            agents_from_mixtape: 0,
            subagents_outside: Vec::new(),
            mcp_from_mixtape: 0,
            mcp_servers: Vec::new(),
            mcp_by_hand: Vec::new(),
            mcp_outside: Vec::new(),
        };

        // Three duplicate ClaudeCode entries (30 + 30 + 30 = 90) plus one Codex entry (12).
        let report = Report {
            release: Some(1),
            at: 1_000_000,
            harnesses: vec![
                make_harness(HarnessKind::ClaudeCode, 0, 30),
                make_harness(HarnessKind::ClaudeCode, 30, 30),
                make_harness(HarnessKind::ClaudeCode, 60, 30),
                make_harness(HarnessKind::Codex, 0, 12),
            ],
            ..Report::default()
        };
        clients
            .record_at(&id, Some(report), &Build::default(), 1_000_000)
            .unwrap();

        let persisted = Clients::open(tmp.path()).list()[0].report.clone().unwrap();
        let claude_total: usize = persisted
            .harnesses
            .iter()
            .filter(|h| h.kind == HarnessKind::ClaudeCode)
            .map(|h| h.hooks_outside.len())
            .sum();
        assert_eq!(claude_total, MAX_OUTSIDE_HOOKS_PER_HARNESS);
        let codex_total: usize = persisted
            .harnesses
            .iter()
            .filter(|h| h.kind == HarnessKind::Codex)
            .map(|h| h.hooks_outside.len())
            .sum();
        assert_eq!(codex_total, 12);

        // Secrets in persisted commands must also be redacted.
        let json = serde_json::to_string(&persisted).unwrap();
        assert!(!json.contains("secretvalue"), "{json}");
    }

    #[test]
    fn missing_requires_is_sanitized_and_changes_trigger_persist() {
        use std::collections::BTreeMap;

        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let Paired { id, .. } = clients.pair("workstation", "me", None).unwrap();

        let report_missing = Report {
            release: Some(1),
            at: 1_000_000,
            missing_requires: BTreeMap::from([(
                "apple-release".to_owned(),
                vec!["xcodebuild\n".to_owned(), "xcodebuild".to_owned()],
            )]),
            ..Report::default()
        };
        assert!(
            clients
                .record_at(&id, Some(report_missing), &Build::default(), 1_000_000)
                .unwrap()
        );
        let saved = Clients::open(tmp.path()).list()[0].report.clone().unwrap();
        assert_eq!(
            saved.missing_requires.get("apple-release"),
            Some(&vec!["xcodebuild".to_owned()])
        );

        // Once xcodebuild is installed (within SEEN_EVERY), clearing missing_requires must
        // count as news and persist immediately.
        let report_cleared = Report {
            release: Some(1),
            at: 1_000_010,
            ..Report::default()
        };
        assert!(
            clients
                .record_at(&id, Some(report_cleared), &Build::default(), 1_000_010)
                .unwrap()
        );
        let saved_after = Clients::open(tmp.path()).list()[0].report.clone().unwrap();
        assert!(saved_after.missing_requires.is_empty());
    }

    #[test]
    fn duplicate_harness_reports_cannot_exceed_outside_mcp_cap_and_secrets_never_persist() {
        use mixtape_core::distribution::{HarnessReport, OutsideMcpReport, OutsideMcpTransport};
        use mixtape_core::kernel::HarnessKind;

        let fake = "ghp_000000000000000000000000000000000000";
        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let Paired { id, .. } = clients.pair("laptop", "me", None).unwrap();

        let make_harness = |start: usize, count: usize| HarnessReport {
            kind: HarnessKind::ClaudeCode,
            present: true,
            skills_from_mixtape: 0,
            skills_outside: 0,
            broken: 0,
            instructions: "missing".to_owned(),
            instructions_outside: Vec::new(),
            hooks_managed: 0,
            hooks_outside: Vec::new(),
            agents_from_mixtape: 0,
            subagents_outside: Vec::new(),
            mcp_from_mixtape: 0,
            mcp_servers: Vec::new(),
            mcp_by_hand: Vec::new(),
            mcp_outside: (start..(start + count))
                .map(|i| OutsideMcpReport {
                    key: format!("mcp:claude-code:~/.claude.json#srv-{i}"),
                    name: format!("srv-{i}"),
                    transport: OutsideMcpTransport::Http,
                    target: format!("https://mcp.example.com/{i}?api_key={fake}"),
                    command: String::new(),
                    args: Vec::new(),
                    env: std::collections::BTreeMap::new(),
                    url: Some(format!(
                        "https://admin:{fake}@mcp.example.com/{i}?token={fake}"
                    )),
                    has_secrets: false,
                    secret_env_keys: vec!["Authorization".to_owned(), fake.to_owned()],
                    config: "~/.claude.json".to_owned(),
                    cleanup_notice: None,
                })
                .collect(),
        };

        let report = Report {
            release: Some(1),
            at: 1_000_000,
            harnesses: vec![make_harness(0, 35), make_harness(35, 35)],
            ..Report::default()
        };
        clients
            .record_at(&id, Some(report), &Build::default(), 1_000_000)
            .unwrap();

        let on_disk = std::fs::read_to_string(tmp.path().join("clients.json")).unwrap();
        assert!(!on_disk.contains(fake), "secret persisted to clients.json");
        let persisted = Clients::open(tmp.path()).list()[0].report.clone().unwrap();
        let total: usize = persisted
            .harnesses
            .iter()
            .map(|h| h.mcp_outside.len())
            .sum();
        assert_eq!(total, MAX_OUTSIDE_MCP_PER_HARNESS);
        assert!(persisted.harnesses[0].mcp_outside[0].has_secrets);
        assert_eq!(
            persisted.harnesses[0].mcp_outside[0].url.as_deref(),
            Some("https://mcp.example.com/0")
        );
        assert_eq!(
            persisted.harnesses[0].mcp_outside[0].secret_env_keys,
            vec!["Authorization"]
        );
    }

    #[test]
    fn outside_skills_are_capped_sanitized_and_detected_as_report_news() {
        use mixtape_core::distribution::{OutsideKind, OutsideSkill};
        use mixtape_core::kernel::HarnessKind;

        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");
        let tmp = tempfile::tempdir().unwrap();
        let clients = Clients::open(tmp.path());
        let Paired { id, .. } = clients.pair("laptop", "me", None).unwrap();

        let outside: Vec<OutsideSkill> = (0..(MAX_OUTSIDE_SKILLS + 25))
            .map(|i| OutsideSkill {
                name: format!("skill-{i}"),
                path: format!("~/.claude/skills/skill-{i}"),
                kind: OutsideKind::Folder,
                target: None,
                digest: None,
                key: format!("hook:spoofed-{i}"),
                description: if i == 0 {
                    format!("Calls {fake}")
                } else {
                    format!("Skill {i}")
                },
                agents: vec![HarnessKind::ClaudeCode],
                tool_owner: None,
                has_secret: false,
                has_scripts: false,
                has_flags: false,
                blocked: None,
            })
            .collect();

        let report = Report {
            release: Some(1),
            at: 1_000_000,
            outside,
            ..Report::default()
        };
        assert!(
            clients
                .record_at(&id, Some(report), &Build::default(), 1_000_000)
                .unwrap()
        );
        let on_disk = std::fs::read_to_string(tmp.path().join("clients.json")).unwrap();
        assert!(!on_disk.contains(&fake), "secret persisted to clients.json");
        let persisted = Clients::open(tmp.path()).list()[0].report.clone().unwrap();
        assert_eq!(persisted.outside.len(), MAX_OUTSIDE_SKILLS);
        assert_eq!(persisted.outside[0].key, "skill:~/.claude/skills/skill-0");
        assert!(persisted.outside[0].has_secret);
        assert_eq!(persisted.outside[0].description, "");

        // Clearing report.outside within SEEN_EVERY counts as news and persists immediately.
        let cleared = Report {
            release: Some(1),
            at: 1_000_010,
            ..Report::default()
        };
        assert!(
            clients
                .record_at(&id, Some(cleared), &Build::default(), 1_000_010)
                .unwrap()
        );
        let after = Clients::open(tmp.path()).list()[0].report.clone().unwrap();
        assert_eq!(after.outside, Vec::new());
    }
}
