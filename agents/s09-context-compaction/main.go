package main

import (
	"context"
	"flag"
	"fmt"
	"os"
)

// main runs an offline demo of the compaction cycle: build a long conversation,
// show it crossing the threshold, compact it, then report what the model vs. the
// user each see afterward. Everything uses the fakeProvider, so no API key or
// network is required.
func main() {
	contextLimit := flag.Int("limit", 120, "model context window in (estimated) tokens")
	threshold := flag.Float64("threshold", DefaultCompactionThreshold, "auto-compact ratio (0<t<1; <=0 or >=1 disables)")
	turns := flag.Int("turns", 8, "number of user/assistant exchanges to synthesize")
	manual := flag.Bool("manual", false, "manual compaction (preserve no live user message)")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(),
			"usage: s09 [-limit N] [-threshold T] [-turns N] [-manual]\n\n"+
				"  Offline demo of context compaction (no API key, no network).\n"+
				"    s09                       # default: 8 turns, limit 120, threshold 0.8\n"+
				"    s09 -turns 2              # stays under threshold -> no compaction\n"+
				"    s09 -threshold 0          # auto-compact disabled\n")
	}
	flag.Parse()

	cache := newTokenCache()
	conv := synthesizeConversation(*turns)

	tokens := 0
	for _, m := range conv {
		if m.isAgentVisible() {
			tokens += cache.count(m)
		}
	}
	ratio := float64(tokens) / float64(*contextLimit)
	fmt.Fprintf(os.Stderr, "[s09] %d messages, ~%d agent-visible tokens, limit=%d, ratio=%.2f, threshold=%.2f\n",
		len(conv), tokens, *contextLimit, ratio, *threshold)

	if !checkIfCompactionNeeded(conv, *contextLimit, *threshold, cache) {
		fmt.Println("under threshold — no compaction needed; conversation passes through unchanged.")
		return
	}

	fmt.Println("over threshold — compacting...")
	p := newFakeProvider("[summary] User asked a series of questions; assistant answered each. Key facts retained.")
	compacted, usage, err := compactMessages(context.Background(), p, conv, *manual)
	if err != nil {
		fmt.Fprintf(os.Stderr, "compaction failed: %v\n", err)
		os.Exit(1)
	}

	agentView := agentVisibleMessages(compacted)
	userView := userVisibleMessages(compacted)
	newTokens := 0
	for _, m := range agentView {
		newTokens += cache.count(m)
	}

	fmt.Printf("\ncompacted: %d total messages\n", len(compacted))
	fmt.Printf("  agent now sees %d messages (~%d tokens, down from ~%d)\n", len(agentView), newTokens, tokens)
	fmt.Printf("  user still sees %d messages (full history preserved)\n", len(userView))
	fmt.Printf("  summarization usage: in=%d out=%d\n\n", usage.InputTokens, usage.OutputTokens)

	fmt.Println("what the MODEL reads after compaction:")
	for _, m := range agentView {
		fmt.Printf("  %-9s %s\n", "["+string(m.Role)+"]", truncate(extractText(m), 64))
	}
}

// synthesizeConversation builds a conversation of N user/assistant text exchanges
// with default (fully visible) metadata — long enough to cross the demo threshold.
func synthesizeConversation(turns int) []Message {
	if turns < 1 {
		turns = 1
	}
	conv := make([]Message, 0, turns*2)
	for i := 0; i < turns; i++ {
		conv = append(conv, userText(fmt.Sprintf(
			"Question %d: can you explain part %d of the design in some detail please?", i+1, i+1)))
		conv = append(conv, assistantText(fmt.Sprintf(
			"Answer %d: part %d works by doing the thing thoroughly, with several caveats worth noting.", i+1, i+1)))
	}
	return conv
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
