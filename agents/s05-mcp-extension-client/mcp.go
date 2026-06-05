// Package main (s05) is a minimal MCP (Model Context Protocol) extension client.
//
// goose has *no* built-in tools. Every capability — shell, file edits, web
// fetch — is an external "extension" that speaks MCP over JSON-RPC 2.0. The host
// (goose) spawns the extension, performs an `initialize` handshake, asks it for
// its tools (`tools/list`), and invokes them (`tools/call`). This chapter
// re-implements that client side.
//
// Upstream parallel: crates/goose/src/agents/mcp_client.rs L68-92 defines the
// `McpClientTrait` (list_tools / call_tool) and L433-501 wires a transport into
// an `McpClient`. Upstream uses the `rmcp` crate + tokio over a child process or
// HTTP; we hand-roll the few JSON-RPC frames we need over a pluggable Transport
// so the same client can run against an in-process fake server (hermetic tests)
// or a real subprocess (the StdioTransport below).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// jsonRPCVersion is the only protocol version JSON-RPC 2.0 permits.
const jsonRPCVersion = "2.0"

// mcpProtocolVersion is the MCP spec date we advertise in `initialize`. goose
// sends ProtocolVersion::V_2025_03_26 (mcp_client.rs L423); we echo a date
// string the same way — the fake server just records it.
const mcpProtocolVersion = "2025-03-26"

// ---------------------------------------------------------------------------
// JSON-RPC 2.0 envelopes
//
// Every MCP message is a JSON-RPC frame. A *request* carries an id + method +
// params; the server answers with a *response* carrying the same id and either
// a result or an error. (Notifications — id-less requests — exist in MCP too,
// e.g. `notifications/initialized`, but the three methods we need are all
// request/response, so we keep the envelope minimal.)
// ---------------------------------------------------------------------------

// rpcRequest is a JSON-RPC 2.0 request frame.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"` // always "2.0"
	ID      int             `json:"id"`      // correlates the matching response
	Method  string          `json:"method"`  // "initialize" | "tools/list" | "tools/call"
	Params  json.RawMessage `json:"params,omitempty"`
}

// rpcResponse is a JSON-RPC 2.0 response frame. Exactly one of Result / Error is
// set, per spec.
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError is the JSON-RPC 2.0 error object. Code is a machine-readable number;
// the MCP / JSON-RPC reserved range includes -32601 (method not found) and
// -32602 (invalid params), which our fake server uses for unknown tools.
type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// ---------------------------------------------------------------------------
// MCP payload shapes (the `params` / `result` bodies)
// ---------------------------------------------------------------------------

