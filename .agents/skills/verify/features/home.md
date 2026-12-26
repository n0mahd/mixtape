# Home: Get started, tiles and To review

Home is masthead-free (`<h1 class="sr">Mixtape</h1>`; the cassette mark and `MIXTAPE` wordmark sit in the persistent left rail / mobile top bar). When the Live Work Board has waiting items, Home opens with a compact **Needs you** banner (`[data-board-overview-banner]`) linking to `/board`. A new writable hub then shows **Get started**, a three-step checklist: 1. Add your passkey, 2. Import what's here, 3. Add a machine. Each step is read from what the hub holds (nothing is recorded), and once all three are done the sheet is gone (signing in with your first passkey automatically enables background sync and sends Update #1 inline). Below are the summary count tiles (5 always-rendered core striped tiles — Skills, Instructions, Memory, Hooks, MCP — plus conditional Agents, Cookies, and Artifacts tiles; no Subagents tile and no `.nav-badge` pill on the Agents rail item), prioritized **To review** (which holds the dismissible agent prompt tip while signed in), and the persistent bottom-left `#rail-update` button/popover (`base.html`). Unmatched browser HTML `GET` routes render a styled Tactile Studio **Not found** (`404`, `"Not in the mixtape."`, **Back to Home**) page while `HEAD` and API/CLI callers stay plain text.

## Routes
- `GET /{$}` (`GET /`)
- `GET /ui/events` (owner-only SSE generation tick stream for zero-polling UI live refresh)
- `HEAD /ui/events` (auth probe)

