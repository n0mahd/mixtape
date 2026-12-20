// Standalone Mixtape GPUI Overlay & Docked Panel Mod for Herdr Desktop (`mods/mixtape-overlay/`).
//
// Shares `./overlay-core.js` (single source of truth with T3 Code's overlay) and discovers the
// running local overlay daemon via `<home>/.local/state/mixtape-client/run/overlay-session.json`.
// Zero `globalThis` top-level side effects so Herdr hot-reloads cleanly on save.

import { View, div, image, PathBuilder, Background } from "gpui-kit";
import { h_flex, v_flex, ScrollHandle, Input, InputState, TextView } from "gpui-base";
import {
  checking,
  closeOverlay,
  exec,
  focused,
  home,
  layout,
  props,
  readTextFile,
  theme,
  window as appWindow,
} from "herdr";
import {
  ALL_TABS,
  MEMORY_KINDS,
  applyReviewBringInLocally,
  cleanReviewHow,
  computeAttentionCount,
  computeStatusState,
  computeVisibleTabs,
  createOverlayCache,
  createOverlayClient,
  defaultStatus,
  discoverProjects,
  extractHubPath,
  filterArtifacts,
  filterHooks,
  filterInstructions,
  filterMcpServers,
  filterMemory,
  filterSkills,
  filterSubagents,
  formatSize,
  normalizeSkillPlacement,
  parseOverlaySession,
  resolveAgents,
  reviewItemHubPath,
  reviewKindLabel,
  safeHttpUrl,
  skillScopeLabel,
  statusLabel,
  summarizeSkillAgents,
} from "./overlay-core.js";

const BRAND_STRIPES = ["#FF4436", "#FF8A1F", "#FFB800", "#3DBE7A", "#3EC6E0"];
const REVIEW_TAB = { id: "review", label: "Review", color: "#FFB800" };
const SESSION_REL = ".local/state/mixtape-client/run/overlay-session.json";
const POLL_CONNECTED_MS = 30_000;
const POLL_OFFLINE_MS = 60_000;

function rectPath() {
  return PathBuilder.fill()
    .move_to("0%", "0%")
    .line_to("100%", "0%")
    .line_to("100%", "100%")
    .line_to("0%", "100%")
    .close()
    .build();
}

function luminance(hex) {
  if (typeof hex !== "string" || !/^#[0-9a-f]{6}/i.test(hex)) return 0.05;
  const lin = (i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * lin(1) + 0.7152 * lin(3) + 0.0722 * lin(5);
}

function palette(t) {
  const dark = luminance(t?.chrome ?? t?.background ?? "#19191E") < 0.35;
  if (dark) {
    return {
      dark: true,
      ground: t?.canvas ?? "#0D0C10",
      plate: t?.chrome ?? "#19191E",
      surface: t?.surface ?? "#18171D",
      surfaceHead: "#1F1E25",
      hair: "#2B2930",
      well: "#09080C",
      wellBorder: "#34333D",
      wellShade: "#00000066",
      bevel: "#FFF4DC14",
      keyBg: "#2A2A32",
      keyHover: "#33333D",
      keyActive: "#16161B",
      keyBorder: "#383742",
      keyBorderHover: "#4C4B59",
      keySkirt: "#09090B",
      keyShadeFrom: "#00000000",
      keyShadeTo: "#0000002A",
      primaryBg: "#FFF7E6",
      primaryHover: "#FFFFFF",
      primaryActive: "#EBDDC0",
      primaryFg: "#0A0A0C",
      primaryBorder: "#FFF4DC",
      primarySkirt: "#09090B",
      primaryBevel: "#FFFFFFCC",
      primaryShadeFrom: "#17171A00",
      primaryShadeTo: "#17171A18",
      ink: t?.foreground ?? "#EDEAE4",
      inkSoft: "#CBC6CF",
      muted: t?.muted ?? "#A29DAA",
      dim: t?.dim ?? "#8A8596",
      accent: t?.accent ?? "#3EC6E0",
      accentBg: "#14272D",
      accentBorder: "#255866",
      ok: "#6EE2A3",
      okBg: "#12261C",
      okBorder: "#24573D",
      warn: "#FFCB47",
      warnBg: "#29210B",
      warnBorder: "#6E5210",
      err: "#FF9C94",
      errBg: "#2A1516",
      errBorder: "#6E2E2B",
      switchOn: "#3DBE7A",
      switchOff: "#2B2A34",
      thumb: "#FFFDF9",
      stripes: BRAND_STRIPES,
    };
  }
  return {
    dark: false,
    ground: t?.canvas ?? "#F5F2EB",
    plate: t?.chrome ?? "#E8E6E0",
    surface: t?.surface ?? "#FFFFFF",
    surfaceHead: "#FAF7F0",
    hair: "#E4E0D7",
    well: "#EAE5DA",
    wellBorder: "#B5B2AA",
    wellShade: "#17171A1A",
    bevel: "#FFFFFFCC",
    keyBg: "#F8F7F4",
    keyHover: "#FFFFFF",
    keyActive: "#E2E0D9",
    keyBorder: "#B5B2AA",
    keyBorderHover: "#9C988F",
    keySkirt: "#9D9A91",
    keyShadeFrom: "#17171A00",
    keyShadeTo: "#17171A14",
    primaryBg: "#28272E",
    primaryHover: "#35343D",
    primaryActive: "#16161A",
    primaryFg: "#FFF4DC",
    primaryBorder: "#121114",
    primarySkirt: "#070709",
    primaryBevel: "#FFFFFF2E",
    primaryShadeFrom: "#00000000",
    primaryShadeTo: "#00000048",
    ink: t?.foreground ?? "#17171A",
    inkSoft: "#3B3842",
    muted: t?.muted ?? "#5C5866",
    dim: t?.dim ?? "#635F6E",
    accent: t?.accent ?? "#1A6F82",
    accentBg: "#E3EFF1",
    accentBorder: "#9BC4CC",
    ok: "#165935",
    okBg: "#E3F4EB",
    okBorder: "#8FC9AA",
    warn: "#7A4D00",
    warnBg: "#FBF2D9",
    warnBorder: "#D9B35C",
    err: "#8E1B13",
    errBg: "#F9E8E6",
    errBorder: "#E0A39E",
    switchOn: "#3DBE7A",
    switchOff: "#CEC9BE",
    thumb: "#FFFFFF",
    stripes: BRAND_STRIPES,
  };
}

function gradLayer(from, to, angle = 180) {
  return globalThis.window
    .paint_path(
      rectPath(),
      Background.linear_gradient(angle, from, to).color_space("srgb"),
    )
    .absolute()
    .inset_0();
}

function trimBar(P, h = 3) {
  return h_flex()
    .w_full()
    .h(h)
    .flex_none()
    .children(P.stripes.map((color) => div().flex_1().h_full().bg(color)));
}

function keycap(P, id, label, opts = {}) {
  const primary = Boolean(opts.primary);
  const r = opts.rounded ?? 4;
  const bg = primary ? P.primaryBg : (opts.bg ?? P.keyBg);
  const hoverBg = primary ? P.primaryHover : (opts.hoverBg ?? P.keyHover);
  const activeBg = primary ? P.primaryActive : P.keyActive;
  const border = primary ? P.primaryBorder : (opts.border ?? P.keyBorder);
  const hoverBorder = primary ? P.primaryBorder : P.keyBorderHover;
  const fg = primary ? P.primaryFg : (opts.fg ?? P.ink);
  const skirt = primary ? P.primarySkirt : P.keySkirt;
  const bevel = primary ? P.primaryBevel : P.bevel;
  const shadeFrom = primary ? P.primaryShadeFrom : P.keyShadeFrom;
  const shadeTo = primary ? P.primaryShadeTo : P.keyShadeTo;
  const disabled = Boolean(opts.disabled);

  let wrap = div()
    .id(id)
    .flex()
    .flex_col()
    .flex_none()
    .h(opts.h ?? 26)
    .rounded(r + 1)
    .bg(skirt)
    .pb(2)
    .when(disabled, (d) => d.opacity(0.5))
    .when(!disabled, (d) => d.cursor_pointer())
    .on_mouse_down("left", (_e, cx) => cx.stop_propagation());

  if (opts.w !== undefined) wrap = wrap.w(opts.w);
  if (opts.tooltip) wrap = wrap.tooltip(opts.tooltip);
  if (opts.ariaLabel) wrap = wrap.accessibility_label(opts.ariaLabel);
  if (!disabled && opts.onClick) {
    wrap = wrap.on_click((e, cx) => {
      cx.stop_propagation();
      opts.onClick(e, cx);
    });
  }

  let face = h_flex()
    .id(`${id}-face`)
    .relative()
    .overflow_hidden()
    .flex_1()
    .min_h(0)
    .px(opts.px ?? 9)
    .gap(5)
    .items_center()
    .justify_center()
    .rounded(r)
    .bg(bg)
    .border_1()
    .border_color(border)
    .text_size(opts.textSize ?? 11.5)
    .font_semibold()
    .text_color(fg)
    .when(!disabled, (d) =>
      d
        .hover((s) => s.bg(hoverBg).border_color(hoverBorder))
        .active((s) => s.bg(activeBg).pt(1)),
    );

  if (opts.w !== undefined) face = face.w_full();

  return wrap.child(
    face
      .child(gradLayer(shadeFrom, shadeTo, 180))
      .child(div().absolute().top(0).left(0).right(0).h(1).bg(bevel))
      .child(div().relative().child(label)),
  );
}

function well(P, child, opts = {}) {
  let el = h_flex()
    .relative()
    .overflow_hidden()
    .items_center()
    .rounded(opts.rounded ?? 6)
    .bg(P.well)
    .border_1()
    .border_color(P.wellBorder);

  if (opts.h !== undefined) el = el.h(opts.h);
  if (opts.px !== undefined) el = el.px(opts.px);
  if (opts.py !== undefined) el = el.py(opts.py);
  if (opts.flex1) el = el.flex_1().min_w(0);
  else if (opts.wFull) el = el.w_full().min_w(0);
  else el = el.flex_none();

  return el
    .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.wellShade))
    .child(child);
}

