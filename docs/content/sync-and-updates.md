---
title: Background Sync & Updates
nav_title: Sync & updates
description: How edits become git commits and signed updates, how one-tap background sync works, instant wake over SSE, and self-updating mxtp.
section: Using Mixtape
order: 7
---

Every edit in Mixtape travels through a verifiable pipeline: **commit → sign → fetch pinned trees → plan → atomic apply → report**.

## How a change travels

1. **Commit:** saving in the hub UI, running an `mxtp` CLI command, calling a tool on the built-in `mixtape` MCP server, or committing directly to your knowledge repo creates a standard git commit.
2. **Scan:** the content scanner checks files for risky instructions or credential shapes and flags them (never blocking a save).
3. **Sign & publish:** when background sync is on, the hub's background worker builds update `N`, pins your knowledge repo (and pushed public skills repo) by exact commit and tree hash, signs the manifest with its passkey-authorised delegation key, pushes the exact signed commit to your git remote (if configured), stores the verified update, and reloads the MCP gateway.
4. **Instant wake:** the hub notifies connected machines of the new update number `N` over `GET /api/events` (server-sent events). `mxtp wake` triggers a pass within a second or two; the 1-minute timer stays active as a fallback.
5. **Verify & fetch:** `mxtp` verifies the cryptographic signature, checks that `N` is strictly greater than its last applied update, fetches only missing objects as a delta tree pack from `GET /api/source/{key}/{commit}` (falling back to the git remote if configured and the hub cannot answer), unpacks into a staged repo with `git index-pack --strict`, and verifies the exact signed tree hash and tree safety limits.
6. **Plan & apply:** before replacing anything, `mxtp` preserves any local edits in `~/.local/state/mixtape-client/replaced/`, checks out read-only copies under `~/.local/share/mixtape/sources/`, computes a pure plan, writes only Mixtape-managed config entries atomically, and reports its status back to the hub.

## Background sync (one passkey tap)

When you sign in to the hub with your passkey (or complete first-run setup), that single tap also signs a full-scope delegation (`<state_dir>/delegation.json`, mode `0600`) that lets the hub sync changes to your machines automatically:

- **Top transport bar indicator:** shows **Synced** (emerald), **Syncing…** (amber, breathing), or **Paused** (muted amber). Clicking it opens **Settings → Background sync**.
- **What syncs automatically:** UI saves, CLI commands, built-in MCP server writes, outside commits detected by the hub's 2-second ref watcher, and clean GitHub skill auto-updates.
- **What always waits for your own passkey tap:**
  - Changing the list of trusted owner passkeys (`owner_keys`)
  - Publishing a new `mxtp` client binary digest (`client_builds`)
  - Any update while background sync is paused
  - Flagged, edited, or executable GitHub skill auto-updates (held in **Home → To review**)
- **Failed git push:** if pushing to your git remote fails, Home displays a calm **Not synced yet** notice (never asking for a passkey) and retries on a doubling backoff from 30 seconds up to 15 minutes.

### Pausing and resuming sync

- **Pause sync:** click **Pause sync** under **Settings → Background sync** or run `mxtp sync pause` from any workstation with a CLI token. Pausing immediately destroys the delegation key, advances the revocation epoch carried by the next update, and stays paused across future browser sign-ins until you explicitly resume it.
- **Resume sync:** click **Resume sync** in **Settings → Background sync** and tap your passkey once. A CLI token can pause sync, but can never resume it or sign updates.

## Signed self-updating `mxtp`

When you place newer `mxtp` builds in `<state_dir>/dist/` on the hub and send an owner-signed update (**Settings → Updates → Send update**):

