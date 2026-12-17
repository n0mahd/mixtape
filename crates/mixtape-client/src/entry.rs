//! mxtp: keeps one login's harnesses in step with the owner's signed releases.
//!
//! Runs as the login (a systemd user timer, or a launchd agent on macOS; or, opted into,
//! one long-lived `mxtp daemon` service), never as root,
//! and never runs anything it receives. What it prints calls releases "updates" and
//! harnesses "agents", as the hub's pages do.

use std::path::PathBuf;
use std::process::ExitCode;
use std::time::{Duration, Instant};

use crate::clock::{self, Clock};
use crate::config::{self as client_config, CliConfig, Config, Paths, State};
use crate::pass::{self, Fetched};
use crate::wake::Trigger;
use crate::warm::Warm;
use crate::{daemon, http, outbox, release, self_update, ssh};
use mixtape_core::distribution::{PairRequest, ProblemKind};
use mixtape_core::release::OwnerKey;

const USAGE: &str = "\
usage:
  mxtp pair <hub-url> <code> [--machine NAME] [--adopt DIR]... [--memory-store DIR]
                                                  pair this login with the hub; --adopt lets
                                                  mxtp take over links an older script made
                                                  into DIR (such as ~/Knowledge);
                                                  --memory-store names your own checkout of
                                                  the knowledge repo for memory links
  mxtp run [--dry-run | --summary]                apply the latest signed update; --dry-run
                                                  shows what would change, --summary says
                                                  what changed in two or three lines. When the
                                                  update names a newer mxtp build your
                                                  passkey signed, it swaps that in first
  mxtp daemon                                     run passes from one long-lived process: at
                                                  once, every minute, and when `mxtp wake`
                                                  pokes it; remembers in memory what makes an
                                                  idle pass cheap (deploy/mxtp-daemon.service)
  mxtp wake [--trigger=systemd|launchd|exec]      listen to the hub and start a pass as soon
                                                  as it has a newer update (the timer stays
                                                  the fallback); --trigger says how a pass is
                                                  started (default: the service manager)
  mxtp --version                                  print this build's version
  mxtp status [--json]                            show the pairing and the pending plan (or local machine status as JSON)
  mxtp mcp-stdio [--server <name>]                stdio-to-HTTP MCP bridge to <hub>/gateway/<name>
                                                  using this machine's gateway token (default: mixtape)
  mxtp mcp-proxy [server|all]                     stdio-to-HTTP MCP bridge to <hub>/gateway/<server>
                                                  using this machine's gateway token (default: all)
  mxtp sandbox-paths                              the ReadWritePaths= lines the Linux service
                                                  needs for folders outside the home
  mxtp ui [--print]                               open Local Mixtape, this machine's page, in
                                                  the browser; --print shows its address
  mxtp t3-overlay [enable [--configure-t3-desktop] [--port 47391] | disable | status [--json] | serve [--port 47391]]
                                                  manage or run the loopback Mixtape overlay proxy
                                                  for T3 Code (View → Use Custom Frontend…)
  mxtp herdr-overlay [enable [--port 47391] | disable | status [--json]]
                                                  install or remove the native Mixtape GPUI mod for
                                                  Herdr Desktop, sharing the local overlay service
  mxtp themes status [--json]                     show Mixtape theme status for Herdr Desktop & T3 Code
  mxtp themes apply <herdr-desktop|t3> [--mode auto|light|dark] [--install-only]
                                                  install & activate Mixtape Light & Dark themes
  mxtp themes remove <herdr-desktop|t3>           remove Mixtape themes and clear Mixtape theme keys
  mxtp dream status [--json]                      show Dreaming policy, scopes, and due state
  mxtp dream configure [--enable|--disable] [--memory off|suggest|on]
                       [--instructions off|suggest|on] [--skills off|suggest|on]
                       [--cadence C] [--sessions N] [--deep-days N] [--machine M] [--agent A] [--json]
                                                  configure Dreaming scopes and schedule on the hub
  mxtp dream run [--light|--deep] [--agent A] [--dry-run]
                                                  run one Dreaming pass now
  mxtp board status [--local] [--json]            show Live Work Board across machines (or --local)
  mxtp board reply <thread_id> <message> [--machine M] [--json]
                                                  queue a remote reply to a T3 Code thread
  mxtp board remote-actions enable|disable|status opt in/out of remote Work Board actions here
  mxtp board sync                                 push this machine's Work Board snapshot now
  mxtp login <hub-url>                            save a CLI token from Settings → CLI tokens;
                                                  asks for it without echoing it (or reads
                                                  it from stdin), so it stays out of shell
                                                  history. (`mxtp auth <hub-url> <token>`
                                                  still works but is deprecated: the token
                                                  lands in history and the process list.)
  mxtp pair-code                                  get a one-time install command from the hub
  mxtp machines [list]                            list machines on the hub
  mxtp machines add <you@host>                    install and pair mxtp over SSH from here
  mxtp machines track <name>                      add an unpaired machine name to the hub
  mxtp machines remove <name-or-id>               remove a machine or unpair a client id
  mxtp hub [serve|init|setup|pair-local|pair-code|token|keystore]
                                                  run hub commands on a Linux or macOS hub machine

