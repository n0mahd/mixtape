#!/usr/bin/env python3
"""Real-binary visual verification harness for Mixtape Desktop (desktop/).

Builds and launches the real `mixtape-desktop` daemon and `mixtape-desktop-ui`
Pure-Go Gio binary against either:
  - an allowlist-only, read-only disposable non-secret snapshot of the host's
    real live Mixtape Hub instance (`--source real-instance`, default via `auto`
    whenever `~/.local/state/mixtape-hub` and `~/Knowledge` exist), or
  - an isolated synthetic `control-mixtape` Hub world (`--source synthetic`).

Drives real routes via `control.sock`, verifies live `/api/ui/screen` responses,
captures paired side-by-side Web Hub Playwright PNGs (`web-<slug>-<theme>.png`)
and real compositor/window Desktop PNGs (`<slug>-<theme>.png`) at a realistic
laptop viewport (default `1280x760`) plus a narrow responsive pass (`720x760`),
rejects blank/solid-color PNGs, checks dynamic links (0 WebKit/GTK3) and memory
(`smaps_rollup` PSS/RSS on Linux, `vmmap --summary` on macOS), tests
close-to-tray + reopen, and cleans up all spawned processes and disposable
snapshots while preserving captured evidence.
"""

from __future__ import annotations

import argparse
import glob
import hashlib
import http.client
import http.server
import json
import math
import os
import platform
import re
import shutil
import signal
import socket
import socketserver
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib
from pathlib import Path
from typing import Any

SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parents[3]
CONTROL_MIXTAPE = SCRIPT_DIR / "control-mixtape"
DESKTOP_DIR = REPO_ROOT / "desktop"
DEBUG_BIN_DIR = REPO_ROOT / "target" / "debug"
VERIFY_ROOT = REPO_ROOT / "target" / "verify"

DEFAULT_ROUTES = [
    "/",
    "/board",
    "/skills",
    "/instructions",
    "/memory",
    "/hooks",
    "/mcp",
    "/cookies",
    "/machines",
    "/agents",
    "/artifacts",
    "/settings",
    "/_desktop/this-machine",
]

NARROW_ROUTES = ["/", "/skills"]
NARROW_VIEWPORT = (720, 760)
DEFAULT_VIEWPORT = "1280x760"

FORBIDDEN_LIBS_LINUX = re.compile(r"(webkit|gtk-3|libgtk|gdk-3|javascriptcore)", re.I)
FORBIDDEN_LIBS_MACOS = re.compile(r"(webkit|javascriptcore)", re.I)

# Strict allowlist for real-instance disposable snapshots (never copy-all-minus-denylist).
REAL_STATE_ALLOWLIST_FILES = (
    "settings.json",
    "machines.json",
    "proposals.json",
    "dream-runs.json",
    "auto-review.json",
    "flag-acks.json",
)
REAL_STATE_ALLOWLIST_DIRS = (
    "brought-in",
    "agents",
    "routines",
    "mcp-servers",
)
REAL_STATE_FORBIDDEN_NAMES = frozenset(
    {
        "keystore",
        "passkeys.json",
        "sessions.json",
        "cli-tokens.json",
        "gateway-tokens.json",
        "vault",
        "grant.key",
        "blobs",
        "trash",
        "tmp",
        "delegation.json",
        "delegation-revoked.json",
        "pairing-codes.json",
        "gateway-log.jsonl",
        "dist",
        "releases",
    }
)
FORBIDDEN_FILE_RE = re.compile(
    r"(\.age$|\.key$|\.pem$|\.lock$|token|secret|passkey|session)", re.I
)
SECRET_KEY_RE = re.compile(
    r"(token|secret|password|passkey|cookie|credential|api_key|apikey|private_key|grant_key|auth_key)",
    re.I,
)
SAFE_COOKIE_META_KEYS = frozenset({"cookies", "cookie_domains_discovered"})
COOKIE_INDEX_META_KEYS = frozenset({"cookies", "cookie"})
COOKIE_VALUE_KEYS = frozenset({"value", "raw_value", "cookie_value", "set_cookie"})
SNAPSHOT_FORBIDDEN_TOP_FILES = frozenset(
    {
        "passkeys.json",
        "sessions.json",
        "cli-tokens.json",
        "gateway-tokens.json",
        "delegation.json",
        "delegation-revoked.json",
        "pairing-codes.json",
    }
)

PW_DRIVER_JS = r"""
import fs from "node:fs";
import path from "node:path";
import readline from "node:readline";
import { createRequire } from "node:module";

const pkgJson = process.argv[2];
const hubUrl = process.argv[3];
const initWidth = Number(process.argv[4] || 1280);
const initHeight = Number(process.argv[5] || 760);

const require = createRequire(pkgJson);
const { chromium } = require("@playwright/test");

const launchOpts = { headless: true };
if (process.env.MIXTAPE_VERIFY_CHROMIUM) {
  launchOpts.executablePath = process.env.MIXTAPE_VERIFY_CHROMIUM;
}

const browser = await chromium.launch(launchOpts);
const context = await browser.newContext({
  baseURL: hubUrl,
  viewport: { width: initWidth, height: initHeight },
});
const page = await context.newPage();

let routeErrors = [];
page.on("console", (m) => {
  if (m.type() === "error") routeErrors.push(`console: ${m.text()}`);
});
page.on("pageerror", (e) => routeErrors.push(`pageerror: ${e.message}`));

const cdp = await context.newCDPSession(page);
await cdp.send("WebAuthn.enable", { enableUI: false });
await cdp.send("WebAuthn.addVirtualAuthenticator", {
  options: {
    protocol: "ctap2",
    transport: "internal",
    hasResidentKey: true,
    hasUserVerification: true,
    isUserVerified: true,
    automaticPresenceSimulation: true,
  },
});

async function applyTheme(theme) {
  await page.emulateMedia({ colorScheme: theme === "dark" ? "dark" : "light" });
  await page.evaluate((next) => {
    try {
      window.localStorage.setItem("mixtape-theme", next);
    } catch {}
    const root = document.documentElement;
    if (next === "system") root.removeAttribute("data-theme");
    else root.setAttribute("data-theme", next);
    for (const b of document.querySelectorAll("[data-theme-pick]")) {
      b.setAttribute(
        "aria-pressed",
        b.getAttribute("data-theme-pick") === next ? "true" : "false",
      );
    }
  }, theme);
}

async function handle(cmd) {
  if (cmd.op === "enroll") {
    await page.goto(`${hubUrl}/signin`, { waitUntil: "networkidle", timeout: 20000 });
    await page.getByPlaceholder(/Laptop, phone/).fill("Verify passkey");
    await page.getByRole("button", { name: "Create passkey" }).click();
    await page.waitForURL((u) => !u.pathname.startsWith("/signin"), { timeout: 15000 });
    await page.goto(`${hubUrl}/`, { waitUntil: "networkidle", timeout: 20000 });
    return { ok: true, url: page.url() };
  }
  if (cmd.op === "approve") {
    await page.goto(cmd.url, { waitUntil: "networkidle", timeout: 20000 });
    await Promise.all([
      page.waitForEvent("load", { timeout: 15000 }).catch(() => {}),
      page.getByRole("button", { name: "Approve with a passkey" }).click({ timeout: 10000 }),
    ]);
    await page.waitForLoadState("networkidle", { timeout: 10000 }).catch(() => {});
    return { ok: true, url: page.url() };
  }
  if (cmd.op === "screenshot") {
    routeErrors = [];
    const width = Number(cmd.width || initWidth);
    const height = Number(cmd.height || initHeight);
    const theme = cmd.theme === "dark" ? "dark" : "light";
    await page.setViewportSize({ width, height });
    await page.emulateMedia({ colorScheme: theme });
    const target = `${hubUrl}${cmd.route}`;
    const resp = await page.goto(target, { waitUntil: "networkidle", timeout: 20000 });
    await applyTheme(theme);
    await page.evaluate(async () => {
      if (document.fonts && document.fonts.ready) {
        try { await document.fonts.ready; } catch {}
      }
    });
    await page.waitForTimeout(150);
    fs.mkdirSync(path.dirname(cmd.out), { recursive: true });
    await page.screenshot({
      path: cmd.out,
      fullPage: false,
      animations: "disabled",
    });
    const metrics = await page.evaluate(() => ({
      horizontalOverflow:
        document.documentElement.scrollWidth > document.documentElement.clientWidth,
      scrollWidth: document.documentElement.scrollWidth,
      clientWidth: document.documentElement.clientWidth,
      title: document.title,
      hasCookiesOffBanner: Boolean(document.querySelector("section.signins-off")),
      hasCookiesNav: Boolean(document.querySelector('a[href="/cookies"]')),
    }));
    return {
      ok: true,
      status: resp ? resp.status() : null,
      url: page.url(),
      horizontalOverflow: metrics.horizontalOverflow,
      scrollWidth: metrics.scrollWidth,
      clientWidth: metrics.clientWidth,
      hasCookiesOffBanner: metrics.hasCookiesOffBanner,
      hasCookiesNav: metrics.hasCookiesNav,
      errors: [...routeErrors],
    };
  }
  if (cmd.op === "quit") {
    return { ok: true };
  }
  throw new Error(`unknown op: ${cmd.op}`);
}

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
process.stdout.write(JSON.stringify({ ready: true }) + "\n");

for await (const line of rl) {
  const trimmed = line.trim();
  if (!trimmed) continue;
  let cmd;
  try {
    cmd = JSON.parse(trimmed);
  } catch (err) {
    process.stdout.write(JSON.stringify({ ok: false, error: String(err) }) + "\n");
    continue;
  }
  try {
    const res = await handle(cmd);
    process.stdout.write(JSON.stringify(res) + "\n");
    if (cmd.op === "quit") break;
  } catch (err) {
    process.stdout.write(
      JSON.stringify({ ok: false, error: err?.message ?? String(err) }) + "\n",
    );
  }
}

try { await context.close(); } catch {}
try { await browser.close(); } catch {}
process.exit(0);
"""


def log(msg: str) -> None:
    sys.stderr.write(f"[verify-desktop] {msg}\n")
    sys.stderr.flush()


def validate_run_id(run_id: str) -> str:
    if not re.fullmatch(r"[A-Za-z0-9._-]+", run_id) or run_id in {".", ".."}:
        raise ValueError(f"invalid --run-id {run_id!r}")
    return run_id


def parse_viewport(spec: str) -> tuple[int, int]:
    m = re.fullmatch(r"(\d+)x(\d+)", spec.strip())
    if not m:
        raise ValueError(f"invalid --viewport {spec!r} (expected WxH, e.g. 1280x760)")
    w, h = int(m.group(1)), int(m.group(2))
    if w < 320 or h < 320 or w > 7680 or h > 4320:
        raise ValueError(f"viewport out of range: {w}x{h}")
    return w, h


def route_slug(route: str) -> str:
    if route == "/":
        return "home"
    if route == "/_desktop/this-machine":
        return "this-machine"
    return route.strip("/").replace("/", "-")


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def sandbox_env(home: Path, extra: dict[str, str] | None = None) -> dict[str, str]:
    env = {
        "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
        "LANG": "C.UTF-8",
        "USER": os.environ.get("USER", "verify"),
        "HOME": str(home),
        "XDG_CONFIG_HOME": str(home / ".config"),
        "XDG_DATA_HOME": str(home / ".local" / "share"),
        "XDG_STATE_HOME": str(home / ".local" / "state"),
        "XDG_CACHE_HOME": str(home / ".cache"),
        "GIT_CONFIG_GLOBAL": str(home / ".gitconfig"),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_TERMINAL_PROMPT": "0",
        "BROWSER": "false",
    }
    if extra:
        env.update(extra)
    return env


def pid_alive(pid: int | None) -> bool:
    if not pid or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
        return True
    except OSError:
        return False


def terminate_proc(proc: subprocess.Popen[Any] | None, name: str, timeout: float = 4.0) -> None:
    if proc is None or proc.poll() is not None:
        return
    try:
        proc.terminate()
        proc.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        log(f"force killing {name} (pid={proc.pid})")
        try:
            proc.kill()
            proc.wait(timeout=2.0)
        except Exception:
            pass
    except Exception:
        pass


def find_playwright_pkg_json() -> Path:
    candidates: list[Path] = [REPO_ROOT / "e2e" / "package.json"]
    try:
        common_dir = subprocess.check_output(
            ["git", "rev-parse", "--git-common-dir"],
            cwd=REPO_ROOT,
            text=True,
            stderr=subprocess.DEVNULL,
        ).strip()
        if common_dir:
            common_path = Path(common_dir)
            if not common_path.is_absolute():
                common_path = (REPO_ROOT / common_path).resolve()
            main_root = common_path.parent
            candidates.append(main_root / "e2e" / "package.json")
    except Exception:
        pass
    for pkg in candidates:
        if (pkg.parent / "node_modules" / "@playwright" / "test").exists():
            return pkg
    raise RuntimeError(
        f"missing Playwright dependencies ({REPO_ROOT / 'e2e' / 'node_modules' / '@playwright' / 'test'}); "
        "run: cd e2e && npm ci && npx playwright install chromium"
    )


def detect_real_instance_paths() -> tuple[Path, Path, Path | None]:
    real_home = Path.home()
    xdg_state = os.environ.get("XDG_STATE_HOME", "").strip()
    state_dir = (
        Path(xdg_state) / "mixtape-hub"
        if xdg_state and Path(xdg_state).is_absolute()
        else real_home / ".local" / "state" / "mixtape-hub"
    )
    knowledge_dir = real_home / "Knowledge"
    skills_dir = real_home / "Skills"
    return state_dir, knowledge_dir, (skills_dir if skills_dir.is_dir() else None)


