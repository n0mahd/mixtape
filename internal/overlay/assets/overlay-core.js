// Shared non-DOM Mixtape Overlay client, SWR cache, filtering, and normalization helpers.
//
// Designed for zero DOM, zero `window`/`document`, and zero Node builtin dependencies so both
// T3 Code's Shadow-DOM browser overlay (`/__mixtape__/overlay-core.js`) and Herdr Desktop's
// QuickJS `gpui-shell` mod (`mods/mixtape-overlay/`) share one single source of truth.

export const TAB_STALE_MS = 15_000;

export const TABS = [
  { id: "skills", label: "Skills", color: "#FF4436" },
  { id: "instructions", label: "Instructions", color: "#FF8A1F" },
  { id: "memory", label: "Memory", color: "#FFB800" },
  { id: "hooks", label: "Hooks", color: "#3DBE7A" },
  { id: "mcp", label: "MCP", color: "#3EC6E0" },
];

export const OPTIONAL_TABS = [
  { id: "subagents", label: "Subagents", color: "#7C6CF0" },
  { id: "artifacts", label: "Artifacts", color: "#D85AA8" },
];

export const ALL_TABS = [...TABS, ...OPTIONAL_TABS];

export const MEMORY_KINDS = [
  { id: "all", label: "All" },
  { id: "user", label: "User" },
  { id: "feedback", label: "Feedback" },
  { id: "project", label: "Project" },
  { id: "reference", label: "Reference" },
];

export const DEFAULT_AGENTS = [
  { id: "claude-code", name: "Claude Code" },
  { id: "codex", name: "Codex" },
  { id: "open-code", name: "OpenCode" },
  { id: "pi", name: "Pi" },
  { id: "antigravity", name: "Antigravity" },
  { id: "amp", name: "Amp" },
  { id: "muse", name: "Muse" },
  { id: "grok", name: "Grok Build" },
  { id: "cursor", name: "Cursor" },
  { id: "copilot", name: "Copilot CLI" },
  { id: "kiro", name: "Kiro" },
];

export const STATUS_LABELS = {
  synced: "Synced",
  syncing: "Syncing",
  needs_attention: "Attention",
};

export const REVIEW_KIND_LABELS = {
  "skill-outside": "Outside skill",
  "mcp-outside": "Outside MCP",
  "mcp-duplicate": "Duplicate MCP",
  "hook-outside": "Outside hook",
  "hook-runs-outside": "Hook script",
  "note-outside": "Outside note",
  "notes-unknown-project": "Unregistered repo",
  "subagent-outside": "Outside subagent",
  proposal: "Proposal",
  "store-problem": "Store problem",
  notice: "Hub notice",
  "machine-fault": "Machine fault",
  "local-notice": "This machine",
  "skill-in-two-places": "Duplicate skill",
  "skill-claude-only": "Claude-only skill",
};

const MAX_BOARD_ID_BYTES = 160;

export function makeTabMap(initial) {
  const out = {};
  for (const t of ALL_TABS) out[t.id] = initial;
  return out;
}

export function defaultStatus() {
  return {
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
  };
}

