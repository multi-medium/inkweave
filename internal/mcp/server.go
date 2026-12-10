// SPDX-License-Identifier: AGPL-3.0-or-later

// Package mcp is a newline-delimited JSON-RPC server for the MCP tools subset.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sync"
	"time"
)

// Server speaks newline-delimited JSON-RPC 2.0 over stdio.
// It implements initialize, ping, tools/list, tools/call, and cancellation.

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type Tool struct {
	Name        string
	Title       string
	Description string
	Schema      map[string]any
	ReadOnly    bool
	Destructive bool
	Handler     func(ctx context.Context, args json.RawMessage) (string, error)
}

type Server struct {
	Name         string
	Version      string
	Instructions string
	Tools        []Tool

	wmu     sync.Mutex
	out     io.Writer
	cancels sync.Map // request id (raw JSON) -> context.CancelFunc
}

func (s *Server) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		log.Printf("JSON-RPC marshal: %v", err)
		return
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.out.Write(append(b, '\n'))
}

func (s *Server) reply(id json.RawMessage, result any) {
	s.send(rpcResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *Server) fail(id json.RawMessage, code int, msg string) {
	s.send(rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}})
}

func (s *Server) toolList() []map[string]any {
	out := make([]map[string]any, 0, len(s.Tools))
	for _, t := range s.Tools {
		ann := map[string]any{"readOnlyHint": t.ReadOnly, "title": t.Title}
		if !t.ReadOnly {
			ann["destructiveHint"] = t.Destructive
			ann["idempotentHint"] = false
		}
		out = append(out, map[string]any{
			"name": t.Name, "title": t.Title, "description": t.Description,
			"inputSchema": t.Schema, "annotations": ann,
		})
	}
	return out
}

func (s *Server) callTool(ctx context.Context, params json.RawMessage) (res map[string]any) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	text := func(msg string, isErr bool) map[string]any {
		return map[string]any{"content": []map[string]any{{"type": "text", "text": msg}}, "isError": isErr}
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return text("invalid parameters: "+err.Error(), true)
	}
	for _, t := range s.Tools {
		if t.Name != p.Name {
			continue
		}
		defer func() {
			if r := recover(); r != nil {
				log.Printf("panic in tool %s: %v", t.Name, r)
				res = text(fmt.Sprintf("internal error: %v", r), true)
			}
		}()
		t0 := time.Now()
		out, err := t.Handler(ctx, p.Arguments)
		log.Printf("tool %s (%s)", t.Name, time.Since(t0).Round(time.Millisecond))
		if err != nil {
			return text(err.Error(), true)
		}
		return text(out, false)
	}
	return text("unknown tool: "+p.Name, true)
}

// Serve reads requests from in until EOF or until ctx is cancelled (SIGINT,
// SIGTERM): a read blocked on stdin must not keep the process alive.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.out = out
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() { // abandoned on cancel: the process is exiting
		rd := bufio.NewReaderSize(in, 1<<20)
		for {
			line, err := rd.ReadBytes('\n')
			if len(line) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				readErr <- err
				return
			}
		}
	}()
	var wg sync.WaitGroup
	var err error
loop:
	for {
		select {
		case line := <-lines:
			s.dispatch(ctx, line, &wg)
		case err = <-readErr:
			break loop
		case <-ctx.Done():
			break loop
		}
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	if err == nil || err == io.EOF {
		return nil
	}
	return err
}

func (s *Server) dispatch(ctx context.Context, line []byte, wg *sync.WaitGroup) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		if len(trimSpaceBytes(line)) > 0 {
			s.fail(json.RawMessage("null"), -32700, "invalid JSON")
		}
		return
	}
	hasID := len(req.ID) > 0 && string(req.ID) != "null"
	if !hasID { // notification
		if req.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &p) == nil {
				if c, ok := s.cancels.Load(string(p.RequestID)); ok {
					c.(context.CancelFunc)()
				}
			}
		}
		return
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = "2025-06-18"
		}
		// The tools subset used here is identical across spec revisions, so the
		// client's requested version is echoed back.
		s.reply(req.ID, map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.Name, "title": s.Name, "version": s.Version},
			"instructions":    s.Instructions,
		})
	case "ping":
		s.reply(req.ID, map[string]any{})
	case "tools/list":
		s.reply(req.ID, map[string]any{"tools": s.toolList()})
	case "tools/call":
		cctx, cancel := context.WithCancel(ctx)
		key := string(req.ID)
		s.cancels.Store(key, context.CancelFunc(cancel))
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { s.cancels.Delete(key); cancel() }()
			s.reply(req.ID, s.callTool(cctx, req.Params))
		}()
	default:
		s.fail(req.ID, -32601, "unsupported method: "+req.Method)
	}
}

func trimSpaceBytes(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == '\t') {
		b = b[:len(b)-1]
	}
	return b
}
