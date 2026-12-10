//! Custom domains: proving the owner holds one (a TXT record at
//! `_mixtape-challenge.<domain>` reading `mixtape-verify=<challenge>`, asked of the
//! resolver over UDP with the core's DNS codec), checking it reaches this hub (an HTTPS
//! request for `/.well-known/mixtape-artifacts/<challenge>`, no redirects, 5 seconds, at
//! most 256 bytes read, its name resolved through the gateway's [`Outward`] so it never
//! reaches a loopback, private, link-local or tailnet address), and the snippets that
//! point Caddy, cloudflared, Nginx or Tailscale Funnel at the public listener. The hub's
//! own name and the share host's are never a custom domain.

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use mixtape_core::artifacts::dns::{self, QType, Record};
use mixtape_core::artifacts::port::{ArtifactStore, StoreError};
use mixtape_core::artifacts::{
    Domain, DomainName, DomainStatus, DomainTarget, Publisher, SiteSlug,
};
use mixtape_gateway::Outward;

const DNS_TIMEOUT: Duration = Duration::from_secs(3);
const PROBE_TIMEOUT: Duration = Duration::from_secs(5);

/// The TXT record's name for a domain (a wildcard's hangs under its base).
#[must_use]
pub fn challenge_name(name: &DomainName) -> String {
    format!("_mixtape-challenge.{}", name.base())
}

/// The TXT record's value.
#[must_use]
pub fn challenge_value(challenge: &str) -> String {
    format!("mixtape-verify={challenge}")
}

/// A fresh challenge: 16 random bytes in hex.
///
/// # Errors
/// The OS has no randomness to give.
pub fn new_challenge() -> Result<String, String> {
    let mut raw = [0u8; 16];
    getrandom::fill(&mut raw).map_err(|e| format!("no randomness: {e}"))?;
    Ok(raw.iter().fold(String::with_capacity(32), |mut out, b| {
        use std::fmt::Write as _;
        let _ = write!(out, "{b:02x}");
        out
    }))
}

/// Asks `resolver` for `name`'s records of type `t`.
///
/// # Errors
/// No answer in time, or one that doesn't parse.
pub async fn lookup(resolver: SocketAddr, name: &str, t: QType) -> Result<Vec<Record>, String> {
    let mut idb = [0u8; 2];
    getrandom::fill(&mut idb).map_err(|e| e.to_string())?;
    let id = u16::from_be_bytes(idb);
    let query = dns::encode_query(id, name, t).map_err(|e| e.to_string())?;
    let bind: SocketAddr = if resolver.is_ipv4() {
        SocketAddr::from(([0, 0, 0, 0], 0))
    } else {
        SocketAddr::from(([0u16; 8], 0))
    };
    let sock = tokio::net::UdpSocket::bind(bind)
        .await
        .map_err(|e| e.to_string())?;
    sock.connect(resolver).await.map_err(|e| e.to_string())?;
    sock.send(&query).await.map_err(|e| e.to_string())?;
    let mut buf = vec![0u8; 4096];
    let deadline = tokio::time::Instant::now() + DNS_TIMEOUT;
    loop {
        let n = tokio::time::timeout_at(deadline, sock.recv(&mut buf))
            .await
            .map_err(|_| "The DNS server didn't answer in time.".to_owned())?
            .map_err(|e| e.to_string())?;
        // Answers to other ids (late ones, spoofs) are skipped.
        match dns::parse_answer(&buf[..n], id, name) {
            Err(dns::DnsError::Mismatch) => {}
            other => return other.map_err(|e| e.to_string()),
        }
    }
}

