---
title: Live Work Board
nav_title: Work Board
description: Multi-machine Live Work Board on your Hub (/board) with WAL-debounced T3 Code sync, sandboxed HTML Render previews, and opt-in remote replies.
section: Using Mixtape
order: 8
stripe: mcp
---

The **Live Work Board** (`/board`) brings every paired machine's active T3 Code threads, waiting decisions, `.t3-project/board.md` workstreams, and `html_render` previews into one Tactile Studio view on your Hub.

## How it works

1. **Read-only local collection:** On paired machines running T3 Code, `mxtp daemon` watches `~/.t3/userdata/statev2.sqlite-wal` cheaply (2-second debounce) and reads `statev2.sqlite`, `environment-id`, verified preview attachments, and `.t3-project/board.md` strictly read-only. Machines without T3 Code installed skip silently with zero faults.
2. **Ephemeral Hub state (never in git):** Reports and preview attachments live exclusively under `<state_dir>/board/` (`0700` dirs, `0600` files) on your Hub — never in `~/Knowledge` or any git repository. Unpairing a machine immediately purges its board reports, previews, and queued actions.
3. **Needs you banner & badge:** When any item is waiting on you, the **Board** nav key shows a quiet amber count badge and Hub Home (`/`) displays a compact **Needs you** banner linking straight to `/board`.
4. **Merged ≠ Done:** Workstreams are grouped clearly into **Working**, **Ready for review**, **Merged — awaiting deploy**, **Blocked**, and collapsible **Done (recent)** so merged PRs waiting on live deploy never disappear into Done prematurely.
5. **Sandboxed previews:** Attached `html_render` charts and images render inside strict opaque-origin sandboxed iframes (`sandbox="allow-scripts allow-forms"`, zero `allow-same-origin`, `default-src 'none'`, `Referrer-Policy: no-referrer`) with a full-size Lightbox expand view.

## Opt-in remote replies

By default, every paired machine reports to `/board` in **read-only** mode (`board_remote_actions = false` in `~/.config/mixtape/client.toml`). When read-only, `/board` shows a clear hint rather than active reply buttons, and the machine never executes queued remote actions.

To opt in on a machine so you can reply to threads or signal workflow waits from `/board` on your phone or other devices:

- **In Mixtape Desktop (zero-terminal):** Open **Mixtape Desktop → This machine → Work Board remote replies** (`/_desktop/this-machine#work-board`) and switch **Allow remote replies on this machine** on. When viewing `/board` inside Mixtape Desktop for that same machine, read-only cards also show a direct **Enable on this machine** button.
- **In a terminal (for headless machines or scripts):**

```sh
mxtp board remote-actions enable
```

To check status or turn remote replies back off at any time (or switch it off in **Mixtape Desktop → This machine**):

```sh
mxtp board remote-actions status
mxtp board remote-actions disable
```

> [!NOTE]
> **Approvals and secrets stay local.** Tool approval prompts (`approval_request`) and secret entry requests (`secret_request`) are never executed remotely over the Work Board — `/board` directs you to open T3 Code on that machine.

## Terminal commands

```sh
mxtp board status [--local] [--json]
mxtp board reply <thread_id> <message> [--machine <name>] [--json]
mxtp board remote-actions enable|disable|status [--json]
mxtp board sync
```

See the [CLI reference](/cli/#live-work-board-mxtp-board) for all flags and JSON output formats.
