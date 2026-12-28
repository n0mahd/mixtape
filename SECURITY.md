# Security

## Reporting a vulnerability

Please report it privately, through GitHub's private vulnerability reporting: on this
repository's **Security** tab, choose **Report a vulnerability**. Don't open a public
issue for it. You'll get a reply there, and a fix and an advisory once it's understood.

## In scope

- The hub (`mxtp hub`, `internal/web/`, `internal/hubapi/`): getting in without an allowed Tailscale login,
  making changes without a passkey, cross-site requests, unsafe rendering.
- Updates and mxtp: getting a machine to apply something you didn't sign, replaying an
  old update, mxtp writing outside the entries it manages or running what it receives.
- Pairing and tokens, the install script the hub serves, `deploy/install.sh` and
  `deploy/get.sh`.

Out of scope: Tailscale, GitHub and the agents themselves, and anyone who already controls
the hub's machine or account (see the [security guide](https://docs.mxtp.dev/security/)).

## Maturity

Mixtape is early software by one developer and hasn't had an outside security review. The
trust model is written down in `documents/architecture.md` and the guide, and some of its
protections are still planned rather than built:

- Prebuilt release binaries are verified fail-closed against `SHA256SUMS` and its offline
  owner-signed OpenSSH `SSHSIG` Ed25519 signature (`SHA256SUMS.sig`, namespace
  `mixtape-release`, bound to `# mixtape-release: <tag>` on line 1) by `site/public/install.sh`,
  `deploy/get.sh`, `deploy/install.sh`, Mixtape Hub's self-updater, and Mixtape Desktop's
  self-updater and CLI installer. Tagged release files also carry GitHub build-provenance
  attestations
  (`gh attestation verify <file> -R n0mahd/mixtape --signer-workflow n0mahd/mixtape/.github/workflows/release.yml --source-ref refs/tags/<tag>`).
- The `mxtp` builds the hub hands out are checked by SHA-256 against the hub's own
  checksum, not signed with a separate key.
- Nothing yet scans content for risky instructions.

Treat it as you would any young tool that can change what your agents run.
