# s10 · Recipe system / Recipe 配方系统

> A **recipe** is a reusable, parameterized agent config. This chapter parses a
> recipe file into a `Recipe`, validates it, substitutes `{{ key }}` parameters
> (defaults + requirements) via `text/template`, and builds an `Agent` from its
> `Settings` — the declarative, file-driven way to launch an agent.
>
> **recipe**（配方）是可复用、可参数化的 agent 配置。本章把一个配方文件解析成 `Recipe`、
> 校验它、用 `text/template` 把 `{{ key }}` 参数（默认值 + 必填要求）代入，并从其
> `Settings` 构建出一个 `Agent`——这是声明式、文件驱动地启动 agent 的方式。

This is chapter 10 (the final mechanism chapter) of **learn-goose**, a Go
re-implementation of [block/goose](https://github.com/block/goose) one mechanism
at a time. Teaching target: `crates/goose/src/recipe/mod.rs` and
`recipe/template_recipe.rs`.

本章是 **learn-goose** 的第 10 章（最后一个机制章），逐个机制用 Go 复刻
[block/goose](https://github.com/block/goose)。教学目标：上游
`crates/goose/src/recipe/mod.rs` 与 `recipe/template_recipe.rs`。

> **YAML vs JSON.** Upstream recipes are **YAML** (parsed with `serde_yaml`). To
> keep this chapter stdlib-only, we parse the *same shape* via `encoding/json`.
> The struct fields, validation rules, and `{{ key }}` substitution semantics are
> identical; only the surface serialization differs.
>
> **YAML vs JSON。** 上游配方是 **YAML**（用 `serde_yaml` 解析）。为了让本章只依赖
> 标准库，我们用 `encoding/json` 解析*同样的结构*。结构体字段、校验规则、`{{ key }}`
> 代入语义都一致，只是表层序列化格式不同。

## What it does / 做什么

- `LoadRecipe(bytes)` parses + validates a recipe (title & description required;
  at least one of `instructions` / `prompt`; well-formed parameters). A typo'd
  field is a loud error (`DisallowUnknownFields`); a `{"recipe": {...}}` wrapper
  is unwrapped.
- `Recipe.Render(values)` resolves parameters (**caller value > default**;
  a missing `required` param is a `MissingParamError`) and substitutes
  `{{ key }}` into `prompt` and `instructions`.
- `RenderedRecipe.BuildAgent(provider, tools)` flows `Settings` into the agent:
  `max_turns` → `Agent.MaxTurns` (default `1000`), rendered instructions → system
  prompt, rendered prompt → the opening user turn.

- `LoadRecipe(bytes)` 解析 + 校验配方（title 与 description 必填；`instructions` /
  `prompt` 至少有一个；参数声明合法）。字段写错会报错（`DisallowUnknownFields`）；
  `{"recipe": {...}}` 外层包装会被解开。
- `Recipe.Render(values)` 解析参数（**调用方传值 > 默认值**；缺失的 `required` 参数
  抛 `MissingParamError`），并把 `{{ key }}` 代入 `prompt` 与 `instructions`。
- `RenderedRecipe.BuildAgent(provider, tools)` 把 `Settings` 注入 agent：
  `max_turns` → `Agent.MaxTurns`（默认 `1000`）、渲染后的 instructions → 系统提示词、
  渲染后的 prompt → 开场的用户回合。

## Files / 文件

| File | Role |
|------|------|
| `provider.go` | Canonical catalog types this chapter needs (message/content, `Provider`/`Tool`/`Agent`) **plus the `Recipe` family** (`Recipe`, `RecipeSettings`, `RecipeParameter`) |
| `recipe.go` | `LoadRecipe` / `Validate` / `Render` / `BuildAgent`, parameter resolution, and the `{{ key }}` → `text/template` rewrite — the chapter's core |
| `main.go` | CLI: load → validate → render → build (`-recipe`, `-set key=value`, `-run`) |
| `recipe_test.go` | 16 offline tests (no network) |
| `testdata/recipe.json` | A sample recipe (a "Topic Explainer" with one required + two optional params) |
| `testdata/expected.txt` | Golden report for the bundled recipe, rendered with `topic`/`level` set |

## Run it / 运行

```bash
cd agents/s10-recipe-system

# Load the bundled recipe; "topic" is required, so supply it (others have defaults):
go run . -set 'topic=the Go scheduler' -set level=intermediate

# Override several parameters:
go run . -set topic=Rust -set tone=playful -set level=expert

# Build the agent and run one offline (mock) turn:
go run . -run -set topic=goroutines

# A missing required parameter is a clear error:
go run .            # → error: missing required parameter(s): topic

# Tests — fully offline:
go test -v ./...
```

## The idea / 核心思想

Recipes decouple agent *behavior* from *application code*. The same recipe file
drives both the CLI and the desktop UI, and parameters turn one recipe into a
template for many tasks. Two non-obvious decisions are worth internalizing.
First, **parameters are typed and have requirements**: a `required` parameter
with no value (and no default) fails the render — the direct analogue of
minijinja's `UndefinedBehavior::Strict`, which errors on an undefined variable.
Second, **substitution and rendering reuse the s04 templating idea**: a recipe's
`{{ key }}` placeholders are exactly the system-prompt placeholders from s04,
applied to recipe parameters instead of live context. We translate upstream's
`{% raw %}` escaping of unparseable variables by escaping the gaps between valid
`{{ ident }}` placeholders, so a stray `{{not an ident}}` survives verbatim
instead of crashing the parser.

配方把 agent 的*行为*与*应用代码*解耦。同一个配方文件同时驱动 CLI 与桌面 UI，而参数
把一个配方变成可服务多种任务的模板。两个值得内化的非显然决策：第一，**参数是带类型、
带必填要求的**：一个 `required` 参数若没有值（也没有默认值）会让渲染失败——这正对应
minijinja 的 `UndefinedBehavior::Strict`，遇到未定义变量即报错。第二，**代入与渲染
复用了 s04 的模板思路**：配方里的 `{{ key }}` 占位符，正是 s04 系统提示词里的占位符，
只不过这里作用于配方参数而非实时上下文。我们把上游用 `{% raw %}` 转义"无法解析的变量"
这一手法，翻译成"对合法 `{{ ident }}` 占位符之间的空隙转义大括号"，于是像
`{{not an ident}}` 这样的散落写法会原样保留，而不会让解析器崩溃。

## Next / 下一章

s10 is the last single-mechanism chapter. `s_full` wires every mechanism together
into a runnable CLI agent: a recipe (this chapter) selects the model and seeds the
prompt → the system prompt is rendered (s04) → MCP extensions start (s05) and
tools are discovered → a session is created/loaded (s08) → the streaming reply
loop runs (s01 + s03) → tool calls are routed and approved (s06 + s07) → context
compacts when full (s09), all over the message/content types (s02).

s10 是最后一个单机制章。`s_full` 把所有机制串成一个可运行的 CLI agent：配方（本章）
选模型并给出开场 prompt → 渲染系统提示词（s04）→ 启动 MCP 扩展（s05）并发现工具 →
创建/加载会话（s08）→ 运行流式回合循环（s01 + s03）→ 路由并审批工具调用（s06 + s07）
→ 上下文满时压缩（s09），全部基于消息/内容类型（s02）。

## License / 许可

Teaching code, MIT. Upstream goose is Apache-2.0 (Copyright 2024 Block, Inc.);
the annotated excerpt in `upstream-readings/s10-recipe-system.rs` is used under
that license.
