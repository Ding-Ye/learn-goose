# s02 · Message & content types / 消息与内容类型

> goose's `MessageContent` is a rich tagged union — text, thinking, tool_use,
> tool_result — that must round-trip losslessly to the Anthropic wire shape. This
> chapter builds that union, its constructors, and a custom JSON codec that keeps
> all the variant dispatch in one place.
>
> goose 的 `MessageContent` 是一个丰富的标签联合——text、thinking、tool_use、
> tool_result——它必须无损往返到 Anthropic 的线缆格式。本章实现这个联合、它的构造器，
> 以及把所有变体分发集中到一处的自定义 JSON 编解码。

This is chapter 2 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/conversation/message.rs` (`MessageContent` L263-274,
`Message` L750-757, `ToolRequest`/`ToolResponse` L81-184).

本章是 **learn-goose** 的第 2 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/conversation/message.rs` 的 `MessageContent`（L263-274）、
`Message`（L750-757）、`ToolRequest`/`ToolResponse`（L81-184）。

## What it does / 做什么

- `Content` is a tagged union over `Type` with four wire variants: `text`,
  `tool_use`, `tool_result`, `thinking`.
- `MarshalJSON` / `UnmarshalJSON` translate to/from the **Anthropic wire shape**
  (snake_case `tool_use` / `tool_result`), emitting only each variant's fields.
- Constructors (`NewText`, `NewToolUse`, `NewToolResult`, `NewToolError`,
  `NewThinking`) and `Message` builders (`WithText`, `WithToolUse`, …).
- Query helpers: `AsConcatText`, `ToolRequests`, `WithoutThinking`.

- `Content` 是以 `Type` 为标签的联合，四个线缆变体：`text`、`tool_use`、
  `tool_result`、`thinking`。
- `MarshalJSON` / `UnmarshalJSON` 与 **Anthropic 线缆格式**互转（snake_case 的
  `tool_use` / `tool_result`），且只输出各变体自己的字段。
- 构造器（`NewText`、`NewToolUse`、`NewToolResult`、`NewToolError`、
  `NewThinking`）与 `Message` 构建器（`WithText`、`WithToolUse` 等）。
- 查询助手：`AsConcatText`、`ToolRequests`、`WithoutThinking`。

## Files / 文件

| File | Role |
|------|------|
| `content.go` | `Role`, the `Content` union, constructors, custom Marshal/Unmarshal, `Message` + builders + query helpers — the chapter's core |
| `main.go` | `demo()` tour: build a mixed-content conversation, marshal to wire, round-trip, filter |
| `content_test.go` | 9 offline tests (round-trips, is_error, thinking filter, mixed array, unknown-type errors, golden file) |
| `testdata/expected.txt` | pinned `go run .` output |

## Run it / 运行

```bash
cd agents/s02-message-content-types

# Print the guided tour: human view, wire JSON, round-trip check, error block.
go run .

# Tests (no network):
go test -v ./...
```

Expected output shape (full text in `testdata/expected.txt`):

期望输出形态（完整文本见 `testdata/expected.txt`）：

```
== Wire JSON (assistant turn) ==
{
  "role": "assistant",
  "content": [
    { "type": "thinking", "thinking": "..." },
    { "type": "text", "text": "Let me compute that." },
    { "type": "tool_use", "id": "toolu_01", "name": "calculator", "input": { "expression": "6 * 7" } }
  ],
  "created": 1700000001
}
```

## The idea / 核心思想

A message is a **list of typed content blocks**, not a string. The model can
think, talk, and call several tools in a single assistant turn, and a tool result
is itself a content block on the *next* user turn. Rust models this as an `enum`
where the compiler guarantees a `tool_use` never carries stray text. Go has no sum
type, so we use one struct + a `Type` discriminant and push the safety into the
custom `MarshalJSON`/`UnmarshalJSON`: each variant emits and reads only its own
fields, and an unknown `Type` is a hard error in both directions.

The subtle part is that goose keeps **two** serializations of the same data: its
session/on-disk format is camelCase and internally tagged (`toolRequest`,
`toolResponse`, nested `status`/`value`), while what it actually sends a provider
is the Anthropic wire (`tool_use`, `tool_result`, flat, snake_case). We model the
wire shape directly, because that is the JSON s03 will POST to `/v1/messages`.

一条消息是**带类型内容块的列表**，而不是字符串。模型可以在同一个 assistant 回合里思考、
说话、并调用多个工具；而工具结果本身是*下一个* user 回合上的一个内容块。Rust 用 `enum`
建模，由编译器保证 `tool_use` 绝不会夹带多余的文本。Go 没有 sum type，于是我们用一个
结构体 + 一个 `Type` 判别字段，把安全性下推到自定义的 `MarshalJSON`/`UnmarshalJSON`：
每个变体只输出与读取自己的字段，未知的 `Type` 在两个方向上都直接报错。

微妙之处在于 goose 为同一份数据保留了**两套**序列化：它的会话/磁盘格式是 camelCase 且
内部标签化（`toolRequest`、`toolResponse`，嵌套的 `status`/`value`），而它真正发给
provider 的是 Anthropic 线缆格式（`tool_use`、`tool_result`，扁平、snake_case）。我们
直接建模线缆格式，因为那正是 s03 将 POST 到 `/v1/messages` 的 JSON。

## What changed vs s01 / 相对 s01 的变化

s01 had a flat `ContentBlock` with default struct marshalling and three implicit
types. s02 promotes it to a real `Content` union with a custom codec (variant
dispatch, hard errors on unknown types), adds the `thinking` variant, and adds
constructors, `Message` builders, and the `AsConcatText` / `ToolRequests` /
`WithoutThinking` query helpers the later loops rely on.

s01 用的是扁平的 `ContentBlock`，靠默认结构体序列化，三种隐式类型。s02 把它升级为真正的
`Content` 联合 + 自定义编解码（变体分发、未知类型直接报错），新增 `thinking` 变体，并补上
构造器、`Message` 构建器，以及后续循环依赖的 `AsConcatText` / `ToolRequests` /
`WithoutThinking` 查询助手。

## Next / 下一章

`s03` generalizes `Provider` and adds real streaming, turning these `Content`
blocks into a channel of `StreamChunk`s assembled into a `Message`. `s06` routes
the `ToolRequests()` to handlers; `s08` persists the `Message` list.

`s03` 泛化 `Provider` 并加入真正的流式，把这些 `Content` 块变成 `StreamChunk` 的通道
再拼装成 `Message`。`s06` 把 `ToolRequests()` 路由到处理器；`s08` 持久化 `Message`
列表。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s02-message-content-types.rs` is used
under that license.
