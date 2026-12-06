//! `.zip` in and out, without unpacking anything to disk.
//!
//! Reading trusts the central directory and checks each local header against it. It takes
//! only stored (0) and deflated (8) entries and refuses ZIP64, encryption, symlinks,
//! duplicate names, paths that aren't [`FilePath`]s, entries that inflate more than 100:1,
//! oversize files or versions, and more than 5,000 files. Every entry's CRC-32 is checked
//! as it streams into the store. `__MACOSX/` and `.DS_Store` are skipped, a single common
//! top-level folder is stripped, and a root `mixtape-artifact.json` or `sf.jsonc` becomes
//! the site's config.
//!
//! Writing streams deflated entries with data descriptors (flag bit 3), so an export
//! never holds a whole file in memory.

use std::collections::BTreeSet;
use std::io::{self, Read, Write};

use flate2::Compression;
use flate2::read::DeflateDecoder;
use flate2::write::DeflateEncoder;
use mixtape_core::artifacts::port::{ArtifactStore, StoreError};
use mixtape_core::artifacts::wire::WireFile;
use mixtape_core::artifacts::{FilePath, Publisher, VersionManifest, limits};
use thiserror::Error;

const EOCD: u32 = 0x0605_4b50;
const ZIP64_LOCATOR: u32 = 0x0706_4b50;
const CDH: u32 = 0x0201_4b50;
const LFH: u32 = 0x0403_4b50;
const DATA_DESCRIPTOR: u32 = 0x0807_4b50;

