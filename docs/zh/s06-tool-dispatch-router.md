---
title: "s06 · 工具分发路由"
chapter: 06
slug: s06-tool-dispatch-router
est_read_min: 12
---

# s06 · 工具分发路由

> 教什么：本节推进**工具分发路由**机制——模型一次发来一批工具请求，Agent
> 要给每个请求归类、路由到正确的处理器，并按 id 把结果一一对应地回灌。它单独
> 成章，是因为"请求 → 结果"的 id 关联是整个 Agent 回合能继续的命脉。

---

## Problem / 问题

s05 让我们能对**单个** MCP 扩展握手、列工具、调工具。但真实的一回合里，模型在
一条 assistant 消息里可能同时发出**好几个** `tool_use` 请求，而且这些请求里既
有本地工具（Go 函数），也有来自不同扩展的工具（`developer__shell`、
`calc__add`……）。

谁来决定每个名字该交给谁？归类（这是 shell 还是 read？s07 的权限层要用）放在
哪？最关键的是：模型靠 `tool_use_id` 把每个 `tool_result` 对回它发出的
`tool_use`——**少一个、错一个 id，对话就断了**。如果某个工具名根本不存在，是
直接崩溃、还是悄悄丢掉、还是回一个错误结果？这一节就来回答"批量请求进、按 id
对应的结果出"这件事。

## Solution / 解决方案

核心心智模型：**一张 name→handler 表 + 一个保证 1:1 的分发循环**。

1. **归类只看本地名。** `categorizeTool` 直接照搬上游：取最后一个 `__` 之后的
   部分（`developer__shell` → `shell`），映射到 `shell`/`read`/`write`/`other`。
   路由器本身不靠 category 分支，但把它算在这里，正是 s07 权限层要接的缝。
2. **本地工具与 MCP 扩展统一成同一种 handler。** 构建时，本地工具按裸名注册，
   扩展先 `ListTools`、再把每个工具按 `<ext>__<tool>` 注册——分发循环不关心
   背后是 Go 函数还是子进程。
3. **永远不丢请求。** `Dispatch` 对每个请求都产出一个 `tool_result`：成功就
   带结果，失败或未知工具就带 `IsError=true`。错误变成结果、而不是向上抛，
   因为这一回合必须有东西能回给模型。

## How It Works / 工作原理

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────┐
│  assistant message                                         │
│   ├─ tool_use  id=t1  name=echo          ─┐                │
│   ├─ tool_use  id=t2  name=calc__add      │                │
│   └─ tool_use  id=t3  name=ghost__vanish  │                │
│                                           ▼                │
│                                  ┌─────────────────┐       │
│                                  │     Router      │       │
│                                  │  name→handler   │       │
│                                  └───┬────┬────┬───┘       │
│            local echo  ◀────────────┘    │    └────▶ ???   │
│            calc.CallTool("add") ◀────────┘     (unknown)   │
│                                           ▼                │
│   tool_result id=t1  "hi"                                  │
│   tool_result id=t2  "5"                                   │
│   tool_result id=t3  isError  "unknown tool…"              │
└──────────────────────────────────────────────────────────┘
```

核心约 40 行（节选自
[`agents/s06-tool-dispatch-router/router.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s06-tool-dispatch-router/router.go)）：

```go
// categorizeTool 直接照搬 agent.rs L80-88：只看最后一个 "__" 之后的本地名。
func categorizeTool(toolName string) ToolCategory {
	local := toolName
	if i := strings.LastIndex(toolName, "__"); i >= 0 {
		local = toolName[i+len("__"):]
	}
	switch local {
	case "shell", "bash", "exec", "run":
		return CategoryShell
	case "read", "view", "cat", "read_file":
		return CategoryRead
	case "write", "edit", "patch", "write_file", "edit_file":
		return CategoryWrite
	default:
		return CategoryOther
	}
}

// Dispatch 对每个请求产出一个按 id 对应的 tool_result，顺序不变、绝不丢请求。
func (r *Router) Dispatch(ctx context.Context, reqs []Content) []Content {
	results := make([]Content, 0, len(reqs))
	for _, req := range reqs {
		results = append(results, r.dispatchOne(ctx, req))
	}
	return results
}

func (r *Router) dispatchOne(ctx context.Context, req Content) Content {
	h, ok := r.handlers[req.Name]
	if !ok {
		return errorResult(req.ID, fmt.Sprintf("unknown tool: %q", req.Name))
	}
	out, err := h.call(ctx, req.Input)
	if err != nil {
		return errorResult(req.ID, err.Error())
	}
	return Content{
		Type:      "tool_result",
		ToolUseID: req.ID, // ← 命脉：结果靠这个 id 对回请求
		Result:    resultPayload(out),
		IsError:   out.IsError,
	}
}
```

**4 个非显然之处**：

1. **`rsplit` vs `LastIndex`** —— Rust 有 `tool_name.rsplit("__").next()`，Go
   没有 `rsplit`，所以用 `strings.LastIndex("__")` 再切片，结果完全一致。
2. **category 算了却不分支** —— 路由器只记录 category、不据此走不同路径。它是
   为 s07 准备的接缝（读自动放行、写需审批），本节先把缝留好。