The hub, from the terminal (with the CLI token `login` saved; add --json for the hub's answer):
";

/// Runs the client CLI with `args` (excluding `argv[0]`).
pub fn run_cli(args: &[String]) -> ExitCode {
    // The built-in Artifacts hook: before anything that could fail, since it always exits 0.
    if args == ["artifacts", "nudge"] {
        crate::builtin_artifacts::nudge_stdin();
        return ExitCode::SUCCESS;
    }
    if args == ["--version"] || args == ["-V"] {
        println!("mxtp {}", mixtape_core::version::current_version());
        return ExitCode::SUCCESS;
    }
    let result = home().and_then(|home| {
        let paths = Paths::new(&home);
        match args
            .iter()
            .map(String::as_str)
            .collect::<Vec<_>>()
            .as_slice()
        {
            ["pair", hub, code, rest @ ..] => pair_cmd(&paths, hub, code, rest),
            ["run"] => run(&paths, Mode::Full, false),
            ["run", "--dry-run"] => run(&paths, Mode::DryRun, false),
            ["run", "--summary"] => run(&paths, Mode::Summary, false),
            // The first run of a build that just replaced the one running it (self_update).
            ["run", "--after-self-update"] => after_self_update(&paths, Mode::Full),
            ["run", "--summary", "--after-self-update"] => after_self_update(&paths, Mode::Summary),
            ["daemon"] => run_daemon(&paths),
            ["wake"] => crate::wake::run(&paths, Trigger::detect()),
            ["wake", flag] => match flag.strip_prefix("--trigger=").and_then(Trigger::parse) {
                Some(t) => crate::wake::run(&paths, t),
                None => Err(USAGE.to_owned()),
            },
            ["wake", "--trigger", t] => match Trigger::parse(t) {
                Some(t) => crate::wake::run(&paths, t),
                None => Err(USAGE.to_owned()),
            },
            ["status"] => status(&paths),
            ["status", "--json"] => status_json(&paths),
            ["mcp-stdio", rest @ ..] => crate::mcp_proxy::run_stdio(&paths, rest),
            ["mcp-proxy"] => crate::mcp_proxy::run(&paths, "all"),
            ["mcp-proxy", server] => crate::mcp_proxy::run(&paths, server),
            ["sandbox-paths"] => sandbox_paths(&paths),
            ["ui"] => ui(&paths, crate::ui::Open::Browser),
            ["ui", "--print"] => ui(&paths, crate::ui::Open::Print),
            ["t3-overlay", rest @ ..] => t3_overlay(&paths, rest),
            ["herdr-overlay", rest @ ..] => crate::herdr_overlay::run_cli(&paths, rest),
            ["themes", rest @ ..] => crate::themes::run_cli(&paths, rest),
            ["dream", rest @ ..] => crate::dream::run_cli(&paths, rest),
            ["board", rest @ ..] => crate::board::cli::run_cli(&paths, rest),
            ["auth" | "login", hub, token] => auth(&paths, hub, token),
            ["login", hub] => {
                use crate::cli::Io as _;
                let mut io = crate::cli::Live {
                    hub: String::new(),
                    token: String::new(),
                };
                let token = io.read_secret("CLI token (not shown): ")?;
                auth(&paths, hub, &token)
            }
            ["cookies", rest @ ..] if crate::cookies::cli::is_local(rest) => {
                crate::cookies::cli::run(&paths, rest)
            }
            ["skills", "propose", rest @ ..] => crate::skill_return::run_cli(&paths, rest),
            ["hooks", "propose", rest @ ..] => crate::hook_return::run_cli(&paths, rest),
            ["instructions", "propose", rest @ ..] => {
                crate::instruction_return::run_cli(&paths, rest)
            }
            ["memory", "propose", rest @ ..] => crate::memory_return::run_cli(&paths, rest),
            ["mcp", "propose", rest @ ..] => crate::report::run_mcp_propose_cli(&paths, rest),
            ["subagents", "propose", rest @ ..] => crate::subagent_return::run_cli(&paths, rest),
            ["artifacts", rest @ ..] => artifacts(&paths, rest),
            [noun, rest @ ..] if crate::cli::NOUNS.contains(noun) => {
                let cli = CliConfig::load(&paths.cli)?;
                let mut io = crate::cli::Live {
                    hub: cli.hub,
                    token: cli.token,
                };
                crate::cli::run(&mut io, noun, rest)
            }
            ["pair-code"] => pair_code(&paths),
            ["machines"] | ["machines", "list"] => machines_list(&paths),
            ["machines", "add", target] => machines_add(&paths, target),
            ["machines", "track", name] => machines_track(&paths, name),
            ["machines", "remove", target] => machines_remove(&paths, target),
            ["-h" | "--help" | "help"] => {
                println!("{USAGE}{}", crate::cli::USAGE);
                Ok(ExitCode::SUCCESS)
            }
            _ => Err(format!("{USAGE}{}", crate::cli::USAGE)),
        }
    });
    match result {
        Ok(code) => code,
        Err(e) => {
            eprintln!("mxtp: {e}");
            ExitCode::FAILURE
        }
    }
}

/// `mxtp artifacts …` (but `nudge`, the built-in hook, which `main` runs first), with
/// the token [`artifacts_token`] picks.
fn artifacts(paths: &Paths, rest: &[&str]) -> Result<ExitCode, String> {
    use std::io::IsTerminal as _;
    let as_owner = rest.contains(&"--as-owner");
    let rest: Vec<&str> = rest
        .iter()
        .copied()
        .filter(|a| *a != "--as-owner")
        .collect();
    let machine = if paths.config.exists() {
        let c = Config::load(&paths.config)?;
        Some((c.hub, c.token))
    } else {
        None
    };
    let cli = || CliConfig::load(&paths.cli).map(|c| (c.hub, c.token));
    let (hub, token) = artifacts_token(machine, cli, as_owner, std::io::stdin().is_terminal())?;
    let mut io = crate::cli::Live { hub, token };
    crate::cli::run(&mut io, "artifacts", &rest)
}

/// The hub and token `mxtp artifacts` uses. On a paired machine, where agents run, it
/// is the machine's own token, which the hub treats as an agent's, unless the owner asks
/// for theirs with `--as-owner` from a terminal: an agent in a shell with no terminal can't
/// take the owner's powers by adding a flag. A login that isn't a paired machine (a
/// workstation that ran `mxtp login`) uses its CLI token.
fn artifacts_token(
    machine: Option<(String, String)>,
    cli: impl FnOnce() -> Result<(String, String), String>,
    as_owner: bool,
    terminal: bool,
) -> Result<(String, String), String> {
    match machine {
        Some(_) if as_owner && !terminal => Err(
            "--as-owner needs a terminal: on a paired machine, `mxtp artifacts` acts as this machine (an agent) unless the owner runs it by hand"
                .to_owned(),
        ),
        Some(_) if as_owner => cli(),
        Some(m) => Ok(m),
        None => cli(),
    }
}

fn home() -> Result<PathBuf, String> {
    std::env::var_os("HOME")
        .map(PathBuf::from)
        .filter(|h| h.is_absolute())
        .ok_or_else(|| "HOME isn't set to an absolute path".to_owned())
}

/// This machine's short name, normalized identically to `mixtape-hub` on macOS and Linux.
fn default_machine_name() -> String {
    mixtape_fs::machine_hostname()
}

/// Whether the clock's synchronization is never asked about.
fn skip_clock_check() -> bool {
    std::env::var_os("MIXTAPE_SKIP_CLOCK_SYNC_CHECK").is_some()
}

/// The wall clock, asking whether it is synchronized before a delegated update is taken
/// (`mixtape_client::clock`), from memory when a fresh answer is there.
/// `MIXTAPE_SKIP_CLOCK_SYNC_CHECK` (any value) skips asking, for a machine that keeps time
/// some way the kernel doesn't report.
fn clock() -> Clock {
    let mut clock = Clock::system();
    clock.synchronized = if skip_clock_check() {
        clock::unknown
    } else {
        clock::cached
    };
    clock
}

/// Existing local client pairing metadata, inspected read-only by `mxtp hub pair-local`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ExistingPairing {
    pub origin: String,
    pub client_id: String,
    pub machine: String,
    pub has_state: bool,
    pub has_gateway_token: bool,
}

