//! The hub's keystore: the keys MCP servers need, kept on the hub only.
//!
//! Each key is its own age file, `<state>/keystore/<name>.age` (mode 0600, in a 0700
//! folder), encrypted to the hub's X25519 identity in `<state>/keystore/identity.txt`
//! (0600, made on first use). Keys are read into a [`Secret`] straight from the
//! decrypted bytes and never kept in plain memory beyond that. Names are listed without
//! decrypting anything.
//!
//! [`Keystore::export`] writes every key into one age-encrypted bundle, to a passphrase
//! or to an age recipient the owner gives, so the keys can be restored on another
//! machine with [`Keystore::restore`].
//!
//! [`Keystore::vault`] opens a [`Vault`]: opaque blobs (cookie sync's sealed bundles,
//! decision 0110) encrypted to the same identity, in their own folder, never in a backup.
//!
//! [`Secret`] needs none of that: it is always here, so a crate that only carries keys
//! (`mixtape-fs`'s bring-in, and through it mixtaped) takes this crate with
//! `default-features = false` and builds no `age`, scrypt or ML-KEM. The keystore itself
//! is the default `store` feature.

mod secret;
#[cfg(feature = "store")]
mod store;
#[cfg(feature = "store")]
mod vault;

pub use crate::secret::Secret;
#[cfg(feature = "store")]
pub use crate::store::{
    BackupTo, Keystore, KeystoreError, MAX_NAME, MAX_VALUE, RestoreWith, valid_name,
};
#[cfg(feature = "store")]
pub use crate::vault::Vault;