3. **handler 抹平本地/扩展差异** —— 扩展工具被包成一个闭包，内部调
   `client.CallTool(ctx, 裸名, args)`；分发循环对两者一视同仁。注意闭包里要
   **逐次捕获** `client` 和裸名，否则会踩 Go 的循环变量坑。
4. **错误变成结果，而非中断** —— 未知工具、handler 报错，都被包成
   `IsError=true` 的 `tool_result`。上游同样用 `CallToolResult::error` 而不是
   让整回合失败（agent.rs L752、L1039-1049）。

## What Changed / 与 s05 的变化

```diff
 // s05：一个客户端，对一个扩展。
-client := NewClient(transport)
-tools, _ := client.ListTools(ctx)
-res, _ := client.CallTool(ctx, "echo", args)

 // s06：一个路由器，统一本地工具 + 多个扩展，按 id 批量分发。
+router, _ := NewRouter(ctx,
+	[]Tool{echoTool{}},                              // 本地工具（裸名）
+	[]Extension{{Name: "calc", Client: mcpClient}},  // 扩展（注册成 calc__add）
+)
+results := router.Dispatch(ctx, reqs)  // []tool_use -> []tool_result（按 id 对应）
```

语义差别：s05 是"宿主对单个扩展的一问一答"；s06 把它升级成"模型一次发一批、
路由器分流到本地或各扩展、再按 id 把结果聚回"。关键不变量从此确立——**每个
请求 id 恰好对应一个结果**，这也是 s07 的审批门要严格维护的。

## Try It / 动手试一试

```bash
cd agents/s06-tool-dispatch-router

# 分发一批 3 个请求（echo + calc__add + 一个不存在的工具）。
go run .

# 额外打印每个请求的 category。
go run . -v

# 测试（可重现、进程内；无网络、无子进程）。
go test -v ./...
```

期望输出形态（完全确定，无 LLM）：

```
[s06] dispatched 3 requests -> 3 results
       id=t1 isError=false result=hi
       id=t2 isError=false result=5
       id=t3 isError=true  result=unknown tool: "ghost__vanish"
```

判断跑对没：进 3 个请求必须出 3 个结果；t1/t2/t3 的 id 与请求一致；第三个
（不存在的工具）是 `isError=true`，而不是崩溃或被吞掉。

## Upstream Source Reading / 上游源码阅读

上游的等价机制全在 `crates/goose/src/agents/agent.rs`：`categorize_tool`
（L80-88）做归类，`dispatch_tool_call`（L916-1058）做单次分发并返回
`(request_id, result)` 以便关联，`handle_denied_tools`（L744-758）展示了"被拒
=写一个错误结果，绝不丢 id"这条不变量。

```upstream:crates/goose/src/agents/agent.rs#L80-L88
fn categorize_tool(tool_name: &str) -> ToolCategory {
    // 取最后一个 "__" 之后的本地名；模型看到 "developer__shell"，
    // 但策略只关心 "shell"。
    let local = tool_name.rsplit("__").next().unwrap_or(tool_name);
    match local {
        "shell" | "bash" | "exec" | "run" => ToolCategory::Shell,
        "read" | "view" | "cat" | "read_file" => ToolCategory::Read,
        "write" | "edit" | "patch" | "write_file" | "edit_file" => ToolCategory::Write,
        _ => ToolCategory::Other, // 每个 MCP 工具的默认归类
    }
}
```

**对照阅读要点**：

- **归类的"本地名"语义**：上游 `rsplit("__").next()` 与我们的 `LastIndex` 在
  `ext__sub__run` 这种多段名上结果一致——都只取最后一段 `run`。
- **frontend 工具我们没做**：`dispatch_tool_call` L1024 会判 `is_frontend_tool`
  并返回"请前端执行"。我们只有本地 + 扩展两类，省掉了 UI 执行那一支。
- **async vs 同步**：上游每次 dispatch 返回 future/stream 以便并发；我们用
  同步循环，逐个 `dispatchOne`，教学上更直观（并发是正交的优化）。
- **错误的边界 case**：扩展报错时上游 `unwrap_or_else` 把它降级成错误结果
  （L1039-1049），不让整回合挂——这正是我们 `errorResult` 的来由。
- **故意保留的"正确但不完美"**：我们把 schedule / final_output 这些平台特例
  （L978-1015）整段删了，只留最能体现"路由 + 关联"的主干。

**想读更多**：从 `agent.rs` 的 `categorize_tool` 入手，跟 `categorize_tools`
（L684）进 `categorize_tool_requests` 看 frontend/remaining 的拆分，再顺
`dispatch_tool_call` 里的 `extension_manager.dispatch_tool_call` 跨进
`extension_manager.rs`——那一跳就是回到 s05 的 MCP 边界。这条线就是
s05 → s06 → s07 的真实代码地图。

---

**下一节预告**：s07 在本节的 `Dispatch` 之外包一层**审批门**——读自动放行、
写要人工确认、决定可缓存，而且不能阻塞回合循环。本节留好的 category 缝，正是
那道门要接的地方。
