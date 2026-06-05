---
title: "s03 · Provider 抽象与流式"
chapter: 03
slug: s03-provider-abstraction
est_read_min: 11
---

# s03 · Provider 抽象与流式

> 教什么：**Provider 抽象**——一个接口，背后藏着所有 LLM 后端——以及 goose 用来一块一块送出回复的**流式**模型。它单独成章，是因为后续每一个机制（工具、审批、压缩）都调用循环，循环调用 `Provider`，而 `Provider` 不过是"给我一串 chunk"。

---

## Problem / 问题

s02 给了我们一套能与 Anthropic 线协议往返的丰富 `Message` / `Content` 模型，s01 则有一个单方法 `Provider`，一次性返回整条回复。但一个真正的 Agent 框架不能把某个厂商或某种调用方式写死。goose 支持 15+ 个后端——Anthropic、OpenAI、Bedrock、Databricks、Google、本地模型——每个的 HTTP 形态都不一样。而且它不能等整条回复都到齐才显示：长答案必须逐 token 流式到屏幕，否则 UI 看起来会卡住十秒。

所以我们同时需要两样东西。第一，一个**统一接口**，任何后端都能实现，于是循环永远不点名某个厂商。第二，这个接口必须是**流式优先**的：回复的单位是一串 chunk，而不是一坨。难点在于并非所有 chunk 都等价——文本以片段到达、你想立刻显示，而工具调用只有在拿到**完整**内容后才有用（你没法用一半的参数去跑 `echo`）。本章就构建这个接口、两个满足它的真实后端，以及把 chunk 流还原成一个 `Message` 的归约器。

## Solution / 解决方案

一个 `Provider` 由唯一必须实现的方法 `StreamChat` 定义，它返回一个 `StreamChunk` 通道。第二个方法 `Complete` 只是个便利方法，把那个通道**排空**成一个 `Message`——而且关键在于，它对每个后端的实现都完全一样，所以只活在一个共享函数里（`collectStream`）。这正是 goose 的设计：`stream` 是 trait 唯一必须实现的方法；`complete` 是个*默认实现*，全部内容就是"先 stream，再 collect"。

1. **流式是原语，完成是派生。** 实现 `StreamChat` 你就白得 `Complete`。后端永远不用写收集逻辑。
2. **文本流式，工具调用不流式。** 类型为 `"text"` 的 `StreamChunk` 是待追加的片段；类型为 `"tool_use"` 的 chunk 携带一个**完整**的 `Content`。goose 在其 `MessageStream` 类型上记录了这个不对称，Anthropic 的线协议甚至把工具参数作为 `input_json_delta` 片段发送——所以 provider 把它们累积起来，在块结束时产出一个拼好的 `tool_use`。
3. **registry 把"用哪个后端"与"循环"解耦。** `ProviderRegistry` 把一个名字（来自配置或 recipe 的字符串）映射到一个构造器。从 Anthropic 切到 DeepSeek 是改个 flag，而非重新编译；未知名字是显式报错，绝不静默回退。

## How It Works / 工作原理

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  registry.Create("anthropic")  ──▶  Provider                 │
│                                       │                        │
│        ctx, system, msgs, tools ──▶ StreamChat                │
│                                       │ (goroutine)            │
│   SSE: data:{text_delta}  ─▶ "text"  ─┐                        │
│   SSE: data:{text_delta}  ─▶ "text"  ─┤                        │
│   SSE: data:{input_json}  ─▶ (缓冲)   │  ──▶  collectStream    │
│   SSE: content_block_stop ─▶ "tool_use"┤        合并文本        │
│   SSE: message_stop       ─▶ "done"   ─┘        追加工具        │
│                                       ▼          ▼             │
│                              <-chan StreamChunk  Message+Usage │
└──────────────────────────────────────────────────────────────┘
```

核心：接口与共享归约器（节选自 [`agents/s03-provider-abstraction/provider.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s03-provider-abstraction/provider.go)）：

