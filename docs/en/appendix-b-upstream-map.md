---
title: "Appendix B · Upstream Map"
slug: appendix-b-upstream-map
kind: appendix
est_read_min: 10
---

# Appendix B · Upstream Map

> This appendix is a map: it ties each of the course's 10 chapters back to the real files and line numbers in upstream [block/goose](https://github.com/block/goose), then flags the modules we did **not** cover. All line numbers are pinned to SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`; paths are relative to `crates/goose/src/`.

---

## Reading order

If you want to read goose's backbone straight from the upstream source, the order below is the least effort — it follows our chapter dependency graph, from "what a message looks like" all the way to "how the Agent spins":

1. **`conversation/message.rs`** (maps to `s02`) — the atom of everything. Understand the `MessageContent` tagged union first; everything downstream passes it around.
2. **`providers/base.rs`** (maps to `s03`) — `trait Provider`, the unified contract for model backends. Once you've read it, any concrete backend reads easily.
3. **`prompt_template.rs` + `agents/prompt_manager.rs`** (maps to `s04`) — how the system prompt is rendered from a template.
4. **`agents/mcp_client.rs`** (maps to `s05`) — the client for a single MCP extension, the landing point of goose's "no built-in tools" philosophy.
5. **`agents/extension_manager.rs`** (maps to `s05`/`s06`) — manages all extensions, aggregates tools, dispatches tool calls to the right process.
6. **`agents/tool_execution.rs` + `permission/`** (maps to `s07`) — the tool-call context plus approval/permission judging.
7. **`session/session_manager.rs`** (maps to `s08`) — how sessions are persisted and how the schema is versioned.
8. **`context_mgmt/mod.rs`** (maps to `s09`) — how context is compacted when it overflows the window.
9. **`agents/agent.rs`** (maps to `s01`/`s06`) — the reply loop `reply` / `reply_internal` that stitches all of the above together, plus tool categorization and dispatch. Read it last, since it references every earlier module.

`recipe/mod.rs` (`s10`) can be inserted any time — it is the recipe system, fairly standalone, and depends on the templating from `s04`.

## File-to-session map

The table below ties each piece of upstream code back to our chapter. Line numbers are pinned to SHA `6251e563...`; the "Lines" column is the file's total line count at this SHA (for sanity-checking after you check out).

