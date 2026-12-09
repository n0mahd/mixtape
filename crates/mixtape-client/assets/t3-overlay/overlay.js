// Mixtape Zero-Fork Overlay for T3 Code (Shadow DOM).
// Loaded via <script type="module" src="/__mixtape__/overlay.js"></script>.
// Talks exclusively to the local loopback API with the per-process ephemeral bearer token.

const API_BASE = "__MIXTAPE_API_BASE__";
const API_TOKEN = "__MIXTAPE_API_TOKEN__";

if (!globalThis.__MIXTAPE_T3_OVERLAY__) {
  globalThis.__MIXTAPE_T3_OVERLAY__ = true;

  const PILL_ICON_KEY = "mixtape-t3-pill-icon";

  const TABS = [
    { id: "skills", label: "Skills", color: "#FF4436" },
    { id: "instructions", label: "Instructions", color: "#FF8A1F" },
    { id: "memory", label: "Memory", color: "#FFB800" },
    { id: "hooks", label: "Hooks", color: "#3DBE7A" },
    { id: "mcp", label: "MCP", color: "#3EC6E0" },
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
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      padding: 12px 14px;
      background: var(--surface-head);
      border-bottom: 1px solid var(--hair);
      flex-shrink: 0;
    }
    .mx-brand {
      display: flex;
      align-items: center;
      gap: 8px;
      min-width: 0;
    }
    .mx-brand-mark {
      width: 24px;
      height: 24px;
      flex: none;
      display: block;
      border-radius: 5px;
      box-shadow: 0 0 0 1px rgba(255, 244, 220, 0.14), 0 1px 2px rgba(0, 0, 0, 0.22);
    }
    .mx-wordmark {
      font-family: var(--display);
      font-weight: 400;
      font-size: 14.5px;
      line-height: 1;
      letter-spacing: 0.04em;
      text-transform: uppercase;
      color: var(--ink);
    }
    .mx-status-chip {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      padding: 3px 8px;
      border-radius: 999px;
      background: var(--well);
      box-shadow: var(--well-shadow);
      font-size: 11px;
      font-weight: 500;
      color: var(--muted);
      white-space: nowrap;
    }
    .mx-header-actions {
      display: flex;
      align-items: center;
      gap: 6px;
      flex-shrink: 0;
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
      display: grid;
      grid-template-columns: repeat(5, 1fr);
      gap: 4px;
      padding: 3px;
      border-radius: 8px;
      background: var(--well);
      box-shadow: var(--well-shadow);
    }
    .mx-tab {
      position: relative;
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 4px;
      padding: 6px 4px 5px;
      border: 1px solid transparent;
      border-radius: 6px;
      background: transparent;
      color: var(--muted);
      font-family: var(--ui);
      font-size: 11.5px;
      font-weight: 600;
      cursor: pointer;
      transition: background 120ms ease, color 120ms ease;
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
      padding: 1px 6px;
      border-radius: 4px;
      background: var(--well);
      color: var(--muted);
      font-family: var(--mono);
      font-size: 10.5px;
      font-weight: 500;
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

    .mx-footer {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      padding: 8px 14px;
      background: var(--surface-head);
      border-top: 1px solid var(--hair);
      flex-shrink: 0;
    }
    .mx-footer-label {
      font-size: 11.5px;
      font-weight: 500;
      color: var(--muted);
    }
    .mx-footer .mx-seg button {
      padding: 3px 9px;
      font-size: 11px;
    }

    @media (prefers-reduced-motion: reduce) {
      .mx-pill, .mx-drawer, .mx-backdrop, .mx-led, .mx-reel-hub {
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

  function statusLabel(st) {
    switch (st) {
      case "synced":
        return "Synced";
      case "syncing":
        return "Syncing…";
      case "needs_attention":
        return "Attention";
      default:
        return "Offline";
    }
  }

  class MixtapeOverlay {
    constructor() {
      this.host = document.createElement("div");
      this.host.id = "mixtape-t3-overlay-host";
      this.shadow = this.host.attachShadow({ mode: "closed" });

      this.state = {
        open: false,
        tab: "skills",
        search: "",
        pillIcon: readPillIconPref(),
        status: {
          state: "offline",
          hub_reachable: false,
          release: null,
          hub_url: "",
          review_count: 0,
          problems: [],
        },
        lastError: null,
        loading: false,
        saving: false,
        syncing: false,
        banner: null, // { kind: "ok"|"error"|"warn", text }
        items: {
          skills: null,
          instructions: null,
          memory: null,
          hooks: null,
          mcp: null,
        },
        view: { kind: "list" }, // "list" | "detail" | "new"
      };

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
      this.pillStripesEl = el(
        "span",
        { class: "mx-stripes", "aria-hidden": "true" },
        TABS.map((t) => el("span", { class: "mx-stripe", style: { background: t.color } })),
      );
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
      this.syncBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          onClick: () => this.triggerSync(),
        },
        "Sync now",
      );
      this.hubLink = el(
        "a",
        {
          class: "mx-btn mx-hidden",
          href: "#",
          target: "_blank",
          rel: "noopener noreferrer",
        },
        "Open Hub ↗",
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

      const header = el(
        "div",
        { class: "mx-header" },
        el(
          "div",
          { class: "mx-brand" },
          cassetteMarkSvg(),
          el("span", { class: "mx-wordmark" }, "MIXTAPE"),
          el("span", { class: "mx-status-chip" }, this.drawerLed, this.drawerStatusText),
        ),
        el("div", { class: "mx-header-actions" }, this.syncBtn, this.hubLink, closeBtn),
      );

      this.tabButtons = {};
      const tabsBar = el(
        "div",
        { class: "mx-tabs", role: "tablist" },
        TABS.map((t) => {
          const btn = el(
            "button",
            {
              type: "button",
              class: "mx-tab",
              role: "tab",
              "aria-selected": t.id === this.state.tab ? "true" : "false",
              onClick: () => this.selectTab(t.id),
            },
            el("span", {
              class: "mx-tab-lamp",
              style: { background: t.color, color: t.color },
            }),
            el("span", null, t.label),
          );
          this.tabButtons[t.id] = btn;
          return btn;
        }),
      );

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
        "+ New",
      );
      this.toolbar = el("div", { class: "mx-toolbar" }, this.searchInput, this.newBtn);
      this.bannerSlot = el("div");
      this.body = el("div", { class: "mx-body" });

      this.iconToggleButtons = {};
      const iconSwitch = el(
        "div",
        { class: "mx-seg", role: "group", "aria-label": "Button icon" },
        [
          { id: "reel", label: "Reel" },
          { id: "stripes", label: "Stripes" },
        ].map((opt) => {
          const btn = el(
            "button",
            {
              type: "button",
              "data-icon-choice": opt.id,
              "aria-pressed": this.state.pillIcon === opt.id ? "true" : "false",
              class: this.state.pillIcon === opt.id ? "active" : "",
              onClick: () => this.setPillIcon(opt.id),
            },
            opt.label,
          );
          this.iconToggleButtons[opt.id] = btn;
          return btn;
        }),
      );
      this.footer = el(
        "div",
        { class: "mx-footer" },
        el("span", { class: "mx-footer-label" }, "Button icon"),
        iconSwitch,
      );

      this.drawer = el(
        "aside",
        {
          class: "mx-drawer mx-hidden",
          role: "dialog",
          "aria-label": "Mixtape",
        },
        el("div", { class: "mx-trim" }),
        header,
        el("div", { class: "mx-tabs-wrap" }, tabsBar),
        this.toolbar,
        this.bannerSlot,
        this.body,
        this.footer,
      );

      this.updatePillIcon();

      this.root.appendChild(this.pill);
      this.root.appendChild(this.backdrop);
      this.root.appendChild(this.drawer);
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
        if (e.key === "Escape" && this.state.open) {
          e.preventDefault();
          this.setOpen(false);
        } else if (e.altKey && !e.ctrlKey && !e.metaKey && e.key.toLowerCase() === "m") {
          e.preventDefault();
          this.setOpen(!this.state.open);
        } else if (
          this.state.open &&
          (e.metaKey || e.ctrlKey) &&
          e.key.toLowerCase() === "s" &&
          (this.state.view.kind === "detail" || this.state.view.kind === "new")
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

    updateStatusUi() {
      const st = this.state.status;
      const stateKey =
        this.state.syncing || st.state === "syncing"
          ? "syncing"
          : st.hub_reachable
            ? "synced"
            : "offline";
      const label = statusLabel(stateKey);

      this.pill.setAttribute("data-state", stateKey);
      this.pillLed.setAttribute("data-state", stateKey);
      this.pillText.textContent = label;
      const reviewCount = Number(st.review_count || 0);
      if (reviewCount > 0) {
        this.pillBadge.textContent = String(reviewCount);
        this.pillBadge.classList.remove("mx-hidden");
      } else {
        this.pillBadge.classList.add("mx-hidden");
      }

      this.drawerLed.setAttribute("data-state", stateKey);
      this.drawerStatusText.textContent =
        st.release && stateKey === "synced" ? `${label} · #${st.release}` : label;

      const safeHub = safeHttpUrl(st.hub_url);
      if (safeHub) {
        this.hubLink.href = safeHub;
        this.hubLink.classList.remove("mx-hidden");
      } else {
        this.hubLink.removeAttribute("href");
        this.hubLink.classList.add("mx-hidden");
      }
      this.syncBtn.disabled = this.state.syncing;
      this.syncBtn.textContent = this.state.syncing ? "Syncing…" : "Sync now";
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

    async triggerSync() {
      if (this.state.syncing) return;
      this.state.syncing = true;
      this.updateStatusUi();
      this.setBanner(null, null);
      try {
        const res = await api("/sync", { method: "POST" });
        if (res && res.status) this.state.status = res.status;
        this.setBanner("ok", "Sync triggered.");
        await this.loadTab(this.state.tab, true);
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.syncing = false;
        this.updateStatusUi();
      }
    }

    setOpen(open) {
      this.state.open = open;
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
        this.refreshStatus();
        this.loadTab(this.state.tab, false);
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
      this.state.tab = tabId;
      this.state.view = { kind: "list" };
      this.state.search = "";
      this.searchInput.value = "";
      this.setBanner(null, null);
      for (const [id, btn] of Object.entries(this.tabButtons)) {
        btn.setAttribute("aria-selected", id === tabId ? "true" : "false");
      }
      this.updateToolbar();
      this.loadTab(tabId, false);
    }

    updateToolbar() {
      const showToolbar = this.state.view.kind === "list";
      this.toolbar.classList.toggle("mx-hidden", !showToolbar);
      const canCreate = this.state.tab === "skills" || this.state.tab === "memory";
      this.newBtn.classList.toggle("mx-hidden", !canCreate);
      this.newBtn.textContent = this.state.tab === "skills" ? "+ New skill" : "+ New note";
    }

    async loadTab(tabId, force) {
      if (!force && this.state.items[tabId] !== null) {
        this.renderBody();
        return;
      }
      this.state.loading = true;
      this.renderBody();
      try {
        const data = await api(`/${tabId}`);
        this.state.items[tabId] = data;
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.loading = false;
        this.renderBody();
      }
    }

    activeTabColor() {
      const t = TABS.find((x) => x.id === this.state.tab);
      return t ? t.color : "#3EC6E0";
    }

    renderBody() {
      this.updateToolbar();
      this.body.textContent = "";
      this.body.style.setProperty("--tab-color", this.activeTabColor());

      if (this.state.loading && this.state.view.kind === "list") {
        this.body.appendChild(el("div", { class: "mx-empty" }, "Loading…"));
        return;
      }

      if (this.state.view.kind === "detail") {
        this.renderDetail();
        return;
      }
      if (this.state.view.kind === "new") {
        this.renderNewForm();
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
      }
    }

    matchesSearch(...fields) {
      const q = this.state.search.trim().toLowerCase();
      if (!q) return true;
      return fields.some((f) => String(f || "").toLowerCase().includes(q));
    }

    renderSkillsList() {
      const data = this.state.items.skills;
      const list = (data && data.skills) || [];
      const filtered = list.filter((s) => this.matchesSearch(s.name, s.scope, s.description));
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
          filtered.map((s) =>
            el(
              "button",
              {
                type: "button",
                class: "mx-card",
                onClick: () => this.openSkill(s.scope || "private", s.name),
              },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, s.name),
                el("span", { class: "mx-chip" }, s.scope === "private" ? "global" : s.scope),
              ),
              s.description ? el("div", { class: "mx-card-desc" }, s.description) : null,
            ),
          ),
        ),
      );
    }

    renderInstructionsList() {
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
      const data = this.state.items.memory;
      const list = (data && data.memory) || [];
      const filtered = list.filter((m) =>
        this.matchesSearch(m.name, m.description, m.kind, m.host, m.file),
      );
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
                "a",
                { class: "mx-btn", href: hubUrl, target: "_blank", rel: "noopener noreferrer" },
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

    renderMcpList() {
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
                "a",
                { class: "mx-btn", href: hubUrl, target: "_blank", rel: "noopener noreferrer" },
                "Open in Hub ↗",
              )
            : null,
        ),
      );
      if (!data) {
        this.body.appendChild(el("div", { class: "mx-empty" }, "No MCP servers loaded."));
        return;
      }
      const combined = [];
      if (data.builtin) combined.push(data.builtin);
      for (const s of data.gateway || []) combined.push(s);
      for (const s of data.local || []) combined.push(s);

      const filtered = combined.filter((s) => this.matchesSearch(s.name, s.kind, s.description));
      if (!filtered.length) {
        this.body.appendChild(el("div", { class: "mx-empty" }, "No matching MCP servers."));
        return;
      }
      this.body.appendChild(
        el(
          "div",
          { class: "mx-list" },
          filtered.map((s) =>
            el(
              "div",
              { class: "mx-card static" },
              el(
                "div",
                { class: "mx-card-top" },
                el("span", { class: "mx-card-name" }, s.name),
                el("span", { class: "mx-chip" }, s.kind || "mcp"),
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
                ...(s.key_names || []).map((k) => el("span", { class: "mx-chip" }, `secret: ${k}`)),
              ),
            ),
          ),
        ),
      );
    }

    async openSkill(scope, name, preserveBanner = false) {
      if (!preserveBanner) this.setBanner(null, null);
      this.state.loading = true;
      this.renderBody();
      try {
        const data = await api(`/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`);
        this.state.view = {
          kind: "detail",
          resource: "skill",
          scope: data.scope || scope,
          name: data.name || name,
          title: data.name || name,
          badge: (data.scope || scope) === "private" ? "global" : data.scope || scope,
          content: data.content || "",
          draft: data.content || "",
          editing: false,
          confirmDelete: false,
          readonly: (data.scope || scope) === "public",
        };
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.loading = false;
        this.renderBody();
      }
    }

    async openInstruction(scope, file) {
      this.setBanner(null, null);
      this.state.loading = true;
      this.renderBody();
      try {
        const data = await api(
          `/instructions/${encodeURIComponent(scope)}/${encodeURIComponent(file)}`,
        );
        this.state.view = {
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
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.loading = false;
        this.renderBody();
      }
    }

    async openMemory(name, preserveBanner = false) {
      if (!preserveBanner) this.setBanner(null, null);
      this.state.loading = true;
      this.renderBody();
      try {
        const data = await api(`/memory/${encodePath(name)}`);
        this.state.view = {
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
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.loading = false;
        this.renderBody();
      }
    }

    async openHook(scope, name, hubUrl) {
      this.setBanner(null, null);
      this.state.loading = true;
      this.renderBody();
      try {
        const data = await api(`/hooks/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`);
        this.state.view = {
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
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.loading = false;
        this.renderBody();
      }
    }

    openNewForm() {
      this.setBanner(null, null);
      if (this.state.tab === "skills") {
        this.state.view = {
          kind: "new",
          resource: "skill",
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
      }
      this.renderBody();
    }

    renderDetail() {
      const v = this.state.view;
      const backBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          onClick: () => {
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
                    "a",
                    {
                      class: "mx-btn primary",
                      href: v.hubUrl,
                      target: "_blank",
                      rel: "noopener noreferrer",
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
      if (v.resource === "skill" && !v.readonly && !v.confirmDelete) {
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
        this.body.appendChild(
          el(
            "div",
            { class: "mx-confirm-bar" },
            el("span", null, `Delete skill "${v.name}"?`),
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
                  onClick: () => this.confirmDeleteSkill(),
                },
                this.state.saving ? "Deleting…" : "Confirm",
              ),
            ),
          ),
        );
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
      const backBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn",
          onClick: () => {
            this.state.view = { kind: "list" };
            this.setBanner(null, null);
            this.renderBody();
          },
        },
        "← Back",
      );
      const saveBtn = el(
        "button",
        {
          type: "button",
          class: "mx-btn primary",
          disabled: this.state.saving,
          onClick: () => this.saveActiveItem(),
        },
        this.state.saving ? "Saving…" : "Save",
      );

      this.body.appendChild(
        el(
          "div",
          { class: "mx-detail-head" },
          el("div", { class: "mx-detail-bar" }, backBtn, saveBtn),
          el("h2", { class: "mx-detail-title" }, isSkill ? "New skill" : "New memory note"),
        ),
      );

      const nameInput = el("input", {
        type: "text",
        class: "mx-input",
        placeholder: isSkill ? "lowercase-skill-slug" : "note-slug",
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
        this.state.saving = true;
        this.renderBody();
        try {
          if (v.resource === "skill") {
            await api(`/skills/${encodeURIComponent(v.scope || "private")}/${encodeURIComponent(slug)}`, {
              method: "PUT",
              body: JSON.stringify({ content: v.draft }),
            });
            this.state.items.skills = null;
            this.setBanner("ok", "Saved · Syncing to machines.");
            await this.openSkill(v.scope || "private", slug, true);
          } else {
            await api(`/memory/${encodePath(slug)}`, {
              method: "PUT",
              body: JSON.stringify({ content: v.draft }),
            });
            this.state.items.memory = null;
            this.setBanner("ok", "Saved · Syncing to machines.");
            await this.openMemory(slug, true);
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
      this.state.saving = true;
      this.renderBody();
      try {
        if (v.resource === "skill") {
          await api(`/skills/${encodeURIComponent(v.scope)}/${encodeURIComponent(v.name)}`, {
            method: "PUT",
            body: JSON.stringify({ content: v.draft }),
          });
          this.state.items.skills = null;
        } else if (v.resource === "instruction") {
          await api(`/instructions/${encodeURIComponent(v.scope)}/${encodeURIComponent(v.file)}`, {
            method: "PUT",
            body: JSON.stringify({ content: v.draft }),
          });
          this.state.items.instructions = null;
        } else if (v.resource === "memory") {
          await api(`/memory/${encodePath(v.name)}`, {
            method: "PUT",
            body: JSON.stringify({ content: v.draft }),
          });
          this.state.items.memory = null;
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
        this.state.items.skills = null;
        this.state.view = { kind: "list" };
        this.setBanner("ok", `Deleted "${v.name}".`);
        await this.loadTab("skills", true);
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
