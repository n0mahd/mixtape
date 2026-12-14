// Native "This machine" Hub tab inside Mixtape Desktop (/_desktop/this-machine).
// Talks strictly to window.__MIXTAPE_DESKTOP__ and writes every dynamic string via textContent.
(function () {
  "use strict";

  var POLL_MS = 15000;
  var desktop = window.__MIXTAPE_DESKTOP__;
  var status = null;
  var refreshing = false;
  var refreshQueued = false;
  var cookieBusy = false;
  var boardBusy = false;
  var herdrBusy = false;
  var herdrJustEnabled = false;
  var t3Busy = false;
  var t3JustEnabled = false;
  var linuxBusy = false;
  var syncBusy = false;
  var connectBusy = false;
  var themeBusy = {};
  var updateStatus = null;
  var updateBusy = false;
  var updatePollTimer = 0;
  var RELEASES_FALLBACK_URL = "https://github.com/n0mahd/mixtape/releases/latest";

  function $(id) { return document.getElementById(id); }
  function show(el, on) { if (el) el.hidden = !on; }
  function text(el, val) { if (el) el.textContent = val == null ? "" : String(val); }

  function errorText(err) {
    if (typeof err === "string") return err;
    if (err && typeof err.error === "string") return err.error;
    if (err && typeof err.message === "string") return err.message;
    return "Something went wrong.";
  }

  var toastTimer = null;
  function showToast(msg) {
    var el = $("tm-toast");
    if (!el) return;
    if (!msg) {
      show(el, false);
      return;
    }
    text(el, msg);
    show(el, true);
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { show(el, false); }, 8000);
  }

  function ago(seconds) {
    if (!seconds) return "Never";
    var diff = Math.max(0, Math.round(Date.now() / 1000 - seconds));
    if (diff < 45) return "Just now";
    if (diff < 3600) return Math.round(diff / 60) + " min ago";
    if (diff < 86400) return Math.round(diff / 3600) + " h ago";
    var d = new Date(seconds * 1000);
    return d.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
  }

  function ledWord(led) {
    return {
      "synced": "Synced",
      "syncing": "Syncing",
      "waiting": "Waiting",
      "attention": "Attention",
      "not-paired": "Not paired"
    }[led] || String(led || "Synced");
  }

  function ledClass(led) {
    if (led === "synced") return "led live";
    if (led === "syncing") return "led syncing";
    if (led === "attention") return "led attention";
    return "led locked";
  }

  function setBadge(el, label, variant) {
    if (!el) return;
    text(el, label);
    el.className = "badge" + (variant ? " " + variant : "");
  }

  function setServiceText(el, state, onWord) {
    if (!el) return;
    var map = {
      "active": [onWord, "tm-state-on"],
      "inactive": ["Off", "tm-state-off"],
      "failed": ["Failed", "tm-state-bad"],
      "missing": ["Not set up", "tm-state-off"],
      "unknown": ["Unknown", "tm-state-off"]
    };
    var entry = map[state] || map.unknown;
    text(el, entry[0]);
    el.className = entry[1];
  }

  function setOutput(wrapId, summaryId, preId, summaryLabel, result) {
    var wrap = $(wrapId);
    var summary = $(summaryId);
    var pre = $(preId);
    if (!wrap || !pre) return;
    text(pre, result && result.text ? result.text.trim() || "(no output)" : "(no output)");
    if (summary && summaryLabel) text(summary, summaryLabel);
    show(wrap, true);
  }

  function setFeedback(el, msg, isProblem) {
    if (!el) return;
    if (!msg) {
      show(el, false);
      return;
    }
    text(el, msg);
    el.className = isProblem ? "marginalia warn-note" : "marginalia";
    show(el, true);
  }

  function formatVersion(raw) {
    if (typeof raw !== "string") return "";
    var clean = raw.trim().replace(/^[vV]/, "");
    return clean ? "v" + clean : "";
  }

  function safeReleaseUrl(raw) {
    if (typeof raw !== "string") return null;
    var trimmed = raw.trim();
    if (trimmed.indexOf("https://") !== 0) return null;
    try {
      var u = new URL(trimmed);
      if (u.protocol !== "https:" || u.hostname !== "github.com" || u.port || u.username || u.password) return null;
      if (u.pathname.indexOf("/n0mahd/mixtape/") !== 0) return null;
      return u.href;
    } catch (_) {
      return null;
    }
  }

  function dispatchUpdateStatus(st) {
    try {
      document.dispatchEvent(new CustomEvent("mixtape:desktop-update", { detail: st || null }));
    } catch (_) { /* ignore */ }
  }

  function stopUpdateFastPoll() {
    if (updatePollTimer) {
      clearInterval(updatePollTimer);
      updatePollTimer = 0;
    }
  }

  function startUpdateFastPoll() {
    if (updatePollTimer || !desktop || typeof desktop.getUpdateStatus !== "function") return;
    updatePollTimer = setInterval(function () {
      if (document.visibilityState !== "visible") return;
      desktop.getUpdateStatus().then(function (st) {
        if (st) renderAppUpdates(st);
        var active = st && (st.state === "checking" || st.state === "downloading" || st.state === "installing");
        if (!active && !updateBusy) stopUpdateFastPoll();
      }, function () { /* ignore transient poll errors */ });
    }, 600);
  }

  function renderAppUpdates(st) {
    var hasIpc = !!(desktop && typeof desktop.getUpdateStatus === "function");
    var pill = $("tm-updates-pill");
    var titleEl = $("tm-updates-title");
    var descEl = $("tm-updates-desc");
    var versionEl = $("tm-updates-version");
    var feedbackEl = $("tm-updates-feedback");
    var checkBtn = $("tm-updates-check");
    var installBtn = $("tm-updates-install");
    var restartBtn = $("tm-updates-restart");
    var releaseLink = $("tm-updates-release-link");
    var cliDisc = $("tm-updates-cli-disclosure");

    if (!hasIpc) {
      setBadge(pill, "Manual update", "tm-badge-muted");
      text(titleEl, "Mixtape Desktop");
      text(descEl, "Update Mixtape Desktop to check for and install new releases in one click.");
      show(versionEl, false);
      setFeedback(feedbackEl, null, false);
      show(checkBtn, false);
      show(installBtn, false);
      show(restartBtn, false);
      if (releaseLink) {
        releaseLink.setAttribute("href", RELEASES_FALLBACK_URL);
        text(releaseLink, "GitHub Releases");
        show(releaseLink, true);
      }
      show(cliDisc, true);
      return;
    }

    if (!st || typeof st !== "object") return;
    updateStatus = st;
    dispatchUpdateStatus(st);

    var state = String(st.state || "idle");
    var curVer = formatVersion(st.current_version);
    var latestVer = formatVersion(st.latest_version);
    var safeUrl = safeReleaseUrl(st.release_url);
    var canInstall = !!(st.can_self_update && typeof desktop.installAppUpdate === "function");
    var canRestart = !!(st.can_restart !== false && typeof desktop.restartToUpdate === "function");
    var canCheck = typeof desktop.checkForUpdates === "function";

    text(titleEl, "Mixtape Desktop");
    text(versionEl, curVer);
    show(versionEl, !!curVer);

    show(checkBtn, false);
    show(installBtn, false);
    show(restartBtn, false);
    show(releaseLink, false);
    show(cliDisc, false);
    setFeedback(feedbackEl, null, false);

    if (state === "checking") {
      setBadge(pill, "Checking…", "badge-warn");
      text(descEl, "Checking for Mixtape Desktop updates…");
      if (checkBtn) {
        text(checkBtn, "Checking…");
        checkBtn.disabled = true;
        show(checkBtn, true);
      }
      startUpdateFastPoll();
      return;
    }

    if (state === "downloading" || state === "installing") {
      var label = state === "downloading" ? "Downloading…" : "Installing…";
      setBadge(pill, label, "badge-warn");
      text(
        descEl,
        st.message || (state === "downloading"
          ? "Downloading and verifying the update…"
          : "Installing the update…")
      );
      if (installBtn) {
        text(installBtn, label);
        installBtn.disabled = true;
        show(installBtn, true);
      }
      startUpdateFastPoll();
      return;
    }

    if (!updateBusy) stopUpdateFastPoll();

    if (state === "ready_to_restart") {
      setBadge(pill, "Ready to restart", "badge-ok");
      text(
        descEl,
        st.message || (latestVer
          ? "Version " + latestVer + " is installed. Restart Mixtape Desktop to finish updating."
          : "The update is installed. Restart Mixtape Desktop to finish updating.")
      );
      if (restartBtn && canRestart) {
        if (!updateBusy) text(restartBtn, "Restart Mixtape");
        restartBtn.disabled = updateBusy;
        show(restartBtn, true);
      }
      if (releaseLink && safeUrl) {
        releaseLink.setAttribute("href", safeUrl);
        text(releaseLink, "Release notes");
        show(releaseLink, true);
      }
      return;
    }

    if (state === "available") {
      setBadge(pill, latestVer ? "Update available · " + latestVer : "Update available", "badge-warn");
      if (canInstall) {
        text(
          descEl,
          latestVer
            ? "Version " + latestVer + " is ready to download, verify, and install."
            : "A newer version of Mixtape Desktop is ready to install."
        );
        if (installBtn) {
          text(installBtn, latestVer ? "Update to " + latestVer : "Update");
          installBtn.disabled = updateBusy;
          show(installBtn, true);
        }
        if (releaseLink && safeUrl) {
          releaseLink.setAttribute("href", safeUrl);
          text(releaseLink, "Release notes");
          show(releaseLink, true);
        }
      } else {
        text(
          descEl,
          st.unsupported_reason || st.message || "A newer version is available. Download the latest release or run the installer to update."
        );
        if (checkBtn && canCheck) {
          text(checkBtn, "Check for updates");
          checkBtn.disabled = updateBusy;
          show(checkBtn, true);
        }
        if (releaseLink) {
          releaseLink.setAttribute("href", safeUrl || RELEASES_FALLBACK_URL);
          text(releaseLink, safeUrl ? "Release notes" : "GitHub Releases");
          show(releaseLink, true);
        }
        show(cliDisc, true);
      }
      return;
    }

    if (state === "unsupported") {
      setBadge(pill, "Manual update", "tm-badge-muted");
      text(
        descEl,
        st.unsupported_reason || st.message || "In-app updates aren't available for this install. Download the latest release from GitHub."
      );
      if (releaseLink) {
        releaseLink.setAttribute("href", safeUrl || RELEASES_FALLBACK_URL);
        text(releaseLink, "GitHub Releases");
        show(releaseLink, true);
      }
      show(cliDisc, true);
      return;
    }

    if (state === "error") {
      setBadge(pill, "Check failed", "badge-problem");
      text(
        descEl,
        st.checked_at_unix
          ? "Last checked " + ago(st.checked_at_unix).toLowerCase() + "."
          : "Check for new Mixtape Desktop releases."
      );
      setFeedback(feedbackEl, st.error || "Couldn't check for updates.", true);
      if (checkBtn && canCheck) {
        text(checkBtn, "Check for updates");
        checkBtn.disabled = updateBusy;
        show(checkBtn, true);
      }
      if (st.can_self_update === false) {
        if (releaseLink) {
          releaseLink.setAttribute("href", safeUrl || RELEASES_FALLBACK_URL);
          text(releaseLink, "GitHub Releases");
          show(releaseLink, true);
        }
        show(cliDisc, true);
      }
      return;
    }

    if (state === "up_to_date") {
      setBadge(pill, "Up to date", "badge-ok");
      var checkedText = st.checked_at_unix ? ago(st.checked_at_unix) : "";
      text(
        descEl,
        checkedText
          ? "You're on the latest version. Checked " + checkedText.toLowerCase() + "."
          : "You're on the latest version."
      );
      if (checkBtn && canCheck) {
        text(checkBtn, "Check for updates");
        checkBtn.disabled = updateBusy;
        show(checkBtn, true);
      }
      if (st.can_self_update === false && st.unsupported_reason) {
        if (releaseLink) {
          releaseLink.setAttribute("href", safeUrl || RELEASES_FALLBACK_URL);
          text(releaseLink, "GitHub Releases");
          show(releaseLink, true);
        }
        show(cliDisc, true);
      }
      return;
    }

    // Default: idle
    setBadge(pill, "Not checked", "tm-badge-muted");
    text(descEl, "Check for new Mixtape Desktop releases and install them in one click.");
    if (checkBtn && canCheck) {
      text(checkBtn, "Check for updates");
      checkBtn.disabled = updateBusy;
      show(checkBtn, true);
    }
    if (st.can_self_update === false && st.unsupported_reason) {
      if (releaseLink) {
        releaseLink.setAttribute("href", safeUrl || RELEASES_FALLBACK_URL);
        text(releaseLink, "GitHub Releases");
        show(releaseLink, true);
      }
      show(cliDisc, true);
    }
  }

  function refreshUpdateStatus() {
    if (!desktop || typeof desktop.getUpdateStatus !== "function") {
      renderAppUpdates(null);
      return Promise.resolve();
    }
    return desktop.getUpdateStatus().then(function (st) {
      if (st) renderAppUpdates(st);
    }, function () { /* keep last known state on transient poll error */ });
  }

  function applyHashFocus() {
    var cookiesFocused = window.location.hash === "#browser-signins";
    var boardFocused = window.location.hash === "#work-board";
    var updatesFocused = window.location.hash === "#app-updates";
    show($("tm-back-cookies"), cookiesFocused);
    show($("tm-focus-bar"), cookiesFocused);
    show($("tm-back-board"), boardFocused);
    show($("tm-focus-bar-board"), boardFocused);
    var cookiesCard = $("browser-signins");
    if (cookiesCard) cookiesCard.classList.toggle("tm-focus-highlight", cookiesFocused);
    var boardCard = $("work-board");
    if (boardCard) boardCard.classList.toggle("tm-focus-highlight", boardFocused);
    var updatesCard = $("app-updates");
    if (updatesCard) updatesCard.classList.toggle("tm-focus-highlight", updatesFocused);
    var activeCard = updatesFocused
      ? updatesCard
      : (boardFocused ? boardCard : (cookiesFocused ? cookiesCard : null));
    if (activeCard) {
      var keepTop = function () {
        if (activeCard.offsetTop + activeCard.offsetHeight <= window.innerHeight) {
          window.scrollTo(0, 0);
        } else if (updatesFocused && typeof activeCard.scrollIntoView === "function") {
          activeCard.scrollIntoView({ block: "start" });
        }
      };
      if (typeof window.requestAnimationFrame === "function") {
        window.requestAnimationFrame(keepTop);
      } else {
        keepTop();
      }
    }
  }

  function themeStatusBadge(info) {
    if (info.active) {
      var m = info.mode === "light" ? "Light" : (info.mode === "dark" ? "Dark" : "Auto");
      return { label: "Mixtape · " + m, variant: "badge-ok" };
    }
    if (info.installed) {
      return { label: "In picker", variant: "badge-warn" };
    }
    return { label: "Not set up", variant: "tm-badge-muted" };
  }

  function themeRowDesc(info) {
    if (info.active) {
      if (info.mode === "light") return "Mixtape Light is active.";
      if (info.mode === "dark") return "Mixtape Dark is active.";
      return "Follows your system Light & Dark theme automatically.";
    }
    if (info.installed) {
      return "Mixtape Light & Dark are in the theme picker — apply live in one click.";
    }
    return "Install Mixtape Light & Dark themes and activate live without restarting.";
  }

  function renderAppThemes(s) {
    var section = $("app-themes");
    var list = $("tm-themes-list");
    var cliBody = $("tm-themes-cli-body");
    var themes = s && s.app_themes;
    var apps = [];
    if (themes && themes.herdr_desktop && themes.herdr_desktop.detected) {
      apps.push({
        id: "herdr-desktop",
        name: "Herdr Desktop",
        cmd: "mxtp themes apply herdr-desktop",
        info: themes.herdr_desktop
      });
    }
    if (themes && themes.t3 && themes.t3.detected) {
      apps.push({
        id: "t3",
        name: "T3 Code",
        cmd: "mxtp themes apply t3",
        info: themes.t3
      });
    }
    show(section, apps.length > 0);
    if (!apps.length || !list) return;

    list.textContent = "";
    apps.forEach(function (app) {
      var li = document.createElement("li");
      var row = document.createElement("div");
      row.className = "row static tm-theme-row";

      var main = document.createElement("span");
      main.className = "row-main";

      var titleLine = document.createElement("span");
      titleLine.className = "row-title-line";
      var nameEl = document.createElement("span");
      nameEl.className = "row-name";
      text(nameEl, app.name);
      var badge = document.createElement("span");
      var b = themeStatusBadge(app.info);
      setBadge(badge, b.label, b.variant);
      titleLine.appendChild(nameEl);
      titleLine.appendChild(badge);

      var descEl = document.createElement("span");
      descEl.className = "row-desc wrap";
      text(descEl, themeRowDesc(app.info));

      main.appendChild(titleLine);
      main.appendChild(descEl);
      row.appendChild(main);

      var actions = document.createElement("span");
      actions.className = "row-actions tm-theme-actions";
      var isBusy = !!themeBusy[app.id];
      var disabled = !s.mxtp_found || isBusy;

      if (app.info.active) {
        var seg = document.createElement("span");
        seg.className = "segmented tm-theme-seg";
        seg.setAttribute("role", "group");
        seg.setAttribute("aria-label", "Mixtape theme mode for " + app.name);
        var activeMode = app.info.mode === "light" || app.info.mode === "dark" ? app.info.mode : "auto";
        [
          ["auto", "Auto"],
          ["light", "Light"],
          ["dark", "Dark"]
        ].forEach(function (pair) {
          var btn = document.createElement("button");
          btn.type = "button";
          btn.disabled = disabled;
          btn.setAttribute("aria-pressed", activeMode === pair[0] ? "true" : "false");
          text(btn, pair[1]);
          btn.addEventListener("click", function () {
            applyAppTheme(app.id, app.name, pair[0], false);
          });
          seg.appendChild(btn);
        });
        actions.appendChild(seg);

        var removeBtn = document.createElement("button");
        removeBtn.type = "button";
        removeBtn.className = "button-plain button-small";
        removeBtn.disabled = disabled;
        text(removeBtn, isBusy ? "Updating…" : "Remove");
        removeBtn.addEventListener("click", function () {
          removeAppTheme(app.id, app.name);
        });
        actions.appendChild(removeBtn);
      } else {
        var applyBtn = document.createElement("button");
        applyBtn.type = "button";
        applyBtn.className = "button-ink button-small";
        applyBtn.disabled = disabled;
        text(applyBtn, isBusy ? "Applying…" : "Apply Mixtape theme");
        applyBtn.addEventListener("click", function () {
          applyAppTheme(app.id, app.name, "auto", false);
        });
        actions.appendChild(applyBtn);

        if (app.info.installed) {
          var clearBtn = document.createElement("button");
          clearBtn.type = "button";
          clearBtn.className = "button-plain button-small";
          clearBtn.disabled = disabled;
          text(clearBtn, "Remove");
          clearBtn.addEventListener("click", function () {
            removeAppTheme(app.id, app.name);
          });
          actions.appendChild(clearBtn);
        } else {
          var pickerBtn = document.createElement("button");
          pickerBtn.type = "button";
          pickerBtn.className = "button-plain button-small";
          pickerBtn.disabled = disabled;
          text(pickerBtn, "Add to picker");
          pickerBtn.addEventListener("click", function () {
            applyAppTheme(app.id, app.name, "auto", true);
          });
          actions.appendChild(pickerBtn);
        }
      }

      row.appendChild(actions);
      li.appendChild(row);
      list.appendChild(li);
    });

    if (cliBody) {
      cliBody.textContent = "";
      apps.forEach(function (app) {
        var item = document.createElement("span");
        item.className = "tm-cli-item";
        var code = document.createElement("code");
        code.className = "mono";
        text(code, app.cmd);
        var cp = document.createElement("button");
        cp.type = "button";
        cp.className = "button-plain button-sm copy-btn";
        cp.setAttribute("data-copy", app.cmd);
        text(cp, "Copy");
        item.appendChild(code);
        item.appendChild(cp);
        cliBody.appendChild(item);
      });
    }
  }

  function applyAppTheme(appId, appName, mode, installOnly) {
    if (themeBusy[appId] || !desktop || typeof desktop.applyAppTheme !== "function") return;
    themeBusy[appId] = true;
    setFeedback($("tm-themes-feedback"), null, false);
    if (status) renderAppThemes(status);
    desktop.applyAppTheme(appId, mode, !!installOnly).then(function (r) {
      if (r && r.ok) {
        var msg = installOnly
          ? "Added Mixtape Light & Dark to " + appName + "'s theme picker."
          : "Applied Mixtape (" + (mode === "light" ? "Light" : (mode === "dark" ? "Dark" : "Auto")) + ") to " + appName + ".";
        setFeedback($("tm-themes-feedback"), msg, false);
      } else {
        setFeedback(
          $("tm-themes-feedback"),
          (r && r.text && r.text.trim()) || "Couldn't update " + appName + " theme.",
          true
        );
      }
    }, function (e) {
      setFeedback($("tm-themes-feedback"), errorText(e), true);
    }).then(function () {
      themeBusy[appId] = false;
      return refresh();
    });
  }

  function removeAppTheme(appId, appName) {
    if (themeBusy[appId] || !desktop || typeof desktop.removeAppTheme !== "function") return;
    themeBusy[appId] = true;
    setFeedback($("tm-themes-feedback"), null, false);
    if (status) renderAppThemes(status);
    desktop.removeAppTheme(appId).then(function (r) {
      if (r && r.ok) {
        setFeedback($("tm-themes-feedback"), "Removed Mixtape themes from " + appName + ".", false);
      } else {
        setFeedback(
          $("tm-themes-feedback"),
          (r && r.text && r.text.trim()) || "Couldn't remove Mixtape themes from " + appName + ".",
          true
        );
      }
    }, function (e) {
      setFeedback($("tm-themes-feedback"), errorText(e), true);
    }).then(function () {
      themeBusy[appId] = false;
      return refresh();
    });
  }

  function isHerdrOverlayOn(o) {
    return !!(o && o.enabled && o.mod_installed);
  }

  function renderHerdrOverlay(s) {
    var o = s && s.herdr_overlay;
    var detected = !!(o && o.herdr_detected);
    show($("herdr-overlay"), detected);
    if (!detected) return;

    var on = isHerdrOverlayOn(o);
    if (!on) herdrJustEnabled = false;

    setBadge($("tm-herdr-pill"), on ? "On" : "Off", on ? "badge-ok" : "tm-badge-muted");
    text($("tm-herdr-row-title"), on ? "Herdr Desktop overlay is active" : "Add Mixtape to Herdr Desktop");
    text($("tm-herdr-desc"), on
      ? "Mixtape is available inside Herdr Desktop on this machine."
      : "Herdr Desktop is installed — add Mixtape as a native panel and Command Palette overlay in one click.");

    show($("tm-herdr-facts"), on);
    if (on) {
      setServiceText($("tm-herdr-service"), (o.service === "active" || o.listening) ? "active" : "inactive", "Running");
      text($("tm-herdr-access"), o.look_integrated ? "Command Palette · Mixtape panel" : "Command Palette");
    }
    show($("tm-herdr-hint"), on && herdrJustEnabled);

    var btn = $("tm-herdr-toggle");
    var unpaired = s.paired === false;
    show($("tm-herdr-pair-hint"), unpaired);
    if (btn) {
      btn.className = on ? "button-plain" : "button-ink";
      btn.disabled = unpaired || !s.mxtp_found || herdrBusy;
      btn.title = unpaired ? "Connect this machine first" : "";
      if (!herdrBusy) text(btn, on ? "Turn off" : "Add Mixtape to Herdr Desktop");
    }
  }

  function isT3OverlayOn(o) {
    return !!(o && o.enabled && (o.service === "active" || o.listening || o.desktop_configured));
  }

  function renderT3Overlay(s) {
    var o = s && s.t3_overlay;
    var detected = !!(o && (o.t3_detected || o.t3_installed));
    show($("t3-overlay"), detected);
    if (!detected) return;

    var on = isT3OverlayOn(o);
    if (!on) t3JustEnabled = false;

    setBadge($("tm-t3-pill"), on ? "On" : "Off", on ? "badge-ok" : "tm-badge-muted");
    text($("tm-t3-row-title"), on ? "T3 Code overlay is active" : "Add Mixtape to T3 Code");
    text($("tm-t3-desc"), on
      ? "Mixtape's sidebar is active inside T3 Code on this machine."
      : "T3 Code is installed — add Mixtape's sidebar directly inside T3 Code in one click.");

    var showFacts = on && !!o.fingerprint;
    show($("tm-t3-facts"), showFacts);
    if (showFacts) {
      setServiceText($("tm-t3-service"), (o.service === "active" || o.listening) ? "active" : "inactive", "Running");
      text($("tm-t3-fingerprint"), o.fingerprint);
    }
    show($("tm-t3-hint"), on && t3JustEnabled);

    var btn = $("tm-t3-toggle");
    var unpaired = s.paired === false;
    show($("tm-t3-pair-hint"), unpaired);
    if (btn) {
      btn.className = on ? "button-plain" : "button-ink";
      btn.disabled = unpaired || !s.mxtp_found || t3Busy;
      btn.title = unpaired ? "Connect this machine first" : "";
      if (!t3Busy) text(btn, on ? "Turn off" : "Add Mixtape to T3 Code");
    }
  }

  function renderLinuxHelper(s) {
    var h = s && s.linux_passkey_helper;
    var visible = !!(h && (h.installed || h.can_install));
    show($("linux-helper"), visible);
    if (!visible) return;

    setBadge($("tm-linux-pill"), h.installed ? "Ready" : "Off", h.installed ? "badge-ok" : "tm-badge-muted");
    text($("tm-linux-desc"), h.installed
      ? "Fingerprint unlock is ready for Mixtape Desktop passkeys."
      : "Use Fingerprint / Touch ID or your Linux desktop prompt for Mixtape Desktop passkeys instead of a PIN.");
    var btn = $("tm-linux-enable");
    show(btn, !h.installed && !!h.can_install);
    if (btn && !linuxBusy) {
      btn.disabled = false;
      text(btn, "Enable Fingerprint / Touch ID");
    }
    if (h.installed) show($("tm-linux-error"), false);
  }

  function render(s) {
    status = s;
    var sub = s.machine_name
      ? s.machine_name + (s.hub_host ? " · " + s.hub_host : "")
      : (s.hub_host || "");
    text($("tm-sub"), sub);

    var pill = $("tm-status-pill");
    var ledEl = $("tm-status-led");
    if (pill && ledEl) {
      ledEl.className = ledClass(s.led);
      text($("tm-status-word"), ledWord(s.led));
      pill.title = s.headline || "";
      show(pill, true);
    }

    var unpaired = s.paired === false;
    show($("tm-unpaired-banner"), unpaired);
    var connectBtn = $("tm-connect-local");
    if (connectBtn) {
      connectBtn.disabled = connectBusy;
      if (!connectBusy) text(connectBtn, "Connect this machine");
    }
    if (!unpaired) setFeedback($("tm-unpaired-feedback"), null, false);

    // 1. Attention
    var problems = Array.isArray(s.problems) ? s.problems : [];
    var probList = $("tm-problems");
    if (probList) {
      probList.textContent = "";
      problems.forEach(function (p) {
        var li = document.createElement("li");
        var row = document.createElement("div");
        row.className = "row static";
        var line = document.createElement("p");
        line.className = p.fault ? "problem-line" : "tm-note-line";
        var mark = document.createElement("span");
        mark.className = p.fault ? "tm-mark tm-mark-fault" : "tm-mark tm-mark-note";
        mark.setAttribute("aria-hidden", "true");
        text(mark, p.fault ? "!" : "i");
        var body = document.createElement("span");
        text(body, p.text);
        line.appendChild(mark);
        line.appendChild(body);
        row.appendChild(line);
        li.appendChild(row);
        probList.appendChild(li);
      });
    }
    text($("tm-attention-count"), problems.length);
    show($("tm-attention"), problems.length > 0);

    // 2. Browser sign-ins
    var c = s.cookies || { source: false };
    setBadge($("tm-cookies-pill"), c.source ? "Sharing" : "Off", c.source ? "badge-ok" : "tm-badge-muted");
    show($("tm-cookies-pair-hint"), unpaired);
    var toggle = $("tm-cookie-toggle");
    if (toggle) {
      toggle.setAttribute("aria-checked", c.source ? "true" : "false");
      toggle.disabled = unpaired || !s.mxtp_found || cookieBusy;
      toggle.title = unpaired ? "Connect this machine first" : "";
    }
    if (!cookieBusy) text($("tm-cookie-state"), c.source ? "Sharing" : "Off");
    var launchBtn = $("tm-cookies-launch");
    var syncCookiesBtn = $("tm-cookies-sync");
    if (launchBtn) {
      launchBtn.disabled = unpaired || !s.mxtp_found || cookieBusy;
      launchBtn.title = unpaired ? "Connect this machine first" : "";
      if (!cookieBusy) text(launchBtn, "Open synced browser");
    }
    if (syncCookiesBtn) {
      syncCookiesBtn.disabled = unpaired || !s.mxtp_found || cookieBusy;
      syncCookiesBtn.title = unpaired ? "Connect this machine first" : "";
      if (!cookieBusy) text(syncCookiesBtn, "Sync sign-ins");
    }

    // 2b. Work Board remote replies
    var boardOn = !!s.board_remote_actions;
    var hasBoardIpc = !!(desktop && typeof desktop.setBoardRemoteActions === "function");
    setBadge($("tm-board-pill"), boardOn ? "On" : "Off", boardOn ? "badge-ok" : "tm-badge-muted");
    show($("tm-board-pair-hint"), unpaired);
    var boardToggle = $("tm-board-toggle");
    if (boardToggle) {
      boardToggle.setAttribute("aria-checked", boardOn ? "true" : "false");
      boardToggle.disabled = unpaired || !s.mxtp_found || !hasBoardIpc || boardBusy;
      boardToggle.title = unpaired
        ? "Connect this machine first"
        : (!hasBoardIpc ? "Update Mixtape Desktop to toggle this here" : "");
    }
    if (!boardBusy) text($("tm-board-state"), boardOn ? "On" : "Off");
    var boardCliCmd = boardOn ? "mxtp board remote-actions disable" : "mxtp board remote-actions enable";
    text($("tm-board-cli-cmd"), boardCliCmd);
    var boardCliCopy = $("tm-board-cli-copy");
    if (boardCliCopy) boardCliCopy.setAttribute("data-copy", boardCliCmd);
    if (!hasBoardIpc && !unpaired) {
      setFeedback(
        $("tm-board-feedback"),
        "Update Mixtape Desktop to toggle this in one click, or run the CLI command below.",
        false
      );
      var boardCliDisc = $("tm-board-cli-disclosure");
      if (boardCliDisc) boardCliDisc.open = true;
    }

    // 3. App themes
    renderAppThemes(s);

    // 4. Herdr Desktop overlay
    renderHerdrOverlay(s);

    // 5. T3 Code overlay
    renderT3Overlay(s);

    // 5. Linux passkey helper
    renderLinuxHelper(s);

    // 6. Sync
    text($("tm-sync-update"), s.applied_update != null ? "Update " + s.applied_update : "No update yet");
    var hubEl = $("tm-sync-hub");
    text(hubEl, s.hub_host || "—");
    if (hubEl) hubEl.title = s.hub_url || "";
    text($("tm-sync-last-ok"), ago(s.last_ok_at));
    text($("tm-sync-last-change"), ago(s.last_change_at));
    var svcs = s.services || {};
    setServiceText($("tm-sync-timer"), svcs.timer, "Every minute");
    setServiceText($("tm-sync-wake"), svcs.wake, "On");
    text($("tm-sync-version"), s.mxtp_version ? s.mxtp_version.replace(/^mxtp\s+/, "") : (s.mxtp_found ? "—" : "Not installed"));

    var isSyncing = syncBusy || s.led === "syncing";
    show($("tm-sync-pair-hint"), unpaired);
    var syncBtn = $("tm-sync-now");
    if (syncBtn) {
      syncBtn.disabled = unpaired || isSyncing || !s.mxtp_found;
      syncBtn.title = unpaired ? "Connect this machine first" : "";
      text(syncBtn, isSyncing ? "Syncing…" : "Sync now");
    }
    var cliBtn = $("tm-cli-status");
    if (cliBtn) {
      cliBtn.disabled = unpaired || !s.mxtp_found;
      cliBtn.title = unpaired ? "Connect this machine first" : "";
    }

    // 7. Detected agents
    var agents = Array.isArray(s.agents) ? s.agents : [];
    var agentsList = $("tm-agents-list");
    if (agentsList) {
      agentsList.textContent = "";
      agents.forEach(function (a) {
        var li = document.createElement("li");
        var row = document.createElement("div");
        row.className = "row static";
        var main = document.createElement("span");
        main.className = "row-main";
        var name = document.createElement("span");
        name.className = "row-name";
        text(name, a.name);
        main.appendChild(name);
        var meta = document.createElement("span");
        meta.className = "row-meta";
        text(meta, "~/" + a.marker);
        row.appendChild(main);
        row.appendChild(meta);
        li.appendChild(row);
        agentsList.appendChild(li);
      });
    }
    text($("tm-agents-count"), agents.length);
    show($("tm-agents-empty"), agents.length === 0);
  }

  function refresh() {
    if (!desktop || typeof desktop.getStatus !== "function") return Promise.resolve();
    if (refreshing) {
      refreshQueued = true;
      return Promise.resolve();
    }
    refreshing = true;
    var finish = function () {
      refreshing = false;
      if (refreshQueued) {
        refreshQueued = false;
        return refresh();
      }
    };
    return Promise.all([
      desktop.getStatus().then(render, function (e) {
        showToast(errorText(e));
      }),
      refreshUpdateStatus()
    ]).then(finish, finish);
  }

  function wireActions() {
    var connectBtn = $("tm-connect-local");
    if (connectBtn) {
      connectBtn.addEventListener("click", function () {
        if (connectBusy) return;
        var invokeConnect = null;
        if (desktop && typeof desktop.invoke === "function") {
          invokeConnect = function () { return desktop.invoke("connect_local_hub"); };
        } else if (desktop && typeof desktop.connectLocalHub === "function") {
          invokeConnect = function () { return desktop.connectLocalHub(); };
        }
        if (!invokeConnect) {
          setFeedback(
            $("tm-unpaired-feedback"),
            "Update Mixtape Desktop or run `mxtp hub pair-local` in a terminal to connect this machine.",
            true
          );
          return;
        }
        connectBusy = true;
        connectBtn.disabled = true;
        text(connectBtn, "Connecting…");
        setFeedback($("tm-unpaired-feedback"), null, false);
        Promise.resolve().then(invokeConnect).then(function (r) {
          if (r && r.ok === false) {
            setFeedback(
              $("tm-unpaired-feedback"),
              (r.text && String(r.text).trim()) || "Couldn't connect this machine yet.",
              true
            );
          } else {
            setFeedback(
              $("tm-unpaired-feedback"),
              (r && r.text && String(r.text).trim()) || "Connected this machine to your Mixtape hub.",
              false
            );
          }
        }, function (e) {
          setFeedback($("tm-unpaired-feedback"), errorText(e), true);
        }).then(function () {
          connectBusy = false;
          return refresh();
        });
      });
    }

    var cookieToggle = $("tm-cookie-toggle");
    if (cookieToggle) {
      cookieToggle.addEventListener("click", function () {
        if (cookieBusy || !status || status.paired === false) return;
        var targetOn = !(status.cookies && status.cookies.source);
        cookieBusy = true;
        text($("tm-cookie-state"), targetOn ? "Enabling…" : "Turning off…");
        setFeedback($("tm-cookies-feedback"), null, false);
        render(status);
        desktop.setCookieConsent("source", targetOn).then(function (r) {
          if (r && r.ok) {
            setFeedback(
              $("tm-cookies-feedback"),
              targetOn
                ? "Sharing enabled. Choose which sites to keep under Manage sites."
                : "Sharing turned off on this computer.",
              false
            );
            setOutput("tm-cookies-output-wrap", "tm-cookies-output-summary", "tm-cookies-output", "Details", r);
            $("tm-cookies-output-wrap").open = !!(r.text && r.text.indexOf("Note:") !== -1);
          } else {
            setFeedback($("tm-cookies-feedback"), (r && r.text && r.text.trim()) || "Couldn't update browser sign-in sharing.", true);
            setOutput("tm-cookies-output-wrap", "tm-cookies-output-summary", "tm-cookies-output", "Details", r);
          }
        }, function (e) {
          setFeedback($("tm-cookies-feedback"), errorText(e), true);
        }).then(function () {
          cookieBusy = false;
          return refresh();
        });
      });
    }

    var launchBtn = $("tm-cookies-launch");
    if (launchBtn) {
      launchBtn.addEventListener("click", function () {
        if (cookieBusy || (status && status.paired === false)) return;
        cookieBusy = true;
        text(launchBtn, "Opening…");
        setFeedback($("tm-cookies-feedback"), null, false);
        if (status) render(status);
        desktop.launchCookieBrowser().then(function (r) {
          if (r && r.ok) {
            setFeedback($("tm-cookies-feedback"), "Synced browser is open and ready with your kept sign-ins.", false);
            setOutput("tm-cookies-output-wrap", "tm-cookies-output-summary", "tm-cookies-output", "Details", r);
            $("tm-cookies-output-wrap").open = false;
          } else {
            setFeedback($("tm-cookies-feedback"), (r && r.text && r.text.trim()) || "Couldn't open the synced browser.", true);
            setOutput("tm-cookies-output-wrap", "tm-cookies-output-summary", "tm-cookies-output", "Details", r);
          }
        }, function (e) {
          setFeedback($("tm-cookies-feedback"), errorText(e), true);
        }).then(function () {
          cookieBusy = false;
          return refresh();
        });
      });
    }

    var syncCookiesBtn = $("tm-cookies-sync");
    if (syncCookiesBtn) {
      syncCookiesBtn.addEventListener("click", function () {
        if (cookieBusy || (status && status.paired === false)) return;
        cookieBusy = true;
        text(syncCookiesBtn, "Syncing…");
        setFeedback($("tm-cookies-feedback"), null, false);
        if (status) render(status);
        desktop.syncCookiesNow().then(function (r) {
          if (r && r.ok) {
            setFeedback($("tm-cookies-feedback"), "Browser sign-ins synced.", false);
          } else {
            setFeedback($("tm-cookies-feedback"), (r && r.text && r.text.trim()) || "Browser sign-in sync failed.", true);
          }
          setOutput("tm-cookies-output-wrap", "tm-cookies-output-summary", "tm-cookies-output", r && r.ok ? "Sync details" : "Why sync failed", r);
          $("tm-cookies-output-wrap").open = !(r && r.ok);
        }, function (e) {
          setFeedback($("tm-cookies-feedback"), errorText(e), true);
        }).then(function () {
          cookieBusy = false;
          return refresh();
        });
      });
    }

    var boardToggle = $("tm-board-toggle");
    if (boardToggle) {
      boardToggle.addEventListener("click", function () {
        if (boardBusy || !status || status.paired === false) return;
        if (!desktop || typeof desktop.setBoardRemoteActions !== "function") {
          setFeedback(
            $("tm-board-feedback"),
            "Update Mixtape Desktop to toggle this in one click, or run the CLI command below.",
            false
          );
          var disc = $("tm-board-cli-disclosure");
          if (disc) disc.open = true;
          return;
        }
        var targetOn = !status.board_remote_actions;
        boardBusy = true;
        text($("tm-board-state"), targetOn ? "Enabling…" : "Turning off…");
        setFeedback($("tm-board-feedback"), null, false);
        render(status);
        desktop.setBoardRemoteActions(targetOn).then(function (r) {
          if (r && r.ok) {
            setFeedback(
              $("tm-board-feedback"),
              targetOn
                ? "Remote replies enabled for this machine. You can now reply from the Work Board."
                : "Remote replies turned off on this machine.",
              false
            );
            setOutput("tm-board-output-wrap", "tm-board-output-summary", "tm-board-output", "Details", r);
            $("tm-board-output-wrap").open = !!(r.text && r.text.indexOf("Note:") !== -1);
          } else {
            setFeedback(
              $("tm-board-feedback"),
              (r && r.text && r.text.trim()) || "Couldn't update Work Board remote replies.",
              true
            );
            setOutput("tm-board-output-wrap", "tm-board-output-summary", "tm-board-output", "Details", r);
          }
        }, function (e) {
          setFeedback($("tm-board-feedback"), errorText(e), true);
        }).then(function () {
          boardBusy = false;
          return refresh();
        });
      });
    }

    var herdrBtn = $("tm-herdr-toggle");
    if (herdrBtn) {
      herdrBtn.addEventListener("click", function () {
        if (herdrBusy || !status || status.paired === false || !status.herdr_overlay) return;
        if (typeof desktop.setHerdrOverlay !== "function") {
          showToast("Update Mixtape Desktop or run `mxtp herdr-overlay enable` in a terminal.");
          return;
        }
        var targetOn = !isHerdrOverlayOn(status.herdr_overlay);
        herdrBusy = true;
        text(herdrBtn, targetOn ? "Adding to Herdr Desktop…" : "Turning off…");
        herdrBtn.disabled = true;
        desktop.setHerdrOverlay(targetOn).then(function (r) {
          if (r && r.ok) {
            herdrJustEnabled = targetOn;
            show($("tm-herdr-output-wrap"), false);
          } else {
            setOutput("tm-herdr-output-wrap", "tm-herdr-output-summary", "tm-herdr-output", targetOn ? "Couldn't add to Herdr Desktop" : "Couldn't turn off", r);
            $("tm-herdr-output-wrap").open = true;
          }
        }, function (e) {
          showToast(errorText(e));
        }).then(function () {
          herdrBusy = false;
          return refresh();
        });
      });
    }

    var t3Btn = $("tm-t3-toggle");
    if (t3Btn) {
      t3Btn.addEventListener("click", function () {
        if (t3Busy || !status || status.paired === false || !status.t3_overlay) return;
        var targetOn = !isT3OverlayOn(status.t3_overlay);
        t3Busy = true;
        text(t3Btn, targetOn ? "Adding to T3 Code…" : "Turning off…");
        t3Btn.disabled = true;
        desktop.setT3Overlay(targetOn).then(function (r) {
          if (r && r.ok) {
            t3JustEnabled = targetOn;
            show($("tm-t3-output-wrap"), false);
          } else {
            setOutput("tm-t3-output-wrap", "tm-t3-output-summary", "tm-t3-output", targetOn ? "Couldn't add to T3 Code" : "Couldn't turn off", r);
            $("tm-t3-output-wrap").open = true;
          }
        }, function (e) {
          showToast(errorText(e));
        }).then(function () {
          t3Busy = false;
          return refresh();
        });
      });
    }

    var linuxBtn = $("tm-linux-enable");
    if (linuxBtn) {
      linuxBtn.addEventListener("click", function () {
        if (linuxBusy) return;
        linuxBusy = true;
        show($("tm-linux-error"), false);
        linuxBtn.disabled = true;
        text(linuxBtn, "Enabling…");
        desktop.installLinuxHelper().then(function () {
          show($("tm-linux-error"), false);
        }, function (e) {
          text($("tm-linux-error"), errorText(e));
          show($("tm-linux-error"), true);
        }).then(function () {
          linuxBusy = false;
          return refresh();
        });
      });
    }

    var syncBtn = $("tm-sync-now");
    if (syncBtn) {
      syncBtn.addEventListener("click", function () {
        if (syncBusy || (status && status.paired === false)) return;
        syncBusy = true;
        syncBtn.disabled = true;
        text(syncBtn, "Syncing…");
        desktop.syncNow().then(function (r) {
          setOutput("tm-sync-output-wrap", "tm-sync-output-summary", "tm-sync-output", r && r.ok ? "Last sync" : "Last sync failed", r);
          if (!r || !r.ok) $("tm-sync-output-wrap").open = true;
        }, function (e) {
          showToast(errorText(e));
        }).then(function () {
          syncBusy = false;
          return refresh();
        });
      });
    }

    var cliBtn = $("tm-cli-status");
    if (cliBtn) {
      cliBtn.addEventListener("click", function () {
        if (status && status.paired === false) return;
        cliBtn.disabled = true;
        text($("tm-cli-output"), "Asking the hub…");
        show($("tm-cli-output-wrap"), true);
        $("tm-cli-output-wrap").open = true;
        desktop.cliStatus().then(function (r) {
          setOutput("tm-cli-output-wrap", null, "tm-cli-output", null, r);
        }, function (e) {
          showToast(errorText(e));
        }).then(function () {
          cliBtn.disabled = !(status && status.mxtp_found && status.paired !== false);
        });
      });
    }

    var checkUpdatesBtn = $("tm-updates-check");
    if (checkUpdatesBtn) {
      checkUpdatesBtn.addEventListener("click", function () {
        if (updateBusy || !desktop || typeof desktop.checkForUpdates !== "function") return;
        updateBusy = true;
        setFeedback($("tm-updates-feedback"), null, false);
        setBadge($("tm-updates-pill"), "Checking…", "badge-warn");
        text($("tm-updates-desc"), "Checking for Mixtape Desktop updates…");
        checkUpdatesBtn.disabled = true;
        text(checkUpdatesBtn, "Checking…");
        startUpdateFastPoll();
        desktop.checkForUpdates().then(function (st) {
          updateBusy = false;
          stopUpdateFastPoll();
          if (st) renderAppUpdates(st);
          else refreshUpdateStatus();
        }, function (e) {
          updateBusy = false;
          stopUpdateFastPoll();
          if (updateStatus && updateStatus.state !== "checking") {
            renderAppUpdates(updateStatus);
          } else {
            setBadge($("tm-updates-pill"), "Check failed", "badge-problem");
            text($("tm-updates-desc"), "Check for new Mixtape Desktop releases.");
            show(checkUpdatesBtn, true);
          }
          setFeedback($("tm-updates-feedback"), errorText(e), true);
          checkUpdatesBtn.disabled = false;
          text(checkUpdatesBtn, "Check for updates");
        });
      });
    }

    var installUpdateBtn = $("tm-updates-install");
    if (installUpdateBtn) {
      installUpdateBtn.addEventListener("click", function () {
        if (updateBusy || !desktop || typeof desktop.installAppUpdate !== "function") return;
        updateBusy = true;
        setFeedback($("tm-updates-feedback"), null, false);
        setBadge($("tm-updates-pill"), "Downloading…", "badge-warn");
        text($("tm-updates-desc"), "Downloading and verifying the update…");
        installUpdateBtn.disabled = true;
        text(installUpdateBtn, "Downloading…");
        startUpdateFastPoll();
        desktop.installAppUpdate().then(function (st) {
          updateBusy = false;
          stopUpdateFastPoll();
          if (st) renderAppUpdates(st);
          else refreshUpdateStatus();
        }, function (e) {
          updateBusy = false;
          stopUpdateFastPoll();
          if (updateStatus && updateStatus.state !== "downloading" && updateStatus.state !== "installing") {
            renderAppUpdates(updateStatus);
          } else {
            setBadge($("tm-updates-pill"), "Update failed", "badge-problem");
            text($("tm-updates-desc"), "Check for new Mixtape Desktop releases.");
            installUpdateBtn.disabled = false;
            text(installUpdateBtn, "Update");
          }
          setFeedback($("tm-updates-feedback"), errorText(e), true);
        });
      });
    }

    var restartUpdateBtn = $("tm-updates-restart");
    if (restartUpdateBtn) {
      restartUpdateBtn.addEventListener("click", function () {
        if (updateBusy || !desktop || typeof desktop.restartToUpdate !== "function") return;
        updateBusy = true;
        setFeedback($("tm-updates-feedback"), null, false);
        restartUpdateBtn.disabled = true;
        text(restartUpdateBtn, "Restarting…");
        desktop.restartToUpdate().then(function () {
          // Process exits cleanly on relaunch; keep busy text until terminated.
        }, function (e) {
          updateBusy = false;
          restartUpdateBtn.disabled = false;
          text(restartUpdateBtn, "Restart Mixtape");
          setFeedback($("tm-updates-feedback"), errorText(e), true);
        });
      });
    }
  }

  function init() {
    var fallback = $("tm-fallback");
    var app = $("tm-app");
    if (!desktop || typeof desktop.getStatus !== "function") {
      show(fallback, true);
      show(app, false);
      return;
    }
    show(fallback, false);
    show(app, true);
    applyHashFocus();
    wireActions();
    refresh();

    window.addEventListener("hashchange", applyHashFocus);
    window.addEventListener("focus", refresh);
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "visible") refresh();
      else stopUpdateFastPoll();
    });
    window.addEventListener("pagehide", stopUpdateFastPoll);
    setInterval(function () {
      if (document.visibilityState === "visible") refresh();
    }, POLL_MS);
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