export function formatSize(bytes) {
  const n = Number(bytes || 0);
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${n} B`;
}

export function safeHttpUrl(raw) {
  if (!raw || typeof raw !== "string") return "";
  if (typeof URL === "function") {
    try {
      const u = new URL(raw);
      return u.protocol === "http:" || u.protocol === "https:" ? u.href : "";
    } catch {
      return "";
    }
  }
  const trimmed = raw.trim();
  return /^https?:\/\/[^\s"'<>]+$/i.test(trimmed) ? trimmed : "";
}

export function encodePath(str) {
  return String(str).split("/").map(encodeURIComponent).join("/");
}

export function statusLabel(st) {
  return STATUS_LABELS[st] || "Offline";
}

export function reviewKindLabel(kind) {
  return REVIEW_KIND_LABELS[kind] || (kind ? String(kind).replace(/-/g, " ") : "Notice");
}

function parseUrlParts(raw) {
  if (typeof URL === "function") {
    const u = new URL(raw);
    return { origin: u.origin, path: `${u.pathname}${u.search}${u.hash}` };
  }
  const m = /^(https?:\/\/[^/?#]+)(\/[^#?]*(?:\?[^#]*)?(?:#.*)?)?$/i.exec(raw);
  if (!m) return null;
  return { origin: m[1].toLowerCase(), path: m[2] || "/" };
}

export function extractHubPath(text, hubUrl) {
  if (!text || typeof text !== "string") return "";
  const m = /https?:\/\/[^\s)]+/.exec(text);
  if (!m) return "";
  try {
    const parsed = parseUrlParts(m[0]);
    if (!parsed) return "";
    if (hubUrl) {
      const hubParsed = parseUrlParts(hubUrl);
      if (!hubParsed || parsed.origin !== hubParsed.origin) return "";
    }
    return parsed.path;
  } catch {
    return "";
  }
}

export function reviewItemHubPath(item, hubUrl) {
  if (item && typeof item.hub_path === "string" && item.hub_path.startsWith("/")) {
    return item.hub_path;
  }
  const fromHow = extractHubPath(item && item.how, hubUrl);
  if (fromHow) return fromHow;
  const kind = String((item && item.kind) || "");
  for (const [prefix, path] of [
    ["mcp", "/mcp"],
    ["hook", "/hooks"],
    ["skill", "/skills"],
    ["note", "/memory"],
  ]) {
    if (kind.startsWith(prefix)) return path;
  }
  return kind === "subagent-outside" ? "/subagents" : "/";
}

export function cleanReviewHow(how) {
  if (!how || typeof how !== "string") return "";
  return how
    .replace(/:\s*https?:\/\/[^\s)]+\.?$/i, ".")
    .replace(/\s*\(https?:\/\/[^\s)]+\)/gi, "")
    .replace(/^https?:\/\/[^\s)]+$/i, "Open the hub to review this notice.")
    .trim();
}

export function normalizeSkillPlacement(placement) {
  return {
    agents_off: placement && Array.isArray(placement.agents_off) ? [...placement.agents_off] : [],
    only_projects:
      placement && Array.isArray(placement.only_projects) ? [...placement.only_projects] : null,
  };
}

export function skillScopeLabel(skill) {
  const scope = (skill && skill.scope) || "private";
  const only =
    skill && skill.placement && Array.isArray(skill.placement.only_projects)
      ? skill.placement.only_projects
      : null;
  if ((scope === "private" || scope === "public") && only && only.length > 0) {
    return `Only: ${only.join(", ")}`;
  }
  return scope === "private" ? "Global" : scope === "public" ? "Public" : scope;
}

export function summarizeSkillAgents(skill, agents = DEFAULT_AGENTS) {
  const rawOff =
    skill && skill.placement && Array.isArray(skill.placement.agents_off)
      ? skill.placement.agents_off
      : [];
  const agentsOff = Array.from(new Set(rawOff));
  const offSet = new Set(agentsOff);
  const enabledCount = agents.filter((a) => !offSet.has(a.id)).length;
  const isAllOff = agents.length > 0 && agentsOff.length >= agents.length;
  const isPartialOff = !isAllOff && agentsOff.length > 0;
  return { agentsOff, offSet, enabledCount, isAllOff, isPartialOff };
}

export function safeSerialize(val) {
  try {
    return JSON.stringify(val);
  } catch {
    return "";
  }
}

export function parseFrontmatterMeta(text) {
  const out = {};
  const raw = String(text || "").replace(/\r\n/g, "\n");
  if (!raw.startsWith("---\n")) return out;
  const end = raw.indexOf("\n---", 4);
  if (end === -1) return out;
  for (const line of raw.slice(4, end).split("\n")) {
    const m = /^([a-zA-Z0-9_-]+)\s*:\s*(.*)$/.exec(line);
    if (!m) continue;
    let val = m[2].trim();
    if (
      (val.startsWith('"') && val.endsWith('"')) ||
      (val.startsWith("'") && val.endsWith("'"))
    ) {
      val = val.slice(1, -1);
    }
    if (val) out[m[1].toLowerCase()] = val;
  }
  return out;
}

export function utf8ByteLength(text) {
  const str = String(text || "");
  if (typeof TextEncoder !== "undefined") return new TextEncoder().encode(str).length;
  // Pure UTF-8 byte-length fallback for minimal QuickJS environments without TextEncoder.
  let bytes = 0;
  for (let i = 0; i < str.length; i++) {
    const code = str.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && i + 1 < str.length) {
      const next = str.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4;
        i++;
      } else {
        bytes += 3;
      }
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

export function resolveAgents(status) {
  const list = status && Array.isArray(status.agents) ? status.agents : null;
  return list && list.length ? list : DEFAULT_AGENTS;
}

export function computeVisibleTabs(features) {
  return [
    ...TABS,
    ...(features && features.subagents ? [OPTIONAL_TABS[0]] : []),
    ...(features && features.artifacts ? [OPTIONAL_TABS[1]] : []),
  ];
}

export function computeAttentionCount(status, review) {
  const st = status || {};
  const problemsCount = Array.isArray(st.problems) ? st.problems.length : 0;
  if (review && Array.isArray(review.items)) return review.items.length;
  return Math.max(Number(st.review_count || 0), problemsCount);
}

export function computeStatusState(status, { syncing = false, attentionCount = 0 } = {}) {
  const st = status || {};
  if (syncing || st.state === "syncing") return "syncing";
  if (!st.hub_reachable) return "offline";
  if (attentionCount > 0 || st.state === "needs_attention") return "needs_attention";
  return "synced";
}

export function discoverProjects({ items = {}, selectedProjects = [] } = {}) {
  const set = new Set();
  for (const s of (items.skills && items.skills.skills) || []) {
    if (s.scope && !["private", "public", "global"].includes(s.scope)) set.add(s.scope);
    for (const p of s.placement && Array.isArray(s.placement.only_projects)
      ? s.placement.only_projects
      : []) {
      if (p) set.add(p);
    }
  }
  for (const [tab, key] of [
    ["instructions", "instructions"],
    ["hooks", "hooks"],
  ]) {
    for (const item of (items[tab] && items[tab][key]) || []) {
      if (item.scope && item.scope !== "global") set.add(item.scope);
    }
  }
  for (const p of Array.isArray(selectedProjects) ? selectedProjects : []) {
    if (p) set.add(p);
  }
  return Array.from(set).sort((a, b) => a.localeCompare(b));
}

export function matchesSearch(query, ...fields) {
  const q = String(query || "").trim().toLowerCase();
  return !q || fields.some((f) => String(f || "").toLowerCase().includes(q));
}

export function filterSkills(skills, query) {
  return (Array.isArray(skills) ? skills : []).filter((s) =>
    matchesSearch(query, s.name, s.scope, skillScopeLabel(s), s.description),
  );
}

export function filterInstructions(instructions, query) {
  return (Array.isArray(instructions) ? instructions : []).filter((i) =>
    matchesSearch(query, i.scope, i.file, i.path),
  );
}

export function filterMemory(memory, { query = "", kind = "all" } = {}) {
  const activeKind = kind || "all";
  return (Array.isArray(memory) ? memory : []).filter(
    (m) =>
      (activeKind === "all" || String(m.kind || "").toLowerCase() === activeKind) &&
      matchesSearch(query, m.name, m.description, m.kind, m.host, m.file),
  );
}

export function filterHooks(hooks, query) {
  return (Array.isArray(hooks) ? hooks : []).filter((h) =>
    matchesSearch(query, h.name, h.event, h.description, h.scope),
  );
}

export function combineMcpServers(data) {
  if (!data || typeof data !== "object") return [];
  return [
    ...(data.builtin ? [data.builtin] : []),
    ...(Array.isArray(data.gateway) ? data.gateway : []),
    ...(Array.isArray(data.local) ? data.local : []),
  ];
}

export function filterMcpServers(data, query) {
  return combineMcpServers(data).filter((s) =>
    matchesSearch(query, s.name, s.kind, s.description),
  );
}

export function filterSubagents(subagents, query) {
  return (Array.isArray(subagents) ? subagents : []).filter((d) =>
    matchesSearch(query, d.name, d.description, d.file, d.problem),
  );
}

export function filterArtifacts(artifacts, query) {
  return (Array.isArray(artifacts) ? artifacts : []).filter((a) =>
    matchesSearch(query, a.title, a.slug, a.visibility),
  );
}

export function upsertListItem(container, listKey, matchFn, updateFn, createFn) {
  if (!container || !Array.isArray(container[listKey])) return false;
  const existing = container[listKey].find(matchFn);
  if (existing) updateFn(existing);
  else if (createFn) container[listKey].push(createFn());
  container.count = container[listKey].length;
  return true;
}

export function removeListItem(container, listKey, matchFn) {
  if (!container || !Array.isArray(container[listKey])) return false;
  const before = container[listKey].length;
  container[listKey] = container[listKey].filter((item) => !matchFn(item));
  container.count = container[listKey].length;
  return container[listKey].length !== before;
}

export function applyReviewBringInLocally(review, { broughtList = [], left = [], all = false } = {}) {
  if (!review || !Array.isArray(review.items)) return review;
  const broughtSet = new Set(broughtList.map(String));
  const leftIds = new Set(left.map((item) => String((item && item.id) || "")));
  review.items = review.items.filter(
    (it) =>
      !it ||
      !it.id ||
      (!broughtSet.has(it.id) && !(all && it.fix === "bring_in" && !leftIds.has(it.id))),
  );
  review.count = review.items.length;
  return review;
}

/**
 * Validates and normalizes the JSON contents of `<state_dir>/run/overlay-session.json`.
 */
export function parseOverlaySession(raw) {
  const data = typeof raw === "string" ? JSON.parse(raw) : raw;
  if (!data || typeof data !== "object") {
    throw new Error("Invalid overlay-session.json: expected a JSON object.");
  }
  if (data.version !== 1) {
    throw new Error(`Unsupported overlay-session.json version: ${String(data.version)}.`);
  }
  const port = Number(data.port);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error("Invalid overlay-session.json port.");
  }
  const baseUrl = typeof data.baseUrl === "string" ? data.baseUrl.replace(/\/+$/, "") : "";
  if (
    baseUrl !== `http://127.0.0.1:${port}/__mixtape__/api` &&
    baseUrl !== `http://localhost:${port}/__mixtape__/api`
  ) {
    throw new Error("Invalid overlay-session.json baseUrl: must target loopback /__mixtape__/api.");
  }
  const token = typeof data.token === "string" ? data.token.trim() : "";
  if (!token) {
    throw new Error("Invalid overlay-session.json token.");
  }
  const pid = Number(data.pid);
  if (!Number.isInteger(pid) || pid < 1) {
    throw new Error("Invalid overlay-session.json pid.");
  }
  return { version: 1, port, baseUrl, token, pid };
}

