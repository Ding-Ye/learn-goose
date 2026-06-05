package main

import (
	"fmt"
	"io"
	"os"
	"time"
)

// main is a guided tour of the SessionManager: create a session, append a few
// messages, list headers without loading bodies, then re-open the manager from the
// same directory to prove persistence survives a "restart". Output is
// deterministic (fixed clock, temp dir) so testdata/expected.txt can pin it.
func main() {
	dir, err := os.MkdirTemp("", "s08-demo-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)

	if err := demo(os.Stdout, dir); err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
}

// demo runs the tour against an arbitrary writer and a caller-supplied directory
// so a golden-file test can capture it byte-for-byte (see session_test.go /
// testdata/expected.txt). It installs a fixed clock so ids and timestamps are
// stable across runs.
func demo(out io.Writer, dir string) error {
	sm, err := NewSessionManager(dir)
	if err != nil {
		return err
	}
	// Deterministic clock: every Create/AddMessage advances it by one second so the
	// generated ids and updated_at values are reproducible.
	tick := time.Date(2026, 6, 5, 9, 0, 0, 0, time.UTC)
	sm.clock = func() time.Time { t := tick; tick = tick.Add(time.Second); return t }

	// 1. Create two sessions of different types.
	chat, err := sm.Create("Refactor the parser", "/work/parser", SessionUser)
	if err != nil {
		return err
	}
	cron, err := sm.Create("Nightly lint", "/work/parser", SessionScheduled)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "== Created ==")
	fmt.Fprintf(out, "%s  type=%s  schema=v%d\n", chat.ID, chat.Type, chat.SchemaVersion)
	fmt.Fprintf(out, "%s  type=%s  schema=v%d\n", cron.ID, cron.Type, cron.SchemaVersion)

	// 2. Append a short conversation to the chat session, tracking tokens.
	_ = sm.AddMessage(chat.ID, UserText("Where is the tokenizer?"), 12)
	_ = sm.AddMessage(chat.ID, AssistantText("It lives in lexer.go."), 9)
	_ = sm.AddMessage(chat.ID, UserText("Thanks!"), 4)

	// 3. List headers — this never reads a conversation off disk.
	fmt.Fprintln(out, "\n== List (headers only, newest first) ==")
	for _, h := range sm.List() {
		fmt.Fprintf(out, "%s  %-20q msgs=%d tokens=%d\n", h.ID, h.Name, h.MessageCount, h.TotalTokens)
	}

	// 4. Simulate a restart: a brand-new manager over the SAME directory rebuilds
	//    its index from the files on disk and can load the full conversation back.
	fmt.Fprintln(out, "\n== Reopen (simulated restart) ==")
	sm2, err := NewSessionManager(dir)
	if err != nil {
		return err
	}
	got, err := sm2.Get(chat.ID)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "loaded %s with %d messages, %d tokens\n", got.ID, len(got.Conversation), got.TotalTokens)
	for i, m := range got.Conversation {
		fmt.Fprintf(out, "  [%d] %s: %q\n", i, m.Role, m.AsConcatText())
	}

	// 5. Unknown id is a typed error, not a panic.
	if _, err := sm2.Get("nope_1"); err != nil {
		fmt.Fprintf(out, "\n== Unknown id ==\nget nope_1 -> %v\n", err)
	}
	return nil
}
