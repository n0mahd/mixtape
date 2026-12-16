# Home: Get started, tiles and To review

Home is masthead-free (`<h1 class="sr">Mixtape</h1>`; the cassette mark and `MIXTAPE` wordmark sit in the persistent left rail / mobile top bar). When the Live Work Board has waiting items, Home opens with a compact **Needs you** banner (`[data-board-overview-banner]`) linking to `/board`. A new writable hub then shows **Get started**, a three-step checklist: 1. Add your passkey, 2. Import what's here, 3. Add a machine. Each step is read from what the hub holds (nothing is recorded), and once all three are done the sheet is gone (signing in with your first passkey automatically enables background sync and sends Update #1 inline). Below are the striped count tiles (Skills, Instructions, Memory, Hooks, MCP servers, plus conditional Subagents, Cookies, and Artifacts tiles when enabled) and prioritized **To review** (which holds the dismissible agent prompt tip while signed in). Unmatched browser HTML routes render a styled Tactile Studio **Not found** (`404`, `"Not in the mixtape."`, **Back to Home**) page while API/CLI callers stay plain text.

## Routes
- `GET /`
- `GET /ui/events` (owner-only SSE generation tick stream for zero-polling UI live refresh; `HEAD` `/ui/events` also acts as an auth probe)

## Sub-features
- **Work Board Needs-you banner (`[data-board-overview-banner]`)**: rendered at the top of `/` only when `Needs you > 0` (`"1 item needs you"` / `"N items need you"`, top headline, `project · machine`, and **Open board** → `/board`).
- **Step 1**: done once the hub holds a passkey AND background sync is settled (`has_passkey && (delegation.is_active || delegation.is_paused)`). Until then it offers **Create passkey** (`/signin?next=/`) when no passkey exists, **Sign in** (`/signin?next=/`) when signed out, or **Turn on sync** (`button[data-delegation-unlock]`) when signed in with sync unsettled.
- **Step 2**: done once Mixtape holds anything. Until then it counts what this machine has outside Mixtape ("3 skills, 2 notes and 1 hook on this machine") and **Import** leads to the first page that has some (Tidy up, Memory's or Hooks' Outside Mixtape); with nothing found it offers **New skill**.
- **Step 3**: done once a machine is paired ("laptop paired"); until then **Add** leads to Machines.
- Only the first step left with an action has the solid button; the rest are plain.
- No duplicates: while step 2 is open, To review leaves outside items to it.
- **To review**: groups waiting items by priority (`Sync`, `Flags & problems`, `Incoming & updates`); the group `<h3>` headings render only when at least 2 groups are non-empty:
  - **Sync**: sync notices (`Paused` → **Resume**, `Off` → **Turn on**, `NeedsTap` → `POST /send/review` **Send update**, failed push / `"Not synced yet"`) and pending `mxtp` builds (`/settings#updates` → **Send update**).
  - **Flags & problems**: unacknowledged content scanner flags (red `!`, a few words, `<a class="row" data-flagged>` link with `Review` cue to the item's page; owner-dismissed SHA-256-pinned flags are filtered out automatically), inline global hook script repairs (`POST /hooks/{scope}/{name}/script` **Import**, `POST /hooks/{scope}/{name}/machine` **This machine only** — templates post to `/hooks/global/<name>/<action>`, and `pair` or signed-out rows render statically without a button), project skills Claude can't use, catalog problems, and hook `machines` limit mismatches (paired-machine runtime/sync faults stay on `/machines`).
  - **Incoming & updates**: held auto-updated skills (`[data-held]` → **Review**), proposals sent by paired machines or agents (notes → `/memory#from-machines`; single-kind hooks/skills/subagents/instructions → `/hooks#hook-proposals`, `/skills#skill-proposals`, `/subagents#subagent-proposals`, `/instructions#instruction-proposals`; mixed batches → `/proposals`), Tidy up's offer, outside notes on the hub or legacy machines (**Import** to `/memory#outside`, never on Machines, decision 0089), local/remote outside hooks (**Review** to `/hooks#outside`), and Cookie sync new-domain notices (`"{n} new domain(s) seen on {machine}"` → **Review** `/cookies?show=new` in blocklist mode).
- **Dismissible agent prompt tip (`[data-home-tip]`)**: rendered **inside `To review`** only when `page.signed_in && review_count() > 0`, with **Copy prompt** (`[data-home-tip-copy]`) and **Dismiss** (`[data-home-tip-dismiss]`, stored in `localStorage["mixtape.homeAgentTipDismissed"]`).
- A read-only hub (`s.writer.is_none()`, i.e. `public_url` unset) shows no Get started; a writable hub with no passkeys configured **does** show Get started.
- **Tiles**: core tiles are hidden while Mixtape holds no catalog items and finds no outside hooks (`found_hooks == 0`). When enabled, **Cookies** and **Artifacts** opt-in tiles render even on an empty hub (`0` / `"No domains synced yet"` / `"None yet"`), while **Subagents** renders on an empty hub whenever stored subagents, local/remote outside subagents, or pending subagent proposals exist. Five core stripe tiles (Skills, Instructions, Memory, Hooks, MCP servers — Skills and Instructions append `?scope=all` only when projects exist), plus conditional **Subagents** (indigo stripe, after MCP), **Cookies** (magenta stripe), and **Artifacts** (unstriped) tiles when enabled. Five columns on desktop (switching to 3 columns automatically when 6+ tiles exist), three under 1000 px, two on phones (odd last tile spans full width).
- **Styled Tactile Studio 404 (`templates/not_found.html`, `html_not_found`)**: browser `GET`/`HEAD` requests accepting `text/html` on unmatched or missing routes (excluding `/api`, `/api/*`, `/gateway`, `/gateway/*`, `/static`, `/static/*`, `/install`, `/install/*`, `/mcp`, `/ui/events`, `/.well-known/*`, `/oauth`, `/oauth/*`, `/a`, `/a/*`, `/board/preview/*`, `/sw.js`, `/favicon.ico`, `/manifest.webmanifest`; note `/s/*` lives on the separate public artifact listener, not the hub router) render HTTP `404` with `"Not in the mixtape."` and **Back to Home** (`/`), omitting `data-ui-gen`; in `PasskeyOnly` mode when unauthenticated, non-exempt unknown `GET`/`HEAD` routes redirect `303` → `/signin?next=...` via `require_login`, while `passkey_only_exempt` missing paths (e.g. `/auth/...`, `/setup/...`) fail closed with a minimal HTML `404` without store reads. API/CLI/non-HTML callers receive `text/plain` `"Not in the mixtape.\n"`.
- Live refresh (`GET /ui/events`): safe signed-in `GET` pages (never `POST`-rendered HTML, fragments, 404s, editors, wizards, confirmation/review, or auth pages) emit `data-ui-gen` on `<body>` and open `/ui/events` while visible (closing when hidden, reconnecting on visibility/focus; capped at 16 streams); any hub mutation bumps the monotonic integer generation counter so idle pages refresh without polling or clobbering active edits. Unit tests in `crates/mixtape-web/src/ui_events.rs`.

## How to get to it (user POV)
Open the hub (`/`).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id home-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id home-check` passed.

- **Inspect Home tiles, checklist, and To review.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id home-check goto /`, `snapshot --path home/home.aria.txt`, `screenshot --path home/home-desktop-light.png --viewport desktop --theme light`, `--path home/home-desktop-dark.png --viewport desktop --theme dark`, `--path home/home-phone-light.png --viewport phone --theme light`, and `--path home/home-phone-dark.png --viewport phone --theme dark` (`horizontalOverflow: false`, `errors: []`).
- **Verify Get started completion.** Pair a machine via `.agents/skills/verify/bin/control-mixtape pair --run-id home-check laptop`, reload `/`, and confirm the 3-step Get started checklist disappears once passkey + content + paired machine are all satisfied.
- **Verify styled 404 & plain-text API 404.** Navigate to `/does-not-exist` (confirm HTTP `404`, `"Not in the mixtape."`, **Back to Home** link, then run `browser errors --clear` to clear the expected Chromium 404 console message), verify `curl -H "Accept: text/plain" <url>/api/does-not-exist` returns plain-text `"Not in the mixtape.\n"`, and finish with `.agents/skills/verify/bin/control-mixtape cleanup --run-id home-check`.

## Journeys
`e2e/journeys/distribute/first-run.spec.mjs`:
- Get started leads a new hub through its steps and is gone once it is set up (no passkey → Create passkey → auto-sync Update #1 with zero manual `[data-action=send]` → pair a machine with mxtp → Home has no checklist).

`e2e/journeys/board.spec.mjs` verifies the `[data-board-overview-banner]` Needs-you banner on `/`. `e2e/journeys/doctor.spec.mjs` verifies the `[data-home-tip]` agent cleanup tip. `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs` and `memory-return.spec.mjs` cover machine note proposals on Home To review (never Machines). `e2e/journeys/visual/screens.spec.mjs` records `front` (Get started, 2 of 3) and `front-first-run` (no passkey yet); `e2e/journeys/a11y/axe.spec.mjs` audits both. Rust tests: `crates/mixtape-web/src/home.rs`, `crates/mixtape-web/tests/suite/http.rs` (styled 404 & fail-closed PasskeyOnly 404), `crates/mixtape-web/tests/suite/board.rs` (Needs-you banner), `crates/mixtape-web/tests/suite/library.rs` (`home-tip`), `crates/mixtape-web/src/views/tests/machines.rs`, and `crates/mixtape-web/src/distribute/tests/send.rs`.

## Evidence
Screenshots of Home on a new hub, with the passkey added, after the first update and once
set up, at desktop and phone width.

## Gaps
- Creating the first passkey lands on Settings (where passkeys are listed), not back on Home.

## Gotchas
- Every world built by the owner fixture has a passkey and the seed store, so Home shows
  Get started at "2 of 3" until a journey pairs a machine. A journey that pairs in a shared
  world removes Get started for every later journey in it.
