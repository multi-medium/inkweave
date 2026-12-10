// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// A cancelled context (Ctrl+C) must stop Serve even while stdin stays open.
func TestServeStopsOnCancel(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- (&Server{Name: "t"}).Serve(ctx, in, io.Discard) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve kept running after cancel")
	}
}

// Requests are answered in order and Serve returns at EOF.
func TestServeAnswersUntilEOF(t *testing.T) {
	var out strings.Builder
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if err := (&Server{Name: "t"}).Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if got := strings.Count(out.String(), `"result"`); got != 2 {
		t.Fatalf("want 2 answers, got %d: %s", got, out.String())
	}
}
