// Mixtape Agents Phase 2 UI (Flows 1A, 1B, 3, 4).
// Served from /static/<ver>/agents.js — strict CSP, zero inline styles, zero innerHTML.
(function () {
  "use strict";
  if (window.__mixtapeAgentsJSLoaded) return;
  window.__mixtapeAgentsJSLoaded = true;

  var SVG_NS = "http://www.w3.org/2000/svg";

  function readCSRF() {
    var meta = document.querySelector('meta[name="mixtape-csrf"]');
    return meta ? (meta.getAttribute("content") || "") : "";
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function clearChildren(node) {
    while (node && node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function svgIcon(name, size) {
    var s = size || 14;
    var svg = document.createElementNS(SVG_NS, "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("width", String(s));
    svg.setAttribute("height", String(s));
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", "1.9");
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    svg.setAttribute("aria-hidden", "true");

    function add(tag, attrs) {
      var child = document.createElementNS(SVG_NS, tag);
      for (var k in attrs) {
        if (Object.prototype.hasOwnProperty.call(attrs, k)) {
          child.setAttribute(k, attrs[k]);
        }
      }
      svg.appendChild(child);
    }

    if (name === "openbot") {
      add("path", { d: "M18.36 5.64a9 9 0 1 0 2.64 6.36" });
      add("circle", { cx: "19", cy: "5", r: "1.6", fill: "currentColor", stroke: "none" });
      add("rect", { x: "7.5", y: "9", width: "9", height: "6", rx: "3" });
      add("circle", { cx: "10.4", cy: "12", r: "1", fill: "currentColor", stroke: "none" });
      add("circle", { cx: "13.6", cy: "12", r: "1", fill: "currentColor", stroke: "none" });
    } else if (name === "grokbot") {
      add("path", { d: "M12 2.5 21.5 12 12 21.5 2.5 12 12 2.5Z" });
      add("path", { d: "M13.5 6.8 8.8 12.6h4.4l-2.7 4.6 4.7-5.8h-4.4l2.7-4.6Z", fill: "currentColor", stroke: "none" });
    } else if (name === "muse") {
      add("path", { d: "M12 2.4 12.9 4.5 15 5.4 12.9 6.3 12 8.4 11.1 6.3 9 5.4 11.1 4.5 12 2.4Z", fill: "currentColor", stroke: "none" });
      add("path", { d: "M4.5 20v-6.5a3.75 3.75 0 0 1 7.5 0V20" });
      add("path", { d: "M12 13.5a3.75 3.75 0 0 1 7.5 0V20" });
    } else if (name === "dot") {
      add("circle", { cx: "12", cy: "12", r: "8.5" });
      add("circle", { cx: "12", cy: "12", r: "3.4", fill: "currentColor", stroke: "none" });
      add("circle", { cx: "18.6", cy: "5.4", r: "1.5", fill: "currentColor", stroke: "none" });
    } else if (name === "agent") {
      add("path", { d: "M12 2.5 20 7v10l-8 4.5L4 17V7l8-4.5Z" });
      add("path", { d: "M12 8.2 13.4 10.6 15.8 12l-2.4 1.4L12 15.8l-1.4-2.4L8.2 12l2.4-1.4L12 8.2Z" });
    } else if (name === "globe") {
      add("circle", { cx: "12", cy: "12", r: "9" });
      add("path", { d: "M3 12h18" });
      add("path", { d: "M12 3a14 14 0 0 1 0 18 14 14 0 0 1 0-18z" });
    } else if (name === "lock") {
      add("rect", { x: "4", y: "11", width: "16", height: "10", rx: "2" });
      add("path", { d: "M8 11V7a4 4 0 0 1 8 0v4" });
    } else if (name === "shield") {
      add("path", { d: "M12 3l7 3v6c0 4.5-3 7.5-7 9-4-1.5-7-4.5-7-9V6l7-3z" });
      add("path", { d: "m9 12 2 2 4-4" });
    } else if (name === "migrate") {
      add("path", { d: "M5 12h14" });
      add("path", { d: "m13 6 6 6-6 6" });
    } else if (name === "download") {
      add("path", { d: "M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" });
      add("polyline", { points: "7 10 12 15 17 10" });
      add("line", { x1: "12", y1: "15", x2: "12", y2: "3" });
    } else if (name === "undo") {
      add("path", { d: "M3 7v6h6" });
      add("path", { d: "M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13" });
    } else if (name === "eye") {
      add("path", { d: "M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7z" });
      add("circle", { cx: "12", cy: "12", r: "3" });
    }
    return svg;
  }

  function plural(n, one, many) {
    return String(n) + " " + (n === 1 ? one : many);
  }

  function formatInventory(item) {
    var parts = ["Instructions"];
    if (item.notes_count > 0) parts.push(plural(item.notes_count, "note", "notes"));
    if (item.skills_count > 0) parts.push(plural(item.skills_count, "skill", "skills"));
    if (item.routines_count > 0) parts.push(plural(item.routines_count, "routine", "routines"));
    if (item.mcp_count > 0) parts.push(plural(item.mcp_count, "MCP server", "MCP servers"));
    return parts.join(" · ");
  }

  function providerDisplayName(id) {
    if (id === "openbot") return "OpenBot";
    if (id === "grokbot") return "GrokBot";
    if (id === "muse") return "Muse";
    if (id === "dot") return "Dot";
    return id || "Agent";
  }

  function targetDisplayName(id) {
    if (id === "openbot") return "Another OpenBot";
    if (id === "grokbot") return "GrokBot";
    if (id === "muse") return "Muse";
    if (id === "dot") return "Dot";
    if (id === "mixtape-global") return "Mixtape Global";
    return id || "Destination";
  }

  function postJSON(url, bodyObj) {
    return fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Content-Type": "application/json",
        "Accept": "application/json",
        "X-Mixtape-CSRF": readCSRF()
      },
      body: JSON.stringify(bodyObj)
    }).then(function (resp) {
      return resp.text().then(function (txt) {
        var data = null;
        try { data = txt ? JSON.parse(txt) : null; } catch (_e) { data = null; }
        if (!resp.ok) {
          var msg = (data && data.error) ? data.error : (txt || "Request failed.");
          var err = new Error(String(msg).trim());
          err.status = resp.status;
          throw err;
        }
        return data || {};
      });
    });
  }

  // -------------------------------------------------------------------------
  // Flow 1A: Discovery Card Interactive Enhancer
  // -------------------------------------------------------------------------
  function syncDiscoveryForm(form) {
    var checks = form.querySelectorAll("[data-discover-check]");
    var total = checks.length;
    var selected = 0;
    for (var i = 0; i < checks.length; i++) {
      var cb = checks[i];
      var row = cb.closest("[data-picker-row]");
      if (cb.checked) {
        selected++;
        if (row) row.classList.add("checked");
      } else {
        if (row) row.classList.remove("checked");
      }
    }
    var summary = form.querySelector("[data-discover-summary]");
    if (summary) {
      clearChildren(summary);
      summary.appendChild(el("strong", "", String(selected)));
      summary.appendChild(document.createTextNode(" of " + String(total) + " selected"));
    }
    var selBtn = form.querySelector("[data-discover-select-all]");
    if (selBtn) {
      selBtn.hidden = false;
      selBtn.textContent = selected === total ? "Select none" : "Select all";
    }
    var cancelBtn = form.querySelector("[data-discover-cancel]");
    if (cancelBtn) {
      cancelBtn.hidden = false;
    }
    var submitBtn = form.querySelector("[data-discover-import]");
    if (submitBtn) {
      submitBtn.disabled = selected === 0;
      submitBtn.textContent = selected > 0 ? "Import selected (" + String(selected) + ")" : "Import selected";
    }
  }

  function initDiscoveryCards() {
    var forms = document.querySelectorAll("[data-discovery-form]");
    for (var i = 0; i < forms.length; i++) {
      syncDiscoveryForm(forms[i]);
    }
  }

  // -------------------------------------------------------------------------
  // Flow 1B: Direct Platform Sign-In Modal
  // -------------------------------------------------------------------------
  var signInState = {
    open: false,
    step: "credentials", // "credentials" | "loading" | "pick"
    provider: "grokbot",
    endpoint: "",
    allowTailnet: false,
    useExistingKey: false,
    secretKey: "",
    showToken: false,
    error: "",
    discovered: [],
    selectedMap: {},
    secretSaved: false
  };

  function getSignInModal() {
    return document.querySelector("[data-signin-modal]");
  }

  function getKeystoreKeys(modal) {
    if (!modal) return [];
    var raw = (modal.getAttribute("data-keystore-keys") || "").trim();
    if (!raw) return [];
    return raw.split(",").filter(Boolean);
  }

  function openSignInModal() {
    var modal = getSignInModal();
    if (!modal) return false;
    signInState = {
      open: true,
      step: "credentials",
      provider: "grokbot",
      endpoint: "",
      allowTailnet: false,
      useExistingKey: false,
      secretKey: "",
      showToken: false,
      error: "",
      discovered: [],
      selectedMap: {},
      secretSaved: false
    };
    modal.hidden = false;
    renderSignInModal();
    var urlInput = modal.querySelector("#signin-modal-url");
    if (urlInput) urlInput.focus();
    return true;
  }

  function closeSignInModal() {
    var modal = getSignInModal();
    if (modal) {
      var tokenInput = modal.querySelector("#signin-modal-token");
      if (tokenInput) tokenInput.value = "";
      var body = modal.querySelector("[data-signin-body]");
      var foot = modal.querySelector("[data-signin-foot]");
      if (body) body.replaceChildren();
      if (foot) foot.replaceChildren();
      modal.hidden = true;
    }
    signInState.open = false;
    signInState.discovered = [];
    signInState.selectedMap = {};
    signInState.error = "";
    signInState.secretKey = "";
    signInState.endpoint = "";
  }

  function renderSignInModal() {
    var modal = getSignInModal();
    if (!modal || !signInState.open) return;
    var body = modal.querySelector("[data-signin-body]");
    var foot = modal.querySelector("[data-signin-foot]");
    if (!body || !foot) return;

    var prevToken = "";
    var existingTokenInput = modal.querySelector("#signin-modal-token");
    if (existingTokenInput) prevToken = existingTokenInput.value;

    clearChildren(body);
    clearChildren(foot);

    if (signInState.step === "credentials") {
      if (signInState.error) {
        var errBox = el("div", "marginalia warn-note agent-form-error", signInState.error);
        errBox.setAttribute("role", "alert");
        body.appendChild(errBox);
      }

      // Platform cards
      var platWrap = el("div", "agent-modal-group");
      platWrap.appendChild(el("div", "agent-modal-label", "Choose a platform"));
      var platGrid = el("div", "card-grid-3");
      var platforms = [
        { id: "openbot", name: "OpenBot", desc: "Self-hosted agents on your network" },
        { id: "grokbot", name: "GrokBot", desc: "Fast team & workflow agents" },
        { id: "muse", name: "Muse", desc: "Creative & research workspaces" }
      ];
      for (var i = 0; i < platforms.length; i++) {
        (function (p) {
          var card = el("button", "choice-card");
          card.type = "button";
          card.setAttribute("aria-pressed", signInState.provider === p.id ? "true" : "false");
          card.setAttribute("data-signin-platform", p.id);
          var head = el("span", "choice-card-head");
          var ico = el("span", "choice-card-ico agent-prov-ico-" + p.id);
          ico.appendChild(svgIcon(p.id, 16));
          head.appendChild(ico);
          head.appendChild(el("span", "", p.name));
          card.appendChild(head);
          card.appendChild(el("span", "choice-card-desc", p.desc));
          card.addEventListener("click", function () {
            signInState.provider = p.id;
            signInState.error = "";
            renderSignInModal();
          });
          platGrid.appendChild(card);
        })(platforms[i]);
      }
      platWrap.appendChild(platGrid);
      body.appendChild(platWrap);

      // Server URL
      var urlLabel = el("label", "agent-field");
      urlLabel.appendChild(el("span", "agent-field-label", "Server URL"));
      var urlInput = el("input", "agent-input mono");
      urlInput.id = "signin-modal-url";
      urlInput.type = "url";
      urlInput.value = signInState.endpoint;
      urlInput.placeholder = "https://" + signInState.provider + ".example.internal";
      urlInput.autocomplete = "off";
      urlInput.spellcheck = false;
      urlInput.addEventListener("input", function () {
        signInState.endpoint = urlInput.value;
        var cont = foot.querySelector("[data-signin-continue]");
        if (cont) cont.disabled = !signInState.endpoint.trim();
      });
      urlLabel.appendChild(urlInput);
      body.appendChild(urlLabel);

      // Allow Tailscale IP toggle
      var tailLabel = el("label", "agent-checkbox-row");
      var tailCb = el("input");
      tailCb.type = "checkbox";
      tailCb.checked = signInState.allowTailnet;
      tailCb.addEventListener("change", function () {
        signInState.allowTailnet = tailCb.checked;
      });
      var tailCopy = el("span", "agent-checkbox-copy");
      tailCopy.appendChild(el("span", "agent-checkbox-title", "Allow Tailscale IP (http://)"));
      tailCopy.appendChild(el("span", "agent-field-hint", "Permits cleartext http:// strictly on Tailscale 100.64.0.0/10 or ULA addresses."));
      tailLabel.appendChild(tailCb);
      tailLabel.appendChild(tailCopy);
      body.appendChild(tailLabel);

      // Credential source: write-only sign-in token OR existing keystore key
      var keystoreKeys = getKeystoreKeys(modal);
      if (keystoreKeys.length > 0) {
        var modeRow = el("div", "mode-row");
        modeRow.appendChild(el("span", "agent-field-label", "Authentication"));
        var seg = el("div", "segmented");
        seg.setAttribute("role", "group");
        seg.setAttribute("aria-label", "Credential source");
        var btnNew = el("button", "", "New sign-in token");
        btnNew.type = "button";
        btnNew.setAttribute("aria-pressed", !signInState.useExistingKey ? "true" : "false");
        btnNew.addEventListener("click", function () {
          signInState.useExistingKey = false;
          signInState.secretKey = "";
          renderSignInModal();
        });
        var btnExist = el("button", "", "Existing Hub key");
        btnExist.type = "button";
        btnExist.setAttribute("aria-pressed", signInState.useExistingKey ? "true" : "false");
        btnExist.addEventListener("click", function () {
          signInState.useExistingKey = true;
          if (!signInState.secretKey && keystoreKeys.length > 0) {
            signInState.secretKey = keystoreKeys[0];
          }
          renderSignInModal();
        });
        seg.appendChild(btnNew);
        seg.appendChild(btnExist);
        modeRow.appendChild(seg);
        body.appendChild(modeRow);
      }

      if (signInState.useExistingKey && keystoreKeys.length > 0) {
        var ksLabel = el("label", "agent-field");
        ksLabel.appendChild(el("span", "agent-field-label", "Hub keystore key"));
        var sel = el("select", "agent-input mono");
        for (var k = 0; k < keystoreKeys.length; k++) {
          var opt = el("option", "", keystoreKeys[k]);
          opt.value = keystoreKeys[k];
          if (keystoreKeys[k] === signInState.secretKey) opt.selected = true;
          sel.appendChild(opt);
        }
        sel.addEventListener("change", function () {
          signInState.secretKey = sel.value;
        });
        ksLabel.appendChild(sel);
        body.appendChild(ksLabel);
      } else {
        var tokLabel = el("label", "agent-field");
        tokLabel.appendChild(el("span", "agent-field-label", "Sign-in token (write-only)"));
        var tokGroup = el("div", "input-group");
        var tokInput = el("input", "agent-input mono");
        tokInput.id = "signin-modal-token";
        tokInput.type = signInState.showToken ? "text" : "password";
        tokInput.value = prevToken;
        tokInput.placeholder = "Paste your sign-in token (optional for open endpoints)";
        tokInput.autocomplete = "new-password";
        tokInput.spellcheck = false;
        var eyeBtn = el("button", "icon-button");
        eyeBtn.type = "button";
        eyeBtn.setAttribute("aria-label", signInState.showToken ? "Hide token" : "Show token");
        eyeBtn.appendChild(svgIcon("eye", 15));
        eyeBtn.addEventListener("click", function () {
          signInState.showToken = !signInState.showToken;
          tokInput.type = signInState.showToken ? "text" : "password";
          eyeBtn.setAttribute("aria-label", signInState.showToken ? "Hide token" : "Show token");
        });
        tokGroup.appendChild(tokInput);
        tokGroup.appendChild(eyeBtn);
        tokLabel.appendChild(tokGroup);
        body.appendChild(tokLabel);
      }

      // Privacy callout
      var priv = el("div", "privacy-note");
      priv.appendChild(svgIcon("lock", 14));
      priv.appendChild(el("span", "", "Stored encrypted on your Hub — never written to git"));
      body.appendChild(priv);

      // Collapsible Advanced / CLI
      var cliSnippet = modal.getAttribute("data-cli-snippet") || "";
      if (cliSnippet) {
        var det = el("details", "cli-disclosure agent-cli-disclosure");
        det.appendChild(el("summary", "", "Advanced / CLI"));
        var cliBox = el("div", "agent-cli-box");
        cliBox.appendChild(el("pre", "mono agent-cli-pre", cliSnippet));
        det.appendChild(cliBox);
        body.appendChild(det);
      }

      // Footer
      var cancelBtn = el("button", "button-plain", "Cancel");
      cancelBtn.type = "button";
      cancelBtn.addEventListener("click", closeSignInModal);
      foot.appendChild(cancelBtn);

      var right = el("div", "modal-foot-right");
      var manualLink = el("a", "button-plain button-small", "Manual connect");
      manualLink.href = "/agents?connect=1#connect-agent";
      right.appendChild(manualLink);

      var contBtn = el("button", "button-ink", "Continue");
      contBtn.type = "button";
      contBtn.setAttribute("data-signin-continue", "1");
      contBtn.disabled = !signInState.endpoint.trim();
      contBtn.addEventListener("click", runSignInProbe);
      right.appendChild(contBtn);
      foot.appendChild(right);
    } else if (signInState.step === "loading") {
      var box = el("div", "fetch-box");
      var spin = el("div", "spinner");
      spin.setAttribute("aria-hidden", "true");
      box.appendChild(spin);
      box.appendChild(el("div", "fetch-title", "Signing in to " + providerDisplayName(signInState.provider) + "…"));
      box.appendChild(el("div", "mono muted", signInState.endpoint));
      body.appendChild(box);

      var cancelLoad = el("button", "button-plain", "Cancel");
      cancelLoad.type = "button";
      cancelLoad.addEventListener("click", closeSignInModal);
      foot.appendChild(cancelLoad);
    } else if (signInState.step === "pick") {
      if (signInState.error) {
        var pickErr = el("div", "marginalia warn-note agent-form-error", signInState.error);
        pickErr.setAttribute("role", "alert");
        body.appendChild(pickErr);
      }
      var headRow = el("div", "agent-signin-pick-head");
      var headLeft = el("div");
      headLeft.appendChild(el("div", "agent-pick-title", "Which agents do you want to import?"));
      var hostText = signInState.endpoint.replace(/^https?:\/\//, "").replace(/\/.*$/, "");
      headLeft.appendChild(el("div", "agent-pick-sub", "Found " + plural(signInState.discovered.length, "agent", "agents") + " on " + hostText));
      headRow.appendChild(headLeft);
      headRow.appendChild(el("span", "badge agent-prov-" + signInState.provider, providerDisplayName(signInState.provider)));
      body.appendChild(headRow);

      if (signInState.secretKey) {
        var keyNote = el("div", "privacy-note");
        keyNote.appendChild(svgIcon("lock", 14));
        keyNote.appendChild(el("span", "", (signInState.secretSaved ? "Token saved encrypted on Hub as " : "Using Hub keystore key ") + signInState.secretKey));
        body.appendChild(keyNote);
      }

      var list = el("ul", "picker-list picker-list-flush");
      var selectedCount = 0;
      for (var d = 0; d < signInState.discovered.length; d++) {
        (function (item, idx) {
          var isChecked = !!signInState.selectedMap[idx];
          if (isChecked) selectedCount++;
          var li = el("li");
          var lbl = el("label", "picker-row" + (isChecked ? " checked" : ""));
          var cb = el("input");
          cb.type = "checkbox";
          cb.checked = isChecked;
          cb.addEventListener("change", function () {
            signInState.selectedMap[idx] = cb.checked;
            renderSignInModal();
          });
          var info = el("span", "picker-info");
          var nameLine = el("span", "picker-name-line");
          nameLine.appendChild(el("span", "picker-name", item.display_name || item.suggested_slug || "Agent"));
          if (item.role) {
            nameLine.appendChild(el("span", "badge badge-muted", item.role));
          }
          info.appendChild(nameLine);
          info.appendChild(el("span", "picker-counts", formatInventory(item)));
          lbl.appendChild(cb);
          lbl.appendChild(info);
          li.appendChild(lbl);
          list.appendChild(li);
        })(signInState.discovered[d], d);
      }
      body.appendChild(list);

      var backBtn = el("button", "button-plain", "Back");
      backBtn.type = "button";
      backBtn.addEventListener("click", function () {
        signInState.step = "credentials";
        signInState.error = "";
        renderSignInModal();
      });
      foot.appendChild(backBtn);

      var pickRight = el("div", "modal-foot-right");
      var importBtn = el("button", "button-ink", selectedCount > 0 ? "Import selected (" + String(selectedCount) + ")" : "Import selected");
      importBtn.type = "button";
      importBtn.disabled = selectedCount === 0;
      importBtn.addEventListener("click", runSignInImport);
      pickRight.appendChild(importBtn);
      foot.appendChild(pickRight);
    }
  }

  function runSignInProbe() {
    var modal = getSignInModal();
    if (!modal) return;
    var endpoint = signInState.endpoint.trim();
    if (!endpoint) {
      signInState.error = "Enter a Server URL first.";
      renderSignInModal();
      return;
    }
    var payload = {
      provider: signInState.provider,
      endpoint: endpoint,
      allow_tailnet: signInState.allowTailnet
    };
    if (signInState.useExistingKey && signInState.secretKey) {
      payload.secret_key = signInState.secretKey;
    } else {
      var tokInput = modal.querySelector("#signin-modal-token");
      if (tokInput && tokInput.value) {
        payload.secret_value = tokInput.value;
        tokInput.value = "";
      }
    }

    signInState.error = "";
    signInState.step = "loading";
    renderSignInModal();

    postJSON("/agents/signin/probe", payload).then(function (data) {
      if (!signInState.open) return;
      signInState.endpoint = data.endpoint || endpoint;
      signInState.provider = data.provider || signInState.provider;
      signInState.secretKey = data.secret_key || "";
      signInState.secretSaved = !!data.secret_saved;
      signInState.discovered = Array.isArray(data.discovered) ? data.discovered : [];
      signInState.selectedMap = {};
      for (var i = 0; i < signInState.discovered.length; i++) {
        signInState.selectedMap[i] = true;
      }
      if (signInState.discovered.length === 0) {
        signInState.step = "credentials";
        signInState.error = "Connected to server, but no agents were returned.";
        renderSignInModal();
        return;
      }
      signInState.step = "pick";
      renderSignInModal();
    }).catch(function (err) {
      if (!signInState.open) return;
      signInState.step = "credentials";
      signInState.error = err.message || "Could not connect to server.";
      renderSignInModal();
    });
  }

  function runSignInImport() {
    var chosen = [];
    for (var i = 0; i < signInState.discovered.length; i++) {
      if (!signInState.selectedMap[i]) continue;
      var item = signInState.discovered[i];
      chosen.push({
        display_name: item.display_name || item.suggested_slug || "Agent",
        external_id: item.external_id || "",
        machine: item.machine || "",
        role: item.role || ""
      });
    }
    if (chosen.length === 0) return;

    signInState.error = "";
    signInState.step = "loading";
    renderSignInModal();

    postJSON("/agents/signin/import", {
      provider: signInState.provider,
      endpoint: signInState.endpoint,
      allow_tailnet: signInState.allowTailnet,
      secret_key: signInState.secretKey,
      agents: chosen
    }).then(function (data) {
      closeSignInModal();
      window.location.assign(data.redirect || "/agents");
    }).catch(function (err) {
      signInState.step = "pick";
      signInState.error = err.message || "Failed to import selected agents.";
      renderSignInModal();
    });
  }

  // -------------------------------------------------------------------------
  // Flow 3: Guided 3-Step Cross-Platform Migration Wizard Modal
  // -------------------------------------------------------------------------
  var migState = {
    open: false,
    step: 1, // 1 | 2 | 3 | "migrating" | "done"
    source: null,
    destination: "grokbot",
    mode: "copy",
    include: {
      instructions: true,
      skills: true,
      memory: true,
      routines: true,
      mcp: true
    },
    preview: null,
    previewLoading: false,
    previewError: "",
    previewSeq: 0,
    error: "",
    result: null
  };

  function getMigrateModal() {
    return document.querySelector("[data-migrate-modal]");
  }

  function openMigrateModal(trigger) {
    var modal = getMigrateModal();
    if (!modal || !trigger) return false;
    var slug = trigger.getAttribute("data-open-migrate") || "";
    if (!slug) return false;
    var provID = trigger.getAttribute("data-agent-provider-id") || "openbot";
    migState = {
      open: true,
      step: 1,
      source: {
        slug: slug,
        name: trigger.getAttribute("data-agent-name") || slug,
        provider: trigger.getAttribute("data-agent-provider") || providerDisplayName(provID),
        providerID: provID,
        machine: trigger.getAttribute("data-agent-machine") || "Hub",
        inventory: trigger.getAttribute("data-agent-inventory") || "",
        notes: parseInt(trigger.getAttribute("data-agent-notes") || "0", 10) || 0,
        skills: parseInt(trigger.getAttribute("data-agent-skills") || "0", 10) || 0,
        routines: parseInt(trigger.getAttribute("data-agent-routines") || "0", 10) || 0,
        mcp: parseInt(trigger.getAttribute("data-agent-mcp") || "0", 10) || 0
      },
      destination: provID === "grokbot" ? "muse" : "grokbot",
      mode: "copy",
      include: {
        instructions: true,
        skills: true,
        memory: true,
        routines: true,
        mcp: true
      },
      preview: null,
      previewLoading: false,
      previewError: "",
      previewSeq: 0,
      error: "",
      result: null
    };
    modal.hidden = false;
    renderMigrateModal();
    return true;
  }

  function closeMigrateModal() {
    var modal = getMigrateModal();
    if (modal) {
      var stepper = modal.querySelector("[data-migrate-stepper]");
      var body = modal.querySelector("[data-migrate-body]");
      var foot = modal.querySelector("[data-migrate-foot]");
      if (stepper) stepper.replaceChildren();
      if (body) body.replaceChildren();
      if (foot) foot.replaceChildren();
      modal.hidden = true;
    }
    migState.open = false;
    migState.source = null;
    migState.preview = null;
    migState.result = null;
    migState.previewError = "";
    migState.error = "";
  }

  function selectedCategoriesQuery() {
    var cats = [];
    if (migState.include.instructions) cats.push("instructions");
    if (migState.include.skills) cats.push("skills");
    if (migState.include.memory) cats.push("memory");
    if (migState.include.routines) cats.push("routines");
    if (migState.include.mcp) cats.push("mcp");
    return cats;
  }

  function fetchMigrationPreview() {
    if (!migState.open || !migState.source) return;
    var cats = selectedCategoriesQuery();
    if (cats.length === 0) {
      migState.preview = null;
      migState.previewLoading = false;
      migState.previewError = "";
      renderMigrateModal();
      return;
    }
    var seq = ++migState.previewSeq;
    migState.previewLoading = true;
    migState.previewError = "";
    renderMigrateModal();

    postJSON("/agents/" + encodeURIComponent(migState.source.slug) + "/migrate/preview", {
      target: { kind: migState.destination },
      mode: migState.mode,
      categories: migState.include
    }).then(function (data) {
      if (!migState.open || seq !== migState.previewSeq) return;
      migState.previewLoading = false;
      migState.preview = data;
      renderMigrateModal();
    }).catch(function (err) {
      if (!migState.open || seq !== migState.previewSeq) return;
      migState.previewLoading = false;
      migState.preview = null;
      migState.previewError = err.message || "Could not compute compatibility preview.";
      renderMigrateModal();
    });
  }

  function renderMigrateModal() {
    var modal = getMigrateModal();
    if (!modal || !migState.open || !migState.source) return;
    var stepper = modal.querySelector("[data-migrate-stepper]");
    var body = modal.querySelector("[data-migrate-body]");
    var foot = modal.querySelector("[data-migrate-foot]");
    if (!stepper || !body || !foot) return;

    clearChildren(stepper);
    clearChildren(body);
    clearChildren(foot);

    var stepNum = typeof migState.step === "number" ? migState.step : 3;
    var steps = [
      { n: 1, label: "Source & target" },
      { n: 2, label: "Carry over" },
      { n: 3, label: "Migrate" }
    ];
    for (var s = 0; s < steps.length; s++) {
      var done = migState.step === "done" || stepNum > steps[s].n;
      var active = typeof migState.step === "number" && stepNum === steps[s].n;
      var item = el("div", "step-item" + (done ? " done" : "") + (active ? " active" : ""));
      item.appendChild(el("span", "step-num", done ? "✓" : String(steps[s].n)));
      item.appendChild(el("span", "step-label", steps[s].label));
      stepper.appendChild(item);
    }

    var src = migState.source;

    if (migState.step === 1) {
      // Source summary strip
      var srcWrap = el("div", "agent-modal-group");
      srcWrap.appendChild(el("div", "agent-modal-label", "Source agent"));
      var strip = el("div", "source-strip");
      var node = el("div", "transfer-node");
      var nameRow = el("div", "transfer-name-row");
      nameRow.appendChild(el("span", "transfer-name", src.name));
      nameRow.appendChild(el("span", "badge agent-prov-" + src.providerID, src.provider));
      if (src.machine) nameRow.appendChild(el("span", "mono muted", src.machine));
      node.appendChild(nameRow);
      if (src.inventory) node.appendChild(el("div", "transfer-sub", src.inventory));
      strip.appendChild(node);
      srcWrap.appendChild(strip);
      body.appendChild(srcWrap);

      // 2x2 Destination cards
      var destWrap = el("div", "agent-modal-group");
      destWrap.appendChild(el("div", "agent-modal-label", "Choose destination"));
      var grid = el("div", "card-grid-2");
      var dests = [
        { id: "grokbot", title: "GrokBot", desc: "Copy into a GrokBot workspace", icon: "grokbot" },
        { id: "muse", title: "Muse", desc: "Copy into a Muse workspace", icon: "muse" },
        { id: "openbot", title: "Another OpenBot", desc: "Clone into a new OpenBot workspace", icon: "openbot" },
        { id: "dot", title: "Dot (OpenAI)", desc: "Prepare workspace for Dot over MCP", icon: "dot" },
        { id: "mixtape-global", title: "Mixtape Global", desc: "Share with Claude, Codex & Antigravity", icon: "globe" }
      ];
      for (var d = 0; d < dests.length; d++) {
        (function (opt) {
          var card = el("button", "choice-card");
          card.type = "button";
          card.setAttribute("aria-pressed", migState.destination === opt.id ? "true" : "false");
          card.setAttribute("data-migrate-dest", opt.id);
          var head = el("span", "choice-card-head");
          var ico = el("span", "choice-card-ico" + (opt.icon !== "globe" ? " agent-prov-ico-" + opt.icon : ""));
          ico.appendChild(svgIcon(opt.icon, 16));
          head.appendChild(ico);
          head.appendChild(el("span", "", opt.title));
          card.appendChild(head);
          card.appendChild(el("span", "choice-card-desc", opt.desc));
          card.addEventListener("click", function () {
            migState.destination = opt.id;
            migState.preview = null;
            renderMigrateModal();
          });
          grid.appendChild(card);
        })(dests[d]);
      }
      destWrap.appendChild(grid);
      body.appendChild(destWrap);

      // Copy vs Move
      var modeRow = el("div", "mode-row");
      modeRow.appendChild(el("span", "agent-field-label", "Keep original active?"));
      var seg = el("div", "segmented");
      seg.setAttribute("role", "group");
      seg.setAttribute("aria-label", "Migration mode");
      var copyBtn = el("button", "", "Copy (keep original)");
      copyBtn.type = "button";
      copyBtn.setAttribute("aria-pressed", migState.mode === "copy" ? "true" : "false");
      copyBtn.addEventListener("click", function () {
        migState.mode = "copy";
        renderMigrateModal();
      });
      var moveBtn = el("button", "", "Move (pause original)");
      moveBtn.type = "button";
      moveBtn.setAttribute("aria-pressed", migState.mode === "move" ? "true" : "false");
      moveBtn.addEventListener("click", function () {
        migState.mode = "move";
        renderMigrateModal();
      });
      seg.appendChild(copyBtn);
      seg.appendChild(moveBtn);
      modeRow.appendChild(seg);
      body.appendChild(modeRow);

      var cancelBtn = el("button", "button-plain", "Cancel");
      cancelBtn.type = "button";
      cancelBtn.addEventListener("click", closeMigrateModal);
      foot.appendChild(cancelBtn);

      var footRight = el("div", "modal-foot-right");
      var nextBtn = el("button", "button-ink", "Next: Choose what to carry over");
      nextBtn.type = "button";
      nextBtn.addEventListener("click", function () {
        migState.step = 2;
        fetchMigrationPreview();
      });
      footRight.appendChild(nextBtn);
      foot.appendChild(footRight);
    } else if (migState.step === 2) {
      var catWrap = el("div", "agent-modal-group");
      catWrap.appendChild(el("div", "agent-modal-label", "What should carry over to " + targetDisplayName(migState.destination) + "?"));
      var catGrid = el("ul", "compat-checks-grid");
      var categories = [
        { key: "instructions", label: "Instructions & identity", desc: "Persona, core rules, and operating tone" },
        { key: "skills", label: "Skills", desc: plural(src.skills, "reusable skill", "reusable skills") },
        { key: "memory", label: "Memory", desc: plural(src.notes, "curated note", "curated notes") },
        { key: "routines", label: "Routines & schedules", desc: plural(src.routines, "recurring routine", "recurring routines") },
        { key: "mcp", label: "MCP servers", desc: plural(src.mcp, "connected server", "connected servers") }
      ];
      for (var c = 0; c < categories.length; c++) {
        (function (cat) {
          var checked = !!migState.include[cat.key];
          var li = el("li");
          var lbl = el("label", "picker-row" + (checked ? " checked" : ""));
          var cb = el("input");
          cb.type = "checkbox";
          cb.checked = checked;
          cb.addEventListener("change", function () {
            migState.include[cat.key] = cb.checked;
            fetchMigrationPreview();
          });
          var info = el("span", "picker-info");
          info.appendChild(el("span", "picker-name picker-name-sm", cat.label));
          info.appendChild(el("span", "picker-counts picker-counts-sm", cat.desc));
          lbl.appendChild(cb);
          lbl.appendChild(info);
          li.appendChild(lbl);
          catGrid.appendChild(li);
        })(categories[c]);
      }
      catWrap.appendChild(catGrid);
      body.appendChild(catWrap);

      // Compatibility preview panel
      var panel = el("div", "compat-panel");
      panel.setAttribute("aria-live", "polite");
      var pHead = el("div", "compat-head");
      pHead.appendChild(el("span", "compat-title", "Compatibility preview"));
      var p = migState.preview;
      var summaryTxt = "";
      if (migState.previewLoading) {
        summaryTxt = "Calculating…";
      } else if (p) {
        summaryTxt = String(p.file_count || 0) + " files · " + String(p.exact_count || 0) + " exact · " + String(p.adapted_count || 0) + " adapted · " + String(p.relink_count || 0) + " to re-link";
      }
      pHead.appendChild(el("span", "compat-summary", summaryTxt));
      panel.appendChild(pHead);

      var hasSecretBlocks = false;
      if (migState.previewLoading) {
        var loadBox = el("div", "compat-empty", "Checking compatibility and scanning for secrets…");
        panel.appendChild(loadBox);
      } else if (migState.previewError) {
        var pe = el("div", "marginalia warn-note compat-alert", migState.previewError);
        pe.setAttribute("role", "alert");
        panel.appendChild(pe);
      } else if (selectedCategoriesQuery().length === 0) {
        panel.appendChild(el("div", "compat-empty", "Select at least one category above to preview transfer compatibility."));
      } else if (p) {
        var secretBlocks = Array.isArray(p.secret_blocks) ? p.secret_blocks : [];
        if (secretBlocks.length > 0) {
          hasSecretBlocks = true;
          var sbAlert = el("div", "marginalia warn-note compat-alert", "Migration blocked: secret-shaped content detected in " + secretBlocks.join(", ") + ". Remove secrets before migrating.");
          sbAlert.setAttribute("role", "alert");
          panel.appendChild(sbAlert);
        }

        var bucketsWrap = el("div", "compat-buckets");
        var items = Array.isArray(p.compatibility) ? p.compatibility : [];
        var exactItems = [];
        var adaptedItems = [];
        var relinkItems = [];
        for (var j = 0; j < items.length; j++) {
          if (items[j].bucket === "exact") exactItems.push(items[j]);
          else if (items[j].bucket === "adapted") adaptedItems.push(items[j]);
          else if (items[j].bucket === "relink") relinkItems.push(items[j]);
        }

        function appendBucket(badgeClass, title, subtitle, listItems) {
          if (listItems.length === 0) return;
          var b = el("div", "compat-bucket");
          var bh = el("div", "compat-bucket-head");
          bh.appendChild(el("span", badgeClass, title + " · " + String(listItems.length)));
          bh.appendChild(el("span", "compat-bucket-sub", subtitle));
          b.appendChild(bh);
          var ul = el("ul", "compat-list");
          for (var u = 0; u < listItems.length; u++) {
            var txt = listItems[u].summary || listItems[u].rel_path || listItems[u].category;
            if (listItems[u].detail) txt += " — " + listItems[u].detail;
            ul.appendChild(el("li", "", txt));
          }
          b.appendChild(ul);
          bucketsWrap.appendChild(b);
        }

        appendBucket("badge agent-badge-ok", "Exact transfer", "Ready as-is", exactItems);
        appendBucket("badge", "Adapted automatically", "Converted for " + targetDisplayName(migState.destination), adaptedItems);
        appendBucket("badge badge-warn", "Needs quick re-link", "Confirm after transfer", relinkItems);

        if (bucketsWrap.childNodes.length === 0) {
          bucketsWrap.appendChild(el("div", "compat-empty", "No transferable files in the selected categories yet."));
        }
        panel.appendChild(bucketsWrap);
      }
      body.appendChild(panel);

      var back1 = el("button", "button-plain", "Back");
      back1.type = "button";
      back1.addEventListener("click", function () {
        migState.step = 1;
        renderMigrateModal();
      });
      foot.appendChild(back1);

      var r2 = el("div", "modal-foot-right");
      var next3 = el("button", "button-ink", "Next: Review & migrate");
      next3.type = "button";
      next3.disabled = migState.previewLoading || !p || hasSecretBlocks || selectedCategoriesQuery().length === 0 || (p && (p.file_count || 0) === 0);
      next3.addEventListener("click", function () {
        migState.step = 3;
        migState.error = "";
        renderMigrateModal();
      });
      r2.appendChild(next3);
      foot.appendChild(r2);
    } else if (migState.step === 3) {
      if (migState.error) {
        var mErr = el("div", "marginalia warn-note agent-form-error", migState.error);
        mErr.setAttribute("role", "alert");
        body.appendChild(mErr);
      }
      var preview = migState.preview || {};

      // Visual transfer strip
      var tStrip = el("div", "transfer-strip");
      var srcNode = el("div", "transfer-node");
      srcNode.appendChild(el("span", "transfer-kicker", "Source"));
      srcNode.appendChild(el("span", "transfer-name", src.name));
      srcNode.appendChild(el("span", "transfer-sub", src.provider + (src.machine ? " · " + src.machine : "")));
      var arrow = el("div", "transfer-arrow");
      arrow.appendChild(svgIcon("migrate", 15));
      var dstNode = el("div", "transfer-node");
      dstNode.appendChild(el("span", "transfer-kicker", "Destination"));
      dstNode.appendChild(el("span", "transfer-name", targetDisplayName(migState.destination)));
      var dstSub = migState.destination === "mixtape-global"
        ? "Claude, Codex & Antigravity"
        : ((preview.target && preview.target.slug) ? "workspaces/" + preview.target.slug + "/" : targetDisplayName(migState.destination));
      dstNode.appendChild(el("span", "transfer-sub", dstSub));
      tStrip.appendChild(srcNode);
      tStrip.appendChild(arrow);
      tStrip.appendChild(dstNode);
      body.appendChild(tStrip);

      // Summary counts
      var sumPanel = el("div", "compat-panel");
      var sumHead = el("div", "compat-head");
      sumHead.appendChild(el("span", "compat-title", "Transfer summary"));
      sumHead.appendChild(el("span", "compat-summary", migState.mode === "copy" ? "Copy (original stays active)" : "Move (original paused after transfer)"));
      sumPanel.appendChild(sumHead);
      var sumBadges = el("div", "compat-summary-badges");
      sumBadges.appendChild(el("span", "badge agent-badge-ok", String(preview.exact_count || 0) + " Exact transfer"));
      sumBadges.appendChild(el("span", "badge", String(preview.adapted_count || 0) + " Adapted automatically"));
      if ((preview.relink_count || 0) > 0) {
        sumBadges.appendChild(el("span", "badge badge-warn", String(preview.relink_count) + " Quick re-link"));
      }
      sumPanel.appendChild(sumBadges);
      body.appendChild(sumPanel);

      // Git backup reassurance
      var backupNote = el("div", "privacy-note privacy-note-start");
      backupNote.appendChild(svgIcon("shield", 15));
      var bnCopy = el("div");
      bnCopy.appendChild(el("div", "privacy-note-title", "Automatic git backup saved before transfer"));
      bnCopy.appendChild(el("div", "privacy-note-sub", "A restore point is recorded automatically on your Hub. You can roll back anytime in one click, and private sign-in tokens are never copied into git."));
      backupNote.appendChild(bnCopy);
      body.appendChild(backupNote);

      // Footer
      var back2 = el("button", "button-plain", "Back");
      back2.type = "button";
      back2.addEventListener("click", function () {
        migState.step = 2;
        renderMigrateModal();
      });
      foot.appendChild(back2);

      var r3 = el("div", "modal-foot-right");
      var catsParam = selectedCategoriesQuery().join(",");
      var exportLink = el("a", "button-plain");
      exportLink.href = "/agents/" + encodeURIComponent(src.slug) + "/bundle.zip" + (catsParam ? "?categories=" + encodeURIComponent(catsParam) : "");
      exportLink.setAttribute("download", src.slug + "-bundle.zip");
      exportLink.appendChild(svgIcon("download", 14));
      exportLink.appendChild(el("span", "", "Export portable bundle"));
      r3.appendChild(exportLink);

      var runBtn = el("button", "button-ink");
      runBtn.type = "button";
      runBtn.appendChild(svgIcon("migrate", 14));
      runBtn.appendChild(el("span", "", "Migrate agent"));
      runBtn.addEventListener("click", runAgentMigration);
      r3.appendChild(runBtn);
      foot.appendChild(r3);
    } else if (migState.step === "migrating") {
      var mBox = el("div", "fetch-box");
      var mSpin = el("div", "spinner");
      mSpin.setAttribute("aria-hidden", "true");
      mBox.appendChild(mSpin);
      mBox.appendChild(el("div", "fetch-title", "Saving git backup & migrating " + src.name + "…"));
      mBox.appendChild(el("div", "muted", "Converting formats for " + targetDisplayName(migState.destination)));
      body.appendChild(mBox);
    } else if (migState.step === "done" && migState.result) {
      var res = migState.result;
      if (migState.error) {
        var uErr = el("div", "marginalia warn-note agent-form-error", migState.error);
        uErr.setAttribute("role", "alert");
        body.appendChild(uErr);
      }
      var doneBanner = el("div", "agent-import-banner");
      var doneMain = el("div", "agent-banner-main");
      doneMain.appendChild(el("strong", "agent-banner-title", src.name + " migrated to " + targetDisplayName(migState.destination)));
      var undoShort = res.undo_sha ? String(res.undo_sha).slice(0, 10) : "";
      doneMain.appendChild(el("span", "agent-banner-sub", undoShort ? "Restore point " + undoShort + " saved in git. Roll back anytime in one click." : "Automatic git backup saved before transfer."));
      doneBanner.appendChild(doneMain);
      body.appendChild(doneBanner);

      var resPanel = el("div", "compat-panel");
      var resHead = el("div", "compat-head");
      resHead.appendChild(el("span", "compat-title", "What transferred"));
      resHead.appendChild(el("span", "compat-summary", plural(res.file_count || 0, "file", "files") + " committed"));
      resPanel.appendChild(resHead);
      var resBadges = el("div", "compat-summary-badges");
      resBadges.appendChild(el("span", "badge agent-badge-ok", String(res.exact_count || 0) + " exact"));
      resBadges.appendChild(el("span", "badge", String(res.adapted_count || 0) + " adapted automatically"));
      if ((res.relink_count || 0) > 0) {
        resBadges.appendChild(el("span", "badge badge-warn", String(res.relink_count) + " waiting for quick re-link"));
      }
      resPanel.appendChild(resBadges);
      body.appendChild(resPanel);

      var undoBtn = el("button", "button-plain");
      undoBtn.type = "button";
      undoBtn.appendChild(svgIcon("undo", 14));
      undoBtn.appendChild(el("span", "", "Undo migration"));
      undoBtn.addEventListener("click", runMigrationUndo);
      foot.appendChild(undoBtn);

      var doneRight = el("div", "modal-foot-right");
      if (res.target_href) {
        var openNew = el("a", "button-ink", "Open migrated agent");
        openNew.href = res.target_href;
        doneRight.appendChild(openNew);
      } else {
        var closeDone = el("button", "button-ink", "Done");
        closeDone.type = "button";
        closeDone.addEventListener("click", function () {
          closeMigrateModal();
          window.location.reload();
        });
        doneRight.appendChild(closeDone);
      }
      foot.appendChild(doneRight);
    }
  }

  function runAgentMigration() {
    if (!migState.source) return;
    migState.error = "";
    migState.step = "migrating";
    renderMigrateModal();

    var payload = {
      target: { kind: migState.destination },
      mode: migState.mode,
      categories: migState.include,
      plan_hash: migState.preview ? (migState.preview.plan_hash || "") : ""
    };
    postJSON("/agents/" + encodeURIComponent(migState.source.slug) + "/migrate", payload).then(function (data) {
      if (!migState.open) return;
      migState.result = data;
      migState.step = "done";
      renderMigrateModal();
    }).catch(function (err) {
      if (!migState.open) return;
      migState.step = 3;
      migState.error = err.message || "Migration failed.";
      renderMigrateModal();
    });
  }

  function runMigrationUndo() {
    if (!migState.source) return;
    migState.error = "";
    postJSON("/agents/" + encodeURIComponent(migState.source.slug) + "/migrate/undo", {}).then(function (data) {
      closeMigrateModal();
      window.location.assign(data.redirect || ("/agents/" + encodeURIComponent(migState.source.slug) + "?undone=1"));
    }).catch(function (err) {
      migState.error = err.message || "Could not undo migration.";
      renderMigrateModal();
    });
  }

  // -------------------------------------------------------------------------
  // Flow 4: PlanHash-Bound Push Preview & Confirm Modal
  // -------------------------------------------------------------------------
  var pushState = {
    open: false,
    step: "loading", // "loading" | "preview" | "pushing" | "done" | "error"
    previewUrl: "",
    execUrl: "",
    slug: "",
    name: "",
    data: null,
    result: null,
    error: ""
  };

  function getPushModal() {
    return document.querySelector("[data-push-modal]");
  }

  function openPushModal() {
    var modal = getPushModal();
    if (!modal) return false;
    var previewUrl = modal.getAttribute("data-push-preview-url") || "";
    var execUrl = modal.getAttribute("data-push-exec-url") || "";
    if (!previewUrl || !execUrl) return false;
    pushState = {
      open: true,
      step: "loading",
      previewUrl: previewUrl,
      execUrl: execUrl,
      slug: modal.getAttribute("data-agent-slug") || "",
      name: modal.getAttribute("data-agent-name") || "Agent",
      data: null,
      result: null,
      error: ""
    };
    modal.hidden = false;
    renderPushModal();

    postJSON(previewUrl, {}).then(function (data) {
      if (!pushState.open) return;
      pushState.data = data;
      pushState.step = "preview";
      renderPushModal();
    }).catch(function (err) {
      if (!pushState.open) return;
      pushState.error = err.message || "Could not load changes to review.";
      pushState.step = "error";
      renderPushModal();
    });
    return true;
  }

  function closePushModal() {
    var modal = getPushModal();
    if (modal) {
      var body = modal.querySelector("[data-push-body]");
      var foot = modal.querySelector("[data-push-foot]");
      if (body) body.replaceChildren();
      if (foot) foot.replaceChildren();
      modal.hidden = true;
    }
    pushState.open = false;
    pushState.data = null;
    pushState.result = null;
    pushState.error = "";
  }

  function renderPushModal() {
    var modal = getPushModal();
    if (!modal || !pushState.open) return;
    var body = modal.querySelector("[data-push-body]");
    var foot = modal.querySelector("[data-push-foot]");
    if (!body || !foot) return;

    clearChildren(body);
    clearChildren(foot);

    if (pushState.step === "loading") {
      var box = el("div", "fetch-box");
      var spin = el("div", "spinner");
      spin.setAttribute("aria-hidden", "true");
      box.appendChild(spin);
      box.appendChild(el("div", "fetch-title", "Checking changes for " + pushState.name + "…"));
      box.appendChild(el("div", "muted", "Checking conflicts, scanning for secrets, and binding PlanHash"));
      body.appendChild(box);

      var cancelLoad = el("button", "button-plain", "Cancel");
      cancelLoad.type = "button";
      cancelLoad.addEventListener("click", closePushModal);
      foot.appendChild(cancelLoad);
      return;
    }

    if (pushState.step === "error") {
      var errBox = el("div", "marginalia warn-note agent-form-error", pushState.error || "Could not check changes.");
      errBox.setAttribute("role", "alert");
      body.appendChild(errBox);

      var closeErr = el("button", "button-plain", "Close");
      closeErr.type = "button";
      closeErr.addEventListener("click", closePushModal);
      foot.appendChild(closeErr);
      return;
    }

    if (pushState.step === "pushing") {
      var pBox = el("div", "fetch-box");
      var pSpin = el("div", "spinner");
      pSpin.setAttribute("aria-hidden", "true");
      pBox.appendChild(pSpin);
      pBox.appendChild(el("div", "fetch-title", "Sending changes to " + pushState.name + "…"));
      pBox.appendChild(el("div", "mono muted", pushState.data && pushState.data.plan_hash ? ("PlanHash " + String(pushState.data.plan_hash).slice(0, 16)) : ""));
      body.appendChild(pBox);
      return;
    }

    if (pushState.step === "done" && pushState.result) {
      var res = pushState.result;
      var doneBanner = el("div", "agent-import-banner");
      var doneMain = el("div", "agent-banner-main");
      doneMain.appendChild(el("strong", "agent-banner-title", res.queued ? "Push queued for paired machine" : "Push completed"));
      doneMain.appendChild(el("span", "agent-banner-sub", res.message || ("Pushed " + plural(res.pushed || 0, "file", "files") + ".")));
      doneBanner.appendChild(doneMain);
      body.appendChild(doneBanner);

      var doneBtn = el("button", "button-ink", "Done");
      doneBtn.type = "button";
      doneBtn.addEventListener("click", function () {
        closePushModal();
        if (res.redirect) window.location.assign(res.redirect);
        else window.location.reload();
      });
      var doneRight = el("div", "modal-foot-right");
      doneRight.appendChild(doneBtn);
      foot.appendChild(doneRight);
      return;
    }

    var d = pushState.data || {};
    if (pushState.error) {
      var execErr = el("div", "marginalia warn-note agent-form-error", pushState.error);
      execErr.setAttribute("role", "alert");
      body.appendChild(execErr);
    }

    // Header summary: transport + PlanHash
    var metaRow = el("div", "source-strip");
    var leftMeta = el("div", "transfer-node");
    leftMeta.appendChild(el("span", "transfer-kicker", "Target"));
    leftMeta.appendChild(el("span", "transfer-name", pushState.name));
    leftMeta.appendChild(el("span", "transfer-sub", d.transport === "remote" ? "Direct remote push (If-Match guarded)" : "Paired-machine push queue (dual consent + 15-min TTL)"));
    metaRow.appendChild(leftMeta);
    if (d.plan_hash) {
      var hashBadge = el("span", "badge badge-muted mono agent-plan-hash", "PlanHash " + String(d.plan_hash).slice(0, 16));
      hashBadge.setAttribute("data-push-plan-hash", String(d.plan_hash));
      metaRow.appendChild(hashBadge);
    }
    body.appendChild(metaRow);

    if (d.reason) {
      var reasonBox = el("div", "marginalia warn-note", d.reason);
      reasonBox.setAttribute("role", "alert");
      body.appendChild(reasonBox);
    }

    var secretBlocks = Array.isArray(d.secret_blocks) ? d.secret_blocks : [];
    if (secretBlocks.length > 0) {
      var sb = el("div", "marginalia warn-note", "Push blocked: secret-shaped content detected in " + secretBlocks.join(", ") + ".");
      sb.setAttribute("role", "alert");
      body.appendChild(sb);
    }

    var warnings = Array.isArray(d.warnings) ? d.warnings : [];
    for (var wIdx = 0; wIdx < warnings.length; wIdx++) {
      var warnBox = el("div", "marginalia", String(warnings[wIdx]));
      warnBox.setAttribute("role", "status");
      body.appendChild(warnBox);
    }

    var items = Array.isArray(d.items) ? d.items : [];
    var panel = el("div", "compat-panel");
    var pHead = el("div", "compat-head");
    pHead.appendChild(el("span", "compat-title", "Outgoing Markdown files"));
    pHead.appendChild(el("span", "compat-summary", plural(items.length, "file", "files")));
    panel.appendChild(pHead);

    if (items.length === 0) {
      panel.appendChild(el("div", "compat-empty", "Everything is already in sync — no local edits waiting to push."));
    } else {
      var list = el("ul", "agent-push-file-list");
      for (var i = 0; i < items.length; i++) {
        var it = items[i];
        var li = el("li", "agent-push-file-item");
        var left = el("div", "agent-push-file-main");
        left.appendChild(el("span", "mono", it.rel_path || ""));
        if (Array.isArray(it.flags) && it.flags.length > 0) {
          left.appendChild(el("span", "badge badge-warn", plural(it.flags.length, "flag", "flags")));
        }
        li.appendChild(left);
        var shaShort = it.sha256 ? String(it.sha256).slice(0, 12) : "";
        var bytesLabel = typeof it.bytes === "number" ? (String(it.bytes) + " B") : "";
        li.appendChild(el("span", "muted mono", [bytesLabel, shaShort].filter(Boolean).join(" · ")));
        list.appendChild(li);
      }
      panel.appendChild(list);
    }
    body.appendChild(panel);

    var safety = el("div", "privacy-note");
    safety.appendChild(svgIcon("shield", 14));
    safety.appendChild(el("span", "", "Secret detector re-runs before write. Confirmation is pinned to this exact PlanHash."));
    body.appendChild(safety);

    var cancelBtn = el("button", "button-plain", "Cancel");
    cancelBtn.type = "button";
    cancelBtn.addEventListener("click", closePushModal);
    foot.appendChild(cancelBtn);

    var footRight = el("div", "modal-foot-right");
    var confirmBtn = el("button", "button-ink", items.length > 0 ? "Send changes" : "Nothing to send");
    confirmBtn.type = "button";
    confirmBtn.setAttribute("data-push-confirm", "1");
    confirmBtn.disabled = !d.can_execute || items.length === 0 || !d.plan_hash;
    confirmBtn.addEventListener("click", runAgentPushExecute);
    footRight.appendChild(confirmBtn);
    foot.appendChild(footRight);
  }

  function runAgentPushExecute() {
    if (!pushState.data || !pushState.data.plan_hash) return;
    pushState.error = "";
    pushState.step = "pushing";
    renderPushModal();

    postJSON(pushState.execUrl, {
      plan_hash: pushState.data.plan_hash
    }).then(function (res) {
      if (!pushState.open) return;
      pushState.result = res;
      pushState.step = "done";
      renderPushModal();
    }).catch(function (err) {
      if (!pushState.open) return;
      pushState.step = "preview";
      pushState.error = err.message || "Push failed.";
      renderPushModal();
    });
  }

  // -------------------------------------------------------------------------
  // Connect Agent Form: Dot MCP panel toggle & live prompt sync
  // -------------------------------------------------------------------------
  function buildDotPrompt(slug, displayName) {
    var s = (slug || "").trim() || "dot-main";
    var dn = (displayName || "").trim();
    var nameClause = dn ? (" with display_name " + JSON.stringify(dn)) : "";
    return "Back up my Dot workspace to Mixtape by calling backup_agent_workspace with slug " +
      JSON.stringify(s) + nameClause +
      ". Include INSTRUCTIONS.md, memory/*.md notes, routines/*.md summaries, skills.md, and mcp-servers.md. Never include API keys, tokens, passwords, or private keys.";
  }

  function syncConnectFormProvider(form) {
    if (!form) return;
    var checked = form.querySelector('input[data-connect-provider]:checked');
    if (!checked) return;
    var isDot = checked.value === "dot";
    var dotPanel = form.querySelector("[data-connect-dot-panel]");
    var pullFields = form.querySelector("[data-connect-pull-fields]");
    if (dotPanel) dotPanel.hidden = !isDot;
    if (pullFields) pullFields.hidden = isDot;
    var slugIn = form.querySelector("[data-connect-slug]");
    var nameIn = form.querySelector("[data-connect-display-name]");
    if (slugIn) slugIn.placeholder = isDot ? "dot-main" : "openbot-ops";
    if (nameIn) nameIn.placeholder = isDot ? "Dot · Personal" : "OpenBot · Ops";
    var submitBtn = form.querySelector("[data-connect-submit]");
    if (submitBtn) submitBtn.textContent = isDot ? "Register Dot workspace" : "Connect agent";
    syncDotPrompt(form);
  }

  function syncDotPrompt(form) {
    if (!form) return;
    var pre = form.querySelector("[data-dot-prompt-pre]");
    var copyBtn = form.querySelector("[data-dot-prompt-copy]");
    if (!pre && !copyBtn) return;
    var slugIn = form.querySelector("[data-connect-slug]");
    var nameIn = form.querySelector("[data-connect-display-name]");
    var prompt = buildDotPrompt(slugIn ? slugIn.value : "", nameIn ? nameIn.value : "");
    if (pre) pre.textContent = prompt;
    if (copyBtn) copyBtn.setAttribute("data-copy", prompt);
  }

  function initConnectForm() {
    var form = document.querySelector("#connect-agent form");
    if (form) syncConnectFormProvider(form);
  }

  // -------------------------------------------------------------------------
  // Delegated Event Handlers (survive live-refresh DOM swaps)
  // -------------------------------------------------------------------------
  document.addEventListener("change", function (ev) {
    var provRadio = ev.target && ev.target.closest ? ev.target.closest("[data-connect-provider]") : null;
    if (provRadio) {
      syncConnectFormProvider(provRadio.closest("form"));
      return;
    }
    var cb = ev.target && ev.target.closest ? ev.target.closest("[data-discover-check]") : null;
    if (cb) {
      var form = cb.closest("[data-discovery-form]");
      if (form) syncDiscoveryForm(form);
      return;
    }
    var skillCb = ev.target && ev.target.closest ? ev.target.closest("[data-skill-picker-check]") : null;
    if (skillCb) {
      var skillRow = skillCb.closest("[data-skill-picker-row]");
      if (skillRow) {
        if (skillCb.checked) skillRow.classList.add("checked");
        else skillRow.classList.remove("checked");
      }
    }
  });

  document.addEventListener("input", function (ev) {
    var t = ev.target;
    if (!t || !t.matches) return;
    if (t.matches("[data-connect-slug], [data-connect-display-name]")) {
      syncDotPrompt(t.closest("form"));
    }
  });

  document.addEventListener("click", function (ev) {
    var target = ev.target;
    if (!target || !target.closest) return;

    var selAll = target.closest("[data-discover-select-all]");
    if (selAll) {
      var form = selAll.closest("[data-discovery-form]");
      if (form) {
        var checks = form.querySelectorAll("[data-discover-check]");
        var allChecked = true;
        for (var i = 0; i < checks.length; i++) {
          if (!checks[i].checked) { allChecked = false; break; }
        }
        for (var j = 0; j < checks.length; j++) {
          checks[j].checked = !allChecked;
        }
        syncDiscoveryForm(form);
      }
      return;
    }

    var cancelDisc = target.closest("[data-discover-cancel]");
    if (cancelDisc) {
      var details = cancelDisc.closest("[data-discovery-card]");
      if (details) details.open = false;
      return;
    }

    var openSignIn = target.closest("[data-open-signin]");
    if (openSignIn) {
      if (openSignInModal()) {
        ev.preventDefault();
      }
      return;
    }

    var openMig = target.closest("[data-open-migrate]");
    if (openMig) {
      if (openMigrateModal(openMig)) {
        ev.preventDefault();
      }
      return;
    }

    var openPush = target.closest("[data-open-push-modal]");
    if (openPush && !openPush.disabled) {
      if (openPushModal()) {
        ev.preventDefault();
      }
      return;
    }

    var closeModal = target.closest("[data-modal-close]");
    if (closeModal) {
      if (closeModal.closest("[data-signin-modal]")) closeSignInModal();
      if (closeModal.closest("[data-migrate-modal]")) closeMigrateModal();
      if (closeModal.closest("[data-push-modal]")) closePushModal();
      return;
    }

    if (target.matches && target.matches("[data-signin-modal]")) {
      closeSignInModal();
      return;
    }
    if (target.matches && target.matches("[data-migrate-modal]")) {
      closeMigrateModal();
      return;
    }
    if (target.matches && target.matches("[data-push-modal]")) {
      closePushModal();
      return;
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape") {
      if (signInState.open) closeSignInModal();
      if (migState.open) closeMigrateModal();
      if (pushState.open) closePushModal();
    }
  });

  function onAgentsPjax() {
    closeSignInModal();
    closeMigrateModal();
    closePushModal();
    initDiscoveryCards();
    initConnectForm();
  }

  function initAgentsPage() {
    initDiscoveryCards();
    initConnectForm();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initAgentsPage);
  } else {
    initAgentsPage();
  }
  document.addEventListener("mixtape:pjax", onAgentsPjax);
})();