function chip(P, text, tone = "muted", opts = {}) {
  let bg = P.well;
  let border = P.wellBorder;
  let fg = P.muted;
  if (tone === "ok") {
    bg = P.okBg;
    border = P.okBorder;
    fg = P.ok;
  } else if (tone === "warn") {
    bg = P.warnBg;
    border = P.warnBorder;
    fg = P.warn;
  } else if (tone === "err") {
    bg = P.errBg;
    border = P.errBorder;
    fg = P.err;
  } else if (tone === "accent") {
    bg = P.accentBg;
    border = P.accentBorder;
    fg = P.accent;
  }
  return h_flex()
    .flex_none()
    .min_w(0)
    .overflow_hidden()
    .h(18)
    .px(6)
    .items_center()
    .rounded(4)
    .bg(bg)
    .border_1()
    .border_color(border)
    .text_size(10.5)
    .font_medium()
    .text_color(fg)
    .child(
      div()
        .min_w(0)
        .max_w(opts.maxW ?? 140)
        .truncate()
        .child(String(text)),
    );
}

function toggleSwitch(P, id, checked, disabled, onClick) {
  return h_flex()
    .id(id)
    .flex_none()
    .w(32)
    .h(18)
    .p(2)
    .rounded(9)
    .items_center()
    .when(checked, (el) => el.justify_end().bg(P.switchOn))
    .when(!checked, (el) => el.justify_start().bg(P.switchOff))
    .border_1()
    .border_color(checked ? P.okBorder : P.keyBorder)
    .when(disabled, (el) => el.opacity(0.5))
    .when(!disabled, (el) =>
      el
        .cursor_pointer()
        .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
        .on_click((e, cx) => {
          cx.stop_propagation();
          onClick(e, cx);
        }),
    )
    .child(div().size(12).rounded(6).bg(P.thumb));
}

function findNode(node, id) {
  if (node?.id === id) return node;
  for (const child of node?.children ?? []) {
    const found = findNode(child, id);
    if (found) return found;
  }
  return null;
}

function basename(path) {
  if (!path || typeof path !== "string") return "";
  return path.replace(/\/+$/, "").split("/").pop() || "";
}

function ledColor(P, stateKey) {
  if (stateKey === "synced") return "#3DBE7A";
  if (stateKey === "syncing") return "#3EC6E0";
  if (stateKey === "needs_attention") return "#FFB800";
  return P.dim;
}

function waitMs(cx, ms) {
  return new Promise((resolve) => {
    if (cx?.timer && typeof cx.timer.after === "function") {
      cx.timer.after(ms, () => resolve());
    } else if (typeof setTimeout === "function") {
      setTimeout(resolve, ms);
    } else {
      resolve();
    }
  });
}

function formatHookMarkdown(data) {
  const parts = [];
  if (data?.description) parts.push(data.description);
  const hookToml = data?.hook_toml || data?.manifest;
  const runSh = data?.run_sh || data?.script;
  if (hookToml) {
    parts.push("### `hook.toml`\n\n```toml\n" + String(hookToml).trim() + "\n```");
  }
  if (runSh) {
    parts.push("### Script\n\n```sh\n" + String(runSh).trim() + "\n```");
  }
  if (Array.isArray(data?.files)) {
    for (const f of data.files) {
      if (f && f.path && typeof f.content === "string") {
        parts.push(`### \`${f.path}\`\n\n\`\`\`\n${f.content.trim()}\n\`\`\``);
      }
    }
  }
  return parts.length ? parts.join("\n\n") : "_No hook files available._";
}

function unwrapArtifactDetail(data) {
  const art = data?.artifact || data || {};
  const visibility = String(art.visibility || "private").toLowerCase();
  const canPromote =
    Boolean(art.preview) &&
    art.preview !== art.live &&
    visibility === "private" &&
    Number(data?.shares || 0) === 0;
  return { art, visibility, canPromote };
}

export default class MixtapeOverlayMod extends View {
  init(_p, cx) {
    const o = props() ?? {};
    this.bare = Boolean(o.bare);
    this.overlayId = o.overlay ?? null;
    this.scroll = ScrollHandle.new();
    this.detailScroll = ScrollHandle.new();
    this.cache = createOverlayCache();

    this.tab = "skills";
    this.search = "";
    this.memoryKind = "all";
    this.status = defaultStatus();
    this.features = { artifacts: false, subagents: false };
    this.review = null;
    this.reviewLoading = false;
    this.reviewBusyId = null;
    this.busySkills = new Set();
    this.busyControls = new Set();
    this.secretLinkBusy = null;
    this.artifactBusy = false;
    this.syncing = false;
    this.starting = false;
    this.connected = false;
    this.offlineReason = "";
    this.banner = null;
    this.view = { kind: "list" };
    this.detailLoading = false;
    this.detailReqSeq = 0;
    this.client = null;
    this.sessionPath = null;
    this.lastPollAt = 0;
    this.wasVisible = true;
    this.loadingTabs = new Set();

    try {
      this.searchInput = InputState.new({ placeholder: "Filter…", value: "" });
      this.searchInput.on("change", (_event, inputCx) => {
        const next = this.searchInput.value();
        if (next !== this.search) {
          this.search = next;
          inputCx.notify();
        }
      });
    } catch {
      this.searchInput = null;
    }

    if (checking()) return;

    this.bootstrap(cx);
    cx.timer.every(5000, (tickCx) => {
      if (!appWindow()?.visible) return;
      const visible = this.isPanelVisible();
      const becameVisible = visible && !this.wasVisible;
      this.wasVisible = visible;
      if (!visible) return;

      const interval = this.connected ? POLL_CONNECTED_MS : POLL_OFFLINE_MS;
      const now = Date.now();
      if (becameVisible || now - this.lastPollAt >= interval) {
        this.lastPollAt = now;
        this.pollTick(tickCx);
      }
    });
  }

  isPanelVisible() {
    if (!this.bare) return true;
    const root = layout();
    if (!root) return true;
    const panel = findNode(root, "panel");
    const body = findNode(root, "panel-body");
    if (!panel) return true;
    return !panel.hidden && body?.active === "mixtape";
  }

  resolveSessionPath() {
    if (this.sessionPath) return this.sessionPath;
    const h = home();
    if (!h) return null;
    this.sessionPath = `${h.replace(/\/+$/, "")}/${SESSION_REL}`;
    return this.sessionPath;
  }

  async connectSession() {
    const path = this.resolveSessionPath();
    if (!path) {
      this.connected = false;
      this.client = null;
      this.offlineReason = "Could not resolve home directory.";
      return null;
    }
    try {
      const raw = await readTextFile(path);
      const session = parseOverlaySession(raw);
      this.client = createOverlayClient({
        baseUrl: session.baseUrl,
        token: session.token,
        fetchFn: (...args) => fetch(...args),
      });
      this.connected = true;
      this.offlineReason = "";
      return this.client;
    } catch {
      this.client = null;
      this.connected = false;
      this.offlineReason = "Local Mixtape overlay service isn't running yet.";
      return null;
    }
  }

  async callApi(fn) {
    let client = this.client;
    if (!client) client = await this.connectSession();
    if (!client) throw new Error(this.offlineReason || "Mixtape overlay offline.");
    try {
      return await fn(client);
    } catch (err) {
      // Retry once with a fresh overlay-session.json read if the daemon restarted & rotated token.
      const retryable = !err?.status || err.status === 401;
      if (!retryable) throw err;
      const fresh = await this.connectSession();
      if (!fresh) {
        this.connected = false;
        this.offlineReason = "Local Mixtape overlay service stopped.";
        throw err;
      }
      return await fn(fresh);
    }
  }

  async bootstrap(cx) {
    this.lastPollAt = Date.now();
    await this.refreshStatus(cx);
    if (this.connected) {
      if (this.tab === "review") await this.loadReview(cx, { background: false });
      else await this.loadTab(cx, this.tab, { background: false });
    }
  }

  async pollTick(cx) {
    await this.refreshStatus(cx);
    if (this.connected && this.view.kind === "list") {
      if (this.tab === "review") {
        await this.loadReview(cx, { background: true });
      } else if (!this.cache.isTabFresh(this.tab)) {
        await this.loadTab(cx, this.tab, { background: true });
      }
    }
  }

  setBanner(cx, kind, text) {
    this.banner = text ? { kind, text } : null;
    cx.notify();
  }

  async refreshStatus(cx) {
    try {
      const st = await this.callApi((c) => c.getStatus());
      this.status = st || defaultStatus();
      this.connected = true;
      this.offlineReason = "";
      if (typeof this.status.subagents_enabled === "boolean") {
        this.features.subagents = this.status.subagents_enabled;
      }
      if (typeof this.status.artifacts_enabled === "boolean") {
        this.features.artifacts = this.status.artifacts_enabled;
      }
    } catch (err) {
      if (!this.connected) {
        this.status = { ...defaultStatus(), state: "offline", hub_reachable: false };
      } else if (err && !err.status) {
        this.connected = false;
        this.offlineReason = "Local Mixtape overlay service isn't reachable.";
        this.status = { ...this.status, state: "offline", hub_reachable: false };
      }
    }
    cx.notify();
  }

