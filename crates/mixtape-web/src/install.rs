//! One-line install of mxtp on another machine:
//! `curl -fsSL <hub>/install | sh -s -- <pairing code>`.
//!
//! The hub serves the script and the client builds it keeps in `<state>/dist/`
//! (`mxtp-linux-x86_64`, `mxtp-linux-aarch64`, `mxtp-macos-x86_64`,
//! `mxtp-macos-aarch64`), behind the same Tailscale login check as every page. The
//! script checks each download against the SHA-256 the hub computed.
//!
//! The script checks that the machine can run mxtp on a timer before it pairs, prints
//! the first pass's plan (`mxtp run --dry-run`), asks once before applying it when a
//! person is at a terminal, runs the first pass in the foreground and prints its summary,
//! then starts the timer (decisions: "The install script runs the first pass in the
//! foreground"). Run without a terminal (over SSH, from a program) it doesn't ask. Beside
//! the timer it starts `mxtp wake` (`mxtp-wake.service`, or a second launchd agent),
//! which starts a pass as soon as the hub stores a newer update; if that can't start, the
//! install still succeeds and the timer alone keeps the machine up to date (decision
//! "Instant sync wake over server-sent events"). When upgrading an older machine that still
//! runs legacy `mixtaped.*` units or `dev.mixtapeai.*` launchd plists, the script disables
//! and removes them so no duplicate timers or daemons remain.
//!
//! The hub never runs the command itself: the owner runs it on the machine, or from their
//! own computer with `mxtp machines add you@host` (decision "Remove SSH from the
//! hub").

use axum::extract::{Path, State};
use axum::http::{StatusCode, header};
use axum::response::{IntoResponse, Response};
use sha2::{Digest, Sha256};

use crate::{AppError, AppState};

const ARCHES: [&str; 2] = ["x86_64", "aarch64"];
const SERVICE: &str = include_str!("../../../deploy/mxtp.service");
const TIMER: &str = include_str!("../../../deploy/mxtp.timer");
const PLIST: &str = include_str!("../../../deploy/mxtp.plist");
const WAKE_SERVICE: &str = include_str!("../../../deploy/mxtp-wake.service");
const WAKE_PLIST: &str = include_str!("../../../deploy/mxtp-wake.plist");
/// Operating systems mxtp is built for, as they appear in build names (`mxtp-<os>-<arch>`).
const OSES: [&str; 2] = ["linux", "macos"];

/// How long a pairing code works.
pub const PAIRING_TTL: std::time::Duration = std::time::Duration::from_mins(15);

/// The command that installs and pairs mxtp, run in a terminal on the machine.
#[must_use]
pub fn install_command(origin: &str, code: &str) -> String {
    format!("curl -fsSL {origin}/install | sh -s -- {code}")
}

/// Said wherever an install can't go ahead because the hub has no builds to hand out.
pub const NO_BUILDS: &str = "No mxtp builds on this hub yet. See \"Providing mxtp builds to hand out\" in the hub guide (https://docs.mxtp.dev/install-hub/#providing-mxtp-builds-to-hand-out).";

fn dist(s: &AppState) -> Result<std::path::PathBuf, AppError> {
    Ok(s.writer
        .as_ref()
        .ok_or(AppError::NotFound)?
        .state_dir
        .join("dist"))
}

/// Whether `<state_dir>/dist` holds at least one client build (`mxtp-*`) the script hands out.
#[must_use]
pub fn has_builds(state_dir: &std::path::Path) -> bool {
    let dir = state_dir.join("dist");
    OSES.iter().any(|os| {
        ARCHES
            .iter()
            .any(|arch| crate::release::dist_build_path(&dir, &format!("{os}-{arch}")).is_some())
    })
}

fn sha256_hex(bytes: &[u8]) -> String {
    Sha256::digest(bytes)
        .iter()
        .fold(String::with_capacity(64), |mut out, b| {
            use std::fmt::Write as _;
            let _ = write!(out, "{b:02x}");
            out
        })
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct CachedDigest {
    mtime: Option<std::time::SystemTime>,
    len: u64,
    sha256: String,
}

/// Bounded cache of `(path, mtime, len) -> sha256_hex` so repeated `GET /install`
/// requests never re-read and re-hash multi-MB `dist/` binaries while they are unchanged.
#[derive(Default)]
struct DigestCache(std::sync::Mutex<std::collections::HashMap<std::path::PathBuf, CachedDigest>>);

impl DigestCache {
    const MAX_ENTRIES: usize = 64;

    fn get(
        &self,
        path: &std::path::Path,
        mtime: Option<std::time::SystemTime>,
        len: u64,
    ) -> Option<String> {
        let map = self.0.lock().ok()?;
        map.get(path)
            .filter(|e| e.mtime == mtime && e.len == len)
            .map(|e| e.sha256.clone())
    }

    fn insert(
        &self,
        path: std::path::PathBuf,
        mtime: Option<std::time::SystemTime>,
        len: u64,
        sha256: String,
    ) {
        if let Ok(mut map) = self.0.lock() {
            if map.len() >= Self::MAX_ENTRIES && !map.contains_key(&path) {
                map.clear();
            }
            map.insert(path, CachedDigest { mtime, len, sha256 });
        }
    }

    async fn digest(&self, path: &std::path::Path) -> Option<(String, bool)> {
        let meta = tokio::fs::metadata(path).await.ok()?;
        let mtime = meta.modified().ok();
        let len = meta.len();
        if let Some(hit) = self.get(path, mtime, len) {
            return Some((hit, true));
        }
        let bytes = tokio::fs::read(path).await.ok()?;
        let digest = sha256_hex(&bytes);
        self.insert(path.to_path_buf(), mtime, len, digest.clone());
        Some((digest, false))
    }
}

fn digest_cache() -> &'static DigestCache {
    static CACHE: std::sync::OnceLock<DigestCache> = std::sync::OnceLock::new();
    CACHE.get_or_init(DigestCache::default)
}

fn shell(body: String) -> Response {
    (
        [(header::CONTENT_TYPE, "text/x-shellscript; charset=utf-8")],
        body,
    )
        .into_response()
}

/// The install script, with this hub's address and each build's checksum filled in.
///
/// With no builds it is a script that says so and exits 1: the documented command runs
/// `curl -f`, which would hide an error status's body behind "error: 400".
pub(crate) async fn script(State(s): State<AppState>) -> Result<Response, AppError> {
    let dir = dist(&s)?;
    let origin = s
        .writer
        .as_ref()
        .map_or_else(String::new, |w| w.origin().to_owned());
    let cache = digest_cache();
    let mut sums = String::new();
    for os in OSES {
        for arch in ARCHES {
            if let Some(path) = crate::release::dist_build_path(&dir, &format!("{os}-{arch}"))
                && let Some((sum, _)) = cache.digest(&path).await
            {
                use std::fmt::Write as _;
                let _ = writeln!(sums, "  {os}-{arch}) sum={sum} ;;");
            }
        }
    }
    if sums.is_empty() {
        return Ok(shell(no_builds_script()));
    }
    Ok(shell(script_text(&origin, &sums)))
}

fn no_builds_script() -> String {
    format!(
        "#!/bin/sh\necho '{}' >&2\necho 'Nothing was installed or paired.' >&2\nexit 1\n",
        NO_BUILDS.replace('\'', r"'\''")
    )
}

/// The install script for a hub at `origin`; `sums` holds one `  <os>-<arch>) sum=<hex> ;;`
/// line per mxtp build. It must run under any POSIX `sh`, macOS's bash 3.2 included.
fn script_text(origin: &str, sums: &str) -> String {
    let stop_earlier = stop_earlier();
    let first_pass = first_pass();
    format!(
        r#"#!/bin/sh
# Installs mxtp for this account and pairs it with the Mixtape hub at {origin}.
# Usage: curl -fsSL {origin}/install | sh -s -- <pairing code>
set -eu
# No apostrophes inside ${{...}}: macOS's /bin/sh (bash 3.2) reads one as an open quote.
if [ -z "${{1:-}}" ]; then
  echo "Give the pairing code from the hub's Machines page." >&2
  exit 1
fi
# A code may come in groups (K7QF 9XMR2D); the hub ignores spaces and hyphens.
code="$*"
hub="{origin}"
case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=macos ;;
  *) echo "mxtp isn't available for $(uname -s) yet." >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=x86_64 ;;
  aarch64|arm64) arch=aarch64 ;;
  *) echo "mxtp isn't available for $(uname -m) yet." >&2; exit 1 ;;
esac
case "$os-$arch" in
{sums}  *) echo "This hub has no mxtp build for $os on $arch." >&2; exit 1 ;;
esac

# mxtp runs from a user service. Check for one before pairing, so a machine that
# can't run it is never left paired and silent.
uid="$(id -u)"
if [ "$os" = macos ]; then
  if ! launchctl print "user/$uid" >/dev/null 2>&1 && ! launchctl print "gui/$uid" >/dev/null 2>&1; then
    echo "launchd has no session for this account, so mxtp couldn't run on its own." >&2
    echo "Nothing was installed or paired." >&2
    exit 1
  fi
elif ! command -v systemctl >/dev/null 2>&1 || ! systemctl --user show-environment >/dev/null 2>&1; then
  echo "This machine has no systemd user services (WSL and containers often don't), so mxtp couldn't run on its own." >&2
  echo "Nothing was installed or paired." >&2
  exit 1
