//! The hub's client API (`/api/pair`, `/api/release`, `/api/report`), kept thin.

use std::time::Duration;

use mixtape_core::distribution::{
    AddMachineRequest, MachinesListResponse, NetErrorKind, PROTOCOL_HEADER, PROTOCOL_VERSION,
    PairCodeResponse, PairRequest, PairResponse, RemoveMachineResponse, Report,
};
use mixtape_core::release::SignedRelease;
use reqwest::StatusCode;
use reqwest::blocking::{Client, ClientBuilder, Response};

/// Every request names this build (`User-Agent: mxtp/<version>`) and the protocol it
/// speaks, so the hub knows which machines need a newer mxtp.
fn builder() -> ClientBuilder {
    let mut headers = reqwest::header::HeaderMap::new();
    headers.insert(PROTOCOL_HEADER, PROTOCOL_VERSION.into());
    Client::builder()
        .user_agent(format!("mxtp/{}", mixtape_core::version::current_version()))
        .default_headers(headers)
}

/// The one client this process asks the hub's JSON API through (`/api/release`,
/// `/api/report`, `/api/proposals` and the rest), so a pass, and every tick of
/// `mxtp daemon`, reuses its connections instead of opening and securing a new one
/// per request. Tree packs and builds keep their own clients: those never follow a
/// redirect and have longer timeouts.
fn client() -> Result<Client, String> {
    static SHARED: std::sync::OnceLock<Result<Client, String>> = std::sync::OnceLock::new();
    SHARED
        .get_or_init(|| {
            builder()
                .timeout(Duration::from_secs(30))
                .build()
                .map_err(|e| e.to_string())
        })
        .clone()
}

/// Blocking HTTP client for stdio-to-Hub MCP bridges (`mxtp mcp-stdio` / `mxtp mcp-proxy`):
/// uses the same User-Agent, protocol header, and TLS roots as the rest of `mxtp`, never
/// follows redirects (so the gateway bearer token can never be forwarded elsewhere), and
/// allows long-running MCP tool calls.
pub(crate) fn gateway_client() -> Result<Client, String> {
    builder()
        .redirect(reqwest::redirect::Policy::none())
        .connect_timeout(Duration::from_secs(10))
        .timeout(Duration::from_mins(5))
        .build()
        .map_err(|e| format!("couldn't build HTTP client: {e}"))
}

/// What kind of failure a request that got no answer met, read from the error and the
/// errors under it (the network library gives no kinds of its own for DNS or TLS).
#[must_use]
pub fn net_error_kind(e: &reqwest::Error) -> NetErrorKind {
    use std::io::ErrorKind;
    if e.is_timeout() {
        return NetErrorKind::Timeout;
    }
    let mut said = String::new();
    let mut next: Option<&(dyn std::error::Error + 'static)> = Some(e);
    while let Some(err) = next {
        if let Some(io) = err.downcast_ref::<std::io::Error>() {
            match io.kind() {
                ErrorKind::ConnectionRefused => return NetErrorKind::Refused,
                ErrorKind::TimedOut => return NetErrorKind::Timeout,
                _ => {}
            }
        }
        said.push_str(&err.to_string().to_lowercase());
        said.push('\n');
        next = err.source();
    }
    let any = |words: &[&str]| words.iter().any(|w| said.contains(w));
    if any(&[
        "dns error",
        "failed to lookup address",
        "name or service not known",
    ]) {
        NetErrorKind::Dns
    } else if any(&[
        "tls",
        "certificate",
        "handshake",
        "corrupt message",
        "alert",
    ]) {
        NetErrorKind::Tls
    } else if any(&["connection refused"]) {
        NetErrorKind::Refused
    } else if any(&["timed out"]) {
        NetErrorKind::Timeout
    } else {
        NetErrorKind::Other
    }
}

/// The whole chain of a request's error, for the one line logged when contact changes.
fn chain(e: &reqwest::Error) -> String {
    let mut out = e.to_string();
    let mut next = std::error::Error::source(e);
    while let Some(err) = next {
        out.push_str(": ");
        out.push_str(&err.to_string());
        next = err.source();
    }
    out
}

/// Why the hub couldn't be had this run, in words that stay the same while it stays that
/// way, so `problems-said.json` keeps the log quiet through an outage.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Unreachable {
    pub cause: NetErrorKind,
    /// The same words every run for the same cause.
    pub said: String,
    /// The network library's own words, which can change from run to run: logged only
    /// when the problems change.
    pub detail: Option<String>,
}

