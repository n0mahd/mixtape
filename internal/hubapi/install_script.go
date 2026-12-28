package hubapi

import "strings"

const installServiceUnit = `# mxtp: keeps this login's agents in step with the owner's signed updates.
# One per OS account on each machine, as a user service; never as root.
# The hub's install script (curl <hub>/install | sh -s -- <code>) writes this file and
# mxtp.timer to ~/.config/systemd/user and enables the timer.
#
# Links an older setup made can be handed over to mxtp by listing the folders they
# point into under ` + "`adopt`" + ` in ~/.config/mixtape/client.toml (or ` + "`mxtp pair --adopt DIR`" + `);
# mxtp then repoints them into its own copies.
[Unit]
Description=Mixtape client: apply the latest signed update

[Service]
Type=oneshot
Environment="PATH=%h/.local/bin:%h/.t3/bin:/usr/local/bin:/usr/bin:/bin"
ExecStart=%h/.local/bin/mxtp run
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
# Home stays writable: harness configs, links and local copies live there. Everything
# else is read-only, so the install script adds a ` + "`ReadWritePaths=-<dir>`" + ` line below for
# each folder outside the home that mxtp writes to (project_roots and memory_store in
# client.toml; ` + "`mxtp sandbox-paths`" + ` prints them, ` + "`mxtp status`" + ` names any missing).
# Keep [Service] the last section: those lines are appended to the end of this file.
ProtectSystem=strict
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
LockPersonality=yes
ProtectKernelTunables=yes
SystemCallArchitectures=native
TimeoutStartSec=10min
`

const installTimerUnit = `# Runs mxtp.service every minute, to apply the latest update. See mxtp.service.
# A run with nothing new is one GET and one POST to the hub and writes nothing here.
[Unit]
Description=Run mxtp every minute

[Timer]
OnBootSec=2min
OnCalendar=*:*:00
Persistent=true

[Install]
WantedBy=timers.target
`

const installWakeServiceUnit = `# mxtp wake: starts mxtp.service as soon as the hub stores a newer update, instead
# of waiting for mxtp.timer's next minute. The timer stays on as the fallback; when this
# service is stopped or can't reach the hub, nothing else changes.
# The hub's install script writes this file to ~/.config/systemd/user and enables it.
#
# It holds one connection to the hub open (GET /api/events, the machine's token) and hears
# only the newest update's number; it reads client.toml and state.json and writes nothing,
# so the whole home is read-only to it. It asks systemd over the user bus
# ($XDG_RUNTIME_DIR/bus, an AF_UNIX socket) to start mxtp.service, without waiting;
# the pass runs in mxtp.service's own sandbox.
[Unit]
Description=Mixtape client: apply a new update as soon as the hub has it

[Service]
ExecStart=%h/.local/bin/mxtp wake --trigger=systemd
Restart=always
RestartSec=5
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=read-only
ReadOnlyPaths=-%h/.config/mixtape -%h/.local/state/mixtape-client
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
LockPersonality=yes
RestrictRealtime=yes
ProtectKernelTunables=yes
SystemCallArchitectures=native

[Install]
WantedBy=default.target
`

const installMacOSPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- mxtp on macOS: a launchd agent for this login that runs mxtp run every minute,
     like mxtp.timer on Linux. The installer fills in __HOME__ and writes it to
     ~/Library/LaunchAgents/mxtp.plist. -->
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.mxtp.mxtp</string>
  <key>ProgramArguments</key>
  <array>
    <string>__HOME__/.local/bin/mxtp</string>
    <string>run</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>__HOME__</string>
    <key>PATH</key>
    <string>__HOME__/.local/bin:__HOME__/.t3/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>StartInterval</key>
  <integer>60</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>AbandonProcessGroup</key>
  <true/>
  <key>StandardOutPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
  <key>StandardErrorPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
</dict>
</plist>
`

const installMacOSWakePlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- mxtp wake on macOS: a launchd agent for this login that listens to the hub and
     kickstarts mxtp's own agent (dev.mxtp.mxtp) as soon as the hub has a newer
     update, like mxtp-wake.service on Linux. mxtp.plist's every-minute run stays the
     fallback. The installer fills in __HOME__ and writes it to
     ~/Library/LaunchAgents/mxtp-wake.plist. -->
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.mxtp.mxtp-wake</string>
  <key>ProgramArguments</key>
  <array>
    <string>__HOME__/.local/bin/mxtp</string>
    <string>wake</string>
    <string>--trigger=launchd</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>__HOME__</string>
    <key>PATH</key>
    <string>/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>5</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
  <key>StandardErrorPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
</dict>
</plist>
`

