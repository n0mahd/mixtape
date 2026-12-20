# Rust ↔ Go Golden Crypto & Wire Compatibility Vectors

Deterministic, **100% synthetic** golden test fixtures exported directly from Mixtape's Rust
crates so the Go `internal/crypto` port can prove byte-for-byte bidirectional Rust ↔ Go
compatibility across every cryptographic and serialized wire contract in Mixtape.

> **Synthetic-only guarantee:** Every key, seed, passkey credential, PIN, passphrase, cookie,
> domain (`example.test`, `hub.example.ts.net`), and secret value in this directory is a
> synthetic test fixture created solely for automated parity tests. Zero real credentials,
> PII, or production hostnames appear anywhere in these files.

## Fixture Inventory

| File | Rust Source of Truth | What It Covers |
|---|---|---|
| `releases.json` | `crates/mixtape-core/src/release.rs`, `crates/mixtape-verify/src/lib.rs` | Hybrid `Ed25519 + ML-DSA-87` (`ed25519+ml-dsa-87`, FIPS 204 context `b"mixtape-release-v1"`, 2624B public key, 4691B signature) delegated release; legacy classical `Ed25519` (`eddsa`, omitted `delegate_alg`) delegated release; owner WebAuthn `ES256` P-256 release (including high-S DER signature acceptance, `COSE_Key` CBOR, unescaped `&`/`<`/`>` JSON); negative cases (wrong context, flipped Ed25519 bit, flipped ML-DSA-87 bit, expired delegation, revoked delegation, delegated key change, duplicate-key & trailing-byte COSE keys). |
| `t3_overlay.json` | `crates/mixtape-client/src/t3_overlay/crypto.rs` | Pure FIPS 204 `ML-DSA-44` (`id-ml-dsa-44`, OID `2.16.840.1.101.3.4.3.17`, empty context `b""`), 32B seed, 1334B RFC 9881 DER SPKI (`22B prefix || 1312B key`), 24-hex grouped fingerprint, canonical handshake proof JSON array + signature, canonical response proof JSON array (including unescaped `&` in URL) + signature, and negative cases. |
| `age_keystore.json` | `crates/mixtape-keystore/src/{store,vault}.rs`, `crates/mixtape-web/src/cookies/seal.rs` | Hybrid PQ `age` (`AGE-SECRET-KEY-PQ-1…` / `age1pq1…`, `mlkem768x25519`) keystore secret ciphertext; legacy X25519 (`AGE-SECRET-KEY-1…` / `age1…`) keystore secret ciphertext; `scrypt` passphrase (`mixtape-test-passphrase-vector`) keystore backup bundle (`mixtape-keystore-bundle 1\n` framing + `.age` ciphertext); PQ cookie vault entry (`mixtape-cookies 1\n` framing + SHA-256 entry name + `.age` ciphertext). |
| `passkeys_store.json` + `passkeys_expected.json` | `crates/mixtape-signer/src/lib.rs` | Exact `webauthn-rs 0.6` `StoreFile` JSON written to disk by `mixtape-signer` for an enrolled synthetic P-256 passkey, paired with expected `cred_id`, `rp_id`, uncompressed 65B SEC1 P-256 public key, `sign_count`, metadata, and a sample WebAuthn assertion for zero-reenrollment parity. |
| `desktop_vault.json` | `desktop/src/passkey.rs` | Tier B v2 encrypted desktop passkey vault (`Argon2id` production params `64 MiB, t=3, p=1` + `AES-256-GCM`), `pin_check` canary + AAD, per-credential AAD, known test PIN (`mixtape-test-pin-2026`), expected decrypted 32B P-256 private scalar & PKCS#8 DER, `COSE_Key` / SEC1 public key, and a sample WebAuthn assertion. |
| `artifacts_share.json` | `crates/mixtape-web/src/artifacts/share.rs` | PBKDF2-HMAC-SHA256 (`600_000` rounds, 16B salt, 32B hash), 32B share token SHA-256, 12h unlock grant HMAC-SHA256 (`link_id || 0 || be64(expiry) || be32(pw_epoch)`), and preview grant HMAC-SHA256 (`"preview:" || site || 0 || be64(expiry)`). |

## Verifying Committed Fixtures in Rust

```bash
cargo test -p mixtape-verify --test go_parity_vectors --locked
cargo test -p mixtape-client --test go_parity_t3_overlay --locked
cargo test -p mixtape-keystore --test go_parity --locked
cargo test -p mixtape-signer --test go_parity_passkeys --locked
cargo test -p mixtape-web --lib committed_cookie_vault_golden_vector_round_trips_exact_bytes --locked
cargo test -p mixtape-web --lib committed_artifacts_share_golden_vectors_verify --locked
cargo test -p mixtape-web --lib committed_passkeys_store_sample_assertion_verifies --locked
cargo test --manifest-path desktop/Cargo.toml --lib committed_desktop_vault_golden_vector_decrypts_and_signs --locked
```

## Regenerating Fixtures

Each fixture has an `#[ignore]` generator test backed by the real Rust crate code:

```bash
cargo test -p mixtape-verify --test go_parity_vectors generate_releases_golden_vector --locked -- --ignored
cargo test -p mixtape-client --test go_parity_t3_overlay generate_t3_overlay_golden_vector --locked -- --ignored
cargo test -p mixtape-web --lib generate_age_keystore_golden_vector --locked -- --ignored
cargo test -p mixtape-web --lib generate_artifacts_share_golden_vector --locked -- --ignored
cargo test -p mixtape-web --lib generate_passkeys_store_golden_vector --locked -- --ignored
cargo test --manifest-path desktop/Cargo.toml --lib generate_desktop_vault_golden_vector --locked -- --ignored
```

Note: `age` encryption (`age_keystore.json`), `webauthn-rs` user UUID / enrolment timestamps
(`passkeys_store.json`), and Tier B AEAD salts/nonces (`desktop_vault.json`) incorporate fresh
randomness on regeneration; once regenerated and committed, all verification tests check exact
compatibility against the committed files.
