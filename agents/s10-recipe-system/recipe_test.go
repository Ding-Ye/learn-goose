package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A minimal valid recipe used across tests.
const validJSON = `{
  "title": "T",
  "description": "D",
  "prompt": "Hello {{ name }}!",
  "parameters": [
    {"key": "name", "input_type": "string", "requirement": "required", "description": "who"}
  ]
}`

func TestLoadRecipe_ValidParses(t *testing.T) {
	r, err := LoadRecipe([]byte(validJSON))
	if err != nil {
		t.Fatalf("LoadRecipe: %v", err)
	}
	if r.Title != "T" || r.Description != "D" {
		t.Fatalf("title/description not parsed: %+v", r)
	}
	if r.Version != "1.0.0" {
		t.Fatalf("version should default to 1.0.0, got %q", r.Version)
	}
	if len(r.Parameters) != 1 || r.Parameters[0].Key != "name" {
		t.Fatalf("parameter not parsed: %+v", r.Parameters)
	}
}

func TestLoadRecipe_MissingTitleAndDescriptionError(t *testing.T) {
	cases := map[string]string{
		"no title":                  `{"description": "D", "prompt": "hi"}`,
		"no description":            `{"title": "T", "prompt": "hi"}`,
		"no instructions or prompt": `{"title": "T", "description": "D"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadRecipe([]byte(body)); err == nil {
				t.Fatalf("expected validation error for %q", name)
			}
		})
	}
}

func TestLoadRecipe_UnknownFieldRejected(t *testing.T) {
	// DisallowUnknownFields turns a typo'd field into a loud error.
	body := `{"title": "T", "description": "D", "prompt": "hi", "tite": "oops"}`
	if _, err := LoadRecipe([]byte(body)); err == nil {
		t.Fatal("expected error for unknown field")
	}
}

func TestLoadRecipe_NestedEnvelopeUnwrapped(t *testing.T) {
	// Upstream unwraps a top-level {"recipe": {...}} wrapper.
	body := `{"name": "x", "recipe": {"title": "T", "description": "D", "prompt": "hi"}}`
	r, err := LoadRecipe([]byte(body))
	if err != nil {
		t.Fatalf("LoadRecipe nested: %v", err)
	}
	if r.Title != "T" {
		t.Fatalf("nested recipe not unwrapped: %+v", r)
	}
}

func TestRender_SubstitutesPrompt(t *testing.T) {
	r, err := LoadRecipe([]byte(validJSON))
	if err != nil {
		t.Fatal(err)
	}
	rr, err := r.Render(map[string]string{"name": "World"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if rr.Prompt != "Hello World!" {
		t.Fatalf("substitution failed: %q", rr.Prompt)
	}
}

func TestRender_MissingRequiredParamErrors(t *testing.T) {
	r, err := LoadRecipe([]byte(validJSON))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Render(nil) // "name" is required, no default, none supplied
	if err == nil {
		t.Fatal("expected MissingParamError")
	}
	var mp *MissingParamError
	if !errors.As(err, &mp) {
		t.Fatalf("want *MissingParamError, got %T: %v", err, err)
	}
	if len(mp.Keys) != 1 || mp.Keys[0] != "name" {
		t.Fatalf("wrong missing keys: %v", mp.Keys)
	}
}

func TestRender_DefaultsAndPrecedence(t *testing.T) {
	body := `{
      "title": "T", "description": "D",
      "prompt": "{{ a }}/{{ b }}",
      "parameters": [
        {"key": "a", "input_type": "string", "requirement": "optional", "description": "x", "default": "DA"},
        {"key": "b", "input_type": "string", "requirement": "optional", "description": "y", "default": "DB"}
      ]
    }`
	r, err := LoadRecipe([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	// b overridden by caller, a falls back to default.
	rr, err := r.Render(map[string]string{"b": "OVERRIDE"})
	if err != nil {
		t.Fatal(err)
	}
	if rr.Prompt != "DA/OVERRIDE" {
		t.Fatalf("precedence wrong: %q", rr.Prompt)
	}
}

func TestRender_OptionalEmptyWhenNoValue(t *testing.T) {
	// An optional param with no default and no value renders as empty (matches
	// upstream's "empty parameter substitution" behavior).
	body := `{"title":"T","description":"D","prompt":"[{{ x }}]",
      "parameters":[{"key":"x","input_type":"string","requirement":"optional","description":"x"}]}`
	r, err := LoadRecipe([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	rr, err := r.Render(nil)
	if err != nil {
		t.Fatal(err)
	}
	if rr.Prompt != "[]" {
		t.Fatalf("optional-empty failed: %q", rr.Prompt)
	}
}

func TestValidate_FileParamDefaultRejected(t *testing.T) {
	body := `{"title":"T","description":"D","prompt":"hi",
      "parameters":[{"key":"f","input_type":"file","requirement":"optional","description":"f","default":"/etc/passwd"}]}`
	if _, err := LoadRecipe([]byte(body)); err == nil {
		t.Fatal("file parameter with a default must be rejected")
	}
}

func TestBuildAgent_SettingsFlowIn(t *testing.T) {
	body := `{"title":"T","description":"D","instructions":"sys","prompt":"go",
      "settings":{"max_turns":7,"goose_model":"m"}}`
	r, err := LoadRecipe([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	rr, err := r.Render(nil)
	if err != nil {
		t.Fatal(err)
	}
	a := rr.BuildAgent(&mockProvider{reply: "ok"}, nil)
	if a.MaxTurns != 7 {
		t.Fatalf("max_turns should flow into agent, got %d", a.MaxTurns)
	}
	if a.System != "sys" {
		t.Fatalf("rendered instructions should become system prompt, got %q", a.System)
	}
	if a.Prompt != "go" {
		t.Fatalf("rendered prompt should seed agent, got %q", a.Prompt)
	}
	if _, ok := rr.OpeningMessage(); !ok {
		t.Fatal("non-empty prompt should yield an opening message")
	}
}

func TestBuildAgent_DefaultMaxTurns(t *testing.T) {
	body := `{"title":"T","description":"D","prompt":"go"}` // no settings
	r, _ := LoadRecipe([]byte(body))
	rr, _ := r.Render(nil)
	a := rr.BuildAgent(&mockProvider{}, nil)
	if a.MaxTurns != DefaultMaxTurns {
		t.Fatalf("want default %d, got %d", DefaultMaxTurns, a.MaxTurns)
	}
}

func TestMockProvider_CompleteRunnable(t *testing.T) {
	r, _ := LoadRecipe([]byte(validJSON))
	rr, _ := r.Render(map[string]string{"name": "x"})
	a := rr.BuildAgent(&mockProvider{reply: "hi there"}, nil)
	reply, _, err := a.Provider.Complete(context.Background(), a.System, a.messagesForRun(rr), nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Content[0].Text != "hi there" {
		t.Fatalf("mock reply wrong: %q", reply.Content[0].Text)
	}
}

// Golden test: the bundled recipe rendered with default-friendly params must
// match testdata/expected.txt byte-for-byte (keeps the README/demo honest).
func TestRealMain_MatchesGolden(t *testing.T) {
	var buf bytes.Buffer
	err := realMain(
		filepath.Join("testdata", "recipe.json"),
		map[string]string{"topic": "the Go scheduler", "level": "intermediate"},
		false,
		&buf,
	)
	if err != nil {
		t.Fatalf("realMain: %v", err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "expected.txt"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if got := buf.String(); got != string(want) {
		t.Fatalf("output mismatch.\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRealMain_MissingFile(t *testing.T) {
	if err := realMain("testdata/does-not-exist.json", nil, false, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for missing recipe file")
	}
}

func TestSubstitute_SpacedVarsLeftAlone(t *testing.T) {
	// Upstream leaves `{{ invalid var }}` (with spaces inside) untouched; our
	// regex only matches single identifiers, so a spaced expression is not a
	// placeholder and passes through verbatim.
	out, err := substitute("a {{ valid }} b {{not an ident}}", map[string]string{"valid": "V"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "a V b") || !strings.Contains(out, "{{not an ident}}") {
		t.Fatalf("spaced-var handling wrong: %q", out)
	}
}