## Sub-features
- **Work Board Needs-you banner (`[data-board-overview-banner]`)**: rendered at the top of `/` only when `Needs you > 0` (`"1 item needs you"` / `"N items need you"`, top headline, `project · machine`, and **Open board** → `/board`).
- **Step 1**: done once the hub holds a passkey AND background sync is settled (`wr.Signer.HasKeys()` and `wr.Delegation.IsActive(nowUnix()) || wr.Delegation.IsPaused()`). Until then it offers **Create passkey** (`/signin?next=/`) when no passkey exists, **Sign in** (`/signin?next=/`) when signed out, or **Turn on sync** (`button[data-delegation-unlock]`) when signed in with sync unsettled.
- **Step 2**: done once Mixtape holds anything. Until then it counts what this machine has outside Mixtape ("3 skills, 2 notes and 1 hook on this machine") and **Import** leads to the first page that has some; with nothing found it offers **New skill**.
- **Step 3**: done once a machine is paired ("laptop paired"); until then **Add** leads to Machines.
- Only the first step left with an action has the solid button; the rest are plain.
- **To review**: groups waiting items by priority (`Sync`, `Flags & problems`, `Incoming & updates`); the group `<h3>` headings render only when at least 2 groups are non-empty:
  - **Sync**: sync notices (`Paused` → **Resume**, `Off` → **Turn on**, `NeedsTap` → `POST /send/review` **Send update**) and pending `mxtp` builds (`/settings#updates` → **Send update**).
  - **Flags & problems**: unacknowledged content scanner flags (red `!`, a few words, **Review** button to the item's page; owner-dismissed SHA-256-pinned flags are filtered out automatically), inline global hook script repairs (`POST /hooks/global/{name}/{script|machine}`, plus plain `pair` notice when unpaired), and machine/catalog problems.
  - **Incoming & updates**: held auto-updated skills (`[data-held]` → **Review**), proposals sent by paired machines or agents (notes → `/memory#from-machines`; single-kind hooks/skills/instructions → `/hooks#hook-proposals`, `/skills#skill-proposals`, `/instructions#instruction-proposals`; mixed batches → `/proposals`), outside skills (**Review** to `/skills#outside`), and local/remote outside hooks (**Review** to `/hooks#outside`).
- **Dismissible agent prompt tip (`[data-home-tip]`)**: rendered **inside `To review`** only when `page.SignedIn && ReviewCount() > 0`, with **Copy prompt** (`[data-home-tip-copy]`) and **Dismiss** (`[data-home-tip-dismiss]`, stored in `localStorage["mixtape.homeAgentTipDismissed"]`, wired in `mixtape.js`).
- A read-only hub (`s.state.Writer == nil`, i.e. `public_url` unset) shows no Get started; a writable hub with no passkeys configured **does** show Get started.
- **Tiles**: 5 always-rendered core stripe tiles (**Skills**, **Instructions**, **Memory**, **Hooks**, **MCP** — linking to `/skills`, `/instructions`, `/memory`, `/hooks`, `/mcp`), plus conditional **Agents** (unstriped, when `len(cat.Workspaces) > 0`), **Cookies** (magenta stripe, when enabled), and **Artifacts** (unstriped, when enabled). Five columns on desktop (switching to 3 columns via `:has(> :nth-child(6))` or `<= 1000px`), two on phones (`<= 720px`, odd last tile spans full width).
- **Persistent `#rail-update` popover (`base.html`, `mixtape.js`)**: `#rail-update` trigger in the bottom-left rail footer with `#rail-update-pop` dialog rendered outside `</nav>` (unclipped), polling `/updates/status` for Hub/Desktop/staged machine build updates.
- **Styled Tactile Studio 404 (`templates/not_found.html`, `handleNotFound`)**: browser `GET` requests accepting `text/html` on unmatched or missing routes (excluding API/static/gateway/install/preview/OAuth paths) render HTTP `404` with `"Not in the mixtape."` and **Back to Home** (`/`). `HEAD` and non-HTML API/CLI callers receive `text/plain` `"Not in the mixtape.\n"`. Unauthenticated `GET`/`HEAD` requests in `PasskeyOnly` mode redirect `303` to `/signin?next=...` before reaching `handleNotFound`.
- Live refresh (`GET /ui/events`): signed-in pages emit `data-ui-gen` on `<body>` and open `/ui/events` while visible (closing when hidden, reconnecting on visibility/focus; capped at `MaxUIStreams = 16`); any hub mutation bumps the monotonic integer generation counter so idle pages refresh without polling or clobbering active edits. Unit tests in `internal/webauth/sse_test.go`.

## How to get to it (user POV)
Open the hub (`/`).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id home-check`) and `control-mixtape doctor --run-id home-check` passed.

- **Inspect Home tiles, checklist, and To review.** Run `control-mixtape browser --run-id home-check goto /`, `control-mixtape browser --run-id home-check snapshot --aria --path home/home.aria.txt`, `control-mixtape browser --run-id home-check screenshot --path home/home-desktop.png --viewport desktop`, and `--path home/home-phone.png --viewport phone` (`horizontalOverflow: false`, `errors: []`).
- **Verify Get started completion.** Pair a machine via `control-mixtape pair --run-id home-check laptop`, reload `/`, and confirm the 3-step Get started checklist disappears once passkey + content + paired machine are all satisfied.

- **Verify styled 404 & plain-text API 404.** Navigate to `/does-not-exist` (confirm HTTP `404`, `"Not in the mixtape."`, **Back to Home** link, then run `browser errors --clear` to clear the expected Chromium 404 console message), and verify `curl -H "Accept: text/plain" <url>/api/does-not-exist` returns plain-text `"Not in the mixtape.\n"`.

## Journeys
`e2e/journeys/distribute/first-run.spec.mjs`:
- Get started leads a new hub through its steps and is gone once it is set up (no passkey → Create passkey → auto-sync Update #1 with zero manual `[data-action=send]` → pair a machine with mxtp → Home has no checklist).

`e2e/journeys/board.spec.mjs` verifies the `[data-board-overview-banner]` Needs-you banner on `/`. `e2e/journeys/doctor.spec.mjs` verifies the `[data-home-tip]` agent cleanup tip. `e2e/journeys/distribute/bottom-left-update.spec.mjs` verifies `#rail-update` / `#rail-update-pop`. `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs` and `memory-return.spec.mjs` cover machine note proposals on Home To review (never Machines). `e2e/journeys/visual/screens.spec.mjs` records `front` (Get started, 2 of 3) and `front-first-run` (no passkey yet); `e2e/journeys/a11y/axe.spec.mjs` audits both. Go tests: `internal/web/home_handlers_test.go`, `internal/web/agents_test.go` (no Agents nav badge), `internal/webviews/templates_test.go` (`#rail-update-pop`), and `internal/webauth/sse_test.go`.

## Evidence
Screenshots of Home on a new hub, with the passkey added, after the first update and once
set up, at desktop and phone width.

## Gaps
- Creating the first passkey lands on Settings (where passkeys are listed), not back on Home.

## Gotchas
- Every world built by the owner fixture has a passkey and the seed store, so Home shows
  Get started at "2 of 3" until a journey pairs a machine. A journey that pairs in a shared
  world removes Get started for every later journey in it.
