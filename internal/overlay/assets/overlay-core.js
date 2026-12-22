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

export const WORKSTREAM_PHASE_LABELS = {
  working: "Working",
  ready_for_review: "Ready for review",
  merged_awaiting_deploy: "Merged — awaiting deploy",
  blocked: "Blocked",
  done: "Done",
};

export const BLOCKER_KIND_LABELS = {
  approval_request: "Approval",
  user_input_request: "Input requested",
  secret_request: "Secret requested",
  link_request: "Link requested",
  workflow_wait: "Workflow wait",
  assistant_question: "Question",
  board_md_waiting: "Waiting on you",
};

export const CHECKS_STATE_LABELS = {
  passing: "CI passing",
  failing: "CI failing",
  pending: "CI pending",
  unknown: "",
};

const MAX_BOARD_ID_BYTES = 160;
const MAX_ATTACHMENT_ID_BYTES = 128;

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

    // Live Work Board
    getBoard: () => request("/board"),
    runBoardAction: (action) => request("/board/action", { method: "POST", json: action }),
    getBoardPreviewGrant: (file) => request(`/board/preview-grant/${enc(file)}`),
  };
}

// ---------------------------------------------------------------------------
// Live Work Board pure helpers (zero DOM, ES2022 / QuickJS-safe)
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
 * Mirrors `mixtape_core::board::is_valid_attachment_id`: safe preview attachment stem.
 */
