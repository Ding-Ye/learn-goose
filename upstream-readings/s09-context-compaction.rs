// Source: crates/goose/src/context_mgmt/mod.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalinks:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/context_mgmt/mod.rs#L19
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/context_mgmt/mod.rs#L65-L182
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/context_mgmt/mod.rs#L185-L230
//
// This is the spine of s09: the 0.8 threshold constant, compact_messages (which
// summarizes old history and rewrites visibility metadata), and
// check_if_compaction_needed (the ratio test). Our Go compactMessages +
// checkIfCompactionNeeded are the same shape with the production concerns (the
// retry-with-progressive-tool-removal ladder, tiktoken counting, config plumbing,
// tracing) stripped away.

// ============================================================================
// mod.rs L19 — the threshold. 0.8 = compact at 80% of the context window.
// ============================================================================

pub const DEFAULT_COMPACTION_THRESHOLD: f64 = 0.8;   // >>> our DefaultCompactionThreshold

// ============================================================================
// mod.rs L65-182 — compact_messages: summarize, then rewrite visibility.
// ============================================================================

pub async fn compact_messages(
    provider: &dyn Provider,
    session_id: &str,
    conversation: &Conversation,
    manual_compact: bool,                            // >>> our manualCompact
) -> Result<(Conversation, ProviderUsage)> {
    let messages = conversation.messages();

    // >>> has_text_only: a message with text and NO tool blocks. We port this as
    // >>> Message.hasTextOnly(). It's the predicate for "what user message is safe
    // >>> to preserve verbatim" — a tool-laden message wouldn't make sense alone.
    let has_text_only = |msg: &Message| {
        let has_text = msg.content.iter().any(|c| matches!(c, MessageContent::Text(_)));
        let has_tool_content = msg.content.iter().any(|c| matches!(
            c, MessageContent::ToolRequest(_) | MessageContent::ToolResponse(_)
        ));
        has_text && !has_tool_content
    };

    // >>> Find the most recent agent-visible, text-only USER message. For an auto
    // >>> compact we re-append it at the end so the model keeps the live question.
    // >>> Manual compact preserves nothing (the user is deliberately cleaning up).
    let (preserved_user_message, is_most_recent) = if !manual_compact {
        let found = messages.iter().enumerate().rev().find(|(_, msg)| {
            msg.is_agent_visible()
                && matches!(msg.role, rmcp::model::Role::User)
                && has_text_only(msg)
        });
        if let Some((idx, msg)) = found {
            (Some(msg.clone()), idx == messages.len() - 1)
        } else {
            (None, false)
        }
    } else {
        (None, false)
    };

    // >>> The actual summarization call (do_compact, elided here). It renders the
    // >>> agent-visible history into a system prompt and asks complete_fast for a
    // >>> summary. Our doCompact does the same with the single Complete.
    let (summary_message, summarization_usage) =
        do_compact(provider, session_id, messages.as_slice()).await?;

    // >>> THE CORE: rebuild the message list with new visibility.
    //   1. originals -> user_visible but NOT agent_visible (UI keeps them, model
    //      stops paying). Our m.Metadata.withAgentInvisible().
    //   2. summary   -> agent_visible but NOT user_visible (model reads it, user
    //      never sees the machinery). Our agentOnly().
    let mut final_messages = Vec::new();
    for (idx, msg) in messages.iter().enumerate() {
        let updated_metadata = if is_most_recent
            && idx == messages.len() - 1
            && preserved_user_message.is_some()
        {
            // >>> This last message is being re-appended fresh below, so the
            // >>> original copy goes fully invisible (shown twice to no one).
            MessageMetadata::invisible()
        } else {
            msg.metadata.clone().with_agent_invisible()
        };
        final_messages.push(msg.clone().with_metadata(updated_metadata));
    }

    let summary_msg = summary_message.with_metadata(MessageMetadata::agent_only());
    let mut continuation_messages = vec![summary_msg];

    // >>> Continuation nudge, chosen by compaction kind. We port all three texts
    // >>> in continuationText(manualCompact, isMostRecent).
    let continuation_text = if manual_compact {
        MANUAL_COMPACT_CONTINUATION_TEXT
    } else if is_most_recent {
        CONVERSATION_CONTINUATION_TEXT
    } else {
        TOOL_LOOP_CONTINUATION_TEXT
    };
    let continuation_msg = Message::assistant()
        .with_text(continuation_text)
        .with_metadata(MessageMetadata::agent_only());
    continuation_messages.push(continuation_msg);

    let (merged_continuation, _issues) = merge_consecutive_messages(continuation_messages);
    final_messages.extend(merged_continuation);

    // >>> Re-append the preserved user message as a fresh, fully-visible turn.
    if let Some(user_msg) = preserved_user_message {
        if let Some(text) = extract_text(&user_msg) {
            final_messages.push(Message::user().with_text(&text));
        }
    }

    Ok((Conversation::new_unvalidated(final_messages), summarization_usage))
}

