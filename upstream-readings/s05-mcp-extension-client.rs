// Source: crates/goose/src/agents/mcp_client.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalink:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/mcp_client.rs#L68-L92
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/mcp_client.rs#L433-L501
//
// This is the host side of goose's tool system. goose ships ZERO built-in tools;
// every capability is an external MCP server. `McpClientTrait` is the contract
// the agent talks to; `McpClient` is the concrete impl that wraps a transport.
// Our Go `McpClient` (agents/s05-mcp-extension-client/mcp.go) is the same shape
// with the rmcp/tokio machinery replaced by a hand-rolled JSON-RPC round-trip
// over a pluggable `Transport`.
//
// ============================================================================
// mcp_client.rs L68-92 — the trait the agent depends on.
// We implement the two load-bearing methods (list_tools, call_tool) plus an
// Initialize the trait gets for free from rmcp's handshake (see get_info).
// ============================================================================

#[async_trait::async_trait]
pub trait McpClientTrait: Send + Sync {
    // >>> tools/list. goose passes a `next_cursor` because MCP paginates the
    // >>> tool catalog; our ListTools fetches a single page (the fake server
    // >>> returns everything at once) — the minimal subset from the plan.
    async fn list_tools(
        &self,
        session_id: &str,
        next_cursor: Option<String>,
        // >>> Cooperative cancellation. Our Go version threads context.Context
        // >>> through RoundTrip instead of a separate token.
        cancel_token: CancellationToken,
    ) -> Result<ListToolsResult, Error>;

    // >>> tools/call. `arguments` is an optional JSON object — exactly our
    // >>> `map[string]interface{}`. The result (CallToolResult) carries content
    // >>> blocks + an is_error flag: a tool that RAN but failed is is_error=true,
    // >>> distinct from a protocol Error (e.g. unknown tool). We mirror this with
    // >>> CallToolResult.IsError vs. a returned rpcError.
    async fn call_tool(
        &self,
        ctx: &ToolCallContext,
        name: &str,
        arguments: Option<JsonObject>,
        cancel_token: CancellationToken,
    ) -> Result<CallToolResult, Error>;

    // >>> The cached handshake result. After connect(), server_info holds the
    // >>> InitializeResult; our McpClient.Info() returns the same thing.
    fn get_info(&self) -> Option<&InitializeResult>;

    // >>> Extension instructions, prepended to the system prompt by the agent.
    // >>> We expose them as InitializeResult.Instructions.
    fn get_instructions(&self) -> Option<String> {
        self.get_info().and_then(|info| info.instructions.clone())
    }
    // (list_resources / read_resource / list_prompts / get_prompt / subscribe /
    //  update_working_dir omitted — all default to TransportClosed and are not
    //  part of s05's minimal tool-only subset.)
}

// ============================================================================
// mcp_client.rs L433-501 — the concrete client and how a transport becomes one.
// ============================================================================

/// The MCP client is the interface for MCP operations.
pub struct McpClient {
    // >>> The live connection. rmcp's RunningService owns the background task
    // >>> that multiplexes requests/responses over the stream by id. Our
    // >>> `Transport` interface is the equivalent seam — but synchronous, one
    // >>> request/response per RoundTrip.
    client: Mutex<RunningService<RoleClient, GooseClient>>,
    notification_subscribers: Arc<Mutex<Vec<mpsc::Sender<ServerNotification>>>>,
    // >>> Cached after the handshake. == our McpClient.serverInfo.
    server_info: Option<InitializeResult>,
    timeout: std::time::Duration,
    docker_container: Option<String>,
}

impl McpClient {
    // >>> connect() is the lifecycle entry point: take a transport, perform the
    // >>> MCP handshake, cache the server info. T: IntoTransport means the SAME
    // >>> McpClient works over a child process OR streamable HTTP — that
    // >>> transport-agnosticism is exactly what our Transport interface buys us,
    // >>> and why our tests can swap in an in-process fake.
    pub async fn connect<T, E, A>(
        transport: T,
        timeout: std::time::Duration,
        provider: SharedProvider,
        client_name: String,
        capabilities: GooseMcpClientCapabilities,
        working_dir: PathBuf,
    ) -> Result<Self, ClientInitializeError>
    where
        T: IntoTransport<RoleClient, E, A>,
        E: std::error::Error + From<std::io::Error> + Send + Sync + 'static,
    {
        let notification_subscribers =
            Arc::new(Mutex::new(Vec::<mpsc::Sender<ServerNotification>>::new()));

        // >>> GooseClient is the ClientHandler: it answers server->client
        // >>> requests (sampling, roots, elicitation). s05 is client->server
        // >>> only, so we have no equivalent — our server never calls back.
        let client = GooseClient::new(
            notification_subscribers.clone(),
            provider,
            client_name.clone(),
            capabilities.clone(),
            working_dir,
        );

        // >>> serve() performs the initialize handshake and starts the I/O loop.
        // >>> Our Initialize() sends one `initialize` frame and caches the reply;
        // >>> rmcp does it as part of wiring up the RunningService.
        let client: rmcp::service::RunningService<rmcp::RoleClient, GooseClient> =
            client.serve(transport).await?;

        // >>> peer_info() is the server's InitializeResult, captured at handshake.
        let server_info = client.peer_info().cloned();

        Ok(Self {
            client: Mutex::new(client),
            notification_subscribers,
            server_info,
            timeout,
            docker_container,
        })
    }
    // (connect_with_container + send_request_with_context omitted — the latter
    //  injects session_id/working_dir into each request's _meta and awaits the
    //  response with a timeout/cancel select; our McpClient.call does the plain
    //  id-correlated round-trip without the context injection.)
}

// ============================================================================
// Reading map — follow these to see the rest of the extension system:
//
//   crates/goose/src/agents/mcp_client.rs
//     L68-92    McpClientTrait                       -> s05 McpClient methods (THIS FILE)
//     L411-424  GooseClient::get_info (client caps)  -> s05 initializeParams
//     L433-441  struct McpClient                     -> s05 McpClient struct
//     L443-501  connect()                            -> s05 NewClient + Initialize
//     L515-534  send_request_with_context            -> s05 McpClient.call (id correlation)
//     L623-672  list_tools / call_tool impls         -> s05 ListTools / CallTool
//
//   crates/goose/src/agents/extension_manager.rs
//     L139-147  struct ExtensionManager (caches clients) -> s06 will hold many clients
//     L807-905  add_extension (spawn + negotiate MCP)    -> s05 StdioTransport spawn
//
// Start at McpClientTrait (L68), see how connect() (L443) turns a transport into
// a client, then read list_tools/call_tool (L623, L646) to see the request
// frames. That trace is the real-source map for s05 -> s06 (tool dispatch).
// ============================================================================
