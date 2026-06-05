---
title: "Appendix A · Extensions as MCP Servers"
slug: appendix-a-extensions-as-mcp-servers
kind: appendix
est_read_min: 12
---

# Appendix A · Extensions as MCP Servers

> Topic: goose's most distinctive design choice — **it ships with no built-in tools at all**. Reading files, running a shell, editing code, searching the web: every capability is a separate MCP server subprocess. This appendix unpacks that choice — its lifecycle, its two transports, why it sustains 70+ third-party extensions, and how our mini compresses it into one page of Go in `s05`.

---

## What this appendix is about

The main chapters are sliced by *mechanism* — one chapter for the reply loop, one for the Provider abstraction, one for the MCP client. That slicing is great for writing code incrementally, but it has a cost: it scatters goose's **architectural soul** across several chapters. This appendix reassembles it.

goose's soul is a single sentence: **the Agent carries no tools of its own.** That sounds like a flaw; it is actually its biggest lever. A traditional agent framework hardcodes "read a file", "run a command", "search the web" as in-process functions; to add a capability you must edit the framework's source, recompile, and re-release. goose inverts this: every capability is an external process that exposes its tool catalog over the standard Model Context Protocol (MCP). The host knows nothing about those tools at compile time — it asks "what tools do you have?" at **runtime**.

This one choice flips the coupling of the entire system. This appendix answers four questions: (1) what the mental model actually looks like; (2) where it lands in upstream `crates/goose/src/agents/`; (3) how our `s05-mcp-extension-client` reproduces it for minimal cost; (4) what to read to go deeper. It reads best right after the main `s05` chapter — `s05` teaches you "how to write an MCP client", and this appendix tells you "why all of goose is built on top of it".

## The mental model

Think of a tool call as a **cross-process RPC**, not a function call. The host (goose) and the capability provider (the extension) are two independent processes connected only by a narrow message channel that speaks JSON-RPC 2.0. An extension's entire life is just five steps:

```ascii-anim frames=2 interval=900
[FRAME 1]
  goose host                         extension process (MCP server)
  ┌────────────┐                     ┌─────────────────────┐
  │  Agent     │   1. spawn ───────► │  (subprocess boots)  │
  │  loop      │   2. initialize ──► │  align protocol ver. │
  │            │ ◄── handshake ───── │  declare capabilities│
  │            │   3. tools/list ──► │                     │
  │            │ ◄── tool catalog ── │  [read, write, ...] │
  └────────────┘                     └─────────────────────┘
       speaks JSON-RPC; numeric id pairs request with response

[FRAME 2]
  goose host                         extension process (MCP server)
  ┌────────────┐                     ┌─────────────────────┐
  │  Agent     │   4. tools/call ──► │  do the real work   │
  │  loop      │      {name, args}   │  (read file/run cmd) │
  │            │ ◄── CallToolResult  │                     │
  │            │   5. shutdown ────► │  (subprocess exits)  │
  └────────────┘                     └─────────────────────┘
   welcome to goose's core: no built-in tools, only talking processes
```

**Two transports, one protocol.** *How* bytes flow between the two processes is a swappable detail:

- **stdio**: the host launches a local subprocess via `os/exec`; requests are written to its stdin, responses read from its stdout, framed line-by-line as NDJSON. Almost all local extensions (filesystem, shell, developer tools) use this.
- **HTTP (Streamable HTTP)**: the extension is a remote HTTP service; the host connects over streaming HTTP. Remote SaaS extensions and OAuth-gated extensions use this.

The point: swapping the transport does not change the protocol. The three frames `initialize` / `tools/list` / `tools/call` are byte-for-byte identical whether they ride stdio or HTTP. So the host abstracts "transport" behind a seam that the upper logic is blind to.

**Why does this sustain 70+ extensions?** Because the cost of adding a capability is driven to the floor: you write a process that speaks MCP, and goose does not need to know what language you wrote it in, where it runs, or how it works inside — it only asks `tools/list` at runtime and splices the tools you report into the tool list it hands the model. Framework and capability are fully decoupled, so the extension ecosystem can grow wildly, independent of goose's main repo. That is the full weight of the phrase "extensions as MCP servers".

**The mistake beginners hit most: a protocol error is not a tool error.** "Unknown tool" / "unknown method" are JSON-RPC-layer `error`s; whereas "the tool ran but failed" (e.g. invalid arguments) is a **normally returned** `CallToolResult` that merely carries `isError: true`. Conflating the two is the single most common bug when wiring up MCP.

## How it shows up in upstream

