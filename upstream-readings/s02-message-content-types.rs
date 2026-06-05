// Source: crates/goose/src/conversation/message.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalink:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/conversation/message.rs#L260-L328
//
// This is goose's content tagged union and how it renders. Our Go `Content`
// (agents/s02-message-content-types/content.go) collapses the ten Rust enum
// variants to one struct + a `Type` discriminant, keeping four that round-trip
// onto the Anthropic wire (text / tool_use / tool_result / thinking) and pushing
// the variant safety into custom Marshal/Unmarshal instead of the type system.
//
// ----------------------------------------------------------------------------
// message.rs L260-L328 — the enum, its Display, and the first constructor.

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, ToSchema)]
/// Content passed inside a message, which can be both simple content and tool content
// >>> THE TAG. `tag = "type"` means each variant serializes as a JSON object
// >>> with a "type" field — exactly our Content.Type discriminant. BUT note
// >>> `rename_all = "camelCase"`: this enum serializes ToolRequest as
// >>> "toolRequest", NOT the Anthropic "tool_use". This is goose's *internal*
// >>> session format. The Anthropic wire conversion happens elsewhere (in the
// >>> provider layer, s03). We model the wire shape directly, so our Marshal
// >>> emits "tool_use"/"tool_result" — that's the one real divergence to notice.
#[serde(tag = "type", rename_all = "camelCase")]
pub enum MessageContent {
    Text(TextContent),         // >>> -> our ContentText
    Image(ImageContent),       // >>> dropped: images need base64 + media_type plumbing (later)
    ToolRequest(ToolRequest),  // >>> -> our ContentToolUse (see L81-92 below)
    ToolResponse(ToolResponse),// >>> -> our ContentToolResult (see L173-184 below)
    ToolConfirmationRequest(ToolConfirmationRequest), // >>> dropped: s07 (approval) territory
    ActionRequired(ActionRequired),                   // >>> dropped: UI elicitation plumbing
    FrontendToolRequest(FrontendToolRequest),         // >>> dropped: UI-executed tools
    Thinking(ThinkingContent), // >>> -> our ContentThinking (see L224-227 below)
    RedactedThinking(RedactedThinkingContent),        // >>> dropped: encrypted reasoning blob
    SystemNotification(SystemNotificationContent),    // >>> dropped: out-of-band UI notices
}

// >>> Display renders each variant for humans/logs. Our equivalent is split:
// >>> AsConcatText() (text only) for clean prose, and the per-variant printing
// >>> in main.go's demo. goose renders EVERY variant; we deliberately keep text
// >>> separate so AsConcatText never leaks "[ToolRequest: ...]" into a prompt.
impl fmt::Display for MessageContent {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            MessageContent::Text(t) => write!(f, "{}", t.text),
            MessageContent::Image(i) => write!(f, "[Image: {}]", i.mime_type),
            MessageContent::ToolRequest(r) => {
                write!(f, "[ToolRequest: {}]", r.to_readable_string())
            }
            MessageContent::ToolResponse(r) => write!(
                f,
                "[ToolResponse: {}]",
                match &r.tool_result {
                    // >>> ToolResult is Rust's Result<CallToolResult, Error>. The
                    // >>> Ok/Err split is how goose tracks tool failure. On the
                    // >>> Anthropic wire that becomes a flat `is_error: true` flag
                    // >>> — exactly our Content.IsError (NewToolError sets it).
                    Ok(result) => format!("{} content item(s)", result.content.len()),
                    Err(e) => format!("Error: {e}"),
                }
            ),
            // >>> The next six arms are the variants we dropped — each is a UI or
            // >>> permission concern that earns its own chapter, not a wire block.
            MessageContent::ToolConfirmationRequest(r) => {
                write!(f, "[ToolConfirmationRequest: {}]", r.tool_name)
            }
            MessageContent::ActionRequired(_a) => write!(f, "[ActionRequired]"),
            MessageContent::FrontendToolRequest(r) => match &r.tool_call {
                Ok(tool_call) => write!(f, "[FrontendToolRequest: {}]", tool_call.name),
                Err(e) => write!(f, "[FrontendToolRequest: Error: {}]", e),
            },
            MessageContent::Thinking(t) => write!(f, "[Thinking: {}]", t.thinking),
            MessageContent::RedactedThinking(_r) => write!(f, "[RedactedThinking]"),
            MessageContent::SystemNotification(r) => write!(f, "[SystemNotification: {}]", r.msg),
        }
    }
}

