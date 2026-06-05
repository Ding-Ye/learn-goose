---
title: "s10 · Recipe system"
chapter: 10
slug: s10-recipe-system
est_read_min: 12
---

# s10 · Recipe system

> What this teaches: the **recipe** — goose's declarative, parameterized agent config. It gets its own (final) chapter because it *composes* earlier mechanisms: a recipe file selects the model (s03), supplies the system prompt and substitutes parameters into it (s04's templating), and seeds the conversation (s01) — turning "configure an agent in code" into "describe an agent in a file".

---

## Problem

By s09 we can build an agent by hand: pick a provider (s03), render a system prompt (s04), wire tools (s05/s06), and run the loop (s01). But every one of those steps lives in Go code. To launch the same agent for a slightly different task — explain *Rust* instead of *Go*, target an *expert* instead of a *beginner* — you edit and recompile. And there's no way to share that configuration: a teammate, the CLI, and the desktop UI each need the same setup expressed once, in a form none of them has to recompile.

So agent configuration needs to become *data*: a file that names the model and its knobs, carries the instructions and the opening prompt, and declares **typed parameters** that callers fill at launch. That raises three questions this chapter answers: what fields make a recipe valid, how do parameters with requirements and defaults get resolved and substituted, and how does a parsed recipe turn back into a runnable agent.

## Solution

A recipe is a small document — title, description, an `instructions`/`prompt` pair, optional `settings`, and a list of typed `parameters` — that is parsed, validated, rendered against caller-supplied values, and finally built into an `Agent`. The mental model is a four-stage pipeline: **load → validate → render → build**.

1. **Validation is an invariant, checked once at load.** `title` and `description` are required, and at least one of `instructions`/`prompt` must be present — exactly the rules upstream's `RecipeBuilder::build` enforces. A typo'd field is a loud error, not a silently dropped key.
2. **Parameters are typed and have requirements.** A `required` parameter with no value and no default fails the render. Precedence is caller-value > declared default; an optional param with neither resolves to empty. This is the direct analogue of minijinja's `UndefinedBehavior::Strict`.
3. **Rendering reuses s04's templating.** A recipe's `{{ key }}` placeholders are the same placeholders s04 puts in the system prompt — applied here to recipe parameters instead of live context. Settings then flow into the agent (`max_turns`, system prompt, opening turn).

## How It Works

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  recipe.json ──LoadRecipe──► Recipe ──Validate──► ok           │
│                                 │                              │
│   values{topic,level} ─────────┤                              │
│                                 ▼                              │
│        resolveParams (caller > default; required?) ──► params  │
│                                 │                              │
│        substitute {{key}} (text/template, strict) ──► prompt   │
│                                 │                              │
│                                 ▼                              │
│   RenderedRecipe ──BuildAgent(provider)──► Agent               │
│        Settings.max_turns ─► MaxTurns   instructions ─► System │
└──────────────────────────────────────────────────────────────┘
```

The core of `Render` + `substitute`, excerpted from [`agents/s10-recipe-system/recipe.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s10-recipe-system/recipe.go):

```go
// Render resolves parameters and substitutes them into prompt + instructions.
func (r *Recipe) Render(values map[string]string) (*RenderedRecipe, error) {
	params, err := r.resolveParams(values) // caller > default; required must resolve
	if err != nil {
		return nil, err // *MissingParamError if a required param has no value
	}
	prompt, err := substitute(r.Prompt, params)
	if err != nil {
		return nil, err
	}
	instr, err := substitute(r.Instructions, params)
	if err != nil {
		return nil, err
	}
	return &RenderedRecipe{Recipe: r, Prompt: prompt, Instructions: instr}, nil
}

// substitute renders one field's `{{ key }}` placeholders. Missing keys are a
// hard error (missingkey=error == minijinja's UndefinedBehavior::Strict).
func substitute(content string, params map[string]string) (string, error) {
	if content == "" {
		return "", nil
	}
	rewritten := rewriteTemplate(content) // {{ id }} → action; stray braces escaped
	tmpl, err := template.New("recipe").Option("missingkey=error").Parse(rewritten)
	if err != nil {
		return "", fmt.Errorf("recipe: invalid template: %w", err)
	}
	data := make(map[string]interface{}, len(params)) // interface{} so missingkey fires
	for k, v := range params {
		data[k] = v
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("recipe: failed to render: %w", err)
	}
	return buf.String(), nil
}
```

