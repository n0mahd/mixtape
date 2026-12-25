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

function mergeHorizontalIntervals(obstacles, minX, maxX) {
  if (!Array.isArray(obstacles) || maxX <= minX) return [];
  const clamped = [];
  for (const obs of obstacles) {
    if (!obs || typeof obs !== "object") continue;
    const rawL = Number(obs.left);
    const rawR = Number(obs.right);
    if (!Number.isFinite(rawL) || !Number.isFinite(rawR) || rawR <= rawL) continue;
    const l = Math.max(minX, rawL);
    const r = Math.min(maxX, rawR);
    if (r > l) clamped.push({ left: l, right: r });
  }
  clamped.sort((a, b) => a.left - b.left || a.right - b.right);
  const merged = [];
  for (const item of clamped) {
    const prev = merged[merged.length - 1];
    if (prev && item.left <= prev.right) {
      if (item.right > prev.right) prev.right = item.right;
    } else {
      merged.push({ left: item.left, right: item.right });
    }
  }
  return merged;
}

function computeFreeIntervals(minX, maxX, obstacles) {
  if (maxX <= minX) return [];
  const merged = mergeHorizontalIntervals(obstacles, minX, maxX);
  const free = [];
  let cursor = minX;
  for (const obs of merged) {
    if (obs.left > cursor) {
      free.push({ left: cursor, right: obs.left, width: obs.left - cursor });
    }
    if (obs.right > cursor) cursor = obs.right;
  }
  if (maxX > cursor) {
    free.push({ left: cursor, right: maxX, width: maxX - cursor });
  }
  return free;
}

/**
 * Pure, DOM-free layout solver for the top-right docked Mixtape status pill.
 *
 * Layer 1 (`reservedSlotAvailable === true`): reserves flex space inside `<header>` via
 * `[data-mixtape-dock-slot="1"]::after` so header children (`<nav>`, `Skills`, `Pin`) reflow
 * left cleanly without React DOM mutation, while still clearing external fixed obstacles.
 *
 * Layer 2 (`reservedSlotAvailable === false`): computes exact free horizontal intervals across
 * ALL visible header and external obstacles (no `nav` or `barCenter` blind spots) and picks the
 * rightmost gap fitting `full` -> `compact` -> `micro`, clamping `maxWidth` so the pill never
 * paints over any obstacle.
 */
