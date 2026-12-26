(function () {
  var LOCAL_ORIGIN = __LOCAL_ORIGIN__;
  var LOCAL_BASE = __LOCAL_BASE__;
  var HUB_ORIGIN = __HUB_ORIGIN__;
  var LOCAL_BRIDGE_NONCE = __LOCAL_BRIDGE_NONCE__;
  if (!LOCAL_ORIGIN || typeof LOCAL_ORIGIN !== "string") return;
  if (!LOCAL_BASE || typeof LOCAL_BASE !== "string") return;
  if (!LOCAL_BRIDGE_NONCE || typeof LOCAL_BRIDGE_NONCE !== "string") return;

  function isOnLocalBase(pathname) {
    return (
      typeof pathname === "string" &&
      (pathname === LOCAL_BASE || pathname.indexOf(LOCAL_BASE + "/") === 0)
    );
  }

  var initialPathname = window.location.pathname || "";
  if (
    window !== window.top ||
    window.location.origin !== LOCAL_ORIGIN ||
    !isOnLocalBase(initialPathname)
  ) {
    return;
  }

  // Standard chromeless WebView keyboard shortcuts (top-frame LocalOrigin + LocalBase only).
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
      if (
        window !== window.top ||
        window.location.origin !== LOCAL_ORIGIN ||
        !isOnLocalBase(window.location.pathname || "")
      ) {
        return;
      }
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
        window.location.assign(LOCAL_BASE + "/");
      }
    }, false);
  }

  if (window.__MIXTAPE_DESKTOP__) return;

  // Native WebKitGTK / WKWebView script message handler.
  var webkitObj = window.webkit;
  var handlers = webkitObj && webkitObj.messageHandlers;
  var mixtapeHandler = handlers && handlers.mixtape;
  if (!mixtapeHandler || typeof mixtapeHandler.postMessage !== "function") return;
  var postNative = mixtapeHandler.postMessage.bind(mixtapeHandler);

  // Capture intrinsics once at init-script startup before any page script executes.
  var PromiseCtor = window.Promise;
  var ErrorCtor = window.Error;
  var DOMExceptionCtor = window.DOMException;
  var ObjectDefineProperty = Object.defineProperty;
  var ObjectFreeze = Object.freeze;
  var ObjectCreate = Object.create;
  var JsonParse = JSON.parse;
  var JsonStringify = JSON.stringify;
  var StringFromCharCode = String.fromCharCode;
  var decodeURIComponentFn = window.decodeURIComponent;
  var addDocListener = document.addEventListener.bind(document);
  var removeDocListener = document.removeEventListener.bind(document);
  var setTimeoutFn = window.setTimeout.bind(window);
  var clearTimeoutFn = window.clearTimeout.bind(window);
  var IPC_TIMEOUT_MS = 60000;
  var IPC_LONG_TIMEOUT_MS = 330000;

  function timeoutForMethod(method) {
    switch (method) {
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

  function isUntrustedRelativePath(rawPath) {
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

  // Fail closed on traversal or untrusted artifact paths before registering ANY IPC globals.
  var initialRelPath = initialPathname.slice(LOCAL_BASE.length) || "/";
  if (isUntrustedRelativePath(initialRelPath)) return;

  var nextReqId = 1;
  var pending = ObjectCreate(null);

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

  function nativeInvoke(method, params) {
    return new PromiseCtor(function (resolve, reject) {
      var id = String(nextReqId++);
      var timeoutMs = timeoutForMethod(method);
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
        postNative(JsonStringify({ id: id, nonce: LOCAL_BRIDGE_NONCE, method: method, params: params || {} }));
      } catch (e) {
        delete pending[id];
        if (timer) clearTimeoutFn(timer);
        reject(e);
      }
    });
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

  function callIpc(method, args) {
    return nativeInvoke(method, args || {}).catch(function (err) {
      throw ipcError(err);
    });
  }

  function callDesktopIpc(method, args) {
    return nativeInvoke(method, args || {}).catch(function (err) {
      var msg = typeof err === "string"
        ? err
        : (err && (err.error || err.message)) || "Desktop action failed.";
      throw new ErrorCtor(msg);
    });
  }

  function onUpdateStatusChanged(cb) {
    if (typeof cb !== "function") return function () {};
    var handler = function (ev) {
      var p = window.location.pathname || "";
      if (window !== window.top || window.location.origin !== LOCAL_ORIGIN || !isOnLocalBase(p)) return;
      if (isUntrustedRelativePath(p.slice(LOCAL_BASE.length) || "/")) return;
      if (ev && ev.detail && typeof ev.detail === "object") {
        try { cb(ev.detail); } catch (_) {}
      }
    };
    addDocListener("mixtape:desktop-update", handler);
    return function () {
      removeDocListener("mixtape:desktop-update", handler);
    };
  }

  function openHub(path) {
    return callDesktopIpc("open_hub", { path: typeof path === "string" ? path : "/" });
  }

  function getReachability() {
    return callDesktopIpc("local_reachability", {});
  }

  var isThisMachine = initialPathname === LOCAL_BASE + "/_desktop/this-machine";
  var desktopApi = isThisMachine
    ? ObjectFreeze({
        hubOrigin: HUB_ORIGIN,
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
        onUpdateStatusChanged: onUpdateStatusChanged,
        openHub: openHub,
        getReachability: getReachability
      })
    : ObjectFreeze({
        hubOrigin: HUB_ORIGIN,
        getUpdateStatus: function () { return callDesktopIpc("get_update_status", {}); },
        checkForUpdates: function () { return callDesktopIpc("check_for_updates", {}); },
        installAppUpdate: function () { return callDesktopIpc("install_app_update", {}); },
        restartToUpdate: function () { return callDesktopIpc("restart_to_update", {}); },
        onUpdateStatusChanged: onUpdateStatusChanged,
        openHub: openHub,
        getReachability: getReachability
      });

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
})();