#[derive(Debug, Error)]
pub enum ZipError {
    #[error("That isn't a zip file Mixtape can read: {0}")]
    Malformed(&'static str),
    #[error("{0}")]
    Refused(String),
    #[error(transparent)]
    Store(#[from] StoreError),
}

fn malformed(why: &'static str) -> ZipError {
    ZipError::Malformed(why)
}

fn refused(why: impl Into<String>) -> ZipError {
    ZipError::Refused(why.into())
}

fn u16_at(b: &[u8], at: usize) -> Result<u16, ZipError> {
    b.get(at..at + 2)
        .map(|s| u16::from_le_bytes([s[0], s[1]]))
        .ok_or(malformed("cut short"))
}

fn u32_at(b: &[u8], at: usize) -> Result<u32, ZipError> {
    b.get(at..at + 4)
        .map(|s| u32::from_le_bytes([s[0], s[1], s[2], s[3]]))
        .ok_or(malformed("cut short"))
}

fn usize_of(v: u32) -> usize {
    usize::try_from(v).unwrap_or(usize::MAX)
}

/// One file entry, as the central directory names it.
#[derive(Debug, Clone)]
struct Entry {
    name: String,
    method: u16,
    crc: u32,
    csize: u64,
    usize: u64,
    data_at: usize,
}

/// What an import gives: files ready for `PublishStart`, and the config text.
#[derive(Debug, Clone, Default)]
pub struct Imported {
    pub files: Vec<WireFile>,
    pub config: Option<String>,
    /// Entries skipped on purpose (`__MACOSX/`, `.DS_Store`, folders).
    pub skipped: usize,
}

/// Reads the central directory and checks every entry against the rules above, without
/// inflating anything.
#[allow(clippy::too_many_lines)] // one pass over the directory, rule by rule
fn entries(b: &[u8]) -> Result<(Vec<Entry>, usize), ZipError> {
    if b.len() < 22 {
        return Err(malformed("too short"));
    }
    let lowest = b.len().saturating_sub(22 + 65_535);
    let eocd = (lowest..=b.len() - 22)
        .rev()
        .find(|&i| u32_at(b, i).ok() == Some(EOCD))
        .ok_or(malformed("no end of central directory"))?;
    if eocd >= 20 && u32_at(b, eocd - 20)? == ZIP64_LOCATOR {
        return Err(refused(
            "ZIP64 archives aren't supported; zip a smaller site.",
        ));
    }
    let (disk, cd_disk) = (u16_at(b, eocd + 4)?, u16_at(b, eocd + 6)?);
    let count = u16_at(b, eocd + 10)?;
    let cd_size = u32_at(b, eocd + 12)?;
    let cd_at = u32_at(b, eocd + 16)?;
    if count == 0xFFFF || cd_size == 0xFFFF_FFFF || cd_at == 0xFFFF_FFFF {
        return Err(refused(
            "ZIP64 archives aren't supported; zip a smaller site.",
        ));
    }
    if disk != 0 || cd_disk != 0 || u16_at(b, eocd + 8)? != count {
        return Err(refused("Split zip archives aren't supported."));
    }
    let cd_at = usize_of(cd_at);
    if cd_at
        .checked_add(usize_of(cd_size))
        .is_none_or(|end| end > eocd)
    {
        return Err(malformed("central directory out of bounds"));
    }
    let mut out = Vec::new();
    let mut names = BTreeSet::new();
    let mut pos = cd_at;
    let mut total: u64 = 0;
    let mut files = 0usize;
    for _ in 0..count {
        if u32_at(b, pos)? != CDH {
            return Err(malformed("bad central directory entry"));
        }
        let made_by = u16_at(b, pos + 4)?;
        let flags = u16_at(b, pos + 8)?;
        let method = u16_at(b, pos + 10)?;
        let crc = u32_at(b, pos + 16)?;
        let csize = u32_at(b, pos + 20)?;
        let usz = u32_at(b, pos + 24)?;
        let nlen = usize::from(u16_at(b, pos + 28)?);
        let elen = usize::from(u16_at(b, pos + 30)?);
        let clen = usize::from(u16_at(b, pos + 32)?);
        let attrs = u32_at(b, pos + 38)?;
        let local = u32_at(b, pos + 42)?;
        let name_bytes = b
            .get(pos + 46..pos + 46 + nlen)
            .ok_or(malformed("cut short"))?;
        let extra = b
            .get(pos + 46 + nlen..pos + 46 + nlen + elen)
            .ok_or(malformed("cut short"))?;
        pos += 46 + nlen + elen + clen;
        if pos > eocd {
            return Err(malformed("central directory out of bounds"));
        }
        if csize == 0xFFFF_FFFF || usz == 0xFFFF_FFFF || local == 0xFFFF_FFFF || has_zip64(extra) {
            return Err(refused(
                "ZIP64 archives aren't supported; zip a smaller site.",
            ));
        }
        let name = std::str::from_utf8(name_bytes)
            .map_err(|_| refused("A file name in the zip isn't UTF-8."))?
            .to_owned();
        if flags & 0x0001 != 0 || flags & 0x0040 != 0 {
            return Err(refused(format!(
                "{name} is encrypted; zip it without a password."
            )));
        }
        // Unix mode in the high bits, when the archive was made on Unix.
        if made_by >> 8 == 3 && (attrs >> 16) & 0o170_000 == 0o120_000 {
            return Err(refused(format!(
                "{name} is a symlink; zips may hold only files."
            )));
        }
        if !names.insert(name.clone()) {
            return Err(refused(format!("{name} is in the zip twice.")));
        }
        if name.ends_with('/') {
            continue;
        }
        if method != 0 && method != 8 {
            return Err(refused(format!(
                "{name} uses a compression Mixtape can't read; use plain zip (deflate)."
            )));
        }
        let (csize, usz) = (u64::from(csize), u64::from(usz));
        if method == 0 && csize != usz {
            return Err(malformed("stored entry sizes differ"));
        }
        if usz > limits::MAX_FILE_BYTES {
            return Err(refused(format!(
                "{name} is over {} MB.",
                limits::MAX_FILE_BYTES >> 20
            )));
        }
        if usz > csize.max(1).saturating_mul(limits::MAX_ZIP_RATIO) {
            return Err(refused(format!(
                "{name} inflates more than 100 to 1; that looks like a zip bomb."
            )));
        }
        total += usz;
        if total > limits::MAX_VERSION_BYTES {
            return Err(refused(format!(
                "The zip unpacks to more than {} MB.",
                limits::MAX_VERSION_BYTES >> 20
            )));
        }
        files += 1;
        if files > limits::MAX_FILES_PER_VERSION {
            return Err(refused("The zip holds more than 5,000 files."));
        }
        // The local header must agree with the central directory.
        let local = usize_of(local);
        if u32_at(b, local)? != LFH {
            return Err(malformed("bad local header"));
        }
        let lflags = u16_at(b, local + 6)?;
        let lmethod = u16_at(b, local + 8)?;
        let lnlen = usize::from(u16_at(b, local + 26)?);
        let lextra = usize::from(u16_at(b, local + 28)?);
        let lname = b
            .get(local + 30..local + 30 + lnlen)
            .ok_or(malformed("cut short"))?;
        if lname != name_bytes || lmethod != method || (lflags & 0x0001) != (flags & 0x0001) {
            return Err(refused(format!(
                "{name}: the zip's directory and its file headers disagree."
            )));
        }
        if lflags & 0x0008 == 0 {
            let (lcrc, lc, lu) = (
                u32_at(b, local + 14)?,
                u64::from(u32_at(b, local + 18)?),
                u64::from(u32_at(b, local + 22)?),
            );
            if lcrc != crc || lc != csize || lu != usz {
                return Err(refused(format!(
                    "{name}: the zip's directory and its file headers disagree."
                )));
            }
        }
        let data_at = local + 30 + lnlen + lextra;
        let end = data_at
            .checked_add(usize::try_from(csize).unwrap_or(usize::MAX))
            .ok_or(malformed("entry out of bounds"))?;
        if end > cd_at {
            return Err(malformed("entry out of bounds"));
        }
        out.push(Entry {
            name,
            method,
            crc,
            csize,
            usize: usz,
            data_at,
        });
    }
    let skipped = usize::from(count) - out.len();
    Ok((out, skipped))
}

fn has_zip64(extra: &[u8]) -> bool {
    let mut i = 0;
    while i + 4 <= extra.len() {
        let id = u16::from_le_bytes([extra[i], extra[i + 1]]);
        let len = usize::from(u16::from_le_bytes([extra[i + 2], extra[i + 3]]));
        if id == 0x0001 {
            return true;
        }
        i += 4 + len;
    }
    false
}

/// A reader that counts, checks the CRC-32 and the size at its end, and refuses more.
struct Checked<R> {
    inner: R,
    crc: crc32fast::Hasher,
    seen: u64,
    want_size: u64,
    want_crc: u32,
}

impl<R: Read> Read for Checked<R> {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        let n = self.inner.read(buf)?;
        self.seen += n as u64;
        if self.seen > self.want_size {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "an entry is longer than its header says",
            ));
        }
        self.crc.update(&buf[..n]);
        if n == 0 {
            let crc = std::mem::take(&mut self.crc).finalize();
            if self.seen != self.want_size || crc != self.want_crc {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "an entry's checksum doesn't match",
                ));
            }
        }
        Ok(n)
    }
}

