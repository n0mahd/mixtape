//! The hub's keystore: the keys MCP servers need, kept on the hub only.
//!
//! Each key is its own age file, `<state>/keystore/<name>.age` (mode 0600, in a 0700
//! folder), encrypted to the hub's hybrid post-quantum (`ML-KEM-768 + X25519`,
//! `age1pq1…`) identity in `<state>/keystore/identity.txt` (0600, made on first use).
//! Existing legacy X25519 (`age1…`) identities are loaded and decrypted transparently,
//! and can be upgraded in place with [`Keystore::upgrade_to_post_quantum`]. Keys are read
//! into a [`Secret`] straight from the decrypted bytes and never kept in plain memory
//! beyond that. Names are listed without decrypting anything.
//!
//! [`Keystore::export`] writes every key into one age-encrypted bundle, to a passphrase
//! or to an age recipient (`age1pq1…` or `age1…`) the owner gives, so the keys can be
//! restored on another machine with [`Keystore::restore`].
//!
//! [`Keystore::vault`] opens a [`Vault`]: opaque blobs (cookie sync's sealed bundles,
//! decision 0110) encrypted to the same identity, in their own folder, never in a backup.
//!
//! [`Secret`] lives in `mixtape-core` and is re-exported here for compatibility, so
//! callers that only carry keys take this crate with `default-features = false` (or use
//! `mixtape_core::Secret` directly) and build no `age`, scrypt or ML-KEM. The keystore
//! itself is the default `store` feature.

#[cfg(feature = "store")]
mod store;
#[cfg(feature = "store")]
mod vault;

#[cfg(feature = "store")]
pub use crate::store::{
    BackupTo, Keystore, KeystoreError, MAX_NAME, MAX_VALUE, RestoreWith, valid_name,
};
#[cfg(feature = "store")]
pub use crate::vault::Vault;
pub use mixtape_core::Secret;
