// Package main (s09) is a self-contained chapter of learn-goose. It teaches
// context compaction: when a conversation grows past ~80% of the model's context
// window, goose asks the provider to summarize the old messages into one block,
// then hides the originals from the model while keeping them visible to the user.
//
// This file carries the canonical shared types (re-declared per chapter — no
// cross-session imports) plus a fakeProvider whose Complete returns a summary, so
// compaction is exercised entirely offline.
//
// Upstream anchor: crates/goose/src/context_mgmt/mod.rs L19 (the threshold),
// L65-182 (`compact_messages`), L185-230 (`check_if_compaction_needed`).
package main

import (
	"context"
	"errors"
	"strings"
)

// Role is the author of a message. Anthropic alternates user / assistant.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Content is one block inside a message — Anthropic's wire format is a tagged
// union over Type, and the JSON encoder leans on `omitempty` to suppress fields
// that don't apply to a given block kind. This mirrors goose's MessageContent
// (crates/goose/src/conversation/message.rs L263-274). Compaction only needs to
// tell text apart from tool_use / tool_result, so the rest is here for shape.
type Content struct {
	Type string `json:"type"` // "text" | "tool_use" | "tool_result" | "thinking"

	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`

	ID    string                 `json:"id,omitempty"`
	Name  string                 `json:"name,omitempty"`
	Input map[string]interface{} `json:"input,omitempty"`

	ToolUseID string      `json:"tool_use_id,omitempty"`
	Result    interface{} `json:"content,omitempty"`
	IsError   bool        `json:"is_error,omitempty"`
}

// MessageMetadata carries the visibility flags that make compaction work. goose's
// real MessageMetadata (crates/goose/src/conversation/message.rs L662-720) tracks
// more (inference data, timestamps), but the two booleans below are the load-
// bearing part: after compaction the original messages stay UserVisible (the UI
// still shows the full history) but become NOT AgentVisible (the model no longer
// sees them), while the summary is the reverse.
type MessageMetadata struct {
	UserVisible  bool `json:"user_visible"`
	AgentVisible bool `json:"agent_visible"`
}

// visible is the default: both the user and the agent see the message. New
// messages start here (goose's MessageMetadata::default, both flags true).
func visible() MessageMetadata { return MessageMetadata{UserVisible: true, AgentVisible: true} }

// agentOnly marks the summary + continuation messages: the model reads them, the
// user never sees them (goose MessageMetadata::agent_only, L152/L164/L525).
func agentOnly() MessageMetadata { return MessageMetadata{UserVisible: false, AgentVisible: true} }

// withAgentInvisible flips an existing message to user-only: the UI keeps it, the
// model stops seeing it. This is what hides the pre-compaction history from the
// agent (goose `with_agent_invisible`, used in compact_messages L147).
func (m MessageMetadata) withAgentInvisible() MessageMetadata {
	m.AgentVisible = false
	return m
}

// Message is a single conversation turn: a role, an ordered list of blocks, and
// the visibility metadata compaction toggles.
type Message struct {
	Role     Role            `json:"role"`
	Content  []Content       `json:"content"`
	Created  int64           `json:"created,omitempty"`
	Metadata MessageMetadata `json:"metadata"`
}

// isAgentVisible reports whether the model should see this message. The token
// estimator and the summarizer both filter on this (goose `is_agent_visible`).
func (m Message) isAgentVisible() bool { return m.Metadata.AgentVisible }

// hasTextOnly reports a message that is pure text — no tool_use / tool_result.
// compact_messages preserves the most recent such USER message so the model still
// has the live question after summarizing everything else (goose `has_text_only`,
// mod.rs L75-87).
func (m Message) hasTextOnly() bool {
	hasText, hasTool := false, false
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			hasText = true
		case "tool_use", "tool_result":
			hasTool = true
		}
	}
	return hasText && !hasTool
}

// withMetadata returns a copy of the message with new metadata (value receiver,
// so callers never mutate the original — matching goose's `with_metadata` on an
// owned clone).
func (m Message) withMetadata(md MessageMetadata) Message {
	m.Metadata = md
	return m
}

// userText builds a plain user message with default (fully visible) metadata.
func userText(text string) Message {
	return Message{Role: RoleUser, Content: []Content{{Type: "text", Text: text}}, Metadata: visible()}
}

// assistantText builds a plain assistant message with default metadata.
func assistantText(text string) Message {
	return Message{Role: RoleAssistant, Content: []Content{{Type: "text", Text: text}}, Metadata: visible()}
}

// ToolSchema describes a tool to the model.
type ToolSchema struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

// Usage tracks token counts returned by a provider call. compactMessages threads
// the summarization's own usage back out so a caller can bill it.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// StreamChunk is one event off a provider's stream (kept for interface parity
// with s03; compaction uses only Complete).
type StreamChunk struct {
	Type  string   `json:"type"`
	Text  string   `json:"text,omitempty"`
	Tool  *Content `json:"tool,omitempty"`
	Usage *Usage   `json:"usage,omitempty"`
	Err   error    `json:"-"`
}

// Provider abstracts an LLM backend. This is the same interface s03 builds; here
// compaction needs exactly ONE method — Complete — to turn a pile of messages
// into a summary. goose calls `complete_fast` (a cheaper-model variant); we use
// the single Complete.
type Provider interface {
	Name() string
	StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error)
	Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error)
}

// ============================================================================
// fakeProvider — an offline Provider whose Complete returns a deterministic
// summary. It stands in for goose's MockProvider in the compaction tests and
// powers the CLI's offline demo. The summarizer prompt arrives as `system`; the
// fake echoes a fixed summary plus a count of how many messages it was asked to
// fold, so tests can assert it was actually invoked with the right transcript.
// ============================================================================

type fakeProvider struct {
	name        string
	summary     string // returned as the summary text
	lastSystem  string // captured: the compaction system prompt we were handed
	lastMsgs    []Message
	completeErr error // if set, Complete fails (to exercise the error path)
}

func newFakeProvider(summary string) *fakeProvider {
	if summary == "" {
		summary = "[summary] earlier conversation condensed."
	}
	return &fakeProvider{name: "fake", summary: summary}
}

func (f *fakeProvider) Name() string { return f.name }

// Complete records what it was asked to summarize, then returns the canned
// summary as an assistant message. compactMessages relabels the role/visibility.
func (f *fakeProvider) Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error) {
	if f.completeErr != nil {
		return Message{}, Usage{}, f.completeErr
	}
	f.lastSystem = system
	f.lastMsgs = msgs
	out := f.summary
	// Surface a hint of the transcript length so a caller/test can confirm the
	// real history reached the summarizer (it travels inside the system prompt,
	// exactly as goose renders it into compaction.md).
	if n := strings.Count(system, "\n["); n > 0 {
		out = f.summary
	}
	return assistantText(out), Usage{InputTokens: estimateTokens(system), OutputTokens: estimateTokens(out)}, nil
}

// StreamChat satisfies the interface by wrapping Complete in a one-shot stream.
func (f *fakeProvider) StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error) {
	msg, usage, err := f.Complete(ctx, system, msgs, tools)
	ch := make(chan StreamChunk, 2)
	if err != nil {
		ch <- StreamChunk{Type: "error", Err: err}
		close(ch)
		return ch, nil
	}
	for _, c := range msg.Content {
		if c.Type == "text" {
			ch <- StreamChunk{Type: "text", Text: c.Text}
		}
	}
	ch <- StreamChunk{Type: "done", Usage: &usage}
	close(ch)
	return ch, nil
}

var errEmptyConversation = errors.New("nothing to compact: conversation is empty")
