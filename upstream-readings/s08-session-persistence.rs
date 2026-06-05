// Source: crates/goose/src/session/session_manager.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalink:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/session/session_manager.rs#L22-L89
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/session/session_manager.rs#L1198-L1277
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/session/session_manager.rs#L1451-L1484
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/session/session_manager.rs#L912-L957
//
// This is goose's persistence layer. Where our Go SessionManager
// (agents/s08-session-persistence/session.go) writes one JSON file per session
// plus an in-memory header index, upstream uses a single SQLite database
// (sessions.db) with a `sessions` table and a separate `messages` table, fronted
// by a connection pool. The shapes we teach map 1:1; the storage backend differs.
//
// ============================================================================
// L22 + L41-89 — the schema version and the Session record.
// The version is the linchpin of safe upgrades; the struct is what gets stored.
// ============================================================================

// >>> Bumped on every breaking on-disk change. Our Go CurrentSchemaVersion is the
// >>> same idea at a much smaller number (we ship one teaching migration).
pub const CURRENT_SCHEMA_VERSION: i32 = 13;
pub const SESSIONS_FOLDER: &str = "sessions";
pub const DB_NAME: &str = "sessions.db";

// >>> SessionType groups sessions so a UI can list user chats and hide the rest.
// >>> We keep User/Scheduled/SubAgent and drop Terminal/Gateway/Acp.
#[serde(rename_all = "snake_case")]
pub enum SessionType {
    #[default]
    User,
    Scheduled,
    SubAgent,
    Hidden,
    Terminal,
    Gateway,
    Acp,
}

pub struct Session {
    pub id: String,
    pub working_dir: PathBuf,
    #[serde(alias = "description")] // >>> old files used "description"; alias = a tiny migration-in-serde
    pub name: String,
    pub user_set_name: bool,
    pub session_type: SessionType,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    pub extension_data: ExtensionData,
    pub total_tokens: Option<i32>, // >>> the running tally we mirror (as a plain int)
    // >>> ... ~15 more accumulated-token / cost / recipe / model / provider fields
    // >>> live here; they belong to later chapters. We keep only the load-bearing core.
    pub conversation: Option<Conversation>, // >>> Option: a header-only load leaves this None
    pub message_count: usize,               // >>> filled even when conversation is None — see get_session
    #[serde(default)]
    pub goose_mode: GooseMode,
    #[serde(default)]
    pub archived_at: Option<DateTime<Utc>>,
}

// ============================================================================
// L1198-1241 — create_session. Note the id-generation trick.
// ============================================================================

async fn create_session(
    &self,
    working_dir: PathBuf,
    name: String,
    session_type: SessionType,
    goose_mode: GooseMode,
) -> Result<Session> {
    let pool = self.pool().await?;
    // >>> BEGIN IMMEDIATE takes the write lock up front so two concurrent
    // >>> first-writers can't both compute the same next id. Our Go version gets
    // >>> the same exclusivity from a sync.Mutex around the index.
    let mut tx = pool.begin_with("BEGIN IMMEDIATE").await?;

    let today = chrono::Utc::now().format("%Y%m%d").to_string();
    let session = sqlx::query_as(
        r#"
            INSERT INTO sessions (id, name, user_set_name, session_type, working_dir, extension_data, goose_mode)
            VALUES (
                -- >>> id = "<YYYYMMDD>_<n>", where n = 1 + the max counter already
                -- >>> used today. SUBSTR(id, 10) skips the "YYYYMMDD_" prefix.
                -- >>> Our nextIDLocked() computes the identical id in Go.
                ? || '_' || CAST(COALESCE((
                    SELECT MAX(CAST(SUBSTR(id, 10) AS INTEGER))
                    FROM sessions
                    WHERE id LIKE ? || '_%'
                ), 0) + 1 AS TEXT),
                ?, FALSE, ?, ?, '{}', ?
            )
            RETURNING *
            "#,
    )
    .bind(&today).bind(&today).bind(&name)
    .bind(session_type.to_string())
    .bind(&*working_dir.to_string_lossy())
    .bind(goose_mode.to_string())
    .fetch_one(&mut *tx)
    .await?;

    tx.commit().await?;
    Ok(session)
}

// ============================================================================
// L1243-1277 — get_session. The `include_messages` flag is the whole point of
// header-only listing: callers that just want metadata never load the body.
// ============================================================================

