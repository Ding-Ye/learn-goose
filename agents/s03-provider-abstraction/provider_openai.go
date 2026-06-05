package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAIProvider is a SECOND concrete backend behind the same Provider
// interface. It speaks the OpenAI Chat Completions API with stream=true, which
// works against OpenAI itself plus every OpenAI-compatible endpoint (DeepSeek,
// Moonshot/Kimi, Qwen via DashScope, Groq, OpenRouter, self-hosted vLLM/SGLang).
//
// Its existence is the whole point of the chapter: the agent loop (s01) and the
// stream collector (collectStream) never change, yet a completely different wire
// protocol plugs in. goose lists 15+ such impls in providers/catalog.rs.
//
// We keep the loop's INTERNAL types Anthropic-shaped (Content with type=tool_use
// / tool_result). This provider translates in both directions at its boundary,
// exactly like the s01 OpenAI provider — but here the response side is streamed.
type OpenAIProvider struct {
	name    string
	apiKey  string
	baseURL string
	model   string
	client  *http.Client
}

// NewOpenAIProvider builds a provider against the given base URL (empty defaults
// to OpenAI). The base URL is overridable so tests point it at httptest.
func NewOpenAIProvider(apiKey, baseURL, model string) *OpenAIProvider {
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	return &OpenAIProvider{
		name:    "openai",
		apiKey:  apiKey,
		baseURL: strings.TrimRight(baseURL, "/"),
		model:   model,
		client:  &http.Client{Timeout: 120 * time.Second},
	}
}

func (o *OpenAIProvider) Name() string { return o.name }

func (o *OpenAIProvider) Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error) {
	ch, err := o.StreamChat(ctx, system, msgs, tools)
	if err != nil {
		return Message{}, Usage{}, err
	}
	return collectStream(ch)
}

