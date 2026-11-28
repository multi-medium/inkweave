// SPDX-License-Identifier: AGPL-3.0-or-later

// Package engine indexes one vault and serves the tools that read and edit it.
// The in-memory index lives here because sync and search share its lock.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/multi-medium/vault-mcp/internal/embed"
	"github.com/multi-medium/vault-mcp/internal/note"
	"github.com/multi-medium/vault-mcp/internal/vault"
)

func logf(format string, args ...any) { log.Printf(format, args...) }

// SearchQuery runs one search and returns the text the MCP tool would return.
func (e *Engine) SearchQuery(ctx context.Context, query string) (string, error) {
	return e.toolSearch(ctx, []byte(fmt.Sprintf(`{"query":%q}`, query)))
}

// InfoText returns the vault overview the MCP tool would return.
func (e *Engine) InfoText(ctx context.Context) (string, error) {
	return e.toolInfo(ctx, nil)
}

type Config struct {
	Vault       string
	Name        string
	EmbedURL    string
	EmbedModel  string
	EmbedKey    string
	DocPrefix   string
	QueryPrefix string
	NoEmbed     bool
	ReadOnly    bool
	Exclude     []string
	WriteScope  []string
	IndexPath   string
	ChunkMax    int
	GitCommit   bool
}

// Engine ties the vault (files), the index (search) and the embedder together.
type Engine struct {
	V   *vault.Vault
	IX  *Index
	Emb embed.Embedder
	Cfg Config

	syncMu  sync.Mutex // serializes index mutations (phase A)
	embedMu sync.Mutex // one embedding run at a time (phase B)

	lastWalk       atomic.Int64
	embedDownUntil atomic.Int64
	lastEmbedErr   atomic.Value // string
	lastSyncDur    atomic.Int64
	started        time.Time
}

func NewEngine(v *vault.Vault, ix *Index, emb embed.Embedder, cfg Config) *Engine {
	return &Engine{V: v, IX: ix, Emb: emb, Cfg: cfg, started: time.Now()}
}

type SyncStats struct {
	Scanned, Changed, Removed, Embedded, Failed int
	EmbedErr                                    string
	Duration                                    time.Duration
}

func (e *Engine) embedModel() string {
	if e.Emb == nil {
		return ""
	}
	return e.Emb.Model()
}

func (e *Engine) setEmbedDown(err error, d time.Duration) {
	e.embedDownUntil.Store(time.Now().Add(d).UnixNano())
	e.lastEmbedErr.Store(err.Error())
}

func (e *Engine) embedDown() bool { return time.Now().UnixNano() < e.embedDownUntil.Load() }

func (e *Engine) embedErr() string {
	if v, ok := e.lastEmbedErr.Load().(string); ok {
		return v
	}
	return ""
}

// Sync brings the index in line with the vault. only==nil walks the whole
// vault (cheap: stat + hash of changed files); otherwise only these paths.
func (e *Engine) Sync(ctx context.Context, only []string, force bool) (SyncStats, error) {
	e.syncMu.Lock()
	st, err := e.phaseA(ctx, only, force)
	e.syncMu.Unlock()
	if err != nil {
		return st, err
	}
	e.runEmbeddings(ctx, &st)
	if st.Changed+st.Removed+st.Embedded > 0 {
		e.save()
	}
	return st, nil
}

// maybeSync is called before searches: it picks up edits made in Obsidian,
// without ever blocking behind a long indexing run.
func (e *Engine) maybeSync(ctx context.Context) {
	if time.Since(time.Unix(0, e.lastWalk.Load())) < 2*time.Second {
		return
	}
	if !e.syncMu.TryLock() {
		return
	}
	st, err := e.phaseA(ctx, nil, false)
	e.syncMu.Unlock()
	if err != nil {
		return
	}
	ectx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	e.runEmbeddings(ectx, &st)
	if st.Changed+st.Removed+st.Embedded > 0 {
		e.save()
	}
}

func (e *Engine) save() {
	if e.Cfg.IndexPath == "" {
		return
	}
	if err := e.IX.Save(e.Cfg.IndexPath); err != nil {
		logf("cannot save index: %v", err)
	}
}

