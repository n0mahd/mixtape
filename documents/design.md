# Design

Direction (2026-11-30): **Mixtape**. The product is called Mixtape. The brand is an 80s
cassette: one flat emblem drawn in parallel outline strokes, a heavy slab wordmark, and five
coloured stripes, one for each thing Mixtape carries. The retro look stays in the logo, the
Home banner and the landing page. The working app is quiet, crisp and easy to scan.

Refinement (2026-12-04): **Tactile Studio**. The working app feels like a piece of studio
hardware in both themes: an anodized dark chassis or warm paper with a micro-grain, beveled
sheets, recessed wells, tactile hardware keys that press, and a sync LED (Synced / Syncing… / Paused). All of it is
CSS gradients and shadows: no images, no `data:` URLs, no inline styles.

Refinement (2026-12-05): **Tactile hardware keys and slab headers**. The Home black billboard
banner is retired in favour of beveled hardware keys carrying glowing stripe lamps, a unified
tactile keycap style across every button, and uppercase `Alfa Slab One` page headers.

Refinement (2026-12-06): **Left side banner and shifted stripes**. As optional sections
(Cookies, Artifacts) grew, the top navigation bar became crowded; navigation moves to a sticky
left side banner (`204px`, brushed warm faceplate in light mode, dark studio plate in dark
mode) with full-width hardware keycaps.

Refinement (2026-12-08): **Distinct spectral stripes and opt-in Subagents**. Every primary
section wears its own distinct stripe colour in clean spectral order (zero duplicate red
lamps), while the 3px top cassette trim and emblem keep strictly the five brand cassette
colours (`--brand-1..5`). **Subagents** becomes an opt-in section (off by default in
Settings), appearing immediately below **MCP** when enabled.

Refinement (2026-12-08, Wave D): **Calm detail headings and icon-first provenance**.
Top-level section mastheads keep uppercase `Alfa Slab One`, while item detail pages
(skill, memory note, instruction, subagent, artifact) use crisp 24px **Inter**
(`font-weight: 700`, `letter-spacing: -0.02em`, `text-transform: none`) so hyphenated
slugs scan naturally without shouting. Show provenance and state with icons plus terse
labels and one-word actions (`Import`, `Edit`, `Delete`, `Pair`) rather than explanatory
prose about internal storage mechanics; any extra context lives behind an `(i)` popover.

Refinement (2026-12-09): **Collapsible left navigation drawer on phones (`<= 720px`)**. Rather
than cramming icon-only nav links into a tight horizontal top bar, phones show an airy 48px
mobile top bar (tactile menu toggle, cassette emblem + `MIXTAPE` wordmark, and optional compact
Sync LED pill or Sign-in link) that slides open the full Tactile Studio left rail (`256px`,
`max-width: 82vw`) over a translucent scrim backdrop with every section's stripe lamp, full
readable label, Sync / Settings / Sign out controls, and the 3-way System / Light / Dark switch.

## The five brand stripes and nav section colours

The five brand cassette colours (`--brand-1` through `--brand-5`) always run in this order on
the 3px top trim and cassette emblem. Primary nav sections wear those five colours in order,
followed by distinct indigo and magenta accents for opt-in **Subagents** and **Cookies**:

| Section | Token | Colour |
|---|---|---|
| Skills | `--stripe-skills` (`--brand-1`) | `#FF4436` red |
| Instructions | `--stripe-instructions` (`--brand-2`) | `#FF8A1F` orange |
| Memory | `--stripe-memory` (`--brand-3`) | `#FFB800` amber |
| Hooks | `--stripe-hooks` (`--brand-4`) | `#3DBE7A` green |
| MCP servers | `--stripe-mcp` (`--brand-5`) | `#3EC6E0` cyan |
| Subagents *(opt-in)* | `--stripe-subagents` | `#7C6CF0` indigo |
| Cookies *(opt-in)* | `--stripe-cookies` | `#D85AA8` magenta |

In the app a stripe shows as a short 12×4 px lamp beside its section in the side banner, a
28×4 px bar on top of its count tile, a 16×6 px dash before the page title, and a 3px bar down
the left edge of an open row on its section's pages. The five brand colours run as a 3px trim
along the top edge of every page. Stripes are decoration only: never the only way something is
told apart, and never text colour.