| Upstream file | Lines | What it does | Our session |
|---|---|---|---|
| `agents/agent.rs` | 3398 | `reply` / `reply_internal` loop (L1406 / L1616), `DEFAULT_MAX_TURNS=1000` (L67) | s01 |
| `agents/agent.rs` | 3398 | `categorize_tool` (L80-88) tool categorization, `dispatch_tool_call` (L916) | s06 |
| `conversation/message.rs` | 1819 | `enum MessageContent` tagged union (L263-274) | s02 |
| `conversation/message.rs` | 1819 | `struct ToolRequest` (L81) / `struct ToolResponse` (L176) / `struct Message` (L750) | s02 |
| `conversation/tool_result_serde.rs` | — | custom serialization for tool results (maps to s02's Marshal) | s02 |
| `providers/base.rs` | 1861 | `trait Provider` (L866-938), `complete` (L889) | s03 |
| `providers/anthropic.rs` | 480 | `struct AnthropicProvider` (L54), `impl Provider` (L301) | s03 |
| `prompt_template.rs` | 242 | `render_string` (L71) / `render_template` (L85) template rendering | s04 |
| `agents/prompt_manager.rs` | 495 | `struct PromptManager` (L22), `build` (L115) assembling the system prompt | s04 |
| `agents/mcp_client.rs` | 1156 | `trait McpClientTrait` (L69-142), `connect` (L443) | s05 |
| `agents/mcp_client.rs` | 1156 | `list_tools` (L623) / `call_tool` (L646) implementations | s05 |
| `agents/extension_manager.rs` | 2932 | `struct ExtensionManager` (L139), `add_extension` (L807) | s05 |
| `agents/extension_manager.rs` | 2932 | `get_prefixed_tools` (L1145) tool aggregation, `dispatch_tool_call` (L1647) | s06 |
| `agents/tool_execution.rs` | 188 | `struct ToolCallContext` (L17), `struct ToolCallResult` (L43) | s07 |
| `permission/permission_confirmation.rs` | 24 | `enum Permission` (L6-12) / `struct PermissionConfirmation` (L20-24) | s07 |
| `permission/permission_judge.rs` | 162 | `detect_read_only_tools` (L122) auto-passing read-only tools | s07 |
| `session/session_manager.rs` | 2876 | `struct Session` (L56), `create_session` (L324) / `add_message` (L348) / `get_session` (L336), `CURRENT_SCHEMA_VERSION=13` (L22) | s08 |
| `context_mgmt/mod.rs` | 810 | `DEFAULT_COMPACTION_THRESHOLD=0.8` (L19), `compact_messages` (L65), `check_if_compaction_needed` (L184-227) | s09 |
| `recipe/mod.rs` | 877 | `struct Recipe` (L43), `struct Settings` (L99), `struct RecipeParameter` (L198-207) | s10 |
| `recipe/template_recipe.rs` | 302 | recipe template rendering and parameter substitution | s10 |

## Symbol cross-reference

The table below maps our Go types/functions back to their closest upstream equivalents. The Go is a heavily simplified version — semantics align, signatures need not match verbatim.

| Our type/func | Upstream equivalent | File:line |
|---|---|---|
| `Content` (struct) | `enum MessageContent` | `conversation/message.rs:263` |
| `Message` (struct) | `struct Message` | `conversation/message.rs:750` |
| `Content` (tool_use branch) | `struct ToolRequest` | `conversation/message.rs:81` |
| `Provider` (interface) | `trait Provider` | `providers/base.rs:866` |
| `Provider.Complete` | `Provider::complete` | `providers/base.rs:889` |
| `AnthropicProvider` | `struct AnthropicProvider` | `providers/anthropic.rs:54` |
| `renderTemplate` | `render_string` | `prompt_template.rs:71` |
| `MCPClient` (interface) | `trait McpClientTrait` | `agents/mcp_client.rs:69` |
| `MCPClient.CallTool` | `McpClientTrait::call_tool` | `agents/mcp_client.rs:646` |
| `Extension` (struct) | `struct Extension` | `agents/extension_manager.rs:71` |
| `Router.Dispatch` | `ExtensionManager::dispatch_tool_call` | `agents/extension_manager.rs:1647` |
| `categorizeTool` | `categorize_tool` | `agents/agent.rs:80` |
| `PermissionDecision` | `enum Permission` | `permission/permission_confirmation.rs:6` |
| `SessionManager.Create` | `SessionManager::create_session` | `session/session_manager.rs:324` |
| `DEFAULT_COMPACTION_THRESHOLD` | `DEFAULT_COMPACTION_THRESHOLD` | `context_mgmt/mod.rs:19` |

## Suggested exercises

1. **Trace a tool call through two layers.** Set a breakpoint (or just read) at upstream `agents/agent.rs:916` `dispatch_tool_call`, follow it to the same-named method at `agents/extension_manager.rs:1647`, then to `call_tool` at `agents/mcp_client.rs:646`. Draw the full chain "model emits request → find the extension that owns the tool → cross-process call" and compare it to our `s06` `Router.Dispatch`.
2. **Add an HTTP transport to the mini.** Our `s05` only implements stdio. Read the `StreamableHttp` branch at upstream `extension_manager.rs:845`, add an `httpTransport` to the `s05` `Transport` seam, and verify the same `McpClient` runs without changing a line — that is the essence of upstream's "two transports, one protocol".
3. **Compare against the real schema version.** Upstream `CURRENT_SCHEMA_VERSION` is already at 13 (`session/session_manager.rs:22`), while our `s08` starts at a lower version. Read `session/legacy.rs` and `session/import_formats/` to feel the complexity of schema migration in a real project.
4. **Compare tool categorization strategies.** Our `s06` `categorizeTool` copies the `match` at upstream `agents/agent.rs:80-88` directly. Try folding in the idea behind `categorize_tools` (the batch version) at `agents/agent.rs:684` and observe the difference between async batch categorization and one-at-a-time.
5. **Read a real MCP server.** Pick an extension under `crates/goose-mcp/`, and against the `s05` client, assemble both sides of one full `tools/call` round-trip — "what the client sends / what the server returns".

## Caveats

- **Line numbers are pinned to SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`.** goose is an active project; these files change on main daily, so every `L<n>` above holds only for this one commit. Re-verify against any other commit — `agents/agent.rs`, `extension_manager.rs`, and `session_manager.rs` are multi-thousand-line files, so line drift accumulates fast.
- **Go is a teaching simplification, not a line-by-line port.** Upstream uses Rust traits, `async`/`await`, and `Arc<Mutex<…>>`; we use Go interfaces, channels, and `os/exec`. "Equivalent" means semantic correspondence, not signature parity — e.g. upstream `call_tool` also carries a `ToolCallContext` and a `CancellationToken`, which we deliberately dropped.
- **Big chunks this course does not cover.** Upstream is far more than these 10 chapters. Worth a look but untouched here: `providers/catalog.rs` plus 15+ real backends (azure, bedrock, gemini, databricks…); `security/`'s tool inspection and malicious-extension detection; `scheduler.rs` (40k-line scale) for scheduled tasks; `agents/subagent_*` for subagent execution; `acp/` for the Agent Client Protocol; the `config/` configuration system; `token_counter.rs` for real token counting (we estimate via chars/4); and `tracing/` for observability.
- **The Lines column is for sanity-checking only.** "Lines" is the file's total line count at this SHA, to let you quickly confirm after checkout that you have the same file; it is not the range we reference.
- **Paths are relative to `crates/goose/src/`.** All paths in the tables omit this prefix; `crates/goose-mcp/` is a different crate and is written out in full.
