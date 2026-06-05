// Source: crates/goose/src/prompt_template.rs  +  crates/goose/src/agents/prompt_manager.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalinks:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/prompt_template.rs#L71-L112
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/prompt_manager.rs#L115-L196
//
// goose keeps the agent's *behavior* in a template, not in code. Two pieces make
// that work, and they map cleanly onto our two Go functions:
//
//   prompt_template.rs::render_template  ->  our renderTemplate (override file
//                                            precedence + registry check)
//   prompt_manager.rs::build             ->  our SystemPromptBuilder.Build
//                                            (sort extensions, render, append extras)
//
// The big substitution: goose uses minijinja (a Jinja2 dialect) and bakes the
// templates in with include_dir!. We use Go's text/template and //go:embed. The
// control flow — registry → user-override → built-in → render → fallback — is the
// same; only the template engine and the embedding macro differ.

// ============================================================================
// prompt_template.rs L71-112 — render_string + render_template
// ============================================================================

// >>> render_string compiles a template *string* and runs it. It is split out so
// >>> that a user-supplied override (a raw string, not a file) can reuse the exact
// >>> same render path as the built-in. Our renderString does the same split, for
// >>> the same reason (the override branch in Build() calls renderString directly).
pub fn render_string<T: Serialize>(
    template_str: &str,
    context: &T,
) -> Result<String, MiniJinjaError> {
    let mut env = Environment::new();
    // >>> trim_blocks / lstrip_blocks tidy the whitespace around {% %} tags. Go's
    // >>> text/template has no equivalent knobs, so we shape whitespace by hand in
    // >>> system.md.tmpl and TrimSpace the result. Same goal: a clean prompt.
    env.set_trim_blocks(true);
    env.set_lstrip_blocks(true);
    env.add_template("template", template_str)?;
    let tmpl = env.get_template("template")?;
    let ctx = MJValue::from_serialize(context);   // >>> serialize the context struct
    let rendered = tmpl.render(ctx)?;
    Ok(rendered.trim().to_string())               // >>> .trim() == our strings.TrimSpace
}

// >>> render_template is THE chapter. It resolves which template text to use, then
// >>> hands off to render_string. Three decisions, all mirrored in our Go:
pub fn render_template<T: Serialize>(name: &str, context: &T) -> Result<String, MiniJinjaError> {
    // >>> 1. REGISTRY CHECK. Only known names render. A typo is a loud error, not a
    // >>> silent empty prompt. Our templateRegistry map does this (one entry vs. ten).
    if !is_registered(name) {
        return Err(MiniJinjaError::new(
            minijinja::ErrorKind::TemplateNotFound,
            format!("Template '{}' is not registered", name),
        ));
    }

    // >>> 2. USER-OVERRIDE PRECEDENCE. If a file exists at <config>/prompts/<name>,
    // >>> the user's copy wins outright. This is how a user re-skins goose's whole
    // >>> personality without touching the binary. Our overrideDir + os.ReadFile is
    // >>> the same check; we additionally surface non-NotExist read errors.
    let user_path = user_prompts_dir().join(name);
    let template_str = if user_path.exists() {
        std::fs::read_to_string(&user_path).map_err(|e| {
            MiniJinjaError::new(
                minijinja::ErrorKind::InvalidOperation,
                format!("Failed to read user template: {}", e),
            )
        })?
    } else {
        // >>> 3. BUILT-IN FALLBACK. include_dir! baked the prompts/ dir into the
        // >>> binary at compile time; we pull the file out of it. Our //go:embed +
        // >>> embed.FS.ReadFile is the literal Go equivalent of these two lines.
        let file = CORE_PROMPTS_DIR.get_file(name).ok_or_else(|| {
            MiniJinjaError::new(
                minijinja::ErrorKind::TemplateNotFound,
                format!("Built-in template '{}' not found", name),
            )
        })?;
        String::from_utf8_lossy(file.contents()).to_string()
    };

    render_string(&template_str, context)
}

// ============================================================================
// prompt_manager.rs L115-196 — SystemPromptBuilder::build
// ============================================================================
//
// build() turns the accumulated builder state into the final prompt string.
// Our SystemPromptBuilder.Build is the trimmed Go version of exactly this.

