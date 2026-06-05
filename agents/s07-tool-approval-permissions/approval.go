package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// DeclinedResponse is the text fed back to the model when the user refuses a
// tool. It is a verbatim port of goose's DECLINED_RESPONSE
// (crates/goose/src/agents/tool_execution.rs L63-65): the wording deliberately
// tells the model NOT to retry, so it doesn't loop forever asking for the same
// blocked action.
const DeclinedResponse = "The user has declined to run this tool. " +
	"DO NOT attempt to call this tool again. " +
	"If there are no alternative methods to proceed, clearly explain the situation and STOP."

// ----------------------------------------------------------------------------
// isReadOnly — the auto-approve fast path
// ----------------------------------------------------------------------------

// readOnlyTools is the static allow-list of operations we treat as read-only.
// Upstream goose runs a *whole LLM call* to classify each request as read-only
// or not (permission_judge.rs detect_read_only_tools); that's overkill for
// teaching, so we approximate with a name-based heuristic. The local-name split
// on "__" mirrors s06's categorizeTool: an MCP tool is namespaced like
// "developer__shell", and the verb after the last "__" is what we match on.
var readOnlyTools = map[string]bool{
	"read":     true,
	"view":     true,
	"cat":      true,
	"list":     true,
	"ls":       true,
	"glob":     true,
	"grep":     true,
	"search":   true,
	"find":     true,
	"stat":     true,
	"describe": true,
}

// isReadOnly reports whether a tool is safe to run without asking. A read-only
// op retrieves information without mutating state, so the gate skips straight to
// dispatch — exactly goose's behaviour, just decided locally instead of by an
// LLM judge. The match is on the *local* name (after the last "__").
func isReadOnly(toolName string) bool {
	local := toolName
	if i := strings.LastIndex(toolName, "__"); i >= 0 {
		local = toolName[i+2:]
	}
	return readOnlyTools[local]
}

// ----------------------------------------------------------------------------
// PermissionStore — the always_* cache
// ----------------------------------------------------------------------------

// PermissionStore remembers "always" decisions so a tool the user already
// blessed (or banned) never prompts again. It is the in-memory analogue of
// goose's ToolPermissionStore, which persists allow-lists across sessions; the
// loop in tool_execution.rs writes here via update_permission_manager when the
// verdict is AlwaysAllow / AlwaysDeny (L138-156).
//
// Only "always_*" verdicts are stored — a one-off allow_once must NOT leak into
// the next turn, which is the single most important invariant of the cache.
type PermissionStore struct {
	mu    sync.RWMutex
	cache map[string]PermissionDecision // tool name -> AlwaysAllow | AlwaysDeny
}

// NewPermissionStore returns an empty store.
func NewPermissionStore() *PermissionStore {
	return &PermissionStore{cache: map[string]PermissionDecision{}}
}

// Lookup returns a cached always_* decision for a tool, if one exists. The bool
// is false when the tool has never received an "always" verdict, meaning the
// caller must ask the user.
func (s *PermissionStore) Lookup(toolName string) (PermissionDecision, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.cache[toolName]
	return d, ok
}

// Remember records a decision IFF it is an "always" verdict. Passing allow_once
// or deny_once is a no-op — the guard lives here so callers can hand the store
// any decision without worrying about caching the wrong ones.
func (s *PermissionStore) Remember(toolName string, d PermissionDecision) {
	if !d.caches() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[toolName] = d
}

// ----------------------------------------------------------------------------
// ConfirmationRouter — the async approval channel
// ----------------------------------------------------------------------------

// ConfirmationRouter decouples "the agent needs a decision" from "the human
// supplies one". The agent calls Register(id) to get a one-shot channel and then
// awaits it; some other goroutine (a UI, a CLI prompt, a test) calls Resolve(id,
// decision) to deliver the verdict. This is the Go port of goose's
// tool_confirmation_router: register() returns a oneshot receiver, the agent
// yields an "action required" message, and `confirmation_rx.await` blocks for the
// answer (tool_execution.rs L99-112) — crucially WITHOUT blocking the whole
// runtime, because it's just one awaited future.
type ConfirmationRouter struct {
	mu      sync.Mutex
	pending map[string]chan PermissionDecision
}

// NewConfirmationRouter returns an empty router.
func NewConfirmationRouter() *ConfirmationRouter {
	return &ConfirmationRouter{pending: map[string]chan PermissionDecision{}}
}

// channelFor returns the one-shot channel for a request id, creating it on first
// use. It is the single get-or-create primitive shared by Register, Resolve, and
// Await — the key to making Resolve and Await order-independent. The channel is
// buffered with cap 1 so a verdict can be parked before anyone awaits it.
//
// Caller must hold r.mu.
func (r *ConfirmationRouter) channelFor(id string) chan PermissionDecision {
	if ch, ok := r.pending[id]; ok {
		return ch
	}
	ch := make(chan PermissionDecision, 1)
	r.pending[id] = ch
	return ch
}

