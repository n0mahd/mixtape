# iOS Companion & Native Hub (`ios/`)

Native SwiftUI companion app (`ios/Mixtape/`), MV3 Safari Web Extension (`ios/MixtapeExtension/`), shared Keychain/filter/API library (`ios/MixtapeShared/`), and XCTest suite (`ios/MixtapeTests/`) for opening the self-hosted Mixtape Hub on iOS with Face ID / Touch ID Secure Enclave passkeys and syncing real Safari cookies back to the hub.

## Routes

None (native iOS app; talks to the paired Hub over HTTPS, including `POST` `/api/pair`, `GET` `/api/cookies/policy`, and `POST` `/api/cookies/sync`, and renders the Hub UI in a chromeless `WKWebView`).

## Sub-features

- **Chromeless native iOS Board & Hub tabs (`ContentView.swift`, `AppState.swift`, `HubWebView.swift`)**:
  - Three-tab bar in exact order: **Board** (`square.grid.2x2`, default on launch & after pairing, opens `<hubURL>/board`), **Hub** (`rectangle.stack`, opens `<hubURL>/`), and **Safari Sync** (`safari`).
  - Hosts the paired HTTPS Hub inside full-bleed `WKWebView`s sharing `WKWebsiteDataStore.default()` (zero double sign-in across Board and Hub; `AppState.authSessionGeneration` / `WebViewController.syncAuthSessionIfNeeded` reloads the sibling tab on `.onAppear` after sign-in/passkey completion) with custom User-Agent token `MixtapeIOS/1` (locked to the canonical paired HTTPS origin via `PasskeySecurityGate`).
  - Allows paired-origin subframes and `about:` inside `WKWebView` (cancelling external/file subframes), blocks passkey IPC on `/board/preview`, `/a`, `/s` and their subpaths (`/*`), restricts programmatic `window.open` popups (main-frame only, rejecting untrusted artifact paths) to paired-origin `/auth/app`, `/send`, `/signin` and their subpaths (while allowing direct `.linkActivated` `target="_blank"` clicks to paired-origin URLs in `SFSafariViewController`), and routes external top-level `http(s)` links out to `SFSafariViewController` (`mailto:`/`tel:` via `UIApplication.shared.open`).
  - Safe-area background matches Tactile Studio (`StudioColor.ground`), and in-app `AppState.openHub(path:)` / `targetTab(forHubPath:)` routes exact `/board` (plus slash/query/fragment) to Board and other Hub paths (including `/board/preview/*`) to Hub.
- **Native Secure Enclave Face ID / Touch ID WebAuthn passkeys (`ios/Mixtape/Passkey/`)**:
  - `NativePasskeyAuthenticator.swift`, `PasskeyBridgeScript.swift`, and `WebAuthnCodec.swift` bridge WebAuthn ceremonies inside `WKWebView` to hardware-backed Secure Enclave ES256 keys isolated to the `<TEAM_ID>.<bundleId>.passkeys` Keychain access group (strictly separate from the shared extension Keychain group; iOS Simulator uses software P-256 Keychain keys and falls back to omitting `kSecAttrAccessGroup`).
  - Supports **1Password / system-browser bootstrap** via an in-app `SFSafariViewController` sheet when signing in with an existing passkey before enrolling the iPhone's Secure Enclave passkey.
- **Pairing (`PairingView.swift`, `QRScannerView.swift`, `PairingParser.swift`)**:
  - Pairs via `mixtape://pair?...` (and `mixtape://<host>/pair?...`) custom URL-scheme hand-off (no Universal Links associated-domains entitlement), camera QR scan of the Hub's Machines → Add a machine iPhone QR code, pasted `mxtp pair` command (or bare `<url> <code>`), or **Manual** Hub URL + 4–32 alphanumeric code entry. Incoming URL re-pairing while already paired shows a confirmation alert, and re-pairing against the **same** hub URL passes `replaces` for token rotation (switching hubs sends `nil`). Immediately registers Safari as a cookie source (`POST /api/cookies/sync` with `cookies: nil`, `browsers: ["safari"]`) on pair, launch, foreground, and refresh.
  - Stores the hub machine token in the shared iOS Keychain Access Group (`kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`, with a fallback omitting `kSecAttrAccessGroup` on `errSecMissingEntitlement`) — never in `UserDefaults` or extension JavaScript.
- **MV3 Safari Web Extension cookie sync (`ios/MixtapeExtension/`, `SafariSyncView.swift`, `CookieFilter.swift`)**:
  - Reads active-tab cookies (including `HttpOnly`) in iOS Safari and pushes kept domains from `SafariWebExtensionHandler.swift` via an ephemeral `URLSession` (`Cache-Control: no-store`, no disk cache) with `partial: true` and `browsers: ["safari"]`.
  - Fetches policy (`GET /api/cookies/policy`, no cookie values) and then applies on-device allowlist/blocklist policy and hard-blocks the hub's own host and `__Host-mixtape` before any `POST /api/cookies/sync` payload leaves the phone.

## How to get to it (user POV)

- Copy `ios/Config/Local.xcconfig.example` to `ios/Config/Local.xcconfig` (gitignored) and set `DEVELOPMENT_TEAM` and `MIXTAPE_BUNDLE_ID`.
- Open `ios/Mixtape.xcodeproj` in Xcode (or build/test with `xcodebuild`) and run on iOS Simulator or a physical iPhone.
- On the Hub, open **Machines → Add a machine** to display the iPhone pairing QR code and `mixtape://pair` link.
- Enable the **Mixtape** Safari Web Extension in iOS Settings → Apps → Safari → Extensions.

