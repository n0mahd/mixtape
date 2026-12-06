# Mixtape for iOS (App + Safari Web Extension)

Native SwiftUI companion app and iOS Safari Web Extension for syncing browser cookies from real iOS Safari (with Face ID, passkeys, 1Password, and SMS 2FA) to your self-hosted Mixtape hub, and opening your hub on the go.

## Targets

- **Mixtape** (`ios/Mixtape/`): SwiftUI app for pairing your iPhone with your hub, checking cookie sync status, and opening your hub UI.
- **MixtapeExtension** (`ios/MixtapeExtension/`): MV3 Safari Web Extension that reads cookies for the active tab (including `HttpOnly` cookies) and pushes kept sites over native `URLSession` (`POST /api/cookies/sync` with `partial: true` and `browsers: ["safari"]`).
- **MixtapeShared** (`ios/MixtapeShared/`): Shared Swift code for Keychain storage, pairing command parsing, on-device cookie filtering, and the hub API client.
- **MixtapeTests** (`ios/MixtapeTests/`): Unit tests for pairing parsing, cookie filtering, hard blocks, and wire payload encoding.

## Signing & Building

1. Copy `Config/Local.xcconfig.example` to `Config/Local.xcconfig` (gitignored) and set your `DEVELOPMENT_TEAM` and `MIXTAPE_BUNDLE_ID`.
2. Open `Mixtape.xcodeproj` in Xcode (or build with `xcodebuild -project Mixtape.xcodeproj -scheme Mixtape`).
3. Run unit tests:
   ```sh
   xcodebuild test -project Mixtape.xcodeproj -scheme Mixtape \
     -destination 'platform=iOS Simulator,name=iPhone 18 Pro'
   ```

## Security

- The hub client token lives only in the shared iOS Keychain Access Group (`kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`) and is never sent to extension JavaScript or stored in `UserDefaults`.
- Cookie sync uses an ephemeral `URLSession` with no disk cache and `Cache-Control: no-store`.
- Your hub's own host and `__Host-mixtape` are hard-blocked on-device before any request is sent.
