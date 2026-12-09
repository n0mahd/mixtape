//! The read-only SQLite reader against real databases the `sqlite3` CLI writes: tables
//! spread over interior pages, a value spilling onto overflow pages, rows that exist only
//! in the `-wal` file, a trailing transaction with no commit frame, a damaged frame, short
//! rows after `ALTER TABLE ADD COLUMN`, `INTEGER PRIMARY KEY` as the rowid, and Firefox's
//! `moz_cookies` read through `firefox::read`. Values are made-up stand-ins.

use std::path::{Path, PathBuf};
use std::process::Command;

use mixtape_client::cookies::sqlite::{Db, SqlError, Value, wal_path};

/// Runs `sql` (and dot-commands, one per line) in the `sqlite3` CLI on `db`, or None
/// when the CLI isn't installed.
fn sqlite(db: &Path, sql: &str) -> Option<()> {
    use std::io::Write as _;
    let script: String = sql.lines().flat_map(|l| [l.trim(), "\n"]).collect();
    let child = Command::new("sqlite3")
        .arg("-bail")
        .arg(db)
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::piped())
        .spawn();
    let out = match child.and_then(|mut c| {
        c.stdin.take().unwrap().write_all(script.as_bytes())?;
        c.wait_with_output()
    }) {
        Ok(o) => o,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            eprintln!("note: sqlite3 isn't installed; this test is skipped");
            return None;
        }
        Err(e) => panic!("sqlite3: {e}"),
    };
    assert!(
        out.status.success(),
        "sqlite3 failed: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    Some(())
}

const MOZ: &str = "CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, originAttributes TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, host TEXT, path TEXT, expiry INTEGER, lastAccessed INTEGER, creationTime INTEGER, isSecure INTEGER, isHttpOnly INTEGER, inBrowserElement INTEGER DEFAULT 0, sameSite INTEGER DEFAULT 0, rawSameSite INTEGER DEFAULT 0, schemeMap INTEGER DEFAULT 0, CONSTRAINT moz_uniqueid UNIQUE (name, host, path, originAttributes));";

fn insert(name: &str, value: &str, host: &str) -> String {
    format!(
        "INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('{name}', '{value}', '{host}', '/', 4000000000, 1, 1, 1, 1);"
    )
}

/// `name` → `value` for every row of `moz_cookies`.
fn values(db: &Db) -> std::collections::BTreeMap<String, String> {
    let t = db.table("moz_cookies").unwrap();
    let (n, v) = (t.col("name"), t.col("value"));
    db.rows(&t)
        .unwrap()
        .iter()
        .map(|r| {
            (
                r.at(n).text().unwrap().to_owned(),
                r.at(v).text().unwrap_or_default().to_owned(),
            )
        })
        .collect()
}

/// A WAL database caught before any checkpoint: rows `base*` in the main file, then two
/// more transactions (`one`, then `two`) only in the `-wal`. Its main file and WAL are
/// copied while the writer still holds them, as a browser would.
struct Snapshot {
    _tmp: tempfile::TempDir,
    db: PathBuf,
}

fn snapshot() -> Option<Snapshot> {
    let tmp = tempfile::tempdir().unwrap();
    let live = tmp.path().join("live.sqlite");
    let snap = tmp.path().join("cookies.sqlite");
    let big = "replace(hex(zeroblob(3000)), '00', 'ab')";
    let sql = format!(
        "PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; {MOZ}
         WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1500)
           INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly)
           SELECT 'base' || x, 'v' || x, 'h' || x || '.example.com', '/', 4000000000, 1, 0 FROM c;
         INSERT INTO moz_cookies(name, value, host, path) VALUES ('big', {big}, 'big.example.com', '/');
         PRAGMA wal_checkpoint(TRUNCATE);
         {}
         {}
         .system cp {live} {snap} && cp {live}-wal {snap}-wal
        ",
        insert("one", "wal-only-value-one", "one.example.com"),
        insert("two", "wal-only-value-two", "two.example.com"),
        live = live.display(),
        snap = snap.display(),
    );
    sqlite(&live, &sql)?;
    assert!(wal_path(&snap).is_file(), "the WAL was caught");
    Some(Snapshot {
        _tmp: tmp,
        db: snap,
    })
}