impl Unreachable {
    /// A request that got no answer.
    #[must_use]
    pub fn from_error(e: &reqwest::Error) -> Self {
        let cause = net_error_kind(e);
        let said = match cause {
            NetErrorKind::Dns => "its name doesn't resolve (DNS)",
            NetErrorKind::Tls => "the TLS connection failed",
            NetErrorKind::Refused => "connection refused",
            NetErrorKind::Timeout => "it didn't answer in time",
            NetErrorKind::Other => "network error",
        };
        Self {
            cause,
            said: said.to_owned(),
            detail: Some(chain(e)),
        }
    }
}

impl From<String> for Unreachable {
    /// An answer that wasn't one, in its own words (`the hub answered 502 …`).
    fn from(said: String) -> Self {
        Self {
            cause: NetErrorKind::Other,
            said,
            detail: None,
        }
    }
}

impl From<&str> for Unreachable {
    fn from(said: &str) -> Self {
        said.to_owned().into()
    }
}

fn refused(resp: Response) -> String {
    let status = resp.status();
    let text = resp.text().unwrap_or_default();
    let text = text.trim();
    if text.is_empty() {
        format!("the hub answered {status}")
    } else {
        format!("the hub answered {status}: {text}")
    }
}

/// Pairs with the hub using the owner's one-time code.
///
/// # Errors
/// The hub is unreachable or refused the code.
pub fn pair(hub: &str, request: &PairRequest) -> Result<PairResponse, String> {
    let resp = client()?
        .post(format!("{hub}/api/pair"))
        .json(request)
        .send()
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map_err(|e| format!("the hub's answer isn't valid: {e}"))
}

/// Why the hub's latest release couldn't be had.
#[derive(Debug)]
pub enum ReleaseError {
    /// The hub doesn't know this login's token: it was unpaired there.
    Unpaired,
    /// The hub is unreachable or answered something else.
    Failed(Unreachable),
}

/// What `/api/release` answered.
#[derive(Debug, Default)]
pub struct Answer {
    /// The update for this machine; None when the hub has none yet.
    pub release: Option<SignedRelease>,
    /// The hub's newest update number (`X-Mixtape-Latest`); absent from older hubs.
    pub latest: Option<u64>,
    /// What the hub holds for this login's gateway token (`X-Mixtape-Gateway`):
    /// `sha256:<hex>`, `revoked` or `none`; absent from older hubs or without a gateway.
    pub gateway: Option<String>,
}

impl Answer {
    /// The answer as a pass takes it.
    #[must_use]
    pub fn fetched(asked: Result<Self, ReleaseError>) -> (crate::pass::Fetched, Self) {
        use crate::pass::Fetched;
        match asked {
            Ok(mut a) => {
                let fetched = a
                    .release
                    .take()
                    .map_or(Fetched::Nothing, |r| Fetched::Release(Box::new(r)));
                (fetched, a)
            }
            Err(ReleaseError::Unpaired) => (Fetched::Unpaired, Self::default()),
            Err(ReleaseError::Failed(e)) => (Fetched::Unreachable(e), Self::default()),
        }
    }
}

/// The update the hub has for this login, which last applied `applied`: its newest, or
/// the newest the owner's passkey signed when this login has nothing applied or is behind
/// that one (a delegated update can't be a machine's first).
///
/// # Errors
/// The hub is unreachable, refused the token, or answered something else.
pub fn release(hub: &str, token: &str, applied: Option<u64>) -> Result<Answer, ReleaseError> {
    let applied = applied.map_or_else(|| "none".to_owned(), |n| n.to_string());
    let resp = client()
        .map_err(|e| ReleaseError::Failed(e.into()))?
        .get(format!("{hub}/api/release?applied={applied}"))
        .bearer_auth(token)
        .send()
        .map_err(|e| ReleaseError::Failed(Unreachable::from_error(&e)))?;
    let header = |name: &str| {
        resp.headers()
            .get(name)
            .and_then(|v| v.to_str().ok())
            .map(str::to_owned)
    };
    let latest = header("x-mixtape-latest").and_then(|v| v.parse().ok());
    let gateway = header("x-mixtape-gateway");
    let release = match resp.status() {
        StatusCode::NO_CONTENT => None,
        StatusCode::UNAUTHORIZED => return Err(ReleaseError::Unpaired),
        s if s.is_success() => Some(resp.json().map_err(|e| {
            ReleaseError::Failed(format!("the hub's update isn't valid: {e}").into())
        })?),
        _ => return Err(ReleaseError::Failed(refused(resp).into())),
    };
    Ok(Answer {
        release,
        latest,
        gateway,
    })
}

