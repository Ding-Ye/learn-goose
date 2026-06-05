package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// fakeProvider returns a pre-scripted sequence of responses, one per call, and
// records every request it received. This is the s01 stand-in for goose's
// MockProvider (crates/goose/tests/...). No network, fully deterministic.
type fakeProvider struct {
	responses []*CreateMessageResponse
	calls     int
	requests  []CreateMessageRequest
}

func (f *fakeProvider) CreateMessage(ctx context.Context, req CreateMessageRequest) (*CreateMessageResponse, error) {
	f.requests = append(f.requests, req)
	i := f.calls
	f.calls++
	if i < len(f.responses) {
		return f.responses[i], nil
	}
	// Default once the script runs out: just stop, so a buggy loop terminates
	// instead of hanging the test.
	return &CreateMessageResponse{
		StopReason: "end_turn",
		Content:    []ContentBlock{{Type: "text", Text: "(default stop)"}},
	}, nil
}

func textResp(s string) *CreateMessageResponse {
	return &CreateMessageResponse{StopReason: "end_turn", Content: []ContentBlock{{Type: "text", Text: s}}}
}

func toolUseResp(id, name string, input map[string]interface{}) *CreateMessageResponse {
	return &CreateMessageResponse{
		StopReason: "tool_use",
		Content:    []ContentBlock{{Type: "tool_use", ID: id, Name: name, Input: input}},
	}
}

// ----------------------------------------------------------------------------

// Stop immediately on a text reply (no tools requested) -> one provider call.
func TestRun_StopsOnTextReply(t *testing.T) {
	fp := &fakeProvider{responses: []*CreateMessageResponse{textResp("done")}}
	agent := &Agent{Provider: fp, Tools: []Tool{NewEchoTool()}}

	out, err := agent.Run(context.Background(), "hi")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "done" {
		t.Fatalf("final text: %q want %q", out, "done")
	}
	if fp.calls != 1 {
		t.Fatalf("provider calls: %d want 1", fp.calls)
	}
}

// The headline behavior: model asks for a tool, loop runs it, then the model
// gets the result and finishes. Two provider calls.
func TestRun_RunsToolThenCompletes(t *testing.T) {
	fp := &fakeProvider{responses: []*CreateMessageResponse{
		toolUseResp("toolu_1", "echo", map[string]interface{}{"text": "pong"}),
		textResp("the tool said pong"),
	}}
	agent := &Agent{Provider: fp, Tools: []Tool{NewEchoTool()}}

	out, err := agent.Run(context.Background(), "say pong")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "the tool said pong" {
		t.Fatalf("final text: %q", out)
	}
	if fp.calls != 2 {
		t.Fatalf("provider calls: %d want 2", fp.calls)
	}
}