// ============================================================================
// mod.rs L185-230 — check_if_compaction_needed: the ratio test.
// ============================================================================

pub async fn check_if_compaction_needed(
    provider: &dyn Provider,
    conversation: &Conversation,
    threshold_override: Option<f64>,
    session: &crate::session::Session,
) -> Result<bool> {
    // >>> Some providers compact server-side; nothing to do. We don't model this.
    if provider.manages_own_context() {
        return Ok(false);
    }

    let messages = conversation.messages();
    let threshold = threshold_override.unwrap_or(DEFAULT_COMPACTION_THRESHOLD);
    let context_limit = provider.get_model_config().context_limit();

    // >>> Token source: prefer the session's stored total; else estimate by
    // >>> counting only AGENT-VISIBLE messages (already-compacted history is free).
    // >>> Our checkIfCompactionNeeded always re-counts agent-visible via the cache.
    let (current_tokens, _src) = match session.total_tokens {
        Some(tokens) => (tokens as usize, "session metadata"),
        None => {
            let token_counter = create_token_counter().await?;   // >>> our estimateTokens + cache
            let counts: Vec<_> = messages
                .iter()
                .filter(|m| m.is_agent_visible())                // >>> the key filter
                .map(|msg| token_counter.count_chat_tokens("", std::slice::from_ref(msg), &[]))
                .collect();
            (counts.iter().sum(), "estimated")
        }
    };

    let usage_ratio = current_tokens as f64 / context_limit as f64;

    // >>> threshold outside (0,1) disables auto-compaction; else strict `>`.
    // >>> Identical to our guard.
    let needs_compaction = if threshold <= 0.0 || threshold >= 1.0 {
        false
    } else {
        usage_ratio > threshold
    };
    Ok(needs_compaction)
}

// ============================================================================
// Reading map — follow these to see the chapter (and its neighbors):
//
//   crates/goose/src/context_mgmt/mod.rs
//     L19    DEFAULT_COMPACTION_THRESHOLD = 0.8      -> s09 DefaultCompactionThreshold
//     L65    compact_messages                        -> s09 compactMessages
//     L75    has_text_only closure                   -> s09 Message.hasTextOnly
//     L129   do_compact (summarize call)             -> s09 doCompact
//     L138   visibility rewrite loop                 -> s09 final_messages loop
//     L185   check_if_compaction_needed              -> s09 checkIfCompactionNeeded
//     L282   do_compact + progressive tool removal   -> (we keep one attempt)
//     L349   format_message_for_compacting           -> s09 renderMessageText
//
//   crates/goose/src/providers/base.rs
//     L889   Provider::complete (defaulted)          -> s09 Provider.Complete (the summarizer)
//
//   crates/goose/src/conversation/message.rs
//     L662   MessageMetadata (visibility flags)      -> s09 MessageMetadata{UserVisible,AgentVisible}
//
// Start at the threshold (L19), read check_if_compaction_needed (L185) to see WHEN
// we compact, then compact_messages (L65) to see HOW — and notice the whole trick
// is metadata, not deletion. The summarizer is just a Provider::complete call
// (base.rs L889), which is why s09 leans entirely on the s03 abstraction.
// ============================================================================
