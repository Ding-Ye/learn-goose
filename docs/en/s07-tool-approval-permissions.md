---
title: "s07 · Tool approval & permissions"
chapter: 07
slug: s07-tool-approval-permissions
est_read_min: 12
---

# s07 · Tool approval & permissions

> What this teaches: the **tool-approval gate** — a permission checkpoint inserted *before* a tool actually runs. Reads auto-pass, destructive tools wait for a human verdict, and verdicts can be cached. It earns its own chapter because of one non-obvious hard constraint: **while waiting for the human, the agent loop must not block** — and that single requirement forces the whole design to become an async channel.

---

## Problem

Through s06, the model emitted a tool request and the router dispatched it straight away. That chain reads cleanly, but it's dangerous in the real world: a model can request `delete`, `shell rm -rf`, or "post to Slack" — actions you can't undo once they run. A responsible agent must ask a human before running destructive tools. Yet purely read-only operations — read a file, list a directory — shouldn't pester the user every single time.

But "ask a human" hides a thorny constraint. The naive approach is a synchronous block — `decision := askUser()` — which freezes the entire agent: streaming output stops, other concurrent tools stall. goose's own anti-pattern list ranks "block synchronously on confirmation" as anti-pattern #1. This chapter is exactly those three things tangled together: **how to gate destructive tools, fast-path reads, AND cache decisions — without blocking the loop**.

## Solution

Think of approval as a three-stage pipeline, applied in order: **(1)** read-only? auto-approve. **(2)** has the user already given an *always* verdict? reuse it from cache. **(3)** otherwise, ask the human *asynchronously*. The async part is the essence: the agent doesn't stop and wait — it registers a one-shot channel, emits an "action required" message, and `Await`s that channel; some UI/CLI/test `Resolve`s it whenever the human answers.

1. **`ConfirmationRouter` is the async seam.** `Register(id)` returns a cap-1 channel; `Resolve(id, d)` delivers the verdict from any goroutine. The buffer means `Resolve` never blocks — even if the agent hasn't started `Await`ing, the verdict is parked. This is the Go port of upstream's `tool_confirmation_router.register()` returning a oneshot receiver.
2. **Four-way decision, only two are cached.** `allow_once` / `always_allow` / `deny_once` / `always_deny`. The `*_once` verdicts are scoped to this one call; only `always_*` enters the `PermissionStore`. Making "`allow_once` never leaks into the next turn" an invariant is the single most important correctness property of the cache.
3. **A refusal is data, not an exception.** A declined tool returns a `tool_result` with `IsError=true` whose content is the verbatim `DeclinedResponse` — wording that explicitly tells the model *not to retry*, so it doesn't loop forever on a blocked action.

## How It Works

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  approveAndDispatch(req)            ConfirmationRouter         │
│  ───────────────────────           ─────────────────          │
│   req: tool_use{id,name}                                       │
│      │                                                         │
│      ▼                                                         │
│  ① isReadOnly(name)? ──yes──►  AllowOnce ───┐  (no prompt)     │
│      │ no                                    │                 │
│      ▼                                       │                 │
│  ② Store.Lookup(name)? ─hit─► cached always_*┤                 │
│      │ miss                                  │                 │
│      ▼                                       │                 │
│  ③ Await(ctx,id) ◄──Resolve(id,d)── UI/CLI/test               │
│      │                                       │                 │
│      ▼ d.caches()? → Store.Remember          ▼                 │
│   d.approves()? ──yes──► dispatch(req) ──► tool_result{ok}     │
│              └──no───► declinedResult(id) ─► tool_result{err}  │
└──────────────────────────────────────────────────────────────┘
```

The gate's core, excerpted from [`agents/s07-tool-approval-permissions/approval.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s07-tool-approval-permissions/approval.go):

```go
// ConfirmationRouter decouples "the agent needs a verdict" from "the human gives
// one". Register returns a one-shot channel; Resolve delivers from any goroutine
// — the agent Awaits, WITHOUT blocking the runtime.
func (r *ConfirmationRouter) Register(id string) <-chan PermissionDecision {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.pending[id]; ok {
		return ch
	}
	ch := make(chan PermissionDecision, 1) // cap=1: Resolve never blocks
	r.pending[id] = ch
	return ch
}

func (r *ConfirmationRouter) Await(ctx context.Context, id string) (PermissionDecision, error) {
	ch := r.Register(id)
	select {
	case d := <-ch:
		return d, nil
	case <-ctx.Done(): // a closed channel == an aborted request
		return Cancel, fmt.Errorf("confirmation channel closed for request %s: %w", id, ctx.Err())
	}
}

// decide resolves the verdict in goose's order, WITHOUT running the tool:
//   ① read-only -> auto allow (no prompt, never cached)
//   ② cached    -> reuse an always_* verdict (no prompt)
//   ③ otherwise -> Await the human; cache it if always_*
func (g *ApprovalGate) decide(ctx context.Context, req Content) (PermissionDecision, error) {
	if isReadOnly(req.Name) {
		return AllowOnce, nil
	}
	if cached, ok := g.Store.Lookup(req.Name); ok {
		return cached, nil
	}
	d, err := g.Router.Await(ctx, req.ID)
	if err != nil {
		return d, err
	}
	g.Store.Remember(req.Name, d) // no-op unless always_*
	return d, nil
}

// approveAndDispatch: decide, then either run s06's dispatch or build a declined
// result. Either way the model gets back exactly one tool_result keyed by id.
func (g *ApprovalGate) approveAndDispatch(ctx context.Context, req Content) (Content, error) {
	decision, err := g.decide(ctx, req)
	if err != nil {
		return declinedResult(req.ID), err
	}
	if !decision.approves() {
		return declinedResult(req.ID), nil // IsError=true + DeclinedResponse
	}
	return g.dispatch(ctx, req)
}
```

