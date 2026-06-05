---
title: "附录 A · 扩展即 MCP 服务器"
slug: appendix-a-extensions-as-mcp-servers
kind: appendix
est_read_min: 12
---

# 附录 A · 扩展即 MCP 服务器

> 主题：goose 最有辨识度的设计抉择——**它没有任何内置工具**。读文件、跑 shell、改代码、查网页，每一项能力都是一个独立的 MCP 服务器子进程。本附录把这个抉择讲透：它的生命周期、它的两种传输方式、它为什么能撑起 70+ 第三方扩展，以及我们的 mini 在 `s05` 里如何把它压缩成一页 Go 代码。

---

## 这份附录讲什么

正文章节是按"机制"切分的——一章一个回合循环、一章一个 Provider 抽象、一章一个 MCP 客户端。这种切法适合循序渐进地写代码，但有一个代价：它会把 goose 的**架构灵魂**打散到好几章里。这份附录把它重新拼回来。

goose 的灵魂是一句话：**Agent 本身一个工具都不带**。这听起来像缺陷，其实是它最大的杠杆。一个传统 Agent 框架会把"读文件""执行命令""搜索网页"硬编码成进程内函数；要加新能力，你得改框架源码、重新编译、重新发版。goose 反过来：每一项能力都是一个外部进程，通过标准的 Model Context Protocol（MCP）暴露自己的工具目录。宿主在编译期对这些工具一无所知——它在**运行期**才去问"你有哪些工具"。

这一个抉择把整个系统的耦合方式翻了个面。本附录回答四个问题：(1) 这个心智模型到底长什么样；(2) 它在上游 `crates/goose/src/agents/` 的哪些代码里落地；(3) 我们的 `s05-mcp-extension-client` 如何用最小代价复刻它；(4) 想深入还能读什么。读完正文 `s05` 再读这里效果最好——`s05` 教你"怎么写一个 MCP 客户端"，这份附录告诉你"为什么整个 goose 都建在它之上"。

## 心智模型

把"工具调用"想成一次**跨进程 RPC**，而不是一次函数调用。宿主（goose）和能力提供方（扩展）是两个独立进程，它们之间只有一条窄窄的消息通道，讲的是 JSON-RPC 2.0。一个扩展的完整一生只有五步：

```ascii-anim frames=2 interval=900
[FRAME 1]
  goose host                         扩展进程 (MCP server)
  ┌────────────┐                     ┌─────────────────────┐
  │  Agent     │   1. spawn ───────► │  (子进程启动)        │
  │  loop      │   2. initialize ──► │  对齐协议版本        │
  │            │ ◄── 握手结果 ────── │  宣告 capabilities   │
  │            │   3. tools/list ──► │                     │
  │            │ ◄── 工具目录 ────── │  [read, write, ...] │
  └────────────┘                     └─────────────────────┘
       讲 JSON-RPC，靠数字 id 配对请求与响应

[FRAME 2]
  goose host                         扩展进程 (MCP server)
  ┌────────────┐                     ┌─────────────────────┐
  │  Agent     │   4. tools/call ──► │  真正干活           │
  │  loop      │      {name, args}   │  (读文件/跑命令...)  │
  │            │ ◄── CallToolResult  │                     │
  │            │   5. shutdown ────► │  (子进程退出)        │
  └────────────┘                     └─────────────────────┘
   欢迎来到 goose 的核心:没有内置工具,只有会说话的进程
```

**两种传输方式，同一套协议。** 字节怎么在两个进程间流动，是一个可替换的细节：

- **stdio**：宿主用 `os/exec` 启动一个本地子进程，请求写进它的 stdin，响应从它的 stdout 读回来，逐行 NDJSON 分帧。本地扩展（文件系统、shell、开发者工具）几乎都走这条。
- **HTTP（Streamable HTTP）**：扩展是一个远端 HTTP 服务，宿主用流式 HTTP 连过去。远端 SaaS 扩展、需要 OAuth 的扩展走这条。

关键在于：换传输不换协议。`initialize` / `tools/list` / `tools/call` 这三帧无论走 stdio 还是 HTTP 都完全一样。所以宿主可以把"传输"抽象成一个接缝，上层逻辑对它视而不见。

**为什么这能撑起 70+ 扩展？** 因为加一个能力的成本被压到了最低：你写一个讲 MCP 的进程，goose 不需要知道你用什么语言写、跑在哪、内部怎么实现——它只在运行期问你 `tools/list`，把你报上来的工具拼进给模型的工具清单里。框架与能力彻底解耦，扩展生态因此能独立于 goose 主仓库野蛮生长。这就是"扩展即 MCP 服务器"这句话的全部分量。

**一个新手最容易踩的坑：协议错误 ≠ 工具错误。** "未知工具""未知方法"是 JSON-RPC 层的 `error`；而"工具跑了但失败了"（比如参数非法）是一个**正常返回**的 `CallToolResult`，只是带了 `isError: true`。把这两者混为一谈，是接 MCP 时最常见的 bug。

## 在上游里的位置

这套心智模型在上游主要落在两个文件：`mcp_client.rs`（单个扩展的客户端）和 `extension_manager.rs`（管理所有扩展、聚合工具、分发调用）。行号锚定在 SHA `6251e563479d525398dd59ce5b729d7f8e14c5c9`。

