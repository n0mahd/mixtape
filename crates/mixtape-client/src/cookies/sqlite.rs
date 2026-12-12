//! A read-only SQLite reader, enough to read a browser's cookie tables while the browser
//! runs: it never opens a file for writing, never takes a lock and never makes a temp
//! file. It reads the `-wal` file, the database, then the `-wal` again, and starts over
//! (at most three times) when a checkpoint moved the WAL meanwhile; then it lays the WAL's
//! committed frames over the database's pages, newest frame per page, as SQLite's own
//! readers do.
//!
//! What it reads: the file header, the WAL header and frames (salts and cumulative
//! checksums checked, frames after the last commit left out), table b-trees (interior
//! `0x05` and leaf `0x0D` pages) with their overflow chains, records, and `sqlite_schema`
//! for a table's root page and its `CREATE TABLE` columns. `WITHOUT ROWID` tables are
//! refused. Everything read is held in memory that is zeroed when dropped: cookie values
//! are in it.

use std::collections::{HashMap, HashSet};
use std::io::Read as _;
use std::path::{Path, PathBuf};

use zeroize::Zeroizing;

/// The largest database (or WAL) file read.
pub const MAX_FILE: u64 = 256 << 20;
/// How deep a b-tree may go before it is taken for a corrupt or cyclic one.
const MAX_DEPTH: usize = 64;
const WAL_HEADER: usize = 32;
const FRAME_HEADER: usize = 24;

/// Why a database couldn't be read. Never carries a value from it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum SqlError {
    /// The file isn't there.
    Missing,
    /// It couldn't be read (permission, I/O).
    Io(String),
    /// It is bigger than [`MAX_FILE`].
    TooBig,
    /// It kept changing while it was read.
    Busy,
    /// It isn't a SQLite database, or is damaged.
    Corrupt(&'static str),
    /// The table isn't there.
    NoTable(String),
    /// The table is `WITHOUT ROWID`, which this reader doesn't walk.
    WithoutRowid(String),
}

impl std::fmt::Display for SqlError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Missing => f.write_str("the file isn't there"),
            Self::Io(e) => write!(f, "it couldn't be read ({e})"),
            Self::TooBig => write!(f, "it is over {} MiB", MAX_FILE >> 20),
            Self::Busy => f.write_str("it kept changing while it was read"),
            Self::Corrupt(why) => write!(f, "it isn't a readable SQLite database ({why})"),
            Self::NoTable(t) => write!(f, "it has no {t} table"),
            Self::WithoutRowid(t) => write!(f, "its {t} table is WITHOUT ROWID"),
        }
    }
}

impl std::error::Error for SqlError {}

/// One value in a row. Text and blobs are zeroed when dropped.
#[derive(Clone, PartialEq)]
pub enum Value {
    Null,
    Int(i64),
    Real(f64),
    Text(Zeroizing<Vec<u8>>),
    Blob(Zeroizing<Vec<u8>>),
}

impl std::fmt::Debug for Value {
    /// Never shows text or blob bytes: they may be a cookie's value.
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Null => f.write_str("Null"),
            Self::Int(i) => write!(f, "Int({i})"),
            Self::Real(r) => write!(f, "Real({r})"),
            Self::Text(t) => write!(f, "Text({} bytes)", t.len()),
            Self::Blob(b) => write!(f, "Blob({} bytes)", b.len()),
        }
    }
}

impl Value {
    /// An integer, a real truncated, else None.
    #[must_use]
    pub fn int(&self) -> Option<i64> {
        match self {
            Self::Int(i) => Some(*i),
            #[allow(clippy::cast_possible_truncation, reason = "SQLite's own affinity")]
            Self::Real(r) => Some(*r as i64),
            _ => None,
        }
    }

    /// Text or blob bytes; empty for anything else.
    #[must_use]
    pub fn bytes(&self) -> &[u8] {
        match self {
            Self::Text(b) | Self::Blob(b) => b,
            _ => &[],
        }
    }

    /// Text as a `&str`, when it is UTF-8.
    #[must_use]
    pub fn text(&self) -> Option<&str> {
        match self {
            Self::Text(b) | Self::Blob(b) => std::str::from_utf8(b).ok(),
            _ => None,
        }
    }
}

