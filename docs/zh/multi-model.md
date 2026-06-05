---
title: "多模型接入指南"
chapter: M
slug: multi-model
est_read_min: 8
---

# 多模型接入指南（DeepSeek / Qwen / 自托管 …）

> 教什么：每个调用 LLM 的章节都走同一个 provider 接口，所以只改一个参数，mini-goose
> 就能跑在 Anthropic、任意 OpenAI 兼容端点，或本地模型上。

## Why multi-model / 为什么要多模型

上游 goose 在单一 `Provider` trait（`crates/goose/src/providers/`）后面提供了 15+ 个 provider
实现。我们的 mini 保留这个思想，接口面更小：一个 provider 接口，两个具体实现——Anthropic
原生与 OpenAI 兼容客户端。因为 agent loop（s01）与 provider 注册表（s03）都只依赖接口，你可以
把课程跑在 **DeepSeek、Qwen、Moonshot/Kimi、Groq、OpenRouter，或本地 vLLM/SGLang** 上，
而不改章节逻辑。

## The Provider abstraction / Provider 抽象

- `agents/s01-minimum-agent-loop/provider.go` 定义接口 + Anthropic 客户端；
  `provider_openai.go` 实现 OpenAI 兼容客户端。
- `agents/s03-provider-abstraction/registry.go` 把构造一般化：`constructLLM(name, opts)`
  返回对应的流式 provider，对应 goose 的 `crates/goose/src/providers/base.rs` trait + 工厂。

loop 从不 import 具体 provider——换后端只是构造选择，不是重写。

## One-line swap / 一行切换

```bash
# Anthropic（默认）
export ANTHROPIC_API_KEY=sk-ant-...
go run . "list the files here"

# DeepSeek
export DEEPSEEK_API_KEY=sk-...
go run . -provider deepseek -model deepseek-chat "list the files here"

# 本地（OpenAI 兼容）
go run . -provider local -base-url http://localhost:8000/v1 -model my-model "..."
```

| Profile | 环境变量 | 默认 base URL |
|---|---|---|
| anthropic | `ANTHROPIC_API_KEY` | api.anthropic.com（原生） |
| openai | `OPENAI_API_KEY` | api.openai.com/v1 |
| deepseek | `DEEPSEEK_API_KEY` | api.deepseek.com/v1 |
| moonshot | `MOONSHOT_API_KEY` | api.moonshot.cn/v1 |
| qwen | `DASHSCOPE_API_KEY` | dashscope.aliyuncs.com/compatible-mode/v1 |
| groq | `GROQ_API_KEY` | api.groq.com/openai/v1 |
| openrouter | `OPENROUTER_API_KEY` | openrouter.ai/api/v1 |
| local | `OPENAI_API_KEY` | http://localhost:8000/v1 |

## Mapping to upstream goose / 与上游 goose 的对应

goose 的 `trait Provider`（`crates/goose/src/providers/base.rs`）声明 `stream`/`complete`；
`crates/goose/src/providers/` 下每个后端（anthropic.rs、openai 兼容、databricks.rs、bedrock.rs……）
实现它，再由 catalog 按名字从配置构造其一。我们的 s03 注册表用 Anthropic 原生 + OpenAI 兼容
两大家族复刻了这个工厂。

## Caveats / 注意事项

- **流式差异**：各家 SSE 分帧略有不同；我们的 OpenAI 客户端面向通用 delta 形态。
- **能力差异**：各后端 tool-calling 支持不一；goose 基于 MCP 的工具（s05）与 provider 无关，始终可用。
- **上下文窗口**不同，按 s09 压缩相应调整。
- **有些章节不调用 LLM**（s05 MCP 客户端、s08 会话、s10 recipe 是纯机制 demo）；多模型只影响
  真正对接 provider 的章节。
