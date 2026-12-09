// Mixtape desktop window. Every fact comes from the Rust side's commands; every string
// from mxtp or this machine is set with textContent, never parsed as HTML.
"use strict";

(function () {
  var tauri = window.__TAURI__;
  var invoke = tauri.core.invoke;
  var listen = tauri.event.listen;

  var POLL_MS = 15000;
  var status = null;
  var onboardingForced = false;
  var cookiesFocused = window.location.hash === "#browser-signins";
  var pairBusy = false;
  var parsed = null;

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
    var showRail = !onboarding && !!s.hub_url;
    document.body.classList.toggle("is-onboarding", !showRail);
    show($("app-rail"), showRail);
    show($("onboarding-top"), !showRail);
    show($("onboarding"), onboarding);
    show($("dashboard"), !onboarding);
    show($("no-mxtp"), !s.mxtp_found);
    show($("to-dashboard"), s.paired && onboardingForced);
    updatePairButton();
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
      ? "These switches control this computer only. Turn on what you want this machine to send or receive — sites and roles are managed in your Hub."
      : "Control whether this computer can send or receive kept browser sign-ins. Sites and roles are managed in your Hub.");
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
    var pill = c.source && c.sink ? "Source + Sink" : (c.source ? "Source" : (c.sink ? "Sink" : "Off"));
    text($("cookies-pill"), pill);
    $("cookie-source-toggle").setAttribute("aria-checked", c.source ? "true" : "false");
    text($("cookie-source-state"), c.source ? "On" : "Off");
    $("cookie-source-toggle").disabled = !s.mxtp_found || cookieBusy;
    $("cookie-sink-toggle").setAttribute("aria-checked", c.sink ? "true" : "false");
    text($("cookie-sink-state"), c.sink ? "On" : "Off");
    $("cookie-sink-toggle").disabled = !s.mxtp_found || cookieBusy;
    text($("cookie-sink-desc"), "Injects kept sites into local Chromium (port " + (c.cdp_port || 9223) + ").");
    $("cookies-launch").disabled = !s.mxtp_found || cookieBusy || !c.sink;
    $("cookies-sync").disabled = !s.mxtp_found || cookieBusy || (!c.source && !c.sink);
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

  // ---------------------------------------------------------------- onboarding
  function choosePath(path) {
    show($("choices"), !path);
    show($("path-pair"), path === "pair");
    show($("path-hub"), path === "hub");
    if (path === "pair") $("pair-command").focus();
    if (path === "hub") checkHub();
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
      return;
    }
    invoke("parse_pair_input", { text: line }).then(function (p) {
      if (seq !== parseSeq) return;
      parsed = p;
      setParse(true, [chip("Hub", p.hub), chip("Code", p.code)]);
      updatePairButton();
    }, function (e) {
      if (seq !== parseSeq) return;
      parsed = null;
      setParse(false, [document.createTextNode(errorText(e))]);
      updatePairButton();
    });
  }

  function pairFields() {
    if (parsed && $("pair-command").value.trim()) return { hub: parsed.hub, code: parsed.code };
    var hub = $("pair-hub").value.trim();
    var code = $("pair-code").value.trim();
    return hub && code ? { hub: hub, code: code } : null;
  }

  function updatePairButton() {
    var ready = !!pairFields() && !pairBusy && !!(status && status.mxtp_found);
    $("pair-go").disabled = !ready;
  }

  function stepState(step, state) {
    var li = document.querySelector('#pair-progress [data-step="' + step + '"]');
    if (state) li.setAttribute("data-state", state); else li.removeAttribute("data-state");
  }

  function pair() {
    var f = pairFields();
    if (!f) return;
    pairBusy = true;
    updatePairButton();
    show($("pair-progress"), true);
    show($("pair-output-wrap"), false);
    stepState("pair", "running");
    stepState("run", null);
    invoke("pair_machine", { hub: f.hub, code: f.code, machine: $("pair-machine").value })
      .then(function (r) {
        stepState("pair", r.pair.ok ? "done" : "failed");
        if (!r.pair.ok) {
          output($("pair-output-wrap"), $("pair-output"), "Why pairing failed", r.pair);
          $("pair-output-wrap").open = true;
          return;
        }
        stepState("run", r.first_run && r.first_run.ok ? "done" : "failed");
        var log = r.pair.text.trim() + "\n\n" + (r.first_run ? r.first_run.text.trim() : "");
        output($("pair-output-wrap"), $("pair-output"), "Output", { ok: r.first_run && r.first_run.ok, text: log });
        onboardingForced = false;
        return refresh();
      }, function (e) {
        stepState("pair", "failed");
        toast(errorText(e));
      })
      .then(function () { pairBusy = false; updatePairButton(); });
  }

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

  function checkHub() {
    var list = $("hub-checks");
    list.textContent = "";
    list.appendChild(checkItem(false, "Checking this machine…"));
    return invoke("hub_setup_checks").then(function (h) {
      list.textContent = "";
      if (!h.os_supported) {
        list.appendChild(checkItem(false, "The hub runs on Linux", "Set it up on a Linux machine that is usually on, then pair this one."));
      }
      list.appendChild(checkItem(h.tailscale_installed && h.tailscale_running,
        h.tailscale_running ? "Tailscale is running" : (h.tailscale_installed ? "Tailscale isn't connected" : "Tailscale isn't installed"),
        h.tailscale_name ? "This machine is " + h.tailscale_name : "Install Tailscale and turn on HTTPS certificates in its admin console."));
      list.appendChild(checkItem(h.hub_installed, h.hub_installed ? "mixtape-hub is installed" : "mixtape-hub isn't installed yet"));
      if (h.hub_installed) {
        list.appendChild(checkItem(h.hub_service === "active",
          h.hub_service === "active" ? "The hub is running" : "The hub isn't running",
          h.hub_url || "No public_url in ~/.config/mixtape/hub.toml"));
      }
      text($("hub-install-command"), h.install_command);
      show($("hub-install"), h.os_supported && !h.hub_installed);
      show($("hub-firstrun"), h.hub_installed && !!h.hub_url);
    }, function (e) {
      list.textContent = "";
      toast(errorText(e));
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

    // Promote right near the top of "This machine" when T3 Code is installed and overlay
    // is not yet enabled; keep calm/compact in the integrations section once enabled.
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
  function toggleCookieRole(role) {
    if (cookieBusy || !status) return;
    var current = !!(status.cookies && status.cookies[role]);
    cookieBusy = true;
    $("cookie-source-toggle").disabled = true;
    $("cookie-sink-toggle").disabled = true;
    $("cookies-launch").disabled = true;
    $("cookies-sync").disabled = true;
    text($(role === "source" ? "cookie-source-state" : "cookie-sink-state"), "…");
    invoke("set_cookie_consent", { role: role, enabled: !current }).then(function (r) {
      output($("cookies-output-wrap"), $("cookies-output"), r.ok ? "Updated on this machine" : "Couldn't update", r);
      if (!r.ok || (r.text && r.text.indexOf("Note:") !== -1)) $("cookies-output-wrap").open = true;
    }, function (e) { toast(errorText(e)); }).then(function () {
      cookieBusy = false;
      return refresh();
    });
  }

  function launchCookieBrowser() {
    if (cookieBusy) return;
    cookieBusy = true;
    busy($("cookies-launch"), true, "Opening…");
    $("cookie-source-toggle").disabled = true;
    $("cookie-sink-toggle").disabled = true;
    $("cookies-sync").disabled = true;
    invoke("launch_cookie_browser").then(function (r) {
      output($("cookies-output-wrap"), $("cookies-output"), r.ok ? "Synced browser" : "Couldn't open browser", r);
      $("cookies-output-wrap").open = true;
    }, function (e) { toast(errorText(e)); }).then(function () {
      cookieBusy = false;
      $("cookies-launch").classList.remove("busy");
      var l = $("cookies-launch").querySelector(".label-text");
      if (l) text(l, "Open browser");
      return refresh();
    });
  }

  function syncCookiesNow() {
    if (cookieBusy) return;
    cookieBusy = true;
    busy($("cookies-sync"), true, "Syncing…");
    $("cookie-source-toggle").disabled = true;
    $("cookie-sink-toggle").disabled = true;
    $("cookies-launch").disabled = true;
    invoke("sync_cookies_now").then(function (r) {
      output($("cookies-output-wrap"), $("cookies-output"), r.ok ? "Cookie sync" : "Cookie sync failed", r);
      $("cookies-output-wrap").open = true;
    }, function (e) { toast(errorText(e)); }).then(function () {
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
    $("pair-hub").addEventListener("input", updatePairButton);
    $("pair-code").addEventListener("input", updatePairButton);
    $("pair-go").addEventListener("click", pair);
    $("copy-pair-command").addEventListener("click", function () {
      copy($("pair-command").value.trim(), $("copy-pair-command"));
    });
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
    $("cookie-source-toggle").addEventListener("click", function () { toggleCookieRole("source"); });
    $("cookie-sink-toggle").addEventListener("click", function () { toggleCookieRole("sink"); });
    $("cookies-launch").addEventListener("click", launchCookieBrowser);
    $("cookies-sync").addEventListener("click", syncCookiesNow);
    $("cookies-hub").addEventListener("click", function () { openHubPath("/cookies"); });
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
    // Poll only while the window is visible; the tray rereads the files itself.
    setInterval(function () { if (document.visibilityState === "visible") refresh(); }, POLL_MS);
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "visible") refresh();
    });
    window.addEventListener("focus", refresh);
    refresh();
  }

  init();
})();
