# s07 · Tool approval & permissions / 工具审批与权限

> Destructive tools need a human to say yes; reads auto-pass; decisions can be
> cached so the user isn't asked twice — and the agent loop must **not block**
> while it waits. This chapter wraps s06's dispatch with an approval gate built
> on a one-shot confirmation channel.
>
> 破坏性工具需要人点头；读操作自动放行；决定可以被缓存，不必问第二遍——而且
> agent 主循环在等待时**不能阻塞**。本章在 s06 的分发之上包一层审批门，核心是
> 一个一次性的确认 channel。

This is chapter 7 of **learn-goose**, a Go re-implementation of
[block/goose](https://github.com/block/goose) one mechanism at a time. Teaching
target: `crates/goose/src/agents/tool_execution.rs` (`handle_approval_tool_requests`),
`permission/permission_confirmation.rs` (the `Permission` enum) and
`permission/permission_judge.rs` (read-only detection).

本章是 **learn-goose** 的第 7 章，逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/agents/tool_execution.rs` 的 `handle_approval_tool_requests`、
`permission/permission_confirmation.rs` 的 `Permission` 枚举，以及
`permission/permission_judge.rs` 的只读检测。

## What it does / 做什么

- `ConfirmationRouter`: `Register(id)` hands the agent a one-shot channel;
  `Resolve(id, decision)` delivers the human's verdict from anywhere. The agent
  `Await`s — without blocking the runtime.
- `PermissionStore`: an in-memory cache of `always_*` verdicts so a blessed (or
  banned) tool never prompts again. `allow_once` / `deny_once` are **never** cached.
- `isReadOnly`: a name-based fast path that auto-approves reads (goose runs a
  whole LLM judge for this; we approximate).
- `approveAndDispatch`: decide → run s06's dispatch, or build a declined
  `tool_result` carrying the verbatim `DeclinedResponse`.

- `ConfirmationRouter`：`Register(id)` 给 agent 一个一次性 channel；
  `Resolve(id, decision)` 可从任意位置投递人的裁决。agent 用 `Await` 等待——
  但不阻塞运行时。
- `PermissionStore`：`always_*` 裁决的进程内缓存，让被批准（或被禁止）的工具
  不再追问。`allow_once` / `deny_once` **绝不**缓存。
- `isReadOnly`：基于名字的快速通道，自动放行读操作（goose 为此跑了一整次 LLM
  判定；我们用近似）。
- `approveAndDispatch`：先决策 → 要么走 s06 的分发，要么构造一个带逐字
  `DeclinedResponse` 的拒绝 `tool_result`。

## Files / 文件

| File | Role |
|------|------|
| `provider.go` | Canonical shared types (Content / Message / Tool) + the `PermissionDecision` enum |
| `approval.go` | `isReadOnly`, `PermissionStore`, `ConfirmationRouter`, `ApprovalGate` (`approveAndDispatch`) — the chapter's core |
| `main.go` | Deterministic demo: read (auto) / write (asked→cached) / delete (declined) |
| `approval_test.go` | 8 tests incl. read-only auto-approve, allow_once-not-cached, always_allow-cached, deny_once-declined, concurrent resolve |
| `testdata/expected.txt` | Byte-exact expected demo output |

## Run it / 运行

```bash
cd agents/s07-tool-approval-permissions

# Drive four requests through the gate with a scripted "human".
go run .

# Same, plus tool_use_id / is_error per result.
go run . -v

# Tests (hermetic; no network, no subprocess). Add -race to check the channel.
go test ./...
go test -race ./...
```

Expected output (deterministic — no LLM involved):

```
[s07] read   (read-only) -> ok: contents of notes.txt
[s07] write  (asked) -> ok: wrote a.txt
[s07] write  (cached) -> ok: wrote b.txt
[s07] delete (asked) -> declined: The user has declined to run this tool. DO NOT attempt to call this tool again. If there are no alternative methods to proceed, clearly explain the situation and STOP.
```

The `(asked)` → `(cached)` flip on the two `write`s is the whole chapter: the
second call reuses the first's `always_allow` and never prompts.

`(asked)` → `(cached)` 在两次 `write` 上的翻转就是整章的精华：第二次复用了第一次
的 `always_allow`，根本没追问。

## The idea / 核心思想

The dangerous part of an agent isn't the model — it's the tools the model can
trigger. goose gates each tool request through three stages, in order: **(1)** is
it read-only? auto-approve. **(2)** has the user already given an *always*
verdict? reuse it. **(3)** otherwise, ask — but asynchronously. The async part is
the subtle bit: a synchronous "wait for the user" call would freeze the entire
loop. Instead the agent registers a one-shot channel, emits an "action required"
message, and `Await`s; a UI/CLI/test resolves that channel whenever the human
answers. Decisions split four ways — `allow_once`, `always_allow`, `deny_once`,
`always_deny` — and only the two *always* verdicts are remembered.

agent 危险的不是模型，而是模型能触发的工具。goose 让每个工具请求依次过三道关：
**(1)** 是只读吗？自动放行。**(2)** 用户给过 *always* 裁决吗？复用。
**(3)** 否则就问——但异步地问。异步是精妙之处：同步"等用户"会冻住整个循环。
agent 改为注册一个一次性 channel、发出一条"需要操作"的消息、然后 `Await`；
UI/CLI/测试在人回答时 resolve 那个 channel。决定分四种——`allow_once`、
`always_allow`、`deny_once`、`always_deny`——只有两种 *always* 会被记住。

## Next / 下一章

`s08` adds session persistence: the conversation (including these approved
tool_results) survives restarts via a schema-versioned JSON store.

`s08` 加入会话持久化：对话（含这些已批准的 tool_result）通过带 schema 版本的
JSON 存储在重启后存活。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s07-tool-approval-permissions.rs` is
used under that license.
