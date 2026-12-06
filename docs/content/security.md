---
title: Security & Trust Model
nav_title: Security
description: How Mixtape protects your agents, passkeys, git repos, MCP secrets, and client machines — and what its boundaries are.
section: Reference
order: 3
---

Mixtape distributes instructions, skills, hooks, and MCP servers that shape what your agents execute. Its security model is designed around verifiable updates, strict separation of secrets, and zero exposure to the public internet.

## Two locks on the hub

1. **Private Tailscale network (`allowed_logins` + `serve_uid`).** The hub never listens on a public network port. It binds a private Unix socket fronted by `tailscale serve` over Tailscale HTTPS. Only Tailscale logins listed in `allowed_logins` can read the hub; other logins and tagged devices receive `403`. The hub trusts the `Tailscale-User-Login` header **only** on connections whose kernel socket peer UID (`SO_PEERCRED`) matches `serve_uid` (`0` / root by default).
2. **WebAuthn passkeys.** Every browser write requires an authenticated passkey session and a masked per-response CSRF token. Security-sensitive actions — adding or removing a passkey, creating a CLI token, setting or removing MCP secrets, revoking a machine's gateway token, or exporting keystore keys — require a **fresh passkey tap**.

## Passkeys, background sync, and verified updates

Every update (`Manifest`) is a numbered JSON snapshot pinning each store repository's exact commit and git tree hash, plus the trusted `owner_keys` and `client_builds` SHA-256 digests:

- **One-tap background sync:** Signing in with your passkey (or clicking **Resume sync**) signs a full-scope delegation (`<state_dir>/delegation.json`, mode `0600`) backed by an ephemeral Ed25519 key. While background sync is on, the hub signs and publishes updates for page saves, CLI writes, built-in MCP writes, and outside commits without prompting on every save.
- **Hard owner-only boundaries:** Even with background sync on, `mixtaped` cryptographically refuses any delegated update that changes `owner_keys` (trusted passkeys) or `client_builds` (signed `mixtaped` digests). Those always wait for a direct passkey tap.
- **Instant revocation:** Clicking **Pause sync** (or running `mixtaped sync pause`) immediately destroys the delegation key, advances `delegations_not_before` (revocation epoch), and persists paused state across sign-ins.
- **Strict verification on every machine:** Before touching any local copy or harness file, `mixtaped` verifies the cryptographic signature against trusted `owner_keys`, verifies the update number strictly increases (preventing replay), checks Linux clock synchronization (`timedatectl`) before trusting a delegated update, unpacks fetched tree packs with `git index-pack --strict` inside an isolated staging directory, verifies the exact signed tree hash, and enforces tree safety rules (file count, byte caps, regular/symlink modes only, no escaping symlinks).

> [!WARNING]
> **Understand the background sync trade-off:** While background sync is enabled, any commit to your knowledge repo — including one written by an agent through `/gateway/mixtape` or via a CLI token — reaches your paired machines automatically (including hooks and MCP servers, and hub-run MCP servers start immediately). If you want to review every change manually before it leaves the hub, keep background sync **Paused** and use **Settings → Updates → Send update** with your passkey.

## What the passkey does and does not protect against

- **Protects against:** stolen git remotes (GitHub is untrusted storage), another device on your tailnet, stolen browser sessions without a fresh tap for sensitive actions, and tampered downloads.
- **Does not protect against a compromised hub host:** the hub serves the page that asks for your tap, holds the active delegation key while background sync is on, and hands out `mixtaped` and initial `owner_keys` during pairing. Treat the hub machine and its user account like a password manager host.
- **Hub machine's own Tailscale login:** because the installer adds the hub machine's login to `allowed_logins`, another local process on the hub machine connecting through `tailscale serve` carries that login and can read the hub (and enrol the first passkey during the first-run window). Run the hub on a machine only you use, or sign the hub machine into Tailscale with a tag or separate login not listed in `allowed_logins`.

## MCP gateway and hub-run sandbox

- **Secrets stay on the hub:** MCP API keys are encrypted one-per-file (`age` X25519) in `<state_dir>/keystore/` and read only into zero-on-drop `Secret<T>` wrappers in memory. Agents receive only their machine's gateway token (stored mode `0600` in `~/.local/state/mixtape-client/gateway/`), never upstream API keys.
- **Signed configs only:** the hub serves and starts user MCP servers only from the `mcp.toml` pinned by the latest cryptographically verified update — never uncommitted edits.
- **Bubblewrap sandbox for `kind = "hub"` servers:**
  - Read-only system binaries/libraries and the command's install directory; private writable server folder and `/tmp`.
  - Hub `$HOME`, keystore, passkeys, sessions, tokens, `hub.toml`, and git repos are hidden.
  - No Linux capabilities, `no_new_privs`, and child processes die with the server.
  - **Network caveat:** hub servers share the hub's network namespace, so they can reach the internet as well as services listening on the hub's loopback, LAN, or tailnet (and can read the hub's pages if the hub machine's login is in `allowed_logins`). Only run hub MCP servers you trust with network access, and avoid running sensitive loopback services (such as remote browser debugging ports) on the hub machine.

## Content scanner

Mixtape scans skills, instructions, memory, hooks, and incoming proposals for prompt-injection patterns, hidden/bidi characters, and credential shapes:

- Flags appear on item rows, item pages, and **Home → To review** without blocking your own edits.
- GitHub auto-updates and agent `add_skill_from_github` calls refuse or hold flagged skills and runnable scripts for owner review.
- Secret detection is a best-effort guard for common credential formats; never rely on it alone to keep secrets out of git.

## `mixtaped` safety invariants on client machines

- Runs as your normal user account, never root (with `ProtectSystem=strict` on Linux systemd).
- Never executes synced skills, instructions, or memory. The only binary it executes is a self-updated `mixtaped` whose SHA-256 digest was signed by your owner passkey.
- Preserves any local file or edit it replaces under `~/.local/state/mixtape-client/replaced/` before writing.
- Keeps local repo copies read-only between checkouts and re-checks target bytes immediately before atomic writes so hand edits made concurrently are never clobbered.

## Release provenance

Prebuilt GitHub releases include `SHA256SUMS` (checked by `deploy/get.sh` and `deploy/install.sh`) and GitHub build-provenance attestations on tagged releases. You can verify any release artifact manually with:

```sh
gh attestation verify <file> \
  -R n0mahd/mixtape \
  --signer-workflow n0mahd/mixtape/.github/workflows/release.yml \
  --source-ref refs/tags/<tag>
```
