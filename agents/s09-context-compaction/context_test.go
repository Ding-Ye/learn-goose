package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// toolPair builds an assistant tool_use + user tool_result for the same id, the
// "tool pair" goose summarizes together (mod.rs filter_tool_responses).
func toolPair(id, name, result string) []Message {
	return []Message{
		{
			Role:     RoleAssistant,
			Content:  []Content{{Type: "tool_use", ID: id, Name: name, Input: map[string]interface{}{}}},
			Metadata: visible(),
		},
		{
			Role:     RoleUser,
			Content:  []Content{{Type: "tool_result", ToolUseID: id, Result: result}},
			Metadata: visible(),
		},
	}
}

// ----------------------------------------------------------------------------
// Token estimator + cache.

// estimateTokens is chars/4 rounded up; the cache must return the same value and
// not recompute (we assert stability, the observable contract).
func TestEstimateTokensAndCache(t *testing.T) {
	cases := map[string]int{"": 0, "a": 1, "abcd": 1, "abcde": 2, "12345678": 2}
	for in, want := range cases {
		if got := estimateTokens(in); got != want {
			t.Errorf("estimateTokens(%q) = %d, want %d", in, got, want)
		}
	}

	cache := newTokenCache()
	msg := userText("hello world this is a message")
	first := cache.count(msg)
	second := cache.count(msg)
	if first != second {
		t.Fatalf("cache returned different values: %d then %d", first, second)
	}
	if first <= 0 {
		t.Fatalf("expected positive token estimate, got %d", first)
	}
}

// ----------------------------------------------------------------------------
// checkIfCompactionNeeded.

// A short conversation under the threshold must NOT trigger compaction.
func TestCheckUnderThresholdIsFalse(t *testing.T) {
	cache := newTokenCache()
	conv := []Message{userText("hi"), assistantText("hello")}
	if checkIfCompactionNeeded(conv, 1000, DefaultCompactionThreshold, cache) {
		t.Fatalf("tiny conversation should be under threshold")
	}
}

// A conversation whose tokens exceed threshold*limit must trigger compaction; and
// a threshold of <=0 or >=1 disables it regardless of size.
func TestCheckOverThresholdAndDisabled(t *testing.T) {
	cache := newTokenCache()
	conv := synthesizeConversation(8) // long enough to blow a tiny limit

	if !checkIfCompactionNeeded(conv, 40, DefaultCompactionThreshold, cache) {
		t.Fatalf("long conversation over a small limit should need compaction")
	}
	if checkIfCompactionNeeded(conv, 40, 0.0, cache) {
		t.Fatalf("threshold 0 must disable auto-compaction")
	}
	if checkIfCompactionNeeded(conv, 40, 1.0, cache) {
		t.Fatalf("threshold 1 must disable auto-compaction")
	}
}

// Already agent-invisible messages don't count toward the budget — that's how a
// second compaction stays cheap. Mark history invisible and the ratio drops.
func TestCheckIgnoresAgentInvisible(t *testing.T) {
	cache := newTokenCache()
	conv := synthesizeConversation(8)
	if !checkIfCompactionNeeded(conv, 40, DefaultCompactionThreshold, cache) {
		t.Fatalf("precondition: should be over threshold while visible")
	}
	for i := range conv {
		conv[i] = conv[i].withMetadata(conv[i].Metadata.withAgentInvisible())
	}
	if checkIfCompactionNeeded(conv, 40, DefaultCompactionThreshold, cache) {
		t.Fatalf("invisible history must not count toward the budget")
	}
}

// ----------------------------------------------------------------------------
// compactMessages.

// Over-threshold path: the provider is invoked, a summary appears, and the result
// is structurally different from the input.
func TestCompactSummarizesAndCallsProvider(t *testing.T) {
	p := newFakeProvider("[summary] condensed history")
	conv := synthesizeConversation(6)

	out, usage, err := compactMessages(context.Background(), p, conv, false)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if p.lastSystem == "" {
		t.Fatalf("provider was never asked to summarize")
	}
	if !strings.Contains(p.lastSystem, "Conversation history:") {
		t.Fatalf("transcript not embedded in the summarization system prompt")
	}
	agent := agentVisibleMessages(out)
	foundSummary := false
	for _, m := range agent {
		if strings.Contains(extractText(m), "[summary]") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("agent view should contain the summary; got %+v", agent)
	}
	if usage.OutputTokens <= 0 {
		t.Fatalf("summarization usage not returned: %+v", usage)
	}
}

