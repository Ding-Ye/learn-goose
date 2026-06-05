// Source: crates/goose/src/recipe/mod.rs  +  crates/goose/src/recipe/template_recipe.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalinks:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/recipe/mod.rs#L42-L117
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/recipe/mod.rs#L197-L207
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/recipe/template_recipe.rs#L92-L115
//
// A recipe is a declarative, parameterized agent config. Two upstream pieces
// make it work, and they map onto our two Go functions:
//
//   recipe/mod.rs::from_content                 ->  our LoadRecipe (parse + validate)
//   template_recipe.rs::render_recipe_..params  ->  our Recipe.Render (substitute {{key}})
//
// The big substitution: goose deserializes YAML with serde_yaml and renders with
// minijinja (a Jinja2 dialect). We parse the SAME shape with encoding/json and
// render with Go text/template. The pipeline — parse → validate → resolve params
// → render with strict-undefined — is identical; only the two engines differ.

// ============================================================================
// recipe/mod.rs L42-117 — the Recipe shape (Recipe / Settings / Response)
// ============================================================================

#[derive(Serialize, Deserialize, Debug, Clone, ToSchema)]
pub struct Recipe {
    // >>> Required. `version` has a serde default ("1.0.0") so old files still
    // >>> load; our LoadRecipe fills the same default when the field is absent.
    #[serde(default = "default_version")]
    pub version: String, // file-format version, semver

    pub title: String,       // >>> required — RecipeBuilder::build errors without it
    pub description: String, // >>> required — likewise

    // >>> Optional, but at least one of instructions/prompt must be set (enforced
    // >>> in build(), L414). `instructions` shapes the system prompt; `prompt`
    // >>> seeds the first user turn. Our Validate() reproduces this exact rule.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub instructions: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub prompt: Option<String>,

    // >>> Extensions to enable (s05). We omit this whole field — extension wiring
    // >>> is s05/s_full's job; s10 stays focused on parse/validate/render.
    #[serde(skip_serializing_if = "Option::is_none", default,
            deserialize_with = "recipe_extension_adapter::deserialize_recipe_extensions")]
    pub extensions: Option<Vec<ExtensionConfig>>,

    #[serde(skip_serializing_if = "Option::is_none")]
    pub settings: Option<Settings>, // >>> provider/model/temperature/max_turns

    #[serde(skip_serializing_if = "Option::is_none")]
    pub parameters: Option<Vec<RecipeParameter>>, // >>> the {{key}} substitutions

    // >>> Fields we deliberately drop for the mini: activities (UI pills), author,
    // >>> response (structured-output JSON schema), sub_recipes (recipe chaining),
    // >>> retry. Each is real upstream; none is load-bearing for the core idea.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub response: Option<Response>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub sub_recipes: Option<Vec<SubRecipe>>,
}

#[derive(Serialize, Deserialize, Debug, Clone, ToSchema)]
pub struct Settings {
    // >>> All optional — a recipe may pin some knobs and leave the rest to config.
    // >>> Our BuildAgent reads max_turns (falling back to DEFAULT_MAX_TURNS) and
    // >>> records provider/model for a fuller integration chapter to honor.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub goose_provider: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub goose_model: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub temperature: Option<f32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub max_turns: Option<usize>,
}

// ============================================================================
// recipe/mod.rs L197-207 — a typed, requirement-tagged parameter
// ============================================================================

#[derive(Serialize, Deserialize, Debug, Clone, ToSchema)]
pub struct RecipeParameter {
    pub key: String,                            // >>> the {{ key }} name
    pub input_type: RecipeParameterInputType,   // >>> String|Number|Boolean|Date|File|Select
    pub requirement: RecipeParameterRequirement, // >>> Required|Optional|UserPrompt
    pub description: String,
    // >>> A default makes the param optional in practice. File params forbid a
    // >>> default (L181-183) so a recipe can't silently import a sensitive file;
    // >>> our Validate() enforces the same guard.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub default: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub options: Option<Vec<String>>, // >>> only used by Select; we omit it
}

// ============================================================================
// recipe/mod.rs L323-341 — from_content: parse (YAML), unwrap, then validate
// ============================================================================

pub fn from_content(content: &str) -> Result<Self> {
    // >>> Try YAML; if the doc nests the recipe under a top-level `recipe:` key,
    // >>> deserialize that inner value. Our LoadRecipe does the same unwrap for
    // >>> a {"recipe": {...}} JSON envelope.
    let mut recipe: Recipe = match serde_yaml::from_str::<serde_yaml::Value>(content) {
        Ok(yaml_value) => {
            if let Some(nested_recipe) = yaml_value.get("recipe") {
                serde_yaml::from_value(nested_recipe.clone())?
            } else {
                serde_yaml::from_str(content)?
            }
        }
        Err(_) => serde_yaml::from_str(content)?,
    };
    // >>> Post-parse fixups (auto-inject platform extensions). We skip these —
    // >>> they belong to the extension layer (s05), not the recipe core.
    recipe.ensure_analyze_for_developer();
    recipe.ensure_summon_for_subrecipes();
    Ok(recipe)
}

// ============================================================================
// recipe/template_recipe.rs L92-115 — render {{ key }} with strict undefined
// ============================================================================

pub fn render_recipe_content_with_params(
    content: &str,
    params: &HashMap<String, String>,
) -> Result<String> {
    // >>> 1. Normalize empty quotes so minijinja doesn't escape "" and break YAML.
    // >>>    A YAML-specific wrinkle; our JSON path doesn't need it.
    let re = Regex::new(r#":\s*"""#).unwrap();
    let content_with_empty_quotes_replaced = re.replace_all(content, ": ''");

    // >>> 2. Convert *unparseable* variables (e.g. `{{not an ident}}`) into raw
    // >>>    blocks so they survive as literal text. We do the equivalent by
    // >>>    escaping the braces in the gaps between valid `{{ ident }}` matches.
    let content_with_safe_variables =
        preprocess_template_variables(&content_with_empty_quotes_replaced)?;

    // >>> 3. Render with UndefinedBehavior::Strict — a missing param is an ERROR,
    // >>>    not an empty string. Our text/template uses Option("missingkey=error")
    // >>>    for the same guarantee; required-param checking happens before this.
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

// ============================================================================
// Reading map  — how these pieces connect, and where to go next
// ============================================================================
//
// 1. START at recipe/mod.rs::from_content (L323). See parse → unwrap → validate.
//    The validation lives in RecipeBuilder::build (L410-433): title, description,
//    and "at least one of prompt/instructions". Our Validate() mirrors it.
//
// 2. FOLLOW a parameter from RecipeParameter (L197) into
//    template_recipe.rs::render_recipe_content_with_params (L92). The key insight
//    is UndefinedBehavior::Strict (L108): an undefined variable is an error. That
//    is why parameter *requirements* and rendering are two halves of one feature.
//
// 3. NOTE the preprocessing (template_recipe.rs L15-90): extract_template_variables,
//    filter_complex_variables, filter_unparseable_variables, then wrap the leftovers
//    in {% raw %}. This is the robustness layer that lets recipe prose contain
//    stray braces. We compress all of it into rewriteTemplate/escapeBraces.
//
// 4. THEN read where Settings is consumed: the CLI/agent reads goose_provider /
//    goose_model / temperature / max_turns to construct the provider and the loop.
//    In our repo that consumption is BuildAgent (recipe.go) — and s_full wires the
//    selected provider for real.
//
// This trace — Recipe shape (s10) → render with s04's templating → settings drive
// the s01/s03 loop — is the real-source map for the final chapter.
