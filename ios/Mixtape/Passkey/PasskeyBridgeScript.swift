import Foundation

/// Builds the top-frame, origin-locked `WKUserScript` injected at `.atDocumentStart` into
/// `WKContentWorld.page` for the Hub `WKWebView`.
///
/// Mirrors `desktop/src/hub_window.rs`'s `build_passkey_init_script`, bridging
/// `navigator.credentials.create` / `navigator.credentials.get` and
/// `window.__MIXTAPE_NATIVE_PASSKEY__` through `WKScriptMessageHandlerWithReply`.
enum PasskeyBridgeScript {
    static let handlerName = "mixtapePasskey"

    static func build(
        hubOrigin: String,
        backend: String = NativePasskeyAuthenticator.backendName,
        credentialBackend: String? = nil
    ) -> String {
        let originJS = jsStringLiteral(hubOrigin)
        let backendJS = jsStringLiteral(backend)
        let credBackendJS = credentialBackend.map(jsStringLiteral) ?? "null"
        let handlerJS = jsStringLiteral(handlerName)

        return """
        (function () {
          var HUB_ORIGIN = \(originJS);
          var BACKEND_NAME = \(backendJS);
          var CREDENTIAL_BACKEND = \(credBackendJS);
          var HANDLER_NAME = \(handlerJS);

          if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
          var rawPath = window.location.pathname || "/";
          var path;
          try { path = decodeURIComponent(rawPath); } catch (_) { path = rawPath; }
          path = path.toLowerCase().replace(/\\/+/g, "/");
          if (path === "/a" || path.indexOf("/a/") === 0 || path === "/s" || path.indexOf("/s/") === 0 || path === "/board/preview" || path.indexOf("/board/preview/") === 0) return;
          if (window.__MIXTAPE_NATIVE_PASSKEY__) return;

          var webkitObj = window.webkit;
          var handlers = webkitObj && webkitObj.messageHandlers;
          var handler = handlers && handlers[HANDLER_NAME];
          if (!handler || typeof handler.postMessage !== "function") return;
          var postMsg = handler.postMessage.bind(handler);

          // Capture intrinsics once at document-start before any page script executes.
          var PromiseCtor = window.Promise;
          var Uint8ArrayCtor = window.Uint8Array;
          var ArrayBufferCtor = window.ArrayBuffer;
          var ArrayBufferIsView = ArrayBufferCtor.isView;
          var ErrorCtor = window.Error;
          var TypeErrorCtor = window.TypeError;
          var DOMExceptionCtor = window.DOMException;
          var ObjectDefineProperty = Object.defineProperty;
          var ObjectFreeze = Object.freeze;
          var ArrayIsArray = Array.isArray;
          var NumberIsFinite = Number.isFinite;
          var MathFloor = Math.floor;
          var JsonParse = JSON.parse;
          var atobFn = window.atob.bind(window);
          var btoaFn = window.btoa.bind(window);
          var StringFromCharCode = String.fromCharCode;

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
            return btoaFn(s).replace(/\\+/g, "-").replace(/\\//g, "_").replace(/=+$/, "");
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
            var msg = (payload && payload.error) || (payload && payload.message) || "iOS passkey operation failed.";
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

          function callNative(message) {
            return PromiseCtor.resolve().then(function () {
              return postMsg(message);
            }).then(function (reply) {
              if (reply && reply.ok === true) return reply.result;
              throw ipcError(reply);
            }, function (err) {
              throw ipcError(err);
            });
          }

          function nativeStatus(allowIds) {
            var msg = { action: "status" };
            if (ArrayIsArray(allowIds)) {
              try {
                msg.allowIds = allowIds.map(toB64);
              } catch (e) {
                return PromiseCtor.reject(e);
              }
            }
            return callNative(msg);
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
            return callNative({ action: "create", options: payload }).then(function (res) {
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
            return callNative({ action: "get", options: payload }).then(function (res) {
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

          function nativeHandoffDone() {
            try {
              PromiseCtor.resolve(postMsg({ action: "handoffDone" })).catch(function () {});
            } catch (_) {}
          }

          var api = ObjectFreeze({
            available: true,
            backend: BACKEND_NAME,
            credentialBackend: CREDENTIAL_BACKEND,
            status: nativeStatus,
            create: nativeCreate,
            get: nativeGet,
            onHandoffDone: nativeHandoffDone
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
        """
    }

    private static func jsStringLiteral(_ value: String) -> String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.withoutEscapingSlashes]
        guard let data = try? encoder.encode([value]),
              let arrayStr = String(data: data, encoding: .utf8),
              arrayStr.count >= 2
        else {
            return "\"\""
        }
        return String(arrayStr.dropFirst().dropLast())
    }
}
