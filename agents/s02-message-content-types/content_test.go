package main

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// Test 9: the demo output is pinned to testdata/expected.txt so the README's
// "expected output" stays honest. Regenerate with `go run . > testdata/expected.txt`.
func TestDemoMatchesGolden(t *testing.T) {
	var buf bytes.Buffer
	if err := demo(&buf); err != nil {
		t.Fatalf("demo: %v", err)
	}
	want, err := os.ReadFile("testdata/expected.txt")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("demo output drifted from testdata/expected.txt:\n--- got ---\n%s\n--- want ---\n%s", buf.String(), want)
	}
}

// roundTrip marshals a Content, unmarshals it back, and returns the result.
func roundTrip(t *testing.T, c Content) Content {
	t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal %s: %v", c.Type, err)
	}
	var back Content
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("unmarshal %s: %v (json=%s)", c.Type, err, data)
	}
	return back
}

// Test 1: a text block survives a marshal/unmarshal cycle and emits the
// expected Anthropic wire key, with no stray tool fields.
func TestTextRoundTrip(t *testing.T) {
	c := NewText("hello world")
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if got, want := string(data), `{"type":"text","text":"hello world"}`; got != want {
		t.Fatalf("wire mismatch:\n got=%s\nwant=%s", got, want)
	}
	back := roundTrip(t, c)
	if back.Type != ContentText || back.Text != "hello world" {
		t.Fatalf("round-trip lost data: %+v", back)
	}
}

// Test 2: a tool_use block round-trips and preserves its nested Input map.
func TestToolUseRoundTripWithInput(t *testing.T) {
	c := NewToolUse("toolu_01", "calculator", map[string]interface{}{
		"expression": "6 * 7",
		"precision":  float64(2), // JSON numbers decode as float64
	})
	back := roundTrip(t, c)
	if back.Type != ContentToolUse || back.ID != "toolu_01" || back.Name != "calculator" {
		t.Fatalf("tool_use header lost: %+v", back)
	}
	if !reflect.DeepEqual(back.Input, c.Input) {
		t.Fatalf("input map not preserved:\n got=%#v\nwant=%#v", back.Input, c.Input)
	}
}

// Test 3: a tool_result with is_error round-trips, and the wire uses key
// "content" (not "result") plus the is_error flag. This is the Anthropic shape.
func TestToolResultIsError(t *testing.T) {
	c := NewToolError("toolu_07", "boom")
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Decode into a generic map to inspect actual wire keys.
	var wire map[string]interface{}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	if wire["type"] != "tool_result" || wire["tool_use_id"] != "toolu_07" {
		t.Fatalf("wrong wire header: %v", wire)
	}
	if wire["content"] != "boom" {
		t.Fatalf("expected wire key 'content'='boom', got %v", wire["content"])
	}
	if wire["is_error"] != true {
		t.Fatalf("expected is_error=true on the wire, got %v", wire["is_error"])
	}
	back := roundTrip(t, c)
	if !back.IsError || back.Result != "boom" || back.ToolUseID != "toolu_07" {
		t.Fatalf("error result lost data: %+v", back)
	}
}

