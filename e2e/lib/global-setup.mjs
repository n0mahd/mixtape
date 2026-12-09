import { RUN_DIR, buildBinaries } from "./world.mjs";
import { prepareSeedTemplate } from "./seed.mjs";

export default function globalSetup() {
  buildBinaries();
  prepareSeedTemplate(RUN_DIR);
}
