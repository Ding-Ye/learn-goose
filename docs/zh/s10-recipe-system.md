---
title: "s10 · Recipe 配方系统"
chapter: 10
slug: s10-recipe-system
est_read_min: 12
---

# s10 · Recipe 配方系统

> 教什么：**recipe（配方）**——goose 声明式、可参数化的 agent 配置。它单独成章（且是最后一章），是因为它*组合*了前面的机制：一个配方文件选择模型（s03）、提供系统提示词并把参数代入其中（s04 的模板机制）、给会话开场（s01）——把"用代码配置 agent"变成"用文件描述 agent"。

---

## Problem / 问题

到 s09 为止，我们已经能手工搭一个 agent：选 provider（s03）、渲染系统提示词（s04）、接上工具（s05/s06）、跑循环（s01）。但这每一步都活在 Go 代码里。要为一个略有不同的任务启动同一个 agent——讲 *Rust* 而不是 *Go*、面向*专家*而不是*初学者*——你得改代码再重新编译。而且这份配置无法共享：队友、CLI、桌面 UI 各自都需要同一套配置，最好只表达一次，且谁都不必为它重新编译。

于是 agent 配置需要变成*数据*：一个文件，写明模型及其旋钮、带上指令和开场 prompt，并声明**带类型的参数**，由调用方在启动时填入。这引出本章回答的三个问题：哪些字段才构成一个合法的配方、带必填要求与默认值的参数如何解析并代入、以及一个解析好的配方如何变回一个可运行的 agent。

## Solution / 解决方案

配方是一个小文档——title、description、一对 `instructions`/`prompt`、可选的 `settings`，以及一组带类型的 `parameters`——它会被解析、校验、针对调用方传入的值渲染，最后构建成一个 `Agent`。心智模型是一条四段流水线：**load → validate → render → build**。

1. **校验是不变式，在 load 时检查一次。** `title` 与 `description` 必填，且 `instructions`/`prompt` 至少有一个——正是上游 `RecipeBuilder::build` 强制的规则。字段写错会报错，而非被悄悄丢弃。
2. **参数带类型、带必填要求。** 一个 `required` 参数若没有值也没有默认值，会让渲染失败。优先级是 调用方传值 > 声明的默认值；两者皆无的可选参数解析为空。这正对应 minijinja 的 `UndefinedBehavior::Strict`。
3. **渲染复用 s04 的模板机制。** 配方里的 `{{ key }}` 占位符，与 s04 放进系统提示词的占位符是同一套——这里作用于配方参数而非实时上下文。随后 Settings 流入 agent（`max_turns`、系统提示词、开场回合）。

## How It Works / 工作原理

```ascii-anim frames=2
┌──────────────────────────────────────────────────────────────┐
│  recipe.json ──LoadRecipe──► Recipe ──Validate──► ok           │
│                                 │                              │
│   values{topic,level} ─────────┤                              │
│                                 ▼                              │
│        resolveParams (传值 > 默认; 必填?) ─────────► params    │
│                                 │                              │
│        substitute {{key}} (text/template, strict) ──► prompt   │
│                                 │                              │
│                                 ▼                              │
│   RenderedRecipe ──BuildAgent(provider)──► Agent               │
│        Settings.max_turns ─► MaxTurns   instructions ─► System │
└──────────────────────────────────────────────────────────────┘
```