/// The hub's `/api/source/{key}/{commit}`: the pinned trees a copy lacks, as git packs.
#[derive(Clone)]
pub struct HubTrees {
    /// The hub's origin, such as `https://hub.example.ts.net`.
    pub hub: String,
    pub token: String,
}

impl std::fmt::Debug for HubTrees {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("HubTrees")
            .field("hub", &self.hub)
            .field("token", &"<hidden>")
            .finish()
    }
}

impl crate::sources::Hub for HubTrees {
    fn artifacts(&self) -> Option<&dyn crate::artifacts::ArtifactSource> {
        Some(self)
    }

    fn tree(&self, key: &str, commit: &str) -> Result<Box<dyn std::io::Read>, String> {
        self.tree_having(key, commit, None)
    }

    /// With `have`, the hub may send only what that tree lacks (a hub that doesn't know
    /// `?have=` ignores it and sends the whole tree, as before). Whatever comes is checked
    /// against the pinned tree all the same; the caller asks again without `have` if it
    /// can't be.
    fn tree_having(
        &self,
        key: &str,
        commit: &str,
        have: Option<&str>,
    ) -> Result<Box<dyn std::io::Read>, String> {
        use mixtape_core::release::SourceId;
        if !matches!(
            SourceId::from_key(key),
            Some(SourceId::Knowledge | SourceId::PublicSkills)
        ) {
            return Err(format!("invalid source key {key:?}"));
        }
        if mixtape_git::check_oid(commit).is_err() {
            return Err(format!("invalid commit id {commit:?}"));
        }
        // A large tree on a slow link takes longer than the other calls' 30 seconds.
        // Never follow redirects, so bearer tokens and requests stay on the paired hub.
        let client = builder()
            .redirect(reqwest::redirect::Policy::none())
            .connect_timeout(Duration::from_secs(30))
            .timeout(Duration::from_mins(10))
            .build()
            .map_err(|e| e.to_string())?;
        let have = have
            .filter(|h| mixtape_git::check_oid(h).is_ok())
            .map_or_else(String::new, |h| format!("?have={h}"));
        let resp = client
            .get(format!("{}/api/source/{key}/{commit}{have}", self.hub))
            .bearer_auth(&self.token)
            .send()
            .map_err(|e| e.to_string())?;
        if resp.status() != StatusCode::OK {
            return Err(refused(resp));
        }
        if resp
            .content_length()
            .is_some_and(|n| n > mixtape_git::MAX_PACK_BYTES)
        {
            return Err(format!(
                "the hub's tree pack exceeds the {} byte limit",
                mixtape_git::MAX_PACK_BYTES
            ));
        }
        Ok(Box::new(resp))
    }
}

impl HubTrees {
    /// A client that never follows a redirect (the bearer token stays on the paired hub)
    /// and allows a large download time.
    fn long() -> Result<Client, String> {
        builder()
            .redirect(reqwest::redirect::Policy::none())
            .connect_timeout(Duration::from_secs(30))
            .timeout(Duration::from_mins(10))
            .build()
            .map_err(|e| e.to_string())
    }
}

impl crate::artifacts::ArtifactSource for HubTrees {
    fn index(&self, etag: Option<&str>) -> Result<crate::artifacts::Index, String> {
        let mut req = Self::long()?
            .get(format!("{}/api/artifacts/index", self.hub))
            .bearer_auth(&self.token);
        if let Some(tag) = etag {
            req = req.header(reqwest::header::IF_NONE_MATCH, tag);
        }
        let resp = req.send().map_err(|e| e.to_string())?;
        if resp.status() == StatusCode::NOT_MODIFIED {
            return Ok(crate::artifacts::Index::NotModified);
        }
        if resp.status() != StatusCode::OK {
            return Err(refused(resp));
        }
        let etag = resp
            .headers()
            .get(reqwest::header::ETAG)
            .and_then(|v| v.to_str().ok())
            .map(str::to_owned);
        let index = resp.json().map_err(|e| e.to_string())?;
        Ok(crate::artifacts::Index::Fresh { etag, index })
    }

