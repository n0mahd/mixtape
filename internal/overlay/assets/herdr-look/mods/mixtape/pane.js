import { div, svg, image } from "gpui-kit";
import { h_flex } from "gpui-base";
import { panes, props, run, theme, home } from "herdr";
import { palette, keycap, miniTrim } from "./kit.js";

function icon(p, size, color) {
  if (!p?.icon) return null;
  return p.tint
    ? svg(p.icon).size(size).flex_none().text_color(color)
    : image(p.icon).w(size).h(size).flex_none();
}

function folder(cwd) {
  if (!cwd) return "";
  const h = home();
  if (!h) return cwd;
  return cwd === h ? "~" : cwd.startsWith(h + "/") ? "~" + cwd.slice(h.length) : cwd;
}

function programInk(base, background) {
  const rgb = [1, 3, 5].map((i) => parseInt(background.slice(i, i + 2), 16));
  const linear = (channel) => {
    const srgb = channel / 255;
    return srgb <= 0.04045 ? srgb / 12.92 : ((srgb + 0.055) / 1.055) ** 2.4;
  };
  const light = 0.2126 * linear(rgb[0]) + 0.7152 * linear(rgb[1]) + 0.0722 * linear(rgb[2]);
  const black = (light + 0.05) / 0.05;
  const white = 1.05 / (light + 0.05);
  const ink = black >= white ? 0 : 255;
  const mix = (weight) =>
    "#" +
    rgb
      .map((channel) => Math.round(channel + (ink - channel) * weight).toString(16).padStart(2, "0"))
      .join("");
  const foreground = mix(1);
  return {
    ...base,
    foreground,
    muted: foreground,
    dim: mix(0.78),
    hover: mix(0.14),
    accent: foreground,
    working: foreground,
    blocked: foreground,
    done: foreground,
  };
}

export class MixtapePane {
  init() {
    this.hovered = false;
  }

  actionButton(P, t, background, id, glyph, tip, command, args, danger = false) {
    if (background) {
      return h_flex()
        .id(id)
        .size(22)
        .flex_none()
        .items_center()
        .justify_center()
        .rounded(4)
        .text_color(t.dim)
        .hover((s) => s.bg(danger ? P.dangerHover : t.hover).text_color(danger ? P.dangerFg : t.foreground))
        .cursor_pointer()
        .tooltip(tip)
        .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
        .on_click((_e, cx) => {
          cx.stop_propagation();
          run(command, args);
        })
        .child(svg(`mods/pane/${glyph}.svg`).size(12.5));
    }
    return keycap(P, id, svg(`mods/pane/${glyph}.svg`).size(12.5), {
      size: 22,
      rounded: 4,
      danger,
      tooltip: tip,
      label: tip,
      onClick: (_e, cx) => {
        cx.stop_propagation();
        run(command, args);
      },
    });
  }