```go
type Provider interface {
	Name() string
	StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error)
	Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error)
}

func collectStream(ch <-chan StreamChunk) (Message, Usage, error) {
	msg := Message{Role: RoleAssistant}
	var usage Usage
	gotAnything := false
	for chunk := range ch {
		switch chunk.Type {
		case "text":
			gotAnything = true
			appendText(&msg, "text", chunk.Text) // 合并进最后一个 text 块
		case "thinking":
			gotAnything = true
			appendText(&msg, "thinking", chunk.Text)
		case "tool_use":
			gotAnything = true
			if chunk.Tool != nil {
				msg.Content = append(msg.Content, *chunk.Tool) // 整块原样追加
			}
		case "done":
			if chunk.Usage != nil {
				usage = *chunk.Usage
			}
		case "error":
			return Message{}, Usage{}, chunk.Err
		}
	}
	if !gotAnything {
		return Message{}, Usage{}, errors.New("stream yielded no content")
	}
	return msg, usage, nil
}
```

**4 个非显然之处**：

1. **Go 里 `Complete` 当不成默认方法** —— Go 接口的方法不带方法体，所以 goose *默认实现*的 `complete` 在我们这里变成每个 provider 上的一行方法，调用包级的 `collectStream`。复用靠的是约定 + 一个自由函数，而非继承。
2. **goroutine + channel 模拟 Rust 的 `Stream`** —— `StreamChat` 立刻带着一个通道返回；一个 goroutine 持有 HTTP body 并填充它。通道在终止性的 `"done"` 或 `"error"` chunk 后关闭，这就是 `collectStream` 里的 `range` 知道该停的方式。
3. **`ctx` 取消必须能解阻塞发送方** —— 每次通道发送都是对 `ctx.Done()` 的 `select`。没有它，一个停止读取的调用方会永远泄漏那个 goroutine（research notes 里的反模式 A7）。
4. **非 2xx 的 HTTP 状态变成一个 `"error"` *chunk*，而非返回的 error** —— 于是调用方通过 range 流来统一处理**每一种**失败。`StreamChat` 只在请求发出*之前*的失败时返回非 nil error。

## What Changed / 与 s02 的变化

```diff
-// s01/s02：一次同步调用返回整条回复。
-type Provider interface {
-	CreateMessage(ctx context.Context, req CreateMessageRequest) (*CreateMessageResponse, error)
-}
+// s03：流式优先。StreamChat 是原语；Complete 排空它。
+type Provider interface {
+	Name() string
+	StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error)
+	Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error)
+}
+
+type StreamChunk struct {
+	Type  string // "text" | "thinking" | "tool_use" | "done" | "error"
+	Text  string
+	Tool  *Content
+	Usage *Usage
+	Err   error
+}
```

语义上的转变，是从*拉取一坨*变成*消费一条流*。s01/s02 把一次 provider 调用建模为请求/响应对（`CreateMessageRequest` → `CreateMessageResponse`）。s03 把回复的单位变成一个类型化事件的通道，并用 `collectStream` 从中重建 s02 的 `Message`。HTTP 层也变了：请求现在设置 `stream:true`，响应按 Server-Sent Events 逐行解析，而非对整个 body 做一次 `json.Unmarshal`。registry 则把 s01 里写死的 provider `switch` 换成了 name→构造器的映射。

## Try It / 动手试一试

```bash
cd agents/s03-provider-abstraction

# 离线——无需 API key、无需网络。看 chunk 如何坍缩成一条回复。
go run . -mock -stream "hi"

# 真实 Anthropic 流式（先设置你的 key）。
export ANTHROPIC_API_KEY=sk-ant-...
go run . -stream "say pong in one word"

# 换一个后端，同一接口，同一循环。
export DEEPSEEK_API_KEY=...
go run . -provider deepseek -stream "say pong in one word"

# 测试——每个后端都跑在一个 httptest SSE 服务器上（无网络）。
go test -v ./...
```

期望输出形态：

```
[s03] provider=mock model=mock
Hello from the mock provider.
[done] in=7 out=5
```

真实 `-stream` 运行时，你应当看到 assistant 文本逐 token 出现在 stdout（没有长时间停顿），随后 stderr 上有一行带 token 计数的 `[done] in=<n> out=<n>`，退出码为 0。如果忘了设 API key，你会得到一句清楚的 "ANTHROPIC_API_KEY is not set ... Try -mock" 提示，而不是崩溃。

