---
title: "s03 · Provider abstraction + streaming"
chapter: 03
slug: s03-provider-abstraction
est_read_min: 11
---

# s03 · Provider abstraction + streaming

> What this teaches: the **provider abstraction** — one interface behind which every LLM backend sits — and the **streaming** model goose uses to deliver a reply chunk-by-chunk. It gets its own chapter because every later mechanism (tools, approval, compaction) calls the loop, the loop calls a `Provider`, and a `Provider` is just "give me a stream of chunks".

---

## Problem

s02 gave us a rich `Message` / `Content` model that round-trips to the Anthropic wire shape, and s01 had a one-method `Provider` that returned a whole reply at once. But a real agent framework can't hardcode one vendor or one calling style. goose supports 15+ backends — Anthropic, OpenAI, Bedrock, Databricks, Google, local models — each with a different HTTP shape. And it can't wait for the entire reply before showing anything: a long answer must stream to the screen token-by-token, or the UI feels frozen for ten seconds.

So we need two things at once. First, a **single interface** that any backend can implement, so the loop never names a vendor. Second, that interface has to be **streaming-first**: the unit of a reply is a sequence of chunks, not one blob. The catch is that not all chunks are equal — text arrives in fragments you want to show immediately, but a tool call is only useful once you have the *whole* thing (you can't run `echo` with half its arguments). This chapter builds that interface, two real backends that satisfy it, and the reducer that turns a chunk stream back into one `Message`.

## Solution

A `Provider` is defined by one required method, `StreamChat`, which returns a channel of `StreamChunk`. A second method, `Complete`, exists only as a convenience that *drains* that channel into a single `Message` — and crucially, its body is identical for every backend, so it lives in one shared function (`collectStream`). This is goose's exact design: `stream` is the only required trait method; `complete` is a *default* whose whole body is "stream, then collect".

1. **Streaming is the primitive; completion is derived.** Implement `StreamChat` and you get `Complete` for free. A backend never writes the collection logic.
2. **Text streams; tool calls don't.** A `StreamChunk` of type `"text"` is a fragment to append; a chunk of type `"tool_use"` carries a *complete* `Content`. goose documents this asymmetry on its `MessageStream` type, and Anthropic's wire even sends tool arguments as `input_json_delta` fragments — so the provider accumulates them and emits one finished `tool_use` at the block's end.
3. **A registry decouples "which backend" from "the loop".** `ProviderRegistry` maps a name (a string from config or a recipe) to a constructor. Switching from Anthropic to DeepSeek is a flag, not a recompile; an unknown name is an explicit error, never a silent fallback.

## How It Works

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  registry.Create("anthropic")  ──▶  Provider                 │
│                                       │                        │
│        ctx, system, msgs, tools ──▶ StreamChat                │
│                                       │ (goroutine)            │
│   SSE: data:{text_delta}  ─▶ "text"  ─┐                        │
│   SSE: data:{text_delta}  ─▶ "text"  ─┤                        │
│   SSE: data:{input_json}  ─▶ (buffer) │  ──▶  collectStream    │
│   SSE: content_block_stop ─▶ "tool_use"┤        coalesce text  │
│   SSE: message_stop       ─▶ "done"   ─┘        append tool    │
│                                       ▼          ▼             │
│                              <-chan StreamChunk  Message+Usage │
└──────────────────────────────────────────────────────────────┘
```

The core: the interface and the shared reducer (excerpt from [`agents/s03-provider-abstraction/provider.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s03-provider-abstraction/provider.go)):

```go
type Provider interface {
	Name() string
	StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error)
	Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error)
}

func collectStream(ch <-chan StreamChunk) (Message, Usage, error) {
	msg := Message{Role: RoleAssistant}
	var usage Usage
	gotAnything := false
	for chunk := range ch {
		switch chunk.Type {
		case "text":
			gotAnything = true
			appendText(&msg, "text", chunk.Text) // coalesce into the last text block
		case "thinking":
			gotAnything = true
			appendText(&msg, "thinking", chunk.Text)
		case "tool_use":
			gotAnything = true
			if chunk.Tool != nil {
				msg.Content = append(msg.Content, *chunk.Tool) // whole block, as-is
			}
		case "done":
			if chunk.Usage != nil {
				usage = *chunk.Usage
			}
		case "error":
			return Message{}, Usage{}, chunk.Err
		}
	}
	if !gotAnything {
		return Message{}, Usage{}, errors.New("stream yielded no content")
	}
	return msg, usage, nil
}
```

**Four non-obvious points**:

1. **`Complete` can't be a default in Go** — Go interfaces carry no method bodies, so goose's *defaulted* `complete` becomes a one-line method on each provider that calls the package-level `collectStream`. The sharing is by convention + a free function, not inheritance.
2. **The goroutine + channel models a Rust `Stream`** — `StreamChat` returns immediately with a channel; a goroutine owns the HTTP body and fills it. The channel closes after a terminal `"done"` or `"error"` chunk, which is how the `range` in `collectStream` knows to stop.
3. **`ctx` cancellation must unblock the sender** — every channel send is a `select` against `ctx.Done()`. Without that, a caller that stops reading would leak the goroutine forever (anti-pattern A7 in the research notes).
4. **A non-2xx HTTP status becomes an `"error"` *chunk*, not a returned error** — so callers handle *every* failure uniformly by ranging the stream. `StreamChat` only returns a non-nil error for failures before the request is sent.

## What Changed (vs. s02)

