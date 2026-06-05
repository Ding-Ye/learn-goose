package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// drain reads a chunk channel fully into a slice (test helper).
func drain(ch <-chan StreamChunk) []StreamChunk {
	var out []StreamChunk
	for c := range ch {
		out = append(out, c)
	}
	return out
}

// ----------------------------------------------------------------------------
// collectStream: the shared reducer that powers every provider's Complete.

// Three text deltas must coalesce into ONE text block on ONE message — the
// headline of streaming aggregation (goose collect_stream, base.rs L1222-1272).
func TestCollectStream_DeltasCoalesceToOneMessage(t *testing.T) {
	ch := make(chan StreamChunk, 4)
	ch <- StreamChunk{Type: "text", Text: "Hello"}
	ch <- StreamChunk{Type: "text", Text: ", "}
	ch <- StreamChunk{Type: "text", Text: "world"}
	ch <- StreamChunk{Type: "done", Usage: &Usage{InputTokens: 3, OutputTokens: 9}}
	close(ch)

	msg, usage, err := collectStream(ch)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(msg.Content) != 1 {
		t.Fatalf("want 1 coalesced block, got %d: %+v", len(msg.Content), msg.Content)
	}
	if msg.Content[0].Type != "text" || msg.Content[0].Text != "Hello, world" {
		t.Fatalf("coalesced text wrong: %+v", msg.Content[0])
	}
	if msg.Role != RoleAssistant {
		t.Fatalf("role: %q want assistant", msg.Role)
	}
	if usage.OutputTokens != 9 {
		t.Fatalf("usage not threaded from done chunk: %+v", usage)
	}
}

// A tool_use chunk must surface as its own complete Content block, kept distinct
// from surrounding text (text streams; tool calls arrive whole).
func TestCollectStream_ToolUseSurfaces(t *testing.T) {
	ch := make(chan StreamChunk, 3)
	ch <- StreamChunk{Type: "text", Text: "let me check"}
	ch <- StreamChunk{Type: "tool_use", Tool: &Content{
		Type: "tool_use", ID: "toolu_1", Name: "echo",
		Input: map[string]interface{}{"text": "pong"},
	}}
	ch <- StreamChunk{Type: "done", Usage: &Usage{}}
	close(ch)

	msg, _, err := collectStream(ch)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(msg.Content) != 2 {
		t.Fatalf("want text + tool_use, got %d: %+v", len(msg.Content), msg.Content)
	}
	tu := msg.Content[1]
	if tu.Type != "tool_use" || tu.ID != "toolu_1" || tu.Name != "echo" {
		t.Fatalf("tool_use block wrong: %+v", tu)
	}
	if tu.Input["text"] != "pong" {
		t.Fatalf("tool input not preserved: %+v", tu.Input)
	}
}

// An error chunk aborts collection and propagates the error.
func TestCollectStream_ErrorChunkPropagates(t *testing.T) {
	ch := make(chan StreamChunk, 2)
	ch <- StreamChunk{Type: "text", Text: "partial"}
	ch <- StreamChunk{Type: "error", Err: io.ErrUnexpectedEOF}
	close(ch)

	if _, _, err := collectStream(ch); err == nil {
		t.Fatalf("expected error to propagate")
	}
}

// ----------------------------------------------------------------------------
// mockProvider: Complete must equal the concatenation of the streamed chunks.

func TestMockProvider_CompleteEqualsConcatStream(t *testing.T) {
	script := []StreamChunk{
		{Type: "text", Text: "abc"},
		{Type: "text", Text: "def"},
		{Type: "done", Usage: &Usage{OutputTokens: 2}},
	}
	mp := &mockProvider{name: "mock", chunks: script}

	// Stream path: concatenate text deltas by hand.
	ch, err := mp.StreamChat(context.Background(), "", nil, nil)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	var streamed strings.Builder
	for _, c := range drain(ch) {
		if c.Type == "text" {
			streamed.WriteString(c.Text)
		}
	}

	// Complete path: collected message text.
	msg, _, err := mp.Complete(context.Background(), "", nil, nil)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	var completed strings.Builder
	for _, b := range msg.Content {
		if b.Type == "text" {
			completed.WriteString(b.Text)
		}
	}

	if streamed.String() != completed.String() || completed.String() != "abcdef" {
		t.Fatalf("Complete != concat(stream): stream=%q complete=%q", streamed.String(), completed.String())
	}
}

// ----------------------------------------------------------------------------
// ProviderRegistry: lookup by name, and an explicit error on unknown names.

func TestRegistry_CreateByNameAndUnknownError(t *testing.T) {
	reg := NewProviderRegistry()

	p, err := reg.Create("mock", ProviderConfig{})
	if err != nil {
		t.Fatalf("create mock: %v", err)
	}
	if p.Name() != "mock" {
		t.Fatalf("name: %q want mock", p.Name())
	}

	an, err := reg.Create("anthropic", ProviderConfig{APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatalf("create anthropic: %v", err)
	}
	if _, ok := an.(*AnthropicProvider); !ok {
		t.Fatalf("anthropic factory returned %T", an)
	}

	if _, err := reg.Create("does-not-exist", ProviderConfig{}); err == nil {
		t.Fatalf("expected error for unknown provider")
	} else if !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("error should name the problem: %v", err)
	}
}

// ----------------------------------------------------------------------------
// AnthropicProvider against an httptest server emitting a real SSE transcript.