    fn manifest(
        &self,
        slug: &mixtape_core::artifacts::SiteSlug,
        v: mixtape_core::artifacts::VersionNo,
    ) -> Result<mixtape_core::artifacts::VersionManifest, String> {
        let resp = Self::long()?
            .get(format!("{}/api/artifacts/{slug}/v/{v}", self.hub))
            .bearer_auth(&self.token)
            .send()
            .map_err(|e| e.to_string())?;
        if resp.status() != StatusCode::OK {
            return Err(refused(resp));
        }
        resp.json().map_err(|e| e.to_string())
    }

    fn blob(&self, id: &mixtape_core::artifacts::BlobId, limit: u64) -> Result<Vec<u8>, String> {
        let resp = Self::long()?
            .get(format!("{}/api/artifacts/blob/{}", self.hub, id.hex()))
            .bearer_auth(&self.token)
            .send()
            .map_err(|e| e.to_string())?;
        if resp.status() != StatusCode::OK {
            return Err(refused(resp));
        }
        read_limited(resp, limit)
    }
}

/// At most `limit` bytes of `r`; more is an error.
fn read_limited(r: impl std::io::Read, limit: u64) -> Result<Vec<u8>, String> {
    use std::io::Read as _;
    let mut out = Vec::new();
    r.take(limit.saturating_add(1))
        .read_to_end(&mut out)
        .map_err(|e| e.to_string())?;
    if out.len() as u64 > limit {
        return Err(format!("the hub sent more than {limit} bytes"));
    }
    Ok(out)
}

/// One request to the hub's Artifacts API with raw bytes either way (a blob, a zip), for
/// `mxtp artifacts`. Never follows a redirect; reads at most `limit` bytes of the
/// answer. The token is never part of an error.
///
/// # Errors
/// The hub is unreachable, refused (its `error` in words), or answered too much.
pub fn bytes_call(
    hub: &str,
    token: &str,
    (method, path): (&str, &str),
    body: Option<(&str, Vec<u8>)>,
    limit: u64,
) -> Result<Vec<u8>, String> {
    let method = reqwest::Method::from_bytes(method.as_bytes()).map_err(|e| e.to_string())?;
    let mut req = HubTrees::long()?
        .request(method, format!("{hub}{path}"))
        .bearer_auth(token);
    if let Some((kind, bytes)) = body {
        req = req.header(reqwest::header::CONTENT_TYPE, kind).body(bytes);
    }
    let resp = req.send().map_err(|e| e.to_string())?;
    let status = resp.status();
    if !status.is_success() {
        let text = resp.text().unwrap_or_default();
        let said = serde_json::from_str::<serde_json::Value>(&text)
            .ok()
            .and_then(|v| v.get("error").and_then(|e| e.as_str()).map(str::to_owned))
            .unwrap_or_else(|| text.trim().to_owned());
        return Err(if said.is_empty() {
            format!("the hub answered {status}")
        } else {
            said
        });
    }
    read_limited(resp, limit)
}

/// Downloads the hub's mxtp build for `target` (`/install/mxtp-<target>`) into
/// `out`, stopping past `limit` bytes. Never follows a redirect. The caller checks the bytes
/// against the digest the owner signed before using them.
///
/// # Errors
/// The hub is unreachable, refused, or sent more than `limit` bytes.
pub fn client_build(
    hub: &str,
    target: &str,
    out: &mut dyn std::io::Write,
    limit: u64,
) -> Result<(), String> {
    use std::io::Read as _;
    if !mixtape_core::release::CLIENT_TARGETS.contains(&target) {
        return Err(format!("no mxtp build is made for {target}"));
    }
    let client = builder()
        .redirect(reqwest::redirect::Policy::none())
        .connect_timeout(Duration::from_secs(30))
        .timeout(Duration::from_mins(10))
        .build()
        .map_err(|e| e.to_string())?;
    let resp = client
        .get(format!("{hub}/install/mxtp-{target}"))
        .send()
        .map_err(|e| e.to_string())?;
    if resp.status() != StatusCode::OK {
        return Err(refused(resp));
    }
    let too_large = || format!("the hub's mxtp build is larger than {limit} bytes");
    if resp.content_length().is_some_and(|n| n > limit) {
        return Err(too_large());
    }
    let copied = std::io::copy(&mut resp.take(limit + 1), out).map_err(|e| e.to_string())?;
    if copied > limit {
        return Err(too_large());
    }
    Ok(())
}

