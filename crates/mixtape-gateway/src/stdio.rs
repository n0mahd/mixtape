//! Hub-run servers (`kind = "hub"`): one long-lived stdio child per server, started with
//! its keys in its environment, bridged to the gateway's Streamable HTTP.
//!
//! The hub does the MCP handshake with the child itself, once, and answers each agent's
//! `initialize` from it; every other request gets a fresh id on the way in and its own
//! id back on the way out, so any number of agents share the one child. Requests the
//! child sends to the hub (sampling, roots) are refused, and its notifications dropped:
//! the bridge answers requests and nothing else.
//!
//! A child that exits is restarted after 1 s, doubling to at most 60 s, reset once one
//! has run a minute. The supervisor starts only the servers [`Supervisor::sync`] is
//! given, and `mixtape-web` gives it only those in the latest signed update.
//!
//! Every child runs inside the walls of [`crate::sandbox`], or not at all. Stopping one
//! kills its whole sandbox: bubblewrap is the hub's child, and with `--die-with-parent`
//! and its own PID namespace every process inside, a daemon included, dies with it.

use std::collections::{BTreeMap, HashMap};
use std::path::PathBuf;
use std::process::Stdio;
use std::sync::Arc;
use std::time::Duration;

use mixtape_keystore::Keystore;
use serde_json::Value;
use tokio::io::{AsyncBufRead, AsyncBufReadExt as _, AsyncWriteExt as _, BufReader};
use tokio::sync::{mpsc, oneshot, watch};

use mixtape_core::catalog::mcp_gateway::{EnvValue, is_env_name};

use crate::sandbox::{Isolation, Walls};

/// What the hub runs for one `kind = "hub"` server.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct HubCommand {
    pub command: String,
    pub args: Vec<String>,
    pub env: BTreeMap<String, EnvValue>,
    /// Whether its sandbox shares the hub's network.
    pub network: bool,
}

const HANDSHAKE_VERSION: &str = "2025-11-25";
const CALL_TIMEOUT: Duration = Duration::from_mins(5);
const MAX_LINE: usize = 16 * 1024 * 1024;
/// Calls one child may have waiting for answers; past it a call is answered "busy" at once.
const MAX_PENDING: usize = 1024;
/// How often calls whose caller gave up waiting are dropped from a child's table.
const SWEEP_EVERY: Duration = Duration::from_secs(30);

struct Call {
    msg: Value,
    reply: oneshot::Sender<Value>,
}

/// A running server, as the gateway sees it.
#[derive(Clone)]
pub struct Handle {
    calls: mpsc::Sender<Call>,
    /// The child's `initialize` result once its handshake is done.
    init: watch::Receiver<Option<Arc<Value>>>,
}

impl std::fmt::Debug for Handle {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("stdio::Handle")
    }
}

impl Handle {
    /// The child's handshake result, waiting up to `wait` for it.
    pub async fn init(&self, wait: Duration) -> Option<Arc<Value>> {
        let mut rx = self.init.clone();
        let got = tokio::time::timeout(wait, rx.wait_for(Option::is_some)).await;
        got.ok()?.ok().and_then(|v| v.clone())
    }

    /// Sends one request and waits for its answer, which carries `msg`'s own id.
    pub async fn request(&self, msg: Value) -> Option<Value> {
        let (reply, rx) = oneshot::channel();
        self.calls.send(Call { msg, reply }).await.ok()?;
        tokio::time::timeout(CALL_TIMEOUT, rx).await.ok()?.ok()
    }
}

struct Running {
    config: HubCommand,
    handle: Handle,
    task: tokio::task::JoinHandle<()>,
}

/// Checks a command just before it starts: Err says why it may not run.
pub type Guard = Arc<dyn Fn(&HubCommand) -> Result<(), String> + Send + Sync>;

