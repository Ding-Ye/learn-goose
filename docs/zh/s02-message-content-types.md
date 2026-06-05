---
title: "s02 · 消息与内容类型"
chapter: 02
slug: s02-message-content-types
est_read_min: 11
---

# s02 · 消息与内容类型

> 教什么：goose 的 `MessageContent` 标签联合——把 text、thinking、tool_use、tool_result 作为一等变体——以及把它无损往返到 Anthropic 线缆格式的自定义 JSON 编解码。它单独成章，是因为后续每一个机制（流式、分发、持久化、压缩）都围绕这一份数据契约编写。

---

## Problem / 问题

s01 让 Agent 跑起了循环，但它依赖一个刻意做薄的 `ContentBlock`：一个扁平结构体，三种隐式类型，靠 Go 默认的结构体序列化。这足以发出一次工具调用、读取一个工具结果，但它掩盖了 LLM 一个回合的真实形状。单条 assistant 消息可以同时*思考*、*说话*、*请求多个工具*；随后这些工具结果会作为下一个 user 回合上的内容块返回。把消息当成字符串——或当成一个恰好带几个可选字段的结构体——一旦对话变得有意思，这种结构立刻就丢了。

具体痛点：我们需要一个内容模型，它要 (1) 枚举出真实的变体，(2) 拒绝混用它们的字段，(3) 序列化成 provider *恰好*期望的字节，因为 s03 会把这些直接 POST 到 `/v1/messages`。而且这一切都得在没有 sum type 可依靠的 Go 里完成。

## Solution / 解决方案

把一条消息建模成**带类型内容块的列表**，并让 type 成为承重字段。Rust 用 `enum MessageContent` 表达，由编译器保证 `tool_use` 变体绝不夹带多余文本。Go 没有带载荷的 enum，于是我们用一个 `Content` 结构体 + 一个 `Type` 判别字段，并把安全性下推到自定义的 `MarshalJSON`/`UnmarshalJSON`：每个变体只输出与读取自己的字段，未知的 `Type` 在两个方向上都直接报错。

三个关键决策：

1. **一个结构体，而非接口。** 后续每个 session 都会重新声明这个小类型，扁平结构体是阻力最小的复制源。联合的*纪律*活在构造器与编解码里，而不在类型系统里。
2. **瞄准 Anthropic 线缆格式，而非 goose 的会话格式。** goose 为同一份数据保留两套序列化；我们建模 s03 将要发送的那一套（`tool_use`/`tool_result`，扁平，snake_case），让字节直接可上网。
3. **thinking 是一等变体**，而非从文本流里扫描出来的 `<think>` 标签——这与 goose 的取舍一致。

## How It Works / 工作原理

```ascii-anim frames=2
┌───────────────────────────────────────────────────────────────┐
│  Content{Type, ...}      MarshalJSON (switch Type)             │
│    ├ text      ──────────►  {"type":"text","text":...}         │
│    ├ thinking  ──────────►  {"type":"thinking","thinking":...} │
│    ├ tool_use  ──────────►  {"type":"tool_use","id","name",    │
│    │                          "input":{}}                      │
│    └ tool_result ────────►  {"type":"tool_result",             │
│                               "tool_use_id","content",         │
│                               "is_error"?}                     │
│                                                               │
│  Message{Role, []Content}  ⇄  Anthropic content 数组           │
│  助手方法: AsConcatText · ToolRequests · WithoutThinking       │
└───────────────────────────────────────────────────────────────┘
```

