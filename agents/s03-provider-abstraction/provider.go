// Package main (s03) is a self-contained chapter of learn-goose. It teaches the
// provider abstraction: one interface behind which 15+ LLM backends sit, and the
// streaming model goose uses to deliver a reply chunk-by-chunk.
//
// Upstream anchor: crates/goose/src/providers/base.rs L864-938 (`trait Provider`)
// and providers/anthropic.rs L336-387 (the SSE `stream` impl).
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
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
// (crates/goose/src/conversation/message.rs L263-274); s02 grows the full union,
// s03 only needs text / tool_use / tool_result / thinking.
type Content struct {
	Type string `json:"type"` // "text" | "tool_use" | "tool_result" | "thinking"

	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`

	// tool_use block: assistant asks to run tool Name with Input.
	ID    string                 `json:"id,omitempty"`
	Name  string                 `json:"name,omitempty"`
	Input map[string]interface{} `json:"input,omitempty"`

	// tool_result block: user replies with output for ToolUseID.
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
// Schema for the arguments.
type ToolSchema struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

// Usage tracks token counts. goose threads this everywhere so s09 (compaction)
// can decide when the conversation is getting too large.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// StreamChunk is one event off a provider's stream. The Type field is the
// discriminator. This is our flattened analogue of goose's MessageStream item
// `(Option<Message>, Option<ProviderUsage>)` (base.rs L1213-1215): instead of an
// option pair we name the cases.
//
//	"text"     — a delta of assistant text (may be a single word)
//	"thinking" — a delta of reasoning content
//	"tool_use" — a COMPLETE tool request (never streamed in pieces — see below)
//	"done"     — terminal marker carrying final Usage; closes the stream
//	"error"    — terminal failure; Err is set
type StreamChunk struct {
	Type  string   `json:"type"`
	Text  string   `json:"text,omitempty"`
	Tool  *Content `json:"tool,omitempty"`
	Usage *Usage   `json:"usage,omitempty"`
	Err   error    `json:"-"`
}

// Provider abstracts an LLM backend. goose's real trait
// (crates/goose/src/providers/base.rs L866-901) makes `stream` the one required
// method and gives `complete` a default body that just drains the stream via
// `collect_stream`. We do exactly that: implementers write StreamChat, and the
// package-level collectStream powers a uniform Complete.
type Provider interface {
	// Name identifies the provider instance (base.rs L868 `get_name`).
	Name() string

	// StreamChat returns a channel of chunks. The channel is closed after a
	// terminal "done" or "error" chunk. The provider owns a goroutine that fills
	// it; the caller ranges over it. ctx cancellation must stop that goroutine.
	StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error)

	// Complete drains StreamChat into a single Message + final Usage. Upstream
	// this is a *default trait method* (base.rs L889-901); in Go we can't put a
	// body on an interface method, so each provider delegates to collectStream.
	Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error)
}

// collectStream reduces a chunk channel into one Message + Usage. It is the Go
// port of goose's collect_stream (base.rs L1222-1272): consecutive text deltas
// are coalesced into a single text block, thinking deltas into a thinking block,
// and complete tool_use chunks are appended as-is.
//
// This is shared by every provider's Complete — the whole point of the
// abstraction is that "collect a stream into a reply" is written exactly once.
func collectStream(ch <-chan StreamChunk) (Message, Usage, error) {
	msg := Message{Role: RoleAssistant}
	var usage Usage
	gotAnything := false

	for chunk := range ch {
		switch chunk.Type {
		case "text":
			gotAnything = true
			appendText(&msg, "text", chunk.Text)
		case "thinking":
			gotAnything = true
			appendText(&msg, "thinking", chunk.Text)
		case "tool_use":
			gotAnything = true
			if chunk.Tool != nil {
				msg.Content = append(msg.Content, *chunk.Tool)
			}
		case "done":
			if chunk.Usage != nil {
				usage = *chunk.Usage
			}
		case "error":
			if chunk.Err != nil {
				return Message{}, Usage{}, chunk.Err
			}
			return Message{}, Usage{}, errors.New("provider stream error")
		}
	}

	if !gotAnything {
		return Message{}, Usage{}, errors.New("stream yielded no content")
	}
	return msg, usage, nil
}

// appendText coalesces a delta into the last block when it is of the same kind,
// otherwise opens a new block. This is what keeps streamed text from exploding
// into one Content per word.
func appendText(msg *Message, kind, delta string) {
	if delta == "" {
		return
	}
	if n := len(msg.Content); n > 0 && msg.Content[n-1].Type == kind {
		switch kind {
		case "text":
			msg.Content[n-1].Text += delta
		case "thinking":
			msg.Content[n-1].Thinking += delta
		}
		return
	}
	block := Content{Type: kind}
	switch kind {
	case "text":
		block.Text = delta
	case "thinking":
		block.Thinking = delta
	}
	msg.Content = append(msg.Content, block)
}

// ============================================================================
// AnthropicProvider — the real, network-backed provider.
//
// It POSTs to /v1/messages with "stream": true and parses the resulting
// Server-Sent Events stream into our StreamChunk channel. This is the Go port of
// goose's anthropic.rs L336-387, which sets stream=true on the payload, reads the
// response as a byte stream, frames it into lines, and yields decoded messages.
// ============================================================================

const anthropicDefaultBaseURL = "https://api.anthropic.com"
const anthropicAPIVersion = "2023-06-01"

// AnthropicProvider talks to Anthropic's native /v1/messages SSE endpoint.
type AnthropicProvider struct {
	name    string
	apiKey  string
	model   string
	baseURL string
	client  *http.Client
}

// NewAnthropicProvider builds a provider. baseURL is overridable so tests can
// point it at an httptest.Server; empty means the real API.
func NewAnthropicProvider(apiKey, model, baseURL string) *AnthropicProvider {
	if baseURL == "" {
		baseURL = anthropicDefaultBaseURL
	}
	return &AnthropicProvider{
		name:    "anthropic",
		apiKey:  apiKey,
		model:   model,
		baseURL: strings.TrimRight(baseURL, "/"),
		client:  &http.Client{Timeout: 120 * time.Second},
	}
}

func (a *AnthropicProvider) Name() string { return a.name }

// Complete drains the stream — identical body for every provider, so it just
// delegates to the shared collectStream.
func (a *AnthropicProvider) Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error) {
	ch, err := a.StreamChat(ctx, system, msgs, tools)
	if err != nil {
		return Message{}, Usage{}, err
	}
	return collectStream(ch)
}

// anthropicRequest is the /v1/messages request body. `stream:true` is the field
// that turns the response into SSE.
type anthropicRequest struct {
	Model     string       `json:"model"`
	MaxTokens int          `json:"max_tokens"`
	System    string       `json:"system,omitempty"`
	Messages  []Message    `json:"messages"`
	Tools     []ToolSchema `json:"tools,omitempty"`
	Stream    bool         `json:"stream"`
}

// StreamChat fires the request and returns a channel of chunks. A goroutine owns
// the HTTP response body and the SSE parse loop; it closes the channel when done.
func (a *AnthropicProvider) StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error) {
	reqBody := anthropicRequest{
		Model:     a.model,
		MaxTokens: 4096,
		System:    system,
		Messages:  msgs,
		Tools:     tools,
		Stream:    true,
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		a.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", a.apiKey)
	httpReq.Header.Set("anthropic-version", anthropicAPIVersion)

	resp, err := a.client.Do(httpReq)
	if err != nil {
		return nil, err
	}

	// Non-2xx: surface the body as a single error chunk. We still return a closed
	// channel (not just an error) so callers can treat every failure uniformly via
	// the stream — matching how goose maps HTTP errors into the stream.
	if resp.StatusCode/100 != 2 {
		errBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		ch := make(chan StreamChunk, 1)
		ch <- StreamChunk{Type: "error", Err: fmt.Errorf("anthropic API %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))}
		close(ch)
		return ch, nil
	}

	ch := make(chan StreamChunk)
	go a.parseSSE(ctx, resp.Body, ch)
	return ch, nil
}

// parseSSE reads the Anthropic event stream and emits StreamChunks. The wire
// protocol is a sequence of `event: <name>\ndata: <json>\n\n` records. We care
// about a small subset:
//
//	content_block_start (type=tool_use)  -> begin accumulating a tool call
//	content_block_delta (text_delta)     -> a text chunk
//	content_block_delta (thinking_delta) -> a thinking chunk
//	content_block_delta (input_json_delta) -> partial tool arguments (JSON text)
//	content_block_stop                   -> a tool call is complete -> emit it
//	message_delta                        -> carries output token usage
//	message_stop                         -> terminal -> emit "done"
//
// Note the asymmetry goose documents (base.rs L1210-1212): text is yielded as it
// arrives, but a tool_use chunk is only emitted once fully assembled.
func (a *AnthropicProvider) parseSSE(ctx context.Context, r io.ReadCloser, ch chan<- StreamChunk) {
	defer r.Close()
	defer close(ch)

	// Per-tool-call accumulation state. Anthropic streams a tool call as a START
	// (with id+name) then a run of input_json_delta fragments, then a STOP.
	var toolID, toolName string
	var toolArgs strings.Builder
	inToolBlock := false
	var usage Usage

	emit := func(c StreamChunk) bool {
		select {
		case ch <- c:
			return true
		case <-ctx.Done():
			return false
		}
	}

	sc := bufio.NewScanner(r)
	// SSE data lines can be large (a whole tool-call JSON); grow the buffer.
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue // skip `event:` lines and blank separators; data carries the JSON
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}

		var ev sseEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue // tolerate keep-alive / unknown shapes
		}

		switch ev.Type {
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
				inToolBlock = true
				toolID = ev.ContentBlock.ID
				toolName = ev.ContentBlock.Name
				toolArgs.Reset()
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				if !emit(StreamChunk{Type: "text", Text: ev.Delta.Text}) {
					return
				}
			case "thinking_delta":
				if !emit(StreamChunk{Type: "thinking", Text: ev.Delta.Thinking}) {
					return
				}
			case "input_json_delta":
				toolArgs.WriteString(ev.Delta.PartialJSON)
			}
		case "content_block_stop":
			if inToolBlock {
				inToolBlock = false
				if !emit(StreamChunk{Type: "tool_use", Tool: buildToolUse(toolID, toolName, toolArgs.String())}) {
					return
				}
			}
		case "message_delta":
			if ev.Usage != nil {
				usage.OutputTokens = ev.Usage.OutputTokens
			}
		case "message_start":
			if ev.Message != nil {
				usage.InputTokens = ev.Message.Usage.InputTokens
			}
		case "message_stop":
			emit(StreamChunk{Type: "done", Usage: &usage})
			return
		case "error":
			emit(StreamChunk{Type: "error", Err: errors.New("anthropic stream error event")})
			return
		}
	}
	if err := sc.Err(); err != nil {
		emit(StreamChunk{Type: "error", Err: fmt.Errorf("read stream: %w", err)})
		return
	}
	// Stream ended without an explicit message_stop: emit done with what we have.
	emit(StreamChunk{Type: "done", Usage: &usage})
}

// buildToolUse turns accumulated JSON argument text into a tool_use Content.
func buildToolUse(id, name, argsJSON string) *Content {
	var input map[string]interface{}
	if strings.TrimSpace(argsJSON) == "" {
		input = map[string]interface{}{}
	} else if err := json.Unmarshal([]byte(argsJSON), &input); err != nil {
		input = map[string]interface{}{"_raw_arguments": argsJSON}
	}
	return &Content{Type: "tool_use", ID: id, Name: name, Input: input}
}

// sseEvent is the subset of Anthropic SSE event fields we decode.
type sseEvent struct {
	Type         string             `json:"type"`
	Message      *sseMessage        `json:"message,omitempty"`
	ContentBlock *sseContentBlock   `json:"content_block,omitempty"`
	Delta        *sseDelta          `json:"delta,omitempty"`
	Usage        *anthropicUsageOut `json:"usage,omitempty"`
}

type sseMessage struct {
	Usage anthropicUsageIn `json:"usage"`
}

type anthropicUsageIn struct {
	InputTokens int `json:"input_tokens"`
}

type anthropicUsageOut struct {
	OutputTokens int `json:"output_tokens"`
}

type sseContentBlock struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type sseDelta struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	Thinking    string `json:"thinking"`
	PartialJSON string `json:"partial_json"`
}
