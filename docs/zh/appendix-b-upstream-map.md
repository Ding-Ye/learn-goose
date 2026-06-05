---
title: "附录 B · 上游源码地图"
slug: appendix-b-upstream-map
kind: appendix
est_read_min: 10
---

# 附录 B · 上游源码地图

> 这份附录是一张地图：把本课程的 10 章逐一对回上游 [block/goose](https://github.com/block/goose) 的真实文件与行号，再标出我们**没有**覆盖的那些模块。所有行号锚定在 SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`，路径相对 `crates/goose/src/`。

---

## 阅读顺序

如果你想顺着上游源码读一遍 goose 的主干，按下面这个顺序最省力——它和我们的章节依赖图一致，从"消息长什么样"一路读到"Agent 怎么转起来"：

1. **`conversation/message.rs`**（对应 `s02`）——一切的原子。先搞懂 `MessageContent` 这个标签联合体，后面所有东西都在传它。
2. **`providers/base.rs`**（对应 `s03`）——`trait Provider`，模型后端的统一契约。读完这个再去看任何一个具体 backend 都不费劲。
3. **`prompt_template.rs` + `agents/prompt_manager.rs`**（对应 `s04`）——系统提示词怎么从模板渲染出来。
4. **`agents/mcp_client.rs`**（对应 `s05`）——单个 MCP 扩展的客户端，goose"无内置工具"哲学的落点。
5. **`agents/extension_manager.rs`**（对应 `s05`/`s06`）——管理所有扩展、聚合工具、把工具调用分发到正确的进程。
6. **`agents/tool_execution.rs` + `permission/`**（对应 `s07`）——工具调用的上下文与审批/权限判定。
7. **`session/session_manager.rs`**（对应 `s08`）——会话怎么持久化、schema 怎么版本化。
8. **`context_mgmt/mod.rs`**（对应 `s09`）——上下文超窗时怎么压缩。
9. **`agents/agent.rs`**（对应 `s01`/`s06`）——把以上全部缝起来的回合循环 `reply` / `reply_internal`，以及工具分类与分发。压轴读，因为它引用前面所有模块。

`recipe/mod.rs`（`s10`）可以随时插入——它是配方系统，独立性较强，依赖 `s04` 的模板能力。

## 文件-章节映射

下表把每一处上游代码对回我们的章节。行号锚定 SHA `6251e563...`；"行数"列是该文件在本 SHA 下的总行数（用于你 checkout 后核对）。

| 上游文件 | 行数 | 它做什么 | 对应章节 |
|---|---|---|---|
| `agents/agent.rs` | 3398 | `reply` / `reply_internal` 回合循环（L1406 / L1616），`DEFAULT_MAX_TURNS=1000`（L67） | s01 |
| `agents/agent.rs` | 3398 | `categorize_tool`（L80-88）工具分类，`dispatch_tool_call`（L916） | s06 |
| `conversation/message.rs` | 1819 | `enum MessageContent` 标签联合体（L263-274） | s02 |
| `conversation/message.rs` | 1819 | `struct ToolRequest`（L81）/ `struct ToolResponse`（L176）/ `struct Message`（L750） | s02 |
| `conversation/tool_result_serde.rs` | — | 工具结果的自定义序列化（与 s02 的 Marshal 对应） | s02 |
| `providers/base.rs` | 1861 | `trait Provider`（L866-938），`complete`（L889） | s03 |
| `providers/anthropic.rs` | 480 | `struct AnthropicProvider`（L54），`impl Provider`（L301） | s03 |
| `prompt_template.rs` | 242 | `render_string`（L71）/ `render_template`（L85）模板渲染 | s04 |
| `agents/prompt_manager.rs` | 495 | `struct PromptManager`（L22），`build`（L115）拼装系统提示词 | s04 |
| `agents/mcp_client.rs` | 1156 | `trait McpClientTrait`（L69-142），`connect`（L443） | s05 |
| `agents/mcp_client.rs` | 1156 | `list_tools`（L623）/ `call_tool`（L646）实现 | s05 |
| `agents/extension_manager.rs` | 2932 | `struct ExtensionManager`（L139），`add_extension`（L807） | s05 |
| `agents/extension_manager.rs` | 2932 | `get_prefixed_tools`（L1145）聚合工具，`dispatch_tool_call`（L1647） | s06 |
| `agents/tool_execution.rs` | 188 | `struct ToolCallContext`（L17），`struct ToolCallResult`（L43） | s07 |
| `permission/permission_confirmation.rs` | 24 | `enum Permission`（L6-12）/ `struct PermissionConfirmation`（L20-24） | s07 |
| `permission/permission_judge.rs` | 162 | `detect_read_only_tools`（L122）只读工具自动放行 | s07 |
| `session/session_manager.rs` | 2876 | `struct Session`（L56），`create_session`（L324）/ `add_message`（L348）/ `get_session`（L336），`CURRENT_SCHEMA_VERSION=13`（L22） | s08 |
| `context_mgmt/mod.rs` | 810 | `DEFAULT_COMPACTION_THRESHOLD=0.8`（L19），`compact_messages`（L65），`check_if_compaction_needed`（L184-227） | s09 |
| `recipe/mod.rs` | 877 | `struct Recipe`（L43），`struct Settings`（L99），`struct RecipeParameter`（L198-207） | s10 |
| `recipe/template_recipe.rs` | 302 | 配方模板渲染与参数替换 | s10 |

## 符号对照表

下表把我们 Go 里的类型/函数对回上游最接近的等价物。Go 是大幅简化版，语义对齐、签名不必逐字相同。

| 我们的类型/函数 | 上游等价物 | 文件:行 |
|---|---|---|
| `Content`（struct） | `enum MessageContent` | `conversation/message.rs:263` |
| `Message`（struct） | `struct Message` | `conversation/message.rs:750` |
| `Content`（tool_use 分支） | `struct ToolRequest` | `conversation/message.rs:81` |
| `Provider`（interface） | `trait Provider` | `providers/base.rs:866` |
| `Provider.Complete` | `Provider::complete` | `providers/base.rs:889` |
| `AnthropicProvider` | `struct AnthropicProvider` | `providers/anthropic.rs:54` |
| `renderTemplate` | `render_string` | `prompt_template.rs:71` |
| `MCPClient`（interface） | `trait McpClientTrait` | `agents/mcp_client.rs:69` |
| `MCPClient.CallTool` | `McpClientTrait::call_tool` | `agents/mcp_client.rs:646` |
| `Extension`（struct） | `struct Extension` | `agents/extension_manager.rs:71` |
| `Router.Dispatch` | `ExtensionManager::dispatch_tool_call` | `agents/extension_manager.rs:1647` |
| `categorizeTool` | `categorize_tool` | `agents/agent.rs:80` |
| `PermissionDecision` | `enum Permission` | `permission/permission_confirmation.rs:6` |
| `SessionManager.Create` | `SessionManager::create_session` | `session/session_manager.rs:324` |
| `DEFAULT_COMPACTION_THRESHOLD` | `DEFAULT_COMPACTION_THRESHOLD` | `context_mgmt/mod.rs:19` |

## 建议练手

1. **追一条工具调用穿过两层。** 在上游 `agents/agent.rs:916` 的 `dispatch_tool_call` 打个断点（或读代码），跟到 `agents/extension_manager.rs:1647` 的同名方法，再到 `agents/mcp_client.rs:646` 的 `call_tool`。画出"模型发请求 → 找到拥有该工具的扩展 → 进程间调用"的完整链路，对照我们 `s06` 的 `Router.Dispatch`。
2. **给 mini 补一个 HTTP 传输。** 我们的 `s05` 只实现了 stdio。读上游 `extension_manager.rs:845` 的 `StreamableHttp` 分支，给 `s05` 的 `Transport` 接缝加一个 `httpTransport`，验证同一份 `McpClient` 不改一行就能跑——这正是上游"两种传输、同一套协议"的精髓。
3. **对照真实的 schema 版本。** 上游 `CURRENT_SCHEMA_VERSION` 已经到 13（`session/session_manager.rs:22`），我们 `s08` 从一个低版本起步。读读 `session/legacy.rs` 与 `session/import_formats/`，体会真实项目里 schema 迁移的复杂度。
4. **比较工具分类策略。** 我们 `s06` 的 `categorizeTool` 直接照搬上游 `agents/agent.rs:80-88` 的 `match`。试着加上 `agents/agent.rs:684` 的 `categorize_tools`（批量版）的思路，看异步批量分类与逐个分类的差异。
5. **读一个真实的 MCP 服务器。** 在 `crates/goose-mcp/` 里挑一个扩展，对照 `s05` 的客户端，把"客户端发什么 / 服务器回什么"两侧拼成完整的一帧 `tools/call` 往返。

## 注意事项

- **行号钉死在 SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`。** goose 是活跃项目，主分支上这些文件天天在变；上表所有 `L<n>` 只对这一个 commit 成立。换 commit 请重新核对——`agents/agent.rs`、`extension_manager.rs`、`session_manager.rs` 都是数千行的大文件，行号漂移会很快。
- **Go 是教学性简化，不是逐行移植。** 上游用 Rust 的 trait、`async`/`await`、`Arc<Mutex<…>>`；我们用 Go 的 interface、channel、`os/exec`。"等价物"指语义对应，不指签名一致——比如上游 `call_tool` 还带 `ToolCallContext` 和 `CancellationToken`，我们刻意砍掉了。
- **本课程未覆盖的大块。** 上游远不止这 10 章。值得一看但我们没碰的有：`providers/catalog.rs` 加 15+ 个真实 backend（azure、bedrock、gemini、databricks…）；`security/` 的工具检查与恶意扩展检测；`scheduler.rs`（4 万行级）的定时任务；`agents/subagent_*` 的子代理执行；`acp/` 的 Agent Client Protocol；`config/` 的配置体系；`token_counter.rs` 的真实 token 计数（我们用 chars/4 估算）；`tracing/` 的可观测性。
- **行数列仅供核对。** "行数"是该文件在本 SHA 下的总行数，用来让你 checkout 后快速确认拿到的是同一份文件；它不是我们引用的范围。
- **路径相对 `crates/goose/src/`。** 表中所有路径都省略了这个前缀；`crates/goose-mcp/` 是另一个 crate，已显式写全。