**4 non-obvious points**:

1. **The cap-1 buffer is why `Resolve` never blocks.** The channel has one slot, so the goroutine delivering the verdict won't stall even if it runs *before* `Await` — the verdict sits parked until read. That's why the demo can `go Resolve` *then* `approveAndDispatch` without deadlocking.
2. **The cache's write is guarded by `Remember` itself.** `decide` hands *any* verdict to `Store.Remember`, which filters internally via `d.caches()` — only `always_*` actually persists. Callers therefore don't have to be careful; the "allow_once doesn't leak" invariant lives in one place.
3. **Read-only never touches the cache.** When `isReadOnly` hits, `decide` returns `AllowOnce` and *skips* `Remember`. A read is a policy pass, not a user verdict — caching it would pollute the meaning of "what did the user actually approve".
4. **An unknown tool is an error *result*, not a panic.** Even after approval, if the tool doesn't exist, `dispatch` returns a `tool_result` with `IsError=true` so the model can recover — carrying over s06's fault-tolerant stance.

## What Changed (vs. s06)

In s06 the router dispatched a request the moment it arrived; s07 inserts a gate *before* dispatch, and `dispatch` is no longer called directly:

```diff
-// s06: requests go straight to dispatch, no checkpoint.
-func (r *Router) Dispatch(ctx context.Context, req Content) (Content, error) {
-	tool, ok := r.Tools[req.Name]
-	if !ok {
-		return errorResult(req.ID, "unknown tool: "+req.Name), nil
-	}
-	out, err := tool.Call(ctx, req.Input)
-	...
-}
+// s07: dispatch is wrapped by an approval gate. Decide first, then maybe dispatch.
+func (g *ApprovalGate) approveAndDispatch(ctx context.Context, req Content) (Content, error) {
+	decision, err := g.decide(ctx, req) // ① read-only? ② cached? ③ ask async
+	if err != nil {
+		return declinedResult(req.ID), err
+	}
+	if !decision.approves() {
+		return declinedResult(req.ID), nil // refused → DeclinedResponse, IsError=true
+	}
+	return g.dispatch(ctx, req) // only after approval do we walk s06's old path
+}
```

The semantic change is bigger than the code: tool execution goes from *unconditional* to *conditional and interruptible*. That produces three knock-on effects — a new *async control point* (`ConfirmationRouter`) that feeds a human decision back into the loop without blocking it; *cross-turn state* (`PermissionStore`) so "always" verdicts survive across tool calls; and a new *result path* (the declined `tool_result`) that looks like a tool's own failure (both `IsError=true`) but means something different. s08 will persist these approved `tool_result`s along with the whole conversation.

## Try It

```bash
cd agents/s07-tool-approval-permissions

# Drive four requests through the gate with a scripted "human".
go run .

# Same, plus tool_use_id / is_error per result.
go run . -v

# Tests (hermetic; no network, no subprocess). Add -race to pin the channel.
go test ./...
go test -race ./...
```

Expected output shape (deterministic — no LLM involved, byte-exact):

```
[s07] read   (read-only) -> ok: contents of notes.txt
[s07] write  (asked) -> ok: wrote a.txt
[s07] write  (cached) -> ok: wrote b.txt
[s07] delete (asked) -> declined: The user has declined to run this tool. DO NOT attempt to call this tool again. If there are no alternative methods to proceed, clearly explain the situation and STOP.
```

Watch the `(asked)` → `(cached)` flip on the two `write`s: the first verdict was `always_allow`, so the second hits the cache and never prompts. `read` takes the read-only fast path (never asked), and `delete` is refused by `deny_once` — the tool never runs and the model gets back the verbatim `DeclinedResponse`.

## Upstream Source Reading

