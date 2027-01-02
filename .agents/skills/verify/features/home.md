# Home: Get started, tiles and To review

Home is masthead-free (`<h1 class="sr">Mixtape</h1>`; the cassette mark and `MIXTAPE` wordmark sit in the persistent left rail / mobile top bar) and shares its single `ui.ProjectHome` projection (`internal/ui/projections.go`) across Web Hub and Mixtape Desktop. When the Live Work Board has waiting items, Home opens with a compact **Needs you** banner (`[data-board-overview-banner]`) linking to `/board`. A new writable hub then shows **Get started**, a three-step checklist: 1. Add your passkey, 2. Import what's here, 3. Add a machine. Each step is read from what the hub holds (nothing is recorded), and once all three are done the sheet is gone (signing in with your first passkey automatically enables background sync and sends Update #1 inline). Below are the 5 always-present core count tiles (`Skills`, `Instructions`, `Memory`, `Hooks`, `MCP`, plus conditional `Agents`, `Cookies`, and `Artifacts` tiles) and prioritized **To review** (which holds the dismissible agent prompt tip while signed in). Unmatched browser HTML `GET` routes render a styled Tactile Studio **Not found** (`404`, `"Not in the mixtape."`, **Back to Home**) page while API/CLI callers stay plain text.

## Routes
- `GET /{$}`
- `GET /library` (`303 /skills`)
- `GET /releases` (`303 /settings#updates`)
- `GET /ui/events` (owner-only SSE generation tick stream for zero-polling UI live refresh)
- `HEAD /ui/events` (auth probe, consumes no SSE slot)
- `POST /flags/dismiss`
- `POST /flags/restore`
- `POST /send/review`
- `POST /hooks/{scope}/{name}/script`
- `POST /hooks/{scope}/{name}/machine`

