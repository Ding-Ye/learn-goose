// Package main (s07) is a self-contained chapter of learn-goose. It teaches the
// tool-approval / permission gate: before a tool actually runs, goose may need a
// human to say yes. Reads auto-pass, destructive tools wait for a decision, and
// the decision can be cached so the user isn't asked twice. The async, channel-
// based design is what keeps the agent loop from blocking on the human.
//
// This file holds the canonical shared types s07 borrows from the curriculum's
// "Shared types catalog" (plan.md). Every chapter re-declares only the subset it
// needs — there are no cross-session imports. s07 needs the message/content
// shapes (to build a declined tool_result), the tool/dispatch shapes (s06's
// router, which the gate wraps), and the PermissionDecision enum.
//
// Upstream anchors:
//   - crates/goose/src/agents/tool_execution.rs L63-161 (handle_approval_tool_requests)
//   - crates/goose/src/permission/permission_confirmation.rs L4-24 (Permission enum)
//   - crates/goose/src/permission/permission_judge.rs L122-162 (read-only detection)
package main

import "context"

// Role is the author of a message. Anthropic alternates user / assistant.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Content is one block inside a message — Anthropic's wire format is a tagged
// union over Type, and the JSON encoder leans on `omitempty` to suppress fields
// that don't apply to a given block kind. This mirrors goose's MessageContent
// (crates/goose/src/conversation/message.rs L263-274). s07 reuses the same
// shape s02–s06 built; the field that matters here is the tool_result block,
// which is how a *declined* tool reports back to the model.
type Content struct {
	Type string `json:"type"` // "text" | "tool_use" | "tool_result" | "thinking"

	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`

	// tool_use block: assistant asks to run tool Name with Input.
	ID    string                 `json:"id,omitempty"`
	Name  string                 `json:"name,omitempty"`
	Input map[string]interface{} `json:"input,omitempty"`

	// tool_result block: replies with output for ToolUseID. A declined tool is a
	// tool_result with IsError=true carrying DeclinedResponse.
	ToolUseID string      `json:"tool_use_id,omitempty"`
	Result    interface{} `json:"content,omitempty"`
	IsError   bool        `json:"is_error,omitempty"`
}

// Message is a single conversation turn: a role plus an ordered list of blocks.
type Message struct {
	Role    Role      `json:"role"`
	Content []Content `json:"content"`
	Created int64     `json:"created,omitempty"`
}

// ToolSchema describes a tool to the model: name, human description, and a JSON
// Schema for the arguments. (Carried so the demo can list what's approvable.)
type ToolSchema struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

// Tool is the in-process handler interface s06 dispatches to. s07 doesn't change
// it — it only decides *whether* Call is allowed to run.
type Tool interface {
	Schema() ToolSchema
	Call(ctx context.Context, args map[string]interface{}) (Content, error)
}

// PermissionDecision is the user's verdict on a single tool request. It mirrors
// goose's `Permission` enum (crates/goose/src/permission/permission_confirmation.rs
// L4-12). The string values are the snake_case wire form goose uses
// (`#[serde(rename_all = "snake_case")]`).
//
// The four-way split is the whole point: "once" decisions are scoped to this one
// call, "always" decisions are remembered for every future call of that tool.
type PermissionDecision string

const (
	AllowOnce   PermissionDecision = "allow_once"
	AlwaysAllow PermissionDecision = "always_allow"
	DenyOnce    PermissionDecision = "deny_once"
	AlwaysDeny  PermissionDecision = "always_deny"
	// Cancel exists in upstream (Permission::Cancel) to abort the whole turn; we
	// keep the constant for fidelity but treat it like a one-off denial.
	Cancel PermissionDecision = "cancel"
)

// approves reports whether a decision lets the tool run (allow_once or
// always_allow). Everything else declines.
func (d PermissionDecision) approves() bool {
	return d == AllowOnce || d == AlwaysAllow
}

// caches reports whether a decision should be remembered for future calls.
// Only the "always_*" verdicts persist; "once" verdicts never do.
func (d PermissionDecision) caches() bool {
	return d == AlwaysAllow || d == AlwaysDeny
}