// tool_result must be threaded back as a user message whose ToolUseID matches
// the assistant's tool_use ID, carrying the tool's output. This id correlation
// is the contract that makes multi-turn tool use work.
func TestRun_ToolResultThreadedWithMatchingID(t *testing.T) {
	fp := &fakeProvider{responses: []*CreateMessageResponse{
		toolUseResp("toolu_42", "echo", map[string]interface{}{"text": "hello"}),
		textResp("ok"),
	}}
	agent := &Agent{Provider: fp, Tools: []Tool{NewEchoTool()}}

	if _, err := agent.Run(context.Background(), "go"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// The SECOND request is the one that carries the tool_result.
	if len(fp.requests) < 2 {
		t.Fatalf("expected >=2 requests, got %d", len(fp.requests))
	}
	second := fp.requests[1]
	// Messages: [0]=user prompt, [1]=assistant tool_use, [2]=user tool_result.
	if len(second.Messages) != 3 {
		t.Fatalf("second request messages: %d want 3 (%+v)", len(second.Messages), second.Messages)
	}
	last := second.Messages[2]
	if last.Role != "user" || len(last.Content) != 1 {
		t.Fatalf("expected one user tool_result message, got %+v", last)
	}
	tr := last.Content[0]
	if tr.Type != "tool_result" || tr.ToolUseID != "toolu_42" {
		t.Fatalf("tool_result id mismatch: %+v", tr)
	}
	if got, _ := tr.ToolContent.(string); got != "hello" {
		t.Fatalf("tool output not threaded: %q", got)
	}
	// And the assistant tool_use turn must be present BEFORE the result.
	if second.Messages[1].Role != "assistant" || second.Messages[1].Content[0].Type != "tool_use" {
		t.Fatalf("assistant tool_use turn missing from history: %+v", second.Messages[1])
	}
}

// An unknown tool must not crash the loop: it comes back as an error
// tool_result so the model can recover. Here it then stops.
func TestRun_UnknownToolReportedAsErrorResult(t *testing.T) {
	fp := &fakeProvider{responses: []*CreateMessageResponse{
		toolUseResp("toolu_x", "does_not_exist", map[string]interface{}{}),
		textResp("recovered"),
	}}
	agent := &Agent{Provider: fp, Tools: []Tool{NewEchoTool()}}

	out, err := agent.Run(context.Background(), "use missing tool")
	if err != nil {
		t.Fatalf("loop should not error on unknown tool: %v", err)
	}
	if out != "recovered" {
		t.Fatalf("final text: %q", out)
	}
	second := fp.requests[1]
	tr := second.Messages[2].Content[0]
	if tr.Type != "tool_result" || !tr.IsError {
		t.Fatalf("expected error tool_result, got %+v", tr)
	}
	if s, _ := tr.ToolContent.(string); !strings.Contains(s, "unknown tool") {
		t.Fatalf("error result text: %q", s)
	}
}

// A model that keeps requesting tools forever must be stopped by MaxTurns.
func TestRun_AbortsAtMaxTurns(t *testing.T) {
	// Always request a tool; never stop. The default fallback won't be hit
	// because we provide enough scripted tool_use responses to exceed the cap.
	loopForever := make([]*CreateMessageResponse, 0, 10)
	for i := 0; i < 10; i++ {
		loopForever = append(loopForever, toolUseResp("id", "echo", map[string]interface{}{"text": "x"}))
	}
	fp := &fakeProvider{responses: loopForever}
	agent := &Agent{Provider: fp, Tools: []Tool{NewEchoTool()}, MaxTurns: 3}

	_, err := agent.Run(context.Background(), "loop")
	if err == nil {
		t.Fatalf("expected MaxTurns error, got nil")
	}
	if !strings.Contains(err.Error(), "MaxTurns=3") {
		t.Fatalf("error should mention MaxTurns=3: %v", err)
	}
	if fp.calls != 3 {
		t.Fatalf("provider calls: %d want exactly 3", fp.calls)
	}
}

// Even an empty user prompt still calls the provider exactly once.
func TestRun_EmptyPromptStillCallsProviderOnce(t *testing.T) {
	fp := &fakeProvider{responses: []*CreateMessageResponse{textResp("")}}
	agent := &Agent{Provider: fp, Tools: nil}

	if _, err := agent.Run(context.Background(), ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fp.calls != 1 {
		t.Fatalf("provider calls: %d want 1", fp.calls)
	}
	// The seeded message is a user text block, even when empty.
	first := fp.requests[0]
	if len(first.Messages) != 1 || first.Messages[0].Role != "user" {
		t.Fatalf("seed message wrong: %+v", first.Messages)
	}
}

// max_tokens is a distinct failure: the response was truncated mid-thought, so
// the loop refuses to pretend it finished.
func TestRun_MaxTokensIsAnError(t *testing.T) {
	fp := &fakeProvider{responses: []*CreateMessageResponse{
		{StopReason: "max_tokens", Content: []ContentBlock{{Type: "text", Text: "half a th"}}},
	}}
	agent := &Agent{Provider: fp}
	if _, err := agent.Run(context.Background(), "x"); err == nil {
		t.Fatalf("expected max_tokens error")
	}
}

// The Anthropic provider encodes a request into the native /v1/messages wire
// shape: tagged content blocks with omitempty suppressing irrelevant fields.
func TestAnthropicEncode_WireShape(t *testing.T) {
	req := CreateMessageRequest{
		System: "be brief",
		Messages: []Message{
			{Role: "user", Content: []ContentBlock{{Type: "text", Text: "hi"}}},
			{Role: "assistant", Content: []ContentBlock{
				{Type: "tool_use", ID: "toolu_1", Name: "echo", Input: map[string]interface{}{"text": "x"}},
			}},
			{Role: "user", Content: []ContentBlock{
				{Type: "tool_result", ToolUseID: "toolu_1", ToolContent: "x"},
			}},
		},
		Tools: []ToolSchema{NewEchoTool().Schema()},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// A text block must NOT carry tool fields (omitempty did its job).
	msgs := got["messages"].([]interface{})
	textBlock := msgs[0].(map[string]interface{})["content"].([]interface{})[0].(map[string]interface{})
	if textBlock["type"] != "text" || textBlock["text"] != "hi" {
		t.Fatalf("text block wrong: %+v", textBlock)
	}
	if _, present := textBlock["tool_use_id"]; present {
		t.Fatalf("text block leaked tool_use_id: %+v", textBlock)
	}
	if _, present := textBlock["input"]; present {
		t.Fatalf("text block leaked input: %+v", textBlock)
	}

	// A tool_use block must carry id/name/input.
	useBlock := msgs[1].(map[string]interface{})["content"].([]interface{})[0].(map[string]interface{})
	if useBlock["type"] != "tool_use" || useBlock["id"] != "toolu_1" || useBlock["name"] != "echo" {
		t.Fatalf("tool_use block wrong: %+v", useBlock)
	}

	// A tool_result block uses tool_use_id + content.
	resBlock := msgs[2].(map[string]interface{})["content"].([]interface{})[0].(map[string]interface{})
	if resBlock["type"] != "tool_result" || resBlock["tool_use_id"] != "toolu_1" || resBlock["content"] != "x" {
		t.Fatalf("tool_result block wrong: %+v", resBlock)
	}
	if got["system"] != "be brief" {
		t.Fatalf("system not encoded: %+v", got["system"])
	}
}
