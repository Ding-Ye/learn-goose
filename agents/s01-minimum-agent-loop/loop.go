package main

import (
	"context"
	"fmt"
	"strings"
)

// DefaultMaxTurns mirrors goose's DEFAULT_MAX_TURNS
// (crates/goose/src/agents/agent.rs L67). It is a safety valve, not a feature:
// without it a model that keeps requesting tools would loop forever.
const DefaultMaxTurns = 1000

// Agent is the agent reply loop. It is deliberately the smallest thing that
// deserves the name "agent": one Provider, a set of Tools, a hard turn cap.
// Everything else in this curriculum (streaming, MCP tools, approval,
// persistence, compaction) hangs off this skeleton.
//
// This is the Go distillation of goose's Agent.reply / reply_internal
// (crates/goose/src/agents/agent.rs L1406-1940).
type Agent struct {
	Provider Provider
	Tools    []Tool
	System   string
	MaxTurns int
	Verbose  bool
}

// Run drives one full conversation: seed the history with the user's prompt,
// then loop {call provider -> maybe run tools -> append results} until the
// model stops asking for tools (or we hit MaxTurns).
//
// THE CORE INSIGHT: an agent is just a loop. The LLM is stateless — each call
// gets the entire conversation so far and returns the next assistant turn. If
// that turn requests tools (StopReason == "tool_use"), we run them, append the
// results as a *user* message, and call again. If it doesn't, we're done. The
// "intelligence" is entirely in the provider; the loop only does plumbing.
func (a *Agent) Run(ctx context.Context, userPrompt string) (string, error) {
	maxTurns := a.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}

	// Build the tool lookup table + the schemas we advertise to the model.
	// The model can only call a tool whose schema it was told about.
	toolByName := map[string]Tool{}
	schemas := make([]ToolSchema, 0, len(a.Tools))
	for _, t := range a.Tools {
		s := t.Schema()
		toolByName[s.Name] = t
		schemas = append(schemas, s)
	}

	// The conversation starts with a single user message. It only ever grows:
	// we never mutate past turns, we append new ones. This is what lets the
	// stateless provider "remember" — the memory is the slice.
	messages := []Message{
		{Role: "user", Content: []ContentBlock{{Type: "text", Text: userPrompt}}},
	}

	for turn := 0; turn < maxTurns; turn++ {
		resp, err := a.Provider.CreateMessage(ctx, CreateMessageRequest{
			System:   a.System,
			Messages: messages,
			Tools:    schemas,
		})
		if err != nil {
			return "", fmt.Errorf("turn %d: %w", turn, err)
		}

		// 1. Append the assistant turn FIRST — even if it contains tool_use
		// blocks. The Anthropic protocol requires the assistant message (with
		// its tool_use IDs) to be in history before the matching tool_result
		// user message; otherwise the next call is malformed.
		messages = append(messages, Message{Role: "assistant", Content: resp.Content})

		if a.Verbose {
			a.dumpAssistant(turn, resp)
		}

		// 2. The stop_reason is the branch point of the whole loop.
		switch resp.StopReason {
		case "end_turn", "stop_sequence":
			// The model is satisfied: no tools requested. Return its text.
			return extractText(resp.Content), nil

		case "tool_use":
			// The model wants tools run. Execute each tool_use block and feed
			// the outputs back. Then loop — the model gets another turn with
			// the results in hand.
			toolResults := a.runTools(ctx, resp.Content, toolByName, turn)
			// Tool results go back as a *user* message, one tool_result block
			// per tool_use the assistant emitted, correlated by ToolUseID.
			messages = append(messages, Message{Role: "user", Content: toolResults})

		case "max_tokens":
			return "", fmt.Errorf("hit max_tokens at turn %d (response was truncated)", turn)

		default:
			return "", fmt.Errorf("unexpected stop_reason %q at turn %d", resp.StopReason, turn)
		}
	}
	return "", fmt.Errorf("loop exceeded MaxTurns=%d without end_turn", maxTurns)
}

// runTools executes every tool_use block in an assistant turn and returns the
// matching tool_result blocks. Each result carries the SAME ToolUseID as the
// request so the model can pair them up — this id threading is the contract
// that makes multi-tool turns work.
func (a *Agent) runTools(ctx context.Context, content []ContentBlock, byName map[string]Tool, turn int) []ContentBlock {
	var results []ContentBlock
	for _, block := range content {
		if block.Type != "tool_use" {
			continue
		}
		tool, ok := byName[block.Name]
		if !ok {
			// Unknown tool: don't crash the loop. Report it back as a result
			// so the model can recover (e.g. pick a different tool).
			results = append(results, ContentBlock{
				Type:        "tool_result",
				ToolUseID:   block.ID,
				ToolContent: fmt.Sprintf("unknown tool: %q", block.Name),
				IsError:     true,
			})
			continue
		}
		if a.Verbose {
			fmt.Printf("[turn %d] -> %s %v\n", turn, block.Name, block.Input)
		}
		out, err := tool.Execute(ctx, block.Input)
		isErr := false
		if err != nil {
			out = fmt.Sprintf("tool error: %v", err)
			isErr = true
		}
		if a.Verbose {
			fmt.Printf("[turn %d] <- %s\n", turn, truncate(out, 240))
		}
		results = append(results, ContentBlock{
			Type:        "tool_result",
			ToolUseID:   block.ID,
			ToolContent: out,
			IsError:     isErr,
		})
	}
	return results
}

func (a *Agent) dumpAssistant(turn int, resp *CreateMessageResponse) {
	for _, b := range resp.Content {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			fmt.Printf("[turn %d] assistant: %s\n", turn, b.Text)
		}
	}
}

func extractText(content []ContentBlock) string {
	var sb strings.Builder
	for _, b := range content {
		if b.Type == "text" {
			sb.WriteString(b.Text)
		}
	}
	return sb.String()
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