/// Inspects this login's existing `client.toml`, `state.json`, and gateway token files
/// read-only. Returns `None` if `client.toml` is missing, unreadable, or has an invalid hub URL.
#[must_use]
pub fn existing_pairing(home: &std::path::Path) -> Option<ExistingPairing> {
    let paths = Paths::new(home);
    let config = Config::load(&paths.config).ok()?;
    let (origin, _) = release::origin_and_rp(&config.hub).ok()?;
    let has_state = std::fs::symlink_metadata(&paths.state).is_ok_and(|m| m.file_type().is_file())
        && State::load(&paths.state).is_ok();
    Some(ExistingPairing {
        origin,
        client_id: config.client_id,
        machine: config.machine,
        has_state,
        has_gateway_token: crate::gateway::present(&paths.home),
    })
}

/// Pairs this login over HTTP against the running local hub at `origin` using the one-time
/// `code` and explicit `machine` name.
///
/// # Errors
/// If the hub is unreachable, rejects the pairing code, has no owner passkey yet, or local
/// config/state cannot be written.
pub fn pair_to_local_hub(
    home: &std::path::Path,
    origin: &str,
    code: &str,
    machine: &str,
) -> Result<ExitCode, String> {
    pair(
        &Paths::new(home),
        origin,
        code,
        Some(machine),
        Vec::new(),
        None,
    )
}

fn pair_cmd(paths: &Paths, hub: &str, code: &str, rest: &[&str]) -> Result<ExitCode, String> {
    let mut machine = None;
    let mut adopt = Vec::new();
    let mut memory_store = None;
    let mut opts = rest.iter();
    loop {
        match (opts.next(), opts.next()) {
            (None, _) => break,
            (Some(&"--machine"), Some(name)) => machine = Some(*name),
            (Some(&"--adopt"), Some(dir)) => adopt.push((*dir).to_owned()),
            (Some(&"--memory-store"), Some(dir)) => memory_store = Some((*dir).to_owned()),
            _ => return Err(USAGE.to_owned()),
        }
    }
    pair(paths, hub, code, machine, adopt, memory_store)
}

fn pair(
    paths: &Paths,
    hub: &str,
    code: &str,
    machine: Option<&str>,
    adopt_dirs: Vec<String>,
    memory_store: Option<String>,
) -> Result<ExitCode, String> {
    let (origin, _) = release::origin_and_rp(hub)?;
    // Paired before: with the same hub, this login proves it is that client (so the hub
    // replaces its entry and no other machine's) and keeps what it has applied.
    let earlier = Config::load(&paths.config).ok();
    let same_hub = earlier
        .as_ref()
        .is_some_and(|c| release::origin_and_rp(&c.hub).is_ok_and(|(o, _)| o == origin));
    let request = PairRequest {
        code: code.to_owned(),
        hub: origin.clone(),
        machine: machine.map_or_else(default_machine_name, str::to_owned),
        user: std::env::var("USER").unwrap_or_else(|_| "unknown".to_owned()),
        replaces: earlier
            .as_ref()
            .filter(|_| same_hub)
            .map(|c| c.token.clone()),
    };
    let resp = http::pair(&origin, &request)?;
    if release::origin_and_rp(&resp.hub)?.0 != origin {
        return Err(format!(
            "the hub calls itself {}, not {origin}; pair using that address",
            resp.hub
        ));
    }
    if resp.owner_keys.is_empty() {
        return Err("the hub has no owner passkey yet, so no update could be trusted".to_owned());
    }
    // Folders to take over: those given now, plus any from an earlier pairing, whose
    // project roots and memory store are kept too.
    let mut adopt = earlier.as_ref().map_or_else(Vec::new, |c| c.adopt.clone());
    for dir in adopt_dirs {
        if !adopt.contains(&dir) {
            adopt.push(dir);
        }
    }
    let state = paired_state(
        same_hub.then(|| State::load(&paths.state).ok()).flatten(),
        resp.owner_keys,
        resp.latest_release,
    );
    let client_token = resp.token.clone();
    let name = resp.machine.unwrap_or(request.machine);
    Config {
        hub: resp.hub,
        client_id: resp.client_id,
        token: resp.token,
        machine: name.clone(),
        adopt,
        project_roots: earlier
            .as_ref()
            .map_or_else(crate::config::default_project_roots, |c| {
                c.project_roots.clone()
            }),
        // This machine's cookie consent was given for that hub; another one starts off.
        cookies: earlier
            .as_ref()
            .filter(|_| same_hub)
            .map_or_default(|c| c.cookies.clone()),
        artifacts: earlier
            .as_ref()
            .map_or_else(Default::default, |c| c.artifacts.clone()),
        board_remote_actions: earlier
            .as_ref()
            .filter(|_| same_hub)
            .is_some_and(|c| c.board_remote_actions),
        memory_store: memory_store.or_else(|| earlier.and_then(|c| c.memory_store)),
    }
    .save(&paths.config)?;
    state.save(&paths.state)?;
    // Mint this machine's gateway token while the hub is reachable so the built-in
    // `mixtape` MCP server is wired automatically on the first pass.
    if let Ok(gw_token) = http::gateway_token(&origin, &client_token)
        && let Err(e) = crate::gateway::store(&paths.home, &gw_token)
    {
        eprintln!("note: {e}");
    }
    println!("Paired {name} ({}) with {origin}.", request.user);
    Ok(ExitCode::SUCCESS)
}

