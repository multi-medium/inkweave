// SPDX-License-Identifier: AGPL-3.0-or-later

package embed

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOpenAIEmbedderHTTP(t *testing.T) {
	var gotModel string
	var gotInputs int32
	var mu sync.Mutex
	var lastInputs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"qwen3-8b"},{"id":"text-embedding-bge-m3"}]}`)
		case "/v1/embeddings":
			var req struct {
				Model string   `json:"model"`
				Input []string `json:"input"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			gotModel = req.Model
			atomic.AddInt32(&gotInputs, int32(len(req.Input)))
			mu.Lock()
			lastInputs = append([]string(nil), req.Input...)
			mu.Unlock()
			for _, in := range req.Input {
				if strings.Contains(in, "TOOLONG") {
					w.WriteHeader(400)
					io.WriteString(w, `{"error":"input too long"}`)
					return
				}
			}
			type d struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			}
			var data []d
			for i := len(req.Input) - 1; i >= 0; i-- { // out of order on purpose
				data = append(data, d{i, []float32{float32(i + 1), 0, 0}})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data})
		}
	}))
	defer srv.Close()
	e := NewOpenAIEmbedder(srv.URL+"/v1", "", "", "doc: ", "q: ")
	if m := e.Model(); m != "text-embedding-bge-m3" {
		t.Fatalf("autodetected model = %q", m)
	}
	vs, err := e.Embed(context.Background(), []string{"a", "b", "c"}, false)
	if err != nil || len(vs) != 3 || vs[2][0] != 1 || vs[0][0] != 1 {
		t.Fatalf("vectors: %v err=%v", vs, err)
	}
	if gotModel != "text-embedding-bge-m3" {
		t.Fatalf("model sent = %q", gotModel)
	}
	mu.Lock()
	got := append([]string(nil), lastInputs...)
	mu.Unlock()
	if len(got) != 3 || got[0] != "doc: a" || got[2] != "doc: c" {
		t.Fatalf("document prefix not applied: %v", got)
	}
	if _, err := e.Embed(context.Background(), []string{"find me"}, true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got = append([]string(nil), lastInputs...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "q: find me" {
		t.Fatalf("query prefix not applied: %v", got)
	}
	// a poison text is skipped (nil) without failing the batch
	vs, err = e.Embed(context.Background(), []string{"ok", "TOOLONG" + strings.Repeat("x", 40)}, false)
	if err != nil || vs[0] == nil || vs[1] != nil {
		t.Fatalf("poison handling: %v err=%v", vs, err)
	}
	// unreachable backend -> error
	srv.Close()
	if _, err := e.Embed(context.Background(), []string{"x"}, true); err == nil {
		t.Fatal("expected an error when the backend is down")
	}
}

// ---------------------------------------------------------------------------
// write tools and safety
// ---------------------------------------------------------------------------
