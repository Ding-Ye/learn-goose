---
title: "s06 · Tool dispatch router"
chapter: 06
slug: s06-tool-dispatch-router
est_read_min: 12
---

# s06 · Tool dispatch router

> What this teaches: this chapter advances the **tool-dispatch router** — the
> model emits a batch of tool requests, and the agent must categorize each one,
> route it to the right handler, and feed results back correlated by id. It gets
> its own chapter because the request→result id correlation is the lifeline that
> lets an agent turn continue.

---

## Problem

s05 let us handshake, list, and call tools against a **single** MCP extension.
But a real turn isn't one tool — inside one assistant message the model can emit
**several** `tool_use` requests at once, and they mix local tools (Go functions)
with tools from different extensions (`developer__shell`, `calc__add`, …).

Who decides which name goes to which backend? Where does categorization live
(is this a read or a write? s07's permission layer needs to know)? And most
critically: the model matches every `tool_result` back to its `tool_use` via
`tool_use_id` — **drop one, or mismatch one id, and the conversation breaks**.
If a tool name doesn't exist at all, do we crash, silently drop it, or return an
error result? This chapter answers "a batch of requests in, id-correlated
results out".

## Solution

The mental model: **one name→handler table plus a dispatch loop that guarantees
1:1 correlation**.

1. **Categorize on the local name only.** `categorizeTool` ports upstream
   directly: take the part after the final `__` (`developer__shell` → `shell`)
   and map to `shell`/`read`/`write`/`other`. The router doesn't branch on the
   category — it just records it — but that's the exact seam s07 plugs into.
2. **Local tools and MCP extensions become the same kind of handler.** At build
   time, local tools register under their bare name; each extension is
   `ListTools`'d and its tools register as `<ext>__<tool>` — the dispatch loop
   never cares whether a Go function or a subprocess backs a name.
3. **Never drop a request.** `Dispatch` produces one `tool_result` per request:
   a result on success, an `IsError=true` result on failure or unknown tool.
   Errors become results rather than propagating, because the turn must always
   have something to hand back to the model.

## How It Works

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────┐
│  assistant message                                         │
│   ├─ tool_use  id=t1  name=echo          ─┐                │
│   ├─ tool_use  id=t2  name=calc__add      │                │
│   └─ tool_use  id=t3  name=ghost__vanish  │                │
│                                           ▼                │
│                                  ┌─────────────────┐       │
│                                  │     Router      │       │
│                                  │  name→handler   │       │
│                                  └───┬────┬────┬───┘       │
│            local echo  ◀────────────┘    │    └────▶ ???   │
│            calc.CallTool("add") ◀────────┘     (unknown)   │
│                                           ▼                │
│   tool_result id=t1  "hi"                                  │
│   tool_result id=t2  "5"                                   │
│   tool_result id=t3  isError  "unknown tool…"              │
└──────────────────────────────────────────────────────────┘
```

The core ~40 lines (excerpt from
[`agents/s06-tool-dispatch-router/router.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s06-tool-dispatch-router/router.go)):

```go
// categorizeTool is a direct port of agent.rs L80-88: look only at the local
// name after the final "__".
func categorizeTool(toolName string) ToolCategory {
	local := toolName
	if i := strings.LastIndex(toolName, "__"); i >= 0 {
		local = toolName[i+len("__"):]
	}
	switch local {
	case "shell", "bash", "exec", "run":
		return CategoryShell
	case "read", "view", "cat", "read_file":
		return CategoryRead
	case "write", "edit", "patch", "write_file", "edit_file":
		return CategoryWrite
	default:
		return CategoryOther
	}
}

// Dispatch returns one id-correlated tool_result per request, in order, never
// dropping a request.
func (r *Router) Dispatch(ctx context.Context, reqs []Content) []Content {
	results := make([]Content, 0, len(reqs))
	for _, req := range reqs {
		results = append(results, r.dispatchOne(ctx, req))
	}
	return results
}

func (r *Router) dispatchOne(ctx context.Context, req Content) Content {
	h, ok := r.handlers[req.Name]
	if !ok {
		return errorResult(req.ID, fmt.Sprintf("unknown tool: %q", req.Name))
	}
	out, err := h.call(ctx, req.Input)
	if err != nil {
		return errorResult(req.ID, err.Error())
	}
	return Content{
		Type:      "tool_result",
		ToolUseID: req.ID, // ← the lifeline: result matches request by this id
		Result:    resultPayload(out),
		IsError:   out.IsError,
	}
}
```

**4 non-obvious points**:

1. **`rsplit` vs `LastIndex`** — Rust has `tool_name.rsplit("__").next()`; Go
   has no `rsplit`, so we use `strings.LastIndex("__")` then slice. Same result.
2. **Category is computed but not branched on** — the router only records the
   category. It's the seam for s07 (reads auto-approve, writes need approval);
   this chapter just leaves the seam in place.