The emblem and trim keep strictly the five brand colours (`--brand-1..5`), in order. Sections
that aren't one of the synced resource types wear no stripe (`stripe: ""`): **Machines**, and
optional **Artifacts** (which appears only while switched on in Settings). They sit after the
nav divider (Machines, Artifacts), wearing their monochrome icons instead of stripe lamps, and
Artifacts' Home tile is unstriped.

## Tokens

| Token | Light | Dark | Use |
|---|---|---|---|
| ground | `#F5F2EB` | `#0D0C10` | page canvas, under a 4px micro-dot grain |
| grain | ink 2.8% | cream 3.2% | the 1px dots of the ground's grain |
| surface | `#FFFFFF` | `#18171D` | sheets, inputs, cards |
| surface-head | `#FAF7F0` | `#1F1E25` | sheet header bars |
| bevel | white 90% | cream 8.5% | the 1px top highlight of a sheet, header and key |
| sheet-shadow | bevel + `0 2px 8px` ink 6% | bevel + `0 6px 18px` black 48% | raised sheets |
| well | `#EAE5DA` | `#09080C` | recessed: switch tracks, segmented controls, tabs, count pills |
| well-shadow | `inset 0 1.5px 3px` ink 10% | `inset 0 1.5px 4px` black 70% | the well's inner shade and lower lip |
| nav-plate | `#E8E6E0` | `#19191E` | left side banner faceplate |
| nav-bezel | `#BDBAB2` | `#2F2E37` | side banner right bezel and section dividers |
| key-bg | `#F8F7F4 → #E5E3DC` | `#2A2A32 → #1F1F26` | beveled tactile hardware keys and buttons |
| key-border | `#B5B2AA` | `#383742` | hardware key border |
| ink | `#17171A` | `#EDEAE4` | primary text |
| muted | `#5C5866` | `#A29DAA` | secondary text |
| hair | `#E4E0D7` | `#2B2930` | 1px borders and dividers |
| button | `#17171A` fill, `#FFF4DC` text | `#FFF4DC` fill, `#0A0A0C` text | primary buttons |
| accent | `#1A6F82` | `#3EC6E0` | links, on switches, focus |
| problem | `#BA2A20` | `#FF6B60` | conflicts, drift, destructive actions |
| cream | `#FFF4DC` | `#FFF4DC` | the cassette label, wordmark on dark |
| live, locked | `#3DBE7A`, `#FFB800` | same | the sync LED: emerald while **Synced**, amber breathing while **Syncing…**, muted amber while **Paused** (or not synced yet), always beside its word |
| tape | `#0A0A0C` | `#0A0A0C` | the brand banner and logo ground |
| tape-text | `#D6D2DC` | `#D6D2DC` | the Home banner's line on tape |
| diff-add, diff-del, diff-hunk | `#8FDCEB`, `#FF9C94`, `#A29DAA` | same | diff line text on `code-bg` (dark in both themes) |
| diff-add-bg, diff-del-bg | cyan 18%, red 22% | same | added and removed line fills in a diff |

Type: Inter (`--ui`, self-hosted variable) for working UI copy, controls, and item detail
page `h1.detail-title` headings (`24px`, `700`, `-0.02em`, literal case); IBM Plex Mono
(`--mono`) for paths, counts and code. Alfa Slab One (`--display`) for the `MIXTAPE` wordmark
and top-level section masthead `h1` titles (uppercase, `24px`, `0.03em` tracking; prose
markdown headings stay sentence-case Inter). Italics only to stress a word inside a sentence.
No all-caps outside the wordmark, section masthead headers and the landing page's tagline.

Logo: `assets/logo/` holds `mixtape-emblem.svg` (full emblem: cassette in a cyan and yellow
double outline), `mixtape-mark.svg` (the cassette alone, for the rail) and `mixtape-icon.svg`
(cassette on a black rounded square, for favicons and app icons), plus PNG renders. `mixtape-web`
serves them as `/static/emblem.svg`, `/static/mark.svg`, `/static/logo.png`,
`/static/favicon.png` and `/static/icon-*.png`; the 192 and 512 px icons are also the installed
app's icons (`/static/manifest.webmanifest`, theme `#121114`).

