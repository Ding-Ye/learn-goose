---
title: "s05 · MCP 扩展客户端"
chapter: 05
slug: s05-mcp-extension-client
est_read_min: 11
---

# s05 · MCP 扩展客户端

> 教什么：**MCP 扩展客户端**——把"工具"从进程内函数变成"发给另一个进程的消息"的那一层。它单独成章，是因为这是 goose 最有辨识度的设计抉择：goose 没有任何内置工具，每一项能力都是一个讲 JSON-RPC 的 MCP 服务器。

---

## Problem / 问题

到 s04 为止，我们的工具一直是进程内的 Go 结构体——`echo`、`text_editor` 都活在同一个二进制里。这对教学很方便，但 goose 真实的架构恰恰相反：**它一个内置工具都没有**。读文件、跑 shell、改代码、查网页——每一样都是一个独立的子进程（一个"扩展"），通过标准的 Model Context Protocol 暴露自己的工具。这正是 goose 能接 70+ 第三方扩展而无需重新编译的原因。

那么宿主怎么和一个它编译期一无所知的进程对话？答案是一套小协议：启动进程，做一次 `initialize` 握手对齐版本，问它 `tools/list` 拿到工具目录，再用 `tools/call` 调用。每条消息都是 JSON-RPC 2.0 帧，靠数字 `id` 把请求和响应对应起来。本章构建这个客户端——并且要让它的测试**可重现**，这本身就是一个不显然的设计约束。

## Solution / 解决方案

把工具调用想成一次 RPC：客户端发一帧请求，服务器回一帧响应，`id` 负责配对。客户端唯一需要知道的"传输细节"被收进一个 `Transport` 接口——*字节怎么走*（子进程的 stdin/stdout，还是进程内的函数调用）与*客户端说什么*被彻底分离。

1. **`Transport` 接缝是整章的支点。** 生产用 `StdioTransport`（真正的 `os/exec` 子进程，NDJSON 分帧）；测试用 `inProcessTransport`（直接调用 fake 服务器的 `handle()`）。同一份 `McpClient` 代码两边都跑——测试因此没有子进程、没有 PATH 依赖、没有竞态。
2. **协议错误 ≠ 工具错误。** 未知工具/未知方法 → JSON-RPC `error`（我们返回 Go error）；工具跑了但失败（比如参数非法）→ 正常的 `CallToolResult` 但 `isError: true`。混淆这两者是 MCP 新手最常见的 bug。
3. **`id` 关联是承重不变量。** 每个请求拿一个单调递增的 `id`；客户端拒绝 `id` 不匹配的响应。在真子进程上响应可能交错，靠 `id` 配对是唯一可靠的办法。

## How It Works / 工作原理

```ascii-anim frames=2
┌───────────────────────────────────────────────────────────────┐
│  McpClient                                Transport (可插拔)     │
│  ─────────                                ─────────────────      │
│                                                                 │
│  Initialize ──┐  {"id":1,"method":"initialize"}                 │
│               ▼                              ┌──────────────┐   │
│            RoundTrip ───────────────────────►  fakeServer   │   │
│               ▲                              │  .handle()   │   │
│  ◄── {"id":1,"result":{serverInfo,...}} ─────┤  (进程内)     │   │
│                                              │      或       │   │
│  ListTools ──► RoundTrip ───── id:2 ────────►│  子进程       │   │
│  ◄── {tools:[echo, add]}                     │ stdin/stdout │   │
│                                              │  (NDJSON)    │   │
│  CallTool ───► RoundTrip ───── id:3 ────────►└──────────────┘   │
│  ◄── {content:[{text:"pong"}], isError:false}                   │
└───────────────────────────────────────────────────────────────┘
```

