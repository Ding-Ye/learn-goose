package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"text/template"
)

// recipe.go — the s10 mechanism: a declarative, parameterized agent config.
//
// A recipe is a small document (title, description, an instructions/prompt
// pair, settings, and typed parameters). The lifecycle is:
//
//	bytes ──LoadRecipe──► Recipe ──Validate──► ok
//	                          │
//	                          ├─Render(values)──► resolved prompt/instructions
//	                          └─BuildAgent(provider)──► *Agent (Settings → MaxTurns…)
//
// Upstream parses YAML (serde_yaml) in recipe/mod.rs::from_content and renders
// with minijinja in recipe/template_recipe.rs. To stay stdlib-only we parse the
// *same shape* via encoding/json and substitute with text/template. The control
// flow — parse → validate → resolve params (defaults + requirements) → render —
// is identical; only the two engines differ.

// ---------------------------------------------------------------------------
// Load
// ---------------------------------------------------------------------------

// LoadRecipe parses recipe bytes (JSON in this stdlib-only chapter; YAML
// upstream) into a Recipe and validates it. It mirrors
// recipe/mod.rs::from_content, which also validates after deserializing.
//
// Like upstream, a top-level `{"recipe": {...}}` wrapper is unwrapped so a
// recipe can be embedded in a larger document.
func LoadRecipe(data []byte) (*Recipe, error) {
	// Peek for the optional nested {"recipe": {...}} envelope.
	var envelope struct {
		Recipe *json.RawMessage `json:"recipe"`
	}
	body := data
	if err := json.Unmarshal(data, &envelope); err == nil && envelope.Recipe != nil {
		body = *envelope.Recipe
	}

	var r Recipe
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields() // a typo'd field is a loud error, not a silent drop
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("parse recipe: %w", err)
	}
	if r.Version == "" {
		r.Version = "1.0.0" // recipe/mod.rs::default_version
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

// LoadRecipeFile reads and parses a recipe from disk.
func LoadRecipeFile(path string) (*Recipe, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read recipe %s: %w", path, err)
	}
	return LoadRecipe(data)
}

// ---------------------------------------------------------------------------
// Validate
// ---------------------------------------------------------------------------

