// Artifacts pages (decision 0111): the drop zone and publish sheet, preview widths, Copy
// link and confirmations. Plain script, no framework; every change carries the session's
// CSRF token in X-Mixtape-Csrf.
(function () {
  "use strict";

  var CONFIG_FILES = ["mixtape-artifact.json", "sf.jsonc"];
  var MAX_FILE = 25 << 20;

  function csrf() {
    var m = document.querySelector('meta[name="mixtape-csrf"]');
    return m ? m.getAttribute("content") : "";
  }

  // ---- Copy link, confirmations, preview widths

  document.querySelectorAll("[data-copy-href]").forEach(function (b) {
    if (navigator.clipboard) b.hidden = false;
  });
  document.addEventListener("click", function (event) {
    var copy = event.target.closest("[data-copy-href]");
    if (copy && navigator.clipboard) {
      var url = new URL(copy.getAttribute("data-copy-href"), location.href).href;
      navigator.clipboard.writeText(url).then(function () {
        var was = copy.textContent;
        copy.textContent = "Copied";
        setTimeout(function () { copy.textContent = was; }, 1500);
      });
      return;
    }
    var width = event.target.closest("[data-art-width]");
    if (width) {
      var frame = document.querySelector("[data-art-frame]");
      if (frame) frame.setAttribute("data-width", width.getAttribute("data-art-width"));
      width.parentNode.querySelectorAll("[data-art-width]").forEach(function (b) {
        b.setAttribute("aria-pressed", b === width ? "true" : "false");
      });
    }
  });
  document.querySelectorAll("[data-art-widths]").forEach(function (g) { g.hidden = false; });
  document.addEventListener("submit", function (event) {
    var form = event.target;
    var ask = form.getAttribute && form.getAttribute("data-art-confirm");
    if (ask && !window.confirm(ask)) {
      event.preventDefault();
      return;
    }
    if (!form.hasAttribute || !form.hasAttribute("data-art-ajax")) return;
    event.preventDefault();
    var err = form.querySelector("[data-error]");
    if (err) {
      err.hidden = true;
      err.textContent = "";
    }
    var params = new URLSearchParams(new FormData(form));
    var submitter = event.submitter;
    if (submitter && submitter.name) {
      params.set(submitter.name, submitter.value);
    }
    var buttons = form.querySelectorAll('button[type="submit"]');
    buttons.forEach(function (b) { b.disabled = true; });
    fetch(form.action, {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "Accept": "application/json",
        "X-Mixtape-Csrf": csrf()
      },
      body: params.toString(),
      credentials: "same-origin"
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (!r.ok) throw new Error(j.error || ("Hub error " + r.status + "."));
        var next = j.next || location.href;
        var dest = new URL(next, location.href);
        if (dest.origin === location.origin
          && dest.pathname === location.pathname
          && dest.search === location.search
          && dest.hash) {
          if (dest.hash !== location.hash) location.hash = dest.hash;
          location.reload();
        } else {
          location.href = dest.href;
        }
      });
    }).catch(function (e) {
      buttons.forEach(function (b) { b.disabled = false; });
      if (err) {
        err.textContent = e.message;
        err.hidden = false;
      }
    });
  });

  // ---- The drop zone

  var drop = document.querySelector("[data-art-drop]");
  var sheet = document.querySelector("[data-art-sheet]");
  if (!drop || !sheet || !window.crypto || !crypto.subtle) return;

  var picked = null; // { files: [{path, file}], zip: File|null, config: File|null }

  function slugFrom(text) {
    return text.toLowerCase().replace(/\.[a-z0-9]+$/, "").replace(/[^a-z0-9]+/g, "-")
      .replace(/^-+|-+$/g, "").replace(/-{2,}/g, "-").slice(0, 50).replace(/-+$/, "");
  }

  function skip(path) {
    var parts = path.split("/");
    return parts.some(function (p) { return p === "__MACOSX" || p === ".DS_Store" || p === "" || p === ".git"; });
  }

  // Strips the one folder every path shares (a dropped or chosen folder's own name).
  function stripTop(list) {
    if (!list.length) return list;
    var top = list[0].path.split("/")[0];
    var all = list.every(function (e) { return e.path.indexOf(top + "/") === 0; });
    if (!all) return list;
    return list.map(function (e) { return { path: e.path.slice(top.length + 1), file: e.file }; });
  }

  function readEntry(entry, prefix, out) {
    return new Promise(function (resolve) {
      if (entry.isFile) {
        entry.file(function (f) { out.push({ path: prefix + entry.name, file: f }); resolve(); }, function () { resolve(); });
      } else if (entry.isDirectory) {
        var reader = entry.createReader();
        var batch = [];
        (function more() {
          reader.readEntries(function (ents) {
            if (!ents.length) {
              Promise.all(batch.map(function (e) { return readEntry(e, prefix + entry.name + "/", out); })).then(resolve);
              return;
            }
            batch = batch.concat(Array.prototype.slice.call(ents));
            more();
          }, function () { resolve(); });
        })();
      } else {
        resolve();
      }
    });
  }

  function choose(list, name) {
    list = stripTop(list.filter(function (e) { return !skip(e.path); }));
    var zip = null;
    var config = null;
    if (list.length === 1 && /\.zip$/i.test(list[0].path)) {
      zip = list[0].file;
      list = [];
    } else if (list.length === 1 && /\.(html?|md)$/i.test(list[0].path)) {
      var ext = list[0].path.match(/\.(html?|md)$/i)[1].toLowerCase();
      list = [{ path: ext === "md" ? "index.md" : "index.html", file: list[0].file }];
    } else {
      list = list.filter(function (e) {
        if (CONFIG_FILES.indexOf(e.path) >= 0) { config = e.file; return false; }
        return true;
      });
    }
    if (!zip && !list.length) return say("Nothing to publish.", true);
    picked = { files: list, zip: zip, config: config };
    var total = list.reduce(function (n, e) { return n + e.file.size; }, zip ? zip.size : 0);
    var big = list.filter(function (e) { return e.file.size > MAX_FILE; });
    if (big.length) return say(big[0].path + " is over 25 MB.", true);
    var title = name.replace(/\.[a-z0-9]+$/i, "");
    sheet.elements.title.value = title;
    sheet.elements.slug.value = slugFrom(title) || "untitled";
    sheet.querySelector("[data-art-summary]").textContent = zip
      ? "A .zip of " + mb(total) + "."
      : list.length + " file" + (list.length === 1 ? "" : "s") + ", " + mb(total) + ".";
    sheet.hidden = false;
    say("", false);
    sheet.elements.title.focus();
  }

  function mb(n) {
    return n < 1e6 ? Math.max(1, Math.round(n / 1e3)) + " KB" : (n / 1e6).toFixed(1) + " MB";
  }

  function say(text, error) {
    var err = sheet.querySelector("[data-error]");
    var prog = sheet.querySelector("[data-art-progress]");
    err.hidden = !(error && text);
    err.textContent = error ? text : "";
    prog.hidden = !(!error && text);
    prog.textContent = error ? "" : text;
    if (error && text) sheet.hidden = false;
  }

  ["dragenter", "dragover"].forEach(function (t) {
    drop.addEventListener(t, function (e) { e.preventDefault(); drop.classList.add("over"); });
  });
  ["dragleave", "drop"].forEach(function (t) {
    drop.addEventListener(t, function () { drop.classList.remove("over"); });
  });
  drop.addEventListener("drop", function (e) {
    e.preventDefault();
    var items = e.dataTransfer.items;
    var out = [];
    var name = "";
    if (items && items.length && items[0].webkitGetAsEntry) {
      var entries = [];
      for (var i = 0; i < items.length; i++) {
        var en = items[i].webkitGetAsEntry();
        if (en) entries.push(en);
      }
      name = entries.length === 1 ? entries[0].name : "untitled";
      Promise.all(entries.map(function (en) { return readEntry(en, "", out); })).then(function () {
        choose(out, name);
      });
    } else {
      var files = Array.prototype.slice.call(e.dataTransfer.files);
      choose(files.map(function (f) { return { path: f.name, file: f }; }), files.length === 1 ? files[0].name : "untitled");
    }
  });
  drop.addEventListener("keydown", function (e) {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      var input = drop.querySelector("[data-art-files]");
      if (input) input.click();
    }
  });
  var filesInput = drop.querySelector("[data-art-files]");
  var folderInput = drop.querySelector("[data-art-folder]");
  if (filesInput) filesInput.addEventListener("change", function () {
    var files = Array.prototype.slice.call(filesInput.files);
    choose(files.map(function (f) { return { path: f.name, file: f }; }), files.length === 1 ? files[0].name : "untitled");
    filesInput.value = "";
  });
  if (folderInput) folderInput.addEventListener("change", function () {
    var files = Array.prototype.slice.call(folderInput.files);
    var list = files.map(function (f) { return { path: f.webkitRelativePath || f.name, file: f }; });
    choose(list, list.length ? list[0].path.split("/")[0] : "untitled");
    folderInput.value = "";
  });
  sheet.querySelector("[data-art-cancel]").addEventListener("click", function () {
    picked = null;
    sheet.hidden = true;
  });

  function hex(buf) {
    return Array.prototype.map.call(new Uint8Array(buf), function (b) {
      return ("0" + b.toString(16)).slice(-2);
    }).join("");
  }

  function call(method, url, body, type) {
    var headers = { "X-Mixtape-Csrf": csrf(), "Accept": "application/json" };
    if (type) headers["Content-Type"] = type;
    return fetch(url, { method: method, headers: headers, body: body, credentials: "same-origin" })
      .then(function (r) {
        return r.json().catch(function () { return {}; }).then(function (j) {
          if (!r.ok) throw new Error(j.error || ("Hub error " + r.status + "."));
          return j;
        });
      });
  }

  function publishZip(slug, title) {
    say("Uploading the .zip…", false);
    var q = "?slug=" + encodeURIComponent(slug) + "&title=" + encodeURIComponent(title);
    return call("POST", "/artifacts/upload/zip" + q, picked.zip, "application/zip");
  }

  function publishFiles(slug, title, message) {
    var files = picked.files;
    var done = 0;
    say("Reading " + files.length + " files…", false);
    return Promise.all(files.map(function (e) {
      return e.file.arrayBuffer().then(function (buf) {
        return crypto.subtle.digest("SHA-256", buf).then(function (d) {
          done++;
          return { path: e.path, sha256: hex(d), size: buf.byteLength, file: e.file };
        });
      });
    })).then(function (hashed) {
      var configText = picked.config ? picked.config.text() : Promise.resolve(null);
      return configText.then(function (config) {
        var body = {
          slug: slug,
          title: title,
          message: message || null,
          config: config,
          files: hashed.map(function (h) { return { path: h.path, sha256: h.sha256, size: h.size }; })
        };
        return call("POST", "/artifacts/upload/start", JSON.stringify(body), "application/json").then(function (started) {
          var missing = {};
          started.missing.forEach(function (m) { missing[m] = true; });
          var send = hashed.filter(function (h) { return missing[h.sha256]; });
          var seen = {};
          send = send.filter(function (h) { if (seen[h.sha256]) return false; seen[h.sha256] = true; return true; });
          var sent = 0;
          say("Sending " + send.length + " new file" + (send.length === 1 ? "" : "s") + "…", false);
          // One at a time keeps memory low and the order of errors plain.
          return send.reduce(function (p, h) {
            return p.then(function () {
              return call("PUT", "/artifacts/upload/blob/" + h.sha256, h.file, "application/octet-stream").then(function () {
                sent++;
                say("Sent " + sent + " of " + send.length + "…", false);
              });
            });
          }, Promise.resolve()).then(function () {
            say("Publishing…", false);
            return call("POST", "/artifacts/upload/finish", JSON.stringify({ draft: started.draft }), "application/json");
          });
        });
      });
    });
  }

  sheet.addEventListener("submit", function (e) {
    e.preventDefault();
    if (!picked) return;
    var slug = sheet.elements.slug.value.trim();
    var title = sheet.elements.title.value.trim();
    var message = sheet.elements.message.value.trim();
    var button = sheet.querySelector('button[type="submit"]');
    button.disabled = true;
    var go = picked.zip ? publishZip(slug, title) : publishFiles(slug, title, message);
    go.then(function (p) {
      location.href = "/artifacts/" + encodeURIComponent(p.slug) + "?flash=published";
    }).catch(function (err) {
      button.disabled = false;
      say(err.message, true);
    });
  });
})();
