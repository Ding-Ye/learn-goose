package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
)

// StdioTransport speaks JSON-RPC to a real MCP server subprocess over its
// stdin/stdout, framed as newline-delimited JSON (NDJSON) — one frame per line.
// This is how goose actually launches an extension: spawn a command, write
// requests to its stdin, read responses from its stdout.
//
// Tests do NOT use this (a subprocess makes `go test` depend on PATH, timing,
// and a second binary — exactly the flakiness the plan warns about). Tests use
// inProcessTransport in fakeserver.go instead. StdioTransport exists so the
// demo (main.go, with -exec) and real usage have a working subprocess path, and
// so the Transport abstraction has two concrete implementations to compare.
type StdioTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader

	mu sync.Mutex // serializes RoundTrip: one request/response at a time
}

// NewStdioTransport spawns the given command and wires up its stdio pipes. The
// command is expected to read one JSON-RPC request per line and write one
// response per line.
func NewStdioTransport(ctx context.Context, name string, arg ...string) (*StdioTransport, error) {
	cmd := exec.CommandContext(ctx, name, arg...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	return &StdioTransport{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReader(stdout),
	}, nil
}

// RoundTrip writes one request line and reads one response line. The mutex makes
// it safe to call concurrently while keeping the simple line-pairing model: we
// never have two outstanding requests on the pipe at once. (Upstream's rmcp
// instead multiplexes by id over a shared stream — see the doc's reading notes.)
func (t *StdioTransport) RoundTrip(ctx context.Context, req rpcRequest) (rpcResponse, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	line, err := json.Marshal(req)
	if err != nil {
		return rpcResponse{}, fmt.Errorf("marshal request: %w", err)
	}
	if _, err := t.stdin.Write(append(line, '\n')); err != nil {
		return rpcResponse{}, fmt.Errorf("write request: %w", err)
	}

	// Read one response line. We surface ctx cancellation by reading in a
	// goroutine and selecting against ctx.Done().
	type readResult struct {
		line []byte
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		b, err := t.stdout.ReadBytes('\n')
		ch <- readResult{line: b, err: err}
	}()

	select {
	case <-ctx.Done():
		return rpcResponse{}, ctx.Err()
	case rr := <-ch:
		if rr.err != nil && len(rr.line) == 0 {
			return rpcResponse{}, fmt.Errorf("read response: %w", rr.err)
		}
		var resp rpcResponse
		if err := json.Unmarshal(rr.line, &resp); err != nil {
			return rpcResponse{}, fmt.Errorf("decode response: %w", err)
		}
		return resp, nil
	}
}

// Close terminates the subprocess.
func (t *StdioTransport) Close() error {
	_ = t.stdin.Close()
	if t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
	}
	return t.cmd.Wait()
}
