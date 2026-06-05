package main

import (
	"context"
	"fmt"
	"os"
)

// Tool is the contract every tool must satisfy. The loop only sees this
// interface — built-in tools here, MCP tools in s05, and approval-gated tools
// in s07 all plug in the same way. goose takes this further: it has NO native
// tools at all; every tool is an MCP server (see Appendix A). We keep two tiny
// in-process tools so the loop is runnable and testable without a subprocess.
type Tool interface {
	Schema() ToolSchema
	Execute(ctx context.Context, input map[string]interface{}) (string, error)
}

// ---------------------------------------------------------------- echo

// EchoTool is the simplest possible tool: it returns its "text" argument. It
// exists so the loop has a deterministic tool to exercise in tests with no I/O,
// no network, and no surprises.
type EchoTool struct{}

func NewEchoTool() *EchoTool { return &EchoTool{} }

func (e *EchoTool) Schema() ToolSchema {
	return ToolSchema{
		Name:        "echo",
		Description: "Echo back the provided text. Useful for testing the agent loop.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"text": map[string]interface{}{
					"type":        "string",
					"description": "The text to echo back.",
				},
			},
			"required": []string{"text"},
		},
	}
}

func (e *EchoTool) Execute(ctx context.Context, input map[string]interface{}) (string, error) {
	text, ok := input["text"].(string)
	if !ok {
		return "", fmt.Errorf("input.text must be a string, got %T", input["text"])
	}
	return text, nil
}

// ---------------------------------------------------------------- text_editor

// TextEditorTool is a minimal read/write file tool. It mirrors the two tool
// CATEGORIES goose cares about most — Read and Write (see categorize_tool in
// crates/goose/src/agents/agent.rs L80-88) — which become load-bearing in s06
// (dispatch routing) and s07 (only writes need approval).
type TextEditorTool struct{}

func NewTextEditorTool() *TextEditorTool { return &TextEditorTool{} }

func (t *TextEditorTool) Schema() ToolSchema {
	return ToolSchema{
		Name: "text_editor",
		Description: "View or write a text file. command='view' returns the file's " +
			"contents; command='write' overwrites the file with file_text.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"command": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"view", "write"},
					"description": "The operation to perform.",
				},
				"path": map[string]interface{}{
					"type":        "string",
					"description": "Absolute or relative path to the file.",
				},
				"file_text": map[string]interface{}{
					"type":        "string",
					"description": "Contents to write (only used by command='write').",
				},
			},
			"required": []string{"command", "path"},
		},
	}
}

func (t *TextEditorTool) Execute(ctx context.Context, input map[string]interface{}) (string, error) {
	command, _ := input["command"].(string)
	path, ok := input["path"].(string)
	if !ok || path == "" {
		return "", fmt.Errorf("input.path must be a non-empty string")
	}
	switch command {
	case "view":
		data, err := os.ReadFile(path)
		if err != nil {
			// Surface the failure as content, not a Go error: from the model's
			// point of view a missing file is a valid result it can reason about.
			return fmt.Sprintf("(error reading %s: %v)", path, err), nil
		}
		return string(data), nil
	case "write":
		fileText, _ := input["file_text"].(string)
		if err := os.WriteFile(path, []byte(fileText), 0o644); err != nil {
			return fmt.Sprintf("(error writing %s: %v)", path, err), nil
		}
		return fmt.Sprintf("wrote %d bytes to %s", len(fileText), path), nil
	default:
		return "", fmt.Errorf("unknown command %q (want \"view\" or \"write\")", command)
	}
}