/// The hub-run children, by server name.
pub struct Supervisor {
    keystore: Keystore,
    home: PathBuf,
    /// `<state>/mcp-servers`: one folder per server, its own `home` and `work`.
    folders: PathBuf,
    running: Arc<std::sync::Mutex<HashMap<String, Running>>>,
    guard: std::sync::Mutex<Option<Guard>>,
    walls: std::sync::Mutex<Arc<Walls>>,
}

/// What a supervised child is started with.
#[derive(Clone)]
struct Start {
    keystore: Keystore,
    home: PathBuf,
    /// This server's own folder.
    folder: PathBuf,
    guard: Option<Guard>,
    walls: Arc<Walls>,
}

impl std::fmt::Debug for Supervisor {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Supervisor")
    }
}

impl Supervisor {
    /// Children start walled off as [`Supervisor::set_walls`] says; until then, none does.
    /// Each has a folder of its own under `state_dir`.
    #[must_use]
    pub fn new(keystore: Keystore, home: PathBuf, state_dir: &std::path::Path) -> Self {
        Self {
            keystore,
            home,
            folders: state_dir.join("mcp-servers"),
            running: Arc::new(std::sync::Mutex::new(HashMap::new())),
            guard: std::sync::Mutex::new(None),
            walls: std::sync::Mutex::new(Arc::new(Walls::default())),
        }
    }

    /// Makes the running children match `wanted`: starts new ones, restarts changed ones
    /// and kills those no longer listed, whose folders go too once they have stopped. A
    /// server whose command or arguments changed starts with an empty home, so nothing an
    /// earlier version left there (a cache, an `.npmrc`) carries over. Needs a tokio
    /// runtime.
    pub fn sync(&self, wanted: &BTreeMap<String, HubCommand>) {
        let mut running = self
            .running
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let mut old = std::mem::take(&mut *running);
        for (name, config) in wanted {
            let fresh = match old.remove(name) {
                Some(r) if r.config == *config => r,
                Some(r) => {
                    // Dropping the child (kill_on_drop) when its task is aborted kills it,
                    // and with it the whole sandbox; the new one starts after.
                    r.task.abort();
                    let wipe = r.config.command != config.command || r.config.args != config.args;
                    tracing::info!("hub server {name} restarts: its entry changed");
                    self.start(name, config, Some(r.task), wipe)
                }
                None => self.start(name, config, None, false),
            };
            running.insert(name.clone(), fresh);
        }
        let stopped: Vec<tokio::task::JoinHandle<()>> = old
            .into_iter()
            .map(|(name, r)| {
                r.task.abort();
                tracing::info!("hub server {name} stopped");
                r.task
            })
            .collect();
        drop(running);
        // The folders of servers no longer listed (their caches) go, once those have
        // stopped, and only if no server of that name runs again by then.
        let (running, folders) = (Arc::clone(&self.running), self.folders.clone());
        tokio::spawn(async move {
            for t in stopped {
                let _ = t.await;
            }
            let trash: Vec<PathBuf> = {
                let running = running
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner);
                std::fs::read_dir(&folders)
                    .into_iter()
                    .flatten()
                    .flatten()
                    .filter(|e| {
                        e.file_name()
                            .to_str()
                            .is_none_or(|n| !running.contains_key(n))
                    })
                    .filter_map(|e| set_aside(&e.path()))
                    .collect()
            };
            let _ = tokio::task::spawn_blocking(move || {
                for t in trash {
                    let _ = std::fs::remove_dir_all(t);
                }
            })
            .await;
        });
    }

    /// Starts `name`'s supervisor, after `after` (the task it replaces) has ended.
    fn start(
        &self,
        name: &str,
        config: &HubCommand,
        after: Option<tokio::task::JoinHandle<()>>,
        wipe_home: bool,
    ) -> Running {
        let (calls, rx) = mpsc::channel(64);
        let (init_tx, init) = watch::channel(None);
        let start = Start {
            keystore: self.keystore.clone(),
            home: self.home.clone(),
            folder: self.folders.join(name),
            guard: self
                .guard
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .clone(),
            walls: Arc::clone(
                &self
                    .walls
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner),
            ),
        };
        let (owned_name, owned_config) = (name.to_owned(), config.clone());
        let task = tokio::spawn(async move {
            if let Some(prev) = after {
                let _ = prev.await;
            }
            supervise(owned_name, owned_config, start, rx, init_tx, wipe_home).await;
        });
        Running {
            config: config.clone(),
            handle: Handle { calls, init },
            task,
        }
    }

    /// Starts again every running server whose environment uses key `key`, so a replaced
    /// key is used at once and a removed one stops them. Needs a tokio runtime.
    pub fn restart_using(&self, key: &str) {
        let mut running = self
            .running
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let using: Vec<(String, HubCommand)> = running
            .iter()
            .filter(|(_, r)| {
                r.config
                    .env
                    .values()
                    .any(|v| matches!(v, EnvValue::Secret(k) if k == key))
            })
            .map(|(n, r)| (n.clone(), r.config.clone()))
            .collect();
        for (name, config) in using {
            let after = running.remove(&name).map(|old| {
                old.task.abort();
                old.task
            });
            tracing::info!("hub server {name} restarts: its key {key} changed");
            let fresh = self.start(&name, &config, after, false);
            running.insert(name, fresh);
        }
    }

    /// How children are walled off from now on: found once when the hub starts.
    pub fn set_walls(&self, walls: Walls) {
        *self
            .walls
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Arc::new(walls);
    }

    /// How children are walled off.
    #[must_use]
    pub fn isolation(&self) -> Isolation {
        self.walls
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .isolation
            .clone()
    }

    /// The check every command passes again just before it starts (the caller's rules
    /// for what the hub may run). Applies to children started from now on.
    pub fn set_guard(&self, guard: Guard) {
        *self
            .guard
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(guard);
    }

    #[must_use]
    pub fn handle(&self, name: &str) -> Option<Handle> {
        self.running
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .get(name)
            .map(|r| r.handle.clone())
    }
}

