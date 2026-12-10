import { View, div } from "gpui-kit";
import { layoutOptions, props, theme } from "herdr";
import { palette, trimBar } from "./kit.js";
import { MixtapeSide } from "./side.js";
import { MixtapeTabs } from "./tabs.js";
import { MixtapePane } from "./pane.js";

export default class MixtapeMod extends View {
  init(p, cx) {
    const o = props() ?? {};
    if (o.hidden || o.part === "tabs") {
      this.role = "tabs";
      this.delegate = new MixtapeTabs();
      this.delegate.init(p, cx);
      return;
    }
    if (o.part === "pane") {
      this.role = "pane";
      this.delegate = new MixtapePane();
      this.delegate.init(p, cx);
      return;
    }
    if (
      o.menu ||
      o.part === "menu" ||
      o.part === "top" ||
      o.part === "spaces" ||
      o.part === "agents" ||
      o.part === "foot"
    ) {
      this.role = "side";
      this.delegate = new MixtapeSide();
      this.delegate.init(p, cx);
      return;
    }
    this.role = "trim";
  }

  render(cx) {
    if (this.delegate) return this.delegate.render(cx);
    if (layoutOptions().brand_trim === false) {
      return div().w_full().h(0);
    }
    return trimBar(palette(theme()), 3);
  }
}
