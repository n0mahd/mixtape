# Home: Get started, tiles and To review

Home opens with the brand banner. A new hub then shows **Get started**, a four-step
checklist: 1. Add your passkey, 2. Import what's here, 3. Add a machine, 4. Send your
first update. Each step is read from what the hub holds (nothing is recorded), and once
all four are done the sheet is gone. Below are five tiles, one per stripe (Skills,
Instructions, Memory, Hooks, MCP servers), and **To review** when something waits.

## Routes
- `GET /`
- `GET /ui/events` (owner-only SSE generation tick stream for zero-polling UI live refresh)

## Sub-features
- Step 1 is done once the hub holds a passkey; until then it offers **Create passkey**
  (`/signin?next=/`, the first-run screen) and step 4 says "Needs your passkey".
- Step 2 is done once Mixtape holds anything. Until then it counts what this machine has
  outside Mixtape ("3 skills, 2 notes and 1 hook on this machine") and **Import** leads
  to the first page that has some (Tidy up, Memory's or Hooks' Outside Mixtape); with
  nothing found it offers **New skill**.
- Step 3 is done once a machine is paired ("laptop paired"); until then **Add** leads to
  Machines.
- Step 4 is done once an update exists ("Update 1 sent"). Until then it offers **Send**
  (one passkey tap), **Sign in**, or, when Knowledge has no remote, a folded hint with the
  `git remote add` command.
- Only the first step left with an action has the solid button; the rest are plain.
- No duplicates: while step 4 is open, To review leaves the waiting line to it, and while
  step 2 is open, To review leaves outside items to it.
- To review lists what is waiting to send (with **Send**), items the content scanner
  flags (the red `!`, "Skill poisoned", a few words, **Show** to its page), hooks to repair, Tidy up's
  offer, the hub's outside notes ("3 notes on <hub> aren't in Mixtape yet", **Import**)
  and the owner's own outside hooks (**Review**) not yet decided on, each to that page's
  Outside Mixtape, one row per other paired machine whose notes aren't in Mixtape yet
  ("2 notes on laptop aren't in Mixtape yet", or "N notes across P projects on <machine>
  …", **Import** to `/memory#outside`; never on Machines, decision 0089), project skills
  Claude can't use, and problems.
- What paired machines sent (decision "Hub proposals storage and cross-machine memory return") comes
  first in To review, per machine: "2 notes from laptop wait to come in" (**Review**, to
  `/memory#from-machines`) and "1 skill from laptop waits for you" or "3 items from laptop
  wait for you" (**Review**, to `/proposals`). A machine that sends its notes doesn't also
  get the "aren't in Mixtape yet" line.
- A read-only hub (no passkeys configured) shows no Get started.
- Tiles: none while Mixtape holds and finds nothing. Five columns on desktop, three under
  1000 px, two on phones with the fifth across both.

- Background sync band between the tiles and To review (signed-in owner, after the first
  signed update): see `send.md`.
- Live refresh (`GET /ui/events`): signed-in pages emit `data-ui-gen` on `<body>` and open
  `/ui/events` while visible (closing when hidden, reconnecting on visibility/focus); any
  hub mutation bumps the monotonic integer generation counter so idle pages refresh
  without polling or clobbering active edits. Unit tests in `crates/mixtape-web/src/ui_events.rs`.

## How to get to it (owner's view)
Open the hub.

## Journeys
`e2e/journeys/distribute/first-run.spec.mjs`:
- Get started leads a new hub through its steps and is gone once it is set up (no
  passkey → Create passkey → Send → pair a machine with mxtp → Home has no checklist)

`e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs`: laptop's Claude Code notes
not in Mixtape yet come back as proposals and show in To review ("2 notes from laptop wait
to come in", **Review** to Memory's From your machines) and never on Machines.
`e2e/journeys/day-in-the-life/memory-return.spec.mjs` drives the rest of the way back. Unit tests: `views.rs`'s
`machines_page_shows_only_machine_faults_never_imports_or_skipped_hooks` and
`notes_to_bring_in_read_as_one_line_per_machine`.

`e2e/journeys/distribute/send.spec.mjs` and `e2e/journeys/harnesses/harnesses.spec.mjs` send
from Home. `e2e/journeys/visual/screens.spec.mjs` records `front` (Get started, 2 of 4) and
`front-first-run` (no passkey yet); `e2e/journeys/a11y/axe.spec.mjs` audits both. Unit
tests in `crates/mixtape-web/src/home.rs`; `distribute.rs`'s
`a_change_is_pushed_signed_and_sent_once` checks Home before and after the first update.

## Evidence
Screenshots of Home on a new hub, with the passkey added, after the first update and once
set up, at desktop and phone width.

## Gaps
- The Knowledge remote hint is text; nothing drives adding a remote from the UI.
- Creating the first passkey lands on Settings (where passkeys are listed), not back on Home.

## Gotchas
- Every world built by the owner fixture has a passkey and the seed store, so Home shows
  Get started at "2 of 4" until a journey sends and pairs. A journey that pairs and sends
  in a shared world removes Get started for every later journey in it.