// After compaction the originals are kept but flipped agent-invisible: the model
// no longer sees them, yet the user still does. This is the core visibility swap.
func TestCompactHidesOriginalsFromAgentButKeepsForUser(t *testing.T) {
	p := newFakeProvider("[summary] x")
	conv := synthesizeConversation(5)
	originalUserText := extractText(conv[0])

	out, _, err := compactMessages(context.Background(), p, conv, false)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}

	agent := agentVisibleMessages(out)
	for _, m := range agent {
		// None of the agent-visible messages should be a verbatim original answer.
		if strings.HasPrefix(extractText(m), "Answer 1:") {
			t.Fatalf("an original assistant answer leaked into the agent view: %q", extractText(m))
		}
	}

	user := userVisibleMessages(out)
	seenOriginal := false
	for _, m := range user {
		if extractText(m) == originalUserText {
			seenOriginal = true
		}
		if strings.Contains(extractText(m), "Your context was compacted") {
			t.Fatalf("agent-only continuation leaked into the user view")
		}
	}
	if !seenOriginal {
		t.Fatalf("user view lost the original history")
	}
}

// Auto-compaction preserves the most-recent text-only USER message as a fresh,
// fully-visible turn so the model keeps the live question. Manual compaction does
// not preserve it.
func TestCompactPreservesRecentUserMessage(t *testing.T) {
	p := newFakeProvider("[summary] y")

	// Conversation ending in a text-only user question.
	conv := append(synthesizeConversation(3), userText("FINAL live question?"))

	auto, _, err := compactMessages(context.Background(), p, conv, false)
	if err != nil {
		t.Fatalf("auto compact: %v", err)
	}
	last := auto[len(auto)-1]
	if last.Role != RoleUser || extractText(last) != "FINAL live question?" {
		t.Fatalf("auto-compact should re-append the live user question last; got %+v", last)
	}
	if !last.Metadata.AgentVisible || !last.Metadata.UserVisible {
		t.Fatalf("preserved question should be fully visible: %+v", last.Metadata)
	}

	manual, _, err := compactMessages(context.Background(), p, conv, true)
	if err != nil {
		t.Fatalf("manual compact: %v", err)
	}
	for _, m := range agentVisibleMessages(manual) {
		if extractText(m) == "FINAL live question?" {
			t.Fatalf("manual compaction must not preserve the live user message")
		}
	}
}

// The transcript handed to the summarizer partitions text from tool pairs: a
// text-only user message is preserved, while tool_use/tool_result render with
// their tool labels and are folded into the summary (not preserved verbatim).
func TestCompactPartitionsTextVsToolPairs(t *testing.T) {
	p := newFakeProvider("[summary] z")

	conv := []Message{userText("please read the file")}
	conv = append(conv, toolPair("call_1", "read_file", "file contents here")...)
	conv = append(conv, userText("now the live follow-up question?"))

	out, _, err := compactMessages(context.Background(), p, conv, false)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}

	// The rendered transcript should label the tool pair distinctly from text.
	if !strings.Contains(p.lastSystem, "tool_request(read_file)") {
		t.Fatalf("tool_use not rendered with its label: %q", p.lastSystem)
	}
	if !strings.Contains(p.lastSystem, "tool_response:") {
		t.Fatalf("tool_result not rendered with its label: %q", p.lastSystem)
	}

	// Only the most-recent TEXT-only user message is preserved verbatim; the tool
	// pair is summarized away (not in the agent view as a raw tool_result).
	for _, m := range agentVisibleMessages(out) {
		for _, c := range m.Content {
			if c.Type == "tool_result" {
				t.Fatalf("raw tool_result should not survive into the agent view: %+v", c)
			}
		}
	}
	last := out[len(out)-1]
	if extractText(last) != "now the live follow-up question?" {
		t.Fatalf("text-only user question should be the preserved tail; got %q", extractText(last))
	}
}

// An empty conversation is an explicit error, not a silent no-op.
func TestCompactEmptyConversationErrors(t *testing.T) {
	p := newFakeProvider("")
	if _, _, err := compactMessages(context.Background(), p, nil, false); !errors.Is(err, errEmptyConversation) {
		t.Fatalf("expected errEmptyConversation, got %v", err)
	}
}

// A provider failure during summarization propagates (goose returns the error
// after exhausting its retry ladder; we have no ladder, so it surfaces directly).
func TestCompactProviderErrorPropagates(t *testing.T) {
	p := newFakeProvider("")
	p.completeErr = errors.New("model unavailable")
	conv := synthesizeConversation(4)
	if _, _, err := compactMessages(context.Background(), p, conv, false); err == nil {
		t.Fatalf("expected provider error to propagate")
	}
}
