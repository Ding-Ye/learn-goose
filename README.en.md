# learn-goose

> A Go re-implementation of [block/goose](https://github.com/block/goose)'s Rust agent engine, built one mechanism per chapter, each paired with a reading of the upstream Rust source.

English · [中文](./README.md)

## What this is

[goose](https://github.com/block/goose) is block's open-source AI agent framework (desktop / CLI / API) written in Rust. It connects to 15+ LLM providers and mounts 70+ extensions over the Model Context Protocol (MCP). Its core engine (`crates/goose/src/`) is nearly 190K lines of Rust — overwhelming to read head-on.

`learn-goose` does not teach you how to *use* goose. It teaches you how its engine grows from scratch. We re-implement that engine in Go **progressively**: each chapter is a self-contained Go module that adds exactly one mechanism, with a bilingual six-section explainer doc and a matching **reading of the upstream Rust source**. By the end, the goose engine stops being black magic.

- **Teaching target**: upstream `crates/goose/src/` (the agent engine), pinned at SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`.
- **Teaching skeleton**: Go (each chapter ≤1000 LOC, no cross-chapter imports; each session re-declares the small set of shared types it needs).
- **Production implementation**: upstream Rust. Every chapter bridges the two.
- **Wire shape**: Anthropic `/v1/messages`.

## Curriculum

| # | Chapter | Mechanism | Doc |
|---|---------|-----------|-----|
| s01 | [Minimum agent reply loop](docs/en/s01-minimum-agent-loop.md) | The reply-loop skeleton (send → reply → run tool & loop, else stop) | ✅ |
| s02 | [Message & content types](docs/en/s02-message-content-types.md) | The MessageContent tagged union + Anthropic wire-shape serialization | ✅ |
| s03 | [Provider abstraction + streaming](docs/en/s03-provider-abstraction.md) | The `Provider` interface + streaming chunks + real Anthropic SSE | ✅ |
| s04 | [System prompt templating](docs/en/s04-system-prompt-templating.md) | `text/template` rendering of the system prompt + user overrides | ✅ |
| s05 | [MCP extension client](docs/en/s05-mcp-extension-client.md) | A stdio JSON-RPC MCP client (goose has no native tools) | ✅ |
| s06 | [Tool dispatch router](docs/en/s06-tool-dispatch-router.md) | Tool categorization + routing + correlating responses by id | ✅ |
| s07 | [Tool approval & permissions](docs/en/s07-tool-approval-permissions.md) | An approval gate + decision cache (once / always) + read-only auto-pass | ✅ |
| s08 | [Session persistence](docs/en/s08-session-persistence.md) | Schema-versioned session storage (conversation / metadata / tokens) | ✅ |
| s09 | [Context compaction](docs/en/s09-context-compaction.md) | Summarizing old messages past a threshold, preserving recent ones | ✅ |
| s10 | [Recipe system](docs/en/s10-recipe-system.md) | YAML parameterized agent configs + template substitution | ✅ |
| s_full | Integrated full agent | Wiring the mechanisms above into a runnable CLI agent | ✅ |
| A | [Appendix A · Extensions as MCP servers](docs/en/appendix-a-extensions-as-mcp-servers.md) | goose's defining choice: no native tools — every capability is an MCP server | ✅ |
| B | [Appendix B · Upstream source-reading map](docs/en/appendix-b-upstream-map.md) | Each chapter ↔ upstream file/line ranges, plus a tour of uncovered modules | ✅ |

> ✅ = doc and code ready; ⏳ = planned. The progressive implementation for each chapter lives in `agents/sNN-<slug>/`.

## Quickstart

Every chapter is a standalone Go module you can `go run` directly:

```bash
cd agents/s01-minimum-agent-loop
go run . "list files in this repo"
```

s01 defaults to a built-in fake provider, so the reply loop runs fully offline. To use a real LLM, set `ANTHROPIC_API_KEY` and pick a backend with `-provider`:

```bash
export ANTHROPIC_API_KEY=sk-ant-...
go run . -provider anthropic "list files in this repo"
```

## Web viewer

The repo ships a Next.js docs viewer (bilingual, with an upstream source-reading view) under `web/`:

```bash
cd web
npm install
npm run dev
# open http://localhost:3000
```

## Acknowledgements

- Upstream project [block/goose](https://github.com/block/goose), licensed under Apache-2.0. This repo is a pedagogical Go re-implementation of its engine; all upstream source excerpts remain copyright Block, Inc.
- Pedagogy inspired by [shareAI-lab/learn-claude-code](https://github.com/shareAI-lab/learn-claude-code).

## License

[MIT](./LICENSE) © 2026 Ding-Ye

## Multi-model support

Every chapter that calls an LLM (s01, s03) supports multiple backends through the Provider abstraction: native Anthropic plus any OpenAI-compatible endpoint (DeepSeek / Qwen / Moonshot / Groq / OpenRouter / local vLLM). See the [multi-model guide](docs/en/multi-model.md).
