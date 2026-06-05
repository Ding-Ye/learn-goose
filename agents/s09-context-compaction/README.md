# s09 · Context compaction / 上下文压缩

> Long conversations overflow the context window. When agent-visible history
> crosses ~80% of the window, goose asks the provider to summarize the old
> messages into one block, hides the originals from the model (but keeps them for
> the UI), and re-appends the live user question. This chapter builds that cycle:
> a chars/4 token estimator + cache, `checkIfCompactionNeeded`, and
> `compactMessages`.
>
> 长对话会撑爆上下文窗口。当 agent 可见的历史超过窗口约 80% 时，goose 让 provider 把旧消息
> 摘要成一块，对模型隐藏原始消息（但 UI 仍保留），再把当前用户问题重新追加进来。本章实现
> 这套循环：chars/4 token 估算器 + 缓存、`checkIfCompactionNeeded`、`compactMessages`。

This is chapter 9 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/context_mgmt/mod.rs` (`DEFAULT_COMPACTION_THRESHOLD`,
`compact_messages`, `check_if_compaction_needed`).

本章是 **learn-goose** 的第 9 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/context_mgmt/mod.rs` 的 `DEFAULT_COMPACTION_THRESHOLD`、
`compact_messages`、`check_if_compaction_needed`。

## What it does / 做什么

- `estimateTokens` (chars/4, rounded up) + a `tokenCache` so history isn't re-counted each turn.
- `checkIfCompactionNeeded`: counts only **agent-visible** tokens; `ratio > threshold` triggers; `threshold<=0||>=1` disables.
- `compactMessages`: asks the provider to summarize, flips originals agent-invisible, appends an agent-only summary + continuation, and re-appends the most-recent text-only user message.
- `MessageMetadata{UserVisible, AgentVisible}`: the visibility swap that lets the UI keep full history while the model sees only the summary.
- `fakeProvider`: an offline summarizer so the whole cycle runs with no API key / no network.

- `estimateTokens`（chars/4 向上取整）+ `tokenCache`，避免每轮重新计数历史。
- `checkIfCompactionNeeded`：只统计 **agent 可见** 的 token；`ratio > threshold` 触发；`threshold<=0||>=1` 关闭。
- `compactMessages`：让 provider 摘要，把原始消息翻成 agent 不可见，追加 agent-only 的摘要 + 续写提示，再把最近的纯文本用户消息重新追加。
- `MessageMetadata{UserVisible, AgentVisible}`：这套可见性翻转让 UI 保留完整历史，而模型只看到摘要。
- `fakeProvider`：离线摘要器，整套循环无需 API key / 网络即可运行。

## Files / 文件

| File | Role |
|------|------|
| `provider.go` | Canonical `Content`/`Message`/`MessageMetadata` types, the `Provider` interface, and the offline `fakeProvider` summarizer |
| `context.go` | `estimateTokens` + `tokenCache`, `checkIfCompactionNeeded`, `compactMessages` (+ `doCompact`, visibility helpers) |
| `main.go` | CLI: `-limit` / `-threshold` / `-turns` / `-manual` — an offline demo of the compaction cycle |
| `context_test.go` | 9 offline tests (no network) |
| `testdata/expected.txt` | expected output shape for the demos |

## Run it / 运行

```bash
cd agents/s09-context-compaction

# Offline — no API key, no network. 8 turns blow a 120-token window -> compaction.
go run .

# Stay under the threshold (no compaction).
go run . -turns 2

# Manual compaction: don't preserve a live user message.
go run . -manual

# Disable auto-compaction entirely.
go run . -threshold 0

# Tests (no network):
go test -v ./...
```

## The idea / 核心思想

A running agent keeps appending to its conversation, but the model's context
window is finite and priced per token. goose's answer is **proactive**: before a
turn, check whether agent-visible tokens exceed `DEFAULT_COMPACTION_THRESHOLD`
(0.8) of the window; if so, summarize. The clever part is the visibility split —
the originals don't get deleted, they get flagged `agent_invisible`, so the UI
still renders the whole conversation while the model only pays for a one-block
summary. An auto-compact also re-appends the most recent text-only user message
verbatim, so the live question survives the summarization intact. Token counting
is a chars/4 heuristic here (the threshold cares about *trend*, not exact tokens),
behind a cache for the same reason goose uses an LRU: re-counting unchanged
history every turn is wasted work.

运行中的 agent 会不断往对话里追加内容，但模型的上下文窗口是有限的、按 token 计费。goose 的
做法是**主动式**：每个回合前，检查 agent 可见的 token 是否超过窗口的
`DEFAULT_COMPACTION_THRESHOLD`（0.8）；超过就摘要。精妙之处在于可见性拆分——原始消息不会被
删除，而是被标记为 `agent_invisible`，于是 UI 仍然渲染整段对话，而模型只为一块摘要付费。
自动压缩还会把最近的纯文本用户消息原样重新追加，使当前问题完整地穿过摘要。这里的 token 计数是
chars/4 启发式（阈值在意的是*趋势*而非精确 token），并加了缓存——和 goose 用 LRU 同理：
每轮重算没变过的历史是浪费。

## Next / 下一章

`s10` is the recipe system: declarative YAML configs that parameterize an agent
(provider, model, prompt, parameters). This chapter (s09) reuses the `Provider`
from `s03` purely to summarize — a nice reminder that the provider abstraction
serves more than the main reply loop.

`s10` 是 recipe 配方系统：用声明式 YAML 配置参数化一个 agent（provider、model、prompt、
参数）。本章（s09）纯粹复用 `s03` 的 `Provider` 来做摘要——很好地提醒我们：provider 抽象
服务的不只是主回复循环。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s09-context-compaction.rs` is used
under that license.