## Real-target verification

### 1. Run the XCTest unit suite (macOS + Xcode required)

```sh
xcodebuild test \
  -project ios/Mixtape.xcodeproj \
  -scheme Mixtape \
  -destination 'platform=iOS Simulator,name=iPhone 16 Pro' # or installed Simulator name (e.g. iPhone 18 Pro per ios/README.md)
```

Covers `PairingParserTests`, `CookieFilterTests`, `HubClientTests`, `NativePasskeyTests`, and `BoardTabTests` (tab order & default `.board` routing, `unpair()` reset, `/board/preview/...` subframe navigation policy, and Secure Enclave WebAuthn CBOR/COSE codec / origin binding).

### 2. Visual & interactive Simulator / Device proof (mandatory before Ready / Merge)

```sh
RUN_ID="ios-$(date +%s)"
OUT="target/verify/$RUN_ID/evidence/ios"
mkdir -p "$OUT"
```

1. Launch on iOS Simulator (or physical device for camera QR + Face ID / Touch ID Secure Enclave verification).
2. Capture PNG screenshots in **both Light & Dark** appearances covering every affected screen:
   - `$OUT/pairing-light.png` & `$OUT/pairing-dark.png` (unpaired screen + QR scanner / paste flow)
   - `$OUT/board-tab-light.png` & `$OUT/board-tab-dark.png` (default `Board` tab with `Board` → `Hub` → `Safari Sync` tab bar, `/board` content & sandboxed preview/Lightbox when paired)
   - `$OUT/hub-webview-light.png` & `$OUT/hub-webview-dark.png` (chromeless `WKWebView` `Hub` tab UI with `MixtapeIOS/1` layout, safe-area inset, and mobile drawer)
   - `$OUT/safari-sync-light.png` & `$OUT/safari-sync-dark.png` (Safari Sync status & paired state)
   - When touching passkey or bootstrap flows, also capture the `SFSafariViewController` 1Password bootstrap sheet and confirm native passkey enrolment/sign-in completes on the Hub.
3. Open **every** captured PNG via `read_file` and verify Tactile Studio colors, crisp safe-area margins, zero clipped labels, and zero layout regressions.

## Honesty fallback (Linux / no macOS + Xcode)

On Linux or any host without macOS and Xcode (`xcodebuild` / iOS Simulator unavailable):

- `$verify` **MUST** report **`UNVERIFIED (no macOS/Xcode host)`** explicitly in the verification summary and PR description.
- Leave any `ios/` PR in **draft** — never claim `ios/` is compiled, tested, or visually verified from a Linux host.

## Journeys

- `ios/MixtapeTests/PairingParserTests.swift` — `mixtape://pair`, QR payload, and CLI pairing parser.
- `ios/MixtapeTests/CookieFilterTests.swift` — allowlist/blocklist filtering and hub-host / `__Host-mixtape` hard blocks.
- `ios/MixtapeTests/HubClientTests.swift` — ephemeral `URLSession` wire encoding and `no-store` headers.
- `ios/MixtapeTests/NativePasskeyTests.swift` — WebAuthn CBOR/COSE encoding, RP/origin security gate, and bridge contract.
- `ios/MixtapeTests/BoardTabTests.swift` — default `.board` tab, `Board` → `Hub` → `Safari Sync` order, `openHub(path:)` routing, `unpair()` reset, and `/board/preview/...` navigation & passkey security policy.

## Evidence

- `xcodebuild test` summary output showing all `MixtapeTests` passing.
- Light & Dark Simulator/device PNGs under `target/verify/<run-id>/evidence/ios/` visually inspected via `read_file`.

## Gaps

- No macOS / `xcodebuild` CI job runs in `.github/workflows/` yet (neither `MixtapeTests` nor UI tests run in CI); physical-device Face ID / Touch ID Secure Enclave and Safari Web Extension cookie push remain manual real-device checks.
- Product gaps noted from source audit: `PasskeySecurityGate.isUntrustedArtifactPath` blocks `/board/preview*`, `/a*`, and `/s*` but does not yet list `/api/board/preview*` (which `HandleBoardPreview` also serves); `ios/Mixtape/Info.plist` sets `MixtapeKeychainGroup` using `$(AppIdentifierPrefix)$(MIXTAPE_BUNDLE_ID)` which can expand empty in `Info.plist` and fall back to omitting `kSecAttrAccessGroup`.

## Gotchas

- `ios/Config/Local.xcconfig` is gitignored and holds local signing team / bundle ID; never commit real Apple Team IDs or personal bundle IDs.
- Passkeys are intentionally isolated in `<TEAM_ID>.<bundleId>.passkeys`, separate from the shared App/Extension Keychain Access Group so the Safari extension can never touch WebAuthn private keys.
- `HubWebView` strictly enforces HTTPS domain-origin equality against the paired hub URL (`PasskeySecurityGate.parseHTTPSOrigin`, rejecting plain `http://` and IP literals with `"Hub address unavailable"`), even though `PairingParser.normalizeHubOrigin` accepts `http://` for pairing/cookie sync.