fi
# mxtp keeps its copies with git. On a Mac, /usr/bin/git is only a stub until the
# Command Line Tools are installed, and running it opens an install dialog every time.
if [ "$os" = macos ]; then
  if ! xcode-select -p >/dev/null 2>&1 || ! command -v git >/dev/null 2>&1; then
    echo "git (Xcode Command Line Tools) is required. Run 'xcode-select --install' first. Nothing was installed or paired." >&2
    exit 1
  fi
elif ! command -v git >/dev/null 2>&1; then
  echo "git is required for mxtp. Install git first, then re-run this command. Nothing was installed or paired." >&2
  exit 1
fi

echo "Downloading mxtp for $os on $arch…"
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
# Not curl -f, which hides why: show the hub's own message when it refuses.
status="$(curl -sSL -w '%{{http_code}}' -o "$tmp" "$hub/install/mxtp-$os-$arch")" || {{
  echo "Couldn't download mxtp from $hub. Nothing was installed or paired." >&2
  exit 1
}}
if [ "$status" != 200 ]; then
  echo "The hub refused the download (HTTP $status):" >&2
  head -c 2000 "$tmp" >&2
  echo >&2
  echo "Nothing was installed or paired." >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  echo "$sum  $tmp" | sha256sum -c --quiet -
else
  echo "$sum  $tmp" | shasum -a 256 -c --quiet -
fi
mkdir -p "$HOME/.local/bin"
install -m 755 "$tmp" "$HOME/.local/bin/mxtp"

"$HOME/.local/bin/mxtp" pair "$hub" "$code"
{stop_earlier}{first_pass}"#
    )
}

/// Once paired: an earlier install's timer or agent (current `mxtp` or legacy `mixtaped`)
/// stops, and comes back if the script stops part way.
fn stop_earlier() -> String {
    r#"
# Paired: an earlier install's timer or agent stops now, so nothing is applied while this
# one shows the plan and asks; it starts again below once the person says yes. (A failed
# download or pairing above leaves it running.)
was_running=no
earlier_plist=mxtp
earlier_timer=mxtp.timer
earlier_wake=mxtp-wake.service
if [ "$os" = macos ]; then
  if launchctl print "gui/$uid/dev.mxtp.mxtp" >/dev/null 2>&1 || launchctl print "user/$uid/dev.mxtp.mxtp" >/dev/null 2>&1; then
    was_running=yes
    earlier_plist=mxtp
  elif launchctl print "gui/$uid/dev.mixtapeai.mixtaped" >/dev/null 2>&1 || launchctl print "user/$uid/dev.mixtapeai.mixtaped" >/dev/null 2>&1; then
    was_running=yes
    earlier_plist=mixtaped
  fi
  for lbl in dev.mxtp.mxtp dev.mxtp.mxtp-wake dev.mxtp.mxtp-daemon dev.mixtapeai.mixtaped dev.mixtapeai.mixtaped-wake dev.mixtapeai.mixtaped-daemon; do
    launchctl bootout "gui/$uid/$lbl" 2>/dev/null || launchctl bootout "user/$uid/$lbl" 2>/dev/null || true
  done
else
  if systemctl --user is-enabled --quiet mxtp.timer 2>/dev/null; then
    was_running=yes
    earlier_timer=mxtp.timer
    earlier_wake=mxtp-wake.service
  elif systemctl --user is-enabled --quiet mixtaped.timer 2>/dev/null; then
    was_running=yes
    earlier_timer=mixtaped.timer
    earlier_wake=mixtaped-wake.service
  fi
  systemctl --user disable --now mxtp.timer >/dev/null 2>&1 || true
  systemctl --user disable --now mxtp-wake.service >/dev/null 2>&1 || true
  systemctl --user disable --now mxtp-daemon.service >/dev/null 2>&1 || true
  systemctl --user disable --now mixtaped.timer >/dev/null 2>&1 || true
  systemctl --user disable --now mixtaped-wake.service >/dev/null 2>&1 || true
  systemctl --user disable --now mixtaped-daemon.service >/dev/null 2>&1 || true
fi
# Stopped part way from here on (Ctrl-C at the question, or a step failing), an earlier
# timer or agent runs again, and the script says so.
finished=no
stopped_part_way() {
  rm -f "$tmp"
  if [ "$finished" = yes ]; then
    return
  fi
  plist="$HOME/Library/LaunchAgents/$earlier_plist.plist"
  if [ "$was_running" = yes ]; then
    if [ "$os" = macos ]; then
      if launchctl bootstrap "gui/$uid" "$plist" 2>/dev/null || launchctl bootstrap "user/$uid" "$plist" 2>/dev/null; then
        again=yes
      else
        again=no
      fi
      wake_plist="$HOME/Library/LaunchAgents/$earlier_plist-wake.plist"
      if [ -e "$wake_plist" ]; then
        launchctl bootstrap "gui/$uid" "$wake_plist" 2>/dev/null || launchctl bootstrap "user/$uid" "$wake_plist" 2>/dev/null || true
      fi
    elif systemctl --user enable --now "$earlier_timer" >/dev/null 2>&1; then
      again=yes
      systemctl --user enable --now "$earlier_wake" >/dev/null 2>&1 || true
    else
      again=no
    fi
    if [ "$again" = yes ]; then
      echo "Stopped part way: the earlier mxtp runs on its own again, now with this pairing." >&2
    elif [ "$os" = macos ]; then
      echo "Stopped part way, and the earlier mxtp agent couldn't be started again: run launchctl bootstrap gui/$uid ~/Library/LaunchAgents/$earlier_plist.plist" >&2
    else
      echo "Stopped part way, and the earlier mxtp timer couldn't be started again: run systemctl --user enable --now $earlier_timer" >&2
    fi
  elif [ "$os" = macos ] && [ -e "$HOME/Library/LaunchAgents/mxtp.plist" ]; then
    echo "Stopped part way: mxtp isn't running now, but ~/Library/LaunchAgents/mxtp.plist starts it at your next login (remove that file to stop it)." >&2
  elif [ "$os" = macos ] && [ -e "$HOME/Library/LaunchAgents/mixtaped.plist" ]; then
    echo "Stopped part way: mxtp isn't running now, but ~/Library/LaunchAgents/mixtaped.plist starts it at your next login (remove that file to stop it)." >&2
  else
    echo "Stopped part way: mxtp is paired but doesn't run on its own." >&2
  fi
}
trap stopped_part_way EXIT
trap 'exit 130' INT TERM HUP
"#
        .to_owned()
}

/// The script from the first pass on: the plan, the one question, the pass itself, then
/// the timer or launchd agent.
fn first_pass() -> String {
    let desktop = desktop_launcher();
    let macos = macos_agents();
    format!(
        r#"

# What the first pass will change, before it changes anything.
echo
echo "What mxtp will change on this machine:"
if ! "$HOME/.local/bin/mxtp" run --dry-run; then
  echo "The plan had problems (above)." >&2
fi
echo
# Asked once when a person is at a terminal: whenever /dev/tty can be opened (under
# curl | sh, and | tee too, stdin and stdout aren't it). Over SSH or from another program
# there is none, and it goes ahead, as before.
start=yes
if (: </dev/tty) 2>/dev/null; then
  printf "Apply this now, and keep this machine up to date from here on? [Y/n] "
  answer=n
  read -r answer </dev/tty || answer=n
  case "$answer" in
    [nN]*) start=no ;;
  esac
fi

if [ "$start" = yes ]; then
  # The first pass, here, so its summary shows; then the timer or agent takes over.
  echo
  if ! "$HOME/.local/bin/mxtp" run --summary; then
    echo "The first run had problems (above). mxtp tries again within a minute." >&2
  fi
  echo
fi

{macos}units="${{XDG_CONFIG_HOME:-$HOME/.config}}/systemd/user"
mkdir -p "$units"
cat > "$units/mxtp.service" <<'UNIT'
{SERVICE}UNIT
# Folders outside the home that mxtp writes to (project_roots in client.toml) stay
# read-only under the unit's ProtectSystem=strict unless it names them. mxtp prints
# one ReadWritePaths= line per folder; only plain absolute paths are let through.
"$HOME/.local/bin/mxtp" sandbox-paths | grep -E '^ReadWritePaths=-/[^[:space:][:cntrl:]"\\%]+$' >> "$units/mxtp.service" || true
cat > "$units/mxtp.timer" <<'UNIT'
{TIMER}UNIT
cat > "$units/mxtp-wake.service" <<'UNIT'
{WAKE_SERVICE}UNIT
systemctl --user daemon-reload
if [ "$start" = no ]; then
  if [ -e "$units/mixtaped.service" ] || [ -e "$units/mixtaped.timer" ] || [ -e "$units/mixtaped-wake.service" ] || [ -e "$units/mixtaped-daemon.service" ]; then
    systemctl --user disable --now mixtaped.timer mixtaped.service mixtaped-wake.service mixtaped-daemon.service >/dev/null 2>&1 || true
    rm -f "$units/mixtaped.service" "$units/mixtaped.timer" "$units/mixtaped-wake.service" "$units/mixtaped-daemon.service"
    systemctl --user daemon-reload >/dev/null 2>&1 || true
  fi
  finished=yes
  echo "Nothing was changed. mxtp is paired but doesn't run on its own yet. When you're ready:"
  echo "  ~/.local/bin/mxtp run --summary && systemctl --user enable --now mxtp.timer mxtp-wake.service"
  exit 0
fi
systemctl --user enable --now mxtp.timer
# mxtp wake starts a pass the moment the hub has a newer update. Best effort: the timer
# above keeps this machine up to date without it.
if ! systemctl --user enable --now mxtp-wake.service >/dev/null 2>&1; then
  echo "Couldn't start mxtp-wake.service, which applies updates the moment you send them; mxtp still checks every minute." >&2
fi
# Clean up legacy mixtaped systemd units only after mxtp.timer is enabled so a failed
# daemon-reload or enable above can still roll back cleanly to mixtaped.timer.
if [ -e "$units/mixtaped.service" ] || [ -e "$units/mixtaped.timer" ] || [ -e "$units/mixtaped-wake.service" ] || [ -e "$units/mixtaped-daemon.service" ]; then
  systemctl --user disable --now mixtaped.timer mixtaped.service mixtaped-wake.service mixtaped-daemon.service >/dev/null 2>&1 || true
  rm -f "$units/mixtaped.service" "$units/mixtaped.timer" "$units/mixtaped-wake.service" "$units/mixtaped-daemon.service"
  systemctl --user daemon-reload >/dev/null 2>&1 || true
fi
# Lingering keeps this account's timer running while nobody is logged in. Turning it on
# can fail quietly (a server without polkit), so ask afterwards; no answer is no news.
login="${{USER:-$(id -un)}}"
lingers=yes
if ! loginctl enable-linger "$login" >/dev/null 2>&1; then
  lingers=no
elif [ "$(loginctl show-user "$login" -p Linger 2>/dev/null || true)" = "Linger=no" ]; then
  lingers=no
fi
if [ "$lingers" = no ]; then
  echo "Couldn't turn on lingering (loginctl enable-linger), so mxtp only runs while you're logged in. To keep it running when you're logged out, ask an admin to run: sudo loginctl enable-linger $login" >&2
fi
{desktop}finished=yes
if [ "$lingers" = no ]; then
  echo "Done. mxtp checks for updates every minute while you're logged in (log: journalctl --user -u mxtp)."
else
  echo "Done. mxtp checks for updates every minute (log: journalctl --user -u mxtp)."
fi
"#
    )
}