/// A table's root page and columns.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Table {
    pub name: String,
    pub root: u32,
    /// Column names, lowercase, in order.
    pub columns: Vec<String>,
    /// The `INTEGER PRIMARY KEY` column, which holds the rowid.
    pub rowid_column: Option<usize>,
}

impl Table {
    /// The position of `column`, case-insensitively.
    #[must_use]
    pub fn col(&self, column: &str) -> Option<usize> {
        let c = column.to_ascii_lowercase();
        self.columns.iter().position(|n| *n == c)
    }
}

/// One row: its rowid and a value per column (a short row's missing columns are Null).
#[derive(Debug)]
pub struct Row {
    pub rowid: i64,
    pub values: Vec<Value>,
}

impl Row {
    /// The value at `col`, Null when there is no such column.
    #[must_use]
    pub fn at(&self, col: Option<usize>) -> &Value {
        col.and_then(|i| self.values.get(i)).unwrap_or(&Value::Null)
    }
}

/// A leaf cell: its rowid and payload.
type Cell = (i64, Zeroizing<Vec<u8>>);

/// A database read whole into memory, with its WAL's committed frames laid over it.
pub struct Db {
    main: Zeroizing<Vec<u8>>,
    wal: Zeroizing<Vec<u8>>,
    /// Page number → offset of its newest committed frame's page data in `wal`.
    overlay: HashMap<u32, usize>,
    page_size: usize,
    usable: usize,
    pages: u32,
}

impl std::fmt::Debug for Db {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Db")
            .field("page_size", &self.page_size)
            .field("pages", &self.pages)
            .field("wal_frames", &self.overlay.len())
            .finish_non_exhaustive()
    }
}

/// The `-wal` file beside a database.
#[must_use]
pub fn wal_path(db: &Path) -> PathBuf {
    let mut p = db.as_os_str().to_owned();
    p.push("-wal");
    PathBuf::from(p)
}

/// The `-journal` file beside a database (rollback-journal mode, as Chromium uses).
fn journal_path(db: &Path) -> PathBuf {
    let mut p = db.as_os_str().to_owned();
    p.push("-journal");
    PathBuf::from(p)
}

/// A file's bytes, or None when it isn't there. Opened read-only; the length is checked
/// before and while reading, so a file growing past the cap is refused.
fn read_capped(path: &Path) -> Result<Option<Zeroizing<Vec<u8>>>, SqlError> {
    let file = match std::fs::File::open(path) {
        Ok(f) => f,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(SqlError::Io(e.kind().to_string())),
    };
    let len = file
        .metadata()
        .map_err(|e| SqlError::Io(e.kind().to_string()))?
        .len();
    if len > MAX_FILE {
        return Err(SqlError::TooBig);
    }
    // Sized once (plus room to notice growth), so no copy is left behind by a grow.
    let cap = usize::try_from(len).unwrap_or(0).saturating_add(64 * 1024);
    let mut buf = Zeroizing::new(Vec::with_capacity(cap));
    file.take(MAX_FILE + 1)
        .read_to_end(&mut buf)
        .map_err(|e| SqlError::Io(e.kind().to_string()))?;
    if buf.len() as u64 > MAX_FILE {
        return Err(SqlError::TooBig);
    }
    Ok(Some(buf))
}

/// Like [`read_capped`], but refuses symlinks on the file or its parent directory via
/// `O_NOFOLLOW | O_NONBLOCK` and `(dev, ino)` verification.
fn read_capped_no_symlinks(path: &Path) -> Result<Option<Zeroizing<Vec<u8>>>, SqlError> {
    match mixtape_fs::safe_path::read_bounded_regular(path, MAX_FILE) {
        Ok(bytes) => Ok(Some(Zeroizing::new(bytes))),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(e) if e.kind() == std::io::ErrorKind::FileTooLarge => Err(SqlError::TooBig),
        Err(e) => Err(SqlError::Io(e.kind().to_string())),
    }
}

fn be16(b: &[u8], at: usize) -> Option<u16> {
    Some(u16::from_be_bytes(b.get(at..at + 2)?.try_into().ok()?))
}

fn be32(b: &[u8], at: usize) -> Option<u32> {
    Some(u32::from_be_bytes(b.get(at..at + 4)?.try_into().ok()?))
}

