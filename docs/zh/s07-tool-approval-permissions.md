---
title: "s07 · 工具审批与权限"
chapter: 07
slug: s07-tool-approval-permissions
est_read_min: 12
---

# s07 · 工具审批与权限

> 教什么：**工具审批门**——在工具真正执行*之前*插入一道权限关卡。读操作自动放行，破坏性工具要等人裁决，裁决还能缓存。它单独成章，是因为这里有一个不显然的硬约束：**等人点头时，agent 主循环绝不能阻塞**，而这把整个设计逼成了异步 channel。

---

## Problem / 问题

到 s06 为止，模型发出工具请求，路由器就直接把它分发执行了。教学上这条链很顺，但放到真实世界就危险了：模型可以请求 `delete`、`shell rm -rf`、给 Slack 发消息——这些一旦执行就无法撤销。一个负责任的 agent 必须在跑破坏性工具前先问人；可读文件、列目录这种纯读操作又不该每次都烦用户。

但"问人"藏着一个棘手的约束。最朴素的写法是同步阻塞——`decision := askUser()`——可这会冻住整个 agent：流式输出停了，其它并发的工具也卡住了。goose 的反模式清单把"同步等确认"列为头号 anti-pattern。本章要解决的，正是这三件事拧在一起：**怎样既给破坏性工具加审批、又给读操作开快速通道、还能把决定缓存起来——同时不阻塞循环**。

## Solution / 解决方案

把审批想成一条三级流水线，按顺序过：**(1)** 只读吗？自动放行。**(2)** 用户给过 *always* 裁决吗？从缓存复用。**(3)** 否则，*异步*问人。异步是精髓：agent 不是停下来等，而是注册一个一次性 channel、发一条"需要操作"的消息、然后 `Await` 那个 channel；某个 UI/CLI/测试在人回答时 `Resolve` 它。

1. **`ConfirmationRouter` 是异步接缝。** `Register(id)` 返回一个 cap=1 的 channel，`Resolve(id, d)` 从任意 goroutine 投递裁决。buffer 让 `Resolve` 永不阻塞——即使 agent 还没开始 `Await`，裁决也先停在那儿。这正是上游 `tool_confirmation_router.register()` 返回 oneshot receiver 的 Go 版。
2. **四态决定，只缓存两种。** `allow_once` / `always_allow` / `deny_once` / `always_deny`。`*_once` 只管这一次；只有 `always_*` 进 `PermissionStore`。把"`allow_once` 绝不泄漏到下一回合"做成不变量，是缓存最重要的正确性保证。
3. **拒绝是数据，不是异常。** 被拒的工具回一个 `tool_result`、`IsError=true`、内容是逐字的 `DeclinedResponse`——这段文案明确叫模型*别再重试*，免得它对着被封的动作死循环。

## How It Works / 工作原理

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  approveAndDispatch(req)            ConfirmationRouter         │
│  ───────────────────────           ─────────────────          │
│   req: tool_use{id,name}                                       │
│      │                                                         │
│      ▼                                                         │
│  ① isReadOnly(name)? ──yes──►  AllowOnce ───┐  (不问人)        │
│      │ no                                    │                 │
│      ▼                                       │                 │
│  ② Store.Lookup(name)? ─hit─► cached always_*┤                 │
│      │ miss                                  │                 │
│      ▼                                       │                 │
│  ③ Await(ctx,id) ◄──Resolve(id,d)── UI/CLI/测试               │
│      │                                       │                 │
│      ▼ d.caches()? → Store.Remember          ▼                 │
│   d.approves()? ──yes──► dispatch(req) ──► tool_result{ok}     │
│              └──no───► declinedResult(id) ─► tool_result{err}  │
└──────────────────────────────────────────────────────────────┘
```

审批门的核心，节选自 [`agents/s07-tool-approval-permissions/approval.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s07-tool-approval-permissions/approval.go)：

