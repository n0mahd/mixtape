// Mixtape Zero-Fork Overlay for T3 Code (Shadow DOM).
// Loaded via <script type="module" src="/__mixtape__/overlay.js"></script>.
// Talks exclusively to the local loopback API with the per-process ephemeral bearer token.

import {
  ALL_TABS,
  MEMORY_KINDS,
  TABS,
  applyReviewBringInLocally,
  blockerKindLabel,
  buildNeedAction,
  buildPreviewGrantUrl,
  buildRouterThreadTarget,
  buildThreadPath,
  checksStateLabel,
  cleanReviewHow,
  combineMcpServers,
  computeAttentionCount,
  computeBrandSlotLayout,
  computeHomeStageLayout,
  computeStatusState,
  computeVisibleTabs,
  createOverlayCache,
  createOverlayClient,
  defaultStatus,
  discoverProjects,
  encodePath,
  extractHubPath,
  formatRelativeTime,
  formatSize,
  formatSubagentRollup,
  groupBoardWork,
  isHashRouterMode,
  matchesSearch,
  normalizeSkillPlacement,
  parseFrontmatterMeta,
  previewFileCandidates,
  removeListItem,
  resolveAgents,
  reviewItemHubPath,
  reviewKindLabel,
  safeHttpUrl,
  safeSerialize,
  skillScopeLabel,
  statusLabel,
  summarizeSkillAgents,
  upsertListItem,
  utf8ByteLength,
} from "/__mixtape__/overlay-core.js";

const API_BASE = "__MIXTAPE_API_BASE__";
const API_TOKEN = "__MIXTAPE_API_TOKEN__";