/// Why the hub gave no gateway token.
#[derive(Debug)]
pub enum GatewayTokenError {
    /// The owner revoked this login's gateway token; it gets one again once paired again.
    Revoked,
    Failed(String),
}

/// A gateway token for this login (each call replaces the last one the hub issued).
///
/// # Errors
/// The hub is unreachable, refused, or revoked this login's gateway token.
pub fn gateway_token(hub: &str, token: &str) -> Result<String, GatewayTokenError> {
    #[derive(serde::Deserialize)]
    struct Issued {
        token: String,
    }
    let resp = client()
        .map_err(GatewayTokenError::Failed)?
        .post(format!("{hub}/api/gateway/token"))
        .bearer_auth(token)
        .send()
        .map_err(|e| GatewayTokenError::Failed(e.to_string()))?;
    match resp.status() {
        StatusCode::FORBIDDEN => Err(GatewayTokenError::Revoked),
        s if s.is_success() => resp
            .json::<Issued>()
            .map(|i| i.token)
            .map_err(|e| GatewayTokenError::Failed(format!("the hub's answer isn't valid: {e}"))),
        _ => Err(GatewayTokenError::Failed(refused(resp))),
    }
}

/// `POST /api/board/report`: uploads this machine's sanitized Live Work Board report and
/// returns missing preview filenames plus any claimed remote actions (only when opted in).
///
/// # Errors
/// The hub is unreachable, refused the token, or returned an invalid response.
pub fn board_report(
    hub: &str,
    token: &str,
    report: &mixtape_core::board::MachineBoardReport,
) -> Result<mixtape_core::board::BoardReportResponse, String> {
    let resp = builder()
        .redirect(reqwest::redirect::Policy::none())
        .timeout(Duration::from_secs(30))
        .build()
        .map_err(|e| e.to_string())?
        .post(format!("{hub}/api/board/report"))
        .bearer_auth(token)
        .json(report)
        .send()
        .map_err(|e| Unreachable::from_error(&e).said)?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map_err(|_| "the hub's board report answer isn't valid".to_owned())
}

/// `PUT /api/board/previews/{file}`: uploads a verified preview attachment referenced by the
/// machine's current board report.
///
/// # Errors
/// The hub is unreachable or refused the preview upload.
pub fn board_put_preview(hub: &str, token: &str, file: &str, bytes: &[u8]) -> Result<(), String> {
    let resp = builder()
        .redirect(reqwest::redirect::Policy::none())
        .timeout(Duration::from_secs(30))
        .build()
        .map_err(|e| e.to_string())?
        .put(format!("{hub}/api/board/previews/{file}"))
        .bearer_auth(token)
        .header(reqwest::header::CONTENT_TYPE, "application/octet-stream")
        .body(bytes.to_vec())
        .send()
        .map_err(|e| Unreachable::from_error(&e).said)?;
    if resp.status().is_success() {
        Ok(())
    } else {
        Err(refused(resp))
    }
}

/// `POST /api/board/actions/{id}/result`: reports the outcome of an executed remote board
/// action back to the hub.
///
/// # Errors
/// The hub is unreachable or refused the action result.
pub fn board_action_result(
    hub: &str,
    token: &str,
    action_id: &str,
    result: &mixtape_core::board::BoardActionResult,
) -> Result<(), String> {
    let resp = builder()
        .redirect(reqwest::redirect::Policy::none())
        .timeout(Duration::from_secs(30))
        .build()
        .map_err(|e| e.to_string())?
        .post(format!("{hub}/api/board/actions/{action_id}/result"))
        .bearer_auth(token)
        .json(result)
        .send()
        .map_err(|e| Unreachable::from_error(&e).said)?;
    if resp.status().is_success() {
        Ok(())
    } else {
        Err(refused(resp))
    }
}