impl MessageContent {
    // >>> A typed constructor per variant. Our Go mirror: NewText / NewToolUse /
    // >>> NewToolResult / NewThinking. They exist so callers never hand-build the
    // >>> struct and accidentally populate the wrong field for the Type.
    pub fn text<S: Into<String>>(text: S) -> Self {
        MessageContent::Text(RawTextContent { text: text.into(), meta: None }.no_annotation())
    }
    // (Image/ToolRequest/Thinking/... constructors follow at L330+.)
}

// ----------------------------------------------------------------------------
// message.rs L81-92 — ToolRequest, the payload behind our ContentToolUse.
// >>> `tool_call` is a ToolResult (Ok = the call, Err = a parse failure). The
// >>> metadata / _meta fields are provider + ACP side channels we drop entirely.
//
//     pub struct ToolRequest {
//         pub id: String,                                    // >>> -> Content.ID
//         #[serde(with = "tool_result_serde")]
//         pub tool_call: ToolResult<CallToolRequestParams>,  // >>> name+args -> Content.Name/Input
//         pub metadata: Option<ProviderMetadata>,            // >>> dropped
//         #[serde(rename = "_meta")]
//         pub tool_meta: Option<serde_json::Value>,          // >>> dropped (title/chain summary)
//     }
//
// message.rs L173-184 — ToolResponse, the payload behind our ContentToolResult.
//
//     pub struct ToolResponse {
//         pub id: String,                                    // >>> -> Content.ToolUseID
//         #[serde(with = "tool_result_serde::call_tool_result")]
//         pub tool_result: ToolResult<CallToolResult>,       // >>> Ok value -> Result; Err -> IsError
//         pub metadata: Option<ProviderMetadata>,            // >>> dropped
//     }
//
// message.rs L224-227 — ThinkingContent, behind our ContentThinking.
// >>> We keep `thinking` but drop `signature` (an Anthropic cache token we don't
// >>> round-trip yet). Thinking as a first-class block — not a <think> tag in the
// >>> text stream — is a deliberate goose design we copy.
//
//     pub struct ThinkingContent {
//         pub thinking: String,                              // >>> -> Content.Thinking
//         pub signature: String,                             // >>> dropped
//     }
//
// message.rs L750-757 — Message, the container our Go Message mirrors.
// >>> `deserialize_sanitized_content` (L23-72) migrates legacy variants
// >>> ("reasoning" -> "thinking") and strips Unicode-tag injection on decode —
// >>> a real-world hardening step we note but don't implement. We keep role,
// >>> content, created; id + MessageMetadata arrive in s08/s09.
//
//     pub struct Message {
//         pub id: Option<String>,                            // >>> dropped until s08
//         pub role: Role,                                    // >>> -> Message.Role
//         pub created: i64,                                  // >>> -> Message.Created
//         #[serde(deserialize_with = "deserialize_sanitized_content")]
//         pub content: Vec<MessageContent>,                  // >>> -> Message.Content
//         pub metadata: MessageMetadata,                     // >>> dropped until s08/s09
//     }

// ============================================================================
// Reading map — follow these to see where the data flows next:
//
//   crates/goose/src/conversation/message.rs
//     L23-72   deserialize_sanitized_content   -> legacy migration + injection guard
//     L81-92   ToolRequest                     -> s02 ContentToolUse (THIS FILE)
//     L173-184 ToolResponse                    -> s02 ContentToolResult (THIS FILE)
//     L224-227 ThinkingContent                 -> s02 ContentThinking (THIS FILE)
//     L263-274 enum MessageContent             -> s02 Content union (THIS FILE)
//     L750-757 struct Message                  -> s02 Message (THIS FILE)
//     L662     MessageMetadata (visibility)    -> s09 compaction visibility flags
//
//   crates/goose/src/conversation/mod.rs   push()/merge deltas   -> s03 stream aggregation
//   crates/goose/src/providers/base.rs     trait Provider        -> s03 (camelCase -> wire)
//
// Start at the enum (L263), read its Display (L276) to see every variant, then
// jump to Message (L750) and its with_text/with_tool_request builders (L824+).
// That trio is the data contract the whole agent loop is written against.
// ============================================================================