- **`agents/mcp_client.rs` L69-142** — `trait McpClientTrait`：每个 MCP 客户端的统一接口，核心三方法是 `list_tools`、`call_tool`、`get_info`，其余（资源、提示词、订阅）都带默认实现。这就是"宿主对扩展只能做这几件事"的契约。
- **`agents/mcp_client.rs` L411-424** — `get_info()` 构造 `initialize` 请求：用 `ProtocolVersion::V_2025_03_26`（L423）声明协议版本、用 `ClientCapabilities::builder()` 宣告宿主能力（roots / sampling / elicitation）。这是握手帧的来源。
- **`agents/mcp_client.rs` L443-501** — `McpClient::connect` / `connect_with_container`：泛型在 `IntoTransport` 上（L452），意味着同一份客户端代码既能跑 stdio 也能跑 HTTP；L491 `client.serve(transport)` 真正建立连接并完成 `initialize` 握手。
- **`agents/mcp_client.rs` L623-672** — `list_tools` 与 `call_tool` 的实现：各自构造一帧 `ClientRequest`，发出去，再对 `ServerResult` 做模式匹配；类型不符就返回 `UnexpectedResponse`。这正是"请求一帧、响应一帧、按类型对齐"的写法。
- **`agents/extension_manager.rs` L139-147** — `struct ExtensionManager`：用 `extensions: Mutex<HashMap<String, Extension>>` 持有所有活跃扩展，并维护 `tools_cache` + `tools_cache_version`（L143-144）做工具目录缓存。
- **`agents/extension_manager.rs` L328-360** — `child_process_client`：stdio 传输的真正落地，L353 `TokioChildProcess::builder(command).spawn()` 就是"spawn"那一步，连子进程的 stderr 都接了管道。
- **`agents/extension_manager.rs` L807-845** — `add_extension`：注册一个扩展的入口。L839 起的 `match &config` 按 `ExtensionConfig` 的种类分流——`StreamableHttp`（L845）走 HTTP 客户端，其余走子进程客户端。这就是"两种传输、同一套协议"在代码里的分叉点。
- **`agents/extension_manager.rs` L1145-1161** — `get_prefixed_tools`：把所有扩展报上来的工具聚合成一个列表（带扩展名前缀去重），喂给模型。L1280 / L1323 处对每个客户端调 `list_tools` 并处理分页游标。
- **`agents/extension_manager.rs` L1647-1701** — `dispatch_tool_call`：模型发来工具请求后，先 `resolve_tool` 找到拥有该工具的扩展（L1654），再调那个扩展客户端的 `call_tool`（L1695-1696）。这是"路由到正确进程"的核心。

## 我们的 mini 怎么体现

正文的 [`s05-mcp-extension-client`](./s05-mcp-extension-client.md) 把上面这一切压缩成一页能跑的 Go 代码，并刻意只保留承重的部分：

- **`Transport` 接缝**对应上游 `McpClient` 对 `IntoTransport` 的泛型（`mcp_client.rs` L452）。我们用一个 `Transport` 接口把"字节怎么走"隔离出来：生产用 `StdioTransport`（真 `os/exec` 子进程 + NDJSON 分帧），测试用 `inProcessTransport`（直接调 fake 服务器的 `handle()`）。同一份 `McpClient` 两边都跑——测试因此不需要子进程、不依赖 PATH、没有竞态。
- **`MCPClient` 接口**（`ListTools` / `CallTool`）对应上游 `McpClientTrait` 的核心三方法（`mcp_client.rs` L70-85）。我们砍掉了资源、提示词、订阅这些带默认实现的旁支，只留工具相关的两个方法 + 一次 `initialize` 握手。
- **JSON-RPC 信封 + `id` 关联**对应上游用 `RequestId` 配对请求响应的机制（`mcp_client.rs` L623-672 的请求/响应模式匹配）。我们手写最小的 JSON-RPC 2.0 帧，给每个请求一个单调递增的 `id`，并拒绝 `id` 不匹配的响应。
- **协议错误 vs 工具错误**这条不变量在 `s05` 的测试里被显式钉死：未知工具返回 JSON-RPC `error`，而工具内部失败返回 `isError: true` 的 `CallToolResult`——和上游的语义一致。
- **`Extension` 结构**对应上游 `extension_manager.rs` 里的 `struct Extension`（L71-82，持有 `config` + `client`）。在 mini 里它就是一个 `{ Name, Client }`，把"一个扩展 = 一个名字 + 一个会说 MCP 的客户端"这件事讲清楚。

到了 `s_full` 集成章，这个 MCP 客户端会和 Provider（s03）、路由（s06）、审批（s07）真正接起来：启动扩展 → `tools/list` 发现工具 → 模型发来 tool_use → 路由到对应扩展 → `tools/call` 执行。`s05` 是这条链路的地基。

## 延伸阅读

- 上游 `crates/goose-mcp/`：goose 自带的几个一等公民 MCP 扩展（开发者工具、计算机控制等）的真实实现，是"如何写一个 MCP 服务器"的最佳范本。
- 上游 `agents/extension_manager.rs` L1503-1647：资源（resources）与 MCP App 的处理，展示 MCP 不止于工具——还能暴露资源和 UI。
- 上游 `agents/mcp_client.rs` L411-424 中的 `ProtocolVersion::V_2025_03_26`：对照 MCP 官方规范看协议版本协商的细节。
- 正文 [`s05-mcp-extension-client`](./s05-mcp-extension-client.md) 与 [`s06-tool-dispatch-router`](./s06-tool-dispatch-router.md)：前者建客户端，后者把客户端接进 Agent 的工具分发。
- 附录 B [上游源码地图](./appendix-b-upstream-map.md)：本附录引用的所有文件在全仓库里的位置与章节映射。