  async startOverlayService(cx) {
    if (this.starting) return;
    this.starting = true;
    this.setBanner(cx, null, null);
    try {
      const h = home();
      const candidates = ["mxtp"];
      if (h) candidates.push(`${h.replace(/\/+$/, "")}/.local/bin/mxtp`);
      let lastErr = "Couldn't run `mxtp herdr-overlay enable`.";
      let ok = false;
      for (const bin of candidates) {
        try {
          const res = await exec(bin, ["herdr-overlay", "enable"]);
          if (res && res.code === 0) {
            ok = true;
            break;
          }
          const detail = (res?.stderr || res?.stdout || "").trim();
          if (detail) lastErr = detail;
        } catch (e) {
          if (e?.message) lastErr = e.message;
        }
      }
      if (!ok) {
        this.setBanner(cx, "err", lastErr);
        return;
      }
      let session = null;
      for (let attempt = 0; attempt < 6; attempt++) {
        session = await this.connectSession();
        if (session) break;
        if (attempt < 5) await waitMs(cx, 250);
      }
      if (session) {
        this.setBanner(cx, "ok", "Overlay service started.");
        await this.bootstrap(cx);
      } else {
        this.setBanner(cx, "warn", "Overlay service is starting — retry in a moment.");
      }
    } finally {
      this.starting = false;
      cx.notify();
    }
  }

  async triggerSync(cx) {
    if (this.syncing) return;
    this.syncing = true;
    this.setBanner(cx, null, null);
    try {
      const res = await this.callApi((c) => c.triggerSync());
      if (res?.status) this.status = res.status;
      this.cache.invalidateTabs(Object.keys(this.cache.tabFetchedAt));
      this.setBanner(cx, "ok", "Sync triggered.");
      if (this.tab === "review") await this.loadReview(cx, { background: true });
      else await this.loadTab(cx, this.tab, { force: true, background: true });
    } catch (err) {
      this.setBanner(cx, "err", err?.message || "Sync failed.");
    } finally {
      this.syncing = false;
      cx.notify();
    }
  }

  contextualHubPath() {
    if (this.tab === "review") return "/";
    return ALL_TABS.some((t) => t.id === this.tab) ? `/${this.tab}` : "/";
  }

  async openExternalUrl(rawUrl) {
    const safe = safeHttpUrl(rawUrl);
    if (!safe) return;
    const cmd = appWindow()?.platform === "macos" ? "open" : "xdg-open";
    try {
      await exec(cmd, [safe]);
    } catch {}
  }

  async openHub(cx, path = "", opts = {}) {
    const clean = typeof path === "string" && path.startsWith("/") ? path : "";
    try {
      const res = await this.callApi((c) => c.openHub(clean, opts));
      if (res?.opened === "web" && res.url) {
        await this.openExternalUrl(res.url);
      } else if (res?.opened === "desktop") {
        this.setBanner(
          cx,
          "ok",
          res.method === "focus" ? "Focused Mixtape Desktop." : "Launched Mixtape Desktop.",
        );
      }
    } catch (err) {
      const fallback = safeHttpUrl(this.status?.hub_url);
      if (fallback) {
        await this.openExternalUrl(`${fallback.replace(/\/$/, "")}${clean}`);
        return;
      }
      this.setBanner(cx, "err", err?.message || "Couldn't open Hub.");
    }
  }

  visibleTabs() {
    return [...computeVisibleTabs(this.features), REVIEW_TAB];
  }

  selectTab(cx, tabId) {
    this.detailReqSeq++;
    this.detailLoading = false;
    this.tab = tabId;
    this.view = { kind: "list" };
    this.search = "";
    if (this.searchInput && typeof this.searchInput.set_value === "function") {
      try {
        this.searchInput.set_value("");
      } catch {}
    }
    this.banner = null;
    cx.notify();
    if (!this.connected) return;
    if (tabId === "review") this.loadReview(cx, { background: Boolean(this.review) });
    else this.loadTab(cx, tabId, { background: this.cache.items[tabId] !== null });
  }

  async loadTab(cx, tabId, opts = {}) {
    const force = Boolean(opts.force);
    const hasCached = this.cache.items[tabId] !== null;
    if (!force && hasCached && this.cache.isTabFresh(tabId)) return this.cache.items[tabId];
    if (this.loadingTabs.has(tabId) && !force) return this.cache.items[tabId];

    this.loadingTabs.add(tabId);
    this.cache.tabErrors[tabId] = null;
    if (!hasCached && !opts.background) cx.notify();

    try {
      const data = await this.callApi((c) => c.listTab(tabId));
      this.cache.setTab(tabId, data);
      return data;
    } catch (err) {
      if (!hasCached) {
        this.cache.tabErrors[tabId] = err?.message || `Couldn't load ${tabId}.`;
      }
      return null;
    } finally {
      this.loadingTabs.delete(tabId);
      cx.notify();
    }
  }

  async loadReview(cx, opts = {}) {
    if (this.reviewLoading) return;
    this.reviewLoading = true;
    if (!opts.background) cx.notify();
    try {
      const data = await this.callApi((c) => c.getReview());
      this.review = data;
      if (typeof data?.count === "number") {
        this.status = { ...this.status, review_count: data.count };
      }
    } catch (err) {
      if (!opts.background || !this.review) {
        this.setBanner(cx, "err", err?.message || "Couldn't load review items.");
      }
    } finally {
      this.reviewLoading = false;
      cx.notify();
    }
  }

  async bringInReview(cx, ids, all = false) {
    if (this.reviewBusyId) return;
    this.reviewBusyId = all ? "__all__" : ids[0] || "__one__";
    this.setBanner(cx, null, null);
    try {
      const res = await this.callApi((c) => c.bringInReview({ ids, all }));
      const broughtList = Array.isArray(res?.brought_in)
        ? res.brought_in
        : Array.isArray(res?.brought)
          ? res.brought
          : [];
      const left = Array.isArray(res?.left) ? res.left : [];
      applyReviewBringInLocally(this.review, { broughtList, left, all });
      this.cache.invalidateTabs(["skills", "memory", "hooks", "mcp", "subagents"]);
      if (left.length > 0 && broughtList.length === 0) {
        this.setBanner(cx, "warn", left[0]?.why || "Needs review in Hub.");
      } else if (left.length > 0) {
        this.setBanner(cx, "warn", `Imported ${broughtList.length}; ${left.length} left for Hub.`);
      } else {
        this.setBanner(cx, "ok", broughtList.length > 1 ? `Imported ${broughtList.length} items.` : "Imported.");
      }
      await this.loadReview(cx, { background: true });
      await this.refreshStatus(cx);
    } catch (err) {
      this.setBanner(cx, "err", err?.message || "Import failed.");
    } finally {
      this.reviewBusyId = null;
      cx.notify();
    }
  }

  findSkillSummary(scope, name) {
    const list = this.cache.items.skills?.skills || [];
    return list.find((s) => (s.scope || "private") === scope && s.name === name) || null;
  }

  patchSkillLocal(scope, name, patcher, fallback = null) {
    const target = this.findSkillSummary(scope, name) || fallback;
    if (target) {
      if (!target.placement) target.placement = { agents_off: [], only_projects: null };
      patcher(target.placement);
    }
    if (
      this.view.kind === "detail" &&
      this.view.resource === "skill" &&
      this.view.scope === scope &&
      this.view.name === name
    ) {
      if (!this.view.placement) this.view.placement = { agents_off: [], only_projects: null };
      patcher(this.view.placement);
    }
  }

  async toggleSkillAll(cx, skill, turnOn) {
    const scope = skill.scope || "private";
    const key = `${scope}:${skill.name}`;
    if (this.busySkills.has(key)) return;
    const prevOff = normalizeSkillPlacement(skill.placement).agents_off;
    const nextOff = turnOn ? [] : resolveAgents(this.status).map((a) => a.id);

    this.busySkills.add(key);
    this.patchSkillLocal(scope, skill.name, (p) => { p.agents_off = [...nextOff]; }, skill);
    this.cache.commitTabPatch("skills");
    this.cache.beginSkillMutation();
    this.banner = null;
    cx.notify();

    this.cache.enqueueSkillMutation(key, async () => {
      let ok = false;
      try {
        await this.callApi((c) => c.setSkillAgents(scope, skill.name, { on: Boolean(turnOn) }));
        ok = true;
        this.setBanner(cx, "ok", turnOn ? `Enabled ${skill.name}.` : `Disabled ${skill.name}.`);
      } catch (err) {
        this.patchSkillLocal(scope, skill.name, (p) => { p.agents_off = [...prevOff]; }, skill);
        this.cache.commitTabPatch("skills");
        this.setBanner(cx, "err", err?.message || "Couldn't update skill.");
      } finally {
        this.busySkills.delete(key);
        if (this.cache.finishSkillMutation(ok)) {
          this.loadTab(cx, "skills", { force: true, background: true });
          this.refreshStatus(cx);
        }
        cx.notify();
      }
    });
  }