// Validate enforces the recipe invariants from recipe/mod.rs::RecipeBuilder.build:
// title and description are required, and at least one of instructions or prompt
// must be set. We additionally validate parameter declarations are well-formed.
func (r *Recipe) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return fmt.Errorf("recipe: title is required")
	}
	if strings.TrimSpace(r.Description) == "" {
		return fmt.Errorf("recipe: description is required")
	}
	if r.Instructions == "" && r.Prompt == "" {
		return fmt.Errorf("recipe: at least one of 'prompt' or 'instructions' is required")
	}
	seen := map[string]bool{}
	for i, p := range r.Parameters {
		if p.Key == "" {
			return fmt.Errorf("recipe: parameter #%d has an empty key", i)
		}
		if seen[p.Key] {
			return fmt.Errorf("recipe: duplicate parameter key %q", p.Key)
		}
		seen[p.Key] = true
		switch p.Requirement {
		case RequirementRequired, RequirementOptional, RequirementUserPrompt, "":
		default:
			return fmt.Errorf("recipe: parameter %q has invalid requirement %q", p.Key, p.Requirement)
		}
		// File params must not carry a default (importing a sensitive file by
		// default is a footgun; see recipe/mod.rs L181-183).
		if p.InputType == InputTypeFile && p.Default != "" {
			return fmt.Errorf("recipe: file parameter %q must not have a default", p.Key)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Parameter resolution
// ---------------------------------------------------------------------------

// MissingParamError reports required parameters that the caller did not supply
// and that have no default. It mirrors the failure upstream surfaces when
// minijinja renders with UndefinedBehavior::Strict and a variable is absent.
type MissingParamError struct{ Keys []string }

func (e *MissingParamError) Error() string {
	return fmt.Sprintf("recipe: missing required parameter(s): %s", strings.Join(e.Keys, ", "))
}

// resolveParams merges declared defaults with caller-supplied values and checks
// that every `required` parameter ends up with a value. The result is the
// substitution map handed to the template engine.
//
// Precedence: caller value > declared default. A required param with neither is
// an error; an optional param with neither resolves to "" (so `{{ key }}`
// renders empty, matching the upstream "empty parameter" test).
func (r *Recipe) resolveParams(values map[string]string) (map[string]string, error) {
	resolved := map[string]string{}
	var missing []string

	for _, p := range r.Parameters {
		val, supplied := values[p.Key]
		switch {
		case supplied:
			resolved[p.Key] = val
		case p.Default != "":
			resolved[p.Key] = p.Default
		case p.Requirement == RequirementRequired:
			missing = append(missing, p.Key)
		default:
			resolved[p.Key] = "" // optional / user_prompt with no value → empty
		}
	}
	// Allow callers to pass values for keys not declared as parameters (e.g.
	// the built-in recipe_dir); upstream threads these through verbatim.
	for k, v := range values {
		if _, ok := resolved[k]; !ok {
			resolved[k] = v
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, &MissingParamError{Keys: missing}
	}
	return resolved, nil
}

// ---------------------------------------------------------------------------
// Render
// ---------------------------------------------------------------------------

// jinjaVar matches the recipe-author-facing `{{ key }}` syntax (bare
// identifier, optional surrounding spaces) that upstream's minijinja templates
// use. We rewrite each into Go text/template's `{{index $ "key"}}` form so the
// *recipe files* keep the exact upstream surface syntax while we render with the
// stdlib. Matches recipe/template_recipe.rs's "valid var" rule (L32):
// alphanumeric + underscore only.
var jinjaVar = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\}\}`)

// rewriteTemplate converts the recipe-author `{{ ident }}` syntax into Go
// text/template actions, while escaping every *other* brace so stray `{{`/`}}`
// (and any non-identifier expression) survive as literal text rather than
// tripping the template parser. Upstream achieves the same with a `{% raw %}`
// pass; we do it by escaping the gaps between valid placeholders.
func rewriteTemplate(content string) string {
	var b strings.Builder
	last := 0
	for _, loc := range jinjaVar.FindAllStringSubmatchIndex(content, -1) {
		// loc: [matchStart, matchEnd, group1Start, group1End]
		b.WriteString(escapeBraces(content[last:loc[0]]))
		key := content[loc[2]:loc[3]]
		b.WriteString(`{{index $ "`)
		b.WriteString(key)
		b.WriteString(`"}}`)
		last = loc[1]
	}
	b.WriteString(escapeBraces(content[last:]))
	return b.String()
}

// braceRun matches a literal `{{` or `}}` so escapeBraces can replace both in a
// single pass (a two-pass ReplaceAll would re-match the braces it just emitted).
var braceRun = regexp.MustCompile(`\{\{|\}\}`)

// escapeBraces makes stray `{{` / `}}` literal for text/template via its
// {{"..."}} string-literal escape.
func escapeBraces(s string) string {
	return braceRun.ReplaceAllStringFunc(s, func(m string) string {
		return `{{"` + m + `"}}`
	})
}

// substitute renders one field's `{{ key }}` placeholders against params. It is
// the stdlib analogue of render_recipe_content_with_params
// (recipe/template_recipe.rs L92). Missing keys are a hard error
// (missingkey=error == minijinja's UndefinedBehavior::Strict).
func substitute(content string, params map[string]string) (string, error) {
	if content == "" {
		return "", nil
	}
	// Rewrite valid `{{ ident }}` placeholders to text/template actions, and
	// leave everything else literal. Any *other* `{{ ... }}` (e.g. a spaced
	// expression like `{{not an ident}}`) is escaped so the engine treats it as
	// plain text — the same intent as upstream's `{% raw %}` wrapping of
	// unparseable variables (template_recipe.rs L67-90).
	rewritten := rewriteTemplate(content)

	tmpl, err := template.New("recipe").Option("missingkey=error").Parse(rewritten)
	if err != nil {
		return "", fmt.Errorf("recipe: invalid template: %w", err)
	}
	// Promote params to interface{} values so missingkey=error fires on absent
	// keys (it only triggers for map[string]interface{}).
	data := make(map[string]interface{}, len(params))
	for k, v := range params {
		data[k] = v
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("recipe: failed to render: %w", err)
	}
	return buf.String(), nil
}

// RenderedRecipe is the recipe after parameter substitution: the same document
// with `{{ key }}` placeholders in prompt/instructions resolved.
type RenderedRecipe struct {
	Recipe       *Recipe
	Prompt       string
	Instructions string
}

// Render resolves parameters and substitutes them into the prompt and
// instructions. It is the s10 counterpart to s04's renderTemplate, reused here
// for recipe parameters instead of system-prompt context.
func (r *Recipe) Render(values map[string]string) (*RenderedRecipe, error) {
	params, err := r.resolveParams(values)
	if err != nil {
		return nil, err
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

// ---------------------------------------------------------------------------
// BuildAgent
// ---------------------------------------------------------------------------

// DefaultMaxTurns mirrors agent.rs L67 DEFAULT_MAX_TURNS — the cap when a recipe
// leaves max_turns unset.
const DefaultMaxTurns = 1000

// BuildAgent assembles a runnable *Agent from a (rendered) recipe and a
// provider. Settings flow in: max_turns → Agent.MaxTurns (falling back to the
// default), the rendered instructions become the system prompt, and the
// rendered prompt seeds the first conversation turn.
//
// goose_provider / goose_model in Settings select the backend upstream; here the
// provider is injected (so tests stay offline), and the recorded names are left
// for a fuller integration chapter to honor.
func (rr *RenderedRecipe) BuildAgent(p Provider, tools map[string]Tool) *Agent {
	maxTurns := DefaultMaxTurns
	if s := rr.Recipe.Settings; s != nil && s.MaxTurns > 0 {
		maxTurns = s.MaxTurns
	}
	if tools == nil {
		tools = map[string]Tool{}
	}
	return &Agent{
		Provider: p,
		Tools:    tools,
		System:   rr.Instructions,
		MaxTurns: maxTurns,
		Prompt:   rr.Prompt,
	}
}

// OpeningMessage turns the rendered prompt into the conversation's first user
// turn (empty prompt → no opening message, matching recipes that ship only
// instructions).
func (rr *RenderedRecipe) OpeningMessage() (Message, bool) {
	if strings.TrimSpace(rr.Prompt) == "" {
		return Message{}, false
	}
	return UserText(rr.Prompt), true
}

// ---------------------------------------------------------------------------
// mockProvider — a tiny offline Provider so `BuildAgent` / the demo are runnable
// without a network. (Earlier chapters carry the streaming version; s10 only
// needs Complete to echo that the agent is wired.)
// ---------------------------------------------------------------------------

type mockProvider struct{ reply string }

func (m *mockProvider) Name() string { return "mock" }

func (m *mockProvider) Complete(_ context.Context, _ string, _ []Message, _ []ToolSchema) (Message, Usage, error) {
	return Message{Role: RoleAssistant, Content: []Content{TextContent(m.reply)}},
		Usage{InputTokens: 1, OutputTokens: 1}, nil
}

func (m *mockProvider) StreamChat(_ context.Context, _ string, _ []Message, _ []ToolSchema) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk, 2)
	ch <- StreamChunk{Type: "text", Text: m.reply}
	ch <- StreamChunk{Type: "done", Usage: &Usage{InputTokens: 1, OutputTokens: 1}}
	close(ch)
	return ch, nil
}