/// On macOS, the launchd agents (mxtp every minute, and `mxtp wake`) instead of the
/// systemd units; the script ends here there.
fn macos_agents() -> String {
    format!(
        r#"if [ "$os" = macos ]; then
  # A launchd agent for this login runs mxtp every minute (mxtp.timer on Linux).
  agents="$HOME/Library/LaunchAgents"
  mkdir -p "$HOME/Library/Logs"
  if [ "$start" = no ]; then
    # Not in LaunchAgents, where launchd would load it at the next login.
    plist="$HOME/.local/share/mixtape/mxtp.plist"
  else
    plist="$agents/mxtp.plist"
  fi
  mkdir -p "$(dirname "$plist")"
  cat <<'PLIST' | sed "s|__HOME__|$HOME|g" > "$plist"
{PLIST}PLIST
  # The second agent, mxtp wake, beside the first: it starts a pass as soon as the
  # hub has a newer update. Kept out of LaunchAgents too when nothing should run yet.
  wake_plist="$(dirname "$plist")/mxtp-wake.plist"
  cat <<'PLIST' | sed "s|__HOME__|$HOME|g" > "$wake_plist"
{WAKE_PLIST}PLIST
  if [ "$start" = no ]; then
    # An earlier install's agents would start at the next login, with this pairing.
    rm -f "$agents/mxtp.plist" "$agents/mxtp-wake.plist" \
      "$agents/mixtaped.plist" "$agents/mixtaped-wake.plist" "$agents/mixtaped-daemon.plist" \
      "$HOME/.local/share/mixtape/mixtaped.plist" "$HOME/.local/share/mixtape/mixtaped-wake.plist"
    finished=yes
    echo "Nothing was changed. mxtp is paired but doesn't run on its own yet. When you're ready:"
    echo "  ~/.local/bin/mxtp run --summary && mkdir -p ~/Library/LaunchAgents && mv ~/.local/share/mixtape/mxtp.plist ~/.local/share/mixtape/mxtp-wake.plist ~/Library/LaunchAgents/ && launchctl bootstrap gui/$uid ~/Library/LaunchAgents/mxtp.plist && launchctl bootstrap gui/$uid ~/Library/LaunchAgents/mxtp-wake.plist"
    exit 0
  fi
  launchctl bootout "gui/$uid/dev.mxtp.mxtp" 2>/dev/null || launchctl bootout "user/$uid/dev.mxtp.mxtp" 2>/dev/null || true
  # gui/ is the logged-in desktop session; over SSH with nobody logged in, only user/ exists.
  launchctl bootstrap "gui/$uid" "$agents/mxtp.plist" 2>/dev/null ||
    launchctl bootstrap "user/$uid" "$agents/mxtp.plist"
  # Clean up legacy dev.mixtapeai.* agents and plists only after mxtp.plist is bootstrapped
  # so a failed bootstrap above can still roll back cleanly to mixtaped.plist.
  for lbl in dev.mixtapeai.mixtaped dev.mixtapeai.mixtaped-wake dev.mixtapeai.mixtaped-daemon; do
    launchctl bootout "gui/$uid/$lbl" 2>/dev/null || launchctl bootout "user/$uid/$lbl" 2>/dev/null || true
  done
  rm -f "$agents/mixtaped.plist" "$agents/mixtaped-wake.plist" "$agents/mixtaped-daemon.plist" \
    "$HOME/.local/share/mixtape/mixtaped.plist" "$HOME/.local/share/mixtape/mixtaped-wake.plist"
  # Best effort: without it, the every-minute agent above still keeps this machine current.
  launchctl bootout "gui/$uid/dev.mxtp.mxtp-wake" 2>/dev/null || launchctl bootout "user/$uid/dev.mxtp.mxtp-wake" 2>/dev/null || true
  if ! launchctl bootstrap "gui/$uid" "$agents/mxtp-wake.plist" 2>/dev/null && ! launchctl bootstrap "user/$uid" "$agents/mxtp-wake.plist" 2>/dev/null; then
    echo "Couldn't start mxtp wake, which applies updates the moment you send them; mxtp still checks every minute." >&2
  fi
  finished=yes
  echo "Done. mxtp checks for updates every minute (log: ~/Library/Logs/mxtp.log)."
  exit 0
fi

"#
    )
}

/// On a Linux desktop, an app-launcher entry that opens the hub (skipped on headless
/// machines; macOS never gets here).
fn desktop_launcher() -> String {
    r#"# Add a desktop app-launcher entry on Linux desktops (skipped on headless machines and macOS).
if command -v omarchy-launch-webapp >/dev/null 2>&1 || [ -n "${XDG_CURRENT_DESKTOP:-}" ] || [ -n "${DISPLAY:-}" ] || [ -n "${WAYLAND_DISPLAY:-}" ]; then
  apps="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
  icons="$apps/icons"
  mkdir -p "$icons"
  icon_tmp="$(mktemp)"
  icon_status="$(curl -sSL -w '%{http_code}' -o "$icon_tmp" "$hub/static/icon-512.png" 2>/dev/null || true)"
  if [ "$icon_status" = 200 ] && [ -s "$icon_tmp" ]; then
    mv -f "$icon_tmp" "$icons/Mixtape.png"
  else
    rm -f "$icon_tmp"
  fi
  host="${hub#*://}"
  host="${host%%/*}"
  host="${host%%:*}"
  wm_browser=chrome
  if command -v xdg-settings >/dev/null 2>&1; then
    case "$(xdg-settings get default-web-browser 2>/dev/null || true)" in
      *brave*|*Brave*) wm_browser=brave ;;
    esac
  fi
  if command -v omarchy-launch-webapp >/dev/null 2>&1; then
    exec_cmd="omarchy-launch-webapp \"$hub/\""
  else
    exec_cmd="xdg-open \"$hub/\""
  fi
  cat > "$apps/Mixtape.desktop" <<DESKTOP
[Desktop Entry]
Version=1.0
Name=Mixtape
Comment=Mixtape
Exec=$exec_cmd
Terminal=false
Type=Application
Icon=$icons/Mixtape.png
StartupNotify=true
StartupWMClass=${wm_browser}-${host}__-Default
DESKTOP
  update-desktop-database "$apps" >/dev/null 2>&1 || true
fi
"#
        .to_owned()
}

