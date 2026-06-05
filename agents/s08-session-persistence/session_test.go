package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedClock returns a clock function that advances one second per call, so ids
// and timestamps are deterministic within a test.
func fixedClock() func() time.Time {
	t := time.Date(2026, 6, 5, 9, 0, 0, 0, time.UTC)
	return func() time.Time { cur := t; t = t.Add(time.Second); return cur }
}

func newManager(t *testing.T) *SessionManager {
	t.Helper()
	sm, err := NewSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	sm.clock = fixedClock()
	return sm
}

// TestCreateGetRoundTrip: a created session round-trips through Get with its
// metadata intact, and is written to disk as a real file.
func TestCreateGetRoundTrip(t *testing.T) {
	sm := newManager(t)
	created, err := sm.Create("Fix the bug", "/repo", SessionUser)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.SchemaVersion != CurrentSchemaVersion {
		t.Errorf("schema = %d, want %d", created.SchemaVersion, CurrentSchemaVersion)
	}
	if _, err := os.Stat(sm.path(created.ID)); err != nil {
		t.Errorf("session file missing: %v", err)
	}

	got, err := sm.Get(created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != created.ID || got.Name != "Fix the bug" || got.WorkingDir != "/repo" || got.Type != SessionUser {
		t.Errorf("round-trip mismatch: %+v", got)
	}
	if len(got.Conversation) != 0 {
		t.Errorf("new session should have empty conversation, got %d", len(got.Conversation))
	}
}

// TestAddMessageAppends: AddMessage appends in order, persists, accumulates
// tokens, and bumps the message count + updated_at.
func TestAddMessageAppends(t *testing.T) {
	sm := newManager(t)
	s, _ := sm.Create("chat", "/x", SessionUser)
	before := s.UpdatedAt

	if err := sm.AddMessage(s.ID, UserText("hi"), 5); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if err := sm.AddMessage(s.ID, AssistantText("hello"), 7); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}

	got, err := sm.Get(s.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Conversation) != 2 {
		t.Fatalf("conversation len = %d, want 2", len(got.Conversation))
	}
	if got.Conversation[0].AsConcatText() != "hi" || got.Conversation[1].AsConcatText() != "hello" {
		t.Errorf("append order wrong: %+v", got.Conversation)
	}
	if got.TotalTokens != 12 {
		t.Errorf("total tokens = %d, want 12", got.TotalTokens)
	}
	if got.MessageCount != 2 {
		t.Errorf("message count = %d, want 2", got.MessageCount)
	}
	if !got.UpdatedAt.After(before) {
		t.Errorf("updated_at not advanced: %v !> %v", got.UpdatedAt, before)
	}
}

// TestListHeadersOnly: List returns headers (with the right counts/tokens) sorted
// newest-first, and crucially does NOT carry the conversation body.
func TestListHeadersOnly(t *testing.T) {
	sm := newManager(t)
	a, _ := sm.Create("first", "/x", SessionUser)
	b, _ := sm.Create("second", "/x", SessionScheduled)
	sm.AddMessage(a.ID, UserText("one"), 3)
	sm.AddMessage(a.ID, UserText("two"), 4) // a is now the most-recently-updated

	headers := sm.List()
	if len(headers) != 2 {
		t.Fatalf("List len = %d, want 2", len(headers))
	}
	// a was updated last, so it sorts first.
	if headers[0].ID != a.ID {
		t.Errorf("newest-first order wrong: got %s then %s", headers[0].ID, headers[1].ID)
	}
	if headers[0].MessageCount != 2 || headers[0].TotalTokens != 7 {
		t.Errorf("header a = msgs:%d tokens:%d, want 2/7", headers[0].MessageCount, headers[0].TotalTokens)
	}
	if headers[1].ID != b.ID || headers[1].MessageCount != 0 {
		t.Errorf("header b wrong: %+v", headers[1])
	}
	// SessionHeader has no Conversation field — verified at compile time. Confirm
	// the index entry is a header, not a full session, by marshalling it: the JSON
	// must not contain a "conversation" key.
	raw, _ := json.Marshal(headers[0])
	if strings.Contains(string(raw), "conversation") {
		t.Errorf("header leaked conversation body: %s", raw)
	}
}