  async toggleSkillAgent(cx, scope, name, agentId, turnOn) {
    const key = `${scope}:${name}`;
    const ctrlKey = `agent:${key}:${agentId}`;
    if (this.busyControls.has(ctrlKey)) return;
    const current = normalizeSkillPlacement(
      this.view.kind === "detail" ? this.view.placement : this.findSkillSummary(scope, name)?.placement,
    );
    const prevOff = [...current.agents_off];
    const nextSet = new Set(prevOff);
    if (turnOn) nextSet.delete(agentId);
    else nextSet.add(agentId);
    const nextOff = Array.from(nextSet);

    this.busyControls.add(ctrlKey);
    this.patchSkillLocal(scope, name, (p) => { p.agents_off = [...nextOff]; });
    this.cache.commitTabPatch("skills");
    this.cache.beginSkillMutation();
    cx.notify();

    this.cache.enqueueSkillMutation(key, async () => {
      let ok = false;
      try {
        await this.callApi((c) => c.setSkillAgents(scope, name, { on: Boolean(turnOn), agent: agentId }));
        ok = true;
      } catch (err) {
        this.patchSkillLocal(scope, name, (p) => { p.agents_off = [...prevOff]; });
        this.cache.commitTabPatch("skills");
        this.setBanner(cx, "err", err?.message || "Couldn't update agent.");
      } finally {
        this.busyControls.delete(ctrlKey);
        if (this.cache.finishSkillMutation(ok)) {
          this.loadTab(cx, "skills", { force: true, background: true });
        }
        cx.notify();
      }
    });
  }

  async setSkillOnlyProjects(cx, scope, name, onlyProjects) {
    const key = `${scope}:${name}`;
    const ctrlKey = `place:${key}`;
    if (this.busyControls.has(ctrlKey)) return;
    const prev = normalizeSkillPlacement(
      this.view.kind === "detail" ? this.view.placement : this.findSkillSummary(scope, name)?.placement,
    ).only_projects;

    this.busyControls.add(ctrlKey);
    this.patchSkillLocal(scope, name, (p) => {
      p.only_projects = onlyProjects ? [...onlyProjects] : null;
    });
    this.cache.commitTabPatch("skills");
    this.cache.beginSkillMutation();
    cx.notify();

    this.cache.enqueueSkillMutation(key, async () => {
      let ok = false;
      try {
        await this.callApi((c) =>
          c.setSkillPlacement(scope, name, { only_projects: onlyProjects && onlyProjects.length ? onlyProjects : null }),
        );
        ok = true;
        this.setBanner(cx, "ok", onlyProjects?.length ? `Scoped to ${onlyProjects.join(", ")}.` : "Enabled for all projects.");
      } catch (err) {
        this.patchSkillLocal(scope, name, (p) => { p.only_projects = prev ? [...prev] : null; });
        this.cache.commitTabPatch("skills");
        this.setBanner(cx, "err", err?.message || "Couldn't update placement.");
      } finally {
        this.busyControls.delete(ctrlKey);
        if (this.cache.finishSkillMutation(ok)) {
          this.loadTab(cx, "skills", { force: true, background: true });
        }
        cx.notify();
      }
    });
  }

  async openMcpSecretLink(cx, { keyName, oauthServer }) {
    const busyKey = keyName ? `key:${keyName}` : `oauth:${oauthServer}`;
    if (this.secretLinkBusy) return;
    this.secretLinkBusy = busyKey;
    this.setBanner(cx, null, null);
    try {
      const payload = keyName
        ? { key_name: keyName, note: "Opened from Herdr overlay" }
        : { oauth_server: oauthServer, note: "Opened from Herdr overlay" };
      const res = await this.callApi((c) => c.requestMcpSecretLink(payload));
      const connectUrl = safeHttpUrl(res?.connect_url);
      const relPath = extractHubPath(connectUrl, this.status?.hub_url || "");
      if (relPath) await this.openHub(cx, relPath, { preferBrowserIfCold: true });
      else if (connectUrl) await this.openExternalUrl(connectUrl);
      this.setBanner(cx, "ok", keyName ? `Opened secret link for ${keyName}.` : `Opened sign-in link for ${oauthServer}.`);
    } catch (err) {
      this.setBanner(cx, "err", err?.message || "Couldn't create link.");
    } finally {
      this.secretLinkBusy = null;
      cx.notify();
    }
  }

  async promoteArtifact(cx, slug, version) {
    if (this.artifactBusy) return;
    this.artifactBusy = true;
    this.setBanner(cx, null, null);
    try {
      await this.callApi((c) => c.promoteArtifact(slug, version));
      this.cache.invalidateTabs(["artifacts"]);
      this.setBanner(cx, "ok", `Promoted v${version} to live.`);
      await this.openDetail(cx, {
        cacheKey: `artifact:${slug}`,
        resource: "artifact",
        slug,
        title: this.view?.title || slug,
        hubPath: `/artifacts/${encodeURIComponent(slug)}`,
        loader: (c) => c.readArtifact(slug),
        force: true,
      });
    } catch (err) {
      this.setBanner(cx, "err", err?.message || "Promote failed.");
    } finally {
      this.artifactBusy = false;
      cx.notify();
    }
  }

  async openDetail(cx, spec) {
    const reqSeq = ++this.detailReqSeq;
    const cached = !spec.force ? this.cache.getDetail(spec.cacheKey) : null;
    if (cached) {
      this.detailLoading = false;
      this.view = { kind: "detail", ...spec, data: cached };
      cx.notify();
    } else {
      this.detailLoading = true;
      this.view = { kind: "detail", ...spec, data: null };
      cx.notify();
    }
    try {
      const fresh = await this.callApi(spec.loader);
      this.cache.storeDetailRaw(spec.cacheKey, fresh);
      if (reqSeq !== this.detailReqSeq) return;
      this.view = { kind: "detail", ...spec, data: fresh };
    } catch (err) {
      if (reqSeq === this.detailReqSeq) {
        this.setBanner(cx, "err", err?.message || "Couldn't load item.");
        if (!cached) this.view = { kind: "list" };
      }
    } finally {
      if (reqSeq === this.detailReqSeq) {
        this.detailLoading = false;
        cx.notify();
      }
    }
  }

  openSkill(cx, skill) {
    const scope = skill.scope || "private";
    const placement = normalizeSkillPlacement(skill.placement);
    return this.openDetail(cx, {
      cacheKey: `skill:${scope}:${skill.name}`,
      resource: "skill",
      scope,
      name: skill.name,
      title: skill.name,
      placement,
      hubPath: "/skills",
      loader: (c) => c.readSkill(scope, skill.name),
    });
  }

  openInstruction(cx, item) {
    const scope = item.scope || "global";
    const file = item.file || "AGENTS.md";
    return this.openDetail(cx, {
      cacheKey: `instruction:${scope}:${file}`,
      resource: "instruction",
      scope,
      file,
      title: file,
      hubPath: "/instructions",
      loader: (c) => c.readInstruction(scope, file),
    });
  }

  openMemory(cx, note) {
    const name = note.file || note.name;
    return this.openDetail(cx, {
      cacheKey: `memory:${name}`,
      resource: "memory",
      name,
      kindBadge: note.kind || "",
      title: note.name || name,
      hubPath: "/memory",
      loader: (c) => c.readMemory(name),
    });
  }

  openHook(cx, hook) {
    const scope = hook.scope || "global";
    return this.openDetail(cx, {
      cacheKey: `hook:${scope}:${hook.name}`,
      resource: "hook",
      scope,
      name: hook.name,
      event: hook.event || "hook",
      enabled: hook.enabled !== false,
      title: hook.name,
      hubPath: "/hooks",
      loader: (c) => c.readHook(scope, hook.name),
    });
  }

  openSubagent(cx, sub) {
    return this.openDetail(cx, {
      cacheKey: `subagent:${sub.name}`,
      resource: "subagent",
      name: sub.name,
      title: sub.name,
      hubPath: "/subagents",
      loader: (c) => c.readSubagent(sub.name),
    });
  }

  openArtifact(cx, art) {
    return this.openDetail(cx, {
      cacheKey: `artifact:${art.slug}`,
      resource: "artifact",
      slug: art.slug,
      title: art.title || art.slug,
      hubPath: `/artifacts/${encodeURIComponent(art.slug)}`,
      loader: (c) => c.readArtifact(art.slug),
    });
  }

