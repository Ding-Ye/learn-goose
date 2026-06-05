---
title: "s09 · Context compaction"
chapter: 09
slug: s09-context-compaction
est_read_min: 12
---

# s09 · Context compaction

> What this teaches: when a conversation grows past ~80% of the model's context window, goose summarizes the old messages and hides them from the model while keeping them for the UI. This chapter builds that cycle — a token estimator, a threshold check, and the summarize-and-rewrite step — because managing a finite, per-token context window is the hidden cost of every long-running agent.

---

## Problem

By `s03` we have a `Provider` that streams a reply, and across `s01`–`s08` the agent keeps **appending** to one growing conversation: user turn, assistant turn, tool request, tool result, repeat. That list is sent to the model on every turn. But a model's context window is finite (and billed per token), so an agent that runs long enough will eventually overflow it — the next call simply fails, mid-task.

The naive fixes are both bad. Truncating the oldest messages throws away facts the model still needs. Never trimming guarantees an eventual hard failure and unbounded cost. What we want is to **shrink the history the model pays for without losing the conversation** — and to do it *proactively*, before the window fills, not as a crash recovery.

## Solution

goose's mechanism is **summarize-and-hide**, gated by a usage ratio. The mental model is three steps:

1. **Measure, cheaply.** Estimate the conversation's token count (goose uses a real tokenizer behind an LRU cache; we use a `chars/4` heuristic behind a small cache — the threshold only needs *trend*, not exact tokens). Count **only agent-visible** messages: history already compacted away is free.
2. **Decide with a threshold.** If `tokens / context_window > 0.8` (`DEFAULT_COMPACTION_THRESHOLD`), compact. A threshold outside `(0, 1)` disables the whole thing.
3. **Compact by rewriting visibility, not by deleting.** Ask the provider to summarize the history into one block. Then flip every original message to *agent-invisible* (the UI still shows them; the model no longer pays). The summary itself becomes *agent-only*. For an auto-compact, the most recent text-only **user** message is re-appended verbatim so the live question survives intact.

The load-bearing idea is the visibility split: `MessageMetadata{UserVisible, AgentVisible}`. Compaction never destroys data — it just changes who can see it.

## How It Works

```ascii-anim frames=2
┌────────────────────────────────────────────────────────────┐
│  conversation (agent-visible tokens)        window = 100%   │
│                                                            │
│  before:  [u][a][u][a][u][a][u][a]  ── ratio 3.07 > 0.80   │
│                  │ checkIfCompactionNeeded => true          │
│                  ▼ compactMessages                          │
│             provider.Complete(summarize transcript)         │
│                  ▼                                          │
│  after agent sees:   [summary(user)][cont(asst)][live u]    │
│  after user sees:    [u][a][u][a]...[u][a]  (full history)  │
│            originals: AgentVisible=false, UserVisible=true   │
└────────────────────────────────────────────────────────────┘
```