/**
 * Parses an HTTP response body (text or JSON) and throws a normalized Error on non-2xx.
 */
export async function parseOverlayResponse(res) {
  const text = typeof res.text === "function" ? await res.text() : "";
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = { error: text || `HTTP ${res.status}` };
  }
  if (!res.ok) {
    const err = new Error((data && data.error) || `Request failed (HTTP ${res.status}).`);
    err.status = res.status;
    err.data = data;
    throw err;
  }
  return data;
}

function queryString(params) {
  const pairs = [];
  for (const [k, v] of Object.entries(params || {})) {
    if (v !== undefined && v !== null && String(v).trim() !== "") {
      pairs.push(`${encodeURIComponent(k)}=${encodeURIComponent(String(v))}`);
    }
  }
  return pairs.length ? `?${pairs.join("&")}` : "";
}

/**
 * Environment-agnostic authenticated HTTP client for Mixtape's local overlay API
 * (`http://127.0.0.1:<port>/__mixtape__/api`).
 *
 * Works identically in T3 Code's Electron renderer (passing `requestOptions: { mode: "cors",
 * credentials: "omit" }`), Herdr Desktop's QuickJS mod runtime, and Node.
 */
export function createOverlayClient({
  baseUrl,
  token,
  fetchFn = typeof globalThis !== "undefined" && typeof globalThis.fetch === "function"
    ? (...a) => globalThis.fetch(...a)
    : undefined,
  requestOptions = {},
} = {}) {
  const normalizedBase = String(baseUrl || "").replace(/\/+$/, "");
  if (!normalizedBase) throw new Error("createOverlayClient requires a baseUrl.");
  const bearerToken = String(token || "").trim();
  if (!bearerToken) throw new Error("createOverlayClient requires a token.");
  if (typeof fetchFn !== "function") {
    throw new Error("createOverlayClient requires fetchFn or globalThis.fetch.");
  }

  async function request(path, options = {}) {
    const { json, headers: extraHeaders, ...rest } = options || {};
    const body = json !== undefined ? JSON.stringify(json) : rest.body;
    const headers = {
      Authorization: `Bearer ${bearerToken}`,
      ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
      ...(extraHeaders || {}),
    };
    const res = await fetchFn(`${normalizedBase}${path}`, {
      ...requestOptions,
      ...rest,
      ...(body !== undefined ? { body } : {}),
      headers,
    });
    return parseOverlayResponse(res);
  }

  const enc = encodeURIComponent;

  return {
    baseUrl: normalizedBase,
    request,

    // Status, sync, and Hub deep-link opener
    getStatus: () => request("/status"),
    triggerSync: () => request("/sync", { method: "POST" }),
    openHub: (path = "", opts = {}) => {
      const cleanPath = typeof path === "string" && path.startsWith("/") ? path : "";
      const preferBrowserIfCold = Boolean(opts && opts.preferBrowserIfCold);
      return request("/open-hub", {
        method: "POST",
        json: { path: cleanPath, ...(preferBrowserIfCold ? { prefer_browser_if_cold: true } : {}) },
      });
    },

    // Review & notices
    getReview: () => request("/review"),
    bringInReview: ({ ids = [], all = false } = {}) =>
      request("/review/bring-in", {
        method: "POST",
        json: all ? { all: true } : { ids },
      }),

    // Generic tab list loader
    listTab: (tabId) => request(`/${enc(tabId)}`),

    // Skills
    listSkills: (scope) => request(`/skills${queryString({ scope })}`),
    readSkill: (scope, name) => request(`/skills/${enc(scope)}/${enc(name)}`),
    upsertSkill: (scope, name, content) =>
      request(`/skills/${enc(scope)}/${enc(name)}`, { method: "PUT", json: { content } }),
    deleteSkill: (scope, name) =>
      request(`/skills/${enc(scope)}/${enc(name)}`, { method: "DELETE" }),
    setSkillAgents: (scope, name, { on, agent } = {}) =>
      request(`/skills/${enc(scope)}/${enc(name)}/agents`, {
        method: "POST",
        json: agent ? { on: Boolean(on), agent } : { on: Boolean(on) },
      }),
    setSkillPlacement: (scope, name, payload) =>
      request(`/skills/${enc(scope)}/${enc(name)}/placement`, { method: "POST", json: payload }),
    importSkillFromGithub: (payload) =>
      request("/skills/import-github", { method: "POST", json: payload }),

    // Instructions
    listInstructions: (scope) => request(`/instructions${queryString({ scope })}`),
    readInstruction: (scope, file) => request(`/instructions/${enc(scope)}/${enc(file)}`),
    upsertInstruction: (scope, file, content) =>
      request(`/instructions/${enc(scope)}/${enc(file)}`, { method: "PUT", json: { content } }),

    // Memory
    listMemory: () => request("/memory"),
    readMemory: (name) => request(`/memory/${encodePath(name)}`),
    upsertMemory: (name, content) =>
      request(`/memory/${encodePath(name)}`, { method: "PUT", json: { content } }),

    // Hooks (read-only)
    listHooks: (scope) => request(`/hooks${queryString({ scope })}`),
    readHook: (scope, name) => request(`/hooks/${enc(scope)}/${enc(name)}`),

    // MCP servers & short-lived secret/OAuth links
    listMcp: () => request("/mcp"),
    requestMcpSecretLink: (payload) =>
      request("/mcp/secret-link", { method: "POST", json: payload }),

    // Artifacts
    listArtifacts: () => request("/artifacts"),
    readArtifact: (slug) => request(`/artifacts/${enc(slug)}`),
    promoteArtifact: (slug, version) =>
      request(`/artifacts/${enc(slug)}/promote`, { method: "POST", json: { version } }),

    // Subagents
    listSubagents: () => request("/subagents"),
    readSubagent: (name) => request(`/subagents/${enc(name)}`),
    upsertSubagent: (name, content) =>
      request(`/subagents/${enc(name)}`, { method: "PUT", json: { content } }),
    deleteSubagent: (name) => request(`/subagents/${enc(name)}`, { method: "DELETE" }),

    // Live Work Board (badge count + authenticated action bridge for embedded /__mixtape__/board)
    getBoard: () => request("/board"),
    runBoardAction: (action) => request("/board/action", { method: "POST", json: action }),
  };
}

