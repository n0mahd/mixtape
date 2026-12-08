# Troubleshooting

> Practical fixes for hub installation, pairing errors, passkey issues, sync delays, saving refusals, and MCP sandbox problems.

Source: https://docs.mixtapeai.dev/troubleshooting/

## Hub installation

### Installer pauses at "Putting the hub on your Tailscale network"

Tailscale is waiting for you to enable HTTPS Certificates or Serve on your tailnet. Open the link Tailscale printed in your browser, approve it, and the installer continues automatically.

### "Couldn't keep your services running after you log out"

Enable systemd lingering for your user so the hub stays running when no SSH/desktop session is open:

```sh
sudo loginctl enable-linger "$USER"
```

### "The hub service isn't running"

Check the logs — most often `~/.config/mixtape/hub.toml` has a syntax error or unknown key:

```sh
journalctl --user -u mixtape-hub -n 30
```

Fix `hub.toml`, then restart: `systemctl --user restart mixtape-hub`.

### "Couldn't tell which Tailscale login this machine uses"

The hub machine is signed into Tailscale with a tag (tagged devices have no user login). Create `~/.config/mixtape/hub.toml` manually from `deploy/hub.example.toml` and put your personal Tailscale login in `allowed_logins`.

## Adding a machine & pairing

### `command not found: mixtaped`

- Use the full `curl <hub>/install | sh -s -- <code>` command from **Machines → Add a machine**; it downloads and pairs `mixtaped` in one step.
- On macOS (or minimal shells), `~/.local/bin` may not be on your `PATH`. Run `~/.local/bin/mixtaped` or add `~/.local/bin` to your shell profile.

### `curl: (22) … error: 403`

The hub only answers logins listed in `allowed_logins`. Run `tailscale status` on the machine to confirm it is on your tailnet and signed in as your personal login (not a tagged device).

### `curl: (22) … error: 400` or "This hub has no mixtaped build for …"

The hub's `<state_dir>/dist/` folder does not have a `mixtaped-<os>-<cpu>` build for this machine. Re-run `deploy/get.sh` on the hub to download all four platform builds, or build the missing target manually ([Installing the Hub](/install-hub/#providing-mxtp-builds-to-hand-out)).

### "That pairing code is wrong, has expired or was already used"

Pairing codes are single-use and valid for 15 minutes. After 5 wrong guesses in a minute the hub rate-limits; after 20 wrong guesses it invalidates all pending codes. Press **Add a machine** on the hub to generate a fresh code.

### "This hub's address is …; pair using that"

Use the exact `https://<host>.ts.net:<port>` address configured in `public_url`, never an IP address or short hostname.

## Passkeys

### Locked out or missed the 30-minute first-run window

On the hub machine, run:

```sh
mixtape-hub setup
```

Open the printed one-time URL (or scan its QR code) within 15 minutes to enrol a new passkey.

### "This passkey can't sign updates. Add a passkey that can sign (ES256 or Ed25519)."

Some authenticators generate RSA keys only, which Mixtape does not accept for signing updates. Use Touch ID, Face ID, a phone passkey, a FIDO2 security key, or a password manager that produces ES256 or Ed25519 passkeys.

### "This browser can't use passkeys"

Ensure you are opening the hub over its `https://` `ts.net` URL in a current browser. Passkeys do not work over plain `http://` or raw IP addresses.

## Syncing & `mixtaped`

### A machine is not picking up changes

First inspect **Machines** on the hub to see the last update applied and last seen time. Then run on the machine:

Linux:
```sh
systemctl --user status mixtaped.timer
systemctl --user status mixtaped-wake
journalctl --user -u mixtaped -n 50
mixtaped run --dry-run
```

macOS:
```sh
launchctl print "gui/$(id -u)/dev.mixtapeai.mixtaped" | grep -E 'state|last exit'
tail -n 50 ~/Library/Logs/mixtaped.log
~/.local/bin/mixtaped run --dry-run
```

If the Linux timer is inactive, re-enable it:

```sh
systemctl --user enable --now mixtaped.timer mixtaped-wake.service
loginctl enable-linger "$USER"
```

### Delegated update refused because the clock is not synchronized (Linux)

On Linux, `mixtaped` checks `timedatectl` before accepting a delegated update to ensure delegation expiry checks are trustworthy. Fix NTP sync on the machine, send an owner-signed update, or set `MIXTAPE_SKIP_CLOCK_SYNC_CHECK=1` if the machine syncs time outside systemd.

### Newly paired machine refuses background updates

If your hub's updates already include signed `client_builds` digests, a freshly paired machine may wait for one owner-signed update before accepting delegated background updates. Open **Settings → Updates** and press **Send update** once with your passkey.

### "refused release …"

- The machine trusts the passkeys it learned at pairing (plus newer passkeys introduced by updates signed by an already-trusted passkey). If you signed with a newly added passkey before the machine learned about it, send one update with an older passkey first — or pair the machine again.
- If a machine is running a very old `mixtaped` build from before full-scope background sync, upgrade `mixtaped` on that machine or send an owner-signed update.

### "… is your own folder or file" or "… was left alone"

