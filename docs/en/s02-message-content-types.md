---
title: "s02 · Message & content types"
chapter: 02
slug: s02-message-content-types
est_read_min: 11
---

# s02 · Message & content types

> What this teaches: goose's `MessageContent` tagged union — text, thinking, tool_use, tool_result as first-class variants — and the custom JSON codec that round-trips it losslessly to the Anthropic wire shape. It gets its own chapter because every later mechanism (streaming, dispatch, persistence, compaction) is written against this one data contract.

---

## Problem

s01 got an agent looping, but it leaned on a deliberately thin `ContentBlock`: a flat struct with three implicit types and Go's default struct marshalling. That was enough to send a tool call and read a tool result, but it papers over the real shape of an LLM turn. A single assistant message can *think*, *talk*, and *request several tools* at once; the tool results then come back as content blocks on the next user turn. Treating a message as a string — or as a struct that happens to have a few optional fields — loses that structure the moment the conversation gets interesting.

The specific pain: we need a content model that (1) enumerates the real variants, (2) refuses to mix their fields, and (3) serializes to *exactly* the bytes a provider expects, because s03 is going to POST these straight to `/v1/messages`. And it has to do all that in Go, which has no sum type to lean on.

## Solution

Model a message as a **list of typed content blocks**, and make the type the load-bearing field. Rust expresses this as an `enum MessageContent` where the compiler guarantees a `tool_use` variant never carries stray text. Go has no enum-with-payload, so we use one `Content` struct + a `Type` discriminant and push the safety into a custom `MarshalJSON`/`UnmarshalJSON`: each variant emits and reads only its own fields, and an unknown `Type` is a hard error in both directions.

Three key decisions:

1. **One struct, not an interface.** Every later session re-declares this small type, and a flat struct is the lowest-friction copy source. The union *discipline* lives in the constructors and the codec, not in the type system.
2. **Target the Anthropic wire shape, not goose's session format.** goose keeps two serializations of the same data; we model the one s03 will send (`tool_use`/`tool_result`, flat, snake_case), so the bytes are network-ready.
3. **Thinking is a first-class variant**, not a `<think>` tag scanned out of the text stream — the same call goose makes.

## How It Works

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
│  Message{Role, []Content}  ⇄  Anthropic content array          │
│  helpers: AsConcatText · ToolRequests · WithoutThinking        │
└───────────────────────────────────────────────────────────────┘
```

The core of the codec, excerpted from [`agents/s02-message-content-types/content.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s02-message-content-types/content.go):

```go
// MarshalJSON emits only the fields that belong to the block's Type — the Go
// stand-in for matching on a Rust enum variant.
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
			input = map[string]interface{}{} // Anthropic needs {}, not null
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
			Content   interface{} `json:"content"` // wire key is "content", not "result"
			IsError   bool        `json:"is_error,omitempty"`
		}{c.Type, c.ToolUseID, c.Result, c.IsError})
	// ... ContentThinking ...
	default:
		return nil, fmt.Errorf("content: cannot marshal unknown type %q", c.Type)
	}
}
```

**Four non-obvious points**:

1. **Per-variant structs, not one shared struct** — the omitempty rules differ by variant. A tool_use's empty `input` must still serialize as `{}` (Anthropic requires an object), while an empty text field must vanish. One struct with shared tags can't express both; four small structs can.
2. **The wire key is `content`, not `result`** — `tool_result.content` carries the tool's output. The Go field is named `Result` for readability, and the codec is the only place that bridges the two names. Nothing else in the codebase touches the discrepancy.
3. **`is_error` is how Rust's `Result` flattens onto the wire** — goose models tool failure as an `Err` inside `ToolResult<CallToolResult>`. The Anthropic wire has no such sum type, so it becomes a flat `is_error: true` flag that the model reads to know its call failed. `NewToolError` sets it; success omits it.
4. **Unknown `Type` fails loudly, both directions** — marshalling or unmarshalling a block with no known type returns an error rather than silently producing a half-formed block. That's the closest Go gets to Rust's exhaustive `match`.

## What Changed (vs. s01)

```diff
-// s01: a flat block, default marshalling, three implicit types.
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
+// s02: a real union with a custom codec + a thinking variant.
+type Content struct {
+	Type      string
+	Text      string
+	Thinking  string                 // NEW: first-class reasoning block
+	ID        string
+	Name      string
+	Input     map[string]interface{}
+	ToolUseID string
+	Result    interface{}
+	IsError   bool
+}
+func (c Content) MarshalJSON() ([]byte, error)   { /* variant dispatch */ }
+func (c *Content) UnmarshalJSON(b []byte) error  { /* variant dispatch */ }
```

The semantic shift: s01's struct *allowed* invalid states (a `tool_use` with text set, an unknown type silently serialized) and relied on every field being optional. s02's codec makes those states unrepresentable on the wire — and adds the `thinking` variant plus the `AsConcatText` / `ToolRequests` / `WithoutThinking` helpers that the streaming (s03) and dispatch (s06) loops read.

## Try It

```bash
cd agents/s02-message-content-types

# Print the guided tour: human view, wire JSON, round-trip check, error block.
go run .

# Tests (no network): round-trips, is_error, thinking filter, mixed array,
# unknown-type errors, and a golden-file check against testdata/expected.txt.
go test -v ./...
```

