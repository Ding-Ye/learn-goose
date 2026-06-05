---
title: "s08 · 会话持久化"
chapter: 08
slug: s08-session-persistence
est_read_min: 11
---

# s08 · 会话持久化

> 教什么：**会话持久化**——让一段对话能熬过进程重启的那一层。它单独成章，是因为"持久"本身是一个独立的设计问题：你需要一个 schema 版本，好让旧文件不会把用户的历史变成孤儿；还需要只读文件头的列举，好让"最近会话"界面永远不必加载几兆字节的消息正文。

---

## Problem / 问题

到目前为止一切都活在内存里。s02 给了我们一个 `Message` 列表，s03–s07 长出了一个不断填充它的循环，但进程一退出，对话就没了。一个真正的 agent 是*跨会话可交互*的：你关掉终端，明天再打开，期望那段聊天还在——连同它的 token 计数、工作目录，一样不少。

持久化听起来像是"把 JSON 写进文件就行"，顺风顺水的路径确实如此。不显然的是两个会在生产里咬人的地方。其一，**列举**：一个会话选择器需要几十个会话的名称和消息数，但如果你为了画那张列表去反序列化每一段对话，历史越长屏幕就越慢。其二，**随时间演变**：磁盘格式*终将*变化，而升级了二进制的用户绝不能丢失旧版本写下的会话。本章在 s02 的消息类型之上实现一个同时处理这两件事的 `SessionManager`——廉价的文件头列举，以及带 schema 版本的迁移。

## Solution / 解决方案

一个 `SessionManager` 拥有一个会话文件的目录（每会话一个 JSON 文件）和一个**内存中的文件头索引**——除对话正文外的一切。对话是惰性加载的，只有当你用 id `Get` 某个具体会话时才读。正是这一个拆分，让 `List` 的开销是 O(会话数) 而非 O(磁盘总字节)。

三个设计决策撑起本章：

1. **文件头索引，而非全量加载。** `List` 直接从内存 map 返回 `SessionHeader`（名称、计数、token、时间戳），绝不打开对话文件。上游用 SQL 得到同样的性质：一个文件头 `SELECT` 加一个 `COUNT(*)`，从不碰 messages 表。
2. **每个文件带一个 schema 版本。** 每个 `Session` 都记录写入它的 `CurrentSchemaVersion`。读取时 `migrate()` 把旧文件逐级升到当前版本（并重新持久化）；而*更新*版本的文件会被拒绝而非误处理。版本升级绝不让历史变成孤儿。
3. **原子写。** 每次保存都先写到同目录下的临时文件，再 `rename` 覆盖目标。rename 是原子的，所以写到一半崩溃也不会留下一个让下次启动扫描卡住的半成品会话。

## How It Works / 工作原理

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────┐
│  Create ─▶ session.json  ─┐                               │
│  AddMessage ─▶ (重写)     ├─▶  磁盘上的 sessions/ 目录    │
│                           │                               │
│  启动扫描 ◀───────────────┘                               │
│      │  解码文件头（旧则 migrate）                         │
│      ▼                                                     │
│  index: map[id]SessionHeader  ──▶  List() 最新优先        │
│      │                                                     │
│      └─ Get(id) ──▶ 读文件 ──▶ 完整 Session + 消息        │
└──────────────────────────────────────────────────────────┘
```

核心约 50 行（节选自 [`agents/s08-session-persistence/session.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s08-session-persistence/session.go)）：

