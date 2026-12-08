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
	"unicode"
	"unicode/utf8"
)

// Embedder turns texts into L2-normalized vectors. A nil vector in the result
// means that this text could not be embedded (the error is per item); a
// non-nil error means the backend is unreachable.
type Embedder interface {
	Model() string
	Embed(ctx context.Context, texts []string, query bool) ([][]float32, error)
}

// Local servers tried when no URL is configured, in this order.
const (
	LMStudioURL = "http://127.0.0.1:1234/v1"
	OllamaURL   = "http://127.0.0.1:11434/v1"
)

// Endpoints turns the embeddings setting into the servers to try, in order:
// "" or "auto" tries LM Studio then Ollama, "lmstudio" and "ollama" name one
// of them, anything else is taken as the base URL of an OpenAI-compatible API.
func Endpoints(setting string) []string {
	switch strings.ToLower(strings.TrimSpace(setting)) {
	case "", "auto":
		return []string{LMStudioURL, OllamaURL}
	case "lmstudio", "lm studio", "lm-studio":
		return []string{LMStudioURL}
	case "ollama":
		return []string{OllamaURL}
	}
	return []string{strings.TrimRight(strings.TrimSpace(setting), "/")}
}

// OpenAIEmbedder talks to any OpenAI-compatible /v1/embeddings endpoint
// (LM Studio, Ollama's /v1, llama.cpp server, vLLM, OpenAI...).
type OpenAIEmbedder struct {
	Servers     []string // tried in order; see Endpoints
	ModelName   string   // empty: the first embedding model the server lists
	APIKey      string
	DocPrefix   string // both empty: chosen from the model family (see KnownPrefixes)
	QueryPrefix string
	MaxChars    int
	Batch       int
	HTTP        *http.Client

	mu       sync.Mutex
	target   target // resolved server, model and prefixes; zero until found
	failedAt time.Time
}

type target struct{ base, model, doc, query string }

func NewOpenAIEmbedder(setting, model, key, docPrefix, queryPrefix string) *OpenAIEmbedder {
	return &OpenAIEmbedder{
		Servers: Endpoints(setting), ModelName: model, APIKey: key,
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

func (e *OpenAIEmbedder) listModels(base string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := e.req(ctx, "GET", base+"/models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// resolve picks the server, the model and the prefixes, once. A failure is
// cached for 30 seconds so that a stopped server does not slow every call.
func (e *OpenAIEmbedder) resolve() (target, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.target.model != "" {
		return e.target, true
	}
	if time.Since(e.failedAt) < 30*time.Second {
		return target{}, false
	}
	t := target{doc: e.DocPrefix, query: e.QueryPrefix}
	if e.ModelName != "" && len(e.Servers) == 1 {
		t.base, t.model = e.Servers[0], e.ModelName // nothing to choose: no probe
	}
	for _, base := range e.Servers {
		if t.model != "" {
			break
		}
		ids, err := e.listModels(base)
		if err != nil {
			continue
		}
		t.base, t.model = base, pickModel(ids, e.ModelName)
	}
	if t.model == "" {
		e.failedAt = time.Now()
		return target{}, false
	}
	if t.doc == "" && t.query == "" {
		t.doc, t.query = KnownPrefixes(t.model)
	}
	e.target = t
	log.Printf("embeddings: %s at %s", t.model, t.base)
	return t, true
}

// pickModel returns want when the server lists it, or, when want is empty,
// the first embedding model in alphabetical order.
func pickModel(ids []string, want string) string {
	if want != "" {
		for _, id := range ids {
			if strings.EqualFold(id, want) {
				return id
			}
		}
		return ""
	}
	var found []string
	for _, id := range ids {
		if IsEmbeddingModel(id) {
			found = append(found, id)
		}
	}
	sort.Strings(found)
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func hasWord(s, w string) bool {
	for _, x := range words(s) {
		if x == w {
			return true
		}
	}
	return false
}

// IsEmbeddingModel tells embedding models from chat models by their id, as
// LM Studio and Ollama list both.
func IsEmbeddingModel(id string) bool {
	l := strings.ToLower(id)
	return strings.Contains(l, "embed") || strings.Contains(l, "minilm") ||
		hasWord(l, "bge") || hasWord(l, "e5") || hasWord(l, "gte")
}

// KnownPrefixes returns the task prefixes a model family was trained with.
// Without them nomic and e5 models rank noticeably worse.
func KnownPrefixes(model string) (doc, query string) {
	l := strings.ToLower(model)
	switch {
	case strings.Contains(l, "nomic-embed"):
		return "search_document: ", "search_query: "
	case strings.Contains(l, "mxbai-embed-large"):
		return "", "Represent this sentence for searching relevant passages: "
	case hasWord(l, "e5") && !strings.Contains(l, "instruct"):
		return "passage: ", "query: "
	}
	return "", ""
}

// Model identifies the stored vectors: the model id, plus the document
// prefix when there is one, since a different prefix gives different vectors.
// Empty while no server offers an embedding model.
func (e *OpenAIEmbedder) Model() string {
	t, ok := e.resolve()
	if !ok {
		return ""
	}
	if t.doc != "" {
		return fmt.Sprintf("%s (prefix %q)", t.model, t.doc)
	}
	return t.model
}

func (e *OpenAIEmbedder) notFound() error {
	if len(e.Servers) == 2 && e.Servers[0] == LMStudioURL && e.Servers[1] == OllamaURL && e.ModelName == "" {
		return fmt.Errorf("no embedding model found in LM Studio or Ollama on this computer. " +
			"To turn on search by meaning, start one of them with an embedding model: " +
			"in Ollama run `ollama pull nomic-embed-text`; in LM Studio download \"nomic-embed-text-v1.5\". " +
			"Keyword search works meanwhile")
	}
	what := "an embedding model"
	if e.ModelName != "" {
		what = "the model " + e.ModelName
	}
	return fmt.Errorf("%s is not available at %s (is the server running, is the model installed?)", what, strings.Join(e.Servers, " or "))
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

func (e *OpenAIEmbedder) call(ctx context.Context, t target, inputs []string) ([][]float32, error) {
	resp, err := e.req(ctx, "POST", t.base+"/embeddings", map[string]any{
		"model": t.model, "input": inputs, "encoding_format": "float",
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
	t, ok := e.resolve()
	if !ok {
		return nil, e.notFound()
	}
	prefix := t.doc
	if query {
		prefix = t.query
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
		vecs, err := e.call(ctx, t, in[i:j])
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
			v, err := e.call(ctx, t, []string{in[k]})
			if err != nil && asStatus(err, &se) {
				v, err = e.call(ctx, t, []string{truncRunes(in[k], len(in[k])/2)})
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
