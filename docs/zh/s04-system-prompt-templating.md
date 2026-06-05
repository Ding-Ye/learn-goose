---
title: "s04 · 系统提示词模板渲染"
chapter: 04
slug: s04-system-prompt-templating
est_read_min: 10
---

# s04 · 系统提示词模板渲染

> 教什么：**提示词层**——goose 如何把系统提示词从一个模板针对实时上下文渲染出来，并允许用户覆盖它。它单独成章，是因为 provider（s03）收到的那个 `system` 字符串本身就是一个被构建出来的产物，而"行为从哪里来"与"循环怎么跑"同等重要。

---

## Problem / 问题

s03 给了我们一个 `Provider`：接收一个 `system` 字符串，流式返回回复。s01 把那个字符串写死了（或者干脆留空）。但在真实 agent 里，系统提示词几乎承载了全部行为：人设、回复规则、*当前活跃*扩展的清单及用法、今天的日期、运行模式。这些没一样是静态的——扩展在回合之间来来去去，日期在变，模式按会话而定。把它们烤进 Go 字符串字面量，意味着改一个措辞就要重新编译，且用户无从定制。

所以提示词必须是*数据*，每回合重新渲染。这引出本章要回答的三个问题：模板文本从哪来（用户自带一份时谁胜出），实时上下文如何被代入，以及如何让输出足够稳定，使 provider 的提示词缓存跨会话仍能命中？

## Solution / 解决方案

系统提示词由一个模板针对带类型的上下文结构体渲染而成。模板**嵌入在二进制里**（所以行为随代码一起发布），但**用户文件可覆盖它**（所以行为由用户掌控）。一个 `PromptManager` 持有持久配置（可选的覆盖、带 key 的额外指令、一个钉死的日期）；一个按次构建的 `Builder` 累积本回合的输入（扩展、模式、工具计数）并渲染。

1. **优先级：用户文件 → 嵌入式内置。** `renderTemplate` 先查覆盖目录；只有当那里没有文件时，才回退到 `//go:embed` 进来的模板。无论走哪条，*相同*的上下文都填充*相同*的占位符。
2. **模板逻辑保持愚笨。** 诸如"工具是不是太多了？"这类比较在 Go 里算好，作为布尔值传进去。模板只做分支和插值——绝不做算术。
3. **稳定排序以命中缓存。** 渲染前扩展按名字排序，使提示词跨会话逐字一致，从而命中 provider 的提示词缓存。日期在构造时钉死（上游精确到小时），出于同一原因。

## How It Works / 工作原理

```ascii-anim frames=2
┌────────────────────────────────────────────────────────────────┐
│  PromptManager (override? extras{} date)                        │
│        │  .Builder()                                            │
│        ▼                                                        │
│  Builder ── WithExtension / WithGooseMode / WithToolCounts      │
│        │  .Build()                                              │
│        ▼                                                        │
│   排序扩展 ─► SystemPromptContext ─► renderTemplate             │
│                                          │                      │
│              override dir/system.md ?  ──┤ 有 ─► 用户文件       │
│                                          │ 无 ─► //go:embed     │
│                                          ▼                      │
│                  text/template ─► trim ─► + extras ─► system    │
└────────────────────────────────────────────────────────────────┘
```

