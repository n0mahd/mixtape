//! Mixtape domain core.
//!
//! Pure types, ports and use cases. This crate performs no I/O and depends on no async
//! runtime or web framework; `tests/dependency_allowlist.rs` enforces that.

pub mod artifacts;
pub mod board;
pub mod catalog;
pub mod cookies;
pub mod distribution;
pub mod dream;
pub mod hex;
pub mod kernel;
pub mod proposal;
pub mod release;
pub mod scan;
pub mod secret;
pub mod status;
pub mod time;
pub mod untrusted;
pub mod version;

pub use secret::Secret;