fn skippable(name: &str) -> bool {
    name.starts_with("__MACOSX/") || name.rsplit('/').next() == Some(".DS_Store")
}

/// Streams every file of the zip in `bytes` into `store` as blobs and lists them for a
/// publish.
///
/// # Errors
/// The zip breaks a rule above, an entry fails its checksum, or the store refuses a blob.
pub fn import(
    store: &dyn ArtifactStore,
    by: &Publisher,
    bytes: &[u8],
) -> Result<Imported, ZipError> {
    let (all, mut skipped) = entries(bytes)?;
    let kept: Vec<Entry> = all
        .into_iter()
        .filter(|e| {
            let skip = skippable(&e.name);
            skipped += usize::from(skip);
            !skip
        })
        .collect();
    if kept.is_empty() {
        return Err(refused("The zip holds no files."));
    }
    // A single folder around everything is the zip's, not the site's.
    let prefix = kept[0]
        .name
        .split_once('/')
        .filter(|(top, _)| FilePath::new(top).is_ok())
        .map(|(top, _)| format!("{top}/"))
        .filter(|p| kept.iter().all(|e| e.name.starts_with(p.as_str())))
        .unwrap_or_default();
    let mut out = Imported {
        skipped,
        ..Imported::default()
    };
    let mut seen = BTreeSet::new();
    for e in kept {
        let rel = &e.name[prefix.len()..];
        if !seen.insert(rel.to_lowercase()) {
            return Err(refused(format!(
                "{rel} is in the zip twice (or in two cases)."
            )));
        }
        let end = e.data_at + usize::try_from(e.csize).unwrap_or(usize::MAX);
        let raw = &bytes[e.data_at..end];
        let source: Box<dyn Read> = if e.method == 8 {
            Box::new(DeflateDecoder::new(raw))
        } else {
            Box::new(raw)
        };
        let mut checked = Checked {
            inner: source.take(e.usize + 1),
            crc: crc32fast::Hasher::new(),
            seen: 0,
            want_size: e.usize,
            want_crc: e.crc,
        };
        if rel == "mixtape-artifact.json" || rel == "sf.jsonc" {
            let mut text = String::new();
            checked
                .by_ref()
                .take(super::MAX_CONFIG_BYTES as u64 + 1)
                .read_to_string(&mut text)
                .map_err(|_| refused(format!("{rel} isn't UTF-8 text.")))?;
            if out.config.is_none() || rel == "mixtape-artifact.json" {
                out.config = Some(text);
            }
            continue;
        }
        let path = FilePath::new(rel).map_err(|e| refused(e.0))?;
        let id = store
            .put_blob(by, None, e.usize, &mut checked)
            .map_err(|err| match err {
                StoreError::Io(m) | StoreError::Invalid(m) => refused(format!("{path}: {m}")),
                other => ZipError::Store(other),
            })?;
        out.files.push(mixtape_core::artifacts::wire::WireFile {
            path: path.to_string(),
            sha256: id,
            size: e.usize,
        });
    }
    if out.files.is_empty() {
        return Err(refused("The zip holds no files to serve."));
    }
    Ok(out)
}