/// The WAL's frames: (offset, page, commit size).
fn frames(wal: &[u8]) -> Vec<(usize, u32, u32)> {
    let page = u32::from_be_bytes(wal[8..12].try_into().unwrap()) as usize;
    let mut out = Vec::new();
    let mut at = 32;
    while at + 24 + page <= wal.len() {
        let pg = u32::from_be_bytes(wal[at..at + 4].try_into().unwrap());
        let commit = u32::from_be_bytes(wal[at + 4..at + 8].try_into().unwrap());
        out.push((at, pg, commit));
        at += 24 + page;
    }
    out
}

/// The SQLite WAL checksum, to forge a frame that is valid but not committed.
fn checksum(big_endian: bool, data: &[u8], mut s: (u32, u32)) -> (u32, u32) {
    for c in data.chunks(8) {
        let w = |b: &[u8]| {
            let a: [u8; 4] = b.try_into().unwrap();
            if big_endian {
                u32::from_be_bytes(a)
            } else {
                u32::from_le_bytes(a)
            }
        };
        s.0 = s.0.wrapping_add(w(&c[..4])).wrapping_add(s.1);
        s.1 = s.1.wrapping_add(w(&c[4..])).wrapping_add(s.0);
    }
    s
}

#[test]
fn rows_come_from_the_main_file_and_the_wal() {
    let Some(s) = snapshot() else { return };
    let db = Db::open(&s.db).unwrap();
    let v = values(&db);
    assert_eq!(v.len(), 1500 + 3, "every row, over several b-tree levels");
    assert_eq!(v["base1"], "v1");
    assert_eq!(v["base1500"], "v1500");
    assert_eq!(v["one"], "wal-only-value-one", "a row only the WAL holds");
    assert_eq!(v["two"], "wal-only-value-two");
    assert_eq!(v["big"].len(), 6000, "a value over overflow pages");
    assert!(v["big"].bytes().all(|b| b == b'a' || b == b'b'));

    // Without its WAL, the main file alone has only what was checkpointed.
    std::fs::remove_file(wal_path(&s.db)).unwrap();
    let v = values(&Db::open(&s.db).unwrap());
    assert_eq!(v.len(), 1501);
    assert!(!v.contains_key("one") && !v.contains_key("two"));
}

#[test]
fn a_trailing_transaction_with_no_commit_frame_is_left_out() {
    let Some(s) = snapshot() else { return };
    let wal_file = wal_path(&s.db);
    let mut wal = std::fs::read(&wal_file).unwrap();
    let all = frames(&wal);
    let (last, _, commit) = *all.last().unwrap();
    assert!(commit > 0);
    // Make the last frame an uncommitted one, with checksums that still hold.
    wal[last + 4..last + 8].copy_from_slice(&0u32.to_be_bytes());
    let big_endian = wal[3] == 0x83;
    let page = u32::from_be_bytes(wal[8..12].try_into().unwrap()) as usize;
    let mut sum = checksum(big_endian, &wal[..24], (0, 0));
    for (at, ..) in &all {
        sum = checksum(big_endian, &wal[*at..*at + 8], sum);
        sum = checksum(big_endian, &wal[*at + 24..*at + 24 + page], sum);
        wal[*at + 16..*at + 20].copy_from_slice(&sum.0.to_be_bytes());
        wal[*at + 20..*at + 24].copy_from_slice(&sum.1.to_be_bytes());
    }
    std::fs::write(&wal_file, &wal).unwrap();
    let v = values(&Db::open(&s.db).unwrap());
    assert_eq!(v["one"], "wal-only-value-one");
    assert!(
        !v.contains_key("two"),
        "the uncommitted transaction isn't read"
    );
}