if (!globalThis.__MIXTAPE_T3_OVERLAY__) {
  globalThis.__MIXTAPE_T3_OVERLAY__ = true;

  const PILL_ICON_KEY = "mixtape-t3-pill-icon";
  const SVG_NS = "http://www.w3.org/2000/svg";

  const client = createOverlayClient({
    baseUrl: API_BASE,
    token: API_TOKEN,
    requestOptions: { mode: "cors", credentials: "omit" },
  });
  const api = (path, options) => client.request(path, options);

  const SHARED_TOKENS_CSS = `
    .mx-root {
      --ground: #F5F2EB;
      --grain: rgba(23, 23, 26, 0.028);
      --surface: #FFFFFF;
      --surface-2: #FAF7F1;
      --surface-head: #FAF7F0;
      --surface-hover: #F5F2EA;
      --well: #EAE5DA;
      --well-shadow: inset 0 1.5px 3px rgba(23, 23, 26, 0.10), 0 1px 0 rgba(255, 255, 255, 0.8);
      --bevel: rgba(255, 255, 255, 0.9);
      --sheet-shadow: inset 0 1px 0 var(--bevel), 0 2px 8px rgba(23, 23, 26, 0.08);
      --ink: #17171A;
      --ink-soft: #3F3C46;
      --muted: #5C5866;
      --hair: #E4E0D7;
      --hair-strong: #CFCAC0;
      --field: #FFFFFF;
      --accent: #1A6F82;
      --accent-soft: rgba(26, 111, 130, 0.10);
      --accent-ink: #135867;
      --problem: #BA2A20;
      --problem-soft: rgba(186, 42, 32, 0.08);
      --warn: #B47A00;
      --warn-ink: #805400;
      --warn-bg: rgba(255, 184, 0, 0.16);
      --warn-border: rgba(180, 122, 0, 0.45);
      --ok: #1D8A52;
      --ok-ink: #14633B;
      --ok-bg: rgba(61, 190, 122, 0.14);
      --preview-ring: rgba(0, 0, 0, 0.09);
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
      --b1: #FF4436; --b2: #FF8A1F; --b3: #FFB800; --b4: #3DBE7A; --b5: #3EC6E0;
      color: var(--ink);
      font-family: var(--ui);
      font-size: 13px;
      line-height: 1.45;
      -webkit-font-smoothing: antialiased;
    }

    .mx-root[data-theme="dark"] {
      --ground: #0D0C10;
      --grain: rgba(255, 244, 220, 0.028);
      --surface: #18171D;
      --surface-2: #141318;
      --surface-head: #1F1E25;
      --surface-hover: #22212A;
      --well: #09080C;
      --well-shadow: inset 0 1.5px 4px rgba(0, 0, 0, 0.7), 0 1px 0 rgba(255, 244, 220, 0.04);
      --bevel: rgba(255, 244, 220, 0.085);
      --sheet-shadow: inset 0 1px 0 var(--bevel), 0 6px 18px rgba(0, 0, 0, 0.48);
      --ink: #EDEAE4;
      --ink-soft: #C5C0C9;
      --muted: #A29DAA;
      --hair: #2B2930;
      --hair-strong: #3C3943;
      --field: #131217;
      --accent: #3EC6E0;
      --accent-soft: rgba(62, 198, 224, 0.12);
      --accent-ink: #8CD9E9;
      --problem: #FF6B60;
      --problem-soft: rgba(255, 107, 96, 0.12);
      --warn: #FFB800;
      --warn-ink: #F5C342;
      --warn-bg: rgba(255, 184, 0, 0.14);
      --warn-border: rgba(255, 203, 71, 0.45);
      --ok: #3DBE7A;
      --ok-ink: #6CDCA0;
      --ok-bg: rgba(61, 190, 122, 0.14);
      --preview-ring: rgba(255, 255, 255, 0.10);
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

    *, *::before, *::after { box-sizing: border-box; }
    .mx-hidden { display: none !important; }
    @keyframes mx-pulse { 0%, 100% { opacity: 1; } 50% { opacity: 0.35; } }

    .mx-trim {
      height: 3px;
      width: 100%;
      flex-shrink: 0;
      background: linear-gradient(90deg, var(--b1) 0 20%, var(--b2) 20% 40%, var(--b3) 40% 60%, var(--b4) 60% 80%, var(--b5) 80% 100%);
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
    .mx-btn:hover:not(:disabled) { background: var(--key-bg-hover); }
    .mx-btn:active:not(:disabled) { transform: translateY(1px); box-shadow: var(--key-active-shadow); }
    .mx-btn:disabled { opacity: 0.55; cursor: default; }
    .mx-btn.primary {
      background: var(--btn-ink-bg);
      color: var(--btn-ink-fg);
      border-color: var(--btn-ink-border);
      box-shadow: var(--btn-ink-shadow);
    }
    .mx-btn.primary:hover:not(:disabled) { background: var(--btn-ink-hover); }
    .mx-btn.danger { color: var(--problem); border-color: rgba(186, 42, 32, 0.45); }
    .mx-btn.danger-solid { background: #C62F24; color: #FFFFFF; border-color: #9A2017; }
    .mx-btn.icon { width: 28px; padding: 0; font-size: 15px; }
    .mx-btn.sm { height: 24px; padding: 0 8px; font-size: 11px; }
    .mx-btn.ghost {
      background: transparent; border-color: transparent; box-shadow: none;
      color: var(--muted); padding: 0 8px;
    }
    .mx-btn.ghost:hover:not(:disabled) { color: var(--ink); background: var(--surface-hover); }

    .mx-input {
      width: 100%; height: 30px; padding: 0 10px; border-radius: 6px;
      border: 1px solid var(--hair-strong); background: var(--field); color: var(--ink);
      font-family: var(--ui); font-size: 12.5px; outline: none;
    }
    .mx-input:focus { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
    .mx-empty { padding: 28px 16px; text-align: center; color: var(--muted); font-size: 12.5px; }
    .mx-readonly-note {
      display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 8px 10px;
      border-radius: 6px; background: var(--surface-head); border: 1px solid var(--hair); font-size: 12px; color: var(--muted);
    }
    .mx-meta-quiet { font: 500 10.5px/1 var(--ui); color: var(--muted); white-space: nowrap; }
    .mx-meta-mono { font: 500 10.5px/1 var(--mono); color: var(--muted); white-space: nowrap; }
  `;

  const BRAND_DOC_STYLE_CSS = `
    a[aria-label="T3 Code home"] {
      position: relative !important;
      display: inline-flex !important;
      align-items: center !important;
      flex: 0 1 var(--mx-home-brand-w, 80px) !important;
      width: auto !important;
      min-width: 0 !important;
      max-width: 100% !important;
      overflow: hidden !important;
      color: transparent !important;
    }
    a[aria-label="T3 Code home"] > *,
    a[aria-label="T3 Code home"] svg {
      opacity: 0 !important;
      pointer-events: none !important;
    }
    [data-slot="sidebar-wrapper"][data-sidebar-state="collapsed"]:not([data-sidebar-drag-state="expanded"]) {
      --workspace-titlebar-content-left: calc(
        var(--workspace-controls-left, 10px) +
        var(--workspace-titlebar-control-size, 28px) +
        6px +
        var(--mx-home-brand-compact-w, 80px) +
        8px
      ) !important;
    }
  `;

  const BRAND_HOST_CSS = `
    :host {
      all: initial;
      position: fixed;
      inset: 0;
      pointer-events: none;
      z-index: 55;
      font-family: "Inter", system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }
    ${SHARED_TOKENS_CSS}

    .mx-home-brand {
      position: fixed;
      left: var(--mx-brand-left, 50px);
      top: var(--mx-brand-top, 13px);
      height: 26px;
      min-width: 0;
      max-width: var(--mx-brand-max-w, calc(100vw - 16px));
      padding: 0 5px 0 4px;
      border-radius: 6px;
      border: 1px solid transparent;
      background: transparent;
      color: var(--ink);
      display: inline-flex;
      align-items: center;
      gap: 3.5px;
      overflow: hidden;
      cursor: pointer;
      user-select: none;
      white-space: nowrap;
      pointer-events: auto;
      -webkit-app-region: no-drag;
      app-region: no-drag;
      transition: background 120ms ease, border-color 120ms ease, box-shadow 120ms ease;
    }
    .mx-home-brand[data-mode="collapsed"] {
      background: var(--dock-bg);
      border-color: var(--dock-border);
      padding: 0 5px 0 4px;
    }
    .mx-home-brand:hover {
      background: var(--dock-bg-hover);
      border-color: var(--dock-border-hover);
    }
    .mx-home-brand:active {
      background: var(--dock-bg-active);
    }
    .mx-home-brand:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
    .mx-home-brand[data-has-needs="true"] {
      padding: 0 5px 0 3.5px;
      gap: 3px;
    }
    .mx-home-brand[data-has-needs="true"]:not([data-active="true"]) {
      border-color: var(--warn-border);
      background: var(--warn-bg);
    }
    .mx-home-brand[data-active="true"] {
      background: var(--surface);
      border-color: var(--accent);
      box-shadow: var(--sheet-shadow);
    }
    .mx-home-brand-mark {
      width: 15px;
      height: 15px;
      display: block;
      flex-shrink: 0;
      border-radius: 3.5px;
      box-shadow: 0 0 0 1px rgba(255, 244, 220, 0.14), 0 1px 2px rgba(0, 0, 0, 0.22);
    }
    .mx-home-brand-word {
      font-family: var(--display);
      font-weight: 400;
      font-size: 9.5px;
      line-height: 1;
      letter-spacing: 0.01em;
      text-transform: uppercase;
      color: var(--ink);
      min-width: 0;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .mx-home-brand-needs {
      display: inline-flex;
      align-items: center;
      gap: 2.5px;
      padding-left: 0;
      flex-shrink: 0;
    }
    .mx-home-brand-dot {
      width: 5px;
      height: 5px;
      border-radius: 50%;
      background: var(--warn);
      flex-shrink: 0;
    }
    .mx-home-brand-count {
      font: 700 9.5px/1 var(--mono);
      font-variant-numeric: tabular-nums;
      color: var(--warn-ink);
    }
    @media (prefers-reduced-motion: reduce) {
      .mx-home-brand { transition: none !important; }
    }
  `;

  const HOME_HOST_CSS = `
    :host {
      all: initial;
      position: fixed;
      inset: 0;
      pointer-events: none;
      z-index: 35;
      font-family: "Inter", system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }
    ${SHARED_TOKENS_CSS}

    .mx-home-stage {
      position: fixed;
      left: var(--mx-stage-left, 0px);
      top: var(--mx-stage-top, 0px);
      width: var(--mx-stage-width, 100vw);
      height: var(--mx-stage-height, 100vh);
      pointer-events: auto;
      display: flex;
      flex-direction: column;
      overflow: hidden;
      background: radial-gradient(var(--grain) 1px, transparent 1px), var(--ground);
      background-size: 5px 5px;
    }
    .mx-home-stage > .mx-trim {
      position: absolute;
      top: 0;
      left: 0;
      right: 0;
      z-index: 2;
      pointer-events: none;
    }

    .mx-home-topbar {
      position: relative;
      height: var(--mx-stage-topbar-h, 52px);
      min-height: var(--mx-stage-topbar-h, 52px);
      flex-shrink: 0;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      padding: 0 var(--mx-stage-pad-right, 160px) 0 var(--mx-stage-pad-left, 24px);
      background: var(--surface-head);
      border-bottom: 1px solid var(--hair);
      -webkit-app-region: drag;
      app-region: drag;
    }
    .mx-home-topbar button, .mx-home-topbar a, .mx-home-topbar input, .mx-home-topbar .mx-filter-bar {
      -webkit-app-region: no-drag;
      app-region: no-drag;
    }

    .mx-board-title-wrap { display: flex; align-items: center; gap: 9px; min-width: 0; overflow: hidden; }
    .mx-board-dash { width: 14px; height: 4.5px; border-radius: 2px; background: var(--b5); flex-shrink: 0; }
    .mx-board-title {
      font-family: var(--display); font-weight: 400; font-size: 14px; line-height: 1;
      letter-spacing: 0.04em; text-transform: uppercase; color: var(--ink); flex-shrink: 0;
    }
    .mx-board-sub {
      font: 500 11px/1 var(--mono); color: var(--muted);
      white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
    }
    .mx-board-controls {
      display: flex; align-items: center; gap: 7px; flex-shrink: 0;
    }
    .mx-filter-bar {
      display: inline-flex; align-items: center; gap: 2px; padding: 2px;
      border-radius: 7px; background: var(--well); box-shadow: var(--well-shadow);
    }
    .mx-filter-btn {
      appearance: none; border: 1px solid transparent; background: transparent;
      color: var(--muted); font: 600 11px/1 var(--ui); padding: 4px 8px;
      border-radius: 5px; cursor: pointer; white-space: nowrap;
      transition: background 110ms ease, color 110ms ease, border-color 110ms ease;
    }
    .mx-filter-btn:hover { color: var(--ink); }
    .mx-filter-btn[aria-pressed="true"] {
      background: var(--surface); border-color: var(--hair-strong); color: var(--ink);
      box-shadow: var(--sheet-shadow);
    }

    .mx-home-scroll {
      flex: 1;
      min-height: 0;
      overflow-y: auto;
      overflow-x: hidden;
      padding: 24px 28px 40px;
    }
    .mx-home-canvas {
      width: 100%;
      max-width: 900px;
      margin: 0 auto;
      display: flex;
      flex-direction: column;
      gap: 20px;
    }
    .mx-canvas-filter-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      flex-wrap: wrap;
    }

    .mx-b-section { display: flex; flex-direction: column; gap: 9px; }
    .mx-sec-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
    .mx-sec-label {
      font: 700 10.5px/1 var(--ui); letter-spacing: 0.07em; text-transform: uppercase;
      color: var(--muted); display: inline-flex; align-items: center; gap: 7px;
    }
    .mx-sec-right { display: inline-flex; align-items: center; gap: 4px; }
    .mx-sec-action {
      appearance: none; border: 1px solid transparent; background: transparent;
      font: 500 11.5px/1 var(--ui); color: var(--muted); cursor: pointer;
      padding: 4px 7px; border-radius: 5px;
    }
    .mx-sec-action:hover:not(:disabled) { color: var(--ink); background: var(--surface-hover); }
    .mx-sec-action:disabled { opacity: 0.4; cursor: default; }

    .mx-b-led { width: 7px; height: 7px; border-radius: 50%; display: inline-block; flex-shrink: 0; }
    .mx-b-led.live { background: var(--ok); }
    .mx-b-led.pulse { background: var(--accent); animation: mx-pulse 2s ease-in-out infinite; }
    .mx-b-led.warn { background: var(--warn); }
    .mx-b-led.err { background: var(--problem); }
    .mx-b-led.idle { background: var(--muted); opacity: 0.45; }
    .mx-b-led.merged {
      background: transparent; border: 1.5px solid var(--accent);
      box-shadow: inset 0 -2.5px 0 var(--accent);
    }

    /* Stacked Needs You Deck */
    .mx-deck-wrap { position: relative; padding-bottom: 14px; }
    .mx-deck-wrap.one, .mx-deck-wrap.spread { padding-bottom: 0; }
    .mx-deck-wrap.two { padding-bottom: 8px; }
    .mx-deck-peek-1, .mx-deck-peek-2 {
      position: absolute; left: 18px; right: 18px; bottom: 0; height: 18px;
      border-radius: 10px; background: var(--surface-2); border: 1px solid var(--hair);
      pointer-events: none;
    }
    .mx-deck-peek-1 {
      left: 9px; right: 9px; bottom: 6px;
      background: var(--surface); border-color: var(--hair-strong); opacity: 0.85;
    }
    .mx-deck-wrap.one .mx-deck-peek-1,
    .mx-deck-wrap.one .mx-deck-peek-2,
    .mx-deck-wrap.spread .mx-deck-peek-1,
    .mx-deck-wrap.spread .mx-deck-peek-2,
    .mx-deck-wrap.two .mx-deck-peek-2 { display: none; }

    .mx-needs-stack { display: flex; flex-direction: column; gap: 12px; position: relative; z-index: 2; }
    .mx-need-card {
      background: var(--surface); border: 1px solid var(--hair-strong); border-radius: 10px;
      padding: 15px 17px; box-shadow: var(--sheet-shadow);
      display: flex; flex-direction: column; gap: 10px;
    }
    .mx-need-meta {
      display: flex; align-items: center; justify-content: space-between; gap: 8px;
      font: 500 11.5px/1.2 var(--ui); color: var(--muted);
    }
    .mx-need-meta-left { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; min-width: 0; }
    .mx-need-meta strong { color: var(--ink-soft); font-weight: 600; }
    .mx-meta-host {
      font: 600 10px/1 var(--mono); color: var(--accent-ink); background: var(--accent-soft);
      padding: 3px 6px; border-radius: 5px; white-space: nowrap; flex-shrink: 0;
    }
    .mx-need-title {
      font: 600 14.5px/1.35 var(--ui); color: var(--ink); letter-spacing: -0.012em;
      overflow-wrap: anywhere;
    }
    .mx-need-note {
      font: 400 12.5px/1.5 var(--ui); color: var(--muted); margin-top: -2px;
      display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden;
      overflow-wrap: anywhere;
    }
    .mx-need-actions { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; margin-top: 2px; }
    .mx-inline-reply { display: flex; align-items: center; gap: 7px; width: 100%; }
    .mx-inline-reply .mx-input { flex: 1; min-width: 0; height: 30px; font-size: 12.5px; }
    .mx-kbd {
      display: inline-flex; align-items: center; justify-content: center;
      min-width: 16px; height: 16px; padding: 0 4px; border-radius: 3.5px;
      font: 700 9.5px/1 var(--mono); background: rgba(128, 128, 140, 0.22); color: inherit; opacity: 0.85;
    }

    .mx-calm-banner {
      background: var(--surface); border: 1px solid var(--hair); border-radius: 10px;
      padding: 15px 17px; display: flex; align-items: center; justify-content: space-between;
      gap: 10px; box-shadow: var(--sheet-shadow);
    }
    .mx-calm-left {
      display: flex; align-items: center; gap: 10px; font: 500 13px/1.3 var(--ui); color: var(--ink-soft);
    }

    /* Sandboxed HTML Render & Image Preview */
    .mx-render-preview {
      position: relative; border-radius: 8px; overflow: hidden;
      background: var(--well); border: 1px solid var(--hair-strong);
      transition: border-color 140ms ease;
    }
    .mx-render-preview::after {
      content: ""; position: absolute; inset: 0; border-radius: inherit;
      box-shadow: inset 0 0 0 1px var(--preview-ring); pointer-events: none;
    }
    .mx-render-preview:hover { border-color: var(--accent); }
    .mx-render-bar {
      display: flex; align-items: center; justify-content: space-between; gap: 8px;
      padding: 6px 10px; background: var(--surface-head); border-bottom: 1px solid var(--hair);
      font: 600 11px/1 var(--ui); color: var(--ink-soft);
    }
    .mx-render-bar-left {
      display: inline-flex; align-items: center; gap: 6px; min-width: 0;
      overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    }
    .mx-render-expand {
      appearance: none; border: 0; background: transparent; padding: 2px 5px; border-radius: 4px;
      font: 600 11px/1 var(--ui); color: var(--accent-ink); cursor: pointer; flex-shrink: 0;
    }
    .mx-render-expand:hover { background: var(--accent-soft); }
    .mx-preview-frame {
      display: block; width: 100%; border: 0; background: var(--surface);
    }
    .mx-preview-img {
      display: block; width: 100%; max-height: 240px; object-fit: contain; background: var(--well);
      cursor: pointer;
    }
    .mx-preview-placeholder {
      padding: 20px 14px; text-align: center; font: 500 11.5px/1.3 var(--ui); color: var(--muted);
      display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 8px;
    }

    /* Zero-pill Workstream & Thread Sheets */
    .mx-ws-sheet {
      background: var(--surface); border: 1px solid var(--hair); border-radius: 10px;
      overflow: hidden; box-shadow: var(--sheet-shadow);
    }
    .mx-ws-row-wrap { border-bottom: 1px solid var(--hair); }
    .mx-ws-row-wrap:last-child { border-bottom: none; }
    .mx-ws-row {
      width: 100%; border: 0; background: transparent; color: inherit; text-align: left;
      display: flex; align-items: center; gap: 10px; padding: 10px 15px; cursor: pointer;
      font-family: var(--ui); transition: background 100ms ease;
    }
    .mx-ws-row:hover { background: var(--surface-hover); }
    .mx-ws-row.failed { background: var(--problem-soft); }
    .mx-ws-row.merged .mx-ws-title { color: var(--ink-soft); }
    .mx-ws-main {
      flex: 1; min-width: 0; display: flex; align-items: baseline; gap: 7px;
      overflow: hidden;
    }
    .mx-ws-proj {
      font: 600 11.5px/1.2 var(--ui); color: var(--muted); flex-shrink: 0;
    }
    .mx-ws-title {
      flex: 1; min-width: 0; font: 500 12.5px/1.35 var(--ui); color: var(--ink);
      overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    }
    .mx-ws-right { display: inline-flex; align-items: center; gap: 9px; flex-shrink: 0; }
    .mx-meta-ok { font: 600 11px/1 var(--ui); color: var(--ok-ink); white-space: nowrap; }
    .mx-meta-warn { font: 600 11px/1 var(--ui); color: var(--warn-ink); white-space: nowrap; }
    .mx-meta-err { font: 600 11px/1 var(--ui); color: var(--problem); white-space: nowrap; }
    .mx-meta-preview {
      display: inline-flex; align-items: center; gap: 3px;
      font: 600 10.5px/1 var(--ui); color: var(--ink-soft);
      background: var(--surface-head); border: 1px solid var(--hair-strong);
      padding: 3px 7px; border-radius: 5px; cursor: pointer; white-space: nowrap;
    }
    .mx-meta-preview:hover { border-color: var(--accent); color: var(--ink); }

    .mx-ws-detail {
      padding: 2px 15px 13px 32px; display: flex; flex-direction: column; gap: 8px;
      font: 400 12px/1.5 var(--ui); color: var(--muted);
    }
    .mx-ws-detail-meta {
      display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
      font: 500 11px/1.3 var(--mono); color: var(--muted);
    }
    .mx-ws-detail-snippet {
      color: var(--ink-soft); font: 400 12px/1.5 var(--ui); overflow-wrap: anywhere;
    }
    .mx-ws-detail-actions { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }

    /* Quiet collapsible Done (recent) sheet */
    .mx-quiet-sheet {
      background: var(--surface); border: 1px solid var(--hair); border-radius: 10px;
      box-shadow: var(--sheet-shadow); overflow: hidden;
    }
    .mx-quiet-toggle {
      width: 100%; border: 0; background: transparent; color: var(--muted);
      padding: 10px 15px; display: flex; align-items: center; justify-content: space-between;
      cursor: pointer; font: 700 10.5px/1 var(--ui); letter-spacing: 0.07em; text-transform: uppercase;
    }
    .mx-quiet-toggle:hover { color: var(--ink); background: var(--surface-hover); }
    .mx-done-list {
      border-top: 1px solid var(--hair); padding: 9px 15px 11px;
      display: flex; flex-direction: column; gap: 8px;
    }
    .mx-done-row {
      display: flex; align-items: center; gap: 8px; font: 400 12px/1.35 var(--ui); color: var(--ink-soft);
    }
    .mx-done-ck { color: var(--ok-ink); font-weight: 700; flex-shrink: 0; }
    .mx-done-title { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .mx-done-link {
      font: 500 11px/1 var(--mono); color: var(--accent-ink); text-decoration: none; flex-shrink: 0;
    }
    .mx-done-link:hover { text-decoration: underline; }
    .mx-done-age { font: 500 11px/1 var(--ui); color: var(--muted); flex-shrink: 0; }

    /* Dedicated Home Confirmation Toast Slot (sibling outside .mx-home-canvas) */
    .mx-board-toast-slot {
      position: absolute; left: 28px; right: 28px; bottom: 16px; z-index: 10;
      display: flex; justify-content: center; pointer-events: none;
    }
    .mx-board-toast {
      width: 100%; max-width: 900px; pointer-events: auto;
      display: flex; align-items: center; justify-content: space-between; gap: 8px;
      padding: 8px 12px; border-radius: 8px;
      background: var(--surface-head); border: 1px solid var(--accent);
      box-shadow: 0 8px 24px rgba(0, 0, 0, 0.28);
      font: 500 12px/1.25 var(--ui); color: var(--ink);
    }
    .mx-board-toast.error { border-color: var(--problem); color: var(--problem); }

    @media (prefers-reduced-motion: reduce) {
      .mx-b-led, .mx-btn, .mx-filter-btn, .mx-ws-row { transition: none !important; animation: none !important; }
    }
  `;

  const CSS = `
    :host {
      all: initial;
      position: fixed;
      inset: 0;
      pointer-events: none;
      z-index: 2147483000;
      font-family: "Inter", system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }

    ${SHARED_TOKENS_CSS}

    /* Header-Docked Mixtape Toolbar Button (flush inside T3 Code's topbar, non-floating, non-draggable) */
    .mx-pill, .mx-backdrop, .mx-drawer, .mx-lightbox {
      pointer-events: auto;
      -webkit-app-region: no-drag;
      app-region: no-drag;
      position: fixed;
    }
    .mx-pill {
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
    .mx-pill[data-compact="true"] { padding: 0 6px; gap: 5px; }
    .mx-pill[data-compact="true"] .mx-pill-label { display: none; }
    .mx-pill:hover { background: var(--dock-bg-hover); border-color: var(--dock-border-hover); }
    .mx-pill:active { background: var(--dock-bg-active); }
    .mx-pill:focus-visible, .mx-status-chip:focus-visible, .mx-icon-opt:focus-visible, .mx-switch:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
    .mx-root[data-open="true"] .mx-pill { opacity: 0; visibility: hidden; pointer-events: none; }

    .mx-pill-icon { display: inline-flex; align-items: center; justify-content: center; flex-shrink: 0; }
    .mx-reel { width: 18px; height: 18px; display: block; flex-shrink: 0; }
    .mx-reel-hub { transform-origin: 0 0; animation: mx-reel-spin 12s linear infinite; }
    .mx-pill[data-state="syncing"] .mx-reel-hub { animation-duration: 2.4s; }
    @keyframes mx-reel-spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }

    .mx-stripes {
      display: flex;
      flex-direction: column;
      gap: 1.5px;
      padding: 2px 3px;
      border-radius: 3px;
      background: #0A0A0C;
      box-shadow: inset 0 1px 2px rgba(0, 0, 0, 0.6);
    }
    .mx-stripe { width: 12px; height: 1.8px; border-radius: 1px; display: block; }

    .mx-led {
      width: 7px;
      height: 7px;
      border-radius: 50%;
      flex-shrink: 0;
      background: #8E8A96;
      box-shadow: 0 0 0 1px rgba(0, 0, 0, 0.25);
    }
    .mx-led[data-state="synced"] { background: #3DBE7A; box-shadow: 0 0 6px rgba(61, 190, 122, 0.65); }
    .mx-led[data-state="syncing"] {
      background: #3EC6E0;
      box-shadow: 0 0 6px rgba(62, 198, 224, 0.75);
      animation: mx-pulse 1.1s ease-in-out infinite;
    }
    .mx-led[data-state="needs_attention"] { background: #FFB800; box-shadow: 0 0 6px rgba(255, 184, 0, 0.65); }
    .mx-led[data-state="offline"] { background: #8E8A96; }
    @keyframes mx-pulse { 0%, 100% { opacity: 1; } 50% { opacity: 0.35; } }

    .mx-pill-badge, .mx-attention-count {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      min-width: 18px;
      height: 18px;
      padding: 0 5px;
      border-radius: 999px;
      font-family: var(--mono);
      font-size: 10.5px;
      line-height: 1;
      flex-shrink: 0;
    }
    .mx-pill-badge {
      background: var(--warn-bg);
      border: 1px solid var(--warn-border);
      color: var(--warn-ink);
      font-weight: 600;
    }
    .mx-attention-count { background: var(--warn-ink); color: #FFFDF7; font-weight: 700; }
    .mx-root[data-theme="dark"] .mx-attention-count { color: #14120A; }

    /* Backdrop & Slide-Over Drawer */
    .mx-backdrop { inset: 0; z-index: 1; background: var(--backdrop); opacity: 0; transition: opacity 180ms ease; }
    .mx-backdrop.open { opacity: 1; }
    .mx-drawer {
      top: 0; right: 0; bottom: 0; z-index: 2;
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
    .mx-drawer.open { transform: translateX(0); }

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
    .mx-brand { display: flex; align-items: center; gap: 6px; min-width: 0; flex: 1 1 auto; }
    .mx-brand-mark {
      width: 22px; height: 22px; flex: none; display: block; border-radius: 5px;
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
    .mx-status-chip:hover { border-color: var(--hair-strong); color: var(--ink); }
    .mx-status-chip[data-attention="true"] {
      background: var(--warn-bg); border-color: var(--warn-border); box-shadow: none; color: var(--warn-ink);
    }
    .mx-header-actions { display: flex; align-items: center; gap: 5px; flex-shrink: 0; }
    .mx-header-actions .mx-btn { padding: 0 8px; font-size: 11.5px; }
    .mx-header-actions .mx-btn.icon { padding: 0; }

    /* Header Settings Popover */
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
      font-size: 11px; font-weight: 700; letter-spacing: 0.03em; text-transform: uppercase; color: var(--muted);
    }
    .mx-icon-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }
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
    .mx-icon-opt:hover { border-color: var(--accent); }
    .mx-icon-opt.active, .mx-icon-opt[aria-pressed="true"] {
      border-color: var(--accent);
      background: var(--accent-soft);
      box-shadow: inset 0 0 0 1px var(--accent);
    }
    .mx-icon-opt-preview {
      display: inline-flex; align-items: center; justify-content: center;
      width: 34px; height: 28px; border-radius: 6px;
      border: 1px solid var(--dock-border); background: var(--dock-bg);
    }
    .mx-icon-opt-label { display: inline-flex; align-items: center; gap: 5px; }
    .mx-icon-opt-dot {
      width: 6px; height: 6px; border-radius: 50%; background: var(--accent);
      opacity: 0; transform: scale(0.6); transition: opacity 120ms ease, transform 120ms ease;
    }
    .mx-icon-opt[aria-pressed="true"] .mx-icon-opt-dot { opacity: 1; transform: scale(1); }

    /* Attention Notice Bar */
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
    .mx-attention-bar:hover { filter: brightness(0.97); }
    .mx-attention-bar:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
    .mx-attention-left { display: flex; align-items: center; gap: 8px; min-width: 0; }
    .mx-attention-text { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .mx-attention-cta { flex-shrink: 0; font-size: 11.5px; opacity: 0.9; }

    /* Spectral Tabs */
    .mx-tabs-wrap { padding: 10px 14px 8px; border-bottom: 1px solid var(--hair); background: var(--ground); flex-shrink: 0; }
    .mx-tabs {
      display: flex; flex-wrap: nowrap; align-items: stretch; gap: 3px; padding: 3px;
      border-radius: 8px; background: var(--well); box-shadow: var(--well-shadow);
      overflow-x: auto; scrollbar-width: none;
    }
    .mx-tabs::-webkit-scrollbar { display: none; }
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
    .mx-tabs[data-many="true"] { gap: 2px; padding: 2px; }
    .mx-tabs[data-many="true"] .mx-tab { min-width: 0; flex: 1 1 auto; padding: 6px 4px 5px; font-size: 10.5px; letter-spacing: -0.015em; }
    .mx-tab:hover { color: var(--ink); }
    .mx-tab[aria-selected="true"] {
      background: var(--surface); color: var(--ink); border-color: var(--hair-strong); box-shadow: var(--sheet-shadow);
    }
    .mx-tab-lamp { width: 18px; height: 3px; border-radius: 2px; opacity: 0.45; transition: opacity 120ms ease, box-shadow 120ms ease; }
    .mx-tab[aria-selected="true"] .mx-tab-lamp { opacity: 1; box-shadow: 0 0 6px currentColor; }

    /* Full-Size Preview Lightbox (sits in high-z overlay host above sidebar & Home stage) */
    .mx-lightbox {
      inset: 0; z-index: 40;
      background: rgba(8, 8, 12, 0.74);
      padding: 20px;
      display: flex; align-items: center; justify-content: center;
    }
    .mx-lightbox-sheet {
      width: min(880px, 100%); max-height: 92vh;
      background: var(--surface); border: 1px solid var(--hair-strong);
      border-radius: 12px; overflow: hidden;
      box-shadow: 0 22px 54px rgba(0, 0, 0, 0.52);
      display: flex; flex-direction: column;
    }
    .mx-lightbox-head {
      padding: 10px 14px; background: var(--surface-head); border-bottom: 1px solid var(--hair);
      display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-shrink: 0;
    }
    .mx-lightbox-title-wrap {
      display: flex; align-items: center; gap: 8px; min-width: 0;
    }
    .mx-lightbox-title {
      font: 600 12.5px/1.2 var(--ui); color: var(--ink);
      overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    }
    .mx-lightbox-sandbox-tag {
      font: 600 10px/1 var(--mono); color: var(--muted);
      background: var(--well); padding: 2px 6px; border-radius: 4px; flex-shrink: 0;
    }
    .mx-lightbox-body {
      flex: 1; min-height: 0; padding: 12px 14px; background: var(--ground);
      display: flex; flex-direction: column; gap: 10px; overflow: auto;
    }
    .mx-lightbox-frame {
      width: 100%; height: min(64vh, 540px); border: 1px solid var(--hair-strong);
      border-radius: 8px; background: var(--surface);
    }
    .mx-lightbox-img {
      display: block; max-width: 100%; max-height: min(68vh, 560px); margin: 0 auto;
      object-fit: contain; border-radius: 8px; border: 1px solid var(--hair);
    }
    .mx-lightbox-foot {
      padding: 9px 14px; background: var(--surface-head); border-top: 1px solid var(--hair);
      display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    }

    /* Toolbar & Inputs */
    .mx-toolbar { display: flex; align-items: center; gap: 8px; padding: 10px 14px 6px; flex-shrink: 0; }
    .mx-editor:focus { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }

    /* Banner */
    .mx-banner {
      margin: 6px 14px 0; padding: 8px 10px; border-radius: 6px; font-size: 12px;
      display: flex; align-items: flex-start; justify-content: space-between; gap: 8px; flex-shrink: 0;
    }
    .mx-banner.error { background: var(--problem-soft); border: 1px solid rgba(186, 42, 32, 0.35); color: var(--problem); }
    .mx-banner.ok { background: var(--ok-bg); border: 1px solid rgba(61, 190, 122, 0.40); color: var(--ok-ink); }
    .mx-banner.warn { background: var(--warn-bg); border: 1px solid var(--warn-border); color: var(--warn-ink); }

    /* Scrollable Body & Cards */
    .mx-body { flex: 1; overflow-y: auto; padding: 8px 14px 18px; display: flex; flex-direction: column; gap: 8px; }
    .mx-list { display: flex; flex-direction: column; gap: 6px; }
    .mx-card, .mx-review-card, .mx-control-card, .mx-section-card {
      padding: 10px 12px;
      border-radius: 8px;
      border: 1px solid var(--hair);
      background: var(--surface);
      box-shadow: var(--sheet-shadow);
      display: flex;
      flex-direction: column;
    }
    .mx-card {
      width: 100%;
      text-align: left;
      border-left: 3px solid var(--tab-color, var(--hair));
      color: var(--ink);
      cursor: pointer;
      gap: 4px;
      transition: border-color 120ms ease, transform 90ms ease;
    }
    .mx-card:hover { border-color: var(--hair-strong); border-left-color: var(--tab-color, var(--accent)); }
    .mx-card.static { cursor: default; }
    .mx-card-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
    .mx-card-name { font-weight: 600; font-size: 13px; color: var(--ink); word-break: break-word; }
    .mx-card-desc {
      font-size: 12px; color: var(--muted);
      display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
    }
    .mx-meta-row { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; margin-top: 2px; }
    .mx-chip {
      display: inline-flex; align-items: center; flex-shrink: 0; padding: 1px 6px; border-radius: 4px;
      background: var(--well); color: var(--muted); font-family: var(--mono); font-size: 10.5px; font-weight: 500;
      max-width: 200px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    }
    .mx-chip.warn { background: var(--warn-bg); color: var(--warn-ink); border: 1px solid var(--warn-border); }
    .mx-chip.ok { background: var(--ok-bg); color: var(--ok-ink); }
    .mx-chip.muted { opacity: 0.72; }

    /* Skill row & Switch */
    .mx-skill-row { padding: 0; flex-direction: row; align-items: stretch; gap: 0; cursor: default; }
    .mx-skill-row.is-off { opacity: 0.76; }
    .mx-skill-main {
      flex: 1; min-width: 0; padding: 10px 10px 10px 12px; border: 0; background: transparent;
      color: inherit; font: inherit; text-align: left; cursor: pointer;
      display: flex; flex-direction: column; gap: 4px;
    }
    .mx-skill-main:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; border-radius: 6px; }
    .mx-skill-toggle-wrap { display: flex; align-items: center; padding: 0 12px 0 4px; flex-shrink: 0; }

    .mx-switch {
      position: relative; display: inline-flex; align-items: center; width: 34px; height: 20px; padding: 2px;
      border-radius: 999px; border: 1px solid var(--hair-strong); background: var(--well);
      box-shadow: var(--well-shadow); cursor: pointer; flex-shrink: 0;
      transition: background 140ms ease, border-color 140ms ease;
    }
    .mx-switch[aria-checked="true"] { background: #3DBE7A; border-color: #2A965E; box-shadow: inset 0 1px 2px rgba(0, 0, 0, 0.18); }
    .mx-switch:disabled, .mx-agent-pill:disabled { opacity: 0.5; cursor: default; }
    .mx-switch-thumb {
      width: 14px; height: 14px; border-radius: 50%; background: #FFFDF9;
      box-shadow: 0 1px 2px rgba(0, 0, 0, 0.28); transform: translateX(0);
      transition: transform 140ms cubic-bezier(.2,.8,.2,1);
    }
    .mx-switch[aria-checked="true"] .mx-switch-thumb { transform: translateX(14px); }

    /* Skill Placement & Agents */
    .mx-control-card { gap: 10px; }
    .mx-control-row { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
    .mx-control-title { font-size: 12px; font-weight: 700; color: var(--ink); }
    .mx-control-sub { font-size: 11px; color: var(--muted); }
    .mx-agent-grid { display: flex; flex-wrap: wrap; gap: 5px; }
    .mx-agent-pill {
      display: inline-flex; align-items: center; gap: 5px; height: 24px; padding: 0 8px; border-radius: 999px;
      border: 1px solid var(--hair-strong); background: var(--surface-head); color: var(--ink);
      font-family: var(--ui); font-size: 11px; font-weight: 600; cursor: pointer;
      transition: background 120ms ease, border-color 120ms ease, opacity 120ms ease;
    }
    .mx-agent-pill:hover:not(:disabled) { border-color: var(--accent); }
    .mx-agent-pill-dot { width: 6px; height: 6px; border-radius: 50%; background: #3DBE7A; }
    .mx-agent-pill[aria-pressed="false"] { background: var(--well); border-style: dashed; color: var(--muted); opacity: 0.72; }
    .mx-agent-pill[aria-pressed="false"] .mx-agent-pill-dot { background: var(--muted); opacity: 0.45; }
    .mx-project-checks { display: flex; flex-wrap: wrap; gap: 6px; }
    .mx-check-pill {
      display: inline-flex; align-items: center; gap: 6px; padding: 4px 8px; border-radius: 6px;
      border: 1px solid var(--hair-strong); background: var(--surface-head);
      font-size: 11.5px; font-weight: 500; color: var(--ink); cursor: pointer; user-select: none;
    }
    .mx-check-pill input { margin: 0; accent-color: var(--accent); }
    .mx-inline-add { display: flex; align-items: center; gap: 6px; }
    .mx-inline-add .mx-input { height: 28px; font-size: 12px; }
    .mx-help { font-size: 11.5px; color: var(--muted); }
    .mx-divider { height: 1px; background: var(--hair); }

    /* Review & Subsections */
    .mx-review-card { border-left: 3px solid var(--warn-border); gap: 6px; }
    .mx-review-card[data-fix="bring_in"] { border-left-color: #3DBE7A; }
    .mx-review-card[data-fix="owner"], .mx-review-card[data-fix="tool"] { border-left-color: #3EC6E0; }
    .mx-review-card .mx-card-top { align-items: flex-start; }
    .mx-review-how { font-size: 12px; color: var(--ink-soft); line-height: 1.45; }
    .mx-review-actions { display: flex; align-items: center; justify-content: flex-end; gap: 6px; margin-top: 2px; }

    .mx-filter-pills { display: flex; flex-wrap: wrap; gap: 5px; margin-bottom: 4px; }
    .mx-filter-pill {
      height: 24px; padding: 0 9px; border-radius: 999px; border: 1px solid var(--hair-strong);
      background: var(--surface); color: var(--muted); font-family: var(--ui); font-size: 11px; font-weight: 600;
      cursor: pointer; transition: background 120ms ease, color 120ms ease, border-color 120ms ease;
    }
    .mx-filter-pill:hover { color: var(--ink); border-color: var(--accent); }
    .mx-filter-pill[aria-pressed="true"] { background: var(--accent-soft); border-color: var(--accent); color: var(--ink); }
    .mx-section-card { gap: 8px; }
    .mx-sub-row {
      display: flex; align-items: center; justify-content: space-between; gap: 8px;
      padding: 6px 8px; border-radius: 6px; background: var(--surface-head); border: 1px solid var(--hair); font-size: 12px;
    }
    .mx-sub-row-main { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
    .mx-mono { font-family: var(--mono); font-size: 11px; }

    /* Detail, Editor & Markdown Preview */
    .mx-detail-head { display: flex; flex-direction: column; gap: 8px; padding-bottom: 10px; border-bottom: 1px solid var(--hair); }
    .mx-detail-bar { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
    .mx-detail-title { font-size: 18px; font-weight: 700; letter-spacing: -0.02em; margin: 0; color: var(--ink); word-break: break-word; }
    .mx-seg { display: inline-flex; padding: 2px; border-radius: 6px; background: var(--well); box-shadow: var(--well-shadow); }
    .mx-seg button {
      border: 0; background: transparent; color: var(--muted); font-family: var(--ui);
      font-size: 11.5px; font-weight: 600; padding: 4px 10px; border-radius: 4px; cursor: pointer;
    }
    .mx-seg button.active { background: var(--surface); color: var(--ink); box-shadow: 0 1px 2px rgba(0, 0, 0, 0.12); }

    .mx-editor {
      width: 100%; min-height: 360px; flex: 1; padding: 12px; border-radius: 8px;
      border: 1px solid var(--hair-strong); background: var(--field); color: var(--ink);
      font-family: var(--mono); font-size: 12px; line-height: 1.55; resize: vertical; outline: none; tab-size: 2;
    }

    .mx-preview {
      padding: 12px 14px; border-radius: 8px; border: 1px solid var(--hair); background: var(--surface);
      box-shadow: var(--sheet-shadow); color: var(--ink); font-size: 13px; line-height: 1.55; overflow-wrap: anywhere;
    }
    .mx-preview h1, .mx-preview h2, .mx-preview h3 { margin: 12px 0 6px; font-weight: 700; letter-spacing: -0.015em; }
    .mx-preview h1:first-child, .mx-preview h2:first-child, .mx-preview h3:first-child { margin-top: 0; }
    .mx-preview h1 { font-size: 16px; }
    .mx-preview h2 { font-size: 14.5px; }
    .mx-preview h3 { font-size: 13px; }
    .mx-preview p { margin: 6px 0; }
    .mx-preview ul, .mx-preview ol { margin: 6px 0; padding-left: 20px; }
    .mx-preview li { margin: 2px 0; }
    .mx-preview code { font-family: var(--mono); font-size: 11.5px; padding: 1px 4px; border-radius: 4px; background: var(--well); }
    .mx-preview pre {
      margin: 8px 0; padding: 10px 12px; border-radius: 6px; background: var(--code-bg); color: var(--code-fg);
      overflow-x: auto; font-family: var(--mono); font-size: 11.5px; line-height: 1.5;
    }
    .mx-preview pre code { background: transparent; padding: 0; color: inherit; }
    .mx-preview blockquote { margin: 8px 0; padding: 4px 10px; border-left: 3px solid var(--hair-strong); color: var(--muted); }
    .mx-preview hr { border: 0; border-top: 1px solid var(--hair); margin: 10px 0; }
    .mx-preview a { color: var(--accent); text-decoration: underline; }

    .mx-confirm-bar {
      display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 8px 10px; border-radius: 6px;
      background: var(--problem-soft); border: 1px solid rgba(186, 42, 32, 0.35); color: var(--problem); font-size: 12px;
    }
    .mx-empty { padding: 28px 16px; text-align: center; color: var(--muted); font-size: 12.5px; }
    .mx-form-row { display: flex; flex-direction: column; gap: 4px; }
    .mx-label { font-size: 11.5px; font-weight: 600; color: var(--muted); }
    .mx-readonly-note {
      display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 8px 10px;
      border-radius: 6px; background: var(--surface-head); border: 1px solid var(--hair); font-size: 12px; color: var(--muted);
    }
    .mx-code-block {
      margin: 4px 0 0; padding: 10px 12px; border-radius: 6px; background: var(--code-bg); color: var(--code-fg);
      font-family: var(--mono); font-size: 11.5px; line-height: 1.5; overflow-x: auto; white-space: pre;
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
      node.appendChild(
        typeof child === "string" || typeof child === "number"
          ? document.createTextNode(String(child))
          : child,
      );
    }
    return node;
  }

  function svgEl(tag, attrs, ...children) {
    const node = document.createElementNS(SVG_NS, tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (v !== undefined && v !== null) node.setAttribute(k, String(v));
      }
    }
    for (const child of children.flat()) {
      if (child) node.appendChild(child);
    }
    return node;
  }

  function btn(label, opts = {}) {
    const { variant, class: cls, ...rest } = opts;
    const className = ["mx-btn", variant, cls].filter(Boolean).join(" ");
    return el("button", { type: "button", class: className, ...rest }, label);
  }

  function chip(text, variant = "") {
    return el("span", { class: variant ? `mx-chip ${variant}` : "mx-chip" }, text);
  }

  function metaRow(...items) {
    return el("div", { class: "mx-meta-row" }, ...items);
  }

  function emptyBox(...children) {
    return el("div", { class: "mx-empty" }, ...children);
  }

  function formRow(label, field, help = null, attrs = null) {
    return el(
      "div",
      { class: "mx-form-row", ...(attrs || {}) },
      el("label", { class: "mx-label" }, label),
      field,
      help ? el("div", { class: "mx-help" }, help) : null,
    );
  }

  function textInput(attrs) {
    return el("input", { type: "text", class: "mx-input", ...attrs });
  }

  function switchEl({ checked, label, title, disabled, onClick }) {
    return el(
      "button",
      {
        type: "button",
        role: "switch",
        class: "mx-switch",
        "aria-checked": checked ? "true" : "false",
        "aria-label": label,
        title,
        disabled,
        onClick,
      },
      el("span", { class: "mx-switch-thumb" }),
    );
  }

  function segGroup(options, attrs = {}) {
    return el(
      "div",
      { class: "mx-seg", ...attrs },
      options.map((o) =>
        el(
          "button",
          {
            type: "button",
            role: o.role,
            "aria-selected": o.role === "tab" ? (o.active ? "true" : "false") : undefined,
            class: o.active ? "active" : "",
            disabled: o.disabled,
            onClick: o.onClick,
          },
          o.label,
        ),
      ),
    );
  }

  function sectionCard(head, rows, emptyText) {
    return el(
      "div",
      { class: "mx-section-card" },
      typeof head === "string" ? el("div", { class: "mx-control-title" }, head) : head,
      rows.length ? rows : el("div", { class: "mx-control-sub" }, emptyText),
    );
  }

  function cassetteMarkSvg(className = "mx-brand-mark", size = 24) {
    // Official Mixtape dark-bezel 5-stripe cassette emblem (matches assets/logo/mixtape-icon.svg).
    const stripes = [
      ["17.5", "#FF4436"],
      ["20.8", "#FF8A1F"],
      ["24.1", "#FFB800"],
      ["27.4", "#3DBE7A"],
      ["30.7", "#3EC6E0"],
    ];
    return svgEl(
      "svg",
      { class: className, width: size, height: size, viewBox: "0 0 64 64", fill: "none", "aria-hidden": "true" },
      svgEl("rect", { width: 64, height: 64, rx: 14, fill: "#0A0A0C" }),
      svgEl("rect", { x: 7, y: 14, width: 50, height: 36, rx: 4, fill: "#FFF4DC" }),
      stripes.map(([y, fill]) => svgEl("rect", { x: 7, y, width: 50, height: "2.6", fill })),
      svgEl("rect", { x: 17, y: 36, width: 30, height: 10, rx: 5, fill: "#0A0A0C" }),
      svgEl("circle", { cx: "24.5", cy: 41, r: "3.2", fill: "#FFF4DC" }),
      svgEl("circle", { cx: "39.5", cy: 41, r: "3.2", fill: "#FFF4DC" }),
    );
  }

  function cassetteReelSvg() {
    const rings = [
      ["46.2", "#FF4436"],
      ["41.8", "#FF8A1F"],
      ["37.4", "#FFB800"],
      ["33.0", "#3DBE7A"],
      ["28.6", "#3EC6E0"],
    ];
    return svgEl(
      "svg",
      { class: "mx-reel", width: 18, height: 18, viewBox: "-50 -50 100 100", fill: "none", "aria-hidden": "true" },
      svgEl("circle", { r: 49, fill: "#17171A" }),
      rings.map(([r, stroke]) => svgEl("circle", { r, fill: "none", stroke, "stroke-width": "3.8" })),
      svgEl("circle", { r: "25.4", fill: "#17171A" }),
      svgEl(
        "g",
        { class: "mx-reel-hub" },
        svgEl("circle", { r: 21, fill: "#FFF4DC" }),
        svgEl("circle", { cx: 0, cy: "-11.5", r: "4.6", fill: "#17171A" }),
        svgEl("circle", { cx: "9.96", cy: "5.75", r: "4.6", fill: "#17171A" }),
        svgEl("circle", { cx: "-9.96", cy: "5.75", r: "4.6", fill: "#17171A" }),
        svgEl("circle", { cx: 0, cy: 0, r: "3.2", fill: "#17171A" }),
        svgEl("path", {
          d: "M0-21v4.2M18.2-10.5l-3.6 2.1M18.2 10.5l-3.6-2.1M0 21v-4.2M-18.2 10.5l3.6-2.1M-18.2-10.5l3.6 2.1",
          stroke: "#17171A",
          "stroke-width": "2.4",
          "stroke-linecap": "round",
        }),
      ),
    );
  }

  function cassetteStripesEl() {
    return el(
      "span",
      { class: "mx-stripes", "aria-hidden": "true" },
      TABS.map((t) => el("span", { class: "mx-stripe", style: { background: t.color } })),
    );
  }

  function gearIconSvg() {
    return svgEl(
      "svg",
      {
        width: 14, height: 14, viewBox: "0 0 24 24", fill: "none", stroke: "currentColor",
        "stroke-width": 2, "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true",
      },
      svgEl("circle", { cx: 12, cy: 12, r: 3 }),
      svgEl("path", {
        d: "M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.01a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.01a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.01a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z",
      }),
    );
  }

  function previewFrameIconSvg() {
    return svgEl(
      "svg",
      {
        width: 11, height: 11, viewBox: "0 0 24 24", fill: "none", stroke: "currentColor",
        "stroke-width": "2", "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true",
      },
      svgEl("rect", { x: 3, y: 3, width: 18, height: 18, rx: 2 }),
      svgEl("path", { d: "M3 9h18" }),
    );
  }

  const HOME_SHORTCUT_HINT =
    typeof navigator !== "undefined" && /mac/i.test(navigator.platform || navigator.userAgent || "")
      ? "⌘⇧H"
      : "Ctrl+⇧H";

  const PREVIEW_ERROR_BACKOFF_MS = 30_000;

  function boardSemanticFingerprint(data) {
    if (!data || typeof data !== "object") return "";
    return safeSerialize({ ...data, collected_at: 0 });
  }

  function isEditableNode(node) {
    if (!node || node.nodeType !== 1) return false;
    const tag = String(node.tagName || "").toLowerCase();
    if (tag === "input" || tag === "textarea" || tag === "select") return true;
    if (node.isContentEditable) return true;
    const ce = typeof node.getAttribute === "function" ? node.getAttribute("contenteditable") : null;
    if (ce !== null && ce !== undefined && String(ce).toLowerCase() !== "false") return true;
    const role = typeof node.getAttribute === "function" ? node.getAttribute("role") : null;
    if (role && String(role).toLowerCase() === "textbox") return true;
    return false;
  }

  function hasEditableInTree(startNode) {
    let cur = startNode;
    while (cur && cur.nodeType === 1) {
      if (isEditableNode(cur)) return true;
      cur = cur.parentElement;
    }
    return false;
  }

  function isEditableEvent(e, shadowRoots = []) {
    if (!e) return false;
    const path = typeof e.composedPath === "function" ? e.composedPath() : [];
    for (const node of path) {
      if (isEditableNode(node)) return true;
    }
    if (hasEditableInTree(e.target)) return true;
    for (const root of shadowRoots) {
      if (root && root.activeElement && hasEditableInTree(root.activeElement)) return true;
    }
    return false;
  }

  function loadBrandFont(onLoaded) {
    if (typeof FontFace === "undefined" || !document.fonts) return;
    try {
      const face = new FontFace(
        "Alfa Slab One",
        'url("/__mixtape__/fonts/alfa-slab-one.woff2") format("woff2")',
        { weight: "400", style: "normal", display: "swap" },
      );
      document.fonts.add(face);
      face
        .load()
        .then(() => {
          if (typeof onLoaded === "function") onLoaded();
        })
        .catch(() => {});
    } catch {
      // Ignore environments where FontFace construction is restricted.
    }
  }

  function readPillIconPref() {
    try {
      const raw = window.localStorage.getItem(PILL_ICON_KEY);
      if (raw === "reel" || raw === "stripes") return raw;
    } catch {}
    return "reel";
  }

  function writePillIconPref(mode) {
    try {
      window.localStorage.setItem(PILL_ICON_KEY, mode);
    } catch {}
  }

  // Safe DOM-based Markdown renderer (zero unsafe HTML injection).
  function renderMarkdown(text) {
    const root = el("div", { class: "mx-preview" });
    const lines = String(text || "").replace(/\r\n/g, "\n").split("\n");
    let i = 0;

    function appendInline(parent, raw) {
      const re = /(\*\*[^*]+\*\*|`[^`]+`|\*[^*]+\*|\[([^\]]+)\]\((https?:\/\/[^\s)]+)\))/g;
      let last = 0;
      let m;
      while ((m = re.exec(raw)) !== null) {
        if (m.index > last) parent.appendChild(document.createTextNode(raw.slice(last, m.index)));
        const tok = m[0];
        if (tok.startsWith("**") && tok.endsWith("**")) parent.appendChild(el("strong", null, tok.slice(2, -2)));
        else if (tok.startsWith("`") && tok.endsWith("`")) parent.appendChild(el("code", null, tok.slice(1, -1)));
        else if (tok.startsWith("*") && tok.endsWith("*")) parent.appendChild(el("em", null, tok.slice(1, -1)));
        else if (m[2] && m[3]) {
          parent.appendChild(el("a", { href: m[3], target: "_blank", rel: "noopener noreferrer" }, m[2]));
        }
        last = re.lastIndex;
      }
      if (last < raw.length) parent.appendChild(document.createTextNode(raw.slice(last)));
    }

    const isBlockStart = (ln) =>
      ln.startsWith("```") ||
      /^(#{1,3})\s+/.test(ln) ||
      /^\s*[-*]\s+/.test(ln) ||
      /^\s*\d+\.\s+/.test(ln) ||
      ln.startsWith("> ") ||
      /^---+$/.test(ln.trim());

    while (i < lines.length) {
      const line = lines[i];
      if (!line.trim()) { i++; continue; }
      if (line.startsWith("```")) {
        const buf = [];
        for (i++; i < lines.length && !lines[i].startsWith("```"); i++) buf.push(lines[i]);
        i++;
        root.appendChild(el("pre", null, el("code", null, buf.join("\n"))));
        continue;
      }
      if (/^---+$/.test(line.trim())) { root.appendChild(el("hr")); i++; continue; }
      const hm = /^(#{1,3})\s+(.*)$/.exec(line);
      if (hm) {
        const h = el("h" + hm[1].length);
        appendInline(h, hm[2]);
        root.appendChild(h);
        i++;
        continue;
      }
      if (line.startsWith("> ")) {
        const bq = el("blockquote");
        const parts = [];
        while (i < lines.length && lines[i].startsWith("> ")) parts.push(lines[i++].slice(2));
        appendInline(bq, parts.join(" "));
        root.appendChild(bq);
        continue;
      }
      const listRe = /^\s*[-*]\s+/.test(line) ? /^\s*[-*]\s+/ : /^\s*\d+\.\s+/.test(line) ? /^\s*\d+\.\s+/ : null;
      if (listRe) {
        const listEl = el(listRe.source.includes("\\d") ? "ol" : "ul");
        while (i < lines.length && listRe.test(lines[i])) {
          const li = el("li");
          appendInline(li, lines[i++].replace(listRe, ""));
          listEl.appendChild(li);
        }
        root.appendChild(listEl);
        continue;
      }
      const para = [];
      while (i < lines.length && lines[i].trim() && !isBlockStart(lines[i])) para.push(lines[i++]);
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
      const m = /^rgba?\((\d+),\s*(\d+),\s*(\d+)/.exec(getComputedStyle(document.body).backgroundColor || "");
      if (m) {
        const lum = 0.2126 * Number(m[1]) + 0.7152 * Number(m[2]) + 0.0722 * Number(m[3]);
        if (lum < 128) return "dark";
        if (lum > 180) return "light";
      }
    }
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  }

  class MixtapeOverlay {
    constructor() {
      this.host = document.createElement("div");
      this.host.id = "mixtape-t3-overlay-host";
      this.shadow = this.host.attachShadow({ mode: "closed" });

      this.homeHost = document.createElement("div");
      this.homeHost.id = "mixtape-t3-home-host";
      this.homeShadow = this.homeHost.attachShadow({ mode: "closed" });

      this.brandHost = document.createElement("div");
      this.brandHost.id = "mixtape-t3-brand-host";
      this.brandShadow = this.brandHost.attachShadow({ mode: "closed" });

      this.cache = createOverlayCache();
      this.state = {
        open: false,
        homeOpen: false,
        settingsOpen: false,
        tab: "skills",
        search: "",
        memoryKind: "all",
        pillIcon: readPillIconPref(),
        status: defaultStatus(),
        features: { artifacts: false, subagents: false, probedArtifacts: false, probedSubagents: false },
        review: null,
        reviewLoading: false,
        reviewBusyId: null,
        board: null,
        boardLoading: false,
        boardError: null,
        boardFetchedAt: 0,
        boardFilter: "all",
        boardDeckIndex: 0,
        boardDeckSpread: false,
        boardExpandedRows: new Set(),
        boardDoneOpen: false,
        boardReplyDrafts: new Map(),
        boardBusyNeedId: null,
        boardToast: null,
        lightbox: null,
        busySkills: new Set(),
        busyControls: new Set(),
        importingGithub: false,
        secretLinkBusy: null,
        artifactBusy: false,
        lastError: null,
        detailLoading: false,
        saving: false,
        syncing: false,
        banner: null,
        tabErrors: this.cache.tabErrors,
        items: this.cache.items,
        view: { kind: "list" },
      };

      this.tabFetchedAt = this.cache.tabFetchedAt;
      this.tabSerialized = this.cache.tabSerialized;
      this.tabVersions = this.cache.tabVersions;
      this.inFlightTabs = this.cache.inFlightTabs;
      this.detailCache = this.cache.detailCache;
      this.detailVersions = this.cache.detailVersions;
      this.skillMutationChains = this.cache.skillMutationChains;
      this._previewGrants = new Map();
      this._boardInFlight = null;
      this._boardReqSeq = 0;
      this._boardSerialized = "";
      this._boardHasRendered = false;
      this._boardRefreshBtn = null;
      this._boardToastTimer = null;
      this._detailReqSeq = 0;
      this._lastRenderKey = "";
      this._bypassHomeIntercept = false;
      this._destroyed = false;
      this._lastHref = window.location.href;
      this._lastExpandedBrandW = 0;
      this._lastCompactBrandW = 0;
      this._lastDockRightEdge = null;
      this._lastTopbarHeight = 52;
      this._homeCompactHeader = false;
      this._origPushState = null;
      this._origReplaceState = null;

      const theme = detectTheme();

      const style = document.createElement("style");
      style.textContent = CSS;
      this.shadow.appendChild(style);
      this.root = el("div", { class: "mx-root", "data-theme": theme, "data-open": "false" });
      this.shadow.appendChild(this.root);

      const homeStyle = document.createElement("style");
      homeStyle.textContent = HOME_HOST_CSS;
      this.homeShadow.appendChild(homeStyle);
      this.homeRoot = el("div", { class: "mx-root mx-home-root", "data-theme": theme, "data-open": "false" });
      this.homeShadow.appendChild(this.homeRoot);

      const brandStyle = document.createElement("style");
      brandStyle.textContent = BRAND_HOST_CSS;
      this.brandShadow.appendChild(brandStyle);
      this.brandRoot = el("div", { class: "mx-root mx-brand-root", "data-theme": theme });
      this.brandShadow.appendChild(this.brandRoot);

      this.brandDocStyle = null;

      loadBrandFont(() => {
        if (!this._destroyed) this.scheduleDockSync();
      });
      this.buildShell();
      this.attachHost();
      this.bindGlobalEvents();
      this.scheduleDockSync();
      this.refreshStatus();
      this.refreshBoard({ background: true, silent: true });
      this.pollTimer = window.setInterval(() => {
        this.refreshStatus();
        this.refreshBoard({ background: true, silent: true });
      }, 30000);
    }

    ensureBrandDocStyle() {
      const target = document.head || document.documentElement;
      if (!target) return;
      if (this.brandDocStyle && this.brandDocStyle.isConnected) return;
      const existing = document.querySelector('style[data-mixtape-home-brand="true"]');
      if (existing) {
        this.brandDocStyle = existing;
        existing.textContent = BRAND_DOC_STYLE_CSS;
        return;
      }
      const st = document.createElement("style");
      st.setAttribute("data-mixtape-home-brand", "true");
      st.textContent = BRAND_DOC_STYLE_CSS;
      target.appendChild(st);
      this.brandDocStyle = st;
    }

    attachHost() {
      this.ensureBrandDocStyle();
      if (!document.body) {
        window.addEventListener("DOMContentLoaded", () => this.attachHost(), { once: true });
        return;
      }
      if (!document.body.contains(this.homeHost)) document.body.appendChild(this.homeHost);
      if (!document.body.contains(this.brandHost)) document.body.appendChild(this.brandHost);
      if (!document.body.contains(this.host)) document.body.appendChild(this.host);
      this.scheduleDockSync();
    }

    isOwnOverlayNode(node) {
      return Boolean(
        node &&
          ((this.host && this.host.contains(node)) ||
            (this.homeHost && this.homeHost.contains(node)) ||
            (this.brandHost && this.brandHost.contains(node))),
      );
    }

    findTopHeader() {
      const isVisibleBar = (node, minW, minH, maxTop) => {
        if (!node || !this.isNodeVisible(node)) return false;
        const r = node.getBoundingClientRect();
        return r.width >= minW && r.height >= minH && r.height <= 76 && r.top >= -2 && r.top <= maxTop;
      };
      const chatHeader = document.querySelector("header[data-chat-header]");
      if (isVisibleBar(chatHeader, 120, 24, 24)) return chatHeader;
      for (const cand of document.querySelectorAll("header")) {
        if (isVisibleBar(cand, 180, 28, 20)) return cand;
      }
      const tabbar = document.querySelector("[data-right-panel-tabbar]");
      return isVisibleBar(tabbar, 120, 24, 24) ? tabbar : null;
    }

    isNodeVisible(node) {
      let cur = node;
      while (cur && cur.nodeType === 1) {
        if (cur.inert || cur.hasAttribute("inert") || cur.getAttribute("aria-hidden") === "true") return false;
        const cs = getComputedStyle(cur);
        if (cs.display === "none" || cs.visibility === "hidden" || Number.parseFloat(cs.opacity) === 0) return false;
        if (cur === document.body) break;
        cur = cur.parentElement;
      }
      return true;
    }

    parsePxCssVar(node, name) {
      if (!node) return 0;
      const n = Number.parseFloat(getComputedStyle(node).getPropertyValue(name).trim());
      return Number.isFinite(n) && n > 0 ? n : 0;
    }

    isSidebarCollapsed() {
      const wrapper = document.querySelector('[data-slot="sidebar-wrapper"]');
      if (!wrapper) return false;
      const state = wrapper.getAttribute("data-sidebar-state");
      const dragState = wrapper.getAttribute("data-sidebar-drag-state");
      return state === "collapsed" && dragState !== "expanded";
    }

    scheduleDockSync() {
      if (this._dockRaf) return;
      this._dockRaf = window.requestAnimationFrame(() => {
        this._dockRaf = null;
        this.syncLayout();
      });
    }

    syncLayout() {
      this.ensureBrandDocStyle();
      this.syncDockPosition();
      this.syncBrandSlot();
      this.syncHomeStageBounds();
    }

    syncDockPosition() {
      const vw = window.innerWidth || document.documentElement.clientWidth || 1280;
      const pillH = 26;
      const header = this.findTopHeader();
      const titlebarControls = document.querySelector("[data-workspace-titlebar-controls]");

      if (this._headerResizeObserver) {
        for (const [prop, next] of [["_dockHeader", header], ["_dockControls", titlebarControls]]) {
          if (next !== this[prop]) {
            if (this[prop]) this._headerResizeObserver.unobserve(this[prop]);
            this[prop] = next;
            if (next) this._headerResizeObserver.observe(next);
          }
        }
      }

      let barTop = 0, barHeight = 52, barLeft = 0, barRight = vw;
      if (header) {
        const r = header.getBoundingClientRect();
        barTop = Math.max(0, r.top);
        barHeight = r.height;
        barLeft = Math.max(0, r.left);
        barRight = Math.min(vw, r.right);
      } else {
        const parsed = this.parsePxCssVar(document.documentElement, "--workspace-topbar-height");
        if (parsed >= 32 && parsed <= 72) barHeight = parsed;
      }

      const barBottom = barTop + barHeight;
      const top = Math.max(4, Math.round(barTop + (barHeight - pillH) / 2));
      const barCenter = barLeft + (barRight - barLeft) * 0.45;
      let rightObstacleLeft = barRight;
      let foundRightControl = false;

      const considerObstacle = (node) => {
        if (!node || this.isOwnOverlayNode(node) || node.closest('[inert], [aria-hidden="true"]') || !this.isNodeVisible(node)) return;
        const r = node.getBoundingClientRect();
        if (r.width <= 0 || r.height <= 0 || r.bottom <= barTop + 2 || r.top >= barBottom - 2) return;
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
        for (const ctrl of header.querySelectorAll('button, a, [role="button"]')) considerObstacle(ctrl);
      }

      const maxInset = Math.max(24, Math.floor((barRight - barLeft) * 0.4));
      let fallbackInset;
      if (header) {
        fallbackInset = Math.max(12, Math.min(Number.parseFloat(getComputedStyle(header).paddingRight) || 12, maxInset));
      } else {
        const nativeInset = this.parsePxCssVar(document.documentElement, "--workspace-native-controls-inset");
        const controlsRight = this.parsePxCssVar(document.documentElement, "--workspace-controls-right");
        fallbackInset = Math.max(16, Math.min(Math.max(nativeInset, controlsRight), maxInset));
      }

      let rightEdge = foundRightControl ? rightObstacleLeft - 8 : barRight - fallbackInset;
      if (foundRightControl && barRight >= vw - 4) rightEdge = Math.min(rightEdge, barRight - fallbackInset);

      let leftContentRight = barLeft + 12;
      if (header) {
        for (const leftEl of header.querySelectorAll('ol > li, h1, h2, [data-slot="workspace-breadcrumb-text"]')) {
          if (!this.isNodeVisible(leftEl)) continue;
          const r = leftEl.getBoundingClientRect();
          if (r.width > 0 && r.bottom > barTop && r.top < barBottom && r.left < rightEdge) {
            leftContentRight = Math.max(leftContentRight, Math.min(r.right, rightEdge));
          }
        }
      }

      const compact = rightEdge - leftContentRight < 220 || barRight - barLeft < 580;
      this._lastDockRightEdge = rightEdge;
      this._lastTopbarHeight = barHeight;
      this.root.style.setProperty("--mx-dock-top", `${top}px`);
      this.root.style.setProperty("--mx-dock-right", `${Math.max(8, Math.round(vw - rightEdge))}px`);
      this.pill.setAttribute("data-compact", compact ? "true" : "false");
    }

    syncBrandSlot() {
      if (!this.homeBrandBtn) return;
      const vw = window.innerWidth || document.documentElement.clientWidth || 1280;
      const wrapper = document.querySelector('[data-slot="sidebar-wrapper"]');
      const collapsed = this.isSidebarCollapsed();
      const logoLink = document.querySelector('a[aria-label="T3 Code home"]');
      const sidebarCtrl = document.querySelector("[data-sidebar-control]");

      const mode = !collapsed && logoLink && this.isNodeVisible(logoLink) ? "expanded" : "collapsed";
      this.homeBrandBtn.setAttribute("data-mode", mode);

      // Measure intrinsic natural width unconstrained so widening the sidebar restores full width.
      const hadMaxW = Boolean(this._lastBrandMaxW);
      if (hadMaxW) this.brandRoot.style.setProperty("--mx-brand-max-w", "none");
      const bw = Math.ceil(this.homeBrandBtn.getBoundingClientRect().width);
      if (hadMaxW) this.brandRoot.style.setProperty("--mx-brand-max-w", this._lastBrandMaxW);

      if (bw > 0) {
        if (mode === "expanded" && bw !== this._lastExpandedBrandW) {
          this._lastExpandedBrandW = bw;
          document.documentElement.style.setProperty("--mx-home-brand-w", `${bw}px`);
        } else if (mode === "collapsed" && bw !== this._lastCompactBrandW) {
          this._lastCompactBrandW = bw;
          document.documentElement.style.setProperty("--mx-home-brand-compact-w", `${bw}px`);
        }
      }

      const logoVisible = Boolean(!collapsed && logoLink && this.isNodeVisible(logoLink));
      const logoRect = logoVisible ? logoLink.getBoundingClientRect() : null;
      const ctrlVisible = Boolean(sidebarCtrl && this.isNodeVisible(sidebarCtrl));
      const controlRect = ctrlVisible ? sidebarCtrl.getBoundingClientRect() : null;

      const varSource = wrapper || document.documentElement;
      const controlsLeft =
        this.parsePxCssVar(varSource, "--workspace-controls-left") ||
        this.parsePxCssVar(document.documentElement, "--workspace-controls-left") ||
        10;
      const controlSize =
        this.parsePxCssVar(varSource, "--workspace-titlebar-control-size") ||
        this.parsePxCssVar(document.documentElement, "--workspace-titlebar-control-size") ||
        28;
      const topbarHeight =
        this.parsePxCssVar(varSource, "--workspace-topbar-height") ||
        this.parsePxCssVar(document.documentElement, "--workspace-topbar-height") ||
        this._lastTopbarHeight ||
        52;

      const slot = computeBrandSlotLayout({
        expanded: !collapsed,
        logoRect,
        controlRect,
        controlsLeft,
        controlSize,
        topbarHeight,
        brandHeight: 26,
        viewportWidth: vw,
      });

      this.homeBrandBtn.setAttribute("data-mode", slot.mode);
      this.brandRoot.style.setProperty("--mx-brand-left", `${slot.left}px`);
      this.brandRoot.style.setProperty("--mx-brand-top", `${slot.top}px`);

      let nextMaxW = "";
      if (slot.mode === "expanded" && logoRect && logoRect.width > 0 && bw > 0 && logoRect.width < bw) {
        nextMaxW = `${Math.max(24, Math.floor(logoRect.width))}px`;
      } else if (slot.mode === "collapsed") {
        const avail = Math.max(48, Math.floor(vw - slot.left - 12));
        if (bw > avail) nextMaxW = `${avail}px`;
      }
      if (nextMaxW !== (this._lastBrandMaxW || "")) {
        this._lastBrandMaxW = nextMaxW;
        if (nextMaxW) this.brandRoot.style.setProperty("--mx-brand-max-w", nextMaxW);
        else this.brandRoot.style.removeProperty("--mx-brand-max-w");
      }
    }

    syncHomeStageBounds() {
      const vw = window.innerWidth || document.documentElement.clientWidth || 1280;
      const vh = window.innerHeight || document.documentElement.clientHeight || 800;
      const inset = document.querySelector('main[data-slot="sidebar-inset"]');
      const wrapper = document.querySelector('[data-slot="sidebar-wrapper"]');

      if (this._headerResizeObserver && inset !== this._observedInset) {
        if (this._observedInset) this._headerResizeObserver.unobserve(this._observedInset);
        this._observedInset = inset;
        if (inset) this._headerResizeObserver.observe(inset);
      }
      if (this._sidebarObserver && wrapper !== this._observedWrapper) {
        this._sidebarObserver.disconnect();
        this._observedWrapper = wrapper;
        if (wrapper) {
          this._sidebarObserver.observe(wrapper, {
            attributes: true,
            attributeFilter: ["data-sidebar-state", "data-sidebar-drag-state", "style", "class"],
          });
        }
      }

      const insetRect = inset && this.isNodeVisible(inset) ? inset.getBoundingClientRect() : null;
      const brandRect = this.homeBrandBtn ? this.homeBrandBtn.getBoundingClientRect() : null;
      const pillRect = !this.state.open && this.pill ? this.pill.getBoundingClientRect() : null;
      const varSource = wrapper || document.documentElement;
      const topbarHeight =
        this.parsePxCssVar(varSource, "--workspace-topbar-height") ||
        this.parsePxCssVar(document.documentElement, "--workspace-topbar-height") ||
        this._lastTopbarHeight ||
        52;

      const layout = computeHomeStageLayout({
        insetRect,
        viewportWidth: vw,
        viewportHeight: vh,
        collapsed: this.isSidebarCollapsed(),
        brandRect,
        pillRect,
        dockRightEdge: this._lastDockRightEdge,
        topbarHeight,
      });

      this.homeRoot.style.setProperty("--mx-stage-left", `${layout.left}px`);
      this.homeRoot.style.setProperty("--mx-stage-top", `${layout.top}px`);
      this.homeRoot.style.setProperty("--mx-stage-width", `${layout.width}px`);
      this.homeRoot.style.setProperty("--mx-stage-height", `${layout.height}px`);
      this.homeRoot.style.setProperty("--mx-stage-topbar-h", `${layout.topbarHeight}px`);
      this.homeRoot.style.setProperty("--mx-stage-pad-left", `${layout.padLeft}px`);
      this.homeRoot.style.setProperty("--mx-stage-pad-right", `${layout.padRight}px`);

      if (layout.compactHeader !== this._homeCompactHeader) {
        this._homeCompactHeader = layout.compactHeader;
        if (this.state.homeOpen) this.renderHomeBoard();
      }
    }

    buildShell() {
      // Top-left Mixtape Home brand button (z-index: 55, replacing T3 Code logo slot)
      this.homeBrandDot = el("span", { class: "mx-home-brand-dot", "aria-hidden": "true" });
      this.homeBrandCount = el("span", { class: "mx-home-brand-count" }, "0");
      this.homeBrandNeeds = el("span", { class: "mx-home-brand-needs mx-hidden" }, this.homeBrandDot, this.homeBrandCount);
      this.homeBrandBtn = el(
        "button",
        {
          type: "button",
          class: "mx-home-brand",
          "data-mode": "expanded",
          "data-active": "false",
          "data-has-needs": "false",
          "aria-label": "Mixtape Home Work Board",
          "aria-pressed": "false",
          title: `Mixtape Home (${HOME_SHORTCUT_HINT})`,
          onClick: () => this.toggleHome(),
        },
        cassetteMarkSvg("mx-home-brand-mark", 15),
        el("span", { class: "mx-home-brand-word" }, "MIXTAPE"),
        this.homeBrandNeeds,
      );
      this.brandRoot.appendChild(this.homeBrandBtn);

      // Full main-pane Home Work Board stage (z-index: 35, aligned to main[data-slot="sidebar-inset"])
      this.homeTopbar = el("header", { class: "mx-home-topbar" });
      this.homeCanvas = el("div", { class: "mx-home-canvas" });
      this.homeScroll = el("div", { class: "mx-home-scroll" }, this.homeCanvas);
      this.homeToastSlot = el("div", { class: "mx-board-toast-slot" });
      this.homeStage = el(
        "section",
        { class: "mx-home-stage mx-hidden", role: "region", "aria-label": "Mixtape Home Work Board" },
        el("div", { class: "mx-trim" }),
        this.homeTopbar,
        this.homeScroll,
        this.homeToastSlot,
      );
      this.homeRoot.appendChild(this.homeStage);

      // Top-right Mixtape reel pill ONLY (z-index: 2147483000)
      this.pillReelEl = cassetteReelSvg();
      this.pillStripesEl = cassetteStripesEl();
      this.pillIconSlot = el("span", { class: "mx-pill-icon", "aria-hidden": "true" });
      this.pillLed = el("span", { class: "mx-led", "data-state": "offline" });
      this.pillText = el("span", { class: "mx-pill-label" }, "Offline");
      this.pillBadge = el("span", { class: "mx-pill-badge mx-hidden" }, "0");
      this.pill = el(
        "button",
        {
          type: "button", class: "mx-pill", "data-state": "offline", "data-icon": this.state.pillIcon,
          "aria-label": "Open Mixtape", "aria-expanded": "false", title: "Mixtape (Alt+M)",
        },
        this.pillIconSlot, this.pillLed, this.pillText, this.pillBadge,
      );
      this.pill.addEventListener("click", () => this.setOpen(!this.state.open));
      this.pill.addEventListener("keydown", (e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          this.setOpen(!this.state.open);
        }
      });

      this.backdrop = el("div", { class: "mx-backdrop mx-hidden", onClick: () => this.setOpen(false) });

      this.drawerLed = el("span", { class: "mx-led", "data-state": "offline" });
      this.drawerStatusText = el("span", null, "Offline");
      this.statusChipBtn = el(
        "button",
        {
          type: "button", class: "mx-status-chip", "aria-label": "Mixtape status and notices", title: "Mixtape status",
          onClick: () => {
            if (this.state.view.kind === "review") {
              this.state.view = { kind: "list" };
              this.renderBody();
            } else {
              this.openReviewPanel();
            }
          },
        },
        this.drawerLed, this.drawerStatusText,
      );
      this.syncBtn = btn("Sync", { title: "Sync now", onClick: () => this.triggerSync() });
      this.hubBtn = btn("Open Hub ↗", { class: "mx-hidden", onClick: () => this.openHub(this.contextualHubPath()) });
      this.settingsBtn = btn(gearIconSvg(), {
        variant: "icon", class: "mx-settings-btn", "aria-label": "Overlay settings",
        "aria-haspopup": "true", "aria-expanded": "false", title: "Overlay settings",
        onClick: (e) => { e.stopPropagation(); this.setSettingsOpen(!this.state.settingsOpen); },
      });
      const closeBtn = btn("×", { variant: "icon", "aria-label": "Close Mixtape", onClick: () => this.setOpen(false) });

      this.iconToggleButtons = {};
      const iconOptions = [
        { id: "reel", label: "Reel", preview: cassetteReelSvg },
        { id: "stripes", label: "Stripes", preview: cassetteStripesEl },
      ].map((opt) => {
        const active = this.state.pillIcon === opt.id;
        const optBtn = el(
          "button",
          {
            type: "button", class: active ? "mx-icon-opt active" : "mx-icon-opt",
            "data-icon-choice": opt.id, "aria-pressed": active ? "true" : "false",
            onClick: () => this.setPillIcon(opt.id),
          },
          el("span", { class: "mx-icon-opt-preview", "aria-hidden": "true" }, opt.preview()),
          el("span", { class: "mx-icon-opt-label" }, el("span", { class: "mx-icon-opt-dot", "aria-hidden": "true" }), el("span", null, opt.label)),
        );
        this.iconToggleButtons[opt.id] = optBtn;
        return optBtn;
      });

      this.settingsPopover = el(
        "div",
        { class: "mx-popover mx-hidden", role: "dialog", "aria-label": "Overlay settings", onClick: (e) => e.stopPropagation() },
        el("div", { class: "mx-popover-title" }, "Toolbar button icon"),
        el("div", { class: "mx-icon-grid", role: "group", "aria-label": "Toolbar button icon" }, iconOptions),
      );

      const header = el(
        "div", { class: "mx-header" },
        el("div", { class: "mx-brand" }, cassetteMarkSvg(), el("span", { class: "mx-wordmark" }, "MIXTAPE"), this.statusChipBtn),
        el("div", { class: "mx-header-actions" }, this.syncBtn, this.hubBtn, this.settingsBtn, closeBtn),
        this.settingsPopover,
      );

      this.attentionSlot = el("div");
      this.tabButtons = {};
      this.tabsBar = el("div", { class: "mx-tabs", role: "tablist" });
      this.renderTabs();

      this.searchInput = el("input", {
        type: "search", class: "mx-input", placeholder: "Filter…", "aria-label": "Filter items",
        onInput: (e) => {
          this.state.search = e.target.value;
          if (this.state.view.kind === "list") this.renderBody();
        },
      });
      this.newBtn = btn("+ Add skill", { variant: "primary", onClick: () => this.openNewForm() });
      this.toolbar = el("div", { class: "mx-toolbar" }, this.searchInput, this.newBtn);
      this.bannerSlot = el("div");
      this.body = el("div", { class: "mx-body" });

      this.drawer = el(
        "aside",
        {
          class: "mx-drawer mx-hidden", role: "dialog", "aria-label": "Mixtape",
          onClick: () => { if (this.state.settingsOpen) this.setSettingsOpen(false); },
        },
        el("div", { class: "mx-trim" }),
        header,
        this.attentionSlot,
        el("div", { class: "mx-tabs-wrap" }, this.tabsBar),
        this.toolbar,
        this.bannerSlot,
        this.body,
      );

      this.lightboxSlot = el("div");
      this.updatePillIcon();
      this.root.append(this.pill, this.backdrop, this.drawer, this.lightboxSlot);
    }

    setSettingsOpen(open) {
      const next = Boolean(open);
      this.state.settingsOpen = next;
      if (this.settingsPopover) this.settingsPopover.classList.toggle("mx-hidden", !next);
      if (this.settingsBtn) this.settingsBtn.setAttribute("aria-expanded", next ? "true" : "false");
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
      for (const [id, optBtn] of Object.entries(this.iconToggleButtons || {})) {
        const active = id === mode;
        optBtn.classList.toggle("active", active);
        optBtn.setAttribute("aria-pressed", active ? "true" : "false");
      }
    }

    bindGlobalEvents() {
      const deferDock = (prop) => {
        if (this[prop]) window.clearTimeout(this[prop]);
        this[prop] = window.setTimeout(() => { this[prop] = null; this.scheduleDockSync(); }, 120);
      };
      this._keyDockTimer = this._clickDockTimer = this._reattachTimer = null;

      this._onKeydown = (e) => {
        const ownShadows = [this.homeShadow, this.shadow, this.brandShadow];
        if (e.key === "Escape") {
          if (this.state.lightbox) {
            e.preventDefault();
            this.closeLightbox();
          } else if (this.state.settingsOpen) {
            e.preventDefault();
            this.setSettingsOpen(false);
          } else if (this.state.open) {
            e.preventDefault();
            this.setOpen(false);
          } else if (this.state.homeOpen) {
            if (e.defaultPrevented) return;
            e.preventDefault();
            this.closeHome();
          }
          return;
        }
        if ((e.metaKey || e.ctrlKey) && e.shiftKey && !e.altKey && !e.repeat && e.key.toLowerCase() === "h") {
          if (isEditableEvent(e, ownShadows)) return;
          e.preventDefault();
          this.toggleHome();
        } else if (e.altKey && !e.ctrlKey && !e.metaKey && !e.repeat && e.key.toLowerCase() === "m") {
          e.preventDefault();
          this.setOpen(!this.state.open);
        } else if (
          this.state.homeOpen &&
          !this.state.lightbox &&
          !this.state.open &&
          !this.state.settingsOpen &&
          !e.defaultPrevented &&
          !e.metaKey &&
          !e.ctrlKey &&
          !e.altKey &&
          !e.shiftKey &&
          !e.repeat &&
          /^[1-9]$/.test(e.key) &&
          !isEditableEvent(e, ownShadows)
        ) {
          const choiceBtn = this.findActiveNeedChoiceButton(e.key);
          if (choiceBtn && !choiceBtn.disabled) {
            e.preventDefault();
            choiceBtn.click();
          }
        } else if (
          this.state.open &&
          (e.metaKey || e.ctrlKey) &&
          e.key.toLowerCase() === "s" &&
          (this.state.view.kind === "detail" ||
            (this.state.view.kind === "new" && (this.state.view.resource !== "skill" || this.state.view.mode === "write")))
        ) {
          if (this.state.view.editing || this.state.view.kind === "new") {
            e.preventDefault();
            this.saveActiveItem();
          }
        } else if (!this.state.open && (e.metaKey || e.ctrlKey || e.altKey)) {
          this.scheduleDockSync();
          deferDock("_keyDockTimer");
        }
      };
      window.addEventListener("keydown", this._onKeydown);

      this._syncTheme = () => {
        const t = detectTheme();
        this.root.setAttribute("data-theme", t);
        if (this.homeRoot) this.homeRoot.setAttribute("data-theme", t);
        if (this.brandRoot) this.brandRoot.setAttribute("data-theme", t);
      };
      this._mql = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;
      if (this._mql) this._mql.addEventListener("change", this._syncTheme);
      this._themeObserver = new MutationObserver(this._syncTheme);
      this._themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ["class", "data-theme", "style"] });

      this._onResize = () => this.scheduleDockSync();
      window.addEventListener("resize", this._onResize);

      this._onLocationChange = () => {
        const nextHref = window.location.href;
        if (nextHref !== this._lastHref) {
          this._lastHref = nextHref;
          if (this.state.homeOpen) this.closeHome();
        }
        this.scheduleDockSync();
      };
      window.addEventListener("popstate", this._onLocationChange);
      window.addEventListener("hashchange", this._onLocationChange);
      if (window.navigation && typeof window.navigation.addEventListener === "function") {
        window.navigation.addEventListener("currententrychange", this._onLocationChange);
      } else if (window.history && typeof window.history.pushState === "function") {
        this._origPushState = window.history.pushState;
        this._origReplaceState = window.history.replaceState;
        const self = this;
        window.history.pushState = function (...args) {
          const ret = self._origPushState.apply(this, args);
          self._onLocationChange();
          return ret;
        };
        window.history.replaceState = function (...args) {
          const ret = self._origReplaceState.apply(this, args);
          self._onLocationChange();
          return ret;
        };
      }

      this._onWindowClick = (e) => {
        const target = e.target;
        if (this.isOwnOverlayNode(target)) return;

        const isUnmodifiedPrimary =
          e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;

        if (target && typeof target.closest === "function") {
          const logoLink = target.closest('a[aria-label="T3 Code home"]');
          if (logoLink && isUnmodifiedPrimary && !this._bypassHomeIntercept) {
            e.preventDefault();
            e.stopPropagation();
            e.stopImmediatePropagation();
            this.toggleHome();
            return;
          }

          if (this.state.homeOpen && isUnmodifiedPrimary) {
            const inSidebar = target.closest(
              '[data-slot="sidebar-container"][data-app-sidebar], [data-mobile="true"][data-slot="sidebar"]',
            );
            if (inSidebar) {
              const isExcluded = Boolean(
                target.closest(
                  'button[data-sidebar-row][aria-expanded], [data-sidebar="rail"], [data-sidebar-control], input, textarea, select',
                ),
              );
              const isDismissTarget = Boolean(
                !isExcluded &&
                  target.closest(
                    'li[data-thread-item] [data-sidebar-row], [data-testid="sidebar-draft-row"], [data-sidebar="footer"] button, [data-sidebar="menu-button"][aria-label="New thread"], [data-sidebar-action-for]',
                  ),
              );
              if (isDismissTarget) {
                this.closeHome();
              }
            }
          }
        }

        deferDock("_clickDockTimer");
      };
      window.addEventListener("click", this._onWindowClick, true);

      this._dockHeader = this._dockControls = this._observedInset = this._observedWrapper = null;
      if (typeof ResizeObserver !== "undefined") {
        this._headerResizeObserver = new ResizeObserver(() => this.scheduleDockSync());
        this._headerResizeObserver.observe(document.documentElement);
        if (this.homeBrandBtn) this._headerResizeObserver.observe(this.homeBrandBtn);
      }
      this._sidebarObserver = new MutationObserver(() => this.scheduleDockSync());
      this._dockCheckTimer = window.setInterval(() => {
        if (
          !this._dockHeader ||
          !this._dockHeader.isConnected ||
          (this._dockControls && !this._dockControls.isConnected) ||
          (this._observedInset && !this._observedInset.isConnected) ||
          (this._observedWrapper && !this._observedWrapper.isConnected)
        ) {
          this.scheduleDockSync();
        }
      }, 1000);

      this._bodyObserver = new MutationObserver(() => {
        if (this._reattachTimer) return;
        this._reattachTimer = window.setTimeout(() => {
          this._reattachTimer = null;
          this.ensureBrandDocStyle();
          if (document.body) {
            if (!document.body.contains(this.homeHost)) document.body.appendChild(this.homeHost);
            if (!document.body.contains(this.brandHost)) document.body.appendChild(this.brandHost);
            if (!document.body.contains(this.host)) document.body.appendChild(this.host);
          }
          this.scheduleDockSync();
        }, 120);
      });
      if (document.body) this._bodyObserver.observe(document.body, { childList: true });

      this._onPageHide = () => this.destroy();
      window.addEventListener("pagehide", this._onPageHide, { once: true });
    }

    destroy() {
      this._destroyed = true;
      for (const k of ["pollTimer", "_dockCheckTimer"]) {
        if (this[k]) { window.clearInterval(this[k]); this[k] = null; }
      }
      if (this._dockRaf) { window.cancelAnimationFrame(this._dockRaf); this._dockRaf = null; }
      for (const k of ["_clickDockTimer", "_keyDockTimer", "_reattachTimer", "_boardToastTimer"]) {
        if (this[k]) { window.clearTimeout(this[k]); this[k] = null; }
      }
      if (this._onKeydown) window.removeEventListener("keydown", this._onKeydown);
      if (this._onResize) window.removeEventListener("resize", this._onResize);
      if (this._onPageHide) window.removeEventListener("pagehide", this._onPageHide);
      if (this._onLocationChange) {
        window.removeEventListener("popstate", this._onLocationChange);
        window.removeEventListener("hashchange", this._onLocationChange);
        if (window.navigation && typeof window.navigation.removeEventListener === "function") {
          window.navigation.removeEventListener("currententrychange", this._onLocationChange);
        }
      }
      if (this._origPushState) {
        window.history.pushState = this._origPushState;
        this._origPushState = null;
      }
      if (this._origReplaceState) {
        window.history.replaceState = this._origReplaceState;
        this._origReplaceState = null;
      }
      if (this._onWindowClick) window.removeEventListener("click", this._onWindowClick, true);
      if (this._mql && this._syncTheme) this._mql.removeEventListener("change", this._syncTheme);
      for (const obs of [this._headerResizeObserver, this._sidebarObserver, this._themeObserver, this._bodyObserver]) {
        if (obs) obs.disconnect();
      }
      if (this.brandDocStyle && this.brandDocStyle.parentNode) {
        this.brandDocStyle.parentNode.removeChild(this.brandDocStyle);
      }
      for (const node of [this.host, this.homeHost, this.brandHost]) {
        if (node && node.parentNode) node.parentNode.removeChild(node);
      }
      document.documentElement.style.removeProperty("--mx-home-brand-w");
      document.documentElement.style.removeProperty("--mx-home-brand-compact-w");
      globalThis.__MIXTAPE_T3_OVERLAY__ = false;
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
          btn("×", {
            variant: "icon",
            style: { height: "20px", width: "20px", fontSize: "12px" },
            "aria-label": "Dismiss",
            onClick: () => this.setBanner(null, null),
          }),
        ),
      );
    }

    backToListBtn(clearBanner = true, refreshAttention = false) {
      return btn("← Back", {
        onClick: () => {
          this._detailReqSeq++;
          this.state.detailLoading = false;
          this.state.view = { kind: "list" };
          if (clearBanner) this.setBanner(null, null);
          this.renderBody();
          if (refreshAttention) this.renderAttentionBar();
        },
      });
    }

    readonlyHubNote(text, hubPath, hubUrl) {
      return el(
        "div",
        { class: "mx-readonly-note" },
        el("span", null, text),
        hubUrl ? btn("Open in Hub ↗", { onClick: () => this.openHub(hubPath) }) : null,
      );
    }

    getAgents() {
      return resolveAgents(this.state.status);
    }

    getDiscoveredProjects() {
      return discoverProjects({
        items: this.state.items,
        selectedProjects: this.state.view && this.state.view.selectedProjects,
      });
    }

    visibleTabs() {
      return computeVisibleTabs(this.state.features);
    }

    boardNeedsCount() {
      const b = this.state.board;
      return b && Array.isArray(b.waiting_on_you) ? b.waiting_on_you.length : 0;
    }

    updateHomeBrandUi() {
      const count = this.boardNeedsCount();
      const hasNeeds = count > 0;
      const active = Boolean(this.state.homeOpen);
      if (this.homeBrandBtn) {
        this.homeBrandBtn.setAttribute("data-active", active ? "true" : "false");
        this.homeBrandBtn.setAttribute("data-has-needs", hasNeeds ? "true" : "false");
        this.homeBrandBtn.setAttribute("aria-pressed", active ? "true" : "false");
        this.homeBrandBtn.setAttribute(
          "aria-label",
          hasNeeds
            ? `Mixtape Home Work Board (${count} waiting on you)`
            : "Mixtape Home Work Board",
        );
      }
      if (this.homeBrandCount) this.homeBrandCount.textContent = String(count);
      if (this.homeBrandNeeds) this.homeBrandNeeds.classList.toggle("mx-hidden", !hasNeeds);
      this.scheduleDockSync();
    }

    renderTabs() {
      if (!this.tabsBar) return;
      const tabs = this.visibleTabs();
      if (!tabs.some((t) => t.id === this.state.tab)) this.state.tab = "skills";
      this.tabsBar.textContent = "";
      this.tabsBar.setAttribute("data-many", tabs.length > 5 ? "true" : "false");
      this.tabButtons = {};
      for (const t of tabs) {
        const tabBtn = el(
          "button",
          {
            type: "button", class: "mx-tab", role: "tab", "data-tab": t.id,
            "aria-selected": t.id === this.state.tab ? "true" : "false",
            onClick: () => this.selectTab(t.id),
            onMouseenter: () => this.prefetchTab(t.id),
            onFocus: () => this.prefetchTab(t.id),
          },
          el("span", { class: "mx-tab-lamp", style: { background: t.color, color: t.color } }),
          el("span", null, t.label),
        );
        this.tabButtons[t.id] = tabBtn;
        this.tabsBar.appendChild(tabBtn);
      }
    }

    setTabCache(tabId, data) {
      this.cache.setTab(tabId, data);
    }

    commitTabPatch(tabId) {
      this.cache.commitTabPatch(tabId);
    }

    invalidateTabs(tabIds, revalidateCached = false) {
      this.cache.invalidateTabs(tabIds);
      if (revalidateCached) {
        for (const t of tabIds) {
          if (this.state.items[t] !== null || this.state.tab === t) {
            this.loadTab(t, { background: true, force: true });
          }
        }
      }
    }

    getDetailVersion(cacheKey) { return this.cache.getDetailVersion(cacheKey); }
    bumpDetailVersion(cacheKey) { return this.cache.bumpDetailVersion(cacheKey); }
    setDetailCache(cacheKey, data) { this.cache.setDetail(cacheKey, data); }

    prefetchTab(tabId) {
      if (!this.state.open || !this.state.status || !this.state.status.hub_reachable) return;
      if (this.state.items[tabId] !== null || this.inFlightTabs.has(tabId) || this.state.tabErrors[tabId]) return;
      this.loadTab(tabId, { background: true, silent: true });
    }

    async syncFeatureFlags() {
      const st = this.state.status || {};
      let changed = false;
      for (const [key, statusKey, probedKey] of [
        ["artifacts", "artifacts_enabled", "probedArtifacts"],
        ["subagents", "subagents_enabled", "probedSubagents"],
      ]) {
        if (typeof st[statusKey] === "boolean") {
          if (this.state.features[key] !== st[statusKey]) {
            this.state.features[key] = st[statusKey];
            changed = true;
          }
          this.state.features[probedKey] = true;
        } else if (st.hub_reachable && this.state.open && !this.state.features[probedKey]) {
          this.state.features[probedKey] = true;
          api(`/${key}`)
            .then((res) => {
              const on = Boolean(res && res.enabled);
              if (on) this.setTabCache(key, res);
              if (this.state.features[key] !== on) {
                this.state.features[key] = on;
                this.renderTabs();
              }
            })
            .catch(() => {});
        }
      }
      if (changed) this.renderTabs();
    }

    contextualHubPath() {
      if (this.state.view && this.state.view.kind === "review") return "/";
      return ALL_TABS.some((t) => t.id === this.state.tab) ? `/${this.state.tab}` : "/";
    }

    async openHub(path = "", opts = {}) {
      const cleanPath = typeof path === "string" && path.startsWith("/") ? path : "";
      try {
        const res = await client.openHub(cleanPath, opts);
        if (res && res.opened === "web" && res.url) {
          const safe = safeHttpUrl(res.url);
          if (safe) window.open(safe, "_blank", "noopener,noreferrer");
        } else if (res && res.opened === "desktop") {
          this.setBanner("ok", res.method === "focus" ? "Focused Mixtape Desktop." : "Launched Mixtape Desktop.");
        }
      } catch (err) {
        const fallbackBase = safeHttpUrl(this.state.status && this.state.status.hub_url);
        const target = fallbackBase ? safeHttpUrl(`${fallbackBase.replace(/\/$/, "")}${cleanPath}`) : "";
        if (target) { window.open(target, "_blank", "noopener,noreferrer"); return; }
        this.setBanner("error", (err && err.message) || "Couldn't open Mixtape hub.");
      }
    }

    attentionCount() {
      return computeAttentionCount(this.state.status, this.state.review);
    }

    renderAttentionBar() {
      this.attentionSlot.textContent = "";
      const count = this.attentionCount();
      if (count <= 0) return;

      const st = this.state.status || {};
      const firstTitle =
        (this.state.review && Array.isArray(this.state.review.items) && this.state.review.items[0] && this.state.review.items[0].title) ||
        (Array.isArray(st.problems) && st.problems[0]) ||
        (count === 1 ? "1 item needs review" : `${count} items need review`);

      const viewingReview = this.state.view && this.state.view.kind === "review";
      this.attentionSlot.appendChild(
        el(
          "button",
          {
            type: "button", class: "mx-attention-bar", "aria-expanded": viewingReview ? "true" : "false",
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
            "span", { class: "mx-attention-left" },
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
      const stateKey = computeStatusState(st, { syncing: this.state.syncing, attentionCount: attention });
      const label = statusLabel(stateKey);

      this.pill.setAttribute("data-state", stateKey);
      this.pillLed.setAttribute("data-state", stateKey);
      this.pillText.textContent = label;
      this.pillBadge.textContent = String(attention);
      this.pillBadge.classList.toggle("mx-hidden", attention <= 0);

      this.drawerLed.setAttribute("data-state", stateKey);
      this.drawerStatusText.textContent = label;
      this.statusChipBtn.setAttribute("data-attention", attention > 0 ? "true" : "false");
      const tooltipParts = [
        st.release ? `Update #${st.release}` : null,
        st.machine || null,
        attention > 0
          ? attention === 1 ? "1 notice — click to review" : `${attention} notices — click to review`
          : "Click for Review & Notices",
      ].filter(Boolean);
      this.statusChipBtn.title = tooltipParts.join(" · ");

      this.hubBtn.classList.toggle("mx-hidden", !safeHttpUrl(st.hub_url));
      this.syncBtn.disabled = this.state.syncing;
      this.syncBtn.textContent = this.state.syncing ? "Syncing…" : "Sync";
      this.syncFeatureFlags();
      this.renderAttentionBar();
    }

    async refreshStatus() {
      const prevError = this.state.lastError;
      try {
        this.state.status = await client.getStatus();
        this.state.lastError = null;
        if (prevError && this.state.banner && this.state.banner.text === prevError) this.setBanner(null, null);
      } catch (err) {
        const msg = (err && err.message) || "Couldn't reach Mixtape overlay API.";
        this.state.lastError = msg;
        this.state.status = { ...this.state.status, state: "offline", hub_reachable: false };
        if (this.state.open && !this.state.banner) this.setBanner("error", msg);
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
        const data = await client.getReview();
        this.state.review = data;
        if (typeof data.count === "number") this.state.status = { ...this.state.status, review_count: data.count };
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
        const res = await client.bringInReview({ ids, all });
        const broughtList = Array.isArray(res && res.brought_in) ? res.brought_in : Array.isArray(res && res.brought) ? res.brought : [];
        const brought = broughtList.length;
        const left = Array.isArray(res && res.left) ? res.left : [];
        if (left.length > 0 && brought === 0) {
          this.setBanner("warn", (left[0] && left[0].why) || "Left for the owner on the hub.");
        } else if (left.length > 0) {
          this.setBanner("warn", `Brought in ${brought}; ${left.length} left for the owner on the hub.`);
        } else {
          this.setBanner("ok", brought > 1 ? `Brought in ${brought} items · Syncing.` : "Brought in · Syncing to machines.");
        }

        applyReviewBringInLocally(this.state.review, { broughtList, left, all });

        this.invalidateTabs(["skills", "memory", "hooks", "mcp", "subagents"], true);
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
      const items = review && Array.isArray(review.items) ? review.items : [];
      const canBringIn = items.filter((it) => it.fix === "bring_in" && it.id).length;
      const hubUrl = (review && review.hub_url) || (this.state.status && this.state.status.hub_url) || "";

      this.body.appendChild(
        el(
          "div", { class: "mx-detail-head" },
          el(
            "div", { class: "mx-detail-bar" },
            this.backToListBtn(false, true),
            el(
              "div", { class: "mx-header-actions" },
              btn(this.state.reviewLoading ? "Checking…" : "Refresh", {
                disabled: this.state.reviewLoading, onClick: () => this.loadReview(),
              }),
              canBringIn > 0
                ? btn(this.state.reviewBusyId === "__all__" ? "Bringing in…" : `Bring in all (${canBringIn})`, {
                    variant: "primary", disabled: Boolean(this.state.reviewBusyId),
                    onClick: () => this.bringInReview([], true),
                  })
                : null,
            ),
          ),
          el(
            "div", { class: "mx-detail-bar" },
            el("h2", { class: "mx-detail-title" }, "Review & Notices"),
            chip(String(items.length), items.length > 0 ? "warn" : "ok"),
          ),
        ),
      );

      if (review && review.hub_reachable === false && review.hub_error) {
        this.body.appendChild(el("div", { class: "mx-readonly-note" }, el("span", null, `Hub offline: ${review.hub_error}`)));
      }
      if (this.state.reviewLoading && !review) {
        this.body.appendChild(emptyBox("Checking hub & local notices…"));
        return;
      }
      if (!items.length) {
        this.body.appendChild(emptyBox("All clear — no pending review items or local machine notices."));
        return;
      }

      this.body.appendChild(
        el(
          "div", { class: "mx-list" },
          items.map((item) => {
            const canBring = item.fix === "bring_in" && typeof item.id === "string" && item.id;
            const hubPath = reviewItemHubPath(item, hubUrl);
            const guidance = cleanReviewHow(item.how);
            const actionBtn = canBring
              ? btn(this.state.reviewBusyId === item.id ? "Bringing in…" : "Bring in", {
                  variant: "primary", disabled: Boolean(this.state.reviewBusyId),
                  onClick: () => this.bringInReview([item.id], false),
                })
              : safeHttpUrl(hubUrl)
                ? btn("Open in Hub ↗", {
                    onClick: () => this.openHub(hubPath, {
                      preferBrowserIfCold: hubPath.includes("?") || hubPath.startsWith("/mcp/bring-in/"),
                    }),
                  })
                : null;

            return el(
              "div", { class: "mx-review-card", "data-fix": item.fix || "on_machine" },
              el("div", { class: "mx-card-top" }, el("span", { class: "mx-card-name" }, item.title || "Notice"), chip(reviewKindLabel(item.kind), canBring ? "ok" : "warn")),
              item.machine ? metaRow(chip(item.machine)) : null,
              guidance ? el("div", { class: "mx-review-how" }, guidance) : null,
              actionBtn ? el("div", { class: "mx-review-actions" }, actionBtn) : null,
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
        const res = await client.triggerSync();
        if (res && res.status) this.state.status = res.status;
        this.invalidateTabs(Object.keys(this.tabFetchedAt), false);
        this.setBanner("ok", "Sync triggered.");
        if (this.state.view.kind === "review") {
          await this.loadReview({ background: Boolean(this.state.review) });
        } else {
          await this.loadTab(this.state.tab, { background: this.state.items[this.state.tab] !== null, force: true });
        }
        if (this.state.homeOpen) {
          this.refreshBoard({ background: Boolean(this.state.board), force: true });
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

    openHome() {
      this.state.homeOpen = true;
      this._lastHref = window.location.href;
      const theme = detectTheme();
      if (this.homeRoot) {
        this.homeRoot.setAttribute("data-theme", theme);
        this.homeRoot.setAttribute("data-open", "true");
      }
      if (this.homeStage) this.homeStage.classList.remove("mx-hidden");
      this.updateHomeBrandUi();
      this.syncLayout();
      this.renderHomeBoard();
      this.renderBoardToast();
      this.refreshBoard({ background: Boolean(this.state.board), force: true });
    }

    closeHome() {
      if (!this.state.homeOpen) return;
      this.state.homeOpen = false;
      this.closeLightbox();
      if (this.homeRoot) this.homeRoot.setAttribute("data-open", "false");
      if (this.homeStage) this.homeStage.classList.add("mx-hidden");
      this.updateHomeBrandUi();
    }

    toggleHome() {
      if (this.state.homeOpen) {
        this.closeHome();
      } else {
        this.openHome();
      }
    }

    routerContext() {
      return {
        hasDesktopBridge: typeof window !== "undefined" && window.desktopBridge !== undefined,
        hash: (typeof window !== "undefined" && window.location && window.location.hash) || "",
        protocol: (typeof window !== "undefined" && window.location && window.location.protocol) || "",
      };
    }

    navigateSpaPath(path) {
      const cleanPath = typeof path === "string" && path.startsWith("/") ? path : "/";
      const useHash = isHashRouterMode(this.routerContext());
      try {
        if (useHash) {
          const nextHash = `#${cleanPath}`;
          if (window.location.hash === nextHash) {
            window.dispatchEvent(new PopStateEvent("popstate"));
          } else {
            window.location.hash = nextHash;
          }
          this._lastHref = window.location.href;
          return true;
        }
        window.history.pushState({}, "", cleanPath);
        window.dispatchEvent(new PopStateEvent("popstate"));
        this._lastHref = window.location.href;
        return true;
      } catch {
        try {
          window.location.assign(useHash ? `#${cleanPath}` : cleanPath);
          return true;
        } catch {
          return false;
        }
      }
    }

    startNewChat() {
      this.closeHome();
      this._bypassHomeIntercept = true;
      try {
        const homeLink = document.querySelector('a[aria-label="T3 Code home"]');
        if (homeLink) {
          homeLink.click();
          return true;
        }
        const newThreadBtn = document.querySelector('button[data-sidebar="menu-button"][aria-label="New thread"]');
        if (newThreadBtn) {
          newThreadBtn.click();
          return true;
        }
        return this.navigateSpaPath("/");
      } finally {
        this._bypassHomeIntercept = false;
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
          const cached = this.state.items[this.state.tab] !== null;
          if (cached) this.renderBody();
          this.loadTab(this.state.tab, { background: cached });
        } else {
          this.renderBody();
          if (this.state.items[this.state.tab] === null) this.loadTab(this.state.tab, { background: true, silent: true });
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
      for (const [id, tabBtn] of Object.entries(this.tabButtons)) {
        tabBtn.setAttribute("aria-selected", id === tabId ? "true" : "false");
      }
      this.updateToolbar();
      this.renderAttentionBar();
      const cached = this.state.items[tabId] !== null;
      if (cached) this.renderBody();
      this.loadTab(tabId, { background: cached });
    }

    updateToolbar() {
      this.toolbar.classList.toggle("mx-hidden", this.state.view.kind !== "list");
      const labels = { skills: "+ Add skill", subagents: "+ New subagent", memory: "+ New note" };
      const label = labels[this.state.tab];
      this.newBtn.classList.toggle("mx-hidden", !label);
      if (label) this.newBtn.textContent = label;
    }

    async loadTab(tabId, opts = {}) {
      const options = typeof opts === "boolean" ? { force: opts, background: false } : (opts || {});
      const force = Boolean(options.force);
      const hasCached = this.state.items[tabId] !== null;
      const background = options.background !== undefined ? Boolean(options.background) : hasCached;
      const silent = Boolean(options.silent);
      const skipRender = Boolean(options.skipRender);
      const isFresh = this.cache.isTabFresh(tabId);
      const isActiveList = () => this.state.open && this.state.view.kind === "list" && this.state.tab === tabId;

      if (tabId === "skills" && this.cache.pendingSkillMutations > 0 && !force && hasCached) return this.state.items.skills;

      if (!force && hasCached) {
        if (!background && !silent && !skipRender && isActiveList()) this.renderBody();
        if (isFresh) return this.state.items[tabId];
      }

      const startVersion = this.tabVersions[tabId] || 0;
      const existing = this.inFlightTabs.get(tabId);
      if (existing && !(force && existing.version < startVersion)) {
        if (!silent && existing.silent) existing.silent = false;
        if (!hasCached && !background && !silent && !skipRender && isActiveList()) this.renderBody();
        return existing.promise;
      }

      this.state.tabErrors[tabId] = null;
      const entry = { promise: null, version: startVersion, silent };
      const clearEntry = () => { if (this.inFlightTabs.get(tabId) === entry) this.inFlightTabs.delete(tabId); };

      const promise = (async () => {
        try {
          const data = await client.listTab(tabId);
          clearEntry();
          if ((this.tabVersions[tabId] || 0) !== startVersion || (tabId === "skills" && this.cache.pendingSkillMutations > 0)) {
            return this.state.items[tabId];
          }
          const serialized = safeSerialize(data);
          const changed = this.state.items[tabId] === null || serialized !== this.tabSerialized[tabId];
          this.setTabCache(tabId, data);

          if (tabId === "skills" && this.cache.pendingSkillMutations === 0 && this.state.view.kind === "detail" && this.state.view.resource === "skill") {
            const v = this.state.view;
            const summary = this.findSkillSummary(v.scope, v.name);
            if (summary) {
              const placement = normalizeSkillPlacement(summary.placement);
              const nextOff = placement.agents_off;
              const nextOnly = placement.only_projects;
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
                if (this.state.open && !v.editing) this.renderBody();
              }
            }
          }

          if (changed && isActiveList()) this.renderBody();
          return data;
        } catch (err) {
          clearEntry();
          if ((this.tabVersions[tabId] || 0) !== startVersion) return null;
          if (this.state.items[tabId] === null && !entry.silent) {
            const msg = (err && err.message) || `Couldn't load ${tabId}.`;
            this.state.tabErrors[tabId] = msg;
            if (this.state.open && this.state.tab === tabId) this.setBanner("error", msg);
            if (isActiveList()) this.renderBody();
          }
          return null;
        } finally {
          clearEntry();
        }
      })();

      entry.promise = promise;
      this.inFlightTabs.set(tabId, entry);
      if (!hasCached && !background && !silent && !skipRender && isActiveList()) this.renderBody();
      return promise;
    }

    ensureTabLoaded(tabId) {
      if (this.state.items[tabId] !== null) return true;
      const errMsg = this.state.tabErrors[tabId];
      if (errMsg && !this.inFlightTabs.has(tabId)) {
        this.body.appendChild(
          emptyBox(
            el("div", { style: { marginBottom: "8px" } }, errMsg),
            btn("Retry", {
              onClick: () => {
                this.state.tabErrors[tabId] = null;
                this.loadTab(tabId, { background: false, force: true });
              },
            }),
          ),
        );
        return false;
      }
      this.loadTab(tabId, { background: false, skipRender: true });
      this.body.appendChild(emptyBox("Loading…"));
      return false;
    }

    activeTabColor() {
      const t = ALL_TABS.find((x) => x.id === this.state.tab);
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
        this.body.appendChild(emptyBox("Loading…"));
        return;
      }

      if (v.kind === "review") this.renderReviewView();
      else if (v.kind === "detail") this.renderDetail();
      else if (v.kind === "new") this.renderNewForm();
      else {
        const renderers = {
          skills: () => this.renderSkillsList(),
          instructions: () => this.renderInstructionsList(),
          memory: () => this.renderMemoryList(),
          hooks: () => this.renderHooksList(),
          mcp: () => this.renderMcpList(),
          subagents: () => this.renderSubagentsList(),
          artifacts: () => this.renderArtifactsList(),
        };
        if (renderers[this.state.tab]) renderers[this.state.tab]();
      }
      if (preserveScroll) this.body.scrollTop = prevScroll;
    }

    // -------------------------------------------------------------------------
    // Live Work Board (Full Main-Pane Home Stage, z-index: 35)
    // -------------------------------------------------------------------------

    isHomeActive() {
      return Boolean(this.state.homeOpen);
    }

    renderBoardToast() {
      if (!this.homeToastSlot) return;
      this.homeToastSlot.textContent = "";
      const toast = this.state.boardToast;
      if (!toast) return;
      this.homeToastSlot.appendChild(
        el(
          "div",
          {
            class: toast.kind === "error" ? "mx-board-toast error" : "mx-board-toast",
            role: "status",
          },
          el("span", null, toast.text),
          btn("×", {
            variant: "sm ghost",
            "aria-label": "Dismiss",
            onClick: () => this.setBoardToast(null, null),
          }),
        ),
      );
    }

    setBoardToast(kind, text) {
      if (this._boardToastTimer) {
        window.clearTimeout(this._boardToastTimer);
        this._boardToastTimer = null;
      }
      this.state.boardToast = text ? { kind, text } : null;
      if (text) {
        this._boardToastTimer = window.setTimeout(() => {
          this._boardToastTimer = null;
          this.state.boardToast = null;
          this.renderBoardToast();
        }, 4200);
      }
      this.renderBoardToast();
    }

    isTypingBoardReply() {
      const activeEl = this.homeShadow && this.homeShadow.activeElement;
      return Boolean(activeEl && activeEl.classList && activeEl.classList.contains("mx-board-reply-input"));
    }

    boardHeaderSubtitle() {
      const machineName = (this.state.board && this.state.board.machine_name) || "This machine";
      const updatedAgo = this.state.boardFetchedAt ? formatRelativeTime(this.state.boardFetchedAt) : "";
      return [machineName, updatedAgo].filter(Boolean).join(" · ");
    }

    syncBoardChromeMeta() {
      if (this._boardRefreshBtn) {
        this._boardRefreshBtn.disabled = Boolean(this.state.boardLoading);
        this._boardRefreshBtn.textContent = this.state.boardLoading ? "Refreshing…" : "Refresh";
      }
      if (this.homeStage) {
        const subText = this.boardHeaderSubtitle();
        for (const subEl of this.homeStage.querySelectorAll("[data-board-sub]")) {
          subEl.textContent = subText;
          subEl.classList.toggle("mx-hidden", !subText);
        }
      }
    }

    async refreshBoard(opts = {}) {
      const background = Boolean(opts && opts.background);
      const silent = Boolean(opts && opts.silent);
      const force = Boolean(opts && opts.force);
      if (this._boardInFlight && !force) return this._boardInFlight;

      const reqSeq = ++this._boardReqSeq;
      this.state.boardLoading = true;
      if (!this.state.board && !background && !silent && this.isHomeActive()) {
        this.renderHomeBoard();
      } else if (this.isHomeActive()) {
        this.syncBoardChromeMeta();
      }

      const promise = (async () => {
        try {
          const data = await client.getBoard();
          if (reqSeq !== this._boardReqSeq) return null;

          const fingerprint = boardSemanticFingerprint(data);
          const hadError = Boolean(this.state.boardError);
          const changed = fingerprint !== this._boardSerialized || !this.state.board;
          this.state.board = data;
          this.state.boardError = null;
          this.state.boardFetchedAt = Date.now();
          this.state.boardLoading = false;
          this.updateHomeBrandUi();

          if (this.isHomeActive()) {
            const canRenderCanvas = !this.isTypingBoardReply() || force || !background;
            if (canRenderCanvas && (changed || hadError || !this._boardHasRendered)) {
              this._boardSerialized = fingerprint;
              this.renderHomeBoard();
            } else {
              if (!changed) this._boardSerialized = fingerprint;
              this.syncBoardChromeMeta();
            }
          } else {
            this._boardSerialized = fingerprint;
          }
          return data;
        } catch (err) {
          if (reqSeq !== this._boardReqSeq) return null;
          this.state.boardLoading = false;
          const msg = (err && err.message) || "Couldn't load Work Board.";
          if (!silent) {
            this.state.boardError = msg;
            if (this.isHomeActive()) this.renderHomeBoard();
          } else if (this.isHomeActive()) {
            this.syncBoardChromeMeta();
          }
          return null;
        } finally {
          if (reqSeq === this._boardReqSeq) {
            this.state.boardLoading = false;
            if (this._boardInFlight === promise) this._boardInFlight = null;
            if (this.isHomeActive()) this.syncBoardChromeMeta();
          }
        }
      })();

      this._boardInFlight = promise;
      return promise;
    }

    jumpToThread(envId, threadId) {
      const target = buildRouterThreadTarget(envId, threadId, this.routerContext());
      if (!target) return false;
      this.closeHome();
      return this.navigateSpaPath(target.path);
    }

    async submitNeedAction(need, rawText) {
      if (!need || this.state.boardBusyNeedId) return;
      const action = buildNeedAction(need, rawText);
      if (!action) {
        this.setBoardToast("error", "Enter a reply before sending.");
        return;
      }
      this.state.boardBusyNeedId = need.id;
      this.setBoardToast(null, null);
      if (this.isHomeActive()) this.renderHomeBoard();
      try {
        const res = await client.runBoardAction(action);
        if (res && res.ok === false) {
          throw new Error(res.message || "Action failed.");
        }
        this.state.boardReplyDrafts.delete(need.id);
        const targetLabel = need.project_title || "thread";
        const verb = action.type === "signal_workflow" ? "Sent workflow signal to" : "Sent reply to";
        this.setBoardToast("ok", `${verb} ${targetLabel}.`);
        await this.refreshBoard({ background: true, force: true });
      } catch (err) {
        this.setBoardToast("error", (err && err.message) || "Couldn't send reply.");
      } finally {
        this.state.boardBusyNeedId = null;
        if (this.isHomeActive()) this.renderHomeBoard();
      }
    }

    clearPreviewGrantErrors(retryMounted = false) {
      const cleared = new Set();
      for (const [key, entry] of this._previewGrants.entries()) {
        if (entry && entry.status === "error") {
          this._previewGrants.delete(key);
          cleared.add(key);
        }
      }
      if (retryMounted && cleared.size > 0 && this.homeCanvas) {
        for (const wrap of this.homeCanvas.querySelectorAll(".mx-render-preview")) {
          const id = wrap.getAttribute("data-preview-id");
          if (!id || !cleared.has(id) || !wrap._mxPreview) continue;
          this.ensurePreviewGrant(wrap._mxPreview);
          this.hydratePreviewEmbeds(id);
        }
      }
    }

    retryPreviewGrant(preview) {
      if (!preview || !preview.attachment_id) return;
      const key = preview.attachment_id;
      this._previewGrants.delete(key);
      const grant = this.ensurePreviewGrant(preview);
      this.hydratePreviewEmbeds(key);
      if (this.state.lightbox && this.state.lightbox.preview && this.state.lightbox.preview.attachment_id === key) {
        this.state.lightbox.resolvedUrl = grant && grant.status === "ready" ? grant.url : "";
        this.state.lightbox.error = grant && grant.status === "error" ? grant.error : "";
        this.renderLightbox();
      }
    }

    ensurePreviewGrant(preview) {
      if (!preview || !preview.attachment_id) return null;
      const key = preview.attachment_id;
      const existing = this._previewGrants.get(key);
      const now = Date.now();
      if (existing) {
        if (existing.status === "loading") return existing;
        if (existing.status === "ready" && now < existing.expiresAt - 30_000) return existing;
        if (existing.status === "error" && now < Number(existing.failedAt || 0) + PREVIEW_ERROR_BACKOFF_MS) {
          return existing;
        }
      }

      const candidates = previewFileCandidates(preview);
      if (!candidates.length) {
        const bad = {
          status: "error",
          url: "",
          file: "",
          expiresAt: 0,
          failedAt: now,
          error: "Unsupported preview format.",
        };
        this._previewGrants.set(key, bad);
        return bad;
      }

      const entry = { status: "loading", url: "", file: candidates[0], expiresAt: 0, failedAt: 0, error: "" };
      this._previewGrants.set(key, entry);

      (async () => {
        let lastErr = "Preview unavailable.";
        for (const file of candidates) {
          try {
            const res = await client.getBoardPreviewGrant(file);
            const resolvedUrl = buildPreviewGrantUrl(API_BASE, res && res.url);
            if (!resolvedUrl) {
              lastErr = "Invalid preview grant URL.";
              continue;
            }
            const ttlMs = Math.max(30, Number((res && res.expires_in_secs) || 300)) * 1000;
            this._previewGrants.set(key, {
              status: "ready",
              url: resolvedUrl,
              file,
              expiresAt: Date.now() + ttlMs,
              failedAt: 0,
              error: "",
            });
            if (this.state.lightbox && this.state.lightbox.preview && this.state.lightbox.preview.attachment_id === key) {
              this.state.lightbox.resolvedUrl = resolvedUrl;
              this.state.lightbox.error = "";
              this.renderLightbox();
            }
            if (this.isHomeActive()) this.hydratePreviewEmbeds(key);
            return;
          } catch (err) {
            lastErr = (err && err.message) || lastErr;
            if (err && err.status && err.status !== 404) break;
          }
        }
        this._previewGrants.set(key, {
          status: "error",
          url: "",
          file: candidates[0],
          expiresAt: 0,
          failedAt: Date.now(),
          error: lastErr,
        });
        if (this.state.lightbox && this.state.lightbox.preview && this.state.lightbox.preview.attachment_id === key) {
          this.state.lightbox.resolvedUrl = "";
          this.state.lightbox.error = lastErr;
          this.renderLightbox();
        }
        if (this.isHomeActive()) this.hydratePreviewEmbeds(key);
      })();

      return entry;
    }

    openLightbox(preview, meta = {}) {
      if (!preview) return;
      this.root.setAttribute("data-theme", detectTheme());
      const grant = this.ensurePreviewGrant(preview);
      this.state.lightbox = {
        preview,
        title: preview.title || (preview.kind === "html_render" ? "HTML Render" : "Image preview"),
        resolvedUrl: grant && grant.status === "ready" ? grant.url : "",
        error: grant && grant.status === "error" ? grant.error : "",
        contextLabel: meta.contextLabel || "",
        need: meta.need || null,
      };
      this.renderLightbox();
    }

    closeLightbox() {
      if (!this.state.lightbox) return;
      this.state.lightbox = null;
      this.renderLightbox();
    }

    renderLightbox() {
      if (!this.lightboxSlot) return;
      this.lightboxSlot.textContent = "";
      const lb = this.state.lightbox;
      if (!lb) return;

      const isHtml = String(lb.preview && lb.preview.kind) === "html_render";
      let contentNode;
      if (lb.resolvedUrl) {
        contentNode = isHtml
          ? el("iframe", {
              class: "mx-lightbox-frame",
              sandbox: "allow-scripts allow-forms",
              referrerpolicy: "no-referrer",
              title: lb.title,
              src: lb.resolvedUrl,
            })
          : el("img", {
              class: "mx-lightbox-img",
              src: lb.resolvedUrl,
              alt: lb.title,
              referrerpolicy: "no-referrer",
            });
      } else if (lb.error) {
        contentNode = emptyBox(
          el("div", { style: { marginBottom: "8px" } }, lb.error),
          btn("Retry", { variant: "sm", onClick: () => this.retryPreviewGrant(lb.preview) }),
        );
      } else {
        contentNode = emptyBox("Loading sandboxed preview…");
      }

      let footer = null;
      if (lb.contextLabel || (lb.need && lb.need.can_reply_via_cli && lb.need.choices && lb.need.choices.length)) {
        const primaryChoice =
          lb.need && lb.need.can_reply_via_cli && Array.isArray(lb.need.choices) && lb.need.choices[0]
            ? lb.need.choices[0]
            : null;
        footer = el(
          "div", { class: "mx-lightbox-foot" },
          el("span", { class: "mx-meta-quiet" }, lb.contextLabel || ""),
          primaryChoice
            ? btn(primaryChoice, {
                variant: "primary",
                disabled: Boolean(this.state.boardBusyNeedId),
                onClick: () => {
                  const need = lb.need;
                  this.closeLightbox();
                  this.submitNeedAction(need, primaryChoice);
                },
              })
            : null,
        );
      }

      const sheet = el(
        "div",
        { class: "mx-lightbox-sheet", role: "dialog", "aria-modal": "true", "aria-label": lb.title, onClick: (e) => e.stopPropagation() },
        el(
          "div", { class: "mx-lightbox-head" },
          el(
            "div", { class: "mx-lightbox-title-wrap" },
            el("span", { class: "mx-lightbox-title" }, lb.title),
            isHtml ? el("span", { class: "mx-lightbox-sandbox-tag" }, "sandboxed") : null,
          ),
          btn("Close", { variant: "sm", onClick: () => this.closeLightbox() }),
        ),
        el("div", { class: "mx-lightbox-body" }, contentNode),
        footer,
      );

      this.lightboxSlot.appendChild(
        el("div", { class: "mx-lightbox", onClick: () => this.closeLightbox() }, sheet),
      );
    }

    buildPreviewBodyNode(preview, grant, { contextLabel = "", need = null } = {}) {
      const isHtml = String(preview.kind || "") === "html_render";
      const title = preview.title || (isHtml ? "HTML preview" : "Image preview");
      if (grant && grant.status === "ready" && grant.url) {
        if (isHtml) {
          const h = Math.min(Math.max(Number(preview.height || 180), 140), 250);
          return el("iframe", {
            class: "mx-preview-frame",
            sandbox: "allow-scripts allow-forms",
            referrerpolicy: "no-referrer",
            loading: "lazy",
            title,
            src: grant.url,
            style: { height: `${h}px` },
          });
        }
        return el("img", {
          class: "mx-preview-img",
          src: grant.url,
          alt: title,
          loading: "lazy",
          referrerpolicy: "no-referrer",
          onClick: () => this.openLightbox(preview, { contextLabel, need }),
        });
      }
      if (grant && grant.status === "error") {
        return el(
          "div",
          { class: "mx-preview-placeholder" },
          el("span", null, grant.error || "Preview unavailable."),
          btn("Retry", {
            variant: "sm",
            "data-preview-retry": preview.attachment_id,
            onClick: (e) => {
              e.stopPropagation();
              this.retryPreviewGrant(preview);
            },
          }),
        );
      }
      return el("div", { class: "mx-preview-placeholder" }, "Loading preview…");
    }

    hydratePreviewEmbeds(attachmentId) {
      if (!this.homeCanvas || !attachmentId) return;
      const grant = this._previewGrants.get(attachmentId);
      const nextState = grant ? `${grant.status}:${grant.url || grant.error || ""}` : "none";
      for (const wrap of this.homeCanvas.querySelectorAll(".mx-render-preview")) {
        if (wrap.getAttribute("data-preview-id") !== attachmentId) continue;
        if (wrap._mxPreviewState === nextState) continue;
        const bodyWrap = wrap.querySelector(".mx-render-body");
        if (!bodyWrap || !wrap._mxPreview) continue;
        wrap._mxPreviewState = nextState;
        bodyWrap.textContent = "";
        bodyWrap.appendChild(this.buildPreviewBodyNode(wrap._mxPreview, grant, wrap._mxPreviewMeta || {}));
      }
    }

    renderPreviewEmbed(preview, { contextLabel = "", need = null } = {}) {
      const grant = this.ensurePreviewGrant(preview);
      const isHtml = String(preview.kind || "") === "html_render";
      const title = preview.title || (isHtml ? "HTML preview" : "Image preview");
      const label = isHtml ? `HTML Render · ${title}` : `Image · ${title}`;
      const meta = { contextLabel, need };
      const bodyWrap = el("div", { class: "mx-render-body" }, this.buildPreviewBodyNode(preview, grant, meta));

      const wrap = el(
        "div", { class: "mx-render-preview", "data-preview-id": preview.attachment_id },
        el(
          "div", { class: "mx-render-bar" },
          el("span", { class: "mx-render-bar-left" }, previewFrameIconSvg(), el("span", null, label)),
          el(
            "button",
            {
              type: "button",
              class: "mx-render-expand",
              onClick: () => this.openLightbox(preview, meta),
            },
            "Expand ⤢",
          ),
        ),
        bodyWrap,
      );
      wrap._mxPreview = preview;
      wrap._mxPreviewMeta = meta;
      wrap._mxPreviewState = grant ? `${grant.status}:${grant.url || grant.error || ""}` : "none";
      return wrap;
    }

    findActiveNeedChoiceButton(digit) {
      if (!this.homeCanvas) return null;
      const activeEl = this.homeShadow && this.homeShadow.activeElement;
      const focusedCard =
        activeEl && typeof activeEl.closest === "function"
          ? activeEl.closest(".mx-need-card")
          : null;
      const card = focusedCard || this.homeCanvas.querySelector(".mx-need-card");
      if (!card) return null;
      return card.querySelector(`button[data-choice-idx="${digit}"]`);
    }

    renderNeedCard(need, fallbackEnvId) {
      const envId = need.environment_id || fallbackEnvId || "";
      const threadPath = buildThreadPath(envId, need.thread_id);
      const relTime = formatRelativeTime(need.updated_at);
      const kindLbl = blockerKindLabel(need.kind);
      const busy = this.state.boardBusyNeedId === need.id;
      const anyBusy = Boolean(this.state.boardBusyNeedId);
      const choices = Array.isArray(need.choices) ? need.choices : [];
      const previews = Array.isArray(need.previews) ? need.previews : [];

      const metaParts = [el("strong", null, need.project_title || "Workspace")];
      if (kindLbl) metaParts.push(` · ${kindLbl}`);
      if (relTime) metaParts.push(` · ${relTime}`);

      const cardChildren = [
        el(
          "div", { class: "mx-need-meta" },
          el("span", { class: "mx-need-meta-left" }, ...metaParts),
          need.machine_name ? el("span", { class: "mx-meta-host" }, need.machine_name) : null,
        ),
        el("div", { class: "mx-need-title" }, need.headline || "Waiting on your input"),
      ];

      if (need.context_snippet && need.context_snippet !== need.headline) {
        cardChildren.push(el("div", { class: "mx-need-note" }, need.context_snippet));
      }

      if (previews.length > 0) {
        const ctxLabel = [need.project_title, need.headline].filter(Boolean).join(" · ");
        for (const p of previews.slice(0, 2)) {
          cardChildren.push(this.renderPreviewEmbed(p, { contextLabel: ctxLabel, need }));
        }
      }

      if (need.can_reply_via_cli) {
        if (choices.length > 0) {
          cardChildren.push(
            el(
              "div", { class: "mx-need-actions" },
              choices.map((choice, idx) =>
                btn(
                  [el("span", { class: "mx-kbd", "aria-hidden": "true" }, String(idx + 1)), el("span", null, choice)],
                  {
                    variant: idx === 0 ? "primary" : "",
                    "data-choice-idx": String(idx + 1),
                    disabled: anyBusy,
                    onClick: () => this.submitNeedAction(need, choice),
                  },
                ),
              ),
              threadPath
                ? btn("Open thread ↗", { variant: "ghost", onClick: () => this.jumpToThread(envId, need.thread_id) })
                : null,
            ),
          );
        }

        const draft = this.state.boardReplyDrafts.get(need.id) || "";
        const sendCurrentDraft = () => {
          const val = (this.state.boardReplyDrafts.get(need.id) || "").trim();
          if (val) this.submitNeedAction(need, val);
        };
        const inputEl = el("input", {
          type: "text",
          class: "mx-input mx-board-reply-input",
          "aria-label": `Reply to ${need.project_title || "thread"}`,
          placeholder: need.kind === "workflow_wait" ? "Send signal response…" : "Reply inline…",
          disabled: anyBusy,
          onInput: (e) => {
            this.state.boardReplyDrafts.set(need.id, e.target.value);
          },
          onKeydown: (e) => {
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              sendCurrentDraft();
            }
          },
        });
        inputEl.value = draft;

        cardChildren.push(
          el(
            "div", { class: "mx-inline-reply" },
            inputEl,
            btn(busy ? "Sending…" : "Send", {
              variant: choices.length === 0 ? "primary" : "",
              disabled: anyBusy,
              onClick: sendCurrentDraft,
            }),
            choices.length === 0 && threadPath
              ? btn("Open thread ↗", { variant: "ghost", onClick: () => this.jumpToThread(envId, need.thread_id) })
              : null,
          ),
        );
      } else {
        const nativeHint =
          need.kind === "secret_request"
            ? "Secret values stay local — enter directly in T3 Code."
            : need.kind === "approval_request"
              ? "Native approval requires confirmation in T3 Code."
              : "Complete this request directly in T3 Code.";
        cardChildren.push(
          el(
            "div", { class: "mx-need-actions" },
            threadPath
              ? btn("Open in T3 Code ↗", {
                  variant: "primary",
                  onClick: () => this.jumpToThread(envId, need.thread_id),
                })
              : null,
            el("span", { class: "mx-meta-quiet" }, nativeHint),
          ),
        );
      }

      return el("article", { class: "mx-need-card", "data-need-id": need.id }, ...cardChildren);
    }

    renderNeedsDeck(model) {
      const needs = model.waitingOnYou;
      const total = needs.length;
      const section = el("section", { class: "mx-b-section", "aria-label": "Needs you" });

      if (total === 0) {
        section.append(
          el(
            "div", { class: "mx-sec-head" },
            el("span", { class: "mx-sec-label" }, el("span", { class: "mx-b-led live" }), el("span", null, "Needs you")),
          ),
          el(
            "div", { class: "mx-calm-banner", "data-calm": "true" },
            el("div", { class: "mx-calm-left" }, el("span", { class: "mx-b-led live" }), el("span", null, "All clear — nothing waiting on you.")),
          ),
        );
        return section;
      }

      const idx = Math.max(0, Math.min(this.state.boardDeckIndex, total - 1));
      this.state.boardDeckIndex = idx;
      const spread = Boolean(this.state.boardDeckSpread) || total === 1;
      const heading = total === 1 ? "Needs you · 1" : spread ? `Needs you · ${total}` : `Needs you · ${idx + 1} of ${total}`;

      const headRight = [];
      if (total > 1) {
        if (!spread) {
          headRight.push(
            el("button", {
              type: "button", class: "mx-sec-action", "aria-label": "Previous item", disabled: idx === 0,
              onClick: () => { this.state.boardDeckIndex = Math.max(0, idx - 1); this.renderHomeBoard(); },
            }, "‹"),
            el("button", {
              type: "button", class: "mx-sec-action", "aria-label": "Next item", disabled: idx >= total - 1,
              onClick: () => { this.state.boardDeckIndex = Math.min(total - 1, idx + 1); this.renderHomeBoard(); },
            }, "›"),
          );
        }
        headRight.push(
          el("button", {
            type: "button", class: "mx-sec-action",
            onClick: () => { this.state.boardDeckSpread = !this.state.boardDeckSpread; this.renderHomeBoard(); },
          }, this.state.boardDeckSpread ? "Stack" : `Show all ${total}`),
        );
      }

      const visibleNeeds = spread ? needs : [needs[idx]];
      const deckClass = [
        "mx-deck-wrap",
        total === 1 ? "one" : total === 2 ? "two" : "",
        spread ? "spread" : "",
      ].filter(Boolean).join(" ");

      section.append(
        el(
          "div", { class: "mx-sec-head" },
          el("span", { class: "mx-sec-label" }, el("span", { class: "mx-b-led warn" }), el("span", null, heading)),
          headRight.length ? el("div", { class: "mx-sec-right" }, ...headRight) : null,
        ),
        el(
          "div", { class: deckClass },
          el("div", { class: "mx-needs-stack" }, visibleNeeds.map((n) => this.renderNeedCard(n, model.environmentId))),
          el("div", { class: "mx-deck-peek-1", "aria-hidden": "true" }),
          el("div", { class: "mx-deck-peek-2", "aria-hidden": "true" }),
        ),
      );
      return section;
    }

    buildWorkstreamDetailNode(item) {
      const threadPath = buildThreadPath(item.environmentId, item.threadId);
      const metaTokens = [];
      if (item.id) metaTokens.push(item.id);
      if (item.projectTitle) metaTokens.push(item.projectTitle);
      if (item.branch) metaTokens.push(item.branch);
      if (item.pr && item.pr.number) {
        const ciTxt = checksStateLabel(item.pr.checks_state);
        metaTokens.push(ciTxt ? `PR #${item.pr.number} (${ciTxt})` : `PR #${item.pr.number}`);
      }
      if (item.verification) metaTokens.push(item.verification);
      if (item.reviewStatus) metaTokens.push(item.reviewStatus);

      const detailParts = [];
      if (metaTokens.length) {
        detailParts.push(el("div", { class: "mx-ws-detail-meta" }, metaTokens.join(" · ")));
      }
      if (item.snippet) {
        detailParts.push(el("div", { class: "mx-ws-detail-snippet" }, item.snippet));
      }
      if (item.previews && item.previews.length > 0) {
        detailParts.push(this.renderPreviewEmbed(item.previews[0], { contextLabel: `${item.projectTitle} · ${item.title}` }));
      }
      const actionBtns = [];
      if (threadPath) {
        actionBtns.push(
          btn("Open thread ↗", { variant: "sm", onClick: () => this.jumpToThread(item.environmentId, item.threadId) }),
        );
      }
      if (item.pr && item.pr.url) {
        actionBtns.push(
          btn(item.pr.number ? `View PR #${item.pr.number} ↗` : "View PR ↗", {
            variant: "sm ghost",
            onClick: () => window.open(item.pr.url, "_blank", "noopener,noreferrer"),
          }),
        );
      }
      if (actionBtns.length) {
        detailParts.push(el("div", { class: "mx-ws-detail-actions" }, ...actionBtns));
      }
      return el("div", { class: "mx-ws-detail" }, ...detailParts);
    }

    renderWorkPhaseSection({ label, ledClass, items, rightNote = "", showProjectPrefix = false, phaseKind = "working" }) {
      if (!items.length) return null;
      const rows = items.map((item) => {
        const expanded = this.state.boardExpandedRows.has(item.key);
        const rowLed = item.isFailed
          ? "err"
          : item.isBlocked
            ? "warn"
            : phaseKind === "merged"
              ? "merged"
              : phaseKind === "review"
                ? "warn"
                : "pulse";
        const rowCls = [
          "mx-ws-row",
          item.isFailed ? "failed" : "",
          phaseKind === "merged" ? "merged" : "",
        ].filter(Boolean).join(" ");

        const rightItems = [];
        if (item.previews && item.previews.length > 0) {
          const firstPreview = item.previews[0];
          rightItems.push(
            el("button", {
              type: "button",
              class: "mx-meta-preview",
              onClick: (e) => {
                e.stopPropagation();
                this.openLightbox(firstPreview, { contextLabel: `${item.projectTitle} · ${item.title}` });
              },
            }, "Preview ⤢"),
          );
        }

        const rollup = formatSubagentRollup(item.subagentCounts);
        if (rollup && phaseKind === "working") {
          rightItems.push(el("span", { class: "mx-meta-mono" }, rollup));
        }

        if (phaseKind === "review") {
          if (item.pr && item.pr.number) {
            rightItems.push(el("span", { class: "mx-meta-mono" }, `#${item.pr.number}`));
          }
          const ciLabel = item.pr ? checksStateLabel(item.pr.checks_state) : "";
          if (ciLabel) {
            const ciCls =
              item.pr.checks_state === "passing"
                ? "mx-meta-ok"
                : item.pr.checks_state === "failing"
                  ? "mx-meta-err"
                  : "mx-meta-warn";
            rightItems.push(el("span", { class: ciCls }, ciLabel));
          }
        } else if (phaseKind === "merged") {
          if (item.pr && item.pr.number) {
            rightItems.push(el("span", { class: "mx-meta-mono" }, `#${item.pr.number}`));
          }
          rightItems.push(el("span", { class: "mx-meta-quiet" }, "Awaiting deploy"));
        } else {
          if (item.isFailed) {
            rightItems.push(el("span", { class: "mx-meta-err" }, "Failed"));
          } else if (item.isBlocked) {
            rightItems.push(el("span", { class: "mx-meta-warn" }, "Blocked"));
          } else if (item.pr && item.pr.number) {
            rightItems.push(el("span", { class: "mx-meta-mono" }, `#${item.pr.number}`));
          } else {
            const age = formatRelativeTime(item.updatedAt);
            if (age) rightItems.push(el("span", { class: "mx-meta-quiet" }, age));
          }
        }

        const rowWrap = el("div", { class: expanded ? "mx-ws-row-wrap open" : "mx-ws-row-wrap", "data-ws-key": item.key });
        const rowBtn = el(
          "button",
          {
            type: "button",
            class: rowCls,
            "aria-expanded": expanded ? "true" : "false",
            onClick: () => {
              const willExpand = !this.state.boardExpandedRows.has(item.key);
              if (willExpand) this.state.boardExpandedRows.add(item.key);
              else this.state.boardExpandedRows.delete(item.key);
              rowWrap.classList.toggle("open", willExpand);
              rowBtn.setAttribute("aria-expanded", willExpand ? "true" : "false");
              const existingDetail = rowWrap.querySelector(".mx-ws-detail");
              if (willExpand && !existingDetail) {
                rowWrap.appendChild(this.buildWorkstreamDetailNode(item));
              } else if (!willExpand && existingDetail) {
                existingDetail.remove();
              }
            },
          },
          el("span", { class: `mx-b-led ${rowLed}` }),
          el(
            "span", { class: "mx-ws-main" },
            showProjectPrefix && item.projectTitle ? el("span", { class: "mx-ws-proj" }, `${item.projectTitle} ·`) : null,
            el("span", { class: "mx-ws-title" }, item.title),
          ),
          el("span", { class: "mx-ws-right" }, ...rightItems),
        );
        rowWrap.appendChild(rowBtn);
        if (expanded) rowWrap.appendChild(this.buildWorkstreamDetailNode(item));
        return rowWrap;
      });

      return el(
        "section", { class: "mx-b-section", "data-phase": phaseKind },
        el(
          "div", { class: "mx-sec-head" },
          el("span", { class: "mx-sec-label" }, el("span", { class: `mx-b-led ${ledClass}` }), el("span", null, `${label} · ${items.length}`)),
          rightNote ? el("span", { class: "mx-meta-quiet" }, rightNote) : null,
        ),
        el("div", { class: "mx-ws-sheet" }, ...rows),
      );
    }

    buildDoneListNode(doneItems) {
      return el(
        "div", { class: "mx-done-list" },
        doneItems.map((d) => {
          const age = formatRelativeTime(d.completedAt);
          const titleText = d.projectTitle ? `${d.projectTitle} · ${d.title}` : d.title;
          return el(
            "div", { class: "mx-done-row" },
            el("span", { class: "mx-done-ck", "aria-hidden": "true" }, "✓"),
            el("span", { class: "mx-done-title", title: titleText }, titleText),
            d.prUrl && d.prOrCommit
              ? el("a", { class: "mx-done-link", href: d.prUrl, target: "_blank", rel: "noopener noreferrer" }, d.prOrCommit)
              : d.prOrCommit
                ? el("span", { class: "mx-meta-mono" }, d.prOrCommit)
                : null,
            age ? el("span", { class: "mx-done-age" }, age) : null,
          );
        }),
      );
    }

    renderDoneSection(doneItems) {
      if (!doneItems.length) return null;
      const open = Boolean(this.state.boardDoneOpen);
      const arrowSpan = el("span", { "aria-hidden": "true" }, open ? "▾" : "▸");
      let listNode = open ? this.buildDoneListNode(doneItems) : null;
      const section = el("section", { class: "mx-quiet-sheet", "data-phase": "done" });
      const toggle = el(
        "button",
        {
          type: "button",
          class: "mx-quiet-toggle",
          "aria-expanded": open ? "true" : "false",
          onClick: () => {
            const nextOpen = !this.state.boardDoneOpen;
            this.state.boardDoneOpen = nextOpen;
            toggle.setAttribute("aria-expanded", nextOpen ? "true" : "false");
            arrowSpan.textContent = nextOpen ? "▾" : "▸";
            if (nextOpen) {
              if (!listNode) {
                listNode = this.buildDoneListNode(doneItems);
                section.appendChild(listNode);
              }
            } else if (listNode) {
              listNode.remove();
              listNode = null;
            }
          },
        },
        el("span", null, `Done (recent) · ${doneItems.length}`),
        arrowSpan,
      );

      section.appendChild(toggle);
      if (listNode) section.appendChild(listNode);
      return section;
    }

    renderHomeBoard() {
      if (!this.homeTopbar || !this.homeCanvas || !this.homeScroll) return;
      const prevScroll = this.homeScroll.scrollTop;
      const board = this.state.board;
      const err = this.state.boardError;
      this._boardHasRendered = true;
      if (board) this._boardSerialized = boardSemanticFingerprint(board);

      let model = groupBoardWork(board || {}, { projectFilter: this.state.boardFilter });
      if (
        this.state.boardFilter !== "all" &&
        !model.projectFilters.some((p) => p.id.toLowerCase() === this.state.boardFilter.toLowerCase())
      ) {
        this.state.boardFilter = "all";
        model = groupBoardWork(board || {}, { projectFilter: "all" });
      }

      const headSub = this.boardHeaderSubtitle();

      const makeFilterBar = () => {
        if (model.projectFilters.length <= 1) return null;
        const buttons = [
          el("button", {
            type: "button", class: "mx-filter-btn", "aria-pressed": this.state.boardFilter === "all" ? "true" : "false",
            onClick: () => { this.state.boardFilter = "all"; this.state.boardDeckIndex = 0; this.renderHomeBoard(); },
          }, "All"),
        ];
        for (const proj of model.projectFilters) {
          const active = this.state.boardFilter.toLowerCase() === proj.id.toLowerCase();
          buttons.push(
            el("button", {
              type: "button", class: "mx-filter-btn", "aria-pressed": active ? "true" : "false",
              onClick: () => { this.state.boardFilter = proj.id; this.state.boardDeckIndex = 0; this.renderHomeBoard(); },
            }, proj.title),
          );
        }
        return el("div", { class: "mx-filter-bar", role: "group", "aria-label": "Filter by project" }, ...buttons);
      };

      const compactHeader = Boolean(this._homeCompactHeader);
      const filterBar = makeFilterBar();

      this._boardRefreshBtn = btn(this.state.boardLoading ? "Refreshing…" : "Refresh", {
        variant: "sm",
        "data-board-refresh": "true",
        disabled: this.state.boardLoading,
        onClick: () => {
          this.clearPreviewGrantErrors(true);
          this.refreshBoard({ background: true, force: true });
        },
      });

      this.homeTopbar.textContent = "";
      this.homeTopbar.append(
        el(
          "div", { class: "mx-board-title-wrap" },
          el("span", { class: "mx-board-dash", "aria-hidden": "true" }),
          el("span", { class: "mx-board-title" }, "Home"),
          !compactHeader
            ? el("span", { class: headSub ? "mx-board-sub" : "mx-board-sub mx-hidden", "data-board-sub": "true" }, headSub)
            : null,
        ),
        el(
          "div", { class: "mx-board-controls" },
          !compactHeader ? filterBar : null,
          this._boardRefreshBtn,
          btn("+ New chat", {
            variant: "sm primary",
            "data-action": "new-chat",
            title: "Start a new chat in T3 Code",
            onClick: () => this.startNewChat(),
          }),
        ),
      );

      this.homeCanvas.textContent = "";

      if (compactHeader && (filterBar || headSub)) {
        this.homeCanvas.appendChild(
          el(
            "div", { class: "mx-canvas-filter-row" },
            el("span", { class: headSub ? "mx-board-sub" : "mx-board-sub mx-hidden", "data-board-sub": "true" }, headSub),
            filterBar,
          ),
        );
      }

      if (!board && this.state.boardLoading) {
        this.homeCanvas.appendChild(emptyBox("Loading Work Board…"));
        this.homeScroll.scrollTop = prevScroll;
        return;
      }

      if (!board && err) {
        this.homeCanvas.appendChild(
          el(
            "div", { class: "mx-calm-banner" },
            el("div", { class: "mx-calm-left" }, el("span", { class: "mx-b-led err" }), el("span", null, err)),
            btn("Retry", {
              variant: "sm",
              onClick: () => {
                this.clearPreviewGrantErrors(true);
                this.refreshBoard({ background: false, force: true });
              },
            }),
          ),
        );
        this.homeScroll.scrollTop = prevScroll;
        return;
      }

      if (err) {
        this.homeCanvas.appendChild(
          el(
            "div", { class: "mx-readonly-note" },
            el("span", null, `Showing last snapshot — ${err}`),
            btn("Retry", {
              variant: "sm",
              onClick: () => {
                this.clearPreviewGrantErrors(true);
                this.refreshBoard({ background: true, force: true });
              },
            }),
          ),
        );
      }

      this.homeCanvas.appendChild(this.renderNeedsDeck(model));

      const showProjectPrefix = this.state.boardFilter === "all" && model.projectFilters.length > 1;
      const sections = [
        this.renderWorkPhaseSection({
          label: "Working",
          ledClass: "pulse",
          items: model.groups.working,
          rightNote: "Click any row for details",
          showProjectPrefix,
          phaseKind: "working",
        }),
        this.renderWorkPhaseSection({
          label: "Ready for review",
          ledClass: "warn",
          items: model.groups.readyForReview,
          showProjectPrefix,
          phaseKind: "review",
        }),
        this.renderWorkPhaseSection({
          label: "Merged — awaiting deploy",
          ledClass: "merged",
          items: model.groups.mergedAwaitingDeploy,
          rightNote: "Merged ≠ Done",
          showProjectPrefix,
          phaseKind: "merged",
        }),
        this.renderDoneSection(model.groups.done),
      ].filter(Boolean);

      if (sections.length > 0) {
        for (const s of sections) this.homeCanvas.appendChild(s);
      } else if (model.waitingOnYou.length === 0) {
        this.homeCanvas.appendChild(emptyBox("No active threads or workstreams reported on this machine yet."));
      }

      this.homeScroll.scrollTop = prevScroll;
    }

    matchesSearch(...fields) {
      return matchesSearch(this.state.search, ...fields);
    }

    appendFilteredList(list, filterFn, emptyText, noMatchText, renderRow) {
      const filtered = list.filter(filterFn);
      if (!filtered.length) {
        this.body.appendChild(emptyBox(list.length ? noMatchText : emptyText));
        return;
      }
      this.body.appendChild(el("div", { class: "mx-list" }, filtered.map(renderRow)));
    }

    findSkillSummary(scope, name) {
      const list = (this.state.items.skills && this.state.items.skills.skills) || [];
      return list.find((s) => (s.scope || "private") === scope && s.name === name) || null;
    }

    isViewingSkill(scope, name) {
      const v = this.state.view;
      return v.kind === "detail" && v.resource === "skill" && v.scope === scope && v.name === name;
    }

    enqueueSkillMutation(key, fn) {
      return this.cache.enqueueSkillMutation(key, fn);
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
      return this.state.open && ((this.state.view.kind === "list" && this.state.tab === "skills") || this.isViewingSkill(scope, name));
    }

    finishSkillMutation(succeeded) {
      if (this.cache.finishSkillMutation(succeeded)) {
        this.loadTab("skills", { background: true, force: true });
        this.refreshStatus();
      }
    }

    runSkillMutation({ scope, name, busySet, busyKey, apply, apiPath, payload, okMsg, errMsg, rollback }) {
      const key = `${scope}:${name}`;
      busySet.add(busyKey);
      apply();
      this.commitTabPatch("skills");
      this.cache.beginSkillMutation();
      this.setBanner(null, null);
      this.renderBody();

      return this.enqueueSkillMutation(key, async () => {
        let ok = false;
        try {
          await api(apiPath, { method: "POST", body: JSON.stringify(payload) });
          ok = true;
          this.setBanner("ok", okMsg);
        } catch (err) {
          rollback();
          this.commitTabPatch("skills");
          this.setBanner("error", (err && err.message) || errMsg);
        } finally {
          busySet.delete(busyKey);
          if (this.shouldRenderSkillView(scope, name)) this.renderBody();
          this.finishSkillMutation(ok);
        }
      });
    }

    patchSkillAgentsOff(scope, name, nextOff, fallbackTarget = null) {
      const target = this.findSkillSummary(scope, name) || fallbackTarget;
      if (target) {
        if (!target.placement) target.placement = { agents_off: [], only_projects: null };
        target.placement.agents_off = [...nextOff];
      }
      if (this.isViewingSkill(scope, name)) this.state.view.agentsOff = [...nextOff];
    }

    async toggleSkillMaster(skill, turnOn) {
      const scope = skill.scope || "private";
      const key = `${scope}:${skill.name}`;
      if (this.isSkillMasterBusy(key) || this.hasAnyAgentBusyForSkill(key)) return;
      const target = this.findSkillSummary(scope, skill.name) || skill;
      const prevOff = target.placement && Array.isArray(target.placement.agents_off) ? [...target.placement.agents_off] : [];
      const nextOff = turnOn ? [] : this.getAgents().map((a) => a.id);

      return this.runSkillMutation({
        scope, name: skill.name, busySet: this.state.busySkills, busyKey: key,
        apply: () => this.patchSkillAgentsOff(scope, skill.name, nextOff, target),
        apiPath: `/skills/${encodeURIComponent(scope)}/${encodeURIComponent(skill.name)}/agents`,
        payload: { on: Boolean(turnOn) },
        okMsg: turnOn ? `Enabled "${skill.name}" for all agents · Syncing.` : `Disabled "${skill.name}" for all agents · Syncing.`,
        errMsg: "Couldn't update skill.",
        rollback: () => this.patchSkillAgentsOff(scope, skill.name, prevOff, target),
      });
    }

    renderSkillsList() {
      if (!this.ensureTabLoaded("skills")) return;
      const list = (this.state.items.skills && this.state.items.skills.skills) || [];
      const agents = this.getAgents();
      this.appendFilteredList(
        list,
        (s) => this.matchesSearch(s.name, s.scope, skillScopeLabel(s), s.description),
        "No skills yet.",
        "No matching skills.",
        (s) => {
          const scope = s.scope || "private";
          const { agentsOff, isAllOff, isPartialOff } = summarizeSkillAgents(s, agents);
          const key = `${scope}:${s.name}`;
          const chips = [chip(skillScopeLabel(s))];
          if (isAllOff) chips.push(chip("Off", "muted"));
          else if (isPartialOff) chips.push(chip(agentsOff.length === 1 ? "Off for 1 agent" : `Off for ${agentsOff.length} agents`, "warn"));

          return el(
            "div", { class: isAllOff ? "mx-card mx-skill-row is-off" : "mx-card mx-skill-row" },
            el(
              "button", { type: "button", class: "mx-skill-main", onClick: () => this.openSkill(scope, s.name) },
              el("div", { class: "mx-card-top" }, el("span", { class: "mx-card-name" }, s.name), metaRow(chips)),
              s.description ? el("div", { class: "mx-card-desc" }, s.description) : null,
            ),
            el(
              "div", { class: "mx-skill-toggle-wrap" },
              switchEl({
                checked: !isAllOff,
                label: isAllOff ? `Enable skill ${s.name} for all agents` : `Disable skill ${s.name} for all agents`,
                title: isAllOff ? "Enable for all agents" : "Disable for all agents",
                disabled: this.isSkillMasterBusy(key) || this.hasAnyAgentBusyForSkill(key),
                onClick: (e) => { e.stopPropagation(); this.toggleSkillMaster(s, isAllOff); },
              }),
            ),
          );
        },
      );
    }

    renderInstructionsList() {
      if (!this.ensureTabLoaded("instructions")) return;
      const list = (this.state.items.instructions && this.state.items.instructions.instructions) || [];
      this.appendFilteredList(
        list,
        (i) => this.matchesSearch(i.scope, i.file, i.path),
        "No instruction files found.",
        "No matching instructions.",
        (item) =>
          el(
            "button",
            { type: "button", class: "mx-card", onClick: () => this.openInstruction(item.scope || "global", item.file || "AGENTS.md") },
            el("div", { class: "mx-card-top" }, el("span", { class: "mx-card-name" }, item.file || "AGENTS.md"), chip(item.scope || "global")),
            item.bytes !== undefined ? el("div", { class: "mx-card-desc" }, `${item.bytes} bytes`) : null,
          ),
      );
    }

    renderMemoryList() {
      if (!this.ensureTabLoaded("memory")) return;
      const list = (this.state.items.memory && this.state.items.memory.memory) || [];
      const activeKind = this.state.memoryKind || "all";

      this.body.appendChild(
        el(
          "div", { class: "mx-filter-pills", role: "group", "aria-label": "Filter memory by kind" },
          MEMORY_KINDS.map((k) =>
            el(
              "button",
              {
                type: "button", class: "mx-filter-pill", "data-memory-kind": k.id,
                "aria-pressed": activeKind === k.id ? "true" : "false",
                onClick: () => { this.state.memoryKind = k.id; this.renderBody(); },
              },
              k.label,
            ),
          ),
        ),
      );

      this.appendFilteredList(
        list,
        (m) => (activeKind === "all" || String(m.kind || "").toLowerCase() === activeKind) &&
          this.matchesSearch(m.name, m.description, m.kind, m.host, m.file),
        "No memory notes yet.",
        "No matching notes.",
        (m) =>
          el(
            "button", { type: "button", class: "mx-card", onClick: () => this.openMemory(m.file || m.name) },
            el(
              "div", { class: "mx-card-top" },
              el("span", { class: "mx-card-name" }, m.name),
              metaRow(m.kind ? chip(m.kind) : null, m.host && m.host !== "all" ? chip(m.host) : null),
            ),
            m.description ? el("div", { class: "mx-card-desc" }, m.description) : null,
          ),
      );
    }

    renderHooksList() {
      if (!this.ensureTabLoaded("hooks")) return;
      const data = this.state.items.hooks;
      const list = (data && data.hooks) || [];
      const hubUrl = safeHttpUrl((data && data.hub_url) || (this.state.status.hub_url ? `${this.state.status.hub_url}/hooks` : ""));
      this.body.appendChild(this.readonlyHubNote("Hooks require passkey approval in the hub to edit.", "/hooks", hubUrl));
      this.appendFilteredList(
        list,
        (h) => this.matchesSearch(h.name, h.event, h.description, h.scope),
        "No hooks configured.",
        "No matching hooks.",
        (h) =>
          el(
            "button", { type: "button", class: "mx-card", onClick: () => this.openHook(h.scope || "global", h.name, hubUrl) },
            el("div", { class: "mx-card-top" }, el("span", { class: "mx-card-name" }, h.name), chip(h.event || "hook")),
            h.description ? el("div", { class: "mx-card-desc" }, h.description) : null,
            metaRow(chip(h.scope || "global"), h.matcher ? chip(`matcher: ${h.matcher}`) : null),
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
        const res = await client.requestMcpSecretLink(payload);
        const connectUrl = safeHttpUrl(res && res.connect_url);
        const relPath = extractHubPath(connectUrl, (this.state.status && this.state.status.hub_url) || "");
        if (relPath) await this.openHub(relPath, { preferBrowserIfCold: true });
        else if (connectUrl) window.open(connectUrl, "_blank", "noopener,noreferrer");
        this.setBanner(
          "ok",
          keyName ? `Opened 30-minute secret link for "${keyName}".` : `Opened 30-minute sign-in link for "${oauthServer}".`,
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
      const hubUrl = safeHttpUrl((data && data.hub_url) || (this.state.status.hub_url ? `${this.state.status.hub_url}/mcp` : ""));
      this.body.appendChild(this.readonlyHubNote("MCP servers and secrets are managed with your passkey in the hub.", "/mcp", hubUrl));

      const combined = combineMcpServers(data);
      const keystoreSet = new Set(Array.isArray(data.keystore_key_names) ? data.keystore_key_names : []);
      this.appendFilteredList(
        combined,
        (s) => this.matchesSearch(s.name, s.kind, s.description),
        "No matching MCP servers.",
        "No matching MCP servers.",
        (s) => {
          const keyNames = Array.isArray(s.key_names) ? s.key_names : [];
          const isOauth = s.auth === "oauth2";
          const actionButtons = [];
          if (isOauth) {
            actionButtons.push(
              btn(this.state.secretLinkBusy === `oauth:${s.name}` ? "Opening…" : "Sign in ↗", {
                variant: "sm primary", disabled: Boolean(this.state.secretLinkBusy),
                onClick: () => this.openMcpSecretLink({ oauthServer: s.name }),
              }),
            );
          }
          for (const keyName of keyNames) {
            const hasKey = keystoreSet.has(keyName);
            actionButtons.push(
              btn(
                this.state.secretLinkBusy === `key:${keyName}` ? "Opening…"
                  : hasKey ? `Update secret (${keyName}) ↗` : `Set secret (${keyName}) ↗`,
                {
                  variant: hasKey ? "sm" : "sm primary", disabled: Boolean(this.state.secretLinkBusy),
                  onClick: () => this.openMcpSecretLink({ keyName }),
                },
              ),
            );
          }

          return el(
            "div", { class: "mx-card static" },
            el("div", { class: "mx-card-top" }, el("span", { class: "mx-card-name" }, s.name), metaRow(isOauth ? chip("oauth2", "ok") : null, chip(s.kind || "mcp"))),
            s.description ? el("div", { class: "mx-card-desc" }, s.description) : null,
            metaRow(
              s.command ? chip(s.command) : null,
              s.target && s.target.url ? chip(s.target.url) : null,
              s.target && s.target.command ? chip(s.target.command) : null,
              ...keyNames.map((k) => chip(keystoreSet.has(k) ? `secret: ${k}` : `missing secret: ${k}`, keystoreSet.has(k) ? "ok" : "warn")),
            ),
            actionButtons.length ? el("div", { class: "mx-review-actions" }, actionButtons) : null,
          );
        },
      );
    }

    renderSubagentsList() {
      if (!this.ensureTabLoaded("subagents")) return;
      const data = this.state.items.subagents;
      if (data && data.enabled === false) {
        this.body.appendChild(emptyBox("Subagents is turned off on this hub."));
        return;
      }
      this.appendFilteredList(
        (data && data.subagents) || [],
        (d) => this.matchesSearch(d.name, d.description, d.file, d.problem),
        "No subagents yet.",
        "No matching subagents.",
        (d) =>
          el(
            "button", { type: "button", class: "mx-card", onClick: () => this.openSubagent(d.name) },
            el("div", { class: "mx-card-top" }, el("span", { class: "mx-card-name" }, d.name), d.problem ? chip("needs fix", "warn") : chip("subagent")),
            d.description ? el("div", { class: "mx-card-desc" }, d.description) : null,
            Array.isArray(d.fields) && d.fields.length ? metaRow(d.fields.slice(0, 3).map((f) => chip(`${f.key}: ${f.value}`))) : null,
          ),
      );
    }

    renderArtifactsList() {
      if (!this.ensureTabLoaded("artifacts")) return;
      const data = this.state.items.artifacts;
      if (data && data.enabled === false) {
        this.body.appendChild(emptyBox("Artifacts is turned off on this hub."));
        return;
      }
      this.appendFilteredList(
        (data && data.artifacts) || [],
        (a) => this.matchesSearch(a.title, a.slug, a.visibility),
        "No artifacts published yet.",
        "No matching artifacts.",
        (a) => {
          const vis = String(a.visibility || "private").toLowerCase();
          const chips = [chip(vis, vis === "public" ? "ok" : "")];
          if (a.live) chips.push(chip(`live v${a.live}`, "ok"));
          if (a.preview && a.preview !== a.live) chips.push(chip(`preview v${a.preview}`, "warn"));
          if (a.shares > 0) chips.push(chip(a.shares === 1 ? "1 share" : `${a.shares} shares`));
          return el(
            "button", { type: "button", class: "mx-card", onClick: () => this.openArtifact(a.slug) },
            el("div", { class: "mx-card-top" }, el("span", { class: "mx-card-name" }, a.title || a.slug), metaRow(chips)),
            el("div", { class: "mx-card-desc mx-mono" }, a.slug),
          );
        },
      );
    }

    // Unified SWR detail opener across skills, instructions, memory, hooks, subagents, artifacts.
    async openDetail({ cacheKey, aliasKeyOf, path, buildView, matchView, updateInPlace, extraLoad, preserveBanner = false }) {
      if (!preserveBanner) this.setBanner(null, null);
      const reqSeq = ++this._detailReqSeq;
      const cached = this.cache.getDetail(cacheKey);

      const isStale = (startSeq, aliasKey) =>
        this.getDetailVersion(cacheKey) > startSeq || (aliasKey && this.getDetailVersion(aliasKey) > startSeq);
      const storeCache = (data, aliasKey) => this.cache.storeDetailRaw(cacheKey, data, aliasKey);

      if (cached) {
        this.state.detailLoading = false;
        this.state.view = buildView(cached);
        this.renderBody();
        if (extraLoad) extraLoad();
        const startSeq = this.cache.getDetailVersionSeq();
        api(path)
          .then((fresh) => {
            const aliasKey = aliasKeyOf ? aliasKeyOf(fresh) : null;
            if (isStale(startSeq, aliasKey)) return;
            const changed = safeSerialize(fresh) !== safeSerialize(cached);
            storeCache(fresh, aliasKey);
            const v = this.state.view;
            if (!matchView(v, fresh)) return;
            if (updateInPlace) {
              if (!v.editing && v.draft === v.content && (fresh.content || "") !== v.content) {
                v.content = fresh.content || "";
                v.draft = v.content;
                this.renderBody();
              }
            } else if (changed) {
              this.state.view = buildView(fresh);
              this.renderBody();
            }
          })
          .catch(() => {});
        return;
      }

      this.state.detailLoading = true;
      this.renderBody();
      const startSeq = this.cache.getDetailVersionSeq();
      try {
        const [data] = await Promise.all([api(path), extraLoad ? extraLoad().catch(() => null) : Promise.resolve()]);
        const aliasKey = aliasKeyOf ? aliasKeyOf(data) : null;
        if (!isStale(startSeq, aliasKey)) storeCache(data, aliasKey);
        if (reqSeq !== this._detailReqSeq) return;
        this.state.view = buildView(this.detailCache.get(cacheKey) || (aliasKey && this.detailCache.get(aliasKey)) || data);
      } catch (err) {
        if (reqSeq === this._detailReqSeq) this.setBanner("error", err.message);
      } finally {
        if (reqSeq === this._detailReqSeq) {
          this.state.detailLoading = false;
          this.renderBody();
        }
      }
    }

    buildSubagentDetailView(name, data) {
      return {
        kind: "detail", resource: "subagent", name: data.name || name, title: data.name || name,
        badge: "subagent", content: data.content || "", draft: data.content || "",
        editing: false, confirmDelete: false, readonly: false,
      };
    }

    openSubagent(name, preserveBanner = false) {
      return this.openDetail({
        cacheKey: `subagent:${name}`, path: `/subagents/${encodeURIComponent(name)}`, preserveBanner,
        buildView: (data) => this.buildSubagentDetailView(name, data),
        matchView: (v, f) => v.kind === "detail" && v.resource === "subagent" && v.name === (f.name || name),
        updateInPlace: true,
      });
    }

    buildArtifactDetailView(slug, data) {
      const art = data.artifact || {};
      return {
        kind: "detail", resource: "artifact", slug: art.slug || slug, title: art.title || slug,
        badge: String(art.visibility || "private").toLowerCase(), artifact: art,
        shares: Number(data.shares || 0), versions: Array.isArray(data.versions) ? data.versions : [],
        version: data.version || art.live || art.preview || art.latest || null,
        files: Array.isArray(data.files) ? data.files : [],
        comments: Array.isArray(data.comments) ? data.comments : [],
        unresolvedComments: Number(data.unresolved_comments || 0),
        links: data.links || {}, readonly: true,
      };
    }

    openArtifact(slug, preserveBanner = false) {
      return this.openDetail({
        cacheKey: `artifact:${slug}`, path: `/artifacts/${encodeURIComponent(slug)}`, preserveBanner,
        buildView: (data) => this.buildArtifactDetailView(slug, data),
        matchView: (v) => v.kind === "detail" && v.resource === "artifact" && v.slug === slug,
        updateInPlace: false,
      });
    }

    async promoteArtifactVersion(slug, version) {
      if (this.state.artifactBusy) return;
      this.state.artifactBusy = true;
      this.setBanner(null, null);
      this.renderBody();
      try {
        const res = await client.promoteArtifact(slug, version);
        const updatedArt = (res && res.artifact) || null;
        const mergeArt = (prev) => updatedArt ? { ...(prev || {}), ...updatedArt } : { ...(prev || {}), live: version };
        if (this.state.items.artifacts && Array.isArray(this.state.items.artifacts.artifacts)) {
          const item = this.state.items.artifacts.artifacts.find((a) => a.slug === slug);
          if (item) Object.assign(item, mergeArt(item));
        }
        this.commitTabPatch("artifacts");
        const cacheKey = `artifact:${slug}`;
        const cached = this.detailCache.get(cacheKey);
        if (cached) this.setDetailCache(cacheKey, { ...cached, artifact: mergeArt(cached.artifact) });
        else this.bumpDetailVersion(cacheKey);
        if (this.state.view.kind === "detail" && this.state.view.resource === "artifact" && this.state.view.slug === slug) {
          this.state.view.artifact = mergeArt(this.state.view.artifact);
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
      const placement = normalizeSkillPlacement(summary && summary.placement);
      const agentsOff = placement.agents_off;
      const onlyProjects = placement.only_projects;
      return {
        kind: "detail", resource: "skill", scope: resolvedScope, name: resolvedName, title: resolvedName,
        badge: skillScopeLabel({ scope: resolvedScope, placement }), agentsOff, onlyProjects,
        scopeMode: onlyProjects && onlyProjects.length > 0 ? "projects" : "all",
        selectedProjects: onlyProjects ? [...onlyProjects] : [], customProjectDraft: "",
        content: (data && data.content) || "", draft: (data && data.content) || "",
        editing: false, confirmDelete: false, readonly: resolvedScope === "public",
      };
    }

    openSkill(scope, name, preserveBanner = false) {
      return this.openDetail({
        cacheKey: `skill:${scope}:${name}`,
        path: `/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`,
        preserveBanner,
        extraLoad: () => (this.state.items.skills === null ? this.loadTab("skills", { background: true, silent: true }) : Promise.resolve()),
        buildView: (data) => this.buildSkillDetailView(scope, name, data),
        matchView: (v, f) => v.kind === "detail" && v.resource === "skill" && v.scope === (f.scope || scope) && v.name === (f.name || name),
        updateInPlace: true,
      });
    }

    buildInstructionDetailView(scope, file, data) {
      return {
        kind: "detail", resource: "instruction", scope: data.scope || scope, file: data.file || file,
        title: data.file || file, badge: data.scope || scope,
        content: data.content || "", draft: data.content || "", editing: false, confirmDelete: false, readonly: false,
      };
    }

    openInstruction(scope, file) {
      return this.openDetail({
        cacheKey: `instruction:${scope}:${file}`,
        path: `/instructions/${encodeURIComponent(scope)}/${encodeURIComponent(file)}`,
        buildView: (data) => this.buildInstructionDetailView(scope, file, data),
        matchView: (v, f) => v.kind === "detail" && v.resource === "instruction" && v.scope === (f.scope || scope) && v.file === (f.file || file),
        updateInPlace: true,
      });
    }

    buildMemoryDetailView(name, data) {
      return {
        kind: "detail", resource: "memory", name: data.file || data.name || name, title: data.name || name,
        badge: data.kind || "memory", content: data.content || "", draft: data.content || "",
        editing: false, confirmDelete: false, readonly: false,
      };
    }

    openMemory(name, preserveBanner = false) {
      return this.openDetail({
        cacheKey: `memory:${name}`,
        aliasKeyOf: (d) => (d && d.file ? `memory:${d.file}` : null),
        path: `/memory/${encodePath(name)}`,
        preserveBanner,
        buildView: (data) => this.buildMemoryDetailView(name, data),
        matchView: (v, f) => v.kind === "detail" && v.resource === "memory" && (v.name === name || v.name === (f.file || f.name)),
        updateInPlace: true,
      });
    }

    buildHookDetailView(scope, name, hubUrl, data) {
      return {
        kind: "detail", resource: "hook", scope: data.scope || scope, name: data.name || name,
        title: data.name || name, badge: data.scope || scope, hookToml: data.hook_toml || "",
        runSh: data.run_sh || "", hubUrl: safeHttpUrl(data.hub_url || hubUrl), readonly: true,
      };
    }

    openHook(scope, name, hubUrl) {
      return this.openDetail({
        cacheKey: `hook:${scope}:${name}`,
        path: `/hooks/${encodeURIComponent(scope)}/${encodeURIComponent(name)}`,
        buildView: (data) => this.buildHookDetailView(scope, name, hubUrl, data),
        matchView: (v, f) => v.kind === "detail" && v.resource === "hook" && v.scope === (f.scope || scope) && v.name === (f.name || name),
        updateInPlace: false,
      });
    }

    openNewForm() {
      this._detailReqSeq++;
      this.state.detailLoading = false;
      this.setBanner(null, null);
      if (this.state.tab === "skills") {
        this.state.view = {
          kind: "new", resource: "skill", mode: "github", repo: "", target: "private",
          customTarget: "", gitRef: "", namesText: "", scope: "private", name: "",
          draft: "---\nname: my-skill\ndescription: Short description\n---\n\n# My Skill\n\nInstructions go here.\n",
        };
      } else if (this.state.tab === "memory") {
        this.state.view = {
          kind: "new", resource: "memory", name: "",
          draft: "---\ntype: project\nhost: all\ndescription: Short summary\n---\n\nNotes go here.\n",
        };
      } else if (this.state.tab === "subagents") {
        this.state.view = {
          kind: "new", resource: "subagent", name: "",
          draft: "---\nname: my-subagent\ndescription: Short description of when to use this subagent\n---\n\nYou are my-subagent. Describe what this subagent does and what it reports back.\n",
        };
      }
      this.renderBody();
    }

    async updateSkillAgents(on, agentId = null) {
      const v = this.state.view;
      if (v.kind !== "detail" || v.resource !== "skill") return;
      const { scope, name } = v;
      const key = `${scope}:${name}`;
      const controlKey = `agent:${key}:${agentId || "all"}`;
      if (!agentId ? (this.isSkillMasterBusy(key) || this.hasAnyAgentBusyForSkill(key)) : (this.isSkillMasterBusy(key) || this.state.busyControls.has(controlKey))) {
        return;
      }

      const prevOff = Array.isArray(v.agentsOff) ? [...v.agentsOff] : [];
      let nextOff;
      if (!agentId) {
        nextOff = on ? [] : this.getAgents().map((a) => a.id);
      } else {
        const set = new Set(prevOff);
        if (on) set.delete(agentId); else set.add(agentId);
        nextOff = Array.from(set);
      }

      const rollbackList = (current) => {
        if (!agentId) return [...prevOff];
        const set = new Set(Array.isArray(current) ? current : []);
        if (on) set.add(agentId); else set.delete(agentId);
        return Array.from(set);
      };

      return this.runSkillMutation({
        scope, name, busySet: this.state.busyControls, busyKey: controlKey,
        apply: () => this.patchSkillAgentsOff(scope, name, nextOff),
        apiPath: `/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}/agents`,
        payload: agentId ? { on: Boolean(on), agent: agentId } : { on: Boolean(on) },
        okMsg: "Agent settings saved · Syncing.",
        errMsg: "Couldn't update agents.",
        rollback: () => {
          const curSummary = this.findSkillSummary(scope, name);
          if (curSummary) {
            if (!curSummary.placement) curSummary.placement = { agents_off: [], only_projects: null };
            curSummary.placement.agents_off = rollbackList(curSummary.placement.agents_off);
          }
          if (this.isViewingSkill(scope, name)) this.state.view.agentsOff = rollbackList(this.state.view.agentsOff);
        },
      });
    }

    async updateSkillOnlyProjects(onlyProjects) {
      const v = this.state.view;
      if (v.kind !== "detail" || v.resource !== "skill") return;
      const { scope, name } = v;
      const controlKey = `projects:${scope}:${name}`;
      if (this.state.busyControls.has(controlKey)) return;

      const prevOnly = Array.isArray(v.onlyProjects) ? [...v.onlyProjects] : null;
      const prevSelected = Array.isArray(v.selectedProjects) ? [...v.selectedProjects] : [];
      const prevScopeMode = v.scopeMode;
      const prevBadge = v.badge;
      const summary = this.findSkillSummary(scope, name);
      const prevSummaryOnly = summary && summary.placement && Array.isArray(summary.placement.only_projects) ? [...summary.placement.only_projects] : null;
      const nextOnly = Array.isArray(onlyProjects) && onlyProjects.length > 0 ? [...onlyProjects] : null;

      return this.runSkillMutation({
        scope, name, busySet: this.state.busyControls, busyKey: controlKey,
        apply: () => {
          v.onlyProjects = nextOnly ? [...nextOnly] : null;
          v.selectedProjects = nextOnly ? [...nextOnly] : [];
          v.scopeMode = nextOnly ? "projects" : "all";
          v.badge = skillScopeLabel({ scope, placement: { agents_off: v.agentsOff, only_projects: v.onlyProjects } });
          if (summary) {
            if (!summary.placement) summary.placement = { agents_off: [], only_projects: null };
            summary.placement.only_projects = nextOnly ? [...nextOnly] : null;
          }
        },
        apiPath: `/skills/${encodeURIComponent(scope)}/${encodeURIComponent(name)}/placement`,
        payload: { only_projects: nextOnly },
        okMsg: nextOnly ? `Scoped to ${nextOnly.join(", ")} · Syncing.` : "Scoped to every project · Syncing.",
        errMsg: "Couldn't update project scope.",
        rollback: () => {
          const curSummary = this.findSkillSummary(scope, name);
          if (curSummary) {
            if (!curSummary.placement) curSummary.placement = { agents_off: [], only_projects: null };
            curSummary.placement.only_projects = prevSummaryOnly ? [...prevSummaryOnly] : null;
          }
          if (this.isViewingSkill(scope, name)) {
            this.state.view.onlyProjects = prevOnly ? [...prevOnly] : null;
            this.state.view.selectedProjects = [...prevSelected];
            this.state.view.scopeMode = prevScopeMode;
            this.state.view.badge = prevBadge;
          }
        },
      });
    }

    renderSkillPlacementCard(v) {
      const agents = this.getAgents();
      const offSet = new Set(v.agentsOff || []);
      const enabledCount = agents.filter((a) => !offSet.has(a.id)).length;
      const allOff = enabledCount === 0;
      const summaryText = enabledCount === agents.length && agents.length > 0 ? "On for every agent"
        : allOff ? "Off for every agent" : `On for ${enabledCount} of ${agents.length} agents`;
      const key = `${v.scope}:${v.name}`;
      const masterInFlight = this.isSkillMasterBusy(key);
      const anyAgentInFlight = this.hasAnyAgentBusyForSkill(key);
      const projectsBusy = this.state.busyControls.has(`projects:${key}`);

      const parts = [
        el(
          "div", { class: "mx-control-row" },
          el("div", null, el("div", { class: "mx-control-title" }, "Enabled for all agents"), el("div", { class: "mx-control-sub" }, summaryText)),
          switchEl({
            checked: !allOff,
            label: allOff ? "Enable for all agents" : "Disable for all agents",
            disabled: masterInFlight || anyAgentInFlight,
            onClick: () => this.updateSkillAgents(allOff, null),
          }),
        ),
        el(
          "div", { class: "mx-agent-grid", role: "group", "aria-label": "Per-agent switches" },
          agents.map((a) => {
            const isOn = !offSet.has(a.id);
            return el(
              "button",
              {
                type: "button", class: "mx-agent-pill", "data-agent-id": a.id,
                "aria-pressed": isOn ? "true" : "false",
                disabled: masterInFlight || this.state.busyControls.has(`agent:${key}:${a.id}`),
                onClick: () => this.updateSkillAgents(!isOn, a.id),
              },
              el("span", { class: "mx-agent-pill-dot", "aria-hidden": "true" }),
              el("span", null, a.name),
            );
          }),
        ),
      ];

      if (v.scope === "private" || v.scope === "public") {
        parts.push(
          el("div", { class: "mx-divider" }),
          el(
            "div", { class: "mx-control-row" },
            el(
              "div", null,
              el("div", { class: "mx-control-title" }, "Scope"),
              el("div", { class: "mx-control-sub" }, v.scopeMode === "projects" ? "Limit this Global skill to selected projects." : "Available in every project."),
            ),
            segGroup(
              [
                {
                  label: "Every project", active: v.scopeMode === "all", disabled: projectsBusy,
                  onClick: () => { if (!(v.scopeMode === "all" && !v.onlyProjects)) this.updateSkillOnlyProjects(null); },
                },
                {
                  label: "Only specific projects", active: v.scopeMode === "projects", disabled: projectsBusy,
                  onClick: () => { v.scopeMode = "projects"; this.renderBody(); },
                },
              ],
              { role: "group", "aria-label": "Project scope" },
            ),
          ),
        );

        if (v.scopeMode === "projects") {
          const discovered = this.getDiscoveredProjects();
          const selectedSet = new Set(v.selectedProjects || []);
          if (discovered.length > 0) {
            parts.push(
              el(
                "div", { class: "mx-project-checks" },
                discovered.map((proj) =>
                  el(
                    "label", { class: "mx-check-pill" },
                    el("input", {
                      type: "checkbox", checked: selectedSet.has(proj), disabled: projectsBusy,
                      onChange: (e) => {
                        const next = new Set(v.selectedProjects || []);
                        if (e.target.checked) next.add(proj); else next.delete(proj);
                        const arr = Array.from(next);
                        if (arr.length > 0) this.updateSkillOnlyProjects(arr);
                        else { v.selectedProjects = arr; this.renderBody(); }
                      },
                    }),
                    el("span", null, proj),
                  ),
                ),
              ),
            );
          }

          const addCustomProject = () => {
            const slug = String(v.customProjectDraft || "").trim();
            if (!slug) return;
            const next = Array.from(new Set([...(v.selectedProjects || []), slug]));
            v.customProjectDraft = "";
            this.updateSkillOnlyProjects(next);
          };
          parts.push(
            el(
              "div", { class: "mx-inline-add" },
              textInput({
                placeholder: "Add registered project slug…", value: v.customProjectDraft || "", disabled: projectsBusy,
                onInput: (e) => { v.customProjectDraft = e.target.value; },
                onKeydown: (e) => { if (e.key === "Enter") { e.preventDefault(); addCustomProject(); } },
              }),
              btn("Add", { disabled: projectsBusy, onClick: addCustomProject }),
            ),
          );
        }
      }

      return el("div", { class: "mx-control-card" }, parts);
    }

    upsertCachedListItem(tabId, listKey, matchFn, updateFn, createFn) {
      upsertListItem(this.state.items[tabId], listKey, matchFn, updateFn, createFn);
    }

    async submitGithubImport() {
      const v = this.state.view;
      if (v.kind !== "new" || v.resource !== "skill" || this.state.importingGithub) return;
      const repo = String(v.repo || "").trim();
      if (!repo) { this.setBanner("error", "Enter a GitHub repository (owner/repo or URL)."); return; }
      const target = v.target === "__custom__" ? String(v.customTarget || "").trim() : String(v.target || "private").trim();
      if (!target) { this.setBanner("error", "Enter a project slug for the target scope."); return; }

      const payload = { repo, target };
      const gitRef = String(v.gitRef || "").trim();
      if (gitRef) payload.git_ref = gitRef;
      const names = String(v.namesText || "").split(",").map((s) => s.trim()).filter(Boolean);
      if (names.length > 0) payload.names = names;

      this.state.importingGithub = true;
      this.setBanner(null, null);
      this.renderBody();
      try {
        const res = await client.importSkillFromGithub(payload);
        const imported = Array.isArray(res && res.files) ? res.files : Array.isArray(res && res.skills) ? res.skills : [];
        const resolvedScope = (res && res.target) || target || "private";
        for (const rawName of imported) {
          const name = String(rawName || "").trim();
          if (!name) continue;
          this.upsertCachedListItem(
            "skills", "skills",
            (s) => (s.scope || "private") === resolvedScope && s.name === name,
            () => {},
            () => ({ name, scope: resolvedScope, description: "", placement: { agents_off: [], only_projects: null } }),
          );
        }
        this.commitTabPatch("skills");
        this.state.view = { kind: "list" };
        this.setBanner("ok", imported.length > 0 ? `Imported ${imported.join(", ")} · Syncing to machines.` : "Imported from GitHub · Syncing to machines.");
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
      const backBtn = this.backToListBtn();

      if (v.resource === "hook") {
        this.body.appendChild(
          el(
            "div", { class: "mx-detail-head" },
            el("div", { class: "mx-detail-bar" }, backBtn, v.hubUrl ? btn("Edit in Hub ↗", { variant: "primary", onClick: () => this.openHub("/hooks") }) : null),
            el("div", { class: "mx-detail-bar" }, el("h2", { class: "mx-detail-title" }, v.title), chip(v.badge)),
          ),
        );
        if (v.hookToml) this.body.append(el("div", { class: "mx-label" }, "hook.toml"), el("pre", { class: "mx-code-block" }, v.hookToml));
        if (v.runSh) this.body.append(el("div", { class: "mx-label" }, "Script"), el("pre", { class: "mx-code-block" }, v.runSh));
        return;
      }

      if (v.resource === "artifact") {
        const art = v.artifact || {};
        const vis = String(art.visibility || "private").toLowerCase();
        const canPromoteSelf = vis === "private" && Number(v.shares || 0) === 0;

        this.body.appendChild(
          el(
            "div", { class: "mx-detail-head" },
            el(
              "div", { class: "mx-detail-bar" },
              backBtn,
              el(
                "div", { class: "mx-header-actions" },
                btn("Open live ↗", { onClick: () => this.openHub(`/a/${encodeURIComponent(v.slug)}/`, { preferBrowserIfCold: true }) }),
                btn("Open in Hub ↗", { variant: "primary", onClick: () => this.openHub(`/artifacts/${encodeURIComponent(v.slug)}`) }),
              ),
            ),
            el(
              "div", { class: "mx-detail-bar" },
              el("h2", { class: "mx-detail-title" }, v.title),
              metaRow(
                chip(vis, vis === "public" ? "ok" : ""),
                art.live ? chip(`live v${art.live}`, "ok") : null,
                art.preview && art.preview !== art.live ? chip(`preview v${art.preview}`, "warn") : null,
              ),
            ),
          ),
        );

        const versionRows = (v.versions || []).map((ver) => {
          const isLive = Number(art.live) === Number(ver.version);
          const isPreview = Number(art.preview) === Number(ver.version);
          return el(
            "div", { class: "mx-sub-row" },
            el(
              "div", { class: "mx-sub-row-main" },
              metaRow(
                el("span", { class: "mx-card-name" }, `v${ver.version}`),
                isLive ? chip("Live", "ok") : null,
                isPreview && !isLive ? chip("Preview", "warn") : null,
                ver.files !== undefined ? chip(ver.files === 1 ? "1 file" : `${ver.files} files`) : null,
              ),
              ver.message ? el("div", { class: "mx-control-sub" }, ver.message) : null,
            ),
            canPromoteSelf && !isLive
              ? btn(this.state.artifactBusy ? "Promoting…" : "Promote", {
                  variant: "sm primary", disabled: this.state.artifactBusy,
                  onClick: () => this.promoteArtifactVersion(v.slug, ver.version),
                })
              : null,
          );
        });
        this.body.append(
          sectionCard(
            el("div", { class: "mx-control-row" }, el("div", { class: "mx-control-title" }, "Versions"), !canPromoteSelf ? el("div", { class: "mx-control-sub" }, "Promote public/shared versions in the Hub") : null),
            versionRows,
            "No versions yet.",
          ),
          sectionCard(
            `Files (v${v.version || "?"})`,
            (v.files || []).map((f) => el("div", { class: "mx-sub-row" }, el("span", { class: "mx-mono" }, f.path), chip(formatSize(f.size)))),
            "No files listed.",
          ),
          sectionCard(
            el(
              "div", { class: "mx-control-row" },
              el("div", { class: "mx-control-title" }, "Comments"),
              chip(v.unresolvedComments > 0 ? `${v.unresolvedComments} open` : `${(v.comments || []).length} total`, v.unresolvedComments > 0 ? "warn" : ""),
            ),
            (v.comments || []).map((c) =>
              el(
                "div", { class: "mx-sub-row" },
                el(
                  "div", { class: "mx-sub-row-main" },
                  metaRow(c.version ? chip(`v${c.version}`) : null, c.path ? chip(c.path) : null, chip(c.resolved ? "Resolved" : "Open", c.resolved ? "ok" : "warn")),
                  el("div", { class: "mx-review-how" }, c.body || ""),
                ),
              ),
            ),
            "No comments yet.",
          ),
        );
        return;
      }

      const seg = !v.readonly
        ? segGroup([
            { label: "Preview", active: !v.editing, onClick: () => { v.editing = false; this.renderBody(); } },
            { label: "Edit", active: v.editing, onClick: () => { v.editing = true; this.renderBody(); } },
          ])
        : null;

      const actions = [
        !v.readonly && v.editing
          ? btn(this.state.saving ? "Saving…" : "Save", { variant: "primary", disabled: this.state.saving, onClick: () => this.saveActiveItem() })
          : null,
        (v.resource === "skill" || v.resource === "subagent") && !v.readonly && !v.confirmDelete
          ? btn("Delete", { variant: "danger", onClick: () => { v.confirmDelete = true; this.renderBody(); } })
          : null,
      ];

      this.body.appendChild(
        el(
          "div", { class: "mx-detail-head" },
          el("div", { class: "mx-detail-bar" }, backBtn, seg, el("div", { class: "mx-header-actions" }, actions)),
          el("div", { class: "mx-detail-bar" }, el("h2", { class: "mx-detail-title" }, v.title), chip(v.badge)),
        ),
      );

      if (v.confirmDelete) {
        this.body.appendChild(
          el(
            "div", { class: "mx-confirm-bar" },
            el("span", null, v.resource === "subagent" ? `Delete subagent "${v.name}"?` : `Delete skill "${v.name}"?`),
            el(
              "div", { class: "mx-header-actions" },
              btn("Cancel", { onClick: () => { v.confirmDelete = false; this.renderBody(); } }),
              btn(this.state.saving ? "Deleting…" : "Confirm", {
                variant: "danger-solid", disabled: this.state.saving,
                onClick: () => this.confirmDeleteResource(),
              }),
            ),
          ),
        );
      }

      if (v.resource === "skill") this.body.appendChild(this.renderSkillPlacementCard(v));

      if (v.editing) {
        const ta = el("textarea", {
          class: "mx-editor", "aria-label": "Markdown content",
          onInput: (e) => { v.draft = e.target.value; },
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

      const primaryBtn = isGithub
        ? btn(this.state.importingGithub ? "Importing…" : "Import", {
            variant: "primary", disabled: this.state.importingGithub, onClick: () => this.submitGithubImport(),
          })
        : btn(this.state.saving ? "Saving…" : "Save", {
            variant: "primary", disabled: this.state.saving, onClick: () => this.saveActiveItem(),
          });

      const modeSwitcher = isSkill
        ? segGroup(
            [
              {
                label: "Import from GitHub", role: "tab", active: isGithub,
                onClick: () => { v.mode = "github"; this.setBanner(null, null); this.renderBody(); },
              },
              {
                label: "Write a skill", role: "tab", active: !isGithub,
                onClick: () => { v.mode = "write"; this.setBanner(null, null); this.renderBody(); },
              },
            ],
            { role: "tablist", "aria-label": "Add skill mode" },
          )
        : null;

      this.body.appendChild(
        el(
          "div", { class: "mx-detail-head" },
          el("div", { class: "mx-detail-bar" }, this.backToListBtn(), primaryBtn),
          el("h2", { class: "mx-detail-title" }, isSkill ? "Add skill" : v.resource === "subagent" ? "New subagent" : "New memory note"),
          modeSwitcher,
        ),
      );

      const discoveredProjects = this.getDiscoveredProjects();

      if (isGithub) {
        const busy = this.state.importingGithub;
        this.body.append(
          ...[
            formRow(
              "GitHub repository",
              textInput({
                placeholder: "owner/repo or https://github.com/owner/repo", value: v.repo || "", disabled: busy,
                onInput: (e) => { v.repo = e.target.value; },
                onKeydown: (e) => { if (e.key === "Enter") { e.preventDefault(); this.submitGithubImport(); } },
              }),
              "Paste owner/repo, a GitHub repo URL, or a folder URL. Every file is verified and scanned.",
            ),
            formRow(
              "Target scope",
              el(
                "select",
                { class: "mx-input", "aria-label": "Target scope", disabled: busy, onChange: (e) => { v.target = e.target.value; this.renderBody(); } },
                el("option", { value: "private", selected: (v.target || "private") === "private" }, "Global (all projects)"),
                ...discoveredProjects.map((p) => el("option", { value: p, selected: v.target === p }, `Project: ${p}`)),
                el("option", { value: "__custom__", selected: v.target === "__custom__" }, "Other registered project…"),
              ),
            ),
            v.target === "__custom__"
              ? formRow("Project slug", textInput({ placeholder: "registered-project-slug", value: v.customTarget || "", disabled: busy, onInput: (e) => { v.customTarget = e.target.value; } }))
              : null,
            formRow("Branch, tag, or commit (optional)", textInput({ placeholder: "Default branch (optional)", value: v.gitRef || "", disabled: busy, onInput: (e) => { v.gitRef = e.target.value; } })),
            formRow("Filter skill names (optional)", textInput({ placeholder: "Comma-separated skill names (leave blank for all)", value: v.namesText || "", disabled: busy, onInput: (e) => { v.namesText = e.target.value; } })),
          ].filter(Boolean),
        );
        return;
      }

      if (isSkill) {
        this.body.appendChild(
          formRow(
            "Scope",
            el(
              "select",
              { class: "mx-input", "aria-label": "Skill scope", onChange: (e) => { v.scope = e.target.value; } },
              el("option", { value: "private", selected: (v.scope || "private") === "private" }, "Global (all projects)"),
              ...discoveredProjects.map((p) => el("option", { value: p, selected: v.scope === p }, `Project: ${p}`)),
            ),
          ),
        );
      }

      const ta = el("textarea", {
        class: "mx-editor", "aria-label": "Markdown content",
        onInput: (e) => { v.draft = e.target.value; },
      });
      ta.value = v.draft;
      this.body.append(
        formRow(
          "Name",
          textInput({
            placeholder: isSkill ? "lowercase-skill-slug" : v.resource === "subagent" ? "code-reviewer" : "note-slug",
            value: v.name,
            onInput: (e) => { v.name = e.target.value; },
          }),
        ),
        formRow("Content", ta, null, { style: { flex: "1" } }),
      );
    }

    async saveActiveItem() {
      const v = this.state.view;
      if (this.state.saving) return;
      const isNew = v.kind === "new";
      if (!isNew && (v.kind !== "detail" || v.readonly)) return;
      this.setBanner(null, null);

      const slug = isNew ? String(v.name || "").trim() : v.name;
      if (isNew && !slug) { this.setBanner("error", "Enter a name before saving."); return; }

      const meta = parseFrontmatterMeta(v.draft);
      const put = (path) => api(path, { method: "PUT", body: JSON.stringify({ content: v.draft }) });
      this.state.saving = true;
      this.renderBody();
      try {
        let tabId;
        if (v.resource === "skill") {
          tabId = "skills";
          const scope = v.scope || "private";
          await put(`/skills/${encodeURIComponent(scope)}/${encodeURIComponent(slug)}`);
          this.upsertCachedListItem(
            "skills", "skills",
            (s) => (s.scope || "private") === scope && s.name === slug,
            (s) => { if (meta.description !== undefined) s.description = meta.description; },
            isNew ? () => ({ name: slug, scope, description: meta.description || "", placement: { agents_off: [], only_projects: null } }) : null,
          );
          const cacheKey = `skill:${scope}:${slug}`;
          const detailData = { ...(isNew ? {} : this.detailCache.get(cacheKey) || {}), scope, name: slug, content: v.draft };
          this.setDetailCache(cacheKey, detailData);
          if (isNew) this.state.view = this.buildSkillDetailView(scope, slug, detailData);
        } else if (v.resource === "subagent") {
          tabId = "subagents";
          await put(`/subagents/${encodeURIComponent(slug)}`);
          this.upsertCachedListItem(
            "subagents", "subagents",
            (d) => d.name === slug,
            (d) => { if (meta.description !== undefined) d.description = meta.description; d.problem = null; },
            isNew ? () => ({ name: slug, file: `agents/${slug}.md`, description: meta.description || "", fields: [], problem: null }) : null,
          );
          const cacheKey = `subagent:${slug}`;
          const detailData = { ...(isNew ? {} : this.detailCache.get(cacheKey) || {}), name: slug, content: v.draft };
          this.setDetailCache(cacheKey, detailData);
          if (isNew) this.state.view = this.buildSubagentDetailView(slug, detailData);
        } else if (v.resource === "instruction") {
          tabId = "instructions";
          await put(`/instructions/${encodeURIComponent(v.scope)}/${encodeURIComponent(v.file)}`);
          this.upsertCachedListItem(
            "instructions", "instructions",
            (i) => (i.scope || "global") === v.scope && (i.file || "AGENTS.md") === v.file,
            (i) => { i.bytes = utf8ByteLength(v.draft); },
            null,
          );
          const cacheKey = `instruction:${v.scope}:${v.file}`;
          this.setDetailCache(cacheKey, { ...(this.detailCache.get(cacheKey) || {}), scope: v.scope, file: v.file, content: v.draft });
        } else {
          tabId = "memory";
          await put(`/memory/${encodePath(slug)}`);
          const kind = meta.type || (isNew ? "project" : v.badge);
          const host = meta.host || "all";
          this.upsertCachedListItem(
            "memory", "memory",
            (m) => m.file === slug || m.name === slug || (!isNew && m.name === v.title),
            (m) => {
              if (isNew || meta.type) m.kind = kind;
              if (isNew || meta.host) m.host = host;
              if (meta.description !== undefined) m.description = meta.description;
            },
            isNew ? () => ({ name: slug, file: slug, kind, host, description: meta.description || "" }) : null,
          );
          if (!isNew && meta.type) v.badge = meta.type;
          const cacheKey = `memory:${slug}`;
          const detailData = {
            ...(isNew ? {} : this.detailCache.get(cacheKey) || {}),
            name: isNew ? slug : v.title, file: slug, kind, content: v.draft,
          };
          this.setDetailCache(cacheKey, detailData);
          if (!isNew && v.title && v.title !== slug) this.setDetailCache(`memory:${v.title}`, detailData);
          if (isNew) this.state.view = this.buildMemoryDetailView(slug, detailData);
        }

        this.commitTabPatch(tabId);
        if (!isNew) { v.content = v.draft; v.editing = false; }
        this.setBanner("ok", "Saved · Syncing to machines.");
        this.loadTab(tabId, { background: true, force: true });
        this.refreshStatus();
      } catch (err) {
        this.setBanner("error", err.message);
      } finally {
        this.state.saving = false;
        this.renderBody();
      }
    }

    async confirmDeleteResource() {
      const v = this.state.view;
      if (v.kind !== "detail" || (v.resource !== "skill" && v.resource !== "subagent") || this.state.saving) return;
      const isSkill = v.resource === "skill";
      const tabId = isSkill ? "skills" : "subagents";
      const path = isSkill
        ? `/skills/${encodeURIComponent(v.scope)}/${encodeURIComponent(v.name)}`
        : `/subagents/${encodeURIComponent(v.name)}`;
      const cacheKey = isSkill ? `skill:${v.scope}:${v.name}` : `subagent:${v.name}`;

      this.state.saving = true;
      this.setBanner(null, null);
      this.renderBody();
      try {
        await api(path, { method: "DELETE" });
        removeListItem(this.state.items[tabId], tabId, (it) =>
          isSkill ? (it.scope || "private") === v.scope && it.name === v.name : it.name === v.name,
        );
        this.commitTabPatch(tabId);
        this.cache.deleteDetail(cacheKey);
        this.state.view = { kind: "list" };
        this.setBanner("ok", isSkill ? `Deleted "${v.name}".` : `Deleted subagent "${v.name}".`);
        this.loadTab(tabId, { background: true, force: true });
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