/// Counts what passes through to `inner`.
struct Counting<W> {
    inner: W,
    n: u64,
}

impl<W: Write> Write for Counting<W> {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        let n = self.inner.write(buf)?;
        self.n += n as u64;
        Ok(n)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.inner.flush()
    }
}

fn u32_of(v: u64) -> io::Result<u32> {
    u32::try_from(v).map_err(|_| io::Error::other("too large for a zip without ZIP64"))
}

/// Writes one version as a zip to `out`: deflated entries with data descriptors, the
/// site's config as `mixtape-artifact.json` when it isn't the default.
///
/// # Errors
/// A blob can't be read or `out` fails.
pub fn export(
    store: &dyn ArtifactStore,
    m: &VersionManifest,
    out: &mut dyn Write,
) -> io::Result<()> {
    struct Central {
        name: Vec<u8>,
        crc: u32,
        csize: u32,
        usize: u32,
        offset: u32,
    }
    let mut w = Counting { inner: out, n: 0 };
    let mut central = Vec::new();
    let config = super::config_json(&m.config);
    let mut items: Vec<(String, Option<mixtape_core::artifacts::BlobId>)> = m
        .files
        .keys()
        .map(|p| (p.to_string(), Some(m.files[p].blob)))
        .collect();
    if config.is_some() {
        items.push(("mixtape-artifact.json".into(), None));
    }
    for (name, blob) in items {
        let offset = u32_of(w.n)?;
        let name = name.into_bytes();
        let nlen = u16::try_from(name.len()).map_err(io::Error::other)?;
        // Local header: UTF-8 names, sizes in the data descriptor.
        w.write_all(&LFH.to_le_bytes())?;
        w.write_all(&20u16.to_le_bytes())?;
        w.write_all(&0x0808u16.to_le_bytes())?;
        w.write_all(&8u16.to_le_bytes())?;
        w.write_all(&[0, 0, 0x21, 0])?; // time 0:00, date 1980-01-01
        w.write_all(&[0; 12])?;
        w.write_all(&nlen.to_le_bytes())?;
        w.write_all(&0u16.to_le_bytes())?;
        w.write_all(&name)?;
        let start = w.n;
        let mut crc = crc32fast::Hasher::new();
        let mut size: u64 = 0;
        {
            let mut enc = DeflateEncoder::new(&mut w, Compression::default());
            let mut source: Box<dyn Read> = match blob {
                Some(id) => store.open_blob(&id).map_err(io::Error::other)?,
                None => Box::new(io::Cursor::new(config.clone().unwrap_or_default())),
            };
            let mut buf = vec![0u8; 64 * 1024];
            loop {
                let n = source.read(&mut buf)?;
                if n == 0 {
                    break;
                }
                crc.update(&buf[..n]);
                size += n as u64;
                enc.write_all(&buf[..n])?;
            }
            enc.finish()?;
        }
        let crc = crc.finalize();
        let csize = u32_of(w.n - start)?;
        let usize = u32_of(size)?;
        w.write_all(&DATA_DESCRIPTOR.to_le_bytes())?;
        w.write_all(&crc.to_le_bytes())?;
        w.write_all(&csize.to_le_bytes())?;
        w.write_all(&usize.to_le_bytes())?;
        central.push(Central {
            name,
            crc,
            csize,
            usize,
            offset,
        });
    }
    let cd_start = u32_of(w.n)?;
    for c in &central {
        w.write_all(&CDH.to_le_bytes())?;
        w.write_all(&0x0314u16.to_le_bytes())?; // made on Unix
        w.write_all(&20u16.to_le_bytes())?;
        w.write_all(&0x0808u16.to_le_bytes())?;
        w.write_all(&8u16.to_le_bytes())?;
        w.write_all(&[0, 0, 0x21, 0])?;
        w.write_all(&c.crc.to_le_bytes())?;
        w.write_all(&c.csize.to_le_bytes())?;
        w.write_all(&c.usize.to_le_bytes())?;
        w.write_all(
            &u16::try_from(c.name.len())
                .map_err(io::Error::other)?
                .to_le_bytes(),
        )?;
        w.write_all(&[0; 8])?; // extra, comment, disk, internal attrs
        w.write_all(&(0o100_644u32 << 16).to_le_bytes())?;
        w.write_all(&c.offset.to_le_bytes())?;
        w.write_all(&c.name)?;
    }
    let cd_size = u32_of(w.n)? - cd_start;
    let count = u16::try_from(central.len()).map_err(io::Error::other)?;
    w.write_all(&EOCD.to_le_bytes())?;
    w.write_all(&[0; 4])?;
    w.write_all(&count.to_le_bytes())?;
    w.write_all(&count.to_le_bytes())?;
    w.write_all(&cd_size.to_le_bytes())?;
    w.write_all(&cd_start.to_le_bytes())?;
    w.write_all(&0u16.to_le_bytes())?;
    w.flush()
}