## Sub-features
- **Work Board Needs-you banner (`[data-board-overview-banner]`)**: rendered at the top of `/` only when `Needs you > 0` (`"1 item needs you"` / `"N items need you"`, top headline, `project · machine`, and **Open board** → `/board`, omitted only when `Page.LocalMode && !Page.HubOrigin`), patched in place by `/ui/events` `topic === "board"`.
- **Step 1**: done once the hub holds a passkey AND background sync is settled (`hasKey && (delegation.IsActive || delegation.IsPaused)`). Until then it offers **Create passkey** (`/signin?next=/`) when no passkey exists, **Sign in** (`/signin?next=/`) when signed out, or **Turn on sync** (`button[data-delegation-unlock]`) when signed in with sync unsettled.
- **Step 2**: done once Mixtape holds anything. Until then it counts what this machine has outside Mixtape ("3 skills, 2 notes and 1 hook on this machine") and **Import** leads to the first page that has some (`/skills/tidy`, `/memory#outside`, or `/hooks#outside`); with nothing found it offers **New skill** (`/skills/new`, or `/signin?next=/skills/new` when signed out).
- **Step 3**: done once a machine is paired ("laptop paired"); until then **Add** leads to `/machines`.
- Only the first step left with an action has the solid button (`.button-ink`); the rest are plain.
- **To review**: groups waiting items by priority (`Sync`, `Flags & problems`, `Incoming & updates`); the group `<h3>` headings render only when at least 2 groups are non-empty:
  - **Sync**: sync notices (`paused` → **Resume**, `off` → **Turn on**, `needs-tap` → `POST /send/review` **Send update**) and staged `mxtp` builds (`/settings#updates` → **Send update**).
  - **Flags & problems**: unacknowledged content scanner flags (red `!`, a few words, **Review** button to the item's page; owner-dismissed SHA-256-pinned flags are filtered out automatically), inline global hook script repairs (`POST /hooks/{scope}/{name}/script`, `POST /hooks/{scope}/{name}/machine`, plus static `Action == "pair"` rows with no inline button; repair buttons hidden when signed out), and `cat.Problems`.
  - **Incoming & updates**: held auto-updated skills (`[data-held]` from `auto-review.json` + in-memory statuses → **Review**), deduplicated proposals sent by paired machines or agents (notes → `/memory#from-machines`; single-kind hooks/skills/instructions → `/hooks#hook-proposals`, `/skills#skill-proposals`, `/instructions#instruction-proposals`; mixed batches → `/proposals`), outside skills (`/skills#outside`), and outside hooks (`/hooks#outside`).
- **Dismissible agent prompt tip (`[data-home-tip]`)**: rendered **inside `To review`** only when `Page.SignedIn && ReviewCount() > 0`, with **Copy prompt** (`[data-copy-from]`) and **Dismiss** (`[data-home-tip-dismiss]`, stored in `localStorage["mixtape.homeAgentTipDismissed"]`).
- A read-only hub (`s.state.Writer == nil`, i.e. `public_url` unset) shows no Get started; a writable hub with no passkeys configured **does** show Get started.
- **Tiles**: 5 core stripe tiles are always rendered (**Skills**, **Instructions**, **Memory**, **Hooks**, **MCP** — linking to `/skills`, `/instructions`, `/memory`, `/hooks`, `/mcp` without `?scope=all`), plus conditional **Agents** (unstriped, when `len(cat.Workspaces) > 0`), **Cookies** (`stripe-cookies`, when cookies enabled), and **Artifacts** (unstriped, when `state.ArtifactsActive() != nil`) — up to 8 tiles total. Five columns on desktop (switching to 3 columns via `.tiles:has(> :nth-child(6))`), three at `<= 1000px`, two at `<= 720px` (odd last tile spans full width).
- **Styled Tactile Studio 404 (`internal/webviews/templates/not_found.html`, `handleNotFound`)**: browser `GET` requests accepting `text/html` on unmatched or missing routes outside `/api/` and `/gateway/` render HTTP `404` with `"Not in the mixtape."` and **Back to Home** (`/`). Non-GET or `/api/`/`/gateway/`/non-HTML callers receive `text/plain` `"Not in the mixtape.\n"`. In `PasskeyOnly` mode, unauthenticated `GET`/`HEAD` requests to unknown paths redirect `303` to `/signin?next=...` via `requireLoginMiddleware`.
- Live refresh (`GET` / `HEAD /ui/events`): pages matching `AllowLiveRefresh(r.URL.Path)` emit `data-ui-gen` on `<body>` (when `s.state.UIEvents != nil`, independent of `page.SignedIn`) and open `/ui/events` while visible (closing when hidden/idle, reconnecting on visibility/focus; capped at `MaxUIStreams = 16`); any hub mutation bumps the monotonic integer generation counter so idle pages refresh without polling or clobbering active edits. Unit tests in `internal/webauth/sse_test.go`, `internal/web/web_test.go`, `internal/web/html_cache_test.go`, and `internal/web/parity_contract_test.go`.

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

`e2e/journeys/board.spec.mjs` verifies the `[data-board-overview-banner]` Needs-you banner on `/`. `e2e/journeys/navigation/frontend-zero-leak-idle.spec.mjs` verifies SSE in-place updates of `[data-board-overview-banner]`. `e2e/journeys/doctor.spec.mjs` verifies the `[data-home-tip]` agent cleanup tip. `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs` and `memory-return.spec.mjs` cover machine note proposals on Home To review (never Machines). `e2e/journeys/visual/screens.spec.mjs` records `front` (Get started, 2 of 3) and `front-first-run` (no passkey yet); `e2e/journeys/a11y/axe.spec.mjs` audits both. Go tests: `internal/web/home_handlers_test.go`, `internal/web/parity_contract_test.go` (`assertHomeParity`), `internal/web/web_test.go`, `internal/web/html_cache_test.go`, `internal/webauth/sse_test.go`, and `internal/ui/ui_test.go`.

## Evidence
Screenshots of Home on a new hub, with the passkey added, after the first update and once
set up, at desktop and phone width.

## Gaps
- Creating the first passkey lands on Settings (where passkeys are listed), not back on Home.

## Gotchas
- Every world built by the owner fixture has a passkey and the seed store, so Home shows
  Get started at "2 of 3" until a journey pairs a machine. A journey that pairs in a shared
  world removes Get started for every later journey in it.
