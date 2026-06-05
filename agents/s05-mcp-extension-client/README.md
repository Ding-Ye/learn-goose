# s05 · MCP extension client / MCP 扩展客户端

> goose has **no built-in tools**. Every capability is an external *extension*
> that speaks the Model Context Protocol (MCP) over JSON-RPC 2.0. This chapter
> re-implements the host side: connect → `initialize` → `tools/list` →
> `tools/call` → close.
>
> goose **没有任何内置工具**。每一项能力都是一个外部*扩展*，通过 JSON-RPC 2.0
> 讲 MCP（模型上下文协议）。本章复刻宿主侧：连接 → `initialize` →
> `tools/list` → `tools/call` → 关闭。

This is chapter 5 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/agents/mcp_client.rs` (`McpClientTrait`) and
`extension_manager.rs` (extension lifecycle).

本章是 **learn-goose** 的第 5 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/agents/mcp_client.rs` 的 `McpClientTrait` 与
`extension_manager.rs` 的扩展生命周期。

## What it does / 做什么

- `McpClient` over a `Transport` interface: `Initialize`, `ListTools` →
  `[]ToolSchema`, `CallTool`.
- A **pluggable transport** is the key idea: the same client runs over an
  in-process fake server (hermetic tests) or a real `os/exec` subprocess.
- Distinguishes a **protocol error** (unknown tool → JSON-RPC `error`) from a
  **tool error** (the tool ran but failed → result with `isError: true`).

- `McpClient` 架在 `Transport` 接口之上：`Initialize`、`ListTools` →
  `[]ToolSchema`、`CallTool`。
- **可插拔的传输层**是核心思想：同一份客户端代码既能跑在进程内 fake 服务器上
  （可重现的测试），也能跑在真正的 `os/exec` 子进程上。
- 区分**协议错误**（未知工具 → JSON-RPC `error`）与**工具错误**
  （工具运行了但失败 → 结果带 `isError: true`）。

## Files / 文件

| File | Role |
|------|------|
| `mcp.go` | JSON-RPC 2.0 envelopes, `Transport` interface, `McpClient` (`Initialize` / `ListTools` / `CallTool`) — the chapter's core |
| `fakeserver.go` | In-process MCP server (`echo`, `add`) + `inProcessTransport` (what tests use) |
| `stdio.go` | `StdioTransport`: a real `os/exec` subprocess over newline-delimited JSON |
| `main.go` | Demo: `-` (in-process), `-exec` (subprocess), `-serve` (act as the server) |
| `mcp_test.go` | 8 hermetic tests (in-process transport only — no subprocess) |
| `testdata/expected.txt` | Byte-exact expected demo output |

## Run it / 运行

```bash
cd agents/s05-mcp-extension-client

# Default: talk to the bundled in-process fake MCP server (no subprocess).
go run .

# Subprocess: re-exec this binary as an MCP server, talk to it over stdio.
go run . -exec

# Tests (hermetic, in-process; no network, no subprocess):
go test ./...
```

Expected output (deterministic — no LLM involved):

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

## The idea / 核心思想

A tool, in goose, is not a function in the binary — it is a message you send to
another process. The host **spawns** an extension, performs an `initialize`
handshake (so both sides agree on the protocol version), asks `tools/list` to
discover what the extension offers, and invokes a tool with `tools/call`. Each
message is a JSON-RPC 2.0 frame correlated by a numeric `id`. The single most
useful abstraction is the `Transport` seam: it isolates *how the bytes travel*
(a subprocess pipe vs. an in-process call) from *what the client says*, which is
exactly what lets the tests be hermetic.

在 goose 里，工具不是二进制里的一个函数——而是你发给*另一个进程*的一条消息。
宿主**启动**一个扩展，做一次 `initialize` 握手（让两边对齐协议版本），用
`tools/list` 发现扩展提供了什么，再用 `tools/call` 调用某个工具。每条消息都是
一个 JSON-RPC 2.0 帧，靠数字 `id` 对应。最有用的抽象是 `Transport` 接缝：它把
*字节怎么走*（子进程管道 vs. 进程内调用）与*客户端说什么*分离开——这正是测试
得以可重现的原因。

## Next / 下一章

`s06` builds the tool dispatch router: the LLM emits tool requests, and the
router categorizes each one and routes it — local tools to in-process handlers,
extension tools to this MCP client — correlating responses back by id.

`s06` 构建工具分发路由：LLM 发出工具请求，路由器对每个请求分类并分发——本地工具
走进程内处理器，扩展工具走本章这个 MCP 客户端——再按 id 把响应对应回去。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s05-mcp-extension-client.rs` is used
under that license.
