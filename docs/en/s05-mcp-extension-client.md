---
title: "s05 · MCP extension client"
chapter: 05
slug: s05-mcp-extension-client
est_read_min: 11
---

# s05 · MCP extension client

> What this teaches: the **MCP extension client** — the layer that turns "a tool" from an in-process function into "a message you send to another process". It gets its own chapter because it is goose's most distinctive design choice: goose has *no* built-in tools; every capability is an MCP server speaking JSON-RPC.

---

## Problem

Through s04 our tools have been in-process Go structs — `echo`, `text_editor`, all living inside one binary. Convenient for teaching, but goose's real architecture is the opposite: **it has zero built-in tools**. Reading files, running shell, editing code, fetching the web — each is a separate subprocess (an "extension") that exposes its tools over the standard Model Context Protocol. That is exactly why goose can plug in 70+ third-party extensions without recompiling.

So how does a host talk to a process it knew nothing about at compile time? Via a small protocol: spawn the process, do an `initialize` handshake to agree on a version, ask `tools/list` for its catalog, then invoke a tool with `tools/call`. Every message is a JSON-RPC 2.0 frame correlated by a numeric `id`. This chapter builds that client — and it must keep its tests **reliable**, which is itself a non-obvious design constraint.

## Solution

Think of a tool call as one RPC: the client sends a request frame, the server returns a response frame, and the `id` pairs them. The only "transport detail" the client needs is hidden behind a `Transport` interface — separating *how the bytes travel* (a subprocess's stdin/stdout vs. an in-process function call) from *what the client says*.

1. **The `Transport` seam is the chapter's pivot.** Production uses `StdioTransport` (a real `os/exec` subprocess, newline-delimited JSON); tests use `inProcessTransport` (a direct call into the fake server's `handle()`). The same `McpClient` code runs over both — so the tests have no subprocess, no PATH dependency, no races.
2. **A protocol error ≠ a tool error.** An unknown tool/method → a JSON-RPC `error` (we return a Go error); a tool that ran but failed (e.g. bad arguments) → a normal `CallToolResult` with `isError: true`. Conflating these is the classic MCP beginner bug.
3. **`id` correlation is the load-bearing invariant.** Each request gets a unique, monotonically increasing `id`; the client rejects a response whose `id` doesn't match. Over a real subprocess, responses can interleave, and pairing by `id` is the only reliable way.

## How It Works

```ascii-anim frames=2
┌───────────────────────────────────────────────────────────────┐
│  McpClient                                Transport (pluggable) │
│  ─────────                                ─────────────────     │
│                                                                 │
│  Initialize ──┐  {"id":1,"method":"initialize"}                 │
│               ▼                              ┌──────────────┐   │
│            RoundTrip ───────────────────────►  fakeServer   │   │
│               ▲                              │  .handle()   │   │
│  ◄── {"id":1,"result":{serverInfo,...}} ─────┤ (in-process) │   │
│                                              │      or      │   │
│  ListTools ──► RoundTrip ───── id:2 ────────►│  subprocess  │   │
│  ◄── {tools:[echo, add]}                     │ stdin/stdout │   │
│                                              │   (NDJSON)   │   │
│  CallTool ───► RoundTrip ───── id:3 ────────►└──────────────┘   │
│  ◄── {content:[{text:"pong"}], isError:false}                   │
└───────────────────────────────────────────────────────────────┘
```

