package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordTool is a Tool that records whether it was actually called, so a test
// can assert "the declined tool never ran" vs. "the approved tool ran".
type recordTool struct {
	name   string
	mu     sync.Mutex
	called int
}

func (t *recordTool) Schema() ToolSchema { return ToolSchema{Name: t.name} }
func (t *recordTool) Call(_ context.Context, args map[string]interface{}) (Content, error) {
	t.mu.Lock()
	t.called++
	t.mu.Unlock()
	return Content{Type: "tool_result", Result: "ran:" + t.name}, nil
}
func (t *recordTool) calls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.called
}

func newGate(tools ...*recordTool) *ApprovalGate {
	m := map[string]Tool{}
	for _, t := range tools {
		m[t.name] = t
	}
	return NewApprovalGate(m)
}

func req(id, name string) Content {
	return Content{Type: "tool_use", ID: id, Name: name, Input: map[string]interface{}{}}
}

// answer parks a verdict for id so a prompting request unblocks immediately.
func answer(g *ApprovalGate, id string, d PermissionDecision) {
	go g.Router.Resolve(id, d)
}

// 1. A read-only tool is auto-approved: it runs without ever touching the
// confirmation router, so no Resolve is needed and no decision is cached.
func TestReadOnlyAutoApprove(t *testing.T) {
	read := &recordTool{name: "read"}
	g := newGate(read)
	ctx := context.Background()

	// No answer() call: if the gate prompted, Await would block and the 1s ctx
	// below would fire. We use a short deadline to make a wrongful prompt a
	// failure rather than a hang.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	res, err := g.approveAndDispatch(ctx, req("r1", "read"))
	if err != nil {
		t.Fatalf("read should auto-approve, got err: %v", err)
	}
	if res.IsError {
		t.Errorf("read result should not be an error: %+v", res)
	}
	if read.calls() != 1 {
		t.Errorf("read tool calls = %d, want 1", read.calls())
	}
	if res.ToolUseID != "r1" {
		t.Errorf("tool_use_id = %q, want r1", res.ToolUseID)
	}
	// Read-only must NOT populate the cache.
	if _, ok := g.Store.Lookup("read"); ok {
		t.Error("read-only auto-approve must not cache a decision")
	}
}

// 2. allow_once runs the tool but is NOT cached: a second identical request must
// prompt again (and we prove it by withholding the second answer and expecting a
// timeout-driven decline path is reached only via Await).
func TestAllowOnceNotCached(t *testing.T) {
	write := &recordTool{name: "write"}
	g := newGate(write)

	// First call: approve once.
	answer(g, "w1", AllowOnce)
	res, err := g.approveAndDispatch(context.Background(), req("w1", "write"))
	if err != nil {
		t.Fatalf("first write: %v", err)
	}
	if res.IsError || write.calls() != 1 {
		t.Fatalf("first write should run: isErr=%v calls=%d", res.IsError, write.calls())
	}
	// allow_once must not have populated the cache.
	if _, ok := g.Store.Lookup("write"); ok {
		t.Fatal("allow_once must not be cached")
	}

	// Second call must prompt again. Withhold the answer and use a short ctx: the
	// gate must reach Await (not the cache), so it cancels and declines.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	res2, err2 := g.approveAndDispatch(ctx, req("w2", "write"))
	if err2 == nil {
		t.Error("second write should have awaited a fresh decision (no cache)")
	}
	if !res2.IsError {
		t.Error("a cancelled await should yield a declined result")
	}
	if write.calls() != 1 {
		t.Errorf("write should still have run only once, got %d", write.calls())
	}
}

// 3. always_allow runs the tool AND caches: the second request runs with no
// prompt at all (we deliberately never Resolve the second id).
func TestAlwaysAllowCached(t *testing.T) {
	write := &recordTool{name: "write"}
	g := newGate(write)

	answer(g, "w1", AlwaysAllow)
	if _, err := g.approveAndDispatch(context.Background(), req("w1", "write")); err != nil {
		t.Fatalf("first write: %v", err)
	}
	cached, ok := g.Store.Lookup("write")
	if !ok || cached != AlwaysAllow {
		t.Fatalf("always_allow should be cached, got (%v,%v)", cached, ok)
	}

	// Second call: no answer parked. If the cache works, it never prompts.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res2, err2 := g.approveAndDispatch(ctx, req("w2", "write"))
	if err2 != nil {
		t.Fatalf("cached always_allow should not prompt, got err: %v", err2)
	}
	if res2.IsError {
		t.Error("cached approval should yield a successful result")
	}
	if write.calls() != 2 {
		t.Errorf("write calls = %d, want 2 (both ran)", write.calls())
	}
}