// phaseA: scan files, parse what changed, commit notes/chunks (lexical search
// and graph are usable right after this, vectors come later).
func (e *Engine) phaseA(ctx context.Context, only []string, force bool) (SyncStats, error) {
	t0 := time.Now()
	var st SyncStats
	files := map[string]vault.FileInfo{}
	var gone []string
	if only == nil {
		list, err := e.V.List()
		if err != nil {
			return st, err
		}
		for _, f := range list {
			files[f.Path] = f
		}
	} else {
		for _, p := range only {
			if fi, ok := e.V.Stat(p); ok && !e.V.Excluded(p) {
				files[p] = fi
			} else {
				gone = append(gone, p)
			}
		}
	}
	st.Scanned = len(files)
	ix := e.IX

	if model := e.embedModel(); model != "" {
		ix.mu.Lock()
		if ix.EmbedModel != model {
			if ix.EmbedModel != "" {
				logf("embedding model changed (%s → %s): every chunk will be re-embedded", ix.EmbedModel, model)
			}
			ix.resetVectorsLocked(model)
		}
		ix.mu.Unlock()
	}

	ix.mu.RLock()
	if only == nil {
		for p := range ix.Notes {
			if _, ok := files[p]; !ok {
				gone = append(gone, p)
			}
		}
	}
	var changed []vault.FileInfo
	for p, f := range files {
		n := ix.Notes[p]
		if force || n == nil || n.MTime != f.MTime || n.Size != f.Size {
			changed = append(changed, f)
		}
	}
	known := map[string][]float32{}
	if len(changed) > 0 {
		for _, c := range ix.Chunks {
			if c.Vec != nil {
				known[c.Hash] = c.Vec
			}
		}
	}
	ix.mu.RUnlock()
	sort.Slice(changed, func(i, j int) bool { return changed[i].Path < changed[j].Path })

	type item struct {
		note   *NoteRec
		chunks []*ChunkRec
	}
	var items []item
	var touched []vault.FileInfo
	for _, f := range changed {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		src, err := e.V.ReadRaw(f.Path)
		if err != nil {
			logf("cannot read %s: %v", f.Path, err)
			continue
		}
		h := note.Hash(src)
		ix.mu.RLock()
		old := ix.Notes[f.Path]
		ix.mu.RUnlock()
		if !force && old != nil && old.Hash == h {
			touched = append(touched, f)
			continue
		}
		pn := note.Parse(f.Path, src, e.Cfg.ChunkMax)
		rec := &NoteRec{Path: f.Path, Title: pn.Title, MTime: f.MTime, Size: f.Size, Hash: h,
			Tags: pn.Tags, Links: pn.Links, HasFM: pn.HasFM, Props: pn.Props, Words: pn.Words}
		var chunks []*ChunkRec
		for i, c := range pn.Chunks {
			chunks = append(chunks, &ChunkRec{ID: fmt.Sprintf("%s#%d", f.Path, i), Path: f.Path, N: i,
				Heading: c.Heading, Line: c.Line, Text: c.Text,
				Hash: note.Hash(note.EmbedInput(pn.Title, c.Heading, c.Text))})
		}
		if len(chunks) == 0 { // empty note: still findable by its title
			chunks = append(chunks, &ChunkRec{ID: f.Path + "#0", Path: f.Path, Line: pn.BodyLine,
				Hash: note.Hash(note.EmbedInput(pn.Title, "", ""))})
		}
		for _, c := range chunks {
			if v, ok := known[c.Hash]; ok {
				c.Vec = v
			}
		}
		items = append(items, item{rec, chunks})
	}

	ix.mu.Lock()
	for _, p := range gone {
		ix.removeNoteLocked(p)
		st.Removed++
	}
	for _, it := range items {
		ix.removeNoteLocked(it.note.Path)
		ix.addNoteLocked(it.note, it.chunks)
		st.Changed++
	}
	for _, f := range touched {
		if n := ix.Notes[f.Path]; n != nil {
			n.MTime, n.Size = f.MTime, f.Size
		}
	}
	if st.Changed+st.Removed > 0 || ix.res.Count() != len(ix.Notes) {
		ix.rebuildGraphLocked()
	}
	ix.mu.Unlock()

	if only == nil {
		e.lastWalk.Store(time.Now().UnixNano())
	}
	st.Duration = time.Since(t0)
	e.lastSyncDur.Store(int64(st.Duration))
	return st, nil
}