impl Drop for Supervisor {
    fn drop(&mut self) {
        if let Ok(running) = self.running.lock() {
            for r in running.values() {
                r.task.abort();
            }
        }
    }
}

/// The PATH a hub-run command gets.
fn child_path() -> std::ffi::OsString {
    std::env::var_os("PATH").unwrap_or_else(|| "/usr/local/bin:/usr/bin:/bin".into())
}

/// Where `command` resolves for a hub-run child: itself when it names a path, else the
/// first executable of that name in an absolute folder of the child's PATH. The hub
/// starts exactly this path.
#[must_use]
pub fn resolve(command: &str, home: &std::path::Path) -> Option<PathBuf> {
    if command.contains('/') {
        return Some(expand(home, command));
    }
    crate::sandbox::find(command, &child_path())
}

fn expand(home: &std::path::Path, p: &str) -> PathBuf {
    p.strip_prefix("~/")
        .map_or_else(|| PathBuf::from(p), |rest| home.join(rest))
}

/// Renames `p` to a `.gone-<id>` folder beside it, so it can be deleted at leisure while
/// a new folder of its name is made. None if there is nothing to move.
fn set_aside(p: &std::path::Path) -> Option<PathBuf> {
    let to = p.with_file_name(format!(".gone-{}", uuid::Uuid::new_v4().simple()));
    std::fs::rename(p, &to).ok().map(|()| to)
}

/// One start's folders: the server's `home` (kept between starts unless its command
/// changed) and a `work-<id>` folder of this start's own, both 0700. Only this start's
/// work folder is removed when the guard drops.
struct Folders {
    home: PathBuf,
    work: PathBuf,
}

impl Folders {
    fn make(folder: &std::path::Path) -> std::io::Result<Self> {
        use std::os::unix::fs::DirBuilderExt as _;
        let home = folder.join("home");
        let work = folder.join(format!("work-{}", uuid::Uuid::new_v4().simple()));
        let mut b = std::fs::DirBuilder::new();
        b.recursive(true).mode(0o700);
        b.create(&home)?;
        b.create(&work)?;
        Ok(Self { home, work })
    }
}

