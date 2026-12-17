//! Stamps `MIXTAPE_VERSION` into `mixtape-core` when set by release builds so `mxtp` and
//! `mixtape-hub` share a single authoritative version string.

fn main() {
    println!("cargo:rerun-if-env-changed=MIXTAPE_VERSION");
}