```go
// ConfirmationRouter 把"agent 需要裁决"和"人给出裁决"解耦。Register 返回一次性
// channel，Resolve 从任意 goroutine 投递——agent Await，但不阻塞运行时。
func (r *ConfirmationRouter) Register(id string) <-chan PermissionDecision {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.pending[id]; ok {
		return ch
	}
	ch := make(chan PermissionDecision, 1) // cap=1：Resolve 永不阻塞
	r.pending[id] = ch
	return ch
}

func (r *ConfirmationRouter) Await(ctx context.Context, id string) (PermissionDecision, error) {
	ch := r.Register(id)
	select {
	case d := <-ch:
		return d, nil
	case <-ctx.Done(): // channel 关闭 == 请求被中止
		return Cancel, fmt.Errorf("confirmation channel closed for request %s: %w", id, ctx.Err())
	}
}

// decide 按 goose 的顺序求裁决，但不运行工具：
//   ① 只读   -> 自动放行（不问、不缓存）
//   ② 命中缓存 -> 复用 always_* 裁决（不问）
//   ③ 否则   -> Await 人；若是 always_* 则缓存
func (g *ApprovalGate) decide(ctx context.Context, req Content) (PermissionDecision, error) {
	if isReadOnly(req.Name) {
		return AllowOnce, nil
	}
	if cached, ok := g.Store.Lookup(req.Name); ok {
		return cached, nil
	}
	d, err := g.Router.Await(ctx, req.ID)
	if err != nil {
		return d, err
	}
	g.Store.Remember(req.Name, d) // 非 always_* 时是 no-op
	return d, nil
}

// approveAndDispatch：先决策，再要么跑 s06 的 dispatch、要么造一个拒绝结果。
// 无论哪条路，模型都拿回恰好一个按 id 关联的 tool_result。
func (g *ApprovalGate) approveAndDispatch(ctx context.Context, req Content) (Content, error) {
	decision, err := g.decide(ctx, req)
	if err != nil {
		return declinedResult(req.ID), err
	}
	if !decision.approves() {
		return declinedResult(req.ID), nil // IsError=true + DeclinedResponse
	}
	return g.dispatch(ctx, req)
}
```

**4 个非显然之处**：

1. **buffer=1 是 `Resolve` 不阻塞的关键。** channel 带一格缓冲，所以投递裁决的 goroutine 即使跑在 `Await` 之前也不会卡——裁决先停在 channel 里等被读。这就是为什么 demo 能"先 `go Resolve` 再 `approveAndDispatch`"而不死锁。
2. **缓存的写入由 `Remember` 自己把关。** `decide` 把任意裁决都丢给 `Store.Remember`，而 `Remember` 内部用 `d.caches()` 过滤——只有 `always_*` 真的落盘。调用方因此不必小心翼翼，"`allow_once` 不泄漏"这条不变量被收在一个地方。
3. **只读绝不进缓存。** `isReadOnly` 命中时直接返回 `AllowOnce` 且*跳过* `Remember`。读操作是策略放行，不是用户裁决——把它写进缓存会污染"用户到底批准过什么"的语义。
4. **未知工具是错误*结果*，不是 panic。** 即便审批通过，若工具不存在，`dispatch` 回一个 `IsError=true` 的 `tool_result`，让模型有机会自我纠正——这沿用了 s06 的容错姿态。

## What Changed / 与 s06 的变化

s06 里路由器拿到请求就分发；s07 在分发*之前*插了一道门，`dispatch` 不再被直接调用：