// ---------------------------------------------------------------------------
// Host routing & layout helpers for the embedded Work Board iframe
// ---------------------------------------------------------------------------

/**
 * Mirrors `mixtape_core::board::is_valid_t3_id`: strict ASCII allowlist without
 * leading `-`/`.` or `..` sequences.
 */
export function isValidBoardId(raw) {
  if (typeof raw !== "string") return false;
  if (!raw || raw.length > MAX_BOARD_ID_BYTES) return false;
  if (raw.startsWith("-") || raw.startsWith(".") || raw.includes("..")) return false;
  return /^[A-Za-z0-9._:-]+$/.test(raw);
}

/**
 * Builds a safe same-origin T3 Code SPA path (`/<envId>/<threadId>` or `/<threadId>`).
 * Returns `""` if `threadId` is missing/invalid or if a provided `envId` is invalid.
 */
export function buildThreadPath(envId, threadId) {
  if (!isValidBoardId(threadId)) return "";
  const cleanEnv = typeof envId === "string" ? envId.trim() : "";
  if (cleanEnv) {
    if (!isValidBoardId(cleanEnv)) return "";
    return `/${encodeURIComponent(cleanEnv)}/${encodeURIComponent(threadId)}`;
  }
  return `/${encodeURIComponent(threadId)}`;
}