/// SQLite's WAL checksum over `data` (a multiple of 8 bytes), continuing from `s`.
fn wal_checksum(big_endian: bool, data: &[u8], mut s: (u32, u32)) -> (u32, u32) {
    for pair in data.as_chunks::<8>().0 {
        let word = |b: &[u8]| {
            let a: [u8; 4] = b.try_into().unwrap_or_default();
            if big_endian {
                u32::from_be_bytes(a)
            } else {
                u32::from_le_bytes(a)
            }
        };
        let (x0, x1) = (word(&pair[..4]), word(&pair[4..]));
        s.0 = s.0.wrapping_add(x0).wrapping_add(s.1);
        s.1 = s.1.wrapping_add(x1).wrapping_add(s.0);
    }
    s
}

/// What a WAL holds: its page size, the committed frames' page offsets, and the database
/// size in pages at the last commit.
#[derive(Debug, Default)]
struct WalIndex {
    page_size: usize,
    overlay: HashMap<u32, usize>,
    db_pages: Option<u32>,
}

/// The WAL header's identity (checkpoint sequence and salts): when it changes between
/// two reads, a checkpoint restarted the WAL meanwhile.
fn wal_identity(wal: Option<&[u8]>) -> Option<[u8; 12]> {
    wal.and_then(|w| w.get(12..24)?.try_into().ok())
}

/// Walks a WAL's frames, keeping those up to the last valid commit frame.
fn index_wal(wal: &[u8]) -> WalIndex {
    let mut out = WalIndex::default();
    if wal.len() < WAL_HEADER {
        return out;
    }
    let big_endian = match be32(wal, 0) {
        Some(0x377f_0682) => false,
        Some(0x377f_0683) => true,
        _ => return out,
    };
    let page_size = be32(wal, 8).unwrap_or(0) as usize;
    if !(512..=65536).contains(&page_size) || !page_size.is_power_of_two() {
        return out;
    }
    let header_sum = wal_checksum(big_endian, &wal[..24], (0, 0));
    if Some(header_sum.0) != be32(wal, 24) || Some(header_sum.1) != be32(wal, 28) {
        return out;
    }
    let salts = &wal[16..24];
    out.page_size = page_size;
    let mut sum = header_sum;
    let mut pending: HashMap<u32, usize> = HashMap::new();
    let mut at = WAL_HEADER;
    while at + FRAME_HEADER + page_size <= wal.len() {
        let frame = &wal[at..at + FRAME_HEADER];
        let page = be32(frame, 0).unwrap_or(0);
        let commit = be32(frame, 4).unwrap_or(0);
        if &frame[8..16] != salts || page == 0 {
            break;
        }
        let data = &wal[at + FRAME_HEADER..at + FRAME_HEADER + page_size];
        sum = wal_checksum(big_endian, &frame[..8], sum);
        sum = wal_checksum(big_endian, data, sum);
        if Some(sum.0) != be32(frame, 16) || Some(sum.1) != be32(frame, 20) {
            break;
        }
        pending.insert(page, at + FRAME_HEADER);
        if commit > 0 {
            out.overlay.extend(pending.drain());
            out.db_pages = Some(commit);
        }
        at += FRAME_HEADER + page_size;
    }
    out
}

impl Db {
    /// Reads the database at `path` and its WAL, read-only.
    ///
    /// # Errors
    /// The file is missing, unreadable, too big, kept changing, or isn't a database.
    pub fn open(path: &Path) -> Result<Self, SqlError> {
        Self::open_with(path, false)
    }

    /// Reads the database at `path` and its WAL read-only while strictly refusing symlinks
    /// on the database, its WAL, and their parent directory.
    ///
    /// # Errors
    /// The file is missing, a symlink, unreadable, too big, kept changing, or isn't a database.
    pub fn open_no_symlinks(path: &Path) -> Result<Self, SqlError> {
        Self::open_with(path, true)
    }

