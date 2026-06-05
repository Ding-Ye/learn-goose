# s01 · Minimum agent reply loop / 最小 Agent 回合循环

> The smallest thing that deserves the name "agent": a loop that sends the
> conversation to a provider, runs any tool the model asks for, feeds the result
> back, and repeats until the model stops.
>
> 配得上"Agent"之名的最小实现：一个循环——把对话发给 provider，运行模型请求的工具，
> 把结果喂回去，重复，直到模型不再请求工具为止。

This is chapter 1 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/agents/agent.rs` (`reply` / `reply_internal`).

本章是 **learn-goose** 的第 1 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/agents/agent.rs` 的 `reply` / `reply_internal`。

## What it does / 做什么

- `Agent.Run(ctx, prompt)` runs the turn loop: provider → tool → result → loop.
- Stops when the model returns `stop_reason: "end_turn"`; aborts at `MaxTurns`.
- Two tiny in-process tools (`echo`, `text_editor`) so it runs with no subprocess.
- Works with Anthropic's native API **and** any OpenAI-compatible endpoint.

- `Agent.Run(ctx, prompt)` 跑回合循环：provider → 工具 → 结果 → 再循环。
- 模型返回 `stop_reason: "end_turn"` 时停止；达到 `MaxTurns` 时中止。
- 两个进程内小工具（`echo`、`text_editor`），无需子进程即可运行。
- 同时支持 Anthropic 原生 API **和**任意 OpenAI 兼容端点。

## Files / 文件

| File | Role |
|------|------|
| `provider.go` | `Message` / `ContentBlock` / `ToolSchema` types, `Provider` interface, `AnthropicProvider` |
| `provider_openai.go` | `OpenAIProvider` + Anthropic⇄OpenAI wire translation |
| `tools.go` | `Tool` interface + `echo` and `text_editor` tools |
| `loop.go` | `Agent` reply loop (`Run`, `runTools`) — the chapter's core |
| `main.go` | CLI: provider profiles + `-provider/-model/-base-url/-v` flags |
| `loop_test.go`, `provider_openai_test.go` | 18 offline tests (a `fakeProvider`, no network) |

## Run it / 运行

```bash
cd agents/s01-minimum-agent-loop

# Anthropic (default). Set your key first.
export ANTHROPIC_API_KEY=sk-ant-...
go run . -v "use the echo tool to say pong"

# Any OpenAI-compatible backend — pick a profile, set its key.
export DEEPSEEK_API_KEY=...
go run . -provider deepseek -v "echo hello"

# Local model (vLLM/SGLang on :8000), no key needed for most.
go run . -provider local -model llama-3.3 "echo hi"

# Tests (no network):
go test -v ./...
```

Run `go run . -h` to see every provider profile (anthropic, openai, deepseek,
moonshot, qwen, groq, openrouter, local) and the env var each needs.

运行 `go run . -h` 可查看所有 provider 档案（anthropic、openai、deepseek、moonshot、
qwen、groq、openrouter、local）及各自所需的环境变量。

## The idea / 核心思想

The LLM is **stateless**: every call gets the entire conversation and returns
the next assistant turn. An agent is just the loop that (1) appends that turn to
history, (2) checks `stop_reason`, and (3) if tools were requested, runs them and
appends the results as a `user` message — then calls again. The "intelligence"
lives entirely in the provider; the loop only does plumbing. `MaxTurns` (1000
upstream, see `DEFAULT_MAX_TURNS`) is the safety valve that stops a tool-hungry
model from looping forever.

LLM 是**无状态**的：每次调用都拿到整段对话，返回下一个 assistant 回合。Agent 就是这样
一个循环：(1) 把该回合追加进历史，(2) 检查 `stop_reason`，(3) 若请求了工具就执行，并把
结果作为 `user` 消息追加——然后再次调用。"智能"全在 provider 里，循环只负责管道工作。
`MaxTurns`（上游为 1000，见 `DEFAULT_MAX_TURNS`）是防止工具型模型无限循环的安全阀。

## Next / 下一章

`s02` replaces the minimal `ContentBlock` with goose's full tagged-union
`MessageContent` (text / thinking / tool_request / tool_response) and its
JSON round-trip. `s03` generalizes the provider and adds real streaming; `s05`
makes tools come from MCP extension subprocesses instead of in-process structs.

`s02` 用 goose 完整的标签联合 `MessageContent`（text / thinking / tool_request /
tool_response）及其 JSON 往返替换最小化的 `ContentBlock`。`s03` 泛化 provider 并加入
真正的流式；`s05` 让工具来自 MCP 扩展子进程而非进程内结构体。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s01-minimum-agent-loop.rs` is used
under that license.
