//! The hub's systemd user unit keeps its hardening, and keeps off the settings that would
//! stop hub-run MCP servers starting (decision "Remove SSH from the hub").

use std::collections::BTreeMap;

/// The `[Service]` settings of `deploy/mixtape-hub.service`, one value per key.
fn service() -> BTreeMap<String, String> {
    let path = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../deploy/mixtape-hub.service"
    );
    let text = std::fs::read_to_string(path).expect("deploy/mixtape-hub.service");
    let mut section = "";
    let mut out = BTreeMap::new();
    for line in text.lines().map(str::trim) {
        if line.starts_with('#') || line.is_empty() {
            continue;
        }
        if line.starts_with('[') {
            section = line;
            continue;
        }
        if section == "[Service]" {
            let (k, v) = line.split_once('=').expect("key=value");
            assert!(
                out.insert(k.to_owned(), v.to_owned()).is_none(),
                "{k} set twice"
            );
        }
    }
    out
}

#[test]
fn the_hub_unit_keeps_its_hardening() {
    let unit = service();
    for (key, want) in [
        ("NoNewPrivileges", "yes"),
        ("LockPersonality", "yes"),
        ("RestrictRealtime", "yes"),
        ("UMask", "0077"),
        ("StateDirectoryMode", "0700"),
        ("RuntimeDirectoryMode", "0700"),
        ("SystemCallArchitectures", "native"),
        ("SystemCallFilter", "@system-service @mount @pkey"),
        // A Unix socket for the web UI, INET for git; no raw sockets or netlink.
        ("RestrictAddressFamilies", "AF_UNIX AF_INET AF_INET6"),
    ] {
        assert_eq!(unit.get(key).map(String::as_str), Some(want), "{key}");
    }
    assert!(unit.contains_key("MemoryMax") && unit.contains_key("TasksMax"));
}

/// The hub stays small in memory: few malloc arenas, freed memory returned to the kernel,
/// no huge pages (decision "Release profile, RSS limits, dependency diet, and gzip-only
/// dynamic compression"). None of these needs a mount namespace, so bubblewrap still works.
#[test]
fn the_hub_unit_keeps_its_memory_small() {
    let unit = service();
    let env = unit.get("Environment").map_or("", String::as_str);
    let vars: Vec<&str> = env.split_whitespace().collect();
    assert!(vars.contains(&"MALLOC_ARENA_MAX=2"), "{env}");
    assert!(
        vars.contains(
            &"GLIBC_TUNABLES=glibc.malloc.mmap_threshold=2097152:glibc.malloc.trim_threshold=4194304"
        ),
        "{env}"
    );
    assert_eq!(unit.get("MemoryTHP").map(String::as_str), Some("disable"));
}

/// Each of these breaks the bubblewrap sandbox that hub-run MCP servers need, so the hub
/// would refuse to start any. In a user service, anything needing a mount namespace maps
/// only the hub's user, so `/usr/bin/bwrap` looks owned by nobody to the gateway's
/// root-ownership check; the rest stop bwrap itself (a fresh /proc, new namespaces, its
/// mount calls). Turning one on needs the gateway's check rethought first.
#[test]
fn the_hub_unit_keeps_off_what_breaks_bubblewrap() {
    let unit = service();
    for key in [
        "PrivateTmp",
        "PrivateDevices",
        "PrivateUsers",
        "ProtectSystem",
        "ProtectHome",
        "ProtectKernelTunables",
        "ProtectKernelModules",
        "ProtectKernelLogs",
        "ProtectControlGroups",
        "ProtectClock",
        "ProtectHostname",
        "ReadOnlyPaths",
        "InaccessiblePaths",
        "TemporaryFileSystem",
        "RestrictNamespaces",
        "RestrictSUIDSGID",
        "MemoryDenyWriteExecute",
    ] {
        assert!(
            !unit.contains_key(key),
            "{key} in deploy/mixtape-hub.service stops hub-run MCP servers (see this test's doc)"
        );
    }
}