In goose the approval gate is `handle_approval_tool_requests` in `crates/goose/src/agents/tool_execution.rs` (L77-161). It's a `try_stream!`: for each request, `register()` gets a oneshot receiver (L99), it `yield`s an "action required" message to the UI (L101-109), then `await`s the verdict (L111-112) — that step does *not* block the runtime, because it's just one awaited future. The verdict branches on the four-way `Permission` enum (`permission_confirmation.rs` L4-12), and only `always_*` calls `update_permission_manager` to persist (L138, L152). Read-only detection lives separately in `permission_judge.rs` L122-154, where goose runs *a whole LLM call* to classify. (Full annotated version with a reading map: [`upstream-readings/s07-tool-approval-permissions.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s07-tool-approval-permissions.rs).)

```upstream:crates/goose/src/agents/tool_execution.rs#L99-L157
// register() returns a oneshot receiver keyed by request id == our Router.Register.
let confirmation_rx = self.tool_confirmation_router.register(request.id.clone()).await;

// Emit an "action required" message to the UI; .user_only() means the agent
// itself never sees it.
let action_required_msg = Message::assistant()
    .with_action_required(
        request.id.clone(),
        tool_call.name.to_string().clone(),
        tool_call.arguments.clone().unwrap_or_default(),
        security_message,
    )
    .user_only();
yield action_required_msg;

// AWAIT the human verdict — without blocking the runtime; a closed channel
// == an aborted request. == our Router.Await(ctx, id), which maps ctx-cancel
// to Cancel + error.
let confirmation = confirmation_rx.await
    .map_err(|_| anyhow::anyhow!("Confirmation channel closed for request {}", request.id))?;

// Approve branch: allow_once OR always_allow both run the tool
// (dispatch_tool_call is s06's mechanism).
if confirmation.permission == Permission::AllowOnce
    || confirmation.permission == Permission::AlwaysAllow {
    let (req_id, tool_result) = self
        .dispatch_tool_call(tool_call.clone(), request.id.clone(),
                            cancellation_token.clone(), session).await;
    tool_futures.push((req_id, /* result -> ToolStream, elided */));

    // Cache only on always_allow == PermissionStore.Remember (no-op otherwise).
    if confirmation.permission == Permission::AlwaysAllow {
        self.tool_inspection_manager
            .update_permission_manager(&tool_call.name, PermissionLevel::AlwaysAllow).await;
    }
} else {
    // Decline branch: write DECLINED_RESPONSE as an ERROR tool response,
    // correlated by id == our declinedResult(req.ID), IsError=true.
    if let Some(response) = request_to_response_map.get_mut(&request.id) {
        response.add_tool_response_with_metadata(
            request.id.clone(),
            Ok(CallToolResult::error(vec![Content::text(DECLINED_RESPONSE)])),
            request.metadata.as_ref());
    }
    if confirmation.permission == Permission::AlwaysDeny { /* cache NeverAllow likewise */ }
}
```

**Reading notes**:

- **Async, not blocking**: upstream uses `try_stream!` + `confirmation_rx.await` — approval is an awaited future, so the loop isn't frozen. We get the same effect with `select { <-ch; <-ctx.Done() }`: `Await` yields until `Resolve` delivers or ctx cancels. That's the correct answer to anti-pattern A1 ("block synchronously on confirmation").
- **Four-way vs. our four-way**: upstream's `Permission` has five variants (`AlwaysAllow/AllowOnce/Cancel/DenyOnce/AlwaysDeny`); we carry the four common ones and keep `Cancel` as a constant folded into "decline once". We mirror the `#[serde(rename_all="snake_case")]` wire values verbatim (`"allow_once"`, etc.).
- **Only always_* is cached**: upstream calls `update_permission_manager` only in the `AlwaysAllow`/`AlwaysDeny` branches; `*_once` never persists. We fold that rule into the `d.caches()` guard inside `Store.Remember` — the load-bearing invariant of cache correctness.
- **We simplify read-only detection**: upstream's `detect_read_only_tools` (permission_judge.rs L122) runs *a whole LLM call* to read arguments and judge read/write — accurate but slow and token-costly. We approximate with a static `isReadOnly` allow-list — a deliberate "correct but imperfect" choice, flagged in the docs.
- **What we omit**: upstream has `inspection_results` (prompt-injection and other security findings) that can *force* approval, plus `principal_type` (Extension vs Tool) and prompt-injection telemetry. Those belong to the `security/` module, not s07's approval spine.

**Read further**: start at the `Permission` enum (permission_confirmation.rs L4), then read the approval loop (tool_execution.rs L77) top-to-bottom — register, yield, await, branch — and finally `detect_read_only_tools` (permission_judge.rs L122) to see the LLM-judge fast path we collapsed into a static list. That trace is the real-source map for s06 (dispatch) → s07 (approval) → s08 (persistence).

---

**Next**: s08 evolves this chapter's output by giving the conversation (including these approved `tool_result`s) **session persistence** — a schema-versioned JSON store so sessions survive a restart.
