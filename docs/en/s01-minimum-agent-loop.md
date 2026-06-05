---
title: "s01 · Minimum agent reply loop"
chapter: 01
slug: s01-minimum-agent-loop
est_read_min: 9
---

# s01 · Minimum agent reply loop

> What this teaches: the **agent reply loop** — the single `for`-loop that turns a stateless LLM into something that *does* things. It gets its own chapter because every later mechanism (streaming, MCP tools, approval, persistence, compaction) is a layer bolted onto this skeleton.

---

## Problem

An LLM by itself can only talk. You send it a conversation, it sends back one assistant message, and the exchange is over. But goose lets a model *act*: read a file, run a shell command, edit code — and then react to what happened. How do you get from "one request, one reply" to "the model takes ten actions and reports back"?

The trick is a loop, and the non-obvious part is the protocol around it. The model doesn't run tools; it *asks* you to (`stop_reason: "tool_use"`). You run them, then you have to feed the outputs back in exactly the right shape — as a `user` message whose blocks correlate to the model's requests by id — and call again. Get the threading wrong and the next call is malformed. This chapter builds the smallest correct version of that loop.

## Solution

An agent is a loop over a growing message list. The LLM is **stateless** — each call receives the *entire* conversation and returns the next turn — so "memory" is just the slice we keep appending to.

1. **Branch on `stop_reason`.** `"end_turn"` means the model is satisfied: return its text. `"tool_use"` means run the requested tools and loop. Anything else (`"max_tokens"`) is a failure we surface, not paper over.
2. **Append the assistant turn *before* the tool results.** The Anthropic wire protocol requires the assistant's `tool_use` message (with its ids) to be in history before the matching `tool_result` user message.
3. **Cap the turns.** `MaxTurns` (goose's `DEFAULT_MAX_TURNS = 1000`) is a safety valve: without it, a model that keeps asking for tools loops forever.

## How It Works

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  seed: [user: prompt]                                         │
│            │                                                  │
│            ▼                                                  │
│   ┌───────────────────┐   append assistant turn              │
│   │ Provider.Create   │ ────────────────────────►  messages  │
│   │   Message()       │                                      │
│   └─────────┬─────────┘                                      │
│             │ stop_reason?                                    │
│     end_turn│           │tool_use                            │
│             ▼           ▼                                     │
│        return text   run tools ──► append [user: tool_result]│
│                          │              (id-correlated)       │
│                          └──────────► loop (turn++ , ≤ Max)   │
└──────────────────────────────────────────────────────────────┘
```

The core of `Run`, excerpted from [`agents/s01-minimum-agent-loop/loop.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s01-minimum-agent-loop/loop.go):

```go
// The conversation starts with a single user message. It only ever grows:
// we never mutate past turns, we append new ones.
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

	// 1. Append the assistant turn FIRST — even with tool_use blocks, the
	// protocol needs it in history before the matching tool_result.
	messages = append(messages, Message{Role: "assistant", Content: resp.Content})

	// 2. The stop_reason is the branch point of the whole loop.
	switch resp.StopReason {
	case "end_turn", "stop_sequence":
		return extractText(resp.Content), nil

	case "tool_use":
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
```

**Four non-obvious points**:

1. **The slice *is* the memory.** The provider remembers nothing between calls; passing the full `messages` every turn is what creates continuity. This is also why long sessions eventually need compaction (s09).
2. **Assistant-before-result ordering is mandatory.** Append the assistant `tool_use` turn first, then the `user` tool_result turn. Reverse them and the API rejects the next request.
3. **Tool results are a `user` message.** Counterintuitively, the *caller* plays the "user" role when returning tool output — that's just how the Anthropic block model encodes it.
4. **Unknown tools don't crash the loop.** `runTools` returns an error `tool_result` instead, so the model can recover by choosing a different tool.

## What Changed (vs. — this is chapter 1)

This is the first chapter, so there is no diff against a predecessor — it establishes the baseline every later chapter mutates. The load-bearing types (full file: `provider.go`):

```go
// The minimal Anthropic content union. s02 grows this into the full
// tagged union (thinking, images, structured results) with custom JSON.
type ContentBlock struct {
	Type string `json:"type"` // "text" | "tool_use" | "tool_result"

	Text string `json:"text,omitempty"`

	ID    string                 `json:"id,omitempty"`    // tool_use
	Name  string                 `json:"name,omitempty"`  // tool_use
	Input map[string]interface{} `json:"input,omitempty"` // tool_use

	ToolUseID   string      `json:"tool_use_id,omitempty"` // tool_result
	ToolContent interface{} `json:"content,omitempty"`     // tool_result
	IsError     bool        `json:"is_error,omitempty"`    // tool_result
}

// Provider abstracts the LLM call. goose's real trait streams; s01 collapses
// to a single non-streaming method, reintroduced as streaming in s03.
type Provider interface {
	CreateMessage(ctx context.Context, req CreateMessageRequest) (*CreateMessageResponse, error)
}

// Tool: the contract every tool satisfies. In s05 these come from MCP
// subprocesses instead of in-process structs.
type Tool interface {
	Schema() ToolSchema
	Execute(ctx context.Context, input map[string]interface{}) (string, error)
}
```

## Try It

