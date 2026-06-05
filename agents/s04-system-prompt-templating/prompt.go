package main

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"
	"time"
)

// systemTemplate is the built-in system prompt, baked into the binary at compile
// time. This is the Go analogue of goose embedding crates/goose/src/prompts/ via
// include_dir! (prompt_template.rs L7). The agent's *personality and rules* live
// in this file, not in code — that is the whole point of the prompt layer: you
// can change behavior without recompiling, and a user can override it entirely.
//
//go:embed system.md.tmpl
var systemTemplate embed.FS

// templateRegistry mirrors goose's TEMPLATE_REGISTRY (prompt_template.rs L9-50):
// only a known set of template names may be rendered. Asking for an unregistered
// name is an error, not a silent miss — it stops a typo from quietly producing an
// empty prompt. We keep one entry; goose ships ten (system, compaction, recipe…).
var templateRegistry = map[string]string{
	"system.md": "Main system prompt that defines goose's personality and behavior",
}

// MaxExtensions / MaxTools mirror goose's constants (prompt_manager.rs L19-20).
// Past these counts the prompt nudges the user to trim extensions, because too
// many tools degrade the model's tool-selection accuracy.
const (
	MaxExtensions = 5
	MaxTools      = 50
)

// ExtensionInfo is the per-extension blurb injected into the prompt: its name,
// its usage instructions, and whether it exposes resources. Mirrors goose's
// ExtensionInfo (crates/goose/src/agents/extension.rs). In s05 these come from
// live MCP servers; here we pass them in directly.
type ExtensionInfo struct {
	Name         string
	Instructions string
	HasResources bool
}

// SystemPromptContext is the data the template renders against — the typed bridge
// between Go and the template. Every `{{.Field}}` in system.md.tmpl reads one of
// these. goose's equivalent is the #[derive(Serialize)] SystemPromptContext
// struct (prompt_manager.rs L35-47); the field set is trimmed to this chapter.
type SystemPromptContext struct {
	Extensions      []ExtensionInfo
	CurrentDateTime string
	GooseMode       string

	// ToolLimitExceeded gates the "# Suggestion" block. We compute it once in Go
	// rather than expressing the > comparison in the template — keeping template
	// logic dumb is deliberate (see the doc's non-obvious points).
	ToolLimitExceeded bool
	ExtensionCount    int
	ToolCount         int
	MaxExtensions     int
	MaxTools          int
}

// renderTemplate renders a registered template by name, honoring the
// user-override file precedence. This is the heart of the chapter and the direct
// distillation of goose's render_template (prompt_template.rs L85-112):
//
//  1. reject unregistered names (no silent empty prompts);
//  2. if the user dropped a file at <overrideDir>/<name>, that wins — the user
//     fully owns their prompt;
//  3. otherwise fall back to the embedded built-in.
//
// Either way the *same* context renders the *same* placeholders, so an override
// still gets {{.CurrentDateTime}}, {{.Extensions}}, etc.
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
			// A real read error (permissions, a dir where a file should be) is
			// surfaced; only "file not found" falls through to the built-in.
			return "", fmt.Errorf("read override %s: %w", overridePath, err)
		}
	}
	if raw == "" {
		b, err := systemTemplate.ReadFile(name + ".tmpl")
		if err != nil {
			return "", fmt.Errorf("built-in template %q not found: %w", name, err)
		}
		raw = string(b)
	}

	return renderString(name, raw, ctx)
}

