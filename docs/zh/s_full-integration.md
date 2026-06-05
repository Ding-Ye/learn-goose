---
title: "s_full · 集成完整 Agent"
chapter: full
slug: s_full-integration
est_read_min: 12
---

# s_full · 集成完整 Agent

> 教什么：**把 s01–s10 十个独立机制接成一个可运行的 CLI agent**。前面每一章都把一个机制隔离出来单独打磨；这一章不引入新机制，而是回答那个真正的问题——它们*接在一起*时数据怎么流。读一条 CLI 请求从配方加载到工具审批再到回复落盘的完整轨迹，就能看清每个接缝长在哪里。

---

## 架构总览 / Architecture Overview

集成版是一个自包含模块，把十章的机制按依赖关系串成一台流水线：**配方**（s10）声明 agent 的人格与参数，**渲染**出系统提示词（s04），喂给 **Provider 流式**（s03）驱动的 **agent 循环**（s01），循环在 **消息/内容类型**（s02）上读写；工具不是内建的，而是 **MCP 扩展**（s05）启动子进程后 `tools/list` 暴露出来，经 **分发路由**（s06）按名定位、**审批门**（s07）放行后执行；每一回合都写入 **会话持久化**（s08），当上下文逼近窗口上限时触发 **上下文压缩**（s09）。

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

一句话总结：**配方驱动配置、循环驱动控制流、MCP 驱动能力、审批驱动安全、持久化与压缩驱动状态生命周期**——十个机制各管一段，接缝处只交换三种稳定数据（`Message`/`Content`、`ToolSchema`、`StreamChunk`）。

## 执行轨迹 / Execution Trace

跟踪一条 CLI 请求：用户跑 `go run . -recipe greet.yaml`，配方里带一个会触发 shell 工具的提示词。每一步标注真实函数（均可在对应 `agents/sNN-<slug>/<file>.go` 中找到）。

1. **加载配方。** `LoadRecipe`（`agents/s10-recipe-system/recipe.go`）解析 YAML/JSON 字节，补默认 `version`，随后调 `Recipe.Validate` 校验 title/description/参数。
2. **解析并渲染参数。** `Recipe.Render`（`agents/s10-recipe-system/recipe.go`）通过 `resolveParams` 合并默认值与命令行传入值，把 `{{ key }}` 占位符替换进 prompt 与 instructions。
3. **构建系统提示词。** s04 的 `PromptManager.Builder()` 起一次构建，`SystemPromptBuilder.Build`（`agents/s04-system-prompt-templating/prompt.go`）渲染 `system.md.tmpl`，注入扩展列表、日期、模式，按 name 排序以命中 provider 的 prompt 缓存。
4. **启动 MCP 扩展。** 对每个扩展，`McpClient.Initialize`（`agents/s05-mcp-extension-client/mcp.go`）做 JSON-RPC 握手；失败则该扩展不挂载。
5. **发现工具。** `McpClient.ListTools`（`agents/s05-mcp-extension-client/mcp.go`）拉回 `tools/list` 的 schema 目录——这正是要广告给模型、也要注册进路由的那批工具。
6. **建路由。** `NewRouter`（`agents/s06-tool-dispatch-router/router.go`）把本地工具按裸名、扩展工具按 `<ext>__<tool>` 注册进 handler 表，每项用 `categorizeTool` 记下类别。
7. **创建/加载会话。** `SessionManager.Create`（`agents/s08-session-persistence/session.go`）落一个新 JSON 文件并把 header 写进内存索引；续聊则走 `SessionManager.Get`。
8. **组装 Agent。** `RenderedRecipe.BuildAgent`（`agents/s10-recipe-system/recipe.go`）把 Settings 里的 `max_turns` 接进 `Agent.MaxTurns`，instructions 当系统提示词，rendered prompt 经 `RenderedRecipe.OpeningMessage` 成为第一条 user 消息。
9. **进入回合循环。** `Agent.Run`（`agents/s01-minimum-agent-loop/loop.go`）以那条 user 消息为种子，进入 `for turn` 循环。
10. **流式取回复。** 循环调 provider；`AnthropicProvider.StreamChat`（`agents/s03-provider-abstraction/provider.go`）POST `/v1/messages?stream=true`，`parseSSE` 把 SSE 帧拆成 `StreamChunk`，`collectStream` 把文本增量合并成一条 assistant 消息。
11. **按 stop_reason 分支。** `Agent.Run` 先把 assistant 回合追加进历史；`stop_reason == "tool_use"` 时进入工具执行，否则返回文本结束。
12. **路由工具请求。** `Router.Dispatch`（`agents/s06-tool-dispatch-router/router.go`）对每个 `tool_use` 块按名定位 handler，逐个产出 id 对齐的 `tool_result`。
13. **审批门把关。** `ApprovalGate.approveAndDispatch`（`agents/s07-tool-approval-permissions/approval.go`）先 `decide`：读类工具自动放行，缓存过的 `always_*` 直接复用，否则 `ConfirmationRouter.Await` 阻塞等人类裁决；放行才真正执行，否则回 `DeclinedResponse`。
14. **结果回灌 + 落盘。** `tool_result` 块作为一条 user 消息追加回历史并 `SessionManager.AddMessage` 持久化（同时累加 token、刷新 `UpdatedAt`），循环回到第 10 步给模型下一回合。
15. **必要时压缩。** 下一回合前，`checkIfCompactionNeeded`（`agents/s09-context-compaction/context.go`）按 `tokens/contextLimit > 0.8` 判断；越线则 `compactMessages` 让 provider 总结旧历史，把原消息翻成 agent-不可见、追加 summary，循环带着瘦身后的上下文继续。
16. **收尾。** 模型回 `end_turn`，`Agent.Run` 经 `extractText` 取出最终文本返回 CLI，最后一条 assistant 消息已在第 14 步落盘——重启后 `SessionManager.Get` 能原样取回。

