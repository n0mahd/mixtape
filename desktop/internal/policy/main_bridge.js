(function () {
  var ALLOWED_ORIGIN = __ALLOWED_ORIGIN__;
  var BRIDGE_NONCE = __BRIDGE_NONCE__;
  if (window !== window.top || window.location.origin !== ALLOWED_ORIGIN) return;
  if (!BRIDGE_NONCE || typeof BRIDGE_NONCE !== "string") return;
  if (window.__TAURI__ && window.__TAURI__.core && typeof window.__TAURI__.core.invoke === "function") return;

  var webkitObj = window.webkit;
  var handlers = webkitObj && webkitObj.messageHandlers;
  var mixtapeHandler = handlers && handlers.mixtape;
  if (!mixtapeHandler || typeof mixtapeHandler.postMessage !== "function") return;
  var postNative = mixtapeHandler.postMessage.bind(mixtapeHandler);

  var PromiseCtor = window.Promise;
  var ObjectCreate = Object.create;
  var ObjectDefineProperty = Object.defineProperty;
  var ObjectFreeze = Object.freeze;
  var JsonStringify = JSON.stringify;
  var setTimeoutFn = window.setTimeout.bind(window);
  var clearTimeoutFn = window.clearTimeout.bind(window);
  var IPC_TIMEOUT_MS = 60000;

  var nextReqId = 1;
  var pending = ObjectCreate(null);
  var listeners = ObjectCreate(null);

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
    ObjectDefineProperty(window, "__MIXTAPE_MAIN_EVENT__", {
      value: function (name, payload) {
        if (window !== window.top || window.location.origin !== ALLOWED_ORIGIN) return;
        var list = listeners[name];
        if (!list || !list.length) return;
        var ev = { event: name, payload: payload };
        for (var i = 0; i < list.length; i++) {
          try { list[i](ev); } catch (_) {}
        }
      },
      writable: false,
      configurable: false,
      enumerable: false
    });
  } catch (_) {
    return;
  }

  function invoke(method, args) {
    return new PromiseCtor(function (resolve, reject) {
      var id = String(nextReqId++);
      var timer = setTimeoutFn(function () {
        if (!pending[id]) return;
        delete pending[id];
        reject({ error: "Desktop IPC request timed out.", code: "timeout", domName: "TimeoutError" });
      }, IPC_TIMEOUT_MS);
      pending[id] = { resolve: resolve, reject: reject, timer: timer };
      try {
        postNative(JsonStringify({ id: id, nonce: BRIDGE_NONCE, method: method, params: args || {} }));
      } catch (e) {
        delete pending[id];
        clearTimeoutFn(timer);
        reject(e);
      }
    });
  }

  function listen(name, cb) {
    if (typeof name !== "string" || typeof cb !== "function") {
      return PromiseCtor.resolve(function () {});
    }
    if (!listeners[name]) listeners[name] = [];
    listeners[name].push(cb);
    var unlisten = function () {
      var arr = listeners[name];
      if (!arr) return;
      var idx = arr.indexOf(cb);
      if (idx !== -1) arr.splice(idx, 1);
    };
    return PromiseCtor.resolve(unlisten);
  }

  var tauriShim = ObjectFreeze({
    core: ObjectFreeze({ invoke: invoke }),
    event: ObjectFreeze({ listen: listen })
  });
  try {
    ObjectDefineProperty(window, "__TAURI__", {
      value: tauriShim,
      writable: false,
      configurable: false,
      enumerable: false
    });
  } catch (_) {
    window.__TAURI__ = tauriShim;
  }
})();