  renderHeader(P, cx) {
    const attention = computeAttentionCount(this.status, this.review);
    const stateKey = this.connected
      ? computeStatusState(this.status, { syncing: this.syncing, attentionCount: attention })
      : "offline";
    const statusText = statusLabel(stateKey);

    return h_flex()
      .w_full()
      .min_w(0)
      .px(10)
      .py(7)
      .gap(6)
      .flex_none()
      .flex_wrap()
      .items_center()
      .justify_between()
      .bg(P.surfaceHead)
      .border_b_1()
      .border_color(P.hair)
      .child(
        h_flex()
          .items_center()
          .gap(6)
          .min_w(0)
          .overflow_hidden()
          .child(image("mods/mixtape-overlay/mark.svg").w(18).h(18).flex_none())
          .child(
            div()
              .flex_none()
              .text_size(12.5)
              .font_bold()
              .text_color(P.ink)
              .child("MIXTAPE"),
          )
          .child(
            h_flex()
              .id("mx-status-pill")
              .h(20)
              .px(6)
              .gap(4)
              .flex_none()
              .min_w(0)
              .overflow_hidden()
              .items_center()
              .rounded(10)
              .bg(attention > 0 ? P.warnBg : P.well)
              .border_1()
              .border_color(attention > 0 ? P.warnBorder : P.wellBorder)
              .cursor_pointer()
              .on_click((_e, clickCx) => this.selectTab(clickCx, "review"))
              .child(div().size(6).rounded(3).flex_none().bg(ledColor(P, stateKey)))
              .child(
                div()
                  .min_w(0)
                  .max_w(130)
                  .truncate()
                  .text_size(10.5)
                  .font_semibold()
                  .text_color(attention > 0 ? P.warn : P.muted)
                  .child(attention > 0 ? `${statusText} · ${attention}` : statusText),
              ),
          ),
      )
      .child(
        h_flex()
          .items_center()
          .gap(5)
          .flex_none()
          .flex_wrap()
          .when(this.connected, (el) =>
            el.child(
              keycap(P, "mx-sync", this.syncing ? "Syncing…" : "Sync", {
                h: 24,
                px: 7,
                textSize: 11,
                disabled: this.syncing,
                onClick: (_e, c) => this.triggerSync(c),
              }),
            ),
          )
          .when(Boolean(safeHttpUrl(this.status?.hub_url)), (el) =>
            el.child(
              keycap(P, "mx-hub", "Hub ↗", {
                h: 24,
                px: 7,
                textSize: 11,
                onClick: (_e, c) => this.openHub(c, this.contextualHubPath()),
              }),
            ),
          )
          .when(!this.bare && Boolean(this.overlayId), (el) =>
            el.child(
              keycap(P, "mx-close", "×", {
                h: 24,
                w: 24,
                px: 0,
                textSize: 13,
                ariaLabel: "Close Mixtape",
                onClick: () => closeOverlay(this.overlayId),
              }),
            ),
          ),
      );
  }

  renderTabs(P, cx) {
    const tabs = this.visibleTabs();
    const attention = computeAttentionCount(this.status, this.review);
    return div()
      .w_full()
      .min_w(0)
      .px(10)
      .pt(7)
      .pb(6)
      .flex_none()
      .border_b_1()
      .border_color(P.hair)
      .child(
        well(
          P,
          h_flex()
            .relative()
            .flex_1()
            .min_w(0)
            .w_full()
            .p(2)
            .gap(2)
            .items_center()
            .flex_wrap()
            .children(
              tabs.map((t) => {
                const active = this.tab === t.id;
                const badge = t.id === "review" && attention > 0 ? ` ${attention}` : "";
                return v_flex()
                  .id(`mx-tab-${t.id}`)
                  .flex_none()
                  .py(4)
                  .px(6)
                  .gap(2.5)
                  .items_center()
                  .justify_center()
                  .rounded(4)
                  .cursor_pointer()
                  .when(active, (el) =>
                    el
                      .bg(P.surface)
                      .border_1()
                      .border_color(P.keyBorder)
                      .text_color(P.ink)
                      .font_semibold(),
                  )
                  .when(!active, (el) =>
                    el
                      .border_1()
                      .border_color("#00000000")
                      .text_color(P.muted)
                      .hover((s) => s.text_color(P.ink)),
                  )
                  .on_click((_e, clickCx) => this.selectTab(clickCx, t.id))
                  .child(
                    div()
                      .w(14)
                      .h(2.5)
                      .rounded(1.5)
                      .bg(t.color)
                      .opacity(active ? 1 : 0.45),
                  )
                  .child(
                    div()
                      .flex_none()
                      .text_size(10.5)
                      .child(`${t.label}${badge}`),
                  );
              }),
            ),
          { wFull: true, rounded: 6 },
        ),
      );
  }

  renderToolbar(P, cx) {
    if (!this.connected || this.view.kind !== "list") return null;
    const isReview = this.tab === "review";
    return h_flex()
      .w_full()
      .min_w(0)
      .px(10)
      .pt(8)
      .pb(4)
      .gap(6)
      .flex_none()
      .items_center()
      .when(!isReview && Boolean(this.searchInput), (el) =>
        el.child(
          well(
            P,
            h_flex()
              .relative()
              .flex_1()
              .min_w(0)
              .w_full()
              .overflow_hidden()
              .items_center()
              .px(6)
              .gap(4)
              .child(
                Input.new(this.searchInput)
                  .flex_1()
                  .min_w(0)
                  .h(24)
                  .text_size(12)
                  .text_color(P.ink),
              )
              .when(Boolean(this.search), (clearEl) =>
                clearEl.child(
                  div()
                    .id("mx-clear-search")
                    .flex_none()
                    .px(4)
                    .text_size(12)
                    .text_color(P.muted)
                    .cursor_pointer()
                    .hover((s) => s.text_color(P.ink))
                    .on_click((_e, c) => {
                      this.search = "";
                      if (typeof this.searchInput?.set_value === "function") {
                        try {
                          this.searchInput.set_value("");
                        } catch {}
                      }
                      c.notify();
                    })
                    .child("×"),
                ),
              ),
            { flex1: true, h: 28, rounded: 5 },
          ),
        ),
      )
      .when(isReview, (el) =>
        el.child(
          div()
            .flex_1()
            .min_w(0)
            .overflow_hidden()
            .truncate()
            .text_size(11.5)
            .font_semibold()
            .text_color(P.muted)
            .child("Pending review & notices"),
        ),
      )
      .child(
        keycap(P, "mx-refresh", "Refresh", {
          h: 28,
          px: 8,
          textSize: 11,
          onClick: (_e, c) => {
            this.refreshStatus(c);
            if (this.tab === "review") this.loadReview(c, { background: false });
            else this.loadTab(c, this.tab, { force: true, background: false });
          },
        }),
      );
  }

  renderBanner(P, cx) {
    if (!this.banner) return null;
    const tone = this.banner.kind;
    const bg = tone === "err" ? P.errBg : tone === "warn" ? P.warnBg : P.okBg;
    const border = tone === "err" ? P.errBorder : tone === "warn" ? P.warnBorder : P.okBorder;
    const fg = tone === "err" ? P.err : tone === "warn" ? P.warn : P.ok;
    return h_flex()
      .min_w(0)
      .mx(10)
      .mt(6)
      .px(9)
      .py(6)
      .gap(8)
      .flex_none()
      .items_center()
      .justify_between()
      .rounded(5)
      .bg(bg)
      .border_1()
      .border_color(border)
      .child(div().flex_1().min_w(0).overflow_hidden().text_size(11.5).text_color(fg).child(this.banner.text))
      .child(
        div()
          .id("mx-banner-dismiss")
          .flex_none()
          .px(4)
          .text_size(12)
          .font_bold()
          .text_color(fg)
          .cursor_pointer()
          .on_click((_e, c) => this.setBanner(c, null, null))
          .child("×"),
      );
  }

  renderOffline(P, cx) {
    return v_flex()
      .flex_1()
      .w_full()
      .min_w(0)
      .p(16)
      .gap(12)
      .items_center()
      .justify_center()
      .child(image("mods/mixtape-overlay/mark.svg").w(32).h(32).flex_none())
      .child(
        div()
          .text_size(14)
          .font_bold()
          .text_color(P.ink)
          .child("Mixtape overlay is offline"),
      )
      .child(
        div()
          .w_full()
          .min_w(0)
          .text_size(12)
          .text_color(P.muted)
          .child(this.offlineReason || "Start the local Mixtape overlay service to browse and toggle items."),
      )
      .child(
        h_flex()
          .w_full()
          .min_w(0)
          .gap(8)
          .flex_wrap()
          .items_center()
          .justify_center()
          .child(
            keycap(P, "mx-start-overlay", this.starting ? "Starting…" : "Start Mixtape overlay", {
              primary: true,
              h: 30,
              px: 12,
              disabled: this.starting,
              onClick: (_e, c) => this.startOverlayService(c),
            }),
          )
          .child(
            keycap(P, "mx-retry-connect", "Retry", {
              h: 30,
              px: 10,
              disabled: this.starting,
              onClick: (_e, c) => this.bootstrap(c),
            }),
          ),
      );
  }

  card(P, id, accentColor, content, opts = {}) {
    let el = h_flex()
      .id(id)
      .relative()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .rounded(8)
      .bg(P.surface)
      .border_1()
      .border_color(P.hair)
      .when(Boolean(opts.muted), (d) => d.opacity(0.75))
      .when(Boolean(opts.onClick), (d) =>
        d
          .cursor_pointer()
          .hover((s) => s.border_color(P.keyBorderHover))
          .on_click(opts.onClick),
      );

    return el
      .child(div().w(3).flex_none().bg(accentColor))
      .child(
        v_flex()
          .flex_1()
          .min_w(0)
          .overflow_hidden()
          .px(10)
          .py(8)
          .gap(4)
          .child(content),
      );
  }

  emptyState(P, msg, retryTab = null, cx = null) {
    return v_flex()
      .w_full()
      .py(28)
      .px(16)
      .gap(10)
      .items_center()
      .justify_center()
      .child(div().text_size(12).text_color(P.muted).child(msg))
      .when(Boolean(retryTab && cx), (el) =>
        el.child(
          keycap(P, `mx-retry-${retryTab}`, "Retry", {
            h: 26,
            px: 10,
            onClick: (_e, c) => this.loadTab(c, retryTab, { force: true, background: false }),
          }),
        ),
      );
  }

  ensureTabReady(P, tabId, cx) {
    if (this.cache.items[tabId] !== null) return null;
    if (this.loadingTabs.has(tabId)) return this.emptyState(P, "Loading…");
    const err = this.cache.tabErrors[tabId];
    if (err) return this.emptyState(P, err, tabId, cx);
    this.loadTab(cx, tabId, { background: false });
    return this.emptyState(P, "Loading…");
  }

