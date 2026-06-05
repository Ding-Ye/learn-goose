# s04 · System prompt templating / 系统提示词模板渲染

> An agent's behavior lives in its **system prompt**, not in its code. This
> chapter renders that prompt from an embedded template against a typed context
> (active extensions, date, mode), lets a user override it wholesale, and wraps
> it in a `PromptManager` builder the agent loop calls to produce the `system`
> string it sends to the provider.
>
> Agent 的行为活在它的**系统提示词**里，而非代码里。本章把该提示词从一个嵌入式模板
> 针对一个带类型的上下文（活跃扩展、日期、模式）渲染出来，允许用户整体覆盖它，并用一个
> `PromptManager` builder 封装——agent 循环调用它来产出发给 provider 的 `system` 字符串。

This is chapter 4 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/prompt_template.rs` and `agents/prompt_manager.rs`.

本章是 **learn-goose** 的第 4 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/prompt_template.rs` 与 `agents/prompt_manager.rs`。

## What it does / 做什么

- `renderTemplate(name, overrideDir, ctx)` renders a registered template, with a
  **user-override file winning** over the embedded built-in.
- `system.md.tmpl` is baked into the binary via `//go:embed` — behavior changes
  need no recompile, and a user file replaces it entirely.
- `PromptManager.Builder()` accumulates extensions / mode / tool-counts, then
  `Build()` sorts extensions (for cache stability), renders, and appends keyed
  extra instructions.
- A broken template degrades to a one-line fallback constant — never a crash.

- `renderTemplate(name, overrideDir, ctx)` 渲染已注册的模板，**用户覆盖文件优先**于
  嵌入式内置模板。
- `system.md.tmpl` 通过 `//go:embed` 编进二进制——改行为无需重新编译，用户文件可整体替换。
- `PromptManager.Builder()` 累积扩展 / 模式 / 工具计数，然后 `Build()` 对扩展排序
  （为缓存稳定）、渲染、并追加带 key 的额外指令。
- 模板坏掉时降级为一行 fallback 常量——绝不崩溃。

## Files / 文件

| File | Role |
|------|------|
| `system.md.tmpl` | The embedded built-in system prompt (Go `text/template` syntax) |
| `prompt.go` | `renderTemplate` / `renderString`, `SystemPromptContext`, `ExtensionInfo`, `PromptManager` + builder — the chapter's core |
| `main.go` | CLI: render the prompt and print it (`-mode`, `-ext`, `-override-dir`, `-extra`, `-many-tools`, `-fixed-date`) |
| `prompt_test.go` | 14 offline tests (no network) |
| `testdata/expected.txt` | Golden render of the built-in prompt (no extensions, fixed date) |

## Run it / 运行

```bash
cd agents/s04-system-prompt-templating

# Built-in prompt, no extensions (header on stderr, prompt on stdout):
go run . -fixed-date

# Inject one extension and switch mode:
go run . -ext filesystem -mode chat -fixed-date

# Trigger the too-many-tools suggestion:
go run . -many-tools -fixed-date

# User override wins if ./myprompts/system.md exists:
mkdir -p myprompts && echo 'MY PROMPT for {{.GooseMode}} at {{.CurrentDateTime}}' > myprompts/system.md
go run . -override-dir ./myprompts -fixed-date

# Tests — fully offline:
go test -v ./...
```

## The idea / 核心思想

The system prompt is the agent's *intelligence*, and it's data, not code. goose
renders a template each turn against a context struct (active extensions, current
date, mode), so the same binary produces different instructions as the world
changes — and a user can drop a file in their config dir to take over the prompt
completely. The **precedence** (user file → embedded built-in) and the **stable
ordering** (extensions sorted by name, so the prompt is byte-identical across
sessions and the provider's prompt cache hits) are the two non-obvious decisions
worth internalizing. We model template logic as *dumb*: comparisons like
"too many tools?" are computed in Go and passed in as booleans.

系统提示词是 agent 的*智能*，而且它是数据、不是代码。goose 每回合都把一个模板针对一个
上下文结构体（活跃扩展、当前日期、模式）渲染——所以同一个二进制会随世界变化产出不同的
指令；用户也可以往配置目录丢一个文件来完全接管提示词。两个值得内化的非显然决策是：
**优先级**（用户文件 → 嵌入式内置）和**稳定排序**（扩展按名字排序，使提示词跨会话逐字
一致，命中 provider 的提示词缓存）。我们让模板逻辑保持*愚笨*：诸如"工具是否太多？"这类
比较在 Go 里算好，作为布尔值传进去。

## Next / 下一章

`s05` moves tools out of process: every tool becomes an MCP server spoken to over
stdio JSON-RPC, and the `ExtensionInfo` blurbs this chapter injects will be
discovered live from those subprocesses. `s10` reuses this exact templating to
substitute parameters into YAML recipes.

`s05` 把工具移出进程：每个工具都变成通过 stdio JSON-RPC 通信的 MCP 服务器，本章注入的
`ExtensionInfo` 简介将从这些子进程实时发现。`s10` 复用这套模板机制，把参数代入 YAML
recipe。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s04-system-prompt-templating.rs` is
used under that license.