/// Sends a pass's report.
///
/// # Errors
/// The hub is unreachable or refused it.
pub fn report(hub: &str, token: &str, report: &Report) -> Result<(), String> {
    let resp = client()?
        .post(format!("{hub}/api/report"))
        .bearer_auth(token)
        .json(report)
        .send()
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        Ok(())
    } else {
        Err(refused(resp))
    }
}

/// A request body read from memory that is zeroed when dropped (a cookie push).
struct Wiped {
    bytes: zeroize::Zeroizing<Vec<u8>>,
    at: usize,
}

impl std::io::Read for Wiped {
    fn read(&mut self, buf: &mut [u8]) -> std::io::Result<usize> {
        let rest = &self.bytes[self.at..];
        let n = rest.len().min(buf.len());
        buf[..n].copy_from_slice(&rest[..n]);
        self.at += n;
        Ok(n)
    }
}

/// The largest cookie sync answer read.
const MAX_COOKIE_ANSWER: u64 = 64 << 20;

/// `GET /api/cookies/policy`: the owner's cookie policy and this machine's role, or None
/// when it is still version `known`.
///
/// # Errors
/// The hub is unreachable, refused the token, or answered something else.
pub fn cookie_policy(
    hub: &str,
    token: &str,
    known: Option<u64>,
) -> Result<Option<mixtape_core::cookies::PolicyAnswer>, String> {
    let url = match known {
        Some(v) => format!("{hub}/api/cookies/policy?v={v}"),
        None => format!("{hub}/api/cookies/policy"),
    };
    let resp = client()?
        .get(url)
        .bearer_auth(token)
        .send()
        .map_err(|e| Unreachable::from_error(&e).said)?;
    if resp.status() == StatusCode::NOT_MODIFIED {
        return Ok(None);
    }
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map(Some)
        .map_err(|_| "the hub's cookie policy isn't valid".to_owned())
}

/// `POST /api/cookies/sync` with `body` (its JSON, which may hold cookie values), and the
/// answer's bytes, read into memory that is zeroed when dropped.
///
/// # Errors
/// The hub is unreachable or refused the request; its words never echo a value.
pub fn cookie_sync(
    hub: &str,
    token: &str,
    body: zeroize::Zeroizing<Vec<u8>>,
) -> Result<zeroize::Zeroizing<Vec<u8>>, String> {
    use std::io::Read as _;
    let len = body.len() as u64;
    let resp = client()?
        .post(format!("{hub}/api/cookies/sync"))
        .bearer_auth(token)
        .header(reqwest::header::CONTENT_TYPE, "application/json")
        .body(reqwest::blocking::Body::sized(
            Wiped { bytes: body, at: 0 },
            len,
        ))
        .send()
        .map_err(|e| Unreachable::from_error(&e).said)?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    let cap = resp
        .content_length()
        .unwrap_or(64 * 1024)
        .min(MAX_COOKIE_ANSWER);
    let mut out = zeroize::Zeroizing::new(Vec::with_capacity(
        usize::try_from(cap).unwrap_or(0).saturating_add(1),
    ));
    resp.take(MAX_COOKIE_ANSWER + 1)
        .read_to_end(&mut out)
        .map_err(|e| format!("the hub's cookie answer couldn't be read ({})", e.kind()))?;
    if out.len() as u64 > MAX_COOKIE_ANSWER {
        return Err("the hub's cookie answer is too big".to_owned());
    }
    Ok(out)
}

/// Lists all machines and paired accounts known to the hub (admin CLI token required).
///
/// # Errors
/// The hub is unreachable or refused the CLI token.
pub fn admin_machines(hub: &str, token: &str) -> Result<MachinesListResponse, String> {
    let resp = client()?
        .get(format!("{hub}/api/admin/machines"))
        .bearer_auth(token)
        .send()
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map_err(|e| format!("the hub's answer isn't valid: {e}"))
}

