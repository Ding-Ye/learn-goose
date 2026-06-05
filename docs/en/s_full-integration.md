---
title: "s_full · Integrated full agent"
chapter: full
slug: s_full-integration
est_read_min: 12
---

# s_full · Integrated full agent

> What this teaches: **wiring the ten isolated mechanisms of s01–s10 into one runnable CLI agent.** Every prior chapter pulled a single mechanism out to polish it alone; this chapter introduces no new mechanism, it answers the real question — how data flows when they run *together*. Trace one CLI request from recipe load through tool approval to a persisted reply and you can see exactly where each seam lives.

---

## 架构总览 / Architecture Overview

The integrated build is a self-contained module that strings the ten chapters into a pipeline along their dependency edges: a **recipe** (s10) declares the agent's persona and parameters, **renders** the system prompt (s04), which feeds the **agent loop** (s01) driven by the **provider stream** (s03), looping over the **message/content types** (s02). Tools are not built in — they come from **MCP extensions** (s05) that spawn a subprocess and expose themselves via `tools/list`, get located by name through the **dispatch router** (s06), are gated by the **approval** layer (s07), and only then run. Every turn is written to **session persistence** (s08); when the context nears the window limit, **context compaction** (s09) fires.

```
                 recipe.yaml
                     │ LoadRecipe (s10)
                     ▼
              [Recipe.Render] ──► system prompt
                     │ (s10)            │ Build (s04)
                     ▼                  ▼
              [BuildAgent] ──────► [Agent.Run] ◄── messages (s02)
                  (s10)               (s01)
                                    │   ▲
                       StreamChat   │   │ tool_result
                         (s03)      ▼   │
                   [collectStream] ─┘   │
                                        │
        MCP ext (s05) ──tools/list──► [Router] (s06)
         Initialize/CallTool            │ Dispatch
                                        ▼
                                 [ApprovalGate] (s07)
                                   approveAndDispatch
                                        │
                     ┌──────────────────┴───────────────┐
                     ▼                                   ▼
            [SessionManager] (s08)            [checkIfCompactionNeeded] (s09)
              AddMessage                         compactMessages
```

In one sentence: **recipes drive config, the loop drives control flow, MCP drives capability, approval drives safety, persistence and compaction drive the state lifecycle** — ten mechanisms each own one segment, and the seams between them exchange only three stable data shapes (`Message`/`Content`, `ToolSchema`, `StreamChunk`).

## 执行轨迹 / Execution Trace

Trace one CLI request: the user runs `go run . -recipe greet.yaml`, where the recipe carries a prompt that triggers a shell tool. Each step cites a real function (all findable in the matching `agents/sNN-<slug>/<file>.go`).

1. **Load the recipe.** `LoadRecipe` (`agents/s10-recipe-system/recipe.go`) parses the YAML/JSON bytes, fills the default `version`, then calls `Recipe.Validate` to check title/description/parameters.
2. **Resolve and render parameters.** `Recipe.Render` (`agents/s10-recipe-system/recipe.go`) uses `resolveParams` to merge declared defaults with CLI-supplied values and substitutes `{{ key }}` placeholders into prompt and instructions.
3. **Build the system prompt.** s04's `PromptManager.Builder()` starts a build; `SystemPromptBuilder.Build` (`agents/s04-system-prompt-templating/prompt.go`) renders `system.md.tmpl`, injecting the extension list, date, and mode, sorting by name to hit the provider's prompt cache.
4. **Start MCP extensions.** For each extension, `McpClient.Initialize` (`agents/s05-mcp-extension-client/mcp.go`) performs the JSON-RPC handshake; a failure means that extension isn't mounted.
5. **Discover tools.** `McpClient.ListTools` (`agents/s05-mcp-extension-client/mcp.go`) pulls back the `tools/list` schema catalog — exactly the tools to advertise to the model and register in the router.
6. **Build the router.** `NewRouter` (`agents/s06-tool-dispatch-router/router.go`) registers local tools under their bare name and extension tools under `<ext>__<tool>` into a handler table, tagging each with `categorizeTool`.
7. **Create/load the session.** `SessionManager.Create` (`agents/s08-session-persistence/session.go`) writes a new JSON file and adds its header to the in-memory index; resuming a chat goes through `SessionManager.Get`.
8. **Assemble the Agent.** `RenderedRecipe.BuildAgent` (`agents/s10-recipe-system/recipe.go`) wires `max_turns` from Settings into `Agent.MaxTurns`, instructions become the system prompt, and the rendered prompt becomes the first user message via `RenderedRecipe.OpeningMessage`.
9. **Enter the reply loop.** `Agent.Run` (`agents/s01-minimum-agent-loop/loop.go`) seeds history with that user message and enters the `for turn` loop.
10. **Stream the reply.** The loop calls the provider; `AnthropicProvider.StreamChat` (`agents/s03-provider-abstraction/provider.go`) POSTs `/v1/messages?stream=true`, `parseSSE` frames the SSE into `StreamChunk`s, and `collectStream` coalesces text deltas into one assistant message.
11. **Branch on stop_reason.** `Agent.Run` first appends the assistant turn to history; on `stop_reason == "tool_use"` it runs tools, otherwise it returns the text and stops.
12. **Route the tool requests.** `Router.Dispatch` (`agents/s06-tool-dispatch-router/router.go`) locates the handler by name for each `tool_use` block and produces one id-correlated `tool_result` per request.
13. **Pass the approval gate.** `ApprovalGate.approveAndDispatch` (`agents/s07-tool-approval-permissions/approval.go`) first `decide`s: read-only tools auto-pass, cached `always_*` verdicts are reused, otherwise `ConfirmationRouter.Await` blocks for a human verdict; only an approval actually runs the tool, otherwise it returns `DeclinedResponse`.
14. **Feed results back + persist.** The `tool_result` blocks are appended back as a user message and persisted via `SessionManager.AddMessage` (which also accrues tokens and bumps `UpdatedAt`); the loop returns to step 10 to give the model its next turn.
15. **Compact if needed.** Before the next turn, `checkIfCompactionNeeded` (`agents/s09-context-compaction/context.go`) tests `tokens/contextLimit > 0.8`; over the line, `compactMessages` asks the provider to summarize old history, flips the originals agent-invisible, appends the summary, and the loop continues with the slimmed context.
16. **Finish.** The model returns `end_turn`, `Agent.Run` extracts the final text via `extractText` and returns it to the CLI; the last assistant message was already persisted at step 14 — `SessionManager.Get` can retrieve it intact after a restart.