// runEmbeddings vectorizes every chunk that has no vector yet, batch by batch,
// committing each batch so that semantic search improves progressively.
func (e *Engine) runEmbeddings(ctx context.Context, st *SyncStats) {
	if e.Emb == nil || e.embedDown() {
		return
	}
	if !e.embedMu.TryLock() {
		return
	}
	defer e.embedMu.Unlock()

	type job struct{ id, hash, text string }
	ix := e.IX
	ix.mu.RLock()
	var jobs []job
	for id, c := range ix.Chunks {
		if c.Vec == nil {
			jobs = append(jobs, job{id, c.Hash, note.EmbedInput(ix.Notes[c.Path].Title, c.Heading, c.Text)})
		}
	}
	ix.mu.RUnlock()
	if len(jobs) == 0 {
		return
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].id < jobs[j].id })
	if len(jobs) > 100 {
		logf("embedding %d chunks", len(jobs))
	}
	const batch = 16
	done := 0
	for i := 0; i < len(jobs); i += batch {
		if ctx.Err() != nil {
			break
		}
		end := i + batch
		if end > len(jobs) {
			end = len(jobs)
		}
		texts := make([]string, 0, end-i)
		for _, j := range jobs[i:end] {
			texts = append(texts, j.text)
		}
		vecs, err := e.Emb.Embed(ctx, texts, false)
		ix.mu.Lock()
		for k, v := range vecs {
			if v == nil {
				st.Failed++
				continue
			}
			j := jobs[i+k]
			c := ix.Chunks[j.id]
			if c == nil || c.Hash != j.hash {
				continue // changed meanwhile
			}
			if ix.Dim != 0 && ix.Dim != len(v) {
				logf("embedding dimension changed (%d → %d): re-embedding", ix.Dim, len(v))
				ix.resetVectorsLocked(ix.EmbedModel)
			}
			ix.Dim = len(v)
			c.Vec = v
			st.Embedded++
			done++
		}
		ix.mu.Unlock()
		if err != nil {
			if ctx.Err() == nil {
				e.setEmbedDown(err, 30*time.Second)
				st.EmbedErr = err.Error()
				logf("embeddings unavailable: %v", err)
			}
			break
		}
		if (i/batch)%20 == 19 {
			e.save() // checkpoint on long runs
		}
	}
	if done > 100 {
		logf("embedding finished: %d chunks", done)
	}
}

// ---------------------------------------------------------------------------
// Note resolution
// ---------------------------------------------------------------------------

// ResolveNote accepts a path, a path without .md, a bare note name or a
// [[wikilink]] and returns the canonical vault-relative path of an existing note.
func (e *Engine) ResolveNote(in string) (string, error) {
	t := strings.TrimSpace(in)
	t = strings.TrimSuffix(strings.TrimPrefix(t, "[["), "]]")
	if i := strings.IndexAny(t, "#|"); i >= 0 {
		t = t[:i]
	}
	if t == "" {
		return "", errors.New("empty note path")
	}
	e.IX.mu.RLock()
	p, cands := e.IX.res.Resolve(t)
	e.IX.mu.RUnlock()
	if p != "" {
		if len(cands) > 1 && !strings.Contains(t, "/") {
			return "", fmt.Errorf("ambiguous name %q: %s — give the path", t, strings.Join(cands, ", "))
		}
		return p, nil
	}
	// not in the index (yet): look on disk
	if rel, err := e.V.NotePath(t); err == nil {
		if _, ok := e.V.Stat(rel); ok {
			return rel, nil
		}
	}
	return "", fmt.Errorf("note not found: %s%s", t, e.suggest(t))
}

func (e *Engine) suggest(t string) string {
	e.IX.mu.RLock()
	defer e.IX.mu.RUnlock()
	q := note.Fold(path.Base(note.TrimMD(t)))
	var s []string
	for p := range e.IX.Notes {
		if strings.Contains(note.Fold(p), q) {
			s = append(s, p)
		}
	}
	sort.Strings(s)
	if len(s) == 0 {
		return " (try search or list_notes)"
	}
	if len(s) > 5 {
		s = s[:5]
	}
	return " — did you mean: " + strings.Join(s, ", ") + "?"
}

// ---------------------------------------------------------------------------
// Search
// ---------------------------------------------------------------------------

type SearchOpts struct {
	Query        string
	Limit        int
	Mode         string // hybrid | keyword | semantic
	Folder       string
	Tag          string
	MaxPerNote   int
	SnippetChars int
}

