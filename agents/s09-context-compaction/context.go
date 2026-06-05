package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// DefaultCompactionThreshold is the usage ratio (tokens / context window) above
// which goose auto-compacts. Verbatim from upstream:
//
//	crates/goose/src/context_mgmt/mod.rs L19:
//	pub const DEFAULT_COMPACTION_THRESHOLD: f64 = 0.8;
//
// At 80% full we summarize, leaving 20% headroom for the next turn + the summary
// itself. goose lets a config key (GOOSE_AUTO_COMPACT_THRESHOLD) override it; we
// take it as a parameter instead.
const DefaultCompactionThreshold = 0.8

// ============================================================================
// Token estimation + cache.
//
// Real goose runs a tokenizer (tiktoken) behind an LRU cache (token_counter.rs).
// We use the chars/4 heuristic the plan calls for: it is wrong in absolute terms
// but monotone in length, which is all the THRESHOLD decision needs. The cache
// matters for the same reason goose caches: estimateTokens is called once per
// message per check, and re-hashing unchanged history every turn is wasteful.
// ============================================================================

// estimateTokens approximates a token count for s as len(runes)/4, rounding up so
// even a 1-char string costs 1 token. This is the teaching stand-in for a real
// BPE tokenizer; the threshold logic only relies on "longer text => more tokens".
func estimateTokens(s string) int {
	n := len([]rune(s))
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
}

// tokenCache memoizes estimateMessageTokens keyed on the message text, so a long
// conversation isn't re-counted from scratch on every checkIfCompactionNeeded.
// goose's create_token_counter sits behind an LRU for the same reason; ours is a
// plain map guarded by a mutex (bounded by conversation size in practice).
type tokenCache struct {
	mu sync.Mutex
	m  map[string]int
}

func newTokenCache() *tokenCache { return &tokenCache{m: make(map[string]int)} }

// count returns the estimated tokens of a single message, caching on its rendered
// text. The cache key is the same string we'd send the tokenizer.
func (c *tokenCache) count(msg Message) int {
	key := renderMessageText(msg)
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.m[key]; ok {
		return v
	}
	v := estimateTokens(key)
	c.m[key] = v
	return v
}

// renderMessageText flattens a message to the text we'd hand a tokenizer: each
// content block contributes its text, a label for tool calls, or the tool result
// payload. This mirrors goose's format_message_for_compacting (mod.rs L349-426),
// trimmed to the block kinds this chapter models.
func renderMessageText(msg Message) string {
	var parts []string
	for _, c := range msg.Content {
		switch c.Type {
		case "text":
			parts = append(parts, c.Text)
		case "thinking":
			// goose drops thinking from the compaction transcript (mod.rs L408).
		case "tool_use":
			parts = append(parts, fmt.Sprintf("tool_request(%s): %v", c.Name, c.Input))
		case "tool_result":
			parts = append(parts, fmt.Sprintf("tool_response: %v", c.Result))
		}
	}
	role := "user"
	if msg.Role == RoleAssistant {
		role = "assistant"
	}
	if len(parts) == 0 {
		return fmt.Sprintf("[%s]: <empty message>", role)
	}
	return fmt.Sprintf("[%s]: %s", role, strings.Join(parts, "\n"))
}

// ============================================================================
// Threshold check.
// ============================================================================

// checkIfCompactionNeeded reports whether the agent-visible conversation has
// crossed the threshold of the context window. It is the Go port of goose's
// check_if_compaction_needed (mod.rs L185-230):
//
//   - only AGENT-visible messages count toward the budget (already-compacted
//     history is invisible to the model, so it's free);
//   - a threshold of <=0 or >=1 disables auto-compaction (returns false);
//   - the decision is strictly `usage_ratio > threshold`.
//
// contextLimit is the model's window in tokens (goose reads it from ModelConfig).
func checkIfCompactionNeeded(conv []Message, contextLimit int, threshold float64, cache *tokenCache) bool {
	if threshold <= 0.0 || threshold >= 1.0 {
		return false // auto-compact disabled
	}
	if contextLimit <= 0 {
		return false
	}
	current := 0
	for _, m := range conv {
		if !m.isAgentVisible() {
			continue
		}
		current += cache.count(m)
	}
	usageRatio := float64(current) / float64(contextLimit)
	return usageRatio > threshold
}

// ============================================================================
// Compaction.
// ============================================================================