/// Fetches the challenge from the domain over HTTPS, as a visitor would, through
/// [`Outward`]: a name that resolves inward is never asked. Its errors are the same few
/// words whatever went wrong, so nothing an inner server says comes back.
///
/// # Errors
/// The domain doesn't reach this hub's public listener.
pub async fn probe(host: &str, challenge: &str) -> Result<(), String> {
    let client = reqwest::Client::builder()
        .timeout(PROBE_TIMEOUT)
        .connect_timeout(PROBE_TIMEOUT)
        .redirect(reqwest::redirect::Policy::none())
        .dns_resolver(Arc::new(Outward))
        .user_agent("mixtape-hub-domain-check")
        .build()
        .map_err(|_| "The check couldn't start.".to_owned())?;
    let url = format!("https://{host}/.well-known/mixtape-artifacts/{challenge}");
    let unreached = || format!("{host} isn't reaching the public listener yet.");
    let mut res = client.get(&url).send().await.map_err(|_| unreached())?;
    if !res.status().is_success() {
        return Err(unreached());
    }
    let mut body = Vec::new();
    while let Some(chunk) = res.chunk().await.map_err(|_| unreached())? {
        body.extend_from_slice(&chunk);
        if body.len() > 256 {
            return Err(format!("{host} answered with something else."));
        }
    }
    if String::from_utf8_lossy(&body).trim() == challenge {
        Ok(())
    } else {
        Err(format!("{host} answered with something else."))
    }
}

/// The host a check probes: the domain itself, or a name under a wildcard's base.
#[must_use]
pub fn probe_host(name: &DomainName) -> String {
    match name {
        DomainName::Exact(n) => n.clone(),
        DomainName::Wildcard(base) => format!("mixtape-check.{base}"),
    }
}

/// Checks one domain: the TXT record first, then whether it reaches this hub.
pub async fn check(resolver: Option<SocketAddr>, d: &Domain) -> DomainStatus {
    let Some(resolver) = resolver else {
        return DomainStatus::Failing(
            "No DNS resolver is configured on this hub. Ask the hub administrator to configure one."
                .into(),
        );
    };
    let want = challenge_value(&d.challenge);
    match lookup(resolver, &challenge_name(&d.name), QType::Txt).await {
        Err(e) => return DomainStatus::Failing(e),
        Ok(records) => {
            let found = records
                .iter()
                .any(|r| matches!(r, Record::Txt(t) if t.trim() == want));
            if !found {
                return DomainStatus::PendingDns;
            }
        }
    }
    match probe(&probe_host(&d.name), &d.challenge).await {
        Ok(()) => DomainStatus::Active,
        // The name is proven; traffic may follow once the proxy is set up.
        Err(_) => DomainStatus::Verified,
    }
}

/// What the domain's address records say now, for the wizard.
pub async fn addresses(resolver: Option<SocketAddr>, name: &DomainName) -> Vec<String> {
    let Some(resolver) = resolver else {
        return Vec::new();
    };
    let host = probe_host(name);
    let mut out = Vec::new();
    for t in [QType::Cname, QType::A, QType::Aaaa] {
        if let Ok(records) = lookup(resolver, &host, t).await {
            for r in records {
                let line = match r {
                    Record::A(a) => format!("A {a}"),
                    Record::Aaaa(a) => format!("AAAA {a}"),
                    Record::Cname(c) => format!("CNAME {c}"),
                    Record::Txt(_) => continue,
                };
                if !out.contains(&line) {
                    out.push(line);
                }
            }
        }
    }
    out
}

/// One tab of setup instructions.
#[derive(Debug, Clone)]
pub struct Snippet {
    pub id: &'static str,
    pub label: &'static str,
    pub text: String,
}

/// Setup snippets for `name`, aimed at the public listener on `bind`.
#[must_use]
pub fn snippets(name: &DomainName, bind: &str) -> Vec<Snippet> {
    let host = name.display();
    let upstream = bind.to_owned();
    let caddy_site = match name {
        DomainName::Exact(_) => host.clone(),
        DomainName::Wildcard(base) => format!("*.{base}"),
    };
    let caddy = format!(
        "{{\n\ton_demand_tls {{\n\t\task http://{upstream}/.well-known/mixtape-artifacts/ask\n\t}}\n}}\n\n{caddy_site} {{\n\ttls {{\n\t\ton_demand\n\t}}\n\treverse_proxy {upstream}\n}}\n"
    );
    let cloudflared = format!(
        "ingress:\n  - hostname: \"{host}\"\n    service: http://{upstream}\n  - service: http_status:404\n"
    );
    let nginx = format!(
        "server {{\n    listen 443 ssl;\n    server_name {};\n    # ssl_certificate / ssl_certificate_key for this name\n    location / {{\n        proxy_pass http://{upstream};\n        proxy_set_header Host $host;\n    }}\n}}\n",
        match name {
            DomainName::Exact(n) => n.clone(),
            DomainName::Wildcard(base) => format!("*.{base}"),
        }
    );
    let port = upstream.rsplit(':').next().unwrap_or("8787");
    let funnel = format!(
        "# Funnel serves this machine's own *.ts.net name, not {host}.\n# Use it as the share-link address in Settings → Artifacts:\ntailscale funnel --bg {port}\n"
    );
    vec![
        Snippet {
            id: "caddy",
            label: "Caddy",
            text: caddy,
        },
        Snippet {
            id: "cloudflared",
            label: "cloudflared",
            text: cloudflared,
        },
        Snippet {
            id: "nginx",
            label: "Nginx",
            text: nginx,
        },
        Snippet {
            id: "funnel",
            label: "Tailscale Funnel",
            text: funnel,
        },
    ]
}

