import { div, image, svg } from "gpui-kit";
import { h_flex, v_flex, ScrollHandle } from "gpui-base";
import {
  agents,
  checking,
  exec,
  focused,
  hc,
  keys,
  layout,
  layoutOptions,
  machines,
  openOverlay,
  closeOverlay,
  panes,
  props,
  run,
  setAgentOrder,
  setShared,
  shared,
  spaces,
  terminals,
  theme,
  updates,
  watchFolder,
  window as appWindow,
} from "herdr";
import {
  SIDEBAR,
  DEFAULT_SIDEBAR_WIDTH,
  expanded,
  findNode,
  sidebarMode,
  rememberWidth,
  toggleSidebar,
} from "./sidebar.js";
import {
  SPECTRAL_SWATCHES,
  palette,
  luminance,
  gradLayer,
  grainLayer,
  keycap,
  well,
  countPill,
  sectionDash,
  trimBar,
} from "./kit.js";

// ---- Shared helpers & icons

export function formatShortcut(rawKeys, mac) {
  const labels = mac
    ? { control: "⌃", alt: "⌥", shift: "⇧", platform: "⌘", function: "Fn" }
    : { control: "Ctrl", alt: "Alt", shift: "⇧", platform: "Super", function: "Fn" };
  const modifier = new Map([
    ["ctrl", "control"],
    ["alt", "alt"],
    ["shift", "shift"],
    ["fn", "function"],
    ["cmd", "platform"],
    ["super", "platform"],
    ["win", "platform"],
    ["secondary", mac ? "platform" : "control"],
  ]);
  const keyLabels = new Map([
    ...Object.entries(labels),
    ["escape", "Esc"],
    ["pageup", "Page Up"],
    ["pagedown", "Page Down"],
  ]);
  const lowerAscii = (text) => text.replace(/[A-Z]/g, (letter) => letter.toLowerCase());

  return (rawKeys ?? "")
    .split(/\p{White_Space}+/u)
    .filter(Boolean)
    .map((stroke) => {
      const parts = stroke.split("-");
      const held = new Set();
      let key;
      for (let i = 0; i < parts.length; i++) {
        const part = parts[i];
        const lower = lowerAscii(part);
        const mod = modifier.get(lower);
        if (mod) {
          held.add(mod);
        } else if (i === parts.length - 1) {
          if (/^[A-Z]$/.test(part)) held.add("shift");
          key = lower;
        } else if (parts[i + 1] === "" && stroke.endsWith("-")) {
          key = "-";
          break;
        } else if (parts[i + 1].length > 1 && parts[i + 1].startsWith(">")) {
          key = part;
          i++;
        } else {
          return stroke;
        }
      }
      if (key === undefined) {
        key = ["shift", "control", "alt", "platform", "function"].find((mod) => held.has(mod));
        if (key === undefined) return stroke;
        held.delete(key);
      }
      const first = [...key][0] ?? "";
      const lbl = keyLabels.get(key) ?? first.toUpperCase() + key.slice(first.length);
      return [
        ...Object.keys(labels)
          .filter((mod) => held.has(mod))
          .map((mod) => labels[mod]),
        lbl,
      ].join(mac ? "" : " ");
    })
    .join(", ");
}

function chromeIcon(name, size) {
  return svg(`mods/workspace-chrome/${name}.svg`).size(size).flex_none();
}

// ---- Spaces

function place(s, ps) {
  const tabs = new Set((s.tabs ?? []).map((c) => c.id));
  return ps.find((p) => tabs.has(p.tab) && p.cwd)?.cwd || s.folder;
}

function spaceLocations(sp, ps) {
  const spaceByTab = new Map();
  const cwdBySpace = new Map();
  for (const s of sp) for (const tab of s.tabs ?? []) spaceByTab.set(tab.id, s.id);
  for (const pane of ps) {
    const id = spaceByTab.get(pane.tab);
    if (id && pane.cwd && !cwdBySpace.has(id)) cwdBySpace.set(id, pane.cwd);
  }
  const locations = sp.map((s) => {
    const machine = s.machine ?? null;
    const cwd = cwdBySpace.get(s.id) ?? s.folder;
    return { machine, cwd, key: JSON.stringify([machine, cwd]) };
  });
  return { spaceByTab, locations };
}

const RAIL_CELL = 32;
const SIDE_MIN = 48;
const railCell = (el) => h_flex().flex_none().justify_center().child(el);
const base = (path) => path.replace(/\/+$/, "").split("/").pop();
const repoName = (common) => {
  if (common.endsWith("/.git")) return base(common.slice(0, -5));
  const own = base(common);
  return own === ".bare" ? base(common.slice(0, -own.length - 1)) : own.replace(/\.git$/, "");
};
const FALLBACK = 60000;
const AT_ONCE = 6;

async function both(a, b) {
  const done = await Promise.allSettled([a, b]);
  const failed = done.find((d) => d.status === "rejected");
  if (failed) throw failed.reason;
  return done.map((d) => d.value);
}

const LEGACY_TOKEN_MAP = {
  ansi1: "#FF4436",
  ansi2: "#3DBE7A",
  ansi3: "#FFB800",
  ansi4: "#7C6CF0",
  ansi5: "#D85AA8",
  ansi6: "#3EC6E0",
};

const PALETTE = SPECTRAL_SWATCHES;
const DEFAULT_COLOR = "#3EC6E0";
const lettersOn = () => layoutOptions().space_marks === "letter";