    fn open_with(path: &Path, refuse_symlinks: bool) -> Result<Self, SqlError> {
        let wal = wal_path(path);
        let reader = if refuse_symlinks {
            read_capped_no_symlinks
        } else {
            read_capped
        };
        let meta_fn = |p: &Path| {
            if refuse_symlinks {
                std::fs::symlink_metadata(p)
            } else {
                std::fs::metadata(p)
            }
        };
        for attempt in 0..3 {
            if attempt > 0 {
                std::thread::sleep(std::time::Duration::from_millis(50 * attempt));
            }
            // A rollback journal with content: a writer is committing, or crashed mid-way
            // (a hot journal the next writer rolls back). Either way, not now.
            if meta_fn(&journal_path(path)).is_ok_and(|m| m.is_file() && m.len() > 0) {
                continue;
            }
            let stamp = |p: &Path| {
                meta_fn(p)
                    .ok()
                    .filter(std::fs::Metadata::is_file)
                    .map(|m| (m.len(), m.modified().ok()))
            };
            let wal_before = reader(&wal)?;
            let main_stamp = stamp(path);
            let Some(main) = reader(path)? else {
                return Err(SqlError::Missing);
            };
            let wal_after = reader(&wal)?;
            let same_wal = wal_identity(wal_before.as_ref().map(|w| w.as_slice()))
                == wal_identity(wal_after.as_ref().map(|w| w.as_slice()));
            if !same_wal || stamp(path) != main_stamp {
                continue;
            }
            return Self::from_bytes(main, wal_after.unwrap_or_default());
        }
        Err(SqlError::Busy)
    }

    /// A database from its bytes and its WAL's (empty for none).
    ///
    /// # Errors
    /// They aren't a database.
    pub fn from_bytes(main: Zeroizing<Vec<u8>>, wal: Zeroizing<Vec<u8>>) -> Result<Self, SqlError> {
        let idx = index_wal(&wal);
        let (page_size, reserved) = if main.len() >= 100 {
            if !main.starts_with(b"SQLite format 3\0") {
                return Err(SqlError::Corrupt("no SQLite header"));
            }
            let raw = be16(&main, 16).unwrap_or(0);
            let ps = if raw == 1 { 65536 } else { usize::from(raw) };
            if main.get(56..60) != Some(&[0, 0, 0, 1]) && main.get(56..60) != Some(&[0, 0, 0, 0]) {
                return Err(SqlError::Corrupt("text isn't UTF-8"));
            }
            (ps, usize::from(main[20]))
        } else if idx.page_size > 0 {
            // A database only its WAL holds yet.
            (idx.page_size, 0)
        } else {
            return Err(SqlError::Corrupt("too short"));
        };
        if !(512..=65536).contains(&page_size) || !page_size.is_power_of_two() {
            return Err(SqlError::Corrupt("bad page size"));
        }
        let (overlay, wal_pages) = if idx.page_size == page_size {
            (idx.overlay, idx.db_pages)
        } else {
            (HashMap::new(), None)
        };
        let usable = page_size.saturating_sub(reserved);
        if usable < 480 {
            return Err(SqlError::Corrupt("bad reserved space"));
        }
        let file_pages = u32::try_from(main.len() / page_size).unwrap_or(u32::MAX);
        let header_pages =
            (main.len() >= 100 && be32(&main, 24).is_some() && be32(&main, 24) == be32(&main, 92))
                .then(|| be32(&main, 28).unwrap_or(0))
                .filter(|n| *n > 0);
        let pages = wal_pages.or(header_pages).unwrap_or(file_pages);
        let db = Self {
            main,
            wal,
            overlay,
            page_size,
            usable,
            pages,
        };
        if db.page(1).is_none() {
            return Err(SqlError::Corrupt("no first page"));
        }
        Ok(db)
    }

    /// Page `n` (1-based), from the WAL when it holds a committed frame for it.
    fn page(&self, n: u32) -> Option<&[u8]> {
        if n == 0 || n > self.pages {
            return None;
        }
        if let Some(&off) = self.overlay.get(&n) {
            return self.wal.get(off..off + self.page_size);
        }
        let start = (n as usize - 1) * self.page_size;
        self.main.get(start..start + self.page_size)
    }

