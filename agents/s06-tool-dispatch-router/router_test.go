package main

import (
	"context"
	"errors"
	"testing"
)

// --- helpers ---------------------------------------------------------------

// staticTool is a configurable local tool for tests.
type staticTool struct {
	name string
	out  Content
	err  error
}

func (s staticTool) Schema() ToolSchema { return ToolSchema{Name: s.name} }
func (s staticTool) Call(_ context.Context, _ map[string]interface{}) (Content, error) {
	return s.out, s.err
}

// recordingClient is a fake MCPClient that exposes one tool and records the
// bare name it was asked to call (proving the qualified name is stripped).
type recordingClient struct {
	tool     string
	out      Content
	listErr  error
	called   string
	callArgs map[string]interface{}
}

func (c *recordingClient) ListTools(_ context.Context) ([]ToolSchema, error) {
	if c.listErr != nil {
		return nil, c.listErr
	}
	return []ToolSchema{{Name: c.tool}}, nil
}
func (c *recordingClient) CallTool(_ context.Context, name string, args map[string]interface{}) (Content, error) {
	c.called = name
	c.callArgs = args
	return c.out, nil
}

// --- tests -----------------------------------------------------------------

// Test 1: categorizeTool maps local names (after the final "__") to categories.
func TestCategorizeToolMapping(t *testing.T) {
	cases := map[string]ToolCategory{
		"shell":             CategoryShell,
		"developer__bash":   CategoryShell,
		"exec":              CategoryShell,
		"ext__sub__run":     CategoryShell, // only the suffix after the LAST "__"
		"read":              CategoryRead,
		"fs__read_file":     CategoryRead,
		"write":             CategoryWrite,
		"fs__edit_file":     CategoryWrite,
		"calc__add":         CategoryOther,
		"weird":             CategoryOther,
		"__":                CategoryOther, // empty local name -> Other
		"developer__shell_": CategoryOther, // trailing underscore is not "shell"
	}
	for name, want := range cases {
		if got := categorizeTool(name); got != want {
			t.Errorf("categorizeTool(%q) = %s, want %s", name, got, want)
		}
	}
}

// Test 2: a request routes to its local handler and the result is tagged with
// the request id and the correct tool_result type.
func TestDispatchRoutesToLocalHandler(t *testing.T) {
	r, err := NewRouter(context.Background(),
		[]Tool{staticTool{name: "echo", out: Content{Type: "text", Text: "pong"}}}, nil)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	if !r.has("echo") {
		t.Fatal("router should contain echo")
	}

	res := r.Dispatch(context.Background(),
		[]Content{{Type: "tool_use", ID: "abc", Name: "echo"}})
	if len(res) != 1 {
		t.Fatalf("want 1 result, got %d", len(res))
	}
	got := res[0]
	if got.Type != "tool_result" {
		t.Errorf("Type = %q, want tool_result", got.Type)
	}
	if got.ToolUseID != "abc" {
		t.Errorf("ToolUseID = %q, want abc", got.ToolUseID)
	}
	if got.IsError {
		t.Error("IsError should be false")
	}
	if got.Result != "pong" {
		t.Errorf("Result = %v, want pong", got.Result)
	}
}

// Test 3: two requests produce two results, in order, each carrying the right id.
func TestDispatchCorrelatesByID(t *testing.T) {
	r, err := NewRouter(context.Background(), []Tool{
		staticTool{name: "a", out: Content{Type: "text", Text: "ra"}},
		staticTool{name: "b", out: Content{Type: "text", Text: "rb"}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}

	res := r.Dispatch(context.Background(), []Content{
		{Type: "tool_use", ID: "id-a", Name: "a"},
		{Type: "tool_use", ID: "id-b", Name: "b"},
	})
	if len(res) != 2 {
		t.Fatalf("want 2 results, got %d", len(res))
	}
	if res[0].ToolUseID != "id-a" || res[0].Result != "ra" {
		t.Errorf("result[0] = %+v, want id-a/ra", res[0])
	}
	if res[1].ToolUseID != "id-b" || res[1].Result != "rb" {
		t.Errorf("result[1] = %+v, want id-b/rb", res[1])
	}
}

// Test 4: an unknown tool yields a matching, error-flagged tool_result rather
// than being dropped or aborting the batch.
func TestDispatchUnknownToolErrorResponse(t *testing.T) {
	r, err := NewRouter(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}

	res := r.Dispatch(context.Background(),
		[]Content{{Type: "tool_use", ID: "x", Name: "nope"}})
	if len(res) != 1 {
		t.Fatalf("want 1 result, got %d", len(res))
	}
	if !res[0].IsError {
		t.Error("unknown tool should set IsError")
	}
	if res[0].ToolUseID != "x" {
		t.Errorf("ToolUseID = %q, want x", res[0].ToolUseID)
	}
	if res[0].Type != "tool_result" {
		t.Errorf("Type = %q, want tool_result", res[0].Type)
	}
}

// Test 5: an extension tool routes through its MCP client. The router registers
// it under "<ext>__<tool>" but the client is called with the bare local name.
func TestDispatchExtensionRoutesViaMCP(t *testing.T) {
	client := &recordingClient{tool: "add", out: Content{Type: "text", Text: "5"}}
	r, err := NewRouter(context.Background(), nil,
		[]Extension{{Name: "calc", Client: client}})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	if !r.has("calc__add") {
		t.Fatal("router should contain calc__add")
	}

	res := r.Dispatch(context.Background(), []Content{{
		Type: "tool_use", ID: "e1", Name: "calc__add",
		Input: map[string]interface{}{"a": 2.0, "b": 3.0},
	}})
	if len(res) != 1 || res[0].IsError {
		t.Fatalf("unexpected result: %+v", res)
	}
	if client.called != "add" {
		t.Errorf("client called with %q, want bare name add", client.called)
	}
	if res[0].ToolUseID != "e1" || res[0].Result != "5" {
		t.Errorf("result = %+v, want e1/5", res[0])
	}
}

// Test 6: a handler that returns an error becomes an error-flagged result keyed
// by the request id (the loop never propagates the error upward).
func TestDispatchHandlerErrorBecomesResult(t *testing.T) {
	r, err := NewRouter(context.Background(),
		[]Tool{staticTool{name: "boom", err: errors.New("kaboom")}}, nil)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}

	res := r.Dispatch(context.Background(),
		[]Content{{Type: "tool_use", ID: "z", Name: "boom"}})
	if len(res) != 1 {
		t.Fatalf("want 1 result, got %d", len(res))
	}
	if !res[0].IsError {
		t.Error("handler error should set IsError")
	}
	if res[0].ToolUseID != "z" {
		t.Errorf("ToolUseID = %q, want z", res[0].ToolUseID)
	}
	if res[0].Result != "kaboom" {
		t.Errorf("Result = %v, want kaboom", res[0].Result)
	}
}

// Test 7: ListTools failure during construction surfaces as a build error.
func TestNewRouterExtensionListError(t *testing.T) {
	client := &recordingClient{listErr: errors.New("spawn failed")}
	_, err := NewRouter(context.Background(), nil,
		[]Extension{{Name: "broken", Client: client}})
	if err == nil {
		t.Fatal("expected error from failing ListTools")
	}
}