The core of `McpClient`, excerpted from [`agents/s05-mcp-extension-client/mcp.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s05-mcp-extension-client/mcp.go):

```go
// Transport is the byte-level pipe. The client only knows how to round-trip one
// request frame to one response frame; how the bytes travel is the Transport's
// job — and the reason the tests are hermetic.
type Transport interface {
	RoundTrip(ctx context.Context, req rpcRequest) (rpcResponse, error)
	Close() error
}

// call allocates the next id, marshals params, round-trips, and surfaces a
// protocol-level rpcError as a Go error. The id correlation is load-bearing:
// over a real subprocess, responses can interleave, and matching ids is the
// only way to pair a reply with its request.
func (c *McpClient) call(ctx context.Context, method string, params interface{}, out interface{}) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()

	var raw json.RawMessage
	if params != nil {
		b, _ := json.Marshal(params)
		raw = b
	}
	resp, err := c.transport.RoundTrip(ctx, rpcRequest{
		JSONRPC: jsonRPCVersion, ID: id, Method: method, Params: raw,
	})
	if err != nil {
		return fmt.Errorf("%s transport: %w", method, err)
	}
	if resp.ID != id { // reject a mismatched response
		return fmt.Errorf("%s: response id %d != request id %d", method, resp.ID, id)
	}
	if resp.Error != nil {
		return resp.Error // protocol error, e.g. unknown method/tool
	}
	if out != nil {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

func (c *McpClient) CallTool(ctx context.Context, name string, args map[string]interface{}) (*CallToolResult, error) {
	if c.Info() == nil {
		return nil, fmt.Errorf("CallTool: call Initialize first") // never before the handshake
	}
	var res CallToolResult
	if err := c.call(ctx, "tools/call", callToolParams{Name: name, Arguments: args}, &res); err != nil {
		return nil, err // unknown tool → returns here
	}
	return &res, nil // tool failure → res.IsError == true
}
```

**4 non-obvious points**:

1. **The `Transport` interface is the whole secret to hermetic tests.** One interface, two impls: `inProcessTransport` turns `RoundTrip` into a deterministic function call, so tests can never hang or race; `StdioTransport` is the real subprocess. Upstream achieves the same transport-agnosticism with a `T: IntoTransport` generic.
2. **The two "errors" mean different things.** `CallTool` returning a Go error = the *protocol* broke (no such tool); a returned `*CallToolResult` with `IsError=true` = the *tool* failed (bad args, but it ran). The model needs to *see* the latter to self-correct, so it is data, not an exception.
3. **No other request before the handshake.** `ListTools`/`CallTool` both check `Info() == nil` and fail fast, rather than sending an out-of-order request the MCP spec forbids.
4. **`id`s are monotonic and verified.** The client owns the counter (locked, since it may be called concurrently) and asserts the response `id` equals the request `id` — the `badIDTransport` test pins this invariant.

## What Changed (vs. s04)

Before s05, a tool was an in-process struct implementing the `Tool` interface; s05 changes the *source* of tools to an external process, and the wire protocol of the call changes with it:

```diff
-// s01–s04: a tool is an in-process struct, a direct method call.
-type Tool interface {
-	Schema() ToolSchema
-	Execute(ctx context.Context, input map[string]interface{}) (string, error)
-}
-result, err := tool.Execute(ctx, input) // same process, synchronous return
+// s05: the tool lives in another process; the call becomes a JSON-RPC round-trip.
+type Transport interface {
+	RoundTrip(ctx context.Context, req rpcRequest) (rpcResponse, error)
+	Close() error
+}
+type McpClient struct { transport Transport; nextID int; serverInfo *InitializeResult }
+res, err := client.CallTool(ctx, "echo", map[string]interface{}{"text": "pong"})
+// err != nil          → protocol error (unknown tool)
+// res.IsError == true → tool-level failure (the tool ran but refused)
```

The semantic shift is bigger than the code. A tool is no longer "a function I call" but "a message I send to someone else". That has three knock-on effects: the tool catalog must be **discovered** at runtime (`tools/list`) rather than hard-coded; failure now has *two* layers (protocol vs. tool); and the caller must manage a connection *lifecycle* (spawn → initialize → … → close). s06 builds a router on top of this client, dispatching the model's tool requests to either local handlers or this MCP client.

## Try It

```bash
cd agents/s05-mcp-extension-client

# Default: talk to the bundled in-process fake MCP server (no subprocess).
go run .

# Subprocess: re-exec this binary as an MCP server (-serve), talk over stdio.
go run . -exec

# Tests (hermetic, in-process; no network, no subprocess):
go test -v ./...
```

Expected output shape (deterministic — no LLM, byte-for-byte reproducible):

```
[s05] initialized server=fake-mcp v0.1.0 protocol=2025-03-26
[s05] instructions: A demo MCP server exposing echo and add.
[s05] 2 tools:
       - echo: Echo back the provided text.
       - add: Add two integers a and b.
[s05] echo -> "pong" (isError=false)
[s05] add(2,3) -> 5
[s05] call nope -> error (expected): jsonrpc error -32602: unknown tool: nope
```

`-exec` (subprocess) prints **exactly the same** thing as the default (in-process) — same client code, different pipe. The key facts: both tools are discovered, `echo` round-trips its argument, `add(2,3)=5`, and the unknown tool `nope` lands as a `-32602` protocol error (not an `isError` result).

## Upstream Source Reading

In goose the client contract is `McpClientTrait` in `crates/goose/src/agents/mcp_client.rs` (L68-92), and the concrete `McpClient` at L433-501 turns a transport into a client via `connect()`. Upstream uses the `rmcp` crate (a full MCP implementation) plus tokio to multiplex requests/responses by `id` on a background task; we hand-roll the few frames we need and do a synchronous `Transport.RoundTrip`. (Fully annotated version with a reading map: [`upstream-readings/s05-mcp-extension-client.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s05-mcp-extension-client.rs).)

