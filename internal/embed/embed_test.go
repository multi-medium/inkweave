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
	if m := e.Model(); m != `text-embedding-bge-m3 (prefix "doc: ")` {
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

// fakeServer lists models and answers embeddings, recording the last inputs.
func fakeServer(t *testing.T, models string, last *[]string) *httptest.Server {
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, models)
		case "/v1/embeddings":
			var req struct{ Input []string }
			json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			*last = req.Input
			mu.Unlock()
			var data []map[string]any
			for i := range req.Input {
				data = append(data, map[string]any{"index": i, "embedding": []float32{1, 0}})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAutoPicksServerWithEmbeddingModel(t *testing.T) {
	var last []string
	chatOnly := fakeServer(t, `{"data":[{"id":"qwen3-8b"},{"id":"gemma3:e4b"}]}`, &last)
	withEmbed := fakeServer(t, `{"data":[{"id":"llama3.2:latest"},{"id":"nomic-embed-text:latest"}]}`, &last)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()

	e := NewOpenAIEmbedder("", "", "", "", "")
	e.Servers = []string{down.URL + "/v1", chatOnly.URL + "/v1", withEmbed.URL + "/v1"}
	if m := e.Model(); m != `nomic-embed-text:latest (prefix "search_document: ")` {
		t.Fatalf("model identity = %q", m)
	}
	if _, err := e.Embed(context.Background(), []string{"pricing"}, true); err != nil {
		t.Fatal(err)
	}
	if len(last) != 1 || last[0] != "search_query: pricing" {
		t.Fatalf("nomic query prefix not applied: %v", last)
	}
}

func TestExplicitPrefixesWin(t *testing.T) {
	var last []string
	srv := fakeServer(t, `{"data":[{"id":"nomic-embed-text"}]}`, &last)
	e := NewOpenAIEmbedder(srv.URL+"/v1", "", "", "", "Q: ")
	e.Embed(context.Background(), []string{"x"}, false)
	if len(last) != 1 || last[0] != "x" {
		t.Fatalf("explicit (empty) document prefix overridden: %v", last)
	}
}

func TestNoEmbeddingModelExplainsWhatToDo(t *testing.T) {
	var last []string
	chatOnly := fakeServer(t, `{"data":[{"id":"qwen3-8b"}]}`, &last)
	e := NewOpenAIEmbedder("auto", "", "", "", "")
	e.Servers = []string{chatOnly.URL + "/v1"}
	if e.Model() != "" {
		t.Fatal("a chat model was taken for an embedding model")
	}
	e.Servers = []string{LMStudioURL, OllamaURL} // the auto setting, for its wording
	_, err := e.Embed(context.Background(), []string{"x"}, true)
	if err == nil || !strings.Contains(err.Error(), "ollama pull nomic-embed-text") {
		t.Fatalf("unhelpful error: %v", err)
	}
}

func TestEndpointsAndModelNames(t *testing.T) {
	if got := Endpoints("Ollama"); len(got) != 1 || got[0] != OllamaURL {
		t.Fatalf("ollama: %v", got)
	}
	if got := Endpoints(""); len(got) != 2 || got[0] != LMStudioURL {
		t.Fatalf("auto: %v", got)
	}
	if got := Endpoints("http://host:8080/v1/"); got[0] != "http://host:8080/v1" {
		t.Fatalf("url: %v", got)
	}
	for id, want := range map[string]bool{
		"nomic-embed-text:latest": true, "text-embedding-bge-m3": true, "bge-m3": true,
		"multilingual-e5-large": true, "all-minilm": true, "gte-qwen2": true,
		"qwen3-8b": false, "gemma3:e4b": false, "llama3.2": false,
	} {
		if IsEmbeddingModel(id) != want {
			t.Errorf("IsEmbeddingModel(%q) != %v", id, want)
		}
	}
	if d, q := KnownPrefixes("text-embedding-multilingual-e5-large"); d != "passage: " || q != "query: " {
		t.Errorf("e5 prefixes: %q %q", d, q)
	}
}