3. **The handler abstracts local vs. extension** — an extension tool is wrapped
   in a closure that calls `client.CallTool(ctx, bareName, args)`; the dispatch
   loop treats both uniformly. The closure must capture `client` and the bare
   name **per iteration**, or it hits Go's loop-variable trap.
4. **Errors become results, not aborts** — unknown tools and handler errors are
   wrapped into `IsError=true` results. Upstream likewise uses
   `CallToolResult::error` rather than failing the turn (agent.rs L752,
   L1039-1049).

## What Changed (vs. s05)

```diff
 // s05: one client, one extension.
-client := NewClient(transport)
-tools, _ := client.ListTools(ctx)
-res, _ := client.CallTool(ctx, "echo", args)

 // s06: one router over local tools + many extensions, batch-dispatched by id.
+router, _ := NewRouter(ctx,
+	[]Tool{echoTool{}},                              // local tool (bare name)
+	[]Extension{{Name: "calc", Client: mcpClient}},  // extension -> calc__add
+)
+results := router.Dispatch(ctx, reqs)  // []tool_use -> []tool_result (by id)
```

The semantic difference: s05 was "the host's one-shot Q&A with a single
extension". s06 promotes that to "the model emits a batch, the router fans out
to local or per-extension handlers, then gathers results back by id". The key
invariant is now established — **every request id maps to exactly one result** —
and that's precisely what s07's approval gate must preserve.

## Try It

```bash
cd agents/s06-tool-dispatch-router

# Dispatch a 3-request batch (echo + calc__add + a bogus tool).
go run .

# Also print each request's category.
go run . -v

# Tests (deterministic, in-process; no network, no subprocess).
go test -v ./...
```

Expected output shape (fully deterministic, no LLM):

```
[s06] dispatched 3 requests -> 3 results
       id=t1 isError=false result=hi
       id=t2 isError=false result=5
       id=t3 isError=true  result=unknown tool: "ghost__vanish"
```

How to tell it worked: 3 requests in must yield 3 results out; the t1/t2/t3 ids
match their requests; the third (a nonexistent tool) is `isError=true` rather
than a crash or a silent omission.

## Upstream Source Reading

The equivalent mechanism lives entirely in `crates/goose/src/agents/agent.rs`:
`categorize_tool` (L80-88) classifies, `dispatch_tool_call` (L916-1058) does a
single dispatch and returns `(request_id, result)` for correlation, and
`handle_denied_tools` (L744-758) shows the "denied == write an error result,
never drop the id" invariant.

```upstream:crates/goose/src/agents/agent.rs#L80-L88
fn categorize_tool(tool_name: &str) -> ToolCategory {
    // Take the local name after the final "__"; the model sees
    // "developer__shell" but the policy only cares about "shell".
    let local = tool_name.rsplit("__").next().unwrap_or(tool_name);
    match local {
        "shell" | "bash" | "exec" | "run" => ToolCategory::Shell,
        "read" | "view" | "cat" | "read_file" => ToolCategory::Read,
        "write" | "edit" | "patch" | "write_file" | "edit_file" => ToolCategory::Write,
        _ => ToolCategory::Other, // the default for every MCP-provided tool
    }
}
```

**Reading notes**:

- **The "local name" semantics**: upstream's `rsplit("__").next()` and our
  `LastIndex` agree on multi-segment names like `ext__sub__run` — both take only
  the final `run`.
- **Frontend tools we skip**: `dispatch_tool_call` L1024 checks
  `is_frontend_tool` and returns "the frontend must run this". We only have
  local + extension tools, so we drop the UI-execution branch.
- **Async vs. sync**: upstream returns a future/stream per dispatch for
  concurrency; we use a sync loop, `dispatchOne` at a time, which is clearer for
  teaching (concurrency is an orthogonal optimization).
- **The error edge case**: when an extension errors, upstream `unwrap_or_else`
  demotes it to an error result (L1039-1049) so the whole turn doesn't fail —
  exactly the origin of our `errorResult`.
- **Deliberately "correct but imperfect"**: we strip the schedule /
  final_output platform special cases (L978-1015) and keep only the trunk that
  best shows routing + correlation.

**Read further**: start at `agent.rs` → `categorize_tool`, follow
`categorize_tools` (L684) into `categorize_tool_requests` to see the
frontend/remaining split, then follow `extension_manager.dispatch_tool_call`
inside `dispatch_tool_call` across into `extension_manager.rs` — that hop is the
return to s05's MCP boundary. That trace is the real-source map for
s05 → s06 → s07.

---

**Next**: s07 wraps this chapter's `Dispatch` with an **approval gate** — reads
auto-approve, writes need human confirmation, decisions cache, and the loop must
not block. The category seam we left here is exactly where that gate attaches.