// ToolSchema mirrors the shared catalog (plan.md "Shared types catalog") and the
// MCP `Tool` object: a name, a human description, and a JSON-Schema for inputs.
type ToolSchema struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"inputSchema"`
}

// initializeParams is the body of the `initialize` request.
type initializeParams struct {
	ProtocolVersion string                 `json:"protocolVersion"`
	ClientInfo      implementation         `json:"clientInfo"`
	Capabilities    map[string]interface{} `json:"capabilities"`
}

// implementation names the side of the connection (client or server).
type implementation struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// InitializeResult is what the server returns from `initialize`: its own
// identity, the protocol version it agreed on, and (optionally) free-form
// instructions the host can prepend to the system prompt.
type InitializeResult struct {
	ProtocolVersion string                 `json:"protocolVersion"`
	ServerInfo      implementation         `json:"serverInfo"`
	Capabilities    map[string]interface{} `json:"capabilities"`
	Instructions    string                 `json:"instructions,omitempty"`
}

// listToolsResult is the body of the `tools/list` response.
type listToolsResult struct {
	Tools []ToolSchema `json:"tools"`
}

// callToolParams is the body of the `tools/call` request.
type callToolParams struct {
	Name      string                 `json:"name"`
	Arguments map[string]interface{} `json:"arguments,omitempty"`
}

// CallToolResult is the body of the `tools/call` response. MCP returns content
// as a list of typed blocks (we only model text) plus an isError flag — a *tool*
// failure (e.g. "file not found") is a normal result with isError=true, distinct
// from a *protocol* error (rpcError) like "no such tool".
type CallToolResult struct {
	Content []TextContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// TextContent is one MCP text content block.
type TextContent struct {
	Type string `json:"type"` // always "text" here
	Text string `json:"text"`
}

// Text concatenates all text blocks — a convenience for callers that just want
// a string back.
func (r CallToolResult) Text() string {
	out := ""
	for _, c := range r.Content {
		out += c.Text
	}
	return out
}

// ---------------------------------------------------------------------------
// Transport — the seam that makes tests hermetic
// ---------------------------------------------------------------------------

// Transport is the byte-level pipe between client and server. The client only
// knows how to round-trip one request frame to one response frame; *how* those
// bytes travel (a goroutine + channels, or a subprocess's stdin/stdout) is the
// Transport's job.
//
// This single interface is the reason s05's tests are reliable: production can
// use StdioTransport (a real `os/exec` child), while `go test` uses
// inProcessTransport (fakeserver.go) — no subprocess, no flakiness, no PATH.
type Transport interface {
	// RoundTrip sends one JSON-RPC request and returns the matching response.
	RoundTrip(ctx context.Context, req rpcRequest) (rpcResponse, error)
	// Close releases the transport (e.g. terminates the child process).
	Close() error
}

// ---------------------------------------------------------------------------
// McpClient — the host-side handle to one extension
// ---------------------------------------------------------------------------

// McpClient drives one MCP extension over a Transport. It owns the JSON-RPC id
// counter (so every request gets a unique, monotonically increasing id) and
// caches the server's InitializeResult after the handshake.
//
// Mirrors crates/goose/src/agents/mcp_client.rs L433-441 (the `McpClient`
// struct) and the trait methods at L68-92.
type McpClient struct {
	transport Transport

	mu         sync.Mutex // guards nextID
	nextID     int
	serverInfo *InitializeResult
}

// NewClient wraps a Transport in an McpClient. Call Initialize before ListTools
// or CallTool — the MCP spec forbids other requests before the handshake.
func NewClient(t Transport) *McpClient {
	return &McpClient{transport: t}
}

// call allocates the next id, marshals params, round-trips the frame, and
// surfaces a protocol-level rpcError as a Go error. The id correlation is the
// load-bearing invariant: with a real subprocess, responses can interleave, and
// matching ids is the only way to pair a reply with its request.
func (c *McpClient) call(ctx context.Context, method string, params interface{}, out interface{}) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()

	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("marshal %s params: %w", method, err)
		}
		raw = b
	}

	resp, err := c.transport.RoundTrip(ctx, rpcRequest{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Method:  method,
		Params:  raw,
	})
	if err != nil {
		return fmt.Errorf("%s transport: %w", method, err)
	}
	if resp.ID != id {
		return fmt.Errorf("%s: response id %d != request id %d", method, resp.ID, id)
	}
	if resp.Error != nil {
		return resp.Error // protocol error, e.g. unknown method/tool
	}
	if out != nil {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("%s decode result: %w", method, err)
		}
	}
	return nil
}

// Initialize performs the MCP handshake. The host announces its protocol version
// and identity; the server replies with its own. We cache the result so callers
// can read the server's instructions later.
func (c *McpClient) Initialize(ctx context.Context) (*InitializeResult, error) {
	params := initializeParams{
		ProtocolVersion: mcpProtocolVersion,
		ClientInfo:      implementation{Name: "learn-goose", Version: "s05"},
		Capabilities:    map[string]interface{}{},
	}
	var res InitializeResult
	if err := c.call(ctx, "initialize", params, &res); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.serverInfo = &res
	c.mu.Unlock()
	return &res, nil
}

// ListTools fetches the extension's tool catalog. The schemas returned here are
// exactly what s06 will register in its dispatch router and what gets advertised
// to the LLM as available tools.
//
// (MCP paginates tools/list with a cursor; like the plan's minimal subset we
// fetch a single page — see the doc's "Reading notes" for why that's enough.)
func (c *McpClient) ListTools(ctx context.Context) ([]ToolSchema, error) {
	if c.Info() == nil {
		return nil, fmt.Errorf("ListTools: call Initialize first")
	}
	var res listToolsResult
	if err := c.call(ctx, "tools/list", struct{}{}, &res); err != nil {
		return nil, err
	}
	return res.Tools, nil
}

// CallTool invokes one tool by name with JSON arguments. An unknown tool comes
// back as a protocol rpcError (returned as a Go error); a tool that ran but
// failed comes back as a CallToolResult with IsError=true.
func (c *McpClient) CallTool(ctx context.Context, name string, args map[string]interface{}) (*CallToolResult, error) {
	if c.Info() == nil {
		return nil, fmt.Errorf("CallTool: call Initialize first")
	}
	var res CallToolResult
	if err := c.call(ctx, "tools/call", callToolParams{Name: name, Arguments: args}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Info returns the cached handshake result, or nil if Initialize hasn't run.
func (c *McpClient) Info() *InitializeResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverInfo
}

// Close shuts down the underlying transport.
func (c *McpClient) Close() error { return c.transport.Close() }