def resolve_source(requested: str) -> str:
    state_dir, knowledge_dir, _ = detect_real_instance_paths()
    has_real = state_dir.is_dir() and knowledge_dir.is_dir()
    if requested == "auto":
        return "real-instance" if has_real else "synthetic"
    if requested == "real-instance" and not has_real:
        raise RuntimeError(
            f"--source real-instance requested, but required directories were not found "
            f"(state={state_dir.is_dir()}, knowledge={knowledge_dir.is_dir()})"
        )
    return requested


def _scrub_secret_fields(
    obj: Any,
    prefix: str,
    *,
    allow_cookie_meta: bool = False,
    strip_cookie_values: bool = False,
) -> Any:
    if isinstance(obj, dict):
        out: dict[str, Any] = {}
        for k, v in obj.items():
            kl = k.lower() if isinstance(k, str) else ""
            if strip_cookie_values and kl in COOKIE_VALUE_KEYS:
                continue
            if isinstance(k, str) and SECRET_KEY_RE.search(k):
                is_safe_meta = (
                    (allow_cookie_meta and kl in SAFE_COOKIE_META_KEYS and not isinstance(v, str))
                    or (strip_cookie_values and kl in COOKIE_INDEX_META_KEYS and not isinstance(v, str))
                )
                if is_safe_meta:
                    out[k] = _scrub_secret_fields(
                        v,
                        f"{prefix}.{k}",
                        allow_cookie_meta=allow_cookie_meta,
                        strip_cookie_values=strip_cookie_values,
                    )
                else:
                    digest = hashlib.sha256(f"{prefix}:{k}".encode("utf-8")).hexdigest()
                    out[k] = digest if isinstance(v, str) else None
            else:
                out[k] = _scrub_secret_fields(
                    v,
                    f"{prefix}.{k}",
                    allow_cookie_meta=allow_cookie_meta,
                    strip_cookie_values=strip_cookie_values,
                )
        return out
    if isinstance(obj, list):
        return [
            _scrub_secret_fields(
                item,
                f"{prefix}[{idx}]",
                allow_cookie_meta=allow_cookie_meta,
                strip_cookie_values=strip_cookie_values,
            )
            for idx, item in enumerate(obj)
        ]
    return obj


def _copy_scrubbed_json(
    src_f: Path,
    dst_f: Path,
    prefix: str,
    *,
    allow_cookie_meta: bool = False,
    strip_cookie_values: bool = False,
) -> Any:
    """Copy a JSON file through _scrub_secret_fields, failing closed on malformed JSON."""
    dst_f.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    if src_f.suffix.lower() == ".json":
        try:
            data = json.loads(src_f.read_text(encoding="utf-8"))
        except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
            if dst_f.exists():
                dst_f.unlink()
            raise RuntimeError(
                f"fail-closed: refusing to copy malformed JSON without scrubbing ({src_f}): {exc}"
            ) from exc
        scrubbed = _scrub_secret_fields(
            data,
            prefix,
            allow_cookie_meta=allow_cookie_meta,
            strip_cookie_values=strip_cookie_values,
        )
        dst_f.write_text(json.dumps(scrubbed, indent=2) + "\n", encoding="utf-8")
        os.chmod(dst_f, 0o600)
        return scrubbed
    shutil.copy2(src_f, dst_f)
    os.chmod(dst_f, 0o600)
    return None


def assert_snapshot_safe(hub_home: Path) -> None:
    """Assert that zero .age, keystore*, *.key, cookies/vault, or forbidden state files exist."""
    violations: list[str] = []
    state_root = hub_home / ".local" / "state" / "mixtape-hub"
    for root_str, dirs, files in os.walk(hub_home, followlinks=False):
        root_p = Path(root_str)
        for d in dirs:
            dp = root_p / d
            dl = d.lower()
            if dl == "keystore" or dl.startswith("keystore") or dl.endswith(".age") or dl.endswith(".key"):
                violations.append(str(dp.relative_to(hub_home)))
            if root_p == state_root / "cookies" and dl == "vault":
                violations.append(str(dp.relative_to(hub_home)))
        for f in files:
            fp = root_p / f
            fl = f.lower()
            if fl.endswith(".age") or fl.endswith(".key") or fl.startswith("keystore"):
                violations.append(str(fp.relative_to(hub_home)))
            if root_p == state_root and fl in SNAPSHOT_FORBIDDEN_TOP_FILES:
                violations.append(str(fp.relative_to(hub_home)))
    if violations:
        raise RuntimeError(
            "snapshot safety assertion failed (forbidden secret/vault files present): "
            + ", ".join(sorted(violations))
        )


def _copy_safe_tree(src: Path, dst: Path) -> tuple[int, int]:
    """Copy a directory tree skipping symlinks, locks, and secret-like files."""
    copied = 0
    skipped = 0
    dst.mkdir(parents=True, exist_ok=True)
    for root_str, dirs, files in os.walk(src, followlinks=False):
        root_p = Path(root_str)
        rel = root_p.relative_to(src)
        kept_dirs: list[str] = []
        for d in dirs:
            dp = root_p / d
            if dp.is_symlink() or d in REAL_STATE_FORBIDDEN_NAMES or FORBIDDEN_FILE_RE.search(d):
                skipped += 1
                continue
            kept_dirs.append(d)
            (dst / rel / d).mkdir(parents=True, exist_ok=True)
        dirs[:] = kept_dirs
        for f in files:
            fp = root_p / f
            if fp.is_symlink() or f in REAL_STATE_FORBIDDEN_NAMES or FORBIDDEN_FILE_RE.search(f):
                skipped += 1
                continue
            target = dst / rel / f
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(fp, target)
            copied += 1
    return copied, skipped


def _copy_git_repo_strip_remotes(src_repo: Path, dst_repo: Path, git_env: dict[str, str]) -> int:
    """Copy a git repo into the disposable sandbox without locks, hooks, or remotes."""
    copied = 0
    dst_repo.mkdir(parents=True, exist_ok=True)
    for root_str, dirs, files in os.walk(src_repo, followlinks=False):
        root_p = Path(root_str)
        rel = root_p.relative_to(src_repo)
        kept_dirs: list[str] = []
        for d in dirs:
            dp = root_p / d
            if dp.is_symlink():
                continue
            # Never copy git hooks into the disposable snapshot
            if rel == Path(".git") and d == "hooks":
                continue
            kept_dirs.append(d)
            (dst_repo / rel / d).mkdir(parents=True, exist_ok=True)
        dirs[:] = kept_dirs
        for f in files:
            fp = root_p / f
            if fp.is_symlink() or f.endswith(".lock") or f == "index.lock":
                continue
            target = dst_repo / rel / f
            target.parent.mkdir(parents=True, exist_ok=True)
            try:
                shutil.copy2(fp, target)
                copied += 1
            except OSError:
                continue

    if (dst_repo / ".git").exists():
        try:
            remotes = subprocess.check_output(
                ["git", "-C", str(dst_repo), "remote"],
                env=git_env,
                text=True,
                stderr=subprocess.DEVNULL,
            ).splitlines()
            for r in remotes:
                r = r.strip()
                if r:
                    subprocess.run(
                        ["git", "-C", str(dst_repo), "remote", "remove", r],
                        env=git_env,
                        stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL,
                    )
        except Exception:
            pass
    return copied


def create_real_instance_snapshot(
    src_state: Path,
    src_knowledge: Path,
    src_skills: Path | None,
    hub_home: Path,
    mxtp_bin: Path,
) -> dict[str, Any]:
    """Create an allowlist-only, read-only disposable non-secret snapshot of the live Hub."""
    hub_home.mkdir(mode=0o700, parents=True, exist_ok=True)
    (hub_home / ".gitconfig").write_text(
        "[user]\n\tname = Mixtape Verify\n\temail = verify@example.invalid\n[init]\n\tdefaultBranch = main\n"
    )
    git_env = sandbox_env(hub_home)

    # Empty Projects dir so Hub never scans or mutates real ~/Projects/*
    (hub_home / "Projects").mkdir(parents=True, exist_ok=True)

    knowledge_copied = _copy_git_repo_strip_remotes(
        src_knowledge, hub_home / "Knowledge", git_env
    )
    skills_copied = 0
    if src_skills is not None and src_skills.is_dir():
        skills_copied = _copy_git_repo_strip_remotes(src_skills, hub_home / "Skills", git_env)
    else:
        empty_skills = hub_home / "Skills"
        empty_skills.mkdir(parents=True, exist_ok=True)
        subprocess.run(
            ["git", "-C", str(empty_skills), "init", "-q"],
            env=git_env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )

    dst_state = hub_home / ".local" / "state" / "mixtape-hub"
    dst_state.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(dst_state, 0o700)

    copied_files = 0
    skipped_entries = 0
    clients_scrubbed = 0
    machines_list: list[str] = []
    cookies_enabled = False

    # 1. Explicit allowlisted top-level JSON files
    for fname in REAL_STATE_ALLOWLIST_FILES:
        src_f = src_state / fname
        if not src_f.exists() or src_f.is_symlink() or not src_f.is_file():
            continue
        if fname == "settings.json":
            data = _copy_scrubbed_json(
                src_f, dst_state / fname, "settings", allow_cookie_meta=True
            )
            if isinstance(data, dict):
                data["push_after_save"] = False
                cookies_enabled = bool(data.get("cookies", False))
                (dst_state / fname).write_text(
                    json.dumps(data, indent=2) + "\n", encoding="utf-8"
                )
                os.chmod(dst_state / fname, 0o600)
            copied_files += 1
        elif fname == "machines.json":
            data = _copy_scrubbed_json(src_f, dst_state / fname, "machines")
            if isinstance(data, list):
                machines_list = [str(x) for x in data if isinstance(x, str)]
            copied_files += 1
        else:
            _copy_scrubbed_json(src_f, dst_state / fname, Path(fname).stem)
            copied_files += 1

    # 2. clients.json with every token_hash / secret field deterministically scrubbed
    #    while preserving non-secret cookie consent & discovered-domain metadata
    src_clients = src_state / "clients.json"
    if src_clients.exists() and not src_clients.is_symlink() and src_clients.is_file():
        scrubbed_clients = _copy_scrubbed_json(
            src_clients, dst_state / "clients.json", "clients", allow_cookie_meta=True
        )
        if isinstance(scrubbed_clients, (list, dict)):
            clients_scrubbed = len(scrubbed_clients)
        copied_files += 1

    # 3. Explicit allowlisted directories
    for dname in REAL_STATE_ALLOWLIST_DIRS:
        src_d = src_state / dname
        if src_d.is_dir() and not src_d.is_symlink():
            c, s = _copy_safe_tree(src_d, dst_state / dname)
            copied_files += c
            skipped_entries += s

    # 4. board/: ONLY contexts/, previews/, state.json
    src_board = src_state / "board"
    if src_board.is_dir() and not src_board.is_symlink():
        dst_board = dst_state / "board"
        dst_board.mkdir(mode=0o700, parents=True, exist_ok=True)
        for sub in ("contexts", "previews"):
            sd = src_board / sub
            if sd.is_dir() and not sd.is_symlink():
                c, s = _copy_safe_tree(sd, dst_board / sub)
                copied_files += c
                skipped_entries += s
        bstate = src_board / "state.json"
        if bstate.is_file() and not bstate.is_symlink():
            _copy_scrubbed_json(bstate, dst_board / "state.json", "board.state")
            copied_files += 1

    # 5. cookies/: ONLY scrubbed metadata index.json (NEVER cookies/vault/ or cookie values)
    src_cookies_idx = src_state / "cookies" / "index.json"
    if src_cookies_idx.is_file() and not src_cookies_idx.is_symlink():
        dst_cookies = dst_state / "cookies"
        dst_cookies.mkdir(mode=0o700, parents=True, exist_ok=True)
        _copy_scrubbed_json(
            src_cookies_idx,
            dst_cookies / "index.json",
            "cookies.index",
            strip_cookie_values=True,
        )
        copied_files += 1

    # 6. artifacts/: ONLY generation and sites/ metadata (NEVER grant.key, blobs/, trash/, tmp/)
    src_artifacts = src_state / "artifacts"
    if src_artifacts.is_dir() and not src_artifacts.is_symlink():
        dst_artifacts = dst_state / "artifacts"
        dst_artifacts.mkdir(mode=0o700, parents=True, exist_ok=True)
        gen_f = src_artifacts / "generation"
        if gen_f.is_file() and not gen_f.is_symlink():
            shutil.copy2(gen_f, dst_artifacts / "generation")
            copied_files += 1
        sites_d = src_artifacts / "sites"
        if sites_d.is_dir() and not sites_d.is_symlink():
            c, s = _copy_safe_tree(sites_d, dst_artifacts / "sites")
            copied_files += c
            skipped_entries += s

    # 7. Provide fresh mxtp binary in disposable dist/ for local pairing
    arch_map = {"x86_64": "x86_64", "amd64": "x86_64", "arm64": "aarch64", "aarch64": "aarch64"}
    goos = "macos" if platform.system() == "Darwin" else "linux"
    goarch = arch_map.get(platform.machine().lower(), platform.machine().lower())
    dst_dist = dst_state / "dist"
    dst_dist.mkdir(mode=0o700, parents=True, exist_ok=True)
    shutil.copy2(mxtp_bin, dst_dist / f"mxtp-{goos}-{goarch}")

    return {
        "allowlist_only": True,
        "secrets_excluded": True,
        "cookies_enabled": cookies_enabled,
        "cookies_metadata_only": True,
        "remotes_stripped": True,
        "push_after_save_forced_false": True,
        "empty_projects_dir": True,
        "clients_scrubbed": clients_scrubbed,
        "state_files_copied": copied_files,
        "state_entries_skipped": skipped_entries,
        "knowledge_files_copied": knowledge_copied,
        "skills_files_copied": skills_copied,
        "machines_count": len(machines_list),
        "machines": machines_list,
    }


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path: str, timeout: float = 20.0) -> None:
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._socket_path)
        self.sock = sock