// compactMessages summarizes the conversation and returns a NEW conversation plus
// the summarization's token usage. It is the Go port of goose's compact_messages
// (mod.rs L65-182). The shape of the result is the whole lesson:
//
//  1. every original message is kept but flipped agent-invisible (the UI still
//     shows full history; the model stops paying for it);
//  2. a single agent-only SUMMARY message is appended (model sees it, user
//     doesn't);
//  3. an agent-only CONTINUATION nudge follows ("don't mention you read a
//     summary; just continue");
//  4. for an auto-compact (manualCompact=false) the most-recent text-only USER
//     message is re-appended as a fresh fully-visible message, so the model still
//     has the live question verbatim.
//
// The provider is asked to produce the summary via Complete; goose uses the
// cheaper complete_fast.
func compactMessages(ctx context.Context, p Provider, conv []Message, manualCompact bool) ([]Message, Usage, error) {
	if len(conv) == 0 {
		return nil, Usage{}, errEmptyConversation
	}

	// (1) Find the most-recent agent-visible, text-only user message to preserve.
	// For a manual compact goose preserves nothing (the user is mid-cleanup).
	var preserved *Message
	preservedIsLast := false
	if !manualCompact {
		for i := len(conv) - 1; i >= 0; i-- {
			m := conv[i]
			if m.isAgentVisible() && m.Role == RoleUser && m.hasTextOnly() {
				cp := m
				preserved = &cp
				preservedIsLast = i == len(conv)-1
				break
			}
		}
	}

	// (2) Ask the provider to summarize. The transcript travels inside the system
	// prompt, exactly as goose renders it into compaction.md (mod.rs L299-313).
	summaryText, usage, err := doCompact(ctx, p, conv)
	if err != nil {
		return nil, Usage{}, err
	}

	// (3) Re-emit the originals, all agent-invisible. The one exception: if we're
	// preserving the very last message (by re-appending a fresh copy below), the
	// original copy becomes fully invisible so it isn't shown twice to anyone —
	// goose uses MessageMetadata::invisible() there (mod.rs L144).
	final := make([]Message, 0, len(conv)+3)
	for idx, m := range conv {
		var md MessageMetadata
		if preservedIsLast && idx == len(conv)-1 && preserved != nil {
			md = MessageMetadata{UserVisible: false, AgentVisible: false}
		} else {
			md = m.Metadata.withAgentInvisible()
		}
		final = append(final, m.withMetadata(md))
	}

	// (4) The summary itself: a USER-role message (goose forces role=User so the
	// next turn reads it as context, mod.rs L320), agent-only visibility.
	summaryMsg := Message{
		Role:     RoleUser,
		Content:  []Content{{Type: "text", Text: summaryText}},
		Metadata: agentOnly(),
	}
	final = append(final, summaryMsg)

	// (5) Continuation nudge — pick the text by compaction kind (mod.rs L156-162).
	continuation := assistantText(continuationText(manualCompact, preservedIsLast)).withMetadata(agentOnly())
	final = append(final, continuation)

	// (6) Re-append the preserved user message as a fresh, fully-visible turn.
	if preserved != nil {
		if text := extractText(*preserved); text != "" {
			final = append(final, userText(text))
		}
	}

	return final, usage, nil
}

// doCompact renders the agent-visible history into a summarization system prompt
// and calls the provider once. goose's do_compact (mod.rs L282-347) additionally
// retries with progressively fewer tool responses on ContextLengthExceeded; we
// keep the single attempt — the teaching point is the prompt + the role/visibility
// rewrite, not the retry ladder.
func doCompact(ctx context.Context, p Provider, conv []Message) (string, Usage, error) {
	var lines []string
	for _, m := range conv {
		if !m.isAgentVisible() {
			continue
		}
		lines = append(lines, renderMessageText(m))
	}
	system := compactionSystemPrompt(strings.Join(lines, "\n"))

	req := []Message{userText("Please summarize the conversation history provided in the system prompt.")}
	resp, usage, err := p.Complete(ctx, system, req, nil)
	if err != nil {
		return "", Usage{}, fmt.Errorf("compaction summarize call: %w", err)
	}
	summary := extractText(resp)
	if summary == "" {
		summary = "[summary unavailable]"
	}
	return summary, usage, nil
}

// extractText joins all text blocks of a message with newlines (goose's
// extract_text closure, mod.rs L89-107).
func extractText(msg Message) string {
	var parts []string
	for _, c := range msg.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// compactionSystemPrompt embeds the transcript into a summarization instruction.
// goose renders a richer prompts/compaction.md template; the substance is the
// same: "here is the history, produce a summary".
func compactionSystemPrompt(transcript string) string {
	return "You are summarizing a conversation to save context space.\n" +
		"Produce a concise summary that preserves decisions, facts, and open tasks.\n" +
		"Conversation history:\n" + transcript
}

// continuationText is the post-summary nudge. goose has three variants keyed on
// the compaction kind (mod.rs L29-42, chosen at L156-162); we reproduce them.
func continuationText(manualCompact, isMostRecent bool) string {
	switch {
	case manualCompact:
		return "Your context was compacted at the user's request. The previous message contains a summary of the conversation so far. " +
			"Do not mention that you read a summary or that conversation summarization occurred. " +
			"Just continue the conversation naturally based on the summarized context."
	case isMostRecent:
		return "Your context was compacted. The previous message contains a summary of the conversation so far. " +
			"Do not mention that you read a summary or that conversation summarization occurred. " +
			"Just continue the conversation naturally based on the summarized context."
	default:
		return "Your context was compacted. The previous message contains a summary of the conversation so far. " +
			"Do not mention that you read a summary or that conversation summarization occurred. " +
			"Continue calling tools as necessary to complete the task."
	}
}

// agentVisibleMessages returns the slice the MODEL would receive after compaction:
// the originals are gone, leaving the summary + continuation (+ preserved user
// message). Handy for both the demo and the tests.
func agentVisibleMessages(conv []Message) []Message {
	out := make([]Message, 0, len(conv))
	for _, m := range conv {
		if m.isAgentVisible() {
			out = append(out, m)
		}
	}
	return out
}

// userVisibleMessages returns what the UI shows: full history (originals stay
// user-visible) minus the agent-only summary/continuation scaffolding.
func userVisibleMessages(conv []Message) []Message {
	out := make([]Message, 0, len(conv))
	for _, m := range conv {
		if m.Metadata.UserVisible {
			out = append(out, m)
		}
	}
	return out
}