    /// Every row of the table rooted at `root`, in rowid order.
    fn walk(&self, root: u32) -> Result<Vec<Cell>, SqlError> {
        let mut out = Vec::new();
        let mut visited = HashSet::new();
        // (page, depth), visited depth-first, children in order.
        let mut stack = vec![(root, 0usize)];
        while let Some((n, depth)) = stack.pop() {
            if depth > MAX_DEPTH || !visited.insert(n) {
                return Err(SqlError::Corrupt("a b-tree loops"));
            }
            let page = self.page(n).ok_or(SqlError::Corrupt("a page is missing"))?;
            let h = if n == 1 { 100 } else { 0 };
            let kind = *page.get(h).ok_or(SqlError::Corrupt("short page"))?;
            let cells = usize::from(be16(page, h + 3).ok_or(SqlError::Corrupt("short page"))?);
            match kind {
                0x05 => {
                    let right = be32(page, h + 8).ok_or(SqlError::Corrupt("short page"))?;
                    let mut children = Vec::with_capacity(cells + 1);
                    for i in 0..cells {
                        let ptr = usize::from(
                            be16(page, h + 12 + 2 * i).ok_or(SqlError::Corrupt("bad cell"))?,
                        );
                        children.push(be32(page, ptr).ok_or(SqlError::Corrupt("bad cell"))?);
                    }
                    children.push(right);
                    stack.extend(children.into_iter().rev().map(|c| (c, depth + 1)));
                }
                0x0D => {
                    for i in 0..cells {
                        let ptr = usize::from(
                            be16(page, h + 8 + 2 * i).ok_or(SqlError::Corrupt("bad cell"))?,
                        );
                        out.push(self.leaf_cell(page, ptr, &mut visited)?);
                    }
                }
                _ => return Err(SqlError::Corrupt("not a table b-tree page")),
            }
        }
        Ok(out)
    }

    /// One leaf cell's rowid and whole payload, following its overflow chain.
    #[allow(
        clippy::many_single_char_names,
        reason = "the file format's own U, X, M and K"
    )]
    fn leaf_cell(
        &self,
        page: &[u8],
        at: usize,
        visited: &mut HashSet<u32>,
    ) -> Result<Cell, SqlError> {
        let bad = SqlError::Corrupt("bad cell");
        let (len, a) = varint(page, at).ok_or_else(|| bad.clone())?;
        let (rowid, b) = varint(page, at + a).ok_or_else(|| bad.clone())?;
        let total = usize::try_from(len).map_err(|_| bad.clone())?;
        if total as u64 > MAX_FILE {
            return Err(bad);
        }
        let start = at + a + b;
        let u = self.usable;
        let x = u - 35;
        let local = if total <= x {
            total
        } else {
            let m = ((u - 12) * 32 / 255) - 23;
            let k = m + ((total - m) % (u - 4));
            if k <= x { k } else { m }
        };
        let head = page.get(start..start + local).ok_or_else(|| bad.clone())?;
        // The overflow chain is walked whole before anything is allocated, so a cell that
        // claims more than the file holds fails without reserving what it claims; and the
        // payload is allocated once, never reallocated with a value's bytes left behind.
        let mut chain: Vec<&[u8]> = Vec::new();
        if local < total {
            let mut next = be32(page, start + local).ok_or_else(|| bad.clone())?;
            let mut have = local;
            while have < total {
                if next == 0 || !visited.insert(next) {
                    return Err(SqlError::Corrupt("an overflow chain breaks or loops"));
                }
                let p = self
                    .page(next)
                    .ok_or(SqlError::Corrupt("an overflow page is missing"))?;
                let take = (total - have).min(u - 4);
                chain.push(p.get(4..4 + take).ok_or_else(|| bad.clone())?);
                have += take;
                next = be32(p, 0).ok_or_else(|| bad.clone())?;
            }
        }
        let mut payload = Zeroizing::new(Vec::with_capacity(total));
        payload.extend_from_slice(head);
        for part in chain {
            payload.extend_from_slice(part);
        }
        #[allow(
            clippy::cast_possible_wrap,
            reason = "a rowid is a signed 64-bit varint"
        )]
        Ok((rowid as i64, payload))
    }

    /// The table called `name` (case-insensitive), from `sqlite_schema`.
    ///
    /// # Errors
    /// The schema can't be read, there is no such table, or it is `WITHOUT ROWID`.
    pub fn table(&self, name: &str) -> Result<Table, SqlError> {
        for (_, payload) in self.walk(1)? {
            let v = record(&payload)?;
            let field = |i: usize| v.get(i).and_then(Value::text).unwrap_or_default();
            if !field(0).eq_ignore_ascii_case("table") || !field(1).eq_ignore_ascii_case(name) {
                continue;
            }
            let root = v
                .get(3)
                .and_then(Value::int)
                .and_then(|r| u32::try_from(r).ok())
                .filter(|r| *r > 0)
                .ok_or(SqlError::Corrupt("a table has no root page"))?;
            let (columns, rowid_column) =
                columns(field(4)).ok_or_else(|| SqlError::WithoutRowid(name.to_owned()))?;
            return Ok(Table {
                name: name.to_owned(),
                root,
                columns,
                rowid_column,
            });
        }
        Err(SqlError::NoTable(name.to_owned()))
    }

    /// `PRAGMA user_version`: the schema version an app (Firefox) keeps in the header.
    #[must_use]
    pub fn user_version(&self) -> i64 {
        self.page(1)
            .and_then(|p| be32(p, 60))
            .map_or(0, |v| i64::from(v.cast_signed()))
    }

    /// Every row of `table`.
    ///
    /// # Errors
    /// Its b-tree or a record is damaged.
    pub fn rows(&self, table: &Table) -> Result<Vec<Row>, SqlError> {
        let mut out = Vec::new();
        for (rowid, payload) in self.walk(table.root)? {
            let mut values = record(&payload)?;
            values.resize(table.columns.len().max(values.len()), Value::Null);
            if let Some(i) = table.rowid_column
                && let Some(v) = values.get_mut(i)
                && *v == Value::Null
            {
                *v = Value::Int(rowid);
            }
            out.push(Row { rowid, values });
        }
        Ok(out)
    }

    /// Reads ONLY the UTF-8 text column at `text_col` for rows where `must_be_empty_col`
    /// (if given) is `Null` or zero-length, skipping every other column without decoding
    /// or copying its bytes (so `value` / `encrypted_value` columns are never read).
    ///
    /// # Errors
    /// Its b-tree or a record is damaged.
    pub fn column_texts(
        &self,
        table: &Table,
        text_col: usize,
        must_be_empty_col: Option<usize>,
    ) -> Result<Vec<String>, SqlError> {
        let mut out = Vec::new();
        for (_, payload) in self.walk(table.root)? {
            if let Some(text) = record_text_only(&payload, text_col, must_be_empty_col)? {
                out.push(text);
            }
        }
        Ok(out)
    }
}