class TailscaleIdentityProxy:
    """Loopback HTTP proxy injecting Tailscale-User-Login over an isolated Hub Unix socket."""

    def __init__(self, socket_path: Path, owner: str = "owner@github") -> None:
        self.socket_path = str(socket_path)
        self.owner = owner
        self.port = free_port()
        self.url = f"http://localhost:{self.port}"
        self._server: socketserver.ThreadingTCPServer | None = None
        self._thread: threading.Thread | None = None

    def start(self) -> None:
        proxy = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, fmt: str, *args: Any) -> None:
                return

            def _forward(self) -> None:
                length = int(self.headers.get("Content-Length", "0") or "0")
                body = self.rfile.read(length) if length > 0 else None
                fwd_headers: dict[str, str] = {}
                for k, v in self.headers.items():
                    kl = k.lower()
                    if kl in ("connection", "proxy-connection", "transfer-encoding", "tailscale-user-login"):
                        continue
                    fwd_headers[k] = v
                fwd_headers["Tailscale-User-Login"] = proxy.owner

                conn = UnixHTTPConnection(proxy.socket_path, timeout=20.0)
                try:
                    conn.request(self.command, self.path, body=body, headers=fwd_headers)
                    resp = conn.getresponse()
                    parsed = urllib.parse.urlsplit(self.path)
                    is_sse = parsed.path in ("/ui/events", "/api/events")
                    self.send_response(resp.status, resp.reason)
                    resp_headers = resp.getheaders()
                    if is_sse:
                        for hk, hv in resp_headers:
                            if hk.lower() in ("transfer-encoding", "connection", "content-length"):
                                continue
                            self.send_header(hk, hv)
                        self.send_header("Connection", "close")
                        self.end_headers()
                        try:
                            while True:
                                chunk = resp.read(1024)
                                if not chunk:
                                    break
                                self.wfile.write(chunk)
                                self.wfile.flush()
                        except OSError:
                            pass
                    else:
                        data = resp.read()
                        for hk, hv in resp_headers:
                            if hk.lower() in ("transfer-encoding", "connection", "content-length"):
                                continue
                            self.send_header(hk, hv)
                        self.send_header("Content-Length", str(len(data)))
                        self.send_header("Connection", "close")
                        self.end_headers()
                        if data:
                            self.wfile.write(data)
                except Exception as exc:
                    err = f"hub proxy error: {exc}\n".encode()
                    try:
                        self.send_response(502)
                        self.send_header("Content-Type", "text/plain")
                        self.send_header("Content-Length", str(len(err)))
                        self.end_headers()
                        self.wfile.write(err)
                    except OSError:
                        pass
                finally:
                    conn.close()

            do_GET = _forward
            do_POST = _forward
            do_PUT = _forward
            do_DELETE = _forward
            do_HEAD = _forward

        class ThreadedServer(socketserver.ThreadingMixIn, http.server.HTTPServer):
            daemon_threads = True
            allow_reuse_address = True

        self._server = ThreadedServer(("127.0.0.1", self.port), Handler)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()

    def stop(self) -> None:
        if self._server is not None:
            try:
                self._server.shutdown()
                self._server.server_close()
            except Exception:
                pass
            self._server = None


class PlaywrightDriver:
    """Persistent headless Chromium + virtual WebAuthn passkey driver for Web Hub parity captures."""

    def __init__(self, tmp_root: Path, pkg_json: Path, hub_url: str, width: int, height: int) -> None:
        self.script_path = tmp_root / "pw_driver.mjs"
        self.script_path.write_text(PW_DRIVER_JS, encoding="utf-8")
        env = os.environ.copy()
        env["BROWSER"] = "false"
        self.proc = subprocess.Popen(
            ["node", str(self.script_path), str(pkg_json), hub_url, str(width), str(height)],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            env=env,
        )
        assert self.proc.stdout is not None
        ready_line = self.proc.stdout.readline()
        if not ready_line:
            err = self.proc.stderr.read() if self.proc.stderr else ""
            raise RuntimeError(f"Playwright driver failed to start:\n{err}")
        ready = json.loads(ready_line)
        if not ready.get("ready"):
            raise RuntimeError(f"unexpected Playwright driver handshake: {ready!r}")

    def call(self, payload: dict[str, Any]) -> dict[str, Any]:
        if self.proc.poll() is not None:
            err = self.proc.stderr.read() if self.proc.stderr else ""
            raise RuntimeError(f"Playwright driver exited unexpectedly:\n{err}")
        assert self.proc.stdin is not None and self.proc.stdout is not None
        self.proc.stdin.write(json.dumps(payload) + "\n")
        self.proc.stdin.flush()
        line = self.proc.stdout.readline()
        if not line:
            err = self.proc.stderr.read() if self.proc.stderr else ""
            raise RuntimeError(f"Playwright driver closed stdout:\n{err}")
        res = json.loads(line)
        if not res.get("ok"):
            raise RuntimeError(f"Playwright {payload.get('op')} failed: {res.get('error')}")
        return res

    def close(self) -> None:
        if self.proc.poll() is None:
            try:
                self.call({"op": "quit"})
            except Exception:
                pass
        terminate_proc(self.proc, "playwright-driver", timeout=3.0)


def find_child_pids(parent_pid: int, comm_substr: str = "mixtape-desktop-ui") -> list[int]:
    if platform.system() == "Linux":
        pids: list[int] = []
        for entry in glob.glob("/proc/[0-9]*"):
            try:
                pid = int(os.path.basename(entry))
                status = Path(entry, "status").read_text(errors="ignore")
                ppid_m = re.search(r"^PPid:\s+(\d+)", status, re.M)
                if not ppid_m or int(ppid_m.group(1)) != parent_pid:
                    continue
                cmdline = Path(entry, "cmdline").read_text(errors="ignore")
                if comm_substr in cmdline:
                    pids.append(pid)
            except OSError:
                continue
        return pids
    try:
        out = subprocess.check_output(
            ["pgrep", "-P", str(parent_pid)], text=True, stderr=subprocess.DEVNULL
        )
        pids = []
        for line in out.splitlines():
            line = line.strip()
            if not line.isdigit():
                continue
            pid = int(line)
            try:
                cmd = subprocess.check_output(
                    ["ps", "-o", "command=", "-p", str(pid)],
                    text=True,
                    stderr=subprocess.DEVNULL,
                )
                if comm_substr in cmd:
                    pids.append(pid)
            except subprocess.CalledProcessError:
                continue
        return pids
    except subprocess.CalledProcessError:
        return []


def read_linux_proc_mem(pid: int) -> dict[str, Any]:
    out: dict[str, Any] = {"pid": pid}
    smaps = Path(f"/proc/{pid}/smaps_rollup")
    if smaps.exists():
        text = smaps.read_text(errors="ignore")
        for key in ("Pss", "Rss", "Private_Dirty", "Shared_Clean", "Swap"):
            m = re.search(rf"^{key}:\s+(\d+)\s+kB", text, re.M)
            if m:
                out[key.lower() + "_kb"] = int(m.group(1))
    status = Path(f"/proc/{pid}/status")
    if status.exists():
        text = status.read_text(errors="ignore")
        for key in ("VmRSS", "RssAnon", "RssFile", "RssShmem"):
            m = re.search(rf"^{key}:\s+(\d+)\s+kB", text, re.M)
            if m:
                out[key.lower() + "_kb"] = int(m.group(1))
    if "pss_kb" in out:
        out["pss_mib"] = round(out["pss_kb"] / 1024.0, 2)
    if "rss_kb" in out:
        out["rss_mib"] = round(out["rss_kb"] / 1024.0, 2)
    return out


def read_macos_proc_mem(pid: int) -> dict[str, Any]:
    out: dict[str, Any] = {"pid": pid}
    try:
        txt = subprocess.check_output(
            ["vmmap", "--summary", str(pid)], text=True, stderr=subprocess.STDOUT, timeout=10
        )
        m = re.search(r"Physical footprint:\s+([0-9.]+)([KMG])", txt)
        if m:
            val = float(m.group(1))
            unit = m.group(2)
            mib = val / 1024.0 if unit == "K" else (val * 1024.0 if unit == "G" else val)
            out["phys_footprint_mib"] = round(mib, 2)
            out["phys_footprint_raw"] = f"{m.group(1)}{unit}"
    except Exception as exc:
        out["error"] = str(exc)
    return out


def check_binary_links(mode: str, evidence_dir: Path) -> dict[str, Any]:
    bins = [DEBUG_BIN_DIR / "mixtape-desktop", DEBUG_BIN_DIR / "mixtape-desktop-ui"]
    if mode == "macos":
        cmd_prefix = ["otool", "-L"]
        forbidden = FORBIDDEN_LIBS_MACOS
        out_file = evidence_dir / "otool.txt"
    else:
        cmd_prefix = ["ldd"]
        forbidden = FORBIDDEN_LIBS_LINUX
        out_file = evidence_dir / "ldd.txt"

    lines: list[str] = []
    violations: list[str] = []
    for b in bins:
        proc = subprocess.run(cmd_prefix + [str(b)], capture_output=True, text=True)
        combined = (proc.stdout or "") + (proc.stderr or "")
        lines.append(f"=== {b.name} ===\n{combined.strip()}\n")
        for line in combined.splitlines():
            if forbidden.search(line):
                violations.append(f"{b.name}: {line.strip()}")
    out_file.write_text("\n".join(lines))
    return {
        "ok": len(violations) == 0,
        "report_path": str(out_file),
        "violations": violations,
    }


def _paeth(a: int, b: int, c: int) -> int:
    p = a + b - c
    pa = abs(p - a)
    pb = abs(p - b)
    pc = abs(p - c)
    if pa <= pb and pa <= pc:
        return a
    if pb <= pc:
        return b
    return c