/// A `mxtp` build, by operating system and architecture (`mxtp-<os>-<arch>`).
pub(crate) async fn binary(
    State(s): State<AppState>,
    Path(name): Path<String>,
) -> Result<Response, AppError> {
    let target = name.strip_prefix("mxtp-").ok_or(AppError::NotFound)?;
    let known = OSES
        .iter()
        .any(|os| ARCHES.iter().any(|arch| target == format!("{os}-{arch}")));
    if !known {
        return Err(AppError::NotFound);
    }
    let path = crate::release::dist_build_path(&dist(&s)?, target).ok_or(AppError::NotFound)?;
    let bytes = tokio::fs::read(path)
        .await
        .map_err(|_| AppError::NotFound)?;
    Ok((
        StatusCode::OK,
        [
            (header::CONTENT_TYPE, "application/octet-stream"),
            (header::CACHE_CONTROL, "no-cache"),
        ],
        bytes,
    )
        .into_response())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::process::Command;

    fn script() -> String {
        script_text(
            "https://hub.example.ts.net:7443",
            "  linux-x86_64) sum=00 ;;\n  macos-aarch64) sum=00 ;;\n",
        )
    }

    /// macOS's /bin/sh (bash 3.2) treats an apostrophe inside `${...}` as an open quote and
    /// fails to parse the whole script, so pairing a Mac said "unexpected EOF" instead of
    /// that macOS isn't supported.
    #[test]
    fn no_apostrophe_inside_a_parameter_expansion() {
        let text = script();
        for (n, line) in text.lines().enumerate() {
            let mut rest = line;
            while let Some(start) = rest.find("${") {
                let inner = &rest[start + 2..];
                let end = inner.find('}').unwrap_or(inner.len());
                assert!(!inner[..end].contains('\''), "line {}: {line}", n + 1);
                rest = &inner[end..];
            }
        }
    }

    /// `MIXTAPE_DUMP_INSTALL_SCRIPT=<file>` also writes the script there, so
    /// e2e/vm/macos-apfs.sh can hand it to macOS's own /bin/sh.
    #[test]
    fn parses_and_asks_for_a_code() {
        let text = script();
        if let Some(out) = std::env::var_os("MIXTAPE_DUMP_INSTALL_SCRIPT") {
            std::fs::write(out, &text).unwrap();
        }
        let parse = Command::new("sh")
            .args(["-n", "-c", &text])
            .output()
            .unwrap();
        assert!(parse.status.success(), "{parse:?}");
        let run = Command::new("sh")
            .args(["-c", &text, "sh"])
            .output()
            .unwrap();
        assert_eq!(run.status.code(), Some(1));
        assert!(
            String::from_utf8_lossy(&run.stderr).contains("Give the pairing code"),
            "{run:?}"
        );
    }

    fn at(text: &str, needle: &str) -> usize {
        text.find(needle)
            .unwrap_or_else(|| panic!("{needle:?} not in the script"))
    }

    /// The script's commands, without its comments or the unit files it writes.
    fn commands(text: &str) -> String {
        text.lines()
            .map(str::trim_start)
            .filter(|l| !l.starts_with('#') && !l.starts_with("<!--"))
            .collect::<Vec<_>>()
            .join("\n")
    }

    /// The owner's old folders aren't everyone's: the served script adopts nothing.
    #[test]
    fn adopts_no_folders() {
        let run = commands(&script());
        assert!(!run.contains("--adopt"), "{run}");
        assert!(!run.contains("Knowledge"), "{run}");
    }

    /// A machine without user services stops before pairing, so it never sits paired
    /// and silent; the first pass runs in the foreground before the timer starts.
    #[test]
    fn checks_services_then_pairs_then_runs_then_starts_the_timer() {
        let text = script();
        let check = at(&text, "systemctl --user show-environment");
        let launchd = at(&text, "launchctl print \"user/$uid\"");
        let download = at(&text, "curl -sSL");
        let pair = at(&text, "mxtp\" pair \"$hub\" \"$code\"");
        let run = at(&text, "mxtp\" run --summary");
        let timer = at(
            &text,
            "systemctl --user enable --now mxtp.timer\n# mxtp wake",
        );
        let agent = at(
            &text,
            "  launchctl bootstrap \"gui/$uid\" \"$agents/mxtp.plist\"",
        );
        assert!(check < download && launchd < download && download < pair);
        assert!(pair < run && run < timer && run < agent);
        assert!(!text.contains("start --no-block"), "no second first run");
    }

    /// The plan comes before anything is applied; the question is asked only with a
    /// terminal, read from /dev/tty (stdin is the script under curl | sh), and a no leaves
    /// the first pass and the timer for later.
    #[test]
    fn shows_the_plan_and_asks_once_before_the_first_pass() {
        let text = script();
        let pair = at(&text, "mxtp\" pair \"$hub\" \"$code\"");
        let plan = at(&text, "mxtp\" run --dry-run");
        let ask = at(&text, "if (: </dev/tty) 2>/dev/null; then");
        let read = at(&text, "read -r answer </dev/tty");
        let run = at(&text, "mxtp\" run --summary");
        assert!(
            pair < plan && plan < ask && ask < read && read < run,
            "{text}"
        );
        let timer = at(
            &text,
            "systemctl --user enable --now mxtp.timer\n# mxtp wake",
        );
        let no = at(
            &text,
            "  finished=yes\n  echo \"Nothing was changed. mxtp is paired but doesn't run on its own yet. When you're ready:\"\n  echo \"  ~/.local/bin/mxtp run --summary && systemctl",
        );
        assert!(run < no && no < timer, "{text}");
    }

    /// Without a terminal (as over SSH) nothing is asked and the script goes on to apply.
    // `setsid` (util-linux) leaves no controlling terminal; macOS has no such command.
    #[cfg(target_os = "linux")]
    #[test]
    fn without_a_terminal_it_does_not_ask() {
        let text = script();
        let start = at(&text, "start=yes\nif (: </dev/tty)");
        let end = at(&text, "if [ \"$start\" = yes ]; then");
        // Just the question, run with no terminal: stdin and stdout are pipes, and setsid
        // leaves no controlling terminal for /dev/tty.
        let question = format!("{}echo \"start=$start\"\n", &text[start..end]);
        let out = Command::new("setsid")
            .args(["sh", "-c", &question])
            .stdin(std::process::Stdio::null())
            .output()
            .unwrap();
        assert!(out.status.success(), "{out:?}");
        let said = String::from_utf8_lossy(&out.stdout);
        assert_eq!(said, "start=yes\n", "{out:?}");
    }

    /// At a terminal the question is asked once, and the answer is read from it.
    // Driven through util-linux's `script`; BSD's, run without a terminal of its own (as
    // over SSH), doesn't give the snippet one the same way.
    #[cfg(target_os = "linux")]
    #[test]
    fn at_a_terminal_it_asks_and_no_means_no() {
        use std::io::Write as _;
        let text = script();
        let start = at(&text, "start=yes\nif (: </dev/tty)");
        let end = at(&text, "if [ \"$start\" = yes ]; then");
        let dir = tempfile::tempdir().unwrap();
        let question = dir.path().join("question.sh");
        std::fs::write(
            &question,
            format!("{}echo \"start=$start\"\n", &text[start..end]),
        )
        .unwrap();
        for (typed, want) in [
            ("n\n", "start=no"),
            ("\n", "start=yes"),
            ("y\n", "start=yes"),
        ] {
            // `script` gives the snippet a terminal of its own and types `typed` into it.
            let shell = format!("sh {}", question.display());
            let mut child = Command::new("script")
                .args(["-qec", &shell, "/dev/null"])
                .stdin(std::process::Stdio::piped())
                .stdout(std::process::Stdio::piped())
                .spawn()
                .unwrap();
            child
                .stdin
                .take()
                .unwrap()
                .write_all(typed.as_bytes())
                .unwrap();
            let out = child.wait_with_output().unwrap();
            let said = String::from_utf8_lossy(&out.stdout);
            assert!(said.contains("Apply this now"), "{said}");
            assert!(said.contains(want), "{typed:?}: {said}");
        }
    }

    /// An earlier install's timer or launchd agent stops once pairing succeeded and before
    /// the plan, so it can't apply while the person reads it, and a failed download or
    /// pairing leaves it running; whether to ask depends only on /dev/tty.
    #[test]
    fn stops_an_earlier_timer_after_pairing_and_asks_only_with_a_terminal() {
        let text = script();
        let pair = at(&text, "mxtp\" pair \"$hub\" \"$code\"");
        let plan = at(&text, "mxtp\" run --dry-run");
        let timer = at(&text, "systemctl --user disable --now mxtp.timer");
        let agent = at(&text, "launchctl bootout \"gui/$uid/$lbl\"");
        assert!(
            pair < timer && timer < plan && pair < agent && agent < plan,
            "{text}"
        );
        assert!(
            text.contains("if (: </dev/tty) 2>/dev/null; then"),
            "{text}"
        );
        assert!(
            !text.contains("[ -t 0 ]") && !text.contains("[ -t 1 ]"),
            "{text}"
        );
    }

    /// On macOS a "no" writes nothing into `LaunchAgents`, where launchd would load it at the
    /// next login; the printed command puts it there.
    #[test]
    fn a_no_on_macos_leaves_launch_agents_alone() {
        let text = script();
        let mac = at(
            &text,
            "  # A launchd agent for this login runs mxtp every minute",
        );
        let mac = &text[mac..at(&text, "units=")];
        let no = at(
            mac,
            "if [ \"$start\" = no ]; then\n    # Not in LaunchAgents",
        );
        let written = at(mac, "> \"$plist\"");
        assert!(no < written, "{mac}");
        assert!(!mac.contains("> \"$agents/mxtp.plist\""), "{mac}");
        assert!(
            mac.contains("plist=\"$HOME/.local/share/mixtape/mxtp.plist\""),
            "{mac}"
        );
    }

    /// A "no" on macOS also removes an earlier install's agent from `LaunchAgents`, which
    /// would otherwise start at the next login with this pairing.
    #[test]
    fn a_no_on_macos_removes_an_earlier_agent() {
        let text = script();
        let no = at(&text, "    # Not in LaunchAgents");
        let branch = &text[at(&text, "  if [ \"$start\" = no ]; then\n    # An earlier")..];
        assert!(no < text.len() - branch.len(), "{text}");
        let exit = at(branch, "exit 0");
        assert!(
            branch[..exit].contains("rm -f \"$agents/mxtp.plist\""),
            "{branch}"
        );
    }

    /// Builds a `sh -c <snippet>` command with `signal` reset to `SIG_DFL`.
    ///
    /// When `cargo test` runs under a parent that ignores `SIGHUP` (such as `nohup`,
    /// background shells, or agent/CI runners), POSIX forbids a non-interactive `sh` from
    /// trapping an already-ignored signal, so `trap ... HUP` would silently become a no-op.
    fn sh_with_default_signal(signal: &str, snippet: &str) -> Command {
        #[derive(Clone, Copy)]
        enum Reset {
            Env,
            Perl,
            None,
        }
        static RESET: std::sync::OnceLock<Reset> = std::sync::OnceLock::new();
        let reset = *RESET.get_or_init(|| {
            if Command::new("env")
                .args(["--default-signal=HUP", "--", "true"])
                .output()
                .is_ok_and(|o| o.status.success())
            {
                Reset::Env
            } else if Command::new("perl")
                .args(["-e", "exit 0"])
                .output()
                .is_ok_and(|o| o.status.success())
            {
                Reset::Perl
            } else {
                Reset::None
            }
        });
        match reset {
            Reset::Env => {
                let mut cmd = Command::new("env");
                cmd.args([
                    &format!("--default-signal={signal}"),
                    "--",
                    "sh",
                    "-c",
                    snippet,
                ]);
                cmd
            }
            Reset::Perl => {
                let mut cmd = Command::new("perl");
                cmd.args([
                    "-e",
                    r#"$SIG{$ARGV[0]} = "DEFAULT"; exec "sh", "-c", $ARGV[1]"#,
                    signal,
                    snippet,
                ]);
                cmd
            }
            Reset::None => {
                let mut cmd = Command::new("sh");
                cmd.args(["-c", snippet]);
                cmd
            }
        }
    }

    /// Runs the part of the script from pairing to the question as `os`, with fakes on
    /// PATH, then sends it `signal`. Returns what the fakes were asked and its stderr.
    fn stopped_by(
        os: &str,
        signal: &str,
        fakes: &[(&str, &str)],
        home: &std::path::Path,
    ) -> (String, String) {
        use std::os::unix::fs::PermissionsExt as _;
        let text = script();
        let from = at(&text, "# Paired:");
        let end = "trap 'exit 130' INT TERM HUP\n";
        let to = at(&text, end) + end.len();
        let dir = tempfile::tempdir().unwrap();
        let log = dir.path().join("calls.log");
        for (name, body) in fakes {
            let fake = dir.path().join(name);
            std::fs::write(
                &fake,
                format!(
                    "#!/bin/sh\necho \"{name} $*\" >> '{}'\n{body}\n",
                    log.display()
                ),
            )
            .unwrap();
            std::fs::set_permissions(&fake, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        let snippet = format!(
            "os={os}\nuid=0\ntmp=$(mktemp)\n{}kill -{signal} $$\nsleep 2\necho not-stopped\n",
            &text[from..to]
        );
        let path = format!(
            "{}:{}",
            dir.path().display(),
            std::env::var("PATH").unwrap()
        );
        let out = sh_with_default_signal(signal, &snippet)
            .env("PATH", path)
            .env("HOME", home)
            .output()
            .unwrap();
        assert!(
            !String::from_utf8_lossy(&out.stdout).contains("not-stopped"),
            "script ignored {signal}; stdout={:?} stderr={:?}",
            String::from_utf8_lossy(&out.stdout),
            String::from_utf8_lossy(&out.stderr),
        );
        (
            std::fs::read_to_string(&log).unwrap_or_default(),
            String::from_utf8_lossy(&out.stderr).into_owned(),
        )
    }

    /// A hang-up stops it like Ctrl-C; when the earlier timer can't start again, it says so
    /// rather than claiming it runs.
    #[test]
    fn a_hang_up_or_a_timer_that_wont_start_is_said_plainly() {
        let home = tempfile::tempdir().unwrap();
        let (calls, err) = stopped_by("linux", "HUP", &[("systemctl", "exit 0")], home.path());
        assert!(
            calls.ends_with(
                "systemctl --user enable --now mxtp.timer\nsystemctl --user enable --now mxtp-wake.service\n"
            ),
            "{calls}"
        );
        assert!(
            err.contains("the earlier mxtp runs on its own again"),
            "{err}"
        );
        let refuses = "case \"$*\" in *\"enable --now\"*) exit 1;; esac; exit 0";
        let (_, err) = stopped_by("linux", "INT", &[("systemctl", refuses)], home.path());
        assert!(err.contains("couldn't be started again"), "{err}");
        assert!(!err.contains("runs on its own again"), "{err}");
    }

    /// On macOS an agent's plist that isn't loaded still starts mxtp at the next login:
    /// stopped part way, the script says so.
    #[test]
    fn a_plist_that_would_start_at_login_is_named() {
        let home = tempfile::tempdir().unwrap();
        let agents = home.path().join("Library/LaunchAgents");
        std::fs::create_dir_all(&agents).unwrap();
        std::fs::write(agents.join("mxtp.plist"), "<plist/>").unwrap();
        let (_, err) = stopped_by("macos", "INT", &[("launchctl", "exit 1")], home.path());
        assert!(err.contains("starts it at your next login"), "{err}");
    }

    /// Stopped part way after pairing (Ctrl-C at the question), an earlier timer runs again
    /// and the script says so.
    #[test]
    fn stopping_part_way_runs_the_earlier_timer_again() {
        use std::os::unix::fs::PermissionsExt as _;
        let text = script();
        let from = at(&text, "# Paired:");
        let to =
            at(&text, "trap 'exit 130' INT TERM HUP\n") + "trap 'exit 130' INT TERM HUP\n".len();
        let dir = tempfile::tempdir().unwrap();
        let log = dir.path().join("systemctl.log");
        let fake = dir.path().join("systemctl");
        std::fs::write(
            &fake,
            format!("#!/bin/sh\necho \"$*\" >> '{}'\nexit 0\n", log.display()),
        )
        .unwrap();
        std::fs::set_permissions(&fake, std::fs::Permissions::from_mode(0o755)).unwrap();
        let snippet = format!(
            "os=linux\nuid=0\ntmp=$(mktemp)\n{}kill -INT $$\nsleep 2\necho not-stopped\n",
            &text[from..to]
        );
        let path = format!(
            "{}:{}",
            dir.path().display(),
            std::env::var("PATH").unwrap()
        );
        let out = sh_with_default_signal("INT", &snippet)
            .env("PATH", path)
            .output()
            .unwrap();
        let err = String::from_utf8_lossy(&out.stderr);
        let calls = std::fs::read_to_string(&log).unwrap();
        assert_eq!(
            calls,
            "--user is-enabled --quiet mxtp.timer\n--user disable --now mxtp.timer\n--user disable --now mxtp-wake.service\n--user disable --now mxtp-daemon.service\n--user disable --now mixtaped.timer\n--user disable --now mixtaped-wake.service\n--user disable --now mixtaped-daemon.service\n--user enable --now mxtp.timer\n--user enable --now mxtp-wake.service\n",
            "{err}"
        );
        assert!(
            err.contains("the earlier mxtp runs on its own again"),
            "{err}"
        );
        assert!(!String::from_utf8_lossy(&out.stdout).contains("not-stopped"));
    }

    /// Stopped part way while upgrading a legacy `mixtaped.timer` machine restores the
    /// legacy timer rather than trying to enable an uninstalled `mxtp.timer`.
    #[test]
    fn stopping_part_way_restores_legacy_mixtaped_timer_when_migrating() {
        let home = tempfile::tempdir().unwrap();
        let legacy_only =
            "case \"$*\" in *\"is-enabled --quiet mxtp.timer\"*) exit 1;; esac; exit 0";
        let (calls, err) = stopped_by("linux", "INT", &[("systemctl", legacy_only)], home.path());
        assert!(
            calls.ends_with(
                "systemctl --user enable --now mixtaped.timer\nsystemctl --user enable --now mixtaped-wake.service\n"
            ),
            "{calls}"
        );
        assert!(
            err.contains("the earlier mxtp runs on its own again"),
            "{err}"
        );
    }

    /// Upgrading a Linux machine with legacy `mixtaped.*` systemd user units disables and
    /// removes all legacy unit files only after installing and enabling `mxtp.*`.
    #[test]
    fn linux_upgrade_disables_and_removes_legacy_mixtaped_units() {
        use std::os::unix::fs::PermissionsExt as _;
        let text = script();
        let start = at(&text, "units=\"${XDG_CONFIG_HOME");
        let end = at(&text, "# Lingering keeps");
        let snippet = format!("start=yes\n{}", &text[start..end]);
        let home = tempfile::tempdir().unwrap();
        let units = home.path().join(".config/systemd/user");
        std::fs::create_dir_all(&units).unwrap();
        for legacy in [
            "mixtaped.service",
            "mixtaped.timer",
            "mixtaped-wake.service",
            "mixtaped-daemon.service",
        ] {
            std::fs::write(units.join(legacy), "[Unit]\n").unwrap();
        }
        std::fs::create_dir_all(home.path().join(".local/bin")).unwrap();
        let m = home.path().join(".local/bin/mxtp");
        std::fs::write(&m, "#!/bin/sh\nexit 0\n").unwrap();
        std::fs::set_permissions(&m, std::fs::Permissions::from_mode(0o755)).unwrap();
        let log = home.path().join("systemctl.log");
        let rm_real = ["/usr/bin/rm", "/bin/rm"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let bin = fake_path(&[
            ("rm", &format!("exec {rm_real} \"$@\"")),
            (
                "systemctl",
                &format!("echo \"$*\" >> '{}'\nexit 0", log.display()),
            ),
        ]);
        let (code, out) = run_snippet(&snippet, bin.path(), home.path());
        assert_eq!(code, 0, "{out}");
        for legacy in [
            "mixtaped.service",
            "mixtaped.timer",
            "mixtaped-wake.service",
            "mixtaped-daemon.service",
        ] {
            assert!(
                !units.join(legacy).exists(),
                "legacy {legacy} must be removed"
            );
        }
        for current in ["mxtp.service", "mxtp.timer", "mxtp-wake.service"] {
            assert!(units.join(current).exists(), "{current} must be written");
        }
        let calls = std::fs::read_to_string(&log).unwrap();
        assert!(
            calls.contains(
                "--user disable --now mixtaped.timer mixtaped.service mixtaped-wake.service mixtaped-daemon.service"
            ),
            "{calls}"
        );
        assert!(calls.contains("--user enable --now mxtp.timer"), "{calls}");
        assert!(
            calls.contains("--user enable --now mxtp-wake.service"),
            "{calls}"
        );
    }

    /// Upgrading a macOS machine with legacy `dev.mixtapeai.mixtaped*` launchd plists boots
    /// them out, removes the legacy plist files, and installs/bootstraps `mxtp.plist` and
    /// `mxtp-wake.plist` (`dev.mxtp.mxtp*`).
    #[test]
    fn macos_upgrade_boots_out_and_removes_legacy_mixtaped_plists() {
        let text = script();
        let start = at(&text, "if [ \"$os\" = macos ]; then\n  # A launchd agent");
        let end = at(&text, "units=\"${XDG_CONFIG_HOME");
        let snippet = format!("os=macos\nuid=501\nstart=yes\n{}", &text[start..end]);
        let home = tempfile::tempdir().unwrap();
        let agents = home.path().join("Library/LaunchAgents");
        let share = home.path().join(".local/share/mixtape");
        std::fs::create_dir_all(&agents).unwrap();
        std::fs::create_dir_all(&share).unwrap();
        for legacy in [
            "mixtaped.plist",
            "mixtaped-wake.plist",
            "mixtaped-daemon.plist",
        ] {
            std::fs::write(agents.join(legacy), "<plist/>").unwrap();
        }
        for legacy in ["mixtaped.plist", "mixtaped-wake.plist"] {
            std::fs::write(share.join(legacy), "<plist/>").unwrap();
        }
        let log = home.path().join("launchctl.log");
        let rm_real = ["/usr/bin/rm", "/bin/rm"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let sed_real = ["/usr/bin/sed", "/bin/sed"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let dirname_real = ["/usr/bin/dirname", "/bin/dirname"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let bin = fake_path(&[
            ("rm", &format!("exec {rm_real} \"$@\"")),
            ("sed", &format!("exec {sed_real} \"$@\"")),
            ("dirname", &format!("exec {dirname_real} \"$@\"")),
            (
                "launchctl",
                &format!("echo \"$*\" >> '{}'\nexit 0", log.display()),
            ),
        ]);
        let (code, out) = run_snippet(&snippet, bin.path(), home.path());
        assert_eq!(code, 0, "{out}");
        for legacy in [
            "mixtaped.plist",
            "mixtaped-wake.plist",
            "mixtaped-daemon.plist",
        ] {
            assert!(
                !agents.join(legacy).exists(),
                "legacy {legacy} must be removed"
            );
        }
        for legacy in ["mixtaped.plist", "mixtaped-wake.plist"] {
            assert!(
                !share.join(legacy).exists(),
                "legacy staged {legacy} must be removed"
            );
        }
        let plist = std::fs::read_to_string(agents.join("mxtp.plist")).unwrap();
        assert!(plist.contains("<string>dev.mxtp.mxtp</string>"), "{plist}");
        let wake = std::fs::read_to_string(agents.join("mxtp-wake.plist")).unwrap();
        assert!(
            wake.contains("<string>dev.mxtp.mxtp-wake</string>"),
            "{wake}"
        );
        let calls = std::fs::read_to_string(&log).unwrap();
        assert!(
            calls.contains("bootout gui/501/dev.mixtapeai.mixtaped\n"),
            "{calls}"
        );
        assert!(
            calls.contains("bootout gui/501/dev.mixtapeai.mixtaped-wake\n"),
            "{calls}"
        );
        assert!(
            calls.contains("bootout gui/501/dev.mixtapeai.mixtaped-daemon\n"),
            "{calls}"
        );
        assert!(
            calls.contains("bootstrap gui/501 ") && calls.contains("mxtp.plist"),
            "{calls}"
        );
        assert!(calls.contains("mxtp-wake.plist"), "{calls}");
    }

    /// If `systemctl --user enable --now mxtp.timer` fails while migrating from legacy
    /// `mixtaped.*` units, the legacy unit files remain intact on disk and `stopped_part_way`
    /// re-enables `mixtaped.timer` and `mixtaped-wake.service`.
    #[test]
    fn linux_failed_mxtp_enable_keeps_legacy_units_and_rolls_back() {
        use std::os::unix::fs::PermissionsExt as _;
        let text = script();
        let stop_start = at(&text, "# Paired:");
        let stop_end =
            at(&text, "trap 'exit 130' INT TERM HUP\n") + "trap 'exit 130' INT TERM HUP\n".len();
        let linux_start = at(&text, "units=\"${XDG_CONFIG_HOME");
        let linux_end = at(&text, "# Lingering keeps");
        let snippet = format!(
            "os=linux\nuid=1000\ntmp=\"$HOME/fake.tmp\"\nstart=yes\n{}\n{}",
            &text[stop_start..stop_end],
            &text[linux_start..linux_end]
        );
        let home = tempfile::tempdir().unwrap();
        let units = home.path().join(".config/systemd/user");
        std::fs::create_dir_all(&units).unwrap();
        for legacy in [
            "mixtaped.service",
            "mixtaped.timer",
            "mixtaped-wake.service",
            "mixtaped-daemon.service",
        ] {
            std::fs::write(units.join(legacy), "[Unit]\n").unwrap();
        }
        std::fs::create_dir_all(home.path().join(".local/bin")).unwrap();
        let m = home.path().join(".local/bin/mxtp");
        std::fs::write(&m, "#!/bin/sh\nexit 0\n").unwrap();
        std::fs::set_permissions(&m, std::fs::Permissions::from_mode(0o755)).unwrap();
        let log = home.path().join("systemctl.log");
        let rm_real = ["/usr/bin/rm", "/bin/rm"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let systemctl = format!(
            "echo \"$*\" >> '{}'\ncase \"$*\" in\n  *\"is-enabled --quiet mxtp.timer\"*) exit 1;;\n  *\"enable --now mxtp.timer\"*) exit 1;;\nesac\nexit 0",
            log.display()
        );
        let bin = fake_path(&[
            ("rm", &format!("exec {rm_real} \"$@\"")),
            ("systemctl", &systemctl),
        ]);
        let (code, out) = run_snippet(&snippet, bin.path(), home.path());
        assert_ne!(code, 0, "failed enable must fail the script: {out}");
        for legacy in [
            "mixtaped.service",
            "mixtaped.timer",
            "mixtaped-wake.service",
            "mixtaped-daemon.service",
        ] {
            assert!(
                units.join(legacy).exists(),
                "legacy {legacy} must remain intact on disk for rollback"
            );
        }
        let calls = std::fs::read_to_string(&log).unwrap();
        assert!(
            calls.ends_with(
                "--user enable --now mixtaped.timer\n--user enable --now mixtaped-wake.service\n"
            ),
            "{calls}"
        );
        assert!(
            out.contains("the earlier mxtp runs on its own again"),
            "{out}"
        );
    }

    /// If `launchctl bootstrap ... mxtp.plist` fails while migrating from legacy
    /// `dev.mixtapeai.mixtaped*` plists, the legacy plists remain intact on disk and
    /// `stopped_part_way` bootstraps `mixtaped.plist` and `mixtaped-wake.plist` back.
    #[test]
    fn macos_failed_mxtp_bootstrap_keeps_legacy_plists_and_rolls_back() {
        let text = script();
        let stop_start = at(&text, "# Paired:");
        let stop_end =
            at(&text, "trap 'exit 130' INT TERM HUP\n") + "trap 'exit 130' INT TERM HUP\n".len();
        let mac_start = at(&text, "if [ \"$os\" = macos ]; then\n  # A launchd agent");
        let mac_end = at(&text, "units=\"${XDG_CONFIG_HOME");
        let snippet = format!(
            "os=macos\nuid=501\ntmp=\"$HOME/fake.tmp\"\nstart=yes\n{}\n{}",
            &text[stop_start..stop_end],
            &text[mac_start..mac_end]
        );
        let home = tempfile::tempdir().unwrap();
        let agents = home.path().join("Library/LaunchAgents");
        let share = home.path().join(".local/share/mixtape");
        std::fs::create_dir_all(&agents).unwrap();
        std::fs::create_dir_all(&share).unwrap();
        for legacy in [
            "mixtaped.plist",
            "mixtaped-wake.plist",
            "mixtaped-daemon.plist",
        ] {
            std::fs::write(agents.join(legacy), "<plist/>").unwrap();
        }
        for legacy in ["mixtaped.plist", "mixtaped-wake.plist"] {
            std::fs::write(share.join(legacy), "<plist/>").unwrap();
        }
        let log = home.path().join("launchctl.log");
        let rm_real = ["/usr/bin/rm", "/bin/rm"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let sed_real = ["/usr/bin/sed", "/bin/sed"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let dirname_real = ["/usr/bin/dirname", "/bin/dirname"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let launchctl = format!(
            "echo \"$*\" >> '{}'\ncase \"$*\" in\n  *\"print \"*\"/dev.mxtp.mxtp\") exit 1;;\n  *\"bootstrap \"*\"/mxtp.plist\") exit 1;;\nesac\nexit 0",
            log.display()
        );
        let bin = fake_path(&[
            ("rm", &format!("exec {rm_real} \"$@\"")),
            ("sed", &format!("exec {sed_real} \"$@\"")),
            ("dirname", &format!("exec {dirname_real} \"$@\"")),
            ("launchctl", &launchctl),
        ]);
        let (code, out) = run_snippet(&snippet, bin.path(), home.path());
        assert_ne!(code, 0, "failed bootstrap must fail the script: {out}");
        for legacy in [
            "mixtaped.plist",
            "mixtaped-wake.plist",
            "mixtaped-daemon.plist",
        ] {
            assert!(
                agents.join(legacy).exists(),
                "legacy {legacy} must remain intact on disk for rollback"
            );
        }
        for legacy in ["mixtaped.plist", "mixtaped-wake.plist"] {
            assert!(
                share.join(legacy).exists(),
                "legacy staged {legacy} must remain intact on disk on failure"
            );
        }
        let calls = std::fs::read_to_string(&log).unwrap();
        assert!(
            calls.ends_with(&format!(
                "bootstrap gui/501 {}\nbootstrap gui/501 {}\n",
                agents.join("mixtaped.plist").display(),
                agents.join("mixtaped-wake.plist").display(),
            )),
            "{calls}"
        );
        assert!(
            out.contains("the earlier mxtp runs on its own again"),
            "{out}"
        );
    }

    /// `mxtp wake` is written with the timer and started after it, on both systems;
    /// when it can't start, the install still finishes and says the timer carries on.
    #[test]
    fn starts_the_wake_listener_after_the_timer_and_survives_without_it() {
        let text = script();
        assert!(text.contains(WAKE_SERVICE) && text.contains("ExecStart=%h/.local/bin/mxtp wake"));
        let written = at(&text, "cat > \"$units/mxtp-wake.service\" <<'UNIT'");
        let reload = at(&text, "systemctl --user daemon-reload");
        let timer = at(
            &text,
            "systemctl --user enable --now mxtp.timer\n# mxtp wake",
        );
        let wake = at(
            &text,
            "if ! systemctl --user enable --now mxtp-wake.service",
        );
        let done = at(
            &text,
            "Done. mxtp checks for updates every minute (log: journalctl",
        );
        assert!(
            written < reload && reload < timer && timer < wake && wake < done,
            "{text}"
        );
        let agent = at(
            &text,
            "  launchctl bootstrap \"gui/$uid\" \"$agents/mxtp.plist\"",
        );
        let wake_agent = at(
            &text,
            "if ! launchctl bootstrap \"gui/$uid\" \"$agents/mxtp-wake.plist\"",
        );
        assert!(agent < wake_agent, "{text}");
        assert!(text.contains("<string>dev.mxtp.mxtp-wake</string>"));

        // Run just that step, under `sh -eu` as the script runs, with a systemctl that
        // refuses: it says so and goes on.
        let end = "\nfi\n";
        let step = &text[wake..wake + text[wake..].find(end).unwrap() + end.len()];
        let fakes = fake_path(&[("systemctl", "exit 1")]);
        let home = tempfile::tempdir().unwrap();
        let (code, out) = run_snippet(&format!("{step}echo went-on\n"), fakes.path(), home.path());
        assert_eq!(code, 0, "{out}");
        assert!(out.contains("mxtp still checks every minute"), "{out}");
        assert!(out.contains("went-on"), "{out}");
    }

    #[test]
    fn says_what_failed_lingering_means() {
        let text = script();
        let linger = at(&text, "if ! loginctl enable-linger");
        assert!(text[linger..].contains("mxtp only runs while you're logged in"));
    }

    /// A folder of fake commands, each `name` running `body`, plus links to the few real
    /// tools the snippets need; nothing else (no git) is on this PATH.
    fn fake_path(fakes: &[(&str, &str)]) -> tempfile::TempDir {
        use std::os::unix::fs::PermissionsExt as _;
        let dir = tempfile::tempdir().unwrap();
        for tool in ["id", "cat", "mkdir", "grep"] {
            let real = ["/usr/bin", "/bin"]
                .iter()
                .map(|d| std::path::Path::new(d).join(tool))
                .find(|p| p.exists())
                .unwrap();
            std::os::unix::fs::symlink(real, dir.path().join(tool)).unwrap();
        }
        for (name, body) in fakes {
            let fake = dir.path().join(name);
            std::fs::write(&fake, format!("#!/bin/sh\n{body}\n")).unwrap();
            std::fs::set_permissions(&fake, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        dir
    }

    /// Runs `snippet` under `/bin/sh -eu` with only `path` on PATH; exit code and output.
    fn run_snippet(snippet: &str, path: &std::path::Path, home: &std::path::Path) -> (i32, String) {
        let out = Command::new("/bin/sh")
            .args(["-eu", "-c", snippet])
            .env_clear()
            .env("PATH", path)
            .env("HOME", home)
            .env("USER", "verify")
            .output()
            .unwrap();
        (
            out.status.code().unwrap_or(-1),
            String::from_utf8_lossy(&out.stdout).into_owned()
                + &String::from_utf8_lossy(&out.stderr),
        )
    }

    /// One run of the preflight: the OS, the fake commands on PATH, and why it stops (None:
    /// it goes on).
    type Case<'a> = (&'a str, &'a [(&'a str, &'a str)], Option<&'a str>);

    /// git is checked before anything is downloaded or paired: missing on Linux, or on a
    /// Mac without the Command Line Tools (whose /usr/bin/git is a stub that opens an
    /// install dialog), the script stops and says what to do.
    #[test]
    fn checks_for_git_before_downloading_or_pairing() {
        let text = script();
        let start = at(&text, "uid=\"$(id -u)\"");
        let git = at(&text, "command -v git");
        let download = at(&text, "echo \"Downloading mxtp");
        let pair = at(&text, "mxtp\" pair \"$hub\" \"$code\"");
        assert!(start < git && git < download && download < pair);
        let preflight = &text[start..download];
        let home = tempfile::tempdir().unwrap();
        let ok = "exit 0";
        let cases: [Case; 6] = [
            (
                "linux",
                &[("systemctl", ok)],
                Some(
                    "git is required for mxtp. Install git first, then re-run this command. Nothing was installed or paired.",
                ),
            ),
            ("linux", &[("systemctl", ok), ("git", ok)], None),
            (
                "macos",
                &[("launchctl", ok), ("git", ok), ("xcode-select", "exit 2")],
                Some(
                    "git (Xcode Command Line Tools) is required. Run 'xcode-select --install' first. Nothing was installed or paired.",
                ),
            ),
            (
                "macos",
                &[("launchctl", ok), ("xcode-select", ok)],
                Some("xcode-select --install"),
            ),
            (
                "macos",
                &[("launchctl", ok), ("git", ok), ("xcode-select", ok)],
                None,
            ),
            // No user services: said first, as before.
            ("linux", &[("git", ok)], Some("no systemd user services")),
        ];
        for (os, fakes, refused) in cases {
            let bin = fake_path(fakes);
            let snippet = format!("os={os}\n{preflight}echo preflight-passed\n");
            let (code, out) = run_snippet(&snippet, bin.path(), home.path());
            match refused {
                Some(why) => {
                    assert_eq!(code, 1, "{os} {fakes:?}: {out}");
                    assert!(out.contains(why), "{os} {fakes:?}: {out}");
                    assert!(!out.contains("preflight-passed"), "{out}");
                }
                None => assert!(
                    out.contains("preflight-passed") && code == 0,
                    "{os} {fakes:?}: {out}"
                ),
            }
        }
    }

    /// Lingering that didn't take (`enable-linger` failing, or `show-user` answering
    /// `Linger=no`) is said, and Done doesn't claim mxtp runs while logged out. No
    /// answer from `show-user` (an old loginctl, a test shim) isn't taken as a no.
    #[test]
    fn lingering_that_didnt_take_is_said_and_done_says_while_logged_in() {
        let text = script();
        let start = at(&text, "# Lingering keeps");
        let desktop = at(&text, "# Add a desktop app-launcher entry");
        let done = at(&text, "finished=yes\nif [ \"$lingers\" = no ]");
        let snippet = format!("{}{}", &text[start..desktop], &text[done..]);
        let home = tempfile::tempdir().unwrap();
        let logged_out = "mxtp checks for updates every minute (log:";
        let only_logged_in = "every minute while you're logged in";
        for (loginctl, lingers) in [
            ("case \"$1\" in enable-linger) exit 1;; esac; exit 0", false),
            (
                "case \"$1\" in show-user) echo Linger=no;; esac; exit 0",
                false,
            ),
            (
                "case \"$1\" in show-user) echo Linger=yes;; esac; exit 0",
                true,
            ),
            ("exit 0", true),
            ("case \"$1\" in show-user) exit 1;; esac; exit 0", true),
        ] {
            let bin = fake_path(&[("loginctl", loginctl)]);
            let (code, out) = run_snippet(&snippet, bin.path(), home.path());
            assert_eq!(code, 0, "{loginctl}: {out}");
            if lingers {
                assert!(out.contains(logged_out), "{loginctl}: {out}");
                assert!(
                    !out.contains("Couldn't turn on lingering"),
                    "{loginctl}: {out}"
                );
            } else {
                assert!(out.contains(only_logged_in), "{loginctl}: {out}");
                assert!(!out.contains(logged_out), "{loginctl}: {out}");
                assert!(
                    out.contains("Couldn't turn on lingering")
                        && out.contains("sudo loginctl enable-linger verify"),
                    "{loginctl}: {out}"
                );
            }
        }
    }

    /// Folders outside the home in `project_roots` get a `ReadWritePaths=` line in the
    /// unit (the sandbox leaves them read-only otherwise); a line that isn't exactly one
    /// plain path never reaches the unit.
    #[test]
    fn folders_outside_the_home_are_named_in_the_unit_and_nothing_else_is() {
        let text = script();
        let start = at(&text, "units=\"${XDG_CONFIG_HOME");
        let end = at(&text, "cat > \"$units/mxtp.timer\"");
        let snippet = &text[start..end];
        let home = tempfile::tempdir().unwrap();
        let printed = [
            "ReadWritePaths=-/srv/work",
            "ReadWritePaths=-/mnt/repos",
            "ReadWritePaths=-/srv/my work",
            "ReadWritePaths=-/srv/%h",
            "ReadWritePaths=-/srv/back\\\\slash",
            "ReadWritePaths=-relative",
            "ExecStart=/bin/evil",
            "ReadWritePaths=-/srv/x ExecStartPre=/bin/evil",
        ];
        let fake = format!(
            "printf '%s\\n' {}",
            printed.map(|l| format!("'{l}'")).join(" ")
        );
        let rm_real = ["/usr/bin/rm", "/bin/rm"]
            .into_iter()
            .find(|p| std::path::Path::new(p).exists())
            .unwrap();
        let bin = fake_path(&[
            ("rm", &format!("exec {rm_real} \"$@\"")),
            ("systemctl", "exit 0"),
        ]);
        std::fs::create_dir_all(home.path().join(".local/bin")).unwrap();
        {
            use std::os::unix::fs::PermissionsExt as _;
            let m = home.path().join(".local/bin/mxtp");
            std::fs::write(
                &m,
                format!("#!/bin/sh\n[ \"$1\" = sandbox-paths ] || exit 9\n{fake}\n"),
            )
            .unwrap();
            std::fs::set_permissions(&m, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        let (code, out) = run_snippet(snippet, bin.path(), home.path());
        assert_eq!(code, 0, "{out}");
        let unit =
            std::fs::read_to_string(home.path().join(".config/systemd/user/mxtp.service")).unwrap();
        assert!(unit.starts_with(SERVICE), "{unit}");
        assert_eq!(
            &unit[SERVICE.len()..],
            "ReadWritePaths=-/srv/work\nReadWritePaths=-/mnt/repos\n"
        );
        // The unit's last section is [Service], so the lines land there.
        let last = SERVICE.rfind("\n[").map_or(0, |i| i + 1);
        assert!(SERVICE[last..].starts_with("[Service]"));
        assert!(SERVICE.contains("ProtectSystem=strict"));
    }

    /// The binary download shows the hub's message instead of curl -f's bare status,
    /// and the checksum is still checked.
    #[test]
    fn a_refused_download_shows_the_hubs_message() {
        let text = script();
        assert!(
            !commands(&text).contains("curl -f"),
            "only the documented command uses -f"
        );
        let status = at(&text, "-w '%{http_code}'");
        let shown = at(&text, "head -c 2000 \"$tmp\" >&2");
        let sum = at(&text, "sha256sum -c");
        assert!(status < shown && shown < sum);
    }

    #[test]
    fn with_no_builds_the_script_says_so() {
        let text = no_builds_script();
        let run = Command::new("sh")
            .args(["-c", &text, "sh", "code"])
            .output()
            .unwrap();
        assert_eq!(run.status.code(), Some(1));
        let err = String::from_utf8_lossy(&run.stderr);
        assert!(err.contains("No mxtp builds on this hub yet"), "{err}");
        assert!(err.contains("Providing mxtp builds to hand out"), "{err}");
        assert!(
            err.contains("https://docs.mxtp.dev/install-hub/#providing-mxtp-builds-to-hand-out"),
            "{err}"
        );
        assert!(err.contains("Nothing was installed or paired."), "{err}");
    }

    fn make_isolated_core_bin(root: &std::path::Path) -> std::path::PathBuf {
        let core_bin = root.join("core-bin");
        std::fs::create_dir_all(&core_bin).unwrap();
        for tool in ["mkdir", "mktemp", "mv", "rm", "cat"] {
            let src = std::path::Path::new("/usr/bin").join(tool);
            let target = if src.exists() {
                src
            } else {
                std::path::Path::new("/bin").join(tool)
            };
            std::os::unix::fs::symlink(target, core_bin.join(tool)).unwrap();
        }
        core_bin
    }

    #[test]
    fn linux_desktop_launcher_is_created_on_desktops_and_skipped_when_headless() {
        use std::os::unix::fs::PermissionsExt as _;

        let text = script();
        let start = at(&text, "# Add a desktop app-launcher entry");
        let end = at(
            &text,
            "finished=yes\nif [ \"$lingers\" = no ]; then\n  echo \"Done.",
        );
        let block = &text[start..end];
        assert!(at(&text, "exit 0\nfi\n\nunits=") < start);

        let write_bin = |dir: &std::path::Path, name: &str, body: &str| {
            let p = dir.join(name);
            std::fs::write(&p, body).unwrap();
            std::fs::set_permissions(&p, std::fs::Permissions::from_mode(0o755)).unwrap();
        };
        let fake_curl = "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n  case \"$1\" in -o) shift; printf PNG > \"$1\" ;; esac\n  shift\ndone\nprintf 200\n";
        let run_block = |extra_env: &[(&str, &str)], path_env: &str, h: &std::path::Path| {
            let mut cmd = Command::new("/bin/sh");
            cmd.args([
                "-eu",
                "-c",
                &format!("hub=\"https://hub.example.ts.net:7443\"\n{block}"),
            ])
            .env_clear()
            .env("HOME", h)
            .env("PATH", path_env);
            for (k, v) in extra_env {
                cmd.env(k, v);
            }
            let out = cmd.output().unwrap();
            assert!(
                out.status.success(),
                "{}",
                String::from_utf8_lossy(&out.stderr)
            );
        };

        let dir = tempfile::tempdir().unwrap();
        let core_bin = make_isolated_core_bin(dir.path());

        // 1. Omarchy desktop with Brave default browser.
        let (bin, home) = (dir.path().join("bin"), dir.path().join("home"));
        std::fs::create_dir_all(&bin).unwrap();
        std::fs::create_dir_all(&home).unwrap();
        write_bin(&bin, "omarchy-launch-webapp", "#!/bin/sh\nexit 0\n");
        write_bin(
            &bin,
            "xdg-settings",
            "#!/bin/sh\necho brave-browser.desktop\n",
        );
        write_bin(&bin, "curl", fake_curl);
        run_block(
            &[],
            &format!("{}:{}", bin.display(), core_bin.display()),
            &home,
        );
        let desktop =
            std::fs::read_to_string(home.join(".local/share/applications/Mixtape.desktop"))
                .unwrap();
        assert!(
            desktop.contains("Exec=omarchy-launch-webapp \"https://hub.example.ts.net:7443/\"")
        );
        assert!(desktop.contains("StartupWMClass=brave-hub.example.ts.net__-Default"));
        assert_eq!(
            std::fs::read(home.join(".local/share/applications/icons/Mixtape.png")).unwrap(),
            b"PNG"
        );

        // 2. Generic Linux desktop (GNOME + Chromium) & 3. Headless Linux skip.
        let (bin2, home2, home3) = (
            dir.path().join("bin2"),
            dir.path().join("home2"),
            dir.path().join("home3"),
        );
        for d in [&bin2, &home2, &home3] {
            std::fs::create_dir_all(d).unwrap();
        }
        write_bin(&bin2, "xdg-settings", "#!/bin/sh\necho chromium.desktop\n");
        write_bin(&bin2, "curl", fake_curl);
        let path2 = format!("{}:{}", bin2.display(), core_bin.display());
        run_block(&[("XDG_CURRENT_DESKTOP", "GNOME")], &path2, &home2);
        let desktop2 =
            std::fs::read_to_string(home2.join(".local/share/applications/Mixtape.desktop"))
                .unwrap();
        assert!(desktop2.contains("Exec=xdg-open \"https://hub.example.ts.net:7443/\""));
        assert!(desktop2.contains("StartupWMClass=chrome-hub.example.ts.net__-Default"));

        run_block(&[], &path2, &home3);
        assert!(
            !home3
                .join(".local/share/applications/Mixtape.desktop")
                .exists()
        );
    }

    #[tokio::test]
    async fn digest_cache_reuses_sha256_until_file_changes() {
        let dir = tempfile::tempdir().unwrap();
        let bin = dir.path().join("mxtp-linux-x86_64");
        std::fs::write(&bin, b"binary-v1").unwrap();
        let cache = DigestCache::default();

        let (first, hit1) = cache.digest(&bin).await.unwrap();
        assert!(!hit1, "first read must be a cache miss");
        assert_eq!(first, sha256_hex(b"binary-v1"));

        let (second, hit2) = cache.digest(&bin).await.unwrap();
        assert!(hit2, "second read of unchanged file must hit cache");
        assert_eq!(second, first);

        // Changing content invalidates the cache entry.
        std::fs::write(&bin, b"binary-v2-updated").unwrap();
        let (third, hit3) = cache.digest(&bin).await.unwrap();
        assert!(!hit3, "modified file must invalidate cache");
        assert_eq!(third, sha256_hex(b"binary-v2-updated"));
        assert_ne!(third, first);
    }
}
