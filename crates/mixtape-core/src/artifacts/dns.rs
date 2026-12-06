//! Just enough DNS (RFC 1035) to check a custom domain: one question out, the answer
//! section's A, AAAA, CNAME and TXT records back. Every read is bounds-checked, names
//! follow at most 16 compression pointers, and the answer must match our id and question.

use std::net::{Ipv4Addr, Ipv6Addr};

use thiserror::Error;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum QType {
    A,
    Aaaa,
    Cname,
    Txt,
}

impl QType {
    #[must_use]
    pub fn code(self) -> u16 {
        match self {
            Self::A => 1,
            Self::Cname => 5,
            Self::Txt => 16,
            Self::Aaaa => 28,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Record {
    A(Ipv4Addr),
    Aaaa(Ipv6Addr),
    Cname(String),
    /// A TXT record's strings, joined.
    Txt(String),
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum DnsError {
    #[error("not a domain name DNS can ask about")]
    BadName,
    #[error("the answer is cut short")]
    Truncated,
    #[error("the answer doesn't match the question")]
    Mismatch,
    #[error("too many name pointers")]
    Loop,
    #[error("the name server answered with error {0}")]
    Rcode(u8),
}

/// The bytes of a recursive query for `name`, type `qtype`.
///
/// # Errors
/// `name` isn't dotted labels of 1–63 bytes, 253 bytes at most.
pub fn encode_query(id: u16, name: &str, qtype: QType) -> Result<Vec<u8>, DnsError> {
    let name = name.trim_end_matches('.');
    if name.is_empty() || name.len() > 253 {
        return Err(DnsError::BadName);
    }
    let mut out = Vec::with_capacity(18 + name.len());
    out.extend_from_slice(&id.to_be_bytes());
    out.extend_from_slice(&[0x01, 0x00]); // RD
    out.extend_from_slice(&[0, 1, 0, 0, 0, 0, 0, 0]); // QD=1
    for label in name.split('.') {
        let len = u8::try_from(label.len()).map_err(|_| DnsError::BadName)?;
        if len == 0 || len > 63 || !label.bytes().all(|b| b.is_ascii_graphic()) {
            return Err(DnsError::BadName);
        }
        out.push(len);
        out.extend_from_slice(label.as_bytes());
    }
    out.push(0);
    out.extend_from_slice(&qtype.code().to_be_bytes());
    out.extend_from_slice(&[0, 1]); // IN
    Ok(out)
}

struct Reader<'a> {
    b: &'a [u8],
}

impl Reader<'_> {
    fn u8(&self, at: usize) -> Result<u8, DnsError> {
        self.b.get(at).copied().ok_or(DnsError::Truncated)
    }

    fn u16(&self, at: usize) -> Result<u16, DnsError> {
        Ok(u16::from_be_bytes([self.u8(at)?, self.u8(at + 1)?]))
    }

    fn slice(&self, at: usize, len: usize) -> Result<&[u8], DnsError> {
        self.b
            .get(at..at.checked_add(len).ok_or(DnsError::Truncated)?)
            .ok_or(DnsError::Truncated)
    }

    /// The name at `at`, and where the bytes after it start.
    fn name(&self, at: usize) -> Result<(String, usize), DnsError> {
        let mut labels: Vec<String> = Vec::new();
        let mut pos = at;
        let mut end = None;
        let mut hops = 0;
        let mut total = 0usize;
        loop {
            let len = self.u8(pos)?;
            match len {
                0 => {
                    let after = end.unwrap_or(pos + 1);
                    return Ok((labels.join("."), after));
                }
                l if l & 0xC0 == 0xC0 => {
                    hops += 1;
                    if hops > 16 {
                        return Err(DnsError::Loop);
                    }
                    let ptr = usize::from(self.u16(pos)? & 0x3FFF);
                    if end.is_none() {
                        end = Some(pos + 2);
                    }
                    pos = ptr;
                }
                l if l & 0xC0 != 0 => return Err(DnsError::Mismatch),
                l => {
                    let l = usize::from(l);
                    total += l + 1;
                    if total > 255 {
                        return Err(DnsError::BadName);
                    }
                    let bytes = self.slice(pos + 1, l)?;
                    labels.push(String::from_utf8_lossy(bytes).to_ascii_lowercase());
                    pos += 1 + l;
                }
            }
        }
    }
}

/// The records answering `name` in a response to query `id`: A, AAAA, CNAME and TXT
/// records whose owner is `name` or a CNAME target on the way; other types are skipped.
///
/// # Errors
/// A short or malformed answer, a different id or question, or an error code.
pub fn parse_answer(bytes: &[u8], id: u16, name: &str) -> Result<Vec<Record>, DnsError> {
    let r = Reader { b: bytes };
    if r.u16(0)? != id {
        return Err(DnsError::Mismatch);
    }
    let flags = r.u16(2)?;
    if flags & 0x8000 == 0 {
        return Err(DnsError::Mismatch);
    }
    if flags & 0x0200 != 0 {
        return Err(DnsError::Truncated);
    }
    let rcode = u8::try_from(flags & 0x000F).unwrap_or(0);
    // NXDOMAIN is an empty answer, not a failure.
    if rcode == 3 {
        return Ok(Vec::new());
    }
    if rcode != 0 {
        return Err(DnsError::Rcode(rcode));
    }
    let qd = r.u16(4)?;
    let an = r.u16(6)?;
    if qd != 1 {
        return Err(DnsError::Mismatch);
    }
    let want = name.trim_end_matches('.').to_ascii_lowercase();
    let (qname, mut pos) = r.name(12)?;
    if qname != want {
        return Err(DnsError::Mismatch);
    }
    pos += 4;
    let mut owners = vec![want];
    let mut out = Vec::new();
    for _ in 0..an {
        let (owner, after) = r.name(pos)?;
        let rtype = r.u16(after)?;
        let class = r.u16(after + 2)?;
        let rdlen = usize::from(r.u16(after + 8)?);
        let data_at = after + 10;
        let data = r.slice(data_at, rdlen)?;
        pos = data_at + rdlen;
        if class != 1 || !owners.contains(&owner) {
            continue;
        }
        match rtype {
            1 if rdlen == 4 => {
                out.push(Record::A(Ipv4Addr::new(data[0], data[1], data[2], data[3])));
            }
            28 if rdlen == 16 => {
                let mut a = [0u8; 16];
                a.copy_from_slice(data);
                out.push(Record::Aaaa(Ipv6Addr::from(a)));
            }
            5 => {
                let (target, _) = r.name(data_at)?;
                owners.push(target.clone());
                out.push(Record::Cname(target));
            }
            16 => {
                let mut text = Vec::new();
                let mut i = 0;
                while i < data.len() {
                    let l = usize::from(data[i]);
                    let chunk = data.get(i + 1..i + 1 + l).ok_or(DnsError::Truncated)?;
                    text.extend_from_slice(chunk);
                    i += 1 + l;
                }
                out.push(Record::Txt(String::from_utf8_lossy(&text).into_owned()));
            }
            _ => {}
        }
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// A response to `encode_query(id, name, t)` with the given answer records.
    fn response(id: u16, name: &str, t: QType, answers: &[(u16, Vec<u8>)]) -> Vec<u8> {
        let mut q = encode_query(id, name, t).unwrap();
        q[2] = 0x81;
        q[3] = 0x80;
        q[7] = u8::try_from(answers.len()).unwrap();
        for (rtype, data) in answers {
            q.extend_from_slice(&[0xC0, 12]); // pointer to the question's name
            q.extend_from_slice(&rtype.to_be_bytes());
            q.extend_from_slice(&[0, 1, 0, 0, 0, 60]);
            q.extend_from_slice(&u16::try_from(data.len()).unwrap().to_be_bytes());
            q.extend_from_slice(data);
        }
        q
    }

    #[test]
    fn queries_are_well_formed() {
        let q = encode_query(0x1234, "_mixtape-challenge.example.org", QType::Txt).unwrap();
        assert_eq!(&q[..2], &[0x12, 0x34]);
        assert_eq!(q[12], 18);
        assert_eq!(&q[q.len() - 4..], &[0, 16, 0, 1]);
        assert!(encode_query(1, "", QType::A).is_err());
        assert!(encode_query(1, "a..b", QType::A).is_err());
        assert!(encode_query(1, &"a".repeat(64), QType::A).is_err());
    }

    #[test]
    fn answers_are_read() {
        let mut txt = vec![5];
        txt.extend_from_slice(b"hello");
        txt.push(6);
        txt.extend_from_slice(b" world");
        let r = response(
            7,
            "x.example.org",
            QType::Txt,
            &[(16, txt), (1, vec![192, 0, 2, 1]), (99, vec![1, 2])],
        );
        let got = parse_answer(&r, 7, "X.example.org.").unwrap();
        assert_eq!(
            got,
            vec![
                Record::Txt("hello world".into()),
                Record::A(Ipv4Addr::new(192, 0, 2, 1))
            ]
        );
    }

    #[test]
    fn wrong_or_hostile_answers_fail_safely() {
        let r = response(7, "x.example.org", QType::A, &[(1, vec![1, 2, 3, 4])]);
        assert_eq!(
            parse_answer(&r, 8, "x.example.org"),
            Err(DnsError::Mismatch)
        );
        assert_eq!(
            parse_answer(&r, 7, "y.example.org"),
            Err(DnsError::Mismatch)
        );
        for cut in 0..r.len() {
            assert!(parse_answer(&r[..cut], 7, "x.example.org").is_err());
        }
        // A pointer that points at itself.
        let mut looped = response(7, "x.example.org", QType::A, &[(1, vec![1, 2, 3, 4])]);
        let at = looped.len() - 16;
        looped[at] = 0xC0;
        looped[at + 1] = u8::try_from(at).unwrap();
        assert_eq!(
            parse_answer(&looped, 7, "x.example.org"),
            Err(DnsError::Loop)
        );
        // NXDOMAIN is simply nothing.
        let mut nx = r.clone();
        nx[3] = 0x83;
        assert_eq!(parse_answer(&nx, 7, "x.example.org"), Ok(Vec::new()));
        let mut servfail = r;
        servfail[3] = 0x82;
        assert_eq!(
            parse_answer(&servfail, 7, "x.example.org"),
            Err(DnsError::Rcode(2))
        );
    }

    #[test]
    fn garbage_never_panics() {
        let mut seed: u32 = 1;
        for len in 0..300usize {
            let bytes: Vec<u8> = (0..len)
                .map(|_| {
                    seed = seed.wrapping_mul(1_103_515_245).wrapping_add(12_345);
                    seed.to_be_bytes()[1]
                })
                .collect();
            let _ = parse_answer(&bytes, 0, "a.b");
        }
    }
}