`McpClient` 的核心，节选自 [`agents/s05-mcp-extension-client/mcp.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s05-mcp-extension-client/mcp.go)：

```go
// Transport 是字节级管道。客户端只知道"把一帧请求换成一帧响应"，
// 字节怎么走是 Transport 的事——这就是测试得以可重现的接缝。
type Transport interface {
	RoundTrip(ctx context.Context, req rpcRequest) (rpcResponse, error)
	Close() error
}

// call 分配下一个 id、序列化 params、round-trip，再把协议级 rpcError 暴露为
// Go error。id 关联是承重不变量：真子进程上响应可能交错，配对 id 是唯一可靠手段。
func (c *McpClient) call(ctx context.Context, method string, params interface{}, out interface{}) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()

	var raw json.RawMessage
	if params != nil {
		b, _ := json.Marshal(params)
		raw = b
	}
	resp, err := c.transport.RoundTrip(ctx, rpcRequest{
		JSONRPC: jsonRPCVersion, ID: id, Method: method, Params: raw,
	})
	if err != nil {
		return fmt.Errorf("%s transport: %w", method, err)
	}
	if resp.ID != id { // 拒绝错配的响应
		return fmt.Errorf("%s: response id %d != request id %d", method, resp.ID, id)
	}
	if resp.Error != nil {
		return resp.Error // 协议错误，例如未知方法/工具
	}
	if out != nil {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

func (c *McpClient) CallTool(ctx context.Context, name string, args map[string]interface{}) (*CallToolResult, error) {
	if c.Info() == nil {
		return nil, fmt.Errorf("CallTool: call Initialize first") // 不得早于握手
	}
	var res CallToolResult
	if err := c.call(ctx, "tools/call", callToolParams{Name: name, Arguments: args}, &res); err != nil {
		return nil, err // 未知工具 → 这里返回
	}
	return &res, nil // 工具失败 → res.IsError == true
}
```

**4 个非显然之处**：

1. **`Transport` 是测试可重现的全部秘密。** 一个接口、两个实现：`inProcessTransport` 把 `RoundTrip` 变成一次确定的函数调用，所以测试永不挂起、永不竞态；`StdioTransport` 才是真子进程。上游用 `T: IntoTransport` 泛型达到同样的传输无关性。
2. **两种"错误"语义不同。** `CallTool` 返回 Go error = *协议*出了问题（没这个工具）；返回的 `*CallToolResult` 带 `IsError=true` = *工具*出了问题（参数非法但工具确实跑了）。模型需要看到后者来自我纠正，所以它不是异常而是数据。
3. **握手前不许发别的请求。** `ListTools`/`CallTool` 都先检查 `Info() == nil` 并快速失败，而不是发一个 MCP 规范禁止的乱序请求。
4. **`id` 单调且被校验。** 客户端自己持有计数器（加锁，因为可并发），并断言响应 `id` 等于请求 `id`——`badIDTransport` 测试专门钉住这个不变量。

## What Changed / 与 s04 的变化

s04 之前，工具是实现 `Tool` 接口的进程内结构体；s05 把工具的*来源*换成了一个外部进程，调用的"线协议"也随之变了：

```diff
-// s01–s04：工具是进程内结构体，直接方法调用。
-type Tool interface {
-	Schema() ToolSchema
-	Execute(ctx context.Context, input map[string]interface{}) (string, error)
-}
-result, err := tool.Execute(ctx, input) // 同进程，同步返回
+// s05：工具住在另一个进程里，调用变成一次 JSON-RPC round-trip。
+type Transport interface {
+	RoundTrip(ctx context.Context, req rpcRequest) (rpcResponse, error)
+	Close() error
+}
+type McpClient struct { transport Transport; nextID int; serverInfo *InitializeResult }
+res, err := client.CallTool(ctx, "echo", map[string]interface{}{"text": "pong"})
+// err != nil       → 协议错误（未知工具）
+// res.IsError == true → 工具级失败（工具跑了但拒绝）
```

语义上的变化比代码更大：工具不再是"我调用的函数"，而是"我发给别人的消息"。这带来三个连锁后果——工具目录要在运行时**发现**（`tools/list`）而非编译期写死；失败有了*两层*（协议 vs 工具）；调用方必须管理一个连接的*生命周期*（spawn → initialize → … → close）。s06 会在这个客户端之上建路由器，把模型的工具请求分发到本地处理器或这个 MCP 客户端。

## Try It / 动手试一试

```bash
cd agents/s05-mcp-extension-client

# 默认：和内置的进程内 fake MCP 服务器对话（无子进程）。
go run .

# 子进程：把本二进制以 -serve 重新执行成 MCP 服务器，通过 stdio 对话。
go run . -exec

# 测试（可重现、进程内；无网络、无子进程）：
go test -v ./...
```

期望输出形态（确定性的——不涉及 LLM，逐字可复现）：

```
[s05] initialized server=fake-mcp v0.1.0 protocol=2025-03-26
[s05] instructions: A demo MCP server exposing echo and add.
[s05] 2 tools:
       - echo: Echo back the provided text.
       - add: Add two integers a and b.
[s05] echo -> "pong" (isError=false)
[s05] add(2,3) -> 5
[s05] call nope -> error (expected): jsonrpc error -32602: unknown tool: nope
```

`-exec`（子进程）与默认（进程内）打印**完全一致**的内容——同一份客户端代码，不同的管道。关键看：两个工具被发现、`echo` 回显参数、`add(2,3)=5`、未知工具 `nope` 落到 `-32602` 协议错误（而非 `isError` 结果）。

## Upstream Source Reading / 上游源码阅读

在 goose 里，客户端契约是 `crates/goose/src/agents/mcp_client.rs` 的 `McpClientTrait`（L68-92），具体实现 `McpClient` 在 L433-501 通过 `connect()` 把一个传输变成客户端。上游用 `rmcp` crate（一个完整的 MCP 实现）+ tokio 在后台任务里按 `id` 多路复用请求/响应；我们手写出需要的那几帧，并用同步的 `Transport.RoundTrip` 一来一回。（完整注解版含阅读地图：[`upstream-readings/s05-mcp-extension-client.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s05-mcp-extension-client.rs)。）

```upstream:crates/goose/src/agents/mcp_client.rs#L68-L92
#[async_trait::async_trait]
pub trait McpClientTrait: Send + Sync {
    async fn list_tools(
        &self,
        session_id: &str,
        next_cursor: Option<String>,      // MCP 对工具目录分页；我们只取一页
        cancel_token: CancellationToken,  // 协作式取消；我们用 context.Context
    ) -> Result<ListToolsResult, Error>;

    async fn call_tool(
        &self,
        ctx: &ToolCallContext,
        name: &str,
        arguments: Option<JsonObject>,    // == 我们的 map[string]interface{}
        cancel_token: CancellationToken,
    ) -> Result<CallToolResult, Error>;   // 结果带 is_error 标志：工具失败 ≠ 协议错误

    fn get_info(&self) -> Option<&InitializeResult>;  // 缓存的握手结果 == 我们的 Info()

    // 扩展指令，会被 agent 拼进系统提示词；我们用 InitializeResult.Instructions。
    fn get_instructions(&self) -> Option<String> {
        self.get_info().and_then(|info| info.instructions.clone())
    }
    // (list_resources / read_resource / list_prompts / get_prompt / subscribe
    //  默认返回 TransportClosed——不属于 s05 仅工具的最小子集。)
}
```

**对照阅读要点**：

- **传输无关性**：上游 `connect()` 签名是 `T: IntoTransport`，所以同一个 `McpClient` 既能跑子进程也能跑 streamable HTTP；我们的 `Transport` 接口是同一思想的最小版，也正是它让测试能换进进程内 fake。差别只是上游用泛型 + 后台 I/O 任务，我们用接口 + 同步 round-trip。
- **`is_error` vs `Error`**：上游 `call_tool` 返回 `Result<CallToolResult, Error>`——`Err` 是协议层（传输关闭、未知方法），而 `CallToolResult` 里又有 `is_error`（工具层失败）。我们逐字照搬了这个两层语义：Go error vs `CallToolResult.IsError`。
- **我们没做的字段**：上游 trait 还有 `list_resources`/`read_resource`/`list_prompts`/`get_prompt`/`subscribe`/`update_working_dir`，全部默认 `TransportClosed`。MCP 不止工具（还有资源、提示词、通知），但 s05 只教"工具"这条主线。
- **session 上下文注入**：上游每个请求会把 `session_id`/`working_dir` 注入到 `_meta`（`send_request_with_context`，L515+）；我们的 `call` 做纯粹的 id 关联 round-trip，不带这层上下文——教学上它是噪音。
- **我们刻意保留的"正确但不完美"**：`ListTools` 只取第一页。上游用 `next_cursor` 分页是对的（一个扩展可能暴露上百个工具），但分页循环会淹没本章主旨；我们留单页，并在此明确标注。

**想读更多**：从 `McpClientTrait`（mcp_client.rs L68）入手，看 `connect()`（L443）怎么把传输变成客户端，再读 `list_tools`/`call_tool`（L623、L646）看真实的请求帧；然后跳到 `extension_manager.rs` 的 `add_extension`（L807）看 goose 怎么 spawn 子进程并协商 MCP。这条线就是 s05 → s06 的真实代码地图。

---

**下一节预告**：s06 在本节的 MCP 客户端之上建**工具分发路由**——模型发出工具请求，路由器对每个分类并分发（本地工具走进程内、扩展工具走本章客户端），再按 `id` 把响应对应回去。