`renderTemplate` 的核心，节选自 [`agents/s04-system-prompt-templating/prompt.go`](https://github.com/Ding-Ye/learn-goose/blob/main/agents/s04-system-prompt-templating/prompt.go)：

```go
func renderTemplate(name, overrideDir string, ctx SystemPromptContext) (string, error) {
	if _, ok := templateRegistry[name]; !ok {
		return "", fmt.Errorf("template %q is not registered", name)
	}

	var raw string
	if overrideDir != "" {
		overridePath := filepath.Join(overrideDir, name)
		if b, err := os.ReadFile(overridePath); err == nil {
			raw = string(b) // 用户覆盖胜出
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("read override %s: %w", overridePath, err)
		}
	}
	if raw == "" {
		b, err := systemTemplate.ReadFile(name + ".tmpl") // //go:embed 回退
		if err != nil {
			return "", fmt.Errorf("built-in template %q not found: %w", name, err)
		}
		raw = string(b)
	}
	return renderString(name, raw, ctx)
}
```

**4 个非显然之处**：

1. **只有"文件不存在"才回退；真正的读错误会被暴露。** 权限错误，或本该是文件的地方却是个目录，这是值得上报的 bug，而非悄悄回退到内置。
2. **`renderString` 是故意拆出来的。** 以原始字符串（而非文件）形式提供的整体覆盖，复用完全相同的渲染路径——这正是 goose 把 `render_string` 与 `render_template` 分开的原因。
3. **`missingkey=error` 让笔误大声报错。** 写错的 `{{.Fild}}` 会让渲染失败，而不是把 `<no value>` 写进模型的指令里。随后 Build 会降级为一行 fallback 常量，而非崩溃。
4. **注册表是护栏，不是记账。** 拒绝未注册的名字，把"悄悄产出空提示词"（一个微妙而昂贵的 bug）变成一个立即的错误。

## What Changed (vs. s03) / 与 s03 的变化

s03 引入了 `Provider.StreamChat(ctx, system, msgs, tools)` 签名——它*消费*一个 `system` 字符串。s04 加上*产出*那个字符串的层。s03 里什么都不变；本章嵌在它前面。概念上：

```diff
  // s03：provider 收到一个系统提示词——但谁来构建它？
  func (a *Agent) turn(ctx context.Context) {
-     system := a.System            // s01/s03：一个静态字段，常常是 ""
+     system := a.Prompts.Builder() // s04：每回合重新渲染
+         .WithExtensions(a.activeExtensions()...)
+         .WithGooseMode(a.mode)
+         .Build()
      stream, _ := a.Provider.StreamChat(ctx, system, a.messages, a.tools)
      // ... 排空 stream（s03）...
  }
```

语义上的转变：行为从代码里搬到了被渲染的模板里。agent 循环不再携带一个冻结的 `System` 字段——它每回合都向 `PromptManager` 要一份新提示词，于是指令反映的是*这一回合*的扩展、日期与模式。s05 会让 `activeExtensions()` 落地（工具从 MCP 子进程发现）；这里我们手动传入 `ExtensionInfo`。

## Try It / 动手试一试

```bash
cd agents/s04-system-prompt-templating

# 内置提示词，无扩展。头部走 stderr，提示词走 stdout。
go run . -fixed-date

# 注入一个扩展并切换运行模式。
go run . -ext filesystem -mode chat -fixed-date

# 用户覆盖文件存在时胜出（仍针对上下文渲染）。
mkdir -p myprompts && echo 'MY PROMPT for {{.GooseMode}} at {{.CurrentDateTime}}' > myprompts/system.md
go run . -override-dir ./myprompts -fixed-date

# 测试——完全离线，无网络。
go test -v ./...
```

期望输出形态（带 `-fixed-date` 时逐字稳定）：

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

加上 `-ext filesystem`，`No extensions are defined` 那行会被一个 `## filesystem` 小节替换；加上 `-many-tools`，会出现一个 `# Suggestion` 块。

## Upstream Source Reading / 上游源码阅读

在 goose 里，渲染器位于 `crates/goose/src/prompt_template.rs`，builder 位于 `agents/prompt_manager.rs`。goose 用 **minijinja**（Jinja2 方言），模板经由 `include_dir!` 烤进二进制；我们用 Go 的 `text/template` 配 `//go:embed`。控制流完全一致：注册表检查 → 用户覆盖 → 内置 → 渲染 → fallback。下面的节选是 `render_template`——我们 `renderTemplate` 提炼出的覆盖优先级核心。（完整注解版含 `build()` 与阅读地图：[`upstream-readings/s04-system-prompt-templating.rs`](https://github.com/Ding-Ye/learn-goose/blob/main/upstream-readings/s04-system-prompt-templating.rs)。）

```upstream:crates/goose/src/prompt_template.rs#L85-L112
pub fn render_template<T: Serialize>(name: &str, context: &T) -> Result<String, MiniJinjaError> {
    // 1. 注册表检查——只有已知名字才渲染；笔误会大声报错。
    if !is_registered(name) {
        return Err(MiniJinjaError::new(
            minijinja::ErrorKind::TemplateNotFound,
            format!("Template '{}' is not registered", name),
        ));
    }

    // 2. 用户覆盖优先级——<config>/prompts/<name> 处的文件直接胜出。
    let user_path = user_prompts_dir().join(name);
    let template_str = if user_path.exists() {
        std::fs::read_to_string(&user_path).map_err(|e| {
            MiniJinjaError::new(
                minijinja::ErrorKind::InvalidOperation,
                format!("Failed to read user template: {}", e),
            )
        })?
    } else {
        // 3. 内置回退——取出 include_dir! 烤进来的文件（== //go:embed）。
        let file = CORE_PROMPTS_DIR.get_file(name).ok_or_else(|| {
            MiniJinjaError::new(
                minijinja::ErrorKind::TemplateNotFound,
                format!("Built-in template '{}' not found", name),
            )
        })?;
        String::from_utf8_lossy(file.contents()).to_string()
    };

    render_string(&template_str, context) // 共享渲染路径（覆盖或内置）
}
```

**对照阅读要点**：

- **模板引擎**：minijinja（`{% if %}`、`{% for %}`、`{{ }}`）vs Go `text/template`（`{{if}}`、`{{range}}`、`{{.Field}}`）。goose 用 `set_trim_blocks` / `set_lstrip_blocks` 调空白；Go 没有这类旋钮，所以我们在 `system.md.tmpl` 里手工塑形空白，并对结果 `TrimSpace`。
- **嵌入**：`include_dir!("$CARGO_MANIFEST_DIR/src/prompts")`（prompt_template.rs L7）把整个目录烤进二进制；我们的 `//go:embed system.md.tmpl` + `embed.FS` 是其直接的 Go 等价物。
- **我们忠实照搬的稳定排序。** `extensions_info.sort_by(|a, b| a.name.cmp(&b.name))`（prompt_manager.rs L127）→ 我们的 `sort.Slice`。它存在纯粹是为了让提示词跨会话逐字一致、命中 provider 的提示词缓存——这是代码长这样最容易被忽视的原因。
- **fallback 是刻意的。** goose 的 `build()` 把渲染包在 `unwrap_or_else(|_| "You are a general-purpose AI agent called goose, created by Block")`（prompt_manager.rs L163-165）里；我们照搬这个常量。模板坏掉必须降级，绝不能让 agent 崩溃。
- **我们刻意丢弃的**：`sanitize_unicode_tags`（一种剥除隐形 Unicode tag 字符的提示注入防御）、hints / 子目录追踪、frontend 指令注入，以及 `get_template`/`save_template` 这套 UI 定制面。每一项在上游都真实且承重——拿掉以让"优先级与渲染"这根脊柱保持清晰。

**想读更多**：从 `render_template`（prompt_template.rs L85）入手，看清覆盖→内置的分叉，再读 `build()`（prompt_manager.rs L115）看谁组装上下文并调用它。这条线就是 s04 的真实代码地图——而 s10 复用 `render_string` 把参数代入 recipe 模板。

---

**下一节预告**：s05 让本节注入的 `ExtensionInfo` 简介*变真*——每个工具都成为通过 stdio JSON-RPC 通信的 MCP 服务器，活跃扩展清单从这些子进程实时发现，而非手动传入。