```diff
-// s06：请求直达分发，没有关卡。
-func (r *Router) Dispatch(ctx context.Context, req Content) (Content, error) {
-	tool, ok := r.Tools[req.Name]
-	if !ok {
-		return errorResult(req.ID, "unknown tool: "+req.Name), nil
-	}
-	out, err := tool.Call(ctx, req.Input)
-	...
-}
+// s07：分发被一道审批门包住。先决策，再决定是否分发。
+func (g *ApprovalGate) approveAndDispatch(ctx context.Context, req Content) (Content, error) {
+	decision, err := g.decide(ctx, req) // ① 只读? ② 缓存? ③ 异步问人
+	if err != nil {
+		return declinedResult(req.ID), err
+	}
+	if !decision.approves() {
+		return declinedResult(req.ID), nil // 拒绝 → DeclinedResponse, IsError=true
+	}
+	return g.dispatch(ctx, req) // 仅在批准后才走 s06 的老路
+}
```

语义上的变化比代码大：工具执行从"无条件"变成了"有条件且可中断"。这带来三个连锁后果——出现了一个新的*异步控制点*（`ConfirmationRouter`），需要把人的决定喂回循环却不阻塞它；出现了*跨回合状态*（`PermissionStore`），让"always"裁决在多次工具调用间存活；以及一条新的*结果路径*（被拒的 `tool_result`），它和工具自身的失败长得一样（都 `IsError=true`），但语义不同。s08 会把这些已批准的 `tool_result` 连同整段对话一起持久化。

## Try It / 动手试一试

```bash
cd agents/s07-tool-approval-permissions

# 用一个脚本化的"人"把四个请求过一遍审批门。
go run .

# 同上，外加每个结果的 tool_use_id / is_error。
go run . -v

# 测试（可重现；无网络、无子进程）。加 -race 钉住 channel 的并发正确性。
go test ./...
go test -race ./...
```

期望输出形态（确定性的——不涉及 LLM，逐字可复现）：

```
[s07] read   (read-only) -> ok: contents of notes.txt
[s07] write  (asked) -> ok: wrote a.txt
[s07] write  (cached) -> ok: wrote b.txt
[s07] delete (asked) -> declined: The user has declined to run this tool. DO NOT attempt to call this tool again. If there are no alternative methods to proceed, clearly explain the situation and STOP.
```

关键看两次 `write` 上 `(asked)` → `(cached)` 的翻转：第一次裁决是 `always_allow`，第二次于是直接命中缓存、根本没追问。`read` 走只读快速通道（从不问），`delete` 被 `deny_once` 拒绝、工具从未运行、模型拿回逐字的 `DeclinedResponse`。

## Upstream Source Reading / 上游源码阅读