## Upstream Source Reading / 上游源码阅读

goose 的 `Provider` trait 在 `providers/base.rs` 里。要注意的形态是：`stream` 是*唯一*必须实现的方法，而 `complete` 是个默认实现，其方法体就是把 `stream(...).await` 喂进 `collect_stream`。我们的 Go 接口与之相同，只是 Go 不能给接口方法加方法体，所以每个 provider 都委托给共享的 `collectStream`。

```upstream:crates/goose/src/providers/base.rs#L864-L901
/// Base trait for AI providers (OpenAI, Anthropic, etc)
#[async_trait]
pub trait Provider: Send + Sync {
    /// Get the name of this provider instance
    fn get_name(&self) -> &str;

    /// Primary streaming method that all providers must implement.
    async fn stream(
        &self,
        model_config: &ModelConfig,
        session_id: &str,
        system: &str,
        messages: &[Message],
        tools: &[Tool],
    ) -> Result<MessageStream, ProviderError>;

    /// Complete with a specific model config.
    // 一个默认方法：每个 provider 都白得它。整个方法体就是
    // "先 stream，再 collect"——正是我们的 collectStream(StreamChat(...))。
    async fn complete(
        &self,
        model_config: &ModelConfig,
        session_id: &str,
        system: &str,
        messages: &[Message],
        tools: &[Tool],
    ) -> Result<(Message, ProviderUsage), ProviderError> {
        let stream = self
            .stream(model_config, session_id, system, messages, tools)
            .await?;
        collect_stream(stream).await
    }
}
```

流式的不对称记录在流类型本身上，而 `collect_stream`（base.rs L1222-1272）就是我们的 `collectStream`：它合并连续的 text 块、追加完整的工具调用。Anthropic 的 SSE 接线（anthropic.rs L336-387）设置 `stream:true`，把 body 当字节读、切成行、再各自解码成一个 `(Message, Usage)`——这恰是我们的 `parseSSE` 用 `bufio.Scanner` 干的事。

**对照阅读要点**：

- **默认方法 vs. 共享函数**：上游通过默认 trait 方法白得 `complete`；我们通过一行委托到包级 `collectStream` 得到它。结果相同，语言机制不同。
- **`ModelConfig` 参数**：上游把 `model_config`（温度、模型 id、fast-model 回退）穿过每次调用；我们把模型烤进 provider 结构体以缩短签名。s10 的 recipe settings 才是这份配置重新进入的地方。
- **重试 + 遥测**：上游把 POST 包在 `with_retry` 里（对 429/5xx 退避）并为每次调用开一个 tracing span；我们两样都不做——一个刻意的教学简化。唯一体现它的地方是错误处理。
- **边界 case——HTTP 错误**：上游的 `handle_status` 把非 2xx 映射成一个中止流的 `ProviderError`；我们则产出一个 `"error"` chunk，让调用方走同一条通道路径来处理每一种失败。
- **正确但不完美**：我们的 `parseSSE` 跳过未知/keep-alive 事件来容错，并且即便流在没有显式 `message_stop` 的情况下结束，仍会产出一个 `"done"`。它没有实现 `<think>` 标签过滤（base.rs 的 `ThinkFilter`）——thinking 改用一等公民的 chunk 类型表示。

**想读更多**：从 `base.rs` 的 `trait Provider`（L864）入手，看清一旦有了 `stream`、`complete` 就是白送的，然后跟进 `anthropic.rs` 的 `stream`（L336）看一个后端如何满足它。最后扫一眼 `providers/catalog.rs` 里真实的 `create(name, ...)` 分发——我们的 `ProviderRegistry` 是它的微缩版。这条线就是 s03 → s05（在这个 provider 之上跑工具）→ s09（复用 `complete` 做压缩）的真实代码地图。

---

**下一节预告**：s04 把本章的 `system` 参数——我们只是转发它——演化成真正的模板化系统提示词，从一个嵌入的模板渲染、注入上下文。provider 一点不变；变聪明的是我们**喂给**它的东西。
