---
title: "s08 · Session persistence"
chapter: 08
slug: s08-session-persistence
est_read_min: 11
---

# s08 · Session persistence

> What this teaches: **session persistence** — the layer that makes a conversation survive a process restart. It gets its own chapter because durability is its own design problem: you need a schema version so old files don't strand a user's history, and header-only listing so a "recent sessions" screen never loads megabytes of message bodies.

---

## Problem

Everything so far has lived in memory. s02 gave us a `Message` list, s03–s07 grew a loop that fills it, but the moment the process exits, the conversation is gone. A real agent is *interactive across sessions*: you close the terminal, reopen tomorrow, and expect the chat to still be there — with its token tally, its working directory, the lot.

Persistence sounds like "just write JSON to a file", and the happy path is. The non-obvious parts are the two that bite in production. First, **listing**: a session picker needs names and message counts for dozens of sessions, but if you deserialize every conversation just to draw that list, the screen gets slower the longer your history grows. Second, **change over time**: the on-disk shape *will* evolve, and a user who upgrades the binary must not lose sessions written by the old one. This chapter builds a `SessionManager` that handles both — cheap header listing and schema-versioned migration — on top of the s02 message types.

## Solution

A `SessionManager` owns a directory of session files (one JSON file per session) and an **in-memory index of headers** — everything *except* the conversation. The conversation is loaded lazily, only when you `Get` a specific session by id. That single split is what makes `List` O(number of sessions) instead of O(total bytes on disk).

Three design decisions carry the chapter:

1. **Header index, not full load.** `List` returns `SessionHeader`s (name, count, tokens, timestamps) straight from the in-memory map and never opens a conversation file. Upstream gets the same property from SQL: a header `SELECT` plus a `COUNT(*)`, never the messages table.
2. **A schema version on every file.** Each `Session` records the `CurrentSchemaVersion` that wrote it. On read, `migrate()` walks an old file up to the current version (and re-persists it); a *future*-version file is refused rather than mishandled. A version bump never strands history.
3. **Atomic writes.** Every save goes to a temp file in the same directory, then `rename`s over the target. The rename is atomic, so a crash mid-write can't leave a half-written session that the next startup scan would choke on.

## How It Works

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────┐
│  Create ─▶ session.json  ─┐                               │
│  AddMessage ─▶ (rewrite)  ├─▶  sessions/ dir on disk      │
│                           │                               │
│  startup scan ◀───────────┘                               │
│      │  decode header (migrate if old)                    │
│      ▼                                                     │
│  index: map[id]SessionHeader  ──▶  List() newest-first    │
│      │                                                     │
│      └─ Get(id) ──▶ read file ──▶ full Session+messages   │
└──────────────────────────────────────────────────────────┘
```

The core ~50 lines (excerpt from [`agents/s08-session-persistence/session.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s08-session-persistence/session.go)):

```go
func (sm *SessionManager) AddMessage(id string, m Message, tokens int) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if _, ok := sm.index[id]; !ok {
		return fmt.Errorf("%w: %q", ErrSessionNotFound, id)
	}
	s, err := sm.readFile(id) // decode + migrate if it predates CurrentSchemaVersion
	if err != nil {
		return err
	}
	s.Conversation = append(s.Conversation, m)
	s.MessageCount = len(s.Conversation)
	s.TotalTokens += tokens
	s.UpdatedAt = sm.clock()
	if err := sm.writeFileLocked(s); err != nil { // temp file -> atomic rename
		return err
	}
	sm.index[id] = s.header() // keep the header index in sync
	return nil
}

func (sm *SessionManager) List() []SessionHeader {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	out := make([]SessionHeader, 0, len(sm.index))
	for _, h := range sm.index { // headers only — never reads a conversation
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt) // newest first
	})
	return out
}

func migrate(s *Session) (bool, error) {
	if s.SchemaVersion > CurrentSchemaVersion { // a newer binary wrote this
		return false, fmt.Errorf("session %s has schema v%d, newer than supported v%d",
			s.ID, s.SchemaVersion, CurrentSchemaVersion)
	}
	changed := false
	if s.SchemaVersion < 2 { // v0/v1 -> v2: derive the new message_count field
		s.MessageCount = len(s.Conversation)
		s.SchemaVersion = 2
		changed = true
	}
	return changed, nil
}
```

**4 non-obvious points**:

1. **The header index is the whole performance story.** `List` reads a `map[id]SessionHeader`, not files — so it costs nothing per session body, however long the chats are. The index is rebuilt once on startup by scanning the directory (`rebuildIndex`), which is the only time we touch every file.
2. **AddMessage rewrites the whole file.** Upstream does an `INSERT` of one row into a `messages` table; we re-serialize the entire session. Simpler, atomic via rename, and fine for teaching-sized conversations — at goose's scale you'd want the row-append (see Reading notes).
3. **Migration upgrades, never rejects (downward).** An old file is detected by its `SchemaVersion` and walked up; the upgrade is then *persisted* so it never re-migrates. Only a *future* version (something a newer binary wrote) is an error — we can't know its shape.
4. **The clock is injectable.** `sm.clock` defaults to `time.Now` but tests and `demo()` swap in a fixed, one-second-per-call clock, which is what makes the generated ids (`20260605_1`) and the golden file reproducible.

## What Changed (vs. s02)