/// One call to the hub's CLI API (`/api/admin/...`) with the owner's CLI token, answering
/// its JSON. A refusal says the hub's own sentence. Nothing sent (a key's value, say) is
/// ever part of an error.
///
/// # Errors
/// The hub is unreachable, refused the token or the request, or answered something that
/// isn't JSON.
pub fn admin_call(
    hub: &str,
    token: &str,
    method: &str,
    path: &str,
    body: Option<&serde_json::Value>,
) -> Result<serde_json::Value, String> {
    let method = reqwest::Method::from_bytes(method.as_bytes()).map_err(|e| e.to_string())?;
    let mut req = client()?
        .request(method, format!("{hub}{path}"))
        .bearer_auth(token);
    if let Some(b) = body {
        req = req.json(b);
    }
    let resp = req.send().map_err(|e| e.to_string())?;
    let status = resp.status();
    let text = resp.text().unwrap_or_default();
    let value: Option<serde_json::Value> = serde_json::from_str(&text).ok();
    if !status.is_success() {
        let said = value
            .as_ref()
            .and_then(|v| v.get("error"))
            .and_then(serde_json::Value::as_str)
            .map_or_else(|| text.trim().to_owned(), str::to_owned);
        return Err(match status {
            StatusCode::UNAUTHORIZED => format!(
                "the hub refused the token ({said}). For the CLI token, create one in Settings → CLI tokens and run `mxtp login <hub-url>`; for this machine's, pair it again"
            ),
            _ if said.is_empty() => format!("the hub answered {status}"),
            _ => said,
        });
    }
    value.ok_or_else(|| "the hub's answer isn't valid JSON".to_owned())
}

/// Requests a fresh one-time pairing code and install command from the hub.
///
/// # Errors
/// The hub is unreachable or refused the CLI token.
pub fn admin_pair_code(hub: &str, token: &str) -> Result<PairCodeResponse, String> {
    let resp = client()?
        .post(format!("{hub}/api/admin/pair-code"))
        .bearer_auth(token)
        .send()
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map_err(|e| format!("the hub's answer isn't valid: {e}"))
}

/// Adds a tracked machine name on the hub.
///
/// # Errors
/// The hub is unreachable or refused the name or token.
pub fn admin_add_machine(hub: &str, token: &str, name: &str) -> Result<String, String> {
    let resp = client()?
        .post(format!("{hub}/api/admin/machines"))
        .bearer_auth(token)
        .json(&AddMachineRequest {
            name: name.to_owned(),
        })
        .send()
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    let added: AddMachineRequest = resp
        .json()
        .map_err(|e| format!("the hub's answer isn't valid: {e}"))?;
    Ok(added.name)
}

/// Removes a tracked machine (and all its paired clients) or unpairs a single client id.
///
/// # Errors
/// The target has invalid path characters, or the hub is unreachable or refused the request.
pub fn admin_remove_machine(
    hub: &str,
    token: &str,
    target: &str,
) -> Result<RemoveMachineResponse, String> {
    let target = target.trim();
    if target.is_empty()
        || !target
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '-' | '_'))
    {
        return Err(format!(
            "\"{target}\" isn't a valid machine name or client id."
        ));
    }
    let resp = client()?
        .delete(format!("{hub}/api/admin/machines/{target}"))
        .bearer_auth(token)
        .send()
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map_err(|e| format!("the hub's answer isn't valid: {e}"))
}

/// Why the hub didn't take a proposal.
#[derive(Debug)]
pub enum ProposalError {
    /// The hub refused it for good (a rule it breaks, or this login is unpaired), in words.
    Refused(String),
    /// The hub couldn't be reached; try again later. Every other proposal would meet the
    /// same, so a flush stops here.
    Later(String),
    /// The hub answered but couldn't take this one now (a server error, too many
    /// requests); try it again later, and the others meanwhile.
    Busy(String),
}

/// Sends one proposal (Local Mixtape). The hub keeps it aside until the owner decides.
///
/// # Errors
/// Refused for good, or to be tried again later.
pub fn send_proposal(
    hub: &str,
    token: &str,
    proposal: &mixtape_core::proposal::NewProposal,
) -> Result<mixtape_core::proposal::Status, ProposalError> {
    let resp = client()
        .map_err(ProposalError::Later)?
        .post(format!("{hub}/api/proposals"))
        .bearer_auth(token)
        .json(proposal)
        .send()
        .map_err(|e| ProposalError::Later(e.to_string()))?;
    let status = resp.status();
    if status.is_success() {
        return resp
            .json()
            .map_err(|e| ProposalError::Busy(format!("the hub's answer isn't valid: {e}")));
    }
    let why = refused(resp);
    if status.is_server_error() || status == StatusCode::TOO_MANY_REQUESTS {
        Err(ProposalError::Busy(why))
    } else {
        Err(ProposalError::Refused(why))
    }
}