  render() {
    const pane = props()?.pane;
    const all = panes();
    const p = all.find((item) => item.pane === pane);
    if (!p) return div();

    const base = theme();
    const P = palette(base);
    const background = p.program_background;
    const t = background ? programInk(base, background) : base;

    const title = p.title && p.title !== p.terminal && !/^t\d+$/.test(p.title) ? p.title : null;
    const name =
      p.name ||
      ((p.program?.agent || p.program?.shell) && p.program.name) ||
      title ||
      p.program?.name ||
      "terminal";
    const titleInk = background ? t.foreground : p.focused ? P.ink : P.muted;
    const dimInk = background ? t.dim : P.dim;
    const pic = icon(p.program, 14, p.focused ? titleInk : dimInk);
    const st = p.status;
    const cwdText = p.branch ? `${folder(p.cwd)} · ${p.branch}` : folder(p.cwd);

    return h_flex()
      .id(`pane-head-${pane}`)
      .relative()
      .size_full()
      .px(12)
      .gap(7)
      .items_center()
      .when(!background, (el) => el.bg(P.surfaceHead))
      .text_size(12.5)
      .on_hover((hovered, cx) => {
        this.hovered = hovered;
        cx.notify();
      })
      .on_click(() => run("pane.focus", { pane }))
      .when(!background, (el) =>
        el
          .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
          .child(div().absolute().bottom(0).left(0).right(0).h(1).bg(P.hair)),
      )
      .when(p.focused, (el) =>
        el.child(div().absolute().top(0).left(14).child(miniTrim(P, 48, 2))),
      )
      .when(Boolean(pic), (el) =>
        el.child(div().relative().flex_none().opacity(p.focused || background ? 1 : 0.65).child(pic)),
      )
      .child(
        div()
          .relative()
          .flex_none()
          .truncate()
          .max_w(240)
          .when(p.focused, (el) => el.font_semibold())
          .when(!p.focused, (el) => el.font_medium())
          .text_color(titleInk)
          .child(name),
      )
      .when(p.zoomed, (el) =>
        el.child(
          h_flex()
            .id(`ph-zoomed-${pane}`)
            .relative()
            .flex_none()
            .h(20)
            .px(7)
            .gap(5)
            .items_center()
            .rounded(4)
            .bg(background ? t.hover : P.accentSurface)
            .border_1()
            .border_color(background ? t.dim : P.accentBorder)
            .text_size(11)
            .font_semibold()
            .text_color(background ? t.foreground : P.accent)
            .cursor_pointer()
            .hover((s) => s.bg(background ? t.hover : P.accentSurfaceHover))
            .tooltip("Show all panes")
            .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
            .on_click((_e, cx) => {
              cx.stop_propagation();
              run("pane.zoom", { pane });
            })
            .child(svg("mods/pane/unzoom.svg").size(11.5))
            .child(`Zoomed · ${all.filter((o) => o.tab === p.tab).length} panes`),
        ),
      )
      .child(
        div()
          .relative()
          .flex_1()
          .min_w(0)
          .truncate()
          .text_size(11.5)
          .text_color(dimInk)
          .child(cwdText),
      )
      .when(st === "working", (el) =>
        el.child(
          svg("mods/workspace-chrome/spinner.svg")
            .size(12)
            .flex_none()
            .text_color(background ? t.working : P.laneCyan)
            .spin(900),
        ),
      )
      .when(st === "blocked", (el) =>
        el.child(
          h_flex()
            .relative()
            .flex_none()
            .px(6)
            .h(18)
            .items_center()
            .rounded(4)
            .bg(background ? t.hover : P.tintAmber)
            .border_1()
            .border_color(background ? t.dim : P.tintAmberBorder)
            .text_size(10.5)
            .font_semibold()
            .text_color(background ? t.blocked : P.laneAmber)
            .child("Needs you"),
        ),
      )
      .when(st === "done", (el) =>
        el.child(
          div()
            .size(7)
            .flex_none()
            .rounded(4)
            .bg(background ? t.done : P.laneGreen),
        ),
      )
      .when(this.hovered, (el) =>
        el.child(
          h_flex()
            .relative()
            .flex_none()
            .items_center()
            .gap(4)
            .child(
              this.actionButton(P, t, background, `ph-r-${pane}`, "split-right", "Split right", "pane.split", {
                direction: "right",
                pane,
              }),
            )
            .child(
              this.actionButton(P, t, background, `ph-d-${pane}`, "split-down", "Split down", "pane.split", {
                direction: "down",
                pane,
              }),
            )
            .child(
              this.actionButton(
                P,
                t,
                background,
                `ph-z-${pane}`,
                p.zoomed ? "unzoom" : "zoom",
                p.zoomed ? "Unzoom pane" : "Zoom pane",
                "pane.zoom",
                { pane },
              ),
            )
            .child(
              this.actionButton(P, t, background, `ph-x-${pane}`, "close", "Close pane", "pane.close", { pane }, true),
            ),
        ),
      );
  }
}
