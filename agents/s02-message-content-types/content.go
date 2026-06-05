// Package main implements s02 of the learn-goose curriculum: the message and
// content type system. It mirrors goose's MessageContent tagged union
// (crates/goose/src/conversation/message.rs L263-274) but serializes to the
// Anthropic /v1/messages wire shape so the bytes we emit can be POSTed to a
// real provider in s03.
//
// The interesting tension this chapter teaches: goose stores TWO serializations
// of the same data. Its on-disk/session format uses camelCase, internally
// tagged variants ("toolRequest", "toolResponse", nested status/value). The
// provider wire it ultimately sends uses snake_case, flat variants ("tool_use",
// "tool_result"). We model the wire shape directly and keep all the variant
// dispatch in one place (Content.MarshalJSON / UnmarshalJSON) so the rest of the
// agent never branches on Type by hand.
package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Role is the author of a message. Anthropic only knows "user" and "assistant";
// the system prompt travels in a separate top-level field, not as a role.
// Mirrors goose's Role (an rmcp re-export used at message.rs L752).
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Content kind discriminants. These are the values that land in the JSON "type"
// field. goose's enum carries ten variants (Text/Image/ToolRequest/ToolResponse/
// ToolConfirmationRequest/ActionRequired/FrontendToolRequest/Thinking/
// RedactedThinking/SystemNotification at message.rs L263-274). We teach the four
// that round-trip cleanly onto the Anthropic wire — the rest are goose-internal
// UI/permission plumbing covered in later chapters (s07 for confirmations).
const (
	ContentText       = "text"        // plain assistant or user prose
	ContentToolUse    = "tool_use"    // assistant -> "run tool Name with Input"
	ContentToolResult = "tool_result" // user -> "here is the output for ToolUseID"
	ContentThinking   = "thinking"    // extended-reasoning block (Claude 3.7+)
)

// Content is one item inside a Message. It is a *tagged union*: exactly one set
// of fields is meaningful depending on Type. Rust expresses this as an enum with
// per-variant payload structs; Go has no sum type, so we use a single struct and
// lean on Type + custom (Un)marshalling to enforce the discipline that only the
// fields belonging to a variant are ever populated.
//
// We keep the struct fields exported (not behind an interface) because s01
// already used a flat block and every later session re-declares this small type
// — a struct is the lowest-friction copy source. The union safety lives in the
// constructors below and the marshalling, not in the type system.
type Content struct {
	Type string

	// text / thinking blocks
	Text     string // Type == ContentText
	Thinking string // Type == ContentThinking

	// tool_use block (assistant asks to run a tool)
	ID    string                 // tool call id, e.g. "toolu_01..."
	Name  string                 // tool name
	Input map[string]interface{} // tool arguments

	// tool_result block (user returns a tool's output)
	ToolUseID string      // the ID this result answers
	Result    interface{} // the tool output (string, or Anthropic content array)
	IsError   bool        // true when the tool failed
}

// --- Constructors (mirror goose's MessageContent::text / tool_request / etc.) ---

// NewText builds a text content block.
func NewText(text string) Content { return Content{Type: ContentText, Text: text} }

// NewThinking builds an extended-reasoning block. goose models this as a
// first-class variant (ThinkingContent at message.rs L224) rather than scanning
// for <think> tags in the text stream; we keep that decision.
func NewThinking(thinking string) Content {
	return Content{Type: ContentThinking, Thinking: thinking}
}

// NewToolUse builds an assistant tool-call request. Equivalent to goose's
// ToolRequest (message.rs L81-92), minus the provider metadata / _meta side
// channels that only matter once a real provider and ACP layer are involved.
func NewToolUse(id, name string, input map[string]interface{}) Content {
	if input == nil {
		input = map[string]interface{}{}
	}
	return Content{Type: ContentToolUse, ID: id, Name: name, Input: input}
}

// NewToolResult builds a successful tool result keyed to a prior tool_use ID.
// Equivalent to goose's ToolResponse (message.rs L173-184) carrying an Ok value.
func NewToolResult(toolUseID string, result interface{}) Content {
	return Content{Type: ContentToolResult, ToolUseID: toolUseID, Result: result}
}

// NewToolError builds a failed tool result. On the Anthropic wire this is the
// same tool_result block with is_error:true — the model reads that flag to know
// its tool call failed. goose instead carries an Err in ToolResult<CallToolResult>
// (message.rs L180); is_error is how that maps onto the wire.
func NewToolError(toolUseID string, message string) Content {
	return Content{Type: ContentToolResult, ToolUseID: toolUseID, Result: message, IsError: true}
}

// --- Custom JSON: encode to / decode from the Anthropic wire shape ---

// wireContent is the *decode* layout — a superset of every variant's fields,
// used only by UnmarshalJSON to read any block and route its fields home.
// Encoding uses per-variant structs (below) instead, because omitempty rules
// differ by variant: an empty tool_use input must still serialize as `{}`,
// whereas an empty text field must vanish. One shared struct can't express both.
type wireContent struct {
	Type string `json:"type"`

	Text     string `json:"text"`
	Thinking string `json:"thinking"`

	ID    string                 `json:"id"`
	Name  string                 `json:"name"`
	Input map[string]interface{} `json:"input"`

	ToolUseID string      `json:"tool_use_id"`
	Content   interface{} `json:"content"` // note: wire key is "content", not "result"
	IsError   bool        `json:"is_error"`
}

