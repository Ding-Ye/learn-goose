# s08 · Session persistence / 会话持久化

> A long-lived agent must survive process restarts. This chapter builds a
> `SessionManager` that persists each conversation — plus its metadata, token
> tally, and a schema version — as a JSON file, indexes headers in memory for
> fast listing, and migrates files written by an older schema instead of
> rejecting them.
>
> 一个长期运行的 agent 必须能熬过进程重启。本章实现一个 `SessionManager`，把每段对话
> ——连同它的元数据、token 计数和模式（schema）版本——持久化为一个 JSON 文件，在内存中
> 索引文件头以便快速列举，并对旧 schema 写入的文件进行迁移而非拒绝。

This is chapter 8 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/session/session_manager.rs` (`Session`/`SessionType`
L41-89, `CURRENT_SCHEMA_VERSION` L22, CRUD L273-360 / storage L1198-1484).

本章是 **learn-goose** 的第 8 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/session/session_manager.rs`（`Session`/`SessionType` L41-89、
`CURRENT_SCHEMA_VERSION` L22、CRUD L273-360 / 存储实现 L1198-1484）。

## What it does / 做什么

- `Session` wraps the s02 `Message` list with metadata (id, name, working dir,
  type, timestamps, token tally, schema version).
- `SessionManager` stores one JSON file per session under a directory, plus an
  in-memory **header index** rebuilt from disk on startup.
- `Create` / `AddMessage` / `Get` / `List` — create makes a dated, monotonic id;
  AddMessage appends + re-persists atomically; List returns headers **without**
  reading any conversation body.
- A schema version + `migrate()` upgrades old files in place; a future-schema
  file is refused.

- `Session` 把 s02 的 `Message` 列表与元数据（id、名称、工作目录、类型、时间戳、token
  计数、schema 版本）打包在一起。
- `SessionManager` 在某个目录下为每段会话存一个 JSON 文件，外加一个启动时从磁盘重建的
  内存**文件头索引**。
- `Create` / `AddMessage` / `Get` / `List`——create 生成带日期的单调递增 id；
  AddMessage 追加并原子地重新持久化；List 返回文件头而**不**读取任何对话正文。
- schema 版本 + `migrate()` 就地升级旧文件；来自更新版本的文件会被拒绝。

## Files / 文件

| File | Role |
|------|------|
| `session.go` | `Session`, `SessionType`, `SessionHeader`, `SessionManager` + `Create`/`Get`/`AddMessage`/`List`, atomic file writes, schema `migrate()` — the chapter's core |
| `provider.go` | canonical `Role`/`Content`/`Message` (the s02 shape) the session stores; minimal constructors |
| `main.go` | `demo()` tour: create, append, list headers, reopen (simulated restart), unknown-id error |
| `session_test.go` | 9 offline tests (round-trip, append, header-only list, unknown id, migrate, future-schema reject, reopen, golden file) — all use `t.TempDir()` |
| `testdata/expected.txt` | pinned `go run .` output |

## Run it / 运行

```bash
cd agents/s08-session-persistence

# Print the guided tour: create, append, list, reopen, unknown id.
go run .

# Tests (no network, no database; each uses its own temp dir):
go test -v ./...
```

Expected output shape (full text in `testdata/expected.txt`):

期望输出形态（完整文本见 `testdata/expected.txt`）：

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
  ...
```

## The idea / 核心思想

Persistence is what makes an agent *interactive across sessions* — close the
terminal, reopen tomorrow, and the conversation is still there. Two design
choices carry the chapter. First, **header-only listing**: a "recent sessions"
screen needs names and counts, not megabytes of message history, so we keep a
small `SessionHeader` index in memory and never deserialize a body to draw the
list. Second, **a schema version**: the on-disk shape *will* change, so each file
records the version that wrote it and `migrate()` walks an old file up to the
current version — a version bump must never strand a user's history.

Upstream goose stores all of this in SQLite (`sessions.db`, a `sessions` table +
a `messages` table). We use one JSON file per session instead: it is stdlib-only,
the tests need no database, and it still teaches the load-bearing ideas. Writes
are atomic via a temp-file-then-rename, so a crash mid-write can't corrupt a
session the next startup scan would choke on.

持久化让 agent *跨会话保持可交互*——关掉终端，明天再打开，对话还在。两个设计决策撑起本章。
其一，**只读文件头的列举**：一个"最近会话"界面只需要名称和计数，而不是几兆字节的消息历史，
所以我们在内存里维护一个小小的 `SessionHeader` 索引，画列表时绝不反序列化正文。其二，
**schema 版本**：磁盘格式*终将*变化，于是每个文件都记录写入它的版本，`migrate()` 把旧
文件逐级升到当前版本——版本升级绝不能让用户的历史变成孤儿。

上游 goose 把这一切存进 SQLite（`sessions.db`，一张 `sessions` 表 + 一张 `messages`
表）。我们改用每会话一个 JSON 文件：只依赖标准库，测试无需数据库，且仍然教到了关键思想。
写入通过"先写临时文件再 rename"保证原子性，因此写到一半崩溃也不会留下一个让下次启动扫描
卡住的损坏会话。

## What changed vs s02 / 相对 s02 的变化

s02 produced a `Message` list that lived only in memory. s08 adds the layer that
makes that list *durable*: a `Session` struct wrapping the conversation with
metadata and a schema version, and a `SessionManager` that writes it to disk,
indexes headers, and migrates old files. The `Message`/`Content` types are
unchanged — s08 only needs to carry them through (de)serialization, so it
re-declares the s02 shape with plain struct tags rather than the custom codec.

s02 产出的 `Message` 列表只活在内存里。s08 加上让这个列表*持久*的那一层：一个把对话连同
元数据和 schema 版本打包的 `Session` 结构体，以及一个把它写盘、索引文件头、迁移旧文件的
`SessionManager`。`Message`/`Content` 类型没变——s08 只需让它们穿过(反)序列化，所以
直接用普通结构体标签重新声明 s02 的形状，而非那套自定义编解码。

## Next / 下一章

`s09` reads the persisted conversation back to **compact** it: when the context
window fills past ~80%, it asks the provider to summarize old messages so the
loop can keep going.

`s09` 把持久化的对话读回来做**压缩**：当上下文窗口被填到约 80% 以上时，它请求 provider
总结旧消息，好让循环继续跑下去。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s08-session-persistence.rs` is used
under that license.