export function computeDockPillLayout({
  viewportWidth = 1280,
  barRect = null,
  headerPadRight = 12,
  headerBorderRight = 0,
  reservedSlotAvailable = false,
  headerContentMinWidth = 0,
  pillWidths = { full: 132, compact: 64, micro: 36 },
  externalObstacles = [],
  headerObstacles = [],
  fallbackInset = 16,
  pillHeight = 26,
  gap = 8,
} = {}) {
  const vw = Math.max(240, Math.round(Number(viewportWidth) || 1280));
  const pH = Math.max(20, Math.round(Number(pillHeight) || 26));
  const g = Math.max(4, Math.round(Number(gap) || 8));

  const hasBar = Boolean(barRect && Number(barRect.width) > 0 && Number(barRect.height) > 0);
  const barLeft = hasBar ? Math.max(0, Number(barRect.left) || 0) : 0;
  const barRight = hasBar ? Math.min(vw, Number(barRect.right) || vw) : vw;
  const barTop = hasBar ? Math.max(0, Number(barRect.top) || 0) : 0;
  const barHeight = hasBar ? Math.max(24, Number(barRect.height) || 52) : 52;
  const barWidth = Math.max(1, barRight - barLeft);
  const top = Math.max(4, Math.round(barTop + (barHeight - pH) / 2));

  const wFull = Math.max(48, Math.ceil(Number(pillWidths && pillWidths.full) || 132));
  const wCompact = Math.max(36, Math.min(wFull, Math.ceil(Number(pillWidths && pillWidths.compact) || 64)));
  const wMicro = Math.max(28, Math.min(wCompact, Math.ceil(Number(pillWidths && pillWidths.micro) || 36)));
  const modeWidths = [
    ["full", wFull],
    ["compact", wCompact],
    ["micro", wMicro],
  ];

  const padR = Math.max(0, Number(headerPadRight) || 0);
  const borderR = Math.max(0, Number(headerBorderRight) || 0);
  const contentMinW = Math.max(0, Number(headerContentMinWidth) || 0);

  if (reservedSlotAvailable && hasBar) {
    const slotRight = Math.max(barLeft + wMicro, barRight - borderR - padR);
    const extFree = computeFreeIntervals(barLeft, slotRight, externalObstacles);

    // Find rightmost external-free span that can host at least the micro pill.
    let targetSpan = null;
    for (let i = extFree.length - 1; i >= 0; i--) {
      const iv = extFree[i];
      const rightMargin = iv.right < slotRight ? g : 0;
      const leftMargin = iv.left > barLeft ? g : 0;
      const usable = iv.right - rightMargin - (iv.left + leftMargin);
      if (usable >= wMicro) {
        targetSpan = { left: iv.left + leftMargin, right: iv.right - rightMargin, usable };
        break;
      }
    }

    if (targetSpan) {
      const pillRightEdge = targetSpan.right;
      const extraShift = Math.max(0, slotRight - pillRightEdge);
      const maxReserve = Math.floor(Math.max(0, slotRight - barLeft) * 0.45);
      // Available width for the pill after respecting header's unconstrained content width.
      const availForPill = Math.min(targetSpan.usable, pillRightEdge - barLeft - contentMinW);

      let chosenMode = "micro";
      let chosenW = wMicro;
      for (const [m, w] of modeWidths) {
        if (availForPill >= w + g && w + extraShift + g <= maxReserve) {
          chosenMode = m;
          chosenW = w;
          break;
        }
      }

      const reserveWidth = Math.min(maxReserve, Math.ceil(chosenW + extraShift + g));
      if (reserveWidth >= wMicro) {
        return {
          mode: chosenMode,
          reserveWidth,
          rightEdge: Math.round(pillRightEdge),
          top,
          useFlexSlot: true,
          maxWidth: Math.max(wMicro, Math.floor(targetSpan.usable)),
        };
      }
    }
  }

  // Layer 2: Fixed-obstacle interval fallback.
  const maxInset = Math.max(12, Math.floor(barWidth * 0.4));
  const effInset = Math.max(8, Math.min(Number(fallbackInset) || 12, maxInset));
  const spanLeft = barLeft + 8;
  const spanRight = Math.max(spanLeft + wMicro, barRight - effInset);

  const allObstacles = [
    ...(Array.isArray(externalObstacles) ? externalObstacles : []),
    ...(Array.isArray(headerObstacles) ? headerObstacles : []),
  ];
  const freeIntervals = computeFreeIntervals(spanLeft, spanRight, allObstacles);

  for (const [m, w] of modeWidths) {
    for (let i = freeIntervals.length - 1; i >= 0; i--) {
      const iv = freeIntervals[i];
      const leftMargin = iv.left > spanLeft ? g : 0;
      const rightMargin = iv.right < spanRight ? g : 0;
      const usable = iv.right - rightMargin - (iv.left + leftMargin);
      if (usable >= w) {
        return {
          mode: m,
          reserveWidth: 0,
          rightEdge: Math.round(iv.right - rightMargin),
          top,
          useFlexSlot: false,
          maxWidth: Math.floor(usable),
        };
      }
    }
  }

  // Ultra-cramped fallback: pick the widest free interval (tie-break rightmost) and clamp.
  let best = null;
  for (const iv of freeIntervals) {
    const leftMargin = iv.left > spanLeft ? g : 0;
    const rightMargin = iv.right < spanRight ? g : 0;
    const usable = iv.right - rightMargin - (iv.left + leftMargin);
    if (usable > 0 && (!best || usable >= best.usable)) {
      best = { rightEdge: iv.right - rightMargin, usable };
    }
  }

  if (best) {
    return {
      mode: "micro",
      reserveWidth: 0,
      rightEdge: Math.round(best.rightEdge),
      top,
      useFlexSlot: false,
      maxWidth: Math.max(24, Math.floor(best.usable)),
    };
  }

  return {
    mode: "micro",
    reserveWidth: 0,
    rightEdge: Math.round(spanRight),
    top,
    useFlexSlot: false,
    maxWidth: wMicro,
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
