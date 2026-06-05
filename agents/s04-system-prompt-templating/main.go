package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

// s04 — system prompt templating.
//
// goose's behavior lives in its *system prompt*, not in code. The prompt is a
// template rendered each turn against a context (active extensions, current
// date, mode), and a user can override it wholesale by dropping a file in their
// config dir. This chapter builds that prompt layer: an embedded template, a
// renderer with user-override precedence, and a PromptManager builder that the
// agent loop (s01) would call to produce the `system` string it sends to the
// provider (s03).
//
// This binary just renders the prompt and prints it — no network needed.
func main() {
	mode := flag.String("mode", "auto", "goose operating mode shown in the prompt (auto | chat | approve)")
	ext := flag.String("ext", "", "name of one demo extension to inject (empty = none)")
	overrideDir := flag.String("override-dir", "", "dir that may hold a user system.md override (wins over built-in)")
	extra := flag.String("extra", "", "an extra keyed instruction appended under '# Additional Instructions'")
	manyTools := flag.Bool("many-tools", false, "pretend 6 extensions / 51 tools are loaded (triggers the limit warning)")
	fixedDate := flag.Bool("fixed-date", false, "pin the timestamp to 2024-01-01 for reproducible output")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(),
			"usage: s04 [-mode M] [-ext NAME] [-override-dir DIR] [-extra TEXT] [-many-tools] [-fixed-date]\n\n"+
				"  Renders goose's system prompt from the embedded template and prints it.\n\n"+
				"  Examples:\n"+
				"    s04                                  # built-in prompt, no extensions\n"+
				"    s04 -ext filesystem -fixed-date      # inject one extension\n"+
				"    s04 -mode chat -extra \"Be terse.\"    # chat mode + an extra instruction\n"+
				"    s04 -many-tools                      # show the too-many-tools suggestion\n"+
				"    s04 -override-dir ./myprompts        # user override wins if ./myprompts/system.md exists\n")
	}
	flag.Parse()

	pm := NewPromptManager()
	if *fixedDate {
		pm.WithTimestamp(time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC))
	}
	if *overrideDir != "" {
		pm.WithOverrideDir(*overrideDir)
	}
	if *extra != "" {
		pm.AddExtra("cli", *extra)
	}

	b := pm.Builder().WithGooseMode(*mode)
	if *ext != "" {
		b = b.WithExtension(ExtensionInfo{
			Name:         *ext,
			Instructions: fmt.Sprintf("Use the %s extension to help the user.", *ext),
			HasResources: true,
		})
	}
	if *manyTools {
		b = b.WithExtensionAndToolCounts(MaxExtensions+1, MaxTools+1)
	}

	prompt := b.Build()
	fmt.Fprintf(os.Stderr, "[s04] rendered system prompt (%d bytes):\n%s\n",
		len(prompt), strings.Repeat("-", 60))
	fmt.Println(prompt)
}
