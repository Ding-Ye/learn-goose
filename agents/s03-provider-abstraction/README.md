# s03 · Provider abstraction + streaming / Provider 抽象与流式

> One interface, many backends — and replies that arrive a chunk at a time. A
> `Provider` exposes `StreamChat` (a channel of chunks) plus a `Complete` that
> drains it; the same loop runs against Anthropic SSE, any OpenAI-compatible SSE,
> or an offline mock without changing a line.
>
> 一个接口，多个后端——而且回复是一块一块流式到达的。`Provider` 暴露 `StreamChat`
> （一个 chunk 通道）外加一个把通道排空的 `Complete`；同一套循环能跑在 Anthropic SSE、
> 任意 OpenAI 兼容 SSE 或离线 mock 上，一行都不用改。

This is chapter 3 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/providers/base.rs` (`trait Provider`) and
`providers/anthropic.rs` (the SSE `stream` impl).

本章是 **learn-goose** 的第 3 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/providers/base.rs` 的 `trait Provider` 与
`providers/anthropic.rs` 的 SSE `stream` 实现。

## What it does / 做什么

- `Provider` interface: `Name()`, `StreamChat(...) (<-chan StreamChunk, error)`, `Complete(...)`.
- `collectStream` reduces a chunk channel into one `Message` + `Usage` — shared by every `Complete`.
- `AnthropicProvider`: POST `/v1/messages` with `stream:true`, parses Anthropic SSE.
- `OpenAIProvider`: a second real backend (OpenAI Chat Completions SSE) behind the same interface.
- `mockProvider`: an offline test double that replays a canned chunk script.
- `ProviderRegistry`: name → constructor (unknown name = explicit error).

- `Provider` 接口：`Name()`、`StreamChat(...) (<-chan StreamChunk, error)`、`Complete(...)`。
- `collectStream` 把 chunk 通道归约成一个 `Message` + `Usage`——被每个 `Complete` 共用。
- `AnthropicProvider`：POST `/v1/messages` 带 `stream:true`，解析 Anthropic SSE。
- `OpenAIProvider`：同一接口背后的第二个真实后端（OpenAI Chat Completions SSE）。
- `mockProvider`：离线测试替身，回放预设的 chunk 脚本。
- `ProviderRegistry`：name → 构造器（未知 name 即显式报错）。

## Files / 文件

| File | Role |
|------|------|
| `provider.go` | `Content` / `Message` / `StreamChunk` types, the `Provider` interface, `collectStream`, and `AnthropicProvider` (SSE) |
| `provider_openai.go` | `OpenAIProvider` (SSE) + Anthropic→OpenAI request translation |
| `registry.go` | `ProviderRegistry` (name→constructor) + the offline `mockProvider` |
| `main.go` | CLI: `-mock` / `-stream` / `-provider` / `-model` / `-base-url` |
| `provider_test.go` | 10 offline tests (httptest SSE servers + the mock; no network) |
| `testdata/expected.txt` | expected output shape for the demos |

## Run it / 运行

```bash
cd agents/s03-provider-abstraction

# Offline — no API key, no network. Watch chunks arrive then collapse.
go run . -mock -stream "hi"

# Real Anthropic streaming.
export ANTHROPIC_API_KEY=sk-ant-...
go run . -stream "say pong in one word"

# Any OpenAI-compatible backend, same interface.
export DEEPSEEK_API_KEY=...
go run . -provider deepseek -stream "say pong in one word"

# Tests (no network — every backend is exercised against an httptest SSE server):
go test -v ./...
```

## The idea / 核心思想

goose hides 15+ LLM backends behind **one** trait whose single required method
is streaming (`stream`); `complete` is a *default* that just collects the stream
(`collect_stream`). We mirror that exactly: a backend only implements
`StreamChat`, and the package-level `collectStream` powers a uniform `Complete`.
Streaming matters because text arrives token-by-token (so a UI stays responsive),
while tool calls are only yielded once fully assembled — an asymmetry goose
documents on its `MessageStream` type and we reproduce in `StreamChunk`. The
`ProviderRegistry` decouples *which* backend (a string from config or a recipe)
from the loop that uses it, so switching models never means recompiling.

goose 把 15+ 个 LLM 后端藏在**一个** trait 后面，其唯一必须实现的方法是流式的
（`stream`）；`complete` 是个*默认实现*，只是把流收集起来（`collect_stream`）。我们完全
照搬：后端只实现 `StreamChat`，包级的 `collectStream` 驱动统一的 `Complete`。流式之所以
重要，是因为文本逐 token 到达（UI 才能保持响应），而工具调用只在**完整拼好**后才产出
——这个不对称 goose 在其 `MessageStream` 类型上有说明，我们用 `StreamChunk` 复现。
`ProviderRegistry` 把"用哪个后端"（来自配置或 recipe 的字符串）与使用它的循环解耦，
于是切换模型永远不需要重新编译。

## Next / 下一章

`s04` adds the prompt layer that fills the `system` string this chapter only
forwards. `s05` makes tools come from MCP extension subprocesses; `s09` reuses
this provider to summarize a conversation when the context window fills up.

`s04` 加入提示词层，填充本章只是转发的 `system` 字符串。`s05` 让工具来自 MCP 扩展子进程；
`s09` 复用本章的 provider，在上下文窗口塞满时对对话做摘要。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s03-provider-abstraction.rs` is used
under that license.