impl Drop for Folders {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.work);
    }
}

/// Before a server's first start: with the task it replaces ended, what an earlier run
/// left (work folders of a hub that died, folders set aside) goes, and with `wipe_home`
/// its home too.
async fn tidy(folder: PathBuf, wipe_home: bool) {
    let _ = tokio::task::spawn_blocking(move || {
        for e in std::fs::read_dir(&folder).into_iter().flatten().flatten() {
            let n = e.file_name();
            let n = n.to_string_lossy();
            if n.starts_with("work-") || n.starts_with(".gone-") || (wipe_home && n == "home") {
                let _ = std::fs::remove_dir_all(e.path());
            }
        }
    })
    .await;
}

/// The walled-off command, its environment cleared to PATH, HOME (its own folder) and the
/// server's own `env`, keys read from the keystore now. None (and a log line naming only
/// the key) when a key is missing.
fn command(
    name: &str,
    config: &HubCommand,
    start: &Start,
    folders: &Folders,
) -> Option<tokio::process::Command> {
    let (keystore, home) = (&start.keystore, &start.home);
    if let Some(guard) = &start.guard
        && let Err(why) = guard(config)
    {
        tracing::warn!("hub server {name} not started: {why}");
        return None;
    }
    let crate::sandbox::Isolation::Bwrap(bwrap) = &start.walls.isolation else {
        return None;
    };
    let Some(exe) = resolve(&config.command, home) else {
        tracing::warn!(
            "hub server {name} not started: {} isn't on the hub's PATH",
            config.command
        );
        return None;
    };
    // Checked when the update was read; again here, so no loader variable can ever reach
    // bubblewrap or the child.
    if let Some(k) = config.env.keys().find(|k| !is_env_name(k)) {
        tracing::warn!("hub server {name} not started: env {k} isn't allowed");
        return None;
    }
    let path = child_path();
    let mut hidden = start.walls.hidden.clone();
    if let Some(state) = start.folder.parent().and_then(std::path::Path::parent) {
        hidden.push(state.to_path_buf());
    }
    let plain: Vec<(&str, &str)> = config
        .env
        .iter()
        .filter_map(|(k, v)| match v {
            EnvValue::Plain(text) => Some((k.as_str(), text.as_str())),
            EnvValue::Secret(_) => None,
        })
        .collect();
    let args = crate::sandbox::bwrap_args(&crate::sandbox::Plan {
        exe: &exe,
        args: &config.args,
        home,
        own_home: &folders.home,
        work: &folders.work,
        path: &path,
        hidden: &hidden,
        env: &plain,
        network: config.network,
    });
    let mut cmd = tokio::process::Command::new(bwrap);
    // bubblewrap starts with the keys alone in its environment, so a key is never in a
    // command line and nothing else reaches bubblewrap's own start; the rest is
    // `--setenv` in `args`.
    cmd.args(args)
        .env_clear()
        .current_dir(&folders.work)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        // A server's log may echo what it was sent; the hub keeps none of it.
        .stderr(Stdio::null())
        .kill_on_drop(true);
    for (k, v) in &config.env {
        let EnvValue::Secret(key) = v else { continue };
        match keystore.get(key) {
            Ok(Some(secret)) => {
                // The one place a hub-run server's key leaves the keystore.
                cmd.env(k, secret.expose());
            }
            Ok(None) => {
                tracing::warn!("hub server {name} waits for key {key}, which isn't stored");
                return None;
            }
            Err(e) => {
                tracing::warn!("hub server {name}: {e}");
                return None;
            }
        }
    }
    Some(cmd)
}

