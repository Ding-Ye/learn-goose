---
title: "s01 · 最小 Agent 回合循环"
chapter: 01
slug: s01-minimum-agent-loop
est_read_min: 9
---

# s01 · 最小 Agent 回合循环

> 教什么：**Agent 回合循环**——那个把无状态 LLM 变成能"做事"的东西的单层 `for` 循环。它单独成章，是因为后续每一个机制（流式、MCP 工具、审批、持久化、压缩）都是钉在这个骨架上的一层。

---

## Problem / 问题

LLM 本身只会"说话"。你发给它一段对话，它回一条 assistant 消息，交互就结束了。但 goose 让模型能"行动"：读文件、跑 shell 命令、改代码，然后再对结果做出反应。怎么从"一次请求、一次回复"走到"模型连做十个动作再汇报"？

诀窍是一个循环，而不显然的地方在于循环周围的协议。模型并不运行工具，它只是**请求**你去运行（`stop_reason: "tool_use"`）。你运行完，必须把输出以恰好正确的形态喂回去——作为一条 `user` 消息，其内容块通过 id 与模型的请求一一对应——然后再次调用。线接错了，下一次调用就是非法的。本章构建这个循环最小的正确版本。

## Solution / 解决方案

Agent 就是一个在不断增长的消息列表上的循环。LLM 是**无状态**的——每次调用都拿到*整段*对话、返回下一个回合——所以"记忆"不过是我们持续追加的那个切片。

1. **按 `stop_reason` 分支。** `"end_turn"` 表示模型满意了：返回它的文本。`"tool_use"` 表示运行请求的工具再循环。其它（如 `"max_tokens"`）是我们如实暴露、而非粉饰的失败。
2. **先追加 assistant 回合，再追加工具结果。** Anthropic 线协议要求带 id 的 assistant `tool_use` 消息必须先在历史里，匹配的 `tool_result` user 消息才能跟在后面。
3. **给回合数封顶。** `MaxTurns`（goose 的 `DEFAULT_MAX_TURNS = 1000`）是安全阀：没有它，一个不停请求工具的模型会永远循环下去。

## How It Works / 工作原理

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  种子: [user: prompt]                                         │
│            │                                                  │
│            ▼                                                  │
│   ┌───────────────────┐   追加 assistant 回合                │
│   │ Provider.Create   │ ────────────────────────►  messages  │
│   │   Message()       │                                      │
│   └─────────┬─────────┘                                      │
│             │ stop_reason?                                    │
│     end_turn│           │tool_use                            │
│             ▼           ▼                                     │
│        返回文本      运行工具 ──► 追加 [user: tool_result]    │
│                          │              (按 id 对应)          │
│                          └──────────► 循环 (turn++ , ≤ Max)   │
└──────────────────────────────────────────────────────────────┘
```

`Run` 的核心，节选自 [`agents/s01-minimum-agent-loop/loop.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s01-minimum-agent-loop/loop.go)：

```go
// 对话从一条 user 消息开始。它只会增长：我们从不修改过去的回合，只追加新的。
messages := []Message{
	{Role: "user", Content: []ContentBlock{{Type: "text", Text: userPrompt}}},
}

for turn := 0; turn < maxTurns; turn++ {
	resp, err := a.Provider.CreateMessage(ctx, CreateMessageRequest{
		System:   a.System,
		Messages: messages,
		Tools:    schemas,
	})
	if err != nil {
		return "", fmt.Errorf("turn %d: %w", turn, err)
	}

	// 1. 先追加 assistant 回合——即使带 tool_use 块，协议也要求它先进历史，
	// 匹配的 tool_result 才能跟上。
	messages = append(messages, Message{Role: "assistant", Content: resp.Content})

	// 2. stop_reason 是整个循环的分支点。
	switch resp.StopReason {
	case "end_turn", "stop_sequence":
		return extractText(resp.Content), nil

	case "tool_use":
		toolResults := a.runTools(ctx, resp.Content, toolByName, turn)
		// 工具结果作为一条 *user* 消息返回，assistant 发出几个 tool_use，
		// 就有几个 tool_result 块，通过 ToolUseID 对应。
		messages = append(messages, Message{Role: "user", Content: toolResults})

	case "max_tokens":
		return "", fmt.Errorf("hit max_tokens at turn %d (response was truncated)", turn)

	default:
		return "", fmt.Errorf("unexpected stop_reason %q at turn %d", resp.StopReason, turn)
	}
}
return "", fmt.Errorf("loop exceeded MaxTurns=%d without end_turn", maxTurns)
```