**Four non-obvious points**:

1. **Requirements and rendering are two halves of one feature.** `resolveParams` decides what's missing *before* the template runs; strict rendering catches anything that slips through. Either alone is incomplete — that's why goose pairs typed parameters with `UndefinedBehavior::Strict`.
2. **`{{ key }}` is the recipe-author surface, not Go's `{{.Field}}`.** `rewriteTemplate` rewrites each valid `{{ ident }}` into `{{index $ "ident"}}`, so recipe files keep the exact upstream (Jinja) syntax while we render with the stdlib.
3. **Stray braces must survive, not crash.** A `{{not an ident}}` in prose isn't a placeholder; we escape the braces between valid matches so `text/template` treats it as literal text — the same intent as upstream wrapping unparseable variables in `{% raw %}`.
4. **`missingkey=error` only fires for `map[string]interface{}`.** We promote the `map[string]string` params to `interface{}` values; with a `string`-typed map, Go would silently write the zero value instead of erroring on an absent key.

## What Changed (vs. s04)

s04 built a *system prompt* by rendering an embedded template against a typed `SystemPromptContext`. s10 generalizes that: the template now lives in a **file** (the recipe), the substitution values are **declared, typed parameters**, and the rendered result feeds not just the system prompt but the whole agent (model, max-turns, opening prompt).

```diff
- // s04: render a fixed, embedded template against live context.
- ctx := SystemPromptContext{Extensions: exts, GooseMode: mode, CurrentDateTime: now}
- system := renderTemplate("system.md", overrideDir, ctx)   // behavior in code

+ // s10: load behavior from a file; parameters are declared and typed.
+ recipe, _ := LoadRecipe(data)                  // title/description/params validated
+ rendered, _ := recipe.Render(map[string]string{ // {{ key }} substituted, strictly
+     "topic": "the Go scheduler", "level": "intermediate",
+ })
+ agent := rendered.BuildAgent(provider, tools)  // Settings → MaxTurns, System, Prompt
```

The semantic shift: behavior moves from *code* to a *file*. In s04 the template was baked into the binary and the context was assembled in Go each turn; in s10 the entire configuration — model, instructions, prompt, and the parameters that vary per launch — is a document a non-programmer can write and share, and the same file drives the CLI and the UI identically.

## Try It

```bash
cd agents/s10-recipe-system

# Load the bundled recipe; "topic" is required, so supply it (others default).
go run . -set 'topic=the Go scheduler' -set level=intermediate

# Override several parameters at once.
go run . -set topic=Rust -set tone=playful -set level=expert

# Build the agent and run one offline (mock) turn.
go run . -run -set topic=goroutines

# A missing required parameter is a clear error (exit 1).
go run .

# Tests — fully offline, no network.
go test -v ./...
```

Expected output shape (deterministic for fixed `-set` values):

```
recipe: Topic Explainer (v1.0.0)
description: Explain a technical topic at a chosen depth and tone.
settings: provider=anthropic model=claude-3-5-sonnet temperature=0.2 max_turns=5
parameters (3):
  - level [string, optional] default=beginner
  - tone [string, optional] default=friendly
  - topic [string, required] default=-
rendered instructions: You are a patient teacher. Explain things in a friendly tone and keep examples concrete.
rendered prompt: Explain the Go scheduler to a intermediate audience.
```

Drop the `-set topic=...` and you get `error: missing required parameter(s): topic` on stderr. Add `-run` and a `--- mock turn ---` block appears with the (mock) provider's reply.

## Upstream Source Reading