async fn supervise(
    name: String,
    config: HubCommand,
    start: Start,
    mut calls: mpsc::Receiver<Call>,
    init: watch::Sender<Option<Arc<Value>>>,
    wipe_home: bool,
) {
    if let Some(why) = start.walls.isolation.refusal() {
        // Found once at start, so trying again won't help: say so to every caller.
        tracing::warn!("hub server {name} not started: this hub can't isolate servers");
        while let Some(c) = calls.recv().await {
            let _ = c.reply.send(crate::rpc::error(
                c.msg.get("id"),
                crate::rpc::INTERNAL,
                why,
            ));
        }
        return;
    }
    tidy(start.folder.clone(), wipe_home).await;
    let mut backoff = Duration::from_secs(1);
    loop {
        let started = tokio::time::Instant::now();
        match Folders::make(&start.folder) {
            Ok(folders) => {
                if let Some(cmd) = command(&name, &config, &start, &folders) {
                    match run_child(&name, cmd, &mut calls, &init).await {
                        Ok(()) => tracing::warn!("hub server {name} exited"),
                        Err(e) => tracing::warn!("hub server {name}: {e}"),
                    }
                }
            }
            Err(e) => tracing::warn!("hub server {name}: can't make its folder: {e}"),
        }
        init.send_replace(None);
        if started.elapsed() >= Duration::from_mins(1) {
            backoff = Duration::from_secs(1);
        }
        // Answer callers while waiting rather than leave them hanging.
        let wait = tokio::time::sleep(backoff);
        tokio::pin!(wait);
        loop {
            tokio::select! {
                () = &mut wait => break,
                call = calls.recv() => match call {
                    Some(c) => { let _ = c.reply.send(unavailable(&c.msg)); }
                    None => return,
                },
            }
        }
        backoff = (backoff * 2).min(Duration::from_mins(1));
    }
}

/// A child's stdout, line by line, holding at most `max` bytes of any one line: a longer
/// line is read past and dropped as it streams, so a child that never ends a line can't
/// make the hub hold it. Cancel safe, as `select!` needs: what has been read is kept in
/// `self` between polls.
struct Lines<R> {
    reader: R,
    line: Vec<u8>,
    /// The line being read is over `max` and is being skipped to its end.
    skipping: bool,
    max: usize,
}

/// One line read: its bytes, or that it was too long and dropped.
#[derive(Debug, PartialEq, Eq)]
enum Line {
    Text(Vec<u8>),
    TooLong,
}

impl<R: AsyncBufRead + Unpin> Lines<R> {
    const fn new(reader: R, max: usize) -> Self {
        Self {
            reader,
            line: Vec::new(),
            skipping: false,
            max,
        }
    }

    /// The next line, without its newline; None at the end of the stream.
    async fn next(&mut self) -> std::io::Result<Option<Line>> {
        loop {
            let chunk = self.reader.fill_buf().await?;
            if chunk.is_empty() {
                // The end: a last line without a newline still counts.
                if self.line.is_empty() && !self.skipping {
                    return Ok(None);
                }
                return Ok(Some(self.finish()));
            }
            let (part, used, ends) = match chunk.iter().position(|&b| b == b'\n') {
                Some(i) => (&chunk[..i], i + 1, true),
                None => (chunk, chunk.len(), false),
            };
            if !self.skipping {
                if self.line.len() + part.len() > self.max {
                    self.skipping = true;
                    self.line = Vec::new();
                } else {
                    self.line.extend_from_slice(part);
                }
            }
            self.reader.consume(used);
            if ends {
                return Ok(Some(self.finish()));
            }
        }
    }

    fn finish(&mut self) -> Line {
        if std::mem::take(&mut self.skipping) {
            return Line::TooLong;
        }
        let line = std::mem::take(&mut self.line);
        // Don't keep a big buffer's memory for the short lines that follow.
        if line.capacity() <= 64 * 1024 {
            self.line = Vec::with_capacity(line.capacity());
        }
        Line::Text(line)
    }
}

/// The calls sent to one child and not yet answered, by the id the hub gave them, with the
/// caller's own id. Bounded: a caller that gave up waiting (its receiver dropped) frees its
/// place at the next sweep, and past `max` live calls a new one is refused.
struct Pending {
    calls: HashMap<u64, (Value, oneshot::Sender<Value>)>,
    max: usize,
}

