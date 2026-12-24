---
title: Live Work Board
nav_title: Work Board
description: Multi-machine Live Work Board on your Hub (/board) — a full-page thread reader and reply deck with sanitized Markdown, collapsible thread history, sandboxed HTML Render previews, and opt-in remote replies.
section: Using Mixtape
order: 8
stripe: mcp
---

The **Live Work Board** (`/board`) brings every paired machine's waiting decisions, active T3 Code threads, `.t3-project/board.md` workstreams, and `html_render` previews into a **Full-Page Thread Reader & Reply Deck** on your Hub.

## Full-page reader & reply deck

1. **Single quiet top strip (`Needs you` · `Running` · `Done`):** Switch cleanly between threads waiting on you, active workstreams & live threads, and recently finished work. When multiple projects or machines are reporting, compact dropdown filters appear without cluttering the page. In **Needs you**, navigate with `‹` / `›`, `Skip →`, keyboard arrows (`←` / `→`), or click `1 of N` to open the queue jump menu.
2. **Full rendered Markdown & collapsible history:** Each waiting card fills the viewport comfortably on desktop and phone with the agent's full sanitized Markdown response (headings, lists, code blocks, blockquotes, and horizontally scrollable tables) plus a collapsible **Earlier in thread** fold for prior turns. External `<img>` tags and active scripts are strictly stripped so agent-quoted text can never trigger tracking requests.
3. **Inline sandboxed previews & fullscreen lightbox:** Attached `html_render` charts and visual previews render inline inside opaque-origin sandboxed iframes (`sandbox="allow-scripts allow-forms"`, zero `allow-same-origin`, `default-src 'none'`, `Referrer-Policy: no-referrer`) with an **Expand ⤢** fullscreen lightbox.
4. **Pinned reply dock with Quote & cite and Send → auto-advance:** Quick-choice buttons (`1`–`9` shortcuts on desktop), workflow `Resume` / `Withdraw` controls, and a multi-line reply box (`⌘↵` / `Ctrl+↵` to send) stay pinned to the bottom of the card while you scroll the transcript. Selecting any text in an agent message or summary reveals a docked **Quote** / **Quote & comment** prompt (`q` shortcut on desktop): assistant-message quotes serialize in T3 Code's native citation format (`t3-citation://v1/...`) and render back as citation cards in thread history, while summary quotes fall back cleanly to Markdown blockquotes. Sending a reply immediately opens the next waiting thread until you reach **All clear — nothing waiting on you.**
5. **Running tab & `Merged ≠ Done`:** Active workstreams are grouped cleanly into **Blocked**, **Working**, **Ready for review**, **Merged — awaiting deploy** (keeping merged PRs waiting on live deploy distinct from Done), plus **Live threads**. Clicking any row opens its full-page reader sheet with sanitized Markdown, earlier turns, inline previews, PR links, and a follow-up composer when replyable.
6. **Done tab & quiet status sheets:** Holds **Done (recent)**, **Recent replies**, and the **Machines** reporting sheet (`Live` / `Quiet` / `Offline`, project/thread counts, and remote-reply status).
7. **Live updates & ephemeral Hub state:** Paired machines watch `~/.t3/userdata/statev2.sqlite-wal` read-only (2-second debounce) and sync reports, previews, and content-addressed thread contexts to `<state_dir>/board/` (`0700` dirs, `0600` files) — never into `~/Knowledge` or git. Open `/board` pages patch live over `/ui/events` SSE without reloading mounted preview iframes or losing unsent drafts. Unpairing a machine immediately purges its board reports, previews, contexts, and queued actions.
8. **Needs you banner & nav badge:** Whenever any item is waiting on you, the **Board** nav key shows an amber count badge and Hub Home (`/`) shows a compact **Needs you** banner linking straight to `/board`.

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
> **Approvals and secrets stay local.** Tool approval prompts (`approval_request`), secret entry requests (`secret_request`), and account-link prompts (`link_request`) are never executed remotely over the Work Board — `/board` directs you to open T3 Code on that machine.

## Terminal commands

```sh
mxtp board status [--local] [--json]
mxtp board reply <thread_id> <message> [--machine <name>] [--json]
mxtp board remote-actions enable|disable|status [--json]
mxtp board sync
```

See the [CLI reference](/cli/#live-work-board-mxtp-board) for all flags and JSON output formats.
