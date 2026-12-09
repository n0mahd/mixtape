// Mixtape Zero-Fork Overlay for T3 Code (Shadow DOM).
// Loaded via <script type="module" src="/__mixtape__/overlay.js"></script>.
// Talks exclusively to the local loopback API with the per-process ephemeral bearer token.

const API_BASE = "__MIXTAPE_API_BASE__";
const API_TOKEN = "__MIXTAPE_API_TOKEN__";

if (!globalThis.__MIXTAPE_T3_OVERLAY__) {
  globalThis.__MIXTAPE_T3_OVERLAY__ = true;

  const PILL_ICON_KEY = "mixtape-t3-pill-icon";
  const TAB_STALE_MS = 15_000;

  const TABS = [
    { id: "skills", label: "Skills", color: "#FF4436" },
    { id: "instructions", label: "Instructions", color: "#FF8A1F" },
    { id: "memory", label: "Memory", color: "#FFB800" },
    { id: "hooks", label: "Hooks", color: "#3DBE7A" },
    { id: "mcp", label: "MCP", color: "#3EC6E0" },
  ];

  const OPTIONAL_TABS = [
    { id: "subagents", label: "Subagents", color: "#7C6CF0" },
    { id: "artifacts", label: "Artifacts", color: "#D85AA8" },
  ];

  const MEMORY_KINDS = [
    { id: "all", label: "All" },
    { id: "user", label: "User" },
    { id: "feedback", label: "Feedback" },
    { id: "project", label: "Project" },
    { id: "reference", label: "Reference" },
  ];

  const DEFAULT_AGENTS = [
    { id: "claude-code", name: "Claude Code" },
    { id: "codex", name: "Codex" },
    { id: "open-code", name: "OpenCode" },
    { id: "pi", name: "Pi" },
    { id: "antigravity", name: "Antigravity" },
    { id: "amp", name: "Amp" },
    { id: "muse", name: "Muse" },
    { id: "grok", name: "Grok Build" },
    { id: "cursor", name: "Cursor" },
    { id: "gemini", name: "Gemini CLI" },
    { id: "copilot", name: "Copilot CLI" },
    { id: "kiro", name: "Kiro" },
  ];

  const CSS = `
    :host {
      all: initial;
      position: fixed;
      inset: 0;
      pointer-events: none;
      z-index: 2147483000;
      font-family: "Inter", system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }

    .mx-root {
      --ground: #F5F2EB;
      --surface: #FFFFFF;
      --surface-head: #FAF7F0;
      --well: #EAE5DA;
      --well-shadow: inset 0 1.5px 3px rgba(23, 23, 26, 0.10), 0 1px 0 rgba(255, 255, 255, 0.8);
      --bevel: rgba(255, 255, 255, 0.9);
      --sheet-shadow: inset 0 1px 0 var(--bevel), 0 2px 8px rgba(23, 23, 26, 0.08);
      --ink: #17171A;
      --ink-soft: #3B3842;
      --muted: #5C5866;
      --hair: #E4E0D7;
      --hair-strong: #CFCAC0;
      --field: #FFFFFF;
      --accent: #1A6F82;
      --accent-soft: rgba(26, 111, 130, 0.10);
      --problem: #BA2A20;
      --problem-soft: rgba(186, 42, 32, 0.10);
      --warn-ink: #8A5A00;
      --warn-bg: rgba(255, 184, 0, 0.16);
      --warn-border: rgba(180, 122, 0, 0.50);
      --ok-ink: #166B41;
      --ok-bg: rgba(61, 190, 122, 0.14);
      --key-bg: linear-gradient(180deg, #F8F7F4, #E5E3DC);
      --key-bg-hover: linear-gradient(180deg, #FFFFFF, #ECEAE3);
      --key-border: #B5B2AA;
      --key-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.85), 0 1.5px 0 #9D9A91, 0 3px 6px rgba(0, 0, 0, 0.10);
      --key-active-shadow: inset 0 1.5px 3px rgba(0, 0, 0, 0.16);
      --btn-ink-bg: linear-gradient(180deg, #28272E, #16161A);
      --btn-ink-hover: linear-gradient(180deg, #35343D, #222128);
      --btn-ink-fg: #FFF4DC;
      --btn-ink-border: #121114;
      --btn-ink-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.18), 0 1.5px 0 #070709, 0 3px 6px rgba(0, 0, 0, 0.22);
      --dock-bg: #F3F1EC;
      --dock-bg-hover: #EAE7DF;
      --dock-bg-active: #E1DDD3;
      --dock-border: #D5D1C7;
      --dock-border-hover: #BDB8AC;
      --code-bg: #17171A;
      --code-fg: #EDEAE4;
      --backdrop: rgba(13, 12, 16, 0.32);
      --mono: "IBM Plex Mono", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
      --ui: "Inter", system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      --display: "Alfa Slab One", "Rockwell", Georgia, serif;
      --b1: #FF4436;
      --b2: #FF8A1F;
      --b3: #FFB800;
      --b4: #3DBE7A;
      --b5: #3EC6E0;
      color: var(--ink);
      font-family: var(--ui);
      font-size: 13px;
      line-height: 1.45;
      -webkit-font-smoothing: antialiased;
    }

    .mx-root[data-theme="dark"] {
      --ground: #0D0C10;
      --surface: #18171D;
      --surface-head: #1F1E25;
      --well: #09080C;
      --well-shadow: inset 0 1.5px 4px rgba(0, 0, 0, 0.7), 0 1px 0 rgba(255, 244, 220, 0.04);
      --bevel: rgba(255, 244, 220, 0.085);
      --sheet-shadow: inset 0 1px 0 var(--bevel), 0 6px 18px rgba(0, 0, 0, 0.48);
      --ink: #EDEAE4;
      --ink-soft: #CBC6CF;
      --muted: #A29DAA;
      --hair: #2B2930;
      --hair-strong: #3C3943;
      --field: #131217;
      --accent: #3EC6E0;
      --accent-soft: rgba(62, 198, 224, 0.12);
      --problem: #FF6B60;
      --problem-soft: rgba(255, 107, 96, 0.14);
      --warn-ink: #FFCB47;
      --warn-bg: rgba(255, 184, 0, 0.15);
      --warn-border: rgba(255, 203, 71, 0.45);
      --ok-ink: #5ED999;
      --ok-bg: rgba(61, 190, 122, 0.15);
      --key-bg: linear-gradient(180deg, #2A2A32, #1F1F26);
      --key-bg-hover: linear-gradient(180deg, #33333D, #25252E);
      --key-border: #383742;
      --key-shadow: inset 0 1px 0 rgba(255, 244, 220, 0.10), 0 1.5px 0 #09090B, 0 3px 6px rgba(0, 0, 0, 0.45);
      --key-active-shadow: inset 0 2px 4px rgba(0, 0, 0, 0.65);
      --btn-ink-bg: linear-gradient(180deg, #FFF7E6, #EBDDC0);
      --btn-ink-hover: linear-gradient(180deg, #FFFFFF, #F5E9CE);
      --btn-ink-fg: #0A0A0C;
      --btn-ink-border: #FFF4DC;
      --btn-ink-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.9), 0 1.5px 0 #09090B, 0 3px 6px rgba(0, 0, 0, 0.45);
      --dock-bg: #1A1920;
      --dock-bg-hover: #24232C;
      --dock-bg-active: #2D2C37;
      --dock-border: #2F2E38;
      --dock-border-hover: #42404E;
      --code-bg: #0A0A0C;
      --code-fg: #EDEAE4;
      --backdrop: rgba(5, 5, 8, 0.52);
    }

    *, *::before, *::after {
      box-sizing: border-box;
    }

    /* Header-Docked Mixtape Toolbar Button (flush inside T3 Code's topbar, non-floating, non-draggable) */
    .mx-pill {
      pointer-events: auto;
      -webkit-app-region: no-drag;
      app-region: no-drag;
      position: fixed;
      top: var(--mx-dock-top, 13px);
      right: var(--mx-dock-right, 112px);
      z-index: 1;
      display: inline-flex;
      align-items: center;
      gap: 6px;
      height: 26px;
      padding: 0 8px 0 6px;
      border-radius: 6px;
      border: 1px solid var(--dock-border);
      background: var(--dock-bg);
      box-shadow: none;
      color: var(--ink);
      font-family: var(--ui);
      font-size: 12px;
      font-weight: 500;
      letter-spacing: -0.01em;
      line-height: 1;
      cursor: pointer;
      user-select: none;
      transition: background 120ms ease, border-color 120ms ease, color 120ms ease;
    }
    .mx-pill[data-compact="true"] {
      padding: 0 6px;
      gap: 5px;
    }
    .mx-pill[data-compact="true"] .mx-pill-label {
      display: none;
    }
    .mx-pill:hover {
      background: var(--dock-bg-hover);
      border-color: var(--dock-border-hover);
    }
    .mx-pill:active {
      background: var(--dock-bg-active);
    }
    .mx-pill:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
    .mx-root[data-open="true"] .mx-pill {
      opacity: 0;
      visibility: hidden;
      pointer-events: none;
    }

    .mx-pill-icon {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      flex-shrink: 0;
    }

    .mx-reel {
      width: 18px;
      height: 18px;
      display: block;
      flex-shrink: 0;
    }
    .mx-reel-hub {
      transform-origin: 0 0;
      animation: mx-reel-spin 12s linear infinite;
    }
    .mx-pill[data-state="syncing"] .mx-reel-hub {
      animation-duration: 2.4s;
    }
    @keyframes mx-reel-spin {
      from { transform: rotate(0deg); }
      to { transform: rotate(360deg); }
    }

    .mx-stripes {
      display: flex;
      flex-direction: column;
      gap: 1.5px;
      padding: 2px 3px;
      border-radius: 3px;
      background: #0A0A0C;
      box-shadow: inset 0 1px 2px rgba(0,0,0,0.6);
    }
    .mx-stripe {
      width: 12px;
      height: 1.8px;
      border-radius: 1px;
      display: block;
    }

    .mx-led {
      width: 7px;
      height: 7px;
      border-radius: 50%;
      flex-shrink: 0;
      background: #8E8A96;
      box-shadow: 0 0 0 1px rgba(0, 0, 0, 0.25);
    }
    .mx-led[data-state="synced"] {
      background: #3DBE7A;
      box-shadow: 0 0 6px rgba(61, 190, 122, 0.65);
    }
    .mx-led[data-state="syncing"] {
      background: #3EC6E0;
      box-shadow: 0 0 6px rgba(62, 198, 224, 0.75);
      animation: mx-pulse 1.1s ease-in-out infinite;
    }
    .mx-led[data-state="needs_attention"] {
      background: #FFB800;
      box-shadow: 0 0 6px rgba(255, 184, 0, 0.65);
    }
    .mx-led[data-state="offline"] {
      background: #8E8A96;
    }
    @keyframes mx-pulse {
      0%, 100% { opacity: 1; }
      50% { opacity: 0.35; }
    }

    .mx-pill-badge {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      min-width: 18px;
      height: 18px;
      padding: 0 5px;
      border-radius: 999px;
      background: var(--warn-bg);
      border: 1px solid var(--warn-border);
      color: var(--warn-ink);
      font-family: var(--mono);
      font-size: 10.5px;
      font-weight: 600;
      line-height: 1;
    }

    /* Backdrop & Slide-Over Drawer */
    .mx-backdrop {
      pointer-events: auto;
      -webkit-app-region: no-drag;
      app-region: no-drag;
      position: fixed;
      inset: 0;
      z-index: 1;
      background: var(--backdrop);
      opacity: 0;
      transition: opacity 180ms ease;
    }
    .mx-backdrop.open {
      opacity: 1;
    }

    .mx-drawer {
      pointer-events: auto;
      -webkit-app-region: no-drag;
      app-region: no-drag;
      position: fixed;
      top: 0;
      right: 0;
      bottom: 0;
      z-index: 2;
      width: clamp(420px, 38vw, 560px);
      max-width: 100vw;
      background: var(--ground);
      border-left: 1px solid var(--hair-strong);
      box-shadow: -12px 0 36px rgba(0, 0, 0, 0.28);
      display: flex;
      flex-direction: column;
      transform: translateX(100%);
      transition: transform 200ms cubic-bezier(.2,.8,.2,1);
    }
    .mx-drawer.open {
      transform: translateX(0);
    }
    .mx-hidden {
      display: none !important;
    }

    .mx-trim {
      height: 3px;
      width: 100%;
      flex-shrink: 0;
      background: linear-gradient(
        90deg,
        var(--b1) 0 20%,
        var(--b2) 20% 40%,
        var(--b3) 40% 60%,
        var(--b4) 60% 80%,
        var(--b5) 80% 100%
      );
    }

    .mx-header {
      position: relative;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 6px;
      padding: 10px 12px;
      background: var(--surface-head);
      border-bottom: 1px solid var(--hair);
      flex-shrink: 0;
    }
    .mx-brand {
      display: flex;
      align-items: center;
      gap: 6px;
      min-width: 0;
      flex: 1 1 auto;
    }
    .mx-brand-mark {
      width: 22px;
      height: 22px;
      flex: none;
      display: block;
      border-radius: 5px;
      box-shadow: 0 0 0 1px rgba(255, 244, 220, 0.14), 0 1px 2px rgba(0, 0, 0, 0.22);
    }
    .mx-wordmark {
      font-family: var(--display);
      font-weight: 400;
      font-size: 13.5px;
      line-height: 1;
      letter-spacing: 0.04em;
      text-transform: uppercase;
      color: var(--ink);
      flex-shrink: 0;
    }
    .mx-status-chip {
      display: inline-flex;
      align-items: center;
      gap: 5px;
      padding: 3px 7px;
      border: 1px solid transparent;
      border-radius: 999px;
      background: var(--well);
      box-shadow: var(--well-shadow);
      font-family: var(--ui);
      font-size: 11px;
      font-weight: 600;
      color: var(--muted);
      white-space: nowrap;
      flex-shrink: 0;
      cursor: pointer;
      transition: border-color 120ms ease, color 120ms ease, background 120ms ease;
    }
    .mx-status-chip:hover {
      border-color: var(--hair-strong);
      color: var(--ink);
    }
    .mx-status-chip:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
    .mx-status-chip[data-attention="true"] {
      background: var(--warn-bg);
      border-color: var(--warn-border);
      box-shadow: none;
      color: var(--warn-ink);
    }
    .mx-header-actions {
      display: flex;
      align-items: center;
      gap: 5px;
      flex-shrink: 0;
    }
    .mx-header-actions .mx-btn {
      padding: 0 8px;
      font-size: 11.5px;
    }
    .mx-header-actions .mx-btn.icon {
      padding: 0;
    }

    /* Header Settings Popover (anchored top-right inside header) */
    .mx-popover {
      position: absolute;
      top: calc(100% + 6px);
      right: 12px;
      z-index: 30;
      width: 248px;
      padding: 10px 12px 12px;
      border-radius: 10px;
      border: 1px solid var(--hair-strong);
      background: var(--surface);
      box-shadow: 0 10px 28px rgba(0, 0, 0, 0.24), inset 0 1px 0 var(--bevel);
      display: flex;
      flex-direction: column;
      gap: 8px;
    }
    .mx-popover-title {
      font-size: 11px;
      font-weight: 700;
      letter-spacing: 0.03em;
      text-transform: uppercase;
      color: var(--muted);
    }
    .mx-icon-grid {
      display: grid;
      grid-template-columns: 1fr 1fr;
      gap: 8px;
    }
    .mx-icon-opt {
      position: relative;
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 7px;
      padding: 10px 8px 9px;
      border-radius: 8px;
      border: 1px solid var(--hair-strong);
      background: var(--surface-head);
      color: var(--ink);
      font-family: var(--ui);
      font-size: 12px;
      font-weight: 600;
      cursor: pointer;
      transition: border-color 120ms ease, background 120ms ease, box-shadow 120ms ease;
    }
    .mx-icon-opt:hover {
      border-color: var(--accent);
    }
    .mx-icon-opt:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
    .mx-icon-opt.active,
    .mx-icon-opt[aria-pressed="true"] {
      border-color: var(--accent);
      background: var(--accent-soft);
      box-shadow: inset 0 0 0 1px var(--accent);
    }
    .mx-icon-opt-preview {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      width: 34px;
      height: 28px;
      border-radius: 6px;
      border: 1px solid var(--dock-border);
      background: var(--dock-bg);
    }
    .mx-icon-opt-label {
      display: inline-flex;
      align-items: center;
      gap: 5px;
    }
    .mx-icon-opt-dot {
      width: 6px;
      height: 6px;
      border-radius: 50%;
      background: var(--accent);
      opacity: 0;
      transform: scale(0.6);
      transition: opacity 120ms ease, transform 120ms ease;
    }
    .mx-icon-opt[aria-pressed="true"] .mx-icon-opt-dot {
      opacity: 1;
      transform: scale(1);
    }

    /* Crisp Amber Attention Notice Bar */
    .mx-attention-bar {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      width: 100%;
      padding: 8px 14px;
      border: 0;
      border-bottom: 1px solid var(--warn-border);
      background: var(--warn-bg);
      color: var(--warn-ink);
      font-family: var(--ui);
      font-size: 12px;
      font-weight: 600;
      text-align: left;
      cursor: pointer;
      flex-shrink: 0;
      transition: filter 120ms ease;
    }
    .mx-attention-bar:hover {
      filter: brightness(0.97);
    }
    .mx-attention-bar:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: -2px;
    }
    .mx-attention-left {
      display: flex;
      align-items: center;
      gap: 8px;
      min-width: 0;
    }
    .mx-attention-count {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      min-width: 18px;
      height: 18px;
      padding: 0 5px;
      border-radius: 999px;
      background: var(--warn-ink);
      color: #FFFDF7;
      font-family: var(--mono);
      font-size: 10.5px;
      font-weight: 700;
      flex-shrink: 0;
    }
    .mx-root[data-theme="dark"] .mx-attention-count {
      color: #14120A;
    }
    .mx-attention-text {
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
    .mx-attention-cta {
      flex-shrink: 0;
      font-size: 11.5px;
      opacity: 0.9;
    }

    /* Tactile hardware keycap buttons */
    .mx-btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      gap: 5px;
      height: 28px;
      padding: 0 10px;
      border-radius: 6px;
      border: 1px solid var(--key-border);
      background: var(--key-bg);
      box-shadow: var(--key-shadow);
      color: var(--ink);
      font-family: var(--ui);
      font-size: 12px;
      font-weight: 600;
      cursor: pointer;
      text-decoration: none;
      white-space: nowrap;
      transition: transform 90ms ease, background 120ms ease;
    }
    .mx-btn:hover:not(:disabled) {
      background: var(--key-bg-hover);
    }
    .mx-btn:active:not(:disabled) {
      transform: translateY(1px);
      box-shadow: var(--key-active-shadow);
    }
    .mx-btn:disabled {
      opacity: 0.55;
      cursor: default;
    }
    .mx-btn.primary {
      background: var(--btn-ink-bg);
      color: var(--btn-ink-fg);
      border-color: var(--btn-ink-border);
      box-shadow: var(--btn-ink-shadow);
    }
    .mx-btn.primary:hover:not(:disabled) {
      background: var(--btn-ink-hover);
    }
    .mx-btn.danger {
      color: var(--problem);
      border-color: rgba(186, 42, 32, 0.45);
    }
    .mx-btn.danger-solid {
      background: #C62F24;
      color: #FFFFFF;
      border-color: #9A2017;
    }
    .mx-btn.icon {
      width: 28px;
      padding: 0;
      font-size: 15px;
    }

    /* Spectral Tabs */
    .mx-tabs-wrap {
      padding: 10px 14px 8px;
      border-bottom: 1px solid var(--hair);
      background: var(--ground);
      flex-shrink: 0;
    }
    .mx-tabs {
      display: flex;
      flex-wrap: nowrap;
      align-items: stretch;
      gap: 3px;
      padding: 3px;
      border-radius: 8px;
      background: var(--well);
      box-shadow: var(--well-shadow);
      overflow-x: auto;
      scrollbar-width: none;
    }
    .mx-tabs::-webkit-scrollbar {
      display: none;
    }
    .mx-tab {
      position: relative;
      flex: 1 0 auto;
      min-width: 54px;
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 4px;
      padding: 6px 6px 5px;
      border: 1px solid transparent;
      border-radius: 6px;
      background: transparent;
      color: var(--muted);
      font-family: var(--ui);
      font-size: 11px;
      font-weight: 600;
      white-space: nowrap;
      cursor: pointer;
      transition: background 120ms ease, color 120ms ease;
    }
    .mx-tabs[data-many="true"] {
      gap: 2px;
      padding: 2px;
    }
    .mx-tabs[data-many="true"] .mx-tab {
      min-width: 0;
      flex: 1 1 auto;
      padding: 6px 4px 5px;
      font-size: 10.5px;
      letter-spacing: -0.015em;
    }
    .mx-tab:hover {
      color: var(--ink);
    }
    .mx-tab[aria-selected="true"] {
      background: var(--surface);
      color: var(--ink);
      border-color: var(--hair-strong);
      box-shadow: var(--sheet-shadow);
    }
    .mx-tab-lamp {
      width: 18px;
      height: 3px;
      border-radius: 2px;
      opacity: 0.45;
      transition: opacity 120ms ease, box-shadow 120ms ease;
    }
    .mx-tab[aria-selected="true"] .mx-tab-lamp {
      opacity: 1;
      box-shadow: 0 0 6px currentColor;
    }

    /* Toolbar (Search + New) */
    .mx-toolbar {
      display: flex;
      align-items: center;
      gap: 8px;
      padding: 10px 14px 6px;
      flex-shrink: 0;
    }
    .mx-input {
      width: 100%;
      height: 30px;
      padding: 0 10px;
      border-radius: 6px;
      border: 1px solid var(--hair-strong);
      background: var(--field);
      color: var(--ink);
      font-family: var(--ui);
      font-size: 12.5px;
      outline: none;
    }
    .mx-input:focus {
      border-color: var(--accent);
      box-shadow: 0 0 0 2px var(--accent-soft);
    }

    /* Banner (Errors / Info / Notice) */
    .mx-banner {
      margin: 6px 14px 0;
      padding: 8px 10px;
      border-radius: 6px;
      font-size: 12px;
      display: flex;
      align-items: flex-start;
      justify-content: space-between;
      gap: 8px;
      flex-shrink: 0;
    }
    .mx-banner.error {
      background: var(--problem-soft);
      border: 1px solid rgba(186, 42, 32, 0.35);
      color: var(--problem);
    }
    .mx-banner.ok {
      background: var(--ok-bg);
      border: 1px solid rgba(61, 190, 122, 0.40);
      color: var(--ok-ink);
    }
    .mx-banner.warn {
      background: var(--warn-bg);
      border: 1px solid var(--warn-border);
      color: var(--warn-ink);
    }

    /* Scrollable Body */
    .mx-body {
      flex: 1;
      overflow-y: auto;
      padding: 8px 14px 18px;
      display: flex;
      flex-direction: column;
      gap: 8px;
    }

    .mx-list {
      display: flex;
      flex-direction: column;
      gap: 6px;
    }
    .mx-card {
      width: 100%;
      text-align: left;
      padding: 10px 12px;
      border-radius: 8px;
      border: 1px solid var(--hair);
      border-left: 3px solid var(--tab-color, var(--hair));
      background: var(--surface);
      box-shadow: var(--sheet-shadow);
      color: var(--ink);
      cursor: pointer;
      display: flex;
      flex-direction: column;
      gap: 4px;
      transition: border-color 120ms ease, transform 90ms ease;
    }
    .mx-card:hover {
      border-color: var(--hair-strong);
      border-left-color: var(--tab-color, var(--accent));
    }
    .mx-card.static {
      cursor: default;
    }
    .mx-card-top {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
    }
    .mx-card-name {
      font-weight: 600;
      font-size: 13px;
      color: var(--ink);
      word-break: break-word;
    }
    .mx-card-desc {
      font-size: 12px;
      color: var(--muted);
      display: -webkit-box;
      -webkit-line-clamp: 2;
      -webkit-box-orient: vertical;
      overflow: hidden;
    }
    .mx-meta-row {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 6px;
      margin-top: 2px;
    }
    .mx-chip {
      display: inline-flex;
      align-items: center;
      flex-shrink: 0;
      padding: 1px 6px;
      border-radius: 4px;
      background: var(--well);
      color: var(--muted);
      font-family: var(--mono);
      font-size: 10.5px;
      font-weight: 500;
      max-width: 200px;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
    .mx-chip.warn {
      background: var(--warn-bg);
      color: var(--warn-ink);
      border: 1px solid var(--warn-border);
    }
    .mx-chip.ok {
      background: var(--ok-bg);
      color: var(--ok-ink);
    }
    .mx-chip.muted {
      opacity: 0.72;
    }

    /* Skill row with inline switch */
    .mx-skill-row {
      padding: 0;
      flex-direction: row;
      align-items: stretch;
      gap: 0;
      cursor: default;
    }
    .mx-skill-row.is-off {
      opacity: 0.76;
    }
    .mx-skill-main {
      flex: 1;
      min-width: 0;
      padding: 10px 10px 10px 12px;
      border: 0;
      background: transparent;
      color: inherit;
      font: inherit;
      text-align: left;
      cursor: pointer;
      display: flex;
      flex-direction: column;
      gap: 4px;
    }
    .mx-skill-main:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: -2px;
      border-radius: 6px;
    }
    .mx-skill-toggle-wrap {
      display: flex;
      align-items: center;
      padding: 0 12px 0 4px;
      flex-shrink: 0;
    }

    /* Tactile hardware toggle switch */
    .mx-switch {
      position: relative;
      display: inline-flex;
      align-items: center;
      width: 34px;
      height: 20px;
      padding: 2px;
      border-radius: 999px;
      border: 1px solid var(--hair-strong);
      background: var(--well);
      box-shadow: var(--well-shadow);
      cursor: pointer;
      flex-shrink: 0;
      transition: background 140ms ease, border-color 140ms ease;
    }
    .mx-switch[aria-checked="true"] {
      background: #3DBE7A;
      border-color: #2A965E;
      box-shadow: inset 0 1px 2px rgba(0, 0, 0, 0.18);
    }
    .mx-switch:disabled {
      opacity: 0.5;
      cursor: default;
    }
    .mx-switch:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
    .mx-switch-thumb {
      width: 14px;
      height: 14px;
      border-radius: 50%;
      background: #FFFDF9;
      box-shadow: 0 1px 2px rgba(0, 0, 0, 0.28);
      transform: translateX(0);
      transition: transform 140ms cubic-bezier(.2,.8,.2,1);
    }
    .mx-switch[aria-checked="true"] .mx-switch-thumb {
      transform: translateX(14px);
    }

    /* Skill Placement & Agents control card */
    .mx-control-card {
      padding: 10px 12px;
      border-radius: 8px;
      border: 1px solid var(--hair);
      background: var(--surface);
      box-shadow: var(--sheet-shadow);
      display: flex;
      flex-direction: column;
      gap: 10px;
    }
    .mx-control-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      flex-wrap: wrap;
    }
    .mx-control-title {
      font-size: 12px;
      font-weight: 700;
      color: var(--ink);
    }
    .mx-control-sub {
      font-size: 11px;
      color: var(--muted);
    }
    .mx-agent-grid {
      display: flex;
      flex-wrap: wrap;
      gap: 5px;
    }
    .mx-agent-pill {
      display: inline-flex;
      align-items: center;
      gap: 5px;
      height: 24px;
      padding: 0 8px;
      border-radius: 999px;
      border: 1px solid var(--hair-strong);
      background: var(--surface-head);
      color: var(--ink);
      font-family: var(--ui);
      font-size: 11px;
      font-weight: 600;
      cursor: pointer;
      transition: background 120ms ease, border-color 120ms ease, opacity 120ms ease;
    }
    .mx-agent-pill:hover:not(:disabled) {
      border-color: var(--accent);
    }
    .mx-agent-pill:disabled {
      opacity: 0.5;
      cursor: default;
    }
    .mx-agent-pill-dot {
      width: 6px;
      height: 6px;
      border-radius: 50%;
      background: #3DBE7A;
    }
    .mx-agent-pill[aria-pressed="false"] {
      background: var(--well);
      border-style: dashed;
      color: var(--muted);
      opacity: 0.72;
    }
    .mx-agent-pill[aria-pressed="false"] .mx-agent-pill-dot {
      background: var(--muted);
      opacity: 0.45;
    }
    .mx-project-checks {
      display: flex;
      flex-wrap: wrap;
      gap: 6px;
    }
    .mx-check-pill {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      padding: 4px 8px;
      border-radius: 6px;
      border: 1px solid var(--hair-strong);
      background: var(--surface-head);
      font-size: 11.5px;
      font-weight: 500;
      color: var(--ink);
      cursor: pointer;
      user-select: none;
    }
    .mx-check-pill input {
      margin: 0;
      accent-color: var(--accent);
    }
    .mx-inline-add {
      display: flex;
      align-items: center;
      gap: 6px;
    }
    .mx-inline-add .mx-input {
      height: 28px;
      font-size: 12px;
    }
    .mx-help {
      font-size: 11.5px;
      color: var(--muted);
    }
    .mx-divider {
      height: 1px;
      background: var(--hair);
    }

    /* Review & Notices cards */
    .mx-review-card {
      padding: 10px 12px;
      border-radius: 8px;
      border: 1px solid var(--hair);
      border-left: 3px solid var(--warn-border);
      background: var(--surface);
      box-shadow: var(--sheet-shadow);
      display: flex;
      flex-direction: column;
      gap: 6px;
    }
    .mx-review-card[data-fix="bring_in"] {
      border-left-color: #3DBE7A;
    }
    .mx-review-card[data-fix="owner"],
    .mx-review-card[data-fix="tool"] {
      border-left-color: #3EC6E0;
    }
    .mx-review-card .mx-card-top {
      align-items: flex-start;
    }
    .mx-review-how {
      font-size: 12px;
      color: var(--ink-soft);
      line-height: 1.45;
    }
    .mx-review-actions {
      display: flex;
      align-items: center;
      justify-content: flex-end;
      gap: 6px;
      margin-top: 2px;
    }

    /* Filter pills (Memory kinds) & Artifact/MCP subsections */
    .mx-filter-pills {
      display: flex;
      flex-wrap: wrap;
      gap: 5px;
      margin-bottom: 4px;
    }
    .mx-filter-pill {
      height: 24px;
      padding: 0 9px;
      border-radius: 999px;
      border: 1px solid var(--hair-strong);
      background: var(--surface);
      color: var(--muted);
      font-family: var(--ui);
      font-size: 11px;
      font-weight: 600;
      cursor: pointer;
      transition: background 120ms ease, color 120ms ease, border-color 120ms ease;
    }
    .mx-filter-pill:hover {
      color: var(--ink);
      border-color: var(--accent);
    }
    .mx-filter-pill[aria-pressed="true"] {
      background: var(--accent-soft);
      border-color: var(--accent);
      color: var(--ink);
    }
    .mx-section-card {
      padding: 10px 12px;
      border-radius: 8px;
      border: 1px solid var(--hair);
      background: var(--surface);
      box-shadow: var(--sheet-shadow);
      display: flex;
      flex-direction: column;
      gap: 8px;
    }
    .mx-sub-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      padding: 6px 8px;
      border-radius: 6px;
      background: var(--surface-head);
      border: 1px solid var(--hair);
      font-size: 12px;
    }
    .mx-sub-row-main {
      display: flex;
      flex-direction: column;
      gap: 2px;
      min-width: 0;
    }
    .mx-mono {
      font-family: var(--mono);
      font-size: 11px;
    }
    .mx-btn.sm {
      height: 24px;
      padding: 0 8px;
      font-size: 11px;
    }

    /* Detail & Editor */
    .mx-detail-head {
      display: flex;
      flex-direction: column;
      gap: 8px;
      padding-bottom: 10px;
      border-bottom: 1px solid var(--hair);
    }
    .mx-detail-bar {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      flex-wrap: wrap;
    }
    .mx-detail-title {
      font-size: 18px;
      font-weight: 700;
      letter-spacing: -0.02em;
      margin: 0;
      color: var(--ink);
      word-break: break-word;
    }
    .mx-seg {
      display: inline-flex;
      padding: 2px;
      border-radius: 6px;
      background: var(--well);
      box-shadow: var(--well-shadow);
    }
    .mx-seg button {
      border: 0;
      background: transparent;
      color: var(--muted);
      font-family: var(--ui);
      font-size: 11.5px;
      font-weight: 600;
      padding: 4px 10px;
      border-radius: 4px;
      cursor: pointer;
    }
    .mx-seg button.active {
      background: var(--surface);
      color: var(--ink);
      box-shadow: 0 1px 2px rgba(0, 0, 0, 0.12);
    }

    .mx-editor {
      width: 100%;
      min-height: 360px;
      flex: 1;
      padding: 12px;
      border-radius: 8px;
      border: 1px solid var(--hair-strong);
      background: var(--field);
      color: var(--ink);
      font-family: var(--mono);
      font-size: 12px;
      line-height: 1.55;
      resize: vertical;
      outline: none;
      tab-size: 2;
    }
    .mx-editor:focus {
      border-color: var(--accent);
      box-shadow: 0 0 0 2px var(--accent-soft);
    }

    .mx-preview {
      padding: 12px 14px;
      border-radius: 8px;
      border: 1px solid var(--hair);
      background: var(--surface);
      box-shadow: var(--sheet-shadow);
      color: var(--ink);
      font-size: 13px;
      line-height: 1.55;
      overflow-wrap: anywhere;
    }
    .mx-preview h1, .mx-preview h2, .mx-preview h3 {
      margin: 12px 0 6px;
      font-weight: 700;
      letter-spacing: -0.015em;
    }
    .mx-preview h1:first-child, .mx-preview h2:first-child, .mx-preview h3:first-child {
      margin-top: 0;
    }
    .mx-preview h1 { font-size: 16px; }
    .mx-preview h2 { font-size: 14.5px; }
    .mx-preview h3 { font-size: 13px; }
    .mx-preview p { margin: 6px 0; }
    .mx-preview ul, .mx-preview ol { margin: 6px 0; padding-left: 20px; }
    .mx-preview li { margin: 2px 0; }
    .mx-preview code {
      font-family: var(--mono);
      font-size: 11.5px;
      padding: 1px 4px;
      border-radius: 4px;
      background: var(--well);
    }
    .mx-preview pre {
      margin: 8px 0;
      padding: 10px 12px;
      border-radius: 6px;
      background: var(--code-bg);
      color: var(--code-fg);
      overflow-x: auto;
      font-family: var(--mono);
      font-size: 11.5px;
      line-height: 1.5;
    }
    .mx-preview pre code {
      background: transparent;
      padding: 0;
      color: inherit;
    }
    .mx-preview blockquote {
      margin: 8px 0;
      padding: 4px 10px;
      border-left: 3px solid var(--hair-strong);
      color: var(--muted);
    }
    .mx-preview hr {
      border: 0;
      border-top: 1px solid var(--hair);
      margin: 10px 0;
    }
    .mx-preview a {
      color: var(--accent);
      text-decoration: underline;
    }

    .mx-confirm-bar {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      padding: 8px 10px;
      border-radius: 6px;
      background: var(--problem-soft);
      border: 1px solid rgba(186, 42, 32, 0.35);
      color: var(--problem);
      font-size: 12px;
    }

    .mx-empty {
      padding: 28px 16px;
      text-align: center;
      color: var(--muted);
      font-size: 12.5px;
    }

    .mx-form-row {
      display: flex;
      flex-direction: column;
      gap: 4px;
    }
    .mx-label {
      font-size: 11.5px;
      font-weight: 600;
      color: var(--muted);
    }
    .mx-readonly-note {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      padding: 8px 10px;
      border-radius: 6px;
      background: var(--surface-head);
      border: 1px solid var(--hair);
      font-size: 12px;
      color: var(--muted);
    }
    .mx-code-block {
      margin: 4px 0 0;
      padding: 10px 12px;
      border-radius: 6px;
      background: var(--code-bg);
      color: var(--code-fg);
      font-family: var(--mono);
      font-size: 11.5px;
      line-height: 1.5;
      overflow-x: auto;
      white-space: pre;
    }

    @media (prefers-reduced-motion: reduce) {
      .mx-pill, .mx-drawer, .mx-backdrop, .mx-led, .mx-reel-hub, .mx-switch-thumb {
        transition: none !important;
        animation: none !important;
      }
    }
  `;

  function el(tag, attrs, ...children) {
    const node = document.createElement(tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (v === undefined || v === null || v === false) continue;
        if (k === "class") node.className = v;
        else if (k === "style" && typeof v === "object") Object.assign(node.style, v);
        else if (k.startsWith("on") && typeof v === "function") {
          node.addEventListener(k.slice(2).toLowerCase(), v);
        } else if (v === true) node.setAttribute(k, "");
        else node.setAttribute(k, String(v));
      }
    }
    for (const child of children.flat()) {
      if (child === undefined || child === null || child === false) continue;
      if (typeof child === "string" || typeof child === "number") {
        node.appendChild(document.createTextNode(String(child)));
      } else {
        node.appendChild(child);
      }
    }
    return node;
  }

  function cassetteMarkSvg() {
    const ns = "http://www.w3.org/2000/svg";
    const svgEl = (tag, attrs) => {
      const node = document.createElementNS(ns, tag);
      for (const [k, v] of Object.entries(attrs)) {
        node.setAttribute(k, String(v));
      }
      return node;
    };

    const svg = svgEl("svg", {
      class: "mx-brand-mark",
      width: "24",
      height: "24",
      viewBox: "0 0 64 64",
      fill: "none",
      "aria-hidden": "true",
    });

    // Official Mixtape dark-bezel 5-stripe cassette emblem (matches assets/logo/mixtape-icon.svg).
    svg.appendChild(svgEl("rect", { width: "64", height: "64", rx: "14", fill: "#0A0A0C" }));
    svg.appendChild(
      svgEl("rect", { x: "7", y: "14", width: "50", height: "36", rx: "4", fill: "#FFF4DC" }),
    );
    const stripes = [
      { y: "17.5", fill: "#FF4436" },
      { y: "20.8", fill: "#FF8A1F" },
      { y: "24.1", fill: "#FFB800" },
      { y: "27.4", fill: "#3DBE7A" },
      { y: "30.7", fill: "#3EC6E0" },
    ];
    for (const s of stripes) {
      svg.appendChild(
        svgEl("rect", { x: "7", y: s.y, width: "50", height: "2.6", fill: s.fill }),
      );
    }
    svg.appendChild(
      svgEl("rect", { x: "17", y: "36", width: "30", height: "10", rx: "5", fill: "#0A0A0C" }),
    );
    svg.appendChild(svgEl("circle", { cx: "24.5", cy: "41", r: "3.2", fill: "#FFF4DC" }));
    svg.appendChild(svgEl("circle", { cx: "39.5", cy: "41", r: "3.2", fill: "#FFF4DC" }));
    return svg;
  }

  function cassetteReelSvg() {
    const ns = "http://www.w3.org/2000/svg";
    const svgEl = (tag, attrs) => {
      const node = document.createElementNS(ns, tag);
      for (const [k, v] of Object.entries(attrs)) {
        node.setAttribute(k, String(v));
      }
      return node;
    };

    const svg = svgEl("svg", {
      class: "mx-reel",
      width: "18",
      height: "18",
      viewBox: "-50 -50 100 100",
      fill: "none",
      "aria-hidden": "true",
    });

    // Outer dark housing so all 5 concentric tape rings stay crisp on both light and dark bars.
    svg.appendChild(svgEl("circle", { r: "49", fill: "#17171A" }));

    // 5 concentric colored tape rings (outer red -> inner cyan, matching #core on mxtp.dev).
    const rings = [
      { r: "46.2", stroke: "#FF4436" },
      { r: "41.8", stroke: "#FF8A1F" },
      { r: "37.4", stroke: "#FFB800" },
      { r: "33.0", stroke: "#3DBE7A" },
      { r: "28.6", stroke: "#3EC6E0" },
    ];
    for (const ring of rings) {
      svg.appendChild(
        svgEl("circle", {
          r: ring.r,
          fill: "none",
          stroke: ring.stroke,
          "stroke-width": "3.8",
        }),
      );
    }

    // Dark inner well separating the tape pack from the spinning cream cassette hub.
    svg.appendChild(svgEl("circle", { r: "25.4", fill: "#17171A" }));

    // Spinning warm-cream 3-spoke cassette hub (matches .core-hub on mxtp.dev).
    const hub = svgEl("g", { class: "mx-reel-hub" });
    hub.appendChild(svgEl("circle", { r: "21", fill: "#FFF4DC" }));
    hub.appendChild(svgEl("circle", { cx: "0", cy: "-11.5", r: "4.6", fill: "#17171A" }));
    hub.appendChild(svgEl("circle", { cx: "9.96", cy: "5.75", r: "4.6", fill: "#17171A" }));
    hub.appendChild(svgEl("circle", { cx: "-9.96", cy: "5.75", r: "4.6", fill: "#17171A" }));
    hub.appendChild(svgEl("circle", { cx: "0", cy: "0", r: "3.2", fill: "#17171A" }));
    hub.appendChild(
      svgEl("path", {
        d: "M0-21v4.2M18.2-10.5l-3.6 2.1M18.2 10.5l-3.6-2.1M0 21v-4.2M-18.2 10.5l3.6-2.1M-18.2-10.5l3.6 2.1",
        stroke: "#17171A",
        "stroke-width": "2.4",
        "stroke-linecap": "round",
      }),
    );
    svg.appendChild(hub);
    return svg;
  }

  function loadBrandFont() {
    if (typeof FontFace === "undefined" || !document.fonts) return;
    try {
      const face = new FontFace(
        "Alfa Slab One",
        'url("/__mixtape__/fonts/alfa-slab-one.woff2") format("woff2")',
        { weight: "400", style: "normal", display: "swap" },
      );
      document.fonts.add(face);
      face.load().catch(() => {});
    } catch {
      // Ignore environments where FontFace construction is restricted.
    }
  }

  function readPillIconPref() {
    try {
      const raw = window.localStorage.getItem(PILL_ICON_KEY);
      if (raw === "reel" || raw === "stripes") return raw;
    } catch {
      // Ignore storage restrictions.
    }
    return "reel";
  }

  function writePillIconPref(mode) {
    try {
      window.localStorage.setItem(PILL_ICON_KEY, mode);
    } catch {
      // Ignore storage restrictions.
    }
  }

  // Safe DOM-based Markdown renderer (zero innerHTML with untrusted content).
  function renderMarkdown(text) {
    const root = el("div", { class: "mx-preview" });
    const lines = String(text || "").replace(/\r\n/g, "\n").split("\n");
    let i = 0;

    function appendInline(parent, raw) {
      const re = /(\*\*[^*]+\*\*|`[^`]+`|\*[^*]+\*|\[([^\]]+)\]\((https?:\/\/[^\s)]+)\))/g;
      let last = 0;
      let m;
      while ((m = re.exec(raw)) !== null) {
        if (m.index > last) {
          parent.appendChild(document.createTextNode(raw.slice(last, m.index)));
        }
        const tok = m[0];
        if (tok.startsWith("**") && tok.endsWith("**")) {
          parent.appendChild(el("strong", null, tok.slice(2, -2)));
        } else if (tok.startsWith("`") && tok.endsWith("`")) {
          parent.appendChild(el("code", null, tok.slice(1, -1)));
        } else if (tok.startsWith("*") && tok.endsWith("*")) {
          parent.appendChild(el("em", null, tok.slice(1, -1)));
        } else if (m[2] && m[3]) {
          parent.appendChild(
            el("a", { href: m[3], target: "_blank", rel: "noopener noreferrer" }, m[2]),
          );
        }
        last = re.lastIndex;
      }
      if (last < raw.length) {
        parent.appendChild(document.createTextNode(raw.slice(last)));
      }
    }

    while (i < lines.length) {
      const line = lines[i];
      if (!line.trim()) {
        i++;
        continue;
      }
      if (line.startsWith("```")) {
        const buf = [];
        i++;
        while (i < lines.length && !lines[i].startsWith("```")) {
          buf.push(lines[i]);
          i++;
        }
        i++;
        root.appendChild(el("pre", null, el("code", null, buf.join("\n"))));
        continue;
      }
      if (/^---+$/.test(line.trim())) {
        root.appendChild(el("hr"));
        i++;
        continue;
      }
      const hm = /^(#{1,3})\s+(.*)$/.exec(line);
      if (hm) {
        const tag = "h" + hm[1].length;
        const h = el(tag);
        appendInline(h, hm[2]);
        root.appendChild(h);
        i++;
        continue;
      }
      if (line.startsWith("> ")) {
        const bq = el("blockquote");
        const parts = [];
        while (i < lines.length && lines[i].startsWith("> ")) {
          parts.push(lines[i].slice(2));
          i++;
        }
        appendInline(bq, parts.join(" "));
        root.appendChild(bq);
        continue;
      }
      if (/^\s*[-*]\s+/.test(line)) {
        const ul = el("ul");
        while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) {
          const li = el("li");
          appendInline(li, lines[i].replace(/^\s*[-*]\s+/, ""));
          ul.appendChild(li);
          i++;
        }
        root.appendChild(ul);
        continue;
      }
      if (/^\s*\d+\.\s+/.test(line)) {
        const ol = el("ol");
        while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
          const li = el("li");
          appendInline(li, lines[i].replace(/^\s*\d+\.\s+/, ""));
          ol.appendChild(li);
          i++;
        }
        root.appendChild(ol);
        continue;
      }
      const para = [];
      while (
        i < lines.length &&
        lines[i].trim() &&
        !lines[i].startsWith("```") &&
        !/^(#{1,3})\s+/.test(lines[i]) &&
        !/^\s*[-*]\s+/.test(lines[i]) &&
        !/^\s*\d+\.\s+/.test(lines[i]) &&
        !lines[i].startsWith("> ") &&
        !/^---+$/.test(lines[i].trim())
      ) {
        para.push(lines[i]);
        i++;
      }
      const p = el("p");
      appendInline(p, para.join(" "));
      root.appendChild(p);
    }
    return root;
  }

  function detectTheme() {
    const html = document.documentElement;
    const explicit = html.getAttribute("data-theme") || html.dataset.theme;
    if (explicit === "dark" || html.classList.contains("dark")) return "dark";
    if (explicit === "light" || html.classList.contains("light")) return "light";
    if (document.body) {
      const bg = getComputedStyle(document.body).backgroundColor;
      const m = /^rgba?\((\d+),\s*(\d+),\s*(\d+)/.exec(bg || "");
      if (m) {
        const r = Number(m[1]);
        const g = Number(m[2]);
        const b = Number(m[3]);
        const lum = 0.2126 * r + 0.7152 * g + 0.0722 * b;
        if (lum < 128) return "dark";
        if (lum > 180) return "light";
      }
    }
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light";
  }

  async function api(path, options = {}) {
    const headers = {
      Authorization: `Bearer ${API_TOKEN}`,
      ...(options.body !== undefined ? { "Content-Type": "application/json" } : {}),
      ...(options.headers || {}),
    };
    const res = await fetch(`${API_BASE}${path}`, {
      ...options,
      headers,
      mode: "cors",
      credentials: "omit",
    });
    const text = await res.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : null;
    } catch {
      data = { error: text || `HTTP ${res.status}` };
    }
    if (!res.ok) {
      const msg = (data && data.error) || `Request failed (HTTP ${res.status}).`;
      throw new Error(msg);
    }
    return data;
  }

  function safeHttpUrl(raw) {
    if (!raw || typeof raw !== "string") return "";
    try {
      const u = new URL(raw);
      return u.protocol === "http:" || u.protocol === "https:" ? u.href : "";
    } catch {
      return "";
    }
  }

  function encodePath(str) {
    return String(str)
      .split("/")
      .map((seg) => encodeURIComponent(seg))
      .join("/");
  }

  function cassetteStripesEl() {
    return el(
      "span",
      { class: "mx-stripes", "aria-hidden": "true" },
      TABS.map((t) => el("span", { class: "mx-stripe", style: { background: t.color } })),
    );
  }

  function gearIconSvg() {
    const ns = "http://www.w3.org/2000/svg";
    const svgEl = (tag, attrs) => {
      const node = document.createElementNS(ns, tag);
      for (const [k, v] of Object.entries(attrs)) {
        node.setAttribute(k, String(v));
      }
      return node;
    };
    const svg = svgEl("svg", {
      width: "14",
      height: "14",
      viewBox: "0 0 24 24",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": "2",
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    });
    svg.appendChild(svgEl("circle", { cx: "12", cy: "12", r: "3" }));
    svg.appendChild(
      svgEl("path", {
        d: "M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.01a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.01a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.01a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z",
      }),
    );
    return svg;
  }

  function statusLabel(st) {
    switch (st) {
      case "synced":
        return "Synced";
      case "syncing":
        return "Syncing";
      case "needs_attention":
        return "Attention";
      default:
        return "Offline";
    }
  }

  function reviewKindLabel(kind) {
    switch (kind) {
      case "skill-outside":
        return "Outside skill";
      case "mcp-outside":
        return "Outside MCP";
      case "mcp-duplicate":
        return "Duplicate MCP";
      case "hook-outside":
        return "Outside hook";
      case "hook-runs-outside":
        return "Hook script";
      case "note-outside":
        return "Outside note";
      case "notes-unknown-project":
        return "Unregistered repo";
      case "subagent-outside":
        return "Outside subagent";
      case "proposal":
        return "Proposal";
      case "store-problem":
        return "Store problem";
      case "notice":
        return "Hub notice";
      case "machine-fault":
        return "Machine fault";
      case "local-notice":
        return "This machine";
      case "skill-in-two-places":
        return "Duplicate skill";
      case "skill-claude-only":
        return "Claude-only skill";
      default:
        return kind ? String(kind).replace(/-/g, " ") : "Notice";
    }
  }

  function extractHubPath(text, hubUrl) {
    if (!text || typeof text !== "string") return "";
    const m = /https?:\/\/[^\s)]+/.exec(text);
    if (!m) return "";
    try {
      const u = new URL(m[0]);
      if (hubUrl) {
        const h = new URL(hubUrl);
        if (u.origin !== h.origin) return "";
      }
      return `${u.pathname}${u.search}${u.hash}`;
    } catch {
      return "";
    }
  }

  function reviewItemHubPath(item, hubUrl) {
    if (item && typeof item.hub_path === "string" && item.hub_path.startsWith("/")) {
      return item.hub_path;
    }
    const fromHow = extractHubPath(item && item.how, hubUrl);
    if (fromHow) return fromHow;
    const kind = String((item && item.kind) || "");
    if (kind.startsWith("mcp")) return "/mcp";
    if (kind.startsWith("hook")) return "/hooks";
    if (kind.startsWith("skill")) return "/skills";
    if (kind.startsWith("note")) return "/memory";
    if (kind === "subagent-outside") return "/subagents";
    return "/";
  }

  function cleanReviewHow(how) {
    if (!how || typeof how !== "string") return "";
    return how
      .replace(/:\s*https?:\/\/[^\s)]+\.?$/i, ".")
      .replace(/\s*\(https?:\/\/[^\s)]+\)/gi, "")
      .replace(/^https?:\/\/[^\s)]+$/i, "Open the hub to review this notice.")
      .trim();
  }

  function skillScopeLabel(skill) {
    const scope = skill && skill.scope ? skill.scope : "private";
    const only =
      skill && skill.placement && Array.isArray(skill.placement.only_projects)
        ? skill.placement.only_projects
        : null;
    if ((scope === "private" || scope === "public") && only && only.length > 0) {
      return `Only: ${only.join(", ")}`;
    }
    if (scope === "private") return "Global";
    if (scope === "public") return "Public";
    return scope;
  }

  function safeSerialize(val) {
    try {
      return JSON.stringify(val);
    } catch {
      return "";
    }
  }

  function parseFrontmatterMeta(text) {
    const out = {};
    const raw = String(text || "").replace(/\r\n/g, "\n");
    if (!raw.startsWith("---\n")) return out;
    const end = raw.indexOf("\n---", 4);
    if (end === -1) return out;
    for (const line of raw.slice(4, end).split("\n")) {
      const m = /^([a-zA-Z0-9_-]+)\s*:\s*(.*)$/.exec(line);
      if (!m) continue;
      const key = m[1].toLowerCase();
      let val = m[2].trim();
      if (
        (val.startsWith('"') && val.endsWith('"')) ||
        (val.startsWith("'") && val.endsWith("'"))
      ) {
        val = val.slice(1, -1);
      }
      if (val) out[key] = val;
    }
    return out;
  }

  function utf8ByteLength(text) {
    if (typeof TextEncoder !== "undefined") {
      return new TextEncoder().encode(String(text || "")).length;
    }
    return String(text || "").length;
  }

  class MixtapeOverlay {
    constructor() {
      this.host = document.createElement("div");
      this.host.id = "mixtape-t3-overlay-host";
      this.shadow = this.host.attachShadow({ mode: "closed" });

      this.state = {
        open: false,
        settingsOpen: false,
        tab: "skills",
        search: "",
        memoryKind: "all",
        pillIcon: readPillIconPref(),
        status: {
          state: "offline",
          hub_reachable: false,
          release: null,
          hub_url: "",
          machine: "",
          review_count: 0,
          problems: [],
          artifacts_enabled: null,
          subagents_enabled: null,
          agents: DEFAULT_AGENTS,
        },
        features: {
          artifacts: false,
          subagents: false,
          probedArtifacts: false,
          probedSubagents: false,
        },
        review: null, // { items, count, can_bring_in, hub_reachable, hub_error }
        reviewLoading: false,
        reviewBusyId: null,
        busySkills: new Set(),
        busyControls: new Set(),
        importingGithub: false,
        secretLinkBusy: null,
        artifactBusy: false,
        lastError: null,
        detailLoading: false,
        saving: false,
        syncing: false,
        banner: null, // { kind: "ok"|"error"|"warn", text }
        tabErrors: {},
        items: {
          skills: null,
          instructions: null,
          memory: null,
          hooks: null,
          mcp: null,
          subagents: null,
          artifacts: null,
        },
        view: { kind: "list" }, // "list" | "detail" | "new" | "review"
      };

      this.tabFetchedAt = {
        skills: 0,
        instructions: 0,
        memory: 0,
        hooks: 0,
        mcp: 0,
        subagents: 0,
        artifacts: 0,
      };
      this.tabSerialized = {
        skills: null,
        instructions: null,
        memory: null,
        hooks: null,
        mcp: null,
        subagents: null,
        artifacts: null,
      };
      this.tabVersions = {
        skills: 0,
        instructions: 0,
        memory: 0,
        hooks: 0,
        mcp: 0,
        subagents: 0,
        artifacts: 0,
      };
      this.inFlightTabs = new Map();
      this.detailCache = new Map();
      this.detailVersions = new Map();
      this._detailVersionSeq = 0;
      this.skillMutationChains = new Map();
      this.pendingSkillMutations = 0;
      this._skillMutationAnySucceeded = false;
      this._detailReqSeq = 0;
      this._lastRenderKey = "";

      const style = document.createElement("style");
      style.textContent = CSS;
      this.shadow.appendChild(style);

      this.root = el("div", {
        class: "mx-root",
        "data-theme": detectTheme(),
        "data-open": "false",
      });
      this.shadow.appendChild(this.root);

      loadBrandFont();
      this.buildShell();
      this.attachHost();
      this.bindGlobalEvents();
      this.scheduleDockSync();
      this.refreshStatus();
      this.pollTimer = window.setInterval(() => this.refreshStatus(), 30000);
    }

    attachHost() {
      if (!document.body) {
        window.addEventListener("DOMContentLoaded", () => this.attachHost(), { once: true });
        return;
      }
      if (!document.body.contains(this.host)) {
        document.body.appendChild(this.host);
      }
      this.scheduleDockSync();
    }

    findTopHeader() {
      const isVisibleBar = (el, minW, minH, maxTop) => {
        if (!el || !this.isNodeVisible(el)) return false;
        const r = el.getBoundingClientRect();
        return r.width >= minW && r.height >= minH && r.height <= 76 && r.top >= -2 && r.top <= maxTop;
      };
      const chatHeader = document.querySelector("header[data-chat-header]");
      if (isVisibleBar(chatHeader, 120, 24, 24)) {
        return chatHeader;
      }
      for (const cand of document.querySelectorAll("header")) {
        if (isVisibleBar(cand, 180, 28, 20)) {
          return cand;
        }
      }
      // When the right panel is maximized, `header[data-chat-header]` collapses to width 0
      // and `[data-right-panel-tabbar]` becomes the visible top bar.
      const tabbar = document.querySelector("[data-right-panel-tabbar]");
      if (isVisibleBar(tabbar, 120, 24, 24)) {
        return tabbar;
      }
      return null;
    }

    isNodeVisible(node) {
      let cur = node;
      while (cur && cur.nodeType === 1) {
        if (cur.inert || cur.hasAttribute("inert") || cur.getAttribute("aria-hidden") === "true") {
          return false;
        }
        const cs = getComputedStyle(cur);
        if (
          cs.display === "none" ||
          cs.visibility === "hidden" ||
          Number.parseFloat(cs.opacity) === 0
        ) {
          return false;
        }
        if (cur === document.body) break;
        cur = cur.parentElement;
      }
      return true;
    }

    parsePxCssVar(el, name) {
      const raw = getComputedStyle(el).getPropertyValue(name).trim();
      if (!raw) return 0;
      const n = Number.parseFloat(raw);
      return Number.isFinite(n) && n > 0 ? n : 0;
    }

    scheduleDockSync() {
      if (this._dockRaf) return;
      this._dockRaf = window.requestAnimationFrame(() => {
        this._dockRaf = null;
        this.syncDockPosition();
      });
    }

    syncDockPosition() {
      const vw = window.innerWidth || document.documentElement.clientWidth || 1280;
      const pillH = 26;
      const header = this.findTopHeader();
      const titlebarControls = document.querySelector("[data-workspace-titlebar-controls]");

      if (this._headerResizeObserver) {
        if (header !== this._dockHeader) {
          if (this._dockHeader) this._headerResizeObserver.unobserve(this._dockHeader);
          this._dockHeader = header;
          if (header) this._headerResizeObserver.observe(header);
        }
        if (titlebarControls !== this._dockControls) {
          if (this._dockControls) this._headerResizeObserver.unobserve(this._dockControls);
          this._dockControls = titlebarControls;
          if (titlebarControls) this._headerResizeObserver.observe(titlebarControls);
        }
      }

      let barTop = 0;
      let barHeight = 52;
      let barLeft = 0;
      let barRight = vw;

      if (header) {
        const r = header.getBoundingClientRect();
        barTop = Math.max(0, r.top);
        barHeight = r.height;
        barLeft = Math.max(0, r.left);
        barRight = Math.min(vw, r.right);
      } else {
        const parsed = this.parsePxCssVar(document.documentElement, "--workspace-topbar-height");
        if (parsed >= 32 && parsed <= 72) {
          barHeight = parsed;
        }
      }

      const barBottom = barTop + barHeight;
      const top = Math.max(4, Math.round(barTop + (barHeight - pillH) / 2));

      // Seat flush to the left of T3's right-hand header controls without ever overlapping them.
      const barCenter = barLeft + (barRight - barLeft) * 0.45;
      let rightObstacleLeft = barRight;
      let foundRightControl = false;

      const considerObstacle = (node) => {
        if (!node || this.host.contains(node)) return;
        if (node.closest('[inert], [aria-hidden="true"]')) return;
        if (!this.isNodeVisible(node)) return;
        const r = node.getBoundingClientRect();
        if (r.width <= 0 || r.height <= 0) return;
        if (r.bottom <= barTop + 2 || r.top >= barBottom - 2) return;
        if (r.right > barRight + 8 || r.left < barCenter) return;
        if (node.closest('nav, ol, [data-slot="workspace-breadcrumb-text"], h1, h2')) return;
        if (r.left < rightObstacleLeft) {
          rightObstacleLeft = r.left;
          foundRightControl = true;
        }
      };

      for (const ctrl of document.querySelectorAll(
        '[data-workspace-titlebar-controls] button, [data-workspace-titlebar-controls] [role="button"], [data-panel-layout-controls], [data-right-panel-toggle]',
      )) {
        considerObstacle(ctrl);
      }
      if (header) {
        for (const ctrl of header.querySelectorAll('button, a, [role="button"]')) {
          considerObstacle(ctrl);
        }
      }

      // Respect Electron WCO native-controls right inset (e.g. ~140px) without hard-clamping to 24px.
      const maxInset = Math.max(24, Math.floor((barRight - barLeft) * 0.4));
      let fallbackInset;
      if (header) {
        const pr = Number.parseFloat(getComputedStyle(header).paddingRight) || 12;
        fallbackInset = Math.max(12, Math.min(pr, maxInset));
      } else {
        const nativeInset = this.parsePxCssVar(
          document.documentElement,
          "--workspace-native-controls-inset",
        );
        const controlsRight = this.parsePxCssVar(
          document.documentElement,
          "--workspace-controls-right",
        );
        fallbackInset = Math.max(16, Math.min(Math.max(nativeInset, controlsRight), maxInset));
      }

      let rightEdge = foundRightControl ? rightObstacleLeft - 8 : barRight - fallbackInset;
      if (foundRightControl && barRight >= vw - 4) {
        rightEdge = Math.min(rightEdge, barRight - fallbackInset);
      }

      // Detect tight horizontal room beside left-side title/breadcrumbs and switch to compact icon mode.
      let leftContentRight = barLeft + 12;
      if (header) {
        for (const leftEl of header.querySelectorAll(
          'ol > li, h1, h2, [data-slot="workspace-breadcrumb-text"]',
        )) {
          if (!this.isNodeVisible(leftEl)) continue;
          const r = leftEl.getBoundingClientRect();
          if (r.width > 0 && r.bottom > barTop && r.top < barBottom && r.left < rightEdge) {
            leftContentRight = Math.max(leftContentRight, Math.min(r.right, rightEdge));
          }
        }
      }

      const available = rightEdge - leftContentRight;
      const compact = available < 112 || barRight - barLeft < 520;
      const right = Math.max(8, Math.round(vw - rightEdge));

      this.root.style.setProperty("--mx-dock-top", `${top}px`);
      this.root.style.setProperty("--mx-dock-right", `${right}px`);
      this.pill.setAttribute("data-compact", compact ? "true" : "false");
    }

    buildShell() {
      // Header-docked Mixtape toolbar button
      this.pillReelEl = cassetteReelSvg();
      this.pillStripesEl = cassetteStripesEl();
      this.pillIconSlot = el("span", { class: "mx-pill-icon", "aria-hidden": "true" });
      this.pillLed = el("span", { class: "mx-led", "data-state": "offline" });
      this.pillText = el("span", { class: "mx-pill-label" }, "Offline");
      this.pillBadge = el("span", { class: "mx-pill-badge mx-hidden" }, "0");
      this.pill = el(
        "button",
        {
          type: "button",
          class: "mx-pill",
          "data-state": "offline",
          "data-icon": this.state.pillIcon,
          "aria-label": "Open Mixtape",
          "aria-expanded": "false",
          title: "Mixtape (Alt+M)",
        },
        this.pillIconSlot,
        this.pillLed,
        this.pillText,
        this.pillBadge,
      );
      this.pill.addEventListener("click", () => {
        this.setOpen(!this.state.open);
      });
      this.pill.addEventListener("keydown", (e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          this.setOpen(!this.state.open);
        }
      });

      // Backdrop & Drawer
      this.backdrop = el("div", {
        class: "mx-backdrop mx-hidden",
        onClick: () => this.setOpen(false),
      });

      this.drawerLed = el("span", { class: "mx-led", "data-state": "offline" });
      this.drawerStatusText = el("span", null, "Offline");
      this.statusChipBtn = el(
        "button",
        {
          type: "button",
          class: "mx-status-chip",
          "aria-label": "Mixtape status and notices",
          title: "Mixtape status",
          onClick: () => {
            if (this.state.view.kind === "review") {
              this.state.view = { kind: "list" };
              this.renderBody();
            } else {
              this.openReviewPanel();
            }
          },
        },
        this.drawerLed,
        this.drawerStatusText,
      );
      this.syncBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          title: "Sync now",
          onClick: () => this.triggerSync(),
        },
        "Sync",
      );
      this.hubBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn mx-hidden",
          onClick: () => this.openHub(this.contextualHubPath()),
        },
        "Open Hub ↗",
      );
      this.settingsBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn icon mx-settings-btn",
          "aria-label": "Overlay settings",
          "aria-haspopup": "true",
          "aria-expanded": "false",
          title: "Overlay settings",
          onClick: (e) => {
            e.stopPropagation();
            this.setSettingsOpen(!this.state.settingsOpen);
          },
        },
        gearIconSvg(),
      );
      const closeBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn icon",
          "aria-label": "Close Mixtape",
          onClick: () => this.setOpen(false),
        },
        "×",
      );

      this.iconToggleButtons = {};
      const iconOptions = [
        { id: "reel", label: "Reel", preview: () => cassetteReelSvg() },
        { id: "stripes", label: "Stripes", preview: () => cassetteStripesEl() },
      ].map((opt) => {
        const active = this.state.pillIcon === opt.id;
        const btn = el(
          "button",
          {
            type: "button",
            class: active ? "mx-icon-opt active" : "mx-icon-opt",
            "data-icon-choice": opt.id,
            "aria-pressed": active ? "true" : "false",
            onClick: () => this.setPillIcon(opt.id),
          },
          el("span", { class: "mx-icon-opt-preview", "aria-hidden": "true" }, opt.preview()),
          el(
            "span",
            { class: "mx-icon-opt-label" },
            el("span", { class: "mx-icon-opt-dot", "aria-hidden": "true" }),
            el("span", null, opt.label),
          ),
        );
        this.iconToggleButtons[opt.id] = btn;
        return btn;
      });

      this.settingsPopover = el(
        "div",
        {
          class: "mx-popover mx-hidden",
          role: "dialog",
          "aria-label": "Overlay settings",
          onClick: (e) => e.stopPropagation(),
        },
        el("div", { class: "mx-popover-title" }, "Toolbar button icon"),
        el(
          "div",
          { class: "mx-icon-grid", role: "group", "aria-label": "Toolbar button icon" },
          iconOptions,
        ),
      );

      const header = el(
        "div",
        { class: "mx-header" },
        el(
          "div",
          { class: "mx-brand" },
          cassetteMarkSvg(),
          el("span", { class: "mx-wordmark" }, "MIXTAPE"),
          this.statusChipBtn,
        ),
        el(
          "div",
          { class: "mx-header-actions" },
          this.syncBtn,
          this.hubBtn,
          this.settingsBtn,
          closeBtn,
        ),
        this.settingsPopover,
      );

      this.attentionSlot = el("div");

      this.tabButtons = {};
      this.tabsBar = el("div", { class: "mx-tabs", role: "tablist" });
      this.renderTabs();

      this.searchInput = el("input", {
        type: "search",
        class: "mx-input",
        placeholder: "Filter…",
        "aria-label": "Filter items",
        onInput: (e) => {
          this.state.search = e.target.value;
          if (this.state.view.kind === "list") this.renderBody();
        },
      });
      this.newBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn primary",
          onClick: () => this.openNewForm(),
        },
        "+ Add skill",
      );
      this.toolbar = el("div", { class: "mx-toolbar" }, this.searchInput, this.newBtn);
      this.bannerSlot = el("div");
      this.body = el("div", { class: "mx-body" });

      this.drawer = el(
        "aside",
        {
          class: "mx-drawer mx-hidden",
          role: "dialog",
          "aria-label": "Mixtape",
          onClick: () => {
            if (this.state.settingsOpen) this.setSettingsOpen(false);
          },
        },
        el("div", { class: "mx-trim" }),
        header,
        this.attentionSlot,
        el("div", { class: "mx-tabs-wrap" }, this.tabsBar),
        this.toolbar,
        this.bannerSlot,
        this.body,
      );

      this.updatePillIcon();

      this.root.appendChild(this.pill);
      this.root.appendChild(this.backdrop);
      this.root.appendChild(this.drawer);
    }

    setSettingsOpen(open) {
      const next = Boolean(open);
      this.state.settingsOpen = next;
      if (this.settingsPopover) {
        this.settingsPopover.classList.toggle("mx-hidden", !next);
      }
      if (this.settingsBtn) {
        this.settingsBtn.setAttribute("aria-expanded", next ? "true" : "false");
      }
    }

    setPillIcon(mode) {
      const next = mode === "stripes" ? "stripes" : "reel";
      if (this.state.pillIcon === next) return;
      this.state.pillIcon = next;
      writePillIconPref(next);
      this.updatePillIcon();
      this.scheduleDockSync();
    }

    updatePillIcon() {
      const mode = this.state.pillIcon === "stripes" ? "stripes" : "reel";
      this.pillIconSlot.textContent = "";
      this.pillIconSlot.appendChild(mode === "stripes" ? this.pillStripesEl : this.pillReelEl);
      this.pill.setAttribute("data-icon", mode);
      if (this.iconToggleButtons) {
        for (const [id, btn] of Object.entries(this.iconToggleButtons)) {
          const active = id === mode;
          btn.classList.toggle("active", active);
          btn.setAttribute("aria-pressed", active ? "true" : "false");
        }
      }
    }

    bindGlobalEvents() {
      this._keyDockTimer = null;
      this._onKeydown = (e) => {
        if (e.key === "Escape" && this.state.settingsOpen) {
          e.preventDefault();
          this.setSettingsOpen(false);
        } else if (e.key === "Escape" && this.state.open) {
          e.preventDefault();
          this.setOpen(false);
        } else if (e.altKey && !e.ctrlKey && !e.metaKey && e.key.toLowerCase() === "m") {
          e.preventDefault();
          this.setOpen(!this.state.open);
        } else if (
          this.state.open &&
          (e.metaKey || e.ctrlKey) &&
          e.key.toLowerCase() === "s" &&
          (this.state.view.kind === "detail" ||
            (this.state.view.kind === "new" &&
              (this.state.view.resource !== "skill" || this.state.view.mode === "write")))
        ) {
          if (this.state.view.editing || this.state.view.kind === "new") {
            e.preventDefault();
            this.saveActiveItem();
          }
        } else if (!this.state.open && (e.metaKey || e.ctrlKey || e.altKey)) {
          // Re-dock promptly after keyboard shortcuts (e.g. right-panel toggle / maximize / sidebar).
          this.scheduleDockSync();
          if (this._keyDockTimer) window.clearTimeout(this._keyDockTimer);
          this._keyDockTimer = window.setTimeout(() => {
            this._keyDockTimer = null;
            this.scheduleDockSync();
          }, 120);
        }
      };
      window.addEventListener("keydown", this._onKeydown);

      this._syncTheme = () => {
        this.root.setAttribute("data-theme", detectTheme());
      };
      this._mql = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;
      if (this._mql) {
        this._mql.addEventListener("change", this._syncTheme);
      }
      this._themeObserver = new MutationObserver(this._syncTheme);
      this._themeObserver.observe(document.documentElement, {
        attributes: true,
        attributeFilter: ["class", "data-theme", "style"],
      });

      // Re-dock cleanly on viewport/header resizes, route changes, or panel toggles.
      this._onResize = () => this.scheduleDockSync();
      window.addEventListener("resize", this._onResize);
      window.addEventListener("popstate", this._onResize);
      window.addEventListener("hashchange", this._onResize);

      this._clickDockTimer = null;
      this._onWindowClick = (e) => {
        if (this.host.contains(e.target)) return;
        if (this._clickDockTimer) window.clearTimeout(this._clickDockTimer);
        this._clickDockTimer = window.setTimeout(() => {
          this._clickDockTimer = null;
          this.scheduleDockSync();
        }, 120);
      };
      window.addEventListener("click", this._onWindowClick, true);

      this._dockHeader = null;
      this._dockControls = null;
      if (typeof ResizeObserver !== "undefined") {
        this._headerResizeObserver = new ResizeObserver(() => this.scheduleDockSync());
        this._headerResizeObserver.observe(document.documentElement);
      }
      // Lightweight fallback re-check if React mounts/unmounts a new route <header> or titlebar controls.
      this._dockCheckTimer = window.setInterval(() => {
        if (
          !this._dockHeader ||
          !this._dockHeader.isConnected ||
          (this._dockControls && !this._dockControls.isConnected)
        ) {
          this.scheduleDockSync();
        }
      }, 1000);

      // Keep host mounted if T3's React ever re-renders document.body.
      this._reattachTimer = null;
      this._bodyObserver = new MutationObserver(() => {
        if (this._reattachTimer) return;
        this._reattachTimer = window.setTimeout(() => {
          this._reattachTimer = null;
          if (document.body && !document.body.contains(this.host)) {
            document.body.appendChild(this.host);
          }
          this.scheduleDockSync();
        }, 120);
      });
      if (document.body) {
        this._bodyObserver.observe(document.body, { childList: true });
      }

      this._onPageHide = () => this.destroy();
      window.addEventListener("pagehide", this._onPageHide, { once: true });
    }

    destroy() {
      if (this.pollTimer) {
        window.clearInterval(this.pollTimer);
        this.pollTimer = null;
      }
      if (this._dockCheckTimer) {
        window.clearInterval(this._dockCheckTimer);
        this._dockCheckTimer = null;
      }
      if (this._dockRaf) {
        window.cancelAnimationFrame(this._dockRaf);
        this._dockRaf = null;
      }
      if (this._clickDockTimer) {
        window.clearTimeout(this._clickDockTimer);
        this._clickDockTimer = null;
      }
      if (this._keyDockTimer) {
        window.clearTimeout(this._keyDockTimer);
        this._keyDockTimer = null;
      }
      if (this._reattachTimer) {
        window.clearTimeout(this._reattachTimer);
        this._reattachTimer = null;
      }
      if (this._onKeydown) window.removeEventListener("keydown", this._onKeydown);
      if (this._onResize) {
        window.removeEventListener("resize", this._onResize);
        window.removeEventListener("popstate", this._onResize);
        window.removeEventListener("hashchange", this._onResize);
      }
      if (this._onWindowClick) window.removeEventListener("click", this._onWindowClick, true);
      if (this._headerResizeObserver) this._headerResizeObserver.disconnect();
      if (this._mql && this._syncTheme) this._mql.removeEventListener("change", this._syncTheme);
      if (this._themeObserver) this._themeObserver.disconnect();
      if (this._bodyObserver) this._bodyObserver.disconnect();
    }

    setBanner(kind, text) {
      this.state.banner = text ? { kind, text } : null;
      this.renderBanner();
    }

    renderBanner() {
      this.bannerSlot.textContent = "";
      const b = this.state.banner;
      if (!b) return;
      this.bannerSlot.appendChild(
        el(
          "div",
          { class: `mx-banner ${b.kind}`, role: "status" },
          el("span", null, b.text),
          el(
            "button",
            {
              type: "button",
              class: "mx-btn icon",
              style: { height: "20px", width: "20px", fontSize: "12px" },
              "aria-label": "Dismiss",
              onClick: () => this.setBanner(null, null),
            },
            "×",
          ),
        ),
      );
    }

    getAgents() {
      const list = this.state.status && Array.isArray(this.state.status.agents) ? this.state.status.agents : null;
      return list && list.length ? list : DEFAULT_AGENTS;
    }

    getDiscoveredProjects() {
      const set = new Set();
      const skills = (this.state.items.skills && this.state.items.skills.skills) || [];
      for (const s of skills) {
        if (s.scope && s.scope !== "private" && s.scope !== "public" && s.scope !== "global") {
          set.add(s.scope);
        }
        if (s.placement && Array.isArray(s.placement.only_projects)) {
          for (const p of s.placement.only_projects) {
            if (p) set.add(p);
          }
        }
      }
      const instructions = (this.state.items.instructions && this.state.items.instructions.instructions) || [];
      for (const i of instructions) {
        if (i.scope && i.scope !== "global") set.add(i.scope);
      }
      const hooks = (this.state.items.hooks && this.state.items.hooks.hooks) || [];
      for (const h of hooks) {
        if (h.scope && h.scope !== "global") set.add(h.scope);
      }
      const v = this.state.view;
      if (v && Array.isArray(v.selectedProjects)) {
        for (const p of v.selectedProjects) {
          if (p) set.add(p);
        }
      }
      return Array.from(set).sort((a, b) => a.localeCompare(b));
    }

    visibleTabs() {
      const list = [...TABS];
      if (this.state.features.subagents) {
        list.push(OPTIONAL_TABS[0]);
      }
      if (this.state.features.artifacts) {
        list.push(OPTIONAL_TABS[1]);
      }
      return list;
    }

    renderTabs() {
      if (!this.tabsBar) return;
      const tabs = this.visibleTabs();
      if (!tabs.some((t) => t.id === this.state.tab)) {
        this.state.tab = "skills";
      }
      this.tabsBar.textContent = "";
      this.tabsBar.setAttribute("data-many", tabs.length > 5 ? "true" : "false");
      this.tabButtons = {};
      for (const t of tabs) {
        const btn = el(
          "button",
          {
            type: "button",
            class: "mx-tab",
            role: "tab",
            "data-tab": t.id,
            "aria-selected": t.id === this.state.tab ? "true" : "false",
            onClick: () => this.selectTab(t.id),
            onMouseenter: () => this.prefetchTab(t.id),
            onFocus: () => this.prefetchTab(t.id),
          },
          el("span", {
            class: "mx-tab-lamp",
            style: { background: t.color, color: t.color },
          }),
          el("span", null, t.label),
        );
        this.tabButtons[t.id] = btn;
        this.tabsBar.appendChild(btn);
      }
    }

    setTabCache(tabId, data) {
      this.state.items[tabId] = data;
      this.tabFetchedAt[tabId] = Date.now();
      this.tabSerialized[tabId] = safeSerialize(data);
      this.state.tabErrors[tabId] = null;
    }

    commitTabPatch(tabId) {
      this.tabVersions[tabId] = (this.tabVersions[tabId] || 0) + 1;
      if (this.state.items[tabId] !== null) {
        this.tabSerialized[tabId] = safeSerialize(this.state.items[tabId]);
      }
    }

    getDetailVersion(cacheKey) {
      return this.detailVersions.get(cacheKey) || 0;
    }

    bumpDetailVersion(cacheKey) {
      const next = ++this._detailVersionSeq;
      this.detailVersions.set(cacheKey, next);
      return next;
    }

    setDetailCache(cacheKey, data) {
      this.bumpDetailVersion(cacheKey);
      this.detailCache.set(cacheKey, data);
    }

    prefetchTab(tabId) {
      if (!this.state.open || !this.state.status || !this.state.status.hub_reachable) return;
      if (this.state.items[tabId] !== null) return;
      if (this.inFlightTabs.has(tabId)) return;
      if (this.state.tabErrors[tabId]) return;
      this.loadTab(tabId, { background: true, silent: true });
    }

    async syncFeatureFlags() {
      const st = this.state.status || {};
      let changed = false;

      if (typeof st.artifacts_enabled === "boolean") {
        if (this.state.features.artifacts !== st.artifacts_enabled) {
          this.state.features.artifacts = st.artifacts_enabled;
          changed = true;
        }
        this.state.features.probedArtifacts = true;
      } else if (st.hub_reachable && this.state.open && !this.state.features.probedArtifacts) {
        this.state.features.probedArtifacts = true;
        api("/artifacts")
          .then((res) => {
            const on = Boolean(res && res.enabled);
            if (on) this.setTabCache("artifacts", res);
            if (this.state.features.artifacts !== on) {
              this.state.features.artifacts = on;
              this.renderTabs();
            }
          })
          .catch(() => {});
      }

      if (typeof st.subagents_enabled === "boolean") {
        if (this.state.features.subagents !== st.subagents_enabled) {
          this.state.features.subagents = st.subagents_enabled;
          changed = true;
        }
        this.state.features.probedSubagents = true;
      } else if (st.hub_reachable && this.state.open && !this.state.features.probedSubagents) {
        this.state.features.probedSubagents = true;
        api("/subagents")
          .then((res) => {
            const on = Boolean(res && res.enabled);
            if (on) this.setTabCache("subagents", res);
            if (this.state.features.subagents !== on) {
              this.state.features.subagents = on;
              this.renderTabs();
            }
          })
          .catch(() => {});
      }

      if (changed) {
        this.renderTabs();
      }
    }

    contextualHubPath() {
      if (this.state.view && this.state.view.kind === "review") return "/";
      switch (this.state.tab) {
        case "skills":
          return "/skills";
        case "instructions":
          return "/instructions";
        case "memory":
          return "/memory";
        case "hooks":
          return "/hooks";
        case "mcp":
          return "/mcp";
        case "subagents":
          return "/subagents";
        case "artifacts":
          return "/artifacts";
        default:
          return "/";
      }
    }

    async openHub(path = "", opts = {}) {
      const cleanPath = typeof path === "string" && path.startsWith("/") ? path : "";
      const preferBrowserIfCold = Boolean(opts && opts.preferBrowserIfCold);
      try {
        const res = await api("/open-hub", {
          method: "POST",
          body: JSON.stringify({
            path: cleanPath,
            ...(preferBrowserIfCold ? { prefer_browser_if_cold: true } : {}),
          }),
        });
        if (res && res.opened === "web" && res.url) {
          const safe = safeHttpUrl(res.url);
          if (safe) window.open(safe, "_blank", "noopener,noreferrer");
        } else if (res && res.opened === "desktop") {
          this.setBanner(
            "ok",
            res.method === "focus" ? "Focused Mixtape Desktop." : "Launched Mixtape Desktop.",
          );
        }
      } catch (err) {
        const fallbackBase = safeHttpUrl(this.state.status && this.state.status.hub_url);
        if (fallbackBase) {
          const target = safeHttpUrl(`${fallbackBase.replace(/\/$/, "")}${cleanPath}`);
          if (target) {
            window.open(target, "_blank", "noopener,noreferrer");
            return;
          }
        }
        this.setBanner("error", (err && err.message) || "Couldn't open Mixtape hub.");
      }
    }

    attentionCount() {
      const st = this.state.status || {};
      const problemsCount = Array.isArray(st.problems) ? st.problems.length : 0;
      const reviewItemsCount =
        this.state.review && Array.isArray(this.state.review.items)
          ? this.state.review.items.length
          : null;
      if (reviewItemsCount !== null) return reviewItemsCount;
      return Math.max(Number(st.review_count || 0), problemsCount);
    }

    renderAttentionBar() {
      this.attentionSlot.textContent = "";
      const count = this.attentionCount();
      if (count <= 0) return;

      const st = this.state.status || {};
      const firstTitle =
        (this.state.review &&
          Array.isArray(this.state.review.items) &&
          this.state.review.items[0] &&
          this.state.review.items[0].title) ||
        (Array.isArray(st.problems) && st.problems[0]) ||
        (count === 1 ? "1 item needs review" : `${count} items need review`);

      const viewingReview = this.state.view && this.state.view.kind === "review";
      this.attentionSlot.appendChild(
        el(
          "button",
          {
            type: "button",
            class: "mx-attention-bar",
            "aria-expanded": viewingReview ? "true" : "false",
            onClick: () => {
              if (viewingReview) {
                this.state.view = { kind: "list" };
                this.renderBody();
                this.renderAttentionBar();
              } else {
                this.openReviewPanel();
              }
            },
          },
          el(
            "span",
            { class: "mx-attention-left" },
            el("span", { class: "mx-attention-count" }, String(count)),
            el("span", { class: "mx-attention-text" }, `Attention: ${firstTitle}`),
          ),
          el("span", { class: "mx-attention-cta" }, viewingReview ? "Hide" : "Review →"),
        ),
      );
    }

    updateStatusUi() {
      const st = this.state.status;
      const attention = this.attentionCount();
      const stateKey =
        this.state.syncing || st.state === "syncing"
          ? "syncing"
          : !st.hub_reachable
            ? "offline"
            : attention > 0 || st.state === "needs_attention"
              ? "needs_attention"
              : "synced";
      const pillLabel = statusLabel(stateKey);
      const drawerLabel = statusLabel(stateKey);

      this.pill.setAttribute("data-state", stateKey);
      this.pillLed.setAttribute("data-state", stateKey);
      this.pillText.textContent = pillLabel;
      if (attention > 0) {
        this.pillBadge.textContent = String(attention);
        this.pillBadge.classList.remove("mx-hidden");
      } else {
        this.pillBadge.classList.add("mx-hidden");
      }

      this.drawerLed.setAttribute("data-state", stateKey);
      this.drawerStatusText.textContent = drawerLabel;
      this.statusChipBtn.setAttribute("data-attention", attention > 0 ? "true" : "false");
      const tooltipParts = [];
      if (st.release) tooltipParts.push(`Update #${st.release}`);
      if (st.machine) tooltipParts.push(st.machine);
      if (attention > 0) {
        tooltipParts.push(
          attention === 1 ? "1 notice — click to review" : `${attention} notices — click to review`,
        );
      } else {
        tooltipParts.push("Click for Review & Notices");
      }
      this.statusChipBtn.title = tooltipParts.join(" · ");

      const safeHub = safeHttpUrl(st.hub_url);
      if (safeHub) {
        this.hubBtn.classList.remove("mx-hidden");
      } else {
        this.hubBtn.classList.add("mx-hidden");
      }
      this.syncBtn.disabled = this.state.syncing;
      this.syncBtn.textContent = this.state.syncing ? "Syncing…" : "Sync";
      this.syncFeatureFlags();
      this.renderAttentionBar();
    }

    async refreshStatus() {
      const prevError = this.state.lastError;
      try {
        const data = await api("/status");
        this.state.status = data;
        this.state.lastError = null;
        if (prevError && this.state.banner && this.state.banner.text === prevError) {
          this.setBanner(null, null);
        }
      } catch (err) {
        const msg = (err && err.message) || "Couldn't reach Mixtape overlay API.";
        this.state.lastError = msg;
        this.state.status = { ...this.state.status, state: "offline", hub_reachable: false };
        if (this.state.open && !this.state.banner) {
          this.setBanner("error", msg);
        }
      }
      this.updateStatusUi();
    }

    async openReviewPanel() {
      this.setSettingsOpen(false);
      this._detailReqSeq++;
      this.state.detailLoading = false;
      this.state.view = { kind: "review" };
      this.renderBody();
      this.renderAttentionBar();
      await this.loadReview({ background: Boolean(this.state.review) });
    }

    async loadReview(opts = {}) {
      const background = Boolean(opts && opts.background);
      this.state.reviewLoading = true;
      if (!background) this.renderBody();
      try {
        const data = await api("/review");
        this.state.review = data;
        if (typeof data.count === "number") {
          this.state.status = {
            ...this.state.status,
            review_count: data.count,
          };
        }
      } catch (err) {
        if (!background || !this.state.review) {
          this.setBanner("error", (err && err.message) || "Couldn't load review items.");
        }
      } finally {
        this.state.reviewLoading = false;
        this.updateStatusUi();
        if (this.state.view.kind === "review") this.renderBody();
      }
    }

    async bringInReview(ids, all = false) {
      if (this.state.reviewBusyId) return;
      this.state.reviewBusyId = all ? "__all__" : ids[0] || "__one__";
      this.setBanner(null, null);
      this.renderBody();
      try {
        const payload = all ? { all: true } : { ids };
        const res = await api("/review/bring-in", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        const broughtList = Array.isArray(res && res.brought_in)
          ? res.brought_in
          : Array.isArray(res && res.brought)
            ? res.brought
            : [];
        const brought = broughtList.length;
        const left = Array.isArray(res && res.left) ? res.left : [];
        if (left.length > 0 && brought === 0) {
          const reason = (left[0] && left[0].why) || "Left for the owner on the hub.";
          this.setBanner("warn", reason);
        } else if (left.length > 0) {
          this.setBanner(
            "warn",
            `Brought in ${brought}; ${left.length} left for the owner on the hub.`,
          );
        } else {
          this.setBanner("ok", brought > 1 ? `Brought in ${brought} items · Syncing.` : "Brought in · Syncing to machines.");
        }

        // Optimistically remove brought-in items from the visible review list immediately.
        if (this.state.review && Array.isArray(this.state.review.items)) {
          const broughtSet = new Set(broughtList.map((id) => String(id)));
          const leftIds = new Set(left.map((item) => String((item && item.id) || "")));
          this.state.review.items = this.state.review.items.filter((it) => {
            if (!it || !it.id) return true;
            if (broughtSet.has(it.id)) return false;
            if (all && it.fix === "bring_in" && !leftIds.has(it.id)) return false;
            return true;
          });
          this.state.review.count = this.state.review.items.length;
        }

        // Never wipe cached tab lists to null; mark stale and silently revalidate cached/active tabs.
        const affectedTabs = ["skills", "memory", "hooks", "mcp", "subagents"];
        for (const t of affectedTabs) {
          this.tabFetchedAt[t] = 0;
          this.tabVersions[t] = (this.tabVersions[t] || 0) + 1;
          if (this.state.items[t] !== null || this.state.tab === t) {
            this.loadTab(t, { background: true, force: true });
          }
        }
        await this.loadReview({ background: true });
        this.refreshStatus();
      } catch (err) {
        this.setBanner("error", (err && err.message) || "Bring in failed.");
      } finally {
        this.state.reviewBusyId = null;
        this.renderBody();
      }
    }

    renderReviewView() {
      const review = this.state.review;
      const items = (review && Array.isArray(review.items) ? review.items : []);
      const canBringIn = items.filter((it) => it.fix === "bring_in" && it.id).length;
      const hubUrl = (review && review.hub_url) || (this.state.status && this.state.status.hub_url) || "";

      const backBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          onClick: () => {
            this._detailReqSeq++;
            this.state.detailLoading = false;
            this.state.view = { kind: "list" };
            this.renderBody();
            this.renderAttentionBar();
          },
        },
        "← Back",
      );
      const refreshBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          disabled: this.state.reviewLoading,
          onClick: () => this.loadReview(),
        },
        this.state.reviewLoading ? "Checking…" : "Refresh",
      );
      const bringAllBtn =
        canBringIn > 0
          ? el(
              "button",
              {
                type: "button",
                class: "mx-btn primary",
                disabled: Boolean(this.state.reviewBusyId),
                onClick: () => this.bringInReview([], true),
              },
              this.state.reviewBusyId === "__all__"
                ? "Bringing in…"
                : `Bring in all (${canBringIn})`,
            )
          : null;

      this.body.appendChild(
        el(
          "div",
          { class: "mx-detail-head" },
          el(
            "div",
            { class: "mx-detail-bar" },
            backBtn,
            el("div", { class: "mx-header-actions" }, refreshBtn, bringAllBtn),
          ),
          el(
            "div",
            { class: "mx-detail-bar" },
            el("h2", { class: "mx-detail-title" }, "Review & Notices"),
            el("span", { class: items.length > 0 ? "mx-chip warn" : "mx-chip ok" }, String(items.length)),
          ),
        ),
      );

      if (review && review.hub_reachable === false && review.hub_error) {
        this.body.appendChild(
          el("div", { class: "mx-readonly-note" }, el("span", null, `Hub offline: ${review.hub_error}`)),
        );
      }

      if (this.state.reviewLoading && !review) {
        this.body.appendChild(el("div", { class: "mx-empty" }, "Checking hub & local notices…"));
        return;
      }

      if (!items.length) {
        this.body.appendChild(
          el("div", { class: "mx-empty" }, "All clear — no pending review items or local machine notices."),
        );
        return;
      }

      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          items.map((item) => {
            const canBring = item.fix === "bring_in" && typeof item.id === "string" && item.id;
            const busy = Boolean(this.state.reviewBusyId);
            const busyThis = this.state.reviewBusyId === item.id;
            const hubPath = reviewItemHubPath(item, hubUrl);
            const guidance = cleanReviewHow(item.how);

            const actionBtns = [];
            if (canBring) {
              actionBtns.push(
                el(
                  "button",
                  {
                    type: "button",
                    class: "mx-btn primary",
                    disabled: busy,
                    onClick: () => this.bringInReview([item.id], false),
                  },
                  busyThis ? "Bringing in…" : "Bring in",
                ),
              );
            } else if (safeHttpUrl(hubUrl)) {
              const pathCritical = hubPath.includes("?") || hubPath.startsWith("/mcp/bring-in/");
              actionBtns.push(
                el(
                  "button",
                  {
                    type: "button",
                    class: "mx-btn",
                    onClick: () => this.openHub(hubPath, { preferBrowserIfCold: pathCritical }),
                  },
                  "Open in Hub ↗",
                ),
              );
            }

            return el(
              "div",
              { class: "mx-review-card", "data-fix": item.fix || "on_machine" },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, item.title || "Notice"),
                el("span", { class: canBring ? "mx-chip ok" : "mx-chip warn" }, reviewKindLabel(item.kind)),
              ),
              item.machine
                ? el("div", { class: "mx-meta-row" }, el("span", { class: "mx-chip" }, item.machine))
                : null,
              guidance ? el("div", { class: "mx-review-how" }, guidance) : null,
              actionBtns.length ? el("div", { class: "mx-review-actions" }, actionBtns) : null,
            );
          }),
        ),
      );
    }

    async triggerSync() {
      if (this.state.syncing) return;
      this.state.syncing = true;
      this.updateStatusUi();
      this.setBanner(null, null);
      try {
        const res = await api("/sync", { method: "POST" });
        if (res && res.status) this.state.status = res.status;
        for (const tabId of Object.keys(this.tabFetchedAt)) {
          this.tabFetchedAt[tabId] = 0;
          this.tabVersions[tabId] = (this.tabVersions[tabId] || 0) + 1;
        }
        this.setBanner("ok", "Sync triggered.");
        if (this.state.view.kind === "review") {
          await this.loadReview({ background: Boolean(this.state.review) });
        } else {
          await this.loadTab(this.state.tab, {
            background: this.state.items[this.state.tab] !== null,
            force: true,
          });
        }
        if (res && (res.mode === "run" || (res.status && res.status.state === "syncing"))) {
          window.setTimeout(() => this.refreshStatus(), 1200);
          window.setTimeout(() => this.refreshStatus(), 3500);
        }
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.syncing = false;
        this.updateStatusUi();
      }
    }

    setOpen(open) {
      this.state.open = open;
      this.setSettingsOpen(false);
      this.root.setAttribute("data-open", open ? "true" : "false");
      this.pill.setAttribute("aria-expanded", open ? "true" : "false");
      this.pill.setAttribute("aria-hidden", open ? "true" : "false");
      this.pill.tabIndex = open ? -1 : 0;
      this.pill.classList.toggle("mx-hidden", open);
      if (open) {
        this.root.setAttribute("data-theme", detectTheme());
        this.backdrop.classList.remove("mx-hidden");
        this.drawer.classList.remove("mx-hidden");
        requestAnimationFrame(() => {
          this.backdrop.classList.add("open");
          this.drawer.classList.add("open");
        });
        if (this.state.lastError && !this.state.banner) {
          this.setBanner("error", this.state.lastError);
        }
        this.state.tabErrors[this.state.tab] = null;
        this.refreshStatus();
        if (this.state.view.kind === "review") {
          this.renderBody();
          this.loadReview({ background: Boolean(this.state.review) });
        } else if (this.state.view.kind === "list") {
          if (this.state.items[this.state.tab] !== null) {
            this.renderBody();
            this.loadTab(this.state.tab, { background: true });
          } else {
            this.loadTab(this.state.tab, { background: false });
          }
        } else {
          this.renderBody();
          if (this.state.items[this.state.tab] === null) {
            this.loadTab(this.state.tab, { background: true, silent: true });
          }
        }
      } else {
        this.scheduleDockSync();
        this.backdrop.classList.remove("open");
        this.drawer.classList.remove("open");
        window.setTimeout(() => {
          if (!this.state.open) {
            this.backdrop.classList.add("mx-hidden");
            this.drawer.classList.add("mx-hidden");
          }
        }, 200);
      }
    }

    selectTab(tabId) {
      this.setSettingsOpen(false);
      this._detailReqSeq++;
      this.state.detailLoading = false;
      this.state.tab = tabId;
      this.state.view = { kind: "list" };
      this.state.search = "";
      this.searchInput.value = "";
      this.setBanner(null, null);
      this.state.tabErrors[tabId] = null;
      for (const [id, btn] of Object.entries(this.tabButtons)) {
        btn.setAttribute("aria-selected", id === tabId ? "true" : "false");
      }
      this.updateToolbar();
      this.renderAttentionBar();
      if (this.state.items[tabId] !== null) {
        this.renderBody();
        this.loadTab(tabId, { background: true });
      } else {
        this.loadTab(tabId, { background: false });
      }
    }

    updateToolbar() {
      const showToolbar = this.state.view.kind === "list";
      this.toolbar.classList.toggle("mx-hidden", !showToolbar);
      const canCreate =
        this.state.tab === "skills" ||
        this.state.tab === "memory" ||
        this.state.tab === "subagents";
      this.newBtn.classList.toggle("mx-hidden", !canCreate);
      if (this.state.tab === "skills") this.newBtn.textContent = "+ Add skill";
      else if (this.state.tab === "subagents") this.newBtn.textContent = "+ New subagent";
      else this.newBtn.textContent = "+ New note";
    }

    async loadTab(tabId, opts = {}) {
      const options = typeof opts === "boolean" ? { force: opts, background: false } : (opts || {});
      const force = Boolean(options.force);
      const hasCached = this.state.items[tabId] !== null;
      const background = options.background !== undefined ? Boolean(options.background) : hasCached;
      const silent = Boolean(options.silent);
      const skipRender = Boolean(options.skipRender);
      const age = Date.now() - (this.tabFetchedAt[tabId] || 0);
      const isFresh = hasCached && age < TAB_STALE_MS;

      if (tabId === "skills" && this.pendingSkillMutations > 0 && !force && hasCached) {
        return this.state.items.skills;
      }

      if (!force && hasCached) {
        if (
          !background &&
          !silent &&
          !skipRender &&
          this.state.open &&
          this.state.view.kind === "list" &&
          this.state.tab === tabId
        ) {
          this.renderBody();
        }
        if (isFresh) {
          return this.state.items[tabId];
        }
      }

      const startVersion = this.tabVersions[tabId] || 0;
      const existing = this.inFlightTabs.get(tabId);
      if (existing) {
        const staleForForce = force && existing.version < startVersion;
        if (!staleForForce) {
          if (!silent && existing.silent) {
            existing.silent = false;
          }
          if (
            !hasCached &&
            !background &&
            !silent &&
            !skipRender &&
            this.state.open &&
            this.state.view.kind === "list" &&
            this.state.tab === tabId
          ) {
            this.renderBody();
          }
          return existing.promise;
        }
      }

      this.state.tabErrors[tabId] = null;

      const entry = {
        promise: null,
        version: startVersion,
        silent,
      };
      const clearEntry = () => {
        if (this.inFlightTabs.get(tabId) === entry) {
          this.inFlightTabs.delete(tabId);
        }
      };

      const promise = (async () => {
        try {
          const data = await api(`/${tabId}`);
          clearEntry();
          if (
            (this.tabVersions[tabId] || 0) !== startVersion ||
            (tabId === "skills" && this.pendingSkillMutations > 0)
          ) {
            return this.state.items[tabId];
          }
          const serialized = safeSerialize(data);
          const changed =
            this.state.items[tabId] === null || serialized !== this.tabSerialized[tabId];
          this.state.items[tabId] = data;
          this.tabFetchedAt[tabId] = Date.now();
          this.tabSerialized[tabId] = serialized;
          this.state.tabErrors[tabId] = null;

          if (
            tabId === "skills" &&
            this.pendingSkillMutations === 0 &&
            this.state.view.kind === "detail" &&
            this.state.view.resource === "skill"
          ) {
            const v = this.state.view;
            const summary = this.findSkillSummary(v.scope, v.name);
            if (summary) {
              const placement = summary.placement || { agents_off: [], only_projects: null };
              const nextOff = Array.isArray(placement.agents_off)
                ? [...placement.agents_off]
                : [];
              const nextOnly = Array.isArray(placement.only_projects)
                ? [...placement.only_projects]
                : null;
              const offChanged = safeSerialize(nextOff) !== safeSerialize(v.agentsOff || []);
              const onlyChanged = safeSerialize(nextOnly) !== safeSerialize(v.onlyProjects || null);
              if (offChanged || onlyChanged) {
                v.agentsOff = nextOff;
                v.onlyProjects = nextOnly;
                if (onlyChanged) {
                  v.selectedProjects = nextOnly ? [...nextOnly] : [];
                  v.scopeMode = nextOnly && nextOnly.length > 0 ? "projects" : "all";
                  v.badge = skillScopeLabel({ scope: v.scope, placement });
                }
                if (this.state.open && !v.editing) {
                  this.renderBody();
                }
              }
            }
          }

          if (
            changed &&
            this.state.open &&
            this.state.view.kind === "list" &&
            this.state.tab === tabId
          ) {
            this.renderBody();
          }
          return data;
        } catch (err) {
          clearEntry();
          if ((this.tabVersions[tabId] || 0) !== startVersion) return null;
          if (this.state.items[tabId] === null && !entry.silent) {
            const msg = (err && err.message) || `Couldn't load ${tabId}.`;
            this.state.tabErrors[tabId] = msg;
            if (this.state.open && this.state.tab === tabId) {
              this.setBanner("error", msg);
            }
            if (this.state.open && this.state.view.kind === "list" && this.state.tab === tabId) {
              this.renderBody();
            }
          }
          return null;
        } finally {
          clearEntry();
        }
      })();

      entry.promise = promise;
      this.inFlightTabs.set(tabId, entry);
      if (
        !hasCached &&
        !background &&
        !silent &&
        !skipRender &&
        this.state.open &&
        this.state.view.kind === "list" &&
        this.state.tab === tabId
      ) {
        this.renderBody();
      }
      return promise;
    }

    ensureTabLoaded(tabId) {
      if (this.state.items[tabId] !== null) return true;
      const errMsg = this.state.tabErrors[tabId];
      if (errMsg && !this.inFlightTabs.has(tabId)) {
        this.body.appendChild(
          el(
            "div",
            { class: "mx-empty" },
            el("div", { style: { marginBottom: "8px" } }, errMsg),
            el(
              "button",
              {
                type: "button",
                class: "mx-btn",
                onClick: () => {
                  this.state.tabErrors[tabId] = null;
                  this.loadTab(tabId, { background: false, force: true });
                },
              },
              "Retry",
            ),
          ),
        );
        return false;
      }
      this.loadTab(tabId, { background: false, skipRender: true });
      this.body.appendChild(el("div", { class: "mx-empty" }, "Loading…"));
      return false;
    }

    activeTabColor() {
      const all = [...TABS, ...OPTIONAL_TABS];
      const t = all.find((x) => x.id === this.state.tab);
      return t ? t.color : "#3EC6E0";
    }

    renderBody() {
      const v = this.state.view || { kind: "list" };
      const renderKey = `${v.kind}:${this.state.tab}:${v.scope || ""}:${v.name || v.slug || v.file || ""}`;
      const preserveScroll = renderKey === this._lastRenderKey;
      const prevScroll = preserveScroll ? this.body.scrollTop : 0;
      this._lastRenderKey = renderKey;

      this.updateToolbar();
      this.body.textContent = "";
      this.body.style.setProperty("--tab-color", this.activeTabColor());

      if (this.state.detailLoading && v.kind === "list") {
        this.body.appendChild(el("div", { class: "mx-empty" }, "Loading…"));
        return;
      }

      if (v.kind === "review") {
        this.renderReviewView();
        if (preserveScroll) this.body.scrollTop = prevScroll;
        return;
      }
      if (v.kind === "detail") {
        this.renderDetail();
        if (preserveScroll) this.body.scrollTop = prevScroll;
        return;
      }
      if (v.kind === "new") {
        this.renderNewForm();
        if (preserveScroll) this.body.scrollTop = prevScroll;
        return;
      }

      switch (this.state.tab) {
        case "skills":
          this.renderSkillsList();
          break;
        case "instructions":
          this.renderInstructionsList();
          break;
        case "memory":
          this.renderMemoryList();
          break;
        case "hooks":
          this.renderHooksList();
          break;
        case "mcp":
          this.renderMcpList();
          break;
        case "subagents":
          this.renderSubagentsList();
          break;
        case "artifacts":
          this.renderArtifactsList();
          break;
      }
      if (preserveScroll) {
        this.body.scrollTop = prevScroll;
      }
    }

    matchesSearch(...fields) {
      const q = this.state.search.trim().toLowerCase();
      if (!q) return true;
      return fields.some((f) => String(f || "").toLowerCase().includes(q));
    }

    findSkillSummary(scope, name) {
      const list = (this.state.items.skills && this.state.items.skills.skills) || [];
      return list.find((s) => (s.scope || "private") === scope && s.name === name) || null;
    }

    enqueueSkillMutation(key, fn) {
      const prev = this.skillMutationChains.get(key) || Promise.resolve();
      const next = prev.catch(() => {}).then(fn);
      this.skillMutationChains.set(key, next);
      next.finally(() => {
        if (this.skillMutationChains.get(key) === next) {
          this.skillMutationChains.delete(key);
        }
      });
      return next;
    }

    isSkillMasterBusy(key) {
      return this.state.busySkills.has(key) || this.state.busyControls.has(`agent:${key}:all`);
    }

    hasAnyAgentBusyForSkill(key) {
      const prefix = `agent:${key}:`;
      for (const c of this.state.busyControls) {
        if (c.startsWith(prefix) && c !== `${prefix}all`) return true;
      }
      return false;
    }

    shouldRenderSkillView(scope, name) {
      if (!this.state.open) return false;
      const v = this.state.view;
      if (v.kind === "list" && this.state.tab === "skills") return true;
      return (
        v.kind === "detail" &&
        v.resource === "skill" &&
        v.scope === scope &&
        v.name === name
      );
    }

    finishSkillMutation(succeeded) {
      if (succeeded) this._skillMutationAnySucceeded = true;
      this.pendingSkillMutations = Math.max(0, this.pendingSkillMutations - 1);
      if (this.pendingSkillMutations === 0 && this._skillMutationAnySucceeded) {
        this._skillMutationAnySucceeded = false;
        this.tabVersions.skills = (this.tabVersions.skills || 0) + 1;
        this.loadTab("skills", { background: true, force: true });
        this.refreshStatus();
      }
    }

    async toggleSkillMaster(skill, turnOn) {
      const scope = skill.scope || "private";
      const key = `${scope}:${skill.name}`;
      if (this.isSkillMasterBusy(key) || this.hasAnyAgentBusyForSkill(key)) return;
      this.state.busySkills.add(key);

      const target = this.findSkillSummary(scope, skill.name) || skill;
      const prevOff =
        target.placement && Array.isArray(target.placement.agents_off)
          ? [...target.placement.agents_off]
          : [];
      const allIds = this.getAgents().map((a) => a.id);
      const nextOff = turnOn ? [] : allIds;

      if (!target.placement) target.placement = { agents_off: [], only_projects: null };
      target.placement.agents_off = [...nextOff];
      if (
        this.state.view.kind === "detail" &&
        this.state.view.resource === "skill" &&
        this.state.view.scope === scope &&
        this.state.view.name === skill.name
      ) {
        this.state.view.agentsOff = [...nextOff];
      }
      this.commitTabPatch("skills");
      this.pendingSkillMutations++;
      this.setBanner(null, null);
      this.renderBody();

      return this.enqueueSkillMutation(key, async () => {
        let ok = false;
        try {
          await api(
            `/skills/${encodeURIComponent(scope)}/${encodeURIComponent(skill.name)}/agents`,
            {
              method: "POST",
              body: JSON.stringify({ on: Boolean(turnOn) }),
            },
          );
          ok = true;
          this.setBanner(
            "ok",
            turnOn
              ? `Enabled "${skill.name}" for all agents · Syncing.`
              : `Disabled "${skill.name}" for all agents · Syncing.`,
          );
        } catch (err) {
          const cur = this.findSkillSummary(scope, skill.name) || target;
          if (!cur.placement) cur.placement = { agents_off: [], only_projects: null };
          cur.placement.agents_off = [...prevOff];
          if (
            this.state.view.kind === "detail" &&
            this.state.view.resource === "skill" &&
            this.state.view.scope === scope &&
            this.state.view.name === skill.name
          ) {
            this.state.view.agentsOff = [...prevOff];
          }
          this.commitTabPatch("skills");
          this.setBanner("error", (err && err.message) || "Couldn't update skill.");
        } finally {
          this.state.busySkills.delete(key);
          if (this.shouldRenderSkillView(scope, skill.name)) {
            this.renderBody();
          }
          this.finishSkillMutation(ok);
        }
      });
    }

    renderSkillsList() {
      if (!this.ensureTabLoaded("skills")) return;
      const data = this.state.items.skills;
      const list = (data && data.skills) || [];
      const agents = this.getAgents();
      const filtered = list.filter((s) =>
        this.matchesSearch(
          s.name,
          s.scope,
          skillScopeLabel(s),
          s.description,
        ),
      );
      if (!filtered.length) {
        this.body.appendChild(
          el("div", { class: "mx-empty" }, list.length ? "No matching skills." : "No skills yet."),
        );
        return;
      }
      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((s) => {
            const scope = s.scope || "private";
            const rawOff =
              s.placement && Array.isArray(s.placement.agents_off) ? s.placement.agents_off : [];
            const agentsOff = Array.from(new Set(rawOff));
            const isAllOff = agents.length > 0 && agentsOff.length >= agents.length;
            const isPartialOff = !isAllOff && agentsOff.length > 0;
            const key = `${scope}:${s.name}`;
            const busy = this.isSkillMasterBusy(key) || this.hasAnyAgentBusyForSkill(key);

            const chips = [el("span", { class: "mx-chip" }, skillScopeLabel(s))];
            if (isAllOff) {
              chips.push(el("span", { class: "mx-chip muted" }, "Off"));
            } else if (isPartialOff) {
              chips.push(
                el(
                  "span",
                  { class: "mx-chip warn" },
                  agentsOff.length === 1 ? "Off for 1 agent" : `Off for ${agentsOff.length} agents`,
                ),
              );
            }

            const toggleSwitch = el(
              "button",
              {
                type: "button",
                role: "switch",
                class: "mx-switch",
                "aria-checked": isAllOff ? "false" : "true",
                "aria-label": isAllOff
                  ? `Enable skill ${s.name} for all agents`
                  : `Disable skill ${s.name} for all agents`,
                title: isAllOff ? "Enable for all agents" : "Disable for all agents",
                disabled: busy,
                onClick: (e) => {
                  e.stopPropagation();
                  this.toggleSkillMaster(s, isAllOff);
                },
              },
              el("span", { class: "mx-switch-thumb" }),
            );

            return el(
              "div",
              { class: isAllOff ? "mx-card mx-skill-row is-off" : "mx-card mx-skill-row" },
              el(
                "button",
                {
                  type: "button",
                  class: "mx-skill-main",
                  onClick: () => this.openSkill(scope, s.name),
                },
                el(
                  "div",
                  { class: "mx-card-top" },
                  el("span", { class: "mx-card-name" }, s.name),
                  el("div", { class: "mx-meta-row" }, chips),
                ),
                s.description ? el("div", { class: "mx-card-desc" }, s.description) : null,
              ),
              el("div", { class: "mx-skill-toggle-wrap" }, toggleSwitch),
            );
          }),
        ),
      );
    }

    renderInstructionsList() {
      if (!this.ensureTabLoaded("instructions")) return;
      const data = this.state.items.instructions;
      const list = (data && data.instructions) || [];
      const filtered = list.filter((i) => this.matchesSearch(i.scope, i.file, i.path));
      if (!filtered.length) {
        this.body.appendChild(
          el(
            "div",
            { class: "mx-empty" },
            list.length ? "No matching instructions." : "No instruction files found.",
          ),
        );
        return;
      }
      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((item) =>
            el(
              "button",
              {
                type: "button",
                class: "mx-card",
                onClick: () => this.openInstruction(item.scope || "global", item.file || "AGENTS.md"),
              },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, item.file || "AGENTS.md"),
                el("span", { class: "mx-chip" }, item.scope || "global"),
              ),
              item.bytes !== undefined
                ? el("div", { class: "mx-card-desc" }, `${item.bytes} bytes`)
                : null,
            ),
          ),
        ),
      );
    }

    renderMemoryList() {
      if (!this.ensureTabLoaded("memory")) return;
      const data = this.state.items.memory;
      const list = (data && data.memory) || [];
      const activeKind = this.state.memoryKind || "all";

      this.body.appendChild(
        el(
          "div",
          { class: "mx-filter-pills", role: "group", "aria-label": "Filter memory by kind" },
          MEMORY_KINDS.map((k) =>
            el(
              "button",
              {
                type: "button",
                class: "mx-filter-pill",
                "data-memory-kind": k.id,
                "aria-pressed": activeKind === k.id ? "true" : "false",
                onClick: () => {
                  this.state.memoryKind = k.id;
                  this.renderBody();
                },
              },
              k.label,
            ),
          ),
        ),
      );

      const filtered = list.filter((m) => {
        if (activeKind !== "all" && String(m.kind || "").toLowerCase() !== activeKind) {
          return false;
        }
        return this.matchesSearch(m.name, m.description, m.kind, m.host, m.file);
      });
      if (!filtered.length) {
        this.body.appendChild(
          el("div", { class: "mx-empty" }, list.length ? "No matching notes." : "No memory notes yet."),
        );
        return;
      }
      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((m) =>
            el(
              "button",
              {
                type: "button",
                class: "mx-card",
                onClick: () => this.openMemory(m.file || m.name),
              },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, m.name),
                el(
                  "div",
                  { class: "mx-meta-row" },
                  m.kind ? el("span", { class: "mx-chip" }, m.kind) : null,
                  m.host && m.host !== "all" ? el("span", { class: "mx-chip" }, m.host) : null,
                ),
              ),
              m.description ? el("div", { class: "mx-card-desc" }, m.description) : null,
            ),
          ),
        ),
      );
    }

    renderHooksList() {
      if (!this.ensureTabLoaded("hooks")) return;
      const data = this.state.items.hooks;
      const list = (data && data.hooks) || [];
      const hubUrl = safeHttpUrl(
        (data && data.hub_url) || (this.state.status.hub_url ? `${this.state.status.hub_url}/hooks` : ""),
      );
      this.body.appendChild(
        el(
          "div",
          { class: "mx-readonly-note" },
          el("span", null, "Hooks require passkey approval in the hub to edit."),
          hubUrl
            ? el(
                "button",
                { type: "button", class: "mx-btn", onClick: () => this.openHub("/hooks") },
                "Open in Hub ↗",
              )
            : null,
        ),
      );
      const filtered = list.filter((h) => this.matchesSearch(h.name, h.event, h.description, h.scope));
      if (!filtered.length) {
        this.body.appendChild(
          el("div", { class: "mx-empty" }, list.length ? "No matching hooks." : "No hooks configured."),
        );
        return;
      }
      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((h) =>
            el(
              "button",
              {
                type: "button",
                class: "mx-card",
                onClick: () => this.openHook(h.scope || "global", h.name, hubUrl),
              },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, h.name),
                el("span", { class: "mx-chip" }, h.event || "hook"),
              ),
              h.description ? el("div", { class: "mx-card-desc" }, h.description) : null,
              el(
                "div",
                { class: "mx-meta-row" },
                el("span", { class: "mx-chip" }, h.scope || "global"),
                h.matcher ? el("span", { class: "mx-chip" }, `matcher: ${h.matcher}`) : null,
              ),
            ),
          ),
        ),
      );
    }

    async openMcpSecretLink({ keyName, oauthServer }) {
      const busyKey = keyName ? `key:${keyName}` : `oauth:${oauthServer}`;
      if (this.state.secretLinkBusy) return;
      this.state.secretLinkBusy = busyKey;
      this.setBanner(null, null);
      this.renderBody();
      try {
        const payload = keyName
          ? { key_name: keyName, note: "Opened from T3 Code overlay" }
          : { oauth_server: oauthServer, note: "Opened from T3 Code overlay" };
        const res = await api("/mcp/secret-link", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        const connectUrl = safeHttpUrl(res && res.connect_url);
        const hubUrl = (this.state.status && this.state.status.hub_url) || "";
        const relPath = extractHubPath(connectUrl, hubUrl);
        if (relPath) {
          await this.openHub(relPath, { preferBrowserIfCold: true });
        } else if (connectUrl) {
          window.open(connectUrl, "_blank", "noopener,noreferrer");
        }
        this.setBanner(
          "ok",
          keyName
            ? `Opened 30-minute secret link for "${keyName}".`
            : `Opened 30-minute sign-in link for "${oauthServer}".`,
        );
      } catch (err) {
        this.setBanner("error", (err && err.message) || "Couldn't create connection link.");
      } finally {
        this.state.secretLinkBusy = null;
        this.renderBody();
      }
    }

    renderMcpList() {
      if (!this.ensureTabLoaded("mcp")) return;
      const data = this.state.items.mcp;
      const hubUrl = safeHttpUrl(
        (data && data.hub_url) || (this.state.status.hub_url ? `${this.state.status.hub_url}/mcp` : ""),
      );
      this.body.appendChild(
        el(
          "div",
          { class: "mx-readonly-note" },
          el("span", null, "MCP servers and secrets are managed with your passkey in the hub."),
          hubUrl
            ? el(
                "button",
                { type: "button", class: "mx-btn", onClick: () => this.openHub("/mcp") },
                "Open in Hub ↗",
              )
            : null,
        ),
      );
      const combined = [];
      if (data.builtin) combined.push(data.builtin);
      for (const s of data.gateway || []) combined.push(s);
      for (const s of data.local || []) combined.push(s);

      const filtered = combined.filter((s) => this.matchesSearch(s.name, s.kind, s.description));
      if (!filtered.length) {
        this.body.appendChild(el("div", { class: "mx-empty" }, "No matching MCP servers."));
        return;
      }
      const keystoreSet = new Set(Array.isArray(data.keystore_key_names) ? data.keystore_key_names : []);

      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((s) => {
            const keyNames = Array.isArray(s.key_names) ? s.key_names : [];
            const isOauth = s.auth === "oauth2";
            const actionButtons = [];
            if (isOauth) {
              const busyKey = `oauth:${s.name}`;
              actionButtons.push(
                el(
                  "button",
                  {
                    type: "button",
                    class: "mx-btn sm primary",
                    disabled: Boolean(this.state.secretLinkBusy),
                    onClick: () => this.openMcpSecretLink({ oauthServer: s.name }),
                  },
                  this.state.secretLinkBusy === busyKey ? "Opening…" : "Sign in ↗",
                ),
              );
            }
            for (const keyName of keyNames) {
              const busyKey = `key:${keyName}`;
              const hasKey = keystoreSet.has(keyName);
              actionButtons.push(
                el(
                  "button",
                  {
                    type: "button",
                    class: hasKey ? "mx-btn sm" : "mx-btn sm primary",
                    disabled: Boolean(this.state.secretLinkBusy),
                    onClick: () => this.openMcpSecretLink({ keyName }),
                  },
                  this.state.secretLinkBusy === busyKey
                    ? "Opening…"
                    : hasKey
                      ? `Update secret (${keyName}) ↗`
                      : `Set secret (${keyName}) ↗`,
                ),
              );
            }

            return el(
              "div",
              { class: "mx-card static" },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, s.name),
                el(
                  "div",
                  { class: "mx-meta-row" },
                  isOauth ? el("span", { class: "mx-chip ok" }, "oauth2") : null,
                  el("span", { class: "mx-chip" }, s.kind || "mcp"),
                ),
              ),
              s.description ? el("div", { class: "mx-card-desc" }, s.description) : null,
              el(
                "div",
                { class: "mx-meta-row" },
                s.command ? el("span", { class: "mx-chip" }, s.command) : null,
                s.target && s.target.url ? el("span", { class: "mx-chip" }, s.target.url) : null,
                s.target && s.target.command
                  ? el("span", { class: "mx-chip" }, s.target.command)
                  : null,
                ...keyNames.map((k) =>
                  el(
                    "span",
                    { class: keystoreSet.has(k) ? "mx-chip ok" : "mx-chip warn" },
                    keystoreSet.has(k) ? `secret: ${k}` : `missing secret: ${k}`,
                  ),
                ),
              ),
              actionButtons.length ? el("div", { class: "mx-review-actions" }, actionButtons) : null,
            );
          }),
        ),
      );
    }

    renderSubagentsList() {
      if (!this.ensureTabLoaded("subagents")) return;
      const data = this.state.items.subagents;
      if (data && data.enabled === false) {
        this.body.appendChild(
          el("div", { class: "mx-empty" }, "Subagents is turned off on this hub."),
        );
        return;
      }
      const list = (data && data.subagents) || [];
      const filtered = list.filter((d) =>
        this.matchesSearch(d.name, d.description, d.file, d.problem),
      );
      if (!filtered.length) {
        this.body.appendChild(
          el(
            "div",
            { class: "mx-empty" },
            list.length ? "No matching subagents." : "No subagents yet.",
          ),
        );
        return;
      }
      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((d) =>
            el(
              "button",
              {
                type: "button",
                class: "mx-card",
                onClick: () => this.openSubagent(d.name),
              },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, d.name),
                d.problem
                  ? el("span", { class: "mx-chip warn" }, "needs fix")
                  : el("span", { class: "mx-chip" }, "subagent"),
              ),
              d.description ? el("div", { class: "mx-card-desc" }, d.description) : null,
              Array.isArray(d.fields) && d.fields.length
                ? el(
                    "div",
                    { class: "mx-meta-row" },
                    d.fields
                      .slice(0, 3)
                      .map((f) => el("span", { class: "mx-chip" }, `${f.key}: ${f.value}`)),
                  )
                : null,
            ),
          ),
        ),
      );
    }

    buildSubagentDetailView(name, data) {
      return {
        kind: "detail",
        resource: "subagent",
        name: data.name || name,
        title: data.name || name,
        badge: "subagent",
        content: data.content || "",
        draft: data.content || "",
        editing: false,
        confirmDelete: false,
        readonly: false,
      };
    }

    async openSubagent(name, preserveBanner = false) {
      if (!preserveBanner) this.setBanner(null, null);
      const reqSeq = ++this._detailReqSeq;
      const cacheKey = `subagent:${name}`;
      const cached = this.detailCache.get(cacheKey);
      if (cached) {
        this.state.detailLoading = false;
        this.state.view = this.buildSubagentDetailView(name, cached);
        this.renderBody();
        const startSeq = this._detailVersionSeq;
        api(`/subagents/${encodeURIComponent(name)}`)
          .then((fresh) => {
            if (this.getDetailVersion(cacheKey) > startSeq) return;
            this.detailCache.set(cacheKey, fresh);
            const v = this.state.view;
            if (
              v.kind === "detail" &&
              v.resource === "subagent" &&
              v.name === (fresh.name || name) &&
              !v.editing &&
              v.draft === v.content &&
              (fresh.content || "") !== v.content
            ) {
              v.content = fresh.content || "";
              v.draft = v.content;
              this.renderBody();
            }
          })
          .catch(() => {});
        return;
      }

      this.state.detailLoading = true;
      this.renderBody();
      const startSeq = this._detailVersionSeq;
      try {
        const data = await api(`/subagents/${encodeURIComponent(name)}`);
        if (this.getDetailVersion(cacheKey) <= startSeq) {
          this.detailCache.set(cacheKey, data);
        }
        if (reqSeq !== this._detailReqSeq) return;
        this.state.view = this.buildSubagentDetailView(name, this.detailCache.get(cacheKey) || data);
      } catch (err) {
        if (reqSeq === this._detailReqSeq) {
          this.setBanner("error", err.message);
        }
      } finally {
        if (reqSeq === this._detailReqSeq) {
          this.state.detailLoading = false;
          this.renderBody();
        }
      }
    }

    renderArtifactsList() {
      if (!this.ensureTabLoaded("artifacts")) return;
      const data = this.state.items.artifacts;
      if (data && data.enabled === false) {
        this.body.appendChild(
          el("div", { class: "mx-empty" }, "Artifacts is turned off on this hub."),
        );
        return;
      }
      const list = (data && data.artifacts) || [];
      const filtered = list.filter((a) =>
        this.matchesSearch(a.title, a.slug, a.visibility),
      );
      if (!filtered.length) {
        this.body.appendChild(
          el(
            "div",
            { class: "mx-empty" },
            list.length ? "No matching artifacts." : "No artifacts published yet.",
          ),
        );
        return;
      }
      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((a) => {
            const vis = String(a.visibility || "private").toLowerCase();
            const chips = [
              el("span", { class: vis === "public" ? "mx-chip ok" : "mx-chip" }, vis),
            ];
            if (a.live) chips.push(el("span", { class: "mx-chip ok" }, `live v${a.live}`));
            if (a.preview && a.preview !== a.live) {
              chips.push(el("span", { class: "mx-chip warn" }, `preview v${a.preview}`));
            }
            if (a.shares > 0) {
              chips.push(
                el("span", { class: "mx-chip" }, a.shares === 1 ? "1 share" : `${a.shares} shares`),
              );
            }
            return el(
              "button",
              {
                type: "button",
                class: "mx-card",
                onClick: () => this.openArtifact(a.slug),
              },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, a.title || a.slug),
                el("div", { class: "mx-meta-row" }, chips),
              ),
              el("div", { class: "mx-card-desc mx-mono" }, a.slug),
            );
          }),
        ),
      );
    }

    buildArtifactDetailView(slug, data) {
      const art = data.artifact || {};
      return {
        kind: "detail",
        resource: "artifact",
        slug: art.slug || slug,
        title: art.title || slug,
        badge: String(art.visibility || "private").toLowerCase(),
        artifact: art,
        shares: Number(data.shares || 0),
        versions: Array.isArray(data.versions) ? data.versions : [],
        version: data.version || art.live || art.preview || art.latest || null,
        files: Array.isArray(data.files) ? data.files : [],
        comments: Array.isArray(data.comments) ? data.comments : [],
        unresolvedComments: Number(data.unresolved_comments || 0),
        links: data.links || {},
        readonly: true,
      };
    }

    async openArtifact(slug, preserveBanner = false) {
      if (!preserveBanner) this.setBanner(null, null);
      const reqSeq = ++this._detailReqSeq;
      const cacheKey = `artifact:${slug}`;
      const cached = this.detailCache.get(cacheKey);
      if (cached) {
        this.state.detailLoading = false;
        this.state.view = this.buildArtifactDetailView(slug, cached);
        this.renderBody();
        const startSeq = this._detailVersionSeq;
        api(`/artifacts/${encodeURIComponent(slug)}`)
          .then((fresh) => {
            if (this.getDetailVersion(cacheKey) > startSeq) return;
            const changed = safeSerialize(fresh) !== safeSerialize(cached);
            this.detailCache.set(cacheKey, fresh);
            const v = this.state.view;
            if (changed && v.kind === "detail" && v.resource === "artifact" && v.slug === slug) {
              this.state.view = this.buildArtifactDetailView(slug, fresh);
              this.renderBody();
            }
          })
          .catch(() => {});
        return;
      }

      this.state.detailLoading = true;
      this.renderBody();
      const startSeq = this._detailVersionSeq;
      try {
        const data = await api(`/artifacts/${encodeURIComponent(slug)}`);
        if (this.getDetailVersion(cacheKey) <= startSeq) {
          this.detailCache.set(cacheKey, data);
        }
        if (reqSeq !== this._detailReqSeq) return;
        this.state.view = this.buildArtifactDetailView(slug, this.detailCache.get(cacheKey) || data);
      } catch (err) {
        if (reqSeq === this._detailReqSeq) {
          this.setBanner("error", err.message);
        }
      } finally {
        if (reqSeq === this._detailReqSeq) {
          this.state.detailLoading = false;
          this.renderBody();
        }
      }
    }

    async promoteArtifactVersion(slug, version) {
      if (this.state.artifactBusy) return;
      this.state.artifactBusy = true;
      this.setBanner(null, null);
      this.renderBody();
      try {
        const res = await api(`/artifacts/${encodeURIComponent(slug)}/promote`, {
          method: "POST",
          body: JSON.stringify({ version }),
        });
        const updatedArt = (res && res.artifact) || null;
        if (this.state.items.artifacts && Array.isArray(this.state.items.artifacts.artifacts)) {
          const item = this.state.items.artifacts.artifacts.find((a) => a.slug === slug);
          if (item) {
            if (updatedArt) Object.assign(item, updatedArt);
            else item.live = version;
          }
        }
        this.commitTabPatch("artifacts");
        const cacheKey = `artifact:${slug}`;
        const cached = this.detailCache.get(cacheKey);
        if (cached) {
          const nextCached = {
            ...cached,
            artifact: updatedArt
              ? { ...(cached.artifact || {}), ...updatedArt }
              : { ...(cached.artifact || {}), live: version },
          };
          this.setDetailCache(cacheKey, nextCached);
        } else {
          this.bumpDetailVersion(cacheKey);
        }
        if (
          this.state.view.kind === "detail" &&
          this.state.view.resource === "artifact" &&
          this.state.view.slug === slug
        ) {
          this.state.view.artifact = updatedArt
            ? { ...(this.state.view.artifact || {}), ...updatedArt }
            : { ...(this.state.view.artifact || {}), live: version };
        }
        this.setBanner("ok", `Promoted v${version} to live.`);
        this.loadTab("artifacts", { background: true, force: true });
        this.openArtifact(slug, true);
      } catch (err) {
        this.setBanner("error", (err && err.message) || "Couldn't promote artifact version.");
      } finally {
        this.state.artifactBusy = false;
        this.renderBody();
      }
    }

    buildSkillDetailView(scope, name, data) {
      const resolvedScope = (data && data.scope) || scope;
      const resolvedName = (data && data.name) || name;
      const summary = this.findSkillSummary(resolvedScope, resolvedName);
      const placement = (summary && summary.placement) || {
        agents_off: [],
        only_projects: null,
      };
      const agentsOff = Array.isArray(placement.agents_off) ? [...placement.agents_off] : [];
      const onlyProjects = Array.isArray(placement.only_projects)
        ? [...placement.only_projects]
        : null;
      return {
        kind: "detail",
        resource: "skill",
        scope: resolvedScope,
        name: resolvedName,
        title: resolvedName,
        badge: skillScopeLabel({ scope: resolvedScope, placement }),
        agentsOff,
        onlyProjects,
        scopeMode: onlyProjects && onlyProjects.length > 0 ? "projects" : "all",
        selectedProjects: onlyProjects ? [...onlyProjects] : [],
        customProjectDraft: "",
        content: (data && data.content) || "",
        draft: (data && data.content) || "",
        editing: false,
        confirmDelete: false,
        readonly: resolvedScope === "public",
      };
    }

    async openSkill(scope, name, preserveBanner = false) {
      if (!preserveBanner) this.setBanner(null, null);
      const reqSeq = ++this._detailReqSeq;
      const cacheKey = `skill:${scope}:${name}`;
      const cached = this.detailCache.get(cacheKey);
      if (cached) {
        this.state.detailLoading = false;
        this.state.view = this.buildSkillDetailView(scope, name, cached);
        this.renderBody();
        if (this.state.items.skills === null) {
          this.loadTab("skills", { background: true, silent: true });
        }
        const startSeq = this._detailVersionSeq;
        api(`/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`)
          .then((fresh) => {
            if (this.getDetailVersion(cacheKey) > startSeq) return;
            this.detailCache.set(cacheKey, fresh);
            const v = this.state.view;
            if (
              v.kind === "detail" &&
              v.resource === "skill" &&
              v.scope === (fresh.scope || scope) &&
              v.name === (fresh.name || name) &&
              !v.editing &&
              v.draft === v.content &&
              (fresh.content || "") !== v.content
            ) {
              v.content = fresh.content || "";
              v.draft = v.content;
              this.renderBody();
            }
          })
          .catch(() => {});
        return;
      }

      this.state.detailLoading = true;
      this.renderBody();
      const startSeq = this._detailVersionSeq;
      try {
        const listPromise =
          this.state.items.skills === null
            ? this.loadTab("skills", { background: true, silent: true }).catch(() => null)
            : Promise.resolve();
        const [data] = await Promise.all([
          api(`/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`),
          listPromise,
        ]);
        if (this.getDetailVersion(cacheKey) <= startSeq) {
          this.detailCache.set(cacheKey, data);
        }
        if (reqSeq !== this._detailReqSeq) return;
        this.state.view = this.buildSkillDetailView(scope, name, this.detailCache.get(cacheKey) || data);
      } catch (err) {
        if (reqSeq === this._detailReqSeq) {
          this.setBanner("error", err.message);
        }
      } finally {
        if (reqSeq === this._detailReqSeq) {
          this.state.detailLoading = false;
          this.renderBody();
        }
      }
    }

    buildInstructionDetailView(scope, file, data) {
      return {
        kind: "detail",
        resource: "instruction",
        scope: data.scope || scope,
        file: data.file || file,
        title: data.file || file,
        badge: data.scope || scope,
        content: data.content || "",
        draft: data.content || "",
        editing: false,
        confirmDelete: false,
        readonly: false,
      };
    }

    async openInstruction(scope, file) {
      this.setBanner(null, null);
      const reqSeq = ++this._detailReqSeq;
      const cacheKey = `instruction:${scope}:${file}`;
      const cached = this.detailCache.get(cacheKey);
      if (cached) {
        this.state.detailLoading = false;
        this.state.view = this.buildInstructionDetailView(scope, file, cached);
        this.renderBody();
        const startSeq = this._detailVersionSeq;
        api(`/instructions/${encodeURIComponent(scope)}/${encodeURIComponent(file)}`)
          .then((fresh) => {
            if (this.getDetailVersion(cacheKey) > startSeq) return;
            this.detailCache.set(cacheKey, fresh);
            const v = this.state.view;
            if (
              v.kind === "detail" &&
              v.resource === "instruction" &&
              v.scope === (fresh.scope || scope) &&
              v.file === (fresh.file || file) &&
              !v.editing &&
              v.draft === v.content &&
              (fresh.content || "") !== v.content
            ) {
              v.content = fresh.content || "";
              v.draft = v.content;
              this.renderBody();
            }
          })
          .catch(() => {});
        return;
      }

      this.state.detailLoading = true;
      this.renderBody();
      const startSeq = this._detailVersionSeq;
      try {
        const data = await api(
          `/instructions/${encodeURIComponent(scope)}/${encodeURIComponent(file)}`,
        );
        if (this.getDetailVersion(cacheKey) <= startSeq) {
          this.detailCache.set(cacheKey, data);
        }
        if (reqSeq !== this._detailReqSeq) return;
        this.state.view = this.buildInstructionDetailView(
          scope,
          file,
          this.detailCache.get(cacheKey) || data,
        );
      } catch (err) {
        if (reqSeq === this._detailReqSeq) {
          this.setBanner("error", err.message);
        }
      } finally {
        if (reqSeq === this._detailReqSeq) {
          this.state.detailLoading = false;
          this.renderBody();
        }
      }
    }

    buildMemoryDetailView(name, data) {
      return {
        kind: "detail",
        resource: "memory",
        name: data.file || data.name || name,
        title: data.name || name,
        badge: data.kind || "memory",
        content: data.content || "",
        draft: data.content || "",
        editing: false,
        confirmDelete: false,
        readonly: false,
      };
    }

    async openMemory(name, preserveBanner = false) {
      if (!preserveBanner) this.setBanner(null, null);
      const reqSeq = ++this._detailReqSeq;
      const cacheKey = `memory:${name}`;
      const cached = this.detailCache.get(cacheKey);
      if (cached) {
        this.state.detailLoading = false;
        this.state.view = this.buildMemoryDetailView(name, cached);
        this.renderBody();
        const startSeq = this._detailVersionSeq;
        api(`/memory/${encodePath(name)}`)
          .then((fresh) => {
            const fileKey = fresh.file ? `memory:${fresh.file}` : null;
            if (
              this.getDetailVersion(cacheKey) > startSeq ||
              (fileKey && this.getDetailVersion(fileKey) > startSeq)
            ) {
              return;
            }
            this.detailCache.set(cacheKey, fresh);
            if (fileKey && fileKey !== cacheKey) this.detailCache.set(fileKey, fresh);
            const v = this.state.view;
            if (
              v.kind === "detail" &&
              v.resource === "memory" &&
              (v.name === name || v.name === (fresh.file || fresh.name)) &&
              !v.editing &&
              v.draft === v.content &&
              (fresh.content || "") !== v.content
            ) {
              v.content = fresh.content || "";
              v.draft = v.content;
              this.renderBody();
            }
          })
          .catch(() => {});
        return;
      }

      this.state.detailLoading = true;
      this.renderBody();
      const startSeq = this._detailVersionSeq;
      try {
        const data = await api(`/memory/${encodePath(name)}`);
        const fileKey = data.file ? `memory:${data.file}` : null;
        if (
          this.getDetailVersion(cacheKey) <= startSeq &&
          (!fileKey || this.getDetailVersion(fileKey) <= startSeq)
        ) {
          this.detailCache.set(cacheKey, data);
          if (fileKey && fileKey !== cacheKey) {
            this.detailCache.set(fileKey, data);
          }
        }
        if (reqSeq !== this._detailReqSeq) return;
        this.state.view = this.buildMemoryDetailView(
          name,
          this.detailCache.get(cacheKey) || (fileKey && this.detailCache.get(fileKey)) || data,
        );
      } catch (err) {
        if (reqSeq === this._detailReqSeq) {
          this.setBanner("error", err.message);
        }
      } finally {
        if (reqSeq === this._detailReqSeq) {
          this.state.detailLoading = false;
          this.renderBody();
        }
      }
    }

    buildHookDetailView(scope, name, hubUrl, data) {
      return {
        kind: "detail",
        resource: "hook",
        scope: data.scope || scope,
        name: data.name || name,
        title: data.name || name,
        badge: data.scope || scope,
        hookToml: data.hook_toml || "",
        runSh: data.run_sh || "",
        hubUrl: safeHttpUrl(data.hub_url || hubUrl),
        readonly: true,
      };
    }

    async openHook(scope, name, hubUrl) {
      this.setBanner(null, null);
      const reqSeq = ++this._detailReqSeq;
      const cacheKey = `hook:${scope}:${name}`;
      const cached = this.detailCache.get(cacheKey);
      if (cached) {
        this.state.detailLoading = false;
        this.state.view = this.buildHookDetailView(scope, name, hubUrl, cached);
        this.renderBody();
        const startSeq = this._detailVersionSeq;
        api(`/hooks/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`)
          .then((fresh) => {
            if (this.getDetailVersion(cacheKey) > startSeq) return;
            const changed = safeSerialize(fresh) !== safeSerialize(cached);
            this.detailCache.set(cacheKey, fresh);
            const v = this.state.view;
            if (
              changed &&
              v.kind === "detail" &&
              v.resource === "hook" &&
              v.scope === (fresh.scope || scope) &&
              v.name === (fresh.name || name)
            ) {
              this.state.view = this.buildHookDetailView(scope, name, hubUrl, fresh);
              this.renderBody();
            }
          })
          .catch(() => {});
        return;
      }

      this.state.detailLoading = true;
      this.renderBody();
      const startSeq = this._detailVersionSeq;
      try {
        const data = await api(`/hooks/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`);
        if (this.getDetailVersion(cacheKey) <= startSeq) {
          this.detailCache.set(cacheKey, data);
        }
        if (reqSeq !== this._detailReqSeq) return;
        this.state.view = this.buildHookDetailView(
          scope,
          name,
          hubUrl,
          this.detailCache.get(cacheKey) || data,
        );
      } catch (err) {
        if (reqSeq === this._detailReqSeq) {
          this.setBanner("error", err.message);
        }
      } finally {
        if (reqSeq === this._detailReqSeq) {
          this.state.detailLoading = false;
          this.renderBody();
        }
      }
    }

    openNewForm() {
      this._detailReqSeq++;
      this.state.detailLoading = false;
      this.setBanner(null, null);
      if (this.state.tab === "skills") {
        this.state.view = {
          kind: "new",
          resource: "skill",
          mode: "github", // "github" (primary default) | "write"
          repo: "",
          target: "private",
          customTarget: "",
          gitRef: "",
          namesText: "",
          scope: "private",
          name: "",
          draft: "---\nname: my-skill\ndescription: Short description\n---\n\n# My Skill\n\nInstructions go here.\n",
        };
      } else if (this.state.tab === "memory") {
        this.state.view = {
          kind: "new",
          resource: "memory",
          name: "",
          draft: "---\ntype: project\nhost: all\ndescription: Short summary\n---\n\nNotes go here.\n",
        };
      } else if (this.state.tab === "subagents") {
        this.state.view = {
          kind: "new",
          resource: "subagent",
          name: "",
          draft: "---\nname: my-subagent\ndescription: Short description of when to use this subagent\n---\n\nYou are my-subagent. Describe what this subagent does and what it reports back.\n",
        };
      }
      this.renderBody();
    }

    async updateSkillAgents(on, agentId = null) {
      const v = this.state.view;
      if (v.kind !== "detail" || v.resource !== "skill") return;
      const scope = v.scope;
      const name = v.name;
      const key = `${scope}:${name}`;
      const controlKey = `agent:${key}:${agentId || "all"}`;
      if (!agentId) {
        if (this.isSkillMasterBusy(key) || this.hasAnyAgentBusyForSkill(key)) return;
      } else if (this.isSkillMasterBusy(key) || this.state.busyControls.has(controlKey)) {
        return;
      }
      this.state.busyControls.add(controlKey);

      const prevOff = Array.isArray(v.agentsOff) ? [...v.agentsOff] : [];
      const allIds = this.getAgents().map((a) => a.id);
      let nextOff;
      if (!agentId) {
        nextOff = on ? [] : allIds;
      } else {
        const set = new Set(prevOff);
        if (on) set.delete(agentId);
        else set.add(agentId);
        nextOff = Array.from(set);
      }

      // Apply optimistically in 0ms to BOTH the detail view AND the cached skills list.
      v.agentsOff = [...nextOff];
      const summary = this.findSkillSummary(scope, name);
      if (summary) {
        if (!summary.placement) summary.placement = { agents_off: [], only_projects: null };
        summary.placement.agents_off = [...nextOff];
      }
      this.commitTabPatch("skills");
      this.pendingSkillMutations++;
      this.setBanner(null, null);
      this.renderBody();

      const payload = agentId ? { on: Boolean(on), agent: agentId } : { on: Boolean(on) };
      return this.enqueueSkillMutation(key, async () => {
        let ok = false;
        try {
          await api(`/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}/agents`, {
            method: "POST",
            body: JSON.stringify(payload),
          });
          ok = true;
          this.setBanner("ok", "Agent settings saved · Syncing.");
        } catch (err) {
          const rollbackList = (current) => {
            if (!agentId) return [...prevOff];
            const set = new Set(Array.isArray(current) ? current : []);
            if (on) set.add(agentId);
            else set.delete(agentId);
            return Array.from(set);
          };
          const curSummary = this.findSkillSummary(scope, name);
          if (curSummary) {
            if (!curSummary.placement) {
              curSummary.placement = { agents_off: [], only_projects: null };
            }
            curSummary.placement.agents_off = rollbackList(curSummary.placement.agents_off);
          }
          if (
            this.state.view.kind === "detail" &&
            this.state.view.resource === "skill" &&
            this.state.view.scope === scope &&
            this.state.view.name === name
          ) {
            this.state.view.agentsOff = rollbackList(this.state.view.agentsOff);
          }
          this.commitTabPatch("skills");
          this.setBanner("error", (err && err.message) || "Couldn't update agents.");
        } finally {
          this.state.busyControls.delete(controlKey);
          if (this.shouldRenderSkillView(scope, name)) {
            this.renderBody();
          }
          this.finishSkillMutation(ok);
        }
      });
    }

    async updateSkillOnlyProjects(onlyProjects) {
      const v = this.state.view;
      if (v.kind !== "detail" || v.resource !== "skill") return;
      const scope = v.scope;
      const name = v.name;
      const key = `${scope}:${name}`;
      const controlKey = `projects:${key}`;
      if (this.state.busyControls.has(controlKey)) return;
      this.state.busyControls.add(controlKey);

      const prevOnly = Array.isArray(v.onlyProjects) ? [...v.onlyProjects] : null;
      const prevSelected = Array.isArray(v.selectedProjects) ? [...v.selectedProjects] : [];
      const prevScopeMode = v.scopeMode;
      const prevBadge = v.badge;
      const summary = this.findSkillSummary(scope, name);
      const prevSummaryOnly =
        summary && summary.placement && Array.isArray(summary.placement.only_projects)
          ? [...summary.placement.only_projects]
          : null;

      const nextOnly =
        Array.isArray(onlyProjects) && onlyProjects.length > 0 ? [...onlyProjects] : null;

      // Apply optimistically in 0ms to BOTH the detail view AND the cached skills list.
      v.onlyProjects = nextOnly ? [...nextOnly] : null;
      v.selectedProjects = nextOnly ? [...nextOnly] : [];
      v.scopeMode = nextOnly ? "projects" : "all";
      v.badge = skillScopeLabel({
        scope,
        placement: { agents_off: v.agentsOff, only_projects: v.onlyProjects },
      });
      if (summary) {
        if (!summary.placement) summary.placement = { agents_off: [], only_projects: null };
        summary.placement.only_projects = nextOnly ? [...nextOnly] : null;
      }
      this.commitTabPatch("skills");
      this.pendingSkillMutations++;
      this.setBanner(null, null);
      this.renderBody();

      return this.enqueueSkillMutation(key, async () => {
        let ok = false;
        try {
          await api(
            `/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}/placement`,
            {
              method: "POST",
              body: JSON.stringify({ only_projects: nextOnly }),
            },
          );
          ok = true;
          this.setBanner(
            "ok",
            nextOnly
              ? `Scoped to ${nextOnly.join(", ")} · Syncing.`
              : "Scoped to every project · Syncing.",
          );
        } catch (err) {
          const curSummary = this.findSkillSummary(scope, name);
          if (curSummary) {
            if (!curSummary.placement) {
              curSummary.placement = { agents_off: [], only_projects: null };
            }
            curSummary.placement.only_projects = prevSummaryOnly ? [...prevSummaryOnly] : null;
          }
          if (
            this.state.view.kind === "detail" &&
            this.state.view.resource === "skill" &&
            this.state.view.scope === scope &&
            this.state.view.name === name
          ) {
            this.state.view.onlyProjects = prevOnly ? [...prevOnly] : null;
            this.state.view.selectedProjects = [...prevSelected];
            this.state.view.scopeMode = prevScopeMode;
            this.state.view.badge = prevBadge;
          }
          this.commitTabPatch("skills");
          this.setBanner("error", (err && err.message) || "Couldn't update project scope.");
        } finally {
          this.state.busyControls.delete(controlKey);
          if (this.shouldRenderSkillView(scope, name)) {
            this.renderBody();
          }
          this.finishSkillMutation(ok);
        }
      });
    }

    renderSkillPlacementCard(v) {
      const agents = this.getAgents();
      const offSet = new Set(v.agentsOff || []);
      const enabledCount = agents.filter((a) => !offSet.has(a.id)).length;
      const allOn = enabledCount === agents.length && agents.length > 0;
      const allOff = enabledCount === 0;
      const summaryText = allOn
        ? "On for every agent"
        : allOff
          ? "Off for every agent"
          : `On for ${enabledCount} of ${agents.length} agents`;
      const key = `${v.scope}:${v.name}`;
      const masterInFlight = this.isSkillMasterBusy(key);
      const anyAgentInFlight = this.hasAnyAgentBusyForSkill(key);
      const projectsBusy = this.state.busyControls.has(`projects:${key}`);

      const masterSwitch = el(
        "button",
        {
          type: "button",
          role: "switch",
          class: "mx-switch",
          "aria-checked": allOff ? "false" : "true",
          "aria-label": allOff ? "Enable for all agents" : "Disable for all agents",
          disabled: masterInFlight || anyAgentInFlight,
          onClick: () => this.updateSkillAgents(allOff, null),
        },
        el("span", { class: "mx-switch-thumb" }),
      );

      const agentPills = el(
        "div",
        { class: "mx-agent-grid", role: "group", "aria-label": "Per-agent switches" },
        agents.map((a) => {
          const isOn = !offSet.has(a.id);
          const pillBusy = masterInFlight || this.state.busyControls.has(`agent:${key}:${a.id}`);
          return el(
            "button",
            {
              type: "button",
              class: "mx-agent-pill",
              "data-agent-id": a.id,
              "aria-pressed": isOn ? "true" : "false",
              disabled: pillBusy,
              onClick: () => this.updateSkillAgents(!isOn, a.id),
            },
            el("span", { class: "mx-agent-pill-dot", "aria-hidden": "true" }),
            el("span", null, a.name),
          );
        }),
      );

      const parts = [
        el(
          "div",
          { class: "mx-control-row" },
          el(
            "div",
            null,
            el("div", { class: "mx-control-title" }, "Enabled for all agents"),
            el("div", { class: "mx-control-sub" }, summaryText),
          ),
          masterSwitch,
        ),
        agentPills,
      ];

      const isGlobal = v.scope === "private" || v.scope === "public";
      if (isGlobal) {
        const scopeSeg = el(
          "div",
          { class: "mx-seg", role: "group", "aria-label": "Project scope" },
          el(
            "button",
            {
              type: "button",
              class: v.scopeMode === "all" ? "active" : "",
              disabled: projectsBusy,
              onClick: () => {
                if (v.scopeMode === "all" && !v.onlyProjects) return;
                this.updateSkillOnlyProjects(null);
              },
            },
            "Every project",
          ),
          el(
            "button",
            {
              type: "button",
              class: v.scopeMode === "projects" ? "active" : "",
              disabled: projectsBusy,
              onClick: () => {
                v.scopeMode = "projects";
                this.renderBody();
              },
            },
            "Only specific projects",
          ),
        );

        parts.push(el("div", { class: "mx-divider" }));
        parts.push(
          el(
            "div",
            { class: "mx-control-row" },
            el(
              "div",
              null,
              el("div", { class: "mx-control-title" }, "Scope"),
              el(
                "div",
                { class: "mx-control-sub" },
                v.scopeMode === "projects"
                  ? "Limit this Global skill to selected projects."
                  : "Available in every project.",
              ),
            ),
            scopeSeg,
          ),
        );

        if (v.scopeMode === "projects") {
          const discovered = this.getDiscoveredProjects();
          const selectedSet = new Set(v.selectedProjects || []);

          if (discovered.length > 0) {
            parts.push(
              el(
                "div",
                { class: "mx-project-checks" },
                discovered.map((proj) => {
                  const checked = selectedSet.has(proj);
                  const cb = el("input", {
                    type: "checkbox",
                    checked,
                    disabled: projectsBusy,
                    onChange: (e) => {
                      const next = new Set(v.selectedProjects || []);
                      if (e.target.checked) next.add(proj);
                      else next.delete(proj);
                      const arr = Array.from(next);
                      if (arr.length > 0) {
                        this.updateSkillOnlyProjects(arr);
                      } else {
                        v.selectedProjects = arr;
                        this.renderBody();
                      }
                    },
                  });
                  return el("label", { class: "mx-check-pill" }, cb, el("span", null, proj));
                }),
              ),
            );
          }

          const addProjInput = el("input", {
            type: "text",
            class: "mx-input",
            placeholder: "Add registered project slug…",
            value: v.customProjectDraft || "",
            disabled: projectsBusy,
            onInput: (e) => {
              v.customProjectDraft = e.target.value;
            },
            onKeydown: (e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                const slug = String(v.customProjectDraft || "").trim();
                if (!slug) return;
                const next = Array.from(new Set([...(v.selectedProjects || []), slug]));
                v.customProjectDraft = "";
                this.updateSkillOnlyProjects(next);
              }
            },
          });
          const addProjBtn = el(
            "button",
            {
              type: "button",
              class: "mx-btn",
              disabled: projectsBusy,
              onClick: () => {
                const slug = String(v.customProjectDraft || "").trim();
                if (!slug) return;
                const next = Array.from(new Set([...(v.selectedProjects || []), slug]));
                v.customProjectDraft = "";
                this.updateSkillOnlyProjects(next);
              },
            },
            "Add",
          );
          parts.push(el("div", { class: "mx-inline-add" }, addProjInput, addProjBtn));
        }
      }

      return el("div", { class: "mx-control-card" }, parts);
    }

    async submitGithubImport() {
      const v = this.state.view;
      if (v.kind !== "new" || v.resource !== "skill" || this.state.importingGithub) return;
      const repo = String(v.repo || "").trim();
      if (!repo) {
        this.setBanner("error", "Enter a GitHub repository (owner/repo or URL).");
        return;
      }
      const target =
        v.target === "__custom__" ? String(v.customTarget || "").trim() : String(v.target || "private").trim();
      if (!target) {
        this.setBanner("error", "Enter a project slug for the target scope.");
        return;
      }
      const payload = { repo, target };
      const gitRef = String(v.gitRef || "").trim();
      if (gitRef) payload.git_ref = gitRef;
      const names = String(v.namesText || "")
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      if (names.length > 0) payload.names = names;

      this.state.importingGithub = true;
      this.setBanner(null, null);
      this.renderBody();
      try {
        const res = await api("/skills/import-github", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        const imported = Array.isArray(res && res.files)
          ? res.files
          : Array.isArray(res && res.skills)
            ? res.skills
            : [];
        const resolvedScope = (res && res.target) || target || "private";
        if (this.state.items.skills && Array.isArray(this.state.items.skills.skills)) {
          for (const rawName of imported) {
            const name = String(rawName || "").trim();
            if (!name) continue;
            const exists = this.state.items.skills.skills.some(
              (s) => (s.scope || "private") === resolvedScope && s.name === name,
            );
            if (!exists) {
              this.state.items.skills.skills.push({
                name,
                scope: resolvedScope,
                description: "",
                placement: { agents_off: [], only_projects: null },
              });
            }
          }
          this.state.items.skills.count = this.state.items.skills.skills.length;
        }
        this.commitTabPatch("skills");
        this.state.view = { kind: "list" };
        const label =
          imported.length > 0
            ? `Imported ${imported.join(", ")} · Syncing to machines.`
            : "Imported from GitHub · Syncing to machines.";
        this.setBanner("ok", label);
        this.loadTab("skills", { background: true, force: true });
        this.refreshStatus();
      } catch (err) {
        this.setBanner("error", (err && err.message) || "GitHub import failed.");
      } finally {
        this.state.importingGithub = false;
        this.renderBody();
      }
    }

    renderDetail() {
      const v = this.state.view;
      const backBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          onClick: () => {
            this._detailReqSeq++;
            this.state.detailLoading = false;
            this.state.view = { kind: "list" };
            this.setBanner(null, null);
            this.renderBody();
          },
        },
        "← Back",
      );

      if (v.resource === "hook") {
        this.body.appendChild(
          el(
            "div",
            { class: "mx-detail-head" },
            el(
              "div",
              { class: "mx-detail-bar" },
              backBtn,
              v.hubUrl
                ? el(
                    "button",
                    {
                      type: "button",
                      class: "mx-btn primary",
                      onClick: () => this.openHub("/hooks"),
                    },
                    "Edit in Hub ↗",
                  )
                : null,
            ),
            el(
              "div",
              { class: "mx-detail-bar" },
              el("h2", { class: "mx-detail-title" }, v.title),
              el("span", { class: "mx-chip" }, v.badge),
            ),
          ),
        );
        if (v.hookToml) {
          this.body.appendChild(el("div", { class: "mx-label" }, "hook.toml"));
          this.body.appendChild(el("pre", { class: "mx-code-block" }, v.hookToml));
        }
        if (v.runSh) {
          this.body.appendChild(el("div", { class: "mx-label" }, "Script"));
          this.body.appendChild(el("pre", { class: "mx-code-block" }, v.runSh));
        }
        return;
      }

      if (v.resource === "artifact") {
        const art = v.artifact || {};
        const vis = String(art.visibility || "private").toLowerCase();
        const canPromoteSelf = vis === "private" && Number(v.shares || 0) === 0;
        const formatSize = (bytes) => {
          const n = Number(bytes || 0);
          if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
          if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
          return `${n} B`;
        };

        this.body.appendChild(
          el(
            "div",
            { class: "mx-detail-head" },
            el(
              "div",
              { class: "mx-detail-bar" },
              backBtn,
              el(
                "div",
                { class: "mx-header-actions" },
                el(
                  "button",
                  {
                    type: "button",
                    class: "mx-btn",
                    onClick: () =>
                      this.openHub(`/a/${encodeURIComponent(v.slug)}/`, {
                        preferBrowserIfCold: true,
                      }),
                  },
                  "Open live ↗",
                ),
                el(
                  "button",
                  {
                    type: "button",
                    class: "mx-btn primary",
                    onClick: () => this.openHub(`/artifacts/${encodeURIComponent(v.slug)}`),
                  },
                  "Open in Hub ↗",
                ),
              ),
            ),
            el(
              "div",
              { class: "mx-detail-bar" },
              el("h2", { class: "mx-detail-title" }, v.title),
              el(
                "div",
                { class: "mx-meta-row" },
                el("span", { class: vis === "public" ? "mx-chip ok" : "mx-chip" }, vis),
                art.live ? el("span", { class: "mx-chip ok" }, `live v${art.live}`) : null,
                art.preview && art.preview !== art.live
                  ? el("span", { class: "mx-chip warn" }, `preview v${art.preview}`)
                  : null,
              ),
            ),
          ),
        );

        // Versions section
        const versionRows = (v.versions || []).map((ver) => {
          const isLive = Number(art.live) === Number(ver.version);
          const isPreview = Number(art.preview) === Number(ver.version);
          const showPromote = canPromoteSelf && !isLive;
          return el(
            "div",
            { class: "mx-sub-row" },
            el(
              "div",
              { class: "mx-sub-row-main" },
              el(
                "div",
                { class: "mx-meta-row" },
                el("span", { class: "mx-card-name" }, `v${ver.version}`),
                isLive ? el("span", { class: "mx-chip ok" }, "Live") : null,
                isPreview && !isLive ? el("span", { class: "mx-chip warn" }, "Preview") : null,
                ver.files !== undefined
                  ? el("span", { class: "mx-chip" }, ver.files === 1 ? "1 file" : `${ver.files} files`)
                  : null,
              ),
              ver.message ? el("div", { class: "mx-control-sub" }, ver.message) : null,
            ),
            showPromote
              ? el(
                  "button",
                  {
                    type: "button",
                    class: "mx-btn sm primary",
                    disabled: this.state.artifactBusy,
                    onClick: () => this.promoteArtifactVersion(v.slug, ver.version),
                  },
                  this.state.artifactBusy ? "Promoting…" : "Promote",
                )
              : null,
          );
        });
        this.body.appendChild(
          el(
            "div",
            { class: "mx-section-card" },
            el(
              "div",
              { class: "mx-control-row" },
              el("div", { class: "mx-control-title" }, "Versions"),
              !canPromoteSelf
                ? el("div", { class: "mx-control-sub" }, "Promote public/shared versions in the Hub")
                : null,
            ),
            versionRows.length ? versionRows : el("div", { class: "mx-control-sub" }, "No versions yet."),
          ),
        );

        // Files section
        const fileRows = (v.files || []).map((f) =>
          el(
            "div",
            { class: "mx-sub-row" },
            el("span", { class: "mx-mono" }, f.path),
            el("span", { class: "mx-chip" }, formatSize(f.size)),
          ),
        );
        this.body.appendChild(
          el(
            "div",
            { class: "mx-section-card" },
            el("div", { class: "mx-control-title" }, `Files (v${v.version || "?"})`),
            fileRows.length ? fileRows : el("div", { class: "mx-control-sub" }, "No files listed."),
          ),
        );

        // Comments section
        const commentRows = (v.comments || []).map((c) =>
          el(
            "div",
            { class: "mx-sub-row" },
            el(
              "div",
              { class: "mx-sub-row-main" },
              el(
                "div",
                { class: "mx-meta-row" },
                c.version ? el("span", { class: "mx-chip" }, `v${c.version}`) : null,
                c.path ? el("span", { class: "mx-chip" }, c.path) : null,
                el("span", { class: c.resolved ? "mx-chip ok" : "mx-chip warn" }, c.resolved ? "Resolved" : "Open"),
              ),
              el("div", { class: "mx-review-how" }, c.body || ""),
            ),
          ),
        );
        this.body.appendChild(
          el(
            "div",
            { class: "mx-section-card" },
            el(
              "div",
              { class: "mx-control-row" },
              el("div", { class: "mx-control-title" }, "Comments"),
              el(
                "span",
                { class: v.unresolvedComments > 0 ? "mx-chip warn" : "mx-chip" },
                v.unresolvedComments > 0 ? `${v.unresolvedComments} open` : `${(v.comments || []).length} total`,
              ),
            ),
            commentRows.length ? commentRows : el("div", { class: "mx-control-sub" }, "No comments yet."),
          ),
        );
        return;
      }

      const seg = !v.readonly
        ? el(
            "div",
            { class: "mx-seg" },
            el(
              "button",
              {
                type: "button",
                class: !v.editing ? "active" : "",
                onClick: () => {
                  v.editing = false;
                  this.renderBody();
                },
              },
              "Preview",
            ),
            el(
              "button",
              {
                type: "button",
                class: v.editing ? "active" : "",
                onClick: () => {
                  v.editing = true;
                  this.renderBody();
                },
              },
              "Edit",
            ),
          )
        : null;

      const actions = [];
      if (!v.readonly && v.editing) {
        actions.push(
          el(
            "button",
            {
              type: "button",
              class: "mx-btn primary",
              disabled: this.state.saving,
              onClick: () => this.saveActiveItem(),
            },
            this.state.saving ? "Saving…" : "Save",
          ),
        );
      }
      if ((v.resource === "skill" || v.resource === "subagent") && !v.readonly && !v.confirmDelete) {
        actions.push(
          el(
            "button",
            {
              type: "button",
              class: "mx-btn danger",
              onClick: () => {
                v.confirmDelete = true;
                this.renderBody();
              },
            },
            "Delete",
          ),
        );
      }

      this.body.appendChild(
        el(
          "div",
          { class: "mx-detail-head" },
          el("div", { class: "mx-detail-bar" }, backBtn, seg, el("div", { class: "mx-header-actions" }, actions)),
          el(
            "div",
            { class: "mx-detail-bar" },
            el("h2", { class: "mx-detail-title" }, v.title),
            el("span", { class: "mx-chip" }, v.badge),
          ),
        ),
      );

      if (v.confirmDelete) {
        const delLabel = v.resource === "subagent" ? `Delete subagent "${v.name}"?` : `Delete skill "${v.name}"?`;
        this.body.appendChild(
          el(
            "div",
            { class: "mx-confirm-bar" },
            el("span", null, delLabel),
            el(
              "div",
              { class: "mx-header-actions" },
              el(
                "button",
                {
                  type: "button",
                  class: "mx-btn",
                  onClick: () => {
                    v.confirmDelete = false;
                    this.renderBody();
                  },
                },
                "Cancel",
              ),
              el(
                "button",
                {
                  type: "button",
                  class: "mx-btn danger-solid",
                  disabled: this.state.saving,
                  onClick: () =>
                    v.resource === "subagent" ? this.confirmDeleteSubagent() : this.confirmDeleteSkill(),
                },
                this.state.saving ? "Deleting…" : "Confirm",
              ),
            ),
          ),
        );
      }

      if (v.resource === "skill") {
        this.body.appendChild(this.renderSkillPlacementCard(v));
      }

      if (v.editing) {
        const ta = el("textarea", {
          class: "mx-editor",
          "aria-label": "Markdown content",
          onInput: (e) => {
            v.draft = e.target.value;
          },
        });
        ta.value = v.draft;
        this.body.appendChild(ta);
      } else {
        this.body.appendChild(renderMarkdown(v.draft));
      }
    }

    renderNewForm() {
      const v = this.state.view;
      const isSkill = v.resource === "skill";
      const isGithub = isSkill && v.mode !== "write";
      const backBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          onClick: () => {
            this._detailReqSeq++;
            this.state.detailLoading = false;
            this.state.view = { kind: "list" };
            this.setBanner(null, null);
            this.renderBody();
          },
        },
        "← Back",
      );

      const primaryBtn = isGithub
        ? el(
            "button",
            {
              type: "button",
              class: "mx-btn primary",
              disabled: this.state.importingGithub,
              onClick: () => this.submitGithubImport(),
            },
            this.state.importingGithub ? "Importing…" : "Import",
          )
        : el(
            "button",
            {
              type: "button",
              class: "mx-btn primary",
              disabled: this.state.saving,
              onClick: () => this.saveActiveItem(),
            },
            this.state.saving ? "Saving…" : "Save",
          );

      const modeSwitcher = isSkill
        ? el(
            "div",
            { class: "mx-seg", role: "tablist", "aria-label": "Add skill mode" },
            el(
              "button",
              {
                type: "button",
                role: "tab",
                "aria-selected": isGithub ? "true" : "false",
                class: isGithub ? "active" : "",
                onClick: () => {
                  v.mode = "github";
                  this.setBanner(null, null);
                  this.renderBody();
                },
              },
              "Import from GitHub",
            ),
            el(
              "button",
              {
                type: "button",
                role: "tab",
                "aria-selected": !isGithub ? "true" : "false",
                class: !isGithub ? "active" : "",
                onClick: () => {
                  v.mode = "write";
                  this.setBanner(null, null);
                  this.renderBody();
                },
              },
              "Write a skill",
            ),
          )
        : null;

      const newTitle = isSkill
        ? "Add skill"
        : v.resource === "subagent"
          ? "New subagent"
          : "New memory note";
      this.body.appendChild(
        el(
          "div",
          { class: "mx-detail-head" },
          el("div", { class: "mx-detail-bar" }, backBtn, primaryBtn),
          el("h2", { class: "mx-detail-title" }, newTitle),
          modeSwitcher,
        ),
      );

      const discoveredProjects = this.getDiscoveredProjects();

      if (isGithub) {
        const repoInput = el("input", {
          type: "text",
          class: "mx-input",
          placeholder: "owner/repo or https://github.com/owner/repo",
          value: v.repo || "",
          disabled: this.state.importingGithub,
          onInput: (e) => {
            v.repo = e.target.value;
          },
          onKeydown: (e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              this.submitGithubImport();
            }
          },
        });
        this.body.appendChild(
          el(
            "div",
            { class: "mx-form-row" },
            el("label", { class: "mx-label" }, "GitHub repository"),
            repoInput,
            el(
              "div",
              { class: "mx-help" },
              "Paste owner/repo, a GitHub repo URL, or a folder URL. Every file is verified and scanned.",
            ),
          ),
        );

        const scopeSelect = el(
          "select",
          {
            class: "mx-input",
            "aria-label": "Target scope",
            disabled: this.state.importingGithub,
            onChange: (e) => {
              v.target = e.target.value;
              this.renderBody();
            },
          },
          el("option", { value: "private", selected: (v.target || "private") === "private" }, "Global (all projects)"),
          ...discoveredProjects.map((p) =>
            el("option", { value: p, selected: v.target === p }, `Project: ${p}`),
          ),
          el("option", { value: "__custom__", selected: v.target === "__custom__" }, "Other registered project…"),
        );
        this.body.appendChild(
          el("div", { class: "mx-form-row" }, el("label", { class: "mx-label" }, "Target scope"), scopeSelect),
        );

        if (v.target === "__custom__") {
          const customInput = el("input", {
            type: "text",
            class: "mx-input",
            placeholder: "registered-project-slug",
            value: v.customTarget || "",
            disabled: this.state.importingGithub,
            onInput: (e) => {
              v.customTarget = e.target.value;
            },
          });
          this.body.appendChild(
            el("div", { class: "mx-form-row" }, el("label", { class: "mx-label" }, "Project slug"), customInput),
          );
        }

        const refInput = el("input", {
          type: "text",
          class: "mx-input",
          placeholder: "Default branch (optional)",
          value: v.gitRef || "",
          disabled: this.state.importingGithub,
          onInput: (e) => {
            v.gitRef = e.target.value;
          },
        });
        this.body.appendChild(
          el("div", { class: "mx-form-row" }, el("label", { class: "mx-label" }, "Branch, tag, or commit (optional)"), refInput),
        );

        const namesInput = el("input", {
          type: "text",
          class: "mx-input",
          placeholder: "Comma-separated skill names (leave blank for all)",
          value: v.namesText || "",
          disabled: this.state.importingGithub,
          onInput: (e) => {
            v.namesText = e.target.value;
          },
        });
        this.body.appendChild(
          el("div", { class: "mx-form-row" }, el("label", { class: "mx-label" }, "Filter skill names (optional)"), namesInput),
        );
        return;
      }

      if (isSkill) {
        const writeScopeSelect = el(
          "select",
          {
            class: "mx-input",
            "aria-label": "Skill scope",
            onChange: (e) => {
              v.scope = e.target.value;
            },
          },
          el("option", { value: "private", selected: (v.scope || "private") === "private" }, "Global (all projects)"),
          ...discoveredProjects.map((p) =>
            el("option", { value: p, selected: v.scope === p }, `Project: ${p}`),
          ),
        );
        this.body.appendChild(
          el("div", { class: "mx-form-row" }, el("label", { class: "mx-label" }, "Scope"), writeScopeSelect),
        );
      }

      const nameInput = el("input", {
        type: "text",
        class: "mx-input",
        placeholder: isSkill
          ? "lowercase-skill-slug"
          : v.resource === "subagent"
            ? "code-reviewer"
            : "note-slug",
        value: v.name,
        onInput: (e) => {
          v.name = e.target.value;
        },
      });
      this.body.appendChild(
        el("div", { class: "mx-form-row" }, el("label", { class: "mx-label" }, "Name"), nameInput),
      );

      const ta = el("textarea", {
        class: "mx-editor",
        "aria-label": "Markdown content",
        onInput: (e) => {
          v.draft = e.target.value;
        },
      });
      ta.value = v.draft;
      this.body.appendChild(
        el("div", { class: "mx-form-row", style: { flex: "1" } }, el("label", { class: "mx-label" }, "Content"), ta),
      );
    }

    async saveActiveItem() {
      const v = this.state.view;
      if (this.state.saving) return;
      this.setBanner(null, null);

      if (v.kind === "new") {
        const slug = String(v.name || "").trim();
        if (!slug) {
          this.setBanner("error", "Enter a name before saving.");
          return;
        }
        const meta = parseFrontmatterMeta(v.draft);
        this.state.saving = true;
        this.renderBody();
        try {
          if (v.resource === "skill") {
            const scope = v.scope || "private";
            await api(`/skills/${encodeURIComponent(scope)}/${encodeURIComponent(slug)}`, {
              method: "PUT",
              body: JSON.stringify({ content: v.draft }),
            });
            if (this.state.items.skills && Array.isArray(this.state.items.skills.skills)) {
              const existing = this.findSkillSummary(scope, slug);
              if (existing) {
                if (meta.description) existing.description = meta.description;
              } else {
                this.state.items.skills.skills.push({
                  name: slug,
                  scope,
                  description: meta.description || "",
                  placement: { agents_off: [], only_projects: null },
                });
              }
              this.state.items.skills.count = this.state.items.skills.skills.length;
            }
            const detailData = { scope, name: slug, content: v.draft };
            this.setDetailCache(`skill:${scope}:${slug}`, detailData);
            this.commitTabPatch("skills");
            this.state.view = this.buildSkillDetailView(scope, slug, detailData);
            this.setBanner("ok", "Saved · Syncing to machines.");
            this.loadTab("skills", { background: true, force: true });
          } else if (v.resource === "subagent") {
            await api(`/subagents/${encodeURIComponent(slug)}`, {
              method: "PUT",
              body: JSON.stringify({ content: v.draft }),
            });
            if (this.state.items.subagents && Array.isArray(this.state.items.subagents.subagents)) {
              const existing = this.state.items.subagents.subagents.find((d) => d.name === slug);
              if (existing) {
                if (meta.description) existing.description = meta.description;
                existing.problem = null;
              } else {
                this.state.items.subagents.subagents.push({
                  name: slug,
                  file: `agents/${slug}.md`,
                  description: meta.description || "",
                  fields: [],
                  problem: null,
                });
              }
              this.state.items.subagents.count = this.state.items.subagents.subagents.length;
            }
            const detailData = { name: slug, content: v.draft };
            this.setDetailCache(`subagent:${slug}`, detailData);
            this.commitTabPatch("subagents");
            this.state.view = this.buildSubagentDetailView(slug, detailData);
            this.setBanner("ok", "Saved · Syncing to machines.");
            this.loadTab("subagents", { background: true, force: true });
          } else {
            await api(`/memory/${encodePath(slug)}`, {
              method: "PUT",
              body: JSON.stringify({ content: v.draft }),
            });
            const kind = meta.type || "project";
            const host = meta.host || "all";
            if (this.state.items.memory && Array.isArray(this.state.items.memory.memory)) {
              const existing = this.state.items.memory.memory.find(
                (m) => m.name === slug || m.file === slug,
              );
              if (existing) {
                existing.kind = kind;
                existing.host = host;
                if (meta.description) existing.description = meta.description;
              } else {
                this.state.items.memory.memory.push({
                  name: slug,
                  file: slug,
                  kind,
                  host,
                  description: meta.description || "",
                });
              }
              this.state.items.memory.count = this.state.items.memory.memory.length;
            }
            const detailData = { name: slug, file: slug, kind, content: v.draft };
            this.setDetailCache(`memory:${slug}`, detailData);
            this.commitTabPatch("memory");
            this.state.view = this.buildMemoryDetailView(slug, detailData);
            this.setBanner("ok", "Saved · Syncing to machines.");
            this.loadTab("memory", { background: true, force: true });
          }
          this.refreshStatus();
        } catch (err) {
          this.setBanner("error", err.message);
        } finally {
          this.state.saving = false;
          this.renderBody();
        }
        return;
      }

      if (v.kind !== "detail" || v.readonly) return;
      const meta = parseFrontmatterMeta(v.draft);
      this.state.saving = true;
      this.renderBody();
      try {
        if (v.resource === "skill") {
          await api(`/skills/${encodeURIComponent(v.scope)}/${encodeURIComponent(v.name)}`, {
            method: "PUT",
            body: JSON.stringify({ content: v.draft }),
          });
          const summary = this.findSkillSummary(v.scope, v.name);
          if (summary && meta.description !== undefined) {
            summary.description = meta.description;
          }
          this.commitTabPatch("skills");
          const cacheKey = `skill:${v.scope}:${v.name}`;
          this.setDetailCache(cacheKey, {
            ...(this.detailCache.get(cacheKey) || {}),
            scope: v.scope,
            name: v.name,
            content: v.draft,
          });
          this.loadTab("skills", { background: true, force: true });
        } else if (v.resource === "instruction") {
          await api(`/instructions/${encodeURIComponent(v.scope)}/${encodeURIComponent(v.file)}`, {
            method: "PUT",
            body: JSON.stringify({ content: v.draft }),
          });
          if (
            this.state.items.instructions &&
            Array.isArray(this.state.items.instructions.instructions)
          ) {
            const item = this.state.items.instructions.instructions.find(
              (i) => (i.scope || "global") === v.scope && (i.file || "AGENTS.md") === v.file,
            );
            if (item) {
              item.bytes = utf8ByteLength(v.draft);
            }
          }
          this.commitTabPatch("instructions");
          const cacheKey = `instruction:${v.scope}:${v.file}`;
          this.setDetailCache(cacheKey, {
            ...(this.detailCache.get(cacheKey) || {}),
            scope: v.scope,
            file: v.file,
            content: v.draft,
          });
          this.loadTab("instructions", { background: true, force: true });
        } else if (v.resource === "memory") {
          await api(`/memory/${encodePath(v.name)}`, {
            method: "PUT",
            body: JSON.stringify({ content: v.draft }),
          });
          if (this.state.items.memory && Array.isArray(this.state.items.memory.memory)) {
            const item = this.state.items.memory.memory.find(
              (m) => m.file === v.name || m.name === v.name || m.name === v.title,
            );
            if (item) {
              if (meta.type) item.kind = meta.type;
              if (meta.host) item.host = meta.host;
              if (meta.description !== undefined) item.description = meta.description;
            }
          }
          this.commitTabPatch("memory");
          if (meta.type) v.badge = meta.type;
          const cacheKey = `memory:${v.name}`;
          const nextDetail = {
            ...(this.detailCache.get(cacheKey) || {}),
            name: v.title,
            file: v.name,
            kind: v.badge,
            content: v.draft,
          };
          this.setDetailCache(cacheKey, nextDetail);
          if (v.title && v.title !== v.name) {
            this.setDetailCache(`memory:${v.title}`, nextDetail);
          }
          this.loadTab("memory", { background: true, force: true });
        } else if (v.resource === "subagent") {
          await api(`/subagents/${encodeURIComponent(v.name)}`, {
            method: "PUT",
            body: JSON.stringify({ content: v.draft }),
          });
          if (this.state.items.subagents && Array.isArray(this.state.items.subagents.subagents)) {
            const item = this.state.items.subagents.subagents.find((d) => d.name === v.name);
            if (item) {
              if (meta.description !== undefined) item.description = meta.description;
              item.problem = null;
            }
          }
          this.commitTabPatch("subagents");
          const cacheKey = `subagent:${v.name}`;
          this.setDetailCache(cacheKey, {
            ...(this.detailCache.get(cacheKey) || {}),
            name: v.name,
            content: v.draft,
          });
          this.loadTab("subagents", { background: true, force: true });
        }
        v.content = v.draft;
        v.editing = false;
        this.setBanner("ok", "Saved · Syncing to machines.");
        this.refreshStatus();
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.saving = false;
        this.renderBody();
      }
    }

    async confirmDeleteSkill() {
      const v = this.state.view;
      if (v.kind !== "detail" || v.resource !== "skill" || this.state.saving) return;
      this.state.saving = true;
      this.setBanner(null, null);
      this.renderBody();
      try {
        await api(`/skills/${encodeURIComponent(v.scope)}/${encodeURIComponent(v.name)}`, {
          method: "DELETE",
        });
        if (this.state.items.skills && Array.isArray(this.state.items.skills.skills)) {
          this.state.items.skills.skills = this.state.items.skills.skills.filter(
            (s) => !((s.scope || "private") === v.scope && s.name === v.name),
          );
          this.state.items.skills.count = this.state.items.skills.skills.length;
        }
        this.commitTabPatch("skills");
        const cacheKey = `skill:${v.scope}:${v.name}`;
        this.bumpDetailVersion(cacheKey);
        this.detailCache.delete(cacheKey);
        this.state.view = { kind: "list" };
        this.setBanner("ok", `Deleted "${v.name}".`);
        this.loadTab("skills", { background: true, force: true });
        this.refreshStatus();
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.saving = false;
        this.renderBody();
      }
    }

    async confirmDeleteSubagent() {
      const v = this.state.view;
      if (v.kind !== "detail" || v.resource !== "subagent" || this.state.saving) return;
      this.state.saving = true;
      this.setBanner(null, null);
      this.renderBody();
      try {
        await api(`/subagents/${encodeURIComponent(v.name)}`, {
          method: "DELETE",
        });
        if (this.state.items.subagents && Array.isArray(this.state.items.subagents.subagents)) {
          this.state.items.subagents.subagents = this.state.items.subagents.subagents.filter(
            (d) => d.name !== v.name,
          );
          this.state.items.subagents.count = this.state.items.subagents.subagents.length;
        }
        this.commitTabPatch("subagents");
        const cacheKey = `subagent:${v.name}`;
        this.bumpDetailVersion(cacheKey);
        this.detailCache.delete(cacheKey);
        this.state.view = { kind: "list" };
        this.setBanner("ok", `Deleted subagent "${v.name}".`);
        this.loadTab("subagents", { background: true, force: true });
        this.refreshStatus();
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.saving = false;
        this.renderBody();
      }
    }
  }

  new MixtapeOverlay();
}