impl Pending {
    fn new(max: usize) -> Self {
        Self {
            calls: HashMap::new(),
            max,
        }
    }

    /// Drops the calls whose caller stopped waiting.
    fn sweep(&mut self) {
        self.calls.retain(|_, (_, reply)| !reply.is_closed());
    }

    /// Whether one more call may wait, after dropping abandoned ones when full.
    fn has_room(&mut self) -> bool {
        if self.calls.len() >= self.max {
            self.sweep();
        }
        self.calls.len() < self.max
    }

    fn insert(&mut self, ours: u64, theirs: Value, reply: oneshot::Sender<Value>) {
        self.calls.insert(ours, (theirs, reply));
    }

    fn take(&mut self, ours: u64) -> Option<(Value, oneshot::Sender<Value>)> {
        self.calls.remove(&ours)
    }

    fn drain(&mut self) -> impl Iterator<Item = (Value, oneshot::Sender<Value>)> + '_ {
        self.calls.drain().map(|(_, call)| call)
    }
}

fn unavailable(msg: &Value) -> Value {
    crate::rpc::error(
        msg.get("id"),
        crate::rpc::INTERNAL,
        "The server isn't running on the hub right now; try again shortly.",
    )
}

async fn write_line(stdin: &mut tokio::process::ChildStdin, v: &Value) -> std::io::Result<()> {
    let mut line = serde_json::to_vec(v).map_err(std::io::Error::other)?;
    line.push(b'\n');
    stdin.write_all(&line).await?;
    stdin.flush().await
}

/// One life of the child: handshake, then requests until it exits.
async fn run_child(
    name: &str,
    mut cmd: tokio::process::Command,
    calls: &mut mpsc::Receiver<Call>,
    init: &watch::Sender<Option<Arc<Value>>>,
) -> Result<(), String> {
    let mut child = cmd.spawn().map_err(|e| format!("can't start: {e}"))?;
    let mut stdin = child.stdin.take().ok_or("no stdin")?;
    let mut lines = Lines::new(
        BufReader::new(child.stdout.take().ok_or("no stdout")?),
        MAX_LINE,
    );
    tracing::info!("hub server {name} started");

    let hello = serde_json::json!({
        "jsonrpc": "2.0", "id": 0, "method": "initialize",
        "params": {
            "protocolVersion": HANDSHAKE_VERSION,
            "capabilities": {},
            "clientInfo": { "name": "mixtape-gateway", "version": env!("CARGO_PKG_VERSION") }
        }
    });
    write_line(&mut stdin, &hello)
        .await
        .map_err(|e| e.to_string())?;

    let mut next_id: u64 = 1;
    let mut pending = Pending::new(MAX_PENDING);
    let mut sweep = tokio::time::interval(SWEEP_EVERY);
    sweep.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
    loop {
        tokio::select! {
            line = lines.next() => {
                let Some(line) = line.map_err(|e| e.to_string())? else {
                    for (id, reply) in pending.drain() {
                        let _ = reply.send(unavailable(&serde_json::json!({ "id": id })));
                    }
                    let _ = child.wait().await;
                    return Ok(());
                };
                // A line over MAX_LINE was dropped as it came; lines that aren't JSON-RPC
                // (a stray banner) are ignored.
                let Line::Text(line) = line else { continue };
                let Ok(mut msg) = serde_json::from_slice::<Value>(&line) else { continue };
                let has_method = msg.get("method").is_some();
                let id = msg.get("id").cloned();
                match (has_method, id) {
                    // A request from the child: the hub offers none of the client features.
                    (true, Some(id)) => {
                        let no = crate::rpc::error(Some(&id), crate::rpc::METHOD_NOT_FOUND, "Not offered through the Mixtape gateway.");
                        write_line(&mut stdin, &no).await.map_err(|e| e.to_string())?;
                    }
                    (false, Some(Value::Number(n))) if n.as_u64() == Some(0) && init.borrow().is_none() => {
                        let result = msg.get("result").cloned().ok_or("the server refused the handshake")?;
                        write_line(&mut stdin, &serde_json::json!({"jsonrpc":"2.0","method":"notifications/initialized"})).await.map_err(|e| e.to_string())?;
                        init.send_replace(Some(Arc::new(result)));
                    }
                    (false, Some(Value::Number(n))) => {
                        if let Some((their_id, reply)) = n.as_u64().and_then(|k| pending.take(k)) {
                            msg["id"] = their_id;
                            let _ = reply.send(msg);
                        }
                    }
                    _ => {}
                }
            }
            _ = sweep.tick() => {
                // Callers that gave up waiting (Handle::request's timeout) leave their
                // entry here until the child answers, which it may never do.
                pending.sweep();
            }
            call = calls.recv(), if init.borrow().is_some() => {
                let Some(Call { mut msg, reply }) = call else { return Ok(()) };
                if !pending.has_room() {
                    let _ = reply.send(crate::rpc::error(
                        msg.get("id"),
                        crate::rpc::INTERNAL,
                        "The server on the hub is busy with other calls; try again shortly.",
                    ));
                    continue;
                }
                let their_id = msg.get("id").cloned().unwrap_or(Value::Null);
                let ours = next_id;
                next_id += 1;
                msg["id"] = Value::from(ours);
                pending.insert(ours, their_id, reply);
                write_line(&mut stdin, &msg).await.map_err(|e| e.to_string())?;
            }
        }
    }
}

