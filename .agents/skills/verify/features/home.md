# Home: Get started, tiles and To review

Home opens with the brand banner. A new hub then shows **Get started**, a three-step
checklist: 1. Add your passkey, 2. Import what's here, 3. Add a machine. Each step is read
from what the hub holds (nothing is recorded), and once all three are done the sheet is
gone (signing in with your first passkey automatically enables background sync and sends
Update #1 inline). Below are the five-stripe count tiles (Skills, Instructions, Memory,
Hooks, MCP servers, plus conditional Subagents, Cookies, and Artifacts tiles when
populated/enabled), a dismissible agent prompt tip, and prioritized **To review** when
something waits.

## Routes
- `GET /`
- `GET /ui/events` (owner-only SSE generation tick stream for zero-polling UI live refresh)

## Sub-features
- Step 1 is done once the hub holds a passkey; until then it offers **Create passkey**
  (`/signin?next=/`, the first-run screen).
- Step 2 is done once Mixtape holds anything. Until then it counts what this machine has
  outside Mixtape ("3 skills, 2 notes and 1 hook on this machine") and **Import** leads
  to the first page that has some (Tidy up, Memory's or Hooks' Outside Mixtape); with
  nothing found it offers **New skill**.
- Step 3 is done once a machine is paired ("laptop paired"); until then **Add** leads to
  Machines.
- Only the first step left with an action has the solid button; the rest are plain.
- No duplicates: while step 2 is open, To review leaves outside items to it.
- **To review** groups waiting items by priority (`Sync`, `Flags & problems`, `Incoming & updates`)
  rather than showing a separate background-sync band:
  - **Sync**: sync notices (paused sync, failed push / "Not synced yet", pending owner-signed
    Send for passkeys or mxtp builds, held updates).
  - **Flags & problems**: unacknowledged content scanner flags (red `!`, a few words,
    **Review** button to the item's page; owner-dismissed SHA-256-pinned flags are filtered
    out automatically), hooks to repair, project skills Claude can't use, and machine/catalog
    problems.
  - **Incoming & updates**: proposals sent by paired machines or agents first ("2 notes from
    laptop wait to come in" → **Review** `/memory#from-machines`; hook/skill/other proposals
    → **Review** `/proposals`), held skill updates ("Skill update X waits for you" → **Review**),
    Tidy up's offer, outside notes on the hub or legacy machines (**Import** to `/memory#outside`,
    never on Machines, decision 0089), and outside hooks from the hub or remote machines
    (**Review** to `/hooks#outside` or `/proposals`).
- **Dismissible agent prompt tip**: helps the owner ask an agent to inspect/manage Mixtape
  via the built-in `mixtape` skill; can be dismissed in the browser.
- A read-only hub (no passkeys configured) shows no Get started.
- **Tiles**: none while Mixtape holds and finds nothing. Five core stripe tiles (Skills,
  Instructions, Memory, Hooks, MCP servers) link with `?scope=all` where applicable, plus
  conditional **Subagents**, **Cookies**, and **Artifacts** tiles when active/non-empty.
  Five columns on desktop, three under 1000 px, two on phones.
- Live refresh (`GET /ui/events`): signed-in pages emit `data-ui-gen` on `<body>` and open
  `/ui/events` while visible (closing when hidden, reconnecting on visibility/focus); any
  hub mutation bumps the monotonic integer generation counter so idle pages refresh
  without polling or clobbering active edits. Unit tests in `crates/mixtape-web/src/ui_events.rs`.

## How to get to it (user POV)
Open the hub (`/`).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id home-check`) and `control-mixtape doctor --run-id home-check` passed.

- **Inspect Home tiles, checklist, and To review.** Run `control-mixtape browser --run-id home-check goto /`, `control-mixtape browser --run-id home-check snapshot --aria --path home/home.aria.txt`, `control-mixtape browser --run-id home-check screenshot --path home/home-desktop.png --viewport desktop`, and `--path home/home-phone.png --viewport phone` (`horizontalOverflow: false`, `errors: []`).
- **Verify Get started completion.** Pair a machine via `control-mixtape pair --run-id home-check laptop`, reload `/`, and confirm the 3-step Get started checklist disappears once passkey + content + paired machine are all satisfied.

## Journeys
`e2e/journeys/distribute/first-run.spec.mjs`:
- Get started leads a new hub through its steps and is gone once it is set up (no
  passkey → Create passkey → Send → pair a machine with mxtp → Home has no checklist)

`e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs`: laptop's Claude Code notes
not in Mixtape yet come back as proposals and show in To review ("2 notes from laptop wait
to come in", **Review** to Memory's From your machines) and never on Machines.
`e2e/journeys/day-in-the-life/memory-return.spec.mjs` drives the rest of the way back. Unit tests: `crates/mixtape-web/src/views/tests/machines.rs` (`machines_page_shows_only_machine_faults_never_imports_or_skipped_hooks` and `notes_to_bring_in_read_as_one_line_per_machine`).

`e2e/journeys/distribute/send.spec.mjs` and `e2e/journeys/harnesses/harnesses.spec.mjs` send
from Home. `e2e/journeys/visual/screens.spec.mjs` records `front` (Get started, 2 of 3) and
`front-first-run` (no passkey yet); `e2e/journeys/a11y/axe.spec.mjs` audits both. Unit
tests in `crates/mixtape-web/src/home.rs`; `crates/mixtape-web/src/distribute/tests/send.rs`
(`a_change_is_pushed_signed_and_sent_once`) checks Home before and after the first update.

## Evidence
Screenshots of Home on a new hub, with the passkey added, after the first update and once
set up, at desktop and phone width.

## Gaps
- Creating the first passkey lands on Settings (where passkeys are listed), not back on Home.

## Gotchas
- Every world built by the owner fixture has a passkey and the seed store, so Home shows
  Get started at "2 of 3" until a journey pairs a machine. A journey that pairs in a shared
  world removes Get started for every later journey in it.
