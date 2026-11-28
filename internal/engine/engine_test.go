// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"bufio"
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multi-medium/vault-mcp/internal/embed"
	"github.com/multi-medium/vault-mcp/internal/mcp"
	"github.com/multi-medium/vault-mcp/internal/note"
	"github.com/multi-medium/vault-mcp/internal/vault"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

type fakeEmb struct {
	calls int32
	texts int32
	down  atomic.Bool
	syn   map[string]string
}

func (f *fakeEmb) Model() string { return "fake-embed" }
func (f *fakeEmb) Embed(ctx context.Context, texts []string, q bool) ([][]float32, error) {
	if f.down.Load() {
		return nil, fmt.Errorf("connection refused")
	}
	atomic.AddInt32(&f.calls, 1)
	atomic.AddInt32(&f.texts, int32(len(texts)))
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, 64)
		for _, tok := range note.Tokenize(t) {
			if c, ok := f.syn[tok]; ok {
				tok = c
			}
			h := fnv.New32a()
			h.Write([]byte(tok))
			v[h.Sum32()%64]++
		}
		embed.Normalize(v)
		out[i] = v
	}
	return out, nil
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		abs := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func newTestEngine(t *testing.T, files map[string]string, emb embed.Embedder) (*Engine, string) {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, files)
	v, err := vault.NewVault(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{ChunkMax: 1500, IndexPath: filepath.Join(t.TempDir(), "idx.gob")}
	e := NewEngine(v, NewIndex(), emb, cfg)
	if _, err := e.Sync(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	return e, root
}

var sampleVault = map[string]string{
	"Projects/Pricing.md":  "---\ntype: prompt\ntags: [product, pricing]\n---\n# Pricing\n\nQuote engine for field teams. Field teams own the quote. See [[Simulator]] and [[Projects/Refactor|the refactor]].\n\n## Rules\n\nA lot can be assigned to only one owner.\n\n```go\n// [[NotALink]] #notatag\n```\n",
	"Projects/Refactor.md": "# Refactor\n\nRefactor the engine. Linked from [[Pricing]].\n",
	"Simulator.md":         "The simulator prices a site vehicle. #product/sim\n",
	"Ideas.md":             "Think about the stratégie commerciale and the pitch.\n",
	"Empty.md":             "",
}

// ---------------------------------------------------------------------------
// parsing
// ---------------------------------------------------------------------------

func TestMoveNoteRewritesLinksAndIndex(t *testing.T) {
	e, root := newTestEngine(t, sampleVault, nil)
	ctx := context.Background()
	out, err := e.toolMove(ctx, []byte(`{"moves":[{"from":"Projects/Refactor","to":"Archive/Refactoring"}]}`))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "1 link") {
		t.Fatalf("output: %s", out)
	}
	b, _ := os.ReadFile(filepath.Join(root, "Projects/Pricing.md"))
	if !strings.Contains(string(b), "[[Archive/Refactoring|the refactor]]") {
		t.Fatalf("link not rewritten:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(root, "Archive/Refactoring.md")); err != nil {
		t.Fatal("file not moved")
	}
	if p, _ := e.IX.res.Resolve("Refactoring"); p != "Archive/Refactoring.md" {
		t.Fatalf("index not refreshed: %q", p)
	}
	if len(e.IX.back["Archive/Refactoring.md"]) != 1 {
		t.Fatalf("backlinks: %v", e.IX.back)
	}
	// folder move into an existing folder keeps the name, notes stay consistent
	if out, err = e.toolMove(ctx, []byte(`{"moves":[{"from":"Projects","to":"Archive"}]}`)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(root, "Projects")); !os.IsNotExist(err) {
		t.Fatal("source folder should be gone")
	}
	if _, err := os.Stat(filepath.Join(root, "Archive/Projects/Pricing.md")); err != nil {
		t.Fatalf("folder content missing: %v", err)
	}
	// dry run changes nothing
	out, _ = e.toolMove(ctx, []byte(`{"moves":[{"from":"Ideas","to":"Ideas v2"}],"dry_run":true}`))
	if !strings.Contains(out, "Dry run") {
		t.Fatalf("dry run: %s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "Ideas.md")); err != nil {
		t.Fatal("dry run moved the file")
	}
}

// ---------------------------------------------------------------------------
// search
// ---------------------------------------------------------------------------

func TestHybridSearchPersistenceAndFallback(t *testing.T) {
	emb := &fakeEmb{syn: map[string]string{"auto": "vehicle", "automobile": "vehicle"}}
	e, root := newTestEngine(t, sampleVault, emb)
	ctx := context.Background()

	st := e.IX.Stats()
	if st.Embedded != st.Chunks || st.Chunks == 0 {
		t.Fatalf("not fully embedded: %+v", st)
	}
	// semantic finds the note through a synonym, keyword mode does not
	r, err := e.Search(ctx, SearchOpts{Query: "automobile", Mode: "semantic"})
	if err != nil || len(r.Hits) == 0 || r.Hits[0].Path != "Simulator.md" {
		t.Fatalf("semantic: %+v err=%v", r, err)
	}
	r, _ = e.Search(ctx, SearchOpts{Query: "automobile", Mode: "keyword"})
	if len(r.Hits) != 0 {
		t.Fatalf("keyword should not match a synonym: %+v", r.Hits)
	}
	// accent-insensitive keyword match + folder filter + tag filter
	r, _ = e.Search(ctx, SearchOpts{Query: "strategie commerciale", Mode: "keyword"})
	if len(r.Hits) == 0 || r.Hits[0].Path != "Ideas.md" {
		t.Fatalf("accent folding: %+v", r.Hits)
	}
	r, _ = e.Search(ctx, SearchOpts{Query: "engine", Folder: "Projects"})
	if len(r.Hits) == 0 {
		t.Fatal("folder filter: no hits")
	}
	for _, h := range r.Hits {
		if !strings.HasPrefix(h.Path, "Projects/") {
			t.Fatalf("folder filter leaked %s", h.Path)
		}
	}
	r, _ = e.Search(ctx, SearchOpts{Query: "engine", Tag: "#pricing"})
	if len(r.Hits) != 1 || r.Hits[0].Path != "Projects/Pricing.md" {
		t.Fatalf("tag filter: %+v", r.Hits)
	}
	// graph neighbours are attached to top hits
	r, _ = e.Search(ctx, SearchOpts{Query: "quote engine"})
	if len(r.Hits) == 0 || len(r.Hits[0].Out) == 0 {
		t.Fatalf("neighbours missing: %+v", r.Hits)
	}

	// persistence: a fresh engine over the same index file does not re-embed
	before := atomic.LoadInt32(&emb.texts)
	ix2, err := LoadIndex(e.Cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	e2 := NewEngine(e.V, ix2, emb, e.Cfg)
	if st2, err := e2.Sync(ctx, nil, false); err != nil || st2.Changed != 0 {
		t.Fatalf("reload sync: %+v err=%v", st2, err)
	}
	if atomic.LoadInt32(&emb.texts) != before {
		t.Fatal("unchanged vault was re-embedded after reload")
	}
	if s := ix2.Stats(); s.Embedded != s.Chunks || s.Chunks == 0 {
		t.Fatalf("vectors lost on reload: %+v", s)
	}

	// editing a note re-embeds only its chunks; renaming content elsewhere is free
	os.WriteFile(filepath.Join(root, "Ideas.md"), []byte("A new note about financing.\n"), 0o644)
	future := time.Now().Add(2 * time.Second)
	os.Chtimes(filepath.Join(root, "Ideas.md"), future, future)
	e2.lastWalk.Store(0)
	r, _ = e2.Search(ctx, SearchOpts{Query: "financing", Mode: "keyword"})
	if len(r.Hits) != 1 || r.Hits[0].Path != "Ideas.md" {
		t.Fatalf("edit not picked up: %+v", r.Hits)
	}
	if d := atomic.LoadInt32(&emb.texts) - before; d > 3 { // 1 chunk + 1 query (+ semantic query)
		t.Fatalf("too many embeddings after a one-note edit: %d", d)
	}

	// embedder down: lexical fallback with a warning, no error
	emb.down.Store(true)
	e2.embedDownUntil.Store(0)
	r, err = e2.Search(ctx, SearchOpts{Query: "simulator"})
	if err != nil || len(r.Hits) == 0 || len(r.Warnings) == 0 {
		t.Fatalf("fallback: %+v err=%v", r, err)
	}
}

func TestNearDuplicateCollapse(t *testing.T) {
	text := "# Prompt\n\n" + strings.Repeat("Rebuild the site for field teams with an automatic quote and a CRM. ", 5)
	e, _ := newTestEngine(t, map[string]string{"a/v1.md": text, "a/v2.md": text, "b/other.md": "Unrelated to the topic."}, nil)
	r, _ := e.Search(context.Background(), SearchOpts{Query: "rebuild site quote"})
	if len(r.Hits) != 1 || len(r.Hits[0].Similar) != 1 {
		t.Fatalf("expected one hit with one similar note, got %+v", r.Hits)
	}
	out, _ := e.toolAudit(context.Background(), nil)
	if !strings.Contains(out, "Orphan notes") || !strings.Contains(out, "Notes without properties") {
		t.Fatalf("audit output:\n%s", out)
	}
}

func call(t *testing.T, e *Engine, tool string, args string) (string, error) {
	t.Helper()
	for _, tl := range e.BuildTools() {
		if tl.Name == tool {
			return tl.Handler(context.Background(), []byte(args))
		}
	}
	t.Fatalf("no such tool %s", tool)
	return "", nil
}

func TestWriteTools(t *testing.T) {
	e, root := newTestEngine(t, sampleVault, nil)
	read := func(p string) string { b, _ := os.ReadFile(filepath.Join(root, p)); return string(b) }

	if _, err := call(t, e, "write_note", `{"path":"Inbox/New","content":"# New\n\nOne idea.\n"}`); err != nil {
		t.Fatal(err)
	}
	if read("Inbox/New.md") == "" {
		t.Fatal("note not created")
	}
	// exists -> refuse; overwrite needs if_match; wrong etag refused; right etag accepted
	if _, err := call(t, e, "write_note", `{"path":"Inbox/New","content":"x"}`); err == nil {
		t.Fatal("should refuse to overwrite silently")
	}
	if _, err := call(t, e, "write_note", `{"path":"Inbox/New","content":"x","overwrite":true}`); err == nil || !strings.Contains(err.Error(), "if_match") {
		t.Fatalf("overwrite without etag: %v", err)
	}
	if _, err := call(t, e, "write_note", `{"path":"Inbox/New","content":"x","overwrite":true,"if_match":"deadbeef"}`); err == nil {
		t.Fatal("stale etag accepted")
	}
	et := note.Etag(read("Inbox/New.md"))
	if _, err := call(t, e, "write_note", fmt.Sprintf(`{"path":"Inbox/New","content":"# V2\n","overwrite":true,"if_match":"%s"}`, et)); err != nil {
		t.Fatal(err)
	}

	// edit_note: ambiguity and absence are errors
	if _, err := call(t, e, "edit_note", `{"path":"Projects/Pricing","old":"teams","new":"groups"}`); err == nil || !strings.Contains(err.Error(), "occurrences") {
		t.Fatalf("ambiguous edit: %v", err)
	}
	if _, err := call(t, e, "edit_note", `{"path":"Projects/Pricing","old":"missing-text","new":"x"}`); err == nil {
		t.Fatal("missing text accepted")
	}
	if _, err := call(t, e, "edit_note", `{"path":"Pricing","old":"only one owner","new":"only one lead"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read("Projects/Pricing.md"), "only one lead") {
		t.Fatal("edit not applied")
	}

	// append at end of a section
	if _, err := call(t, e, "append_to_note", `{"path":"Pricing","heading":"Rules","content":"One more rule."}`); err != nil {
		t.Fatal(err)
	}
	c := read("Projects/Pricing.md")
	// the section "Rules" ends after its code block: the text goes there, separated by a blank line
	if !strings.HasSuffix(c, "```\n\nOne more rule.\n") {
		t.Fatalf("append misplaced:\n%s", c)
	}
	if _, err := call(t, e, "append_to_note", `{"path":"Pricing","heading":"Pricing","content":"Added intro."}`); err != nil {
		t.Fatal(err)
	}
	if c = read("Projects/Pricing.md"); !strings.HasSuffix(c, "One more rule.\n\nAdded intro.\n") {
		t.Fatalf("append to a parent section:\n%s", c)
	}
	// ... and at the end of a list
	if _, err := call(t, e, "write_note", `{"path":"List","content":"- a\n- b\n"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, e, "append_to_note", `{"path":"List","content":"- c"}`); err != nil {
		t.Fatal(err)
	}
	if read("List.md") != "- a\n- b\n- c\n" {
		t.Fatalf("list append: %q", read("List.md"))
	}
	if _, err := call(t, e, "append_to_note", `{"path":"List","heading":"Nope","content":"x"}`); err == nil {
		t.Fatal("unknown heading accepted")
	}

	// properties
	if _, err := call(t, e, "set_properties", `{"path":"Ideas","set":{"type":"idea","tags":["#strategie","pitch"]}}`); err != nil {
		t.Fatal(err)
	}
	got := read("Ideas.md")
	if !strings.HasPrefix(got, "---\ntags:\n  - strategie\n  - pitch\ntype: idea\n---\nThink about") {
		t.Fatalf("properties on a note without frontmatter:\n%s", got)
	}
	if _, err := call(t, e, "set_properties", `{"path":"Projects/Pricing","set":{"status":"draft"},"remove":["type"]}`); err != nil {
		t.Fatal(err)
	}
	if got = read("Projects/Pricing.md"); !strings.Contains(got, "status: draft") || strings.Contains(got, "type: prompt") || !strings.Contains(got, "tags: [product, pricing]") {
		t.Fatalf("properties update:\n%s", got)
	}
	// tags changed in the file are reflected by the index
	if n := e.IX.Notes["Ideas.md"]; n == nil || len(n.Tags) != 2 {
		t.Fatalf("index tags: %+v", n)
	}

	// delete -> trash, with backlink warning
	out, err := call(t, e, "delete_note", `{"path":"Simulator"}`)
	if err != nil || !strings.Contains(out, ".trash/Simulator.md") || !strings.Contains(out, "still link") {
		t.Fatalf("delete: %q %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".trash/Simulator.md")); err != nil {
		t.Fatal("not in trash")
	}
	if _, ok := e.IX.Notes["Simulator.md"]; ok {
		t.Fatal("deleted note still indexed")
	}
}

func TestSafety(t *testing.T) {
	e, root := newTestEngine(t, sampleVault, nil)
	for _, bad := range []string{"../evil", "/etc/passwd", ".obsidian/app", "a/../../x", "C:/x", ".git/config"} {
		if _, err := call(t, e, "write_note", fmt.Sprintf(`{"path":%q,"content":"x"}`, bad)); err == nil {
			t.Fatalf("path %q accepted", bad)
		}
	}
	// symlink pointing outside the vault
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err == nil {
		if _, err := call(t, e, "write_note", `{"path":"link/x","content":"x"}`); err == nil {
			t.Fatal("write through an outside symlink accepted")
		}
	}
	// write scope and readonly
	e.V.WriteScope = []string{"Inbox"}
	if _, err := call(t, e, "write_note", `{"path":"Elsewhere/x","content":"x"}`); err == nil {
		t.Fatal("write outside scope accepted")
	}
	if _, err := call(t, e, "write_note", `{"path":"Inbox/x","content":"x"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, e, "move_notes", `{"moves":[{"from":"Ideas","to":"Inbox/Ideas"}]}`); err == nil {
		t.Fatal("moving a note out of the scope accepted")
	}
	e.V.ReadOnly = true
	for _, tl := range e.BuildTools() {
		if tl.Name == "write_note" || tl.Name == "delete_note" {
			t.Fatalf("write tool %s exposed in read-only mode", tl.Name)
		}
	}
}

func TestGitCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	e, root := newTestEngine(t, sampleVault, nil)
	run := func(args ...string) string {
		c := exec.Command("git", append([]string{"-C", root}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q")
	// The commit made by the engine inherits the process environment, not the
	// helper's, so the identity must live in the repository itself (CI runners
	// have no global git identity).
	run("config", "user.name", "vaultmcp test")
	run("config", "user.email", "test@example.invalid")
	run("config", "commit.gpgsign", "false")
	run("add", "-A")
	run("commit", "-q", "-m", "init")
	e.V.GitCommit = true
	os.WriteFile(filepath.Join(root, "Autre.md"), []byte("pending change the user is working on\n"), 0o644)
	if _, err := call(t, e, "write_note", `{"path":"Inbox/G","content":"git\n"}`); err != nil {
		t.Fatal(err)
	}
	log := run("log", "--oneline")
	if !strings.Contains(log, "vaultmcp: write Inbox/G.md") {
		t.Fatalf("no commit:\n%s", log)
	}
	if st := run("status", "--porcelain"); !strings.Contains(st, "?? Autre.md") {
		t.Fatalf("the user's pending file must stay untouched/uncommitted:\n%s", st)
	}
}

// ---------------------------------------------------------------------------
// MCP protocol end to end
// ---------------------------------------------------------------------------

func TestMCPProtocol(t *testing.T) {
	emb := &fakeEmb{}
	e, _ := newTestEngine(t, sampleVault, emb)
	srv := &mcp.Server{Name: "vault-test", Version: "0", Instructions: Instructions, Tools: e.BuildTools()}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), inR, outW); outW.Close() }()
	rd := bufio.NewReader(outR)

	send := func(s string) { io.WriteString(inW, s+"\n") }
	recv := func() map[string]any {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad json %q", line)
		}
		return m
	}

	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	m := recv()
	res := m["result"].(map[string]any)
	if res["protocolVersion"] != "2025-11-25" || res["serverInfo"].(map[string]any)["name"] != "vault-test" {
		t.Fatalf("initialize: %v", m)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":"p","method":"ping"}`)
	if m = recv(); m["id"] != "p" {
		t.Fatalf("ping: %v", m)
	}
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := recv()["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 14 {
		t.Fatalf("expected 14 tools, got %d", len(tools))
	}
	for _, x := range tools {
		tm := x.(map[string]any)
		if tm["inputSchema"].(map[string]any)["type"] != "object" || tm["description"] == "" {
			t.Fatalf("bad tool def: %v", tm["name"])
		}
	}
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"quote engine"}}}`)
	r := recv()["result"].(map[string]any)
	txt := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if r["isError"] != false || !strings.Contains(txt, "Projects/Pricing.md") {
		t.Fatalf("search call: %v", r)
	}
	send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_note","arguments":{"path":"Nope"}}}`)
	r = recv()["result"].(map[string]any)
	if r["isError"] != true {
		t.Fatalf("tool errors must be reported with isError: %v", r)
	}
	send(`{"jsonrpc":"2.0","id":5,"method":"unknown/method"}`)
	if m = recv(); m["error"] == nil {
		t.Fatalf("unknown method must error: %v", m)
	}
	send(`not json`)
	if m = recv(); m["error"] == nil {
		t.Fatalf("invalid json must error: %v", m)
	}
	inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not stop at EOF")
	}
}

func TestLoadIndexRejectsUnknownVersion(t *testing.T) {
	file := filepath.Join(t.TempDir(), "idx.gob")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := gob.NewEncoder(f).Encode(&diskIndex{Version: 99}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	ix, err := LoadIndex(file)
	if err == nil || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("err = %v", err)
	}
	if ix.Stats().Notes != 0 {
		t.Fatal("a rejected index must come back empty")
	}
}