def inspect_png(png_path: Path) -> dict[str, Any]:
    """Decode a PNG using only Python stdlib and verify it is non-blank."""
    raw = png_path.read_bytes()
    if len(raw) < 33 or raw[:8] != b"\x89PNG\r\n\x1a\n":
        raise ValueError(f"{png_path}: not a valid PNG file")

    pos = 8
    width = height = bit_depth = color_type = 0
    idat_parts: list[bytes] = []
    while pos + 8 <= len(raw):
        length, ctype = struct.unpack(">I4s", raw[pos : pos + 8])
        data = raw[pos + 8 : pos + 8 + length]
        pos += 12 + length
        if ctype == b"IHDR":
            width, height, bit_depth, color_type, comp, filt, interlace = struct.unpack(
                ">IIBBBBB", data
            )
            if comp != 0 or filt != 0 or interlace != 0:
                raise ValueError(f"{png_path}: unsupported PNG header (interlace={interlace})")
        elif ctype == b"IDAT":
            idat_parts.append(data)
        elif ctype == b"IEND":
            break

    if width < 200 or height < 200:
        raise ValueError(f"{png_path}: suspiciously small dimensions {width}x{height}")

    if bit_depth != 8 or color_type not in (2, 6):
        return {
            "path": str(png_path),
            "bytes": len(raw),
            "width": width,
            "height": height,
            "non_blank": len(raw) > 4096,
            "stddev_luma": None,
            "unique_colors": None,
        }

    bpp = 3 if color_type == 2 else 4
    stride = width * bpp
    decompressed = zlib.decompress(b"".join(idat_parts))

    prev = bytearray(stride)
    step_y = max(1, height // 120)
    step_x = max(1, width // 160)
    lumas: list[float] = []
    colors: set[tuple[int, int, int]] = set()
    offset = 0
    for y in range(height):
        ftype = decompressed[offset]
        offset += 1
        row = bytearray(decompressed[offset : offset + stride])
        offset += stride
        if ftype == 1:
            for i in range(bpp, stride):
                row[i] = (row[i] + row[i - bpp]) & 0xFF
        elif ftype == 2:
            for i in range(stride):
                row[i] = (row[i] + prev[i]) & 0xFF
        elif ftype == 3:
            for i in range(stride):
                left = row[i - bpp] if i >= bpp else 0
                row[i] = (row[i] + ((left + prev[i]) >> 1)) & 0xFF
        elif ftype == 4:
            for i in range(stride):
                left = row[i - bpp] if i >= bpp else 0
                up = prev[i]
                up_left = prev[i - bpp] if i >= bpp else 0
                row[i] = (row[i] + _paeth(left, up, up_left)) & 0xFF
        prev = row

        if y % step_y == 0:
            for x in range(0, width, step_x):
                idx = x * bpp
                r, g, b = row[idx], row[idx + 1], row[idx + 2]
                lumas.append(0.299 * r + 0.587 * g + 0.114 * b)
                colors.add((r >> 3, g >> 3, b >> 3))

    mean = sum(lumas) / max(1, len(lumas))
    var = sum((v - mean) ** 2 for v in lumas) / max(1, len(lumas))
    stddev = math.sqrt(var)
    non_blank = stddev >= 3.0 and len(colors) >= 8
    return {
        "path": str(png_path),
        "bytes": len(raw),
        "width": width,
        "height": height,
        "stddev_luma": round(stddev, 2),
        "unique_colors": len(colors),
        "mean_luma": round(mean, 2),
        "non_blank": non_blank,
    }


class HubTelemetryProxy:
    """Loopback HTTP forwarder that logs every real Hub API call from mixtape-desktop-ui.

    Also detects (and transparently bridges for local HTTP verification) the cookie-name
    mismatch when Mixtape Hub runs on http://localhost:<port> (`mixtape=`) while
    `desktop/internal/nativeui/hubclient.go` sends `__Host-mixtape=`.
    """

    def __init__(self, target_host: str, target_port: int, log_path: Path) -> None:
        self.target_host = target_host
        self.target_port = target_port
        self.log_path = log_path
        self.port = free_port()
        self.origin = f"http://127.0.0.1:{self.port}"
        self.lock = threading.Lock()
        self.screen_hits: dict[str, list[int]] = {}
        self.screen_checks: dict[str, dict[str, Any]] = {}
        self.cookie_mismatch_detected = False
        self._server: socketserver.ThreadingTCPServer | None = None
        self._thread: threading.Thread | None = None

    def start(self) -> None:
        proxy = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, fmt: str, *args: Any) -> None:
                return

            def _forward(self) -> None:
                length = int(self.headers.get("Content-Length", "0") or "0")
                body = self.rfile.read(length) if length > 0 else None
                fwd_headers: dict[str, str] = {}
                for k, v in self.headers.items():
                    kl = k.lower()
                    if kl in ("host", "connection", "proxy-connection", "transfer-encoding"):
                        continue
                    if (
                        kl == "cookie"
                        and "__Host-mixtape=" in v
                        and "mixtape=" not in v.replace("__Host-mixtape=", "")
                    ):
                        with proxy.lock:
                            proxy.cookie_mismatch_detected = True
                        v = v.replace("__Host-mixtape=", "mixtape=")
                    if kl == "origin" and v.rstrip("/") == proxy.origin:
                        v = f"http://{proxy.target_host}:{proxy.target_port}"
                    fwd_headers[k] = v
                fwd_headers["Host"] = f"{proxy.target_host}:{proxy.target_port}"

                conn = http.client.HTTPConnection(proxy.target_host, proxy.target_port, timeout=20)
                try:
                    conn.request(self.command, self.path, body=body, headers=fwd_headers)
                    resp = conn.getresponse()
                    parsed = urllib.parse.urlsplit(self.path)
                    is_sse = parsed.path == "/ui/events"

                    if parsed.path == "/api/ui/screen":
                        qs = urllib.parse.parse_qs(parsed.query)
                        scr_path = qs.get("path", ["/"])[0]
                        with proxy.lock:
                            proxy.screen_hits.setdefault(scr_path, []).append(resp.status)
                    with proxy.lock:
                        with proxy.log_path.open("a") as lf:
                            lf.write(
                                json.dumps(
                                    {
                                        "ts": round(time.time(), 3),
                                        "method": self.command,
                                        "path": self.path,
                                        "status": resp.status,
                                    }
                                )
                                + "\n"
                            )

                    self.send_response(resp.status, resp.reason)
                    resp_headers = resp.getheaders()
                    if is_sse:
                        for hk, hv in resp_headers:
                            if hk.lower() in ("transfer-encoding", "connection", "content-length"):
                                continue
                            self.send_header(hk, hv)
                        self.send_header("Connection", "close")
                        self.end_headers()
                        try:
                            while True:
                                chunk = resp.read(1024)
                                if not chunk:
                                    break
                                self.wfile.write(chunk)
                                self.wfile.flush()
                        except OSError:
                            pass
                    else:
                        data = resp.read()
                        if parsed.path == "/api/ui/screen" and resp.status == 200:
                            qs = urllib.parse.parse_qs(parsed.query)
                            scr_path = qs.get("path", ["/"])[0]
                            if scr_path in ("/", "/cookies"):
                                try:
                                    scr_json = json.loads(data.decode("utf-8"))
                                    if isinstance(scr_json, dict):
                                        sections = scr_json.get("sections") or []
                                        sec_ids = [
                                            s.get("id")
                                            for s in sections
                                            if isinstance(s, dict)
                                        ]
                                        shell = scr_json.get("shell")
                                        nav = (
                                            shell.get("nav")
                                            if isinstance(shell, dict)
                                            else scr_json.get("nav")
                                        ) or []
                                        nav_routes = [
                                            n.get("route")
                                            for n in nav
                                            if isinstance(n, dict)
                                        ]
                                        with proxy.lock:
                                            proxy.screen_checks[scr_path] = {
                                                "section_ids": sec_ids,
                                                "has_off_section": "cookies-off" in sec_ids,
                                                "has_cookies_nav": "/cookies" in nav_routes,
                                            }
                                except Exception:
                                    pass
                        for hk, hv in resp_headers:
                            hkl = hk.lower()
                            if hkl in ("transfer-encoding", "connection", "content-length"):
                                continue
                            if hkl == "set-cookie" and hv.startswith("mixtape="):
                                hv = "__Host-" + hv
                            self.send_header(hk, hv)
                        self.send_header("Content-Length", str(len(data)))
                        self.send_header("Connection", "close")
                        self.end_headers()
                        if data:
                            self.wfile.write(data)
                except Exception as exc:
                    err = f"proxy error: {exc}\n".encode()
                    try:
                        self.send_response(502)
                        self.send_header("Content-Type", "text/plain")
                        self.send_header("Content-Length", str(len(err)))
                        self.end_headers()
                        self.wfile.write(err)
                    except OSError:
                        pass
                finally:
                    conn.close()

            do_GET = _forward
            do_POST = _forward
            do_PUT = _forward
            do_DELETE = _forward
            do_HEAD = _forward

        class ThreadedServer(socketserver.ThreadingMixIn, http.server.HTTPServer):
            daemon_threads = True
            allow_reuse_address = True

        self._server = ThreadedServer(("127.0.0.1", self.port), Handler)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()

    def count_screen_200(self, route: str) -> int:
        with self.lock:
            return sum(1 for code in self.screen_hits.get(route, []) if code == 200)

    def stop(self) -> None:
        if self._server is not None:
            try:
                self._server.shutdown()
                self._server.server_close()
            except Exception:
                pass
            self._server = None


def send_control_cmd(sock_path: Path, cmd: str, timeout: float = 3.0) -> str:
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
        s.settimeout(timeout)
        s.connect(str(sock_path))
        s.sendall((cmd + "\n").encode("utf-8"))
        reply = s.recv(128).decode("utf-8", errors="replace").strip()
    if reply != "ok":
        raise RuntimeError(f"control socket command {cmd!r} failed: {reply!r}")
    return reply


def wait_for_control_socket(sock_path: Path, timeout: float = 10.0) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if sock_path.exists():
            return
        time.sleep(0.1)
    raise RuntimeError(f"timed out waiting for control socket {sock_path}")


def hypr_clients(env: dict[str, str]) -> list[dict[str, Any]]:
    out = subprocess.check_output(["hyprctl", "clients", "-j"], env=env, text=True)
    return json.loads(out)


def find_mixtape_hypr_client(
    env: dict[str, str], target_pid: int | None = None
) -> dict[str, Any] | None:
    for c in hypr_clients(env):
        if c.get("hidden", False):
            continue
        if target_pid is not None and c.get("pid") == target_pid:
            return c
        ident = " ".join(
            [
                str(c.get("class", "")),
                str(c.get("initialClass", "")),
                str(c.get("title", "")),
                str(c.get("initialTitle", "")),
            ]
        ).lower()
        if "mixtape" in ident:
            return c
    return None


def wait_for_hypr_window(
    env: dict[str, str], target_pid: int | None = None, timeout: float = 15.0
) -> dict[str, Any]:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            client = find_mixtape_hypr_client(env, target_pid=target_pid)
            if client is not None:
                size = client.get("size", [0, 0])
                if size[0] >= 200 and size[1] >= 200:
                    return client
        except Exception:
            pass
        time.sleep(0.15)
    raise RuntimeError("timed out waiting for mixtape-desktop-ui window to map in Hyprland")


def set_hypr_viewport(
    mode: str, env: dict[str, str], width: int, height: int, target_pid: int | None = None
) -> None:
    """Apply an exact WxH viewport to the Hyprland output / target window."""
    if mode == "linux-headless":
        try:
            mons = json.loads(
                subprocess.check_output(["hyprctl", "monitors", "-j"], env=env, text=True)
            )
        except Exception:
            mons = []
        has_headless = any(m.get("name") == "HEADLESS-1" for m in mons)
        if has_headless:
            subprocess.run(
                ["hyprctl", "keyword", "monitor", f"HEADLESS-1,{width}x{height}@60,0x0,1"],
                env=env,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            deadline = time.monotonic() + 2.5
            while time.monotonic() < deadline:
                try:
                    client = find_mixtape_hypr_client(env, target_pid=target_pid)
                    if client is not None and client.get("size") == [width, height]:
                        return
                except Exception:
                    pass
                time.sleep(0.1)

    # On nested Wayland (WAYLAND-1) or linux-live, float and set exact pixel dimensions
    # so grim -g captures exact WxH pixels regardless of the parent output size.
    if target_pid is not None:
        client = wait_for_hypr_window(env, target_pid=target_pid, timeout=5.0)
        if client.get("size") == [width, height]:
            return
        addr = client["address"]
        if not client.get("floating", False):
            subprocess.run(
                ["hyprctl", "dispatch", "setfloating", f"address:{addr}"],
                env=env,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
        subprocess.run(
            ["hyprctl", "dispatch", "resizewindowpixel", f"exact {width} {height},address:{addr}"],
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        subprocess.run(
            ["hyprctl", "dispatch", "movewindowpixel", f"exact 0 0,address:{addr}"],
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline:
            try:
                cur = find_mixtape_hypr_client(env, target_pid=target_pid)
                if cur is not None and cur.get("size") == [width, height]:
                    break
            except Exception:
                pass
            time.sleep(0.1)
        time.sleep(0.2)


def capture_hypr_window(
    env: dict[str, str], png_path: Path, target_pid: int | None = None
) -> dict[str, Any]:
    client = wait_for_hypr_window(env, target_pid=target_pid, timeout=10.0)
    x, y = client["at"]
    w, h = client["size"]
    geom = f"{x},{y} {w}x{h}"
    subprocess.run(
        ["hyprctl", "dismissnotify", "-1"],
        env=env,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    time.sleep(0.05)
    subprocess.check_call(["grim", "-g", geom, str(png_path)], env=env)
    info = inspect_png(png_path)
    info["geometry"] = geom
    if not info["non_blank"]:
        raise RuntimeError(
            f"blank/solid PNG rejected: {png_path} (stddev_luma={info['stddev_luma']}, unique_colors={info['unique_colors']})"
        )
    return info


def _select_largest_macos_window(
    windows: list[dict[str, Any]],
    target_pid: int,
    min_width: float = 100.0,
    min_height: float = 100.0,
) -> int | None:
    best_id: int | None = None
    best_area = 0.0
    for w in windows:
        if w.get("kCGWindowOwnerPID") != target_pid or w.get("kCGWindowLayer") != 0:
            continue
        win_num = w.get("kCGWindowNumber")
        if win_num is None:
            continue
        bounds = w.get("kCGWindowBounds")
        if bounds is None or not hasattr(bounds, "get"):
            continue
        try:
            width = float(bounds.get("Width", 0) or 0)
            height = float(bounds.get("Height", 0) or 0)
        except (TypeError, ValueError):
            continue
        if width < min_width or height < min_height:
            continue
        area = width * height
        if area > best_area:
            best_area = area
            best_id = int(win_num)
    return best_id


def preflight_macos_capture(evidence_dir: Path, run_id: str) -> dict[str, Any] | None:
    """Verify macOS Screen Recording TCC permission and unlocked Aqua session before building/launching."""
    swift_code = """
import CoreGraphics
import Foundation

let access = CGPreflightScreenCaptureAccess()
var locked = false
if let dict = CGSessionCopyCurrentDictionary() as? [String: Any],
   let val = dict["CGSSessionScreenIsLocked"] {
    if let b = val as? Bool {
        locked = b
    } else if let n = val as? NSNumber {
        locked = n.boolValue
    } else if let i = val as? Int {
        locked = i != 0
    }
}
let payload: [String: Any] = [
    "screen_capture_access": access,
    "screen_locked": locked,
]
if let data = try? JSONSerialization.data(withJSONObject: payload),
   let text = String(data: data, encoding: .utf8) {
    print(text)
}
"""
    try:
        proc = subprocess.run(
            ["swift", "-e", swift_code],
            capture_output=True,
            text=True,
            timeout=15,
        )
    except FileNotFoundError as exc:
        raise RuntimeError(
            "macOS capture preflight failed: 'swift' not found in PATH — "
            "install Xcode Command Line Tools (`xcode-select --install`) and retry"
        ) from exc
    except subprocess.TimeoutExpired as exc:
        raise RuntimeError(
            "macOS capture preflight timed out running 'swift' — "
            "verify Xcode Command Line Tools are installed and responsive"
        ) from exc

    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").strip()[-400:]
        raise RuntimeError(
            f"macOS capture preflight failed (swift exited {proc.returncode}): {detail}"
        )

    raw_out = (proc.stdout or "").strip()
    try:
        json_line = [ln.strip() for ln in raw_out.splitlines() if ln.strip()][-1]
        data = json.loads(json_line)
    except Exception as exc:
        raise RuntimeError(
            f"macOS capture preflight returned invalid JSON from swift: {raw_out!r}"
        ) from exc

    if not isinstance(data, dict) or "screen_capture_access" not in data or "screen_locked" not in data:
        raise RuntimeError(
            f"macOS capture preflight returned unexpected payload: {data!r}"
        )

    screen_capture_access = bool(data["screen_capture_access"])
    screen_locked = bool(data["screen_locked"])

    session_manager = ""
    try:
        mgr = subprocess.run(
            ["launchctl", "managername"],
            capture_output=True,
            text=True,
            timeout=5,
        )
        if mgr.returncode == 0:
            session_manager = (mgr.stdout or "").strip()
    except Exception:
        session_manager = ""

    preflight = {
        "screen_capture_access": screen_capture_access,
        "screen_locked": screen_locked,
        "session_manager": session_manager,
    }

    if screen_capture_access and not screen_locked:
        log(
            f"macOS capture preflight PASSED (screen_capture_access=true, "
            f"screen_locked=false, session_manager={session_manager or 'unknown'})"
        )
        return None

    reasons: list[str] = []
    if not screen_capture_access:
        reasons.append("Screen Recording TCC denied (CGPreflightScreenCaptureAccess()=false)")
    if screen_locked:
        reasons.append("screen is locked (CGSSessionScreenIsLocked=true)")
    if session_manager:
        reasons.append(f"session_manager={session_manager}")
    reason = f"UNVERIFIED (macOS capture blocked: {'; '.join(reasons)})"

    evidence_dir.mkdir(parents=True, exist_ok=True)
    summary: dict[str, Any] = {
        "ok": False,
        "unverified": True,
        "run_id": run_id,
        "mode": "macos",
        "reason": reason,
        "preflight": preflight,
    }
    summary_path = evidence_dir / "summary.json"
    summary_path.write_text(json.dumps(summary, indent=2) + "\n")

    log(reason)
    log(
        "To fix macOS capture verification: grant 'Screen & System Audio Recording' in "
        "System Settings -> Privacy & Security to 'sshd-keygen-wrapper' (for SSH/Remote Login) "
        "or your terminal app, unlock the screen if locked, or run verify-desktop inside an "
        "authorized local Aqua terminal."
    )
    log(f"Wrote {summary_path} (exiting with code 2).")
    return summary


def find_macos_window_id(target_pid: int) -> int | None:
    swift_code = f"""
import CoreGraphics
import Foundation
let opts = CGWindowListOption(arrayLiteral: .optionOnScreenOnly, .excludeDesktopElements)
var bestID: Int? = nil
var bestArea: Double = 0
if let list = CGWindowListCopyWindowInfo(opts, kCGNullWindowID) as? [[String: Any]] {{
    for w in list {{
        let pid = (w[kCGWindowOwnerPID as String] as? Int) ?? 0
        let layer = (w[kCGWindowLayer as String] as? Int) ?? -1
        guard pid == {target_pid}, layer == 0 else {{ continue }}
        guard let num = w[kCGWindowNumber as String] as? Int else {{ continue }}
        guard let boundsDict = w[kCGWindowBounds as String] as? NSDictionary,
              let rect = CGRect(dictionaryRepresentation: boundsDict as CFDictionary) else {{ continue }}
        let width = Double(rect.size.width)
        let height = Double(rect.size.height)
        guard width >= 100.0 && height >= 100.0 else {{ continue }}
        let area = width * height
        if area > bestArea {{
            bestArea = area
            bestID = num
        }}
    }}
}}
if let bestID = bestID {{
    print(bestID)
}}
"""
    try:
        out = subprocess.check_output(
            ["swift", "-e", swift_code], text=True, stderr=subprocess.DEVNULL, timeout=10
        ).strip()
        if out.isdigit():
            return int(out)
    except Exception:
        pass
    try:
        import Quartz  # type: ignore

        opts = Quartz.kCGWindowListOptionOnScreenOnly | getattr(
            Quartz, "kCGWindowListExcludeDesktopElements", 0
        )
        wins = Quartz.CGWindowListCopyWindowInfo(opts, Quartz.kCGNullWindowID)
        if wins:
            return _select_largest_macos_window(list(wins), target_pid)
    except Exception:
        pass
    return None


def wait_for_macos_window(target_pid: int, timeout: float = 15.0) -> int:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        wid = find_macos_window_id(target_pid)
        if wid is not None:
            return wid
        time.sleep(0.2)
    raise RuntimeError(f"timed out waiting for macOS window for pid {target_pid}")


def capture_macos_window(target_pid: int, png_path: Path) -> dict[str, Any]:
    wid = wait_for_macos_window(target_pid, timeout=10.0)
    subprocess.check_call(["screencapture", "-l", str(wid), "-o", str(png_path)])
    info = inspect_png(png_path)
    info["window_id"] = wid
    if not info["non_blank"]:
        raise RuntimeError(
            f"blank/solid PNG rejected: {png_path} (stddev_luma={info['stddev_luma']}, unique_colors={info['unique_colors']})"
        )
    return info


def build_mxtp_binary() -> Path:
    DEBUG_BIN_DIR.mkdir(parents=True, exist_ok=True)
    mxtp_bin = DEBUG_BIN_DIR / "mxtp"
    base_env = os.environ.copy()
    base_env.setdefault("GOMAXPROCS", "4")
    base_env["CGO_ENABLED"] = "0"
    log("building mxtp (CGO_ENABLED=0)...")
    subprocess.check_call(
        ["go", "build", "-trimpath", "-o", str(mxtp_bin), "./cmd/mxtp"],
        cwd=REPO_ROOT,
        env=base_env,
    )
    return mxtp_bin


def build_desktop_binaries(mode: str) -> dict[str, Any]:
    DEBUG_BIN_DIR.mkdir(parents=True, exist_ok=True)
    daemon_bin = DEBUG_BIN_DIR / "mixtape-desktop"
    ui_bin = DEBUG_BIN_DIR / "mixtape-desktop-ui"
    base_env = os.environ.copy()
    base_env.setdefault("GOMAXPROCS", "4")

    if mode == "macos":
        log("building mixtape-desktop + mixtape-desktop-ui (macOS CGO_ENABLED=1)...")
        env = {**base_env, "CGO_ENABLED": "1"}
        subprocess.check_call(
            ["go", "build", "-trimpath", "-o", str(daemon_bin), "./cmd/mixtape-desktop"],
            cwd=DESKTOP_DIR,
            env=env,
        )
        subprocess.check_call(
            ["go", "build", "-trimpath", "-o", str(ui_bin), "./cmd/mixtape-desktop-ui"],
            cwd=DESKTOP_DIR,
            env=env,
        )
        return {"daemon": str(daemon_bin), "ui": str(ui_bin), "tags": []}

    log("building mixtape-desktop (CGO_ENABLED=0)...")
    subprocess.check_call(
        ["go", "build", "-trimpath", "-o", str(daemon_bin), "./cmd/mixtape-desktop"],
        cwd=DESKTOP_DIR,
        env={**base_env, "CGO_ENABLED": "0"},
    )
    has_vulkan = (
        subprocess.run(
            ["cc", "-x", "c", "-E", "-"],
            input="#include <vulkan/vulkan.h>\n",
            text=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        ).returncode
        == 0
    )
    ui_cmd = ["go", "build", "-trimpath"]
    tags: list[str] = []
    if not has_vulkan:
        ui_cmd += ["-tags", "novulkan"]
        tags.append("novulkan")
    ui_cmd += ["-o", str(ui_bin), "./cmd/mixtape-desktop-ui"]
    log(f"building mixtape-desktop-ui (CGO_ENABLED=1, tags={tags})...")
    subprocess.check_call(
        ui_cmd,
        cwd=DESKTOP_DIR,
        env={**base_env, "CGO_ENABLED": "1"},
    )
    return {"daemon": str(daemon_bin), "ui": str(ui_bin), "tags": tags}


def installed_hyprland_version() -> tuple[int, int, int] | None:
    try:
        out = subprocess.check_output(
            ["Hyprland", "--version"], text=True, stderr=subprocess.STDOUT, timeout=5
        )
    except Exception:
        return None
    m = re.search(r"Hyprland\s+(\d+)\.(\d+)(?:\.(\d+))?", out)
    if not m:
        return None
    return (int(m.group(1)), int(m.group(2)), int(m.group(3) or 0))


def _rmtree_force(path: Path) -> None:
    """Remove a directory tree even if files/dirs inside were sealed read-only."""
    if not path.exists():
        return
    for root_p, dirs, files in os.walk(path):
        for d in dirs:
            p = os.path.join(root_p, d)
            if not os.path.islink(p):
                try:
                    os.chmod(p, 0o700)
                except OSError:
                    pass
        for f in files:
            p = os.path.join(root_p, f)
            if not os.path.islink(p):
                try:
                    os.chmod(p, 0o600)
                except OSError:
                    pass
    shutil.rmtree(path, ignore_errors=True)


def start_isolated_hyprland(
    tmp_root: Path, log_path: Path, width: int, height: int
) -> tuple[subprocess.Popen[Any], dict[str, str]]:
    xdg = tmp_root / "r"
    xdg.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(xdg, 0o700)

    parent_xdg = os.environ.get("XDG_RUNTIME_DIR", f"/run/user/{os.getuid()}")
    parent_wl_name = os.environ.get("WAYLAND_DISPLAY", "")
    parent_wl_path: Path | None = None
    if parent_wl_name and (Path(parent_xdg) / parent_wl_name).exists():
        parent_wl_path = Path(parent_xdg) / parent_wl_name
    else:
        for cand in sorted(glob.glob(f"{parent_xdg}/wayland-*")):
            if not cand.endswith(".lock"):
                parent_wl_path = Path(cand)
                break

    conf_lines = [
        f"monitor = HEADLESS-1,{width}x{height}@60,0x0,1",
        f"monitor = WAYLAND-1,{width}x{height}@60,0x0,1",
        "misc {",
        "    disable_hyprland_logo = true",
        "    disable_splash_rendering = true",
        "}",
        "general {",
        "    gaps_in = 0",
        "    gaps_out = 0",
        "    border_size = 0",
        "}",
        "animations {",
        "    enabled = false",
        "}",
    ]
    hypr_ver = installed_hyprland_version()
    if hypr_ver is not None and hypr_ver >= (0, 45, 0):
        conf_lines += [
            "ecosystem {",
            "    no_update_news = true",
            "    no_donation_nag = true",
            "}",
        ]
    conf_lines.append("")
    conf_path = tmp_root / "hyprland.conf"
    conf_path.write_text("\n".join(conf_lines))

    hypr_env = {
        "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
        "HOME": str(tmp_root),
        "XDG_RUNTIME_DIR": str(xdg),
        "XDG_CONFIG_HOME": str(tmp_root / ".config"),
        "XDG_CACHE_HOME": str(tmp_root / ".cache"),
        "XDG_DATA_HOME": str(tmp_root / ".local" / "share"),
        "XDG_STATE_HOME": str(tmp_root / ".local" / "state"),
        "HYPRLAND_NO_SD_NOTIFY": "1",
        "HYPRLAND_NO_SD_VARS": "1",
        "HYPRLAND_NO_RT": "1",
        "HYPRLAND_NO_CRASHREPORTER": "1",
    }
    if parent_wl_path is not None:
        os.symlink(str(parent_wl_path), str(xdg / "parent-wl"))
        hypr_env["WAYLAND_DISPLAY"] = "parent-wl"
        log(f"starting isolated nested Hyprland (parent={parent_wl_path.name}, target={width}x{height})")
    else:
        hypr_env["AQ_BACKENDS"] = "headless"
        hypr_env["WLR_BACKENDS"] = "headless"
        hypr_env["AQ_NO_KMS_REQUIREMENT"] = "1"
        hypr_env["LIBGL_ALWAYS_SOFTWARE"] = "1"
        log(f"starting isolated standalone headless Hyprland ({width}x{height})")

    with log_path.open("w") as logf:
        proc = subprocess.Popen(
            ["Hyprland", "-c", str(conf_path)],
            env=hypr_env,
            stdout=logf,
            stderr=logf,
        )

    sig: str | None = None
    wdisp: str | None = None
    deadline = time.monotonic() + 15.0
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            tail = log_path.read_text(errors="ignore")[-2000:]
            raise RuntimeError(f"Hyprland exited early (code={proc.returncode}):\n{tail}")
        socks = glob.glob(str(xdg / "hypr" / "*" / ".socket.sock"))
        wls = [
            w
            for w in glob.glob(str(xdg / "wayland-*"))
            if not w.endswith(".lock") and os.path.basename(w) != "parent-wl"
        ]
        if socks and wls:
            sig = os.path.basename(os.path.dirname(socks[0]))
            wdisp = os.path.basename(wls[0])
            break
        time.sleep(0.1)

    if not sig or not wdisp:
        terminate_proc(proc, "Hyprland")
        tail = log_path.read_text(errors="ignore")[-2000:]
        raise RuntimeError(f"timed out waiting for isolated Hyprland sockets:\n{tail}")

    client_env = dict(hypr_env)
    client_env["HYPRLAND_INSTANCE_SIGNATURE"] = sig
    client_env["WAYLAND_DISPLAY"] = wdisp

    mons: list[dict[str, Any]] = []
    mon_deadline = time.monotonic() + 6.0
    while time.monotonic() < mon_deadline:
        try:
            mons = json.loads(
                subprocess.check_output(["hyprctl", "monitors", "-j"], env=client_env, text=True)
            )
            if mons:
                break
        except Exception:
            pass
        time.sleep(0.15)
    if not mons:
        subprocess.check_call(
            ["hyprctl", "output", "create", "headless", "HEADLESS-1"], env=client_env
        )
        time.sleep(0.3)
        subprocess.check_call(
            ["hyprctl", "keyword", "monitor", f"HEADLESS-1,{width}x{height}@60,0x0,1"],
            env=client_env,
        )
        time.sleep(0.3)
        mons = json.loads(
            subprocess.check_output(["hyprctl", "monitors", "-j"], env=client_env, text=True)
        )
    if not mons:
        terminate_proc(proc, "Hyprland")
        raise RuntimeError("isolated Hyprland has no active monitors")

    subprocess.run(
        ["hyprctl", "dismissnotify", "-1"],
        env=client_env,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )

    log(
        "isolated Hyprland ready: "
        + ", ".join(f"{m['name']}={m['width']}x{m['height']}" for m in mons)
    )
    return proc, client_env


def discover_live_hyprland_env() -> dict[str, str]:
    xdg = os.environ.get("XDG_RUNTIME_DIR") or f"/run/user/{os.getuid()}"
    wdisp = os.environ.get("WAYLAND_DISPLAY", "")
    if not wdisp:
        wls = [w for w in glob.glob(f"{xdg}/wayland-*") if not w.endswith(".lock")]
        if wls:
            wdisp = os.path.basename(wls[0])
    sig = os.environ.get("HYPRLAND_INSTANCE_SIGNATURE", "")
    if not sig:
        socks = glob.glob(f"{xdg}/hypr/*/.socket.sock")
        if socks:
            sig = os.path.basename(os.path.dirname(socks[0]))
    if not wdisp or not sig:
        raise RuntimeError(
            "linux-live mode requires active WAYLAND_DISPLAY and HYPRLAND_INSTANCE_SIGNATURE"
        )
    return {
        "XDG_RUNTIME_DIR": xdg,
        "WAYLAND_DISPLAY": wdisp,
        "HYPRLAND_INSTANCE_SIGNATURE": sig,
    }


def start_real_instance_hub(
    tmp_root: Path, mxtp_bin: Path, hub_log_path: Path
) -> tuple[subprocess.Popen[Any], TailscaleIdentityProxy, Path, Path, dict[str, Any]]:
    """Start an isolated disposable Hub seeded from an allowlist-only non-secret snapshot."""
    src_state, src_knowledge, src_skills = detect_real_instance_paths()
    hub_home = tmp_root / "hub-home"
    snapshot_info = create_real_instance_snapshot(
        src_state=src_state,
        src_knowledge=src_knowledge,
        src_skills=src_skills,
        hub_home=hub_home,
        mxtp_bin=mxtp_bin,
    )
    assert_snapshot_safe(hub_home)
    snapshot_info["snapshot_safety_verified"] = True
    hub_run = tmp_root / "hub-run"
    hub_run.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(hub_run, 0o700)
    hub_sock = hub_run / "hub.sock"

    ts_proxy = TailscaleIdentityProxy(hub_sock, owner="owner@github")
    ts_proxy.start()

    machines = snapshot_info.get("machines") or ["verify-machine"]
    machines_toml = ", ".join(json.dumps(m) for m in machines)
    hub_config = tmp_root / "hub.toml"
    hub_config.write_text(
        "\n".join(
            [
                'allowed_logins = ["owner@github"]',
                'knowledge = "~/Knowledge"',
                'public_skills = "~/Skills"',
                'projects_dir = "~/Projects"',
                f"machines = [{machines_toml}]",
                f'socket = "{hub_sock}"',
                'hub_name = "verify-real-snapshot"',
                "first_run_minutes = 30",
                f"serve_uid = {os.getuid()}",
                f'public_url = "{ts_proxy.url}"',
                "",
            ]
        ),
        encoding="utf-8",
    )

    hub_env = sandbox_env(
        hub_home,
        {
            "MIXTAPE_HUB_CONFIG": str(hub_config),
            "XDG_RUNTIME_DIR": str(hub_run),
        },
    )
    with hub_log_path.open("w") as logf:
        hub_proc = subprocess.Popen(
            [str(mxtp_bin), "hub"],
            env=hub_env,
            stdout=logf,
            stderr=logf,
        )

    deadline = time.monotonic() + 20.0
    while time.monotonic() < deadline:
        if hub_proc.poll() is not None:
            ts_proxy.stop()
            tail = hub_log_path.read_text(errors="ignore")[-2000:]
            raise RuntimeError(f"disposable real-instance hub exited ({hub_proc.returncode}):\n{tail}")
        if hub_sock.exists():
            try:
                with urllib.request.urlopen(f"{ts_proxy.url}/", timeout=3) as resp:
                    if resp.status == 200:
                        return hub_proc, ts_proxy, hub_home, hub_config, snapshot_info
            except Exception:
                pass
        time.sleep(0.15)

    terminate_proc(hub_proc, "disposable-hub")
    ts_proxy.stop()
    tail = hub_log_path.read_text(errors="ignore")[-2000:]
    raise RuntimeError(f"timed out waiting for disposable real-instance hub HTTP 200:\n{tail}")


def pair_isolated_desktop_home(
    source: str,
    hub_run_id: str,
    hub_home: Path | None,
    hub_config: Path | None,
    hub_url: str,
    mxtp_bin: Path,
    desktop_home: Path,
) -> dict[str, Any]:
    desktop_home.mkdir(parents=True, exist_ok=True)
    (desktop_home / ".gitconfig").write_text(
        "[user]\n\tname = Mixtape Verify\n\temail = verify@example.invalid\n[init]\n\tdefaultBranch = main\n"
    )
    if source == "real-instance":
        assert hub_home is not None and hub_config is not None
        pair_out = subprocess.check_output(
            [str(mxtp_bin), "hub", "pair-code"],
            cwd=hub_home,
            env=sandbox_env(hub_home, {"MIXTAPE_HUB_CONFIG": str(hub_config)}),
            text=True,
        )
    else:
        pair_out = subprocess.check_output(
            [str(CONTROL_MIXTAPE), "--run-id", hub_run_id, "hub-cli", "--", "pair-code"],
            cwd=REPO_ROOT,
            text=True,
        )
    m = re.search(r"sh\s+-s\s+--\s+([A-Za-z0-9-]+)", pair_out) or re.search(
        r"pair\s+\S+\s+([A-Za-z0-9-]+)", pair_out
    )
    if not m:
        raise RuntimeError(f"could not parse pairing code from:\n{pair_out}")
    code = m.group(1)

    env = sandbox_env(desktop_home)
    subprocess.check_call(
        [str(mxtp_bin), "pair", hub_url, code, "--machine", "desktop-verify"],
        cwd=desktop_home,
        env=env,
        stdout=subprocess.DEVNULL,
    )
    run_proc = subprocess.run(
        [str(mxtp_bin), "run"],
        cwd=desktop_home,
        env=env,
        capture_output=True,
        text=True,
    )
    if run_proc.returncode != 0:
        log(f"NOTE: isolated mxtp run exited {run_proc.returncode} (continuing): {run_proc.stderr.strip()[-300:]}")
    return {"machine": "desktop-verify", "paired": True, "sync_rc": run_proc.returncode}


def authenticate_desktop_session(
    pw: PlaywrightDriver, hub_url: str, session_origin: str, desktop_home: Path
) -> dict[str, Any]:
    """Perform the real /auth/app/start -> Playwright virtual passkey approve -> /auth/app/poll flow."""
    start_req = urllib.request.Request(
        f"{hub_url}/auth/app/start",
        data=json.dumps({"next": "/"}).encode("utf-8"),
        headers={
            "Content-Type": "application/json",
            "Accept": "application/json",
            "Origin": hub_url,
            "User-Agent": "MixtapeDesktop/3",
        },
        method="POST",
    )
    with urllib.request.urlopen(start_req, timeout=10) as resp:
        started = json.loads(resp.read().decode("utf-8"))

    poll_token = started["poll"]
    approve_url = started["approve"]
    pw.call({"op": "approve", "url": approve_url})

    cookie_val: str | None = None
    cookie_name: str | None = None
    deadline = time.monotonic() + 10.0
    while time.monotonic() < deadline:
        poll_req = urllib.request.Request(
            f"{hub_url}/auth/app/poll",
            data=json.dumps({"poll": poll_token}).encode("utf-8"),
            headers={
                "Content-Type": "application/json",
                "Accept": "application/json",
                "Origin": hub_url,
                "User-Agent": "MixtapeDesktop/3",
            },
            method="POST",
        )
        with urllib.request.urlopen(poll_req, timeout=10) as resp:
            set_cookies = resp.headers.get_all("Set-Cookie") or []
            body = json.loads(resp.read().decode("utf-8"))
            if not body.get("waiting"):
                for sc in set_cookies:
                    for prefix in ("__Host-mixtape=", "mixtape="):
                        if sc.startswith(prefix):
                            cookie_name = prefix[:-1]
                            cookie_val = sc[len(prefix) :].split(";", 1)[0].strip()
                            break
                    if cookie_val:
                        break
                break
        time.sleep(0.2)

    if not cookie_val:
        raise RuntimeError("real /auth/app/poll completed without issuing a session cookie")

    sess_dir = desktop_home / ".local" / "state" / "mixtape-desktop"
    sess_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(sess_dir, 0o700)
    sess_file = sess_dir / "session.json"
    sess_file.write_text(
        json.dumps({"hub_origin": session_origin, "cookie": cookie_val}) + "\n"
    )
    os.chmod(sess_file, 0o600)
    return {"authenticated": True, "hub_cookie_name": cookie_name}


def resolve_mode(requested: str) -> str:
    if requested != "auto":
        return requested
    sys_name = platform.system()
    if sys_name == "Darwin":
        return "macos"
    if sys_name == "Linux":
        return "linux-headless"
    raise RuntimeError(f"unsupported OS for auto mode: {sys_name}")


def main() -> int:
    parser = argparse.ArgumentParser(
        prog="verify-desktop",
        description="Real-binary visual verification harness for Mixtape Desktop.",
    )
    parser.add_argument(
        "--run-id",
        default=f"desktop-{time.strftime('%Y%m%d-%H%M%S')}",
        help="Unique run identifier (default: desktop-<timestamp>)",
    )
    parser.add_argument(
        "--mode",
        choices=["auto", "linux-headless", "linux-live", "macos"],
        default="auto",
        help="Execution mode (default: auto)",
    )
    parser.add_argument(
        "--source",
        choices=["auto", "real-instance", "synthetic"],
        default="auto",
        help=(
            "Data source for the disposable Hub: 'real-instance' uses an allowlist-only "
            "read-only non-secret snapshot of ~/.local/state/mixtape-hub and ~/Knowledge; "
            "'synthetic' uses an empty seeded control-mixtape world; 'auto' (default) "
            "chooses real-instance whenever present, falling back to synthetic on clean CI hosts."
        ),
    )
    parser.add_argument(
        "--viewport",
        default=DEFAULT_VIEWPORT,
        help=f"Primary laptop viewport as WxH (default: {DEFAULT_VIEWPORT})",
    )
    parser.add_argument(
        "--theme",
        choices=["light", "dark", "both"],
        default="both",
        help="Themes to capture (default: both)",
    )
    parser.add_argument(
        "--skip-build",
        action="store_true",
        help="Skip building mxtp, mixtape-desktop, and mixtape-desktop-ui if present",
    )
    parser.add_argument(
        "--routes",
        default=",".join(DEFAULT_ROUTES),
        help="Comma-separated list of routes to capture",
    )
    parser.add_argument(
        "--skip-signed-out",
        action="store_true",
        help="Skip unpaired signed-out onboarding capture before pairing",
    )
    parser.add_argument(
        "--skip-narrow",
        action="store_true",
        help="Skip narrow responsive (720x760) paired captures",
    )
    parser.add_argument(
        "--keep-open",
        action="store_true",
        help="Keep processes and world directories around after capture for debugging",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="Emit summary JSON to stdout",
    )
    parser.add_argument(
        "--evidence-dir",
        default="",
        help="Override output directory for preserved evidence",
    )
    args = parser.parse_args()

    run_id = validate_run_id(args.run_id)
    mode = resolve_mode(args.mode)
    source = resolve_source(args.source)
    vp_w, vp_h = parse_viewport(args.viewport)
    routes = [r.strip() for r in args.routes.split(",") if r.strip()]
    themes = ["light", "dark"] if args.theme == "both" else [args.theme]

    run_dir = VERIFY_ROOT / run_id
    evidence_dir = (
        Path(args.evidence_dir).resolve()
        if args.evidence_dir
        else (run_dir / "evidence" / "desktop")
    )
    evidence_dir.mkdir(parents=True, exist_ok=True)
    world_desktop = run_dir / "world-desktop"
    desktop_home = world_desktop / "home"
    desktop_home.mkdir(parents=True, exist_ok=True)
    tmp_root = Path(tempfile.mkdtemp(prefix="mvd-", dir="/tmp"))
    os.chmod(tmp_root, 0o700)

    hub_run_id = f"{run_id}-hub"
    hub_run_dir = VERIFY_ROOT / hub_run_id
    hypr_proc: subprocess.Popen[Any] | None = None
    desktop_proc: subprocess.Popen[Any] | None = None
    real_hub_proc: subprocess.Popen[Any] | None = None
    ts_proxy: TailscaleIdentityProxy | None = None
    proxy: HubTelemetryProxy | None = None
    pw: PlaywrightDriver | None = None
    hub_launch_attempted = False
    hub_launched = False

    desktop_log_path = evidence_dir / "desktop.log"
    hypr_log_path = evidence_dir / "hyprland.log"
    hub_log_path = evidence_dir / "hub.log"
    api_log_path = evidence_dir / "api-requests.jsonl"
    summary_path = evidence_dir / "summary.json"

    def cleanup() -> None:
        nonlocal desktop_proc, hypr_proc, real_hub_proc, ts_proxy, proxy, pw
        if args.keep_open:
            log(f"--keep-open set; leaving processes running (tmp={tmp_root})")
            return
        if pw is not None:
            pw.close()
            pw = None
        if desktop_proc is not None:
            for cpid in find_child_pids(desktop_proc.pid):
                try:
                    os.kill(cpid, signal.SIGTERM)
                except OSError:
                    pass
            terminate_proc(desktop_proc, "mixtape-desktop")
            desktop_proc = None
        if hypr_proc is not None:
            terminate_proc(hypr_proc, "Hyprland")
            hypr_proc = None
        if proxy is not None:
            proxy.stop()
            proxy = None
        if real_hub_proc is not None:
            terminate_proc(real_hub_proc, "disposable-hub")
            real_hub_proc = None
        if ts_proxy is not None:
            ts_proxy.stop()
            ts_proxy = None
        if hub_launch_attempted or hub_run_dir.exists():
            try:
                subprocess.run(
                    [str(CONTROL_MIXTAPE), "cleanup", "--run-id", hub_run_id],
                    cwd=REPO_ROOT,
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                    timeout=15,
                )
            except Exception:
                pass
            if not hub_launched and hub_run_dir.exists():
                _rmtree_force(hub_run_dir)
        _rmtree_force(tmp_root)
        _rmtree_force(world_desktop)

    def _sig_handler(signum: int, _frame: Any) -> None:
        log(f"received signal {signum}; cleaning up...")
        cleanup()
        sys.exit(128 + signum)

    signal.signal(signal.SIGINT, _sig_handler)
    signal.signal(signal.SIGTERM, _sig_handler)

    try:
        # 0. macOS Screen Recording TCC & screen-lock preflight BEFORE building or spawning Hub/Desktop
        if mode == "macos":
            unverified = preflight_macos_capture(evidence_dir, run_id)
            if unverified is not None:
                if args.json:
                    print(json.dumps(unverified, indent=2))
                return 2

        pw_pkg_json = find_playwright_pkg_json()

        # 1. Build mxtp + desktop binaries (unless --skip-build)
        mxtp_bin = DEBUG_BIN_DIR / "mxtp"
        if not (args.skip_build and mxtp_bin.exists()):
            mxtp_bin = build_mxtp_binary()

        if (
            args.skip_build
            and (DEBUG_BIN_DIR / "mixtape-desktop").exists()
            and (DEBUG_BIN_DIR / "mixtape-desktop-ui").exists()
        ):
            build_info = {
                "daemon": str(DEBUG_BIN_DIR / "mixtape-desktop"),
                "ui": str(DEBUG_BIN_DIR / "mixtape-desktop-ui"),
                "skipped": True,
            }
        else:
            build_info = build_desktop_binaries(mode)

        # 2. Verify zero WebKit / GTK3 dynamic links
        link_check = check_binary_links(mode, evidence_dir)
        if not link_check["ok"]:
            raise RuntimeError(f"forbidden dynamic link detected: {link_check['violations']}")
        log(f"binary link check PASSED (0 forbidden libs; see {link_check['report_path']})")

        # 3. Launch isolated Hub (real-instance disposable snapshot OR synthetic control-mixtape)
        hub_home: Path | None = None
        hub_config: Path | None = None
        snapshot_info: dict[str, Any] | None = None

        if source == "real-instance":
            log("creating allowlist-only disposable non-secret real-instance Hub snapshot...")
            real_hub_proc, ts_proxy, hub_home, hub_config, snapshot_info = start_real_instance_hub(
                tmp_root, mxtp_bin, hub_log_path
            )
            hub_url = ts_proxy.url
            log(
                f"disposable real-instance Hub live at {hub_url} "
                f"(state_files={snapshot_info['state_files_copied']}, "
                f"clients_scrubbed={snapshot_info['clients_scrubbed']}, "
                f"knowledge_files={snapshot_info['knowledge_files_copied']})"
            )
        else:
            launch_cmd = [
                str(CONTROL_MIXTAPE),
                "launch",
                "--run-id",
                hub_run_id,
                "--no-build",
                "--signed-out",
            ]
            log(f"launching isolated synthetic control-mixtape Hub world ({hub_run_id})...")
            hub_launch_attempted = True
            launch_out = subprocess.check_output(launch_cmd, cwd=REPO_ROOT, text=True)
            hub_launched = True
            hub_info = json.loads(launch_out)
            hub_url = hub_info["url"]
            log(f"isolated synthetic Hub live at {hub_url}")

        parsed_hub = urllib.parse.urlsplit(hub_url)

        # 4. Launch persistent Playwright driver + enroll throwaway virtual passkey
        log(f"starting Playwright Web Hub driver ({vp_w}x{vp_h}) and enrolling virtual passkey...")
        pw = PlaywrightDriver(tmp_root, pw_pkg_json, hub_url, vp_w, vp_h)
        pw.call({"op": "enroll"})

        # 5. Prepare display environment
        display_env: dict[str, str] = {}
        if mode == "linux-headless":
            hypr_proc, hypr_env = start_isolated_hyprland(tmp_root, hypr_log_path, vp_w, vp_h)
            display_env = {
                "XDG_RUNTIME_DIR": hypr_env["XDG_RUNTIME_DIR"],
                "WAYLAND_DISPLAY": hypr_env["WAYLAND_DISPLAY"],
                "HYPRLAND_INSTANCE_SIGNATURE": hypr_env["HYPRLAND_INSTANCE_SIGNATURE"],
            }
        elif mode == "linux-live":
            display_env = discover_live_hyprland_env()

        # 6. Start loopback telemetry proxy in front of isolated Hub
        proxy = HubTelemetryProxy(
            parsed_hub.hostname or "127.0.0.1",
            parsed_hub.port or 80,
            api_log_path,
        )
        proxy.start()

        daemon_bin = Path(build_info["daemon"])
        ui_bin = Path(build_info["ui"])
        sock_path = tmp_root / "mixtape-desktop.sock"

        def build_desktop_env() -> dict[str, str]:
            extra = {
                "PATH": f"{DEBUG_BIN_DIR}:{os.environ.get('PATH', '/usr/local/bin:/usr/bin:/bin')}",
                **display_env,
            }
            return sandbox_env(desktop_home, extra)

        def start_desktop(dark: bool, hub_origin: str | None) -> tuple[subprocess.Popen[Any], int]:
            nonlocal desktop_proc
            if sock_path.exists():
                sock_path.unlink()
            cmd = [
                str(daemon_bin),
                "--socket",
                str(sock_path),
                "--ui-bin",
                str(ui_bin),
                "--no-tray",
            ]
            if hub_origin:
                cmd += ["--hub", hub_origin]
            if dark:
                cmd.append("--dark-mode")
            with desktop_log_path.open("a") as logf:
                logf.write(f"\n=== launch dark={dark} hub={hub_origin or 'unpaired'} ===\n")
                logf.flush()
                env = build_desktop_env()
                proc = subprocess.Popen(cmd, env=env, stdout=logf, stderr=logf)
            desktop_proc = proc
            wait_for_control_socket(sock_path, timeout=10.0)
            ui_pid: int | None = None
            deadline = time.monotonic() + 12.0
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    raise RuntimeError(f"mixtape-desktop exited early (code={proc.returncode})")
                cpids = find_child_pids(proc.pid)
                if cpids:
                    ui_pid = cpids[0]
                    break
                time.sleep(0.15)
            if ui_pid is None:
                raise RuntimeError("mixtape-desktop-ui child process never spawned")
            return proc, ui_pid

        def stop_desktop() -> None:
            nonlocal desktop_proc
            if desktop_proc is not None:
                for cpid in find_child_pids(desktop_proc.pid):
                    try:
                        os.kill(cpid, signal.SIGTERM)
                    except OSError:
                        pass
                terminate_proc(desktop_proc, "mixtape-desktop")
                desktop_proc = None

        captures: list[dict[str, Any]] = []
        web_captures: list[dict[str, Any]] = []
        memory_samples: dict[str, Any] = {}
        reopen_check: dict[str, Any] = {}

        # 7. Capture paired Web Hub reference screenshots against the EXACT SAME disposable Hub
        web_routes = [r for r in routes if r != "/_desktop/this-machine"]
        for theme in themes:
            log(f"capturing Web Hub reference screenshots (theme={theme}, {vp_w}x{vp_h})...")
            for route in web_routes:
                out_png = evidence_dir / f"web-{route_slug(route)}-{theme}.png"
                try:
                    wres = pw.call(
                        {
                            "op": "screenshot",
                            "route": route,
                            "theme": theme,
                            "width": vp_w,
                            "height": vp_h,
                            "out": str(out_png),
                        }
                    )
                    info = inspect_png(out_png)
                    info["surface"] = "web"
                    info["route"] = route
                    info["theme"] = theme
                    info["viewport"] = f"{vp_w}x{vp_h}"
                    info["http_status"] = wres.get("status")
                    info["horizontal_overflow"] = bool(wres.get("horizontalOverflow"))
                    info["has_cookies_off_banner"] = bool(wres.get("hasCookiesOffBanner"))
                    info["has_cookies_nav"] = bool(wres.get("hasCookiesNav"))
                    info["console_errors"] = wres.get("errors", [])
                    web_captures.append(info)
                    log(
                        f"captured {out_png.name} ({info['width']}x{info['height']}, "
                        f"status={info['http_status']}, overflow={info['horizontal_overflow']}, "
                        f"errors={len(info['console_errors'])})"
                    )
                except Exception as exc:
                    log(f"WARNING: Web capture failed for {route} ({theme}): {exc}")
                    web_captures.append(
                        {
                            "surface": "web",
                            "route": route,
                            "theme": theme,
                            "viewport": f"{vp_w}x{vp_h}",
                            "path": str(out_png),
                            "error": str(exc),
                            "non_blank": False,
                        }
                    )

        if not args.skip_narrow and "dark" in themes:
            nw, nh = NARROW_VIEWPORT
            log(f"capturing narrow responsive Web Hub screenshots (dark, {nw}x{nh})...")
            for route in NARROW_ROUTES:
                out_png = evidence_dir / f"web-{route_slug(route)}-dark-narrow.png"
                try:
                    wres = pw.call(
                        {
                            "op": "screenshot",
                            "route": route,
                            "theme": "dark",
                            "width": nw,
                            "height": nh,
                            "out": str(out_png),
                        }
                    )
                    info = inspect_png(out_png)
                    info["surface"] = "web"
                    info["route"] = route
                    info["theme"] = "dark"
                    info["viewport"] = f"{nw}x{nh}"
                    info["narrow"] = True
                    info["http_status"] = wres.get("status")
                    info["horizontal_overflow"] = bool(wres.get("horizontalOverflow"))
                    info["has_cookies_off_banner"] = bool(wres.get("hasCookiesOffBanner"))
                    info["has_cookies_nav"] = bool(wres.get("hasCookiesNav"))
                    info["console_errors"] = wres.get("errors", [])
                    web_captures.append(info)
                    log(
                        f"captured {out_png.name} ({info['width']}x{info['height']}, "
                        f"status={info['http_status']}, overflow={info['horizontal_overflow']})"
                    )
                except Exception as exc:
                    log(f"WARNING: narrow Web capture failed for {route}: {exc}")
                    web_captures.append(
                        {
                            "surface": "web",
                            "route": route,
                            "theme": "dark",
                            "viewport": f"{nw}x{nh}",
                            "narrow": True,
                            "path": str(out_png),
                            "error": str(exc),
                            "non_blank": False,
                        }
                    )

        # 8. Optional signed-out onboarding capture BEFORE pairing
        if not args.skip_signed_out:
            first_dark = themes[0] == "dark"
            first_theme = themes[0]
            log(f"capturing unpaired signed-out onboarding ({first_theme})...")
            dproc, uipid = start_desktop(dark=first_dark, hub_origin=None)
            denv = build_desktop_env()
            if mode in ("linux-headless", "linux-live"):
                wait_for_hypr_window(denv, target_pid=uipid, timeout=15.0)
                set_hypr_viewport(mode, denv, vp_w, vp_h, target_pid=uipid)
                time.sleep(0.5)
                cap = capture_hypr_window(
                    denv,
                    evidence_dir / f"signed-out-{first_theme}.png",
                    target_pid=uipid,
                )
            else:
                wait_for_macos_window(uipid, timeout=15.0)
                time.sleep(0.6)
                cap = capture_macos_window(uipid, evidence_dir / f"signed-out-{first_theme}.png")
            cap["surface"] = "desktop"
            cap["route"] = "/_desktop/signed-out"
            cap["theme"] = first_theme
            cap["viewport"] = f"{vp_w}x{vp_h}"
            captures.append(cap)
            stop_desktop()

        # 9. Pair isolated client home + authenticate via real /auth/app/* passkey flow
        log("pairing isolated client home via real mxtp pair + mxtp run...")
        pair_info = pair_isolated_desktop_home(
            source=source,
            hub_run_id=hub_run_id,
            hub_home=hub_home,
            hub_config=hub_config,
            hub_url=hub_url,
            mxtp_bin=mxtp_bin,
            desktop_home=desktop_home,
        )
        client_toml = desktop_home / ".config" / "mixtape" / "client.toml"
        if client_toml.exists():
            client_toml.write_text(client_toml.read_text().replace(hub_url, proxy.origin))
        log("authenticating isolated Desktop via real /auth/app/start + virtual passkey...")
        auth_info = authenticate_desktop_session(pw, hub_url, proxy.origin, desktop_home)

        # 10. Capture every Desktop route in each requested theme
        for theme in themes:
            dark = theme == "dark"
            log(f"launching real mixtape-desktop (theme={theme}, {vp_w}x{vp_h})...")
            launch_home_hits = proxy.count_screen_200("/")
            dproc, uipid = start_desktop(dark=dark, hub_origin=None)
            denv = build_desktop_env()
            if mode in ("linux-headless", "linux-live"):
                wait_for_hypr_window(denv, target_pid=uipid, timeout=15.0)
                set_hypr_viewport(mode, denv, vp_w, vp_h, target_pid=uipid)
            else:
                wait_for_macos_window(uipid, timeout=15.0)

            for route_idx, route in enumerate(routes):
                out_png = evidence_dir / f"{route_slug(route)}-{theme}.png"
                route_capture_ok = False
                cap_live_200 = False
                cap_nav_delta_ok = False
                try:
                    is_hub_route = route != "/_desktop/this-machine"
                    is_initial_home = route_idx == 0 and route == "/"
                    before_hits = launch_home_hits if is_initial_home else proxy.count_screen_200(route)
                    if not is_initial_home:
                        send_control_cmd(sock_path, f"open {route}")
                    if is_hub_route:
                        if proxy.count_screen_200(route) <= before_hits:
                            api_deadline = time.monotonic() + 8.0
                            while time.monotonic() < api_deadline:
                                if proxy.count_screen_200(route) > before_hits:
                                    break
                                time.sleep(0.1)
                        after_hits = proxy.count_screen_200(route)
                        if after_hits <= before_hits:
                            if out_png.exists():
                                out_png.unlink()
                            raise RuntimeError(
                                f"navigation delta timeout for {route} ({theme}): "
                                f"/api/ui/screen 200 count stayed at {after_hits} (before={before_hits})"
                            )
                        cap_nav_delta_ok = True
                        cap_live_200 = True
                    else:
                        after_hits = before_hits
                        cap_nav_delta_ok = True
                        cap_live_200 = True

                    time.sleep(0.45)
                    if mode in ("linux-headless", "linux-live"):
                        cap = capture_hypr_window(denv, out_png, target_pid=uipid)
                    else:
                        cap = capture_macos_window(uipid, out_png)
                    cap["surface"] = "desktop"
                    cap["route"] = route
                    cap["theme"] = theme
                    cap["viewport"] = f"{vp_w}x{vp_h}"
                    cap["live_api_200"] = cap_live_200
                    cap["navigation_delta_ok"] = cap_nav_delta_ok
                    cap["nav_hits_before"] = before_hits
                    cap["nav_hits_after"] = after_hits
                    if is_initial_home:
                        cap["nav_initial_home"] = True
                    captures.append(cap)
                    route_capture_ok = True
                    log(
                        f"captured {out_png.name} ({cap['width']}x{cap['height']}, {cap['bytes']}B, "
                        f"stddev={cap['stddev_luma']}, live_api_200={cap['live_api_200']}, "
                        f"nav_delta={before_hits}->{after_hits})"
                    )
                except Exception as exc:
                    log(f"ERROR: Desktop capture failed for {route} ({theme}): {exc}")
                    captures.append(
                        {
                            "surface": "desktop",
                            "route": route,
                            "theme": theme,
                            "viewport": f"{vp_w}x{vp_h}",
                            "path": str(out_png),
                            "error": str(exc),
                            "non_blank": False,
                            "live_api_200": cap_live_200,
                            "navigation_delta_ok": cap_nav_delta_ok,
                        }
                    )

                # Inline narrow responsive Desktop capture (720x760, dark mode) while ALREADY on / or /skills
                if (
                    route_capture_ok
                    and not args.skip_narrow
                    and theme == "dark"
                    and route in NARROW_ROUTES
                    and mode in ("linux-headless", "linux-live")
                ):
                    nw, nh = NARROW_VIEWPORT
                    narrow_png = evidence_dir / f"{route_slug(route)}-dark-narrow.png"
                    log(f"capturing inline narrow Desktop screenshot for {route} ({nw}x{nh})...")
                    try:
                        set_hypr_viewport(mode, denv, nw, nh, target_pid=uipid)
                        time.sleep(0.45)
                        ncap = capture_hypr_window(denv, narrow_png, target_pid=uipid)
                        if ncap["width"] != nw or ncap["height"] != nh:
                            if narrow_png.exists():
                                narrow_png.unlink()
                            raise RuntimeError(
                                f"inline narrow resize failed for {route}: expected {nw}x{nh}, "
                                f"got {ncap['width']}x{ncap['height']}"
                            )
                        ncap["surface"] = "desktop"
                        ncap["route"] = route
                        ncap["theme"] = "dark"
                        ncap["viewport"] = f"{nw}x{nh}"
                        ncap["narrow"] = True
                        ncap["inline_resize"] = True
                        ncap["live_api_200"] = cap_live_200
                        ncap["navigation_delta_ok"] = cap_nav_delta_ok
                        captures.append(ncap)
                        log(
                            f"captured {narrow_png.name} ({ncap['width']}x{ncap['height']}, "
                            f"{ncap['bytes']}B, stddev={ncap['stddev_luma']})"
                        )
                    except Exception as exc:
                        log(f"ERROR: inline narrow Desktop capture failed for {route}: {exc}")
                        captures.append(
                            {
                                "surface": "desktop",
                                "route": route,
                                "theme": "dark",
                                "viewport": f"{nw}x{nh}",
                                "narrow": True,
                                "inline_resize": True,
                                "path": str(narrow_png),
                                "error": str(exc),
                                "non_blank": False,
                                "live_api_200": cap_live_200,
                                "navigation_delta_ok": cap_nav_delta_ok,
                            }
                        )
                    finally:
                        set_hypr_viewport(mode, denv, vp_w, vp_h, target_pid=uipid)
                        time.sleep(0.35)
                        restored = find_mixtape_hypr_client(denv, target_pid=uipid)
                        if restored is None or restored.get("size") != [vp_w, vp_h]:
                            got = restored.get("size") if restored else None
                            raise RuntimeError(
                                f"failed to restore Hyprland window to {vp_w}x{vp_h} after inline "
                                f"narrow capture on {route} (got {got})"
                            )

            # Record memory footprint while UI is live
            if mode in ("linux-headless", "linux-live"):
                d_mem = read_linux_proc_mem(dproc.pid)
                u_mem = read_linux_proc_mem(uipid)
                memory_samples[theme] = {
                    "daemon": d_mem,
                    "ui": u_mem,
                    "combined_pss_mib": round(
                        (d_mem.get("pss_kb", 0) + u_mem.get("pss_kb", 0)) / 1024.0, 2
                    ),
                    "combined_rss_mib": round(
                        (d_mem.get("rss_kb", 0) + u_mem.get("rss_kb", 0)) / 1024.0, 2
                    ),
                }
            else:
                d_mem = read_macos_proc_mem(dproc.pid)
                u_mem = read_macos_proc_mem(uipid)
                memory_samples[theme] = {
                    "daemon": d_mem,
                    "ui": u_mem,
                    "combined_phys_footprint_mib": round(
                        d_mem.get("phys_footprint_mib", 0.0)
                        + u_mem.get("phys_footprint_mib", 0.0),
                        2,
                    ),
                }

            # Close-to-tray + reopen verification on the first theme pass
            if not reopen_check:
                log(f"verifying close-to-tray + reopen ({theme})...")
                if mode in ("linux-headless", "linux-live"):
                    win = wait_for_hypr_window(denv, target_pid=uipid, timeout=5.0)
                    subprocess.check_call(
                        ["hyprctl", "dispatch", "closewindow", f"address:{win['address']}"],
                        env=denv,
                        stdout=subprocess.DEVNULL,
                    )
                else:
                    script = (
                        'tell application "System Events"\n'
                        f"    set frontmost of (first process whose unix id is {uipid}) to true\n"
                        "    delay 0.25\n"
                        '    keystroke "w" using command down\n'
                        "end tell\n"
                    )
                    subprocess.run(
                        ["osascript", "-e", script],
                        stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL,
                    )
                close_deadline = time.monotonic() + 8.0
                ui_exited = False
                while time.monotonic() < close_deadline:
                    if not find_child_pids(dproc.pid):
                        ui_exited = True
                        break
                    time.sleep(0.15)
                daemon_stayed_alive = pid_alive(dproc.pid)
                if not daemon_stayed_alive:
                    raise RuntimeError("mixtape-desktop daemon died on window close")
                if not ui_exited:
                    raise RuntimeError("mixtape-desktop-ui did not exit on window close")

                send_control_cmd(sock_path, "open /")
                new_uipid: int | None = None
                reopen_deadline = time.monotonic() + 10.0
                while time.monotonic() < reopen_deadline:
                    cpids = find_child_pids(dproc.pid)
                    if cpids:
                        new_uipid = cpids[0]
                        break
                    time.sleep(0.15)
                if new_uipid is None:
                    raise RuntimeError("mixtape-desktop-ui failed to respawn on control.sock reopen")
                reopen_png = evidence_dir / f"reopen-{theme}.png"
                if mode in ("linux-headless", "linux-live"):
                    wait_for_hypr_window(denv, target_pid=new_uipid, timeout=10.0)
                    set_hypr_viewport(mode, denv, vp_w, vp_h, target_pid=new_uipid)
                    time.sleep(0.5)
                    rcap = capture_hypr_window(denv, reopen_png, target_pid=new_uipid)
                else:
                    wait_for_macos_window(new_uipid, timeout=10.0)
                    time.sleep(0.5)
                    rcap = capture_macos_window(new_uipid, reopen_png)
                rcap["surface"] = "desktop"
                rcap["route"] = "/ (reopen)"
                rcap["theme"] = theme
                rcap["viewport"] = f"{vp_w}x{vp_h}"
                captures.append(rcap)
                reopen_check = {
                    "ok": True,
                    "daemon_stayed_alive": daemon_stayed_alive,
                    "ui_exited_on_close": ui_exited,
                    "old_ui_pid": uipid,
                    "new_ui_pid": new_uipid,
                    "png": str(reopen_png),
                }
                log(
                    f"close-to-tray + reopen PASSED (old_ui={uipid} -> new_ui={new_uipid}, daemon={dproc.pid} alive)"
                )

            stop_desktop()

        total_live_200 = sum(
            sum(1 for code in codes if code == 200) for codes in proxy.screen_hits.values()
        )

        (evidence_dir / "memory.json").write_text(json.dumps(memory_samples, indent=2) + "\n")

        # Sanitized summary (never includes raw secrets or personal hostnames)
        sanitized_snapshot = None
        if snapshot_info is not None:
            sanitized_snapshot = {
                k: v for k, v in snapshot_info.items() if k != "machines"
            }

        all_captures = web_captures + captures
        capture_errors = sum(1 for c in all_captures if c.get("error"))
        all_non_blank = bool(all_captures) and all(bool(c.get("non_blank")) for c in all_captures)
        has_hub_routes = any(r != "/_desktop/this-machine" for r in routes)
        hub_desktop_captures = [
            c
            for c in captures
            if c.get("route") in routes and c.get("route") != "/_desktop/this-machine"
        ]
        all_live_api_200 = (
            True
            if not has_hub_routes
            else (
                total_live_200 > 0
                and bool(hub_desktop_captures)
                and all(bool(c.get("live_api_200")) for c in hub_desktop_captures)
            )
        )
        all_navigation_delta_ok = (
            True
            if not has_hub_routes
            else (
                bool(hub_desktop_captures)
                and all(bool(c.get("navigation_delta_ok")) for c in hub_desktop_captures)
            )
        )
        cookies_enabled = bool(
            snapshot_info.get("cookies_enabled", False) if snapshot_info is not None else False
        )
        cookies_metadata_only = bool(
            snapshot_info.get("cookies_metadata_only", True) if snapshot_info is not None else True
        )
        cookies_parity_ok = True
        if cookies_enabled:
            web_cookies_caps = [
                c for c in web_captures if c.get("route") == "/cookies" and not c.get("narrow")
            ]
            web_home_caps = [
                c for c in web_captures if c.get("route") == "/" and not c.get("narrow")
            ]
            if web_cookies_caps and any(c.get("has_cookies_off_banner") for c in web_cookies_caps):
                cookies_parity_ok = False
            if web_home_caps and not all(c.get("has_cookies_nav") for c in web_home_caps):
                cookies_parity_ok = False
            with proxy.lock:
                desktop_cookies_chk = proxy.screen_checks.get("/cookies")
                desktop_home_chk = proxy.screen_checks.get("/")
            if "/cookies" in routes and (
                not desktop_cookies_chk or desktop_cookies_chk.get("has_off_section")
            ):
                cookies_parity_ok = False
            if "/" in routes and (
                not desktop_home_chk or not desktop_home_chk.get("has_cookies_nav")
            ):
                cookies_parity_ok = False

        ok = (
            all_non_blank
            and all_live_api_200
            and all_navigation_delta_ok
            and cookies_parity_ok
            and capture_errors == 0
        )

        summary = {
            "ok": ok,
            "run_id": run_id,
            "mode": mode,
            "source_requested": args.source,
            "source_resolved": source,
            "cookies_enabled": cookies_enabled,
            "cookies_metadata_only": cookies_metadata_only,
            "cookies_parity_ok": cookies_parity_ok,
            "viewport": f"{vp_w}x{vp_h}",
            "narrow_viewport": f"{NARROW_VIEWPORT[0]}x{NARROW_VIEWPORT[1]}",
            "themes": themes,
            "routes": routes,
            "evidence_dir": str(evidence_dir),
            "real_instance_snapshot": sanitized_snapshot,
            "build": build_info,
            "links": link_check,
            "pair": pair_info,
            "auth": auth_info,
            "live_api_screen_200_total": total_live_200,
            "local_http_cookie_mismatch_detected": proxy.cookie_mismatch_detected,
            "reopen": reopen_check,
            "memory": memory_samples,
            "web_png_count": len(web_captures),
            "desktop_png_count": len(captures),
            "png_count": len(all_captures),
            "capture_errors": capture_errors,
            "all_non_blank": all_non_blank,
            "all_live_api_200": all_live_api_200,
            "all_navigation_delta_ok": all_navigation_delta_ok,
            "web_captures": web_captures,
            "captures": captures,
        }
        summary_path.write_text(json.dumps(summary, indent=2) + "\n")

        if args.json:
            print(json.dumps(summary, indent=2))
        elif ok:
            log(
                f"SUCCESS: {len(web_captures)} Web + {len(captures)} Desktop = "
                f"{len(all_captures)} real PNGs saved to {evidence_dir} "
                f"(source={source}, viewport={vp_w}x{vp_h}, live /api/ui/screen 200s={total_live_200})"
            )
            if proxy.cookie_mismatch_detected:
                log(
                    "NOTE: detected local-HTTP cookie mismatch (Hub uses 'mixtape=' on http://localhost, "
                    "while desktop/internal/nativeui/hubclient.go sends '__Host-mixtape='); "
                    "bridged by telemetry proxy and recorded in summary.json."
                )
        else:
            log(
                f"FAILED: summary.ok=false (all_non_blank={all_non_blank}, "
                f"all_live_api_200={all_live_api_200}, "
                f"all_navigation_delta_ok={all_navigation_delta_ok}, "
                f"capture_errors={capture_errors}; see {summary_path})"
            )
        return 0 if ok else 1
    finally:
        cleanup()


if __name__ == "__main__":
    sys.exit(main())
