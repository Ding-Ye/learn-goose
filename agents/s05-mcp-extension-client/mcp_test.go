package main

import (
	"context"
	"strings"
	"testing"
)

// All tests use the in-process transport (fakeserver.go) so they are hermetic:
// no subprocess, no PATH, no timing. The os/exec StdioTransport is exercised by
// the demo (main.go -exec), not the test suite — per the plan, tests must be
// reliable.

func newTestClient(t *testing.T) *McpClient {
	t.Helper()
	c := newInProcessClient()
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// 1. initialize handshake: client announces, server replies with its identity
// and the agreed protocol version, and the result is cached on the client.
func TestInitializeHandshake(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()

	if c.Info() != nil {
		t.Fatal("Info() should be nil before Initialize")
	}

	res, err := c.Initialize(ctx)
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if res.ServerInfo.Name != "fake-mcp" {
		t.Errorf("server name = %q, want fake-mcp", res.ServerInfo.Name)
	}
	if res.ProtocolVersion != mcpProtocolVersion {
		t.Errorf("protocol = %q, want %q", res.ProtocolVersion, mcpProtocolVersion)
	}
	if res.Instructions == "" {
		t.Error("expected non-empty instructions")
	}
	if c.Info() == nil {
		t.Error("Info() should be cached after Initialize")
	}
}

// 2. tools/list returns the schema catalog the LLM (and s06's router) will use.
func TestListToolsSchema(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	if _, err := c.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("got %d tools, want 2", len(tools))
	}

	byName := map[string]ToolSchema{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	echo, ok := byName["echo"]
	if !ok {
		t.Fatal("missing echo tool")
	}
	if echo.Description == "" {
		t.Error("echo description should not be empty")
	}
	// The input schema must round-trip as JSON-Schema (object with properties).
	if echo.InputSchema["type"] != "object" {
		t.Errorf("echo inputSchema type = %v, want object", echo.InputSchema["type"])
	}
	if _, ok := echo.InputSchema["properties"]; !ok {
		t.Error("echo inputSchema should have properties")
	}
	if _, ok := byName["add"]; !ok {
		t.Error("missing add tool")
	}
}

// 3. tools/call returns a successful result with text content.
func TestCallToolResult(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	if _, err := c.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	echo, err := c.CallTool(ctx, "echo", map[string]interface{}{"text": "hello"})
	if err != nil {
		t.Fatalf("CallTool echo: %v", err)
	}
	if echo.IsError {
		t.Error("echo should not be an error result")
	}
	if echo.Text() != "hello" {
		t.Errorf("echo text = %q, want hello", echo.Text())
	}

	add, err := c.CallTool(ctx, "add", map[string]interface{}{"a": 40, "b": 2})
	if err != nil {
		t.Fatalf("CallTool add: %v", err)
	}
	if add.Text() != "42" {
		t.Errorf("add result = %q, want 42", add.Text())
	}
}

// 4. an unknown tool comes back as a JSON-RPC protocol error (a Go error),
// distinct from a result. The reserved code -32602 (invalid params) is used.
func TestUnknownToolJSONRPCError(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	if _, err := c.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	res, err := c.CallTool(ctx, "does-not-exist", nil)
	if err == nil {
		t.Fatal("expected error for unknown tool, got nil")
	}
	if res != nil {
		t.Error("result should be nil on protocol error")
	}
	var rpcErr *rpcError
	if !asRPCError(err, &rpcErr) {
		t.Fatalf("error is not an *rpcError: %v", err)
	}
	if rpcErr.Code != -32602 {
		t.Errorf("error code = %d, want -32602", rpcErr.Code)
	}
	if !strings.Contains(rpcErr.Message, "does-not-exist") {
		t.Errorf("message %q should mention the tool name", rpcErr.Message)
	}
}

// 5. clean shutdown: after Close, the transport refuses further requests.
func TestCleanShutdown(t *testing.T) {
	c := newInProcessClient()
	ctx := context.Background()
	if _, err := c.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// A call after Close must fail rather than hang or panic.
	if _, err := c.ListTools(ctx); err == nil {
		t.Error("ListTools after Close should error")
	}
}

// 6. a tool that runs but rejects its arguments returns IsError=true — a *tool*
// failure, NOT a protocol error. This distinction is core to MCP.
func TestToolErrorVsProtocolError(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	if _, err := c.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// echo with a missing/non-string arg: the tool ran, but flagged an error.
	res, err := c.CallTool(ctx, "echo", map[string]interface{}{"text": 123})
	if err != nil {
		t.Fatalf("CallTool should not return a Go error for a tool-level failure: %v", err)
	}
	if !res.IsError {
		t.Error("expected IsError=true for bad arguments")
	}
	if res.Text() == "" {
		t.Error("expected an explanatory error message in content")
	}
}

// 7. the must-initialize guard: ListTools/CallTool before Initialize fail fast
// with a clear message rather than sending an out-of-order request.
func TestRequiresInitialize(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()

	if _, err := c.ListTools(ctx); err == nil {
		t.Error("ListTools before Initialize should error")
	}
	if _, err := c.CallTool(ctx, "echo", nil); err == nil {
		t.Error("CallTool before Initialize should error")
	}
}

// 8. id correlation: each request gets a fresh, increasing JSON-RPC id, and the
// client rejects a response whose id doesn't match. We assert the monotonic id
// via a spy transport so the invariant is pinned even though the in-process
// server always echoes the right id.
func TestRequestIDsAreUniqueAndChecked(t *testing.T) {
	ctx := context.Background()

	// Spy: record ids, echo them back correctly.
	spy := &idSpyTransport{inner: &inProcessTransport{server: newFakeServer()}}
	c := NewClient(spy)
	if _, err := c.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(spy.ids) != 2 || spy.ids[0] != 1 || spy.ids[1] != 2 {
		t.Errorf("ids = %v, want [1 2]", spy.ids)
	}

	// Mismatch: a transport that returns the wrong id must be rejected.
	bad := NewClient(&badIDTransport{})
	if _, err := bad.Initialize(ctx); err == nil {
		t.Error("expected error when response id != request id")
	}
}

// --- test helpers -----------------------------------------------------------

func asRPCError(err error, target **rpcError) bool {
	if e, ok := err.(*rpcError); ok {
		*target = e
		return true
	}
	return false
}

type idSpyTransport struct {
	inner Transport
	ids   []int
}

func (s *idSpyTransport) RoundTrip(ctx context.Context, req rpcRequest) (rpcResponse, error) {
	s.ids = append(s.ids, req.ID)
	return s.inner.RoundTrip(ctx, req)
}
func (s *idSpyTransport) Close() error { return s.inner.Close() }

// badIDTransport always answers with id 999 to prove the client checks ids.
type badIDTransport struct{}

func (badIDTransport) RoundTrip(_ context.Context, req rpcRequest) (rpcResponse, error) {
	return rpcResponse{JSONRPC: jsonRPCVersion, ID: 999, Result: mustMarshal(InitializeResult{})}, nil
}
func (badIDTransport) Close() error { return nil }