  renderSkillsList(P, cx) {
    const loading = this.ensureTabReady(P, "skills", cx);
    if (loading) return loading;
    const raw = this.cache.items.skills?.skills || [];
    const list = filterSkills(raw, this.search);
    if (!list.length) {
      return this.emptyState(P, raw.length ? "No matching skills." : "No skills yet.");
    }
    const agents = resolveAgents(this.status);
    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .children(
        list.map((s) => {
          const scope = s.scope || "private";
          const key = `${scope}:${s.name}`;
          const { agentsOff, isAllOff, isPartialOff } = summarizeSkillAgents(s, agents);
          const busy = this.busySkills.has(key);
          return this.card(
            P,
            `mx-skill-${key}`,
            "#FF4436",
            h_flex()
              .w_full()
              .min_w(0)
              .gap(8)
              .items_center()
              .justify_between()
              .child(
                v_flex()
                  .flex_1()
                  .min_w(0)
                  .overflow_hidden()
                  .gap(3)
                  .child(
                    h_flex()
                      .w_full()
                      .min_w(0)
                      .gap(5)
                      .items_center()
                      .child(
                        div()
                          .flex_1()
                          .min_w(0)
                          .overflow_hidden()
                          .truncate()
                          .text_size(12.5)
                          .font_semibold()
                          .text_color(P.ink)
                          .child(s.name),
                      )
                      .child(chip(P, skillScopeLabel(s), "muted", { maxW: 96 })),
                  )
                  .when(Boolean(s.description), (d) =>
                    d.child(
                      div()
                        .w_full()
                        .min_w(0)
                        .overflow_hidden()
                        .truncate()
                        .text_size(11.5)
                        .text_color(P.muted)
                        .child(s.description),
                    ),
                  )
                  .when(isAllOff || isPartialOff, (d) =>
                    d.child(
                      h_flex()
                        .w_full()
                        .min_w(0)
                        .flex_wrap()
                        .gap(4)
                        .child(
                          isAllOff
                            ? chip(P, "Off")
                            : chip(P, `Off for ${agentsOff.length}`, "warn"),
                        ),
                    ),
                  ),
              )
              .child(
                toggleSwitch(P, `mx-sw-${key}`, !isAllOff, busy, (_e, c) =>
                  this.toggleSkillAll(c, s, isAllOff),
                ),
              ),
            { muted: isAllOff, onClick: (_e, c) => this.openSkill(c, s) },
          );
        }),
      );
  }