Expected output shape:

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

The tool_use block is snake_case, `input` is always an object, and the thinking block survives the round-trip but is dropped by `text after filter` (`WithoutThinking().AsConcatText()`). If you see `toolRequest` instead of `tool_use`, you're looking at goose's session format, not the wire.

## Upstream Source Reading

In goose the content model lives in `crates/goose/src/conversation/message.rs`. The enum is at L263-274; its `Display` impl (L276) shows every variant; `Message` is at L750-757; the `ToolRequest`/`ToolResponse` payloads are at L81-92 / L173-184. The one thing to notice: the enum's `#[serde(rename_all = "camelCase")]` means it serializes `ToolRequest` as `"toolRequest"` — goose's *internal* session format. The Anthropic wire conversion happens in the provider layer (s03). We model the wire directly. (Full annotated version, including the reading map: [`upstream-readings/s02-message-content-types.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s02-message-content-types.rs).)

```upstream:crates/goose/src/conversation/message.rs#L260-L328
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, ToSchema)]
/// Content passed inside a message, which can be both simple content and tool content
#[serde(tag = "type", rename_all = "camelCase")]  // tag="type" -> our Content.Type;
pub enum MessageContent {                          // camelCase -> session format, NOT wire
    Text(TextContent),         // -> our ContentText
    Image(ImageContent),       // dropped (base64 + media_type plumbing)
    ToolRequest(ToolRequest),  // -> our ContentToolUse   (L81-92)
    ToolResponse(ToolResponse),// -> our ContentToolResult (L173-184)
    ToolConfirmationRequest(ToolConfirmationRequest), // dropped -> s07 (approval)
    ActionRequired(ActionRequired),                   // dropped (UI elicitation)
    FrontendToolRequest(FrontendToolRequest),         // dropped (UI-executed tools)
    Thinking(ThinkingContent), // -> our ContentThinking (L224-227)
    RedactedThinking(RedactedThinkingContent),        // dropped (encrypted blob)
    SystemNotification(SystemNotificationContent),    // dropped (out-of-band notices)
}

impl fmt::Display for MessageContent {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {                       // exhaustive match = compiler-enforced union;
            MessageContent::Text(t) => write!(f, "{}", t.text),  // our AsConcatText keeps
            MessageContent::ToolResponse(r) => write!(           // text separate on purpose
                f, "[ToolResponse: {}]",
                match &r.tool_result {     // ToolResult = Result<CallToolResult, Error>;
                    Ok(result) => format!("{} content item(s)", result.content.len()),
                    Err(e) => format!("Error: {e}"),  // Err -> flat is_error:true on the wire
                }
            ),
            MessageContent::Thinking(t) => write!(f, "[Thinking: {}]", t.thinking),
            // ... the six dropped variants each render a placeholder ...
            _ => write!(f, "[..]"),
        }
    }
}

impl MessageContent {
    pub fn text<S: Into<String>>(text: S) -> Self {  // typed ctor per variant ->
        MessageContent::Text(/* RawTextContent { text } */)  // our NewText / NewToolUse / ...
    }
}
```

**Reading notes**:

- **Two serializations, one model**: upstream's enum serializes camelCase (`toolRequest`) for sessions; the provider layer converts to the Anthropic wire (`tool_use`). We collapse that by modeling the wire shape directly — fewer hops, but you should know the session format exists (it's why s08's persisted JSON will look different).
- **`ToolResult` → `is_error`**: upstream carries tool failure as a Rust `Result` inside `ToolResponse.tool_result` (L180). The wire has no sum type, so it flattens to `is_error`. Our `Content.IsError` is that flattening; `NewToolError` is the `Err` constructor.
- **Ten variants, we keep four**: the six we drop (Image, ToolConfirmationRequest, ActionRequired, FrontendToolRequest, RedactedThinking, SystemNotification) are UI/permission/streaming concerns — each gets its chapter (confirmations in s07). The four we keep are the ones that round-trip onto the wire.
- **Sanitization on decode**: upstream's `Message` uses `deserialize_with = "deserialize_sanitized_content"` (L23-72) to migrate legacy `reasoning`→`thinking` and strip Unicode-tag injection. We note this hardening but don't implement it — a deliberately "correct but incomplete" simplification.
- **Constructors over raw structs**: upstream gives every variant a typed constructor (`MessageContent::text`, L319) so callers never hand-assemble a struct with the wrong field set. Our `NewText`/`NewToolUse`/… are the same guardrail — the union safety lives here, since Go can't enforce it at the type level.

**Read further**: start at the enum (message.rs L263) → its `Display` (L276) to see every variant → `Message` (L750) and its `with_text`/`with_tool_request` builders (L824+). Then follow `conversation/mod.rs`'s `push()` (delta merging) into s03's streaming, and `MessageMetadata` (L662) into s09's compaction-visibility flags. That trace is the real-source map for s02 → s03 → s09.

---

**Next**: s03 evolves this chapter's `Content` blocks further by generalizing the `Provider` interface and adding real streaming — turning a stream of deltas into one assembled `Message`, and finally performing the camelCase→wire conversion this chapter sidestepped.
