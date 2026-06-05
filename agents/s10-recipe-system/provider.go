package main

import "context"

// provider.go — the small slice of the shared "catalog" types that s10 needs.
//
// Per the curriculum's no-cross-imports rule, every chapter re-declares the
// handful of types it uses rather than importing a sibling module. s10 is the
// recipe chapter, so it carries: the message/content types (so a Recipe's
// rendered prompt can become the first user Message), the Provider / Tool /
// Agent triad (so Recipe.BuildAgent has something to populate), and the full
// Recipe family (Recipe / RecipeSettings / RecipeParameter), which is the real
// subject of this chapter and lives in recipe.go's logic.
//
// Wire shape mirrors Anthropic /v1/messages, exactly as in earlier chapters.

// Role is the author of a message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Content mirrors goose MessageContent
// (crates/goose/src/conversation/message.rs L263-274).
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

// TextContent is a small constructor used when a recipe prompt seeds the
// conversation's first user turn.
func TextContent(s string) Content { return Content{Type: "text", Text: s} }

// Message mirrors crates/goose/src/conversation/message.rs L750-757.
type Message struct {
	Role    Role      `json:"role"`
	Content []Content `json:"content"`
	Created int64     `json:"created,omitempty"`
}

// UserText is a convenience for the single-prompt opening message a recipe
// produces.
func UserText(s string) Message {
	return Message{Role: RoleUser, Content: []Content{TextContent(s)}}
}

// ToolSchema is the tool advertisement sent to the provider.
type ToolSchema struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

// Usage is the token accounting returned by a provider.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// StreamChunk is one streamed event from a provider.
type StreamChunk struct {
	Type  string   `json:"type"` // "text" | "thinking" | "tool_use" | "done" | "error"
	Text  string   `json:"text,omitempty"`
	Tool  *Content `json:"tool,omitempty"`
	Usage *Usage   `json:"usage,omitempty"`
	Err   error    `json:"-"`
}

// Provider mirrors crates/goose/src/providers/base.rs L866-882 (trait Provider).
type Provider interface {
	Name() string
	StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error)
	Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error)
}

// Tool is a callable the agent can dispatch.
type Tool interface {
	Schema() ToolSchema
	Call(ctx context.Context, args map[string]interface{}) (Content, error)
}

// Agent is the runnable produced from a recipe. The recipe's Settings fill
// MaxTurns and (in a fuller build) the Provider; its rendered prompt fills the
// first conversation turn.
type Agent struct {
	Provider Provider
	Tools    map[string]Tool
	System   string
	MaxTurns int

	// Prompt is the recipe's rendered prompt, used to seed the conversation.
	Prompt string
}

// --- Recipe family -----------------------------------------------------------
//
// These are the heart of s10. They mirror crates/goose/src/recipe/mod.rs.
// We keep JSON tags only: upstream parses YAML (serde_yaml), but to stay
// stdlib-only this chapter parses the same shape via encoding/json. The YAML
// tags are noted in the docs; the field set and semantics are identical.

// Recipe mirrors crates/goose/src/recipe/mod.rs L42-87 (the required +
// commonly-used optional fields; we omit author/activities/sub_recipes/retry).
type Recipe struct {
	Version      string            `json:"version"`
	Title        string            `json:"title"`
	Description  string            `json:"description"`
	Instructions string            `json:"instructions,omitempty"`
	Prompt       string            `json:"prompt,omitempty"`
	Settings     *RecipeSettings   `json:"settings,omitempty"`
	Parameters   []RecipeParameter `json:"parameters,omitempty"`
}

// RecipeSettings mirrors crates/goose/src/recipe/mod.rs L98-111 (Settings).
type RecipeSettings struct {
	GooseProvider string  `json:"goose_provider,omitempty"`
	GooseModel    string  `json:"goose_model,omitempty"`
	Temperature   float32 `json:"temperature,omitempty"`
	MaxTurns      int     `json:"max_turns,omitempty"`
}

// RecipeParameter mirrors crates/goose/src/recipe/mod.rs L197-207
// (we drop the `options` field used only by Select inputs).
type RecipeParameter struct {
	Key         string `json:"key"`
	InputType   string `json:"input_type"`  // "string" | "number" | "boolean" | "date" | "file" | "select"
	Requirement string `json:"requirement"` // "required" | "optional" | "user_prompt"
	Description string `json:"description"`
	Default     string `json:"default,omitempty"`
}

// Requirement / input-type constants, mirroring the snake_case serde enums in
// recipe/mod.rs (RecipeParameterRequirement L156-162, RecipeParameterInputType
// L174-185).
const (
	RequirementRequired   = "required"
	RequirementOptional   = "optional"
	RequirementUserPrompt = "user_prompt"

	InputTypeString  = "string"
	InputTypeNumber  = "number"
	InputTypeBoolean = "boolean"
	InputTypeDate    = "date"
	InputTypeFile    = "file"
	InputTypeSelect  = "select"
)