/// The DNS records to add: (type, name, value).
#[must_use]
pub fn records(d: &Domain) -> Vec<(&'static str, String, String)> {
    let mut out = vec![(
        "TXT",
        challenge_name(&d.name),
        challenge_value(&d.challenge),
    )];
    out.push((
        "CNAME or A",
        d.name.display(),
        "your proxy (the machine running Caddy, cloudflared or Nginx)".to_owned(),
    ));
    out
}

/// What an exact domain serves, as the form and the API name it: `all` (or nothing) for
/// every public artifact, else one artifact's slug.
///
/// # Errors
/// Not a slug.
pub(crate) fn target_of(raw: &str) -> Result<DomainTarget, String> {
    match raw {
        "" | "all" => Ok(DomainTarget::AllPublic),
        slug => Ok(DomainTarget::Artifact(
            SiteSlug::new(slug).map_err(|e| e.0)?,
        )),
    }
}

/// Whether `name` is the hub's own host or the share host, or names under one of them
/// (`*.base` where `base` is one): the hub's own pages, or every share link, must never be
/// answered as somebody's artifact. A parent domain stays the owner's to use.
#[must_use]
pub fn reserved(name: &DomainName, own: &[String]) -> bool {
    let n = name.base();
    own.iter()
        .filter(|h| !h.is_empty())
        .any(|h| n == h || n.ends_with(&format!(".{h}")))
}

/// The hosts no custom domain may take: the hub's own and the share host's.
pub(crate) fn own_hosts(s: &crate::AppState) -> Vec<String> {
    let mut out = Vec::new();
    if let Some(w) = s.writer.as_ref() {
        let rest = w.origin().split_once("://").map_or(w.origin(), |(_, r)| r);
        let host = rest.split(['/', ':']).next().unwrap_or_default();
        out.push(host.to_ascii_lowercase());
    }
    out.extend(s.artifact_rt.public_host());
    out
}

/// Adds `name` (exact or `*.base`, serving `target`; a wildcard always serves every public
/// artifact) as `by`, waiting for its DNS record, and answers the name as shown. The store
/// refuses an agent; the hub's own host and the share host (`own`, see [`own_hosts`]) are
/// refused for everyone.
pub(crate) async fn add(
    st: Arc<dyn ArtifactStore>,
    by: Publisher,
    (name, target): (&str, &str),
    own: &[String],
) -> Result<Result<Domain, StoreError>, crate::AppError> {
    use crate::AppError;
    let name = DomainName::parse(name.trim()).map_err(|e| AppError::Bad(e.0))?;
    if reserved(&name, own) {
        return Err(AppError::Bad(format!(
            "{} is this hub's own address or the share host; use a name of your own.",
            name.display()
        )));
    }
    let target = match name {
        DomainName::Wildcard(_) => DomainTarget::AllPublic,
        DomainName::Exact(_) => target_of(target).map_err(AppError::Bad)?,
    };
    let shown = name.display();
    let d = Domain {
        name,
        challenge: new_challenge().map_err(|_| AppError::Internal)?,
        status: DomainStatus::PendingDns,
        target,
        checked_at: None,
    };
    Ok(super::blocking(move || {
        if st.domains()?.iter().any(|x| x.name.display() == shown) {
            return Err(StoreError::Conflict(format!("{shown} is already here.")));
        }
        st.upsert_domain(&by, d.clone())?;
        Ok(d)
    })
    .await)
}