// Register hands out the one-shot channel for a request id so a host can wire up
// its UI before the verdict arrives. Await calls this internally, so most callers
// never need it directly.
func (r *ConfirmationRouter) Register(id string) <-chan PermissionDecision {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.channelFor(id)
}

// Resolve delivers a decision for request id. Because it shares channelFor with
// Await, it works whether it runs BEFORE or AFTER the awaiter: the cap-1 buffer
// parks the verdict, and the awaiter picks it up (and retires the entry) when it
// reads. It returns false only if the id was already resolved — a benign double
// call, not a panic. (This ordering-independence is what TestConcurrentResolve
// pins: dropping the verdict when no one has awaited yet would deadlock the gate.)
func (r *ConfirmationRouter) Resolve(id string, d PermissionDecision) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := r.channelFor(id)
	select {
	case ch <- d:
		return true
	default:
		// Buffer already full: a verdict for this id is pending. Don't block or
		// overwrite — the first verdict wins.
		return false
	}
}

// Await blocks until a decision for id arrives or ctx is cancelled. On a normal
// delivery it retires the channel so the id can't be re-resolved. On cancellation
// it returns Cancel + an error, matching how goose maps a closed confirmation
// channel to an aborted request (tool_execution.rs L111-112).
func (r *ConfirmationRouter) Await(ctx context.Context, id string) (PermissionDecision, error) {
	r.mu.Lock()
	ch := r.channelFor(id)
	r.mu.Unlock()

	select {
	case d := <-ch:
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
		return d, nil
	case <-ctx.Done():
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
		return Cancel, fmt.Errorf("confirmation channel closed for request %s: %w", id, ctx.Err())
	}
}

// ----------------------------------------------------------------------------
// ApprovalGate — wraps dispatch with the permission decision
// ----------------------------------------------------------------------------

// ApprovalGate is the s07 layer that sits between the model's tool request and
// s06's actual dispatch. It owns the store (cache) + router (async prompt) and
// holds the tool table it ultimately calls. This is the structural change vs.
// s06: dispatch is no longer called directly — it goes through approveAndDispatch.
type ApprovalGate struct {
	Tools  map[string]Tool
	Store  *PermissionStore
	Router *ConfirmationRouter
}

// NewApprovalGate builds a gate over a tool table with a fresh store + router.
func NewApprovalGate(tools map[string]Tool) *ApprovalGate {
	return &ApprovalGate{
		Tools:  tools,
		Store:  NewPermissionStore(),
		Router: NewConfirmationRouter(),
	}
}

// decide resolves the verdict for one request WITHOUT running the tool. It
// applies the three-stage policy in goose's order:
//
//  1. read-only  -> auto allow (no prompt, never cached as a decision)
//  2. cached     -> reuse a remembered always_* verdict (no prompt)
//  3. otherwise  -> Await the human via the router, then cache if "always_*"
//
// Pulling this out of approveAndDispatch makes the policy unit-testable on its
// own and keeps dispatch focused on building the tool_result.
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

// approveAndDispatch is the s07 entry point: it decides, then either runs the
// tool (s06's dispatch) or builds a declined tool_result. Either way the model
// gets back exactly one tool_result Content correlated by tool_use id — an
// approved call yields the tool's output, a declined call yields DeclinedResponse
// with IsError=true (tool_execution.rs L124-150).
func (g *ApprovalGate) approveAndDispatch(ctx context.Context, req Content) (Content, error) {
	decision, err := g.decide(ctx, req)
	if err != nil {
		return declinedResult(req.ID), err
	}
	if !decision.approves() {
		return declinedResult(req.ID), nil
	}
	return g.dispatch(ctx, req)
}

// dispatch is the s06 mechanism, unchanged: look up the handler, call it, and
// wrap the outcome as a tool_result correlated by id. An unknown tool is itself
// an error result (so the model can recover), not a panic.
func (g *ApprovalGate) dispatch(ctx context.Context, req Content) (Content, error) {
	tool, ok := g.Tools[req.Name]
	if !ok {
		return errorResult(req.ID, fmt.Sprintf("unknown tool: %s", req.Name)), nil
	}
	out, err := tool.Call(ctx, req.Input)
	if err != nil {
		return errorResult(req.ID, err.Error()), nil
	}
	out.ToolUseID = req.ID
	return out, nil
}

// declinedResult builds the tool_result for a refused tool: an error block
// carrying the DeclinedResponse text, correlated to the original request id.
func declinedResult(toolUseID string) Content {
	return Content{
		Type:      "tool_result",
		ToolUseID: toolUseID,
		Result:    DeclinedResponse,
		IsError:   true,
	}
}

// errorResult builds a generic error tool_result (unknown tool, handler failure).
func errorResult(toolUseID, msg string) Content {
	return Content{
		Type:      "tool_result",
		ToolUseID: toolUseID,
		Result:    msg,
		IsError:   true,
	}
}