```diff
-// s02: a Message list that lives only in memory.
-conversation := []Message{ UserMessage().WithText("..."), /* ... */ }
+// s08: the list is wrapped in a durable, versioned Session record...
+type Session struct {
+	SchemaVersion int         `json:"schema_version"` // for migrations
+	ID            string      `json:"id"`
+	Name          string      `json:"name"`
+	WorkingDir    string      `json:"working_dir"`
+	Type          SessionType `json:"session_type"`
+	CreatedAt     time.Time   `json:"created_at"`
+	UpdatedAt     time.Time   `json:"updated_at"`
+	TotalTokens   int         `json:"total_tokens"`
+	MessageCount  int         `json:"message_count"`
+	Conversation  []Message   `json:"conversation"` // the unchanged s02 type
+}
+// ...and a manager persists/indexes/migrates it.
+sm, _ := NewSessionManager(dir)
+s, _ := sm.Create("Refactor the parser", "/work", SessionUser)
+sm.AddMessage(s.ID, UserText("where is the tokenizer?"), 12)
```

The semantic shift: s02 owned a value, s08 owns a *store*. A conversation is no longer just data you hold — it has an identity (`id`), a lifecycle (create → append → reopen), and a version that lets its on-disk shape evolve without breaking old files. The `Message`/`Content` types are byte-identical to s02; s08 only needs to carry them through (de)serialization, so it re-declares the same shape with plain struct tags instead of s02's custom codec.

## Try It

```bash
cd agents/s08-session-persistence

# Create two sessions, append a chat, list headers, then reopen from disk.
go run .

# Tests (no network, no database; every test uses its own t.TempDir()):
go test -v ./...
```

Expected output shape (deterministic — fixed clock + temp dir, byte-for-byte reproducible):

```
== Created ==
20260605_1  type=user  schema=v2
20260605_2  type=scheduled  schema=v2

== List (headers only, newest first) ==
20260605_1  "Refactor the parser" msgs=3 tokens=25
20260605_2  "Nightly lint"       msgs=0 tokens=0

== Reopen (simulated restart) ==
loaded 20260605_1 with 3 messages, 25 tokens
  [0] user: "Where is the tokenizer?"
  [1] assistant: "It lives in lexer.go."
  [2] user: "Thanks!"

== Unknown id ==
get nope_1 -> session not found: "nope_1"
```

The key facts: ids are dated + monotonic (`20260605_1`, `_2`); `List` shows counts/tokens without loading bodies; and a brand-new manager over the same directory recovers the full conversation — that is persistence surviving a restart.

## Upstream Source Reading

In goose the equivalent lives in `crates/goose/src/session/session_manager.rs`. Upstream persists to a single SQLite database (`sessions.db`) with a `sessions` table and a separate `messages` table, fronted by a connection pool; we use one JSON file per session plus an in-memory header index. The shapes map 1:1 — the same `Session` struct, the same id scheme, the same `include_messages` split that powers header-only listing — only the storage backend differs. (Fully annotated version with a reading map: [`upstream-readings/s08-session-persistence.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s08-session-persistence.rs).)

```upstream:crates/goose/src/session/session_manager.rs#L55-L89
pub struct Session {
    pub id: String,
    pub working_dir: PathBuf,
    #[serde(alias = "description")] // old files used "description" — a migration in serde
    pub name: String,
    pub user_set_name: bool,
    pub session_type: SessionType,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    pub extension_data: ExtensionData,
    pub total_tokens: Option<i32>,          // the running tally we mirror as a plain int
    // ... ~15 more accumulated-token / cost / recipe / model / provider fields,
    //     all belonging to later chapters; we keep only the load-bearing core.
    pub conversation: Option<Conversation>, // Option: a header-only load leaves this None
    pub message_count: usize,               // filled even when conversation is None
    #[serde(default)]
    pub goose_mode: GooseMode,
    #[serde(default)]
    pub archived_at: Option<DateTime<Utc>>,
}
```

**Reading notes**:

- **SQLite vs. JSON files**: upstream's store is a `Pool<Sqlite>` over `sessions.db` (two tables), which gives indexed queries, partial loads, and concurrent writers for free. We chose JSON-per-file so the chapter stays stdlib-only and the tests need no database — at the cost of rewriting a whole file on each `AddMessage` (see next note).
- **Append vs. rewrite**: upstream `add_message` (L1451-1484) does one `INSERT` into the `messages` table plus an `UPDATE` of `updated_at`, in a single transaction — O(1) regardless of conversation length. Our `AddMessage` re-serializes the whole session; correct and atomic (temp file → rename), but O(conversation size). The right trade for teaching, the wrong one at goose's scale.
- **`conversation: Option<Conversation>`**: this is the type-level encoding of header-only listing. A header load leaves it `None` and fills `message_count` from a `COUNT(*)`; a full `get_session(id, true)` fills it from the messages table (L1263-1274). Our Go split is the same idea expressed as `SessionHeader` (no body) vs. `Session` (with body).
- **`#[serde(alias = "description")]`**: upstream renamed a field but kept reading the old key — a migration done entirely in the serializer. We model the same "absent field decodes to a sensible default" with `MessageCount` deriving from the conversation in `migrate()`.
- **A "correct but imperfect" choice we keep**: our `migrate()` has exactly one step (v1 → v2). Upstream runs an *ordered chain* from the stored version up to 13 (`run_migrations`, L912-927), each step idempotent DDL. One step is enough to teach the pattern — detect the stored version, walk it forward, persist — without drowning the chapter in migration history.

**Read further**: start at `SessionManager` (L307) → `create_session` (L1198) for the id scheme, follow `get_session` (L1243) to see the `include_messages` split, then read `run_migrations` (L912) → `get_schema_version` (L937) for how a store is upgraded on open. That trace is the real-source map for s08 → s09.

---

**Next**: s09 builds **context compaction** on top of this stored conversation — when the token count crosses ~80% of the window, it asks the provider to summarize the old messages so the loop can keep going without overflowing.