/// This login's proposals and what became of them.
///
/// # Errors
/// The hub is unreachable or refused the token.
pub fn proposals(hub: &str, token: &str) -> Result<Vec<mixtape_core::proposal::Status>, String> {
    let resp = client()?
        .get(format!("{hub}/api/proposals"))
        .bearer_auth(token)
        .send()
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map_err(|e| format!("the hub's answer isn't valid: {e}"))
}

/// `GET /api/dream/status`: fleet-wide Memory Dreaming policy and latest run timestamps.
///
/// # Errors
/// The hub is unreachable, refused the token, or returned invalid JSON.
pub fn dream_status(hub: &str, token: &str) -> Result<mixtape_core::dream::DreamStatus, String> {
    let resp = client()?
        .get(format!("{hub}/api/dream/status"))
        .bearer_auth(token)
        .send()
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(refused(resp));
    }
    resp.json()
        .map_err(|e| format!("the hub's dream status isn't valid: {e}"))
}

/// `POST /api/dream/report`: reports a finished Memory Dreaming pass to the hub.
///
/// # Errors
/// The hub is unreachable or refused the report.
pub fn dream_report(
    hub: &str,
    token: &str,
    report: &mixtape_core::dream::DreamRunReport,
) -> Result<(), String> {
    let resp = client()?
        .post(format!("{hub}/api/dream/report"))
        .bearer_auth(token)
        .json(report)
        .send()
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        Ok(())
    } else {
        Err(refused(resp))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{Read as _, Write as _};
    use std::net::TcpListener;

    fn kind_of(url: &str, timeout: Duration) -> NetErrorKind {
        let client = builder().timeout(timeout).build().unwrap();
        let err = client.get(url).send().unwrap_err();
        net_error_kind(&err)
    }

    #[test]
    fn a_closed_port_is_refused() {
        let port = TcpListener::bind("127.0.0.1:0")
            .unwrap()
            .local_addr()
            .unwrap()
            .port();
        assert_eq!(
            kind_of(&format!("http://127.0.0.1:{port}/"), Duration::from_secs(5)),
            NetErrorKind::Refused
        );
    }

    #[test]
    fn a_hub_that_never_answers_times_out() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let held = std::thread::spawn(move || {
            let (conn, _) = listener.accept().unwrap();
            std::thread::sleep(Duration::from_secs(2));
            drop(conn);
        });
        assert_eq!(
            kind_of(
                &format!("http://127.0.0.1:{port}/"),
                Duration::from_millis(300)
            ),
            NetErrorKind::Timeout
        );
        held.join().unwrap();
    }

    #[test]
    fn plain_text_where_tls_was_expected_is_a_tls_failure() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let server = std::thread::spawn(move || {
            let (mut conn, _) = listener.accept().unwrap();
            let mut buf = [0u8; 512];
            let _ = conn.read(&mut buf);
            let _ = conn.write_all(b"HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n");
        });
        assert_eq!(
            kind_of(
                &format!("https://127.0.0.1:{port}/"),
                Duration::from_secs(5)
            ),
            NetErrorKind::Tls
        );
        server.join().unwrap();
    }

    #[test]
    fn a_name_that_cannot_resolve_is_dns() {
        // `.invalid` never resolves (RFC 2606).
        assert_eq!(
            kind_of("http://mixtape-hub.invalid/", Duration::from_secs(10)),
            NetErrorKind::Dns
        );
    }

    #[test]
    fn the_same_cause_reads_the_same_every_time() {
        let port = TcpListener::bind("127.0.0.1:0")
            .unwrap()
            .local_addr()
            .unwrap()
            .port();
        let once = || {
            let err = builder()
                .build()
                .unwrap()
                .get(format!("http://127.0.0.1:{port}/"))
                .send()
                .unwrap_err();
            Unreachable::from_error(&err)
        };
        let (a, b) = (once(), once());
        assert_eq!((a.cause, &a.said), (b.cause, &b.said));
        assert_eq!(a.said, "connection refused");
        assert!(a.detail.is_some_and(|d| d.contains("127.0.0.1")));
    }
}
