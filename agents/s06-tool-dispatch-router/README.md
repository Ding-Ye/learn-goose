# s06 · Tool dispatch router / 工具分发路由

> The model emits a batch of tool requests; the agent must categorize each one,
> route it to the right handler (a local Go tool or an MCP extension from s05),
> and feed every result back as a `tool_result` whose `tool_use_id` matches the
> original request. This chapter builds that router.
>
> 模型一次性发出一批工具请求；Agent 必须给每个请求归类、路由到正确的处理器
> （本地 Go 工具，或 s05 的 MCP 扩展），并把每个结果作为 `tool_result` 回灌，
> 其 `tool_use_id` 要与原始请求一一对应。本章就来实现这个路由器。

This is chapter 6 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/agents/agent.rs` — `categorize_tool` (L80-88),
`categorize_tools` (L684-760) and `dispatch_tool_call` (L916-1058).

本章是 **learn-goose** 的第 6 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/agents/agent.rs` 的 `categorize_tool`（L80-88）、
`categorize_tools`（L684-760）与 `dispatch_tool_call`（L916-1058）。

## What it does / 做什么

- `categorizeTool(name)` ports the upstream classifier: it looks only at the
  **local** name after the final `__` (so `developer__shell` → `shell`) and
  maps it to one of `shell` / `read` / `write` / `other`.
- `Router` holds a handler table built from **local tools** plus **MCP
  extensions** (each extension's tools register as `<ext>__<tool>`).
- `Router.Dispatch([]Content) []Content` runs each request and returns one
  `tool_result` per request, correlated by `ToolUseID` — including an
  **error-flagged result for unknown tools** rather than dropping them.

- `categorizeTool(name)` 复刻上游分类器：只看最后一个 `__` 之后的**本地名**
  （所以 `developer__shell` → `shell`），映射到 `shell` / `read` / `write` /
  `other` 之一。
- `Router` 维护一张处理器表，由**本地工具**和 **MCP 扩展**共同构成
  （扩展的每个工具以 `<ext>__<tool>` 形式注册）。
- `Router.Dispatch([]Content) []Content` 执行每个请求，按 `ToolUseID` 一一
  返回 `tool_result`——未知工具会得到一个**带错误标记的结果**，而不是被丢弃。

## Files / 文件

| File | Role |
|------|------|
| `provider.go` | Canonical shared types (`Content`, `Message`, `Tool`, `MCPClient`, `Extension`) from plan.md's catalog. 共享类型。 |
| `router.go` | `ToolCategory` + `categorizeTool` + `Router.Dispatch`. The core of the chapter. 本章核心。 |
| `main.go` | Runnable demo: one local tool + one in-process MCP extension, dispatching a batch. 可运行 demo。 |
| `router_test.go` | 7 tests: categorize mapping, routing, id correlation, unknown-tool error, MCP routing, handler error, build error. |
| `testdata/expected.txt` | Deterministic transcript of `go run .`. |

## Run it / 运行

```bash
cd agents/s06-tool-dispatch-router

# Dispatch a 3-request batch (echo + calc__add + a bogus tool).
go run .

# Also print each request's category.
go run . -v

# Tests.
go test -v ./...
```

Expected shape (deterministic):

```
[s06] dispatched 3 requests -> 3 results
       id=t1 isError=false result=hi
       id=t2 isError=false result=5
       id=t3 isError=true  result=unknown tool: "ghost__vanish"
```

## What changed vs s05 / 相对 s05 的变化

s05 gave us a single `MCPClient` that could `ListTools` and `CallTool` against
one extension. s06 puts a **router** in front of many tools at once: it merges
local tools and MCP extensions into one name→handler table, classifies each
incoming request, and guarantees a 1:1 request→result mapping by id. This is
the seam s07 will wrap with an approval gate.

s05 给了我们一个能对单个扩展 `ListTools` / `CallTool` 的 `MCPClient`。s06 在
众多工具之前架起一个**路由器**：把本地工具与 MCP 扩展合并成一张
名字→处理器表，给每个进来的请求归类，并按 id 保证请求与结果的 1:1 对应。
这正是 s07 将要用审批门包裹的接缝。

## Read further / 延伸阅读

- Bilingual chapter docs: [`docs/zh/s06-tool-dispatch-router.md`](../../docs/zh/s06-tool-dispatch-router.md) ·
  [`docs/en/s06-tool-dispatch-router.md`](../../docs/en/s06-tool-dispatch-router.md)
- Annotated upstream excerpt: [`upstream-readings/s06-tool-dispatch-router.rs`](../../upstream-readings/s06-tool-dispatch-router.rs)
