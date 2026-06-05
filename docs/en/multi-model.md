---
title: "Multi-model guide"
chapter: M
slug: multi-model
est_read_min: 8
---

# Multi-model guide (DeepSeek / Qwen / self-hosted …)

> What this teaches: every chapter that calls an LLM goes through one provider
> interface, so the mini-goose runs against Anthropic, any OpenAI-compatible
> endpoint, or a local model with a single flag.

## Why multi-model / 为什么要多模型

Upstream goose ships 15+ provider implementations behind a single `Provider`
trait (`crates/goose/src/providers/`). Our mini keeps that idea with a small
surface: one provider interface and two concrete implementations — native
Anthropic and an OpenAI-compatible client. Because the agent loop (s01) and the
provider registry (s03) depend only on the interface, you can run the curriculum
against **DeepSeek, Qwen, Moonshot/Kimi, Groq, OpenRouter, or a local
vLLM/SGLang server** without changing chapter logic.

## The Provider abstraction / Provider 抽象

- `agents/s01-minimum-agent-loop/provider.go` defines the interface + Anthropic
  client; `provider_openai.go` implements the OpenAI-compatible client.
- `agents/s03-provider-abstraction/registry.go` generalises construction:
  `constructLLM(name, opts)` returns the right streaming provider, mirroring
  goose's `crates/goose/src/providers/base.rs` trait + factory.

The loop never imports a concrete provider — swapping a backend is a constructor
choice, not a rewrite.

## One-line swap / 一行切换

```bash
# Anthropic (default)
export ANTHROPIC_API_KEY=sk-ant-...
go run . "list the files here"

# DeepSeek
export DEEPSEEK_API_KEY=sk-...
go run . -provider deepseek -model deepseek-chat "list the files here"

# Local (OpenAI-compatible)
go run . -provider local -base-url http://localhost:8000/v1 -model my-model "..."
```

| Profile | Env var | Default base URL |
|---|---|---|
| anthropic | `ANTHROPIC_API_KEY` | api.anthropic.com (native) |
| openai | `OPENAI_API_KEY` | api.openai.com/v1 |
| deepseek | `DEEPSEEK_API_KEY` | api.deepseek.com/v1 |
| moonshot | `MOONSHOT_API_KEY` | api.moonshot.cn/v1 |
| qwen | `DASHSCOPE_API_KEY` | dashscope.aliyuncs.com/compatible-mode/v1 |
| groq | `GROQ_API_KEY` | api.groq.com/openai/v1 |
| openrouter | `OPENROUTER_API_KEY` | openrouter.ai/api/v1 |
| local | `OPENAI_API_KEY` | http://localhost:8000/v1 |

## Mapping to upstream goose / 与上游 goose 的对应

goose's `trait Provider` (`crates/goose/src/providers/base.rs`) declares
`stream`/`complete`; each backend under `crates/goose/src/providers/`
(anthropic.rs, openai-compatible, databricks.rs, bedrock.rs, …) implements it,
and a catalog constructs one by name from config. Our s03 registry mirrors that
factory with the Anthropic-native + OpenAI-compatible families.

## Caveats / 注意事项

- **Streaming differences**: providers frame SSE slightly differently; our OpenAI
  client targets the common delta shape.
- **Capabilities vary**: tool-calling support differs across backends; goose's
  MCP-based tools (s05) are provider-agnostic and work regardless.
- **Context windows** differ; tune s09 compaction accordingly.
- **Some chapters don't call an LLM** (s05 MCP client, s08 sessions, s10 recipes
  are pure mechanism demos); multi-model only affects chapters that talk to a
  provider.