The core of `compactMessages` (excerpt from [`agents/s09-context-compaction/context.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s09-context-compaction/context.go)):

```go
// (3) Re-emit the originals, all agent-invisible.
final := make([]Message, 0, len(conv)+3)
for idx, m := range conv {
	var md MessageMetadata
	if preservedIsLast && idx == len(conv)-1 && preserved != nil {
		md = MessageMetadata{UserVisible: false, AgentVisible: false}
	} else {
		md = m.Metadata.withAgentInvisible()
	}
	final = append(final, m.withMetadata(md))
}

// (4) The summary: USER role (so the next turn reads it as context), agent-only.
summaryMsg := Message{
	Role:     RoleUser,
	Content:  []Content{{Type: "text", Text: summaryText}},
	Metadata: agentOnly(),
}
final = append(final, summaryMsg)

// (5) Continuation nudge — text chosen by compaction kind.
continuation := assistantText(continuationText(manualCompact, preservedIsLast)).withMetadata(agentOnly())
final = append(final, continuation)

// (6) Re-append the preserved user message as a fresh, fully-visible turn.
if preserved != nil {
	if text := extractText(*preserved); text != "" {
		final = append(final, userText(text))
	}
}
```

**Four non-obvious points**:

1. **Hide, don't delete** — originals are flipped `AgentVisible=false` but stay `UserVisible=true`. The UI renders the whole conversation; the model only pays for the summary. Deleting would lose history the user is still reading.
2. **The summary is a *user*-role message** — goose forces `role=User` (mod.rs L320) so the next turn treats it as input context rather than as something the assistant "said". We do the same.
3. **The live question is preserved verbatim** — on an auto-compact, the most recent *text-only* user message is re-appended fresh. A tool-laden message wouldn't make sense standing alone, so `hasTextOnly` filters those out.
4. **Only agent-visible tokens count** — both the threshold check and the summarizer filter on `isAgentVisible()`, so a second compaction is cheap: the already-hidden history contributes zero.

## What Changed (vs. s03)

`s03` gave us the `Provider` and a `Message` with just role + content. `s09` adds the metadata that makes selective visibility possible, and a pre-LLM step that uses the provider to summarize:

```diff
 type Message struct {
 	Role    Role      `json:"role"`
 	Content []Content `json:"content"`
 	Created int64     `json:"created,omitempty"`
+	Metadata MessageMetadata `json:"metadata"` // visibility flags
 }

+type MessageMetadata struct {
+	UserVisible  bool `json:"user_visible"`
+	AgentVisible bool `json:"agent_visible"`
+}

+// Before each turn: measure, decide, maybe rewrite the conversation.
+if checkIfCompactionNeeded(conv, contextLimit, 0.8, cache) {
+	conv, usage, _ = compactMessages(ctx, provider, conv, false)
+}
```

Semantically, `s03` treated the conversation as an append-only list handed straight to the provider. `s09` inserts a **pre-LLM compaction pass**: the list is now something the agent actively prunes, and "what the model sees" diverges from "what the user sees". The provider's role widens too — in `s03` it answered the user; here the same `Complete` is reused purely to summarize.

## Try It

```bash
cd agents/s09-context-compaction

# Offline demo — no API key, no network. 8 turns overflow a 120-token window.
go run .

# Stay under the threshold (no compaction happens).
go run . -turns 2

# Manual compaction: preserve no live user message.
go run . -manual

# Disable auto-compaction entirely (threshold outside (0,1)).
go run . -threshold 0

# Tests (no network):
go test -v ./...
```

Expected output shape:

```
[s09] 16 messages, ~368 agent-visible tokens, limit=120, ratio=3.07, threshold=0.80
over threshold — compacting...

compacted: 19 total messages
  agent now sees 3 messages (~107 tokens, down from ~368)
  user still sees 17 messages (full history preserved)
  summarization usage: in=403 out=22

what the MODEL reads after compaction:
  [user]    [summary] User asked a series of questions; assistant answered …
  [assistant] Your context was compacted. The previous message contains a sum…
  [user]    Question 8: can you explain part 8 of the design in some detail…
```

The load-bearing signal: after compaction the **agent** message count collapses (summary replaces history) while the **user** count stays high (full history preserved). Under the threshold, the conversation passes through untouched.

## Upstream Source Reading

In goose the mechanism lives in `crates/goose/src/context_mgmt/mod.rs`. `check_if_compaction_needed` is the gate; the difference from our version is mostly plumbing — goose reads the threshold from config, can take the token total from session metadata, and asks the provider whether it manages its own context.

```upstream:crates/goose/src/context_mgmt/mod.rs#L185-L230
pub async fn check_if_compaction_needed(
    provider: &dyn Provider,
    conversation: &Conversation,
    threshold_override: Option<f64>,
    session: &crate::session::Session,
) -> Result<bool> {
    if provider.manages_own_context() {
        return Ok(false);                    // some backends compact server-side
    }

    let messages = conversation.messages();
    let config = Config::global();
    let threshold = threshold_override.unwrap_or_else(|| {
        config
            .get_param::<f64>("GOOSE_AUTO_COMPACT_THRESHOLD")
            .unwrap_or(DEFAULT_COMPACTION_THRESHOLD)   // 0.8
    });

    let context_limit = provider.get_model_config().context_limit();

    // Prefer the session's stored total; else estimate by counting ONLY
    // agent-visible messages (already-compacted history is free).
    let (current_tokens, _token_source) = match session.total_tokens {
        Some(tokens) => (tokens as usize, "session metadata"),
        None => {
            let token_counter = create_token_counter().await
                .map_err(|e| anyhow::anyhow!("Failed to create token counter: {}", e))?;
            let token_counts: Vec<_> = messages
                .iter()
                .filter(|m| m.is_agent_visible())          // the key filter
                .map(|msg| token_counter.count_chat_tokens("", std::slice::from_ref(msg), &[]))
                .collect();
            (token_counts.iter().sum(), "estimated")
        }
    };

    let usage_ratio = current_tokens as f64 / context_limit as f64;

    let needs_compaction = if threshold <= 0.0 || threshold >= 1.0 {
        false // Auto-compact is disabled.
    } else {
        usage_ratio > threshold
    };
    Ok(needs_compaction)
}
```

**Reading notes**:

- **Token source**: upstream prefers a cached `session.total_tokens` and only counts messages when it's absent; we always re-count agent-visible messages through `tokenCache`. The filter `is_agent_visible()` is the part we keep faithfully — it's what makes repeated compaction cheap.
- **Real tokenizer vs. chars/4**: upstream's `create_token_counter` is a BPE tokenizer behind an LRU; we use `estimateTokens` (chars/4). The threshold decision only needs monotone-in-length, so the heuristic is correct enough to teach the *mechanism*.
- **Config-driven threshold**: upstream reads `GOOSE_AUTO_COMPACT_THRESHOLD` from global config with `DEFAULT_COMPACTION_THRESHOLD` as fallback; we pass the threshold as a parameter. Same guard: outside `(0, 1)` disables it.
- **`manages_own_context`**: some providers compact server-side, so goose bails early. We don't model that — every provider here is "dumb" about context, which is the common case.
- **The retry ladder we skipped**: `do_compact` (mod.rs L282-347) retries summarization while *progressively removing tool responses from the middle* when the transcript itself overflows. We keep a single attempt — correct but imperfect — because the lesson is the visibility rewrite, not the fallback.

**Read further**: start at `context_mgmt/mod.rs` → `DEFAULT_COMPACTION_THRESHOLD` (L19), follow `check_if_compaction_needed` (L185) for *when*, then `compact_messages` (L65) for *how* the visibility swap works; the summarizer call lands in `providers/base.rs` `Provider::complete` (L889). That trace is the real-source map for how s03's provider gets reused by s09.

---

**Next**: s10 evolves the agent from imperatively-wired to declaratively-configured — the recipe system parses a YAML file into provider, model, prompt, and parameters, composing the templating of s04 with settings into a file-driven agent.