```go
func (sm *SessionManager) AddMessage(id string, m Message, tokens int) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if _, ok := sm.index[id]; !ok {
		return fmt.Errorf("%w: %q", ErrSessionNotFound, id)
	}
	s, err := sm.readFile(id) // 解码，若早于 CurrentSchemaVersion 则迁移
	if err != nil {
		return err
	}
	s.Conversation = append(s.Conversation, m)
	s.MessageCount = len(s.Conversation)
	s.TotalTokens += tokens
	s.UpdatedAt = sm.clock()
	if err := sm.writeFileLocked(s); err != nil { // 临时文件 -> 原子 rename
		return err
	}
	sm.index[id] = s.header() // 同步文件头索引
	return nil
}

func (sm *SessionManager) List() []SessionHeader {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	out := make([]SessionHeader, 0, len(sm.index))
	for _, h := range sm.index { // 只读文件头——绝不读对话
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt) // 最新优先
	})
	return out
}

func migrate(s *Session) (bool, error) {
	if s.SchemaVersion > CurrentSchemaVersion { // 更新的二进制写的
		return false, fmt.Errorf("session %s has schema v%d, newer than supported v%d",
			s.ID, s.SchemaVersion, CurrentSchemaVersion)
	}
	changed := false
	if s.SchemaVersion < 2 { // v0/v1 -> v2：推导出新的 message_count 字段
		s.MessageCount = len(s.Conversation)
		s.SchemaVersion = 2
		changed = true
	}
	return changed, nil
}
```

**4 个非显然之处**：

1. **文件头索引就是全部的性能故事。** `List` 读的是 `map[id]SessionHeader` 而非文件——所以无论聊天多长，每个会话正文的开销都是零。索引在启动时由扫描目录（`rebuildIndex`）重建一次，那是我们唯一一次碰每个文件。
2. **AddMessage 重写整个文件。** 上游往 `messages` 表 `INSERT` 一行；我们重新序列化整个会话。更简单，靠 rename 保证原子，对教学规模的对话没问题——但在 goose 的体量下你会想要那种按行追加（见对照阅读）。
3. **迁移只向上升级，绝不（向下）拒绝。** 旧文件由它的 `SchemaVersion` 检出并逐级升级；升级随后被*持久化*，因此不会重复迁移。只有*更新*的版本（某个更新的二进制写的）才报错——我们无法知道它的形状。
4. **时钟是可注入的。** `sm.clock` 默认是 `time.Now`，但测试和 `demo()` 换入一个固定的、每次调用走一秒的时钟，正是它让生成的 id（`20260605_1`）和黄金文件可复现。

## What Changed / 与 s02 的变化

```diff
-// s02：一个只活在内存里的 Message 列表。
-conversation := []Message{ UserMessage().WithText("..."), /* ... */ }
+// s08：列表被包进一个持久、带版本的 Session 记录……
+type Session struct {
+	SchemaVersion int         `json:"schema_version"` // 用于迁移
+	ID            string      `json:"id"`
+	Name          string      `json:"name"`
+	WorkingDir    string      `json:"working_dir"`
+	Type          SessionType `json:"session_type"`
+	CreatedAt     time.Time   `json:"created_at"`
+	UpdatedAt     time.Time   `json:"updated_at"`
+	TotalTokens   int         `json:"total_tokens"`
+	MessageCount  int         `json:"message_count"`
+	Conversation  []Message   `json:"conversation"` // 未改动的 s02 类型
+}
+// ……再由一个 manager 持久化 / 索引 / 迁移它。
+sm, _ := NewSessionManager(dir)
+s, _ := sm.Create("Refactor the parser", "/work", SessionUser)
+sm.AddMessage(s.ID, UserText("where is the tokenizer?"), 12)
```

语义上的转变：s02 拥有一个值，s08 拥有一个*存储*。一段对话不再只是你手里的数据——它有了身份（`id`）、生命周期（创建 → 追加 → 重开），以及一个让它的磁盘格式得以演变而不破坏旧文件的版本。`Message`/`Content` 类型与 s02 逐字节相同；s08 只需让它们穿过(反)序列化，所以用普通结构体标签重新声明同样的形状，而非 s02 那套自定义编解码。

## Try It / 动手试一试

```bash
cd agents/s08-session-persistence

# 创建两个会话，追加一段聊天，列举文件头，然后从磁盘重开。
go run .

# 测试（无网络、无数据库；每个测试用各自的 t.TempDir()）：
go test -v ./...
```

期望输出形态（确定性——固定时钟 + 临时目录，逐字节可复现）：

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