export function isValidAttachmentId(raw) {
  if (typeof raw !== "string") return false;
  if (!raw || raw.length > MAX_ATTACHMENT_ID_BYTES || raw.startsWith("-")) return false;
  return /^[A-Za-z0-9_-]+$/.test(raw);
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
 * Returns ordered candidate `<attachment_id>.<ext>` filenames for a `BoardPreviewRef`.
 */
export function previewFileCandidates(preview) {
  if (!preview || typeof preview !== "object") return [];
  const id = typeof preview.attachment_id === "string" ? preview.attachment_id.trim() : "";
  if (!isValidAttachmentId(id)) return [];
  const kind = String(preview.kind || "").toLowerCase();
  if (kind === "html_render") return [`${id}.html`];
  if (kind === "image") {
    const mime = String(preview.mime_type || "").toLowerCase().trim();
    if (mime === "image/png") return [`${id}.png`];
    if (mime === "image/jpeg" || mime === "image/jpg") return [`${id}.jpg`, `${id}.jpeg`];
    if (mime === "image/webp") return [`${id}.webp`];
    return [`${id}.png`, `${id}.jpg`, `${id}.jpeg`, `${id}.webp`];
  }
  return [];
}

/**
 * Returns the primary `<attachment_id>.<ext>` filename for a `BoardPreviewRef`, or `""`.
 */
export function previewFileName(preview) {
  return previewFileCandidates(preview)[0] || "";
}

const PREVIEW_GRANT_PATH_RE =
  /^\/__mixtape__\/board-preview\/~[0-9]+\.[A-Za-z0-9_-]+\/[A-Za-z0-9_-]+\.(?:html|png|jpe?g|webp)$/;

/**
 * Extracts the HTTP(S) loopback origin (e.g. `http://127.0.0.1:47391`) from an overlay API base URL.
 */
export function resolvePreviewOrigin(apiBaseUrl) {
  if (!apiBaseUrl || typeof apiBaseUrl !== "string") return "";
  try {
    const parts = parseUrlParts(apiBaseUrl.trim());
    const origin = parts && typeof parts.origin === "string" ? parts.origin : "";
    return origin.startsWith("http://") || origin.startsWith("https://") ? origin : "";
  } catch {
    return "";
  }
}

/**
 * Combines the overlay origin with a server-minted preview grant path (`/__mixtape__/board-preview/~...`).
 * Rejects any unexpected path, traversal, whitespace, or scheme injection.
 */
export function buildPreviewGrantUrl(apiBaseUrl, grantPath) {
  if (typeof grantPath !== "string") return "";
  const trimmed = grantPath.trim();
  if (!PREVIEW_GRANT_PATH_RE.test(trimmed)) {
    return "";
  }
  const origin = resolvePreviewOrigin(apiBaseUrl);
  return origin ? `${origin}${trimmed}` : trimmed;
}

/**
 * Parses an ISO-8601 timestamp or Unix epoch (seconds or ms) into epoch milliseconds, or `null`.
 */
export function parseBoardTimestampMs(raw) {
  if (raw === undefined || raw === null || raw === "") return null;
  if (typeof raw === "number") {
    if (!Number.isFinite(raw) || raw <= 0) return null;
    return raw < 1e12 ? raw * 1000 : raw;
  }
  const str = String(raw).trim();
  if (!str) return null;
  if (/^\d+$/.test(str)) {
    const n = Number(str);
    if (!Number.isFinite(n) || n <= 0) return null;
    return n < 1e12 ? n * 1000 : n;
  }
  const parsed = Date.parse(str);
  return Number.isFinite(parsed) ? parsed : null;
}

/**
 * Formats an ISO-8601 timestamp or Unix epoch into a compact relative time (`just now`, `3m ago`, `2h ago`, `4d ago`).
 */
export function formatRelativeTime(raw, nowMs = Date.now()) {
  const ts = parseBoardTimestampMs(raw);
  if (ts === null) return "";
  const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
  if (diffSec < 45) return "just now";
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return `${mins}m ago`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return `${hours}h ago`;
  const days = Math.floor(hours / 24);
  if (days < 30) return `${days}d ago`;
  const months = Math.floor(days / 30);
  return `${months}mo ago`;
}

export function blockerKindLabel(kind) {
  return BLOCKER_KIND_LABELS[kind] || "Needs you";
}

export function workstreamPhaseLabel(phase) {
  return WORKSTREAM_PHASE_LABELS[phase] || "Working";
}

export function checksStateLabel(state) {
  return CHECKS_STATE_LABELS[String(state || "").toLowerCase()] || "";
}

/**
 * Invariant: `Merged != Done`. Only `"done"` counts as Done; `"merged_awaiting_deploy"` is NOT done.
 */
export function isWorkstreamDone(phase) {
  return phase === "done";
}

/**
 * Formats subagent rollup counts as quiet inline text (`"3 running"`, `"2 running · 1 failed"`),
 * returning `""` when nothing is running or failed.
 */
export function formatSubagentRollup(counts) {
  if (!counts || typeof counts !== "object") return "";
  const running = Math.max(0, Number(counts.running || 0));
  const failed = Math.max(0, Number(counts.failed || 0));
  const parts = [];
  if (running > 0) parts.push(`${running} running`);
  if (failed > 0) parts.push(`${failed} failed`);
  return parts.join(" · ");
}

/**
 * Pure deterministic sort for `waiting_on_you`:
 * 1. `source_priority` descending
 * 2. `updated_at` descending (newest first; missing last)
 * 3. `id` ascending
 */
export function sortBoardNeeds(waitingOnYou) {
  const list = Array.isArray(waitingOnYou) ? [...waitingOnYou] : [];
  return list.sort((a, b) => {
    const pa = Number((a && a.source_priority) || 0);
    const pb = Number((b && b.source_priority) || 0);
    if (pb !== pa) return pb - pa;

    const ta = parseBoardTimestampMs(a && a.updated_at);
    const tb = parseBoardTimestampMs(b && b.updated_at);
    if (ta !== null || tb !== null) {
      if (ta === null) return 1;
      if (tb === null) return -1;
      if (tb !== ta) return tb - ta;
    } else {
      const sa = String((a && a.updated_at) || "");
      const sb = String((b && b.updated_at) || "");
      if (sb !== sa) return sb.localeCompare(sa);
    }

    return String((a && a.id) || "").localeCompare(String((b && b.id) || ""));
  });
}

/**
 * Builds the allowlisted `BoardAction` payload for a CLI-replyable `BoardNeedItem`.
 */
export function buildNeedAction(need, rawText) {
  const text = String(rawText || "").trim();
  if (!need || !text) return null;
  if (
    need.kind === "workflow_wait" &&
    isValidBoardId(need.workflow_run_id) &&
    isValidBoardId(need.workflow_wait_name)
  ) {
    return {
      type: "signal_workflow",
      run_id: need.workflow_run_id,
      wait_name: need.workflow_wait_name,
      value_json: JSON.stringify(text),
    };
  }
  if (!isValidBoardId(need.thread_id)) return null;
  return {
    type: "reply_thread",
    thread_id: need.thread_id,
    message: text,
  };
}

function normalizeFilterKey(value) {
  return String(value || "").trim().toLowerCase();
}

function projectMatchesFilter(project, filterKey) {
  if (!filterKey || filterKey === "all") return true;
  if (!project) return false;
  return (
    normalizeFilterKey(project.project_id) === filterKey ||
    normalizeFilterKey(project.title) === filterKey ||
    normalizeFilterKey(project.repo_name) === filterKey
  );
}

export function findMatchingThread(ws, threads) {
  if (!ws || !Array.isArray(threads) || !threads.length) return null;
  const ref = String(ws.thread_ref || "").trim();
  if (ref) {
    const exact = threads.find((t) => t && t.thread_id === ref);
    if (exact) return exact;
    const byPrefix = threads.find((t) => t && typeof t.thread_id === "string" && t.thread_id.startsWith(ref));
    if (byPrefix) return byPrefix;
  }
  const branch = String(ws.branch || "").trim();
  if (branch) {
    const byBranch = threads.find(
      (t) =>
        (!ws.project_id || t.project_id === ws.project_id) &&
        String(t.branch || "").trim() === branch,
    );
    if (byBranch) return byBranch;
  }
  if (ws.pr_number) {
    const byPr = threads.find(
      (t) =>
        Array.isArray(t.pull_requests) &&
        t.pull_requests.some((pr) => Number(pr.number) === Number(ws.pr_number)),
    );
    if (byPr) return byPr;
  }
  return null;
}

function primaryPrOf(prs, fallbackNumber = null, fallbackUrl = null) {
  const list = Array.isArray(prs) ? prs : [];
  const chosen =
    (fallbackNumber && list.find((p) => Number(p.number) === Number(fallbackNumber))) ||
    list.find((p) => p.state === "open") ||
    list.find((p) => p.state === "merged") ||
    list[0] ||
    null;
  if (chosen) {
    return {
      number: Number(chosen.number || fallbackNumber || 0) || null,
      url: safeHttpUrl(chosen.url || fallbackUrl || ""),
      title: chosen.title || "",
      state: chosen.state || "open",
      is_draft: Boolean(chosen.is_draft),
      checks_state: chosen.checks_state || "unknown",
      review_decision: chosen.review_decision || null,
      head_branch: chosen.head_branch || null,
    };
  }
  if (fallbackNumber || fallbackUrl) {
    return {
      number: Number(fallbackNumber || 0) || null,
      url: safeHttpUrl(fallbackUrl || ""),
      title: "",
      state: "open",
      is_draft: false,
      checks_state: "unknown",
      review_decision: null,
      head_branch: null,
    };
  }
  return null;
}

/**
 * Returns `true` when a thread (or raw timestamp string) has an active future snooze
 * (`snoozed_until > nowMs`). Expired snoozes, empty strings, and invalid dates return `false`.
 */
export function isActivelySnoozed(thread, nowMs = Date.now()) {
  const raw =
    thread && typeof thread === "object"
      ? thread.snoozed_until
      : typeof thread === "string"
        ? thread
        : null;
  if (typeof raw !== "string") return false;
  const trimmed = raw.trim();
  if (!trimmed) return false;
  const ts = Date.parse(trimmed);
  return Number.isFinite(ts) && ts > nowMs;
}

function inferThreadPhase(thread, nowMs = Date.now()) {
  if (!thread || typeof thread !== "object") return null;
  if (isActivelySnoozed(thread, nowMs)) return null;
  const status = String(thread.status || "idle").toLowerCase();
  if (status === "archived") return null;
  const prs = Array.isArray(thread.pull_requests) ? thread.pull_requests : [];
  const hasMergedPr = prs.some((p) => p && p.state === "merged");
  const hasOpenPr = prs.some((p) => p && p.state === "open");
  const hasRunningSubagents = Number((thread.subagent_counts && thread.subagent_counts.running) || 0) > 0;
  if (hasMergedPr && (thread.unsettled || status !== "completed")) {
    return "merged_awaiting_deploy";
  }
  if (
    status === "active" ||
    status === "waiting" ||
    status === "waiting_for_children" ||
    hasRunningSubagents ||
    status === "failed"
  ) {
    return "working";
  }
  if (hasOpenPr && (status === "idle" || status === "completed" || status === "waiting_on_you")) {
    return "ready_for_review";
  }
  if (status === "waiting_on_you" || thread.unsettled) {
    return "working";
  }
  if (status === "completed") {
    return "done";
  }
  return null;
}

/**
 * Pure view-model builder for `MachineBoardReport`.
 *
 * Groups work cleanly by phase while strictly honoring `Merged != Done`:
 * `merged_awaiting_deploy` is ALWAYS placed in `groups.mergedAwaitingDeploy`, never `groups.done`.
 */
export function groupBoardWork(board, { projectFilter = "all", nowMs = Date.now() } = {}) {
  const safe = board && typeof board === "object" ? board : {};
  const filterKey = normalizeFilterKey(projectFilter || "all");
  const envId = typeof safe.environment_id === "string" ? safe.environment_id : "";

  const projectsList = Array.isArray(safe.projects) ? safe.projects : [];
  const projectById = new Map();
  for (const p of projectsList) {
    if (p && p.project_id) projectById.set(p.project_id, p);
  }
  const projectTitleFor = (projectId, fallback = "") => {
    const proj = projectById.get(projectId);
    return (proj && (proj.title || proj.repo_name)) || fallback || projectId || "Workspace";
  };

  const threads = Array.isArray(safe.threads) ? safe.threads : [];
  const threadById = new Map();
  const snoozedThreadIds = new Set();
  for (const t of threads) {
    if (t && t.thread_id) {
      threadById.set(t.thread_id, t);
      if (isActivelySnoozed(t, nowMs)) {
        snoozedThreadIds.add(t.thread_id);
      }
    }
  }

  const selectedProj =
    filterKey === "all"
      ? null
      : projectsList.find((p) => projectMatchesFilter(p, filterKey)) || null;
  const selectedProjTitleKey = selectedProj ? normalizeFilterKey(selectedProj.title) : "";
  const selectedProjRepoKey = selectedProj ? normalizeFilterKey(selectedProj.repo_name) : "";

  const allNeeds = sortBoardNeeds(safe.waiting_on_you).filter(
    (n) => !(n && n.thread_id && snoozedThreadIds.has(n.thread_id)),
  );
  const waitingOnYou =
    filterKey === "all"
      ? allNeeds
      : allNeeds.filter((n) => {
          const t = n && n.thread_id ? threadById.get(n.thread_id) : null;
          const p = t ? projectById.get(t.project_id) : null;
          const needProjKey = normalizeFilterKey(n && n.project_title);
          return (
            needProjKey === filterKey ||
            (needProjKey && (needProjKey === selectedProjTitleKey || needProjKey === selectedProjRepoKey)) ||
            projectMatchesFilter(p, filterKey)
          );
        });

  const working = [];
  const readyForReview = [];
  const mergedAwaitingDeploy = [];
  const done = [];
  const claimedThreadIds = new Set();

  const workstreams = Array.isArray(safe.workstreams) ? safe.workstreams : [];
  for (const ws of workstreams) {
    if (!ws || typeof ws !== "object") continue;
    const proj = projectById.get(ws.project_id) || {
      project_id: ws.project_id || "",
      title: ws.project_id || "",
      repo_name: ws.project_id || "",
    };
    if (!projectMatchesFilter(proj, filterKey)) continue;

    const linked = findMatchingThread(ws, threads);
    if (linked) claimedThreadIds.add(linked.thread_id);

    const phase = String(ws.phase || "working").toLowerCase();
    const pr = primaryPrOf(linked && linked.pull_requests, ws.pr_number, ws.pr_url);
    const item = {
      key: `ws:${ws.project_id || ""}:${ws.id || ws.title}`,
      source: "workstream",
      id: ws.id || "",
      projectId: ws.project_id || (linked && linked.project_id) || "",
      projectTitle: projectTitleFor(ws.project_id || (linked && linked.project_id) || ""),
      title: ws.title || (linked && linked.title) || ws.id || "Workstream",
      phase,
      isBlocked: phase === "blocked",
      isFailed: Boolean(linked && linked.status === "failed"),
      status: (linked && linked.status) || (phase === "blocked" ? "waiting_on_you" : "active"),
      branch: ws.branch || (linked && linked.branch) || (pr && pr.head_branch) || "",
      threadId: (linked && linked.thread_id) || (isValidBoardId(ws.thread_ref) ? ws.thread_ref : ""),
      environmentId: envId,
      pr,
      subagentCounts: (linked && linked.subagent_counts) || { running: 0, completed: 0, failed: 0, total: 0 },
      previews: Array.isArray(linked && linked.previews) ? linked.previews : [],
      snippet: ws.notes || (linked && linked.last_assistant_snippet) || "",
      verification: ws.verification || "",
      reviewStatus: ws.review_status || "",
      ownedPaths: ws.owned_paths || "",
      updatedAt: (linked && linked.updated_at) || "",
    };

    if (phase === "merged_awaiting_deploy") {
      mergedAwaitingDeploy.push(item);
    } else if (phase === "ready_for_review") {
      readyForReview.push(item);
    } else if (isWorkstreamDone(phase)) {
      done.push({
        key: item.key,
        id: item.id,
        projectId: item.projectId,
        projectTitle: item.projectTitle,
        title: item.title,
        prNumber: pr && pr.number,
        prUrl: (pr && pr.url) || "",
        prOrCommit: pr && pr.number ? `PR #${pr.number}` : "",
        notes: item.snippet,
        completedAt: item.updatedAt,
        threadId: item.threadId,
        environmentId: envId,
      });
    } else {
      working.push(item);
    }
  }

  for (const t of threads) {
    if (!t || !t.thread_id || claimedThreadIds.has(t.thread_id)) continue;
    if (isActivelySnoozed(t, nowMs)) continue;
    // Roll up child subagent threads into their parent unless they failed or need attention.
    if (
      t.parent_thread_id &&
      threadById.has(t.parent_thread_id) &&
      t.relationship === "subagent" &&
      t.status !== "failed" &&
      t.status !== "waiting_on_you"
    ) {
      continue;
    }
    const proj = projectById.get(t.project_id) || {
      project_id: t.project_id || "",
      title: t.project_id || "",
      repo_name: t.project_id || "",
    };
    if (!projectMatchesFilter(proj, filterKey)) continue;

    const phase = inferThreadPhase(t, nowMs);
    if (!phase) continue;

    const pr = primaryPrOf(t.pull_requests);
    const item = {
      key: `thread:${t.thread_id}`,
      source: "thread",
      id: "",
      projectId: t.project_id || "",
      projectTitle: projectTitleFor(t.project_id),
      title: t.title || t.thread_id,
      phase,
      isBlocked: t.status === "waiting_on_you",
      isFailed: t.status === "failed",
      status: t.status || "idle",
      branch: t.branch || (pr && pr.head_branch) || "",
      threadId: t.thread_id,
      environmentId: envId,
      pr,
      subagentCounts: t.subagent_counts || { running: 0, completed: 0, failed: 0, total: 0 },
      previews: Array.isArray(t.previews) ? t.previews : [],
      snippet: t.last_assistant_snippet || "",
      verification: "",
      reviewStatus: (pr && pr.review_decision) || "",
      ownedPaths: "",
      updatedAt: t.updated_at || "",
    };

    if (phase === "merged_awaiting_deploy") {
      mergedAwaitingDeploy.push(item);
    } else if (phase === "ready_for_review") {
      readyForReview.push(item);
    } else if (isWorkstreamDone(phase)) {
      done.push({
        key: item.key,
        id: "",
        projectId: item.projectId,
        projectTitle: item.projectTitle,
        title: item.title,
        prNumber: pr && pr.number,
        prUrl: (pr && pr.url) || "",
        prOrCommit: pr && pr.number ? `PR #${pr.number}` : "",
        notes: item.snippet,
        completedAt: item.updatedAt,
        threadId: item.threadId,
        environmentId: envId,
      });
    } else {
      working.push(item);
    }
  }

  const recentDone = Array.isArray(safe.recent_done) ? safe.recent_done : [];
  for (const d of recentDone) {
    if (!d || typeof d !== "object") continue;
    const proj = projectById.get(d.project_id) || {
      project_id: d.project_id || "",
      title: d.project_id || "",
      repo_name: d.project_id || "",
    };
    if (!projectMatchesFilter(proj, filterKey)) continue;
    done.push({
      key: `done:${d.project_id || ""}:${d.id || d.title}`,
      id: d.id || "",
      projectId: d.project_id || "",
      projectTitle: projectTitleFor(d.project_id),
      title: d.title || d.id || "Completed",
      prNumber: d.pr_number || null,
      prUrl: safeHttpUrl(d.pr_url || ""),
      prOrCommit: d.pr_or_commit || (d.pr_number ? `PR #${d.pr_number}` : ""),
      notes: d.notes || "",
      completedAt: d.completed_at || "",
      threadId: "",
      environmentId: envId,
    });
  }

  // Sort working items: failed/blocked first, then active/waiting/running subagents, then most recently updated.
  const workRank = (it) => {
    if (it.isFailed) return 0;
    if (it.isBlocked) return 1;
    const st = String(it.status || "").toLowerCase();
    if (
      st === "active" ||
      st === "waiting" ||
      st === "waiting_for_children" ||
      Number((it.subagentCounts && it.subagentCounts.running) || 0) > 0
    ) {
      return 2;
    }
    return 3;
  };
  const byUpdatedDesc = (a, b) => {
    const ta = parseBoardTimestampMs(a.updatedAt) || 0;
    const tb = parseBoardTimestampMs(b.updatedAt) || 0;
    return tb - ta || a.title.localeCompare(b.title);
  };
  working.sort((a, b) => workRank(a) - workRank(b) || byUpdatedDesc(a, b));
  readyForReview.sort(byUpdatedDesc);
  mergedAwaitingDeploy.sort(byUpdatedDesc);

  // Build project filter pills from projects + any project titles appearing in needs.
  const projectFilters = [];
  const seenFilterKeys = new Set();
  for (const p of projectsList) {
    const title = p.title || p.repo_name || p.project_id;
    const key = normalizeFilterKey(p.project_id || title);
    if (!key || seenFilterKeys.has(key)) continue;
    seenFilterKeys.add(key);
    projectFilters.push({
      id: p.project_id || title,
      title,
      repoName: p.repo_name || title,
      hasBoardMd: Boolean(p.has_board_md),
    });
  }

  return {
    machineName: safe.machine_name || "This machine",
    environmentId: envId,
    collectedAt: Number(safe.collected_at || 0),
    totalNeedsCount: allNeeds.length,
    waitingOnYou,
    projectFilters,
    groups: {
      working,
      readyForReview,
      mergedAwaitingDeploy,
      done,
    },
    hasAnyWork:
      working.length > 0 ||
      readyForReview.length > 0 ||
      mergedAwaitingDeploy.length > 0 ||
      done.length > 0,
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