/// Decodes ONLY `text_col` (and checks that `must_be_empty_col`, if present, is empty/null),
/// advancing past every other column without copying its bytes.
fn record_text_only(
    payload: &[u8],
    text_col: usize,
    must_be_empty_col: Option<usize>,
) -> Result<Option<String>, SqlError> {
    let bad = || SqlError::Corrupt("bad record");
    let (header_len, mut at) = varint(payload, 0).ok_or_else(bad)?;
    let header_len = usize::try_from(header_len).map_err(|_| bad())?;
    if header_len > payload.len() {
        return Err(bad());
    }
    let mut types = Vec::new();
    while at < header_len {
        let (t, n) = varint(payload, at).ok_or_else(bad)?;
        types.push(t);
        at += n;
    }
    let mut body = header_len;
    let mut found: Option<String> = None;
    for (idx, t) in types.into_iter().enumerate() {
        let len = match t {
            0 | 8 | 9 => 0,
            1..=4 => usize::try_from(t).unwrap_or(0),
            5 => 6,
            6 | 7 => 8,
            10 | 11 => return Err(bad()),
            _ => usize::try_from((t - 12) / 2).map_err(|_| bad())?,
        };
        let end = body.checked_add(len).ok_or_else(bad)?;
        if end > payload.len() {
            return Err(bad());
        }
        if must_be_empty_col == Some(idx) && len > 0 {
            return Ok(None);
        }
        if idx == text_col
            && t >= 12
            && len > 0
            && let Ok(s) = std::str::from_utf8(&payload[body..end])
        {
            found = Some(s.to_owned());
        }
        body = end;
    }
    Ok(found)
}

