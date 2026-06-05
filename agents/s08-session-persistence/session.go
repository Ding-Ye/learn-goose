package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// CurrentSchemaVersion is bumped whenever the on-disk Session shape changes in a
// way that needs a migration. Upstream goose keeps the same constant —
// CURRENT_SCHEMA_VERSION = 13 (session_manager.rs L22) — and runs migration steps
// from the stored version up to the current one. We teach the mechanism with a
// single tiny migration (v1 -> v2) in migrate().
const CurrentSchemaVersion = 2

// SessionType groups sessions by who/what created them, so a listing UI can show
// only user-driven chats and hide scheduled or sub-agent runs. Mirrors goose's
// SessionType enum (session_manager.rs L41-50); we keep the three that matter for
// teaching and drop Terminal/Gateway/Acp.
type SessionType string

const (
	SessionUser      SessionType = "user"      // an interactive chat (the default)
	SessionScheduled SessionType = "scheduled" // started by a cron-like scheduler
	SessionSubAgent  SessionType = "sub_agent" // spawned by another agent
)

// Session is the persisted record. It wraps the conversation (the s02 Message
// list) with the metadata a restart needs: a stable id, a human name, the working
// directory it ran in, a running token tally, type, timestamps, and the schema
// version that wrote the file. Mirrors goose's Session struct (session_manager.rs
// L56-89); we drop the ~20 accumulated-token / cost / recipe / model fields that
// belong to later chapters and keep the load-bearing core.
type Session struct {
	SchemaVersion int         `json:"schema_version"`
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	WorkingDir    string      `json:"working_dir"`
	Type          SessionType `json:"session_type"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
	TotalTokens   int         `json:"total_tokens"`
	MessageCount  int         `json:"message_count"`
	Conversation  []Message   `json:"conversation"`
}

// SessionHeader is the cheap projection used by List: everything *except* the
// conversation. Upstream lists sessions with a SQL SELECT that omits the messages
// table and reads message_count from a COUNT(*) (session_manager.rs L1243-1274);
// we get the same "don't load the body to show the list" property by keeping the
// headers in an in-memory index and never touching the per-session files.
type SessionHeader struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	WorkingDir   string      `json:"working_dir"`
	Type         SessionType `json:"session_type"`
	CreatedAt    time.Time   `json:"created_at"`
	UpdatedAt    time.Time   `json:"updated_at"`
	TotalTokens  int         `json:"total_tokens"`
	MessageCount int         `json:"message_count"`
}

// ErrSessionNotFound is returned by Get/AddMessage for an unknown id. Upstream
// surfaces the same condition as anyhow!("Session not found") (L1261).
var ErrSessionNotFound = errors.New("session not found")

// SessionManager is the storage layer: one JSON file per session under sessionsDir,
// plus an in-memory index of headers for fast listing. It mirrors goose's
// SessionManager (session_manager.rs L273-358), which fronts a SQLite pool; our
// store is files + a map, which keeps the chapter dependency-free.
//
// The index is the teaching point. A naive List would open and decode every
// session file just to print names — O(total bytes on disk). By caching headers
// (and only headers) we make List O(number of sessions) and never deserialize a
// single Message. The mutex guards the index so the manager is safe to share.
type SessionManager struct {
	dir   string
	mu    sync.Mutex
	index map[string]SessionHeader
	clock func() time.Time // injectable so tests get deterministic timestamps
}

// NewSessionManager opens (creating if needed) a sessions directory and rebuilds
// the header index from whatever files are already there — that "scan on startup"
// is what makes sessions survive a restart. Files written by an older schema are
// migrated in place as they are read.
func NewSessionManager(dir string) (*SessionManager, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create sessions dir: %w", err)
	}
	sm := &SessionManager{
		dir:   dir,
		index: make(map[string]SessionHeader),
		clock: time.Now,
	}
	if err := sm.rebuildIndex(); err != nil {
		return nil, err
	}
	return sm, nil
}

// path returns the on-disk filename for a session id. ids are constructed by
// Create and never contain a separator, but we Base() defensively so a crafted id
// can never escape the sessions directory.
func (sm *SessionManager) path(id string) string {
	return filepath.Join(sm.dir, filepath.Base(id)+".json")
}

// rebuildIndex scans sessionsDir, decodes each file's header, migrating any that
// predate CurrentSchemaVersion, and populates the in-memory index.
func (sm *SessionManager) rebuildIndex() error {
	entries, err := os.ReadDir(sm.dir)
	if err != nil {
		return fmt.Errorf("read sessions dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		s, err := sm.readFile(id)
		if err != nil {
			return fmt.Errorf("index %s: %w", id, err)
		}
		sm.index[s.ID] = s.header()
	}
	return nil
}

// Create makes a new session, persists it, and indexes its header. The id is
// derived from the date plus a monotonic counter so listings sort sensibly and
// two sessions created the same day never collide — the same scheme goose builds
// in SQL with MAX(SUBSTR(id, 10)) + 1 (session_manager.rs L1208-1224).
func (sm *SessionManager) Create(name, workingDir string, t SessionType) (*Session, error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	now := sm.clock()
	id := sm.nextIDLocked(now)
	s := &Session{
		SchemaVersion: CurrentSchemaVersion,
		ID:            id,
		Name:          name,
		WorkingDir:    workingDir,
		Type:          t,
		CreatedAt:     now,
		UpdatedAt:     now,
		Conversation:  []Message{},
	}
	if err := sm.writeFileLocked(s); err != nil {
		return nil, err
	}
	sm.index[s.ID] = s.header()
	return s, nil
}

// nextIDLocked returns "<YYYYMMDD>_<n>" with n one past the highest counter
// already used for today's date in the index. Caller holds sm.mu.
func (sm *SessionManager) nextIDLocked(now time.Time) string {
	day := now.Format("20060102")
	prefix := day + "_"
	max := 0
	for id := range sm.index {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(id[len(prefix):], "%d", &n); err == nil && n > max {
			max = n
		}
	}
	return fmt.Sprintf("%s%d", prefix, max+1)
}

// Get loads a full session — conversation included — by id, migrating it if it was
// written by an older schema. Returns ErrSessionNotFound for an unknown id.
func (sm *SessionManager) Get(id string) (*Session, error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if _, ok := sm.index[id]; !ok {
		return nil, fmt.Errorf("%w: %q", ErrSessionNotFound, id)
	}
	return sm.readFile(id)
}

// AddMessage appends one message to a session and re-persists it, bumping
// UpdatedAt and the running token tally. Upstream does the equivalent with an
// INSERT into the messages table plus an UPDATE of updated_at, in one transaction
// (session_manager.rs L1451-1483). We rewrite the whole file: simpler, atomic via
// a temp-file rename, and fine for teaching-sized conversations.
func (sm *SessionManager) AddMessage(id string, m Message, tokens int) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if _, ok := sm.index[id]; !ok {
		return fmt.Errorf("%w: %q", ErrSessionNotFound, id)
	}
	s, err := sm.readFile(id)
	if err != nil {
		return err
	}
	s.Conversation = append(s.Conversation, m)
	s.MessageCount = len(s.Conversation)
	s.TotalTokens += tokens
	s.UpdatedAt = sm.clock()
	if err := sm.writeFileLocked(s); err != nil {
		return err
	}
	sm.index[id] = s.header()
	return nil
}

// List returns session headers — names, counts, tokens, timestamps — without ever
// reading a conversation off disk. Results are sorted newest-updated first, the
// order a "recent sessions" UI wants. This is the payoff of the header index.
func (sm *SessionManager) List() []SessionHeader {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	out := make([]SessionHeader, 0, len(sm.index))
	for _, h := range sm.index {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID > out[j].ID // stable tiebreak
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// readFile decodes one session file and runs migrate() on it. Not locked itself —
// every caller already holds sm.mu.
func (sm *SessionManager) readFile(id string) (*Session, error) {
	data, err := os.ReadFile(sm.path(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %q", ErrSessionNotFound, id)
		}
		return nil, fmt.Errorf("read session %s: %w", id, err)
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("decode session %s: %w", id, err)
	}
	migrated, err := migrate(&s)
	if err != nil {
		return nil, err
	}
	// Persist the upgrade so the file is never re-migrated on the next read.
	if migrated {
		if err := sm.writeFileLocked(&s); err != nil {
			return nil, err
		}
	}
	return &s, nil
}

// writeFileLocked serializes a session to its file atomically: write to a temp
// file in the same directory, then rename over the target. The rename is atomic on
// every OS we care about, so a crash mid-write can never leave a half-written
// session that the next startup scan would choke on. Caller holds sm.mu.
func (sm *SessionManager) writeFileLocked(s *Session) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode session %s: %w", s.ID, err)
	}
	tmp, err := os.CreateTemp(sm.dir, s.ID+".*.tmp")
	if err != nil {
		return fmt.Errorf("temp session %s: %w", s.ID, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("write session %s: %w", s.ID, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close session %s: %w", s.ID, err)
	}
	if err := os.Rename(tmpName, sm.path(s.ID)); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename session %s: %w", s.ID, err)
	}
	return nil
}

// header projects the listing-only fields out of a full session.
func (s *Session) header() SessionHeader {
	return SessionHeader{
		ID:           s.ID,
		Name:         s.Name,
		WorkingDir:   s.WorkingDir,
		Type:         s.Type,
		CreatedAt:    s.CreatedAt,
		UpdatedAt:    s.UpdatedAt,
		TotalTokens:  s.TotalTokens,
		MessageCount: s.MessageCount,
	}
}

// migrate upgrades an in-memory Session from whatever schema wrote it up to
// CurrentSchemaVersion, returning whether anything changed. Upstream runs an
// ordered chain of steps from the stored version to the current one
// (session_manager.rs L915-927); we model that with one real step. The pattern is
// what matters: a file written by an old binary is detected and repaired, never
// rejected — so users never lose a session to a version bump.
func migrate(s *Session) (bool, error) {
	if s.SchemaVersion > CurrentSchemaVersion {
		return false, fmt.Errorf("session %s has schema v%d, newer than supported v%d",
			s.ID, s.SchemaVersion, CurrentSchemaVersion)
	}
	changed := false
	// v0/v1 -> v2: early sessions had no message_count field; derive it from the
	// conversation length. (v0 is "field absent" == the zero value.)
	if s.SchemaVersion < 2 {
		s.MessageCount = len(s.Conversation)
		s.SchemaVersion = 2
		changed = true
	}
	return changed, nil
}
