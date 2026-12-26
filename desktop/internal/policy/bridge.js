(function () {
  var HUB_ORIGIN = __HUB_ORIGIN__;
  var BACKEND_NAME = __BACKEND_NAME__;
  var CREDENTIAL_BACKEND = __CREDENTIAL_BACKEND__;
  var BRIDGE_NONCE = __BRIDGE_NONCE__;
  var LOCAL_MODE_ENABLED = __LOCAL_MODE_ENABLED__;
  if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
  if (!BRIDGE_NONCE || typeof BRIDGE_NONCE !== "string") return;

  // Standard chromeless WebView keyboard shortcuts (top-frame paired hub origin only).
  if (!window.__MIXTAPE_DESKTOP_KEYS__) {
    try {
      Object.defineProperty(window, "__MIXTAPE_DESKTOP_KEYS__", {
        value: true,
        writable: false,
        configurable: false,
        enumerable: false
      });
    } catch (_) {
      window.__MIXTAPE_DESKTOP_KEYS__ = true;
    }

    var isEditableElement = function (node) {
      var el = node && node.nodeType === 3 ? node.parentElement : node;
      if (!el || el.nodeType !== 1) return false;
      var tag = (el.tagName || "").toUpperCase();
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
      if (el.isContentEditable) return true;
      if (typeof el.getAttribute === "function") {
        var ce = el.getAttribute("contenteditable");
        if (ce === "" || ce === "true" || ce === "plaintext-only") return true;
      }
      return (
        typeof el.closest === "function" &&
        !!el.closest("input, textarea, select, [contenteditable=''], [contenteditable='true'], [contenteditable='plaintext-only']")
      );
    };

    window.addEventListener("keydown", function (e) {
      if (!e || e.defaultPrevented || e.isComposing) return;
      if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
      var key = e.key || "";
      var lowerKey = key.toLowerCase();

      if (
        ((e.metaKey || e.ctrlKey) && !e.altKey && lowerKey === "r") ||
        (!e.altKey && !e.metaKey && key === "F5")
      ) {
        e.preventDefault();
        window.location.reload();
        return;
      }

      if (isEditableElement(e.target) || isEditableElement(document.activeElement)) return;

      if (
        (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && key === "ArrowLeft") ||
        (e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey && (key === "[" || e.code === "BracketLeft"))
      ) {
        e.preventDefault();
        window.history.back();
        return;
      }

      if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && key === "Home") {
        e.preventDefault();
        window.location.assign("/");
      }
    }, false);
  }

  if (window.__MIXTAPE_NATIVE_PASSKEY__) return;

  // Native WebKitGTK / WKWebView script message handler.
  var webkitObj = window.webkit;
  var handlers = webkitObj && webkitObj.messageHandlers;
  var mixtapeHandler = handlers && handlers.mixtape;
  if (!mixtapeHandler || typeof mixtapeHandler.postMessage !== "function") return;
  var postNative = mixtapeHandler.postMessage.bind(mixtapeHandler);

  // Capture intrinsics once at init-script startup before any page script executes.
  var PromiseCtor = window.Promise;
  var Uint8ArrayCtor = window.Uint8Array;
  var ArrayBufferCtor = window.ArrayBuffer;
  var ArrayBufferIsView = ArrayBufferCtor.isView;
  var ErrorCtor = window.Error;
  var TypeErrorCtor = window.TypeError;
  var DOMExceptionCtor = window.DOMException;
  var ObjectDefineProperty = Object.defineProperty;
  var ObjectFreeze = Object.freeze;
  var ObjectCreate = Object.create;
  var ArrayIsArray = Array.isArray;
  var NumberCtor = globalThis.Number;
  var NumberIsFinite = NumberCtor.isFinite;
  var MathFloor = Math.floor;
  var JsonParse = JSON.parse;
  var JsonStringify = JSON.stringify;
  var atobFn = window.atob.bind(window);
  var btoaFn = window.btoa.bind(window);
  var StringFromCharCode = String.fromCharCode;
  var decodeURIComponentFn = window.decodeURIComponent;
  var URLCtor = window.URL;
  var URLSearchParamsCtor = window.URLSearchParams;
  var addDocListener = document.addEventListener.bind(document);
  var removeDocListener = document.removeEventListener.bind(document);
  var addWinListener = window.addEventListener.bind(window);
  var setTimeoutFn = window.setTimeout.bind(window);
  var clearTimeoutFn = window.clearTimeout.bind(window);
  var IPC_TIMEOUT_MS = 60000;
  var IPC_LONG_TIMEOUT_MS = 330000;

  function timeoutForMethod(method) {
    switch (method) {
      case "passkey_create":
      case "passkey_get":
      case "install_linux_passkey_helper":
        return 0;
      case "sync_now":
      case "cli_status":
      case "sync_cookies_now":
      case "set_cookie_consent":
      case "launch_cookie_browser":
      case "set_t3_overlay":
      case "set_herdr_overlay":
      case "set_board_remote_actions":
      case "apply_app_theme":
      case "remove_app_theme":
      case "connect_local_hub":
      case "check_for_updates":
      case "install_app_update":
        return IPC_LONG_TIMEOUT_MS;
      default:
        return IPC_TIMEOUT_MS;
    }
  }

  function hasInvalidPercentEscape(s) {
    for (var i = 0; i < s.length; i++) {
      if (s.charCodeAt(i) === 37) {
        if (i + 2 >= s.length) return true;
        var h1 = s.charCodeAt(i + 1);
        var h2 = s.charCodeAt(i + 2);
        var hex1 = (h1 >= 48 && h1 <= 57) || (h1 >= 65 && h1 <= 70) || (h1 >= 97 && h1 <= 102);
        var hex2 = (h2 >= 48 && h2 <= 57) || (h2 >= 65 && h2 <= 70) || (h2 >= 97 && h2 <= 102);
        if (!hex1 || !hex2) return true;
        i += 2;
      }
    }
    return false;
  }

  function asciiLower(s) {
    var out = "";
    for (var i = 0; i < s.length; i++) {
      var code = s.charCodeAt(i);
      out += (code >= 65 && code <= 90) ? StringFromCharCode(code + 32) : s.charAt(i);
    }
    return out;
  }

  function isUntrustedArtifactPath(rawPath) {
    var p = typeof rawPath === "string" ? rawPath : "";
    var qIdx = p.indexOf("?");
    if (qIdx !== -1) p = p.slice(0, qIdx);
    var hIdx = p.indexOf("#");
    if (hIdx !== -1) p = p.slice(0, hIdx);
    if (p.indexOf("\\") !== -1 || p.indexOf("\u0000") !== -1) return true;
    var current = p;
    for (var pass = 0; pass < 2; pass++) {
      if (hasInvalidPercentEscape(current)) return true;
      if (current.indexOf("%") === -1) break;
      var next;
      try {
        next = decodeURIComponentFn(current);
      } catch (_) {
        return true;
      }
      if (next.indexOf("\\") !== -1 || next.indexOf("\u0000") !== -1) return true;
      if (next === current) break;
      current = next;
    }
    if (current.indexOf("\\") !== -1 || current.indexOf("\u0000") !== -1 || current.indexOf("%") !== -1) {
      return true;
    }
    var parts = current.split("/");
    var segments = [];
    for (var i = 0; i < parts.length; i++) {
      if (!parts[i]) continue;
      var seg = asciiLower(parts[i]);
      if (seg === "." || seg === "..") return true;
      segments.push(seg);
    }
    if (segments.length === 0) return false;
    if (segments[0] === "a" || segments[0] === "s") return true;
    if (segments[0] === "board" && segments.length >= 2 && segments[1] === "preview") return true;
    return false;
  }

  // Fail closed before registering ANY IPC globals on untrusted artifact/preview pages.
  if (isUntrustedArtifactPath(window.location.pathname || "")) return;

  var nextReqId = 1;
  var pending = ObjectCreate(null);

  // Native host calls window.__MIXTAPE_IPC_RESOLVE__(id, ok, payload) in the top frame.
  try {
    ObjectDefineProperty(window, "__MIXTAPE_IPC_RESOLVE__", {
      value: function (id, ok, payload) {
        var entry = pending[id];
        if (!entry) return;
        delete pending[id];
        if (entry.timer) clearTimeoutFn(entry.timer);
        if (ok) {
          entry.resolve(payload);
        } else {
          entry.reject(payload);
        }
      },
      writable: false,
      configurable: false,
      enumerable: false
    });
  } catch (_) {
    return;
  }

  function nativeInvoke(method, params, noTimeout) {
    return new PromiseCtor(function (resolve, reject) {
      var id = String(nextReqId++);
      var timeoutMs = noTimeout ? 0 : timeoutForMethod(method);
      var timer = null;
      if (timeoutMs > 0) {
        timer = setTimeoutFn(function () {
          if (!pending[id]) return;
          delete pending[id];
          reject({ error: "Desktop IPC request timed out.", code: "timeout", domName: "TimeoutError" });
        }, timeoutMs);
      }
      pending[id] = { resolve: resolve, reject: reject, timer: timer };
      try {
        postNative(JsonStringify({ id: id, nonce: BRIDGE_NONCE, method: method, params: params || {} }));
      } catch (e) {
        delete pending[id];
        if (timer) clearTimeoutFn(timer);
        reject(e);
      }
    });
  }

  function toB64(input) {
    if (typeof input === "string") return input;
    var bytes;
    if (input instanceof ArrayBufferCtor) {
      bytes = new Uint8ArrayCtor(input);
    } else if (ArrayBufferIsView(input)) {
      bytes = new Uint8ArrayCtor(input.buffer, input.byteOffset, input.byteLength);
    } else {
      throw new TypeErrorCtor("Expected ArrayBuffer or TypedArray.");
    }
    var s = "";
    for (var i = 0; i < bytes.length; i++) s += StringFromCharCode(bytes[i]);
    return btoaFn(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function toBuf(b64) {
    var s = String(b64).replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var bin = atobFn(s);
    var out = new Uint8ArrayCtor(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }

  function sanitizeTimeout(raw) {
    return typeof raw === "number" && NumberIsFinite(raw) && raw >= 0 && raw <= 9007199254740991
      ? MathFloor(raw)
      : undefined;
  }

  function ipcError(raw) {
    var payload = raw;
    if (typeof raw === "string") {
      try { payload = JsonParse(raw); } catch (_) { payload = { error: raw }; }
    }
    var msg = (payload && payload.error) || (payload && payload.message) || "Desktop passkey operation failed.";
    var domName = (payload && payload.domName) || "NotAllowedError";
    var err;
    try {
      err = new DOMExceptionCtor(msg, domName);
    } catch (_) {
      err = new ErrorCtor(msg);
      err.name = domName;
    }
    if (payload && payload.code === "no_local_credential") {
      err.mixtapeNoLocalPasskey = true;
    }
    return err;
  }

  function callIpc(cmd, args, noTimeout) {
    return nativeInvoke(cmd, args || {}, noTimeout).catch(function (err) {
      throw ipcError(err);
    });
  }

  var activePasskeyCeremonies = 0;
  try {
    ObjectDefineProperty(window, "__MIXTAPE_PASSKEY_BUSY__", {
      get: function () { return activePasskeyCeremonies > 0; },
      configurable: false,
      enumerable: false
    });
  } catch (_) {}

  function callPasskeyCeremony(cmd, args) {
    activePasskeyCeremonies += 1;
    var finish = function () {
      if (activePasskeyCeremonies > 0) activePasskeyCeremonies -= 1;
    };
    return callIpc(cmd, args, true).then(
      function (res) {
        finish();
        return res;
      },
      function (err) {
        finish();
        throw err;
      }
    );
  }

  function callDesktopIpc(cmd, args) {
    return nativeInvoke(cmd, args || {}).catch(function (err) {
      var msg = typeof err === "string"
        ? err
        : (err && (err.error || err.message)) || "Desktop action failed.";
      throw new ErrorCtor(msg);
    });
  }

  function onUpdateStatusChanged(cb) {
    if (typeof cb !== "function") return function () {};
    var handler = function (ev) {
      if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
      if (isUntrustedArtifactPath(window.location.pathname || "")) return;
      if (ev && ev.detail && typeof ev.detail === "object") {
        try { cb(ev.detail); } catch (_) {}
      }
    };
    addDocListener("mixtape:desktop-update", handler);
    return function () {
      removeDocListener("mixtape:desktop-update", handler);
    };
  }

  if (!window.__MIXTAPE_DESKTOP__) {
    var apiObj =
      window.location.pathname === "/_desktop/this-machine"
        ? {
            getStatus: function () { return callDesktopIpc("get_status", {}); },
            syncNow: function () { return callDesktopIpc("sync_now", {}); },
            cliStatus: function () { return callDesktopIpc("cli_status", {}); },
            setCookieConsent: function (role, enabled) {
              return callDesktopIpc("set_cookie_consent", { role: role, enabled: !!enabled });
            },
            syncCookiesNow: function () { return callDesktopIpc("sync_cookies_now", {}); },
            launchCookieBrowser: function () { return callDesktopIpc("launch_cookie_browser", {}); },
            setT3Overlay: function (enabled) {
              return callDesktopIpc("set_t3_overlay", { enabled: !!enabled });
            },
            setHerdrOverlay: function (enabled) {
              return callDesktopIpc("set_herdr_overlay", { enabled: !!enabled });
            },
            setBoardRemoteActions: function (enabled) {
              return callDesktopIpc("set_board_remote_actions", { enabled: !!enabled });
            },
            applyAppTheme: function (appId, mode, installOnly) {
              return callDesktopIpc("apply_app_theme", {
                appId: appId,
                mode: mode,
                installOnly: !!installOnly
              });
            },
            removeAppTheme: function (appId) {
              return callDesktopIpc("remove_app_theme", { appId: appId });
            },
            connectLocalHub: function () { return callDesktopIpc("connect_local_hub", {}); },
            installLinuxHelper: function () { return callIpc("install_linux_passkey_helper", {}); },
            getUpdateStatus: function () { return callDesktopIpc("get_update_status", {}); },
            checkForUpdates: function () { return callDesktopIpc("check_for_updates", {}); },
            installAppUpdate: function () { return callDesktopIpc("install_app_update", {}); },
            restartToUpdate: function () { return callDesktopIpc("restart_to_update", {}); },
            onUpdateStatusChanged: onUpdateStatusChanged
          }
        : {
            getUpdateStatus: function () { return callDesktopIpc("get_update_status", {}); },
            checkForUpdates: function () { return callDesktopIpc("check_for_updates", {}); },
            installAppUpdate: function () { return callDesktopIpc("install_app_update", {}); },
            restartToUpdate: function () { return callDesktopIpc("restart_to_update", {}); },
            onUpdateStatusChanged: onUpdateStatusChanged
          };
    if (LOCAL_MODE_ENABLED) {
      apiObj.openLocal = function (path) {
        return callDesktopIpc("open_local", { path: typeof path === "string" ? path : "/" });
      };
    }
    var desktopApi = ObjectFreeze(apiObj);
    try {
      ObjectDefineProperty(window, "__MIXTAPE_DESKTOP__", {
        value: desktopApi,
        writable: false,
        configurable: false,
        enumerable: false
      });
    } catch (_) {
      window.__MIXTAPE_DESKTOP__ = desktopApi;
    }
  }

  var dirtyContentEditables = [];
  var isExcludedDirtyNode = function (el) {
    if (!el || el.nodeType !== 1) return true;
    if (el.disabled || el.readOnly) return true;
    if (el.closest && el.closest("form[data-optimistic], form[data-live], [data-no-dirty]")) return true;
    if (el.matches && el.matches("select[data-autosubmit]")) return true;
    return false;
  };
  var onContentEditableInput = function (event) {
    var raw = event && event.target;
    var el = raw && raw.nodeType === 3 ? raw.parentElement : raw;
    if (!el || el.nodeType !== 1 || !el.isContentEditable) return;
    if (isExcludedDirtyNode(el)) return;
    if (dirtyContentEditables.indexOf(el) === -1) {
      dirtyContentEditables.push(el);
    }
  };
  var resetDirty = function () { dirtyContentEditables.length = 0; };
  addDocListener("input", onContentEditableInput, true);
  addDocListener("reset", resetDirty, true);
  addDocListener("submit", function (event) {
    if (event && !event.defaultPrevented) resetDirty();
  }, true);
  addDocListener("mixtape:pjax", resetDirty, true);
  addWinListener("pageshow", resetDirty, true);
  addWinListener("popstate", resetDirty, true);

  var isFormDirty = function () {
    if (document.documentElement && document.documentElement.hasAttribute("data-saving")) return true;
    try {
      if (document.querySelector('form[data-dirty="true"], form[data-dirty="1"], [data-unsaved="true"]')) return true;
    } catch (_) {}
    for (var i = dirtyContentEditables.length - 1; i >= 0; i--) {
      var ce = dirtyContentEditables[i];
      if (!ce || !ce.isConnected || isExcludedDirtyNode(ce)) {
        dirtyContentEditables.splice(i, 1);
        continue;
      }
      return true;
    }
    try {
      var controls = document.querySelectorAll("input, textarea, select");
      for (var j = 0; j < controls.length; j++) {
        var el = controls[j];
        if (isExcludedDirtyNode(el)) continue;
        var tag = (el.tagName || "").toUpperCase();
        if (tag === "TEXTAREA") {
          if (el.value !== el.defaultValue) return true;
        } else if (tag === "INPUT") {
          var typ = asciiLower(el.type || "text");
          if (typ === "hidden" || typ === "submit" || typ === "reset" || typ === "button" || typ === "image") continue;
          if (typ === "checkbox" || typ === "radio") {
            if (el.checked !== el.defaultChecked) return true;
          } else if (typ === "file") {
            if (el.files && el.files.length > 0) return true;
          } else if (el.value !== el.defaultValue) {
            return true;
          }
        } else if (tag === "SELECT") {
          var opts = el.options;
          if (opts) {
            for (var k = 0; k < opts.length; k++) {
              if (opts[k].selected !== opts[k].defaultSelected) return true;
            }
          }
        }
      }
    } catch (_) {}
    return false;
  };

  try {
    ObjectDefineProperty(window, "__MIXTAPE_DESKTOP_FORM_DIRTY__", {
      value: isFormDirty,
      writable: false,
      configurable: false,
      enumerable: false
    });
  } catch (_) {}

  if (LOCAL_MODE_ENABLED) {

    var hasLiveQueryParam = function (search) {
      if (!search) return false;
      try {
        var params = new URLSearchParamsCtor(search);
        var vals = params.getAll("live");
        for (var i = 0; i < vals.length; i++) {
          if (vals[i] === "1") return true;
        }
      } catch (_) {
        return true;
      }
      return false;
    };

    var isLocalFirstPath = function (rawPathname, rawSearch) {
      if (typeof rawPathname !== "string" || rawPathname.charAt(0) !== "/") return false;
      if (hasLiveQueryParam(rawSearch || "")) return false;
      if (rawPathname.indexOf("//") !== -1 || rawPathname.indexOf("\\") !== -1 || rawPathname.indexOf("\u0000") !== -1) return false;
      if (isUntrustedArtifactPath(rawPathname)) return false;

      var current = rawPathname;
      for (var pass = 0; pass < 2; pass++) {
        if (hasInvalidPercentEscape(current)) return false;
        if (current.indexOf("%") === -1) break;
        var next;
        try {
          next = decodeURIComponentFn(current);
        } catch (_) {
          return false;
        }
        if (next.indexOf("\\") !== -1 || next.indexOf("\u0000") !== -1) return false;
        if (next === current) break;
        current = next;
      }
      if (current.indexOf("\\") !== -1 || current.indexOf("\u0000") !== -1 || current.indexOf("%") !== -1) return false;
      if (current === "/") return true;
      if (current.charAt(current.length - 1) === "/") return false;
      if (current === "/_desktop/this-machine") return true;

      var parts = current.slice(1).split("/");
      for (var i = 0; i < parts.length; i++) {
        if (!parts[i] || parts[i] === "." || parts[i] === "..") return false;
      }
      var section = parts[0];
      var n = parts.length;
      if (section === "mcp") {
        return n === 1;
      }
      if (section === "skills") {
        if (n === 1) return true;
        var s1 = asciiLower(parts[1]);
        if (s1 === "new" || s1 === "edit" || s1 === "delete" || s1 === "import" || s1 === "updates" || s1 === "add-github" || s1 === "confirm" || s1 === "bulk" || s1 === "tidy" || s1 === "rename" || s1 === "add") {
          return false;
        }
        if (n === 3) {
          var s2 = asciiLower(parts[2]);
          if (s2 === "new" || s2 === "edit" || s2 === "delete" || s2 === "import" || s2 === "updates" || s2 === "add-github" || s2 === "confirm" || s2 === "bulk" || s2 === "tidy" || s2 === "rename" || s2 === "add" || s2 === "update" || s2 === "duplicate" || s2 === "agents" || s2 === "machines" || s2 === "use") {
            return false;
          }
          return true;
        }
        if (n >= 5 && asciiLower(parts[3]) === "files") return true;
        return false;
      }
      if (section === "instructions") {
        if (n === 1) return true;
        if (n === 3) {
          var i1 = asciiLower(parts[1]);
          var i2 = asciiLower(parts[2]);
          if (i1 === "new" || i1 === "edit" || i1 === "delete" || i1 === "import" || i1 === "claude-agents-md") return false;
          if (i2 === "new" || i2 === "edit" || i2 === "delete" || i2 === "import" || i2 === "agents") return false;
          return true;
        }
        return false;
      }
      if (section === "memory") {
        if (n === 1) return true;
        if (n === 2) {
          var m1 = asciiLower(parts[1]);
          return m1 !== "new" && m1 !== "edit" && m1 !== "delete" && m1 !== "import" && m1 !== "confirm" && m1 !== "bulk" && m1 !== "dream" && m1 !== "duplicate";
        }
        return false;
      }
      if (section === "hooks") {
        return n === 1;
      }
      if (section === "agents") {
        if (n === 1) return true;
        if (n === 2) {
          var ag1 = asciiLower(parts[1]);
          return ag1 !== "connect" && ag1 !== "new" && ag1 !== "edit" && ag1 !== "delete" && ag1 !== "import" && ag1 !== "remove";
        }
        return false;
      }
      if (section === "routines") {
        if (n === 1) return true;
        if (n === 2) {
          var rt1 = asciiLower(parts[1]);
          return rt1 !== "settings" && rt1 !== "new" && rt1 !== "edit" && rt1 !== "delete" && rt1 !== "remove" && rt1 !== "sync" && rt1 !== "import";
        }
        return false;
      }
      if (section === "artifacts") {
        if (n === 1) return true;
        var a1 = asciiLower(parts[1]);
        if (a1 === "domains" || a1 === "upload" || a1 === "new" || a1 === "edit" || a1 === "delete" || a1 === "import") {
          return false;
        }
        if (n === 2) return true;
        if (n === 4 && asciiLower(parts[2]) === "v") {
          var verStr = parts[3];
          if (!verStr || verStr.length > 10) return false;
          for (var vi = 0; vi < verStr.length; vi++) {
            var vc = verStr.charCodeAt(vi);
            if (vc < 48 || vc > 57) return false;
          }
          var verNum = NumberCtor(verStr);
          return NumberIsFinite(verNum) && verNum > 0 && verNum <= 4294967295;
        }
        return false;
      }
      return false;
    };

    addDocListener("click", function (event) {
      if (!event || event.defaultPrevented) return;
      if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
      if (isUntrustedArtifactPath(window.location.pathname || "")) return;
      if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      if (activePasskeyCeremonies > 0 || window.__MIXTAPE_PASSKEY_BUSY__) return;
      if (isFormDirty()) return;

      var target = event.target;
      var el = target && target.nodeType === 3 ? target.parentElement : target;
      if (!el || typeof el.closest !== "function") return;
      var link = el.closest("#nav-rail a[href], .mobile-bar a.brand[href]");
      if (!link) return;
      if (link.hasAttribute("data-live-only") || link.closest("[data-live-only]")) return;
      if (link.hasAttribute("download")) return;
      var linkTarget = link.getAttribute("target");
      if (linkTarget && linkTarget !== "_self") return;

      var u;
      try {
        u = new URLCtor(link.href, window.location.href);
      } catch (_) {
        return;
      }
      if (u.origin !== HUB_ORIGIN) return;
      if (!isLocalFirstPath(u.pathname, u.search)) return;

      event.preventDefault();
      event.stopImmediatePropagation();
      callDesktopIpc("open_local", { path: u.pathname + u.search + u.hash }).catch(function () {});
    }, true);
  }

  function nativeStatus(allowIds) {
    var args = ArrayIsArray(allowIds) ? { allowIds: allowIds.map(toB64) } : {};
    return callIpc("passkey_status", args);
  }

  function nativeInstallLinuxHelper() {
    return callIpc("install_linux_passkey_helper", {});
  }

  function nativeCreate(pk) {
    if (!pk || typeof pk !== "object") {
      return PromiseCtor.reject(new TypeErrorCtor("Missing publicKey options."));
    }
    var payload;
    try {
      payload = {
        challenge: toB64(pk.challenge),
        rp: pk.rp ? { id: pk.rp.id || undefined, name: pk.rp.name || undefined } : {},
        user: pk.user ? {
          id: toB64(pk.user.id),
          name: pk.user.name,
          displayName: pk.user.displayName
        } : undefined,
        pubKeyCredParams: ArrayIsArray(pk.pubKeyCredParams) ? pk.pubKeyCredParams.map(function (p) {
          return { type: p.type, alg: p.alg };
        }) : [],
        excludeCredentials: ArrayIsArray(pk.excludeCredentials) ? pk.excludeCredentials.map(function (c) {
          return { id: toB64(c.id), type: c.type || "public-key" };
        }) : [],
        timeout: sanitizeTimeout(pk.timeout)
      };
    } catch (e) {
      return PromiseCtor.reject(e);
    }
    return callPasskeyCeremony("passkey_create", { options: payload }).then(function (res) {
      var transports = ArrayIsArray(res.response && res.response.transports)
        ? res.response.transports.slice()
        : ["internal"];
      return {
        id: res.id,
        rawId: toBuf(res.rawId),
        type: res.type || "public-key",
        authenticatorAttachment: "platform",
        getClientExtensionResults: function () { return {}; },
        response: {
          attestationObject: toBuf(res.response.attestationObject),
          clientDataJSON: toBuf(res.response.clientDataJSON),
          getTransports: function () { return transports.slice(); }
        }
      };
    });
  }

  function nativeGet(pk) {
    if (!pk || typeof pk !== "object") {
      return PromiseCtor.reject(new TypeErrorCtor("Missing publicKey options."));
    }
    var payload;
    try {
      payload = {
        challenge: toB64(pk.challenge),
        rpId: pk.rpId || undefined,
        allowCredentials: ArrayIsArray(pk.allowCredentials) ? pk.allowCredentials.map(function (c) {
          return { id: toB64(c.id), type: c.type || "public-key" };
        }) : [],
        userVerification: pk.userVerification,
        timeout: sanitizeTimeout(pk.timeout)
      };
    } catch (e) {
      return PromiseCtor.reject(e);
    }
    return callPasskeyCeremony("passkey_get", { options: payload }).then(function (res) {
      return {
        id: res.id,
        rawId: toBuf(res.rawId),
        type: res.type || "public-key",
        authenticatorAttachment: "platform",
        getClientExtensionResults: function () { return {}; },
        response: {
          authenticatorData: toBuf(res.response.authenticatorData),
          clientDataJSON: toBuf(res.response.clientDataJSON),
          signature: toBuf(res.response.signature),
          userHandle: res.response.userHandle ? toBuf(res.response.userHandle) : null
        }
      };
    });
  }

  var api = ObjectFreeze({
    available: true,
    backend: BACKEND_NAME,
    credentialBackend: CREDENTIAL_BACKEND,
    status: nativeStatus,
    create: nativeCreate,
    get: nativeGet,
    installLinuxHelper: nativeInstallLinuxHelper
  });
  try {
    ObjectDefineProperty(window, "__MIXTAPE_NATIVE_PASSKEY__", {
      value: api,
      writable: false,
      configurable: false,
      enumerable: false
    });
  } catch (_) {
    window.__MIXTAPE_NATIVE_PASSKEY__ = api;
  }

  var PKC = window.PublicKeyCredential;
  if (typeof PKC === "undefined") {
    PKC = function PublicKeyCredential() {};
    try {
      ObjectDefineProperty(window, "PublicKeyCredential", {
        value: PKC,
        configurable: true,
        writable: true
      });
    } catch (_) {
      window.PublicKeyCredential = PKC;
    }
  }
  var uvAvailable = function () { return PromiseCtor.resolve(true); };
  var condAvailable = function () { return PromiseCtor.resolve(false); };
  try {
    ObjectDefineProperty(PKC, "isUserVerifyingPlatformAuthenticatorAvailable", {
      value: uvAvailable,
      configurable: true,
      writable: true
    });
    ObjectDefineProperty(PKC, "isConditionalMediationAvailable", {
      value: condAvailable,
      configurable: true,
      writable: true
    });
  } catch (_) {
    try {
      PKC.isUserVerifyingPlatformAuthenticatorAvailable = uvAvailable;
      PKC.isConditionalMediationAvailable = condAvailable;
    } catch (__) {}
  }

  var existing = navigator.credentials;
  var origCreate = existing && typeof existing.create === "function" ? existing.create.bind(existing) : null;
  var origGet = existing && typeof existing.get === "function" ? existing.get.bind(existing) : null;
  var shimCreate = function (options) {
    if (options && options.publicKey) return nativeCreate(options.publicKey);
    if (origCreate) return origCreate(options);
    return PromiseCtor.reject(new DOMExceptionCtor("Unsupported credential request.", "NotSupportedError"));
  };
  var shimGet = function (options) {
    if (options && options.publicKey) return nativeGet(options.publicKey);
    if (origGet) return origGet(options);
    return PromiseCtor.reject(new DOMExceptionCtor("Unsupported credential request.", "NotSupportedError"));
  };

  if (existing) {
    try {
      ObjectDefineProperty(existing, "create", { value: shimCreate, configurable: true, writable: true });
      ObjectDefineProperty(existing, "get", { value: shimGet, configurable: true, writable: true });
    } catch (_) {
      try {
        ObjectDefineProperty(navigator, "credentials", {
          value: ObjectFreeze({ create: shimCreate, get: shimGet }),
          configurable: true
        });
      } catch (__) {}
    }
  } else {
    try {
      ObjectDefineProperty(navigator, "credentials", {
        value: ObjectFreeze({ create: shimCreate, get: shimGet }),
        configurable: true
      });
    } catch (_) {}
  }
})();