## 跨章交互图 / Cross-chapter Interaction

The sequence diagram below distinguishes **stable contracts** (interface shapes fixed at compile time) from **dynamic dispatch** (paths decided only at run time).

```
CLI        Agent(s01)   Provider(s03)   Router(s06)   ApprovalGate(s7)  MCP(s05)   Session(s8)
 │  Run()      │             │              │               │              │           │
 │────────────►│            │              │               │              │           │
 │             │ StreamChat  │              │               │              │           │
 │             │────────────►│  «contract: Provider»        │              │           │
 │             │◄────────────│ StreamChunk (s02 Content)    │              │           │
 │             │ stop=tool_use                              │              │           │
 │             │  Dispatch   │              │               │              │           │
 │             │────────────────────────────►│ «dynamic: route by name»   │           │
 │             │             │              │ approveAndDispatch          │           │
 │             │             │              │──────────────►│ «dynamic: approval»      │
 │             │             │              │               │ CallTool     │           │
 │             │             │              │               │─────────────►│ «contract: Tool»
 │             │             │              │               │◄─────────────│ Content   │
 │             │◄────────────────────────────│ []tool_result (id matched) │           │
 │             │ AddMessage  │              │               │              │           │
 │             │──────────────────────────────────────────────────────────────────────►│
 │             │ (loop: checkIfCompactionNeeded → compactMessages s09)     │           │
 │◄────────────│ end_turn → text                            │              │           │
```

- **Stable contracts (compile time):** `Provider` (`StreamChat`/`Complete`), `Tool` (`Schema`/`Call`), and the tagged-union shape of `Content`/`Message`. These three are the "walls" between chapters — s01 doesn't know whether Anthropic or a mock backs it, s06 doesn't know whether a handler is a local tool or an MCP subprocess; the fixed signatures isolate them.
- **Dynamic dispatch (run time):** tool routing (`categorizeTool` + handler-table lookup by string name), the approval verdict (read-only / cached / human tri-state), and MCP calls (id-correlated JSON-RPC round-trips). None of these "know the answer" at compile time — all are deferred to run time and decided by data, which is precisely where the agent's flexibility comes from.

## 故意省略 / Deliberate Omissions

The integrated build only stitches together the ten mechanisms the chapters already built; it still deliberately omits the large body of "surrounding systems" in goose's real code.

| Omitted | Upstream location | Why omitted |
|---------|-------------------|-------------|
| 15+ provider backends (OpenAI/Bedrock/Gemini…) | `providers/catalog.rs` + each `providers/*.rs` | s03's Anthropic + mock already teach the abstraction; the rest are repeat implementations of one trait with no new teaching point. |
| A real SQLite session store | `session/session_manager.rs` (sqlx pool) | s08 uses JSON files + an in-memory index so the chapter is dependency-free and testable; SQLite is discussed only as "another backend". |
| Scheduler (cron-style background runs) | `scheduler.rs` | It produces `SessionScheduled` sessions — an orchestration layer orthogonal to "how one request flows". |
| Subagents (an agent spawning agents) | `agents/subagent_*.rs` | Recursively starting another agent loop is an *application* of s01, not a new mechanism; it would blur the trace. |
| Security inspectors (prompt injection / dangerous commands) | `security/` | A whole separate interception pipeline; s07's approval gate already demonstrates the "judge before allowing" seam. |
| ACP (Agent Client Protocol) | `acp/` | A transport for external editors — another frontend beyond the CLI, not part of the core data flow. |
| Desktop UI / Tauri frontend | `ui/`, `crates/goose-server` | This course targets the agent *engine*; the UI is just one caller of it. |
| Exact token counting (tiktoken + LRU) | `token_counter.rs` | s09 uses a chars/4 heuristic: wrong in absolute terms but monotone in length, which is all the threshold decision needs. |
| Cross-session persistent permission store | `permission/` persistence layer | s07's `PermissionStore` is in-memory; teaching only needs to show the `always_*` caching semantics. |

## 延伸阅读 / Read Further

- **Appendix A — extensions as MCP servers:** a deep dive into goose's defining choice — no built-in tools, every capability is an MCP server. Covers the lifecycle, stdio vs HTTP transports, and how it enables 70+ third-party extensions.
- **Appendix B — upstream map:** maps every chapter back to files and line ranges in `crates/goose/src/`, plus a tour of modules this course doesn't cover (`scheduler.rs`, `security/`, `acp/`, `subagent_*`, …).
- **Re-read the seams chapter by chapter:** s01 (loop skeleton) → s03 (streaming contract) → s06 (routing) → s07 (approval) is the control-flow spine; rereading in that order makes the "walls" easiest to see.
- **Upstream source:** `reply` / `reply_internal` in `crates/goose/src/agents/agent.rs` (L1406-1940) is the Rust prototype of this integrated trace; reading it alongside shows which teaching simplifications this course made.