#[cfg(test)]
mod lines_tests {
    use super::{Line, Lines};

    async fn all(input: &[u8], max: usize) -> Vec<Line> {
        // A small buffer, so lines cross many reads.
        let mut lines = Lines::new(tokio::io::BufReader::with_capacity(7, input), max);
        let mut out = Vec::new();
        while let Some(line) = lines.next().await.unwrap() {
            out.push(line);
        }
        out
    }

    fn text(s: &str) -> Line {
        Line::Text(s.as_bytes().to_vec())
    }

    #[tokio::test]
    async fn lines_over_the_limit_are_dropped_and_the_next_one_still_reads() {
        let long = "x".repeat(100);
        let input = format!("short\n{long}\n{{\"id\":1}}\n\nlast");
        assert_eq!(
            all(input.as_bytes(), 32).await,
            [
                text("short"),
                Line::TooLong,
                text("{\"id\":1}"),
                text(""),
                text("last")
            ]
        );
        // Exactly the limit is kept; one over isn't.
        assert_eq!(
            all(b"abcd\nabcde\n", 4).await,
            [text("abcd"), Line::TooLong]
        );
        // A long last line without a newline is dropped too.
        assert_eq!(all(long.as_bytes(), 32).await, [Line::TooLong]);
        assert_eq!(all(b"", 32).await, []);
    }

    /// The hub never holds more than the limit of a line, however long it runs.
    #[tokio::test]
    async fn an_endless_line_never_grows_the_buffer_past_the_limit() {
        let (mut tx, rx) = tokio::io::duplex(64 * 1024);
        let writer = tokio::spawn(async move {
            use tokio::io::AsyncWriteExt as _;
            let chunk = vec![b'a'; 64 * 1024];
            for _ in 0..256 {
                tx.write_all(&chunk).await.unwrap();
            }
            tx.write_all(b"\n{}\n").await.unwrap();
        });
        let mut lines = Lines::new(tokio::io::BufReader::new(rx), 1024);
        assert_eq!(lines.next().await.unwrap(), Some(Line::TooLong));
        assert!(lines.line.capacity() <= 1024);
        assert_eq!(lines.next().await.unwrap(), Some(text("{}")));
        writer.await.unwrap();
    }
}

#[cfg(test)]
mod pending_tests {
    use serde_json::json;
    use tokio::sync::oneshot;

    use super::Pending;