This mental model lands mainly in two upstream files: `mcp_client.rs` (the client for a single extension) and `extension_manager.rs` (manages all extensions, aggregates tools, dispatches calls). Line numbers are pinned to SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`.

- **`agents/mcp_client.rs` L69-142** — `trait McpClientTrait`: the unified interface every MCP client implements. The three core methods are `list_tools`, `call_tool`, `get_info`; everything else (resources, prompts, subscriptions) ships with default implementations. This is the contract for "the only things the host can do to an extension".
- **`agents/mcp_client.rs` L411-424** — `get_info()` builds the `initialize` request: it declares the protocol version via `ProtocolVersion::V_2025_03_26` (L423) and the host's capabilities (roots / sampling / elicitation) via `ClientCapabilities::builder()`. This is the source of the handshake frame.
- **`agents/mcp_client.rs` L443-501** — `McpClient::connect` / `connect_with_container`: generic over `IntoTransport` (L452), meaning the same client code runs on both stdio and HTTP; L491 `client.serve(transport)` actually establishes the connection and completes the `initialize` handshake.
- **`agents/mcp_client.rs` L623-672** — the implementations of `list_tools` and `call_tool`: each builds one `ClientRequest` frame, sends it, then pattern-matches on `ServerResult`; a type mismatch returns `UnexpectedResponse`. This is exactly "one request frame, one response frame, aligned by type".
- **`agents/extension_manager.rs` L139-147** — `struct ExtensionManager`: holds every live extension in `extensions: Mutex<HashMap<String, Extension>>` and maintains `tools_cache` + `tools_cache_version` (L143-144) to cache the tool catalog.
- **`agents/extension_manager.rs` L328-360** — `child_process_client`: the actual landing of the stdio transport; L353 `TokioChildProcess::builder(command).spawn()` is the "spawn" step, even piping the subprocess's stderr.
- **`agents/extension_manager.rs` L807-845** — `add_extension`: the entry point for registering an extension. The `match &config` starting at L839 branches by `ExtensionConfig` variant — `StreamableHttp` (L845) takes the HTTP client, the rest take a subprocess client. This is where "two transports, one protocol" forks in code.
- **`agents/extension_manager.rs` L1145-1161** — `get_prefixed_tools`: aggregates the tools every extension reports into one list (prefixed with the extension name to avoid collisions) to feed the model. L1280 / L1323 call `list_tools` per client and handle pagination cursors.
- **`agents/extension_manager.rs` L1647-1701** — `dispatch_tool_call`: after the model emits a tool request, it first `resolve_tool`s to find the extension that owns the tool (L1654), then calls that extension client's `call_tool` (L1695-1696). This is the heart of "route to the correct process".

## How our mini reflects it

The main chapter [`s05-mcp-extension-client`](./s05-mcp-extension-client.md) compresses all of the above into one page of runnable Go, deliberately keeping only the load-bearing parts:

- **The `Transport` seam** maps to upstream `McpClient` being generic over `IntoTransport` (`mcp_client.rs` L452). We isolate "how bytes flow" behind a `Transport` interface: production uses `StdioTransport` (a real `os/exec` subprocess + NDJSON framing), tests use `inProcessTransport` (calling the fake server's `handle()` directly). The same `McpClient` runs on both — so tests need no subprocess, no PATH dependency, and have no races.
- **The `MCPClient` interface** (`ListTools` / `CallTool`) maps to the three core methods of upstream `McpClientTrait` (`mcp_client.rs` L70-85). We drop the resource/prompt/subscription branches that ship with defaults, keeping only the two tool-related methods plus one `initialize` handshake.
- **The JSON-RPC envelope + `id` correlation** maps to upstream pairing requests and responses by `RequestId` (the request/response pattern-matching at `mcp_client.rs` L623-672). We hand-write minimal JSON-RPC 2.0 frames, give each request a monotonically increasing `id`, and reject responses whose `id` does not match.
- **Protocol error vs tool error** — this invariant is explicitly pinned by the `s05` tests: an unknown tool returns a JSON-RPC `error`, while an in-tool failure returns a `CallToolResult` with `isError: true` — matching upstream semantics.
- **The `Extension` struct** maps to upstream `struct Extension` in `extension_manager.rs` (L71-82, holding `config` + `client`). In the mini it is just `{ Name, Client }`, making the point that "an extension = a name + a client that speaks MCP".

In the `s_full` integration chapter, this MCP client finally wires up to the Provider (s03), the router (s06), and approvals (s07): start extensions → `tools/list` to discover tools → the model emits a tool_use → route to the right extension → `tools/call` to execute. `s05` is the foundation of that chain.

## Further reading

- Upstream `crates/goose-mcp/`: the real implementations of goose's first-class MCP extensions (developer tools, computer control, and more) — the best template for "how to write an MCP server".
- Upstream `agents/extension_manager.rs` L1503-1647: resource and MCP App handling, showing MCP is not just tools — it can also expose resources and UI.
- Upstream `agents/mcp_client.rs` L411-424, the `ProtocolVersion::V_2025_03_26`: cross-reference the MCP spec to see protocol-version negotiation in detail.
- Main chapters [`s05-mcp-extension-client`](./s05-mcp-extension-client.md) and [`s06-tool-dispatch-router`](./s06-tool-dispatch-router.md): the former builds the client, the latter wires it into the Agent's tool dispatch.
- Appendix B [Upstream map](./appendix-b-upstream-map.md): where every file cited here lives in the full repo, plus the file-to-session mapping.