#[cfg(test)]
#[allow(clippy::many_single_char_names)]
mod tests {
    use mixtape_core::artifacts::wire::{PublishFinish, PublishStart};
    use mixtape_core::artifacts::{SiteSlug, Target, VersionNo};

    use super::super::FsArtifactStore;
    use super::*;

    /// One entry of a hand-built zip.
    #[derive(Clone)]
    struct Spec {
        name: &'static str,
        data: Vec<u8>,
        deflate: bool,
        flags: u16,
        unix_mode: u32,
        claim_size: Option<u32>,
        claim_crc: Option<u32>,
        local_name: Option<&'static str>,
    }

    fn spec(name: &'static str, data: &[u8]) -> Spec {
        Spec {
            name,
            data: data.to_vec(),
            deflate: false,
            flags: 0,
            unix_mode: 0o100_644,
            claim_size: None,
            claim_crc: None,
            local_name: None,
        }
    }

    fn build(entries: &[Spec]) -> Vec<u8> {
        let mut out = Vec::new();
        let mut cd = Vec::new();
        for e in entries {
            let offset = u32::try_from(out.len()).unwrap();
            let body = if e.deflate {
                let mut enc = DeflateEncoder::new(Vec::new(), Compression::default());
                enc.write_all(&e.data).unwrap();
                enc.finish().unwrap()
            } else {
                e.data.clone()
            };
            let mut h = crc32fast::Hasher::new();
            h.update(&e.data);
            let crc = e.claim_crc.unwrap_or_else(|| h.finalize());
            let usz = e.claim_size.unwrap_or(u32::try_from(e.data.len()).unwrap());
            let csz = u32::try_from(body.len()).unwrap();
            let method: u16 = if e.deflate { 8 } else { 0 };
            let lname = e.local_name.unwrap_or(e.name);
            out.extend_from_slice(&LFH.to_le_bytes());
            out.extend_from_slice(&20u16.to_le_bytes());
            out.extend_from_slice(&e.flags.to_le_bytes());
            out.extend_from_slice(&method.to_le_bytes());
            out.extend_from_slice(&[0; 4]);
            out.extend_from_slice(&crc.to_le_bytes());
            out.extend_from_slice(&csz.to_le_bytes());
            out.extend_from_slice(&usz.to_le_bytes());
            out.extend_from_slice(&u16::try_from(lname.len()).unwrap().to_le_bytes());
            out.extend_from_slice(&0u16.to_le_bytes());
            out.extend_from_slice(lname.as_bytes());
            out.extend_from_slice(&body);
            cd.extend_from_slice(&CDH.to_le_bytes());
            cd.extend_from_slice(&0x0314u16.to_le_bytes());
            cd.extend_from_slice(&20u16.to_le_bytes());
            cd.extend_from_slice(&e.flags.to_le_bytes());
            cd.extend_from_slice(&method.to_le_bytes());
            cd.extend_from_slice(&[0; 4]);
            cd.extend_from_slice(&crc.to_le_bytes());
            cd.extend_from_slice(&csz.to_le_bytes());
            cd.extend_from_slice(&usz.to_le_bytes());
            cd.extend_from_slice(&u16::try_from(e.name.len()).unwrap().to_le_bytes());
            cd.extend_from_slice(&[0; 8]);
            cd.extend_from_slice(&(e.unix_mode << 16).to_le_bytes());
            cd.extend_from_slice(&offset.to_le_bytes());
            cd.extend_from_slice(e.name.as_bytes());
        }
        let cd_at = u32::try_from(out.len()).unwrap();
        let n = u16::try_from(entries.len()).unwrap();
        out.extend_from_slice(&cd);
        out.extend_from_slice(&EOCD.to_le_bytes());
        out.extend_from_slice(&[0; 4]);
        out.extend_from_slice(&n.to_le_bytes());
        out.extend_from_slice(&n.to_le_bytes());
        out.extend_from_slice(&u32::try_from(cd.len()).unwrap().to_le_bytes());
        out.extend_from_slice(&cd_at.to_le_bytes());
        out.extend_from_slice(&0u16.to_le_bytes());
        out
    }

