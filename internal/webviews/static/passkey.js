// Passkey ceremonies for Mixtape: enrol, sign in, and send changes to the machines. Talks
// JSON to /auth/* and /send/*; webauthn-rs encodes binary fields as base64url strings,
// browsers want ArrayBuffers.
(function () {
  if (window.mixtapePasskey) return;
  window.mixtapePasskey = true;
  function toBuf(b64) {
    var s = b64.replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var bin = atob(s), out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }
  function toB64(buf) {
    var bytes = new Uint8Array(buf), s = "";
    for (var i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
    return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }
  // In Mixtape Desktop and Mixtape iOS, newer builds inject a top-frame native passkey bridge
  // (window.__MIXTAPE_NATIVE_PASSKEY__) over scoped native IPC so passkey taps work
  // directly in-app. When no local app passkey is enrolled yet, the bridge rejects without
  // prompting (err.mixtapeNoLocalPasskey === true) and sign-in/confirmations fall back
  // seamlessly to the browser hand-off (in-app Safari sheet on iOS, system browser on Desktop).
  var isIOSApp = /\bMixtapeIOS\//.test(navigator.userAgent);
  var inApp = /\bMixtape(?:Desktop|IOS)\//.test(navigator.userAgent);
  var appDisplayName = isIOSApp ? "Mixtape iOS" : "Mixtape Desktop";
  var defaultPasskeyName = isIOSApp ? "Mixtape iPhone" : "Mixtape Desktop";
  function hasNativePasskey() {
    return !!(window.__MIXTAPE_NATIVE_PASSKEY__ && window.__MIXTAPE_NATIVE_PASSKEY__.available);
  }
  function notifyHandoffDone() {
    try {
      var api = window.__MIXTAPE_NATIVE_PASSKEY__;
      if (api && typeof api.onHandoffDone === "function") api.onHandoffDone();
    } catch (_) {}
  }
  function canTap() { return !!window.PublicKeyCredential && (!inApp || hasNativePasskey()); }
  function isNoLocalPasskey(err) { return !!(err && err.mixtapeNoLocalPasskey === true); }
  function isCancelled(err) {
    return !!(err && !isNoLocalPasskey(err) && (err.name === "NotAllowedError" || err.name === "AbortError"));
  }
  function showNoTap(el) {
    if (!el) return;
    el.hidden = false;
    if (!inApp) {
      el.textContent = "This browser can't use passkeys.";
      return;
    }
    el.textContent = "Passkeys only work in your browser. ";
    var link = document.createElement("a");
    link.href = location.href;
    link.target = "_blank";
    link.rel = "noopener";
    link.className = "link-cap";
    link.textContent = "Open this page in your browser";
    el.append(link, " to finish.");
  }
  function showNoLocalPasskey(el, reason) {
    if (!el) return;
    el.hidden = false;
    if (reason) {
      el.textContent = reason + " ";
      var openInBrowser = document.createElement("a");
      openInBrowser.href = location.pathname.indexOf("/send/review/") === 0 ? "/settings#updates" : location.href;
      openInBrowser.target = "_blank";
      openInBrowser.rel = "noopener";
      openInBrowser.className = "link-cap";
      openInBrowser.textContent = "Open in your browser";
      el.append(openInBrowser, " to finish.");
      return;
    }
    el.textContent = "No passkey is saved in this app yet. ";
    var add = document.createElement("a");
    add.href = location.pathname === "/settings" ? "#passkeys" : "/settings#passkeys";
    add.className = "link-cap";
    add.textContent = "Add this app as a passkey";
    var open = document.createElement("a");
    open.href = location.href;
    open.target = "_blank";
    open.rel = "noopener";
    open.className = "link-cap";
    open.textContent = "open in your browser";
    el.append(add, " or ", open, " to finish.");
  }
  function csrf() {
    var m = document.querySelector('meta[name="mixtape-csrf"]');
    return m ? m.content : "";
  }
  async function post(url, body) {
    var res = await fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "Accept": "application/json", "X-Mixtape-CSRF": csrf() },
      body: JSON.stringify(body)
    });
    if (!res.ok) {
      var text = (await res.text()).trim();
      try { text = JSON.parse(text).error || text; } catch (e) {}
      throw new Error(text || "Something went wrong.");
    }
    return res.json();
  }

  // Asks the authenticator to sign a server challenge; the answer in webauthn-rs's form.
  async function assertion(pk) {
    pk.challenge = toBuf(pk.challenge);
    (pk.allowCredentials || []).forEach(function (c) { c.id = toBuf(c.id); });
    var cred = await navigator.credentials.get({ publicKey: pk });
    return {
      id: cred.id,
      rawId: toB64(cred.rawId),
      type: cred.type,
      extensions: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
      response: {
        authenticatorData: toB64(cred.response.authenticatorData),
        clientDataJSON: toB64(cred.response.clientDataJSON),
        signature: toB64(cred.response.signature),
        userHandle: cred.response.userHandle ? toB64(cred.response.userHandle) : null
      }
    };
  }

  // A passkey confirmation for one sensitive action; if the owner already verified within
  // the configured verification window, /auth/confirm/start returns the single-use grant directly.
  async function confirmAction(action) {
    var start = await post("/auth/confirm/start", { action: action });
    if (start.grant) return start.grant;
    var credential = await assertion(start.options.publicKey);
    var done = await post("/auth/confirm/finish", { flow: start.flow, credential: credential });
    return done.grant;
  }

  // Confirms a sensitive action with a passkey; inside Mixtape Desktop with native
  // passkeys, tries the local passkey first and falls back seamlessly to the browser
  // hand-off when no local Desktop passkey is enrolled yet.
  async function confirmWithFallback(container, button, action) {
    try {
      return await confirmAction(action);
    } catch (e) {
      if (hasNativePasskey() && isNoLocalPasskey(e)) {
        return confirmHandOff(container, button, action);
      }
      throw e;
    }
  }

  async function enrol(box, button) {
    var oldHandoff = box.querySelector("[data-handoff]");
    if (oldHandoff) oldHandoff.remove();
    var token = box.querySelector('[name="token"]');
    var name = box.querySelector('[name="name"]');
    var grant = "";
    if (box.dataset.confirm) {
      grant = await confirmWithFallback(box, button, box.dataset.confirm);
      if (!grant) return;
    }
    var start = await post("/auth/enrol/start", { token: token ? token.value : "", name: name ? name.value : "", grant: grant });
    var pk = start.options.publicKey;
    pk.challenge = toBuf(pk.challenge);
    pk.user.id = toBuf(pk.user.id);
    (pk.excludeCredentials || []).forEach(function (c) { c.id = toBuf(c.id); });
    var cred = await navigator.credentials.create({ publicKey: pk });
    var enrolled = await post("/auth/enrol/finish", {
      flow: start.flow,
      credential: {
        id: cred.id,
        rawId: toB64(cred.rawId),
        type: cred.type,
        extensions: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
        response: {
          attestationObject: toB64(cred.response.attestationObject),
          clientDataJSON: toB64(cred.response.clientDataJSON),
          transports: cred.response.getTransports ? cred.response.getTransports() : undefined
        }
      }
    });
    // A new owner checks the passkey once more: that tap signs in and turns on background
    // sync for good (decision 0108). Closing the prompt leaves it for Home to offer.
    if (enrolled.verify) {
      try { await signInTo(enrolled.next); } catch (e) {}
    }
    location.assign(enrolled.next);
  }

  // One passkey tap: signs in, and turns on background sync when it isn't on yet.
  async function signInTo(next) {
    var start = await post("/auth/signin/start", { next: next || "/" });
    var credential = await assertion(start.options.publicKey);
    return post("/auth/signin/finish", { flow: start.flow, credential: credential });
  }

  // The app's sign-in: the owner approves its code with a passkey in their browser, and
  // the app's page waits for the hub to say so.
  async function handOff(box) {
    var start = await post("/auth/app/start", { next: box.dataset.next || "/" });
    var line = box.querySelector("[data-handoff]");
    if (!line) {
      line = document.createElement("p");
      line.className = "signin-lede";
      line.setAttribute("role", "status");
      line.setAttribute("data-handoff", "");
      box.insertBefore(line, box.querySelector("[data-error]"));
    }
    line.textContent = "Approve in your browser. It should show ";
    var code = document.createElement("b");
    code.className = "mono";
    code.textContent = start.code;
    var again = document.createElement("a");
    again.href = start.approve;
    again.target = "_blank";
    again.rel = "noopener";
    again.className = "link-cap";
    again.textContent = "Open it again";
    line.append(code, ". ", again);
    window.open(start.approve, "_blank");
    var until = Date.now() + 5 * 60 * 1000;
    while (Date.now() < until) {
      await new Promise(function (r) { setTimeout(r, 1500); });
      var polled = await post("/auth/app/poll", { poll: start.poll });
      if (polled.next) {
        notifyHandoffDone();
        return location.assign(polled.next);
      }
    }
    throw new Error("That sign-in expired. Try again.");
  }

  // Desktop app hand-off for any form[data-confirm]: explains inline why a browser tap is
  // needed, lets the owner open the dedicated confirmation page (or cancel), and resolves
  // with the single-use grant once approved there.
  async function confirmHandOff(form, button, action) {
    var start = await post("/auth/app/confirm/start", { action: action });
    if (start.grant) return start.grant;
    var old = form.querySelector("[data-handoff]");
    if (old) old.remove();
    var err = form.querySelector("[data-error]");
    if (err) err.hidden = true;
    var line = document.createElement("p");
    line.className = "signin-hint";
    line.setAttribute("role", "status");
    line.setAttribute("data-handoff", "");
    var cancelled = false;
    var wake = null;
    var code = document.createElement("code");
    code.className = "mono";
    code.textContent = start.code;
    var open = document.createElement("a");
    open.href = start.approve;
    open.target = "_blank";
    open.rel = "noopener";
    open.className = "button-plain button-sm";
    open.textContent = "Confirm in browser";
    var cancel = document.createElement("button");
    cancel.type = "button";
    cancel.className = "button-plain button-sm";
    cancel.textContent = "Cancel";
    cancel.addEventListener("click", function () {
      cancelled = true;
      line.remove();
      if (button) button.disabled = false;
      if (wake) wake();
    });
    var note = document.createElement("span");
    note.textContent = "Needs a passkey tap in your browser (code ";
    note.append(code, "): ");
    line.append(note, open, " ", cancel);
    if (err && err.parentNode === form) form.insertBefore(line, err);
    else form.appendChild(line);
    var until = Date.now() + 5 * 60 * 1000;
    while (!cancelled && Date.now() < until) {
      await new Promise(function (r) {
        var t = setTimeout(function () { wake = null; r(); }, 1500);
        wake = function () { clearTimeout(t); wake = null; r(); };
      });
      if (cancelled) return null;
      var polled = await post("/auth/app/confirm/poll", { poll: start.poll });
      if (polled.grant) {
        line.remove();
        notifyHandoffDone();
        return polled.grant;
      }
    }
    if (cancelled) return null;
    line.remove();
    throw new Error("That confirmation expired. Try again.");
  }

  async function signIn(box) {
    if (inApp && !hasNativePasskey()) return handOff(box);
    try {
      var done = await signInTo(box.dataset.next || "/");
      location.assign(done.next);
    } catch (e) {
      if (hasNativePasskey() && isNoLocalPasskey(e)) return handOff(box);
      throw e;
    }
  }

  // Shows what the passkey is about to sign, next to the prompt.
  function say(where, text) {
    if (!where || !text) return;
    var line = where.querySelector("[data-sending]");
    if (!line) {
      line = document.createElement("p");
      line.className = "marginalia sending";
      line.setAttribute("role", "status");
      line.setAttribute("data-sending", "");
      var error = where.querySelector("[data-error]");
      var bar = where.querySelector(".editor-bar");
      if (error && error.parentNode === where) where.insertBefore(line, error);
      else if (bar) bar.after(line);
      else where.appendChild(line);
    }
    line.textContent = text;
  }

  // Sends saved changes to the machines: the passkey signs the update's digest
  // (decisions 0019, 0022). Resolves to where to go next; 'nothing' needs no tap, and
  // 'review' is the page to look at first (a hook or a trusted passkey changes). With
  // 'pending' it signs exactly the update that page showed.
  async function send(next, back, pending, where) {
    var opts = await post("/send/start", { next: next, back: back, pending: pending || "" });
    if (opts.nothing) return { nothing: true, next: opts.next, note: opts.note, message: opts.message };
    if (opts.review) return { review: opts.review };
    say(where, [opts.summary, opts.note].filter(Boolean).join(" — "));
    var cred;
    try {
      cred = await navigator.credentials.get({ publicKey: {
        challenge: toBuf(opts.challenge),
        rpId: opts.rpId,
        allowCredentials: opts.allowCredentials.map(function (c) { return { id: toBuf(c.id), type: c.type }; }),
        userVerification: opts.userVerification,
        timeout: opts.timeout
      } });
    } catch (e) {
      if (where) {
        var sending = where.querySelector("[data-sending]");
        if (sending) sending.remove();
      }
      if (opts.passkeyNote && isNoLocalPasskey(e)) {
        try {
          e.mixtapePasskeyNote = opts.passkeyNote;
        } catch (_) {
          var wrapped = new Error(opts.passkeyNote);
          wrapped.mixtapeNoLocalPasskey = true;
          wrapped.mixtapePasskeyNote = opts.passkeyNote;
          throw wrapped;
        }
      }
      throw e;
    }
    return post("/send/finish", {
      next: next,
      pending: opts.pending,
      credential: {
        credential_id: toB64(cred.rawId),
        authenticator_data: toB64(cred.response.authenticatorData),
        client_data_json: toB64(cred.response.clientDataJSON),
        signature: toB64(cred.response.signature)
      }
    });
  }

  // Background saves (optimistic.js) ask for the tap through this when the hub needs one.
  window.mixtapePasskeySend = send;

  // Background sync (decision 0108): one tap signs the delegation that lets the hub sync
  // every change on its own until the owner pauses it. Resolves once the hub holds it.
  async function unlockSync() {
    var opts = await post("/delegation/start", {});
    var cred = await navigator.credentials.get({ publicKey: {
      challenge: toBuf(opts.challenge),
      rpId: opts.rpId,
      allowCredentials: opts.allowCredentials.map(function (c) { return { id: toBuf(c.id), type: c.type }; }),
      userVerification: opts.userVerification,
      timeout: opts.timeout
    } });
    return post("/delegation/finish", {
      pending: opts.pending,
      credential: {
        credential_id: toB64(cred.rawId),
        authenticator_data: toB64(cred.response.authenticatorData),
        client_data_json: toB64(cred.response.clientDataJSON),
        signature: toB64(cred.response.signature)
      }
    });
  }

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-delegation-unlock]");
    if (!button) return;
    event.preventDefault();
    var box = button.closest("section") || document;
    var error = box.querySelector(".sync-error");
    var fail = function (message) {
      if (!error) return;
      error.textContent = message;
      error.hidden = false;
    };
    if (!canTap() || !window.fetch) {
      showNoTap(error);
      return;
    }
    if (error) error.hidden = true;
    button.disabled = true;
    // The page then shows sync on, and anything waiting already on its way.
    unlockSync().then(function () { location.reload(); }).catch(function (e) {
      button.disabled = false;
      if (hasNativePasskey() && isNoLocalPasskey(e)) {
        showNoLocalPasskey(error, e.mixtapePasskeyNote);
        return;
      }
      fail(isCancelled(e) ? "The passkey prompt was closed, so sync stays paused." : (e.message || String(e)));
    });
  });

  function withParam(url, key) {
    var u = new URL(url, location.href);
    u.searchParams.delete("notsent");
    u.searchParams.set(key, "1");
    return u.pathname + u.search + u.hash;
  }

  // A Send button: its box names where to go, else this page marked as sent.
  async function sendButton(box) {
    var here = location.pathname + location.search + location.hash;
    var done = await send(box.dataset.next || withParam(location.href, "sent"), box.dataset.back || here, box.dataset.pending, box);
    // Nothing new: say so here and send nothing.
    if (done.nothing) return say(box, [done.message, done.note].filter(Boolean).join(" "));
    location.assign(done.review || done.next);
  }

  // Shows why a change was refused inside its form and lets the owner try again.
  function refused(form, button, message) {
    var note = form.querySelector("[data-error]");
    if (!note) {
      note = document.createElement("p");
      note.className = "marginalia warn-note";
      note.setAttribute("role", "alert");
      note.setAttribute("data-error", "");
      form.insertBefore(note, form.firstChild);
    }
    note.hidden = false;
    note.textContent = message || "That didn't work; nothing changed.";
    if (button) button.disabled = false;
  }

  // Save sends: post the form, then send, with one passkey tap. A change refused with a
  // reason shows it in place; any other failure of the save falls back to a normal
  // submit, which shows the error page.
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form.matches("form[data-send-on-save]") || form.dataset.plain || !canTap() || !window.fetch) return;
    // A button that only shows something (the hook editor's Preview) posts the plain way.
    if (event.submitter && event.submitter.hasAttribute("data-no-send")) return;
    event.preventDefault();
    // A form with several actions (the Skills bulk bar and its group "All on/All off")
    // names them on its buttons; carry the pressed one, which FormData(form) and
    // form.submit() never include. Disabling a button doesn't change its name or value,
    // so the pressed one is the one disabled while the change is saved.
    var submitter = event.submitter;
    var button = submitter || form.querySelector('[type="submit"]');
    if (button) button.disabled = true;
    var plain = function () {
      form.dataset.plain = "1";
      if (submitter && submitter.name) {
        var carry = document.createElement("input");
        carry.type = "hidden";
        carry.name = submitter.name;
        carry.value = submitter.value;
        form.appendChild(carry);
      }
      form.submit();
    };
    var data = new FormData(form);
    if (submitter && submitter.name) data.append(submitter.name, submitter.value);
    // getAttribute, not form.action: a control named "action" (the bulk bar's buttons,
    // the confirm page's field) shadows the property and would post to "[object …]".
    fetch(form.getAttribute("action") || location.pathname, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Accept": "application/json" },
      body: new URLSearchParams(data)
    }).then(function (res) {
      var json = (res.headers.get("content-type") || "").includes("application/json");
      // A refused change answers {error}: show it here; posting again would retry it.
      if (!res.ok && json) return res.json().then(function (failed) { refused(form, button, failed.error); });
      if (!res.ok || !json) return plain();
      return res.json().then(function (saved) {
        if (!saved.send) return location.assign(saved.next);
        return send(withParam(saved.next, "sent"), withParam(saved.next, "notsent"), "", form)
          .then(function (done) { location.assign(done.review || done.next); })
          .catch(function () { location.assign(withParam(saved.next, "notsent")); });
      });
    }, plain);
  });

  // A form that changes who can act (remove a passkey, create a CLI token) first asks for
  // a fresh tap, then submits with the grant. In the desktop app, hands off to a dedicated
  // confirmation page in the browser and completes right here once approved.
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form.matches("form[data-confirm]") || form.dataset.confirmed) return;
    if (form.dataset.confirmAbove !== undefined) {
      var sel = form.querySelector('select[name="window"]');
      var next = sel ? Number(sel.value) : NaN;
      var above = Number(form.dataset.confirmAbove);
      if (Number.isFinite(next) && Number.isFinite(above) && next <= above) return;
    }
    event.preventDefault();
    var button = event.submitter || form.querySelector('[type="submit"]');
    if (!window.fetch) {
      refused(form, button, "This browser can't confirm with a passkey.");
      return;
    }
    if (!canTap()) {
      if (!inApp) {
        refused(form, button, "This browser can't use passkeys.");
        return;
      }
      if (button) button.disabled = true;
      confirmHandOff(form, button, form.dataset.confirm).then(function (grant) {
        if (!grant) return;
        form.querySelector('[name="grant"]').value = grant;
        form.dataset.confirmed = "1";
        form.submit();
      }).catch(function (e) {
        refused(form, button, e && e.message ? e.message : String(e));
      });
      return;
    }
    if (button) button.disabled = true;
    confirmWithFallback(form, button, form.dataset.confirm).then(function (grant) {
      if (!grant) return;
      form.querySelector('[name="grant"]').value = grant;
      form.dataset.confirmed = "1";
      form.submit();
    }).catch(function (e) {
      refused(form, button, isCancelled(e) ? "The passkey prompt was closed. Try again." : (e.message || String(e)));
    });
  });

  function backendLabel(backend) {
    if (backend === "ios-secure-enclave") return "Face ID / Touch ID";
    if (backend === "secure-enclave" || backend === "macos-touch-id") return "Touch ID";
    if (backend === "linux-polkit-helper" || backend === "linux-polkit") return "Fingerprint / Touch ID";
    if (backend === "encrypted-vault") return "encrypted unlock PIN";
    return "";
  }
  function isBiometricBackend(backend) {
    return backend === "ios-secure-enclave"
      || backend === "secure-enclave"
      || backend === "macos-touch-id"
      || backend === "linux-polkit-helper"
      || backend === "linux-polkit";
  }

  // On older Desktop builds without native passkeys, the sign-in button says where the tap happens.
  function nameSignIn() {
    if (!inApp || hasNativePasskey()) return;
    document.querySelectorAll('[data-passkey] [data-action="signin"]').forEach(function (b) {
      var icon = b.querySelector("svg");
      b.textContent = "";
      if (icon) b.append(icon, " ");
      b.append("Sign in through your browser");
    });
  }

  function renderDesktopPasskeyRow(box, api, st, keyIds) {
    if (!st || st.available === false) return;
    var existing = box.querySelector("[data-desktop-passkey]");
    if (existing) existing.remove();

    var hasCred = !!(st.hasCredential === true || (st.hasCredential === undefined && st.credentialCount > 0));
    var activeBackend = st.backend || api.backend || "";
    var credBackend = st.credentialBackend || (hasCred ? activeBackend : "");
    var activeLabel = backendLabel(activeBackend);
    var credLabel = backendLabel(credBackend);
    var canUpgrade = hasCred && credBackend === "encrypted-vault" && isBiometricBackend(activeBackend);
    var canInstallHelper = !!(st.canInstallLinuxHelper
      && activeBackend === "encrypted-vault"
      && typeof api.installLinuxHelper === "function");

    var row = document.createElement("div");
    row.className = "setting-row";
    var main = document.createElement("span");
    main.className = "row-main";
    var title = document.createElement("span");

    function triggerEnrol(defaultName) {
      var nameInput = box.querySelector('[name="name"]');
      if (nameInput) {
        if (!nameInput.value.trim()) nameInput.value = defaultName;
        nameInput.focus();
      }
      var enrolBtn = box.querySelector('[data-action="enrol"]');
      if (enrolBtn && !enrolBtn.disabled) enrolBtn.click();
    }

    function makeInstallHelperButton() {
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "button-plain button-small";
      btn.setAttribute("data-desktop-install-helper", "");
      btn.textContent = "Enable Fingerprint / Touch ID";
      btn.addEventListener("click", function () {
        var error = box.querySelector("[data-error]");
        if (error) error.hidden = true;
        btn.disabled = true;
        btn.textContent = "Enabling…";
        Promise.resolve().then(function () { return api.installLinuxHelper(); }).then(function (nextSt) {
          if (keyIds.length && typeof api.status === "function") {
            return api.status(keyIds).catch(function () { return nextSt; });
          }
          return nextSt;
        }).then(function (nextSt) {
          renderDesktopPasskeyRow(box, api, nextSt, keyIds);
        }).catch(function (e) {
          btn.disabled = false;
          btn.textContent = "Enable Fingerprint / Touch ID";
          if (error) {
            error.textContent = (e && e.message) ? e.message : "Couldn't enable Fingerprint / Touch ID.";
            error.hidden = false;
          }
        });
      });
      return btn;
    }

    if (canUpgrade) {
      row.setAttribute("data-desktop-passkey", "upgrade");
      title.className = "row-name";
      title.textContent = "This app's passkey uses a PIN";
      var upgradeDesc = document.createElement("span");
      upgradeDesc.className = "row-desc";
      upgradeDesc.textContent = "Switch to " + activeLabel + " for one-tap approvals, or remove the old PIN passkey above after switching.";
      main.append(title, upgradeDesc);
      var upgradeBtn = document.createElement("button");
      upgradeBtn.type = "button";
      upgradeBtn.className = "button-ink button-small";
      upgradeBtn.setAttribute("data-desktop-upgrade", "");
      upgradeBtn.textContent = "Switch to " + activeLabel;
      upgradeBtn.addEventListener("click", function () {
        triggerEnrol(defaultPasskeyName + " (" + activeLabel + ")");
      });
      row.append(main, upgradeBtn);
    } else if (hasCred) {
      row.setAttribute("data-desktop-passkey", "ready");
      title.className = "row-name plain";
      title.textContent = credLabel ? "This app has a passkey ready (" + credLabel + ")" : "This app has a passkey ready";
      main.appendChild(title);
      if (canInstallHelper) {
        var helperDesc = document.createElement("span");
        helperDesc.className = "row-desc";
        helperDesc.textContent = "Enable Fingerprint / Touch ID to unlock without typing a PIN.";
        main.appendChild(helperDesc);
        row.append(main, makeInstallHelperButton());
      } else {
        row.appendChild(main);
      }
    } else {
      row.setAttribute("data-desktop-passkey", "prompt");
      title.className = "row-name";
      title.textContent = appDisplayName + " passkey";
      var desc = document.createElement("span");
      desc.className = "row-desc";
      if (isBiometricBackend(activeBackend)) {
        desc.textContent = "Sign updates and changes right inside " + appDisplayName + " with " + activeLabel + ".";
      } else if (canInstallHelper) {
        desc.textContent = "Sign updates and changes right inside " + appDisplayName + ". Enable Fingerprint / Touch ID first, or add with a PIN.";
      } else {
        desc.textContent = "Sign updates and changes right inside " + appDisplayName + " without opening your browser.";
      }
      main.append(title, desc);
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "button-ink button-small";
      btn.setAttribute("data-desktop-enrol", "");
      btn.textContent = "Add this app as a passkey";
      btn.addEventListener("click", function () {
        triggerEnrol(defaultPasskeyName);
      });
      if (canInstallHelper) {
        var actions = document.createElement("span");
        actions.className = "row-actions";
        actions.append(makeInstallHelperButton(), btn);
        row.append(main, actions);
      } else {
        row.append(main, btn);
      }
    }

    var enrolBtn = box.querySelector('[data-action="enrol"]');
    var addRow = enrolBtn ? enrolBtn.closest(".setting-row") : null;
    if (addRow && addRow.parentNode === box) box.insertBefore(row, addRow);
    else box.appendChild(row);
  }

  // Inside Mixtape Desktop with native passkeys, Settings -> Passkeys shows a calm prompt
  // to enrol this app (or a quiet status / upgrade row once enrolled). Regular browsers see nothing.
  function initDesktopPasskeys() {
    if (!inApp || !hasNativePasskey()) return;
    var box = document.getElementById("passkeys");
    if (!box || box.querySelector("[data-desktop-passkey]")) return;
    var api = window.__MIXTAPE_NATIVE_PASSKEY__;
    if (!api || typeof api.status !== "function") return;
    var keyIds = [];
    box.querySelectorAll("[data-key-id]").forEach(function (el) {
      var id = el.getAttribute("data-key-id");
      if (id) keyIds.push(id);
    });
    Promise.resolve().then(function () {
      return keyIds.length ? api.status(keyIds) : api.status();
    }).then(function (st) {
      if (box.querySelector("[data-desktop-passkey]")) return;
      renderDesktopPasskeyRow(box, api, st, keyIds);
    }).catch(function () {});
  }

  function initPage() {
    nameSignIn();
    initDesktopPasskeys();
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", initPage);
  else initPage();
  document.addEventListener("mixtape:pjax", initPage);

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-passkey] [data-action]");
    if (!button) return;
    event.preventDefault();
    var box = button.closest("[data-passkey]");
    var error = box.querySelector("[data-error]");
    var action = button.dataset.action;
    if (!(action === "signin" && inApp) && !canTap()) {
      showNoTap(error);
      return;
    }
    if (error) error.hidden = true;
    button.disabled = true;
    var desktopBtn = action === "enrol" ? box.querySelector("[data-desktop-enrol], [data-desktop-upgrade]") : null;
    if (desktopBtn) desktopBtn.disabled = true;
    var run = action === "enrol" ? enrol : action === "send" ? sendButton : signIn;
    run(box, button).catch(function (e) {
      if (hasNativePasskey() && isNoLocalPasskey(e)) {
        showNoLocalPasskey(error, e.mixtapePasskeyNote);
        return;
      }
      if (error) {
        error.textContent = isCancelled(e) ? "The passkey prompt was closed. Try again." : (e.message || String(e));
        error.hidden = false;
      }
    }).finally(function () {
      button.disabled = false;
      if (desktopBtn) desktopBtn.disabled = false;
    });
  });
})();
