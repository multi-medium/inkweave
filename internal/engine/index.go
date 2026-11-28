// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"bufio"
	"encoding/gob"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/multi-medium/vault-mcp/internal/embed"
	"github.com/multi-medium/vault-mcp/internal/note"
	"github.com/multi-medium/vault-mcp/internal/vault"
)

const indexVersion = 1

const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// NoteRec is the persisted description of one note.
type NoteRec struct {
	Path  string
	Title string
	MTime int64
	Size  int64
	Hash  string
	Tags  []string
	Links []string // normalized wikilink targets
	HasFM bool
	Props map[string]string
	Words int
}

// ChunkRec is the persisted description of one chunk (text + embedding).
type ChunkRec struct {
	ID      string // path#n
	Path    string
	N       int
	Heading string
	Line    int
	Text    string
	Hash    string // sha of embedInput(title, heading, text); keys the vector cache
	Vec     []float32
}

// Index holds notes, chunks, an in-memory BM25 inverted index, the vector
// store (brute-force cosine) and the link graph.
type Index struct {
	mu sync.RWMutex

	EmbedModel string
	Dim        int
	Notes      map[string]*NoteRec
	Chunks     map[string]*ChunkRec
	ByNote     map[string][]string

	// derived (rebuilt on load)
	post    map[string]map[string]int32
	dl      map[string]int32
	toks    map[string][]string
	totalDL int64
	res     *vault.Resolver
	out     map[string][]string
	unres   map[string][]string
	back    map[string][]string
}

func NewIndex() *Index {
	ix := &Index{}
	ix.reset()
	return ix
}

func (ix *Index) reset() {
	ix.Notes = map[string]*NoteRec{}
	ix.Chunks = map[string]*ChunkRec{}
	ix.ByNote = map[string][]string{}
	ix.post = map[string]map[string]int32{}
	ix.dl = map[string]int32{}
	ix.toks = map[string][]string{}
	ix.totalDL = 0
	ix.res = vault.NewResolver(nil)
	ix.out, ix.unres, ix.back = map[string][]string{}, map[string][]string{}, map[string][]string{}
}

func lexTokens(title, heading string, tags []string, text string) []string {
	var toks []string
	t := note.Tokenize(title)
	toks = append(toks, t...)
	toks = append(toks, t...) // title counts double
	h := note.Tokenize(heading)
	toks = append(toks, h...)
	toks = append(toks, h...)
	if len(tags) > 0 {
		toks = append(toks, note.Tokenize(strings.Join(tags, " "))...)
	}
	toks = append(toks, note.Tokenize(text)...)
	return toks
}

func (ix *Index) indexChunkLocked(n *NoteRec, c *ChunkRec) {
	toks := lexTokens(n.Title, c.Heading, n.Tags, c.Text)
	tf := map[string]int32{}
	for _, t := range toks {
		tf[t]++
	}
	keys := make([]string, 0, len(tf))
	for t, f := range tf {
		m := ix.post[t]
		if m == nil {
			m = map[string]int32{}
			ix.post[t] = m
		}
		m[c.ID] = f
		keys = append(keys, t)
	}
	ix.dl[c.ID] = int32(len(toks))
	ix.totalDL += int64(len(toks))
	ix.toks[c.ID] = keys
}

func (ix *Index) unindexChunkLocked(id string) {
	for _, t := range ix.toks[id] {
		if m := ix.post[t]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(ix.post, t)
			}
		}
	}
	ix.totalDL -= int64(ix.dl[id])
	delete(ix.dl, id)
	delete(ix.toks, id)
}

func (ix *Index) removeNoteLocked(p string) {
	for _, id := range ix.ByNote[p] {
		ix.unindexChunkLocked(id)
		delete(ix.Chunks, id)
	}
	delete(ix.ByNote, p)
	delete(ix.Notes, p)
}

func (ix *Index) addNoteLocked(n *NoteRec, chunks []*ChunkRec) {
	ix.Notes[n.Path] = n
	ids := make([]string, 0, len(chunks))
	for _, c := range chunks {
		ix.Chunks[c.ID] = c
		ids = append(ids, c.ID)
		ix.indexChunkLocked(n, c)
	}
	ix.ByNote[n.Path] = ids
}

func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

func (ix *Index) rebuildGraphLocked() {
	paths := make([]string, 0, len(ix.Notes))
	for p := range ix.Notes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	ix.res = vault.NewResolver(paths)
	ix.out, ix.unres, ix.back = map[string][]string{}, map[string][]string{}, map[string][]string{}
	for _, p := range paths {
		for _, t := range ix.Notes[p].Links {
			dst, _ := ix.res.Resolve(t)
			if dst == "" {
				ix.unres[p] = appendUnique(ix.unres[p], t)
				continue
			}
			if dst == p {
				continue
			}
			ix.out[p] = appendUnique(ix.out[p], dst)
			ix.back[dst] = appendUnique(ix.back[dst], p)
		}
	}
}

func (ix *Index) resetVectorsLocked(model string) {
	for _, c := range ix.Chunks {
		c.Vec = nil
	}
	ix.EmbedModel = model
	ix.Dim = 0
}

