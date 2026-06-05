// Source: crates/goose/src/agents/agent.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalink:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/agent.rs#L1691-L1781
//
// This is the heart of goose's agent reply loop: the turn counter, the
// max-turns safety valve, and the call out to the provider for one streamed
// turn. Our Go `Agent.Run` (agents/s01-minimum-agent-loop/loop.go) is the same
// skeleton with the production concerns (cancellation, stop hooks, final-output
// tool, compaction, streaming) stripped away.
//
// ----------------------------------------------------------------------------
// agent.rs L67 — the constant our DefaultMaxTurns mirrors verbatim:
//
//     const DEFAULT_MAX_TURNS: u32 = 1000;
//
// ----------------------------------------------------------------------------
// agent.rs L1691-L1781 — the loop preamble + max-turns guard + provider call.
// `reply_internal` (L1616) wraps this in an async_stream so each turn can YIELD
// events to the caller while the loop keeps running.

let mut turns_taken = 0u32;
// >>> Turn cap resolution: per-call override -> env GOOSE_MAX_TURNS -> 1000.
// >>> We collapse all three to a single int field (Agent.MaxTurns, default 1000).
let max_turns = session_config.max_turns.unwrap_or_else(|| {
    Config::global()
        .get_param::<u32>("GOOSE_MAX_TURNS")
        .unwrap_or(DEFAULT_MAX_TURNS)
});
// >>> A pile of per-loop state we don't have in s01: compaction bookkeeping
// >>> (s09), stop-hook accounting, repetition tracking. Each is a later chapter.
let mut compaction_attempts = 0;
let mut last_assistant_text = String::new();
let mut retrying_after_stop_hook_denial = false;
let mut consecutive_stop_hook_blocks = 0u32;
let stop_hook_block_cap = self.stop_hook_block_cap();

loop {
    // >>> Cooperative cancellation — the caller can abort mid-run. s01 relies on
    // >>> ctx (context.Context) instead, but doesn't yet check it between turns.
    if is_token_cancelled(&cancel_token) {
        break;
    }

    // >>> The `final_output` tool is goose's structured-exit mechanism: a tool
    // >>> the model calls to declare "I'm done, here is the answer". If it fired,
    // >>> emit that answer and (after the Stop hook approves) break the loop.
    // >>> s01 has no such tool — we exit purely on stop_reason == "end_turn".
    let final_output = {
        let mut guard = self.final_output_tool.lock().await;
        guard.as_mut().and_then(|fot| fot.final_output.take())
    };
    if let Some(output) = final_output {
        let message = Message::assistant().with_text(output);
        yield AgentEvent::Message(message.clone());
        session_manager.add_message(&session_config.id, &message).await?;
        conversation.push(message);
        // (Stop-hook Allow/Deny handling elided — see L1721-L1751.)
        break;
    }

    // >>> THE TURN COUNTER. A denied stop-hook retry doesn't burn a turn;
    // >>> otherwise every iteration counts. This is exactly our `for turn` bound.
    if retrying_after_stop_hook_denial {
        retrying_after_stop_hook_denial = false;
    } else {
        turns_taken += 1;
    }
    // >>> THE SAFETY VALVE. Past the cap, stop and ask the human to continue —
    // >>> goose returns a polite message; we return an error. Either way the
    // >>> point is identical: never let a tool-hungry model loop forever.
    if turns_taken > max_turns {
        yield AgentEvent::Message(
            Message::assistant().with_text(
                "I've reached the maximum number of actions I can do without user input. Would you like me to continue?"
            )
        );
        break;
    }

    // >>> MOIM = "message of immediate maintenance": runtime context goose
    // >>> injects each turn (e.g. extension notices). s04's prompt layer is the
    // >>> nearest analogue; s01 sends the conversation unmodified.
    let conversation_with_moim = super::moim::inject_moim(
        &session_config.id,
        conversation.clone(),
        &self.extension_manager,
        &working_dir,
    ).await;

    // >>> THE PROVIDER CALL. goose STREAMS the turn (chunks of text / thinking /
    // >>> tool requests arrive incrementally); s03 reintroduces this. In s01 we
    // >>> call the non-streaming Complete-equivalent and get the whole turn at
    // >>> once. Note system_prompt + tools + the full message history go in —
    // >>> the provider is stateless, the conversation slice IS the memory.
    let mut stream = Self::stream_response_from_provider(
        self.provider().await?,
        &session_config.id,
        &system_prompt,
        conversation_with_moim.messages(),
        &tools,
        &toolshim_tools,
    ).await?;
    // (The rest of the loop drains `stream`, categorizes tool requests, runs
    //  them, appends tool responses, and continues — see L1813 onward.)
}

// ============================================================================
// Reading map — follow these to see where the later chapters live:
//
//   crates/goose/src/agents/agent.rs
//     L67            DEFAULT_MAX_TURNS = 1000           -> s01 DefaultMaxTurns
//     L1406  reply()                                    -> entry, command/elicit handling
//     L1616  reply_internal()                           -> the streamed turn loop
//     L1691-L1781  turn counter + max-turns + provider  -> s01 Agent.Run (THIS FILE)
//     L1813  while let Some(next) = stream.next()       -> s03 streaming aggregation
//     L1826  categorize_tools(...)                      -> s06 tool dispatch router
//     L80    categorize_tool(name) -> Shell/Read/Write  -> s06 categories / s07 approval
//     L916   dispatch_tool_call(...)                    -> s06 actually running a tool
//
//   crates/goose/src/providers/base.rs  L864-938  trait Provider  -> s03
//   crates/goose/src/conversation/message.rs  L263-274  MessageContent -> s02
//
// Start at reply_internal (L1616), read down to the provider call (L1781), then
// jump to the stream drain (L1813). That single function is the spine the whole
// curriculum hangs off.
// ============================================================================
