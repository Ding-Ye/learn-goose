package main

import (
	"context"
	"fmt"
	"strings"
)

// ToolCategory mirrors the enum at crates/goose/src/agents/agent.rs L72-78.
// goose categorizes every tool so downstream code (s07's permission layer) can
// auto-approve reads but gate writes/shell. The router itself doesn't branch on
// the category — it just records it — but computing it here keeps the same
// seam upstream relies on.
type ToolCategory int

const (
	CategoryShell ToolCategory = iota // shell / bash / exec / run
	CategoryRead                      // read / view / cat / read_file
	CategoryWrite                     // write / edit / patch / write_file / edit_file
	CategoryOther                     // everything else (the MCP-tool default)
)

func (c ToolCategory) String() string {
	switch c {
	case CategoryShell:
		return "shell"
	case CategoryRead:
		return "read"
	case CategoryWrite:
		return "write"
	default:
		return "other"
	}
}

// categorizeTool is a direct port of crates/goose/src/agents/agent.rs L80-88.
//
// The model sees fully-qualified tool names ("developer__shell"), but the
// category depends only on the *local* name after the final "__" separator.
// Rust does `tool_name.rsplit("__").next()`; in Go we split and take the last
// element (falling back to the whole name when there is no "__").
func categorizeTool(toolName string) ToolCategory {
	local := toolName
	if i := strings.LastIndex(toolName, "__"); i >= 0 {
		local = toolName[i+len("__"):]
	}
	switch local {
	case "shell", "bash", "exec", "run":
		return CategoryShell
	case "read", "view", "cat", "read_file":
		return CategoryRead
	case "write", "edit", "patch", "write_file", "edit_file":
		return CategoryWrite
	default:
		return CategoryOther
	}
}

// handler is the unified call shape the router dispatches through. Both a local
// Tool and an Extension's MCPClient are adapted to this signature so the
// dispatch loop doesn't care which one backs a given name. Upstream achieves
// the same via dispatch_tool_call branching on is_frontend_tool /
// extension_manager (agent.rs L916-1058).
type handler struct {
	category ToolCategory
	call     func(ctx context.Context, args map[string]interface{}) (Content, error)
}

// Router maps a fully-qualified tool name to the handler that serves it. It is
// built once from local tools plus any MCP extensions, then drives Dispatch.
type Router struct {
	handlers map[string]handler
}

// NewRouter builds the handler table: local tools register under their bare
// schema name, while each extension's tools register under "<ext>__<tool>".
// Listing an extension's tools (tools/list) is exactly what goose does at
// extension-load time to populate the catalog it later routes against.
func NewRouter(ctx context.Context, local []Tool, exts []Extension) (*Router, error) {
	r := &Router{handlers: make(map[string]handler)}

	for _, t := range local {
		name := t.Schema().Name
		tool := t // capture per-iteration
		r.handlers[name] = handler{
			category: categorizeTool(name),
			call:     tool.Call,
		}
	}

	for _, ext := range exts {
		schemas, err := ext.Client.ListTools(ctx)
		if err != nil {
			return nil, fmt.Errorf("list tools for extension %q: %w", ext.Name, err)
		}
		client := ext.Client // capture
		for _, s := range schemas {
			qualified := ext.Name + "__" + s.Name
			local := s.Name // the bare name the MCP server expects in tools/call
			r.handlers[qualified] = handler{
				category: categorizeTool(qualified),
				call: func(ctx context.Context, args map[string]interface{}) (Content, error) {
					return client.CallTool(ctx, local, args)
				},
			}
		}
	}

	return r, nil
}

// names of every registered tool (sorted-free; used only for error context).
func (r *Router) has(name string) bool {
	_, ok := r.handlers[name]
	return ok
}

// Dispatch runs each tool request and returns one tool_result Content per
// request, in the same order, each tagged with the request's ID. This is the
// heart of agent.rs's request->response correlation: the model matches every
// tool_result back to its tool_use by id, so a missing or mismatched id breaks
// the conversation. We never drop a request — an unknown tool still yields a
// tool_result, just one flagged IsError (mirroring goose returning an
// ErrorData-backed result rather than aborting the turn).
func (r *Router) Dispatch(ctx context.Context, reqs []Content) []Content {
	results := make([]Content, 0, len(reqs))
	for _, req := range reqs {
		results = append(results, r.dispatchOne(ctx, req))
	}
	return results
}

// dispatchOne resolves a single tool_use request to its tool_result. It is the
// per-call slice of dispatch_tool_call (agent.rs L916-1058): look the tool up,
// run it, and wrap success or failure into a result block keyed by the request
// id. Errors never escape — they become error-flagged results — because the
// loop must always be able to hand the model a reply for every request it made.
func (r *Router) dispatchOne(ctx context.Context, req Content) Content {
	h, ok := r.handlers[req.Name]
	if !ok {
		// Unknown tool: still produce a matching tool_result so the model can
		// recover, rather than silently dropping the request.
		return errorResult(req.ID, fmt.Sprintf("unknown tool: %q", req.Name))
	}

	out, err := h.call(ctx, req.Input)
	if err != nil {
		return errorResult(req.ID, err.Error())
	}

	// Normalize whatever the handler returned into a tool_result keyed by the
	// request id. Handlers may return a bare text/result Content; we re-tag it
	// with the correct type + tool_use_id so correlation always holds.
	return Content{
		Type:      "tool_result",
		ToolUseID: req.ID,
		Result:    resultPayload(out),
		IsError:   out.IsError,
	}
}

// resultPayload extracts the carry-able payload from a handler's Content. A
// handler may hand back either a "tool_result" it already shaped (use its
// Result) or a plain "text" Content (use its Text). Keeping this tolerant means
// local tools can stay trivial while MCP tools return fully-formed results.
func resultPayload(c Content) interface{} {
	if c.Result != nil {
		return c.Result
	}
	return c.Text
}

// errorResult builds an error-flagged tool_result. goose wraps tool failures in
// CallToolResult::error (agent.rs L752-754, dispatch_tool_call's Err arms); the
// model sees is_error and can decide whether to retry or give up.
func errorResult(toolUseID, msg string) Content {
	return Content{
		Type:      "tool_result",
		ToolUseID: toolUseID,
		Result:    msg,
		IsError:   true,
	}
}
