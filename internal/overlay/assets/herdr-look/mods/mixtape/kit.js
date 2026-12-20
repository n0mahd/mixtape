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
      ground: t?.canvas ?? "#0D0C10",
      plate: t?.chrome ?? "#19191E",
      plateBezel: "#2F2E37",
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
      ink: t?.foreground ?? "#EDEAE4",
      inkSoft: "#CBC6CF",
      muted: t?.muted ?? "#A29DAA",
      dim: t?.dim ?? "#8A8596",
      accent: t?.accent ?? "#3EC6E0",
      accentSurface: "#14272D",
      accentSurfaceHover: "#1B343C",
      accentBorder: "#255866",
      popover: t?.popover ?? "#1F1E25",
      popoverBorder: "#3C3943",
      rowHover: "#24232C",
      rowActiveBg: "#26252F",
      rowActiveShade: "#00000044",
      tabActiveBg: "#1F1E25",
      tabActiveBorder: "#383742",
      tabHoverBg: "#18171D",
      dangerHover: "#D9382C",
      dangerFg: "#FFFFFF",
      laneCyan: "#3EC6E0",
      laneAmber: "#FFB800",
      laneGreen: "#3DBE7A",
      laneRed: "#FF4436",
      tintCyan: "#14272D",
      tintAmber: "#29210B",
      tintAmberBorder: "#6E5210",
      tintGreen: "#12261C",
      stripes: BRAND_STRIPES,
      spectral: SPECTRAL_DARK,
    };
  }
  return {
    dark: false,
    ground: t?.canvas ?? "#F5F2EB",
    plate: t?.chrome ?? "#E8E6E0",
    plateBezel: "#BDBAB2",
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
    ink: t?.foreground ?? "#17171A",
    inkSoft: "#3B3842",
    muted: t?.muted ?? "#5C5866",
    dim: t?.dim ?? "#635F6E",
    accent: t?.accent ?? "#1A6F82",
    accentSurface: "#E3EFF1",
    accentSurfaceHover: "#D3E5E8",
    accentBorder: "#9BC4CC",
    popover: t?.popover ?? "#FFFFFF",
    popoverBorder: "#BDBAB2",
    rowHover: "#F2F0EA",
    rowActiveBg: "#DFDDD6",
    rowActiveShade: "#17171A14",
    tabActiveBg: "#FFFFFF",
    tabActiveBorder: "#CFCAC0",
    tabHoverBg: "#ECE8DF",
    dangerHover: "#C93227",
    dangerFg: "#FFFFFF",
    laneCyan: "#1A6F82",
    laneAmber: "#855300",
    laneGreen: "#1F7546",
    laneRed: "#BA2A20",
    tintCyan: "#E3EFF1",
    tintAmber: "#FBF2D9",
    tintAmberBorder: "#D9B35C",
    tintGreen: "#E3F4EB",
    stripes: BRAND_STRIPES,
    spectral: SPECTRAL_LIGHT,
  };
}

export function tactileDepthEnabled() {
  return layoutOptions().tactile_texture !== false;
}

/**
 * Same-RGB transparent→tint linear gradient in sRGB color space.
 * Never pass two different RGB stops with differing alphas (GPUI interpolates
 * gradient stops non-premultiplied, creating a dark metallic midpoint trough).
 */
export function gradLayer(from, to, angle = 180) {
  return globalThis.window
    .paint_path(
      rectPath(),
      Background.linear_gradient(angle, from, to).color_space("srgb"),
    )
    .absolute()
    .inset_0();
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
 * Matte tactile hardware keycap matching Mixtape Hub & T3 Code:
 * external 2px physical skirt under a crisp 1px-bordered matte face,
 * same-RGB monotonic vertical shade, soft 1px top bevel, and 1px press travel.
 */
export function keycap(P, id, child, opts = {}) {
  const r = opts.rounded ?? 4;
  const px = opts.px ?? 0;
  const py = opts.py ?? 0;
  const bg = opts.bg ?? P.keyBg;
  const hoverBg = opts.danger ? P.dangerHover : (opts.hoverBg ?? P.keyHover);
  const activeBg = opts.danger ? P.dangerHover : P.keyActive;
  const border = opts.border ?? P.keyBorder;
  const hoverBorder = opts.danger ? P.dangerHover : (opts.hoverBorder ?? P.keyBorderHover);
  const fg = opts.fg ?? P.muted;
  const hoverFg = opts.danger ? P.dangerFg : (opts.hoverFg ?? P.ink);
  const depth = tactileDepthEnabled();

  let wrap = div()
    .id(id)
    .flex()
    .flex_col()
    .rounded(r + 1)
    .bg(opts.skirt ?? P.keySkirt)
    .pb(2)
    .cursor_pointer();

  if (opts.w !== undefined) wrap = wrap.w(opts.w);
  if (opts.h !== undefined) wrap = wrap.h(opts.h);
  if (opts.size !== undefined) wrap = wrap.size(opts.size);
  if (opts.minW !== undefined) wrap = wrap.min_w(opts.minW);
  if (opts.flex1) wrap = wrap.flex_1().min_w(0);
  else wrap = wrap.flex_none();
  if (opts.tooltip) wrap = wrap.tooltip(opts.tooltip);
  if (opts.label) wrap = wrap.accessibility_label(opts.label);
  if (opts.stopProp !== false) {
    wrap = wrap.on_mouse_down("left", (_e, cx) => cx.stop_propagation());
  }
  if (opts.onClick) wrap = wrap.on_click(opts.onClick);

  let face = h_flex()
    .id(`${id}-face`)
    .relative()
    .overflow_hidden()
    .items_center()
    .justify_center()
    .rounded(r)
    .bg(bg)
    .border_1()
    .border_color(border)
    .text_color(fg)
    .hover((s) => s.bg(hoverBg).border_color(hoverBorder).text_color(hoverFg))
    .active((s) => s.bg(activeBg).pt(py + 1));

  if (opts.w !== undefined || opts.size !== undefined || opts.flex1) {
    face = face.w_full();
  }
  if (opts.h !== undefined || opts.size !== undefined) {
    face = face.flex_1().min_h(0);
  }
  if (opts.flex1) face = face.min_w(0);
  if (px) face = face.px(px);
  if (py) face = face.py(py);

  face = face
    .when(depth, (el) =>
      el
        .child(gradLayer(P.keyShadeFrom, P.keyShadeTo, 180))
        .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel)),
    )
    .child(
      h_flex()
        .relative()
        .items_center()
        .justify_center()
        .when(Boolean(opts.flex1), (c) => c.w_full().min_w(0))
        .gap(opts.gap ?? 0)
        .child(child),
    );

  return wrap.child(face);
}

/**
 * Recessed tactile hardware trough (search bar, Files/Changes segmented track, count pills).
 */
export function well(P, child, opts = {}) {
  const r = opts.rounded ?? 5;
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
    .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.wellShade))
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