`Render` + `substitute` 的核心，节选自 [`agents/s10-recipe-system/recipe.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s10-recipe-system/recipe.go)：

```go
// Render 解析参数，并把它们代入 prompt + instructions。
func (r *Recipe) Render(values map[string]string) (*RenderedRecipe, error) {
	params, err := r.resolveParams(values) // 传值 > 默认; required 必须有值
	if err != nil {
		return nil, err // 若 required 参数无值，返回 *MissingParamError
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

// substitute 渲染某个字段里的 `{{ key }}` 占位符。缺失的 key 是硬错误
// （missingkey=error == minijinja 的 UndefinedBehavior::Strict）。
func substitute(content string, params map[string]string) (string, error) {
	if content == "" {
		return "", nil
	}
	rewritten := rewriteTemplate(content) // {{ id }} → action; 散落的大括号被转义
	tmpl, err := template.New("recipe").Option("missingkey=error").Parse(rewritten)
	if err != nil {
		return "", fmt.Errorf("recipe: invalid template: %w", err)
	}
	data := make(map[string]interface{}, len(params)) // 用 interface{} 让 missingkey 生效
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

**四个非显然之处**：

1. **必填要求与渲染是同一个特性的两半。** `resolveParams` 在模板运行*之前*判断哪些缺失；strict 渲染兜住任何漏网之鱼。只有其一都不完整——这正是 goose 把带类型参数与 `UndefinedBehavior::Strict` 配成一对的原因。
2. **`{{ key }}` 是配方作者面向的语法，不是 Go 的 `{{.Field}}`。** `rewriteTemplate` 把每个合法的 `{{ ident }}` 改写成 `{{index $ "ident"}}`，于是配方文件保留与上游（Jinja）完全相同的语法，而我们用标准库渲染。
3. **散落的大括号要存活，不能崩。** 散文里的 `{{not an ident}}` 不是占位符；我们对合法匹配之间的大括号做转义，让 `text/template` 把它当字面文本——与上游用 `{% raw %}` 包住无法解析的变量意图相同。
4. **`missingkey=error` 只对 `map[string]interface{}` 生效。** 我们把 `map[string]string` 的参数提升为 `interface{}` 值；若用 `string` 类型的 map，Go 会在 key 缺失时悄悄写入零值而非报错。

## What Changed (vs. s04) / 与 s04 的变化

s04 通过把一个嵌入式模板针对带类型的 `SystemPromptContext` 渲染，构建出一个*系统提示词*。s10 把它一般化：模板现在活在**文件**里（即配方），代入的值是**声明好的、带类型的参数**，而渲染结果不止喂给系统提示词，而是喂给整个 agent（模型、最大回合、开场 prompt）。

```diff
- // s04：把一个固定的、嵌入式模板针对实时上下文渲染。
- ctx := SystemPromptContext{Extensions: exts, GooseMode: mode, CurrentDateTime: now}
- system := renderTemplate("system.md", overrideDir, ctx)   // 行为在代码里

+ // s10：从文件加载行为；参数是声明好且带类型的。
+ recipe, _ := LoadRecipe(data)                  // title/description/参数 已校验
+ rendered, _ := recipe.Render(map[string]string{ // {{ key }} 严格代入
+     "topic": "the Go scheduler", "level": "intermediate",
+ })
+ agent := rendered.BuildAgent(provider, tools)  // Settings → MaxTurns, System, Prompt
```

语义上的转变：行为从*代码*搬到*文件*。s04 里模板被编进二进制、上下文每回合在 Go 里组装；s10 里整份配置——模型、指令、prompt，以及每次启动各异的参数——是一个非程序员也能写、能分享的文档，且同一个文件无差别地驱动 CLI 与 UI。

## Try It / 动手试一试

```bash
cd agents/s10-recipe-system

# 加载内置配方；"topic" 是必填，所以要传它（其余有默认值）。
go run . -set 'topic=the Go scheduler' -set level=intermediate

# 一次覆盖多个参数。
go run . -set topic=Rust -set tone=playful -set level=expert

# 构建 agent 并跑一个离线（mock）回合。
go run . -run -set topic=goroutines

# 缺失必填参数会给出清晰的错误（退出码 1）。
go run .

# 测试——完全离线，无网络。
go test -v ./...
```

期望输出形态（在固定的 `-set` 值下确定）：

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

去掉 `-set topic=...`，stderr 会打印 `error: missing required parameter(s): topic`。加上 `-run`，会出现一段 `--- mock turn ---`，里面是 mock provider 的回复。

## Upstream Source Reading / 上游源码阅读

在 goose 里配方类型活在 `crates/goose/src/recipe/mod.rs`，参数代入在 `recipe/template_recipe.rs`。goose 用 `serde_yaml` 反序列化 **YAML**、用 **minijinja**（一种 Jinja2 方言）渲染；我们用 `encoding/json` 解析*同样的结构*、用 Go `text/template` 渲染。流水线——解析 → 校验 → 解析参数 → strict-undefined 渲染——完全一致，只是两个引擎不同。下面节选的是我们 `substitute` 提炼自的渲染函数。（完整注解版，含 `Recipe` 结构体与 `from_content`，以及对照阅读地图：[`upstream-readings/s10-recipe-system.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s10-recipe-system.rs)。）

```upstream:crates/goose/src/recipe/template_recipe.rs#L92-L115
pub fn render_recipe_content_with_params(
    content: &str,
    params: &HashMap<String, String>,
) -> Result<String> {
    // 1. 归一化空引号，避免 minijinja 把 "" 转义成 "\"\"" 而破坏 YAML。
    let re = Regex::new(r#":\s*"""#).unwrap();
    let content_with_empty_quotes_replaced = re.replace_all(content, ": ''");

    // 2. 把*无法解析*的变量（如 `{{not an ident}}`）转成 raw 块，使其原样保留为
    //    字面文本。我们的 rewriteTemplate/escapeBraces 通过对合法 `{{ ident }}`
    //    匹配之间的大括号转义来达到同样效果。
    let content_with_safe_variables =
        preprocess_template_variables(&content_with_empty_quotes_replaced)?;

    // 3. 用 Strict undefined 渲染——缺失的参数是错误，而非空字符串。
    //    我们的 text/template 用 Option("missingkey=error") 提供同样保证。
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

**对照阅读要点**：

- **YAML vs JSON**：上游 `from_content`（mod.rs L323）先试 `serde_yaml`，若存在嵌套的 `recipe:` 键则解开它。我们用 `encoding/json` 解析 JSON，并以同样方式解开 `{"recipe": {...}}` 外层。字段集、默认值、校验都一致；只是序列化不同（这样选是为了让本章只依赖标准库）。
- **Strict undefined 是枢纽。** `UndefinedBehavior::Strict`（L108）正是带类型参数的*必填要求*存在的原因：未定义变量必须报错。我们用 `Option("missingkey=error")` 加上 `resolveParams` 里的预检查来对应——于是缺失的 `required` 参数在模板运行前就失败了。
- **`{% raw %}` 那一套，被压缩了。** `preprocess_template_variables`（template_recipe.rs L15-90）抽出每个 `{{...}}`、过滤掉非标识符表达式、把剩余的包进 `{% raw %}`，让散落的大括号存活。我们用 `rewriteTemplate` + `escapeBraces` 一趟完成同样的事。
- **我们刻意丢弃的**：`extensions`（s05 的职责）、`sub_recipes`（配方链）、`response`（结构化输出的 JSON schema）、`activities`/`author`/`retry`，以及解析后那些自动注入平台扩展的 `ensure_*` 修补。这些在上游都真实且承重——剔除它们只为让 load→validate→render→build 这条主干清晰可读。
- **Settings 的消费。** 上游把 `goose_provider`/`goose_model`/`temperature`/`max_turns` 穿进 provider 构造与循环。我们的 `BuildAgent` 读取 `max_turns`（缺省回落到 `DEFAULT_MAX_TURNS`）并记录其余；把所选 provider 真正接上是 `s_full` 的活。

**想读更多**：从 `from_content`（mod.rs L323）入手，看 解析 → 解包 → 校验，再跟着一个 `RecipeParameter`（mod.rs L197）进 `render_recipe_content_with_params`（template_recipe.rs L92）看 strict 渲染。这条线——配方结构 → 用 s04 的模板渲染 → settings 驱动 s01/s03 循环——就是最后一章的真实源码地图。

---

**下一节预告**：s10 是最后一个单机制章。`s_full` 把所有机制串成一个可运行的 CLI agent——配方选模型并给出开场 prompt、渲染系统提示词（s04）、启动 MCP 扩展（s05）、创建会话（s08）、运行流式回合循环（s01 + s03），并带上路由与审批的工具调用（s06 + s07）以及满则压缩（s09）。