## 跨章交互图 / Cross-chapter Interaction

下面这张时序图区分**稳定契约**（编译期固定的接口形状）与**动态分发**（运行期才决定走哪条路）。

```
CLI        Agent(s01)   Provider(s03)   Router(s06)   ApprovalGate(s7)  MCP(s05)   Session(s8)
 │  Run()      │             │              │               │              │           │
 │────────────►│            │              │               │              │           │
 │             │ StreamChat  │              │               │              │           │
 │             │────────────►│  «契约: Provider»            │              │           │
 │             │◄────────────│ StreamChunk (s02 Content)    │              │           │
 │             │ stop=tool_use                              │              │           │
 │             │  Dispatch   │              │               │              │           │
 │             │────────────────────────────►│ «动态: 按名路由»            │           │
 │             │             │              │ approveAndDispatch          │           │
 │             │             │              │──────────────►│ «动态: 审批» │           │
 │             │             │              │               │ CallTool     │           │
 │             │             │              │               │─────────────►│ «契约: Tool»
 │             │             │              │               │◄─────────────│ Content   │
 │             │◄────────────────────────────│ []tool_result (id 对齐)    │           │
 │             │ AddMessage  │              │               │              │           │
 │             │──────────────────────────────────────────────────────────────────────►│
 │             │ (loop: checkIfCompactionNeeded → compactMessages s09)     │           │
 │◄────────────│ end_turn → text                            │              │           │
```

- **稳定契约（编译期）**：`Provider`（`StreamChat`/`Complete`）、`Tool`（`Schema`/`Call`）、`Content`/`Message` 的标签联合形状。这三者是各章之间的"墙"——s01 不知道背后是 Anthropic 还是 mock，s06 不知道 handler 是本地工具还是 MCP 子进程，全靠这些固定签名隔离。
- **动态分发（运行期）**：工具路由（`categorizeTool` + handler 表按字符串名查找）、审批裁决（read-only / 缓存 / 人类三态）、MCP 调用（id 关联的 JSON-RPC 往返）。这些在编译期都"不知道答案"，全部延迟到运行期由数据决定——这正是 agent 之所以灵活的来源。

## 故意省略 / Deliberate Omissions

集成版只拼接十章已建好的机制，仍然刻意略去了 goose 真实代码里大量"周边系统"。

| 省略项 | upstream 位置 | 为什么略 |
|--------|---------------|----------|
| 15+ Provider 后端（OpenAI/Bedrock/Gemini…） | `providers/catalog.rs` + 各 `providers/*.rs` | s03 只落 Anthropic + mock 已讲清抽象；其余只是同一 trait 的重复实现，无新教学点。 |
| 真正的 SQLite 会话存储 | `session/session_manager.rs`（sqlx 连接池） | s08 用 JSON 文件 + 内存索引，让全章零外部依赖、测试可跑；SQLite 仅作为"另一种后端"讨论。 |
| 调度器（cron 式后台运行） | `scheduler.rs` | 它产出的是 `SessionScheduled` 类型的会话，属于编排层，与"单次请求怎么流"正交。 |
| 子 agent（agent 派生 agent） | `agents/subagent_*.rs` | 递归地再起一个 agent 循环，是 s01 的应用而非新机制；会让轨迹失焦。 |
| 安全检查器（提示注入/危险命令） | `security/` | 一整套独立的拦截管线；s07 的审批门已示范"放行前先判断"的接缝。 |
| ACP（Agent Client Protocol） | `acp/` | 面向外部编辑器的传输协议，是 CLI 之外的另一个前端，不影响核心数据流。 |
| 桌面 UI / Tauri 前端 | `ui/`、`crates/goose-server` | 本课程聚焦 agent *引擎*；UI 只是它的一个调用方。 |
| 精确 token 计数（tiktoken + LRU） | `token_counter.rs` | s09 用 chars/4 启发式：绝对值不准但随长度单调，足够驱动阈值决策。 |
| 跨会话持久权限存储 | `permission/` 持久层 | s07 的 `PermissionStore` 是内存版，教学上只需展示 `always_*` 的缓存语义。 |

## 延伸阅读 / Read Further

- **附录 A — 扩展即 MCP 服务器**：深入 goose 的定义性选择——没有任何内建工具，每个能力都是一个 MCP 服务器。讲清生命周期、stdio vs HTTP 传输、以及它如何撑起 70+ 第三方扩展。
- **附录 B — 上游源码地图**：把每一章映射回 `crates/goose/src/` 的文件与行号，并导览本课程未覆盖的模块（`scheduler.rs`、`security/`、`acp/`、`subagent_*` 等）。
- **逐章回看接缝**：s01（循环骨架）→ s03（流式契约）→ s06（路由）→ s07（审批）是控制流主干，按此顺序重读最易看清"墙"。
- **上游原文**：`crates/goose/src/agents/agent.rs` 的 `reply` / `reply_internal`（L1406-1940）是这条集成轨迹的 Rust 原型，对照阅读能看到本课程做了哪些教学化裁剪。