/**
 * Detects whether the host T3 Code renderer uses Electron HashHistory (`#/`)
 * instead of standard BrowserHistory (`/`).
 */
export function isHashRouterMode({ hasDesktopBridge = false, hash = "", protocol = "" } = {}) {
  return Boolean(
    hasDesktopBridge ||
      String(hash || "").startsWith("#/") ||
      String(protocol || "").toLowerCase() === "file:",
  );
}

/**
 * Builds a router-aware navigation target for a thread (HashHistory `#/...` or BrowserHistory `/...`).
 * Returns `null` if `envId` or `threadId` fails validation.
 */
export function buildRouterThreadTarget(envId, threadId, routerOpts = {}) {
  const path = buildThreadPath(envId, threadId);
  if (!path) return null;
  if (isHashRouterMode(routerOpts)) {
    return { mode: "hash", path, hash: `#${path}`, href: `#${path}` };
  }
  return { mode: "browser", path, hash: "", href: path };
}

/**
 * Pure placement helper for the top-left Mixtape Home brand button.
 * Aligns directly over `a[aria-label="T3 Code home"]` when the sidebar is expanded,
 * and docks cleanly beside `[data-sidebar-control]` when collapsed.
 */
export function computeBrandSlotLayout({
  expanded = false,
  logoRect = null,
  controlRect = null,
  controlsLeft = 10,
  controlSize = 28,
  topbarHeight = 52,
  brandHeight = 28,
  viewportWidth = 1280,
} = {}) {
  if (
    expanded &&
    logoRect &&
    Number(logoRect.width) >= 10 &&
    Number(logoRect.height) >= 10 &&
    Number(logoRect.left) >= 0 &&
    Number(logoRect.top) >= -2 &&
    Number(logoRect.left) < Math.max(120, Number(viewportWidth) || 1280) - 40
  ) {
    return {
      mode: "expanded",
      left: Math.round(logoRect.left),
      top: Math.max(2, Math.round(logoRect.top + (logoRect.height - brandHeight) / 2)),
    };
  }
  if (controlRect && Number(controlRect.width) > 0 && Number(controlRect.height) > 0) {
    return {
      mode: "collapsed",
      left: Math.round(controlRect.right + 6),
      top: Math.max(2, Math.round(controlRect.top + (controlRect.height - brandHeight) / 2)),
    };
  }
  const cLeft = Number.isFinite(Number(controlsLeft)) && Number(controlsLeft) > 0 ? Number(controlsLeft) : 10;
  const cSize = Number.isFinite(Number(controlSize)) && Number(controlSize) > 0 ? Number(controlSize) : 28;
  const barH = Number.isFinite(Number(topbarHeight)) && Number(topbarHeight) >= 32 ? Number(topbarHeight) : 52;
  return {
    mode: "collapsed",
    left: Math.round(cLeft + cSize + 6),
    top: Math.max(2, Math.round((barH - brandHeight) / 2)),
  };
}