pub fn build(self) -> String {
    let mut extensions_info = self.extensions_info;

    // >>> Frontend instructions ride along as a synthetic "frontend" extension so
    // >>> the template only has to know about one shape. We drop this nicety.
    if let Some(frontend_instructions) = self.frontend_instructions {
        extensions_info.push(ExtensionInfo::new("frontend", &frontend_instructions, false));
    }

    // >>> STABLE ORDERING. Sort extensions by name so the prompt is byte-identical
    // >>> across sessions — that is what lets the provider's PROMPT CACHE hit. Our
    // >>> Build() does the same sort.Slice. This is the single most easily-missed
    // >>> reason the code looks the way it does.
    extensions_info.sort_by(|a, b| a.name.cmp(&b.name));

    // >>> sanitize_unicode_tags strips invisible Unicode tag chars that could smuggle
    // >>> hidden instructions into the prompt (a prompt-injection defense). We OMIT
    // >>> this — a deliberate, documented simplification for the teaching version.
    let sanitized_extensions_info: Vec<ExtensionInfo> = extensions_info
        .into_iter()
        .map(|mut ext_info| {
            ext_info.instructions = sanitize_unicode_tags(&ext_info.instructions);
            ext_info
        })
        .collect();

    let goose_mode = self
        .goose_mode
        .unwrap_or_else(|| Config::global().get_goose_mode().unwrap_or_default());

    // >>> The too-many-tools nudge: keep the counts ONLY if they exceed a limit, so
    // >>> the template can stay dumb (just `if extension_tool_limits is defined`).
    // >>> We compute the same boolean (ToolLimitExceeded) in Go and pass it in.
    let extension_tool_limits = self
        .extension_tool_count
        .filter(|(extensions, tools)| *extensions > MAX_EXTENSIONS || *tools > MAX_TOOLS);

    let context = SystemPromptContext {
        extensions: sanitized_extensions_info,
        current_date_time: self.manager.current_date_timestamp.clone(),
        extension_tool_limits,
        goose_mode,
        is_autonomous: goose_mode == GooseMode::Auto,
        enable_subagents: self.subagents_enabled,
        max_extensions: MAX_EXTENSIONS,
        max_tools: MAX_TOOLS,
        code_execution_mode: self.code_execution_mode,
    };

    // >>> THE PRECEDENCE, again: an override string renders via render_string; the
    // >>> built-in renders via render_template("system.md", ...). Identical to the
    // >>> two branches in our Build().
    let base_prompt = if let Some(override_prompt) = &self.manager.system_prompt_override {
        let sanitized_override_prompt = sanitize_unicode_tags(override_prompt);
        prompt_template::render_string(&sanitized_override_prompt, &context)
    } else {
        prompt_template::render_template("system.md", &context)
    }
    // >>> FALLBACK. If rendering fails, return a one-line constant rather than crash
    // >>> the agent. A broken prompt is bad; a dead agent is worse. Our Build() does
    // >>> the same: on err we set base = the same fallback string.
    .unwrap_or_else(|_| {
        "You are a general-purpose AI agent called goose, created by Block".to_string()
    });

    let mut system_prompt_extras = self.manager.system_prompt_extras.clone();

    // >>> Hints and chat-mode notices are injected as extras here (elided). We keep
    // >>> only the generic keyed-extras mechanism (AddExtra) and the same join.
    // ... (hints + chat_mode insertion elided) ...

    if system_prompt_extras.is_empty() {
        base_prompt
    } else {
        // >>> Extras are appended under one header. We reproduce this format string
        // >>> verbatim: "{base}\n\n# Additional Instructions:\n\n{joined}".
        format!(
            "{}\n\n# Additional Instructions:\n\n{}",
            base_prompt,
            system_prompt_extras.into_values().collect::<Vec<_>>().join("\n\n")
        )
    }
}

// ============================================================================
// Reading map — follow these to see the surrounding machinery:
//
//   crates/goose/src/prompt_template.rs
//     L7            include_dir!("$CARGO_MANIFEST_DIR/src/prompts")  -> our //go:embed
//     L9-50    TEMPLATE_REGISTRY (10 templates)                      -> our templateRegistry
//     L71-83   render_string(template_str, ctx)                      -> our renderString
//     L85-112  render_template(name, ctx) [override precedence]      -> our renderTemplate (THIS FILE)
//     L114     get_template / save_template / reset_template         -> UI customization (not modeled)
//
//   crates/goose/src/agents/prompt_manager.rs
//     L19-20   MAX_EXTENSIONS = 5 / MAX_TOOLS = 50                   -> our MaxExtensions / MaxTools
//     L22-27   struct PromptManager (override + extras + date)       -> our PromptManager
//     L35-47   struct SystemPromptContext  #[derive(Serialize)]      -> our SystemPromptContext
//     L49-113  struct SystemPromptBuilder + with_* methods           -> our SystemPromptBuilder
//     L115-196 build()  [sort -> render -> append extras]            -> our Build() (THIS FILE)
//     L204-206 current_date_timestamp rounded to the hour           -> our NewPromptManager (cache stability)
//
//   crates/goose/src/prompts/system.md   the actual Jinja2 template -> our system.md.tmpl
//
// Start at render_template (prompt_template.rs L85), see the override→built-in
// fork, then read build() (prompt_manager.rs L115) to see who calls it and how the
// context is assembled. That trace is the real-source map for s04 — and s10 reuses
// render_string to substitute parameters into recipe templates.
// ============================================================================