  renderInstructionsList(P, cx) {
    const loading = this.ensureTabReady(P, "instructions", cx);
    if (loading) return loading;
    const raw = this.cache.items.instructions?.instructions || [];
    const list = filterInstructions(raw, this.search);
    if (!list.length) {
      return this.emptyState(P, raw.length ? "No matching instructions." : "No instruction files.");
    }
    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .children(
        list.map((item) => {
          const scope = item.scope || "global";
          const file = item.file || "AGENTS.md";
          return this.card(
            P,
            `mx-inst-${scope}-${file}`,
            "#FF8A1F",
            v_flex()
              .w_full()
              .min_w(0)
              .gap(3)
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(6)
                  .items_center()
                  .justify_between()
                  .child(
                    div()
                      .flex_1()
                      .min_w(0)
                      .overflow_hidden()
                      .truncate()
                      .text_size(12.5)
                      .font_semibold()
                      .text_color(P.ink)
                      .child(file),
                  )
                  .child(chip(P, scope)),
              )
              .when(item.bytes !== undefined, (d) =>
                d.child(div().text_size(11).text_color(P.muted).child(formatSize(item.bytes))),
              ),
            { onClick: (_e, c) => this.openInstruction(c, item) },
          );
        }),
      );
  }

  renderMemoryList(P, cx) {
    const loading = this.ensureTabReady(P, "memory", cx);
    if (loading) return loading;
    const raw = this.cache.items.memory?.memory || [];
    const list = filterMemory(raw, { query: this.search, kind: this.memoryKind });

    const pills = h_flex()
      .w_full()
      .min_w(0)
      .gap(4)
      .pb(4)
      .flex_wrap()
      .children(
        MEMORY_KINDS.map((k) => {
          const on = this.memoryKind === k.id;
          return h_flex()
            .id(`mx-mem-kind-${k.id}`)
            .flex_none()
            .h(22)
            .px(8)
            .items_center()
            .rounded(11)
            .bg(on ? P.accentBg : P.surface)
            .border_1()
            .border_color(on ? P.accent : P.hair)
            .text_size(11)
            .font_semibold()
            .text_color(on ? P.ink : P.muted)
            .cursor_pointer()
            .on_click((_e, c) => {
              this.memoryKind = k.id;
              c.notify();
            })
            .child(k.label);
        }),
      );

    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .child(pills)
      .child(
        !list.length
          ? this.emptyState(P, raw.length ? "No matching notes." : "No memory notes yet.")
          : v_flex()
              .w_full()
              .min_w(0)
              .overflow_hidden()
              .gap(6)
              .children(
                list.map((m) =>
                  this.card(
                    P,
                    `mx-mem-${m.file || m.name}`,
                    "#FFB800",
                    v_flex()
                      .w_full()
                      .min_w(0)
                      .gap(3)
                      .child(
                        h_flex()
                          .w_full()
                          .min_w(0)
                          .gap(6)
                          .items_center()
                          .justify_between()
                          .child(
                            div()
                              .flex_1()
                              .min_w(0)
                              .overflow_hidden()
                              .truncate()
                              .text_size(12.5)
                              .font_semibold()
                              .text_color(P.ink)
                              .child(m.name || m.file),
                          )
                          .when(Boolean(m.kind), (el) => el.child(chip(P, m.kind))),
                      )
                      .when(Boolean(m.description), (d) =>
                        d.child(
                          div()
                            .w_full()
                            .min_w(0)
                            .overflow_hidden()
                            .truncate()
                            .text_size(11.5)
                            .text_color(P.muted)
                            .child(m.description),
                        ),
                      ),
                    { onClick: (_e, c) => this.openMemory(c, m) },
                  ),
                ),
              ),
      );
  }

  renderHooksList(P, cx) {
    const loading = this.ensureTabReady(P, "hooks", cx);
    if (loading) return loading;
    const raw = this.cache.items.hooks?.hooks || [];
    const list = filterHooks(raw, this.search);
    if (!list.length) {
      return this.emptyState(P, raw.length ? "No matching hooks." : "No hooks configured.");
    }
    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .children(
        list.map((h) => {
          const paused = h.enabled === false;
          return this.card(
            P,
            `mx-hook-${h.scope || "global"}-${h.name}`,
            "#3DBE7A",
            v_flex()
              .w_full()
              .min_w(0)
              .gap(4)
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(6)
                  .items_center()
                  .justify_between()
                  .child(
                    div()
                      .flex_1()
                      .min_w(0)
                      .overflow_hidden()
                      .truncate()
                      .text_size(12.5)
                      .font_semibold()
                      .text_color(P.ink)
                      .child(h.name),
                  )
                  .child(
                    h_flex()
                      .flex_none()
                      .gap(4)
                      .child(chip(P, paused ? "Paused" : "Active", paused ? "warn" : "ok"))
                      .child(chip(P, h.event || "hook", "muted", { maxW: 96 })),
                  ),
              )
              .when(Boolean(h.description), (d) =>
                d.child(
                  div()
                    .w_full()
                    .min_w(0)
                    .overflow_hidden()
                    .truncate()
                    .text_size(11.5)
                    .text_color(P.muted)
                    .child(h.description),
                ),
              )
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(5)
                  .flex_wrap()
                  .items_center()
                  .justify_between()
                  .child(
                    h_flex()
                      .min_w(0)
                      .flex_wrap()
                      .gap(4)
                      .child(chip(P, h.scope || "global"))
                      .when(Boolean(h.matcher), (m) => m.child(chip(P, h.matcher, "muted", { maxW: 110 }))),
                  )
                  .child(
                    keycap(P, `mx-hook-hub-${h.scope || "global"}-${h.name}`, "Manage ↗", {
                      h: 22,
                      px: 7,
                      textSize: 10.5,
                      onClick: (_e, c) => this.openHub(c, "/hooks"),
                    }),
                  ),
              ),
            { muted: paused, onClick: (_e, c) => this.openHook(c, h) },
          );
        }),
      );
  }

  renderMcpList(P, cx) {
    const loading = this.ensureTabReady(P, "mcp", cx);
    if (loading) return loading;
    const data = this.cache.items.mcp;
    const list = filterMcpServers(data, this.search);
    if (!list.length) return this.emptyState(P, "No matching MCP servers.");
    const keystore = new Set(Array.isArray(data?.keystore_key_names) ? data.keystore_key_names : []);

    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .children(
        list.map((s) => {
          const keys = Array.isArray(s.key_names) ? s.key_names : [];
          const isOauth = s.auth === "oauth2";
          return this.card(
            P,
            `mx-mcp-${s.name}`,
            "#3EC6E0",
            v_flex()
              .w_full()
              .min_w(0)
              .gap(4)
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(6)
                  .items_center()
                  .justify_between()
                  .child(
                    div()
                      .flex_1()
                      .min_w(0)
                      .overflow_hidden()
                      .truncate()
                      .text_size(12.5)
                      .font_semibold()
                      .text_color(P.ink)
                      .child(s.name),
                  )
                  .child(
                    h_flex()
                      .flex_none()
                      .gap(4)
                      .when(isOauth, (el) => el.child(chip(P, "OAuth", "ok")))
                      .child(chip(P, s.kind || "mcp")),
                  ),
              )
              .when(Boolean(s.description), (d) =>
                d.child(
                  div()
                    .w_full()
                    .min_w(0)
                    .overflow_hidden()
                    .truncate()
                    .text_size(11.5)
                    .text_color(P.muted)
                    .child(s.description),
                ),
              )
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(4)
                  .flex_wrap()
                  .children(
                    keys.map((k) =>
                      chip(P, keystore.has(k) ? `Secret: ${k}` : `Missing: ${k}`, keystore.has(k) ? "ok" : "warn"),
                    ),
                  ),
              )
              .when(isOauth || keys.length > 0, (el) =>
                el.child(
                  h_flex()
                    .w_full()
                    .min_w(0)
                    .gap(5)
                    .pt(2)
                    .flex_wrap()
                    .when(isOauth, (b) =>
                      b.child(
                        keycap(P, `mx-mcp-oauth-${s.name}`, this.secretLinkBusy === `oauth:${s.name}` ? "Opening…" : "Sign in ↗", {
                          primary: true,
                          h: 22,
                          px: 8,
                          textSize: 10.5,
                          disabled: Boolean(this.secretLinkBusy),
                          onClick: (_e, c) => this.openMcpSecretLink(c, { oauthServer: s.name }),
                        }),
                      ),
                    )
                    .children(
                      keys.map((k) =>
                        keycap(
                          P,
                          `mx-mcp-key-${s.name}-${k}`,
                          this.secretLinkBusy === `key:${k}` ? "Opening…" : keystore.has(k) ? `Update ${k} ↗` : `Set ${k} ↗`,
                          {
                            primary: !keystore.has(k),
                            h: 22,
                            px: 8,
                            textSize: 10.5,
                            disabled: Boolean(this.secretLinkBusy),
                            onClick: (_e, c) => this.openMcpSecretLink(c, { keyName: k }),
                          },
                        ),
                      ),
                    ),
                ),
              ),
          );
        }),
      );
  }

  renderSubagentsList(P, cx) {
    const loading = this.ensureTabReady(P, "subagents", cx);
    if (loading) return loading;
    const raw = this.cache.items.subagents?.subagents || [];
    const list = filterSubagents(raw, this.search);
    if (!list.length) return this.emptyState(P, raw.length ? "No matching subagents." : "No subagents yet.");
    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .children(
        list.map((d) =>
          this.card(
            P,
            `mx-sub-${d.name}`,
            "#7C6CF0",
            v_flex()
              .w_full()
              .min_w(0)
              .gap(3)
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(6)
                  .items_center()
                  .justify_between()
                  .child(
                    div()
                      .flex_1()
                      .min_w(0)
                      .overflow_hidden()
                      .truncate()
                      .text_size(12.5)
                      .font_semibold()
                      .text_color(P.ink)
                      .child(d.name),
                  )
                  .child(chip(P, d.problem ? "Needs fix" : "Subagent", d.problem ? "warn" : "muted")),
              )
              .when(Boolean(d.description), (el) =>
                el.child(
                  div()
                    .w_full()
                    .min_w(0)
                    .overflow_hidden()
                    .truncate()
                    .text_size(11.5)
                    .text_color(P.muted)
                    .child(d.description),
                ),
              ),
            { onClick: (_e, c) => this.openSubagent(c, d) },
          ),
        ),
      );
  }

  renderArtifactsList(P, cx) {
    const loading = this.ensureTabReady(P, "artifacts", cx);
    if (loading) return loading;
    const raw = this.cache.items.artifacts?.artifacts || [];
    const list = filterArtifacts(raw, this.search);
    if (!list.length) return this.emptyState(P, raw.length ? "No matching artifacts." : "No artifacts yet.");
    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .children(
        list.map((a) =>
          this.card(
            P,
            `mx-art-${a.slug}`,
            "#D85AA8",
            v_flex()
              .w_full()
              .min_w(0)
              .gap(3)
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(6)
                  .items_center()
                  .justify_between()
                  .child(
                    div()
                      .flex_1()
                      .min_w(0)
                      .overflow_hidden()
                      .truncate()
                      .text_size(12.5)
                      .font_semibold()
                      .text_color(P.ink)
                      .child(a.title || a.slug),
                  )
                  .child(
                    h_flex()
                      .flex_none()
                      .gap(4)
                      .when(Boolean(a.live), (el) => el.child(chip(P, `v${a.live}`, "ok")))
                      .when(Boolean(a.preview && a.preview !== a.live), (el) => el.child(chip(P, `preview v${a.preview}`, "warn"))),
                  ),
              )
              .child(
                div()
                  .w_full()
                  .min_w(0)
                  .overflow_hidden()
                  .truncate()
                  .text_size(11)
                  .text_color(P.muted)
                  .child(a.slug),
              ),
            { onClick: (_e, c) => this.openArtifact(c, a) },
          ),
        ),
      );
  }

  renderReviewList(P, cx) {
    if (!this.review && !this.reviewLoading) {
      this.loadReview(cx, { background: false });
      return this.emptyState(P, "Checking notices…");
    }
    if (this.reviewLoading && !this.review) return this.emptyState(P, "Checking notices…");
    const items = Array.isArray(this.review?.items) ? this.review.items : [];
    const canBringIn = items.filter((it) => it.fix === "bring_in" && it.id).length;
    const hubUrl = this.review?.hub_url || this.status?.hub_url || "";

    if (!items.length) return this.emptyState(P, "All clear — nothing to review.");

    return v_flex()
      .w_full()
      .min_w(0)
      .overflow_hidden()
      .gap(6)
      .when(canBringIn > 0, (el) =>
        el.child(
          h_flex()
            .w_full()
            .min_w(0)
            .justify_end()
            .pb(2)
            .child(
              keycap(P, "mx-bring-all", this.reviewBusyId === "__all__" ? "Importing…" : `Import all (${canBringIn})`, {
                primary: true,
                h: 24,
                px: 10,
                textSize: 11,
                disabled: Boolean(this.reviewBusyId),
                onClick: (_e, c) => this.bringInReview(c, [], true),
              }),
            ),
        ),
      )
      .children(
        items.map((item, idx) => {
          const canBring = item.fix === "bring_in" && typeof item.id === "string" && item.id;
          const hubPath = reviewItemHubPath(item, hubUrl);
          const guidance = cleanReviewHow(item.how);
          return this.card(
            P,
            `mx-rev-${item.id || idx}`,
            canBring ? "#3DBE7A" : "#FFB800",
            v_flex()
              .w_full()
              .min_w(0)
              .gap(4)
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(6)
                  .items_center()
                  .justify_between()
                  .child(
                    div()
                      .flex_1()
                      .min_w(0)
                      .overflow_hidden()
                      .text_size(12.5)
                      .font_semibold()
                      .text_color(P.ink)
                      .child(item.title || "Notice"),
                  )
                  .child(chip(P, reviewKindLabel(item.kind), canBring ? "ok" : "warn")),
              )
              .when(Boolean(guidance), (d) =>
                d.child(div().w_full().min_w(0).text_size(11.5).text_color(P.muted).child(guidance)),
              )
              .child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .pt(2)
                  .gap(6)
                  .flex_wrap()
                  .items_center()
                  .justify_between()
                  .child(
                    h_flex()
                      .min_w(0)
                      .items_center()
                      .when(Boolean(item.machine), (m) => m.child(chip(P, item.machine))),
                  )
                  .child(
                    h_flex()
                      .flex_none()
                      .items_center()
                      .gap(5)
                      .when(canBring, (b) =>
                        b.child(
                          keycap(P, `mx-import-${item.id}`, this.reviewBusyId === item.id ? "Importing…" : "Import", {
                            primary: true,
                            h: 22,
                            px: 9,
                            textSize: 10.5,
                            disabled: Boolean(this.reviewBusyId),
                            onClick: (_e, c) => this.bringInReview(c, [item.id], false),
                          }),
                        ),
                      )
                      .when(!canBring && Boolean(safeHttpUrl(hubUrl)), (b) =>
                        b.child(
                          keycap(P, `mx-rev-hub-${idx}`, "Open in Hub ↗", {
                            h: 22,
                            px: 8,
                            textSize: 10.5,
                            onClick: (_e, c) =>
                              this.openHub(c, hubPath, {
                                preferBrowserIfCold: hubPath.includes("?") || hubPath.startsWith("/mcp/bring-in/"),
                              }),
                          }),
                        ),
                      ),
                  ),
              ),
          );
        }),
      );
  }

  renderSkillControls(P, v, cx) {
    const scope = v.scope || "private";
    const placement = normalizeSkillPlacement(v.placement);
    const agents = resolveAgents(this.status);
    const { offSet, enabledCount } = summarizeSkillAgents(v, agents);
    const key = `${scope}:${v.name}`;
    const isGlobal = scope === "private" || scope === "public";
    const focusedRepo = basename(focused()?.cwd);
    const knownProjects = discoverProjects({
      items: this.cache.items,
      selectedProjects: placement.only_projects || (focusedRepo ? [focusedRepo] : []),
    });
    const onlyList = placement.only_projects || [];

    return v_flex()
      .w_full()
      .min_w(0)
      .gap(8)
      .child(
        v_flex()
          .w_full()
          .min_w(0)
          .p(9)
          .gap(6)
          .rounded(8)
          .bg(P.surface)
          .border_1()
          .border_color(P.hair)
          .child(
            h_flex()
              .w_full()
              .min_w(0)
              .items_center()
              .justify_between()
              .child(div().text_size(11.5).font_semibold().text_color(P.ink).child("Agents"))
              .child(
                div()
                  .flex_none()
                  .text_size(10.5)
                  .text_color(P.muted)
                  .child(`${enabledCount}/${agents.length} on`),
              ),
          )
          .child(
            h_flex()
              .w_full()
              .min_w(0)
              .gap(4)
              .flex_wrap()
              .children(
                agents.map((a) => {
                  const on = !offSet.has(a.id);
                  const busy = this.busyControls.has(`agent:${key}:${a.id}`);
                  return h_flex()
                    .id(`mx-ag-${key}-${a.id}`)
                    .flex_none()
                    .h(22)
                    .px(7)
                    .gap(5)
                    .items_center()
                    .rounded(11)
                    .bg(on ? P.surfaceHead : P.well)
                    .border_1()
                    .border_color(on ? P.keyBorder : P.wellBorder)
                    .text_size(10.5)
                    .font_semibold()
                    .text_color(on ? P.ink : P.muted)
                    .when(busy || !on, (d) => d.opacity(busy ? 0.5 : 0.72))
                    .when(!busy, (d) =>
                      d.cursor_pointer().on_click((_e, c) => this.toggleSkillAgent(c, scope, v.name, a.id, !on)),
                    )
                    .child(div().size(5).rounded(2.5).flex_none().bg(on ? "#3DBE7A" : P.dim))
                    .child(a.name);
                }),
              ),
          ),
      )
      .when(isGlobal, (el) =>
        el.child(
          v_flex()
            .w_full()
            .min_w(0)
            .p(9)
            .gap(6)
            .rounded(8)
            .bg(P.surface)
            .border_1()
            .border_color(P.hair)
            .child(
              h_flex()
                .w_full()
                .min_w(0)
                .gap(6)
                .flex_wrap()
                .items_center()
                .justify_between()
                .child(div().text_size(11.5).font_semibold().text_color(P.ink).child("Projects"))
                .child(
                  keycap(P, `mx-place-all-${key}`, onlyList.length ? "Use globally" : "Global", {
                    h: 22,
                    px: 8,
                    textSize: 10.5,
                    disabled: !onlyList.length || this.busyControls.has(`place:${key}`),
                    onClick: (_e, c) => this.setSkillOnlyProjects(c, scope, v.name, null),
                  }),
                ),
            )
            .when(knownProjects.length > 0, (projEl) =>
              projEl.child(
                h_flex()
                  .w_full()
                  .min_w(0)
                  .gap(4)
                  .flex_wrap()
                  .children(
                    knownProjects.map((proj) => {
                      const active = onlyList.includes(proj);
                      const busy = this.busyControls.has(`place:${key}`);
                      return h_flex()
                        .id(`mx-proj-${key}-${proj}`)
                        .flex_none()
                        .h(22)
                        .px(8)
                        .items_center()
                        .rounded(4)
                        .bg(active ? P.accentBg : P.well)
                        .border_1()
                        .border_color(active ? P.accent : P.wellBorder)
                        .text_size(10.5)
                        .font_semibold()
                        .text_color(active ? P.ink : P.muted)
                        .when(!busy, (d) =>
                          d.cursor_pointer().on_click((_e, c) => {
                            const next = active
                              ? onlyList.filter((p) => p !== proj)
                              : [...onlyList, proj];
                            this.setSkillOnlyProjects(c, scope, v.name, next.length ? next : null);
                          }),
                        )
                        .child(proj);
                    }),
                  ),
              ),
            ),
        ),
      );
  }

  renderDetail(P, cx) {
    const v = this.view;
    const data = v.data;
    const artDetail = v.resource === "artifact" ? unwrapArtifactDetail(data) : null;
    const markdown =
      v.resource === "hook"
        ? formatHookMarkdown(data)
        : v.resource === "artifact"
          ? `**Slug:** \`${v.slug}\`\n\n**Visibility:** ${artDetail.visibility}\n\n**Live:** ${artDetail.art.live ? `v${artDetail.art.live}` : "none"} · **Preview:** ${artDetail.art.preview ? `v${artDetail.art.preview}` : "none"}`
          : String(data?.content || "");

    const canPromote = Boolean(artDetail?.canPromote);

    return v_flex()
      .flex_1()
      .w_full()
      .min_w(0)
      .min_h(0)
      .child(
        v_flex()
          .w_full()
          .min_w(0)
          .px(10)
          .py(8)
          .gap(6)
          .flex_none()
          .border_b_1()
          .border_color(P.hair)
          .child(
            h_flex()
              .w_full()
              .min_w(0)
              .gap(6)
              .flex_wrap()
              .items_center()
              .justify_between()
              .child(
                keycap(P, "mx-back", "← Back", {
                  h: 24,
                  px: 8,
                  textSize: 11,
                  onClick: (_e, c) => {
                    this.detailReqSeq++;
                    this.detailLoading = false;
                    this.view = { kind: "list" };
                    c.notify();
                  },
                }),
              )
              .child(
                h_flex()
                  .flex_none()
                  .flex_wrap()
                  .gap(5)
                  .when(canPromote, (el) =>
                    el.child(
                      keycap(P, "mx-promote", this.artifactBusy ? "Promoting…" : `Promote v${artDetail.art.preview}`, {
                        primary: true,
                        h: 24,
                        px: 9,
                        textSize: 11,
                        disabled: this.artifactBusy,
                        onClick: (_e, c) => this.promoteArtifact(c, v.slug, artDetail.art.preview),
                      }),
                    ),
                  )
                  .when(Boolean(safeHttpUrl(this.status?.hub_url)), (el) =>
                    el.child(
                      keycap(P, "mx-detail-hub", "Open in Hub ↗", {
                        h: 24,
                        px: 8,
                        textSize: 11,
                        onClick: (_e, c) => this.openHub(c, v.hubPath || "/"),
                      }),
                    ),
                  ),
              ),
          )
          .child(
            h_flex()
              .w_full()
              .min_w(0)
              .gap(6)
              .items_center()
              .child(
                div()
                  .flex_1()
                  .min_w(0)
                  .overflow_hidden()
                  .truncate()
                  .text_size(15)
                  .font_bold()
                  .text_color(P.ink)
                  .child(v.title || ""),
              )
              .when(v.resource === "skill", (el) =>
                el.child(chip(P, skillScopeLabel({ scope: v.scope, placement: v.placement }), "muted", { maxW: 110 })),
              )
              .when(v.resource === "hook", (el) =>
                el.child(chip(P, v.enabled ? "Active" : "Paused", v.enabled ? "ok" : "warn")),
              )
              .when(Boolean(v.kindBadge), (el) => el.child(chip(P, v.kindBadge))),
          ),
      )
      .child(
        v_flex()
          .id("mx-detail-scroll")
          .flex_1()
          .min_h(0)
          .min_w(0)
          .w_full()
          .p(10)
          .gap(10)
          .overflow_y_scrollbar()
          .mode("hover")
          .track_scroll(this.detailScroll)
          .when(this.detailLoading && !data, (el) => el.child(this.emptyState(P, "Loading…")))
          .when(Boolean(data) && v.resource === "skill", (el) =>
            el.child(this.renderSkillControls(P, v, cx)),
          )
          .when(Boolean(data), (el) =>
            el.child(
              div()
                .w_full()
                .min_w(0)
                .overflow_hidden()
                .p(12)
                .rounded(8)
                .bg(P.surface)
                .border_1()
                .border_color(P.hair)
                .text_size(12.5)
                .text_color(P.ink)
                .child(
                  TextView.markdown(`mx-md-${v.cacheKey}`, markdown || "_Empty file._")
                    .selectable(true)
                    .raw_html(false),
                ),
            ),
          ),
      );
  }

  renderBody(P, cx) {
    if (!this.connected) return this.renderOffline(P, cx);
    if (this.view.kind === "detail") return this.renderDetail(P, cx);

    let listEl;
    if (this.tab === "skills") listEl = this.renderSkillsList(P, cx);
    else if (this.tab === "instructions") listEl = this.renderInstructionsList(P, cx);
    else if (this.tab === "memory") listEl = this.renderMemoryList(P, cx);
    else if (this.tab === "hooks") listEl = this.renderHooksList(P, cx);
    else if (this.tab === "mcp") listEl = this.renderMcpList(P, cx);
    else if (this.tab === "subagents") listEl = this.renderSubagentsList(P, cx);
    else if (this.tab === "artifacts") listEl = this.renderArtifactsList(P, cx);
    else listEl = this.renderReviewList(P, cx);

    return v_flex()
      .id("mx-body-scroll")
      .flex_1()
      .min_h(0)
      .min_w(0)
      .w_full()
      .px(10)
      .py(8)
      .overflow_y_scrollbar()
      .mode("hover")
      .track_scroll(this.scroll)
      .child(listEl);
  }

  render(cx) {
    const P = palette(theme());
    const toolbar = this.renderToolbar(P, cx);
    const banner = this.renderBanner(P, cx);

    return v_flex()
      .id("mixtape-overlay-root")
      .size_full()
      .min_h(0)
      .min_w(0)
      .bg(P.ground)
      .text_color(P.ink)
      .overflow_hidden()
      .child(trimBar(P, this.bare ? 2 : 3))
      .child(this.renderHeader(P, cx))
      .when(this.connected, (el) => el.child(this.renderTabs(P, cx)))
      .when(Boolean(toolbar), (el) => el.child(toolbar))
      .when(Boolean(banner), (el) => el.child(banner))
      .child(this.renderBody(P, cx));
  }
}