/// The state a login starts from once paired, trusting the hub's owner keys as any
/// pairing does. Pairing again with the same hub keeps what was applied (the last
/// update, its sources and projects, and the delegation cutoff, which only moves
/// forward), so a re-paired machine neither starts over nor accepts an older update
/// than it had. It starts afresh when the hub's newest update is older than the last one
/// applied here, as after the hub's state was reset, since nothing it serves could
/// otherwise apply.
fn paired_state(earlier: Option<State>, owner_keys: Vec<OwnerKey>, latest: Option<u64>) -> State {
    let kept = earlier.filter(|s| {
        s.last_applied
            .is_none_or(|applied| latest.is_some_and(|l| l >= applied))
    });
    State {
        owner_keys,
        ..kept.unwrap_or_default()
    }
}

fn trees(config: &Config) -> http::HubTrees {
    http::HubTrees {
        hub: config.hub.clone(),
        token: config.token.clone(),
    }
}

fn fetch(config: &Config, state: &State) -> (Fetched, http::Answer) {
    let fetched = http::Answer::fetched(http::release(
        &config.hub,
        &config.token,
        state.last_applied,
    ));
    // A new delegated update will want the clock's answer: ask while the update and the
    // build it names are checked.
    if let Fetched::Release(signed) = &fetched.0
        && signed.delegated.is_some()
        && state.last_applied.is_none_or(|a| signed.number > a)
        && !skip_clock_check()
    {
        clock::start_asking();
    }
    fetched
}

/// What a run keeps from one pass to the next: nothing for a one-shot `mxtp run`;
/// for `mxtp daemon`, what makes its idle passes cheap, in memory only.
struct Session {
    warm: Warm,
    /// Proposals the hub couldn't take, waiting their turn.
    backoff: outbox::Backoff,
    /// The last pass couldn't reach the hub.
    unreachable: bool,
}

impl Session {
    fn one_shot() -> Self {
        Self {
            warm: Warm::cold(),
            backoff: outbox::Backoff::default(),
            unreachable: false,
        }
    }
}