func installScriptText(origin, sums string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# Installs mxtp for this account and pairs it with the Mixtape hub at ")
	b.WriteString(origin)
	b.WriteString(".\n# Usage: curl -fsSL ")
	b.WriteString(origin)
	b.WriteString("/install | sh -s -- <pairing code>\n")
	b.WriteString(`set -eu
# No apostrophes inside ${...}: macOS's /bin/sh (bash 3.2) reads one as an open quote.
if [ -z "${1:-}" ]; then
  echo "Give the pairing code from the hub's Machines page." >&2
  exit 1
fi
# A code may come in groups (K7QF 9XMR2D); the hub ignores spaces and hyphens.
code="$*"
hub="`)
	b.WriteString(origin)
	b.WriteString(`"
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
`)
	b.WriteString(sums)
	b.WriteString(`  *) echo "This hub has no mxtp build for $os on $arch." >&2; exit 1 ;;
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
status="$(curl -sSL -w '%{http_code}' -o "$tmp" "$hub/install/mxtp-$os-$arch")" || {
  echo "Couldn't download mxtp from $hub. Nothing was installed or paired." >&2
  exit 1
}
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

if [ "$os" = macos ]; then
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
`)
	b.WriteString(installMacOSPlist)
	b.WriteString(`PLIST
  # The second agent, mxtp wake, beside the first: it starts a pass as soon as the
  # hub has a newer update. Kept out of LaunchAgents too when nothing should run yet.
  wake_plist="$(dirname "$plist")/mxtp-wake.plist"
  cat <<'PLIST' | sed "s|__HOME__|$HOME|g" > "$wake_plist"
`)
	b.WriteString(installMacOSWakePlist)
	b.WriteString(`PLIST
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

units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
mkdir -p "$units"
cat > "$units/mxtp.service" <<'UNIT'
`)
	b.WriteString(installServiceUnit)
	b.WriteString(`UNIT
# Folders outside the home that mxtp writes to (project_roots in client.toml) stay
# read-only under the unit's ProtectSystem=strict unless it names them. mxtp prints
# one ReadWritePaths= line per folder; only plain absolute paths are let through.
"$HOME/.local/bin/mxtp" sandbox-paths | grep -E '^ReadWritePaths=-/[^[:space:][:cntrl:]"\\%]+$' >> "$units/mxtp.service" || true
cat > "$units/mxtp.timer" <<'UNIT'
`)
	b.WriteString(installTimerUnit)
	b.WriteString(`UNIT
cat > "$units/mxtp-wake.service" <<'UNIT'
`)
	b.WriteString(installWakeServiceUnit)
	b.WriteString(`UNIT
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
login="${USER:-$(id -un)}"
lingers=yes
if ! loginctl enable-linger "$login" >/dev/null 2>&1; then
  lingers=no
elif [ "$(loginctl show-user "$login" -p Linger 2>/dev/null || true)" = "Linger=no" ]; then
  lingers=no
fi
if [ "$lingers" = no ]; then
  echo "Couldn't turn on lingering (loginctl enable-linger), so mxtp only runs while you're logged in. To keep it running when you're logged out, ask an admin to run: sudo loginctl enable-linger $login" >&2
fi
# Add a desktop app-launcher entry on Linux desktops (skipped on headless machines, macOS,
# and when the native Mixtape Desktop app is already installed).
if command -v omarchy-launch-webapp >/dev/null 2>&1 || [ -n "${XDG_CURRENT_DESKTOP:-}" ] || [ -n "${DISPLAY:-}" ] || [ -n "${WAYLAND_DISPLAY:-}" ]; then
  apps="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
  if [ ! -f "$apps/mixtape.desktop" ] && [ ! -x "$HOME/.local/bin/mixtape-desktop" ] && ! command -v mixtape-desktop >/dev/null 2>&1; then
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
fi
finished=yes
if [ "$lingers" = no ]; then
  echo "Done. mxtp checks for updates every minute while you're logged in (log: journalctl --user -u mxtp)."
else
  echo "Done. mxtp checks for updates every minute (log: journalctl --user -u mxtp)."
fi
`)
	return b.String()
}