// A successful tool_result must NOT emit is_error (omitempty keeps the wire clean
// so the model never sees a spurious failure flag).
func TestToolResultSuccessOmitsIsError(t *testing.T) {
	data, err := json.Marshal(NewToolResult("toolu_08", "ok"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]interface{}
	_ = json.Unmarshal(data, &wire)
	if _, present := wire["is_error"]; present {
		t.Fatalf("is_error should be omitted for success, wire=%s", data)
	}
}

// Test 4: thinking is a first-class block that survives round-trip and is
// filterable out of a message via WithoutThinking / AsConcatText.
func TestThinkingFilterable(t *testing.T) {
	c := NewThinking("private chain of thought")
	back := roundTrip(t, c)
	if back.Type != ContentThinking || back.Thinking != "private chain of thought" {
		t.Fatalf("thinking lost: %+v", back)
	}

	m := AssistantMessage().
		WithContent(NewThinking("reasoning")).
		WithText("visible answer")
	if got := m.AsConcatText(); got != "visible answer" {
		t.Fatalf("AsConcatText should skip thinking, got %q", got)
	}
	filtered := m.WithoutThinking()
	if len(filtered.Content) != 1 || filtered.Content[0].Type != ContentText {
		t.Fatalf("WithoutThinking should leave only text, got %+v", filtered.Content)
	}
}

// Test 5: a full mixed-content message marshals to a valid Anthropic content
// array (object with role + content list), and each element keeps its own type.
func TestMixedContentMarshalsToAnthropicArray(t *testing.T) {
	m := AssistantMessage().
		WithContent(NewThinking("plan")).
		WithText("on it").
		WithToolUse("toolu_5", "shell", map[string]interface{}{"cmd": "ls"}).
		WithCreated(123)

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}

	// Shape check: top-level object with a content array of 3 typed elements.
	var probe struct {
		Role    string `json:"role"`
		Created int64  `json:"created"`
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		t.Fatalf("unmarshal probe: %v (json=%s)", err, data)
	}
	if probe.Role != "assistant" || probe.Created != 123 {
		t.Fatalf("message header wrong: %+v", probe)
	}
	wantTypes := []string{"thinking", "text", "tool_use"}
	if len(probe.Content) != len(wantTypes) {
		t.Fatalf("want %d content blocks, got %d", len(wantTypes), len(probe.Content))
	}
	for i, want := range wantTypes {
		if probe.Content[i].Type != want {
			t.Fatalf("content[%d] type = %q, want %q", i, probe.Content[i].Type, want)
		}
	}

	// Full round-trip equality on the union.
	var back Message
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("round-trip message: %v", err)
	}
	if !reflect.DeepEqual(back, m) {
		t.Fatalf("message round-trip mismatch:\n got=%#v\nwant=%#v", back, m)
	}
}

// Test 6: ToolRequests extracts exactly the tool_use blocks in order — this is
// the slice the agent loop branches on.
func TestToolRequestsExtraction(t *testing.T) {
	m := AssistantMessage().
		WithText("doing two things").
		WithToolUse("a", "read", nil).
		WithToolUse("b", "write", nil)
	reqs := m.ToolRequests()
	if len(reqs) != 2 || reqs[0].ID != "a" || reqs[1].ID != "b" {
		t.Fatalf("expected [a,b] tool requests, got %+v", reqs)
	}

	none := AssistantMessage().WithText("just talking")
	if got := none.ToolRequests(); len(got) != 0 {
		t.Fatalf("text-only message should have no tool requests, got %+v", got)
	}
}

// Test 7: unknown discriminants fail loudly in both directions rather than
// silently emitting/accepting malformed blocks.
func TestUnknownTypeErrors(t *testing.T) {
	if _, err := json.Marshal(Content{Type: "wat"}); err == nil {
		t.Fatal("marshalling an unknown content type should error")
	}
	if err := json.Unmarshal([]byte(`{"type":"wat"}`), new(Content)); err == nil {
		t.Fatal("unmarshalling an unknown content type should error")
	}
	if err := json.Unmarshal([]byte(`{"text":"no type"}`), new(Content)); err == nil {
		t.Fatal("missing discriminant should error")
	}
}

// Test 8: a tool_use with nil Input still marshals a valid empty object, since
// Anthropic requires input to be an object.
func TestToolUseEmptyInputIsObject(t *testing.T) {
	data, err := json.Marshal(NewToolUse("id1", "ping", nil))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]interface{}
	_ = json.Unmarshal(data, &wire)
	input, ok := wire["input"].(map[string]interface{})
	if !ok {
		t.Fatalf("input should be an object on the wire, got %T (%s)", wire["input"], data)
	}
	if len(input) != 0 {
		t.Fatalf("expected empty input object, got %v", input)
	}
}
