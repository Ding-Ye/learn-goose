package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// main is a guided tour of the Content union: it builds a small mixed-content
// conversation, marshals it to the Anthropic wire shape, reads it back, and
// shows the query helpers. Output is deterministic so testdata/expected.txt can
// pin it. Run with `go run .`; the bytes printed under "Wire JSON" are exactly
// what s03 will POST to /v1/messages.
func main() {
	if err := demo(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
}

// demo runs the tour against an arbitrary writer so a golden-file test can
// capture it byte-for-byte (see content_test.go / testdata/expected.txt).
func demo(out io.Writer) error {
	// A realistic two-turn slice: the user asks, the assistant thinks then calls
	// a tool, and the user returns the tool's result.
	conversation := []Message{
		UserMessage().
			WithText("What is 6 x 7?").
			WithCreated(1700000000),

		AssistantMessage().
			WithContent(NewThinking("The user wants arithmetic; I'll use the calc tool.")).
			WithText("Let me compute that.").
			WithToolUse("toolu_01", "calculator", map[string]interface{}{
				"expression": "6 * 7",
			}).
			WithCreated(1700000001),

		UserMessage().
			WithToolResult("toolu_01", "42").
			WithCreated(1700000002),
	}

	fmt.Fprintln(out, "== Conversation (human view) ==")
	for i, m := range conversation {
		fmt.Fprintf(out, "[%d] %s: %q\n", i, m.Role, m.AsConcatText())
		for _, req := range m.ToolRequests() {
			fmt.Fprintf(out, "      tool_use %s -> %s(%v)\n", req.ID, req.Name, req.Input["expression"])
		}
	}

	// Marshal the assistant turn to the wire. Note tool_use uses snake_case and
	// the thinking block survives — that is goose's Anthropic wire shape, distinct
	// from its camelCase session format.
	assistant := conversation[1]
	wire, err := json.MarshalIndent(assistant, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	fmt.Fprintln(out, "\n== Wire JSON (assistant turn) ==")
	fmt.Fprintln(out, string(wire))

	// Round-trip it back and prove equality on the load-bearing fields.
	var back Message
	if err := json.Unmarshal(wire, &back); err != nil {
		return fmt.Errorf("unmarshal: %w", err)
	}
	fmt.Fprintln(out, "\n== Round-trip check ==")
	fmt.Fprintf(out, "role match:          %v\n", back.Role == assistant.Role)
	fmt.Fprintf(out, "block count match:   %v\n", len(back.Content) == len(assistant.Content))
	fmt.Fprintf(out, "tool requests:       %d\n", len(back.ToolRequests()))
	fmt.Fprintf(out, "text after filter:   %q\n", back.WithoutThinking().AsConcatText())

	// A failed tool result carries is_error so the model can recover.
	errResult := UserMessage().WithContent(NewToolError("toolu_99", "division by zero"))
	errWire, err := json.Marshal(errResult.Content[0])
	if err != nil {
		return fmt.Errorf("marshal error block: %w", err)
	}
	fmt.Fprintln(out, "\n== Error tool_result wire ==")
	fmt.Fprintln(out, string(errWire))
	return nil
}