编解码的核心，节选自 [`agents/s02-message-content-types/content.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s02-message-content-types/content.go)：

```go
// MarshalJSON 只输出属于该块 Type 的字段——这是匹配 Rust enum 变体的 Go 替身。
func (c Content) MarshalJSON() ([]byte, error) {
	switch c.Type {
	case ContentText:
		return json.Marshal(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{c.Type, c.Text})
	case ContentToolUse:
		input := c.Input
		if input == nil {
			input = map[string]interface{}{} // Anthropic 要 {}，不要 null
		}
		return json.Marshal(struct {
			Type  string                 `json:"type"`
			ID    string                 `json:"id"`
			Name  string                 `json:"name"`
			Input map[string]interface{} `json:"input"`
		}{c.Type, c.ID, c.Name, input})
	case ContentToolResult:
		return json.Marshal(struct {
			Type      string      `json:"type"`
			ToolUseID string      `json:"tool_use_id"`
			Content   interface{} `json:"content"` // 线缆键是 "content"，不是 "result"
			IsError   bool        `json:"is_error,omitempty"`
		}{c.Type, c.ToolUseID, c.Result, c.IsError})
	// ... ContentThinking ...
	default:
		return nil, fmt.Errorf("content: cannot marshal unknown type %q", c.Type)
	}
}
```

**四个非显然之处**：

1. **每变体独立结构体，而非共用一个结构体** —— omitempty 规则因变体而异。tool_use 的空 `input` 仍必须序列化成 `{}`（Anthropic 要求是对象），而空的 text 字段必须消失。共享标签的单结构体无法同时表达两者；四个小结构体可以。
2. **线缆键是 `content`，不是 `result`** —— `tool_result.content` 承载工具输出。Go 字段为可读性取名 `Result`，编解码是唯一弥合这两个名字的地方。代码库其他地方都不碰这处差异。
3. **`is_error` 是 Rust 的 `Result` 在线缆上的扁平化** —— goose 把工具失败建模成 `ToolResult<CallToolResult>` 里的 `Err`。Anthropic 线缆没有这种 sum type，于是变成一个扁平的 `is_error: true` 标志，模型读它就知道自己的调用失败了。`NewToolError` 设置它；成功时省略。
4. **未知 `Type` 在两个方向都大声报错** —— 序列化或反序列化一个无已知类型的块会返回错误，而不是悄悄产出半成品块。这是 Go 最接近 Rust 穷尽 `match` 的做法。

## What Changed (vs. s01) / 与 s01 的变化

```diff
-// s01：扁平块，默认序列化，三种隐式类型。
-type ContentBlock struct {
-	Type        string                 `json:"type"`
-	Text        string                 `json:"text,omitempty"`
-	ID          string                 `json:"id,omitempty"`
-	Name        string                 `json:"name,omitempty"`
-	Input       map[string]interface{} `json:"input,omitempty"`
-	ToolUseID   string                 `json:"tool_use_id,omitempty"`
-	ToolContent interface{}            `json:"content,omitempty"`
-	IsError     bool                   `json:"is_error,omitempty"`
-}
+// s02：真正的联合 + 自定义编解码 + thinking 变体。
+type Content struct {
+	Type      string
+	Text      string
+	Thinking  string                 // 新增：一等推理块
+	ID        string
+	Name      string
+	Input     map[string]interface{}
+	ToolUseID string
+	Result    interface{}
+	IsError   bool
+}
+func (c Content) MarshalJSON() ([]byte, error)   { /* 变体分发 */ }
+func (c *Content) UnmarshalJSON(b []byte) error  { /* 变体分发 */ }
```

语义上的转变：s01 的结构体*允许*非法状态（设了 text 的 `tool_use`、被悄悄序列化的未知类型），并依赖所有字段都可选。s02 的编解码让那些状态在线缆上无法表示——并新增 `thinking` 变体，以及流式（s03）与分发（s06）循环要读的 `AsConcatText` / `ToolRequests` / `WithoutThinking` 助手方法。

## Try It / 动手试一试

```bash
cd agents/s02-message-content-types

# 打印导览：人类视图、线缆 JSON、往返检查、错误块。
go run .

# 测试（无网络）：往返、is_error、thinking 过滤、混合数组、
# 未知类型报错，以及对 testdata/expected.txt 的黄金文件校验。
go test -v ./...
```

期望输出形态：

```
== Wire JSON (assistant turn) ==
{
  "role": "assistant",
  "content": [
    { "type": "thinking", "thinking": "..." },
    { "type": "text", "text": "Let me compute that." },
    { "type": "tool_use", "id": "toolu_01", "name": "calculator",
      "input": { "expression": "6 * 7" } }
  ],
  "created": 1700000001
}

== Round-trip check ==
role match:          true
block count match:   true
tool requests:       1
text after filter:   "Let me compute that."
```

tool_use 块是 snake_case，`input` 永远是对象，thinking 块挺过了往返但被 `text after filter`（`WithoutThinking().AsConcatText()`）丢掉。如果你看到的是 `toolRequest` 而不是 `tool_use`，那你看的是 goose 的会话格式，不是线缆格式。

## Upstream Source Reading / 上游源码阅读

在 goose 里内容模型位于 `crates/goose/src/conversation/message.rs`。枚举在 L263-274；它的 `Display` 实现（L276）展示了每个变体；`Message` 在 L750-757；`ToolRequest`/`ToolResponse` 载荷在 L81-92 / L173-184。要注意的一点：枚举上的 `#[serde(rename_all = "camelCase")]` 意味着它把 `ToolRequest` 序列化成 `"toolRequest"`——这是 goose 的*内部*会话格式。Anthropic 线缆转换发生在 provider 层（s03）。我们直接建模线缆格式。（含阅读地图的完整注解版：[`upstream-readings/s02-message-content-types.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s02-message-content-types.rs)。）

```upstream:crates/goose/src/conversation/message.rs#L260-L328
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, ToSchema)]
/// Content passed inside a message, which can be both simple content and tool content
#[serde(tag = "type", rename_all = "camelCase")]  // tag="type" -> 我们的 Content.Type；
pub enum MessageContent {                          // camelCase -> 会话格式，不是线缆
    Text(TextContent),         // -> 我们的 ContentText
    Image(ImageContent),       // 丢弃（base64 + media_type 管道）
    ToolRequest(ToolRequest),  // -> 我们的 ContentToolUse   (L81-92)
    ToolResponse(ToolResponse),// -> 我们的 ContentToolResult (L173-184)
    ToolConfirmationRequest(ToolConfirmationRequest), // 丢弃 -> s07（审批）
    ActionRequired(ActionRequired),                   // 丢弃（UI 征询）
    FrontendToolRequest(FrontendToolRequest),         // 丢弃（UI 执行的工具）
    Thinking(ThinkingContent), // -> 我们的 ContentThinking (L224-227)
    RedactedThinking(RedactedThinkingContent),        // 丢弃（加密 blob）
    SystemNotification(SystemNotificationContent),    // 丢弃（带外通知）
}

impl fmt::Display for MessageContent {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {                       // 穷尽 match = 编译器强制的联合；
            MessageContent::Text(t) => write!(f, "{}", t.text),  // 我们的 AsConcatText
            MessageContent::ToolResponse(r) => write!(           // 故意把 text 单独留出
                f, "[ToolResponse: {}]",
                match &r.tool_result {     // ToolResult = Result<CallToolResult, Error>；
                    Ok(result) => format!("{} content item(s)", result.content.len()),
                    Err(e) => format!("Error: {e}"),  // Err -> 线缆上扁平的 is_error:true
                }
            ),
            MessageContent::Thinking(t) => write!(f, "[Thinking: {}]", t.thinking),
            // ... 被丢弃的六个变体各渲染一个占位符 ...
            _ => write!(f, "[..]"),
        }
    }
}

impl MessageContent {
    pub fn text<S: Into<String>>(text: S) -> Self {  // 每变体一个类型化构造器 ->
        MessageContent::Text(/* RawTextContent { text } */)  // 我们的 NewText / NewToolUse / ...
    }
}
```

**对照阅读要点**：

- **两套序列化，一个模型**：上游的枚举为会话序列化成 camelCase（`toolRequest`）；provider 层转换成 Anthropic 线缆（`tool_use`）。我们直接建模线缆格式来折叠这一步——跳数更少，但你应当知道会话格式存在（这就是为什么 s08 持久化的 JSON 看起来会不同）。
- **`ToolResult` → `is_error`**：上游把工具失败作为 `ToolResponse.tool_result`（L180）里的 Rust `Result` 承载。线缆没有 sum type，于是扁平化为 `is_error`。我们的 `Content.IsError` 就是这次扁平化；`NewToolError` 是那个 `Err` 构造器。
- **十个变体，我们留四个**：丢弃的六个（Image、ToolConfirmationRequest、ActionRequired、FrontendToolRequest、RedactedThinking、SystemNotification）是 UI/权限/流式的关切——各有其章节（审批在 s07）。我们保留的四个是能往返到线缆上的那些。
- **解码时清洗**：上游的 `Message` 用 `deserialize_with = "deserialize_sanitized_content"`（L23-72）来迁移遗留的 `reasoning`→`thinking` 并剥除 Unicode-tag 注入。我们记下这处加固但不实现——一个刻意保留的"正确但不完整"的简化。
- **构造器优先于裸结构体**：上游给每个变体一个类型化构造器（`MessageContent::text`，L319），让调用方绝不会手搓出字段集错误的结构体。我们的 `NewText`/`NewToolUse`/… 是同样的护栏——联合安全活在这里，因为 Go 无法在类型层面强制它。

**想读更多**：从枚举（message.rs L263）入手 → 它的 `Display`（L276）看遍每个变体 → `Message`（L750）及其 `with_text`/`with_tool_request` 构建器（L824+）。然后跟着 `conversation/mod.rs` 的 `push()`（delta 合并）进入 s03 的流式，跟着 `MessageMetadata`（L662）进入 s09 的压缩可见性标志。这条线就是 s02 → s03 → s09 的真实代码地图。

---

**下一节预告**：s03 把本节的 `Content` 块进一步演化——泛化 `Provider` 接口并加入真正的流式，把一串 delta 变成一条拼装好的 `Message`，并最终完成本章绕开的 camelCase→线缆 转换。
