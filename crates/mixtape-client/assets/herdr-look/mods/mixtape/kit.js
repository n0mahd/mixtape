// Shared Mixtape Tactile Studio GPUI kit used by every role of mods/mixtape/.
// Always alias `window` from "herdr" as `appWindow` so `globalThis.window.paint_path`
// is never shadowed.

import { div, PathBuilder, Background } from "gpui-kit";
import { h_flex } from "gpui-base";
import { layoutOptions } from "herdr";

export const BRAND_STRIPES = [
  "#FF4436",
  "#FF8A1F",
  "#FFB800",
  "#3DBE7A",
  "#3EC6E0",
];

export const SPECTRAL_DARK = [
  "#FF4436",
  "#FF8A1F",
  "#FFB800",
  "#3DBE7A",
  "#3EC6E0",
  "#7C6CF0",
  "#D85AA8",
];

export const SPECTRAL_LIGHT = [
  "#E03B2F",
  "#DE7210",
  "#C88A00",
  "#269258",
  "#1A7F94",
  "#6353DC",
  "#B53E88",
];

export const SPECTRAL_SWATCHES = [
  ["#FF4436", "Red"],
  ["#FF8A1F", "Orange"],
  ["#FFB800", "Amber"],
  ["#3DBE7A", "Green"],
  ["#3EC6E0", "Cyan"],
  ["#7C6CF0", "Indigo"],
  ["#D85AA8", "Magenta"],
];

export function rectPath() {
  return PathBuilder.fill()
    .move_to("0%", "0%")
    .line_to("100%", "0%")
    .line_to("100%", "100%")
    .line_to("0%", "100%")
    .close()
    .build();
}