async fn get_session(&self, id: &str, include_messages: bool) -> Result<Session> {
    let pool = self.pool().await?;
    let mut session = sqlx::query_as::<_, Session>(
        // >>> SELECT pulls only the `sessions` row — never the messages table.
        r#"SELECT id, working_dir, name, ... FROM sessions WHERE id = ?"#,
    )
    .bind(id)
    .fetch_optional(pool)
    .await?
    // >>> Unknown id -> error. Our Go Get returns ErrSessionNotFound.
    .ok_or_else(|| anyhow::anyhow!("Session not found"))?;

    if include_messages {
        // >>> Full load: read the conversation, then set message_count from it.
        let conv = self.get_conversation(&session.id).await?;
        session.message_count = conv.messages().len();
        session.conversation = Some(conv);
    } else {
        // >>> Header load: a COUNT(*) instead of fetching every row. conversation
        // >>> stays None. This is exactly what our List avoids by caching headers.
        let count = sqlx::query_scalar::<_, i64>(
            "SELECT COUNT(*) FROM messages WHERE session_id = ?",
        )
        .bind(&session.id)
        .fetch_one(pool)
        .await? as usize;
        session.message_count = count;
    }
    Ok(session)
}

// ============================================================================
// L1451-1484 — add_message. One INSERT into messages + one UPDATE of updated_at,
// in a single transaction. We rewrite the whole JSON file instead (atomic rename).
// ============================================================================

async fn add_message(&self, session_id: &str, message: &Message) -> Result<()> {
    let pool = self.pool().await?;
    let mut tx = pool.begin_with("BEGIN IMMEDIATE").await?;

    // >>> Messages are appended, never replacing the conversation. content_json is
    // >>> the same s02 Content array we (de)serialize in Go.
    sqlx::query(
        r#"INSERT INTO messages (message_id, session_id, role, content_json, created_timestamp, metadata_json)
           VALUES (?, ?, ?, ?, ?, ?)"#,
    )
    .bind(/* generated message id */ "")
    .bind(session_id)
    .bind(role_to_string(&message.role))
    .bind(serde_json::to_string(&message.content)?)
    .bind(message.created)
    .bind(serde_json::to_string(&message.metadata)?)
    .execute(&mut *tx)
    .await?;

    // >>> Touch updated_at so listings re-sort. Our AddMessage sets UpdatedAt too.
    sqlx::query("UPDATE sessions SET updated_at = datetime('now') WHERE id = ?")
        .bind(session_id)
        .execute(&mut *tx)
        .await?;

    tx.commit().await?; // >>> atomic: either both rows land or neither does.
    Ok(())
}

// ============================================================================
// L912-957 — the migration chain. Detect the stored version, then apply ordered
// steps up to CURRENT_SCHEMA_VERSION. Our migrate() collapses this to one step but
// keeps the shape: an absent/old version is upgraded, never rejected.
// ============================================================================

async fn run_migrations(pool: &Pool<Sqlite>) -> Result<()> {
    let mut tx = pool.begin_with("BEGIN IMMEDIATE").await?;
    let current_version = Self::get_schema_version(&mut tx).await?;

    if current_version < CURRENT_SCHEMA_VERSION {
        // >>> The ordered loop: v(current+1), v(current+2), ... up to current.
        // >>> Each step is idempotent (DDL uses IF NOT EXISTS). We model the same
        // >>> "walk from stored to current" idea with `if SchemaVersion < 2 { ... }`.
        for version in (current_version + 1)..=CURRENT_SCHEMA_VERSION {
            Self::apply_migration(&mut tx, version).await?;
            Self::update_schema_version(&mut tx, version).await?;
        }
    }
    tx.commit().await?;
    Ok(())
}

async fn get_schema_version(tx: &mut sqlx::Transaction<'_, Sqlite>) -> Result<i32> {
    // >>> No schema_version table yet == a brand-new (or pre-versioning) store.
    // >>> Returning 0 makes the loop above run every migration from scratch.
    // >>> Our Go equivalent: an absent JSON field decodes to 0, the zero value.
    let table_exists = sqlx::query_scalar::<_, bool>(
        r#"SELECT EXISTS (SELECT name FROM sqlite_master WHERE type='table' AND name='schema_version')"#,
    )
    .fetch_one(&mut **tx)
    .await?;
    if !table_exists {
        return Ok(0);
    }
    let version = sqlx::query_scalar::<_, i32>("SELECT MAX(version) FROM schema_version")
        .fetch_one(&mut **tx)
        .await?;
    Ok(version)
}

// ============================================================================
// Reading map
// ============================================================================
//
// Start at the constant CURRENT_SCHEMA_VERSION (L22) and the Session struct
// (L41-89) — that is the data this whole file moves on and off disk. Then read the
// public SessionManager facade (L307-358): create_session / get_session /
// add_message / list_sessions all just delegate to the SessionStorage methods
// excerpted above. From there:
//
//   1. SessionStorage::new (L658) -> run_migrations (L912) to see how a store is
//      opened and upgraded before any read/write — the "scan + migrate on startup"
//      our NewSessionManager does.
//   2. create_session (L1198) -> get_session (L1243) for the id scheme and the
//      include_messages split that powers header-only listing.
//   3. list_sessions_matching (L1535) + list_sessions_by_types (L1621) for the SQL
//      that lists headers with a `require_messages` join — the DB version of our
//      in-memory header index.
//
// That trace is the real-source map for s08. The conversation it stores is the
// s02 Message list; s09 reads it back to compact it when the context window fills.