#[test]
fn a_frame_with_a_bad_checksum_ends_the_wal() {
    let Some(s) = snapshot() else { return };
    let wal_file = wal_path(&s.db);
    let mut wal = std::fs::read(&wal_file).unwrap();
    let all = frames(&wal);
    let commits: Vec<usize> = all
        .iter()
        .enumerate()
        .filter(|(_, f)| f.2 > 0)
        .map(|(i, _)| i)
        .collect();
    assert_eq!(commits.len(), 2, "two transactions in the WAL: {all:?}");
    // Damage the first frame of the second transaction.
    let (at, ..) = all[commits[0] + 1];
    wal[at + 24 + 100] ^= 0xff;
    std::fs::write(&wal_file, &wal).unwrap();
    let v = values(&Db::open(&s.db).unwrap());
    assert_eq!(v["one"], "wal-only-value-one");
    assert!(!v.contains_key("two"));

    // A WAL whose header is damaged is ignored whole.
    wal[24] ^= 0xff;
    std::fs::write(&wal_file, &wal).unwrap();
    let v = values(&Db::open(&s.db).unwrap());
    assert!(!v.contains_key("one"));
    assert_eq!(v.len(), 1501);
}

#[test]
fn short_rows_rowids_and_refusals() {
    let tmp = tempfile::tempdir().unwrap();
    let db = tmp.path().join("t.sqlite");
    let sql = format!(
        "{MOZ} {} ALTER TABLE moz_cookies ADD COLUMN isPartitionedAttributeSet INTEGER DEFAULT 0;
         INSERT INTO moz_cookies(id, name, value, host, path, isPartitionedAttributeSet)
           VALUES (77, 'after', 'x', 'b.example.com', '/', 1);
         CREATE TABLE \"quoted name\" (\"a b\" TEXT, [c] INTEGER);
         INSERT INTO \"quoted name\" VALUES ('x', 3);
         CREATE TABLE norow (k TEXT PRIMARY KEY, v TEXT) WITHOUT ROWID;",
        insert("before", "y", "a.example.com"),
    );
    let Some(()) = sqlite(&db, &sql) else { return };
    let d = Db::open(&db).unwrap();
    let t = d.table("moz_cookies").unwrap();
    assert_eq!(t.rowid_column, Some(0));
    let rows = d.rows(&t).unwrap();
    let (id, flag, name) = (
        t.col("id"),
        t.col("isPartitionedAttributeSet"),
        t.col("name"),
    );
    let before = rows
        .iter()
        .find(|r| r.at(name).text() == Some("before"))
        .unwrap();
    let after = rows
        .iter()
        .find(|r| r.at(name).text() == Some("after"))
        .unwrap();
    assert_eq!(
        *before.at(flag),
        Value::Null,
        "a row older than the column is short"
    );
    assert_eq!(after.at(flag).int(), Some(1));
    assert_eq!(
        after.at(id).int(),
        Some(77),
        "INTEGER PRIMARY KEY is the rowid"
    );
    assert_eq!(before.at(id).int(), Some(before.rowid));
    let q = d.table("QUOTED NAME").unwrap();
    assert_eq!(q.columns, ["a b", "c"]);
    assert_eq!(d.rows(&q).unwrap()[0].at(q.col("c")).int(), Some(3));
    assert_eq!(
        d.table("norow"),
        Err(SqlError::WithoutRowid("norow".into()))
    );
    assert_eq!(d.table("nothing"), Err(SqlError::NoTable("nothing".into())));
    assert!(matches!(
        Db::open(&tmp.path().join("missing.sqlite")),
        Err(SqlError::Missing)
    ));
    std::fs::write(tmp.path().join("junk.sqlite"), vec![7u8; 4096]).unwrap();
    assert!(matches!(
        Db::open(&tmp.path().join("junk.sqlite")),
        Err(SqlError::Corrupt(_))
    ));
}

#[test]
fn reading_never_writes_or_locks() {
    let Some(s) = snapshot() else { return };
    let dir = s.db.parent().unwrap();
    let before: Vec<_> = std::fs::read_dir(dir)
        .unwrap()
        .flatten()
        .map(|e| (e.file_name(), std::fs::read(e.path()).unwrap()))
        .collect();
    let _ = values(&Db::open(&s.db).unwrap());
    let mut after: Vec<_> = std::fs::read_dir(dir)
        .unwrap()
        .flatten()
        .map(|e| (e.file_name(), std::fs::read(e.path()).unwrap()))
        .collect();
    let mut before = before;
    before.sort();
    after.sort();
    assert!(before == after, "no file was made or changed");
}

