// Package main (s06) is a self-contained tool-dispatch router.
//
// The model emits one or more tool requests inside an assistant message; the
// agent has to (a) figure out what *kind* of tool each one is, (b) hand it to
// the right handler — a local Go function or an MCP extension from s05 — and
// (c) feed every result back to the model as a `tool_result` block whose
// `tool_use_id` matches the original request. This file holds the *canonical
// types* (copied from plan.md "Shared types catalog"); the routing logic lives
// in router.go. Every chapter re-declares the small subset of shared types it
// needs so each module stays import-free of its siblings.
package main

import "context"

// Role mirrors crates/goose/src/conversation/message.rs (Role).
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Content mirrors goose MessageContent (crates/goose/src/conversation/message.rs
// L263-274). It is a tagged union keyed on Type. For s06 the two variants that
// matter are "tool_use" (a request the model emitted: ID + Name + Input) and
// "tool_result" (our answer: ToolUseID + Result + IsError).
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

// Message mirrors crates/goose/src/conversation/message.rs L750-757.
type Message struct {
	Role    Role      `json:"role"`
	Content []Content `json:"content"`
	Created int64     `json:"created,omitempty"`
}

// ToolSchema mirrors the MCP `Tool` object and the shared catalog: a name, a
// human description, and a JSON-Schema for inputs.
type ToolSchema struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

// Tool is a locally-implemented capability (a Go function with a schema).
// crates/goose/src/agents/agent.rs dispatches these directly; extension tools
// (below) go through an MCPClient instead.
type Tool interface {
	Schema() ToolSchema
	Call(ctx context.Context, args map[string]interface{}) (Content, error)
}

// MCPClient mirrors crates/goose/src/agents/mcp_client.rs L69-83. In s05 this
// was a full JSON-RPC client over a subprocess; here we depend only on the two
// methods the router needs so the module stays standalone.
type MCPClient interface {
	ListTools(ctx context.Context) ([]ToolSchema, error)
	CallTool(ctx context.Context, name string, args map[string]interface{}) (Content, error)
}

// Extension bundles an MCP client under a name. The router prefixes that name
// onto each of the extension's tools ("<ext>__<tool>") exactly like goose, so
// the suffix after the final "__" is always the tool's local name.
type Extension struct {
	Name   string
	Client MCPClient
}
