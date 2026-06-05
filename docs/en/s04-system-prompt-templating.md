---
title: "s04 · System prompt templating"
chapter: 04
slug: s04-system-prompt-templating
est_read_min: 10
---

# s04 · System prompt templating

> What this teaches: the **prompt layer** — how goose renders its system prompt from a template against a live context, and lets a user override it. It gets its own chapter because the `system` string the provider receives (s03) is itself a built artifact, and *where behavior comes from* is as important as how the loop runs.

---

## Problem

s03 gave us a `Provider` that takes a `system` string and streams a reply. s01 hard-coded that string (or left it empty). But in a real agent the system prompt is where almost all the behavior lives: the persona, the response rules, the list of *currently active* extensions and how to use them, today's date, the operating mode. None of that is static — extensions come and go between turns, the date changes, the mode is per-session. Baking it into a Go string literal means a recompile for every wording tweak and no way for a user to customize it.

So the prompt has to be *data*, rendered fresh each turn. That raises three questions this chapter answers: where does the template text come from (and what wins if a user supplies their own), how does live context get substituted in, and how do you keep the output stable enough that the provider's prompt cache still hits across sessions?

## Solution

The system prompt is rendered from a template against a typed context struct. The template is **embedded in the binary** (so behavior ships with the code), but a **user file overrides it** (so behavior is theirs to change). A `PromptManager` holds the durable config (an optional override, keyed extra instructions, a pinned date); a per-build `Builder` accumulates this turn's inputs (extensions, mode, tool counts) and renders.

1. **Precedence: user file → embedded built-in.** `renderTemplate` checks an override directory first; only if no file is there does it fall back to the `//go:embed`-ed template. Either way the *same* context fills the *same* placeholders.
2. **Template logic stays dumb.** Comparisons like "are there too many tools?" are computed in Go and passed in as a boolean. The template only branches and interpolates — it never does arithmetic.
3. **Stable ordering for cache hits.** Extensions are sorted by name before rendering, so the prompt is byte-identical across sessions and the provider's prompt cache hits. The date is pinned at construction (rounded to the hour upstream) for the same reason.

## How It Works

```ascii-anim frames=2
┌────────────────────────────────────────────────────────────────┐
│  PromptManager (override? extras{} date)                        │
│        │  .Builder()                                            │
│        ▼                                                        │
│  Builder ── WithExtension / WithGooseMode / WithToolCounts      │
│        │  .Build()                                              │
│        ▼                                                        │
│   sort exts ─► SystemPromptContext ─► renderTemplate            │
│                                          │                      │
│              override dir/system.md ?  ──┤ yes ─► user file     │
│                                          │ no  ─► //go:embed    │
│                                          ▼                      │
│                   text/template ─► trim ─► + extras ─► system   │
└────────────────────────────────────────────────────────────────┘
```