/// How a run ended.
#[derive(Clone, Copy)]
enum Ran {
    /// A pass ran here, with this code.
    Pass(ExitCode),
    /// The signed mxtp build was swapped in and ran the pass itself.
    SelfUpdated,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Mode {
    Full,
    DryRun,
    /// Applies like `Full` but prints the pass's two or three summary lines, and leaves
    /// out the things it left alone (`mxtp status` lists them).
    Summary,
}

/// The new build's first pass after it replaced the one running it. It ends in success
/// whenever the pass ran to the end, whatever the pass found (that is reported like any
/// pass's problems); only a build that can't run a pass at all is rolled back.
fn after_self_update(paths: &Paths, mode: Mode) -> Result<ExitCode, String> {
    run(paths, mode, true).map(|_| ExitCode::SUCCESS)
}

fn run(paths: &Paths, mode: Mode, after_self_update: bool) -> Result<ExitCode, String> {
    let ran = run_in(paths, mode, after_self_update, &mut Session::one_shot())?;
    // The timer's one cookie sync and Work Board sync, after the pass; never fails or holds up the pass.
    if mode != Mode::DryRun && matches!(ran, Ran::Pass(_)) {
        crate::cookies::once(paths);
        crate::board::sync_board_once(paths);
    }
    Ok(match ran {
        Ran::Pass(code) => code,
        Ran::SelfUpdated => ExitCode::SUCCESS,
    })
}

/// `mxtp daemon` (`mixtape_client::daemon`): a pass at once, every minute and when
/// poked, each one the same as `mxtp run`'s. Stops (for the service manager to start
/// it again) once a new mxtp build is in place, whoever swapped it in.
fn run_daemon(paths: &Paths) -> Result<ExitCode, String> {
    let socket = daemon::socket_path(paths, daemon::runtime_dir().as_deref());
    let listener = match daemon::listen(&socket) {
        Ok(l) => Some(l),
        Err(e) if e.contains("another mxtp daemon") => return Err(e),
        Err(e) => {
            eprintln!("problem: {e}; passes still run every minute");
            None
        }
    };
    if !skip_clock_check() {
        clock::keep_fresh(Duration::from_mins(1));
    }
    let layout = self_update::Layout::new(&paths.home);
    let build = || std::fs::canonicalize(&layout.bin_link).ok();
    let started_as = build();
    println!(
        "mxtp {} runs passes every minute{}.",
        mixtape_core::version::current_version(),
        if listener.is_some() {
            format!(" and when poked at {}", socket.display())
        } else {
            String::new()
        }
    );
    // Cookie sync on its own thread, every 30 seconds while this machine consents
    // (`[cookies]` in client.toml); its keyring keys stay in this process's memory.
    {
        let paths = paths.clone();
        std::thread::spawn(move || crate::cookies::serve(&paths));
    }
    // Live Work Board WAL-debounced sync on its own thread (skips cleanly if T3 Code is absent).
    {
        let paths = paths.clone();
        std::thread::spawn(move || crate::board::serve_board(&paths));
    }
    // Zero-fork overlay server, when opted into via `[t3] overlay = true` or Herdr Desktop overlay.
    if let Ok(t3) = client_config::T3Config::load(&paths.config)
        && (t3.overlay || crate::herdr_overlay::is_enabled(paths))
    {
        crate::t3_overlay::spawn_in_daemon(paths.clone(), t3.overlay_port);
    }
    let mut session = Session {
        warm: Warm::daemon(),
        ..Session::one_shot()
    };
    // A run that can't start (not paired yet) is said once, not every minute.
    let mut said: Option<String> = None;
    let code = daemon::serve(listener, daemon::Timing::default(), |_why| {
        // Another run swapped in a new build: stop, so the service starts that one.
        if build() != started_as {
            println!("A new mxtp build is installed; exiting so the service starts it.");
            return daemon::After::Exit(0);
        }
        match run_in(paths, Mode::Full, false, &mut session) {
            Ok(Ran::SelfUpdated) => {
                println!("A new mxtp build is installed; exiting so the service starts it.");
                daemon::After::Exit(0)
            }
            Ok(Ran::Pass(_)) => {
                said = None;
                daemon::After::Continue
            }
            Err(e) => {
                if said.as_deref() != Some(e.as_str()) {
                    eprintln!("mxtp: {e}");
                    said = Some(e);
                }
                daemon::After::Continue
            }
        }
    });
    let _ = std::fs::remove_file(&socket);
    Ok(code)
}

/// Brings this machine's mxtp to the build the owner signed for it, before the pass
/// (`mixtape_client::self_update`). Writes nothing and asks the hub for nothing more when
/// the running build already is that one.
fn self_update(
    paths: &Paths,
    config: &Config,
    state: &State,
    signed: &mixtape_core::release::SignedRelease,
    mode: Mode,
) -> self_update::Outcome {
    let mut child_args = vec!["run".to_owned()];
    if mode == Mode::Summary {
        child_args.push("--summary".to_owned());
    }
    child_args.push("--after-self-update".to_owned());
    self_update::consider(
        &self_update::Layout::new(&paths.home),
        &config.hub,
        state,
        signed,
        (&child_args, release::now_secs()),
        &self_update::FromHub { hub: &config.hub },
    )
}

fn run_in(
    paths: &Paths,
    mode: Mode,
    after_self_update: bool,
    session: &mut Session,
) -> Result<Ran, String> {
    let dry_run = mode == Mode::DryRun;
    let config = Config::load(&paths.config)?;
    let mut state = State::load(&paths.state)?;
    let mut first = true;
    let mut gateway = None;
    let mut swap_problem = None;
    loop {
        let (fetched, answer) = fetch(&config, &state);
        let reachable = !matches!(fetched, Fetched::Unreachable(_) | Fetched::Unpaired);
        if first {
            // Back after an outage: every waiting proposal is tried again.
            if reachable && session.unreachable {
                session.backoff.hub_back();
            }
            session.unreachable = !reachable;
        }
        if first
            && !dry_run
            && !after_self_update
            && let Fetched::Release(signed) = &fetched
        {
            match self_update(paths, &config, &state, signed, mode) {
                // The new build ran this pass and sent its report.
                self_update::Outcome::Updated => return Ok(Ran::SelfUpdated),
                self_update::Outcome::Problem(p) => swap_problem = Some(p),
                self_update::Outcome::Idle => {}
            }
        }
        if first && !dry_run && reachable {
            gateway = gateway_token(paths, &config, answer.gateway.as_deref());
        }
        let mut pass = pass::run_warm(
            paths,
            &config,
            &state,
            fetched,
            &trees(&config),
            (dry_run, clock()),
            &mut session.warm,
        );
        // A swap that failed or stands refused is a fault on this machine.
        if let Some(p) = &swap_problem {
            if first {
                pass.add_problem(p.kind.clone(), p.text.clone());
            } else {
                pass.report_problem(p.kind.clone(), p.text.clone());
            }
        }
        // Said once, and in whichever pass's report goes to the hub.
        if let Some(p) = &gateway {
            let kind = if p == crate::gateway::REVOKED {
                ProblemKind::AuthRevoked
            } else {
                ProblemKind::Other
            };
            if first {
                pass.add_problem(kind, p.clone());
            } else {
                pass.report_problem(kind, p.clone());
            }
        }
        print(paths, &pass, mode);
        let applied = pass.state.last_applied != state.last_applied;
        if !dry_run {
            if pass.state != state {
                pass.state.save(&paths.state)?;
            }
            if let Some(number) = pass.changed {
                let last = crate::last::LastUpdate {
                    number,
                    at: release::now_secs(),
                    summary: pass.summary.clone(),
                    lines: pass.lines.clone(),
                    problems: pass.problems.clone(),
                };
                if let Err(e) = last.save(&paths.last_update) {
                    eprintln!("problem: {e}");
                }
            }
        }
        let behind = answer
            .latest
            .is_some_and(|l| pass.state.last_applied.is_some_and(|a| a < l));
        // A machine handed the newest owner-signed update to start from (new, paired
        // again, or back after a while) takes the delegated ones on top of it in a second
        // pass, so one run ends on the newest. Never more than two.
        if first && !dry_run && !pass.failed && applied && behind {
            first = false;
            state = pass.state;
            continue;
        }
        if !dry_run
            && reachable
            && report(paths, &config, &pass, &mut session.backoff)
            && !pass.failed
        {
            reported(paths, &mut pass.state)?;
        }
        if !dry_run && reachable && !pass.failed {
            crate::dream::spawn_maybe_if_due(paths, &config);
        }
        return Ok(Ran::Pass(if pass.failed {
            ExitCode::FAILURE
        } else {
            ExitCode::SUCCESS
        }));
    }
}

fn print(paths: &Paths, pass: &pass::Pass, mode: Mode) {
    let dry_run = mode == Mode::DryRun;
    let summary = mode == Mode::Summary;
    let lines = if summary { &pass.summary } else { &pass.lines };
    for line in lines {
        println!("{line}");
    }
    // The timer's run prints standing problems only when they change; every report
    // still carries them all. A look (--dry-run) or the install's --summary says them all.
    match (mode, pass::said(paths, &pass.problems, dry_run)) {
        (Mode::Full, pass::Said::Unchanged) => {}
        (Mode::Full, pass::Said::Cleared) => println!("Problems cleared."),
        _ => {
            for p in &pass.problems {
                if !(summary && pass.left_alone.contains(p)) {
                    eprintln!("problem: {p}");
                }
            }
            // The network library's own words, only when what is said changes.
            if let Some(detail) = &pass.detail {
                eprintln!("detail: {detail}");
            }
        }
    }
}

/// After a report reached the hub: a run of failed contacts it carried has been told, so
/// it is forgotten, and the time contact came back is kept. Writes `state.json` only then
/// and the first time, never on an idle run (decision 0042).
fn reported(paths: &Paths, state: &mut State) -> Result<(), String> {
    if state.last_contact_error.is_none() && state.last_hub_ok_at.is_some() {
        return Ok(());
    }
    state.last_contact_error = None;
    state.last_hub_ok_at = Some(release::now_secs());
    state.save(&paths.state)
}

/// Sends the pass's report, then the proposals waiting in the outbox: those made in Local
/// Mixtape while the hub couldn't be reached, and Claude Code's notes this machine holds
/// that Mixtape doesn't yet (`memory_return`, queued here once per note and content).
fn report(
    paths: &Paths,
    config: &Config,
    pass: &pass::Pass,
    backoff: &mut outbox::Backoff,
) -> bool {
    let sent = match http::report(&config.hub, &config.token, &pass.report) {
        Ok(()) => true,
        Err(e) => {
            eprintln!("problem: couldn't send the report: {e}");
            false
        }
    };
    let returned = crate::memory_return::queue_new_with(
        paths,
        config,
        &pass.state,
        release::now_secs(),
        pass.checkouts_for(&pass.state.last_projects),
    );
    for line in &returned.held {
        eprintln!("problem: {line}");
    }
    let hooks_returned =
        crate::hook_return::queue_new(paths, config, &pass.state, release::now_secs());
    for line in &hooks_returned.held {
        eprintln!("problem: {line}");
    }
    let subagents_returned =
        crate::subagent_return::queue_new(paths, config, &pass.state, release::now_secs());
    for line in &subagents_returned.held {
        eprintln!("problem: {line}");
    }
    let instructions_returned =
        crate::instruction_return::queue_new(paths, config, &pass.state, release::now_secs());
    for line in &instructions_returned.held {
        eprintln!("problem: {line}");
    }
    let skills_returned =
        crate::skill_return::queue_new(paths, config, &pass.state, release::now_secs());
    for line in &skills_returned.held {
        eprintln!("problem: {line}");
    }
    let flushed = outbox::flush_with(&paths.outbox, config, backoff, Instant::now());
    for s in &flushed.sent {
        println!("Sent the proposal {} {} to the hub.", s.kind.word(), s.name);
    }
    for (name, why) in &flushed.refused {
        eprintln!("problem: the hub refused the proposal {name}: {why}");
    }
    sent
}

/// Keeps this login's gateway token one the hub holds: gets one when the files are
/// missing, or when the hub no longer holds the one in them (its state was restored, or
/// it issued another). A token the owner revoked is never replaced: that waits for the
/// machine to be paired again, and the problem returned says so on the Machines page.
fn gateway_token(paths: &Paths, config: &Config, held: Option<&str>) -> Option<String> {
    use crate::gateway::{self, Verdict};
    let replace = if gateway::present(&paths.home) {
        match gateway::verdict(&paths.home, held) {
            Verdict::Fine => return None,
            Verdict::Revoked => return Some(gateway::REVOKED.to_owned()),
            Verdict::Replace => true,
        }
    } else {
        false
    };
    match http::gateway_token(&config.hub, &config.token) {
        Ok(token) => gateway::store(&paths.home, &token).err(),
        Err(http::GatewayTokenError::Revoked) if replace => Some(gateway::REVOKED.to_owned()),
        Err(http::GatewayTokenError::Failed(e)) if replace => Some(format!(
            "the hub no longer has this machine's gateway token, and getting a new one failed ({e})"
        )),
        // Missing files with no token to be had: the pass says why if a server needs one.
        Err(_) => None,
    }
}

fn status_json(paths: &Paths) -> Result<ExitCode, String> {
    let status = crate::status::collect(paths);
    let rendered = serde_json::to_string_pretty(&status).map_err(|e| e.to_string())?;
    println!("{rendered}");
    Ok(ExitCode::SUCCESS)
}

fn status(paths: &Paths) -> Result<ExitCode, String> {
    let config = Config::load(&paths.config)?;
    let state = State::load(&paths.state)?;
    println!("Hub: {}", config.hub);
    println!("Machine: {}", config.machine);
    println!(
        "Last applied update: {}",
        state
            .last_applied
            .map_or_else(|| "none".to_owned(), |n| n.to_string())
    );
    let names: Vec<&str> = state.owner_keys.iter().map(|k| k.name.as_str()).collect();
    println!("Trusted passkeys: {}", names.join(", "));
    println!(
        "Work Board remote replies: {}",
        if config.board_remote_actions {
            "enabled"
        } else {
            "disabled (run `mxtp board remote-actions enable` to opt in)"
        }
    );
    for note in sandbox_notes(paths, &config) {
        println!("Note: {note}");
    }
    println!("Plan for the hub's latest update:");
    let pass = pass::run_with(
        paths,
        &config,
        &state,
        fetch(&config, &state).0,
        &trees(&config),
        true,
        clock(),
    );
    for line in &pass.lines {
        println!("  {line}");
    }
    for p in &pass.problems {
        println!("  problem: {p}");
    }
    Ok(ExitCode::SUCCESS)
}

/// The systemd user unit that runs passes: the install script's, and the daemon's for a
/// login that opted into it.
fn installed_unit(paths: &Paths, name: &str) -> PathBuf {
    std::env::var_os("XDG_CONFIG_HOME")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
        .unwrap_or_else(|| paths.home.join(".config"))
        .join("systemd/user")
        .join(name)
}

/// What `mxtp status` says about folders outside the home that the installed service
/// can't write to (its sandbox keeps them read-only unless the unit names them).
fn sandbox_notes(paths: &Paths, config: &Config) -> Vec<String> {
    if !cfg!(target_os = "linux") {
        return Vec::new();
    }
    let mut notes = Vec::new();
    for name in ["mxtp.service", "mxtp-daemon.service"] {
        let Ok(unit) = std::fs::read_to_string(installed_unit(paths, name)) else {
            continue;
        };
        let named: Vec<&str> = unit.lines().map(str::trim).collect();
        for folder in config.outside_home_writes(&paths.home) {
            let note = match folder {
                Ok(dir) if named.contains(&client_config::unit_line(&dir).as_str()) => continue,
                Ok(dir) => format!(
                    "{dir} is outside your home, and the mxtp service can't write there (ProtectSystem=strict). Run the hub's install command again, or add `{}` under [Service] in ~/.config/systemd/user/{name} and run `systemctl --user daemon-reload`.",
                    client_config::unit_line(&dir)
                ),
                Err(why) => format!(
                    "{why}, so the mxtp service can't write there; move that folder to a simpler path or into your home."
                ),
            };
            if !notes.contains(&note) {
                notes.push(note);
            }
        }
    }
    notes
}

/// The `ReadWritePaths=` lines the service needs, one per line, for the install script to
/// add to the unit; a folder that can't be named safely is said on stderr instead.
fn sandbox_paths(paths: &Paths) -> Result<ExitCode, String> {
    let config = Config::load(&paths.config)?;
    for folder in config.outside_home_writes(&paths.home) {
        match folder {
            Ok(dir) => println!("{}", client_config::unit_line(&dir)),
            Err(why) => eprintln!(
                "note: {why}, so the mxtp service can't write there; move that folder to a simpler path or into your home."
            ),
        }
    }
    Ok(ExitCode::SUCCESS)
}

fn ui(paths: &Paths, open: crate::ui::Open) -> Result<ExitCode, String> {
    let runtime = std::env::var_os("XDG_RUNTIME_DIR")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute());
    crate::ui::run(paths, open, runtime.as_deref())?;
    Ok(ExitCode::SUCCESS)
}

