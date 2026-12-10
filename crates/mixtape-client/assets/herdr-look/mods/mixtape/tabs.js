import { div, svg, image, Background } from "gpui-kit";
import { h_flex, v_flex, ScrollHandle } from "gpui-base";
import {
  spaces,
  panes,
  checking,
  run,
  openOverlay,
  closeOverlay,
  props,
  theme,
  window as appWindow,
  shared,
  setShared,
  layout,
  layoutOptions,
  settings,
} from "herdr";
import {
  SIDEBAR,
  DEFAULT_SIDEBAR_WIDTH,
  expanded,
  findNode,
  railWidth,
  sidebarMode,
  sidebarWidthKey,
  resizeSidebar,
  rememberWidth,
  toggleSidebar,
  hideSidebar,
  showSidebar,
} from "./sidebar.js";
import {
  palette,
  rectPath,
  gradLayer,
  grainLayer,
  keycap,
  well,
  trimBar,
} from "./kit.js";

const clean = (s) =>
  (s ?? "")
    .replace(/^[^\p{L}\p{N}\p{Ps}\p{Pi}]+/u, "")
    .replace(/^\[ [!.] \] /, "")
    .trim();

const TAB_ACTIVE_H = 34;
const TAB_IDLE_H = 32;

function label(tab, lead) {
  const prog = lead?.program?.name;
  const base = tab.named ? tab.name : prog ?? "Terminal";
  if (!lead?.program?.agent) return base;
  const live = clean(lead.title);
  const path = /^[~/]|^[A-Za-z]:\\/.test((lead.title ?? "").replace(/^[^\p{L}\p{N}~/]+/u, ""));
  const telling =
    live &&
    live !== lead.terminal &&
    live !== prog &&
    !path &&
    !live.includes("@") &&
    live.toLowerCase() !== lead.program.key;
  return (tab.name === prog || !tab.named) && telling ? live : base;
}

