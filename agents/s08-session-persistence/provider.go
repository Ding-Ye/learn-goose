// Package main implements s08 of the learn-goose curriculum: session
// persistence. A long-lived agent must survive process restarts — its
// conversation, its token tally, and a little metadata have to land on disk and
// come back exactly. This file holds the *data* half of that story: the canonical
// Message/Content types (the same shape s02 marshals to the Anthropic wire) plus
// the Session record that wraps a conversation. session.go holds the *storage*
// half (SessionManager).
//
// Upstream goose stores all of this in SQLite (crates/goose/src/session/
// session_manager.rs). We deliberately use one JSON file per session plus an
// in-memory header index instead: it is dependency-free (stdlib only), the tests
// need no database, and it still teaches the load-bearing ideas — a schema
// version for migrations, and header-only listing that never reads the messages.
package main

// Role is the author of a message. Anthropic only knows "user" and "assistant";
// the system prompt travels in a separate top-level field, not as a role.
// Mirrors goose's Role (an rmcp re-export used at message.rs L752).
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Content kind discriminants — the values that land in the JSON "type" field.
// goose's enum carries ten variants (message.rs L263-274); we re-declare the
// four that round-trip cleanly onto the Anthropic wire, exactly as s02 does.
const (
	ContentText       = "text"
	ContentToolUse    = "tool_use"
	ContentToolResult = "tool_result"
	ContentThinking   = "thinking"
)

// Content is one item inside a Message: a tagged union keyed on Type. This is the
// same struct s02 defines; s08 only needs to *carry* it through (de)serialization,
// so we keep the plain struct tags rather than re-deriving s02's custom codec —
// the field names already match the Anthropic wire shape.
type Content struct {
	Type string `json:"type"`

	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`

	ID    string                 `json:"id,omitempty"`
	Name  string                 `json:"name,omitempty"`
	Input map[string]interface{} `json:"input,omitempty"`

	ToolUseID string      `json:"tool_use_id,omitempty"`
	Result    interface{} `json:"content,omitempty"`
	IsError   bool        `json:"is_error,omitempty"`
}

// Message is one turn: a role plus a list of typed content blocks, with an
// optional creation timestamp. Mirrors goose's Message (message.rs L750-757);
// we drop the id/metadata fields that the persistence layer does not need.
type Message struct {
	Role    Role      `json:"role"`
	Content []Content `json:"content"`
	Created int64     `json:"created,omitempty"`
}

// --- Message constructors (a minimal subset of s02's builders) ---

// UserText builds a one-block user message.
func UserText(text string) Message {
	return Message{Role: RoleUser, Content: []Content{{Type: ContentText, Text: text}}}
}

// AssistantText builds a one-block assistant message.
func AssistantText(text string) Message {
	return Message{Role: RoleAssistant, Content: []Content{{Type: ContentText, Text: text}}}
}

// AsConcatText joins every text block in the message with spaces — enough for the
// header-listing demo to show a one-line preview without re-implementing s02.
func (m Message) AsConcatText() string {
	out := ""
	for _, c := range m.Content {
		if c.Type == ContentText {
			if out != "" {
				out += " "
			}
			out += c.Text
		}
	}
	return out
}