/// A SQLite varint at `at`: its value and length.
fn varint(b: &[u8], at: usize) -> Option<(u64, usize)> {
    let mut v: u64 = 0;
    for i in 0..9 {
        let byte = *b.get(at + i)?;
        if i == 8 {
            return Some(((v << 8) | u64::from(byte), 9));
        }
        v = (v << 7) | u64::from(byte & 0x7f);
        if byte & 0x80 == 0 {
            return Some((v, i + 1));
        }
    }
    None
}

/// A record's values.
fn record(payload: &[u8]) -> Result<Vec<Value>, SqlError> {
    let bad = || SqlError::Corrupt("bad record");
    let (header_len, mut at) = varint(payload, 0).ok_or_else(bad)?;
    let header_len = usize::try_from(header_len).map_err(|_| bad())?;
    if header_len > payload.len() {
        return Err(bad());
    }
    let mut types = Vec::new();
    while at < header_len {
        let (t, n) = varint(payload, at).ok_or_else(bad)?;
        types.push(t);
        at += n;
    }
    let mut body = header_len;
    let mut out = Vec::with_capacity(types.len());
    for t in types {
        let int = |n: usize, body: usize| -> Result<i64, SqlError> {
            let b = payload.get(body..body + n).ok_or_else(bad)?;
            let mut v: i64 = if b[0] & 0x80 != 0 { -1 } else { 0 };
            for &x in b {
                v = (v << 8) | i64::from(x);
            }
            Ok(v)
        };
        let (value, len) = match t {
            0 => (Value::Null, 0),
            1..=4 => {
                let n = usize::try_from(t).unwrap_or(0);
                (Value::Int(int(n, body)?), n)
            }
            5 => (Value::Int(int(6, body)?), 6),
            6 => (Value::Int(int(8, body)?), 8),
            7 => {
                let b: [u8; 8] = payload
                    .get(body..body + 8)
                    .and_then(|s| s.try_into().ok())
                    .ok_or_else(bad)?;
                (Value::Real(f64::from_be_bytes(b)), 8)
            }
            8 => (Value::Int(0), 0),
            9 => (Value::Int(1), 0),
            10 | 11 => return Err(bad()),
            _ => {
                let n = usize::try_from((t - 12) / 2).map_err(|_| bad())?;
                let bytes = payload.get(body..body + n).ok_or_else(bad)?;
                let mut held = Zeroizing::new(Vec::with_capacity(n));
                held.extend_from_slice(bytes);
                if t % 2 == 0 {
                    (Value::Blob(held), n)
                } else {
                    (Value::Text(held), n)
                }
            }
        };
        body += len;
        out.push(value);
    }
    Ok(out)
}

/// Splits `s` at commas outside parentheses and quotes.
fn split_top(s: &str) -> Vec<&str> {
    let mut out = Vec::new();
    let (mut depth, mut quote, mut start) = (0i32, None::<char>, 0usize);
    for (i, c) in s.char_indices() {
        if let Some(q) = quote {
            let closes = if q == '[' { c == ']' } else { c == q };
            if closes {
                quote = None;
            }
            continue;
        }
        match c {
            '\'' | '"' | '`' | '[' => quote = Some(c),
            '(' => depth += 1,
            ')' => depth -= 1,
            ',' if depth == 0 => {
                out.push(&s[start..i]);
                start = i + 1;
            }
            _ => {}
        }
    }
    out.push(&s[start..]);
    out
}

/// A name without its quotes, lowercase.
fn unquote(name: &str) -> String {
    let n = name.trim();
    let inner = match (n.chars().next(), n.chars().last()) {
        (Some('"'), Some('"'))
        | (Some('`'), Some('`'))
        | (Some('\''), Some('\''))
        | (Some('['), Some(']'))
            if n.len() >= 2 =>
        {
            &n[1..n.len() - 1]
        }
        _ => n,
    };
    inner.to_ascii_lowercase()
}

/// The first word of a column definition (a quoted name may hold spaces), and the rest.
fn first_word(def: &str) -> (&str, &str) {
    let d = def.trim_start();
    let close = match d.chars().next() {
        Some('"') => Some('"'),
        Some('`') => Some('`'),
        Some('[') => Some(']'),
        Some('\'') => Some('\''),
        _ => None,
    };
    let end = match close {
        Some(c) => d[1..].find(c).map_or(d.len(), |i| i + 2),
        None => d.find(char::is_whitespace).unwrap_or(d.len()),
    };
    (&d[..end], &d[end..])
}