```diff
-// s01/s02: one synchronous call returns the whole reply.
-type Provider interface {
-	CreateMessage(ctx context.Context, req CreateMessageRequest) (*CreateMessageResponse, error)
-}
+// s03: streaming-first. StreamChat is the primitive; Complete drains it.
+type Provider interface {
+	Name() string
+	StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error)
+	Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error)
+}
+
+type StreamChunk struct {
+	Type  string // "text" | "thinking" | "tool_use" | "done" | "error"
+	Text  string
+	Tool  *Content
+	Usage *Usage
+	Err   error
+}
```

Semantically the shift is from *pull one blob* to *consume a stream*. s01/s02 modeled a provider call as a request/response pair (`CreateMessageRequest` → `CreateMessageResponse`). s03 makes the unit of a reply a channel of typed events, and reconstructs the s02 `Message` from them with `collectStream`. The HTTP layer also changes: the request now sets `stream:true` and the response is parsed as Server-Sent Events line-by-line, instead of one `json.Unmarshal` of the whole body. The registry replaces s01's hardcoded provider `switch` with a name→constructor map.

## Try It

```bash
cd agents/s03-provider-abstraction

# Offline — no API key, no network. Watch the chunks collapse into one reply.
go run . -mock -stream "hi"

# Real Anthropic streaming (set your key first).
export ANTHROPIC_API_KEY=sk-ant-...
go run . -stream "say pong in one word"

# A different backend, same interface, same loop.
export DEEPSEEK_API_KEY=...
go run . -provider deepseek -stream "say pong in one word"

# Tests — every backend runs against an httptest SSE server (no network).
go test -v ./...
```

Expected output shape:

```
[s03] provider=mock model=mock
Hello from the mock provider.
[done] in=7 out=5
```

For a real `-stream` run you should see the assistant text appear token-by-token on stdout (no long pause), then a `[done] in=<n> out=<n>` line on stderr with the token counts, and exit status 0. If you forget the API key, you get a clear "ANTHROPIC_API_KEY is not set ... Try -mock" message instead of a crash.

## Upstream Source Reading

goose's `Provider` trait lives in `providers/base.rs`. The shape to notice: `stream` is the *only* required method, and `complete` is a default whose body is just `stream(...).await` piped into `collect_stream`. Our Go interface is identical except Go can't put a body on an interface method, so each provider delegates to a shared `collectStream`.

```upstream:crates/goose/src/providers/base.rs#L864-L901
/// Base trait for AI providers (OpenAI, Anthropic, etc)
#[async_trait]
pub trait Provider: Send + Sync {
    /// Get the name of this provider instance
    fn get_name(&self) -> &str;

    /// Primary streaming method that all providers must implement.
    async fn stream(
        &self,
        model_config: &ModelConfig,
        session_id: &str,
        system: &str,
        messages: &[Message],
        tools: &[Tool],
    ) -> Result<MessageStream, ProviderError>;

    /// Complete with a specific model config.
    // A DEFAULT method: every provider inherits it. Its whole body is
    // "stream, then collect" — exactly our collectStream(StreamChat(...)).
    async fn complete(
        &self,
        model_config: &ModelConfig,
        session_id: &str,
        system: &str,
        messages: &[Message],
        tools: &[Tool],
    ) -> Result<(Message, ProviderUsage), ProviderError> {
        let stream = self
            .stream(model_config, session_id, system, messages, tools)
            .await?;
        collect_stream(stream).await
    }
}
```

The streaming asymmetry is documented on the stream type itself, and `collect_stream` (base.rs L1222-1272) is our `collectStream`: it coalesces consecutive text blocks and appends complete tool calls. The Anthropic SSE wiring (anthropic.rs L336-387) sets `stream:true`, reads the body as bytes, frames it into lines, and decodes each into a `(Message, Usage)` — which is precisely what our `parseSSE` does with a `bufio.Scanner`.

**Reading notes**:

- **Default method vs. shared function**: upstream gets `complete` for free via a default trait method; we get it via a one-line delegate to a package-level `collectStream`. Same outcome, different language mechanism.
- **`ModelConfig` parameter**: upstream threads `model_config` (temperature, model id, fast-model fallback) through every call; we bake the model into the provider struct to keep signatures short. s10's recipe settings are where that config would re-enter.
- **Retry + telemetry**: upstream wraps the POST in `with_retry` (backoff on 429/5xx) and opens a tracing span per call; we do neither — a deliberate teaching simplification. The one place it shows is error handling.
- **Edge case — HTTP errors**: upstream's `handle_status` maps a non-2xx into a `ProviderError` that aborts the stream; we instead emit a single `"error"` chunk so callers route every failure through the same channel path.
- **Correct-but-imperfect**: our `parseSSE` tolerates unknown/keep-alive events by skipping them and, if the stream ends without an explicit `message_stop`, still emits a `"done"`. It does not implement `<think>`-tag filtering (base.rs `ThinkFilter`) — thinking is a first-class chunk type instead.

**Read further**: start at `base.rs` → `trait Provider` (L864), see that `complete` is free once `stream` exists, then follow into `anthropic.rs` → `stream` (L336) to watch one backend satisfy it. Finally skim `providers/catalog.rs` for the real `create(name, ...)` dispatch our `ProviderRegistry` miniaturizes. That trace is the real-source map for s03 → s05 (tools over this provider) → s09 (compaction reusing `complete`).

---

**Next**: s04 evolves this chapter's `system` parameter — which we only forward — into a real templated system prompt, rendered from an embedded template with injected context. The provider stays exactly the same; what we *feed* it gets smarter.