const EMOJI =
  /^(?:[#*0-9]\uFE0F?\u20E3|\p{Regional_Indicator}{2}|(?:\p{Emoji_Presentation}|(?=[\u{1F000}-\u{1FFFF}])\p{Extended_Pictographic}|\p{Extended_Pictographic}(?=\uFE0F)|\p{Emoji_Modifier_Base}(?=\p{Emoji_Modifier}))\uFE0F?[\p{Emoji_Modifier}\u{E0020}-\u{E007F}]*(?:\u200D\p{Extended_Pictographic}\uFE0F?\p{Emoji_Modifier}?)*)(?![\p{Grapheme_Extend}\p{Emoji_Modifier}\u200D])/u;

function resolveSpaceColor(t, P, color) {
  const key = color ?? DEFAULT_COLOR;
  if (typeof key === "string" && /^#[0-9a-f]{6}$/i.test(key)) {
    const idx = SPECTRAL_SWATCHES.findIndex(([hex]) => hex.toLowerCase() === key.toLowerCase());
    if (idx >= 0) return P.spectral[idx];
    return key;
  }
  const mapped = LEGACY_TOKEN_MAP[key];
  if (mapped) {
    const idx = SPECTRAL_SWATCHES.findIndex(([hex]) => hex === mapped);
    if (idx >= 0) return P.spectral[idx];
    return mapped;
  }
  return t?.[key] ?? P.spectral[4];
}

function spaceTile(P, name, fill, active) {
  const emoji = EMOJI.exec(name)?.[0];
  const letters = lettersOn();
  if (letters) {
    const glyphChar = emoji ?? ([...name][0]?.toUpperCase() ?? "?");
    return h_flex()
      .relative()
      .overflow_hidden()
      .size(20)
      .flex_none()
      .rounded(5)
      .bg(P.keyMid)
      .border_1()
      .border_color(active ? P.keyBorderHover : P.keyBorder)
      .shadow_xs()
      .items_center()
      .justify_center()
      .child(gradLayer(P.keySheenTop, P.keySheenBot, 180))
      .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
      .child(
        div()
          .relative()
          .pb(2)
          .text_size(10)
          .font_bold()
          .text_color(P.ink)
          .child(glyphChar),
      )
      .child(div().absolute().bottom(1.5).left(3).right(3).h(2.5).rounded(1.5).bg(fill));
  }
  if (emoji) {
    return h_flex()
      .size(18)
      .flex_none()
      .items_center()
      .justify_center()
      .text_size(13)
      .child(emoji);
  }
  return h_flex()
    .relative()
    .overflow_hidden()
    .size(16)
    .flex_none()
    .rounded(4)
    .bg(P.keyMid)
    .border_1()
    .border_color(active ? P.keyBorderHover : P.keyBorder)
    .items_center()
    .justify_center()
    .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
    .child(div().relative().w(8).h(4).rounded(1.5).bg(fill));
}

function glyph(status) {
  return status === "blocked" || status === "done" ? "●" : "·";
}

function tone(t, P, status) {
  if (status === "blocked") return P.laneAmber;
  if (status === "done") return P.laneGreen;
  if (status === "working") return P.laneCyan;
  return t?.[status] ?? P.dim;
}

async function coreMachines() {
  const result = await hc(["machine", "ls", "--json"]);
  return result.code === 0
    ? (JSON.parse(result.stdout).machines ?? []).filter((m) => !m.temporary)
    : null;
}

class SpaceList {
  constructor(cx, persist) {
    this.persist = persist;
    this.git = {};
    this.checked = {};
    this.unsure = new Set();
    this.pending = new Set();
    this.busy = {};
    this.ready = {};
    this.at = {};
    this.watching = new Map();
    this.shown = new Set(spaces().map((s) => s.id));
    this.born = {};
    this.pressed = null;
    this.over = null;
    this.activeAt = -1;
    this.machines = [];
    this.machinesLoaded = false;
    try {
      this.reconnecting = JSON.parse(localStorage.getItem("machines.reconnecting") ?? "{}");
      if (
        !this.reconnecting ||
        typeof this.reconnecting !== "object" ||
        Array.isArray(this.reconnecting)
      ) {
        this.reconnecting = {};
      }
      for (const state of Object.values(this.reconnecting)) state.busy = false;
    } catch {
      this.reconnecting = {};
    }
    try {
      this.folded = new Set(JSON.parse(localStorage.getItem("machines.folded") ?? "[]"));
    } catch {
      this.folded = new Set();
    }
    if (checking()) return;
    this.refreshMachines(cx);
    cx.timer.every(15000, (cx) => {
      if (appWindow()?.visible) this.refreshMachines(cx);
    });
    cx.timer.every(250, (cx) => {
      if (appWindow()?.visible) this.checkNew(cx);
    });
  }

  save(key, value) {
    if (this.persist) localStorage.setItem(key, JSON.stringify(value));
  }

  checkNew(cx) {
    const now = Date.now();
    const sp = spaces();
    const ms = machines();
    for (const s of sp) if (!this.shown.has(s.id)) this.born[s.id] ??= now;
    const due = this.due(now, sp, panes(), ms);
    if (due.size) this.refreshGit(due, cx);
    if (sp.some((s) => !this.shown.has(s.id)) || this.orderingDue(now, ms)) cx.notify();
  }

  due(now, sp, ps, ms) {
    const { spaceByTab, locations } = spaceLocations(sp, ps);
    const at = Object.fromEntries(sp.map((s, i) => [s.id, locations[i].key]));
    const placeByKey = new Map();
    for (const loc of locations) if (loc.cwd) placeByKey.set(loc.key, loc.machine);
    const allKeys = new Set(placeByKey.keys());
    for (const k of Object.keys(this.git)) {
      if (!allKeys.has(k)) {
        delete this.git[k];
        delete this.checked[k];
        this.unsure.delete(k);
      }
    }
    const repos = new Set(Object.values(this.git).filter(Boolean).map((g) => g.repo));
    for (const [repo, pending] of this.watching) {
      if (!repos.has(JSON.stringify([null, repo]))) {
        this.watching.delete(repo);
        pending.cancel();
      }
    }
    const due = new Set([...allKeys].filter((k) => !(k in this.git)));
    for (const [id, k] of Object.entries(at)) {
      if (this.at[id] && this.at[id] !== k && allKeys.has(k)) due.add(k);
    }
    this.at = at;
    const busy = {};
    for (const p of ps) {
      const space = spaceByTab.get(p.tab);
      if (!p.terminal || !space) continue;
      busy[p.pane] = p.status === "working" || !(p.program?.shell || p.program?.agent);
      if (this.busy[p.pane] && !busy[p.pane]) {
        this.sameRepo(at[space], allKeys).forEach((k) => due.add(k));
      }
    }
    this.busy = busy;
    const returned = new Set();
    for (const m of ms) {
      const ready = m.layout === "ready";
      if (ready && this.ready[m.name] === false) returned.add(m.name);
      this.ready[m.name] = ready;
    }
    const active = appWindow()?.active;
    for (const [key, machine] of placeByKey) {
      if (returned.has(machine)) due.add(key);
      if (
        active &&
        (this.git[key] || this.unsure.has(key)) &&
        !this.folded.has(machine) &&
        now - (this.checked[key] ?? 0) > FALLBACK
      ) {
        due.add(key);
      }
    }
    return due;
  }

  sameRepo(key, allKeys) {
    const repo = this.git[key]?.repo;
    return [key, ...(repo ? [...allKeys].filter((k) => this.git[k]?.repo === repo) : [])];
  }

  refreshMachines(cx) {
    cx.spawn(async (cx) => {
      try {
        const known = await coreMachines();
        if (known) {
          this.machines = known;
          this.machinesLoaded = true;
          let repaired = false;
          for (const machine of known) {
            if (machine.state !== "connected" || !Object.hasOwn(this.reconnecting, machine.name)) {
              continue;
            }
            if (this.reconnecting[machine.name].busy) continue;
            delete this.reconnecting[machine.name];
            repaired = true;
          }
          if (repaired) this.save("machines.reconnecting", this.reconnecting);
        }
      } catch {}
      cx.notify();
    });
  }

  rebuilt(machine) {
    return (
      machine?.state === "unreachable" &&
      /^a different core answers there \("[^"]+"\)$/.test(machine.why ?? "")
    );
  }

  reconnect(machine, cx) {
    const name = machine.name;
    if (this.reconnecting[name]?.busy) return;
    const state = (this.reconnecting[name] ??= { machine, removed: false });
    state.busy = true;
    state.error = null;
    this.save("machines.reconnecting", this.reconnecting);
    cx.notify();
    cx.spawn(async (cx) => {
      try {
        const ask = async (args) => {
          const r = await hc([...args, "--json"]);
          if (r.code !== 0) {
            let error;
            try {
              error = JSON.parse(r.stdout || r.stderr).error?.message;
            } catch {}
            throw new Error(error || r.stderr || r.stdout || "Couldn't connect.");
          }
        };
        if (!state.removed) {
          await ask(["machine", "rm", name]);
          state.removed = true;
          this.save("machines.reconnecting", this.reconnecting);
        }
        const args = ["machine", "add"];
        if (machine.via) args.push("--via", machine.target);
        else args.push(machine.target);
        args.push("--name", name);
        if (machine.session) args.push("--session", machine.session);
        if (machine.temporary) args.push("--temp");
        await ask(args);
        this.folded.delete(name);
        this.save("machines.folded", [...this.folded]);
        delete this.reconnecting[name];
      } catch (e) {
        state.error = String(e.message ?? e);
        state.busy = false;
      }
      this.save("machines.reconnecting", this.reconnecting);
      this.refreshMachines(cx);
      cx.notify();
    });
  }

  refreshGit(keysToCheck, cx) {
    for (const k of keysToCheck) this.pending.add(k);
    if (this.refreshing) return;
    this.refreshing = true;
    cx.spawn(async (cx) => {
      while (this.pending.size) {
        const batch = [...this.pending];
        this.pending.clear();
        let next = 0;
        await Promise.all(
          Array.from({ length: Math.min(AT_ONCE, batch.length) }, async () => {
            while (next < batch.length) await this.check(batch[next++], cx);
          }),
        );
      }
      this.refreshing = false;
      cx.notify();
    });
  }

  async check(key, cx) {
    const [on, cwd] = JSON.parse(key);
    this.checked[key] = Date.now();
    this.unsure.delete(key);
    try {
      const [r, common] = await both(
        exec("git", ["rev-parse", "--path-format=absolute", "--show-toplevel"], { cwd, on }),
        exec("git", ["rev-parse", "--path-format=absolute", "--git-common-dir"], { cwd, on }),
      );
      if (r.code !== 0 || common.code !== 0) {
        if (!/not a git repository/i.test(r.code !== 0 ? r.stderr : common.stderr)) {
          this.unsure.add(key);
          this.git[key] ??= null;
        } else {
          this.git[key] = null;
        }
        return;
      }
      const top = r.stdout.replace(/\n$/, "");
      const repo = common.stdout.replace(/\n$/, "");
      const [branch, counts] = await both(
        exec("git", ["symbolic-ref", "-q", "HEAD"], { cwd, on }),
        exec("git", ["rev-list", "--left-right", "--count", "HEAD...@{upstream}"], { cwd, on }),
      );
      const name = repoName(repo);
      const [ahead, behind] =
        counts.code === 0 ? counts.stdout.trim().split(/\s+/).map(Number) : [0, 0];
      const info = {
        name,
        branch: branch.code === 0 ? branch.stdout.trim().replace(/^refs\/heads\//, "") : "(detached)",
        ahead,
        behind,
        repo: JSON.stringify([on, repo]),
        linked: repo !== `${top}/.git`,
      };
      this.git[key] = info;
      if (!on) this.watch(repo, cx);
    } catch {
      this.git[key] ??= null;
      this.unsure.add(key);
    }
  }

  watch(repo, cx) {
    if (this.watching.has(repo)) return;
    const pending = watchFolder(repo);
    this.watching.set(repo, pending);
    cx.spawn(async (cx) => {
      let current = pending;
      try {
        for (;;) {
          await current;
          if (this.watching.get(repo) !== current) return;
          const mine = JSON.stringify([null, repo]);
          const repoKeys = Object.keys(this.git).filter((k) => this.git[k]?.repo === mine);
          if (!repoKeys.length) break;
          this.refreshGit(repoKeys, cx);
          current = watchFolder(repo);
          this.watching.set(repo, current);
        }
      } catch {}
      if (this.watching.get(repo) === current) this.watching.delete(repo);
    });
  }

  menu(w) {
    openOverlay({
      mod: "mixtape",
      kind: "popup",
      width: 244,
      height: 274,
      props: { part: "menu", menu: "space", space: w.id },
    });
  }

  orderingDue(now, ms) {
    return (
      this.ordering &&
      now - this.ordering.at >= 1000 &&
      this.ordering.machines.every((name) =>
        ms.some((m) => m.name === name && m.layout === "ready"),
      )
    );
  }

  ordered(sp, ms) {
    const { locations } = spaceLocations(sp, panes());
    const now = Date.now();
    const list = sp.map((w, i) => {
      const key = locations[i].key;
      if (!this.shown.has(w.id) && (key in this.git || now - (this.born[w.id] ??= now) > 1500)) {
        this.shown.add(w.id);
      }
      return { w, i, g: this.git[key] ?? null };
    });
    const mains = new Set(list.filter((r) => r.g && !r.g.linked).map((r) => r.g.repo));
    const nested = (r) => r.g?.linked && mains.has(r.g.repo);
    const worktrees = new Map();
    for (const r of list) {
      if (!nested(r)) continue;
      if (!worktrees.has(r.g.repo)) worktrees.set(r.g.repo, []);
      worktrees.get(r.g.repo).push({ ...r, tree: true });
    }
    const out = [];
    const placed = new Set();
    for (const r of list) {
      if (nested(r)) continue;
      out.push({ ...r, tree: false });
      if (!r.g || r.g.linked || placed.has(r.g.repo)) continue;
      placed.add(r.g.repo);
      for (const k of worktrees.get(r.g.repo) ?? []) out.push(k);
    }
    const order = sp.map((w) => w.id);
    const target = out.map((r) => r.w.id);
    const key = JSON.stringify([order, target, ms]);
    if (order.every((id, i) => id === target[i])) {
      this.ordering = null;
    } else if (this.ordering?.key !== key || this.orderingDue(now, ms)) {
      const moved = new Set();
      this.ordering = { key, at: Date.now(), machines: [] };
      for (let i = 0; i < out.length; i++) {
        const from = order.indexOf(out[i].w.id);
        if (from === i) continue;
        run("space.move", { id: out[i].w.id, index: i + 1 });
        moved.add(out[i].w.machine ?? null);
        order.splice(i, 0, order.splice(from, 1)[0]);
      }
      this.ordering.machines = [...moved];
    }
    return out.filter((r) => this.shown.has(r.w.id));
  }

  grouped(t, P, collapsed, sp, ms, colors) {
    const rows = this.ordered(sp, ms);
    const fromIndex = this.pressed === null ? -1 : sp.findIndex((s) => s.id === this.pressed);
    const draw = (r) => {
      const fill = resolveSpaceColor(t, P, colors[r.w.id]);
      return collapsed ? this.compact(r, t, P, fill) : this.row(r, t, P, fill, fromIndex, sp);
    };
    this.activeAt = -1;
    let before = 0;
    const remote = [
      ...new Set([
        ...rows.map((r) => r.w.machine).filter(Boolean),
        ...this.machines.map((m) => m.name),
        ...Object.keys(this.reconnecting),
      ]),
    ].sort();
    const loading = (m) => {
      const lyt = ms.find((k) => k.name === m)?.layout;
      return (
        lyt === "loading" ||
        (!lyt && this.machines.some((k) => k.name === m && k.state === "connected")) ||
        sp.some((s) => (s.machine ?? null) === m && !this.shown.has(s.id))
      );
    };
    const loadingRow = (m) =>
      h_flex()
        .id(`machine-loading-${m ?? "local"}`)
        .h(28)
        .flex_none()
        .px(collapsed ? 0 : 8)
        .items_center()
        .when(collapsed, (el) => el.justify_center())
        .text_size(12)
        .text_color(P.dim)
        .child(collapsed ? "…" : "Loading…");
    if (!remote.length) {
      if (loading(null) && !rows.length) return [loadingRow(null)];
      this.activeAt = rows.findIndex((r) => r.w.active);
      return rows.map(draw);
    }
    const machineNames = [null, ...remote];
    return machineNames.flatMap((m) => {
      const mine = rows.filter((r) => (r.w.machine ?? null) === m);
      const repair = this.reconnecting[m];
      const machine = this.machines.find((k) => k.name === m) ?? repair?.machine;
      const connected = !m || machine?.state === "connected";
      const rebuilt = this.rebuilt(machine) || !!repair;
      const login = machine?.state === "needs_login" ? `hc machine login ${m}` : null;
      const folded = this.folded.has(m);
      const mIcon = svg(`mods/workspace-chrome/${m ? "server" : "monitor"}.svg`).size(13).flex_none();
      const badge = div()
        .absolute()
        .right(-3)
        .bottom(-2)
        .size(6)
        .rounded(3)
        .border_1()
        .border_color(P.plate)
        .bg(connected ? P.laneGreen : P.dim);
      const head = h_flex()
        .id(`machine-${m ?? "local"}`)
        .h(26)
        .flex_none()
        .px(collapsed ? 0 : 8)
        .gap(7)
        .items_center()
        .rounded(6)
        .text_size(11)
        .text_color(P.dim)
        .when(collapsed, (el) =>
          el
            .mt(4)
            .w(RAIL_CELL)
            .justify_center()
            .tooltip(
              login
                ? `${m} needs a login: run ${login}. Click for Copy.`
                : m
                  ? `${m} · ${connected ? "connected" : (machine?.state ?? "asleep").replace(/_/g, " ")}`
                  : "This computer",
            ),
        )
        .cursor_pointer()
        .hover((s) => s.bg(P.rowHover))
        .on_click((_e, cx) => {
          if (collapsed && login) {
            run("app.settings", { section: "machines" });
            return;
          }
          folded ? this.folded.delete(m) : this.folded.add(m);
          this.save("machines.folded", [...this.folded]);
          cx.notify();
        })
        .when(machine?.keeps_running_after_logout === false, (el) =>
          el.child(
            div()
              .id(`machine-logout-${m}`)
              .flex_none()
              .text_color(P.laneAmber)
              .tooltip("Agents stop when you disconnect. Click for the fix.")
              .on_click((_e, cx) => {
                cx.stop_propagation();
                openOverlay({ mod: "machine-add", kind: "dialog", width: 560 });
              })
              .child("⚠"),
          ),
        )
        .when(!collapsed, (el) => el.child(mIcon))
        .when(collapsed, (el) =>
          el.child(div().relative().flex_none().child(mIcon).when(Boolean(m), (e) => e.child(badge))),
        )
        .when(!collapsed, (el) =>
          el
            .child(div().flex_1().truncate().font_medium().child(m ?? "This computer"))
            .when(!connected && !rebuilt && !login, (e) =>
              e.child(
                div()
                  .flex_none()
                  .child((machine?.state ?? "asleep").replace(/_/g, " ")),
              ),
            )
            .when(rebuilt, (e) =>
              e.child(
                h_flex()
                  .flex_none()
                  .gap(3)
                  .items_center()
                  .child(div().max_w(140).truncate().child(repair?.error || "rebuilt ·"))
                  .child(
                    div()
                      .id(`machine-connect-${m}`)
                      .text_color(repair?.error ? P.laneAmber : P.muted)
                      .hover((s) => s.text_color(P.ink))
                      .tooltip(
                        repair?.error ||
                          "This machine was rebuilt or replaced. Click to connect to the new one.",
                      )
                      .on_click((_e, cx) => {
                        cx.stop_propagation();
                        this.reconnect(machine, cx);
                      })
                      .child(repair?.busy ? "Connecting…" : "Connect"),
                  ),
              ),
            )
            .when(connected, (e) =>
              e.child(
                div()
                  .id(`machine-add-${m ?? "local"}`)
                  .flex_none()
                  .px(4)
                  .rounded(4)
                  .hover((s) => s.bg(P.keyHover).text_color(P.ink))
                  .on_click((_e, cx) => {
                    cx.stop_propagation();
                    run("space.new", { machine: m ?? "" });
                  })
                  .child("+"),
              ),
            )
            .child(div().size(6).rounded(3).flex_none().bg(connected ? P.laneGreen : P.dim))
            .child(
              svg(`mods/workspace-chrome/chevron-${folded ? "right" : "down"}.svg`)
                .size(11)
                .flex_none(),
            ),
        );
      const empty = h_flex()
        .id(`machine-new-${m ?? "local"}`)
        .h(28)
        .flex_none()
        .px(collapsed ? 0 : 8)
        .gap(7)
        .items_center()
        .rounded(6)
        .text_size(12)
        .text_color(P.dim)
        .hover((s) => s.bg(P.rowHover).text_color(P.ink))
        .cursor_pointer()
        .on_click(() => run("space.new", { machine: m ?? "" }))
        .when(collapsed, (el) =>
          el
            .w(RAIL_CELL)
            .justify_center()
            .tooltip(`New space on ${m ?? "this computer"}`)
            .child(
              h_flex()
                .size(18)
                .rounded(5)
                .border_1()
                .border_color(P.keyBorder)
                .items_center()
                .justify_center()
                .child(svg("mods/workspace-chrome/plus.svg").size(10)),
            ),
        )
        .when(!collapsed, (el) =>
          el.child(svg("mods/workspace-chrome/plus.svg").size(12)).child("New space there"),
        );
      if (!collapsed && rebuilt) {
        before += 1;
        return [head];
      }
      const cell = collapsed ? railCell : (el) => el;
      const guidance =
        !collapsed && login
          ? [
              v_flex()
                .px(8)
                .pb(6)
                .gap(3)
                .flex_none()
                .child(div().text_size(11).text_color(P.laneAmber).child("needs a login: run"))
                .child(
                  h_flex()
                    .gap(5)
                    .items_center()
                    .child(
                      div()
                        .flex_1()
                        .min_w(0)
                        .truncate()
                        .tooltip(login)
                        .text_size(11)
                        .text_color(P.muted)
                        .child(login),
                    )
                    .child(
                      keycap(
                        P,
                        `machine-login-copy-${m}`,
                        div()
                          .text_size(10.5)
                          .font_semibold()
                          .child(this.copiedLogin === login ? "Copied" : "Copy"),
                        {
                          h: 20,
                          px: 6,
                          rounded: 4,
                          onClick: (_e, cx) => {
                            cx.stop_propagation();
                            cx.write_to_clipboard(login);
                            this.copiedLogin = login;
                            cx.notify();
                          },
                        },
                      ),
                    ),
                ),
            ]
          : [];
      const items = [
        cell(head),
        ...guidance,
        ...(folded ? [] : mine.length ? mine.map(draw) : [loading(m) ? loadingRow(m) : cell(empty)]),
      ];
      const first = folded ? -1 : mine.findIndex((r) => r.w.active);
      if (first >= 0) this.activeAt = before + 1 + guidance.length + first;
      before += items.length;
      return items;
    });
  }

  gitTail(g, tree, name, P) {
    const raw = g.branch ?? "detached";
    const fullName = name.toLowerCase();
    const emoji = EMOJI.exec(name)?.[0];
    const lbl = emoji ? name.slice(emoji.length).trim().toLowerCase() : fullName;
    const same = (a) => {
      const text = a.toLowerCase();
      return text === fullName || text === lbl;
    };
    const branch = same(raw) || raw === "master" || raw === "main" ? "" : raw;
    const repo = tree || same(g.name) ? "" : g.name;
    const where = [repo, branch].filter(Boolean).join(" · ");
    return h_flex()
      .flex_auto()
      .min_w(where ? SIDE_MIN : 0)
      .gap(4)
      .justify_end()
      .items_center()
      .text_size(11)
      .text_color(P.dim)
      .when(Boolean(where), (el) =>
        el.child(div().min_w(0).max_w(104).truncate().tooltip(where).child(where)),
      )
      .when(g.ahead > 0, (el) => el.child(div().flex_none().child(`↑${g.ahead}`)))
      .when(g.behind > 0, (el) => el.child(div().flex_none().child(`↓${g.behind}`)));
  }

  row({ w, i, g, tree }, t, P, fill, fromIndex, sp) {
    const on = w.active;
    const emoji = EMOJI.exec(w.name)?.[0];
    const displayName = emoji && !tree ? w.name.slice(emoji.length).trimStart() : w.name;
    return v_flex()
      .relative()
      .overflow_hidden()
      .id(`space-${w.id}`)
      .pl(on ? 12 : 8)
      .pr(8)
      .h(tree ? 28 : 32)
      .mb(2)
      .flex_none()
      .justify_center()
      .rounded(6)
      .cursor_pointer()
      .when(on, (el) =>
        el
          .bg(P.rowActiveBg)
          .border_1()
          .border_color(P.keyBorder)
          .shadow_xs()
          .child(gradLayer(P.keySheenTop, P.keySheenBot, 180))
          .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
          .child(div().absolute().bottom(0).left(0).right(0).h(2).bg(P.keyFoot))
          .child(div().absolute().left(3).top(5).bottom(5).w(3).rounded(2).bg(fill)),
      )
      .when(!on, (el) =>
        el
          .border_1()
          .border_color("#00000000")
          .hover((s) => s.bg(P.rowHover).border_color(P.keyBorder)),
      )
      .when(this.pressed === w.id && this.over !== w.id, (el) => el.opacity(0.5))
      .when(this.pressed !== null && this.over === w.id && this.pressed !== w.id, (el) =>
        el.child(
          div()
            .absolute()
            .left(0)
            .right(0)
            .h(2)
            .bg(P.accent)
            .when(fromIndex < i, (line) => line.bottom(0))
            .when(fromIndex > i, (line) => line.top(0)),
        ),
      )
      .on_mouse_down("left", () => {
        this.pressed = w.id;
        this.over = w.id;
      })
      .on_mouse_move((_e, cx) => {
        if (this.pressed === null) return;
        const source = sp.find((s) => s.id === this.pressed);
        const over = source && (source.machine ?? null) === (w.machine ?? null) ? w.id : null;
        if (this.over !== over) {
          this.over = over;
          cx.notify();
        }
      })
      .on_mouse_up("left", (_e, cx) => {
        const from = this.pressed;
        const over = this.over;
        this.pressed = null;
        this.over = null;
        if (from !== null && over === w.id && from !== w.id) {
          const index = spaces().findIndex((s) => s.id === w.id);
          if (index !== -1) run("space.move", { id: from, index: index + 1 });
        } else if (from === w.id) {
          run("space.select", { id: w.id });
        }
        cx.notify();
      })
      .on_mouse_down("right", () => this.menu(w))
      .child(
        h_flex()
          .relative()
          .gap(8)
          .items_center()
          .when(Boolean(tree), (el) =>
            el
              .pl(18)
              .child(svg("mods/workspace-chrome/branch.svg").size(12.5).flex_none().text_color(P.dim)),
          )
          .when(!tree, (el) => el.child(spaceTile(P, w.name, fill, on)))
          .child(
            div()
              .flex_initial()
              .min_w(SIDE_MIN)
              .truncate()
              .when(on, (el) => el.font_semibold())
              .text_color(on ? P.ink : P.muted)
              .child(displayName),
          )
          .child(g ? this.gitTail(g, tree, w.name, P) : div().flex_1()),
      );
  }

  compact({ w }, t, P, fill) {
    return railCell(
      h_flex()
        .id(`space-${w.id}`)
        .relative()
        .overflow_hidden()
        .w(RAIL_CELL)
        .h(28)
        .mb(2)
        .rounded(6)
        .justify_center()
        .items_center()
        .cursor_pointer()
        .when(w.active, (el) =>
          el
            .bg(P.rowActiveBg)
            .border_1()
            .border_color(P.keyBorder)
            .shadow_xs()
            .child(div().absolute().left(2).top(5).bottom(5).w(2.5).rounded(1.5).bg(fill)),
        )
        .when(!w.active, (el) =>
          el
            .border_1()
            .border_color("#00000000")
            .hover((s) => s.bg(P.rowHover).border_color(P.keyBorder)),
        )
        .on_click(() => run("space.select", { id: w.id }))
        .on_mouse_down("right", () => this.menu(w))
        .tooltip(w.name)
        .child(spaceTile(P, w.name, fill, w.active))
        .child(
          div()
            .absolute()
            .right(2)
            .top(1)
            .text_size(9)
            .text_color(tone(t, P, w.status))
            .child(glyph(w.status)),
        ),
    );
  }

  rows(t, P, collapsed, sp) {
    const ms = machines();
    const colors = { ...(shared("space.colors") ?? {}) };
    let changed = false;
    if (
      sp.length &&
      this.machinesLoaded &&
      ms.length &&
      ms.every((m) => m.layout === "ready") &&
      this.machines.every(
        (m) => m.state === "connected" && ms.some((slot) => slot.name === m.name),
      )
    ) {
      const ids = new Set(sp.map((p) => p.id));
      for (const id of Object.keys(colors)) {
        if (ids.has(id)) continue;
        delete colors[id];
        changed = true;
      }
    }
    const counts = new Map(PALETTE.map(([hex]) => [hex, 0]));
    for (const color of Object.values(colors)) {
      const normalized = LEGACY_TOKEN_MAP[color] ?? color;
      if (counts.has(normalized)) counts.set(normalized, counts.get(normalized) + 1);
    }
    for (const p of sp) {
      if (colors[p.id] || p.name === "~") continue;
      let color = PALETTE[4][0];
      for (const [hex, count] of counts) {
        if (count < counts.get(color)) color = hex;
      }
      colors[p.id] = color;
      counts.set(color, counts.get(color) + 1);
      changed = true;
    }
    if (changed) setShared("space.colors", colors);
    return this.grouped(t, P, collapsed, sp, ms, colors);
  }
}

// ---- Agents

const rank = { blocked: 4, done: 3, working: 2, idle: 1 };
const urgency = (status) => rank[status] ?? 0;
const sections = { blocked: "Needs you", done: "Done", working: "Working", idle: "Idle" };
const groupedBySpace = () => shared("agents.sort") === "grouped";

const cleanTitle = (s) =>
  (s ?? "")
    .replace(
      /^(?:\[ [!.] \] |[✋⏳]\uFE0F?(?=\s)|(?!(?:\p{Emoji}\uFE0F|[#*]\u20E3))[^\p{L}\p{N}\p{Ps}\p{Pi}\p{Emoji_Presentation}])+/u,
      "",
    )
    .trim();

function labelsFor(list) {
  const leads = new Map();
  for (const pane of panes()) {
    if (!pane.terminal) continue;
    const lead = leads.get(pane.tab);
    if (!lead || (!lead.program?.agent && (pane.program?.agent || (!lead.focused && pane.focused)))) {
      leads.set(pane.tab, pane);
    }
  }
  const tabs = new Map(spaces().flatMap((s) => s.tabs ?? []).map((tab) => [tab.id, tab]));
  const counts = new Map();
  for (const a of list) counts.set(a.tab, (counts.get(a.tab) ?? 0) + 1);
  const labels = new Map();
  const seen = new Map();
  for (const a of list) {
    const tab = tabs.get(a.tab);
    const many = counts.get(a.tab) > 1;
    const lead = many ? a : leads.get(a.tab);
    const program = lead?.program?.name;
    const live = cleanTitle(lead?.title);
    const path = /^[~/]|^[A-Za-z]:\\/.test((lead?.title ?? "").replace(/^[^\p{L}\p{N}~/]+/u, ""));
    const telling =
      live &&
      live !== (lead?.terminal ?? lead?.address) &&
      live !== program &&
      !path &&
      !live.includes("@") &&
      live.toLowerCase() !== lead?.program?.key;
    const lbl = tab
      ? (tab.name === program || !tab.named || many) && telling
        ? live
        : tab.name
      : a.title || a.program?.name || "";
    const detail = /^\d+$/.test(lbl) ? null : lbl;
    const key = JSON.stringify([a.space_name, detail]);
    seen.set(key, (seen.get(key) ?? 0) + 1);
    labels.set(a.address, { label: lbl, detail, key });
  }
  for (const entry of labels.values()) {
    if (entry.detail === null && seen.get(entry.key) > 1) entry.detail = entry.label;
  }
  return labels;
}

function age(ms) {
  const minutes = Math.floor(ms / 60000);
  if (minutes < 1) return "<1m";
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  return hours < 24 ? `${hours}h` : `${Math.floor(hours / 24)}d`;
}

function appIcon(program, size, P) {
  if (!program?.icon) return null;
  return program.tint
    ? svg(program.icon).size(size).flex_none().text_color(P.ink)
    : image(program.icon).size(size).flex_none();
}

function agentMark(P, status, compact = false) {
  if (status === "blocked") {
    return h_flex()
      .h(18)
      .px(compact ? 4 : 6)
      .flex_none()
      .items_center()
      .justify_center()
      .rounded(5)
      .bg(P.tintAmber)
      .border_1()
      .border_color(P.laneAmber + "66")
      .text_color(P.laneAmber)
      .text_size(10)
      .font_semibold()
      .child(compact ? "!" : "Needs you");
  }
  const slot = h_flex().w(14).flex_none().items_center().justify_center();
  if (status === "working") {
    return slot.child(
      svg("mods/workspace-chrome/spinner.svg")
        .size(12)
        .text_color(P.laneCyan)
        .spin(900),
    );
  }
  const dot = div().size(7).rounded_full();
  if (status === "idle") return slot.child(dot.border(1.5).border_color(P.dim));
  return status === "done" ? slot.child(dot.bg(P.laneGreen)) : slot;
}

function laneTint(P, status) {
  if (status === "working") return P.tintCyan;
  if (status === "blocked") return P.tintAmber;
  if (status === "done") return P.tintGreen;
  return null;
}

function laneColor(P, status) {
  if (status === "working") return P.laneCyan;
  if (status === "blocked") return P.laneAmber;
  if (status === "done") return P.laneGreen;
  return null;
}

function helperChoices() {
  try {
    const value = JSON.parse(localStorage.getItem("helpers.folded") ?? "{}");
    return value && typeof value === "object" && !Array.isArray(value) ? value : {};
  } catch {
    return {};
  }
}

const saveHelperChoices = (choices) => {
  if (!checking()) localStorage.setItem("helpers.folded", JSON.stringify(choices));
};

class AgentList {
  constructor(cx, persist) {
    this.persist = persist;
    this.idleOpen = localStorage.getItem("idle.open") === "true";
    this.folded = new Set();
    this.pendingPins = new Map();
    this.writingPins = new Set();
    this.restoringPins = new Set();
    try {
      this.changed = JSON.parse(localStorage.getItem("agents.changed") ?? "{}");
    } catch {
      this.changed = {};
    }
    if (!this.changed || typeof this.changed !== "object" || Array.isArray(this.changed)) {
      this.changed = {};
    }

    if (persist) {
      cx.timer.every(30000, (cx) => {
        if (appWindow()?.visible && agents().length) cx.notify();
      });
    }
  }

  restorePins(all) {
    const stored = localStorage.getItem("agents.pendingPins");
    if (!stored) return;
    let pins;
    try {
      pins = JSON.parse(stored);
    } catch {
      return;
    }
    if (!Array.isArray(pins) || !pins.length) return;

    const live = new Map(
      all.filter((terminal) => terminal.state === "live").map((terminal) => [terminal.address, terminal]),
    );
    const pending = pins.filter((address) => {
      if (typeof address !== "string" || !address) return false;
      const terminal = live.get(address);
      if (!terminal || terminal.labels?.["herdr.pinned"]) {
        this.restoringPins.delete(address);
        return !terminal;
      }
      if (!this.restoringPins.has(address)) {
        this.restoringPins.add(address);
        run("terminal.pin", { terminal: address, pinned: true });
      }
      return true;
    });
    if (pending.length !== pins.length) {
      localStorage.setItem("agents.pendingPins", JSON.stringify(pending));
    }
  }

  togglePin(agent, cx) {
    const request = this.pendingPins.get(agent.address);
    this.writePin(agent.address, !(request?.visible ? request.pinned : agent.pinned), cx);
  }

  writePin(address, pinned, cx) {
    const request = { pinned, accepted: false, visible: true };
    this.pendingPins.set(address, request);
    this.hovered = null;
    cx.notify();
    cx.timer.after(4000, (cx) => {
      if (this.pendingPins.get(address) !== request) return;
      request.visible = false;
      if (request.accepted) this.pendingPins.delete(address);
      cx.notify();
    });
    if (this.writingPins.has(address)) return;
    this.writingPins.add(address);
    cx.spawn(async (cx) => {
      try {
        for (let next = this.pendingPins.get(address); next; next = this.pendingPins.get(address)) {
          let accepted = false;
          try {
            const result = await hc(["label", address, `herdr.pinned=${next.pinned ? "1" : ""}`]);
            accepted = result.code === 0;
          } catch {}
          if (this.pendingPins.get(address) !== next) continue;
          if (accepted && next.visible) next.accepted = true;
          else this.pendingPins.delete(address);
          cx.notify();
          break;
        }
      } finally {
        this.writingPins.delete(address);
      }
    });
  }

  track(list, now) {
    let dirty = false;
    for (const a of list) {
      const status = a.status === "done" ? "idle" : a.status;
      const previous = this.changed[a.address];
      if (previous && typeof previous.at === "number" && (previous.s ?? previous.status) === status) continue;
      this.changed[a.address] = { s: status, at: now };
      dirty = true;
    }
    if (!dirty) return;
    const addresses = new Set(list.map((a) => a.address));
    for (const [address, entry] of Object.entries(this.changed)) {
      if (!addresses.has(address) && (typeof entry?.at !== "number" || now - entry.at > 30 * 86400000)) {
        delete this.changed[address];
      }
    }
    if (this.persist) {
      const choices = helperChoices();
      const stale = Object.keys(choices).filter((a) => !addresses.has(a) && !(a in this.changed));
      if (stale.length) {
        for (const a of stale) delete choices[a];
        saveHelperChoices(choices);
      }
      localStorage.setItem("agents.changed", JSON.stringify(this.changed));
    }
  }

  row(t, P, a, { label: lbl, detail }, members, now, byPriority, folded, forced) {
    const toggle = (_e, cx) => {
      cx.stop_propagation();
      saveHelperChoices({ ...helperChoices(), [a.address]: !folded });
      cx.notify();
    };
    const duration = age(now - (this.changed[a.address]?.at ?? now));
    const machine = a.address.includes("/") ? a.address.split("/")[0] : null;
    const pic = appIcon(a.program, 15, P);
    const full = byPriority || a.pinned;
    const title = full
      ? a.space_name || lbl
      : (detail ?? (/^\d+$/.test(lbl) ? a.program?.name || lbl : lbl));
    const helperStatus = members.reduce(
      (top, kid) => (urgency(kid.status) > urgency(top) ? kid.status : top),
      null,
    );
    const tint = laneTint(P, a.status);
    const led = laneColor(P, a.status);

    let ledBar = led
      ? div().absolute().left(3).top(5).bottom(5).w(3).rounded(2).bg(led)
      : null;
    if (ledBar && a.status === "working") {
      ledBar = ledBar.loop("opacity", { from: 0.4, to: 1, period: 1200 });
    }

    return h_flex()
      .id(`agent-${a.address}`)
      .relative()
      .overflow_hidden()
      .h(32)
      .mb(2)
      .pl(led ? 12 : 8)
      .pr(8)
      .gap(7)
      .rounded(6)
      .flex_none()
      .items_center()
      .when(Boolean(tint), (el) => el.bg(tint))
      .when(a.focused, (el) =>
        el
          .when(!tint, (e) => e.bg(P.rowActiveBg))
          .border_1()
          .border_color(P.keyBorder)
          .shadow_xs()
          .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel)),
      )
      .when(!a.focused, (el) =>
        el
          .border_1()
          .border_color("#00000000")
          .hover((s) => s.border_color(P.keyBorder).when(!tint, (h) => h.bg(P.rowHover))),
      )
      .cursor_pointer()
      .tooltip([a.space_name, detail, machine].filter(Boolean).join(" · "))
      .on_hover((over, cx) => {
        if (over) this.hovered = a.address;
        else if (this.hovered === a.address) this.hovered = null;
        cx.notify();
      })
      .on_click(() => run("pane.focus", { pane: a.pane }))
      .when(Boolean(ledBar), (el) => el.child(ledBar))
      .when(Boolean(pic), (el) =>
        el.child(
          div()
            .id(`agent-icon-${a.address}`)
            .relative()
            .flex_none()
            .child(pic)
            .when(members.length > 0 && !forced, (ic) => ic.on_click(toggle)),
        ),
      )
      .child(
        h_flex()
          .relative()
          .flex_1()
          .min_w(0)
          .items_center()
          .gap(5)
          .child(
            div()
              .min_w(0)
              .max_w(full && detail ? 112 : 200)
              .truncate()
              .when(a.focused, (e) => e.font_semibold())
              .text_color(a.status === "idle" && !a.focused ? P.muted : P.ink)
              .child(title),
          )
          .when(full && Boolean(detail), (el) =>
            el.child(div().flex_1().min_w(0).truncate().text_color(P.dim).child(`· ${detail}`)),
          ),
      )
      .when(Boolean(machine), (el) =>
        el.child(div().relative().text_size(10).text_color(P.dim).child(machine)),
      )
      .when(members.length > 0, (el) =>
        el.child(
          h_flex()
            .id(`helper-fold-${a.address}`)
            .relative()
            .gap(2)
            .flex_none()
            .items_center()
            .text_size(11.5)
            .text_color(folded ? laneColor(P, helperStatus) ?? P.dim : P.dim)
            .when(!forced, (btn) =>
              btn
                .h(18)
                .px(3)
                .rounded(4)
                .cursor_pointer()
                .hover((s) => s.bg(P.rowHover).text_color(P.ink))
                .on_click(toggle)
                .tooltip(folded ? "Show helpers" : "Hide helpers"),
            )
            .child(svg(`mods/workspace-chrome/chevron-${folded ? "right" : "down"}.svg`).size(11))
            .when(folded, (btn) => btn.child(String(members.length))),
        ),
      )
      .when(this.hovered === a.address, (el) =>
        el.child(
          div()
            .id(`pin-${a.address}`)
            .relative()
            .p(2)
            .rounded(4)
            .flex_none()
            .text_color(P.dim)
            .cursor_pointer()
            .hover((s) => s.bg(P.keyHover).text_color(P.ink))
            .tooltip(a.pinned ? "Unpin" : "Pin to the top")
            .on_click((_e, cx) => {
              cx.stop_propagation();
              this.togglePin(a, cx);
            })
            .child(svg(`mods/workspace-chrome/${a.pinned ? "pin-off" : "pin"}.svg`).size(13)),
        ),
      )
      .when(this.hovered !== a.address, (el) =>
        el.child(div().relative().flex_none().text_size(11).text_color(P.dim).child(duration)),
      )
      .child(agentMark(P, a.status, byPriority && !a.pinned));
  }

  subRow(P, parent, { terminal: k, status, lines }, shown, listed, byPriority) {
    const pic = appIcon(k.program, 14, P);
    const active = k.address === shown;
    return h_flex()
      .id(`helper-${parent}-${k.address}`)
      .h(26)
      .pl(28)
      .pr(8)
      .rounded(6)
      .flex_none()
      .items_center()
      .when(active, (el) => el.bg(P.rowActiveBg).border_1().border_color(P.keyBorder))
      .hover((s) => s.bg(P.rowHover))
      .cursor_pointer()
      .on_click(() =>
        run(listed.has(k.address) ? "pane.focus" : "terminal.peek", { terminal: k.address }),
      )
      .children(
        lines.map((line) =>
          div()
            .self_start()
            .mt(-4)
            .w(9)
            .h(17)
            .mr(4)
            .flex_none()
            .when(Boolean(line), (el) => el.border_l(1.5).border_color(P.keyBorder))
            .when(line === "└" || line === "├", (el) => el.border_b(1.5).rounded_bl(6)),
        ),
      )
      .when(Boolean(pic), (el) => el.child(div().mr(8).child(pic)))
      .child(
        div()
          .flex_1()
          .min_w(0)
          .truncate()
          .text_color(active ? P.ink : P.muted)
          .child(k.name || k.template || k.program?.name || k.address),
      )
      .child(agentMark(P, status, byPriority));
  }

  rows(t, P, rail) {
    const all = terminals();
    if (this.persist) this.restorePins(all);
    const list = agents().map((agent) => {
      const request = this.pendingPins.get(agent.address);
      if (!request?.visible) return agent;
      if (request.accepted && agent.pinned === request.pinned) {
        this.pendingPins.delete(agent.address);
        return agent;
      }
      return { ...agent, pinned: request.pinned };
    });
    const listed = new Map(list.map((a) => [a.address, a.status]));
    const families = new Map();
    for (const k of all) {
      if (!k.parent || k.state !== "live") continue;
      if (!families.has(k.parent)) families.set(k.parent, []);
      families.get(k.parent).push(k);
    }
    const tree = (parent, lead = []) => {
      const members = families.get(parent) ?? [];
      return members.flatMap((k, i) => {
        const last = i === members.length - 1;
        const st =
          listed.get(k.address) ??
          (k.status === "error" ? "blocked" : k.status === "done" ? "idle" : k.status);
        return [
          { terminal: k, status: st, lines: [...lead, last ? "└" : "├"] },
          ...tree(k.address, [...lead, last ? "" : "│"]),
        ];
      });
    };
    const helpers = new Map(list.map((a) => [a.address, tree(a.address)]));
    const nested = new Set([...helpers.values()].flatMap((ks) => ks.map((k) => k.terminal.address)));
    const statusOf = (a) =>
      [a.status, ...helpers.get(a.address).map((k) => (k.status === "done" ? "idle" : k.status))].reduce(
        (top, next) => (urgency(next) > urgency(top) ? next : top),
        null,
      );
    const now = Date.now();
    this.track(list, now);
    const top = list
      .filter((a) => rail || a.pinned || !nested.has(a.address))
      .map((a) => ({ agent: a, state: statusOf(a) }));
    const byPriority = !groupedBySpace();
    if (byPriority) {
      top.sort(
        (a, b) =>
          urgency(b.state) - urgency(a.state) ||
          (this.changed[b.agent.address]?.at ?? now) - (this.changed[a.agent.address]?.at ?? now) ||
          b.agent.seq - a.agent.seq,
      );
    }
    const pinned = top.filter((item) => item.agent.pinned);
    const rest = top.filter((item) => !item.agent.pinned);
    const ordered = [...pinned, ...rest];
    setAgentOrder(ordered.map(({ agent }) => agent.address));

    if (rail) {
      return ordered.map(({ agent: a }, i) => {
        const tint = laneTint(P, a.status);
        return h_flex()
          .flex_none()
          .justify_center()
          .child(
            h_flex()
              .id(`agent-${a.address}`)
              .w(36)
              .h(26)
              .mb(2)
              .px(2)
              .gap(3)
              .rounded(6)
              .flex_none()
              .items_center()
              .when(Boolean(tint), (el) => el.bg(tint))
              .when(a.focused, (el) => el.border_1().border_color(P.keyBorder))
              .hover((s) => s.bg(P.rowHover))
              .cursor_pointer()
              .tooltip(`${a.space_name} · ${a.tab_name}`)
              .on_click(() => run("pane.focus", { pane: a.pane }))
              .child(
                h_flex()
                  .flex_1()
                  .min_w(0)
                  .justify_end()
                  .child(
                    appIcon(a.program, 15, P) ??
                      div()
                        .text_color(a.focused ? P.ink : P.muted)
                        .child(String(i + 1)),
                  ),
              )
              .child(agentMark(P, a.status, true)),
          );
      });
    }

    const titles = labelsFor(ordered.map(({ agent }) => agent));
    const shown = focused()?.agent;
    const groups = pinned.length ? [{ id: "pinned", label: "Pinned", members: pinned }] : [];
    for (const item of rest) {
      const { agent, state } = item;
      const section = state ?? "idle";
      const id = byPriority ? `status-${section}` : `space-${agent.space}`;
      if (groups.at(-1)?.id === id) groups.at(-1).members.push(item);
      else {
        groups.push({
          id,
          label: byPriority ? sections[section] : agent.space_name,
          members: [item],
          state: byPriority ? section : null,
        });
      }
    }
    return groups.flatMap(({ id, label: grpLabel, members, state }) => {
      const idle = state === "idle";
      const open = idle ? this.idleOpen : !this.folded.has(id);
      const topState = members.reduce(
        (acc, { agent }) => (urgency(agent.status) > urgency(acc) ? agent.status : acc),
        null,
      );
      const headColor = idle ? P.muted : laneColor(P, state) ?? P.dim;
      const header = h_flex()
        .id(`agent-section-${id}`)
        .mt(4)
        .h(24)
        .px(8)
        .gap(6)
        .flex_none()
        .items_center()
        .text_size(11)
        .text_color(headColor)
        .child(div().font_semibold().truncate().child(grpLabel))
        .when(byPriority || !open, (el) => el.child(countPill(P, members.length)))
        .rounded(6)
        .hover((s) => s.bg(P.rowHover))
        .cursor_pointer()
        .on_click((_e, cx) => {
          if (idle) {
            this.idleOpen = !open;
            if (this.persist) localStorage.setItem("idle.open", String(this.idleOpen));
          } else if (open) {
            this.folded.add(id);
          } else {
            this.folded.delete(id);
          }
          cx.notify();
        })
        .child(div().flex_1())
        .when(!open && !byPriority && topState && topState !== "idle", (el) =>
          el.child(agentMark(P, topState, true)),
        )
        .when(!open || idle, (el) =>
          el.child(
            svg(`mods/workspace-chrome/chevron-${open ? "down" : "right"}.svg`)
              .size(12)
              .text_color(P.dim),
          ),
        );
      const choices = helperChoices();
      return [
        header,
        ...(open
          ? members.flatMap(({ agent: a }) => {
              const kids = helpers.get(a.address);
              const forced = kids.some((k) => k.status === "blocked");
              const folded = (choices[a.address] ?? layoutOptions().helpers === "folded") && !forced;
              return [
                this.row(t, P, a, titles.get(a.address), kids, now, byPriority, folded, forced),
                ...(folded
                  ? []
                  : kids.map((k) => this.subRow(P, a.address, k, shown, listed, byPriority))),
              ];
            })
          : []),
      ];
    });
  }
}

// ---- Menus (space context menu & machine switcher)

function machinesFromSpaces() {
  const result = new Map([[null, null]]);
  for (const space of spaces()) {
    const name = space.machine ?? null;
    if (!result.get(name) || space.active) result.set(name, space);
  }
  return result;
}

class SidebarMenu {
  constructor(options, cx) {
    this.options = options;
    this.at = 0;
    this.colors = false;
    this.colorAt = -1;
    this.focus = cx.focus_handle();
    this.focus.focus();
    if (checking()) return;
    if (options.menu !== "space") {
      this.scroll = ScrollHandle.new();
      cx.spawn(async (cx) => {
        try {
          this.coreMachines = await coreMachines();
          cx.notify();
        } catch {}
      });
      return;
    }
    const space = spaces().find((s) => s.id === options.space);
    const cwd = space && place(space, panes());
    if (!cwd) return;
    cx.spawn(async (cx) => {
      try {
        const on = space.machine;
        const [top, common] = await Promise.all([
          exec("git", ["rev-parse", "--path-format=absolute", "--show-toplevel"], { cwd, on }),
          exec("git", ["rev-parse", "--path-format=absolute", "--git-common-dir"], { cwd, on }),
        ]);
        if (top.code === 0 && common.code === 0) {
          this.git =
            common.stdout.replace(/\n$/, "") === `${top.stdout.replace(/\n$/, "")}/.git`
              ? "main"
              : "linked";
          cx.notify();
        }
      } catch {}
    });
  }

  machinesList() {
    const close = () => closeOverlay(props().overlay);
    const active = spaces().find((s) => s.active)?.machine ?? null;
    const next = machinesFromSpaces();
    const names = new Set(
      [...machines(), ...(this.coreMachines ?? [])].map((m) => m.name).filter(Boolean),
    );
    for (const remote of [...names].sort()) {
      if (!next.has(remote)) next.set(remote, null);
    }
    return [
      ...[...next].map(([name, space]) => ({
        label: name ?? "This computer",
        icon: name ? "server" : "monitor",
        checked: name === active,
        action: () => {
          close();
          if (space) run("space.select", { id: space.id });
          else run("space.new", { machine: name ?? "" });
        },
      })),
      {
        label: "Add machine",
        icon: "plus",
        action: () => {
          close();
          run("mod.open", { name: "machine-add" });
        },
      },
      {
        label: "Manage machines",
        icon: "settings",
        action: () => {
          close();
          run("app.settings", { section: "machines" });
        },
      },
    ];
  }

  spaceItems() {
    const { space: id } = this.options;
    const command = (lbl, iconName, name) => ({
      label: lbl,
      icon: iconName,
      hint: formatShortcut(
        keys().find(
          (b) => b.section === "global" && (b.action === name || b.action === `${name}:${id}`),
        )?.keys,
        appWindow()?.platform === "macos",
      ),
      action: () => {
        closeOverlay(props().overlay);
        run(name, { id });
      },
    });
    const worktree = (lbl, action) => ({
      label: lbl,
      icon: "git-branch",
      action: () => {
        closeOverlay(props().overlay);
        openOverlay({
          mod: "worktree",
          kind: "dialog",
          ...(action === "open" ? { width: 560, height: 480 } : { width: 440, height: 260 }),
          props: { space: id, action },
        });
      },
    });
    return [
      command("Rename", "square-pen", "space.rename"),
      ...(this.git ? [worktree("New worktree", "new"), worktree("Open worktree", "open")] : []),
      ...(this.git === "linked" ? [worktree("Remove worktree", "remove")] : []),
      {
        label: "Color",
        icon: "circle-check",
        action: () => {
          this.colors = !this.colors;
          this.colorAt = -1;
        },
      },
      { ...command("Close", "x", "space.close"), separated: true },
    ];
  }

  chooseColor(token) {
    const id = this.options.space;
    if (spaces().some((s) => s.id === id)) {
      setShared("space.colors", { ...(shared("space.colors") ?? {}), [id]: token });
    }
    closeOverlay(props().overlay);
  }

  render(t, P) {
    const menu = this.options.menu === "space" ? this.spaceItems() : this.machinesList();
    const rawSelected = shared("space.colors")?.[this.options.space] ?? DEFAULT_COLOR;
    const selectedHex = (LEGACY_TOKEN_MAP[rawSelected] ?? rawSelected).toLowerCase();

    return v_flex()
      .id("sheet-side-menu")
      .track_focus(this.focus)
      .w_full()
      .min_h(0)
      .bg(P.popover)
      .border_1()
      .border_color(P.popoverBorder)
      .rounded(8)
      .overflow_hidden()
      .text_size(12.5)
      .on_key_down((e, cx) => {
        if (e.key === "escape") {
          if (this.colors) {
            this.colors = false;
            this.colorAt = -1;
          } else {
            closeOverlay(props().overlay);
          }
        } else if (e.key === "up" || e.key === "down") {
          this.colorAt = -1;
          this.at = (this.at + (e.key === "down" ? 1 : menu.length - 1)) % menu.length;
          this.scroll?.scroll_to_item(this.at);
        } else if (this.colors && (e.key === "left" || e.key === "right")) {
          const count = PALETTE.length;
          this.colorAt =
            this.colorAt < 0
              ? e.key === "right"
                ? 0
                : count - 1
              : (this.colorAt + (e.key === "right" ? 1 : count - 1)) % count;
        } else if (e.key === "enter") {
          if (this.colors && this.colorAt >= 0) this.chooseColor(PALETTE[this.colorAt][0]);
          else menu[this.at]?.action();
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
          .when(Boolean(this.scroll) && menu.length > 9, (el) =>
            el.h(300).overflow_y_scrollbar().mode("hover").track_scroll(this.scroll),
          )
          .children(
            menu.flatMap((item, i) => {
              const isColor = item.label === "Color";
              const row = h_flex()
                .id(`menu-item-${i}`)
                .h(30)
                .px(8)
                .gap(9)
                .rounded(6)
                .items_center()
                .flex_none()
                .text_color(P.ink)
                .when(i === this.at, (el) =>
                  el.bg(P.rowActiveBg).border_1().border_color(P.keyBorder),
                )
                .hover((s) => s.bg(P.rowHover))
                .cursor_pointer()
                .on_click((_e, cx) => {
                  this.at = i;
                  item.action();
                  cx.notify();
                })
                .child(chromeIcon(item.icon, 14).text_color(P.muted))
                .child(div().flex_1().truncate().child(item.label))
                .when(Boolean(item.hint), (el) =>
                  el.child(div().flex_none().text_size(11).text_color(P.dim).child(item.hint)),
                )
                .when(item.checked, (el) =>
                  el.child(chromeIcon("check", 14).text_color(P.accent)),
                )
                .when(isColor, (el) =>
                  el.child(
                    chromeIcon(`chevron-${this.colors ? "down" : "right"}`, 11).text_color(P.dim),
                  ),
                );
              if (item.separated) {
                return [
                  v_flex()
                    .flex_none()
                    .child(div().mx(6).my(4).h(1).bg(P.hair))
                    .child(row),
                ];
              }
              if (!isColor || !this.colors) return [row];
              return [
                row,
                h_flex()
                  .h(34)
                  .px(4)
                  .gap(2)
                  .items_center()
                  .justify_between()
                  .children(
                    PALETTE.map(([hex, name], j) => {
                      const fill = resolveSpaceColor(t, P, hex);
                      const isSel = hex.toLowerCase() === selectedHex;
                      const checkInk = luminance(fill) > 0.35 ? "#17171A" : "#FFFFFF";
                      return h_flex()
                        .id(`swatch-${j}`)
                        .size(28)
                        .items_center()
                        .justify_center()
                        .rounded(5)
                        .tooltip(name)
                        .cursor_pointer()
                        .hover((s) => s.bg(P.rowHover))
                        .when(j === this.colorAt, (el) =>
                          el.bg(P.rowActiveBg).border_1().border_color(P.keyBorder),
                        )
                        .on_click(() => this.chooseColor(hex))
                        .child(
                          h_flex()
                            .size(18)
                            .items_center()
                            .justify_center()
                            .rounded(4)
                            .bg(fill)
                            .border_1()
                            .border_color(P.keyBorder)
                            .when(isSel, (el) =>
                              el.child(chromeIcon("check", 11).text_color(checkInk)),
                            ),
                        );
                    }),
                  ),
              ];
            }),
          ),
      );
  }
}

// ---- Main Sidebar Controller

export class MixtapeSide {
  init(_props, cx) {
    const options = props();
    if (options?.menu) {
      this.menu = new SidebarMenu(options, cx);
      return;
    }
    this.part = options?.part ?? "spaces";
    const persist = !checking();
    if (this.part === "spaces") {
      this.spaces = new SpaceList(cx, persist);
      this.scroll = ScrollHandle.new();
    } else if (this.part === "agents") {
      this.agents = new AgentList(cx, persist);
    }
  }

  plateWrap(P, child, withWash = false) {
    const grain = grainLayer(P, withWash);
    return div()
      .relative()
      .overflow_hidden()
      .size_full()
      .bg(P.plate)
      .border_r(1)
      .border_color(P.plateBezel)
      .when(Boolean(grain), (el) => el.child(grain))
      .child(child);
  }

  cassetteBadge(P) {
    return h_flex()
      .id("mixtape-cassette-badge")
      .relative()
      .overflow_hidden()
      .size(28)
      .flex_none()
      .items_center()
      .justify_center()
      .rounded(6)
      .bg(P.badgeBg)
      .border_1()
      .border_color(P.badgeBorder)
      .shadow_xs()
      .cursor_pointer()
      .tooltip("Mixtape · Command palette")
      .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
      .on_click(() => run("app.palette"))
      .child(div().absolute().top(0).left(0).right(0).h(1).bg("#FFF4DC28"))
      .child(image("mods/mixtape/mark.svg").w(20).h(20).flex_none());
  }

  search(P, mac, width) {
    const hint = formatShortcut(
      keys().find((k) => k.section === "global" && k.action === "app.palette")?.keys,
      mac,
    );
    const inner = h_flex()
      .relative()
      .w_full()
      .min_w(0)
      .items_center()
      .gap(6)
      .text_color(P.dim)
      .child(chromeIcon("search", 13))
      .child(div().flex_1().min_w(0).truncate().text_size(12).child("Search or run"))
      .when(Boolean(hint) && width >= 220, (el) =>
        el.child(
          h_flex()
            .flex_none()
            .h(18)
            .px(5)
            .items_center()
            .rounded(4)
            .bg(P.keyMid)
            .border_1()
            .border_color(P.keyBorder)
            .text_size(10)
            .font_medium()
            .text_color(P.muted)
            .child(hint),
        ),
      );

    return well(P, inner, { id: "sheet-search", h: 28, px: 8, rounded: 6, flex1: true })
      .cursor_pointer()
      .hover((s) => s.border_color(P.keyBorderHover))
      .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
      .on_click(() => run("app.palette"));
  }

  top(P, narrow, mac, width) {
    const lbl = narrow
      ? "Expand sidebar"
      : sidebarMode() === "hide"
        ? "Hide sidebar"
        : "Fold sidebar";
    const toggle = keycap(P, "sheet-sidebar-toggle", chromeIcon("sidebar", 14), {
      size: 28,
      rounded: 6,
      tooltip: lbl,
      label: lbl,
      onClick: toggleSidebar,
    });
    const hasLights = mac && !appWindow()?.fullscreen;
    if (narrow) {
      const rail = h_flex().relative().size_full().justify_center();
      const body =
        hasLights && appWindow()?.titlebar === "none"
          ? rail
          : rail.items_center().child(toggle);
      return this.plateWrap(P, body, true);
    }
    if (hasLights) {
      return this.plateWrap(
        P,
        h_flex().relative().size_full().pr(8).items_center().justify_end().child(toggle),
        true,
      );
    }
    return this.plateWrap(
      P,
      h_flex()
        .relative()
        .size_full()
        .pl(10)
        .pr(8)
        .gap(6)
        .items_center()
        .child(this.cassetteBadge(P))
        .child(this.search(P, mac, width))
        .child(toggle),
      true,
    );
  }

  heading(P, dashColor, title, extra, actionEl) {
    return h_flex()
      .relative()
      .h(30)
      .flex_none()
      .px(10)
      .items_center()
      .justify_between()
      .child(
        h_flex()
          .gap(6)
          .items_center()
          .min_w(0)
          .child(sectionDash(dashColor, 10, 4))
          .child(div().text_size(11.5).font_semibold().text_color(P.inkSoft).child(title))
          .when(Boolean(extra), (el) => el.child(extra)),
      )
      .when(Boolean(actionEl), (el) => el.child(actionEl));
  }

  footer(P, narrow) {
    const machine = spaces().find((s) => s.active)?.machine ?? null;
    const lbl = machine ?? "This computer";
    const openMachines = () =>
      openOverlay({
        mod: "mixtape",
        kind: "popup",
        width: 230,
        height: 326,
        props: { part: "menu", menu: "machines" },
      });
    const { app, mode } = updates() ?? {};
    const hasUpdate = Boolean(
      app?.ready || (app?.available && !(mode === "auto" && app?.downloading)),
    );
    const settingsBtn = keycap(
      P,
      "sheet-settings",
      div()
        .relative()
        .flex()
        .items_center()
        .justify_center()
        .child(chromeIcon("settings", 14))
        .when(hasUpdate, (el) =>
          el.child(
            div().absolute().top(-3).right(-3).size(5).rounded_full().bg(P.laneCyan),
          ),
        ),
      {
        size: narrow ? 22 : 28,
        rounded: 6,
        tooltip: "Settings",
        label: "Settings",
        onClick: () => run("app.settings"),
      },
    );

    if (narrow) {
      return this.plateWrap(
        P,
        h_flex()
          .relative()
          .size_full()
          .gap(2)
          .items_center()
          .justify_center()
          .border_t(1)
          .border_color(P.plateBezel)
          .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
          .child(
            keycap(P, "sheet-machines", chromeIcon(machine ? "server" : "monitor", 12), {
              size: 20,
              rounded: 5,
              tooltip: lbl,
              label: lbl,
              onClick: openMachines,
            }),
          )
          .child(settingsBtn),
      );
    }

    const hostContent = h_flex()
      .w_full()
      .min_w(0)
      .px(8)
      .gap(7)
      .items_center()
      .text_size(12)
      .font_medium()
      .child(chromeIcon(machine ? "server" : "monitor", 13.5))
      .child(div().flex_1().min_w(0).truncate().child(lbl))
      .child(chromeIcon("chevron-down", 12).text_color(P.dim));

    return this.plateWrap(
      P,
      h_flex()
        .relative()
        .size_full()
        .px(8)
        .gap(6)
        .items_center()
        .border_t(1)
        .border_color(P.plateBezel)
        .child(div().absolute().top(0).left(0).right(0).h(1).bg(P.bevel))
        .child(
          keycap(P, "sheet-machines", hostContent, {
            h: 28,
            flex1: true,
            rounded: 6,
            fg: P.inkSoft,
            hoverFg: P.ink,
            tooltip: `Host: ${lbl}`,
            onClick: openMachines,
          }),
        )
        .child(settingsBtn),
    );
  }

  revealSpace() {
    if (this.spaces.activeAt >= 0) this.scroll.scroll_to_item(this.spaces.activeAt);
  }

  cancelSpaceDrag(cx) {
    if (this.spaces.pressed === null) return;
    this.spaces.pressed = this.spaces.over = null;
    cx.notify();
  }

  spaceList(t, P, narrow, mac, width) {
    const searchRow = mac && !narrow && !appWindow()?.fullscreen;
    const allSpaces = spaces();
    const spaceRows = this.spaces.rows(t, P, narrow, allSpaces);
    const active = allSpaces.find((s) => s.active)?.id;
    if (
      active !== this.revealed ||
      this.spaces.activeAt !== this.revealedAt ||
      this.narrow !== narrow
    ) {
      this.revealed = active;
      this.revealedAt = this.spaces.activeAt;
      this.narrow = narrow;
      this.revealSpace();
    }

    const addBtn = keycap(P, "sheet-new-space", chromeIcon("plus", 13), {
      size: 24,
      rounded: 5,
      tooltip: "New space",
      label: "New space",
      onClick: () => run("space.new"),
    });

    const content = v_flex()
      .relative()
      .size_full()
      .min_h(0)
      .text_size(12.5)
      .on_window_mouse_move((e, cx) => {
        if (e.pressed_button !== "left") this.cancelSpaceDrag(cx);
      })
      .when(searchRow, (el) =>
        el.child(
          h_flex()
            .flex_none()
            .px(8)
            .pb(4)
            .gap(6)
            .items_center()
            .child(this.cassetteBadge(P))
            .child(this.search(P, mac, width)),
        ),
      )
      .when(narrow, (el) =>
        el.child(h_flex().h(30).flex_none().items_center().justify_center().child(addBtn)),
      )
      .when(!narrow, (el) =>
        el.child(
          this.heading(
            P,
            P.laneCyan,
            "Spaces",
            allSpaces.length > 0 ? countPill(P, allSpaces.length) : null,
            addBtn,
          ),
        ),
      )
      .child(
        v_flex()
          .id("sheet-spaces")
          .flex_1()
          .min_h(0)
          .px(narrow ? 0 : 8)
          .pb(4)
          .overflow_y_scrollbar()
          .mode("hover")
          .track_scroll(this.scroll)
          .on_size_change((_size, cx) => {
            if (this.spaces.activeAt < 0) return;
            this.revealSpace();
            cx.notify();
          })
          .on_mouse_up("left", (_e, cx) => this.cancelSpaceDrag(cx))
          .children(spaceRows),
      );

    return this.plateWrap(P, content);
  }

  agentList(t, P, narrow) {
    const grouped = groupedBySpace();
    const list = agents();
    const blockedCount = list.filter((a) => a.status === "blocked").length;
    const needsPill =
      grouped && blockedCount > 0
        ? h_flex()
            .h(17)
            .px(5)
            .flex_none()
            .items_center()
            .rounded(5)
            .bg(P.tintAmber)
            .border_1()
            .border_color(P.laneAmber + "66")
            .text_size(10)
            .font_semibold()
            .text_color(P.laneAmber)
            .child(`${blockedCount} ${blockedCount === 1 ? "needs" : "need"} you`)
        : null;

    const extras =
      list.length > 0 || needsPill
        ? h_flex()
            .gap(5)
            .items_center()
            .when(list.length > 0, (e) => e.child(countPill(P, list.length)))
            .when(Boolean(needsPill), (e) => e.child(needsPill))
        : null;

    const sortBtn = keycap(
      P,
      "sheet-agent-sort",
      chromeIcon(grouped ? "layers" : "clock", 13),
      {
        size: 24,
        rounded: 5,
        tooltip: `Sort agents: ${grouped ? "Grouped by space" : "Priority"}`,
        label: "Sort agents",
        onClick: () =>
          openOverlay({
            mod: "agents",
            kind: "popup",
            width: 200,
            height: 140,
            props: { sortMenu: true },
          }),
      },
    );

    const content = v_flex()
      .relative()
      .size_full()
      .min_h(0)
      .text_size(12.5)
      .when(!narrow, (el) =>
        el.child(
          this.heading(
            P,
            blockedCount > 0 ? P.laneAmber : P.laneCyan,
            "Agents",
            extras,
            sortBtn,
          ).mt(4),
        ),
      )
      .when(!narrow && list.length === 0, (el) =>
        el.child(
          div()
            .w_full()
            .px(10)
            .pt(4)
            .child(
              well(
                P,
                div()
                  .relative()
                  .w_full()
                  .min_w(0)
                  .px(10)
                  .py(8)
                  .text_size(11.5)
                  .line_height("16px")
                  .text_color(P.dim)
                  .tooltip("Older versions and agents inside tmux may not report it.")
                  .child("Agents show up here once they report their status."),
                { rounded: 6, column: true, wFull: true },
              ),
            ),
        ),
      )
      .child(
        v_flex()
          .id("sheet-agents")
          .flex_1()
          .min_h(0)
          .px(narrow ? 0 : 8)
          .pb(4)
          .overflow_y_scrollbar()
          .mode("hover")
          .children(this.agents.rows(t, P, narrow)),
      )
      .when(narrow, (el) =>
        el.child(
          h_flex()
            .h(28)
            .flex_none()
            .items_center()
            .justify_center()
            .child(
              keycap(P, "sheet-agents-expand", div().text_size(12).font_semibold().child("»"), {
                size: 24,
                rounded: 5,
                tooltip: "Expand sidebar",
                onClick: toggleSidebar,
              }),
            ),
        ),
      );

    return this.plateWrap(P, content);
  }

  render() {
    const t = theme();
    const P = palette(t);
    if (this.menu) return this.menu.render(t, P);
    const root = layout();
    const node = findNode(root, SIDEBAR.id);
    const width = node?.size?.px ?? DEFAULT_SIDEBAR_WIDTH;
    const narrow = !expanded(width);
    if (this.part === "top") rememberWidth(root, node);
    const mac = appWindow()?.platform === "macos";
    switch (this.part) {
      case "top":
        return this.top(P, narrow, mac, width);
      case "foot":
        return this.footer(P, narrow);
      case "agents":
        return this.agents ? this.agentList(t, P, narrow) : this.plateWrap(P, div());
      default:
        return this.spaces ? this.spaceList(t, P, narrow, mac, width) : this.plateWrap(P, div());
    }
  }
}
