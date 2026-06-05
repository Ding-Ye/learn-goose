package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedManager returns a manager pinned to a known timestamp so prompt output is
// reproducible across test runs and machines.
func fixedManager() *PromptManager {
	return NewPromptManager().WithTimestamp(time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC))
}

// Test 1 (plan: "embedded renders with extensions"). The built-in template
// renders, and an injected extension's name + instructions appear in the output.
func TestBuildEmbeddedWithExtensions(t *testing.T) {
	prompt := fixedManager().Builder().
		WithExtension(ExtensionInfo{
			Name:         "filesystem",
			Instructions: "Use this to read and write files.",
			HasResources: true,
		}).
		Build()

	for _, want := range []string{
		"general-purpose AI agent called goose",
		"## filesystem",
		"Use this to read and write files.",
		"filesystem supports resources.",
		"# Response Guidelines",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("rendered prompt missing %q\n---\n%s", want, prompt)
		}
	}
	// With an extension present, the "no extensions" nudge must NOT appear.
	if strings.Contains(prompt, "No extensions are defined") {
		t.Errorf("should not show the no-extensions message when one is present:\n%s", prompt)
	}
}

// No-extensions path: the prompt nudges the user to add some.
func TestBuildNoExtensions(t *testing.T) {
	prompt := fixedManager().Builder().Build()
	if !strings.Contains(prompt, "No extensions are defined") {
		t.Errorf("expected the no-extensions nudge:\n%s", prompt)
	}
	if strings.Contains(prompt, "##") {
		t.Errorf("did not expect any extension heading:\n%s", prompt)
	}
}

// Test 2 (plan: "override precedence"). A user file at <overrideDir>/system.md
// wins over the embedded built-in — and is still rendered against the context.
func TestRenderOverridePrecedence(t *testing.T) {
	dir := t.TempDir()
	override := "OVERRIDDEN PROMPT for {{.GooseMode}} mode at {{.CurrentDateTime}}"
	if err := os.WriteFile(filepath.Join(dir, "system.md"), []byte(override), 0o644); err != nil {
		t.Fatal(err)
	}

	prompt := fixedManager().WithOverrideDir(dir).Builder().WithGooseMode("chat").Build()

	if !strings.Contains(prompt, "OVERRIDDEN PROMPT") {
		t.Errorf("user override file should win, got:\n%s", prompt)
	}
	if strings.Contains(prompt, "general-purpose AI agent") {
		t.Errorf("built-in must not appear when override file exists:\n%s", prompt)
	}
	// The override is still a template: placeholders must be filled.
	if !strings.Contains(prompt, "chat mode") || !strings.Contains(prompt, "2024-01-01 12:00:00") {
		t.Errorf("override should render against the context:\n%s", prompt)
	}
}

// A missing override file falls through silently to the built-in (no error).
func TestRenderOverrideMissingFallsThrough(t *testing.T) {
	dir := t.TempDir() // empty: no system.md
	prompt := fixedManager().WithOverrideDir(dir).Builder().Build()
	if !strings.Contains(prompt, "general-purpose AI agent called goose") {
		t.Errorf("missing override should fall back to built-in:\n%s", prompt)
	}
}

// Test 3 (plan: "unknown name errors"). Rendering an unregistered template name
// is a hard error, not a silent empty string.
func TestRenderUnknownNameErrors(t *testing.T) {
	_, err := renderTemplate("does-not-exist.md", "", SystemPromptContext{})
	if err == nil {
		t.Fatal("expected an error for an unregistered template name")
	}
	if !strings.Contains(err.Error(), "not registered") {
		t.Errorf("error should mention registration, got: %v", err)
	}
}

