// Background saves (decision "Optimistic background updates and live skill placement
// toggles"). A form marked data-optimistic changes the page at once and saves in the
// background, one request at a time per form action, so quick clicks never race and are
// never dropped. A status pill says Saving…, then Synced (background sync sent it) or
// Saved; it never asks for a passkey tap (decision 0108).
// A refused change puts the page back as it was and says why. Without this script (or
// without fetch) every form posts the plain way.
//
// Markup it reads:
//   form[data-optimistic]            a switch form: its [role=switch] flips at once, and its
//                                    [data-flip] fields ("on" 0/1, "mode" on/off) follow
//   form[data-optimistic="autosave"] settings: each change of a field inside saves the form;
//                                    its Save button still posts the plain way
//   [data-optimistic-group=<id>]     the switch forms of one skill; [data-optimistic-all]
//                                    marks its "every agent" switches
//   [data-optimistic-scope=<id>]     "All on"/"All off" for every skill inside element <id>
//   [data-refresh="<id> …"]          elements drawn again once all is saved: the save's own
//                                    answer carries them (decision "Immutable static
//                                    assets, BREACH-gated compression, SVG sprites, lazy
//                                    drawers, and POST fragment settles"); only when it
//                                    can't is the page read again
//   [data-follow]                    the change moves the item: go to the hub's next page
// While anything is on its way, <html> carries data-saving and leaving the page asks first.
(function () {
  if (window.mixtapeOptimistic || !window.fetch || !window.URLSearchParams || !window.DOMParser) return;
  window.mixtapeOptimistic = true;

  var queues = {};
  var touched = {};
  // How often each element was touched, the touches a request asked to be drawn after,
  // and the fragments that came back still current (`ready`).
  var version = {};
  var ready = {};
  function fresh() { return { sent: false, saved: false, failed: false, kept: {} }; }
  var round = fresh();
  var pillEl = null;
  var fadeTimer = null;
  // Set when the page leaves on purpose (a plain form post, a page the hub asked for).
  var leaving = false;
  // Called once nothing is on its way.
  var waiters = [];
  function go(url) {
    leaving = true;
    location.assign(url);
  }

  // ------------------------------------------------------------ the status pill

  function pill() {
    if (pillEl) return pillEl;
    pillEl = document.createElement("div");
    pillEl.className = "opt-status";
    pillEl.setAttribute("role", "status");
    pillEl.setAttribute("aria-live", "polite");
    pillEl.setAttribute("data-optimistic-status", "");
    pillEl.hidden = true;
    var dot = document.createElement("span");
    dot.className = "opt-dot";
    dot.setAttribute("aria-hidden", "true");
    var text = document.createElement("span");
    text.className = "opt-text";
    var button = document.createElement("button");
    button.type = "button";
    button.className = "button-plain opt-action";
    button.hidden = true;
    var dismiss = document.createElement("button");
    dismiss.type = "button";
    dismiss.className = "opt-dismiss";
    dismiss.setAttribute("aria-label", "Dismiss");
    dismiss.textContent = "\u00d7";
    dismiss.onclick = function () {
      clearTimeout(fadeTimer);
      pillEl.hidden = true;
      pillEl.classList.remove("fading");
    };
    pillEl.appendChild(dot);
    pillEl.appendChild(text);
    pillEl.appendChild(button);
    pillEl.appendChild(dismiss);
    document.body.appendChild(pillEl);
    return pillEl;
  }

  // state: saving, synced, saved, passkey or error. Synced and Saved fade on their own.
  function say(state, message, action) {
    var p = pill();
    clearTimeout(fadeTimer);
    p.classList.remove("fading");
    p.hidden = false;
    p.setAttribute("data-state", state);
    p.querySelector(".opt-text").textContent = message;
    var button = p.querySelector(".opt-action");
    button.hidden = !action;
    button.onclick = action ? action.run : null;
    if (action) button.textContent = action.label;
    var dismiss = p.querySelector(".opt-dismiss");
    if (dismiss) dismiss.hidden = state === "saving";
    if (state === "synced" || state === "saved") fadeTimer = setTimeout(fade, 1500);
    if (state === "error") fadeTimer = setTimeout(fade, 8000);
  }
  function fade() {
    if (!pillEl) return;
    pillEl.classList.add("fading");
    fadeTimer = setTimeout(function () { pillEl.hidden = true; pillEl.classList.remove("fading"); }, 320);
  }

  // ------------------------------------------------------------ switches

  function isOn(sw) { return sw.getAttribute("aria-checked") === "true"; }
  function switchOf(form) { return form.querySelector('[role="switch"]'); }
  // What a form posts next for a switch now showing `on`: explicit data-on/off-value when
  // set, otherwise "on" fields 0/1, "mode" off/on.
  function nextValue(f, on) {
    if (f.hasAttribute("data-on-value") && f.hasAttribute("data-off-value")) {
      return on ? f.getAttribute("data-on-value") : f.getAttribute("data-off-value");
    }
    if (f.name === "on") return on ? "0" : "1";
    return on ? "off" : "on";
  }

  function setSwitch(sw, on, undo) {
    if (!sw || isOn(sw) === on) return;
    var was = isOn(sw);
    var form = sw.form || sw.closest("form");
    var flips = form ? Array.prototype.slice.call(form.querySelectorAll("[data-flip]")) : [];
    var before = flips.map(function (f) { return f.value; });
    var state = sw.querySelector(".toggle-state[data-on-text]");
    var text = state ? state.textContent : null;
    sw.setAttribute("aria-checked", on ? "true" : "false");
    flips.forEach(function (f) { f.value = nextValue(f, on); });
    if (state) state.textContent = on ? state.getAttribute("data-on-text") : state.getAttribute("data-off-text");
    undo.push(function () {
      sw.setAttribute("aria-checked", was ? "true" : "false");
      flips.forEach(function (f, i) { f.value = before[i]; });
      if (state) state.textContent = text;
    });
  }

  // Every skill's switch forms inside `within`, by skill, in one pass over the page (a
  // section's "All on" touches hundreds of skills; looking each up again would be N²).
  function groups(within) {
    var byName = {};
    (within || document).querySelectorAll("form[data-optimistic-group]").forEach(function (f) {
      var name = f.getAttribute("data-optimistic-group");
      (byName[name] || (byName[name] = [])).push(f);
    });
    return byName;
  }
  function groupForms(name) {
    return groups(document)[name] || [];
  }

  // A skill's "every agent" switches show whether each agent switch is on. When its drawer
  // isn't drawn yet (it loads when opened) there are no agent switches to read, and
  // `fallback` (what was asked for) stands in, for the ones that can change.
  function settleForms(forms, undo, fallback) {
    var agents = forms.filter(function (f) { return !f.hasAttribute("data-optimistic-all"); }).map(switchOf).filter(Boolean);
    if (!agents.length && fallback === undefined) return;
    var all = agents.length ? agents.every(isOn) : fallback;
    forms.forEach(function (f) {
      if (!f.hasAttribute("data-optimistic-all")) return;
      var sw = switchOf(f);
      if (agents.length || (sw && !sw.disabled)) setSwitch(sw, all, undo);
    });
  }
  function settle(name, undo) { settleForms(groupForms(name), undo); }

  // Every agent switch of one skill (its forms) on or off; switches that can't change stay.
  function setAgentsIn(forms, on, undo) {
    forms.forEach(function (f) {
      var sw = switchOf(f);
      if (sw && !sw.disabled && !f.hasAttribute("data-optimistic-all")) setSwitch(sw, on, undo);
    });
    settleForms(forms, undo, on);
  }

  // ------------------------------------------------------------ the queue

  function busy() {
    return Object.keys(queues).some(function (k) { return queues[k].busy || queues[k].items.length; });
  }

  function sameOriginAction(href) {
    if (!href) return null;
    try {
      var u = new URL(href, location.href);
      return u.origin === location.origin ? u.pathname + u.search : null;
    } catch (e) {
      return null;
    }
  }

  function actionOf(form, submitter) {
    var sub = submitter && submitter.getAttribute("formaction");
    if (sub) {
      var safeSub = sameOriginAction(sub);
      if (safeSub) return safeSub;
    }
    return sameOriginAction(form.getAttribute("action")) || location.pathname;
  }

  function formBusy(form) {
    return Object.keys(queues).some(function (k) {
      var q = queues[k];
      return (q.current && q.current.form === form) || q.items.some(function (i) { return i.form === form; });
    });
  }

  function enqueue(form, data, undo, action) {
    var key = sameOriginAction(action) || sameOriginAction(form.getAttribute("action")) || location.pathname;
    var q = queues[key] || (queues[key] = { busy: false, current: null, items: [] });
    (form.getAttribute("data-refresh") || "").split(/\s+/).forEach(function (id) {
      if (!id) return;
      touched[id] = true;
      version[id] = (version[id] || 0) + 1;
      delete ready[id];
    });
    q.items.push({ form: form, data: data, undo: undo, key: key });
    form.setAttribute("aria-busy", "true");
    // Until every save, refresh and passkey prompt of this round is over.
    document.documentElement.setAttribute("data-saving", "");
    guard(true);
    say("saving", "Saving…");
    pump(q);
  }

  // Nothing else on its way: a page drawn after this save shows everything saved.
  function alone(q) {
    return !q.items.length && Object.keys(queues).every(function (k) {
      return queues[k] === q || (!queues[k].busy && !queues[k].items.length);
    });
  }

  function pump(q) {
    if (q.busy) return;
    var item = q.items.shift();
    if (!item) return idle();
    q.busy = true;
    q.current = item;
    if (alone(q)) ask(item);
    post(item).then(function (done) {
      q.busy = false;
      q.current = null;
      if (!formBusy(item.form)) item.form.removeAttribute("aria-busy");
      if (done.go) {
        // The hub wants a page first (a confirmation): nothing changed yet.
        drop(q, item);
        go(done.go);
        return;
      }
      if (done.error) fail(q, item, done.error);
      else saved(item, done.json);
      pump(q);
    });
  }

  // Asks the save's answer to carry every element this round touched, drawn after it,
  // with any skill drawers drawn here kept whole.
  function ask(item) {
    var ids = Object.keys(touched).filter(function (id) { return document.getElementById(id); });
    if (!ids.length) return;
    item.asked = {};
    ids.forEach(function (id) { item.asked[id] = version[id]; });
    var open = [];
    document.querySelectorAll("li[data-row] > details > .drawer:not([data-drawer-src])").forEach(function (d) {
      open.push(d.parentNode.parentNode.getAttribute("data-row"));
    });
    item.headers = {
      "X-Mixtape-Page": location.pathname + location.search,
      "X-Mixtape-Fragments": ids.join(" "),
      "X-Mixtape-Open": open.join(" ")
    };
  }

  function post(item) {
    var headers = { "Accept": "application/json" };
    if (item.headers) Object.keys(item.headers).forEach(function (k) { headers[k] = item.headers[k]; });
    return fetch(item.key, {
      method: "POST",
      credentials: "same-origin",
      headers: headers,
      body: new URLSearchParams(item.data)
    }).then(function (res) {
      var json = (res.headers.get("content-type") || "").indexOf("application/json") !== -1;
      if (!json) {
        if (res.ok) return { json: { ok: true } };
        return { error: res.status === 403 ? "Your session ended. Sign in again; nothing changed." : "That didn't save; nothing changed." };
      }
      return res.json().then(function (j) {
        if (!res.ok || j.error) return { error: j.error || "That didn't save; nothing changed." };
        if (j.ok !== true && j.next) return { go: j.next };
        return { json: j };
      });
    }, function () {
      return { error: "Couldn't reach the hub; nothing changed." };
    });
  }

  function undoAll(list) {
    for (var i = list.length - 1; i >= 0; i--) list[i]();
  }

  // Puts back the failed change and every change queued behind it on the same form action.
  function drop(q, item) {
    var rest = q.items.splice(0);
    for (var i = rest.length - 1; i >= 0; i--) {
      undoAll(rest[i].undo);
      if (!formBusy(rest[i].form)) rest[i].form.removeAttribute("aria-busy");
    }
    undoAll(item.undo);
  }

  function note(form, message) {
    var n = form.querySelector("[data-error]");
    if (!n && message) {
      n = document.createElement("p");
      n.className = "marginalia warn-note";
      n.setAttribute("role", "alert");
      n.setAttribute("data-error", "");
      form.appendChild(n);
    }
    if (!n) return;
    n.hidden = !message;
    n.textContent = message || "";
  }

  function fail(q, item, message) {
    drop(q, item);
    round.failed = true;
    // The page shows what it did before the change, with the reason beside it: not read again.
    (item.form.getAttribute("data-refresh") || "").split(/\s+/).forEach(function (id) { if (id) round.kept[id] = true; });
    note(item.form, message);
    say("error", message);
  }

  function saved(item, j) {
    note(item.form, "");
    // Fragments drawn after this save count only if nothing touched them since it left.
    if (j.fragments && item.asked) {
      Object.keys(j.fragments).forEach(function (id) {
        if (item.asked[id] !== undefined && item.asked[id] === version[id]) ready[id] = j.fragments[id];
      });
    }
    round.saved = true;
    if (j.sent) round.sent = true;
    item.form.querySelectorAll("[data-saved-value]").forEach(function (f) {
      f.setAttribute("data-saved-value", f.type === "checkbox" ? String(f.checked) : f.value);
    });
    if (item.form.hasAttribute("data-follow-now") && j.next) go(j.next);
  }

  function idle() {
    // Nothing to read again on a page that is going away (a moved skill's old page is gone).
    if (busy() || leaving) return;
    var r = round;
    // Only what this page shows (a list row's switch isn't on the skill's own page).
    var ids = Object.keys(touched).filter(function (id) { return !r.kept[id] && document.getElementById(id); });
    var drawn = ready;
    touched = {};
    ready = {};
    round = fresh();
    // What the saves' answers carried goes in now; the rest is read from the page again.
    var rest = ids.filter(function (id) {
      if (drawn[id] === undefined) return true;
      var t = document.createElement("template");
      t.innerHTML = drawn[id];
      var el = t.content.firstElementChild;
      if (el && el.id === id) place(id, el);
      return false;
    });
    ids = rest;
    var sending = null;
    // After a refusal the pill keeps the reason. A save never asks for a passkey:
    // background sync sends it (decision 0108).
    if (r.failed) sending = null;
    else if (r.sent) say("synced", "Synced to your machines");
    else if (r.saved) say("saved", "Saved");
    Promise.all([refresh(ids), sending]).then(function () {
      if (busy()) return;
      Object.keys(queues).forEach(function (k) {
        if (!queues[k].busy && !queues[k].items.length) delete queues[k];
      });
      if (!Object.keys(queues).length) version = {};
      document.documentElement.removeAttribute("data-saving");
      guard(false);
      waiters.splice(0).forEach(function (run) { run(); });
    });
  }

  // Each <details> inside `root`, by the skill row it sits in and its place in that row,
  // so open ones stay open even where a row's drawer is drawn and another's waits.
  function detailsByPlace(root) {
    var map = {};
    var n = {};
    [root].concat(Array.prototype.slice.call(root.querySelectorAll("details"))).forEach(function (d) {
      if (d.tagName !== "DETAILS") return;
      var row = d.closest("li[data-row]");
      var k = row ? row.getAttribute("data-row") : "";
      n[k] = n[k] || 0;
      map[k + "#" + n[k]] = d;
      n[k] += 1;
    });
    return map;
  }

  // Puts `fresh` (drawn by the hub) where element `id` is. Open drawers and focus stay
  // where they were.
  function place(id, fresh) {
    var old = document.getElementById(id);
    if (!old) return;
    var oldDetails = detailsByPlace(old);
    var freshDetails = detailsByPlace(fresh);
    Object.keys(oldDetails).forEach(function (k) {
      if (freshDetails[k]) freshDetails[k].open = oldDetails[k].open;
    });
    var active = document.activeElement;
    var label = active && old.contains(active) ? active.getAttribute("aria-label") : null;
    var node = document.importNode(fresh, true);
    node.querySelectorAll("[autofocus]").forEach(function (el) { el.removeAttribute("autofocus"); });
    old.replaceWith(node);
    if (label) {
      var again = Array.prototype.filter.call(node.querySelectorAll("[aria-label]"), function (el) {
        return el.getAttribute("aria-label") === label;
      })[0];
      if (again) again.focus({ preventScroll: true });
    }
  }

  // Reads the touched parts of the page again from the hub, when the saves' answers
  // didn't carry them, so counts, badges and the switches agree with what was saved.
  function refresh(ids) {
    if (!ids.length) return null;
    return fetch(location.href, { credentials: "same-origin", headers: { "Accept": "text/html" } })
      .then(function (res) { return res.ok ? res.text() : null; })
      .then(function (html) {
        if (!html) return;
        if (busy()) { ids.forEach(function (id) { touched[id] = true; }); return; }
        var doc = new DOMParser().parseFromString(html, "text/html");
        ids.forEach(function (id) {
          var fresh = doc.getElementById(id);
          if (fresh) place(id, fresh);
        });
      })
      .catch(function () {});
  }

  // ------------------------------------------------------------ what changes at once

  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form.matches || !form.matches("form[data-optimistic]") || form.dataset.plain) return;
    // Settings' own Save buttons post the plain way, as before, once the background saves
    // before them are in (so an older one can't land after it).
    if (form.getAttribute("data-optimistic") === "autosave") {
      if (!document.documentElement.hasAttribute("data-saving")) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      waiters.push(function () {
        leaving = true;
        form.submit();
      });
      return;
    }
    event.preventDefault();
    event.stopImmediatePropagation();
    var submitter = event.submitter || null;
    // What to post is read before the page changes.
    var data = new FormData(form);
    if (submitter && submitter.name) data.append(submitter.name, submitter.value);
    var undo = [];
    var sw = submitter && submitter.getAttribute("role") === "switch" ? submitter : null;
    if (!submitter && form.querySelectorAll('[role="switch"]').length === 1) sw = switchOf(form);
    var group = form.getAttribute("data-optimistic-group");
    var scope = form.getAttribute("data-optimistic-scope");
    if (sw) {
      var on = !isOn(sw);
      setSwitch(sw, on, undo);
      if (group && form.hasAttribute("data-optimistic-all")) setAgentsIn(groupForms(group), on, undo);
      else if (group) settle(group, undo);
    } else if (scope && submitter && (submitter.value === "on" || submitter.value === "off")) {
      var box = document.getElementById(scope);
      var byName = box ? groups(box) : {};
      Object.keys(byName).forEach(function (n) { setAgentsIn(byName[n], submitter.value === "on", undo); });
    }
    // "Use in…" closes once applied; a choice that moves the skill goes to its new page.
    var use = form.closest("details.use-in");
    if (use) use.open = false;
    if (form.hasAttribute("data-follow") || form.querySelector("[data-follow]:checked")) form.setAttribute("data-follow-now", "");
    else form.removeAttribute("data-follow-now");
    enqueue(form, data, undo, actionOf(form, submitter));
  }, true);

  // Settings save as each switch or picker changes; their Save buttons still work.
  document.addEventListener("change", function (event) {
    var field = event.target;
    var form = field.form;
    if (!form || form.getAttribute("data-optimistic") !== "autosave" || form.dataset.plain) return;
    if (!field.matches("input[type=checkbox], input[type=radio], select")) return;
    // A refused save puts the field back to what the hub last saved.
    var toggle = field.type === "checkbox" && field.closest ? field.closest(".toggle") : null;
    var state = toggle ? toggle.querySelector(".toggle-state[data-on-text]") : null;
    var syncToggleState = function () {
      if (state) state.textContent = field.checked ? state.getAttribute("data-on-text") : state.getAttribute("data-off-text");
    };
    syncToggleState();
    var undo = [function () {
      var last = field.getAttribute("data-saved-value");
      if (last === null) return;
      if (field.type === "checkbox") {
        field.checked = last === "true";
        syncToggleState();
      } else field.value = last;
    }];
    enqueue(form, new FormData(form), undo);
  });

  function remember(root) {
    root.querySelectorAll('form[data-optimistic="autosave"]').forEach(function (form) {
      form.querySelectorAll("input[type=checkbox], select").forEach(function (f) {
        f.setAttribute("data-saved-value", f.type === "checkbox" ? String(f.checked) : f.value);
      });
    });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", function () { remember(document); });
  else remember(document);

  // A form that really posts (no script took it over) leaves the page on purpose.
  document.addEventListener("submit", function (event) {
    if (!event.defaultPrevented) leaving = true;
  });

  // Leaving while a change is still on its way would lose it: the browser asks first. The
  // handler is there only while something is on its way, so the page stays eligible for
  // the back/forward cache the rest of the time.
  function unloading(event) {
    if (leaving || !busy()) return;
    event.preventDefault();
    event.returnValue = "";
  }
  var guarded = false;
  function guard(on) {
    if (on === guarded) return;
    guarded = on;
    if (on) window.addEventListener("beforeunload", unloading);
    else window.removeEventListener("beforeunload", unloading);
  }
})();