const anthropicSSE = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":11}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi "}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"there"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_9","name":"echo"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"text\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"pong\"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicProvider_StreamSSEEndToEnd(t *testing.T) {
	var gotBody anthropicRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path: %s", r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "test-key" {
			t.Errorf("missing x-api-key header")
		}
		if r.Header.Get("anthropic-version") == "" {
			t.Errorf("missing anthropic-version header")
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, anthropicSSE)
	}))
	defer srv.Close()

	p := NewAnthropicProvider("test-key", "claude-test", srv.URL)
	msg, usage, err := p.Complete(context.Background(), "be brief",
		[]Message{{Role: RoleUser, Content: []Content{{Type: "text", Text: "hi"}}}}, nil)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}

	// Request must have set stream:true and carried the system prompt.
	if !gotBody.Stream {
		t.Fatalf("request did not set stream:true: %+v", gotBody)
	}
	if gotBody.System != "be brief" {
		t.Fatalf("system not sent: %q", gotBody.System)
	}

	// Two text deltas coalesce; the tool_use arrives as a whole block.
	if len(msg.Content) != 2 {
		t.Fatalf("want text + tool_use, got %d: %+v", len(msg.Content), msg.Content)
	}
	if msg.Content[0].Type != "text" || msg.Content[0].Text != "Hi there" {
		t.Fatalf("text block wrong: %+v", msg.Content[0])
	}
	tu := msg.Content[1]
	if tu.Type != "tool_use" || tu.ID != "toolu_9" || tu.Name != "echo" {
		t.Fatalf("tool_use wrong: %+v", tu)
	}
	if tu.Input["text"] != "pong" {
		t.Fatalf("tool_use input not assembled from json deltas: %+v", tu.Input)
	}
	if usage.InputTokens != 11 || usage.OutputTokens != 7 {
		t.Fatalf("usage wrong: %+v", usage)
	}
}

// A non-2xx response becomes a single error chunk (and a Complete error).
func TestAnthropicProvider_Non2xxIsErrorChunk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"bad key"}}`)
	}))
	defer srv.Close()

	p := NewAnthropicProvider("nope", "claude-test", srv.URL)

	ch, err := p.StreamChat(context.Background(), "", nil, nil)
	if err != nil {
		t.Fatalf("StreamChat returned transport error, want error chunk: %v", err)
	}
	chunks := drain(ch)
	if len(chunks) != 1 || chunks[0].Type != "error" {
		t.Fatalf("want single error chunk, got %+v", chunks)
	}
	if !strings.Contains(chunks[0].Err.Error(), "401") {
		t.Fatalf("error chunk should mention status: %v", chunks[0].Err)
	}

	if _, _, err := p.Complete(context.Background(), "", nil, nil); err == nil {
		t.Fatalf("Complete should surface the error chunk")
	}
}

// ----------------------------------------------------------------------------
// OpenAIProvider against an httptest server: the SAME interface, different wire.

const openAISSE = `data: {"choices":[{"delta":{"content":"Hi "}}]}

data: {"choices":[{"delta":{"content":"there"}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"echo","arguments":"{\"text\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"pong\"}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":4}}

data: [DONE]

`

func TestOpenAIProvider_StreamSSEEndToEnd(t *testing.T) {
	var gotBody openAIChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer ok" {
			t.Errorf("missing bearer auth")
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		io.WriteString(w, openAISSE)
	}))
	defer srv.Close()

	p := NewOpenAIProvider("ok", srv.URL, "gpt-test")
	msg, usage, err := p.Complete(context.Background(), "sys",
		[]Message{{Role: RoleUser, Content: []Content{{Type: "text", Text: "hi"}}}}, nil)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}

	if !gotBody.Stream {
		t.Fatalf("request did not set stream:true")
	}
	// system prompt becomes a leading system message.
	if len(gotBody.Messages) == 0 || gotBody.Messages[0].Role != "system" {
		t.Fatalf("system message not prepended: %+v", gotBody.Messages)
	}

	if len(msg.Content) != 2 {
		t.Fatalf("want text + tool_use, got %d: %+v", len(msg.Content), msg.Content)
	}
	if msg.Content[0].Text != "Hi there" {
		t.Fatalf("text wrong: %+v", msg.Content[0])
	}
	tu := msg.Content[1]
	if tu.Type != "tool_use" || tu.Name != "echo" || tu.Input["text"] != "pong" {
		t.Fatalf("tool_use assembled wrong: %+v", tu)
	}
	if usage.InputTokens != 12 || usage.OutputTokens != 4 {
		t.Fatalf("usage wrong: %+v", usage)
	}
}

// The agent-facing contract is identical across backends: both providers, given
// equivalent SSE, produce the same collected Message shape.
func TestProviders_InterchangeableShape(t *testing.T) {
	anSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, anthropicSSE)
	}))
	defer anSrv.Close()
	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, openAISSE)
	}))
	defer oaSrv.Close()

	var providers = []Provider{
		NewAnthropicProvider("k", "m", anSrv.URL),
		NewOpenAIProvider("k", oaSrv.URL, "m"),
	}
	for _, p := range providers {
		msg, _, err := p.Complete(context.Background(), "", nil, nil)
		if err != nil {
			t.Fatalf("%s complete: %v", p.Name(), err)
		}
		if len(msg.Content) != 2 || msg.Content[0].Type != "text" || msg.Content[1].Type != "tool_use" {
			t.Fatalf("%s produced unexpected shape: %+v", p.Name(), msg.Content)
		}
	}
}

// ctx cancellation must stop the mock's feeding goroutine (no deadlock / leak).
func TestMockProvider_ContextCancelStopsStream(t *testing.T) {
	mp := &mockProvider{name: "mock", chunks: []StreamChunk{
		{Type: "text", Text: "a"}, {Type: "text", Text: "b"}, {Type: "done"},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := mp.StreamChat(ctx, "", nil, nil)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	<-ch           // take one chunk
	cancel()       // then cancel
	for range ch { // goroutine must observe ctx.Done and close the channel
	}
}
