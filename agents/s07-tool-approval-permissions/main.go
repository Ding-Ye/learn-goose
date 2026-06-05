package main

import (
	"context"
	"fmt"
	"os"
	"time"
)

// main demonstrates the approval gate over a small tool table. It does NOT talk
// to an LLM — instead it feeds a fixed list of tool requests through
// approveAndDispatch and prints the verdict + result of each, so the transcript
// is byte-exact (testdata/expected.txt).
//
// The four requests are chosen to exercise every branch of the policy:
//
//	read         -> read-only fast path, auto-approved, no prompt
//	write (#1)   -> not cached -> the auto-approver answers always_allow -> runs + cached
//	write (#2)   -> now served from cache, NO prompt -> runs
//	delete       -> the auto-approver answers deny_once -> declined tool_result
//
// A real host would Resolve() from a UI/CLI on a human's click; here a small
// goroutine plays the human deterministically.
func main() {
	verbose := hasFlag("-v")

	gate := NewApprovalGate(map[string]Tool{
		"read":   readTool{},
		"write":  writeTool{},
		"delete": deleteTool{},
	})

	// The scripted "human": map a tool name to the verdict it will give the
	// first time it is asked. read is never asked (read-only); write is approved
	// "always" so the second write hits the cache; delete is refused once.
	verdicts := map[string]PermissionDecision{
		"write":  AlwaysAllow,
		"delete": DenyOnce,
	}

	// Drive the four requests.
	requests := []Content{
		{Type: "tool_use", ID: "r1", Name: "read", Input: map[string]interface{}{"path": "notes.txt"}},
		{Type: "tool_use", ID: "r2", Name: "write", Input: map[string]interface{}{"path": "a.txt", "data": "hi"}},
		{Type: "tool_use", ID: "r3", Name: "write", Input: map[string]interface{}{"path": "b.txt", "data": "yo"}},
		{Type: "tool_use", ID: "r4", Name: "delete", Input: map[string]interface{}{"path": "a.txt"}},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, req := range requests {
		// Spawn the scripted human: if this tool will prompt (not read-only and
		// not yet cached), park the verdict so Await unblocks. We start the
		// responder BEFORE approveAndDispatch; Resolve is a no-op if no prompt
		// happens (read-only / cached), so this is always safe.
		if v, ok := verdicts[req.Name]; ok {
			go gate.Router.Resolve(req.ID, v)
		}

		// Classify HOW the verdict was reached, for the transcript. We must read
		// this BEFORE approveAndDispatch, because dispatch may populate the cache.
		how := classify(gate, req)

		result, err := gate.approveAndDispatch(ctx, req)
		printOutcome(req, how, result, err, verbose)
	}
}

// classify reports how the gate will reach its verdict, so the demo can show the
// read-only / cached / asked distinction (cached is the proof always_allow stuck).
func classify(g *ApprovalGate, req Content) string {
	switch {
	case isReadOnly(req.Name):
		return "read-only"
	default:
		if _, ok := g.Store.Lookup(req.Name); ok {
			return "cached"
		}
		return "asked"
	}
}

// printOutcome renders one request's result. The tool_result content is either
// the tool's output or the declined/error text; IsError flags the difference.
func printOutcome(req Content, how string, result Content, err error, verbose bool) {
	if err != nil {
		fmt.Printf("[s07] %-6s (%s) -> ERROR: %v\n", req.Name, how, err)
		return
	}
	status := "ok"
	if result.IsError {
		status = "declined"
	}
	fmt.Printf("[s07] %-6s (%s) -> %s: %v\n", req.Name, how, status, result.Result)
	if verbose {
		fmt.Printf("       tool_use_id=%s is_error=%v\n", result.ToolUseID, result.IsError)
	}
}

func hasFlag(name string) bool {
	for _, a := range os.Args[1:] {
		if a == name {
			return true
		}
	}
	return false
}

// ----------------------------------------------------------------------------
// Demo tools — trivial in-process handlers so the focus stays on the gate.
// ----------------------------------------------------------------------------

type readTool struct{}

func (readTool) Schema() ToolSchema {
	return ToolSchema{Name: "read", Description: "Read a file (read-only)."}
}
func (readTool) Call(_ context.Context, args map[string]interface{}) (Content, error) {
	return textResult(fmt.Sprintf("contents of %v", args["path"])), nil
}

type writeTool struct{}

func (writeTool) Schema() ToolSchema {
	return ToolSchema{Name: "write", Description: "Write a file (mutating)."}
}
func (writeTool) Call(_ context.Context, args map[string]interface{}) (Content, error) {
	return textResult(fmt.Sprintf("wrote %v", args["path"])), nil
}

type deleteTool struct{}

func (deleteTool) Schema() ToolSchema {
	return ToolSchema{Name: "delete", Description: "Delete a file (destructive)."}
}
func (deleteTool) Call(_ context.Context, args map[string]interface{}) (Content, error) {
	return textResult(fmt.Sprintf("deleted %v", args["path"])), nil
}

// textResult builds a successful tool_result. approveAndDispatch fills in the
// ToolUseID, so handlers only supply the payload.
func textResult(text string) Content {
	return Content{Type: "tool_result", Result: text}
}
