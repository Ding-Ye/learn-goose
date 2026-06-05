package main

import (
	"context"
	"fmt"
	"os"
	"time"
)

// main demonstrates the full MCP extension lifecycle:
//
//	spawn/connect -> initialize -> tools/list -> tools/call -> close
//
// Two transports show the same client code working over two pipes:
//
//	go run .              # default: in-process fake server (no subprocess)
//	go run . -exec        # subprocess: re-exec this binary in -serve mode,
//	                      #   talk to it over stdin/stdout via StdioTransport
//	go run . -serve       # internal: act as the MCP server (used by -exec)
//
// The -serve branch is what makes -exec self-contained: the program is both the
// host and (when re-executed) the extension.
func main() {
	switch {
	case hasFlag("-serve"):
		// Act as the MCP server: read JSON-RPC requests on stdin, write
		// responses on stdout. This is the subprocess -exec spawns.
		if err := newFakeServer().serveStdio(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "serve error:", err)
			os.Exit(1)
		}
		return

	case hasFlag("-exec"):
		runDemo(newSubprocessClient)

	default:
		runDemo(func(ctx context.Context) (*McpClient, error) {
			return newInProcessClient(), nil
		})
	}
}

// runDemo drives one client through the lifecycle and prints each step.
func runDemo(connect func(ctx context.Context) (*McpClient, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := connect(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect:", err)
		os.Exit(1)
	}
	defer client.Close()

	info, err := client.Initialize(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "initialize:", err)
		os.Exit(1)
	}
	fmt.Printf("[s05] initialized server=%s v%s protocol=%s\n",
		info.ServerInfo.Name, info.ServerInfo.Version, info.ProtocolVersion)
	if info.Instructions != "" {
		fmt.Printf("[s05] instructions: %s\n", info.Instructions)
	}

	tools, err := client.ListTools(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "list tools:", err)
		os.Exit(1)
	}
	fmt.Printf("[s05] %d tools:\n", len(tools))
	for _, t := range tools {
		fmt.Printf("       - %s: %s\n", t.Name, t.Description)
	}

	// Call echo.
	echoRes, err := client.CallTool(ctx, "echo", map[string]interface{}{"text": "pong"})
	if err != nil {
		fmt.Fprintln(os.Stderr, "call echo:", err)
		os.Exit(1)
	}
	fmt.Printf("[s05] echo -> %q (isError=%v)\n", echoRes.Text(), echoRes.IsError)

	// Call add.
	addRes, err := client.CallTool(ctx, "add", map[string]interface{}{"a": 2, "b": 3})
	if err != nil {
		fmt.Fprintln(os.Stderr, "call add:", err)
		os.Exit(1)
	}
	fmt.Printf("[s05] add(2,3) -> %s\n", addRes.Text())

	// Call an unknown tool: this surfaces as a protocol error, not a result.
	if _, err := client.CallTool(ctx, "nope", nil); err != nil {
		fmt.Printf("[s05] call nope -> error (expected): %v\n", err)
	}
}

// newSubprocessClient re-execs this binary in -serve mode and connects to it
// over stdio. It shows StdioTransport against a real child process.
func newSubprocessClient(ctx context.Context) (*McpClient, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	t, err := NewStdioTransport(ctx, self, "-serve")
	if err != nil {
		return nil, err
	}
	return NewClient(t), nil
}

func hasFlag(name string) bool {
	for _, a := range os.Args[1:] {
		if a == name {
			return true
		}
	}
	return false
}