```upstream:crates/goose/src/agents/mcp_client.rs#L68-L92
#[async_trait::async_trait]
pub trait McpClientTrait: Send + Sync {
    async fn list_tools(
        &self,
        session_id: &str,
        next_cursor: Option<String>,      // MCP paginates the catalog; we fetch one page
        cancel_token: CancellationToken,  // cooperative cancel; we use context.Context
    ) -> Result<ListToolsResult, Error>;

    async fn call_tool(
        &self,
        ctx: &ToolCallContext,
        name: &str,
        arguments: Option<JsonObject>,    // == our map[string]interface{}
        cancel_token: CancellationToken,
    ) -> Result<CallToolResult, Error>;   // result carries is_error: tool failure ≠ protocol error

    fn get_info(&self) -> Option<&InitializeResult>;  // cached handshake result == our Info()

    // Extension instructions, prepended to the system prompt by the agent;
    // we expose them as InitializeResult.Instructions.
    fn get_instructions(&self) -> Option<String> {
        self.get_info().and_then(|info| info.instructions.clone())
    }
    // (list_resources / read_resource / list_prompts / get_prompt / subscribe
    //  default to TransportClosed — not part of s05's tool-only subset.)
}
```

**Reading notes**:

- **Transport-agnosticism**: upstream's `connect()` is `T: IntoTransport`, so the same `McpClient` runs over a subprocess *or* streamable HTTP; our `Transport` interface is the minimal version of that idea, and it is exactly what lets the tests swap in an in-process fake. The only difference is generics + a background I/O task vs. an interface + a synchronous round-trip.
- **`is_error` vs `Error`**: upstream `call_tool` returns `Result<CallToolResult, Error>` — `Err` is the protocol layer (transport closed, unknown method), while `CallToolResult` itself has `is_error` (a tool-layer failure). We copy this two-layer semantics verbatim: a Go error vs. `CallToolResult.IsError`.
- **Fields we skip**: the trait also has `list_resources` / `read_resource` / `list_prompts` / `get_prompt` / `subscribe` / `update_working_dir`, all defaulting to `TransportClosed`. MCP is more than tools (resources, prompts, notifications), but s05 teaches the "tools" spine only.
- **Session context injection**: upstream injects `session_id`/`working_dir` into each request's `_meta` (`send_request_with_context`, L515+); our `call` does a plain id-correlated round-trip without that context — it would be noise for teaching.
- **A "correct but imperfect" choice we keep**: `ListTools` fetches only the first page. Upstream paginating with `next_cursor` is right (an extension can expose hundreds of tools), but a pagination loop would drown the chapter's point — so we keep a single page and flag it here.

**Read further**: start at `McpClientTrait` (mcp_client.rs L68), see how `connect()` (L443) turns a transport into a client, then read `list_tools`/`call_tool` (L623, L646) for the real request frames; then jump to `extension_manager.rs`'s `add_extension` (L807) to see how goose spawns the subprocess and negotiates MCP. That trace is the real-source map for s05 → s06.

---

**Next**: s06 builds the **tool dispatch router** on top of this MCP client — the model emits tool requests, and the router categorizes and routes each one (local tools in-process, extension tools via this client), correlating responses back by `id`.