The core of `renderTemplate`, excerpted from [`agents/s04-system-prompt-templating/prompt.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s04-system-prompt-templating/prompt.go):

```go
func renderTemplate(name, overrideDir string, ctx SystemPromptContext) (string, error) {
	if _, ok := templateRegistry[name]; !ok {
		return "", fmt.Errorf("template %q is not registered", name)
	}

	var raw string
	if overrideDir != "" {
		overridePath := filepath.Join(overrideDir, name)
		if b, err := os.ReadFile(overridePath); err == nil {
			raw = string(b) // user override wins
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("read override %s: %w", overridePath, err)
		}
	}
	if raw == "" {
		b, err := systemTemplate.ReadFile(name + ".tmpl") // //go:embed fallback
		if err != nil {
			return "", fmt.Errorf("built-in template %q not found: %w", name, err)
		}
		raw = string(b)
	}
	return renderString(name, raw, ctx)
}
```

**Four non-obvious points**:

1. **Only file-not-found falls through; a real read error is surfaced.** A permissions error or a directory where a file should be is a bug worth reporting, not a silent fallback to the built-in.
2. **`renderString` is split out on purpose.** A full override supplied as a raw string (not a file) reuses the identical render path — exactly why goose separates `render_string` from `render_template`.
3. **`missingkey=error` makes a typo loud.** A mistyped `{{.Fild}}` fails the render instead of writing `<no value>` into the model's instructions. The build then degrades to a one-line fallback constant rather than crashing.
4. **The registry is a guardrail, not bookkeeping.** Refusing unregistered names turns a silent empty prompt (a subtle, expensive bug) into an immediate error.

## What Changed (vs. s03)

s03 introduced the `Provider.StreamChat(ctx, system, msgs, tools)` signature — it *consumes* a `system` string. s04 adds the layer that *produces* that string. Nothing in s03 changes; this chapter slots in front of it. Conceptually:

```diff
  // s03: the provider receives a system prompt — but who builds it?
  func (a *Agent) turn(ctx context.Context) {
-     system := a.System            // s01/s03: a static field, often ""
+     system := a.Prompts.Builder() // s04: rendered fresh each turn
+         .WithExtensions(a.activeExtensions()...)
+         .WithGooseMode(a.mode)
+         .Build()
      stream, _ := a.Provider.StreamChat(ctx, system, a.messages, a.tools)
      // ... drain stream (s03) ...
  }
```

The semantic shift: behavior moves out of code and into a rendered template. The agent loop no longer carries a frozen `System` field — it asks the `PromptManager` for a fresh prompt every turn, so the instructions reflect *this* turn's extensions, date, and mode. s05 will make `activeExtensions()` real (tools discovered from MCP subprocesses); here we pass `ExtensionInfo` in by hand.

## Try It

```bash
cd agents/s04-system-prompt-templating

# Built-in prompt, no extensions. Header goes to stderr, the prompt to stdout.
go run . -fixed-date

# Inject one extension and switch the operating mode.
go run . -ext filesystem -mode chat -fixed-date

# A user override wins if the file exists (still rendered against the context).
mkdir -p myprompts && echo 'MY PROMPT for {{.GooseMode}} at {{.CurrentDateTime}}' > myprompts/system.md
go run . -override-dir ./myprompts -fixed-date

# Tests — fully offline, no network.
go test -v ./...
```

Expected output shape (with `-fixed-date` it is byte-stable):

```
[s04] rendered system prompt (591 bytes):
------------------------------------------------------------
You are a general-purpose AI agent called goose, created by AAIF (Agentic AI Foundation).
goose is being developed as an open-source software project.

# Today

The current date and time is 2024-01-01 12:00:00.
You are operating in auto mode.

# Extensions
...
No extensions are defined. You should let the user know that they should add extensions.

# Response Guidelines

Use Markdown formatting for all responses.
```

Add `-ext filesystem` and the `No extensions are defined` line is replaced by a `## filesystem` section; add `-many-tools` and a `# Suggestion` block appears.

## Upstream Source Reading

In goose the renderer lives in `crates/goose/src/prompt_template.rs` and the builder in `agents/prompt_manager.rs`. goose uses **minijinja** (a Jinja2 dialect) with templates baked in via `include_dir!`; we use Go's `text/template` with `//go:embed`. The control flow is identical: registry check → user-override → built-in → render → fallback. The excerpt below is `render_template` — the override-precedence core our `renderTemplate` distills. (Full annotated version, including `build()` and the reading map: [`upstream-readings/s04-system-prompt-templating.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s04-system-prompt-templating.rs).)

```upstream:crates/goose/src/prompt_template.rs#L85-L112
pub fn render_template<T: Serialize>(name: &str, context: &T) -> Result<String, MiniJinjaError> {
    // 1. REGISTRY CHECK — only known names render; a typo is a loud error.
    if !is_registered(name) {
        return Err(MiniJinjaError::new(
            minijinja::ErrorKind::TemplateNotFound,
            format!("Template '{}' is not registered", name),
        ));
    }

    // 2. USER-OVERRIDE PRECEDENCE — a file at <config>/prompts/<name> wins outright.
    let user_path = user_prompts_dir().join(name);
    let template_str = if user_path.exists() {
        std::fs::read_to_string(&user_path).map_err(|e| {
            MiniJinjaError::new(
                minijinja::ErrorKind::InvalidOperation,
                format!("Failed to read user template: {}", e),
            )
        })?
    } else {
        // 3. BUILT-IN FALLBACK — pull the file baked in by include_dir! (== //go:embed).
        let file = CORE_PROMPTS_DIR.get_file(name).ok_or_else(|| {
            MiniJinjaError::new(
                minijinja::ErrorKind::TemplateNotFound,
                format!("Built-in template '{}' not found", name),
            )
        })?;
        String::from_utf8_lossy(file.contents()).to_string()
    };

    render_string(&template_str, context) // shared render path (override or built-in)
}
```

**Reading notes**:

- **Template engine**: minijinja (`{% if %}`, `{% for %}`, `{{ }}`) vs. Go `text/template` (`{{if}}`, `{{range}}`, `{{.Field}}`). goose tunes whitespace with `set_trim_blocks` / `set_lstrip_blocks`; Go has no such knobs, so we shape whitespace by hand in `system.md.tmpl` and `TrimSpace` the result.
- **Embedding**: `include_dir!("$CARGO_MANIFEST_DIR/src/prompts")` (prompt_template.rs L7) bakes the whole dir into the binary; our `//go:embed system.md.tmpl` + `embed.FS` is the direct Go equivalent.
- **Stable ordering we copy faithfully.** `extensions_info.sort_by(|a, b| a.name.cmp(&b.name))` (prompt_manager.rs L127) → our `sort.Slice`. It exists purely so the prompt is byte-identical across sessions and the provider's prompt cache hits — the most easily-missed reason the code looks like this.
- **The fallback is deliberate.** goose's `build()` wraps rendering in `unwrap_or_else(|_| "You are a general-purpose AI agent called goose, created by Block")` (prompt_manager.rs L163-165); we reproduce the same constant. A broken template must degrade, never crash the agent.
- **What we deliberately drop**: `sanitize_unicode_tags` (a prompt-injection defense stripping invisible Unicode tag chars), hints/sub-directory tracking, frontend-instruction injection, and the `get_template`/`save_template` UI-customization surface. Each is real and load-bearing upstream — kept out so the precedence-and-render spine stays legible.

**Read further**: start at `render_template` (prompt_template.rs L85), see the override→built-in fork, then read `build()` (prompt_manager.rs L115) to see who assembles the context and calls it. That trace is the real-source map for s04 — and s10 reuses `render_string` to substitute parameters into recipe templates.

---

**Next**: s05 makes the `ExtensionInfo` blurbs this chapter injects *real* — every tool becomes an MCP server spoken to over stdio JSON-RPC, and the active-extension list is discovered live from those subprocesses instead of passed in by hand.
