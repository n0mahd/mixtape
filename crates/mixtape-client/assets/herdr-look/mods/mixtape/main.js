import { View, div } from "gpui-kit";
import { h_flex } from "gpui-base";
import { layoutOptions } from "herdr";

const BRAND_STRIPES = [
  "#FF4436",
  "#FF8A1F",
  "#FFB800",
  "#3DBE7A",
  "#3EC6E0",
];

export default class MixtapeBrandTrim extends View {
  render() {
    if (layoutOptions().brand_trim === false) {
      return div().w_full().h(0);
    }
    return h_flex()
      .size_full()
      .h(3)
      .children(BRAND_STRIPES.map((color) => div().flex_1().h_full().bg(color)));
  }
}