// renderString compiles and executes a template string against the context. Split
// out from renderTemplate exactly like goose splits render_string from
// render_template (prompt_template.rs L71-83) — so a system-prompt *override*
// supplied as a raw string (not a file) can reuse the identical render path.
//
// Missingkey=error means a typo'd `{{.Fild}}` fails loudly instead of rendering
// "<no value>" into the model's instructions. We trim the result, matching
// goose's `.trim()` on the rendered output.
func renderString(name, tmplStr string, ctx SystemPromptContext) (string, error) {
	tmpl, err := template.New(name).Option("missingkey=error").Parse(tmplStr)
	if err != nil {
		return "", fmt.Errorf("parse template %q: %w", name, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, ctx); err != nil {
		return "", fmt.Errorf("execute template %q: %w", name, err)
	}
	return strings.TrimSpace(buf.String()), nil
}

// PromptManager owns the *configuration* of the system prompt across many builds:
// an optional full override, and keyed extra instructions appended at the end.
// Mirrors goose's PromptManager (prompt_manager.rs L22-27). The date is fixed at
// construction (not re-read per build) so repeated builds are stable — goose does
// the same, rounding to the hour, to keep provider prompt-cache hits (L204-206).
type PromptManager struct {
	systemPromptOverride string
	extras               map[string]string
	extraOrder           []string // insertion order, so output is deterministic
	currentDateTime      string
	overrideDir          string
}

// NewPromptManager builds a manager pinned to the current hour, matching goose's
// "%Y-%m-%d %H:00" format (prompt_manager.rs L206).
func NewPromptManager() *PromptManager {
	return &PromptManager{
		extras:          map[string]string{},
		currentDateTime: time.Now().Format("2006-01-02 15:00"),
	}
}

// WithTimestamp pins the clock to a fixed value — the deterministic-test hook,
// mirroring goose's #[cfg(test)] with_timestamp (prompt_manager.rs L211-219).
func (m *PromptManager) WithTimestamp(t time.Time) *PromptManager {
	m.currentDateTime = t.Format("2006-01-02 15:04:05")
	return m
}

// WithOverrideDir points the manager at a directory that may hold user template
// files (e.g. ~/.config/goose/prompts). Files there win over the built-in.
func (m *PromptManager) WithOverrideDir(dir string) *PromptManager {
	m.overrideDir = dir
	return m
}

// SetSystemPromptOverride replaces the whole base prompt with custom text
// (still rendered against the context). Mirrors set_system_prompt_override
// (prompt_manager.rs L250-252).
func (m *PromptManager) SetSystemPromptOverride(tmpl string) { m.systemPromptOverride = tmpl }

// ClearSystemPromptOverride drops back to the built-in (prompt_manager.rs L254).
func (m *PromptManager) ClearSystemPromptOverride() { m.systemPromptOverride = "" }

// AddExtra appends a keyed instruction to the end of the prompt. Re-using a key
// replaces it (and keeps its original position), matching the IndexMap semantics
// of goose's add_system_prompt_extra (prompt_manager.rs L223-225).
func (m *PromptManager) AddExtra(key, instruction string) {
	if _, exists := m.extras[key]; !exists {
		m.extraOrder = append(m.extraOrder, key)
	}
	m.extras[key] = instruction
}

// RemoveExtra drops a keyed instruction (prompt_manager.rs L227-229).
func (m *PromptManager) RemoveExtra(key string) {
	if _, exists := m.extras[key]; !exists {
		return
	}
	delete(m.extras, key)
	for i, k := range m.extraOrder {
		if k == key {
			m.extraOrder = append(m.extraOrder[:i], m.extraOrder[i+1:]...)
			break
		}
	}
}

// SystemPromptBuilder accumulates the per-build inputs (extensions, tool counts,
// mode) before producing the final string. Mirrors goose's SystemPromptBuilder
// (prompt_manager.rs L49-59) — the builder is per-build, the manager is durable.
type SystemPromptBuilder struct {
	manager        *PromptManager
	extensions     []ExtensionInfo
	gooseMode      string
	extensionCount int
	toolCount      int
	hasToolCounts  bool
}

// Builder starts a fresh build off this manager (prompt_manager.rs L258-270).
func (m *PromptManager) Builder() *SystemPromptBuilder {
	return &SystemPromptBuilder{manager: m, gooseMode: "auto"}
}

// WithExtension adds one extension's info (prompt_manager.rs L62-65).
func (b *SystemPromptBuilder) WithExtension(e ExtensionInfo) *SystemPromptBuilder {
	b.extensions = append(b.extensions, e)
	return b
}

// WithExtensions adds many (prompt_manager.rs L67-72).
func (b *SystemPromptBuilder) WithExtensions(es ...ExtensionInfo) *SystemPromptBuilder {
	b.extensions = append(b.extensions, es...)
	return b
}

// WithGooseMode sets the operating mode shown in the prompt (auto / chat / …),
// mirroring with_goose_mode (prompt_manager.rs L110-113).
func (b *SystemPromptBuilder) WithGooseMode(mode string) *SystemPromptBuilder {
	b.gooseMode = mode
	return b
}

// WithExtensionAndToolCounts records totals so the prompt can warn when they
// exceed the recommended limits, mirroring with_extension_and_tool_counts
// (prompt_manager.rs L79-86).
func (b *SystemPromptBuilder) WithExtensionAndToolCounts(extensions, tools int) *SystemPromptBuilder {
	b.extensionCount = extensions
	b.toolCount = tools
	b.hasToolCounts = true
	return b
}

// Build produces the final system prompt string. This is the Go distillation of
// goose's SystemPromptBuilder::build (prompt_manager.rs L115-196):
//
//   - extensions are sorted by name (stable order ⇒ stable prompt ⇒ provider
//     prompt-cache hits across sessions; goose does this at L127);
//   - the base prompt is either the override (rendered as a string) or the
//     built-in system.md (rendered as a file) — same precedence as goose L157-162;
//   - on any render failure we fall back to a one-line constant, exactly like
//     goose's unwrap_or_else (L163-165): a broken template must not crash the agent;
//   - keyed extras are appended under "# Additional Instructions" (goose L182-195).
func (b *SystemPromptBuilder) Build() string {
	const fallback = "You are a general-purpose AI agent called goose, created by Block"

	extensions := make([]ExtensionInfo, len(b.extensions))
	copy(extensions, b.extensions)
	sort.Slice(extensions, func(i, j int) bool { return extensions[i].Name < extensions[j].Name })

	toolLimitExceeded := b.hasToolCounts &&
		(b.extensionCount > MaxExtensions || b.toolCount > MaxTools)

	ctx := SystemPromptContext{
		Extensions:        extensions,
		CurrentDateTime:   b.manager.currentDateTime,
		GooseMode:         b.gooseMode,
		ToolLimitExceeded: toolLimitExceeded,
		ExtensionCount:    b.extensionCount,
		ToolCount:         b.toolCount,
		MaxExtensions:     MaxExtensions,
		MaxTools:          MaxTools,
	}

	var base string
	var err error
	if b.manager.systemPromptOverride != "" {
		base, err = renderString("system.md", b.manager.systemPromptOverride, ctx)
	} else {
		base, err = renderTemplate("system.md", b.manager.overrideDir, ctx)
	}
	if err != nil {
		base = fallback
	}

	if len(b.manager.extraOrder) == 0 {
		return base
	}
	parts := make([]string, 0, len(b.manager.extraOrder))
	for _, k := range b.manager.extraOrder {
		parts = append(parts, b.manager.extras[k])
	}
	return fmt.Sprintf("%s\n\n# Additional Instructions:\n\n%s", base, strings.Join(parts, "\n\n"))
}
