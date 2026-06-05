package main

import (
	"context"
	"fmt"
	"sort"
)

// ProviderRegistry maps a provider name to a constructor. This is the teaching
// stand-in for goose's providers/catalog.rs (~44KB): there, `create(name, ...)`
// dispatches to the right Provider impl. Decoupling "which backend" (a string,
// usually from config or a recipe) from "the loop that uses it" is what lets a
// user switch models without recompiling.
type ProviderRegistry struct {
	// factories build a Provider from a config. Keyed by provider name.
	factories map[string]func(ProviderConfig) (Provider, error)
}

// ProviderConfig is the small bundle a constructor needs. Real goose pulls these
// from a global Config + keyring; we pass them explicitly.
type ProviderConfig struct {
	APIKey  string
	Model   string
	BaseURL string // optional; provider-specific default if empty
}

// NewProviderRegistry returns a registry pre-populated with the backends this
// chapter ships: the real Anthropic + OpenAI-compatible providers and the
// offline mock.
func NewProviderRegistry() *ProviderRegistry {
	r := &ProviderRegistry{factories: map[string]func(ProviderConfig) (Provider, error){}}

	r.Register("anthropic", func(c ProviderConfig) (Provider, error) {
		return NewAnthropicProvider(c.APIKey, c.Model, c.BaseURL), nil
	})
	r.Register("openai", func(c ProviderConfig) (Provider, error) {
		return NewOpenAIProvider(c.APIKey, c.BaseURL, c.Model), nil
	})
	r.Register("mock", func(c ProviderConfig) (Provider, error) {
		// The mock ignores config and replays a canned script set elsewhere; the
		// CLI wires a default script. Tests construct mockProvider directly.
		return &mockProvider{name: "mock", chunks: defaultMockScript()}, nil
	})

	return r
}

// Register adds (or overrides) a named constructor.
func (r *ProviderRegistry) Register(name string, factory func(ProviderConfig) (Provider, error)) {
	r.factories[name] = factory
}

// Create instantiates the named provider. Unknown names are an explicit error —
// never a silent fallback — so a typo in config fails loudly.
func (r *ProviderRegistry) Create(name string, cfg ProviderConfig) (Provider, error) {
	factory, ok := r.factories[name]
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (known: %v)", name, r.Names())
	}
	return factory(cfg)
}

// Names lists registered provider names, sorted for stable output.
func (r *ProviderRegistry) Names() []string {
	names := make([]string, 0, len(r.factories))
	for n := range r.factories {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ============================================================================
// mockProvider — an offline Provider that replays a fixed chunk script.
//
// It is the deterministic test double (goose's MockProvider) and what powers the
// CLI's `-mock` flag so the demo runs with no API key and no network. Because it
// satisfies the same Provider interface, collectStream / the agent loop can't
// tell it apart from a real backend.
// ============================================================================

type mockProvider struct {
	name   string
	chunks []StreamChunk // replayed verbatim on each StreamChat
}

func (m *mockProvider) Name() string { return m.name }

func (m *mockProvider) Complete(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (Message, Usage, error) {
	ch, err := m.StreamChat(ctx, system, msgs, tools)
	if err != nil {
		return Message{}, Usage{}, err
	}
	return collectStream(ch)
}

// StreamChat feeds the canned chunks down a channel from a goroutine, honoring
// ctx cancellation between sends — the same contract a real provider obeys.
func (m *mockProvider) StreamChat(ctx context.Context, system string, msgs []Message, tools []ToolSchema) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk)
	go func() {
		defer close(ch)
		for _, c := range m.chunks {
			select {
			case ch <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// defaultMockScript is a tiny streamed reply: two text deltas, then done. It
// shows the headline behavior — many chunks collapsing into one message.
func defaultMockScript() []StreamChunk {
	return []StreamChunk{
		{Type: "text", Text: "Hello"},
		{Type: "text", Text: " from the mock provider."},
		{Type: "done", Usage: &Usage{InputTokens: 7, OutputTokens: 5}},
	}
}