// TestUnknownIDErrors: Get and AddMessage on an unknown id return
// ErrSessionNotFound (and do not panic).
func TestUnknownIDErrors(t *testing.T) {
	sm := newManager(t)
	if _, err := sm.Get("missing_1"); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("Get unknown: got %v, want ErrSessionNotFound", err)
	}
	if err := sm.AddMessage("missing_1", UserText("x"), 1); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("AddMessage unknown: got %v, want ErrSessionNotFound", err)
	}
}

// TestOldSchemaMigrated: a v1 file (no message_count, missing schema bump) is
// detected on read, migrated to the current version, and rewritten in place.
func TestOldSchemaMigrated(t *testing.T) {
	dir := t.TempDir()
	// Hand-write a legacy session file: schema_version 1, no message_count, two
	// messages in the conversation.
	legacy := map[string]interface{}{
		"schema_version": 1,
		"id":             "20260101_1",
		"name":           "old session",
		"working_dir":    "/old",
		"session_type":   "user",
		"created_at":     "2026-01-01T00:00:00Z",
		"updated_at":     "2026-01-01T00:00:00Z",
		"total_tokens":   42,
		"conversation": []map[string]interface{}{
			{"role": "user", "content": []map[string]string{{"type": "text", "text": "hi"}}},
			{"role": "assistant", "content": []map[string]string{{"type": "text", "text": "yo"}}},
		},
	}
	data, _ := json.MarshalIndent(legacy, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "20260101_1.json"), data, 0o644); err != nil {
		t.Fatalf("write legacy: %v", err)
	}

	sm, err := NewSessionManager(dir)
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	got, err := sm.Get("20260101_1")
	if err != nil {
		t.Fatalf("Get migrated: %v", err)
	}
	if got.SchemaVersion != CurrentSchemaVersion {
		t.Errorf("schema after migrate = %d, want %d", got.SchemaVersion, CurrentSchemaVersion)
	}
	if got.MessageCount != 2 {
		t.Errorf("migrated message_count = %d, want 2 (derived from conversation)", got.MessageCount)
	}
	// The upgrade must be persisted: the file on disk now says v2.
	raw, _ := os.ReadFile(filepath.Join(dir, "20260101_1.json"))
	var onDisk Session
	json.Unmarshal(raw, &onDisk)
	if onDisk.SchemaVersion != CurrentSchemaVersion {
		t.Errorf("file not rewritten after migrate: schema = %d", onDisk.SchemaVersion)
	}
}

// TestFutureSchemaRejected: a file from a NEWER binary (schema > current) is
// refused rather than silently mishandled.
func TestFutureSchemaRejected(t *testing.T) {
	dir := t.TempDir()
	future := Session{SchemaVersion: CurrentSchemaVersion + 1, ID: "20990101_1", Name: "future"}
	data, _ := json.MarshalIndent(future, "", "  ")
	os.WriteFile(filepath.Join(dir, "20990101_1.json"), data, 0o644)

	if _, err := NewSessionManager(dir); err == nil {
		t.Errorf("expected error opening a future-schema session, got nil")
	}
}

// TestPersistenceAcrossReopen: a fresh manager over the same directory recovers
// every session, body included — the core "survive a restart" guarantee.
func TestPersistenceAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	sm, _ := NewSessionManager(dir)
	sm.clock = fixedClock()
	s, _ := sm.Create("persist me", "/p", SessionUser)
	sm.AddMessage(s.ID, UserText("remember this"), 6)

	sm2, err := NewSessionManager(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if len(sm2.List()) != 1 {
		t.Fatalf("reopened index has %d sessions, want 1", len(sm2.List()))
	}
	got, err := sm2.Get(s.ID)
	if err != nil {
		t.Fatalf("Get after reopen: %v", err)
	}
	if len(got.Conversation) != 1 || got.Conversation[0].AsConcatText() != "remember this" {
		t.Errorf("conversation not recovered: %+v", got.Conversation)
	}
}

// TestDemoGoldenFile pins main.go's demo() output so docs and behavior stay in
// sync. The demo uses its own fixed clock, so the bytes are reproducible.
func TestDemoGoldenFile(t *testing.T) {
	var buf bytes.Buffer
	if err := demo(&buf, t.TempDir()); err != nil {
		t.Fatalf("demo: %v", err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "expected.txt"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if buf.String() != string(want) {
		t.Errorf("demo output drifted from testdata/expected.txt.\n--- got ---\n%s\n--- want ---\n%s",
			buf.String(), want)
	}
}