/**
 * Pure geometry helper for the full main-pane Home Work Board stage (`main[data-slot="sidebar-inset"]`).
 * Computes topbar left/right clearances so `[data-sidebar-control]`, the compact Mixtape Home button,
 * and the top-right Mixtape reel pill are never obstructed.
 */
export function computeHomeStageLayout({
  insetRect = null,
  viewportWidth = 1280,
  viewportHeight = 800,
  collapsed = false,
  brandRect = null,
  pillRect = null,
  dockRightEdge = null,
  topbarHeight = 52,
} = {}) {
  const vw = Math.max(320, Math.round(Number(viewportWidth) || 1280));
  const vh = Math.max(240, Math.round(Number(viewportHeight) || 800));
  const hasInset = Boolean(insetRect && Number(insetRect.width) > 0 && Number(insetRect.height) > 0);
  const left = hasInset ? Math.max(0, Math.round(insetRect.left)) : 0;
  const top = hasInset ? Math.max(0, Math.round(insetRect.top)) : 0;
  const width = hasInset ? Math.max(240, Math.round(insetRect.width)) : vw;
  const height = hasInset ? Math.max(200, Math.round(insetRect.height)) : vh;
  const stageRight = left + width;

  const needsLeftClearance = Boolean(collapsed || left <= 40);
  let padLeft = 24;
  if (needsLeftClearance) {
    if (brandRect && Number(brandRect.width) > 0 && Number(brandRect.right) > left) {
      padLeft = Math.max(24, Math.ceil(brandRect.right - left + 16));
    } else {
      padLeft = 160;
    }
  }
  padLeft = Math.min(padLeft, Math.max(24, Math.floor(width * 0.42)));

  let padRight = 156;
  if (pillRect && Number(pillRect.width) > 0 && Number(pillRect.left) < stageRight) {
    padRight = Math.max(24, Math.ceil(stageRight - pillRect.left + 14));
  } else if (Number.isFinite(Number(dockRightEdge)) && Number(dockRightEdge) > 0) {
    padRight = Math.max(24, Math.ceil(stageRight - Number(dockRightEdge) + 120));
  }
  padRight = Math.min(padRight, Math.max(24, Math.floor(width * 0.42)));

  const barH = Math.max(40, Math.min(72, Math.round(Number(topbarHeight) || 52)));
  const compactHeader = width - padLeft - padRight < 540;

  return {
    left,
    top,
    width,
    height,
    topbarHeight: barH,
    padLeft,
    padRight,
    compactHeader,
  };
}

