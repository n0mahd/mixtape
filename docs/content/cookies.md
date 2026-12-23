---
title: Cookie Sync
nav_title: Cookies
description: Carry browser sign-ins from the machine you browse on to your agent machines' Chromium, one site at a time, with values encrypted on the hub.
section: Using Mixtape
order: 6
stripe: cookies
---

Cookie sync copies the sign-in cookies of sites you choose from one machine's browser (a **source**) to the Chromium browser on your agent machines (a **sink**), over your Tailscale network. Your agents can then use sites you are already signed in to, without you signing in again on every machine.

It is optional and **off by default**. It is the most sensitive thing Mixtape holds, so read [what it costs](#what-it-costs) before you turn it on.

## How it works

1. A source machine reads its browser's cookie store, read-only, every 30 seconds.
2. It drops every cookie your policy doesn't keep, and the hub's own cookies, before anything leaves the machine.
3. The hub encrypts each kept site's cookies into its vault.
4. Each sink machine fetches the kept cookies and puts them into its running Chromium through the browser's local DevTools port.

Cookie values never go in git, a signed update, a hub page, the CLI's output or a log. Pages and commands show metadata only: domains, cookie names, flags and expiry.

## Turn it on

1. On the hub, open **Settings → Cookies** and turn it on. This needs a fresh passkey tap.
2. Open the **Cookies** page (`/cookies`). Under **Machines**, give each machine a role: **Off**, **Shares sign-ins**, **Receives sign-ins** or **Both**. For a sharing machine, pick which browser to read.
3. On each **sharing** machine, approve sharing in **Mixtape Desktop → This machine → Share this browser's sign-ins** (or via the terminal command below).

Reading a sharing browser needs **both keys**: the role you gave it on the hub, and its own local consent in `client.toml`. Receiving sign-ins is controlled directly from the hub — once a machine's role is **Receives sign-ins** or **Both**, open a synced browser from **Mixtape Desktop → This machine → Open synced browser** (or `mxtp cookies launch` in a terminal; no local `--sink` consent step is required). When viewing `/cookies` inside Mixtape Desktop, the matching machine's row offers a direct **Share sign-ins from this machine** or **Open synced browser** button, with a collapsed **CLI** fallback alongside it.

### On a source machine

In **Mixtape Desktop**, click **Share sign-ins from this machine** on `/cookies` (or open **This machine** from the tray/menu bar and turn on **Share this browser's sign-ins**).

From a terminal on a headless machine:

```sh
mxtp cookies enable --source
```

By default the source reads the browser the hub picked for it, or the most recently used profile. To name one, add `--browser` (repeatable), with an optional profile:

```sh
mxtp cookies enable --source --browser firefox:default-release
mxtp cookies enable --source --browser chrome:Default
```

### On a sink machine

Once the machine's role on the hub is **Receives sign-ins** or **Both**, click **Open synced browser** in **Mixtape Desktop** (from `/cookies` or **This machine**), or start a dedicated Chromium browser with its local DevTools port on from a terminal:

```sh
mxtp cookies launch                                     # opens Chrome/Chromium/Brave/Edge/Ardia on port 9223 with its own profile
mxtp cookies launch --browser chromium --port 9300
mxtp cookies launch --browser ardia --headless          # headless sink (--headless=new --disable-gpu --disable-dev-shm-usage)
mxtp cookies launch --headless --no-sandbox             # explicit opt-in --no-sandbox for Linux containers only
```

`mxtp cookies launch` (or **Open synced browser** in the Mixtape desktop app) starts an installed Chromium-family browser (Chrome, Chromium, Brave, Edge, or Ardia) bound to `127.0.0.1` with a dedicated `--user-data-dir` under Mixtape's state folder (required by Chrome/Chromium 136+, which ignores `--remote-debugging-port` on the default profile) and injects kept cookies immediately. Pass `--headless` on servers or containers without a display; `--no-sandbox` is never enabled by default and is available only as an explicit opt-in for Linux containers. Fresh browser launches always run a full reconciliation so session cookies and anything lost while the browser was closed are restored right away. While the browser stays open, `mxtp` verifies injected cookies against Chrome's live cookie jar (metadata only — never reading values back) and automatically heals missing non-expired, non-device-bound cookies if Chrome drops them after a crash or clear. To save a custom default DevTools port in `client.toml`, you can run `mxtp cookies enable --sink --cdp-port 9300`.

Before sending any cookie, `mxtp` checks that the browser listening on `127.0.0.1:<port>` runs as your own OS user. It never connects to any other address.

### Cookie-blind browser MCP (`mxtp cookies browser-mcp`)

To give an AI agent access to your signed-in sink browser without handing it raw DevTools, arbitrary JavaScript execution, or raw cookies, run Mixtape's pure-Go cookie-blind browser MCP server:

```sh
mxtp cookies browser-mcp                                # stdio JSON-RPC 2.0 MCP server (default)
mxtp cookies browser-mcp --listen 127.0.0.1:9225        # loopback HTTP JSON-RPC 2.0 MCP server
mxtp cookies browser-mcp --listen 0.0.0.0:9225 --auth-token-file /run/secrets/browser-mcp.token
```

- **Cookie-blind & zero JS execution:** Exposes 8 minimal tools (`browser_navigate`, `browser_snapshot`, `browser_click`, `browser_fill`, `browser_press_key`, `browser_scroll`, `browser_screenshot`, `browser_status`) strictly over UID-checked loopback CDP `Target`, `Page`, `Accessibility`, `DOM`, and `Input`. It never invokes `Runtime.*`, `Network.*`, `Storage.*`, `Debugger.*`, or `Page.getResourceContent`.
- **Live allowlist & redirect guard:** Checks `<stateDir>/cookies.json` on every tool call so revoking a site on the hub cuts off the active tab immediately (resetting it to `about:blank`) and closes spawned `target="_blank"` / `window.open` popups via `Target.closeTarget`. Only `https://` URLs on currently allowlisted domains with public IPs are allowed; the Mixtape Hub host, embedded URL credentials, non-`https://` schemes, and private/loopback/link-local/Tailscale IPs are always refused.
- **Redacted outputs & fail-closed HTTP:** Password inputs (including child text nodes and inputs past the DOM-check budget) fail closed as `[redacted]`, secrets in page text and titles fail closed to `[REDACTED]`, filled text is never echoed back, query/fragment strings are stripped from returned URLs, HTTP requests carrying any `Origin` header (even empty) or a non-loopback `Host` header on loopback listeners receive `403 Forbidden`, and binding `--listen` to any non-loopback address requires a regular, symlink-free `0600` `--auth-token-file` verified in constant time.

Local cookie settings live in `[cookies]` in `~/.config/mixtape/client.toml` (`source`, `cdp-port`, `browsers`). You can also toggle local Source consent, open a synced browser, and trigger an immediate cookie sync directly from the **Browser sign-ins** card in the Mixtape desktop companion app. Withdraw local source consent with `mxtp cookies disable --source` (or flip the switch off in the desktop app). To stop a sink, set its role to **Off** on the hub (or run `mxtp cookies disable --sink` to remove injected cookies locally while the browser is open).

## Supported browsers

| Browser | Family | Can be a source | Can be a sink |
|---|---|---|---|
| Firefox, Zen, LibreWolf, Floorp | Firefox | Yes | No |
| Chrome, Chromium, Brave, Edge, Arc, Dia, Ardia | Chromium | Yes | Yes |
| Safari (iOS Safari Web Extension) | Safari | Yes | No |

Sinks are Chromium only, because injection uses the Chrome DevTools Protocol. Desktop browsers are read on Linux and macOS; iOS Safari pushes one site at a time from the Mixtape iOS app's Safari Web Extension (`ios/`).

### On iPhone & iPad (Safari Web Extension)

Sign in normally in real iOS Safari (with Face ID, passkeys, 1Password, or SMS codes), then send that site's cookies to your hub with one tap:

1. Install the **Mixtape** iOS app (`ios/`), make sure Tailscale is on, open **Machines → Add a machine** on your hub, and scan the pairing QR code (with either the Mixtape app's **Scan QR Code** button or the iPhone Camera app — or paste the pairing command).
2. On the hub's **Cookies** page (`/cookies`), set your iPhone's role to **Shares sign-ins** and **Allow** the sites you want to share (or add them with **Allow website**).
3. In iOS **Settings → Apps → Safari → Extensions → Mixtape**, turn on **Allow Extension**.
4. Open a website in Safari, sign in, tap the extensions button in the address bar, choose **Mixtape**, and tap **Sync**.

Each tap sends a partial single-site push (`partial: true`) so syncing one site from Safari never clears other sites you already pushed from your iPhone. Your hub token lives only in the shared iOS Keychain Access Group and is never exposed to web pages or extension JavaScript.

> [!TIP]
> **macOS Keychain.** Chromium browsers on macOS encrypt cookies with a key kept in the Keychain ("Chrome Safe Storage" and similar). When `mxtp` starts and macOS asks to let it read that item, choose **Allow**, not **Always Allow**. **Always Allow** adds the `security` tool to the item's access list, so any program you run could then read that key without asking.

## Choose which sites sync

The **Cookies** page has two modes:

- **Only allowed sites** (default, allowlist): strict manual allowlist privacy — only the websites you add with **Allow website** (or 1-click **Add** under **From your browsers**) sync. Nothing is decrypted from a sharing browser while the list is empty, and non-allowed cookie values or counts never leave a machine.
- **From your browsers (zero-decryption discovery)**: when a sharing machine has local source consent (`[cookies] source = true`) and Cookie Sync is enabled, `mxtp` reads only distinct, normalized domain names from local browsers without decrypting cookies or touching your OS keychain. Banking, payment, password-manager, government, internal, and blocked domains are excluded automatically; remaining sites appear in the collapsible **From your browsers** picker on `/cookies` with calm machine pills, browser badges, and 1-click **Add** (or **Sign in to add** when signed out). Turning Cookie Sync off purges discovered domains immediately.
- **All except blocked** (blocklist): every site syncs except the ones you block. Switching to **All except blocked** needs a fresh passkey tap; switching back to **Only allowed sites** never does (and immediately prunes non-allowed history).

For each domain, or each cookie inside it:

- **Allow website** / **Block website** lets you type a domain or paste a URL (such as `github.com` or `https://bank.example/login`) directly on `/cookies` to allow or block it right away. In **All except blocked** mode or on the **Blocked** tab, the form defaults to **Block website**; in **Only allowed sites** mode it defaults to **Allow website** with a secondary **Block** button.
- **Allow** re-enables a blocked site (or allows a site seen in **All except blocked** mode) in the vault and sends it to your receiving machines.
- **Remove** takes a website off your list, purges its stored cookies from Mixtape, and tells receiving machines to delete them.
- **Block** removes it from the vault and from every receiving machine's browser, and explicitly blocks it from syncing again (handy in **All except blocked** mode).

**Revoke all** (a fresh passkey tap) empties the vault, marks every synced site as blocked, and tells every receiving machine to remove every cookie Mixtape gave it.

> [!IMPORTANT]
> Revoking removes Mixtape's copies, not the session itself. The session stays valid at the site until you sign out there. If you think a machine or the hub was compromised, sign out at each site too.

## Turn it off

Turn the switch in **Settings → Cookies** off. This never asks for a passkey tap, so stopping is always one click. It empties the vault and tells every sink to remove what it was given.

A CLI token can list, revoke and turn cookie sync off, but never turn it on, keep a site, switch to Blocklist or revoke all.

## What is never synced

Whatever the policy says, the hub's own address and its sign-in cookie `__Host-mixtape` are never captured or injected, so no machine can carry your hub session. The hub enforces this, and so does each machine on its own, whatever the hub sends.

## Where values are kept

- Each kept site's cookies are one encrypted file in `<state_dir>/cookies/vault/`, encrypted to the hub keystore's key. The file name is a hash, so it doesn't say which site it holds.
- Metadata (names, flags, expiry, roles) lives in `<state_dir>/cookies/index.json`.
- `mixtape-hub keystore export` does not include cookie values.
- A sink remembers only which cookies it injected (`cookies.json`, mode `0600`), so it removes exactly those and nothing the browser had of its own.

## Check a machine

```sh
mxtp cookies status        # this machine's consent, its hub role, what was injected
mxtp cookies discover      # list local browser domains read-only (zero decryption; supports --json)
mxtp cookies doctor        # browsers found, whether they decrypt, the DevTools port
mxtp cookies sync          # run one sync now (auto-heals missing live-jar cookies)
mxtp cookies sync --force  # force a full sink reconciliation from the hub
```

`mxtp cookies doctor` prints counts only, never a cookie's name or value. It shows this machine's consent, the hub's role for it, each browser profile found and how many of its cookies decrypt, and whether a browser answers on the DevTools port. See [Troubleshooting](/troubleshooting/#cookie-sync) for what its lines mean.

From any machine with a CLI token, you can also manage the hub's side: see [`mxtp cookies`](/cli/#cookie-sync-mxtp-cookies).

## What it costs

Whoever takes over the hub machine holds live sessions for every site you keep, until you sign out at each one. Local source consent, the hard blocks, strict Allowlist mode and one-click Off limit that, but they don't remove it. See [Security](/security/#cookie-sync).