// 4. deny_once produces the declined tool_result and the tool never runs. The
// declined result must carry the verbatim DeclinedResponse with IsError=true.
func TestDenyOnceDeclined(t *testing.T) {
	del := &recordTool{name: "delete"}
	g := newGate(del)

	answer(g, "d1", DenyOnce)
	res, err := g.approveAndDispatch(context.Background(), req("d1", "delete"))
	if err != nil {
		t.Fatalf("deny_once should not be a Go error: %v", err)
	}
	if !res.IsError {
		t.Error("declined result must have IsError=true")
	}
	if res.ToolUseID != "d1" {
		t.Errorf("declined tool_use_id = %q, want d1", res.ToolUseID)
	}
	if got, _ := res.Result.(string); got != DeclinedResponse {
		t.Errorf("declined text = %q, want DeclinedResponse", got)
	}
	if del.calls() != 0 {
		t.Errorf("declined tool must NOT run, calls = %d", del.calls())
	}
	// deny_once is a one-off; it must NOT be cached.
	if _, ok := g.Store.Lookup("delete"); ok {
		t.Error("deny_once must not be cached")
	}
}

// 5. always_deny caches the refusal: a second request is declined with no
// prompt (no Resolve), and the tool still never runs.
func TestAlwaysDenyCached(t *testing.T) {
	del := &recordTool{name: "delete"}
	g := newGate(del)

	answer(g, "d1", AlwaysDeny)
	if _, err := g.approveAndDispatch(context.Background(), req("d1", "delete")); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	if cached, ok := g.Store.Lookup("delete"); !ok || cached != AlwaysDeny {
		t.Fatalf("always_deny should be cached, got (%v,%v)", cached, ok)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res2, err2 := g.approveAndDispatch(ctx, req("d2", "delete"))
	if err2 != nil {
		t.Fatalf("cached always_deny should not prompt: %v", err2)
	}
	if !res2.IsError {
		t.Error("cached denial should still decline")
	}
	if del.calls() != 0 {
		t.Errorf("delete must never run, calls = %d", del.calls())
	}
}

// 6. Concurrent resolve: many requests are gated in parallel and each is
// resolved from its own goroutine. The router must pair every verdict to the
// right id with no races, deadlocks, or cross-talk. Run with -race to be sure.
func TestConcurrentResolve(t *testing.T) {
	const n = 50
	write := &recordTool{name: "write"}
	g := newGate(write)
	ctx := context.Background()

	results := make([]Content, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("c%d", i)
		// Alternate allow/deny so we exercise both branches concurrently.
		decision := AllowOnce
		if i%2 == 1 {
			decision = DenyOnce
		}
		go func(i int, id string, d PermissionDecision) {
			defer wg.Done()
			// Resolver goroutine races with the gate's Await — the buffered
			// channel + lock must make this safe in either order.
			go g.Router.Resolve(id, d)
			res, err := g.approveAndDispatch(ctx, req(id, "write"))
			if err != nil {
				t.Errorf("req %s: unexpected err %v", id, err)
			}
			results[i] = res
		}(i, id, decision)
	}
	wg.Wait()

	approved, declined := 0, 0
	for i, res := range results {
		if res.IsError {
			declined++
		} else {
			approved++
		}
		// allow_once is never cached even under load.
		_ = i
	}
	if approved != n/2 || declined != n/2 {
		t.Errorf("approved=%d declined=%d, want %d each", approved, declined, n/2)
	}
	if write.calls() != n/2 {
		t.Errorf("write ran %d times, want %d (only approved)", write.calls(), n/2)
	}
	if _, ok := g.Store.Lookup("write"); ok {
		t.Error("allow_once/deny_once under load must not populate the cache")
	}
}

// 7. isReadOnly matches on the local name, including MCP-namespaced tools.
func TestIsReadOnlyNamespacing(t *testing.T) {
	cases := map[string]bool{
		"read":              true,
		"developer__view":   true,
		"fs__list":          true,
		"write":             false,
		"developer__shell":  false,
		"delete":            false,
		"server__sub__grep": true, // last "__" wins
	}
	for name, want := range cases {
		if got := isReadOnly(name); got != want {
			t.Errorf("isReadOnly(%q) = %v, want %v", name, got, want)
		}
	}
}

// 8. An unknown tool that is approved comes back as an error tool_result (so the
// model can recover), not a panic or a Go error.
func TestApprovedUnknownToolErrors(t *testing.T) {
	g := NewApprovalGate(map[string]Tool{}) // empty table
	answer(g, "u1", AllowOnce)
	res, err := g.approveAndDispatch(context.Background(), req("u1", "mystery"))
	if err != nil {
		t.Fatalf("unknown tool should be a result, not a Go error: %v", err)
	}
	if !res.IsError {
		t.Error("unknown tool result should have IsError=true")
	}
	if got, _ := res.Result.(string); !strings.Contains(got, "unknown tool") {
		t.Errorf("message %q should mention unknown tool", got)
	}
}
