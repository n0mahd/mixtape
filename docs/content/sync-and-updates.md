---
title: Background Sync & Updates
nav_title: Sync & updates
description: How edits become git commits and signed updates, how one-tap background sync works, instant wake over SSE, and self-updating mixtaped.
section: Using Mixtape
order: 7
---

Every edit in Mixtape travels through a verifiable pipeline: **commit → sign → fetch pinned trees → plan → atomic apply → report**.

## How a change travels

1. **Commit:** saving in the hub UI, running a `mixtaped` CLI command, calling a tool on the built-in `mixtape` MCP server, or committing directly to your knowledge repo creates a standard git commit.
2. **Scan:** the content scanner checks files for risky instructions or credential shapes and flags them (never blocking a save).
3. **Sign & publish:** when background sync is on, the hub's background worker builds update `N`, pins your knowledge repo (and pushed public skills repo) by exact commit and tree hash, signs the manifest with its passkey-authorised delegation key, pushes the exact signed commit to your git remote (if configured), stores the verified update, and reloads the MCP gateway.
4. **Instant wake:** the hub notifies connected machines of the new update number `N` over `GET /api/events` (server-sent events). `mixtaped wake` triggers a pass within a second or two; the 1-minute timer stays active as a fallback.
5. **Verify & fetch:** `mixtaped` verifies the cryptographic signature, checks that `N` is strictly greater than its last applied update, fetches only missing objects as a delta tree pack from `GET /api/source/{key}/{commit}` (falling back to the git remote if configured and the hub cannot answer), unpacks into a staged repo with `git index-pack --strict`, and verifies the exact signed tree hash and tree safety limits.
6. **Plan & apply:** before replacing anything, `mixtaped` preserves any local edits in `~/.local/state/mixtape-client/replaced/`, checks out read-only copies under `~/.local/share/mixtape/sources/`, computes a pure plan, writes only Mixtape-managed config entries atomically, and reports its status back to the hub.

## Background sync (one passkey tap)

When you sign in to the hub with your passkey (or complete first-run setup), that single tap also signs a full-scope delegation (`<state_dir>/delegation.json`, mode `0600`) that lets the hub sync changes to your machines automatically:

- **Top transport bar indicator:** shows **Synced** (emerald), **Syncing…** (amber, breathing), or **Paused** (muted amber). Clicking it opens **Settings → Background sync**.
- **What syncs automatically:** UI saves, CLI commands, built-in MCP server writes, outside commits detected by the hub's 2-second ref watcher, and clean GitHub skill auto-updates.
- **What always waits for your own passkey tap:**
  - Changing the list of trusted owner passkeys (`owner_keys`)
  - Publishing a new `mixtaped` client binary digest (`client_builds`)
  - Any update while background sync is paused
  - Flagged, edited, or executable GitHub skill auto-updates (held in **Home → To review**)
- **Failed git push:** if pushing to your git remote fails, Home displays a calm **Not synced yet** notice (never asking for a passkey) and retries on a doubling backoff from 30 seconds up to 15 minutes.
- **Held changes (Not synced):** when background sync holds a change it may not sign on its own (with an older routine-only delegation, an agent's write, a hook or an MCP server change), the indicator reads **Not synced** and both **Home → To review** and **Settings → Updates** show **Send update**. One passkey tap sends everything waiting. Signing in again—or clicking **Upgrade sync** in **Settings → Background sync**—replaces an older routine-only delegation with full background sync, so these changes then sync on their own.

### Pausing and resuming sync

- **Pause sync:** click **Pause sync** under **Settings → Background sync** or run `mixtaped sync pause` from any workstation with a CLI token. Pausing immediately destroys the delegation key, advances the revocation epoch carried by the next update, and stays paused across future browser sign-ins until you explicitly resume it.
- **Resume sync:** click **Resume sync** in **Settings → Background sync** and tap your passkey once. A CLI token can pause sync, but can never resume it or sign updates.

## Signed self-updating `mixtaped`

When you place newer `mixtaped` builds in `<state_dir>/dist/` on the hub and send an owner-signed update (**Settings → Updates → Send update**):

1. The signed manifest records the SHA-256 digest of each platform's build (`client_builds`). Background sync carries those digests forward untouched and machines refuse any delegated update that attempts to change them.
2. On its next pass, `mixtaped` downloads the matching binary, verifies its SHA-256 digest before making it executable, installs it under `~/.local/lib/mixtape/versions/`, swaps `~/.local/bin/mixtaped`, and runs the new build's first pass.
3. If the new build fails its first pass, `mixtaped` automatically rolls back to the previous version.

> [!NOTE]
> Self-update applies to machines where `~/.local/bin/mixtaped` was installed by Mixtape's installer. Machines installed from a system package or build folder are upgraded manually.

## Working offline

Every paired machine keeps read-only local copies of its synced trees under `~/.local/share/mixtape/sources/`. If the hub is unreachable or your laptop is offline:

- All installed agents keep using their linked skills, instructions, hooks, and local MCP servers without interruption.
- `mixtaped` makes no changes and prints nothing once an outage has been reported.
- Proposals made via Local Mixtape wait in `~/.local/state/mixtape-client/outbox/` and flush automatically when connectivity returns.