在 goose 里，审批门是 `crates/goose/src/agents/tool_execution.rs` 的 `handle_approval_tool_requests`（L77-161）。它是一个 `try_stream!`：对每个请求，`register()` 拿一个 oneshot receiver（L99），`yield` 一条"需要操作"的消息给 UI（L101-109），再 `await` 裁决（L111-112）——这一步*不*阻塞运行时，因为它只是一个被 await 的 future。裁决用四态 `Permission` 枚举（`permission_confirmation.rs` L4-12）分支，只有 `always_*` 会调 `update_permission_manager` 落盘（L138、L152）。只读判定另在 `permission_judge.rs` L122-154，那里 goose 跑了*一整次 LLM* 来分类。（完整注解版含阅读地图：[`upstream-readings/s07-tool-approval-permissions.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s07-tool-approval-permissions.rs)。）

```upstream:crates/goose/src/agents/tool_execution.rs#L99-L157
// register() 返回 oneshot receiver，按 request id 关联 == 我们的 Router.Register。
let confirmation_rx = self.tool_confirmation_router.register(request.id.clone()).await;

// 给 UI 发一条"需要操作"的消息；.user_only() 表示 agent 自己看不到它。
let action_required_msg = Message::assistant()
    .with_action_required(
        request.id.clone(),
        tool_call.name.to_string().clone(),
        tool_call.arguments.clone().unwrap_or_default(),
        security_message,
    )
    .user_only();
yield action_required_msg;

// AWAIT 人的裁决——不阻塞运行时；channel 关闭 == 请求被中止。
// == 我们的 Router.Await(ctx, id)，把 ctx 取消映射成 Cancel + error。
let confirmation = confirmation_rx.await
    .map_err(|_| anyhow::anyhow!("Confirmation channel closed for request {}", request.id))?;

// 批准分支：allow_once 或 always_allow 都跑工具（dispatch_tool_call 即 s06 机制）。
if confirmation.permission == Permission::AllowOnce
    || confirmation.permission == Permission::AlwaysAllow {
    let (req_id, tool_result) = self
        .dispatch_tool_call(tool_call.clone(), request.id.clone(),
                            cancellation_token.clone(), session).await;
    tool_futures.push((req_id, /* result -> ToolStream, 略 */));

    // 仅 always_allow 才缓存 == PermissionStore.Remember（非 always 时 no-op）。
    if confirmation.permission == Permission::AlwaysAllow {
        self.tool_inspection_manager
            .update_permission_manager(&tool_call.name, PermissionLevel::AlwaysAllow).await;
    }
} else {
    // 拒绝分支：把 DECLINED_RESPONSE 作为 ERROR 工具响应写回（按 id 关联）。
    // == 我们的 declinedResult(req.ID)，IsError=true。
    if let Some(response) = request_to_response_map.get_mut(&request.id) {
        response.add_tool_response_with_metadata(
            request.id.clone(),
            Ok(CallToolResult::error(vec![Content::text(DECLINED_RESPONSE)])),
            request.metadata.as_ref());
    }
    if confirmation.permission == Permission::AlwaysDeny { /* 同理缓存 NeverAllow */ }
}
```

**对照阅读要点**：

- **异步而非阻塞**：上游用 `try_stream!` + `confirmation_rx.await`——审批是一个被 await 的 future，整个循环不被冻住。我们用 `select { <-ch; <-ctx.Done() }` 达到同一效果：`Await` 让出，等 `Resolve` 投递或 ctx 取消。这就是反模式 A1（"同步等确认"）的正解。
- **四态 vs 我们的四态**：上游 `Permission` 有 `AlwaysAllow/AllowOnce/Cancel/DenyOnce/AlwaysDeny` 五个变体；我们照搬了四个常用的，`Cancel` 也保留为常量但折叠成"一次性拒绝"。`#[serde(rename_all="snake_case")]` 的线值我们逐字对齐（`"allow_once"` 等）。
- **缓存只认 always**：上游只在 `AlwaysAllow`/`AlwaysDeny` 分支调 `update_permission_manager`；`*_once` 永不落盘。我们把这条规则收进 `Store.Remember` 的 `d.caches()` 守卫——这是缓存正确性的承重不变量。
- **只读判定我们简化了**：上游 `detect_read_only_tools`（permission_judge.rs L122）跑*一整次 LLM 调用*来读参数、判断读/写，准但慢且费 token。我们用 `isReadOnly` 静态名单近似——这是刻意保留的"正确但不完美"，文档里明确标注。
- **我们没做的**：上游有 `inspection_results`（prompt-injection 等安全发现）会强制要求审批，还有 `principal_type`（Extension vs Tool）、prompt-injection 遥测。这些是 `security/` 模块的事，不属于 s07 的审批主线。

**想读更多**：从 `Permission` 枚举（permission_confirmation.rs L4）入手，把审批循环（tool_execution.rs L77）从头读到尾——register、yield、await、分支；再读 `detect_read_only_tools`（permission_judge.rs L122）看我们折叠成静态名单的那条 LLM 判定快路；最后看 `PermissionCheckResult`（permission_judge.rs L156）里 approved/needs_approval/denied 的三分，那是 agent 在进这个循环*之前*算好的。这条线就是 s06（分发）→ s07（审批）→ s08（持久化）的真实代码地图。

---

**下一节预告**：s08 把本节产出的对话（含这些已批准的 `tool_result`）做**会话持久化**——一个带 schema 版本的 JSON 存储，让会话在重启后存活。
