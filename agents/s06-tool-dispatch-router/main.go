package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

// main demonstrates the tool-dispatch router end to end:
//
//	model emits []tool_use  ->  Router.Dispatch  ->  []tool_result (by id)
//
// We wire one *local* tool ("echo") and one *MCP extension* ("calc", backed by
// an in-process fake client standing in for the s05 subprocess), then feed the
// router a batch of requests the way a model would — including one for a tool
// that does not exist — and print the id-correlated results.
//
//	go run .        # run the demo
//	go run . -v     # also print each request's category
func main() {
	verbose := false
	for _, a := range os.Args[1:] {
		if a == "-v" {
			verbose = true
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	router, err := NewRouter(ctx,
		[]Tool{echoTool{}},
		[]Extension{{Name: "calc", Client: fakeCalcClient{}}},
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "build router:", err)
		os.Exit(1)
	}

	// A batch of tool requests, exactly as they would arrive inside one
	// assistant message. Note the fully-qualified extension name "calc__add"
	// and the deliberately bogus "ghost__vanish".
	reqs := []Content{
		{Type: "tool_use", ID: "t1", Name: "echo", Input: map[string]interface{}{"text": "hi"}},
		{Type: "tool_use", ID: "t2", Name: "calc__add", Input: map[string]interface{}{"a": 2.0, "b": 3.0}},
		{Type: "tool_use", ID: "t3", Name: "ghost__vanish", Input: nil},
	}

	if verbose {
		fmt.Println("[s06] categories:")
		for _, req := range reqs {
			fmt.Printf("       %-14s -> %s\n", req.Name, categorizeTool(req.Name))
		}
	}

	results := router.Dispatch(ctx, reqs)

	fmt.Printf("[s06] dispatched %d requests -> %d results\n", len(reqs), len(results))
	for _, res := range results {
		fmt.Printf("       id=%s isError=%-5v result=%s\n",
			res.ToolUseID, res.IsError, formatResult(res.Result))
	}
}

// formatResult renders a tool_result payload for the demo transcript.
func formatResult(v interface{}) string {
	return strings.TrimSpace(fmt.Sprintf("%v", v))
}

// ---------------------------------------------------------------------------
// A local tool (no subprocess) — the simplest handler the router can hold.
// ---------------------------------------------------------------------------

type echoTool struct{}

func (echoTool) Schema() ToolSchema {
	return ToolSchema{
		Name:        "echo",
		Description: "Echo back the provided text.",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": map[string]interface{}{"text": map[string]interface{}{"type": "string"}},
		},
	}
}

func (echoTool) Call(_ context.Context, args map[string]interface{}) (Content, error) {
	text, _ := args["text"].(string)
	return Content{Type: "text", Text: text}, nil
}

// ---------------------------------------------------------------------------
// An MCP extension client — in-process stand-in for s05's StdioClient. It
// exposes one tool, "add"; the router registers it as "calc__add".
// ---------------------------------------------------------------------------

type fakeCalcClient struct{}

func (fakeCalcClient) ListTools(_ context.Context) ([]ToolSchema, error) {
	return []ToolSchema{{
		Name:        "add",
		Description: "Add two numbers a and b.",
		InputSchema: map[string]interface{}{"type": "object"},
	}}, nil
}

func (fakeCalcClient) CallTool(_ context.Context, name string, args map[string]interface{}) (Content, error) {
	if name != "add" {
		return Content{}, fmt.Errorf("unknown tool: %q", name)
	}
	a, _ := args["a"].(float64)
	b, _ := args["b"].(float64)
	return Content{Type: "text", Text: fmt.Sprintf("%g", a+b)}, nil
}