`mixtaped` never overwrites your own unmanaged files or symlinks. To let Mixtape take over links previously created by an older dotfiles script pointing into a folder (such as `~/Knowledge`), add `adopt = ["~/Knowledge"]` to `~/.config/mixtape/client.toml` (or pass `--adopt ~/Knowledge` to `mixtaped pair`).

### Skill links keep changing back

Another dotfiles manager or old link script is still running on the machine and competing with `mixtaped`. Disable the older script or timer.

## Saving edits

- **"The file changed since you opened it."** Another edit or agent commit landed while the editor was open. Copy your changes, reload the page, and save again.
- **"This file has uncommitted changes made outside Mixtape."** Commit or discard your local uncommitted edits in that git repo first.
- **"… is on `<branch>`, not `main`."** Mixtape commits project edits only to `main`. Switch the repo back to `main`.
- **"This repo has no git name and email set."** Run `git config --global user.name "..."` and `git config --global user.email "..."` on the hub machine.

## MCP servers & sandbox

### Hub-run MCP server shows "Not started"

The hub requires root-owned `bubblewrap` (`/usr/bin/bwrap` or `/bin/bwrap`, or `MIXTAPE_HUB_BWRAP`) to start `kind = "hub"` servers. Install the `bubblewrap` package and restart `mixtape-hub`. On Ubuntu 24.04+, if AppArmor restricts unprivileged user namespaces, ensure bubblewrap is allowed to create user namespaces.

### `project_roots` outside `$HOME` fails on Linux

`mixtaped.service` runs with `ProtectSystem=strict`. Run `mixtaped sandbox-paths` to print the `ReadWritePaths=` lines needed for paths outside `$HOME`, add them to your unit (or re-run the installer), and reload systemd (`systemctl --user daemon-reload`).

## Cookie sync

Start with `mixtaped cookies doctor` on the machine. It prints counts only, never cookie names or values. See [Cookie Sync](/cookies/).

### Nothing syncs

Check `mxtp cookies doctor` first. On a sharing (**source**) machine, both keys must agree: local sharing consent (`mxtp cookies enable --source`) and a **Shares sign-ins** or **Both** role on the hub's **Cookies** page. On a receiving (**sink**) machine, only the hub's **Receives sign-ins** or **Both** role and an open synced Chromium browser (`mxtp cookies launch`) are needed. In **Only allowed sites** mode, nothing is read from browsers or synced until you add at least one site with **Add website** on `/cookies`.

### "CDP on 127.0.0.1:9223: … Run `mixtaped cookies launch` …"

No browser answers on the sink's DevTools port. Run `mixtaped cookies launch` (or click **Open synced browser** in Mixtape desktop) to open a dedicated Chromium profile listening on `127.0.0.1:9223` — note that Chrome/Chromium 136+ ignores `--remote-debugging-port` on the default profile directory unless a separate `--user-data-dir` is passed. Firefox-family browsers can't be sinks.

### "refusing CDP port …: owned by another user"

The browser listening on that port runs as a different OS user, so `mixtaped` won't send it anything. Start the browser as the same user that runs `mixtaped`, or pick a port no other user's browser uses.

### "… can't be decrypted here"

A Chromium browser's cookies are encrypted with a key from the OS keyring. On macOS, choose **Allow** when the Keychain asks for the browser's Safe Storage after `mixtaped` starts (not **Always Allow**, which lets any program read that key without asking). On Linux, `mixtaped` reads the Secret Service through `secret-tool` (`libsecret`) and falls back to KDE KWallet (`kwallet-query`); check that one of those tools is installed and your login keyring is unlocked.

### Revoked, but still signed in

Revoke removes Mixtape's copies from the hub and from your agent machines' browsers. The session itself stays valid at the site until you sign out there.

## Artifacts

### "… need the public listener: set artifact_bind in hub.toml."

Public artifacts, share links and custom domains are served by a separate public listener. Set `artifact_bind` (and `artifact_public_url` for share links) in `~/.config/mixtape/hub.toml`, point a proxy at it, and restart the hub. See [Optional Artifacts settings](/install-hub/#optional-artifacts-settings).

### A domain's check fails

**Check now** looks for the TXT record at `_mixtape-challenge.<domain>`, then fetches a small file over HTTPS through your proxy.

- **TXT record not found:** DNS changes can take a few minutes. If they still don't show, set `artifact_dns_resolver` in `hub.toml` to a public resolver such as `9.9.9.9:53` and restart the hub.
- **"… isn't reaching the public listener yet":** the domain resolves, but your proxy isn't forwarding it to `artifact_bind`. Use the proxy setup shown on the domain's page, and check that the proxy can reach the listener's address.

### Styles, scripts or images are missing

Use relative links between files (`css/site.css`, not `/css/site.css`). An artifact is served under `/a/<slug>/` on the hub and under `/s/<token>/` for share links, so links that start with `/` point outside it there.

### A publish is refused for a secret

Every file is checked for text that looks like a key, token or password. Remove it from the file and publish again. Keys belong in the hub keystore, never in a page.

### An agent's publish didn't go live

An agent's publish to a public artifact, or one with a live share link, always lands in preview. Open the artifact on the hub and **Promote** the version.
