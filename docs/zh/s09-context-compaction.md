---
title: "s09 · 上下文压缩"
chapter: 09
slug: s09-context-compaction
est_read_min: 12
---

# s09 · 上下文压缩

> 教什么：当对话超过模型上下文窗口约 80% 时，goose 把旧消息摘要掉，对模型隐藏它们、却为 UI 保留。本章实现这套循环——token 估算器、阈值检查、摘要并改写可见性——因为管理一个有限的、按 token 计费的上下文窗口，是每个长跑 agent 的隐性成本。

---

## Problem / 问题

到 `s03` 为止我们有了一个能流式回复的 `Provider`，而 `s01`–`s08` 里 agent 一直在往同一段不断增长的对话里**追加**内容：用户回合、助手回合、工具请求、工具结果，循环往复。这段列表每个回合都要发给模型。但模型的上下文窗口是有限的（且按 token 计费），所以一个跑得够久的 agent 终究会撑爆它——下一次调用直接失败，任务中断。

两个朴素方案都很糟。截断最老的消息会丢掉模型仍然需要的事实。永不修剪则保证最终硬性失败、成本无上限。我们想要的是**在不丢失对话的前提下，缩小模型需要付费的历史**——而且要*主动*做，在窗口塞满之前，而不是当作崩溃恢复。

## Solution / 解决方案

goose 的机制是**摘要并隐藏**，由一个使用率比值来把关。心智模型分三步：

1. **廉价地度量。** 估算对话的 token 数（goose 用真正的 tokenizer 加 LRU 缓存；我们用 `chars/4` 启发式加一个小缓存——阈值只需要*趋势*，不需要精确 token）。**只统计 agent 可见**的消息：已经被压缩掉的历史是免费的。
2. **用阈值决策。** 若 `tokens / context_window > 0.8`（`DEFAULT_COMPACTION_THRESHOLD`），就压缩。阈值落在 `(0, 1)` 之外则整体关闭。
3. **靠改写可见性来压缩，而非删除。** 让 provider 把历史摘要成一块。然后把每条原始消息翻成 *agent 不可见*（UI 仍然展示；模型不再付费）。摘要本身变成 *agent-only*。对自动压缩，最近那条纯文本**用户**消息会被原样重新追加，使当前问题完整存活。

最关键的点是可见性拆分：`MessageMetadata{UserVisible, AgentVisible}`。压缩从不销毁数据——它只改变谁能看到。

## How It Works / 工作原理

```ascii-anim frames=2
┌────────────────────────────────────────────────────────────┐
│  对话（agent 可见 token）                  窗口 = 100%       │
│                                                            │
│  压缩前： [u][a][u][a][u][a][u][a]  ── ratio 3.07 > 0.80    │
│                  │ checkIfCompactionNeeded => true          │
│                  ▼ compactMessages                          │
│             provider.Complete(摘要整段 transcript)          │
│                  ▼                                          │
│  之后模型看到：  [summary(user)][cont(asst)][live u]        │
│  之后用户看到：  [u][a][u][a]...[u][a]  （完整历史）         │
│        原始消息： AgentVisible=false, UserVisible=true       │
└────────────────────────────────────────────────────────────┘
```