#[test]
fn firefox_cookies_are_read_with_their_attributes() {
    let tmp = tempfile::tempdir().unwrap();
    let db = tmp.path().join("cookies.sqlite");
    let sql = format!(
        "{MOZ}
         INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite)
           VALUES ('sid', 'firefox-value-not-real', '.example.com', '/app', 1767225600000, 1, 1, 2, 2);
         INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite)
           VALUES ('host', 'h', 'www.example.com', '/', 0, 0, 0, 0, 0);
         INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite, originAttributes)
           VALUES ('contained', 'c', 'example.com', '/', 4000000000, 1, 0, 1, 1, '^userContextId=1');
         INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly)
           VALUES ('ip', 'i', '127.0.0.1', '/', 4000000000, 0, 0);
         PRAGMA user_version = 16;"
    );
    let Some(()) = sqlite(&db, &sql) else { return };
    let h = mixtape_client::cookies::firefox::read(&db).unwrap();
    assert_eq!(h.schema, 16);
    assert_eq!(h.skipped, 2, "a container's cookie and an IP host's");
    assert_eq!(h.cookies.len(), 2);
    let sid = h.cookies.iter().find(|c| c.meta.key.name == "sid").unwrap();
    assert_eq!(sid.meta.key.domain, "example.com");
    assert_eq!(sid.meta.key.path, "/app");
    assert!(!sid.meta.host_only && sid.meta.secure && sid.meta.http_only);
    assert_eq!(sid.meta.same_site, mixtape_core::cookies::SameSite::Strict);
    assert_eq!(
        sid.meta.expires,
        Some(1_767_225_600),
        "milliseconds read as seconds"
    );
    assert_eq!(sid.len, "firefox-value-not-real".len());
    assert_eq!(sid.value.expose(), "firefox-value-not-real");
    let host = h
        .cookies
        .iter()
        .find(|c| c.meta.key.name == "host")
        .unwrap();
    assert!(host.meta.host_only);
    assert_eq!(host.meta.expires, None);
    assert_eq!(
        host.meta.same_site,
        mixtape_core::cookies::SameSite::Unspecified,
        "0 without Secure or a raw value is no attribute"
    );
}

/// A SQLite varint.
fn varint(mut v: u64) -> Vec<u8> {
    let mut groups = vec![u8::try_from(v & 0x7f).unwrap()];
    v >>= 7;
    while v > 0 {
        groups.push(0x80 | u8::try_from(v & 0x7f).unwrap());
        v >>= 7;
    }
    groups.reverse();
    groups
}

/// A one-page (1024-byte) database whose `sqlite_schema` leaf holds one cell claiming
/// ~250 MiB: its first 103 bytes on the page, the rest said to start on page `next`.
fn claims_a_huge_cell(next: u32) -> Vec<u8> {
    let total: u64 = 103 + 1020 * 257_000;
    assert!(total > 249 << 20);
    let mut main = vec![0u8; 1024];
    main[..16].copy_from_slice(b"SQLite format 3\0");
    main[16..18].copy_from_slice(&1024u16.to_be_bytes());
    main[18] = 1;
    main[19] = 1;
    main[21] = 64;
    main[22] = 32;
    main[23] = 32;
    for at in [24, 28, 56, 92] {
        main[at..at + 4].copy_from_slice(&1u32.to_be_bytes());
    }
    let at: u16 = 120;
    main[100] = 0x0D;
    main[103..105].copy_from_slice(&1u16.to_be_bytes());
    main[105..107].copy_from_slice(&at.to_be_bytes());
    main[108..110].copy_from_slice(&at.to_be_bytes());
    let mut cell = varint(total);
    cell.extend(varint(1));
    cell.extend(std::iter::repeat_n(0u8, 103));
    cell.extend_from_slice(&next.to_be_bytes());
    let at = usize::from(at);
    main[at..at + cell.len()].copy_from_slice(&cell);
    main
}

#[test]
fn a_tiny_database_claiming_a_huge_cell_is_refused_without_reserving_it() {
    let db = Db::from_bytes(claims_a_huge_cell(2).into(), Vec::new().into()).unwrap();
    assert_eq!(
        db.table("moz_cookies"),
        Err(SqlError::Corrupt("an overflow page is missing"))
    );
    let db = Db::from_bytes(claims_a_huge_cell(1).into(), Vec::new().into()).unwrap();
    assert_eq!(
        db.table("moz_cookies"),
        Err(SqlError::Corrupt("an overflow chain breaks or loops"))
    );
}