```bash
cd agents/s01-minimum-agent-loop

# Default Anthropic. -v prints each turn (assistant text + tool calls).
export ANTHROPIC_API_KEY=sk-ant-...
go run . -v "use the echo tool to say pong"

# Any OpenAI-compatible backend via a profile (deepseek/moonshot/qwen/groq/...).
export DEEPSEEK_API_KEY=...
go run . -provider deepseek -v "echo hello, then stop"

# Tests — fully offline, a fakeProvider scripts the turns:
go test -v ./...
```

Expected output shape (LLM text varies; the *shape* is what matters):

```
[s01] provider=anthropic model=claude-sonnet-4-6 url=
[turn 0] assistant: I'll use the echo tool.
[turn 0] -> echo map[text:pong]
[turn 0] <- pong
[turn 1] assistant: The echo tool returned: pong
The echo tool returned: pong
```

You should see exactly one `-> echo` / `<- pong` pair, then a final answer, and the loop ending on its own — no `exceeded MaxTurns` error.

## Upstream Source Reading

In goose the loop lives in `crates/goose/src/agents/agent.rs`. `reply` (L1406) handles entry, slash-commands, and elicitation; it delegates to `reply_internal` (L1616), whose `async_stream` body is the real turn loop. The excerpt below is the loop preamble — turn counter, the max-turns safety valve, and the call out to the provider — the exact spine our `Agent.Run` distills. (Full annotated version, including the reading map: [`upstream-readings/s01-minimum-agent-loop.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s01-minimum-agent-loop.rs).)

```upstream:crates/goose/src/agents/agent.rs#L1691-L1781
let mut turns_taken = 0u32;
let max_turns = session_config.max_turns.unwrap_or_else(|| {
    Config::global()
        .get_param::<u32>("GOOSE_MAX_TURNS")
        .unwrap_or(DEFAULT_MAX_TURNS)         // L67: DEFAULT_MAX_TURNS = 1000
});
// ... per-loop bookkeeping for compaction (s09), stop-hooks, repetition ...
let mut retrying_after_stop_hook_denial = false;

loop {
    if is_token_cancelled(&cancel_token) {    // cooperative cancellation
        break;
    }

    // The `final_output` tool is goose's structured-exit signal: a tool the
    // model calls to say "done, here's the answer". s01 has no such tool — it
    // exits on stop_reason == "end_turn" instead.
    let final_output = {
        let mut guard = self.final_output_tool.lock().await;
        guard.as_mut().and_then(|fot| fot.final_output.take())
    };
    if let Some(output) = final_output {
        let message = Message::assistant().with_text(output);
        yield AgentEvent::Message(message.clone());
        session_manager.add_message(&session_config.id, &message).await?;
        conversation.push(message);
        // (Stop-hook Allow/Deny handling elided here.)
        break;
    }

    // THE TURN COUNTER (a denied stop-hook retry doesn't burn a turn).
    if retrying_after_stop_hook_denial {
        retrying_after_stop_hook_denial = false;
    } else {
        turns_taken += 1;
    }
    // THE SAFETY VALVE — past the cap, stop and ask the human to continue.
    if turns_taken > max_turns {
        yield AgentEvent::Message(
            Message::assistant().with_text(
                "I've reached the maximum number of actions I can do without user input. Would you like me to continue?"
            )
        );
        break;
    }

    // THE PROVIDER CALL. goose STREAMS the turn (chunks arrive incrementally;
    // s03 reintroduces this). system_prompt + tools + full history go in — the
    // provider is stateless, the conversation IS the memory.
    let mut stream = Self::stream_response_from_provider(
        self.provider().await?,
        &session_config.id,
        &system_prompt,
        conversation_with_moim.messages(),
        &tools,
        &toolshim_tools,
    ).await?;
    // (The rest drains `stream`, categorizes tool requests, runs them,
    //  appends tool responses, and continues — L1813 onward.)
}
```

**Reading notes**:

- **Streaming vs. one-shot**: upstream returns a `MessageStream` and drains it chunk-by-chunk (`while let Some(next) = stream.next()`, L1813); s01 calls a single `CreateMessage` and gets the whole turn at once. The branch-on-result logic is identical; only the delivery differs. That's the entire job of s03.
- **Exit mechanism**: goose exits when the model calls a dedicated `final_output` tool; s01 exits on `stop_reason == "end_turn"`. Both answer the same question — "is the model done?" — differently.
- **The turn cap is the one piece we copy verbatim.** `DEFAULT_MAX_TURNS = 1000` (L67) → our `DefaultMaxTurns`. Upstream returns a polite "continue?" message at the cap; we return an error. Same intent: never loop forever.
- **Tool results**: upstream builds a `request_to_response_map` to correlate many tool requests with their responses by id (L1873+); we do the same correlation inline in `runTools` via `ToolUseID`. The id-threading contract is the same.
- **What we deliberately drop**: cancellation tokens, stop hooks, MOIM context injection, compaction, repetition inspection. Each is correct and load-bearing in production — and each is a later chapter, kept out so the skeleton stays legible.

**Read further**: start at `reply_internal` (agent.rs L1616), read down to the provider call (L1781), then jump to the stream drain (L1813) → `categorize_tools` (L1826) → `dispatch_tool_call` (L916). That trace is the real-source map for s01 → s03 → s06.

---

**Next**: s02 evolves this chapter's content model further by replacing the minimal `ContentBlock` with goose's full `MessageContent` tagged union and its JSON round-trip — text, thinking, tool_request, and tool_response as first-class variants.