/// A `CREATE TABLE` statement's column names and its `INTEGER PRIMARY KEY` column, or
/// None for a `WITHOUT ROWID` table.
#[must_use]
pub fn columns(sql: &str) -> Option<(Vec<String>, Option<usize>)> {
    let open = sql.find('(')?;
    let close = sql.rfind(')')?;
    if close <= open {
        return Some((Vec::new(), None));
    }
    let tail: String = sql[close + 1..]
        .split_whitespace()
        .collect::<Vec<_>>()
        .join(" ")
        .to_ascii_uppercase();
    if tail.contains("WITHOUT ROWID") {
        return None;
    }
    let mut cols = Vec::new();
    let mut rowid = None;
    for def in split_top(&sql[open + 1..close]) {
        let def = def.trim();
        if def.is_empty() {
            continue;
        }
        let upper = def
            .split_whitespace()
            .collect::<Vec<_>>()
            .join(" ")
            .to_ascii_uppercase();
        let constraint = [
            "CONSTRAINT ",
            "PRIMARY KEY",
            "UNIQUE",
            "CHECK",
            "FOREIGN KEY",
        ]
        .iter()
        .any(|k| upper.starts_with(k))
            && !def.starts_with(['"', '`', '[', '\'']);
        if constraint {
            continue;
        }
        let (name, rest) = first_word(def);
        let rest_upper = rest
            .split_whitespace()
            .collect::<Vec<_>>()
            .join(" ")
            .to_ascii_uppercase();
        if rest_upper.starts_with("INTEGER PRIMARY KEY") && !rest_upper.contains(" DESC") {
            rowid = Some(cols.len());
        }
        cols.push(unquote(name));
    }
    Some((cols, rowid))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn varints_read_as_sqlite_writes_them() {
        assert_eq!(varint(&[0x05], 0), Some((5, 1)));
        assert_eq!(varint(&[0x81, 0x00], 0), Some((128, 2)));
        assert_eq!(varint(&[0xff; 9], 0), Some((u64::MAX, 9)));
        assert_eq!(varint(&[0x81], 0), None);
    }

    #[test]
    fn column_lists_parse() {
        let (c, r) = columns(
            "CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, \"originAttributes\" TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, CONSTRAINT moz_uniqueid UNIQUE (name, host, path, originAttributes))",
        )
        .unwrap();
        assert_eq!(c, ["id", "originattributes", "name", "value"]);
        assert_eq!(r, Some(0));
        let (c, r) = columns(
            "CREATE TABLE cookies(creation_utc INTEGER NOT NULL,host_key TEXT NOT NULL,[top frame] TEXT DEFAULT 'a,b',value TEXT, UNIQUE (host_key, name), PRIMARY KEY(creation_utc))",
        )
        .unwrap();
        assert_eq!(c, ["creation_utc", "host_key", "top frame", "value"]);
        assert_eq!(r, None);
        assert!(columns("CREATE TABLE t (a TEXT PRIMARY KEY, b) WITHOUT ROWID").is_none());
        assert_eq!(
            columns("CREATE TABLE t(a integer primary key desc, b)")
                .unwrap()
                .1,
            None
        );
    }

    #[test]
    fn wal_checksums_follow_the_spec() {
        // Two words at a time: s0 += x0 + s1; s1 += x1 + s0.
        let data = [1u8, 0, 0, 0, 2, 0, 0, 0];
        assert_eq!(wal_checksum(false, &data, (0, 0)), (1, 3));
        let data = [0u8, 0, 0, 1, 0, 0, 0, 2];
        assert_eq!(wal_checksum(true, &data, (0, 0)), (1, 3));
        assert_eq!(wal_checksum(true, &data, (1, 3)), (5, 10));
    }

    #[test]
    fn values_never_show_their_bytes() {
        let v = Value::Text(Zeroizing::new(b"not-a-real-secret".to_vec()));
        assert_eq!(format!("{v:?}"), "Text(17 bytes)");
    }
}