/**
 * Shared SWR tab cache, version-guarded detail cache, and per-skill mutation serializer.
 * Never wipes a cached tab list to null on mutation; patches in place and revalidates silently.
 */
export function createOverlayCache({ tabStaleMs = TAB_STALE_MS, nowFn = () => Date.now() } = {}) {
  const items = makeTabMap(null);
  const tabErrors = {};
  const tabFetchedAt = makeTabMap(0);
  const tabSerialized = makeTabMap(null);
  const tabVersions = makeTabMap(0);
  const inFlightTabs = new Map();
  const detailCache = new Map();
  const detailVersions = new Map();
  const skillMutationChains = new Map();

  let detailVersionSeq = 0;
  let pendingSkillMutations = 0;
  let skillMutationAnySucceeded = false;

  function isTabFresh(tabId) {
    return items[tabId] !== null && nowFn() - (tabFetchedAt[tabId] || 0) < tabStaleMs;
  }

  function setTab(tabId, data) {
    items[tabId] = data;
    tabFetchedAt[tabId] = nowFn();
    tabSerialized[tabId] = safeSerialize(data);
    tabErrors[tabId] = null;
  }

  function commitTabPatch(tabId) {
    tabVersions[tabId] = (tabVersions[tabId] || 0) + 1;
    if (items[tabId] !== null) tabSerialized[tabId] = safeSerialize(items[tabId]);
  }

  function invalidateTabs(tabIds) {
    for (const t of tabIds) {
      tabFetchedAt[t] = 0;
      tabVersions[t] = (tabVersions[t] || 0) + 1;
    }
  }

  function getDetail(cacheKey) {
    return detailCache.get(cacheKey);
  }

  function getDetailVersion(cacheKey) {
    return detailVersions.get(cacheKey) || 0;
  }

  function getDetailVersionSeq() {
    return detailVersionSeq;
  }

  function bumpDetailVersion(cacheKey) {
    const next = ++detailVersionSeq;
    detailVersions.set(cacheKey, next);
    return next;
  }

  function setDetail(cacheKey, data) {
    bumpDetailVersion(cacheKey);
    detailCache.set(cacheKey, data);
  }

  function storeDetailRaw(cacheKey, data, aliasKey = null) {
    detailCache.set(cacheKey, data);
    if (aliasKey && aliasKey !== cacheKey) detailCache.set(aliasKey, data);
  }

  function deleteDetail(cacheKey) {
    bumpDetailVersion(cacheKey);
    detailCache.delete(cacheKey);
  }

  function enqueueSkillMutation(key, fn) {
    const prev = skillMutationChains.get(key) || Promise.resolve();
    const next = prev.catch(() => {}).then(fn);
    skillMutationChains.set(key, next);
    next
      .finally(() => {
        if (skillMutationChains.get(key) === next) skillMutationChains.delete(key);
      })
      .catch(() => {});
    return next;
  }

  function beginSkillMutation() {
    pendingSkillMutations++;
  }

  function finishSkillMutation(succeeded) {
    if (succeeded) skillMutationAnySucceeded = true;
    pendingSkillMutations = Math.max(0, pendingSkillMutations - 1);
    if (pendingSkillMutations === 0 && skillMutationAnySucceeded) {
      skillMutationAnySucceeded = false;
      tabVersions.skills = (tabVersions.skills || 0) + 1;
      return true;
    }
    return false;
  }

  return {
    tabStaleMs,
    items,
    tabErrors,
    tabFetchedAt,
    tabSerialized,
    tabVersions,
    inFlightTabs,
    detailCache,
    detailVersions,
    skillMutationChains,
    get pendingSkillMutations() {
      return pendingSkillMutations;
    },
    isTabFresh,
    setTab,
    commitTabPatch,
    invalidateTabs,
    getDetail,
    getDetailVersion,
    getDetailVersionSeq,
    bumpDetailVersion,
    setDetail,
    storeDetailRaw,
    deleteDetail,
    enqueueSkillMutation,
    beginSkillMutation,
    finishSkillMutation,
  };
}