// MarshalJSON emits only the fields that belong to the block's Type, each with
// the omitempty rule that variant needs. This is the Go stand-in for matching on
// a Rust enum variant: instead of the compiler guaranteeing a tool_use never
// carries Text, the marshaller refuses to write it. An unknown Type is a
// programming error, so we surface it loudly rather than emit a half-formed block.
func (c Content) MarshalJSON() ([]byte, error) {
	switch c.Type {
	case ContentText:
		return json.Marshal(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{c.Type, c.Text})
	case ContentThinking:
		return json.Marshal(struct {
			Type     string `json:"type"`
			Thinking string `json:"thinking"`
		}{c.Type, c.Thinking})
	case ContentToolUse:
		input := c.Input
		if input == nil {
			// Anthropic requires an object for input, even when empty. No
			// omitempty here, so an empty map serializes as `{}` rather than
			// being dropped.
			input = map[string]interface{}{}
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
	default:
		return nil, fmt.Errorf("content: cannot marshal unknown type %q", c.Type)
	}
}

// UnmarshalJSON reads the wire shape back into the union, routing each wire field
// to its canonical home (notably wire "content" -> Result). Decoding the type
// first and then dispatching keeps the field-routing rules in exactly one place,
// the mirror image of MarshalJSON.
func (c *Content) UnmarshalJSON(data []byte) error {
	var w wireContent
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.Type == "" {
		return fmt.Errorf("content: missing discriminant \"type\"")
	}
	*c = Content{Type: w.Type}
	switch w.Type {
	case ContentText:
		c.Text = w.Text
	case ContentThinking:
		c.Thinking = w.Thinking
	case ContentToolUse:
		c.ID = w.ID
		c.Name = w.Name
		c.Input = w.Input
	case ContentToolResult:
		c.ToolUseID = w.ToolUseID
		c.Result = w.Content
		c.IsError = w.IsError
	default:
		return fmt.Errorf("content: unknown type %q", w.Type)
	}
	return nil
}

// Message is a single conversational turn. Mirrors goose's Message
// (message.rs L750-757) reduced to the fields that survive onto the Anthropic
// wire: role, the content list, and a created timestamp. goose's id and rich
// MessageMetadata (visibility, inference) arrive in s08 (persistence) and s09
// (compaction visibility flags) where they earn their keep.
type Message struct {
	Role    Role      `json:"role"`
	Content []Content `json:"content"`
	Created int64     `json:"created,omitempty"`
}

// --- Message builders (mirror goose's Message::user().with_text(...) chaining) ---

// UserMessage starts a user-authored message.
func UserMessage() Message { return Message{Role: RoleUser} }

// AssistantMessage starts an assistant-authored message.
func AssistantMessage() Message { return Message{Role: RoleAssistant} }

// WithContent appends any content block, returning the message for chaining.
// Equivalent to goose's Message::with_content (message.rs L818).
func (m Message) WithContent(c Content) Message {
	m.Content = append(m.Content, c)
	return m
}

// WithText is sugar for appending a text block (goose's with_text, L824).
func (m Message) WithText(text string) Message { return m.WithContent(NewText(text)) }

// WithToolUse appends an assistant tool-call (goose's with_tool_request, L843).
func (m Message) WithToolUse(id, name string, input map[string]interface{}) Message {
	return m.WithContent(NewToolUse(id, name, input))
}

// WithToolResult appends a tool result (goose's with_tool_response).
func (m Message) WithToolResult(toolUseID string, result interface{}) Message {
	return m.WithContent(NewToolResult(toolUseID, result))
}

// WithCreated stamps the message and returns it for chaining.
func (m Message) WithCreated(ts int64) Message {
	m.Created = ts
	return m
}

// --- Query helpers over the content list ---

// AsConcatText joins every text block with newlines, skipping tool and thinking
// blocks. This is what you show a human or feed to a logger. Mirrors the spirit
// of goose's Display impl (message.rs L276) which renders each variant, but here
// we deliberately drop non-text so the result is clean prose.
func (m Message) AsConcatText() string {
	var parts []string
	for _, c := range m.Content {
		if c.Type == ContentText {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// ToolRequests returns every tool_use block in order. The agent loop (s01, s06)
// drives off exactly this slice: empty means "the model is done", non-empty
// means "run these and loop". Mirrors the filtering goose does when it walks a
// message looking for ToolRequest variants.
func (m Message) ToolRequests() []Content {
	var out []Content
	for _, c := range m.Content {
		if c.Type == ContentToolUse {
			out = append(out, c)
		}
	}
	return out
}

// WithoutThinking returns a copy of the message with thinking blocks removed.
// Thinking is private reasoning: useful to keep on the assistant turn for the
// provider's cache, but filtered before display or before re-sending to a
// provider that rejects unknown blocks. goose handles visibility with audience
// metadata (message.rs L330 filter_for_audience); here a type filter is enough.
func (m Message) WithoutThinking() Message {
	out := Message{Role: m.Role, Created: m.Created}
	for _, c := range m.Content {
		if c.Type != ContentThinking {
			out.Content = append(out.Content, c)
		}
	}
	return out
}