    fn store(t: &tempfile::TempDir) -> FsArtifactStore {
        FsArtifactStore::open(&t.path().join("a"), 1 << 30, [3; 32]).unwrap()
    }

    fn err(t: &tempfile::TempDir, zip: &[u8]) -> String {
        import(&store(t), &Publisher::Owner, zip)
            .unwrap_err()
            .to_string()
    }

    #[test]
    fn import_strips_the_folder_skips_mac_junk_and_reads_config() {
        let t = tempfile::tempdir().unwrap();
        let s = store(&t);
        let mut html = spec("site/index.html", b"<h1>Hello</h1>");
        html.deflate = true;
        let zip = build(&[
            html,
            spec("site/css/a.css", b"body{}"),
            spec("site/.DS_Store", b"junk"),
            spec("__MACOSX/site/._index.html", b"junk"),
            spec("site/mixtape-artifact.json", br#"{"cleanUrls": false}"#),
        ]);
        let got = import(&s, &Publisher::Owner, &zip).unwrap();
        let names: Vec<_> = got.files.iter().map(|f| f.path.as_str()).collect();
        assert_eq!(names, ["index.html", "css/a.css"]);
        assert_eq!(got.skipped, 2);
        assert_eq!(got.config.as_deref(), Some(r#"{"cleanUrls": false}"#));
        let mut back = String::new();
        s.open_blob(&got.files[0].sha256)
            .unwrap()
            .read_to_string(&mut back)
            .unwrap();
        assert_eq!(back, "<h1>Hello</h1>");
    }

    #[test]
    fn export_then_import_round_trips_with_the_same_hashes() {
        let t = tempfile::tempdir().unwrap();
        let s = store(&t);
        let by = Publisher::Owner;
        let big: Vec<u8> = (0..200_000u32).flat_map(u32::to_le_bytes).collect();
        let first = import(
            &s,
            &by,
            &build(&[
                spec("index.html", b"<p>one</p>"),
                spec("img/data.bin", &big),
                spec("sf.jsonc", b"{ // spa\n \"spa\": true }"),
            ]),
        )
        .unwrap();
        let started = s
            .start(
                &by,
                PublishStart {
                    slug: "rt".into(),
                    title: None,
                    description: None,
                    files: first.files.clone(),
                    config: first.config.clone(),
                    message: None,
                    target: Target::Live,
                },
            )
            .unwrap();
        s.finish(
            &by,
            PublishFinish {
                draft: started.draft,
            },
        )
        .unwrap();
        let m = s
            .manifest(&SiteSlug::new("rt").unwrap(), VersionNo::new(1).unwrap())
            .unwrap()
            .unwrap();
        assert!(m.config.fallback.is_some());
        let mut zip = Vec::new();
        export(&s, &m, &mut zip).unwrap();
        let again = import(&s, &by, &zip).unwrap();
        let mut a: Vec<_> = first.files.iter().map(|f| (&f.path, f.sha256)).collect();
        let mut b: Vec<_> = again.files.iter().map(|f| (&f.path, f.sha256)).collect();
        a.sort();
        b.sort();
        assert_eq!(a, b);
        let (cfg, _) = super::super::parse_config(again.config.as_deref().unwrap());
        assert_eq!(cfg, m.config);
    }

    #[test]
    fn hostile_zips_are_refused() {
        let t = tempfile::tempdir().unwrap();
        // A bomb: 10 MB of zeros deflates to a few KB.
        let mut bomb = spec("zeros.bin", &vec![0u8; 10 << 20]);
        bomb.deflate = true;
        assert!(err(&t, &build(&[bomb])).contains("zip bomb"));
        let mut link = spec("evil", b"/etc/passwd");
        link.unix_mode = 0o120_777;
        assert!(err(&t, &build(&[link])).contains("symlink"));
        assert!(err(&t, &build(&[spec("../evil", b"x")])).contains(".."));
        assert!(err(&t, &build(&[spec("a/../../evil", b"x")])).contains(".."));
        let mut enc = spec("secret.txt", b"x");
        enc.flags = 1;
        assert!(err(&t, &build(&[enc])).contains("encrypted"));
        let mut lying = spec("a.txt", b"hello");
        lying.local_name = Some("b.txt");
        assert!(err(&t, &build(&[lying])).contains("disagree"));
        let mut bad_crc = spec("a.txt", b"hello");
        bad_crc.claim_crc = Some(1);
        assert!(err(&t, &build(&[bad_crc])).contains("checksum"));
        assert!(err(&t, &build(&[spec("a.txt", b"1"), spec("a.txt", b"2")])).contains("twice"));
        assert!(err(&t, &build(&[spec("A.txt", b"1"), spec("a.txt", b"2")])).contains("twice"));
        // ZIP64: an end-of-central-directory locator in front of the EOCD.
        let mut z64 = build(&[spec("a.txt", b"x")]);
        let at = z64.len() - 22;
        let mut locator = ZIP64_LOCATOR.to_le_bytes().to_vec();
        locator.extend_from_slice(&[0; 16]);
        z64.splice(at..at, locator);
        assert!(err(&t, &z64).contains("ZIP64"));
        assert!(err(&t, b"not a zip at all, sorry").contains("isn't a zip"));
        // A file holding a key: stored as a blob, refused at publish.
        let key = concat!("ghp_", "abcdefghijklmnopqrstuvwxyz0123456789");
        let s = store(&t);
        let got = import(
            &s,
            &Publisher::Owner,
            &build(&[spec("app.js", format!("const k = \"{key}\";").as_bytes())]),
        )
        .unwrap();
        let started = s
            .start(
                &Publisher::Owner,
                PublishStart {
                    slug: "leak".into(),
                    title: None,
                    description: None,
                    files: got.files,
                    config: None,
                    message: None,
                    target: Target::Live,
                },
            )
            .unwrap();
        let e = s
            .finish(
                &Publisher::Owner,
                PublishFinish {
                    draft: started.draft,
                },
            )
            .unwrap_err();
        assert!(matches!(e, StoreError::Secret { .. }), "{e:?}");
    }

    #[test]
    fn truncations_never_panic() {
        let t = tempfile::tempdir().unwrap();
        let s = store(&t);
        let zip = build(&[spec("index.html", b"<p>x</p>"), spec("b.txt", b"bb")]);
        for cut in 0..zip.len() {
            let _ = import(&s, &Publisher::Owner, &zip[..cut]);
        }
    }
}