In goose the recipe type lives in `crates/goose/src/recipe/mod.rs` and the parameter substitution in `recipe/template_recipe.rs`. goose deserializes **YAML** with `serde_yaml` and renders with **minijinja** (a Jinja2 dialect); we parse the *same shape* with `encoding/json` and render with Go `text/template`. The pipeline — parse → validate → resolve params → render with strict-undefined — is identical; only the two engines differ. The excerpt below is the renderer our `substitute` distills. (Full annotated version, including the `Recipe` struct and `from_content`, plus the reading map: [`upstream-readings/s10-recipe-system.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s10-recipe-system.rs).)

```upstream:crates/goose/src/recipe/template_recipe.rs#L92-L115
pub fn render_recipe_content_with_params(
    content: &str,
    params: &HashMap<String, String>,
) -> Result<String> {
    // 1. Normalize empty quotes so minijinja doesn't escape "" and break YAML.
    let re = Regex::new(r#":\s*"""#).unwrap();
    let content_with_empty_quotes_replaced = re.replace_all(content, ": ''");

    // 2. Convert *unparseable* variables (e.g. `{{not an ident}}`) into raw blocks
    //    so they survive as literal text. Our rewriteTemplate/escapeBraces do this
    //    by escaping the braces in the gaps between valid `{{ ident }}` matches.
    let content_with_safe_variables =
        preprocess_template_variables(&content_with_empty_quotes_replaced)?;

    // 3. Render with Strict undefined — a missing param is an ERROR, not "".
    //    Our text/template uses Option("missingkey=error") for the same guarantee.
    let env = add_template_in_env(
        &content_with_safe_variables,
        params.get(BUILT_IN_RECIPE_DIR_PARAM).cloned(),
        UndefinedBehavior::Strict,
    )?;
    let template = env.get_template(CURRENT_TEMPLATE_NAME).unwrap();
    let rendered_content = template
        .render(params)
        .map_err(|e| anyhow::anyhow!("Failed to render the recipe {}", e))?;
    Ok(rendered_content)
}
```

**Reading notes**:

- **YAML vs JSON**: upstream's `from_content` (mod.rs L323) tries `serde_yaml`, unwrapping a nested `recipe:` key if present. We parse JSON via `encoding/json` and unwrap a `{"recipe": {...}}` envelope the same way. The field set, defaults, and validation are identical; only the serialization differs (chosen so the chapter is stdlib-only).
- **Strict undefined is the linchpin.** `UndefinedBehavior::Strict` (L108) is why typed parameter *requirements* exist: an undefined variable must error. We mirror it with `Option("missingkey=error")` plus a pre-check in `resolveParams`, so a missing `required` param fails before the template even runs.
- **The `{% raw %}` dance, compressed.** `preprocess_template_variables` (template_recipe.rs L15-90) extracts every `{{...}}`, filters out non-identifier expressions, and wraps the leftovers in `{% raw %}` so stray braces survive. We achieve the same with `rewriteTemplate` + `escapeBraces` in a single pass.
- **What we deliberately drop**: `extensions` (s05's job), `sub_recipes` (recipe chaining), `response` (structured-output JSON schema), `activities`/`author`/`retry`, and the post-parse `ensure_*` fixups that auto-inject platform extensions. Each is real and load-bearing upstream — kept out so the load→validate→render→build spine stays legible.
- **Settings consumption.** Upstream threads `goose_provider`/`goose_model`/`temperature`/`max_turns` into provider construction and the loop. Our `BuildAgent` reads `max_turns` (falling back to `DEFAULT_MAX_TURNS`) and records the rest; wiring the selected provider for real is `s_full`'s job.

**Read further**: start at `from_content` (mod.rs L323), see parse → unwrap → validate, then follow a `RecipeParameter` (mod.rs L197) into `render_recipe_content_with_params` (template_recipe.rs L92) to see strict rendering. That trace — recipe shape → render with s04's templating → settings drive the s01/s03 loop — is the real-source map for the final chapter.

---

**Next**: s10 is the last single-mechanism chapter. `s_full` wires every mechanism together into a runnable CLI agent — a recipe selects the model and seeds the prompt, the system prompt renders (s04), MCP extensions start (s05), a session is created (s08), and the streaming reply loop runs (s01 + s03) with routed, approved tool calls (s06 + s07) and compaction when full (s09).