function inkOn(hex) {
  const lin = (v) => ((v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4);
  const [r, g, b] = [1, 3, 5].map((i) => lin(parseInt(hex.slice(i, i + 2), 16)));
  const light = 0.2126 * r + 0.7152 * g + 0.0722 * b;
  return (light + 0.05) / 0.05 >= 1.05 / (light + 0.05) ? "#000000" : "#ffffff";
}

function mix(background, foreground, weight) {
  return (
    "#" +
    [1, 3, 5]
      .map((i) => {
        const base = parseInt(background.slice(i, i + 2), 16);
        const ink = parseInt(foreground.slice(i, i + 2), 16);
        return Math.round(base + (ink - base) * weight).toString(16).padStart(2, "0");
      })
      .join("")
  );
}

function shownPanel(panel, body) {
  return panel && !panel.hidden ? body?.active ?? null : null;
}

function savedPanels() {
  try {
    const panels = JSON.parse(localStorage.getItem("panels") ?? "{}");
    if (panels && typeof panels === "object" && !Array.isArray(panels)) return panels;
  } catch {}
  return {};
}

function tabStripeColor(P, tab, index) {
  if (tab.status === "blocked") return P.laneAmber;
  if (tab.status === "done") return P.laneGreen;
  return P.spectral[index % P.spectral.length];
}

export class MixtapeTabs {
  init(_props, cx) {
    if (props()?.hidden) {
      this.menu = {
        ids: props().hidden,
        at: 0,
        focus: cx.focus_handle(),
        scroll: ScrollHandle.new(),
      };
      this.menu.focus.focus();
      return;
    }
    this.pressed = null;
    this.scroll = ScrollHandle.new();
    this.swipe = { acc: 0, steps: 0, at: 0, last: 0 };
    this.shown = [];
    this.widths = new Map();
    this.edges = { left: [], right: [] };
  }

  measure(cx) {
    if (!this.shown.length || this.measuring) return;
    this.measuring = cx.timer.after(30, (cx) => {
      this.measuring = null;
      const next = this.hidden();
      const key = (e) => `${e.left}|${e.right}`;
      if (key(next) !== key(this.edges)) {
        this.edges = next;
        cx.notify();
      }
    });
  }

  hidden() {
    const off = this.scroll.offset().x;
    const view = this.scroll.viewport_size().width;
    const left = [];
    const right = [];
    if (view <= 0) return { left, right };
    let x = 0;
    for (const { id } of this.shown) {
      const w = this.widths.get(id);
      if (w === undefined) return this.edges;
      if (x < off - 1) left.unshift(id);
      else if (x + w > off + view + 1) right.push(id);
      x += w;
    }
    return { left, right };
  }

  savePanel(space, value) {
    const panels = savedPanels();
    if (checking() || panels[space] === value) return;
    localStorage.setItem("panels", JSON.stringify({ ...panels, [space]: value }));
  }

  showPanel(value, cx) {
    const pending = { want: value };
    this.pending = pending;
    cx.timer.after(1000, (cx) => {
      if (this.pending !== pending) return;
      this.pending = null;
      cx.notify();
    });
    if (value) {
      run("layout.select", { stack: "panel-body", child: value });
      run("layout.show", { id: "panel" });
    } else {
      run("layout.hide", { id: "panel" });
    }
  }

  choosePanel(space, value, cx) {
    if (space) this.savePanel(space.id, value);
    this.showPanel(value, cx);
  }

  syncSidebar(sidebar) {
    const previous = this.sidebarMode;
    const mode = (this.sidebarMode = sidebarMode());
    if (!sidebar) return;

    const width = sidebar.size?.px ?? DEFAULT_SIDEBAR_WIDTH;
    if (mode === "hide" && !expanded(width) && (previous === "rail" || sidebar.hidden)) {
      if (previous === "rail" && !sidebar.hidden) hideSidebar();
      const remembered = shared(sidebarWidthKey());
      resizeSidebar(expanded(remembered) ? remembered : DEFAULT_SIDEBAR_WIDTH);
    } else if (mode === "rail" && previous === "hide" && sidebar.hidden) {
      if (expanded(width)) setShared(sidebarWidthKey(), width);
      resizeSidebar(railWidth());
      showSidebar();
    }
  }

  wheel(e) {
    if (e.delta_lines) {
      if (e.delta_lines.y) run(e.delta_lines.y > 0 ? "tab.prev" : "tab.next");
      return;
    }
    const s = this.swipe;
    const now = Date.now();
    if (e.touch_phase === "started" || now - s.at > 250 || e.delta.y * s.acc < 0) {
      Object.assign(s, { acc: 0, steps: 0 });
    }
    s.at = now;
    s.acc += e.delta.y;
    const need = s.steps ? 60 : 20;
    if (Math.abs(s.acc) < need || now - s.last < 100) return;
    s.acc -= Math.sign(s.acc) * need;
    s.steps++;
    s.last = now;
    run(e.delta.y > 0 ? "tab.prev" : "tab.next");
  }

  syncPanel(space, panel, body, enabled, cx) {
    if (!space || !panel) return;
    const now = shownPanel(panel, body);
    const stored = savedPanels()[space.id];
    if (space.id !== this.space) {
      const switching = this.space !== undefined;
      this.space = space.id;
      this.pending = null;
      const want = enabled.includes(stored) ? stored : null;
      if (switching && want !== now) {
        this.showPanel(want, cx);
        return;
      }
    }
    if (this.pending && this.pending.want !== now) return;
    this.pending = null;
    if (now !== null || typeof stored !== "string" || enabled.includes(stored)) {
      this.savePanel(space.id, now);
    }
  }

  renderMenu(t, P) {
    const close = () => closeOverlay(props().overlay);
    const allPanes = panes();
    const allTabs = spaces().find((s) => s.active)?.tabs ?? [];
    const indexById = new Map(allTabs.map((tab, i) => [tab.id, i]));
    const tabs = allTabs.filter((tab) => this.menu.ids.includes(tab.id));
    const pick = (tab) => {
      close();
      run("tab.select", { id: tab.id });
    };
    return v_flex()
      .id("hidden-tabs")
      .track_focus(this.menu.focus)
      .w_full()
      .min_h(0)
      .bg(P.popover)
      .border_1()
      .border_color(P.popoverBorder)
      .rounded(8)
      .overflow_hidden()
      .text_size(12.5)
      .on_key_down((e, cx) => {
        if (e.key === "escape") close();
        else if ((e.key === "up" || e.key === "down") && tabs.length) {
          this.menu.at = (this.menu.at + (e.key === "down" ? 1 : tabs.length - 1)) % tabs.length;
          if (tabs.length > 9) this.menu.scroll.scroll_to_item(this.menu.at);
        } else if (e.key === "enter") {
          if (tabs[this.menu.at]) pick(tabs[this.menu.at]);
        } else return;
        cx.stop_propagation();
        cx.notify();
      })
      .child(trimBar(P, 2))
      .child(
        v_flex()
          .w_full()
          .p(5)
          .gap(2)
          .when(tabs.length > 9, (el) =>
            el.h(300).overflow_y_scrollbar().mode("hover").track_scroll(this.menu.scroll),
          )
          .children(
            tabs.map((tab, i) => {
              const lead =
                allPanes.find((p) => p.tab === tab.id && p.program?.agent) ??
                allPanes.find((p) => p.tab === tab.id);
              const program = lead?.program;
              const stripe = tabStripeColor(P, tab, indexById.get(tab.id) ?? i);
              return h_flex()
                .id(`hidden-tab-${tab.id}`)
                .h(30)
                .px(8)
                .gap(8)
                .rounded(6)
                .items_center()
                .flex_none()
                .text_color(P.ink)
                .when(i === this.menu.at, (el) =>
                  el.bg(P.rowActiveBg).border_1().border_color(P.keyBorder),
                )
                .hover((s) => s.bg(P.rowHover))
                .cursor_pointer()
                .on_click(() => pick(tab))
                .child(div().w(6).h(3).flex_none().rounded(1.5).bg(stripe))
                .when(Boolean(program?.icon), (el) =>
                  el.child(
                    program.tint
                      ? svg(program.icon).size(14).flex_none().text_color(P.muted)
                      : image(program.icon).size(14).flex_none(),
                  ),
                )
                .child(div().flex_1().min_w(0).truncate().child(label(tab, lead)))
                .when(tab.status === "working", (el) =>
                  el.child(
                    svg("mods/workspace-chrome/spinner.svg")
                      .size(12)
                      .flex_none()
                      .text_color(P.laneCyan)
                      .spin(900),
                  ),
                )
                .when(tab.status === "blocked" || tab.status === "done", (el) =>
                  el.child(
                    div()
                      .size(6)
                      .rounded(3)
                      .flex_none()
                      .bg(tab.status === "blocked" ? P.laneAmber : P.laneGreen),
                  ),
                );
            }),
          ),
      );
  }

  render(cx) {
    const t = theme();
    const P = palette(t);
    if (this.menu) return this.renderMenu(t, P);

    const space = spaces().find((p) => p.active);
    const shown = space?.tabs ?? [];
    const active = shown.findIndex((tab) => tab.active);
    const selected = shown[active]?.id;
    const allPanes = panes();
    const root = layout();
    const sidebar = findNode(root, SIDEBAR.id);
    const w = appWindow();

    rememberWidth(root, sidebar);
    this.syncSidebar(sidebar);

    const cardGaps = (layoutOptions().pane_gaps ?? "8") !== "off";
    const needLeftMargin = Boolean(sidebar?.hidden) || cardGaps;
    const leftMargin = findNode(root, "sheet-left-margin");
    if (!checking() && leftMargin && Boolean(leftMargin.hidden) === needLeftMargin) {
      run(needLeftMargin ? "layout.show" : "layout.hide", { id: "sheet-left-margin" });
    }

    const zoom = Number(settings()?.zoom) || 1;
    const lightsPadding =
      w?.platform === "macos" && w.titlebar === "none" && !w.fullscreen && root?.traffic_lights
        ? Math.max(
            0,
            (root.traffic_lights[0] + 64) / zoom - (sidebar?.hidden ? 0 : sidebar?.size?.px ?? 0),
          )
        : 0;

    if (selected !== this.selected || active !== this.selectedIndex) {
      this.selected = selected;
      this.selectedIndex = active;
      if (active >= 0) this.scroll.scroll_to_item(active);
    }

    const panel = findNode(root, "panel");
    const body = findNode(root, "panel-body");
    const hasMixtapePanel = Boolean(findNode(body, "mixtape"));
    const enabled = shared("workspace.panels") ?? ["files", "changes"];
    const allowedPanels =
      hasMixtapePanel && !enabled.includes("mixtape") ? [...enabled, "mixtape"] : enabled;
    const windows = w?.platform === "windows";
    const rowWidth = (this.rowWidth ?? Infinity) / zoom;
    const captionSize = 24;
    const captions = w?.buttons ? 3 * (windows ? 26 : captionSize) + 2 * 6 + 14 : 0;
    const restore = sidebar?.hidden ? 34 : 0;
    const compact = rowWidth - Math.max(8, lightsPadding) - 10 - captions - restore - 34 < 90;
    const left = Math.max(compact ? 4 : 8, lightsPadding);
    const right = compact ? 4 : 8;
    const captionWidth = w?.buttons && compact ? 3 * 22 + 2 * 4 : captions;
    const tabRoom = rowWidth - left - right - restore - captionWidth - 36;
    const panelWidths =
      (enabled.includes("files") ? 68 : 0) +
      (enabled.includes("changes") ? 88 : 0) +
      (hasMixtapePanel ? 82 : 0);
    const iconWidths =
      (enabled.filter((panelId) => panelId === "files" || panelId === "changes").length +
        (hasMixtapePanel ? 1 : 0)) *
      32;
    const panelLabels = tabRoom >= 115 + panelWidths;
    const panelIcons = panelLabels || tabRoom >= 115 + iconWidths;
    const tabWidth = tabRoom - (panelLabels ? panelWidths : panelIcons ? iconWidths : 0);
    const narrowTab = tabWidth < 145;

    const stop = (_e, cx) => cx.stop_propagation();

    const onSheet = allPanes.filter((p) => p.tab === selected);
    const sheetColor =
      (onSheet.find((p) => p.zoomed) ?? (onSheet.length === 1 ? onSheet[0] : null))
        ?.program_background ?? null;
    const sheetInk = sheetColor && inkOn(sheetColor);
    const closeInk = sheetColor && mix(sheetColor, sheetInk, 0.78);

    const item = (c, i) => {
      const lead =
        allPanes.find((p) => p.tab === c.id && p.program?.agent) ??
        allPanes.find((p) => p.tab === c.id);
      const program = lead?.program;
      const name = label(c, lead);
      const programSheet = c.active && Boolean(sheetColor);
      const ink = c.active ? (sheetInk ?? P.ink) : P.muted;
      const squeeze = c.active && narrowTab;
      const stripe = tabStripeColor(P, c, i);

      const tab = h_flex()
        .id(`tab-${c.id}`)
        .relative()
        .overflow_hidden()
        .h(c.active ? TAB_ACTIVE_H : TAB_IDLE_H)
        .px(squeeze ? 6 : c.active ? 12 : 10)
        .gap(squeeze ? 4 : 7)
        .rounded(c.active ? 7 : 6)
        .items_center()
        .flex_none()
        .text_size(12.5)
        .text_color(ink)
        .cursor_pointer()
        .when(c.active, (el) =>
          el
            .bg(sheetColor ?? P.tabActiveBg)
            .border_1()
            .border_color(P.tabActiveBorder)
            .shadow_xs()
            .font_semibold()
            .when(Number.isFinite(tabWidth), (tEl) =>
              tEl.max_w(Math.max(48, tabWidth - (compact ? 0 : 12))).tooltip(name),
            )
            .when(!programSheet, (tEl) =>
              tEl
                .child(gradLayer(P.keySheenTop, P.keySheenBot, 180))
                .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
                .child(div().absolute().bottom(0).left(0).right(0).h(2).bg(P.keyFoot)),
            )
            .child(
              div()
                .absolute()
                .top(0)
                .left(6)
                .right(6)
                .h(2.5)
                .rounded_b(2)
                .bg(stripe),
            ),
        )
        .when(!c.active, (el) =>
          el
            .border_1()
            .border_color("#00000000")
            .hover((s) => s.bg(P.tabHoverBg).border_color(P.keyBorder).text_color(P.ink)),
        )
        .on_mouse_down("left", (e, cx) => {
          cx.stop_propagation();
          this.pressed = c.id;
          if (e.click_count === 2) run("tab.rename", { id: c.id });
        })
        .on_mouse_up("left", () => {
          const from = this.pressed;
          this.pressed = null;
          if (from && from !== c.id && shown.some((tb) => tb.id === from)) {
            run("tab.move", { id: from, index: i + 1 });
          } else {
            run("tab.select", { id: c.id });
          }
        })
        .on_mouse_down("right", (_e, cx) => {
          cx.stop_propagation();
          openOverlay({
            mod: "menu",
            kind: "popup",
            width: 200,
            props: { tab: "tab", target: { id: c.id, space: space.id } },
          });
        })
        .when(!c.active, (el) =>
          el.child(div().relative().w(6).h(3).flex_none().rounded(1.5).bg(stripe).opacity(0.9)),
        )
        .when(Boolean(program?.icon), (el) =>
          el.child(
            div()
              .relative()
              .flex_none()
              .opacity(c.active ? 1 : 0.72)
              .child(
                program.tint
                  ? svg(program.icon).size(13.5).text_color(ink)
                  : image(program.icon).size(13.5),
              ),
          ),
        )
        .child(div().relative().min_w(0).max_w(165).truncate().child(name))
        .when(!squeeze && Boolean(c.zoomed), (el) =>
          el.child(
            svg("mods/pane/unzoom.svg")
              .size(12)
              .flex_none()
              .text_color(P.accent),
          ),
        )
        .when(!squeeze && c.status === "working", (el) =>
          el.child(
            svg("mods/workspace-chrome/spinner.svg")
              .size(12)
              .flex_none()
              .text_color(P.laneCyan)
              .spin(900),
          ),
        )
        .when(!squeeze && (c.status === "blocked" || c.status === "done"), (el) =>
          el.child(
            div()
              .relative()
              .size(6)
              .flex_none()
              .rounded(3)
              .bg(c.status === "blocked" ? P.laneAmber : P.laneGreen),
          ),
        )
        .when(c.active && !squeeze, (el) =>
          el.child(
            h_flex()
              .id(`close-${c.id}`)
              .relative()
              .size(18)
              .flex_none()
              .items_center()
              .justify_center()
              .rounded(4)
              .text_color(closeInk ?? P.dim)
              .hover((s) => s.bg(P.rowHover).text_color(ink))
              .accessibility_label("Close tab")
              .tooltip("Close tab")
              .on_mouse_down("left", stop)
              .on_mouse_up("left", stop)
              .on_click((_e, cx) => {
                cx.stop_propagation();
                run("tab.close", { id: c.id });
              })
              .child(svg("mods/pane/close.svg").size(11.5)),
          ),
        );

      return h_flex()
        .id(`tab-slot-${c.id}`)
        .relative()
        .h_full()
        .pr(5)
        .items_center()
        .flex_none()
        .on_size_change((size, cx) => {
          this.widths.set(c.id, size.width / zoom);
          if (i <= active) {
            this.scroll.scroll_to_item(active);
            cx.notify();
          }
          this.measure(cx);
        })
        .child(tab);
    };

    this.shown = shown;
    const ids = new Set(shown.map((tab) => tab.id));
    for (const id of this.widths.keys()) if (!ids.has(id)) this.widths.delete(id);
    if (!shown.length) {
      this.measuring?.cancel();
      this.measuring = null;
      this.edges = { left: [], right: [] };
    }
    const shape = `${[...ids]}|${selected}|${this.rowWidth}`;
    if (shape !== this.shape) {
      this.shape = shape;
      this.measure(cx);
    }
    const hiddenLeft = this.edges.left.filter((id) => ids.has(id));
    const hiddenRight = this.edges.right.filter((id) => ids.has(id));

    const more = (side, hidden) =>
      div()
        .relative()
        .flex_none()
        .when(side === "left", (el) => el.mr(5))
        .when(side === "right", (el) => el.ml(2).mr(6))
        .child(
          keycap(
            P,
            `more-${side}`,
            div().text_size(11).font_semibold().child(side === "left" ? `‹ ${hidden.length}` : `${hidden.length} ›`),
            {
              h: 24,
              px: 7,
              rounded: 12,
              label: `${hidden.length} more tabs`,
              tooltip: `${hidden.length} more`,
              onClick: () =>
                openOverlay({
                  mod: "mixtape",
                  kind: "popup",
                  width: 230,
                  height: Math.min(314, hidden.length * 32 + 14),
                  props: { part: "tabs", hidden },
                }),
            },
          ),
        );

    const fade = (side) =>
      div()
        .absolute()
        .top(0)
        .h_full()
        .w(28)
        .when(side === "left", (el) => el.left(0))
        .when(side === "right", (el) => el.right(0))
        .child(
          globalThis.window
            .paint_path(
              rectPath(),
              Background.linear_gradient(side === "left" ? 270 : 90, `${P.plate}00`, P.plate),
            )
            .absolute()
            .inset_0(),
        );

    this.syncPanel(space, panel, body, allowedPanels, cx);

    const showFiles = panelIcons && enabled.includes("files");
    const showChanges = panelIcons && enabled.includes("changes");
    const showMixtape = panelIcons && hasMixtapePanel;

    const panelSegment = (id, textLabel, iconPath, multiColor = false) => {
      const on = Boolean(panel && !panel.hidden && body?.active === id);
      return h_flex()
        .id(`panel-${id}`)
        .relative()
        .overflow_hidden()
        .h(24)
        .px(panelLabels ? 9 : 7)
        .gap(5)
        .flex_none()
        .items_center()
        .justify_center()
        .rounded(5)
        .accessibility_label(textLabel)
        .when(!panelLabels, (el) => el.tooltip(textLabel))
        .text_size(12)
        .cursor_pointer()
        .when(on, (el) =>
          el
            .bg(P.keyMid)
            .border_1()
            .border_color(P.keyBorder)
            .shadow_xs()
            .font_semibold()
            .text_color(P.ink)
            .child(gradLayer(P.keySheenTop, P.keySheenBot, 180))
            .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel)),
        )
        .when(!on, (el) =>
          el
            .border_1()
            .border_color("#00000000")
            .text_color(P.muted)
            .hover((s) => s.text_color(P.ink)),
        )
        .on_mouse_down("left", stop)
        .on_click((_e, cx) => this.choosePanel(space, on ? null : id, cx))
        .child(
          multiColor
            ? image(iconPath).w(14).h(14).flex_none()
            : svg(iconPath).size(13).flex_none(),
        )
        .when(panelLabels, (el) => el.child(div().relative().child(textLabel)));
    };

    const windowIcon = (name) => svg(`mods/tabs/win-${name}.svg`).size(windows && !compact ? 14 : 12.5);
    const winBtnSize = compact ? 22 : windows ? 26 : 24;
    const grain = grainLayer(P, true);

    return h_flex()
      .id("sheet-tab-row")
      .relative()
      .overflow_hidden()
      .size_full()
      .min_w(0)
      .bg(P.plate)
      .pl(left)
      .pr(right)
      .items_center()
      .on_size_change(({ width }, cx) => {
        if (width === this.rowWidth) return;
        this.rowWidth = width;
        cx.notify();
      })
      .on_window_mouse_move((e) => {
        if (e.pressed_button !== "left") this.pressed = null;
      })
      .on_mouse_up("left", () => {
        this.pressed = null;
      })
      .on_scroll_wheel((e, cx) => {
        this.wheel(e);
        this.measure(cx);
      })
      .when(Boolean(grain), (el) => el.child(grain))
      .when(Boolean(sidebar?.hidden), (el) =>
        el.child(
          div()
            .relative()
            .mr(6)
            .flex_none()
            .child(
              keycap(P, "restore-sidebar", svg("mods/workspace-chrome/sidebar.svg").size(14), {
                size: 28,
                rounded: 6,
                label: "Show sidebar",
                tooltip: "Show sidebar",
                onClick: toggleSidebar,
              }),
            ),
        ),
      )
      .when(hiddenLeft.length > 0, (el) => el.child(more("left", hiddenLeft)))
      .child(
        div()
          .relative()
          .flex_initial()
          .min_w(0)
          .h_full()
          .child(
            h_flex()
              .id("tab-scroll")
              .h_full()
              .items_center()
              .overflow_x_scroll()
              .track_scroll(this.scroll)
              .on_size_change((_size, cx) => {
                if (active >= 0) {
                  this.scroll.scroll_to_item(active);
                  cx.notify();
                }
                this.measure(cx);
              })
              .children(shown.map(item)),
          )
          .when(hiddenLeft.length > 0, (el) => el.child(fade("left")))
          .when(hiddenRight.length > 0, (el) => el.child(fade("right"))),
      )
      .when(hiddenRight.length > 0, (el) => el.child(more("right", hiddenRight)))
      .child(
        div()
          .relative()
          .ml(2)
          .flex_none()
          .child(
            keycap(P, "tab-new", svg("mods/workspace-chrome/plus.svg").size(14), {
              size: 28,
              rounded: 6,
              label: "New tab",
              tooltip: "New tab",
              onClick: () =>
                openOverlay({ mod: "new-menu", kind: "popup", width: 250, height: 512 }),
            }),
          ),
      )
      .child(div().flex_1())
      .child(
        h_flex()
          .relative()
          .flex_none()
          .items_center()
          .gap(compact ? 6 : 10)
          .when(showFiles || showChanges || showMixtape, (el) =>
            el.child(
              well(
                P,
                h_flex()
                  .relative()
                  .items_center()
                  .gap(2)
                  .when(showFiles, (g) => g.child(panelSegment("files", "Files", "mods/files/file.svg")))
                  .when(showChanges, (g) =>
                    g.child(panelSegment("changes", "Changes", "mods/changes/changes.svg")),
                  )
                  .when(showMixtape, (g) =>
                    g.child(panelSegment("mixtape", "Mixtape", "mods/mixtape/mark.svg", true)),
                  ),
                { h: 30, px: 3, rounded: 7 },
              ),
            ),
          )
          .when(Boolean(w?.buttons), (el) =>
            el.child(
              h_flex()
                .gap(compact ? 4 : 6)
                .flex_none()
                .items_center()
                .child(
                  keycap(P, "minimize", windowIcon("min"), {
                    size: winBtnSize,
                    rounded: 6,
                    label: "Minimize",
                    tooltip: "Minimize",
                    onClick: () => run("window.minimize"),
                  }),
                )
                .child(
                  keycap(P, "maximize", windowIcon(w.maximized ? "restore" : "max"), {
                    size: winBtnSize,
                    rounded: 6,
                    label: w.maximized ? "Restore" : "Maximize",
                    tooltip: w.maximized ? "Restore" : "Maximize",
                    onClick: () => run("window.maximize"),
                  }),
                )
                .child(
                  keycap(P, "close-window", windowIcon("close"), {
                    size: winBtnSize,
                    rounded: 6,
                    danger: true,
                    label: "Close window",
                    tooltip: "Close window",
                    onClick: () => run("window.close"),
                  }),
                ),
            ),
          ),
      );
  }
}