## Working principles
Treat reading and attention as currency: show only what is needed to scan at a glance and tuck
extra text behind an intentional expand or click.
- Left side banner (`nav.rail`): sticky `204px` brushed faceplate (`184px` below `1000px`)
  under the 3px stripe trim, with the cassette mark and `MIXTAPE` slab wordmark at the top,
  full-width beveled hardware keys for the striped sections (Skills, Instructions, Memory,
  Hooks, MCP, plus opt-in Subagents and Cookies when enabled — each wearing its own distinct
  glowing stripe lamp) plus a horizontal divider and unstriped icon keys for Machines (and
  Artifacts when enabled), and a
  bottom-pinned footer holding the sync key (LED and word, to Settings → Background sync),
  Settings / Sign out (or Sign in), and a full-width recessed System / Light / Dark switch. On
  phones (`<= 720px`) a compact 48px top bar (tactile menu toggle, cassette mark + wordmark,
  and compact Sync pill or Sign-in link) opens this full vertical rail as a collapsible
  off-canvas left drawer over a translucent backdrop (while Settings also keeps an Appearance
  switch for convenience).
- Home opens directly with working content (no billboard hero banner): on a new hub only, a Get
  started sheet (three numbered steps, done ones ticked and muted, one solid button; the
  passkey step's one check turns background sync on); then five count tiles in stripe
  order; then To review. Home never shows a Send row while sync is on: a sync row appears
  in To review only when sync is paused, a new passkey list or build waits for the owner,
  or a push failed (calmly, with no passkey ask).
- Masthead is one clean row: optional back button on sub-pages, `24px` uppercase `Alfa Slab One`
  `h1` on section pages (`24px` bold Inter `h1.detail-title` on item detail pages), quiet
  count, scope picker.
- Sections sit in rounded sheets (`8px` radius, `1px` borders, a bevel and soft depth, subtle
  header bar) with pill switches, beveled tactile hardware keycap buttons (vertical faceplate
  gradient, lit top rim, 2px bottom extrusion, depressed inset state on press), and segmented
  controls for grouped filters. Counts on a sheet header sit in a recessed mono pill.
- Hardware, not clutter: every key and button shares the same physical keycap feel (`translateY(1px)`
  into recessed inset shadow on press); a switch's thumb has a grip notch and moves on a 140 ms
  spring (`cubic-bezier(.2,.8,.2,1)`). `prefers-reduced-motion: reduce` turns motion off.
- Explanations live behind a round **(i)** button beside a setting's name, not in sentences
  under every row: one popover open at a time, Escape or a click elsewhere closes it, and on a
  phone it docks to the bottom of the screen.
- Background sync (decision 0108) reads **Synced**, **Syncing…** or **Paused** on the sync
  key in the transport bar and in Settings' **Background sync** section (`#sync`). The
  buttons are **Pause sync** and **Resume sync** (**Turn on background sync** before the
  first check). No durations, no Send on save, no Lock.
- One word for bringing something into Mixtape: **Import** (and **Import all**), with the
  item named in the button's accessible name. Show source and state visually with icons plus
  terse labels and one-word actions (`Import`, `Edit`, `Delete`, `Pair`), never explanatory
  prose about internal storage mechanics. Sensitive MCP values are **Secrets**.
- Conflicts and problems use a red circle-exclamation icon (`!`) and terse copy. A fault a
  machine reports reads in a few words; it opens to the full sentence.
- Red means "needs your attention". On Machines, a card's red lines are only faults the
  owner has to fix on that machine (decision 0089). Things to bring in, such as Claude Code
  notes not in Mixtape yet, go to Home's To review; a choice working as meant (a hook
  skipped where its script isn't, skills outside Mixtape) is never red.
- Words for non-technical owners: changes reach machines as "updates", never "releases";
  Save syncs them in the background with no tap once the owner's passkey is checked
  (decision 0108).

## Desktop app
The tray app (`desktop/ui/`) is one ~480×680 window in the same Tactile Studio look: the 3px
trim, the mark and `MIXTAPE` wordmark in its header, sheets, wells and keys, the System /
Light / Dark switch, and the hub's tokens (repeated in `desktop/ui/app.css`). Its light is
about this machine, not the hub's background sync, so it never says Paused: **Synced**
(emerald), **Syncing** (cyan, blinking), **Waiting** (amber: paired, no update yet),
**Attention** (red: a fault to fix here) and **Not paired** (grey), always beside its word.
The tray menu leads with the same line ("Synced · Update 14"). The Attention card follows
decision 0089: faults in red with `!`, notes such as Claude Code notes to bring in muted
with `i`. Anything that needs a passkey opens in the system browser.