fn t3_overlay(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    crate::t3_overlay::onboarding::run_cli(paths, args)
}

fn auth(paths: &Paths, hub: &str, token: &str) -> Result<ExitCode, String> {
    let (origin, _) = release::origin_and_rp(hub)?;
    let token = token.trim();
    let list = http::admin_machines(&origin, token)?;
    CliConfig {
        hub: origin.clone(),
        token: token.to_owned(),
    }
    .save(&paths.cli)?;
    println!(
        "Saved CLI token for {origin} (hub: {}, {} machines).",
        list.hub,
        list.machines.len()
    );
    Ok(ExitCode::SUCCESS)
}

fn pair_code(paths: &Paths) -> Result<ExitCode, String> {
    let cli = CliConfig::load(&paths.cli)?;
    let resp = http::admin_pair_code(&cli.hub, &cli.token)?;
    println!(
        "On the machine, as the account Mixtape should manage (works once, for {} minutes):\n\n  {}\n\nOr from here over SSH:\n\n  ssh you@machine '{}'\n\n(`mxtp machines add you@machine` does that for you with a fresh code.)",
        resp.ttl_seconds / 60,
        resp.command,
        resp.command
    );
    Ok(ExitCode::SUCCESS)
}

fn machines_list(paths: &Paths) -> Result<ExitCode, String> {
    let cli = CliConfig::load(&paths.cli)?;
    let resp = http::admin_machines(&cli.hub, &cli.token)?;
    let latest = resp.latest_release;
    for m in &resp.machines {
        if m.hub {
            println!("{}  [hub]", m.name);
        } else if m.clients.is_empty() {
            println!("{}  (not paired yet)", m.name);
        } else {
            println!("{}  ({} paired)", m.name, m.clients.len());
        }
        for c in &m.clients {
            let status = match (c.release, latest) {
                (_, None) => "no update yet".to_owned(),
                (Some(a), Some(l)) if a >= l => format!("update {a}, up to date"),
                (Some(a), Some(l)) => format!("update {a}, {} behind", l - a),
                (None, Some(_)) => "hasn't applied an update".to_owned(),
            };
            println!("  {}  id={}  {}", c.user, c.id, status);
            for p in &c.problems {
                println!("    problem: {p}");
            }
        }
    }
    Ok(ExitCode::SUCCESS)
}

