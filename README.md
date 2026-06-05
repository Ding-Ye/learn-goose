# learn-goose

> 用 Go 从零重写 [block/goose](https://github.com/block/goose) 的 Rust agent 引擎，每一章只加一个机制，并对照上游 Rust 源码。

[English](./README.en.md) · 中文

## 这是什么

[goose](https://github.com/block/goose) 是 block 用 Rust 写的开源 AI agent 框架（桌面端 / CLI / API），接入 15+ 个 LLM provider，并通过 Model Context Protocol（MCP）挂载 70+ 个扩展。它的核心引擎（`crates/goose/src/`）有近 19 万行 Rust 代码——直接读会被淹没。

`learn-goose` 不教你「怎么用」 goose，而是教你「它的引擎怎么从零长出来」。我们用 Go 把这个引擎**一块一块**渐进式重写：每一章是一个独立、自包含的 Go module，只新增一个机制，配套一份中英双语六段式讲解文档，以及一段对应的**上游 Rust 源码导读**。读完你会发现，goose 引擎不再是一团黑魔法。

- **教学目标**：上游 `crates/goose/src/`（agent 引擎），固定在 SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`。
- **教学骨架**：Go（每章 ≤1000 行，无跨章 import，按需重声明少量共享类型）。
- **生产实现**：上游 Rust。每章末尾把两边对照起来。
- **线缆形状**：Anthropic `/v1/messages`。

## 课程

| # | 章节 | 机制 | 文档 |
|---|------|------|------|
| s01 | [最小 Agent 回合循环](docs/zh/s01-minimum-agent-loop.md) | Agent 回合循环骨架（send → reply → 有工具就执行再循环，否则停） | ✅ |
| s02 | [消息与内容类型](docs/zh/s02-message-content-types.md) | MessageContent 标签联合 + Anthropic 线缆形状序列化 | ✅ |
| s03 | [Provider 抽象与流式](docs/zh/s03-provider-abstraction.md) | `Provider` 接口 + 流式 chunk + 真实 Anthropic SSE | ✅ |
| s04 | [系统提示词模板渲染](docs/zh/s04-system-prompt-templating.md) | `text/template` 渲染系统提示词 + 用户覆盖 | ✅ |
| s05 | [MCP 扩展客户端](docs/zh/s05-mcp-extension-client.md) | stdio JSON-RPC 的 MCP 客户端（goose 没有原生工具） | ✅ |
| s06 | [工具分发路由](docs/zh/s06-tool-dispatch-router.md) | 工具分类 + 路由 + 按 id 关联响应 | ✅ |
| s07 | [工具审批与权限](docs/zh/s07-tool-approval-permissions.md) | 审批门 + 权限缓存（once / always）+ 只读自动放行 | ✅ |
| s08 | [会话持久化](docs/zh/s08-session-persistence.md) | 带 schema 版本的会话存储（对话 / 元数据 / token） | ✅ |
| s09 | [上下文压缩](docs/zh/s09-context-compaction.md) | 超过阈值时摘要旧消息、保留近期 | ✅ |
| s10 | [Recipe 配方系统](docs/zh/s10-recipe-system.md) | YAML 参数化 agent 配置 + 模板替换 | ✅ |
| s_full | 集成完整 Agent | 把以上机制接成一个可运行的 CLI agent | ✅ |
| A | [附录 A · 扩展即 MCP 服务器](docs/zh/appendix-a-extensions-as-mcp-servers.md) | goose 的标志性设计：没有原生工具，一切皆 MCP 服务器 | ✅ |
| B | [附录 B · 上游源码导读地图](docs/zh/appendix-b-upstream-map.md) | 每章 ↔ 上游文件/行号对照，外加未覆盖模块巡览 | ✅ |

> ✅ = 文档与代码已就绪；⏳ = 规划中。每章的渐进式实现见 `agents/sNN-<slug>/`。

## 快速开始

每一章都是一个独立的 Go module，可以直接 `go run`：

```bash
cd agents/s01-minimum-agent-loop
go run . "list files in this repo"
```

s01 默认用一个内置的假 provider，离线即可跑通回合循环。要接真实 LLM，设置 `ANTHROPIC_API_KEY` 并用 `-provider` 选择后端：

```bash
export ANTHROPIC_API_KEY=sk-ant-...
go run . -provider anthropic "list files in this repo"
```

## Web 阅读器

仓库自带一个 Next.js 文档阅读器（中英双语 + 上游源码对照视图），位于 `web/`：

```bash
cd web
npm install
npm run dev
# 打开 http://localhost:3000
```

## 致谢

- 上游项目 [block/goose](https://github.com/block/goose)，Apache-2.0 许可证。本仓库是其引擎的教学性 Go 重写，所有上游源码引用版权归 Block, Inc. 所有。
- 教学方式受 [shareAI-lab/learn-claude-code](https://github.com/shareAI-lab/learn-claude-code) 启发。

## 许可证

[MIT](./LICENSE) © 2026 Ding-Ye

## 多模型支持

所有调用 LLM 的章节（s01、s03）都通过 Provider 抽象支持多家后端：Anthropic 原生 + 任意 OpenAI 兼容端点（DeepSeek / Qwen / Moonshot / Groq / OpenRouter / 本地 vLLM）。详见 [多模型接入指南](docs/zh/multi-model.md)。