**4 个非显然之处**：

1. **切片*就是*记忆。** provider 在两次调用间什么都不记得；每个回合都传完整的 `messages` 才造就了连续性。这也是为什么长会话最终需要压缩（s09）。
2. **"先 assistant 后结果"的顺序是强制的。** 先追加 assistant `tool_use` 回合，再追加 `user` tool_result 回合。颠倒过来，API 会拒绝下一次请求。
3. **工具结果是一条 `user` 消息。** 反直觉的是：返回工具输出时，*调用方*扮演"user"角色——这只是 Anthropic 块模型的编码方式。
4. **未知工具不会让循环崩溃。** `runTools` 会返回一个 error 的 `tool_result`，让模型能换个工具自救。

## What Changed (vs. — 这是第 1 章)

这是第一章，没有相对前作的 diff——它确立了后续每章都要改动的基线。承重的类型（完整文件见 `provider.go`）：

```go
// 最小化的 Anthropic 内容联合。s02 把它扩成完整的标签联合
//（thinking、images、结构化结果）并配自定义 JSON。
type ContentBlock struct {
	Type string `json:"type"` // "text" | "tool_use" | "tool_result"

	Text string `json:"text,omitempty"`

	ID    string                 `json:"id,omitempty"`    // tool_use
	Name  string                 `json:"name,omitempty"`  // tool_use
	Input map[string]interface{} `json:"input,omitempty"` // tool_use

	ToolUseID   string      `json:"tool_use_id,omitempty"` // tool_result
	ToolContent interface{} `json:"content,omitempty"`     // tool_result
	IsError     bool        `json:"is_error,omitempty"`    // tool_result
}

// Provider 抽象 LLM 调用。goose 的真实 trait 是流式的；s01 收敛为单个
// 非流式方法，s03 再以流式重新引入。
type Provider interface {
	CreateMessage(ctx context.Context, req CreateMessageRequest) (*CreateMessageResponse, error)
}

// Tool：每个工具都要满足的契约。s05 里这些工具来自 MCP 子进程，
// 而非进程内结构体。
type Tool interface {
	Schema() ToolSchema
	Execute(ctx context.Context, input map[string]interface{}) (string, error)
}
```

## Try It / 动手试一试

```bash
cd agents/s01-minimum-agent-loop

# 默认 Anthropic。-v 打印每个回合（assistant 文本 + 工具调用）。
export ANTHROPIC_API_KEY=sk-ant-...
go run . -v "use the echo tool to say pong"

# 任意 OpenAI 兼容后端，通过档案选择（deepseek/moonshot/qwen/groq/...）。
export DEEPSEEK_API_KEY=...
go run . -provider deepseek -v "echo hello, then stop"

# 测试——完全离线，由 fakeProvider 编排回合：
go test -v ./...
```

期望输出形态（LLM 文本会变；关键看*形态*）：

```
[s01] provider=anthropic model=claude-sonnet-4-6 url=
[turn 0] assistant: I'll use the echo tool.
[turn 0] -> echo map[text:pong]
[turn 0] <- pong
[turn 1] assistant: The echo tool returned: pong
The echo tool returned: pong
```

你应当恰好看到一对 `-> echo` / `<- pong`，然后是最终答案，循环自行结束——没有 `exceeded MaxTurns` 错误。

## Upstream Source Reading / 上游源码阅读