fn machines_add(paths: &Paths, target: &str) -> Result<ExitCode, String> {
    let cli = CliConfig::load(&paths.cli)?;
    let target = ssh::Target::parse(target)?;
    let resp = http::admin_pair_code(&cli.hub, &cli.token)?;
    let (resp_origin, _) = release::origin_and_rp(&resp.origin)?;
    if resp_origin != cli.hub {
        return Err(format!(
            "the hub answered with origin {resp_origin}, not {}; refusing to run install",
            cli.hub
        ));
    }
    let before: std::collections::BTreeSet<String> = http::admin_machines(&cli.hub, &cli.token)?
        .machines
        .into_iter()
        .flat_map(|m| m.clients.into_iter().map(|c| c.id))
        .collect();
    eprintln!("Installing mxtp on {target} over SSH…");
    ssh::install_over_ssh(&cli.hub, &resp.code, &target)?;
    // ssh exiting 0 isn't an install: the hub must have a client it didn't have before.
    let paired = http::admin_machines(&cli.hub, &cli.token)?
        .machines
        .iter()
        .flat_map(|m| &m.clients)
        .any(|c| !before.contains(&c.id));
    if !paired {
        return Err(format!(
            "the install on {target} didn't pair with the hub, so nothing was set up"
        ));
    }
    println!(
        "\nInstalled and paired on {target}. Run `mxtp machines` to check its status once it reports."
    );
    Ok(ExitCode::SUCCESS)
}