type Hit struct {
	ChunkID string
	Path    string
	Title   string
	Heading string
	Line    int
	Score   float64
	Cos     float64
	Via     string
	Snippet string
	Tags    []string
	Out     []string
	Back    []string
	Similar []string // other notes holding a near-identical chunk
}

type SearchResult struct {
	Hits     []Hit
	Mode     string
	Warnings []string
	Stats    IndexStats
}

func (e *Engine) Search(ctx context.Context, o SearchOpts) (*SearchResult, error) {
	if strings.TrimSpace(o.Query) == "" {
		return nil, errors.New("empty query")
	}
	if o.Limit <= 0 {
		o.Limit = 8
	}
	if o.Limit > 30 {
		o.Limit = 30
	}
	if o.MaxPerNote <= 0 {
		o.MaxPerNote = 2
	}
	if o.SnippetChars <= 0 {
		o.SnippetChars = 350
	}
	if o.Mode == "" {
		o.Mode = "hybrid"
	}
	sctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	e.maybeSync(sctx)
	cancel()

	res := &SearchResult{Mode: o.Mode}
	var qv []float32
	if o.Mode != "keyword" {
		switch {
		case e.Emb == nil:
			res.Warnings = append(res.Warnings, "embeddings disabled: keyword search only")
		case e.embedDown():
			res.Warnings = append(res.Warnings, "embeddings unavailable ("+e.embedErr()+"): keyword search only")
		default:
			ectx, c2 := context.WithTimeout(ctx, 30*time.Second)
			vecs, err := e.Emb.Embed(ectx, []string{o.Query}, true)
			c2()
			if err != nil || len(vecs) == 0 || vecs[0] == nil {
				if err == nil {
					err = errors.New("no vector returned")
				}
				e.setEmbedDown(err, 20*time.Second)
				res.Warnings = append(res.Warnings, "embeddings unavailable ("+err.Error()+"): keyword search only")
			} else {
				qv = vecs[0]
			}
		}
	}
	useSem := qv != nil
	useLex := o.Mode != "semantic" || !useSem
	if o.Mode == "semantic" && !useSem {
		res.Mode = "keyword"
	}

	folder := strings.Trim(strings.ReplaceAll(o.Folder, "\\", "/"), "/ ")
	tag := strings.ToLower(strings.TrimLeft(strings.TrimSpace(o.Tag), "#"))
	allow := func(n *NoteRec) bool {
		if n == nil {
			return false
		}
		if folder != "" && !vault.HasPrefixFold(n.Path, folder) {
			return false
		}
		if tag != "" {
			ok := false
			for _, t := range n.Tags {
				if strings.ToLower(t) == tag || strings.HasPrefix(strings.ToLower(t), tag+"/") {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
		return true
	}

	k := o.Limit * 6
	if k < 50 {
		k = 50
	}
	ix := e.IX
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	var lex, sem []scored
	if useLex {
		lex = ix.lexicalLocked(o.Query, allow, k)
	}
	if useSem {
		sem = ix.semanticLocked(qv, allow, k)
	}
	type fused struct {
		id       string
		score    float64
		lex, sem int
		cos      float64
	}
	m := map[string]*fused{}
	get := func(id string) *fused {
		f := m[id]
		if f == nil {
			f = &fused{id: id}
			m[id] = f
		}
		return f
	}
	for r, s := range lex {
		f := get(s.id)
		f.score += 1 / (60 + float64(r+1))
		f.lex = r + 1
	}
	for r, s := range sem {
		f := get(s.id)
		f.score += 1 / (60 + float64(r+1))
		f.sem = r + 1
		f.cos = s.score
	}
	list := make([]*fused, 0, len(m))
	for _, f := range m {
		list = append(list, f)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].id < list[j].id
	})

	perNote := map[string]int{}
	neighborsFor := 0
	seenNeighbors := map[string]bool{}
	var selSets []map[string]bool // token sets of kept hits, to collapse near-identical chunks
	for _, f := range list {
		c := ix.Chunks[f.id]
		n := ix.Notes[c.Path]
		if perNote[c.Path] >= o.MaxPerNote {
			continue
		}
		keys := note.Unique(note.Tokenize(c.Text)) // body only: titles always differ between copies
		if len(keys) == 0 {
			keys = ix.toks[f.id]
		}
		dup := -1
		for i, set := range selSets {
			if jaccard(set, keys) >= 0.85 {
				dup = i
				break
			}
		}
		if dup >= 0 {
			if res.Hits[dup].Path != c.Path {
				res.Hits[dup].Similar = appendUnique(res.Hits[dup].Similar, c.Path)
			}
			continue
		}
		set := make(map[string]bool, len(keys))
		for _, k := range keys {
			set[k] = true
		}
		selSets = append(selSets, set)
		perNote[c.Path]++
		via := "bm25"
		switch {
		case f.lex > 0 && f.sem > 0:
			via = "bm25+sem"
		case f.sem > 0:
			via = "sem"
		}
		h := Hit{ChunkID: c.ID, Path: c.Path, Title: n.Title, Heading: c.Heading, Line: c.Line,
			Score: f.score, Cos: f.cos, Via: via, Tags: n.Tags,
			Snippet: makeSnippet(c.Text, o.Query, o.SnippetChars)}
		if neighborsFor < 3 && !seenNeighbors[c.Path] {
			seenNeighbors[c.Path] = true
			neighborsFor++
			h.Out = firstN(ix.out[c.Path], 5)
			h.Back = firstN(ix.back[c.Path], 5)
		}
		res.Hits = append(res.Hits, h)
		if len(res.Hits) >= o.Limit {
			break
		}
	}
	res.Stats = ix.statsLocked()
	if e.Emb != nil && res.Stats.Embedded < res.Stats.Chunks && !e.embedDown() {
		res.Warnings = append(res.Warnings, fmt.Sprintf("embedding in progress: %d/%d chunks", res.Stats.Embedded, res.Stats.Chunks))
	}
	return res, nil
}

func jaccard(set map[string]bool, keys []string) float64 {
	if len(set) == 0 || len(keys) == 0 {
		return 0
	}
	inter := 0
	for _, k := range keys {
		if set[k] {
			inter++
		}
	}
	return float64(inter) / float64(len(set)+len(keys)-inter)
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func makeSnippet(text, query string, max int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	lower := strings.ToLower(text)
	best := -1
	if len(lower) == len(text) {
		for _, w := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if len(w) < 3 {
				continue
			}
			if i := strings.Index(lower, w); i >= 0 && (best < 0 || i < best) {
				best = i
			}
		}
	}
	start := 0
	if best > 0 {
		start = best - max/4
		if start < 0 {
			start = 0
		}
	}
	for start > 0 && start < len(text) && !isRuneStart(text[start]) {
		start--
	}
	end := start + max
	if end >= len(text) {
		end = len(text)
	} else {
		for end > start && !isRuneStart(text[end]) {
			end--
		}
	}
	s := strings.Join(strings.Fields(text[start:end]), " ")
	if start > 0 {
		s = "…" + s
	}
	if end < len(text) {
		s += "…"
	}
	return s
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// ---------------------------------------------------------------------------
// Related notes
// ---------------------------------------------------------------------------

type Related struct {
	Path   string
	Cos    float64
	Linked string // "→", "←", "↔" or ""
}

func (e *Engine) RelatedNotes(p string, k int) ([]Related, bool) {
	ix := e.IX
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	linked := map[string]string{}
	for _, d := range ix.out[p] {
		linked[d] = "→"
	}
	for _, s := range ix.back[p] {
		if linked[s] == "→" {
			linked[s] = "↔"
		} else {
			linked[s] = "←"
		}
	}
	mv := ix.meanVecLocked(p)
	sem := map[string]float64{}
	if mv != nil {
		for q := range ix.Notes {
			if q == p {
				continue
			}
			if v := ix.meanVecLocked(q); v != nil && len(v) == len(mv) {
				sem[q] = float64(dot(mv, v))
			}
		}
	}
	var out []Related
	for _, s := range topK(sem, k) {
		out = append(out, Related{Path: s.id, Cos: s.score, Linked: linked[s.id]})
		delete(linked, s.id)
	}
	var rest []string
	for q := range linked {
		rest = append(rest, q)
	}
	sort.Strings(rest)
	for _, q := range rest {
		out = append(out, Related{Path: q, Linked: linked[q]})
	}
	return out, mv != nil
}

// afterWrite refreshes the index for touched paths and commits to git if enabled.
func (e *Engine) afterWrite(ctx context.Context, msg string, paths ...string) {
	if _, err := e.Sync(ctx, paths, false); err != nil {
		logf("reindex after write: %v", err)
	}
	if err := e.V.Commit(msg, paths...); err != nil {
		logf("%v", err)
	}
}