// Test 4 (plan: "date/mode substitute"). The timestamp and mode placeholders are
// substituted from the context.
func TestDateAndModeSubstitute(t *testing.T) {
	prompt := fixedManager().Builder().WithGooseMode("approve").Build()
	if !strings.Contains(prompt, "2024-01-01 12:00:00") {
		t.Errorf("expected the pinned date in the prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "operating in approve mode") {
		t.Errorf("expected the goose mode in the prompt:\n%s", prompt)
	}
}

// Test 5 (plan: "builder appends extra instructions"). Keyed extras land under a
// "# Additional Instructions" section, in insertion order.
func TestBuilderAppendsExtras(t *testing.T) {
	pm := fixedManager()
	pm.AddExtra("project", "Follow the house style guide.")
	pm.AddExtra("safety", "Never delete files without confirmation.")

	prompt := pm.Builder().Build()

	idx := strings.Index(prompt, "# Additional Instructions:")
	if idx < 0 {
		t.Fatalf("expected an Additional Instructions section:\n%s", prompt)
	}
	tail := prompt[idx:]
	pIdx := strings.Index(tail, "Follow the house style guide.")
	sIdx := strings.Index(tail, "Never delete files without confirmation.")
	if pIdx < 0 || sIdx < 0 {
		t.Fatalf("both extras should appear:\n%s", tail)
	}
	if pIdx > sIdx {
		t.Errorf("extras should keep insertion order (project before safety):\n%s", tail)
	}
}

// Re-using a key replaces the instruction but keeps its position; removing one
// drops it.
func TestExtrasReplaceAndRemove(t *testing.T) {
	pm := fixedManager()
	pm.AddExtra("a", "first A")
	pm.AddExtra("b", "B value")
	pm.AddExtra("a", "second A") // replace, keep position
	pm.RemoveExtra("b")

	prompt := pm.Builder().Build()
	if strings.Contains(prompt, "first A") {
		t.Errorf("replaced extra should be gone:\n%s", prompt)
	}
	if !strings.Contains(prompt, "second A") {
		t.Errorf("replacement extra should be present:\n%s", prompt)
	}
	if strings.Contains(prompt, "B value") {
		t.Errorf("removed extra should be gone:\n%s", prompt)
	}
}

// Extensions render in name-sorted order regardless of insertion order — stable
// ordering is what makes the prompt cacheable across sessions.
func TestExtensionsSortedByName(t *testing.T) {
	prompt := fixedManager().Builder().
		WithExtension(ExtensionInfo{Name: "zebra", Instructions: "z"}).
		WithExtension(ExtensionInfo{Name: "alpha", Instructions: "a"}).
		Build()

	ai := strings.Index(prompt, "## alpha")
	zi := strings.Index(prompt, "## zebra")
	if ai < 0 || zi < 0 {
		t.Fatalf("both extensions should appear:\n%s", prompt)
	}
	if ai > zi {
		t.Errorf("extensions should be sorted by name (alpha before zebra):\n%s", prompt)
	}
}

// The too-many-tools suggestion appears only past the recommended limits.
func TestToolLimitSuggestion(t *testing.T) {
	under := fixedManager().Builder().
		WithExtensionAndToolCounts(MaxExtensions, MaxTools).Build()
	if strings.Contains(under, "# Suggestion") {
		t.Errorf("no suggestion expected at the limit:\n%s", under)
	}

	over := fixedManager().Builder().
		WithExtensionAndToolCounts(MaxExtensions+1, MaxTools+1).Build()
	if !strings.Contains(over, "# Suggestion") {
		t.Errorf("suggestion expected past the limit:\n%s", over)
	}
	if !strings.Contains(over, "exceeding recommended") {
		t.Errorf("suggestion should mention exceeding limits:\n%s", over)
	}
}

// A template with a typo'd placeholder fails loudly (missingkey=error), so a bad
// prompt is caught instead of rendering "<no value>" into the model's rules.
func TestMissingKeyIsError(t *testing.T) {
	_, err := renderString("bad", "hello {{.NotAField}}", SystemPromptContext{})
	if err == nil {
		t.Fatal("expected an error for an unknown template field")
	}
}

// A broken full override degrades to the one-line fallback constant instead of
// crashing the agent — mirroring goose's unwrap_or_else.
func TestBuildFallbackOnBrokenOverride(t *testing.T) {
	pm := fixedManager()
	pm.SetSystemPromptOverride("{{.NotAField}} broken")
	prompt := pm.Builder().Build()
	if !strings.Contains(prompt, "created by Block") {
		t.Errorf("expected the fallback constant on a broken override, got:\n%s", prompt)
	}
}

// SetSystemPromptOverride replaces the base; ClearSystemPromptOverride restores
// the built-in.
func TestSetAndClearOverride(t *testing.T) {
	pm := fixedManager()
	pm.SetSystemPromptOverride("CUSTOM BASE in {{.GooseMode}}")
	if got := pm.Builder().Build(); !strings.Contains(got, "CUSTOM BASE") {
		t.Errorf("override should be used:\n%s", got)
	}
	pm.ClearSystemPromptOverride()
	if got := pm.Builder().Build(); !strings.Contains(got, "general-purpose AI agent") {
		t.Errorf("clearing override should restore the built-in:\n%s", got)
	}
}

// The full built-in render, no extensions, must exactly match the golden file in
// testdata/. This locks the template's structure so accidental edits are caught.
func TestGoldenExpected(t *testing.T) {
	got := fixedManager().Builder().WithGooseMode("auto").Build()

	wantBytes, err := os.ReadFile(filepath.Join("testdata", "expected.txt"))
	if err != nil {
		t.Fatalf("read golden file: %v", err)
	}
	want := strings.TrimSpace(string(wantBytes))
	if got != want {
		t.Errorf("golden mismatch.\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}