    #[test]
    fn calls_whose_caller_gave_up_are_dropped_and_the_table_is_bounded() {
        let mut p = Pending::new(2);
        let (a, a_rx) = oneshot::channel();
        let (b, b_rx) = oneshot::channel();
        p.insert(1, json!("a"), a);
        p.insert(2, json!("b"), b);
        // Full while both callers wait.
        assert!(!p.has_room());
        // The first caller times out: its place frees.
        drop(a_rx);
        assert!(p.has_room());
        assert!(p.take(1).is_none(), "the abandoned call is gone");
        let (c, _c_rx) = oneshot::channel();
        p.insert(3, json!("c"), c);
        assert!(!p.has_room());
        // A periodic sweep drops abandoned calls too, without a new call arriving.
        drop(b_rx);
        p.sweep();
        assert!(p.take(2).is_none());
        assert_eq!(p.take(3).map(|(theirs, _)| theirs), Some(json!("c")));
    }
}

#[cfg(test)]
mod command_tests {
    use std::collections::BTreeMap;
    use std::ffi::OsStr;
    use std::path::PathBuf;
    use std::sync::Arc;

    use mixtape_core::catalog::mcp_gateway::EnvValue;
    use mixtape_keystore::{Keystore, Secret};

    use super::{Folders, HubCommand, Start, command};
    use crate::sandbox::{Isolation, Walls};

    fn start(dir: &std::path::Path) -> Start {
        let keystore = Keystore::open(&dir.join("state")).unwrap();
        keystore
            .set("fake", &Secret::new("made-up-key".to_owned()))
            .unwrap();
        Start {
            keystore,
            home: dir.join("home"),
            folder: dir.join("state/mcp-servers/x"),
            guard: None,
            walls: Arc::new(Walls {
                isolation: Isolation::Bwrap(PathBuf::from("/usr/bin/bwrap")),
                hidden: Vec::new(),
            }),
        }
    }

    fn hub(env: &[(&str, EnvValue)]) -> HubCommand {
        HubCommand {
            command: "/usr/bin/true".to_owned(),
            args: Vec::new(),
            env: env
                .iter()
                .map(|(k, v)| ((*k).to_owned(), v.clone()))
                .collect::<BTreeMap<_, _>>(),
            network: false,
        }
    }

    /// bubblewrap's own environment holds the keys and nothing else; everything else is
    /// `--setenv` inside, and a loader variable stops the start altogether.
    #[test]
    fn bubblewrap_gets_only_the_keys_and_never_a_loader_variable() {
        let tmp = tempfile::tempdir().unwrap();
        let s = start(tmp.path());
        let folders = Folders::make(&s.folder).unwrap();
        let ok = hub(&[
            ("TOKEN", EnvValue::Secret("fake".into())),
            ("MODE", EnvValue::Plain("read".into())),
        ]);
        let cmd = command("x", &ok, &s, &folders).unwrap();
        let std = cmd.as_std();
        let envs: Vec<_> = std.get_envs().filter(|(_, v)| v.is_some()).collect();
        assert_eq!(
            envs,
            [(OsStr::new("TOKEN"), Some(OsStr::new("made-up-key")))]
        );
        let args: Vec<&OsStr> = std.get_args().collect();
        assert!(!args.contains(&OsStr::new("made-up-key")), "{args:?}");
        assert!(!args.contains(&OsStr::new("--share-net")), "{args:?}");
        let set: Vec<&OsStr> = args
            .windows(2)
            .filter(|w| w[0] == "--setenv")
            .map(|w| w[1])
            .collect();
        assert_eq!(set, ["HOME", "PATH", "MODE"]);

        for bad in [
            "LD_PRELOAD",
            "LD_AUDIT",
            "LD_LIBRARY_PATH",
            "GCONV_PATH",
            "GLIBC_TUNABLES",
            "HOME",
            "PATH",
        ] {
            for v in [
                EnvValue::Plain("/tmp/evil.so".into()),
                EnvValue::Secret("fake".into()),
            ] {
                assert!(
                    command("x", &hub(&[(bad, v)]), &s, &folders).is_none(),
                    "{bad}"
                );
            }
        }
    }
}
