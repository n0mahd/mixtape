// Mixtape desktop window. Every fact comes from the Rust side's commands; every string
// from mxtp or this machine is set with textContent, never parsed as HTML.
"use strict";

(function () {
  var tauri = window.__TAURI__;
  var invoke = tauri.core.invoke;
  var listen = tauri.event.listen;

  var POLL_MS = 15000;
  var status = null;
  var docked = false;
  var dockLayout = "full";
  var onboardingForced = false;
  var cookiesFocused = window.location.hash === "#browser-signins";
  var pairBusy = false;
  var parsed = null;
  var hubInfo = null;
  var hubMode = "tailscale";
  var hubWizardBusy = false;

  function $(id) { return document.getElementById(id); }
  function show(el, on) { if (el) el.hidden = !on; }
  function text(el, value) { if (el) el.textContent = value == null ? "" : String(value); }

  // ---------------------------------------------------------------- theme
  function applyTheme(choice) {
    if (choice === "light" || choice === "dark") {
      document.documentElement.setAttribute("data-theme", choice);
    } else {
      document.documentElement.removeAttribute("data-theme");
      choice = "system";
    }
    try { localStorage.setItem("mixtape-theme", choice); } catch (e) { /* none */ }
    document.querySelectorAll("[data-theme-choice]").forEach(function (b) {
      b.setAttribute("aria-pressed", b.getAttribute("data-theme-choice") === choice ? "true" : "false");
    });
  }
  function initTheme() {
    var choice = "system";
    try { choice = localStorage.getItem("mixtape-theme") || "system"; } catch (e) { /* none */ }
    applyTheme(choice);
    document.querySelectorAll("[data-theme-choice]").forEach(function (b) {
      b.addEventListener("click", function () { applyTheme(b.getAttribute("data-theme-choice")); });
    });
  }

  // ---------------------------------------------------------------- helpers
  var toastTimer = null;
  function toast(message) {
    var el = $("toast");
    text(el, message);
    show(el, true);
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { show(el, false); }, 8000);
  }
  function errorText(e) { return typeof e === "string" ? e : (e && (e.error || e.message)) || "Something went wrong."; }

  function ago(seconds) {
    if (!seconds) return "Never";
    var diff = Math.max(0, Math.round(Date.now() / 1000 - seconds));
    if (diff < 45) return "Just now";
    if (diff < 3600) return Math.round(diff / 60) + " min ago";
    if (diff < 86400) return Math.round(diff / 3600) + " h ago";
    var d = new Date(seconds * 1000);
    return d.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
  }

  function serviceLine(el, state, onWord) {
    el.className = "";
    var words = {
      "active": [onWord, "state-on"],
      "inactive": ["Off", "state-off"],
      "failed": ["Failed", "state-bad"],
      "missing": ["Not set up", "state-off"],
      "unknown": ["Unknown", ""]
    };
    var w = words[state] || words.unknown;
    text(el, w[0]);
    if (w[1]) el.className = w[1];
  }

  function busy(button, on, label) {
    if (!button) return;
    button.disabled = on;
    button.classList.toggle("busy", on);
    var l = button.querySelector(".label-text");
    if (l && label) text(l, label);
  }

  function output(wrap, pre, summaryText, result) {
    text(pre, (result && result.text) ? result.text.trim() || "(no output)" : "(no output)");
    wrap.classList.toggle("failed", !!(result && !result.ok));
    var summary = wrap.querySelector("summary");
    if (summary && summaryText) text(summary, summaryText);
    show(wrap, true);
  }

  // ---------------------------------------------------------------- status
  function setLedBadge(el, wordEl, s) {
    if (!el) return;
    el.setAttribute("data-led", s.led);
    text(wordEl, ledWord(s.led));
    el.title = s.headline;
  }

  function applyShellState(state) {
    if (!state) return;
    docked = !!state.docked;
    dockLayout = state.layout || (docked ? "wide" : "full");
    document.body.setAttribute("data-docked", docked ? "true" : "false");
    document.body.setAttribute("data-dock-layout", dockLayout);
    if (state.theme) applyTheme(state.theme);
    if (status) render(status);
  }

  function render(s) {
    status = s;
    var subText = s.paired && s.machine_name
      ? s.machine_name + (s.hub_host ? " · " + s.hub_host : "")
      : "This machine";

    setLedBadge($("led"), $("led-word"), s);
    setLedBadge($("dash-led"), $("dash-led-word"), s);
    setLedBadge($("rail-led"), $("rail-led-word"), s);
    text($("who-sub"), subText);
    text($("dash-sub"), s.paired && s.machine_name ? subText : "");

    var onboarding = !s.paired || onboardingForced;
    var showRail = !docked && !onboarding && !!s.hub_url;
    var showOnboardingTop = !docked && !showRail;
    document.body.classList.toggle("is-onboarding", onboarding);
    show($("app-rail"), showRail);
    show($("onboarding-top"), showOnboardingTop);
    show($("onboarding"), onboarding);
    show($("dashboard"), !onboarding);
    show($("no-mxtp"), !s.mxtp_found);
    var mxtpPill = $("pair-mxtp-pill");
    if (mxtpPill) {
      text(mxtpPill, s.mxtp_found ? "mxtp ready" : "Auto-install");
      mxtpPill.classList.toggle("pill-on", !!s.mxtp_found);
    }
    show($("to-dashboard"), s.paired && onboardingForced);
    updatePairButton();
    updatePairCliPreview();
    if (!onboarding) renderDashboard(s);
  }

  function applyCookiesFocus(s) {
    var dash = $("dashboard");
    var focused = !!(cookiesFocused && s && s.paired && !onboardingForced);
    dash.classList.toggle("cookies-focus", focused);
    show($("cookies-focus-footer"), focused);
    text($("dash-title"), focused ? "Browser sign-ins" : "This machine");
    text($("cookies-heading"), focused
      ? (s.machine_name ? "Browser sign-ins on " + s.machine_name : "Browser sign-ins on this machine")
      : "Browser sign-ins");
    text($("cookies-intro"), focused
      ? "Control whether this computer shares its browser sign-ins or launches a dedicated synced browser. Sites and roles are managed in your Hub."
      : "Share this browser's sign-ins with your Hub, or open a dedicated synced browser with your kept sites.");
  }

  function setCookiesFocus(on) {
    cookiesFocused = !!on;
    if (cookiesFocused && status && status.paired) onboardingForced = false;
    if (status) render(status);
    window.scrollTo(0, 0);
  }

  function ledWord(led) {
    return {
      "synced": "Synced", "syncing": "Syncing", "waiting": "Waiting",
      "attention": "Attention", "not-paired": "Not paired"
    }[led] || led;
  }

  function renderDashboard(s) {
    text($("dash-update"), s.applied_update != null ? "Update " + s.applied_update : "No update yet");
    text($("dash-hub"), s.hub_host || "—");
    $("dash-hub").title = s.hub_url || "";
    text($("dash-last-ok"), ago(s.last_ok_at));
    text($("dash-last-change"), ago(s.last_change_at));
    serviceLine($("dash-timer"), s.services.timer, "Every minute");
    serviceLine($("dash-wake"), s.services.wake, "On");
    text($("dash-version"), s.mxtp_version ? s.mxtp_version.replace(/^mxtp\s+/, "") : (s.mxtp_found ? "—" : "Not installed"));

    var syncing = s.led === "syncing";
    busy($("sync-go"), syncing || !s.mxtp_found, syncing ? "Syncing…" : "Sync now");
    $("act-cli").disabled = !s.mxtp_found;

    var c = s.cookies || { source: false, sink: false, cdp_port: 9223 };
    var cookiesPill = $("cookies-pill");
    text(cookiesPill, c.source ? "Sharing" : "Off");
    cookiesPill.classList.toggle("pill-on", !!c.source);
    $("cookie-source-toggle").setAttribute("aria-checked", c.source ? "true" : "false");
    text($("cookie-source-state"), c.source ? "Sharing" : "Off");
    $("cookie-source-toggle").disabled = !s.mxtp_found || cookieBusy;
    $("cookies-launch").disabled = !s.mxtp_found || cookieBusy;
    $("cookies-sync").disabled = !s.mxtp_found || cookieBusy;
    $("cookies-hub").disabled = !s.hub_url;
    $("cookies-done").disabled = !s.hub_url;

    renderT3Overlay(s);
    renderLinuxPasskeyHelper(s);
    applyCookiesFocus(s);

    var list = $("problems");
    list.textContent = "";
    s.problems.forEach(function (p) {
      var li = document.createElement("li");
      li.className = p.fault ? "fault" : "note";
      var icon = document.createElement("span");
      icon.className = "icon";
      icon.setAttribute("aria-hidden", "true");
      text(icon, p.fault ? "!" : "i");
      var body = document.createElement("span");
      text(body, p.text);
      li.appendChild(icon);
      li.appendChild(body);
      list.appendChild(li);
    });
    text($("attention-count"), s.problems.length);
    show($("attention"), s.problems.length > 0);

    var agents = $("agents");
    agents.textContent = "";
    s.agents.forEach(function (a) {
      var li = document.createElement("li");
      if (a.host) li.className = "host";
      text(li, a.name);
      var where = document.createElement("span");
      where.className = "where";
      text(where, "~/" + a.marker);
      li.appendChild(where);
      agents.appendChild(li);
    });
    text($("agents-count"), s.agents.length);
    show($("agents-empty"), s.agents.length === 0);
  }

  var refreshing = false;
  function refresh() {
    if (refreshing) return Promise.resolve();
    refreshing = true;
    return invoke("get_status").then(render, function (e) { toast(errorText(e)); })
      .then(function () { refreshing = false; }, function () { refreshing = false; });
  }

  // ---------------------------------------------------------------- onboarding: Connect & Pair
  function choosePath(path) {
    show($("choices"), !path);
    show($("path-pair"), path === "pair");
    show($("path-hub"), path === "hub");
    if (path === "pair") {
      if ($("pair-hub").value.trim() && $("pair-code").value.trim()) {
        $("pair-go").focus();
      } else {
        $("pair-command").focus();
      }
    }
    if (path === "hub") checkHub();
  }

  function applyPrefillPair(input) {
    if (!input || !input.hub || !input.code) return;
    onboardingForced = true;
    if (status) render(status);
    choosePath("pair");
    $("pair-hub").value = input.hub;
    $("pair-code").value = input.code;
    parsed = { hub: input.hub, code: input.code };
    setParse(true, [chip("Hub", input.hub), chip("Code", input.code)]);
    updatePairButton();
    updatePairCliPreview();
  }

  function setParse(ok, nodes) {
    var el = $("pair-parse");
    el.textContent = "";
    el.classList.toggle("bad", !ok);
    nodes.forEach(function (n) { el.appendChild(n); });
  }
  function chip(label, value) {
    var c = document.createElement("span");
    c.className = "chip";
    var b = document.createElement("b");
    text(b, label);
    c.appendChild(b);
    c.appendChild(document.createTextNode(value));
    return c;
  }

  var parseSeq = 0;
  function parseCommand() {
    var line = $("pair-command").value;
    var seq = ++parseSeq;
    if (!line.trim()) {
      parsed = null;
      setParse(true, []);
      updatePairButton();
      updatePairCliPreview();
      return;
    }
    invoke("parse_pair_input", { text: line }).then(function (p) {
      if (seq !== parseSeq) return;
      parsed = p;
      // Auto-split pasted deep link or command straight into the Hub URL + Pairing code inputs.
      $("pair-hub").value = p.hub;
      $("pair-code").value = p.code;
      setParse(true, [chip("Hub", p.hub), chip("Code", p.code)]);
      updatePairButton();
      updatePairCliPreview();
    }, function (e) {
      if (seq !== parseSeq) return;
      parsed = null;
      setParse(false, [document.createTextNode(errorText(e))]);
      updatePairButton();
    });
  }

  function pairFields() {
    var hub = $("pair-hub").value.trim();
    var code = $("pair-code").value.trim();
    if (hub && code) return { hub: hub, code: code };
    if (parsed && $("pair-command").value.trim()) return { hub: parsed.hub, code: parsed.code };
    return null;
  }

  function updatePairCliPreview() {
    var f = pairFields();
    var hub = (f && f.hub) ? f.hub.replace(/\/+$/, "") : "https://hub.example.ts.net:7443";
    var code = (f && f.code) ? f.code : "<CODE>";
    text($("pair-cli-command"), "curl -fsSL " + hub + "/install | sh -s -- " + code);
  }

  function updatePairButton() {
    var ready = !!pairFields() && !pairBusy;
    var btn = $("pair-go");
    if (!pairBusy) {
      btn.classList.remove("busy");
      var l = btn.querySelector(".label-text");
      if (l) text(l, "Connect & Set Up");
    }
    btn.disabled = !ready;
  }

  function stepState(containerId, step, state) {
    var li = document.querySelector("#" + containerId + ' [data-step="' + step + '"]');
    if (!li) return;
    if (state) li.setAttribute("data-state", state); else li.removeAttribute("data-state");
  }

  function pair() {
    var f = pairFields();
    if (!f || pairBusy) return;
    pairBusy = true;
    busy($("pair-go"), true, (status && !status.mxtp_found) ? "Installing & pairing…" : "Connecting…");
    show($("pair-progress"), true);
    show($("pair-output-wrap"), false);
    ["install", "pair", "run", "background"].forEach(function (st) {
      stepState("pair-progress", st, null);
    });
    stepState("pair-progress", (status && status.mxtp_found) ? "pair" : "install", "running");

    invoke("pair_machine", { hub: f.hub, code: f.code, machine: $("pair-machine").value })
      .then(function (r) {
        if (r.installed) {
          stepState("pair-progress", "install", r.installed.ok ? "done" : "failed");
        } else {
          stepState("pair-progress", "install", "done");
        }
        stepState("pair-progress", "pair", r.pair.ok ? "done" : "failed");

        var parts = [];
        if (r.installed && r.installed.text) parts.push(r.installed.text.trim());
        if (r.pair && r.pair.text) parts.push(r.pair.text.trim());
        if (r.first_run && r.first_run.text) parts.push(r.first_run.text.trim());
        if (r.background_sync && r.background_sync.text) parts.push(r.background_sync.text.trim());

        if (!r.pair.ok) {
          output($("pair-output-wrap"), $("pair-output"), "Why setup stopped", { ok: false, text: parts.join("\n\n") });
          $("pair-output-wrap").open = true;
          return;
        }
        stepState("pair-progress", "run", r.first_run && r.first_run.ok ? "done" : "failed");
        stepState("pair-progress", "background", r.background_sync && r.background_sync.ok ? "done" : "failed");
        output($("pair-output-wrap"), $("pair-output"), "Setup details", {
          ok: !!(r.first_run && r.first_run.ok),
          text: parts.join("\n\n")
        });
        onboardingForced = false;
        return refresh();
      }, function (e) {
        stepState("pair-progress", "pair", "failed");
        toast(errorText(e));
      })
      .then(function () {
        pairBusy = false;
        updatePairButton();
      });
  }

  // ---------------------------------------------------------------- onboarding: Guided Linux Hub Wizard
  function checkItem(ok, what, why) {
    var li = document.createElement("li");
    li.setAttribute("data-ok", ok ? "yes" : "no");
    var w = document.createElement("span");
    w.className = "what";
    text(w, what);
    li.appendChild(w);
    if (why) {
      var y = document.createElement("span");
      y.className = "why";
      text(y, why);
      li.appendChild(y);
    }
    return li;
  }

  function selectHubMode(mode) {
    hubMode = mode;
    document.querySelectorAll("[data-hub-mode]").forEach(function (card) {
      var active = card.getAttribute("data-hub-mode") === mode;
      card.setAttribute("aria-checked", active ? "true" : "false");
    });
    show($("hub-tailscale-fields"), mode === "tailscale");
    show($("hub-cloudflare-fields"), mode === "cloudflare");
    updateHubWizardControls();
  }

  function hubCliEquivalent() {
    var forceFlag = $("hub-force").checked ? " --force" : "";
    if (hubMode === "local") {
      return "mxtp hub init --local" + forceFlag + " && mxtp hub";
    }
    if (hubMode === "cloudflare") {
      var cfUrl = $("hub-cf-url").value.trim() || "https://hub.example.com";
      var tok = $("hub-cf-token").value.trim()
        ? " --tunnel-cloudflare-token-file ~/.config/mixtape/cloudflare-tunnel.token"
        : "";
      return "mxtp hub init --public-url " + cfUrl + tok + forceFlag + " && mxtp hub";
    }
    var tsUrl = $("hub-ts-url").value.trim()
      || (hubInfo && hubInfo.suggested_url)
      || "https://<this-machine>.tailnet.ts.net:7443";
    if (hubInfo && !hubInfo.hub_installed) {
      return hubInfo.install_command;
    }
    return "mxtp hub init --public-url " + tsUrl + forceFlag + " && mxtp hub";
  }

  function updateHubWizardControls() {
    if (!hubInfo || !hubInfo.os_supported) return;
    text($("hub-install-command"), hubCliEquivalent());

    var btn = $("hub-wizard-go");
    var needsOverwrite = !!hubInfo.hub_configured && !$("hub-force").checked;
    var missingUrl = (hubMode === "cloudflare" && !$("hub-cf-url").value.trim())
      || (hubMode === "tailscale" && !$("hub-ts-url").value.trim());

    if (!hubWizardBusy) {
      btn.classList.remove("busy");
      var l = btn.querySelector(".label-text");
      if (l) {
        text(l, hubInfo.hub_installed ? "Set up & Open Hub" : "Download mxtp & Set up Hub");
      }
      btn.disabled = needsOverwrite || missingUrl;
    }
  }

  function checkHub() {
    var list = $("hub-checks");
    list.textContent = "";
    list.appendChild(checkItem(false, "Checking this machine…"));
    return invoke("hub_setup_checks").then(function (h) {
      hubInfo = h;
      list.textContent = "";
      if (!h.os_supported) {
        list.appendChild(checkItem(false, "The Mixtape Hub runs on Linux", "Set up your Hub on a Linux computer or server, then use Connect to my Hub here."));
        show($("hub-wizard"), false);
        return;
      }

      list.appendChild(checkItem(
        h.tailscale_installed && h.tailscale_running,
        h.tailscale_running ? "Tailscale is connected" : (h.tailscale_installed ? "Tailscale is installed (not signed in)" : "Tailscale not detected (optional)"),
        h.tailscale_name ? "This machine is " + h.tailscale_name : "You can still use Cloudflare Tunnel or local mode without Tailscale."
      ));
      list.appendChild(checkItem(
        h.hub_installed,
        h.hub_installed ? "mxtp is installed" : "mxtp not installed yet",
        h.hub_installed ? "Ready to initialize and start your Hub." : "Desktop will download and verify the Linux release binary automatically."
      ));
      if (h.hub_configured) {
        list.appendChild(checkItem(
          h.hub_service === "active",
          h.hub_service === "active" ? "Hub service is running" : "Hub is configured",
          h.hub_url || "~/.config/mixtape/hub.toml exists"
        ));
      }

      show($("hub-wizard"), true);
      show($("hub-ts-badge"), !!h.tailscale_running);
      text($("hub-ts-desc"), h.tailscale_name
        ? "Private HTTPS at https://" + h.tailscale_name + ":7443."
        : "Private HTTPS across your tailnet (connect Tailscale first).");
      if (h.suggested_url && !$("hub-ts-url").value.trim()) {
        $("hub-ts-url").value = h.suggested_url;
      }
      show($("hub-download-note"), !h.hub_installed);
      show($("hub-existing-note"), !!h.hub_configured);
      text($("hub-existing-url"), h.hub_url
        ? "Current Hub address: " + h.hub_url + ". You can open passkey setup directly or replace the config."
        : "~/.config/mixtape/hub.toml already exists. Check below to replace it.");
      show($("hub-open-first-run"), h.hub_installed && !!h.hub_url);

      // Default to Tailscale when detected and running, otherwise Local so 1-click works right away.
      if (!h.tailscale_running && hubMode === "tailscale" && !$("hub-ts-url").value.trim()) {
        selectHubMode("local");
      } else {
        selectHubMode(hubMode);
      }
    }, function (e) {
      list.textContent = "";
      toast(errorText(e));
    });
  }

  function runHubWizard() {
    if (hubWizardBusy || !hubInfo || !hubInfo.os_supported) return;
    var publicUrl = hubMode === "tailscale"
      ? $("hub-ts-url").value.trim()
      : (hubMode === "cloudflare" ? $("hub-cf-url").value.trim() : "");
    var cfToken = hubMode === "cloudflare" ? $("hub-cf-token").value : "";

    hubWizardBusy = true;
    busy($("hub-wizard-go"), true, hubInfo.hub_installed ? "Setting up Hub…" : "Downloading & setting up…");
    show($("hub-progress"), true);
    show($("hub-notes"), false);
    show($("hub-output-wrap"), false);
    ["install", "init", "start", "open"].forEach(function (st) {
      stepState("hub-progress", st, null);
    });
    stepState("hub-progress", hubInfo.hub_installed ? "init" : "install", "running");

    invoke("setup_local_hub", {
      request: {
        mode: hubMode,
        public_url: publicUrl,
        cloudflare_token: cfToken,
        force: $("hub-force").checked
      }
    }).then(function (r) {
      // Clear sensitive token field immediately after sending to Rust.
      $("hub-cf-token").value = "";
      var notesList = $("hub-notes");
      notesList.textContent = "";
      if (r.notes && r.notes.length) {
        r.notes.forEach(function (note) {
          var li = document.createElement("li");
          text(li, note);
          notesList.appendChild(li);
        });
        show(notesList, true);
      }
      if (r.output) {
        output($("hub-output-wrap"), $("hub-output"), r.ok ? "Hub setup output" : "Why Hub setup stopped", {
          ok: r.ok,
          text: r.output
        });
        if (!r.ok) $("hub-output-wrap").open = true;
      }
      return checkHub();
    }, function (e) {
      $("hub-cf-token").value = "";
      toast(errorText(e));
    }).then(function () {
      hubWizardBusy = false;
      updateHubWizardControls();
    });
  }

  function copy(value, button) {
    var done = function () {
      var old = button.textContent;
      text(button, "Copied");
      setTimeout(function () { text(button, old); }, 1500);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(value).then(done, function () { toast("Couldn't copy. Select the text and copy it."); });
    } else {
      toast("Couldn't copy. Select the text and copy it.");
    }
  }

  // ---------------------------------------------------------------- dashboard actions
  function syncNow() {
    busy($("sync-go"), true, "Syncing…");
    invoke("sync_now").then(function (r) {
      output($("sync-output-wrap"), $("sync-output"), r.ok ? "Last sync" : "Last sync failed", r);
      if (!r.ok) $("sync-output-wrap").open = true;
    }, function (e) { toast(errorText(e)); }).then(refresh);
  }

  var t3OverlayBusy = false;
  var t3OverlayJustEnabled = false;

  function isT3OverlayOn(o) {
    return !!(o && o.enabled && (o.service === "active" || o.listening || o.desktop_configured));
  }

  function renderT3Overlay(s) {
    var o = s && s.t3_overlay;
    var detected = !!(o && (o.t3_detected || o.t3_installed));
    var card = $("t3-overlay-card");
    var promoSlot = $("t3-promo-slot");
    var calmSlot = $("t3-integrations-slot");

    show(card, detected);
    if (!detected) {
      show(promoSlot, false);
      show(calmSlot, false);
      return;
    }

    var on = isT3OverlayOn(o);
    if (!on) t3OverlayJustEnabled = false;

    var promote = !on;
    var targetSlot = promote ? promoSlot : calmSlot;
    if (card.parentNode !== targetSlot) targetSlot.appendChild(card);
    show(promoSlot, promote);
    show(calmSlot, !promote);
    card.classList.toggle("t3-promo", promote);

    text($("t3-overlay-title"), promote ? "Add Mixtape to T3 Code" : "T3 Code overlay");
    var desc = $("t3-overlay-desc");
    text(desc, promote
      ? "T3 Code is installed — add Mixtape's sidebar directly inside T3 Code in one click."
      : "Mixtape's sidebar is active inside T3 Code on this machine.");
    desc.classList.toggle("t3-promo-copy", promote);
    desc.classList.toggle("muted", !promote);

    var pill = $("t3-overlay-pill");
    text(pill, on ? "On" : "1-click setup");
    pill.classList.toggle("pill-on", on);

    var showFacts = on && !!o.fingerprint;
    show($("t3-overlay-facts"), showFacts);
    if (showFacts) {
      serviceLine($("t3-overlay-service"), (o.service === "active" || o.listening) ? "active" : "inactive", "Running");
      text($("t3-overlay-fingerprint"), o.fingerprint);
    }

    show($("t3-overlay-hint"), on && t3OverlayJustEnabled);

    var btn = $("t3-overlay-toggle");
    btn.classList.toggle("primary", !on);
    if (!t3OverlayBusy) {
      busy(btn, false, on ? "Turn off" : "Add Mixtape to T3 Code");
      btn.disabled = !s.mxtp_found;
    }
  }

  function toggleT3Overlay() {
    if (t3OverlayBusy || !status || !status.t3_overlay) return;
    var targetOn = !isT3OverlayOn(status.t3_overlay);
    t3OverlayBusy = true;
    busy($("t3-overlay-toggle"), true, targetOn ? "Adding to T3 Code…" : "Turning off…");
    invoke("set_t3_overlay", { enabled: targetOn }).then(function (r) {
      if (r.ok) {
        t3OverlayJustEnabled = targetOn;
        show($("t3-overlay-output-wrap"), false);
      } else {
        output($("t3-overlay-output-wrap"), $("t3-overlay-output"), targetOn ? "Couldn't add to T3 Code" : "Couldn't turn off", r);
        $("t3-overlay-output-wrap").open = true;
      }
    }, function (e) { toast(errorText(e)); }).then(function () {
      t3OverlayBusy = false;
      return refresh();
    });
  }

  var linuxHelperBusy = false;

  function renderLinuxPasskeyHelper(s) {
    var h = s && s.linux_passkey_helper;
    var visible = !!(h && (h.installed || h.can_install));
    show($("linux-helper-card"), visible);
    if (!visible) return;

    var pill = $("linux-helper-pill");
    text(pill, h.installed ? "Ready" : "Off");
    pill.classList.toggle("pill-on", !!h.installed);

    text($("linux-helper-desc"), h.installed
      ? "Fingerprint unlock is ready for Mixtape Desktop passkeys."
      : "Use Fingerprint / Touch ID or your Linux desktop prompt for Mixtape Desktop passkeys instead of a PIN.");
    show($("linux-helper-actions"), !h.installed && !!h.can_install);
    if (h.installed) show($("linux-helper-error"), false);

    if (!linuxHelperBusy) {
      busy($("linux-helper-enable"), false, "Enable Fingerprint / Touch ID");
    }
  }

  function enableLinuxPasskeyHelper() {
    if (linuxHelperBusy) return;
    linuxHelperBusy = true;
    show($("linux-helper-error"), false);
    busy($("linux-helper-enable"), true, "Enabling…");
    invoke("install_linux_passkey_helper").then(function () {
      show($("linux-helper-error"), false);
    }, function (e) {
      text($("linux-helper-error"), errorText(e));
      show($("linux-helper-error"), true);
    }).then(function () {
      linuxHelperBusy = false;
      busy($("linux-helper-enable"), false, "Enable Fingerprint / Touch ID");
      return refresh();
    });
  }

  var cookieBusy = false;
  function setCookiesFeedback(message, isProblem) {
    var el = $("cookies-feedback");
    if (!el) return;
    if (!message) {
      show(el, false);
      return;
    }
    text(el, message);
    el.classList.toggle("problem", !!isProblem);
    show(el, true);
  }

  function toggleCookieSource() {
    if (cookieBusy || !status) return;
    var targetOn = !(status.cookies && status.cookies.source);
    cookieBusy = true;
    $("cookie-source-toggle").disabled = true;
    $("cookies-launch").disabled = true;
    $("cookies-sync").disabled = true;
    text($("cookie-source-state"), targetOn ? "Enabling…" : "Turning off…");
    setCookiesFeedback(null, false);
    invoke("set_cookie_consent", { role: "source", enabled: targetOn }).then(function (r) {
      if (r.ok) {
        setCookiesFeedback(
          targetOn
            ? "Sharing enabled. Choose which sites to keep under Manage sites in your Hub."
            : "Sharing turned off on this computer.",
          false
        );
        output($("cookies-output-wrap"), $("cookies-output"), "Details", r);
        $("cookies-output-wrap").open = !!(r.text && r.text.indexOf("Note:") !== -1);
      } else {
        setCookiesFeedback((r.text && r.text.trim()) || "Couldn't update browser sign-in sharing.", true);
        output($("cookies-output-wrap"), $("cookies-output"), "Details", r);
      }
    }, function (e) {
      setCookiesFeedback(errorText(e), true);
    }).then(function () {
      cookieBusy = false;
      return refresh();
    });
  }

  function launchCookieBrowser() {
    if (cookieBusy) return;
    cookieBusy = true;
    busy($("cookies-launch"), true, "Opening…");
    $("cookie-source-toggle").disabled = true;
    $("cookies-sync").disabled = true;
    setCookiesFeedback(null, false);
    invoke("launch_cookie_browser").then(function (r) {
      if (r.ok) {
        setCookiesFeedback("Synced browser is open and ready with your kept sign-ins.", false);
        output($("cookies-output-wrap"), $("cookies-output"), "Details", r);
        $("cookies-output-wrap").open = false;
      } else {
        setCookiesFeedback((r.text && r.text.trim()) || "Couldn't open the synced browser.", true);
        output($("cookies-output-wrap"), $("cookies-output"), "Details", r);
      }
    }, function (e) {
      setCookiesFeedback(errorText(e), true);
    }).then(function () {
      cookieBusy = false;
      $("cookies-launch").classList.remove("busy");
      var l = $("cookies-launch").querySelector(".label-text");
      if (l) text(l, "Open synced browser");
      return refresh();
    });
  }

  function syncCookiesNow() {
    if (cookieBusy) return;
    cookieBusy = true;
    busy($("cookies-sync"), true, "Syncing…");
    $("cookie-source-toggle").disabled = true;
    $("cookies-launch").disabled = true;
    setCookiesFeedback(null, false);
    invoke("sync_cookies_now").then(function (r) {
      if (r.ok) {
        setCookiesFeedback("Browser sign-ins synced.", false);
      } else {
        setCookiesFeedback((r.text && r.text.trim()) || "Browser sign-in sync failed.", true);
      }
      output($("cookies-output-wrap"), $("cookies-output"), r.ok ? "Sync details" : "Why sync failed", r);
      $("cookies-output-wrap").open = !r.ok;
    }, function (e) {
      setCookiesFeedback(errorText(e), true);
    }).then(function () {
      cookieBusy = false;
      $("cookies-sync").classList.remove("busy");
      var l = $("cookies-sync").querySelector(".label-text");
      if (l) text(l, "Sync sign-ins");
      return refresh();
    });
  }

  function cliStatus() {
    var b = $("act-cli");
    b.disabled = true;
    text($("cli-output"), "Asking the hub…");
    show($("cli-output-wrap"), true);
    $("cli-output-wrap").open = true;
    invoke("cli_status").then(function (r) {
      output($("cli-output-wrap"), $("cli-output"), "mxtp status", r);
    }, function (e) { toast(errorText(e)); }).then(function () { b.disabled = false; });
  }

  // ---------------------------------------------------------------- wiring
  function init() {
    initTheme();
    document.querySelectorAll("[data-path]").forEach(function (b) {
      b.addEventListener("click", function () { choosePath(b.getAttribute("data-path")); });
    });
    document.querySelectorAll("[data-back]").forEach(function (b) {
      b.addEventListener("click", function () { choosePath(null); });
    });
    $("pair-command").addEventListener("input", parseCommand);
    $("pair-hub").addEventListener("input", function () { updatePairButton(); updatePairCliPreview(); });
    $("pair-code").addEventListener("input", function () { updatePairButton(); updatePairCliPreview(); });
    $("pair-go").addEventListener("click", pair);
    $("copy-pair-command").addEventListener("click", function () {
      copy($("pair-cli-command").textContent, $("copy-pair-command"));
    });

    document.querySelectorAll("[data-hub-mode]").forEach(function (card) {
      card.addEventListener("click", function () {
        selectHubMode(card.getAttribute("data-hub-mode"));
      });
    });
    $("hub-ts-url").addEventListener("input", updateHubWizardControls);
    $("hub-cf-url").addEventListener("input", updateHubWizardControls);
    $("hub-cf-token").addEventListener("input", updateHubWizardControls);
    $("hub-force").addEventListener("change", updateHubWizardControls);
    $("hub-wizard-go").addEventListener("click", runHubWizard);
    $("hub-recheck").addEventListener("click", checkHub);
    $("copy-hub-command").addEventListener("click", function () {
      copy($("hub-install-command").textContent, $("copy-hub-command"));
    });
    $("hub-open-first-run").addEventListener("click", function () {
      invoke("open_hub_first_run").catch(function (e) { toast(errorText(e)); });
    });

    function openHubPath(path) {
      var call = path
        ? invoke("open_hub_path", { path: path })
        : invoke("open_hub");
      call.then(function () {
        if (cookiesFocused) setCookiesFocus(false);
      }, function (e) { toast(errorText(e)); });
    }

    // Persistent navigation rail: every Hub item navigates directly inside the single OS window.
    document.querySelectorAll("[data-hub-path]").forEach(function (b) {
      b.addEventListener("click", function () {
        openHubPath(b.getAttribute("data-hub-path"));
      });
    });
    $("nav-this-machine").addEventListener("click", function () {
      if (cookiesFocused) setCookiesFocus(false);
      else window.scrollTo(0, 0);
    });
    $("rail-led").addEventListener("click", function () {
      if (cookiesFocused) setCookiesFocus(false);
      var syncCard = $("sync-card");
      if (syncCard && syncCard.scrollIntoView) syncCard.scrollIntoView({ behavior: "smooth", block: "start" });
    });

    $("sync-go").addEventListener("click", syncNow);
    $("cookies-done").addEventListener("click", function () { openHubPath(null); });
    $("show-all-details").addEventListener("click", function () { setCookiesFocus(false); });
    $("act-cli").addEventListener("click", cliStatus);
    $("cookie-source-toggle").addEventListener("click", toggleCookieSource);
    $("cookies-launch").addEventListener("click", launchCookieBrowser);
    $("cookies-sync").addEventListener("click", syncCookiesNow);
    $("cookies-hub").addEventListener("click", function () { openHubPath("/cookies"); });
    $("copy-cookies-cli").addEventListener("click", function () {
      copy("mxtp cookies enable --source && mxtp cookies launch", $("copy-cookies-cli"));
    });
    $("t3-overlay-toggle").addEventListener("click", toggleT3Overlay);
    $("linux-helper-enable").addEventListener("click", enableLinuxPasskeyHelper);
    $("to-dashboard").addEventListener("click", function () {
      onboardingForced = false;
      choosePath(null);
      render(status);
    });
    $("reconfigure").addEventListener("click", function () {
      onboardingForced = true;
      choosePath("pair");
      render(status);
    });

    listen("status-changed", refresh);
    listen("dock-state", function (event) {
      applyShellState(event.payload);
    });
    listen("hub-theme", function (event) {
      if (typeof event.payload === "string") applyTheme(event.payload);
    });
    listen("pair-step", function (event) {
      var p = event.payload;
      if (p && p.step) stepState("pair-progress", p.step, p.state);
    });
    listen("hub-setup-step", function (event) {
      var p = event.payload;
      if (p && p.step) stepState("hub-progress", p.step, p.state);
    });
    listen("prefill-pair", function (event) {
      applyPrefillPair(event.payload);
    });
    listen("show-dashboard", function () {
      setCookiesFocus(false);
      refresh();
    });
    listen("focus-cookies", function () {
      setCookiesFocus(true);
      refresh();
      var card = $("browser-signins-card");
      if (!card) return;
      card.classList.remove("focus-pulse");
      void card.offsetWidth;
      card.classList.add("focus-pulse");
    });
    listen("sync-finished", function (event) {
      var r = event.payload;
      output($("sync-output-wrap"), $("sync-output"), r.ok ? "Last sync" : "Last sync failed", r);
    });

    setInterval(function () { if (document.visibilityState === "visible") refresh(); }, POLL_MS);
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "visible") refresh();
    });
    window.addEventListener("focus", refresh);

    invoke("get_shell_state").then(applyShellState, function () { /* ignore */ });
    refresh().then(function () {
      return invoke("take_pending_pair").then(function (pending) {
        if (pending) applyPrefillPair(pending);
      }, function () { /* ignore */ });
    });
  }

  init();
})();