`compactMessages` 的核心（节选自 [`agents/s09-context-compaction/context.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s09-context-compaction/context.go)）：

```go
// (3) 重新发出原始消息，全部 agent 不可见。
final := make([]Message, 0, len(conv)+3)
for idx, m := range conv {
	var md MessageMetadata
	if preservedIsLast && idx == len(conv)-1 && preserved != nil {
		md = MessageMetadata{UserVisible: false, AgentVisible: false}
	} else {
		md = m.Metadata.withAgentInvisible()
	}
	final = append(final, m.withMetadata(md))
}

// (4) 摘要：USER 角色（让下一回合把它当作上下文读入），agent-only。
summaryMsg := Message{
	Role:     RoleUser,
	Content:  []Content{{Type: "text", Text: summaryText}},
	Metadata: agentOnly(),
}
final = append(final, summaryMsg)

// (5) 续写提示——按压缩类型选择文本。
continuation := assistantText(continuationText(manualCompact, preservedIsLast)).withMetadata(agentOnly())
final = append(final, continuation)

// (6) 把保留的用户消息作为全新的、完全可见的回合重新追加。
if preserved != nil {
	if text := extractText(*preserved); text != "" {
		final = append(final, userText(text))
	}
}
```

**4 个非显然之处**：

1. **隐藏，而非删除** —— 原始消息翻成 `AgentVisible=false` 但保留 `UserVisible=true`。UI 渲染整段对话；模型只为摘要付费。删除会丢掉用户仍在阅读的历史。
2. **摘要是一条 *user* 角色的消息** —— goose 强制 `role=User`（mod.rs L320），让下一回合把它当作输入上下文，而不是助手"说过"的话。我们照做。
3. **当前问题被原样保留** —— 自动压缩时，最近那条*纯文本*用户消息会被重新追加一份新的。带工具的消息单独放没有意义，所以 `hasTextOnly` 把它们过滤掉。
4. **只统计 agent 可见的 token** —— 阈值检查和摘要器都按 `isAgentVisible()` 过滤，所以第二次压缩很廉价：已隐藏的历史贡献为零。

## What Changed / 与 s03 的变化

`s03` 给了我们 `Provider` 和一个只有 role + content 的 `Message`。`s09` 加入了让"选择性可见"成为可能的元数据，以及一个用 provider 来摘要的 pre-LLM 步骤：

```diff
 type Message struct {
 	Role    Role      `json:"role"`
 	Content []Content `json:"content"`
 	Created int64     `json:"created,omitempty"`
+	Metadata MessageMetadata `json:"metadata"` // 可见性标志
 }

+type MessageMetadata struct {
+	UserVisible  bool `json:"user_visible"`
+	AgentVisible bool `json:"agent_visible"`
+}

+// 每个回合前：度量、决策、必要时改写对话。
+if checkIfCompactionNeeded(conv, contextLimit, 0.8, cache) {
+	conv, usage, _ = compactMessages(ctx, provider, conv, false)
+}
```

语义上，`s03` 把对话当作只追加、直接交给 provider 的列表。`s09` 插入了一个 **pre-LLM 压缩步骤**：这个列表现在是 agent 主动修剪的东西，而且"模型看到的"与"用户看到的"开始分叉。provider 的角色也变宽了——`s03` 里它回答用户，这里同一个 `Complete` 被纯粹复用来做摘要。

## Try It / 动手试一试

```bash
cd agents/s09-context-compaction

# 离线 demo——无需 API key、无网络。8 个回合撑爆一个 120-token 窗口。
go run .

# 维持在阈值以下（不发生压缩）。
go run . -turns 2

# 手动压缩：不保留当前用户消息。
go run . -manual

# 完全关闭自动压缩（阈值落在 (0,1) 之外）。
go run . -threshold 0

# 测试（无网络）：
go test -v ./...
```

期望输出形态：

```
[s09] 16 messages, ~368 agent-visible tokens, limit=120, ratio=3.07, threshold=0.80
over threshold — compacting...

compacted: 19 total messages
  agent now sees 3 messages (~107 tokens, down from ~368)
  user still sees 17 messages (full history preserved)
  summarization usage: in=403 out=22

what the MODEL reads after compaction:
  [user]    [summary] User asked a series of questions; assistant answered …
  [assistant] Your context was compacted. The previous message contains a sum…
  [user]    Question 8: can you explain part 8 of the design in some detail…
```

关键信号：压缩后 **agent** 消息数骤降（摘要替代历史），而 **user** 消息数仍然很高（完整历史保留）。在阈值以下，对话原样穿过、不作改动。

## Upstream Source Reading / 上游源码阅读

在 goose 里，这套机制位于 `crates/goose/src/context_mgmt/mod.rs`。`check_if_compaction_needed` 是那道闸门；它与我们版本的差别主要是管线细节——goose 从 config 读阈值、可以从 session 元数据取 token 总数、还会询问 provider 是否自己管理上下文。

```upstream:crates/goose/src/context_mgmt/mod.rs#L185-L230
pub async fn check_if_compaction_needed(
    provider: &dyn Provider,
    conversation: &Conversation,
    threshold_override: Option<f64>,
    session: &crate::session::Session,
) -> Result<bool> {
    if provider.manages_own_context() {
        return Ok(false);                    // 有些后端在服务端压缩
    }

    let messages = conversation.messages();
    let config = Config::global();
    let threshold = threshold_override.unwrap_or_else(|| {
        config
            .get_param::<f64>("GOOSE_AUTO_COMPACT_THRESHOLD")
            .unwrap_or(DEFAULT_COMPACTION_THRESHOLD)   // 0.8
    });

    let context_limit = provider.get_model_config().context_limit();

    // 优先用 session 存的总数；否则只统计 agent 可见的消息来估算
    //（已压缩的历史是免费的）。
    let (current_tokens, _token_source) = match session.total_tokens {
        Some(tokens) => (tokens as usize, "session metadata"),
        None => {
            let token_counter = create_token_counter().await
                .map_err(|e| anyhow::anyhow!("Failed to create token counter: {}", e))?;
            let token_counts: Vec<_> = messages
                .iter()
                .filter(|m| m.is_agent_visible())          // 关键过滤
                .map(|msg| token_counter.count_chat_tokens("", std::slice::from_ref(msg), &[]))
                .collect();
            (token_counts.iter().sum(), "estimated")
        }
    };

    let usage_ratio = current_tokens as f64 / context_limit as f64;

    let needs_compaction = if threshold <= 0.0 || threshold >= 1.0 {
        false // 自动压缩被禁用。
    } else {
        usage_ratio > threshold
    };
    Ok(needs_compaction)
}
```

**对照阅读要点**：

- **token 来源**：上游优先用缓存的 `session.total_tokens`，只在它缺失时才去计数；我们总是通过 `tokenCache` 重新统计 agent 可见的消息。`is_agent_visible()` 这个过滤我们忠实保留——它正是让重复压缩变廉价的关键。
- **真 tokenizer vs. chars/4**：上游的 `create_token_counter` 是 LRU 背后的 BPE tokenizer；我们用 `estimateTokens`（chars/4）。阈值决策只需要随长度单调，所以这个启发式足以把*机制*讲清楚。
- **配置驱动的阈值**：上游从全局 config 读 `GOOSE_AUTO_COMPACT_THRESHOLD`，以 `DEFAULT_COMPACTION_THRESHOLD` 兜底；我们把阈值作为参数传入。同样的护栏：落在 `(0, 1)` 之外即关闭。
- **`manages_own_context`**：有些 provider 在服务端压缩，所以 goose 提前返回。我们不建模这一点——这里每个 provider 对上下文都是"无知"的，这是常见情形。
- **我们跳过的重试梯子**：`do_compact`（mod.rs L282-347）在 transcript 本身溢出时，会一边*从中间逐步移除工具响应*一边重试摘要。我们只保留单次尝试——正确但不完美——因为本节的课题是可见性改写，而非这套回退。

**想读更多**：从 `context_mgmt/mod.rs` 的 `DEFAULT_COMPACTION_THRESHOLD`（L19）入手，跟着 `check_if_compaction_needed`（L185）看*何时*压缩，再读 `compact_messages`（L65）看可见性翻转*如何*工作；摘要调用最终落在 `providers/base.rs` 的 `Provider::complete`（L889）。这条线就是 s03 的 provider 如何被 s09 复用的真实代码地图。

---

**下一节预告**：s10 把 agent 从命令式手工接线演化成声明式配置——recipe 配方系统把一个 YAML 文件解析成 provider、model、prompt 和参数，把 s04 的模板渲染与设置组合成一个文件驱动的 agent。
