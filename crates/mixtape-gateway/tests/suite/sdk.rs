//! The official Rust MCP SDK (`rmcp`) on both sides of the gateway: an rmcp client as
//! the agent and an rmcp Streamable HTTP server as the upstream, once with protocol
//! 2025-11-25 (initialize, sessions) and once with 2026-07-28 (stateless, discover).
//! The gateway itself doesn't use rmcp; this checks that the forwarder it is instead
//! (decision "The MCP gateway forwards; it doesn't terminate MCP") stays transparent to a real implementation of each version.

#![allow(
    clippy::unused_async,
    reason = "the rmcp macros generate async handlers"
)]

use std::sync::{Arc, Mutex};

use axum::Router;
use axum::body::Bytes;
use axum::extract::{Path, Request, State};
use axum::http::{HeaderMap, Method};
use axum::middleware::{self, Next};
use axum::response::Response;
use axum::routing::any;
use mixtape_gateway::Gateway;
use mixtape_keystore::Secret;
use rmcp::handler::server::router::tool::ToolRouter;
use rmcp::model::{
    CallToolRequestParams, ClientConfig, ProtocolVersion, ServerCapabilities, ServerConfig,
};
use rmcp::transport::StreamableHttpClientTransport;
use rmcp::transport::streamable_http_client::StreamableHttpClientTransportConfig;
use rmcp::transport::streamable_http_server::session::local::LocalSessionManager;
use rmcp::transport::streamable_http_server::{StreamableHttpServerConfig, StreamableHttpService};
use rmcp::{
    ClientLifecycleMode, ClientServiceExt as _, ServerHandler, tool, tool_handler, tool_router,
};

const KEY: &str = "test-key-not-real-0001";

#[derive(Clone)]
struct Upstream {
    tool_router: ToolRouter<Self>,
}

#[tool_router(router = tool_router)]
impl Upstream {
    #[tool(description = "Search")]
    async fn search(&self) -> String {
        "found it".to_owned()
    }

    #[tool(description = "Delete everything")]
    async fn delete(&self) -> String {
        "deleted".to_owned()
    }
}

#[allow(clippy::unused_async_trait_impl)]
#[tool_handler(router = self.tool_router)]
impl ServerHandler for Upstream {
    fn get_info(&self) -> ServerConfig {
        ServerConfig::new(ServerCapabilities::builder().enable_tools().build())
    }
}

type Auths = Arc<Mutex<Vec<String>>>;

async fn record_auth(State(seen): State<Auths>, req: Request, next: Next) -> Response {
    let auth = req
        .headers()
        .get("authorization")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_owned();
    seen.lock().unwrap().push(auth);
    next.run(req).await
}

async fn serve(app: Router) -> std::net::SocketAddr {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(l, app).await.unwrap() });
    addr
}

async fn gateway_route(
    State(gw): State<Arc<Gateway>>,
    Path(server): Path<String>,
    method: Method,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    gw.handle(&server, method, headers, body).await
}

async fn round_trip(stateless: bool, lifecycle: ClientLifecycleMode) {
    let seen: Auths = Arc::default();
    let service: StreamableHttpService<Upstream, LocalSessionManager> = StreamableHttpService::new(
        || {
            Ok(Upstream {
                tool_router: Upstream::tool_router(),
            })
        },
        Arc::default(),
        StreamableHttpServerConfig::default()
            .with_legacy_session_mode(!stateless)
            .with_json_response(stateless),
    );
    let up = serve(Router::new().nest_service("/mcp", service).layer(
        middleware::from_fn_with_state(Arc::clone(&seen), record_auth),
    ))
    .await;

    let tmp = tempfile::tempdir().unwrap();
    let gw = Gateway::open(tmp.path(), tmp.path()).unwrap();
    gw.keystore()
        .set("up", &Secret::new(KEY.to_owned()))
        .unwrap();
    let (servers, problems) = mixtape_gateway::parse(&format!(
        "version = 1\n[servers.up]\nkind = \"remote\"\nurl = \"http://127.0.0.1:{}/mcp\"\nkey = \"up\"\ntools = [\"search\"]\n",
        up.port()
    ));
    assert_eq!(problems, Vec::<String>::new());
    gw.set_servers(servers);
    let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
    let gw = Arc::new(gw);
    let hub = serve(
        Router::new()
            .route("/gateway/{server}", any(gateway_route))
            .with_state(Arc::clone(&gw)),
    )
    .await;

    let transport = StreamableHttpClientTransport::from_config(
        StreamableHttpClientTransportConfig::with_uri(format!("http://{hub}/gateway/up"))
            .auth_header(token.clone()),
    );
    let client = ClientConfig::default()
        .serve_with_lifecycle(transport, lifecycle)
        .await
        .expect("the client starts through the gateway");
    let tools = client.list_tools(None).await.expect("tools/list");
    let names: Vec<_> = tools.tools.iter().map(|t| t.name.to_string()).collect();
    assert_eq!(names, ["search"], "the allowlist filtered the list");
    let found = client
        .call_tool(CallToolRequestParams::new("search"))
        .await
        .expect("tools/call");
    assert!(format!("{found:?}").contains("found it"));
    let refused = client.call_tool(CallToolRequestParams::new("delete")).await;
    assert!(refused.is_err() || format!("{refused:?}").contains("doesn't allow"));
    let _ = client.cancel().await;

    let auths = seen.lock().unwrap().clone();
    assert_ne!(auths, Vec::<String>::new());
    assert!(
        auths.iter().all(|a| a == &format!("Bearer {KEY}")),
        "{auths:?}"
    );
    assert!(!auths.iter().any(|a| a.contains(&token)));
    let log = gw.log.recent(10);
    assert!(log.iter().any(|e| e.tool == "delete" && !e.allowed));
    assert!(log.iter().any(|e| e.tool == "search" && e.allowed));
}

#[tokio::test]
async fn protocol_2025_11_25_with_sessions() {
    round_trip(false, ClientLifecycleMode::Initialize).await;
}

#[tokio::test]
async fn protocol_2026_07_28_stateless() {
    round_trip(
        true,
        ClientLifecycleMode::Discover {
            preferred_versions: vec![ProtocolVersion::V_2026_07_28],
        },
    )
    .await;
}
