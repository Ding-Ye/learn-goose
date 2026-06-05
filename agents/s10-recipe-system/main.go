package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// s10 — recipe system.
//
// A recipe is a reusable, parameterized agent config. This binary walks the full
// lifecycle: load a recipe file → validate it → substitute `{{ key }}`
// parameters → build an Agent from its Settings → (optionally) run one offline
// turn so you can see the wired agent reply.
//
// Upstream recipes are YAML; to stay stdlib-only this chapter reads the same
// shape as JSON. See docs/{zh,en}/s10-recipe-system.md.
func main() {
	recipePath := flag.String("recipe", "testdata/recipe.json", "path to a recipe file (JSON in this chapter; YAML upstream)")
	run := flag.Bool("run", false, "after building, run one offline (mock) turn and print the reply")

	var sets multiFlag
	flag.Var(&sets, "set", "set a parameter value, key=value (repeatable)")

	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(),
			"usage: s10 [-recipe FILE] [-set key=value ...] [-run]\n\n"+
				"  Loads a recipe, validates it, substitutes parameters, and builds an agent.\n\n"+
				"  Examples:\n"+
				"    s10                                       # load the bundled recipe (uses defaults)\n"+
				"    s10 -set topic=\"the Go runtime\"           # fill a required parameter\n"+
				"    s10 -set topic=Rust -set tone=playful     # override several params\n"+
				"    s10 -run -set topic=goroutines            # build + run one mock turn\n")
	}
	flag.Parse()

	if err := realMain(*recipePath, sets.values(), *run, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "[s10] error: %v\n", err)
		os.Exit(1)
	}
}

// realMain is split out so the test suite can drive the same path and compare
// output against testdata/expected.txt.
func realMain(recipePath string, values map[string]string, run bool, out io.Writer) error {
	recipe, err := LoadRecipeFile(recipePath)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[s10] loaded recipe %q (v%s): %s\n", recipe.Title, recipe.Version, recipe.Description)

	rendered, err := recipe.Render(values)
	if err != nil {
		return err
	}

	agent := rendered.BuildAgent(&mockProvider{reply: "(mock) recipe agent ready."}, nil)

	printReport(out, recipe, rendered, agent)

	if run {
		msgs := agent.messagesForRun(rendered)
		reply, _, err := agent.Provider.Complete(context.Background(), agent.System, msgs, nil)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "\n--- mock turn ---\n%s\n", reply.Content[0].Text)
	}
	return nil
}

// messagesForRun builds the opening conversation for a mock turn.
func (a *Agent) messagesForRun(rr *RenderedRecipe) []Message {
	if m, ok := rr.OpeningMessage(); ok {
		return []Message{m}
	}
	return nil
}

// printReport renders the deterministic, byte-stable summary the tests assert
// against. Keep it stable: the golden file testdata/expected.txt depends on it.
func printReport(out io.Writer, r *Recipe, rr *RenderedRecipe, a *Agent) {
	fmt.Fprintf(out, "recipe: %s (v%s)\n", r.Title, r.Version)
	fmt.Fprintf(out, "description: %s\n", r.Description)

	prov, model, temp := "(default)", "(default)", "(default)"
	if s := r.Settings; s != nil {
		if s.GooseProvider != "" {
			prov = s.GooseProvider
		}
		if s.GooseModel != "" {
			model = s.GooseModel
		}
		if s.Temperature != 0 {
			temp = fmt.Sprintf("%g", s.Temperature)
		}
	}
	fmt.Fprintf(out, "settings: provider=%s model=%s temperature=%s max_turns=%d\n", prov, model, temp, a.MaxTurns)

	if len(r.Parameters) > 0 {
		params := append([]RecipeParameter(nil), r.Parameters...)
		sort.Slice(params, func(i, j int) bool { return params[i].Key < params[j].Key })
		fmt.Fprintf(out, "parameters (%d):\n", len(params))
		for _, p := range params {
			def := p.Default
			if def == "" {
				def = "-"
			}
			fmt.Fprintf(out, "  - %s [%s, %s] default=%s\n", p.Key, p.InputType, p.Requirement, def)
		}
	}

	fmt.Fprintf(out, "rendered instructions: %s\n", oneLine(rr.Instructions))
	fmt.Fprintf(out, "rendered prompt: %s\n", oneLine(rr.Prompt))
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(none)"
	}
	return strings.Join(strings.Fields(s), " ")
}

// multiFlag collects repeated -set key=value flags.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	if !strings.Contains(v, "=") {
		return fmt.Errorf("expected key=value, got %q", v)
	}
	*m = append(*m, v)
	return nil
}

func (m multiFlag) values() map[string]string {
	out := map[string]string{}
	for _, kv := range m {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}
