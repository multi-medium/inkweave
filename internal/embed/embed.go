// SPDX-License-Identifier: AGPL-3.0-or-later

// Package embed calls an OpenAI-compatible /v1/embeddings endpoint.
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Embedder turns texts into L2-normalized vectors. A nil vector in the result
// means that this text could not be embedded (the error is per item); a
// non-nil error means the backend is unreachable.
type Embedder interface {
	Model() string
	Embed(ctx context.Context, texts []string, query bool) ([][]float32, error)
}

// OpenAIEmbedder talks to any OpenAI-compatible /v1/embeddings endpoint
// (LM Studio, Ollama's /v1, llama.cpp server, vLLM, OpenAI...).
type OpenAIEmbedder struct {
	BaseURL     string
	ModelName   string // empty: auto-detect (first model whose id contains "embed")
	APIKey      string
	DocPrefix   string
	QueryPrefix string
	MaxChars    int
	Batch       int
	HTTP        *http.Client

	mu        sync.Mutex
	detected  string
	detectErr time.Time
}

func NewOpenAIEmbedder(base, model, key, docPrefix, queryPrefix string) *OpenAIEmbedder {
	return &OpenAIEmbedder{
		BaseURL: strings.TrimRight(base, "/"), ModelName: model, APIKey: key,
		DocPrefix: docPrefix, QueryPrefix: queryPrefix,
		MaxChars: 6000, Batch: 16,
		HTTP: &http.Client{Timeout: 180 * time.Second},
	}
}

func (e *OpenAIEmbedder) req(ctx context.Context, method, url string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		r.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	return e.HTTP.Do(r)
}

// Model returns the configured model or tries to detect one (cached).
func (e *OpenAIEmbedder) Model() string {
	if e.ModelName != "" {
		return e.ModelName
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.detected != "" {
		return e.detected
	}
	if time.Since(e.detectErr) < 30*time.Second {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := e.req(ctx, "GET", e.BaseURL+"/models", nil)
	if err != nil {
		e.detectErr = time.Now()
		return ""
	}
	defer resp.Body.Close()
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil {
		e.detectErr = time.Now()
		return ""
	}
	var ids []string
	for _, m := range out.Data {
		if strings.Contains(strings.ToLower(m.ID), "embed") || strings.Contains(strings.ToLower(m.ID), "bge") || strings.Contains(strings.ToLower(m.ID), "e5") {
			ids = append(ids, m.ID)
		}
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		e.detectErr = time.Now()
		return ""
	}
	e.detected = ids[0]
	log.Printf("detected embedding model: %s", e.detected)
	return e.detected
}

func truncRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func Normalize(v []float32) {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s == 0 {
		return
	}
	inv := float32(1 / math.Sqrt(s))
	for i := range v {
		v[i] *= inv
	}
}

type httpStatusError struct {
	code int
	body string
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.code, e.body) }

func (e *OpenAIEmbedder) call(ctx context.Context, model string, inputs []string) ([][]float32, error) {
	resp, err := e.req(ctx, "POST", e.BaseURL+"/embeddings", map[string]any{
		"model": model, "input": inputs, "encoding_format": "float",
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if resp.StatusCode >= 400 {
		msg := string(body)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, &httpStatusError{resp.StatusCode, msg}
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("unreadable embeddings response: %w", err)
	}
	if len(out.Data) != len(inputs) {
		return nil, fmt.Errorf("embeddings: got %d vectors for %d texts", len(out.Data), len(inputs))
	}
	vecs := make([][]float32, len(inputs))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) || len(d.Embedding) == 0 {
			return nil, fmt.Errorf("embeddings: invalid response")
		}
		Normalize(d.Embedding)
		vecs[d.Index] = d.Embedding
	}
	return vecs, nil
}

func (e *OpenAIEmbedder) Embed(ctx context.Context, texts []string, query bool) ([][]float32, error) {
	model := e.Model()
	if model == "" {
		return nil, fmt.Errorf("no embedding model available at %s (is the server running, is a model loaded, or set --embed-model)", e.BaseURL)
	}
	prefix := e.DocPrefix
	if query {
		prefix = e.QueryPrefix
	}
	in := make([]string, len(texts))
	for i, t := range texts {
		in[i] = prefix + truncRunes(t, e.MaxChars)
	}
	out := make([][]float32, len(in))
	for i := 0; i < len(in); i += e.Batch {
		j := i + e.Batch
		if j > len(in) {
			j = len(in)
		}
		vecs, err := e.call(ctx, model, in[i:j])
		if err == nil {
			copy(out[i:j], vecs)
			continue
		}
		var se *httpStatusError
		if !asStatus(err, &se) {
			return out, err // network error: backend down
		}
		// The server rejected the batch (e.g. input too long): retry one by one,
		// halving once the text that still fails.
		for k := i; k < j; k++ {
			v, err := e.call(ctx, model, []string{in[k]})
			if err != nil && asStatus(err, &se) {
				v, err = e.call(ctx, model, []string{truncRunes(in[k], len(in[k])/2)})
			}
			if err != nil {
				if !asStatus(err, &se) {
					return out, err
				}
				log.Printf("skipped one text (%v)", err)
				continue
			}
			out[k] = v[0]
		}
	}
	return out, nil
}

func asStatus(err error, target **httpStatusError) bool {
	se, ok := err.(*httpStatusError)
	if ok {
		*target = se
	}
	return ok
}