// StreamChat fires the Chat Completions request with stream=true and parses the
// resulting SSE into our chunk channel.
func (o *OpenAIProvider) StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error) {
	reqBody := openAIChatRequest{
		Model:     o.model,
		MaxTokens: 4096,
		Stream:    true,
		// stream_options.include_usage asks OpenAI to emit a final usage chunk.
		StreamOptions: &openAIStreamOptions{IncludeUsage: true},
	}
	if system != "" {
		reqBody.Messages = append(reqBody.Messages, openAIMessage{Role: "system", Content: system})
	}
	for _, m := range msgs {
		reqBody.Messages = append(reqBody.Messages, anthropicMessageToOpenAI(m)...)
	}
	for _, t := range tools {
		reqBody.Tools = append(reqBody.Tools, openAITool{
			Type:     "function",
			Function: openAIToolDef{Name: t.Name, Description: t.Description, Parameters: t.InputSchema},
		})
	}

	body, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("encode openai request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		o.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+o.apiKey)

	resp, err := o.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		errBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		ch := make(chan StreamChunk, 1)
		ch <- StreamChunk{Type: "error", Err: fmt.Errorf("openai-compat API %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))}
		close(ch)
		return ch, nil
	}

	ch := make(chan StreamChunk)
	go o.parseSSE(ctx, resp.Body, ch)
	return ch, nil
}

// parseSSE reads OpenAI's `data: {json}` event stream, terminated by the literal
// `data: [DONE]`. Each chunk is a {choices:[{delta:{...}}]} object. Text arrives
// in content deltas; tool calls arrive as indexed function-call fragments that
// we accumulate by index and flush at the end.
func (o *OpenAIProvider) parseSSE(ctx context.Context, r io.ReadCloser, ch chan<- StreamChunk) {
	defer r.Close()
	defer close(ch)

	// Tool calls stream as fragments keyed by their index in the choice; OpenAI
	// sends the id+name on the first fragment and argument text on later ones.
	type toolAcc struct {
		id, name string
		args     strings.Builder
	}
	tools := map[int]*toolAcc{}
	var order []int
	var usage Usage

	emit := func(c StreamChunk) bool {
		select {
		case ch <- c:
			return true
		case <-ctx.Done():
			return false
		}
	}
	flushTools := func() bool {
		for _, idx := range order {
			t := tools[idx]
			if !emit(StreamChunk{Type: "tool_use", Tool: buildToolUse(t.id, t.name, t.args.String())}) {
				return false
			}
		}
		return true
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			if !flushTools() {
				return
			}
			emit(StreamChunk{Type: "done", Usage: &usage})
			return
		}

		var ev openAIStreamChunk
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}
		if ev.Usage != nil {
			usage.InputTokens = ev.Usage.PromptTokens
			usage.OutputTokens = ev.Usage.CompletionTokens
		}
		if len(ev.Choices) == 0 {
			continue
		}
		delta := ev.Choices[0].Delta
		if delta.Content != "" {
			if !emit(StreamChunk{Type: "text", Text: delta.Content}) {
				return
			}
		}
		for _, tc := range delta.ToolCalls {
			acc, ok := tools[tc.Index]
			if !ok {
				acc = &toolAcc{}
				tools[tc.Index] = acc
				order = append(order, tc.Index)
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function.Name != "" {
				acc.name = tc.Function.Name
			}
			acc.args.WriteString(tc.Function.Arguments)
		}
	}
	if err := sc.Err(); err != nil {
		emit(StreamChunk{Type: "error", Err: fmt.Errorf("read stream: %w", err)})
		return
	}
	// Stream ended without [DONE]: flush whatever we have.
	if !flushTools() {
		return
	}
	emit(StreamChunk{Type: "done", Usage: &usage})
}

// ---------------------------------------------------------------- wire types

type openAIChatRequest struct {
	Model         string               `json:"model"`
	Messages      []openAIMessage      `json:"messages"`
	Tools         []openAITool         `json:"tools,omitempty"`
	MaxTokens     int                  `json:"max_tokens,omitempty"`
	Stream        bool                 `json:"stream"`
	StreamOptions *openAIStreamOptions `json:"stream_options,omitempty"`
}

type openAIStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    interface{}      `json:"content,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type openAIToolCall struct {
	Index    int                `json:"index"`
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIToolCallFunc `json:"function"`
}

type openAIToolCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAITool struct {
	Type     string        `json:"type"`
	Function openAIToolDef `json:"function"`
}

type openAIToolDef struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Parameters  map[string]interface{} `json:"parameters"`
}

type openAIStreamChunk struct {
	Choices []openAIStreamChoice `json:"choices"`
	Usage   *openAIUsage         `json:"usage,omitempty"`
}

type openAIStreamChoice struct {
	Delta        openAIStreamDelta `json:"delta"`
	FinishReason string            `json:"finish_reason"`
}

type openAIStreamDelta struct {
	Content   string           `json:"content"`
	ToolCalls []openAIToolCall `json:"tool_calls"`
}

type openAIUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

// --------------------------------------------------- translation: out (req)

// anthropicMessageToOpenAI expands one Anthropic-style message into 1+ OpenAI
// messages: a user message's tool_result blocks each become a {role:"tool"}
// message; an assistant message's tool_use blocks become tool_calls.
func anthropicMessageToOpenAI(m Message) []openAIMessage {
	var out []openAIMessage
	switch m.Role {
	case RoleUser:
		var texts []string
		var toolMsgs []openAIMessage
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if b.Text != "" {
					texts = append(texts, b.Text)
				}
			case "tool_result":
				toolMsgs = append(toolMsgs, openAIMessage{
					Role:       "tool",
					ToolCallID: b.ToolUseID,
					Content:    stringifyToolResult(b.Result),
				})
			}
		}
		if len(texts) > 0 {
			out = append(out, openAIMessage{Role: "user", Content: strings.Join(texts, "\n")})
		}
		out = append(out, toolMsgs...)
	case RoleAssistant:
		var texts []string
		var calls []openAIToolCall
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if b.Text != "" {
					texts = append(texts, b.Text)
				}
			case "tool_use":
				args, _ := json.Marshal(b.Input)
				calls = append(calls, openAIToolCall{
					ID:       b.ID,
					Type:     "function",
					Function: openAIToolCallFunc{Name: b.Name, Arguments: string(args)},
				})
			}
		}
		msg := openAIMessage{Role: "assistant"}
		if len(texts) > 0 {
			msg.Content = strings.Join(texts, "\n")
		}
		if len(calls) > 0 {
			msg.ToolCalls = calls
		}
		out = append(out, msg)
	}
	return out
}

func stringifyToolResult(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	if data, err := json.Marshal(v); err == nil {
		return string(data)
	}
	return fmt.Sprintf("%v", v)
}
