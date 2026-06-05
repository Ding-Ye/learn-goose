package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// fakeServer is a tiny, in-repo MCP server: it answers `initialize`,
// `tools/list`, and `tools/call` for a fixed set of demo tools. It has zero
// dependencies and runs in-process, which is what makes the test suite hermetic.
//
// It is the moral equivalent of a real extension (e.g. crates/goose-mcp/), just
// small enough to read in one sitting. The same handler is reused two ways:
//   - inProcessTransport calls handle() directly (tests + default demo).
//   - serveStdio() runs it as an NDJSON loop over stdin/stdout (subprocess demo).
type fakeServer struct {
	name string
}

func newFakeServer() *fakeServer { return &fakeServer{name: "fake-mcp"} }

// fakeTools is the catalog this server advertises. echo round-trips its input;
// add sums two numbers — enough to show schema discovery and real arguments.
func fakeTools() []ToolSchema {
	return []ToolSchema{
		{
			Name:        "echo",
			Description: "Echo back the provided text.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"text": map[string]interface{}{"type": "string"},
				},
				"required": []interface{}{"text"},
			},
		},
		{
			Name:        "add",
			Description: "Add two integers a and b.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"a": map[string]interface{}{"type": "number"},
					"b": map[string]interface{}{"type": "number"},
				},
				"required": []interface{}{"a", "b"},
			},
		},
	}
}

// handle is the heart of the server: dispatch one JSON-RPC request to one
// response. This is the server-side mirror of McpClient.call.
func (s *fakeServer) handle(req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: jsonRPCVersion, ID: req.ID}

	switch req.Method {
	case "initialize":
		resp.Result = mustMarshal(InitializeResult{
			ProtocolVersion: mcpProtocolVersion,
			ServerInfo:      implementation{Name: s.name, Version: "0.1.0"},
			Capabilities:    map[string]interface{}{"tools": map[string]interface{}{}},
			Instructions:    "A demo MCP server exposing echo and add.",
		})

	case "tools/list":
		resp.Result = mustMarshal(listToolsResult{Tools: fakeTools()})

	case "tools/call":
		resp = s.callTool(req)

	default:
		// JSON-RPC reserved code for an unknown method.
		resp.Error = &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
	return resp
}

// callTool runs one tool. Note the two distinct failure modes:
//   - unknown tool name      -> protocol rpcError (code -32602)
//   - tool ran but rejected  -> CallToolResult{IsError: true}  (e.g. missing arg)
func (s *fakeServer) callTool(req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: jsonRPCVersion, ID: req.ID}

	var p callToolParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		resp.Error = &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}
		return resp
	}

	switch p.Name {
	case "echo":
		text, ok := p.Arguments["text"].(string)
		if !ok {
			resp.Result = mustMarshal(toolErr("echo requires a string 'text' argument"))
			return resp
		}
		resp.Result = mustMarshal(toolText(text))

	case "add":
		a, aok := p.Arguments["a"].(float64) // JSON numbers decode to float64
		b, bok := p.Arguments["b"].(float64)
		if !aok || !bok {
			resp.Result = mustMarshal(toolErr("add requires numeric 'a' and 'b'"))
			return resp
		}
		resp.Result = mustMarshal(toolText(fmt.Sprintf("%d", int(a)+int(b))))

	default:
		// Unknown *tool* (vs unknown method) — still a protocol-level error.
		resp.Error = &rpcError{Code: -32602, Message: "unknown tool: " + p.Name}
	}
	return resp
}

// serveStdio runs the server as a newline-delimited JSON loop, reading requests
// from r and writing responses to w. main.go's `-serve` mode uses this so the
// StdioTransport demo has a real subprocess to talk to.
func (s *fakeServer) serveStdio(r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	enc := json.NewEncoder(w)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue // ignore malformed input line
		}
		if err := enc.Encode(s.handle(req)); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// ---------------------------------------------------------------------------
// inProcessTransport — the Transport tests use.
//
// It calls the server's handle() directly. No goroutines, no pipes, no
// subprocess: every RoundTrip is a deterministic function call, so tests can
// never hang or race. This is the whole reason the Transport seam exists.
// ---------------------------------------------------------------------------

type inProcessTransport struct {
	server *fakeServer
	closed bool
}

// newInProcessClient is the one-liner tests use to get a ready Transport-backed
// client (still un-initialized — the test calls Initialize itself).
func newInProcessClient() *McpClient {
	return NewClient(&inProcessTransport{server: newFakeServer()})
}

func (t *inProcessTransport) RoundTrip(_ context.Context, req rpcRequest) (rpcResponse, error) {
	if t.closed {
		return rpcResponse{}, fmt.Errorf("transport closed")
	}
	return t.server.handle(req), nil
}

func (t *inProcessTransport) Close() error {
	t.closed = true
	return nil
}

// mustMarshal panics only on a programmer error (a non-serializable struct
// literal we wrote ourselves), never on runtime input.
func mustMarshal(v interface{}) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func toolText(s string) CallToolResult {
	return CallToolResult{Content: []TextContent{{Type: "text", Text: s}}}
}

func toolErr(s string) CallToolResult {
	return CallToolResult{Content: []TextContent{{Type: "text", Text: s}}, IsError: true}
}