export function luminance(hex) {
  if (typeof hex !== "string" || !/^#[0-9a-f]{6}/i.test(hex)) return 0.05;
  const lin = (i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * lin(1) + 0.7152 * lin(3) + 0.0722 * lin(5);
}

export function isDarkTheme(t) {
  const sample = t?.chrome ?? t?.background ?? "#19191E";
  return luminance(sample) < 0.35;
}

export function palette(t) {
  const dark = isDarkTheme(t);
  if (dark) {
    return {
      dark: true,
      plate: t?.chrome ?? "#19191E",
      plateBezel: "#2F2E37",
      surface: t?.surface ?? "#18171D",
      surfaceHead: "#1F1E25",
      hair: "#2E2C36",
      well: "#09080C",
      wellBorder: "#34333D",
      wellShade: "#000000A6",
      wellLip: "#FFF4DC14",
      grain: "#FFF4DC0A",
      washTop: "#FFF4DC0E",
      washBot: "#0000001A",
      bevel: "#FFF4DC22",
      bevelStrong: "#FFF4DC30",
      keyTop: "#2A2A32",
      keyBot: "#1F1F26",
      keyMid: "#24242C",
      keyHoverTop: "#33333D",
      keyHoverBot: "#25252E",
      keyHover: "#2F2F39",
      keyActive: "#17171D",
      keyBorder: "#3A3945",
      keyBorderHover: "#504F60",
      keyFoot: "#08080ACC",
      keySheenTop: "#FFF4DC1A",
      keySheenBot: "#00000038",
      inkBtnTop: "#FFF7E6",
      inkBtnBot: "#EBDDC0",
      inkBtnFg: "#0A0A0C",
      ink: t?.foreground ?? "#EDEAE4",
      inkSoft: "#CBC6CF",
      muted: t?.muted ?? "#A29DAA",
      dim: t?.dim ?? "#8A8596",
      accent: t?.accent ?? "#3EC6E0",
      accentBg: "#3EC6E024",
      accentBgHover: "#3EC6E038",
      badgeBg: "#0A0A0C",
      badgeBorder: "#3C3B48",
      popover: t?.popover ?? "#1F1E25",
      popoverBorder: "#3C3943",
      rowHover: "#26252F",
      rowActiveBg: "#25252E",
      tabActiveBg: "#23222B",
      tabActiveBorder: "#444352",
      tabHoverBg: "#23222B",
      dangerHover: "#D9382C",
      dangerFg: "#FFFFFF",
      laneCyan: "#3EC6E0",
      laneAmber: "#FFB800",
      laneGreen: "#3DBE7A",
      laneRed: "#FF4436",
      tintCyan: "#3EC6E01C",
      tintAmber: "#FFB8001E",
      tintGreen: "#3DBE7A1A",
      stripes: BRAND_STRIPES,
      spectral: SPECTRAL_DARK,
    };
  }
  return {
    dark: false,
    plate: t?.chrome ?? "#E8E6E0",
    plateBezel: "#BDBAB2",
    surface: t?.surface ?? "#FFFFFF",
    surfaceHead: "#FAF7F0",
    hair: "#DCD7CD",
    well: "#E1DCD1",
    wellBorder: "#B5B2AA",
    wellShade: "#17171A16",
    wellLip: "#FFFFFFC0",
    grain: "#17171A09",
    washTop: "#FFFFFF30",
    washBot: "#17171A06",
    bevel: "#FFFFFFEB",
    bevelStrong: "#FFFFFFF5",
    keyTop: "#FAF9F6",
    keyBot: "#ECEAE3",
    keyMid: "#F7F5F0",
    keyHoverTop: "#FFFFFF",
    keyHoverBot: "#F2F0EA",
    keyHover: "#FFFFFF",
    keyActive: "#E2DFD7",
    keyBorder: "#B5B2AA",
    keyBorderHover: "#949087",
    keyFoot: "#A39F956E",
    keySheenTop: "#FFFFFF80",
    keySheenBot: "#17171A0A",
    inkBtnTop: "#28272E",
    inkBtnBot: "#16161A",
    inkBtnFg: "#FFF4DC",
    ink: t?.foreground ?? "#17171A",
    inkSoft: "#3B3842",
    muted: t?.muted ?? "#5C5866",
    dim: t?.dim ?? "#635F6E",
    accent: t?.accent ?? "#1A6F82",
    accentBg: "#1A6F821F",
    accentBgHover: "#1A6F8233",
    badgeBg: "#121114",
    badgeBorder: "#2E2D36",
    popover: t?.popover ?? "#FFFFFF",
    popoverBorder: "#BDBAB2",
    rowHover: "#DFDDD6",
    rowActiveBg: "#F7F5F0",
    tabActiveBg: "#FAF7F0",
    tabActiveBorder: "#AEABA2",
    tabHoverBg: "#F0EEE8",
    dangerHover: "#C93227",
    dangerFg: "#FFFFFF",
    laneCyan: "#1A6F82",
    laneAmber: "#855300",
    laneGreen: "#1F7546",
    laneRed: "#BA2A20",
    tintCyan: "#1A6F821A",
    tintAmber: "#FFB8002B",
    tintGreen: "#2582501C",
    stripes: BRAND_STRIPES,
    spectral: SPECTRAL_LIGHT,
  };
}

export function gradLayer(from, to, angle = 180) {
  return globalThis.window
    .paint_path(rectPath(), Background.linear_gradient(angle, from, to))
    .absolute()
    .inset_0();
}

export function grainLayer(P, withWash = false) {
  if (layoutOptions().tactile_texture === false) return null;
  return div()
    .absolute()
    .inset_0()
    .overflow_hidden()
    .child(
      globalThis.window
        .paint_path(rectPath(), Background.checkerboard(P.grain, 2))
        .absolute()
        .inset_0(),
    )
    .when(withWash, (el) => el.child(gradLayer(P.washTop, P.washBot, 180)));
}

export function trimBar(P, h = 3) {
  return h_flex()
    .w_full()
    .h(h)
    .flex_none()
    .children(P.stripes.map((color) => div().flex_1().h_full().bg(color)));
}

export function miniTrim(P, w = 48, h = 2) {
  return h_flex()
    .w(w)
    .h(h)
    .flex_none()
    .overflow_hidden()
    .rounded_b(2)
    .children(P.stripes.map((color) => div().flex_1().h_full().bg(color)));
}

/**
 * Tactile 3D beveled hardware button matching Mixtape's Tactile Studio keycaps:
 * translucent studio sheen over hoverable/pressable base fill, 1px crisp rim,
 * 1px top specular bevel highlight, 2px physical bottom foot, and 1px press travel.
 */
export function keycap(P, id, child, opts = {}) {
  const r = opts.rounded ?? 6;
  const px = opts.px ?? 0;
  const py = opts.py ?? 0;
  const bg = opts.bg ?? P.keyMid;
  const hoverBg = opts.danger ? P.dangerHover : (opts.hoverBg ?? P.keyHover);
  const border = opts.border ?? P.keyBorder;
  const hoverBorder = opts.danger ? P.dangerHover : (opts.hoverBorder ?? P.keyBorderHover);
  const fg = opts.fg ?? P.muted;
  const hoverFg = opts.danger ? P.dangerFg : (opts.hoverFg ?? P.ink);

  let el = h_flex()
    .id(id)
    .relative()
    .overflow_hidden()
    .flex_none()
    .items_center()
    .justify_center()
    .rounded(r)
    .bg(bg)
    .border_1()
    .border_color(border)
    .shadow_xs()
    .text_color(fg)
    .cursor_pointer()
    .hover((s) => s.bg(hoverBg).border_color(hoverBorder).text_color(hoverFg))
    .active((s) => s.bg(P.keyActive).pt(py + 1));

  if (opts.w !== undefined) el = el.w(opts.w);
  if (opts.h !== undefined) el = el.h(opts.h);
  if (opts.size !== undefined) el = el.size(opts.size);
  if (opts.minW !== undefined) el = el.min_w(opts.minW);
  if (opts.flex1) el = el.flex_1().min_w(0);
  if (px) el = el.px(px);
  if (py) el = el.py(py);
  if (opts.tooltip) el = el.tooltip(opts.tooltip);
  if (opts.label) el = el.accessibility_label(opts.label);

  if (opts.stopProp !== false) {
    el = el.on_mouse_down("left", (_e, cx) => cx.stop_propagation());
  }
  if (opts.onClick) el = el.on_click(opts.onClick);

  return el
    .child(gradLayer(P.keySheenTop, P.keySheenBot, 180))
    .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
    .child(div().absolute().bottom(0).left(0).right(0).h(2).bg(P.keyFoot))
    .child(
      h_flex()
        .relative()
        .items_center()
        .justify_center()
        .when(Boolean(opts.flex1), (c) => c.w_full().min_w(0))
        .pb(1)
        .gap(opts.gap ?? 0)
        .child(child),
    );
}

/**
 * Recessed tactile hardware trough (search bar, Files/Changes segmented track, count pills).
 */
export function well(P, child, opts = {}) {
  const r = opts.rounded ?? 6;
  let el = (opts.column ? div().flex().flex_col() : h_flex().items_center())
    .relative()
    .overflow_hidden()
    .rounded(r)
    .bg(opts.bg ?? P.well)
    .border_1()
    .border_color(opts.border ?? P.wellBorder);

  if (opts.id) el = el.id(opts.id);
  if (opts.h !== undefined) el = el.h(opts.h);
  if (opts.w !== undefined) el = el.w(opts.w);
  if (opts.px !== undefined) el = el.px(opts.px);
  if (opts.py !== undefined) el = el.py(opts.py);
  if (opts.gap !== undefined) el = el.gap(opts.gap);
  if (opts.flex1) el = el.flex_1().min_w(0);
  else if (!opts.wFull) el = el.flex_none();
  if (opts.wFull) el = el.w_full().min_w(0);

  return el
    .child(div().absolute().top(0).left(0).right(0).h(2).bg(P.wellShade))
    .child(div().absolute().bottom(0).left(0).right(0).h(1).bg(P.wellLip))
    .child(child);
}

/** Small recessed mono count pill for section headings. */
export function countPill(P, count) {
  return well(
    P,
    div().relative().px(5).text_size(10.5).font_semibold().text_color(P.muted).child(String(count)),
    { h: 17, rounded: 9 },
  );
}

/** Short horizontal Mixtape spectral dash beside section titles. */
export function sectionDash(color, w = 10, h = 4) {
  return div().w(w).h(h).flex_none().rounded(2).bg(color);
}
