package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
)

// providerDefaults supplies a default model + the env var holding the API key
// for each named backend, so the CLI only needs `-provider <name>`.
var providerDefaults = map[string]struct {
	Model   string
	BaseURL string
	APIKey  string // env var name
}{
	"anthropic": {Model: "claude-sonnet-4-6", APIKey: "ANTHROPIC_API_KEY"},
	"openai":    {Model: "gpt-4o-mini", BaseURL: "https://api.openai.com/v1", APIKey: "OPENAI_API_KEY"},
	"deepseek":  {Model: "deepseek-chat", BaseURL: "https://api.deepseek.com/v1", APIKey: "DEEPSEEK_API_KEY"},
	"groq":      {Model: "llama-3.3-70b-versatile", BaseURL: "https://api.groq.com/openai/v1", APIKey: "GROQ_API_KEY"},
	"mock":      {Model: "mock"},
}

func main() {
	mock := flag.Bool("mock", false, "use the offline mock provider (no API key / no network)")
	stream := flag.Bool("stream", false, "print each chunk as it arrives instead of the collected reply")
	provider := flag.String("provider", envOr("PROVIDER", "anthropic"),
		"provider name: anthropic | openai | deepseek | groq | mock")
	baseURL := flag.String("base-url", envOr("BASE_URL", ""), "override the OpenAI-compatible base URL")
	modelFlag := flag.String("model", envOr("MODEL", ""), "override the model id")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(),
			"usage: s03 [-mock] [-stream] [-provider P] [-model ID] [-base-url URL] <prompt>\n\n"+
				"  Offline demo (no key needed):\n"+
				"    s03 -mock \"hi\"\n"+
				"    s03 -mock -stream \"hi\"        # watch chunks arrive then collapse\n\n"+
				"  Real backends (set the matching API key first):\n"+
				"    export ANTHROPIC_API_KEY=sk-ant-...\n"+
				"    s03 -stream \"say pong\"\n"+
				"    s03 -provider deepseek -stream \"say pong\"\n")
	}
	flag.Parse()

	name := *provider
	if *mock {
		name = "mock"
	}
	if flag.NArg() == 0 && name != "mock" {
		flag.Usage()
		os.Exit(2)
	}
	prompt := strings.Join(flag.Args(), " ")
	if prompt == "" {
		prompt = "Hello!"
	}

	reg := NewProviderRegistry()

	def := providerDefaults[name]
	cfg := ProviderConfig{
		Model:   firstNonEmpty(*modelFlag, def.Model),
		BaseURL: firstNonEmpty(*baseURL, def.BaseURL),
	}
	if name != "mock" {
		cfg.APIKey = os.Getenv(def.APIKey)
		if cfg.APIKey == "" {
			log.Fatalf("%s is not set (required by -provider=%s). Try -mock for an offline demo.", def.APIKey, name)
		}
	}

	p, err := reg.Create(name, cfg)
	if err != nil {
		log.Fatalf("%v", err)
	}
	fmt.Fprintf(os.Stderr, "[s03] provider=%s model=%s\n", p.Name(), cfg.Model)

	msgs := []Message{{Role: RoleUser, Content: []Content{{Type: "text", Text: prompt}}}}
	ctx := context.Background()

	if *stream {
		ch, err := p.StreamChat(ctx, "Be brief.", msgs, nil)
		if err != nil {
			log.Fatalf("stream: %v", err)
		}
		for chunk := range ch {
			switch chunk.Type {
			case "text":
				fmt.Print(chunk.Text)
			case "thinking":
				fmt.Fprintf(os.Stderr, "[thinking] %s", chunk.Text)
			case "tool_use":
				fmt.Fprintf(os.Stderr, "\n[tool_use] %s %v\n", chunk.Tool.Name, chunk.Tool.Input)
			case "done":
				if chunk.Usage != nil {
					fmt.Fprintf(os.Stderr, "\n[done] in=%d out=%d\n", chunk.Usage.InputTokens, chunk.Usage.OutputTokens)
				}
			case "error":
				log.Fatalf("\nstream error: %v", chunk.Err)
			}
		}
		fmt.Println()
		return
	}

	msg, usage, err := p.Complete(ctx, "Be brief.", msgs, nil)
	if err != nil {
		log.Fatalf("complete: %v", err)
	}
	for _, b := range msg.Content {
		if b.Type == "text" {
			fmt.Println(b.Text)
		}
	}
	fmt.Fprintf(os.Stderr, "[done] in=%d out=%d\n", usage.InputTokens, usage.OutputTokens)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