关键事实：id 带日期且单调递增（`20260605_1`、`_2`）；`List` 显示计数/token 却不加载正文；以及一个对着同一目录全新建立的 manager 能恢复完整对话——那正是持久化熬过重启。

## Upstream Source Reading / 上游源码阅读

在 goose 里，等价实现位于 `crates/goose/src/session/session_manager.rs`。上游持久化到单个 SQLite 数据库（`sessions.db`），有一张 `sessions` 表和一张独立的 `messages` 表，前面架着一个连接池；我们用每会话一个 JSON 文件加一个内存文件头索引。形状一一对应——同样的 `Session` 结构体、同样的 id 方案、同样那个驱动只读文件头列举的 `include_messages` 分叉——只是存储后端不同。（带阅读地图的完整注解版：[`upstream-readings/s08-session-persistence.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s08-session-persistence.rs)。）

```upstream:crates/goose/src/session/session_manager.rs#L55-L89
pub struct Session {
    pub id: String,
    pub working_dir: PathBuf,
    #[serde(alias = "description")] // 旧文件用的是 "description"——serde 里的一次迁移
    pub name: String,
    pub user_set_name: bool,
    pub session_type: SessionType,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    pub extension_data: ExtensionData,
    pub total_tokens: Option<i32>,          // 我们以普通 int 镜像的运行计数
    // ... 还有约 15 个累计 token / 成本 / recipe / 模型 / provider 字段，
    //     都属于后续章节；我们只保留承重的核心。
    pub conversation: Option<Conversation>, // Option：只读文件头的加载会让它留空 None
    pub message_count: usize,               // 即便 conversation 为 None 也会填上
    #[serde(default)]
    pub goose_mode: GooseMode,
    #[serde(default)]
    pub archived_at: Option<DateTime<Utc>>,
}
```

**对照阅读要点**：

- **SQLite vs. JSON 文件**：上游的存储是 `sessions.db` 之上的 `Pool<Sqlite>`（两张表），白送了带索引的查询、部分加载和并发写。我们选每文件一个 JSON，是为了让本章只依赖标准库、测试无需数据库——代价是每次 `AddMessage` 都重写整个文件（见下一条）。
- **追加 vs. 重写**：上游 `add_message`（L1451-1484）在一个事务里做一次往 `messages` 表的 `INSERT` 加一次 `updated_at` 的 `UPDATE`——无论对话多长都是 O(1)。我们的 `AddMessage` 重新序列化整个会话；正确且原子（临时文件 → rename），但 O(对话大小)。对教学是对的取舍，在 goose 的体量下是错的。
- **`conversation: Option<Conversation>`**：这是只读文件头列举在类型层面的编码。文件头加载让它为 `None` 并用 `COUNT(*)` 填 `message_count`；完整的 `get_session(id, true)` 从 messages 表填它（L1263-1274）。我们 Go 的拆分是同一思想，表达为 `SessionHeader`（无正文）vs. `Session`（有正文）。
- **`#[serde(alias = "description")]`**：上游重命名了一个字段但仍读旧键——一次完全在序列化器里做的迁移。我们用 `migrate()` 里 `MessageCount` 从对话推导，建模同样的"缺失字段解码为合理默认值"。
- **一个我们故意保留的"正确但不完美"的设计**：我们的 `migrate()` 只有一步（v1 → v2）。上游跑的是一条从存储版本到 13 的*有序链*（`run_migrations`，L912-927），每步都是幂等 DDL。一步足以教清这个模式——检出存储版本、向前推进、持久化——而不必让本章淹没在迁移史里。

**想读更多**：从 `SessionManager`（L307）入手 → `create_session`（L1198）看 id 方案，跟着 `get_session`（L1243）看 `include_messages` 分叉，再读 `run_migrations`（L912）→ `get_schema_version`（L937）看存储如何在打开时升级。这条线就是 s08 → s09 的真实代码地图。

---

**下一节预告**：s09 在这份持久化的对话之上实现**上下文压缩**——当 token 数越过窗口的约 80% 时，它请求 provider 总结旧消息，好让循环继续跑而不溢出。