fn machines_track(paths: &Paths, name: &str) -> Result<ExitCode, String> {
    let cli = CliConfig::load(&paths.cli)?;
    let added = http::admin_add_machine(&cli.hub, &cli.token, name)?;
    println!("Added {added} to the hub's machine list.");
    Ok(ExitCode::SUCCESS)
}

fn machines_remove(paths: &Paths, target: &str) -> Result<ExitCode, String> {
    let cli = CliConfig::load(&paths.cli)?;
    let res = http::admin_remove_machine(&cli.hub, &cli.token, target)?;
    if res.removed_machine && res.removed_clients > 0 {
        println!(
            "Removed {target} and unpaired {} client(s). Their tokens no longer work.",
            res.removed_clients
        );
    } else if res.removed_machine {
        println!("Removed {target} from the hub's machine list.");
    } else {
        println!(
            "Unpaired {} client(s) matching {target}. Their tokens no longer work.",
            res.removed_clients
        );
    }
    Ok(ExitCode::SUCCESS)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn artifacts_act_as_the_machine_unless_the_owner_asks_at_a_terminal() {
        let m = || Some(("hub".to_owned(), "machine-token".to_owned()));
        let cli = || Ok(("hub".to_owned(), "cli-token".to_owned()));
        let token = |r: Result<(String, String), String>| r.map(|(_, t)| t);
        // A paired machine: the machine's token, whatever the terminal.
        for terminal in [false, true] {
            assert_eq!(
                token(artifacts_token(m(), cli, false, terminal)).unwrap(),
                "machine-token"
            );
        }
        // --as-owner from a terminal takes the CLI token; without one, it is refused.
        assert_eq!(
            token(artifacts_token(m(), cli, true, true)).unwrap(),
            "cli-token"
        );
        let e = artifacts_token(m(), cli, true, false).unwrap_err();
        assert!(e.contains("--as-owner needs a terminal"), "{e}");
        // --as-owner without a login says how to make one.
        let none = || Err("no cli.toml".to_owned());
        assert!(artifacts_token(m(), none, true, true).is_err());
        // A workstation that only logged in: the CLI token.
        assert_eq!(
            token(artifacts_token(None, cli, false, false)).unwrap(),
            "cli-token"
        );
        assert!(artifacts_token(None, none, false, false).is_err());
    }

    fn key(name: &str) -> OwnerKey {
        serde_json::from_value(serde_json::json!({
            "name": name, "credential_id": "AA", "alg": "es256", "public_key": "AA"
        }))
        .unwrap()
    }

    fn applied(n: u64) -> State {
        State {
            owner_keys: vec![key("old")],
            last_applied: Some(n),
            last_digest: Some("d".to_owned()),
            delegations_not_before: Some(500),
            ..State::default()
        }
    }

    #[test]
    fn pairing_again_keeps_what_was_applied_unless_the_hub_went_back() {
        // Paired again with the same hub: kept, trusting the hub's keys now.
        let s = paired_state(Some(applied(4)), vec![key("new")], Some(6));
        assert_eq!(s.last_applied, Some(4));
        assert_eq!(s.last_digest.as_deref(), Some("d"));
        assert_eq!(
            s.delegations_not_before,
            Some(500),
            "the cutoff never goes back"
        );
        assert_eq!(s.owner_keys, vec![key("new")]);
        assert_eq!(
            paired_state(Some(applied(4)), vec![key("new")], Some(4)).last_applied,
            Some(4)
        );
        // The hub's newest is older than what was applied (its state was reset), or it
        // has none: start afresh, or nothing it has could apply.
        for latest in [Some(3), None] {
            let s = paired_state(Some(applied(4)), vec![key("new")], latest);
            assert_eq!(s.last_applied, None);
            assert_eq!(s.delegations_not_before, None);
        }
        // First pairing, or another hub.
        let s = paired_state(None, vec![key("new")], Some(6));
        assert_eq!((s.last_applied, s.owner_keys), (None, vec![key("new")]));
    }

    #[test]
    fn existing_pairing_rejects_corrupt_state_json() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let cfg = Config {
            hub: "http://localhost:7443".to_owned(),
            client_id: "c1".to_owned(),
            token: "t1".to_owned(),
            machine: "box".to_owned(),
            adopt: Vec::new(),
            project_roots: Vec::new(),
            memory_store: None,
            cookies: client_config::CookiesConfig::default(),
            artifacts: client_config::ArtifactsConfig::default(),
            board_remote_actions: false,
        };
        cfg.save(&paths.config).unwrap();

        // Missing state.json -> has_state is false.
        let p = existing_pairing(tmp.path()).unwrap();
        assert!(!p.has_state);

        // Corrupt state.json -> has_state is false so pair-local re-pairs cleanly.
        std::fs::create_dir_all(paths.state.parent().unwrap()).unwrap();
        std::fs::write(&paths.state, b"{not valid json").unwrap();
        let p = existing_pairing(tmp.path()).unwrap();
        assert!(!p.has_state);

        // Valid state.json -> has_state is true.
        State::default().save(&paths.state).unwrap();
        let p = existing_pairing(tmp.path()).unwrap();
        assert!(p.has_state);
    }
}