type IndexStats struct {
	Notes, Chunks, Embedded, Dim int
	Model                        string
}

func (ix *Index) Stats() IndexStats {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.statsLocked()
}

func (ix *Index) statsLocked() IndexStats {
	st := IndexStats{Notes: len(ix.Notes), Chunks: len(ix.Chunks), Dim: ix.Dim, Model: ix.EmbedModel}
	for _, c := range ix.Chunks {
		if c.Vec != nil {
			st.Embedded++
		}
	}
	return st
}

// ---------------------------------------------------------------------------
// Persistence (gob, atomic)
// ---------------------------------------------------------------------------

type diskIndex struct {
	Version    int
	EmbedModel string
	Dim        int
	Notes      []*NoteRec
	Chunks     []*ChunkRec
}

func (ix *Index) Save(file string) error {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	d := diskIndex{Version: indexVersion, EmbedModel: ix.EmbedModel, Dim: ix.Dim}
	paths := make([]string, 0, len(ix.Notes))
	for p := range ix.Notes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		d.Notes = append(d.Notes, ix.Notes[p])
		for _, id := range ix.ByNote[p] {
			d.Chunks = append(d.Chunks, ix.Chunks[id])
		}
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp := file + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	if err := gob.NewEncoder(w).Encode(&d); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := w.Flush(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, file)
}

// LoadIndex reads a persisted index. A missing/incompatible file yields an
// empty index (everything is then rebuilt by the first sync).
func LoadIndex(file string) (*Index, error) {
	ix := NewIndex()
	if file == "" {
		return ix, nil
	}
	f, err := os.Open(file)
	if err != nil {
		if os.IsNotExist(err) {
			return ix, nil
		}
		return ix, err
	}
	defer f.Close()
	var d diskIndex
	if err := gob.NewDecoder(bufio.NewReaderSize(f, 1<<20)).Decode(&d); err != nil {
		return NewIndex(), fmt.Errorf("unreadable index (%v): rebuilding", err)
	}
	if d.Version != indexVersion {
		return NewIndex(), fmt.Errorf("index version %d is incompatible: rebuilding", d.Version)
	}
	ix.EmbedModel, ix.Dim = d.EmbedModel, d.Dim
	by := map[string][]*ChunkRec{}
	for _, c := range d.Chunks {
		by[c.Path] = append(by[c.Path], c)
	}
	for _, n := range d.Notes {
		cs := by[n.Path]
		sort.Slice(cs, func(i, j int) bool { return cs[i].N < cs[j].N })
		ix.addNoteLocked(n, cs)
	}
	ix.rebuildGraphLocked()
	return ix, nil
}

// ---------------------------------------------------------------------------
// Search primitives (callers hold ix.mu.RLock)
// ---------------------------------------------------------------------------

type scored struct {
	id    string
	score float64
}

func topK(m map[string]float64, k int) []scored {
	out := make([]scored, 0, len(m))
	for id, s := range m {
		out = append(out, scored{id, s})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].id < out[j].id
	})
	if len(out) > k {
		out = out[:k]
	}
	return out
}

func (ix *Index) lexicalLocked(q string, allow func(*NoteRec) bool, k int) []scored {
	toks := note.Unique(note.Tokenize(q))
	n := float64(len(ix.Chunks))
	if n == 0 || len(toks) == 0 {
		return nil
	}
	avg := float64(ix.totalDL) / n
	if avg == 0 {
		avg = 1
	}
	scores := map[string]float64{}
	for _, t := range toks {
		pl := ix.post[t]
		if len(pl) == 0 {
			continue
		}
		df := float64(len(pl))
		idf := math.Log(1 + (n-df+0.5)/(df+0.5))
		for id, tf := range pl {
			c := ix.Chunks[id]
			if c == nil || !allow(ix.Notes[c.Path]) {
				continue
			}
			f := float64(tf)
			scores[id] += idf * f * (bm25K1 + 1) / (f + bm25K1*(1-bm25B+bm25B*float64(ix.dl[id])/avg))
		}
	}
	return topK(scores, k)
}

func dot(a, b []float32) float32 {
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func (ix *Index) semanticLocked(qv []float32, allow func(*NoteRec) bool, k int) []scored {
	scores := map[string]float64{}
	for id, c := range ix.Chunks {
		if len(c.Vec) != len(qv) || !allow(ix.Notes[c.Path]) {
			continue
		}
		scores[id] = float64(dot(c.Vec, qv))
	}
	return topK(scores, k)
}

// meanVecLocked returns the normalized mean of a note's chunk vectors.
func (ix *Index) meanVecLocked(p string) []float32 {
	var sum []float32
	for _, id := range ix.ByNote[p] {
		c := ix.Chunks[id]
		if c == nil || c.Vec == nil {
			continue
		}
		if sum == nil {
			sum = make([]float32, len(c.Vec))
		}
		if len(c.Vec) != len(sum) {
			continue
		}
		for i, x := range c.Vec {
			sum[i] += x
		}
	}
	if sum != nil {
		embed.Normalize(sum)
	}
	return sum
}