/// Checks `name` again (DNS, then the routing probe) as `by` and keeps what it found.
pub(crate) async fn recheck(
    resolver: Option<SocketAddr>,
    st: Arc<dyn ArtifactStore>,
    by: Publisher,
    name: &str,
) -> Result<Result<Domain, StoreError>, crate::AppError> {
    let st2 = Arc::clone(&st);
    let n2 = name.trim().to_owned();
    let Some(mut d) =
        super::blocking(move || Ok(st2.domains()?.into_iter().find(|d| d.name.display() == n2)))
            .await?
    else {
        return Err(crate::AppError::NotFound);
    };
    d.status = check(resolver, &d).await;
    d.checked_at = Some(crate::clients::now());
    Ok(super::blocking(move || {
        st.upsert_domain(&by, d.clone())?;
        Ok(d)
    })
    .await)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn records_and_snippets_name_the_domain() {
        let d = Domain {
            name: DomainName::parse("*.sites.example.org").unwrap(),
            challenge: "abc".into(),
            status: DomainStatus::PendingDns,
            target: mixtape_core::artifacts::DomainTarget::AllPublic,
            checked_at: None,
        };
        let r = records(&d);
        assert_eq!(r[0].1, "_mixtape-challenge.sites.example.org");
        assert_eq!(r[0].2, "mixtape-verify=abc");
        let s = snippets(&d.name, "127.0.0.1:8787");
        assert!(
            s[0].text
                .contains("ask http://127.0.0.1:8787/.well-known/mixtape-artifacts/ask")
        );
        assert!(s[0].text.contains("*.sites.example.org"));
        assert_eq!(probe_host(&d.name), "mixtape-check.sites.example.org");
        assert_eq!(new_challenge().unwrap().len(), 32);
    }

    #[test]
    fn the_hub_and_share_hosts_are_never_custom_domains() {
        let own = vec![
            "hub.tail1234.ts.net".to_owned(),
            "share.example.org".to_owned(),
        ];
        let n = |s: &str| DomainName::parse(s).unwrap();
        for taken in [
            "hub.tail1234.ts.net",
            "x.hub.tail1234.ts.net",
            "*.hub.tail1234.ts.net",
            "share.example.org",
            "a.share.example.org",
            "*.share.example.org",
        ] {
            assert!(reserved(&n(taken), &own), "{taken}");
        }
        for fine in [
            "example.org",
            "docs.example.org",
            "*.sites.example.org",
            "*.example.org",
            "myshare.example.org",
            "example.com",
        ] {
            assert!(!reserved(&n(fine), &own), "{fine}");
        }
    }

    #[tokio::test]
    async fn the_probe_never_reaches_an_inward_address() {
        // `localhost` resolves to loopback: refused before anything is sent.
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let hit = tokio::spawn(async move { listener.accept().await.is_ok() });
        let e = probe(&format!("localhost:{port}"), "abc")
            .await
            .unwrap_err();
        assert_eq!(
            e,
            format!("localhost:{port} isn't reaching the public listener yet.")
        );
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert!(
            !hit.is_finished(),
            "nothing connected to the loopback listener"
        );
        hit.abort();
    }

    #[tokio::test]
    async fn a_txt_lookup_round_trips_through_a_local_resolver() {
        let server = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let addr = server.local_addr().unwrap();
        tokio::spawn(async move {
            let mut buf = [0u8; 512];
            let (n, from) = server.recv_from(&mut buf).await.unwrap();
            let mut r = buf[..n].to_vec();
            r[2] = 0x81;
            r[3] = 0x80;
            r[7] = 1;
            let txt = b"mixtape-verify=zz";
            r.extend_from_slice(&[0xC0, 12, 0, 16, 0, 1, 0, 0, 0, 60, 0]);
            r.push(u8::try_from(txt.len() + 1).unwrap());
            r.push(u8::try_from(txt.len()).unwrap());
            r.extend_from_slice(txt);
            server.send_to(&r, from).await.unwrap();
        });
        let got = lookup(addr, "_mixtape-challenge.example.org", QType::Txt)
            .await
            .unwrap();
        assert_eq!(got, vec![Record::Txt("mixtape-verify=zz".into())]);
    }
}