1. The signed manifest records the SHA-256 digest of each platform's build (`client_builds`). Background sync carries those digests forward untouched and machines refuse any delegated update that attempts to change them.
2. **In-app review & signing in Mixtape Desktop:** After enrolling your machine in one click under **Settings → Passkeys → Enroll this device**, pressing **Send update** opens a native review and signing modal right inside Mixtape Desktop showing the update number, spaced 4-byte verification code, client builds, passkey changes, hook diffs, MCP servers, and scanner flags — letting you sign directly with macOS Touch ID / Secure Enclave, the Linux Polkit fingerprint/password helper, or your encrypted Passkey PIN (with a one-click **Open in browser** fallback anytime for hardware security keys or phone passkeys).
3. On its next pass, `mxtp` downloads the matching binary, verifies its SHA-256 digest before making it executable, installs it under `~/.local/lib/mixtape/versions/`, swaps `~/.local/bin/mxtp`, and runs the new build's first pass.
4. If the new build fails its first pass, `mxtp` automatically rolls back to the previous version.

> [!NOTE]
> Self-update applies to machines where `~/.local/bin/mxtp` was installed by Mixtape's installer. Machines installed from a system package or build folder are upgraded manually.

## Updating Mixtape Desktop, Hub & connected machines

Mixtape checks quietly in the background for newer versions of Mixtape Desktop and Mixtape Hub and surfaces a single calm button in the **bottom-left corner of the sidebar rail** only when an update is ready — when everything is up to date, it stays completely hidden:

1. **Bottom-left update button & popover:**
   - **Hidden when up to date:** zero clutter while you work.
   - **Update ready:** shows a quiet **Update** pill (compact icon with a subtle dot in a collapsed rail). Click it to open a small anchored popover above the button showing what is ready — **Mixtape Desktop**, **Mixtape Hub**, and/or staged **Machine updates ready** — with one-click **Update** (or **Stage updates** on read-only/container Hubs, and **Send to machines** when staged client builds are waiting for your passkey tap).
   - **One-click Desktop restart:** once Mixtape Desktop finishes downloading and installing, the bottom-left button becomes **Restart to update**. Clicking it restarts Mixtape Desktop directly from any page.
   - **One-click Hub update & reload:** clicking **Update** for Mixtape Hub asks for a fresh passkey tap (`hub_update`), downloads and verifies all binaries, stages client builds for connected machines, swaps the Hub binary atomically, restarts in place, and reloads the page automatically once the new version answers.
2. **Manual checks & settings:**
   - **Settings → Updates** (`/settings#updates`) displays the current Mixtape Hub version, a quiet **Check now** button, **Update Hub** / **Stage updates** when available, connected-machine rollout (**Send update**), and an optional collapsed **Advanced** section for terminal installs.
   - **This machine → App updates** (`/_desktop/this-machine#app-updates`) and the system tray menu offer the same calm status and **Check now** / **Update** / **Restart to update** controls for Mixtape Desktop (plus a compact update strip in the unpaired/offline window).
3. **Verification & atomic swap:**
   - Both Mixtape Desktop and Mixtape Hub resolve updates strictly over HTTPS, verify the offline owner-signed Ed25519 `SSHSIG` release signature (`SHA256SUMS.sig`) and `# mixtape-release: <tag>` header fail-closed before trusting `SHA256SUMS`, verify exact SHA-256 digests before replacing any file, probe the host binary, and swap atomically (`Mixtape.app` on macOS, `~/.local/bin/mixtape-desktop` or `~/.local/bin/mxtp` / versioned symlink on Linux).
   - On read-only or externally managed Hub installs (such as containers or system packages), **Stage updates** still prepares verified client binaries for connected machines without attempting to overwrite the Hub binary.

## Working offline

Every paired machine keeps read-only local copies of its synced trees under `~/.local/share/mixtape/sources/`. If the hub is unreachable or your laptop is offline:

- **Mixtape Desktop stays browsable offline:** paired Mixtape Desktop opens **Home**, **Skills**, **Instructions**, **Memory**, **Hooks**, **MCP**, **Artifacts**, and **This machine** straight from local synced files. Trying to open a live-only page or edit while disconnected shows a calm **Back to Local Mixtape** recovery card instead of a dead error page, and open local views refresh automatically as soon as `mxtp` syncs again.
- All installed agents keep using their linked skills, instructions, hooks, and local MCP servers without interruption.
- `mxtp` makes no changes and prints nothing once an outage has been reported.
- Proposals made via Local Mixtape wait in `~/.local/state/mixtape-client/outbox/` and flush automatically when connectivity returns.