在 goose 里，循环位于 `crates/goose/src/agents/agent.rs`。`reply`（L1406）处理入口、斜杠命令和 elicitation；它委托给 `reply_internal`（L1616），其 `async_stream` 函数体才是真正的回合循环。下面的节选是循环的序幕——回合计数器、max-turns 安全阀，以及对 provider 的调用——正是我们 `Agent.Run` 提炼出的那根脊柱。（完整注解版含阅读地图：[`upstream-readings/s01-minimum-agent-loop.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s01-minimum-agent-loop.rs)。）

```upstream:crates/goose/src/agents/agent.rs#L1691-L1781
let mut turns_taken = 0u32;
let max_turns = session_config.max_turns.unwrap_or_else(|| {
    Config::global()
        .get_param::<u32>("GOOSE_MAX_TURNS")
        .unwrap_or(DEFAULT_MAX_TURNS)         // L67: DEFAULT_MAX_TURNS = 1000
});
// ... 一堆 per-loop 记账：压缩(s09)、stop-hook、重复检测 ...
let mut retrying_after_stop_hook_denial = false;

loop {
    if is_token_cancelled(&cancel_token) {    // 协作式取消
        break;
    }

    // `final_output` 工具是 goose 的结构化退出信号：模型调用它来宣布
    //"完成，这是答案"。s01 没有这种工具——它靠 stop_reason == "end_turn" 退出。
    let final_output = {
        let mut guard = self.final_output_tool.lock().await;
        guard.as_mut().and_then(|fot| fot.final_output.take())
    };
    if let Some(output) = final_output {
        let message = Message::assistant().with_text(output);
        yield AgentEvent::Message(message.clone());
        session_manager.add_message(&session_config.id, &message).await?;
        conversation.push(message);
        // (此处省略 Stop-hook 的 Allow/Deny 处理。)
        break;
    }

    // 回合计数器（被拒绝的 stop-hook 重试不消耗一个回合）。
    if retrying_after_stop_hook_denial {
        retrying_after_stop_hook_denial = false;
    } else {
        turns_taken += 1;
    }
    // 安全阀——超过封顶就停下，请人类决定是否继续。
    if turns_taken > max_turns {
        yield AgentEvent::Message(
            Message::assistant().with_text(
                "I've reached the maximum number of actions I can do without user input. Would you like me to continue?"
            )
        );
        break;
    }

    // PROVIDER 调用。goose 是流式的（块增量到达；s03 重新引入）。
    // system_prompt + tools + 完整历史都传进去——provider 无状态，对话才是记忆。
    let mut stream = Self::stream_response_from_provider(
        self.provider().await?,
        &session_config.id,
        &system_prompt,
        conversation_with_moim.messages(),
        &tools,
        &toolshim_tools,
    ).await?;
    // (其余部分排空 `stream`、分类工具请求、运行它们、追加工具响应，
    //  然后继续——见 L1813 往后。)
}
```

**对照阅读要点**：

- **流式 vs 一次性**：上游返回一个 `MessageStream` 并逐块排空（`while let Some(next) = stream.next()`，L1813）；s01 调用单个 `CreateMessage`，一次拿到整个回合。按结果分支的逻辑完全一致，只是投递方式不同。这正是 s03 的全部工作。
- **退出机制**：goose 在模型调用专门的 `final_output` 工具时退出；s01 在 `stop_reason == "end_turn"` 时退出。两者用不同方式回答同一个问题——"模型完成了吗？"。
- **回合封顶是我们唯一逐字照搬的部分。** `DEFAULT_MAX_TURNS = 1000`（L67）→ 我们的 `DefaultMaxTurns`。上游在封顶处返回一句礼貌的"继续？"消息，我们返回错误。意图相同：绝不无限循环。
- **工具结果**：上游构建一个 `request_to_response_map` 来按 id 把多个工具请求和它们的响应对应起来（L1873+）；我们在 `runTools` 里用 `ToolUseID` 内联做同样的对应。id 线接的契约是一致的。
- **我们刻意丢弃的**：取消令牌、stop hooks、MOIM 上下文注入、压缩、重复检测。每一项在生产里都正确且承重——也都是后续章节，先拿掉以让骨架保持清晰可读。

**想读更多**：从 `reply_internal`（agent.rs L1616）入手，读到 provider 调用（L1781），再跳到流式排空（L1813）→ `categorize_tools`（L1826）→ `dispatch_tool_call`（L916）。这条线就是 s01 → s03 → s06 的真实代码地图。

---

**下一节预告**：s02 把本节的内容模型进一步演化——用 goose 完整的 `MessageContent` 标签联合及其 JSON 往返替换最小化的 `ContentBlock`，让 text、thinking、tool_request、tool_response 成为一等变体。
