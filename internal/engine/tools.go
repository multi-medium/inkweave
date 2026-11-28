// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/multi-medium/vault-mcp/internal/mcp"
	"github.com/multi-medium/vault-mcp/internal/note"
	"github.com/multi-medium/vault-mcp/internal/vault"
)

// Instructions is the MCP client hint for how to use the tools.
const Instructions = `Obsidian vault server.
Reading workflow, to keep context small:
1. search — hybrid BM25 + embeddings. Returns short snippets with heading paths, never whole notes.
2. read_note with outline=true, then read_note with heading="…" for the one section you need.
3. note_links and related_notes to follow the link graph and find semantically close notes.
Writing: prefer edit_note, append_to_note, and set_properties over write_note.
Overwriting a note requires the etag returned by read_note (if_match). Renames and moves go
through move_notes, which rewrites [[wikilinks]] across the vault. Use dry_run first.
delete_note moves the note to .trash. Paths are relative to the vault root. The .md extension
and the folder are optional when the note name is unambiguous.
vault_audit reports orphans, missing properties, broken links, duplicate names, and near-duplicates.`

// ---------------------------------------------------------------------------
// schema helpers
// ---------------------------------------------------------------------------

func sObj(props map[string]any, req ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(req) > 0 {
		m["required"] = req
	}
	return m
}
func sStr(d string) map[string]any  { return map[string]any{"type": "string", "description": d} }
func sInt(d string) map[string]any  { return map[string]any{"type": "integer", "description": d} }
func sBool(d string) map[string]any { return map[string]any{"type": "boolean", "description": d} }
func sEnum(d string, vals ...string) map[string]any {
	return map[string]any{"type": "string", "enum": vals, "description": d}
}
func sArr(items any, d string) map[string]any {
	return map[string]any{"type": "array", "items": items, "description": d}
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

func decode(raw json.RawMessage, v any) error {
	if len(trimSpaceBytes(raw)) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func fmtSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func fmtDate(ns int64) string { return time.Unix(0, ns).Format("2006-01-02") }

func tagsStr(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	parts := make([]string, len(tags))
	for i, t := range tags {
		parts[i] = "#" + t
	}
	return strings.Join(parts, " ")
}

func wl(paths []string) string {
	parts := make([]string, len(paths))
	for i, p := range paths {
		parts[i] = "[[" + note.TrimMD(p) + "]]"
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// Tool registry
// ---------------------------------------------------------------------------

func (e *Engine) BuildTools() []mcp.Tool {
	pathArg := sStr("Note path relative to the vault (for example \"Projects/Roadmap\"), or an unambiguous note name.")
	ifMatch := sStr("Optional etag from read_note: the write is refused if the note changed since.")
	tools := []mcp.Tool{
		{Name: "search", Title: "Search notes", ReadOnly: true,
			Description: "Search the vault by meaning and keywords (hybrid BM25 + embeddings, accent-insensitive). Returns the best chunks with note path, heading path, snippet, and graph neighbours — never whole notes. Start here.",
			Schema: sObj(map[string]any{
				"query":         sStr("Natural-language question or keywords."),
				"limit":         sInt("Max results (default 8, max 30)."),
				"mode":          sEnum("hybrid (default), keyword (exact words only) or semantic (meaning only).", "hybrid", "keyword", "semantic"),
				"folder":        sStr("Restrict to a folder prefix, for example \"Projects\"."),
				"tag":           sStr("Restrict to notes with this tag (without #)."),
				"max_per_note":  sInt("Max chunks per note (default 2)."),
				"snippet_chars": sInt("Snippet length (default 350)."),
			}, "query"),
			Handler: e.toolSearch},
		{Name: "read_note", Title: "Read a note", ReadOnly: true,
			Description: "Read a note (or one section with heading=…, or only its outline with outline=true). Returns the etag needed for safe overwrites. Prefer outline + heading over reading whole long notes.",
			Schema: sObj(map[string]any{
				"path":      pathArg,
				"heading":   sStr("Read only this section (heading text or \"A > B\" path), subsections included."),
				"outline":   sBool("Return only the list of headings with line numbers and sizes."),
				"max_chars": sInt("Truncate the output (default 15000)."),
			}, "path"),
			Handler: e.toolRead},
		{Name: "list_notes", Title: "List notes", ReadOnly: true,
			Description: "List notes with size, modification date and tags, optionally filtered by folder or tag.",
			Schema: sObj(map[string]any{
				"folder": sStr("Folder prefix."),
				"tag":    sStr("Tag without #."),
				"sort":   sEnum("path (default), modified (newest first) or size (largest first).", "path", "modified", "size"),
				"limit":  sInt("Max rows (default 100)."),
			}),
			Handler: e.toolList},
		{Name: "note_links", Title: "Links of a note", ReadOnly: true,
			Description: "Outgoing links, broken links and backlinks of a note.",
			Schema:      sObj(map[string]any{"path": pathArg}, "path"),
			Handler:     e.toolLinks},
		{Name: "related_notes", Title: "Related notes", ReadOnly: true,
			Description: "Notes semantically close to a given note (embedding similarity) plus its linked notes.",
			Schema:      sObj(map[string]any{"path": pathArg, "limit": sInt("Default 8.")}, "path"),
			Handler:     e.toolRelated},
		{Name: "vault_info", Title: "Vault overview", ReadOnly: true,
			Description: "Vault statistics: folders, top tags, index and embedding status, write permissions.",
			Schema:      sObj(map[string]any{}),
			Handler:     e.toolInfo},
		{Name: "vault_audit", Title: "Audit the vault", ReadOnly: true,
			Description: "Find what to clean up: notes without properties, orphans, broken links, duplicate names, tiny/untitled notes and near-duplicate notes (by embeddings).",
			Schema: sObj(map[string]any{
				"limit":      sInt("Max items per section (default 20)."),
				"similarity": map[string]any{"type": "number", "description": "Cosine threshold for near-duplicates (default 0.92)."},
			}),
			Handler: e.toolAudit},
		{Name: "reindex", Title: "Reindex", ReadOnly: true,
			Description: "Re-scan the vault now (changes are normally picked up automatically). full=true re-chunks and re-embeds everything.",
			Schema:      sObj(map[string]any{"full": sBool("Rebuild everything.")}),
			Handler:     e.toolReindex},
	}
	if e.V.ReadOnly {
		return tools
	}
	tools = append(tools,
		mcp.Tool{Name: "write_note", Title: "Create or replace a note", Destructive: true,
			Description: "Create a note (parents folders are created). Fails if it exists unless overwrite=true, which also requires if_match (etag from read_note). Include YAML frontmatter in content when relevant.",
			Schema: sObj(map[string]any{
				"path": sStr("Vault-relative path; .md added if missing."), "content": sStr("Full note content."),
				"overwrite": sBool("Replace an existing note (requires if_match)."), "if_match": ifMatch,
			}, "path", "content"),
			Handler: e.toolWrite},
		mcp.Tool{Name: "append_to_note", Title: "Append to a note",
			Description: "Append text at the end of a note, or at the end of a given section (heading=…; a section ends where the next heading of the same or higher level starts, so a parent section includes its subsections).",
			Schema: sObj(map[string]any{
				"path": pathArg, "content": sStr("Markdown to append."),
				"heading": sStr("Append at the end of this section instead of the end of the note."), "if_match": ifMatch,
			}, "path", "content"),
			Handler: e.toolAppend},
		mcp.Tool{Name: "edit_note", Title: "Edit a note", Destructive: true,
			Description: "Replace an exact text in a note. Fails if the text is absent or ambiguous (unless replace_all=true). Cheapest way to modify part of a note.",
			Schema: sObj(map[string]any{
				"path": pathArg, "old": sStr("Exact text to replace (include enough context to be unique)."),
				"new": sStr("Replacement text (may be empty)."), "replace_all": sBool("Replace every occurrence."), "if_match": ifMatch,
			}, "path", "old", "new"),
			Handler: e.toolEdit},
		mcp.Tool{Name: "set_properties", Title: "Set note properties",
			Description: "Add/update/remove YAML frontmatter properties (tags, type, status, dates…) without touching the rest of the note. Values: string, number, boolean or list of strings.",
			Schema: sObj(map[string]any{
				"path": pathArg, "set": map[string]any{"type": "object", "description": "Properties to set, for example {\"type\":\"note\",\"tags\":[\"project\"]}."},
				"remove": sArr(map[string]any{"type": "string"}, "Property names to remove."), "if_match": ifMatch,
			}, "path"),
			Handler: e.toolProps},
		mcp.Tool{Name: "move_notes", Title: "Move / rename notes", Destructive: true,
			Description: "Move or rename notes (or whole folders) and rewrite every [[wikilink]] that points to them. Destination can be a folder (ending with / or existing) to keep the file name. Use dry_run=true to preview.",
			Schema: sObj(map[string]any{
				"moves": sArr(sObj(map[string]any{
					"from": sStr("Existing note or folder."), "to": sStr("New path, or destination folder."),
				}, "from", "to"), "List of moves, applied in order."),
				"dry_run": sBool("Validate and preview without changing anything."),
			}, "moves"),
			Handler: e.toolMove},
		mcp.Tool{Name: "delete_note", Title: "Delete a note (to trash)", Destructive: true,
			Description: "Move a note to the vault's .trash folder (recoverable). Warns about notes that still link to it.",
			Schema:      sObj(map[string]any{"path": pathArg}, "path"),
			Handler:     e.toolDelete},
	)
	return tools
}

// ---------------------------------------------------------------------------
// Read tools
// ---------------------------------------------------------------------------

func (e *Engine) toolSearch(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Query        string `json:"query"`
		Limit        int    `json:"limit"`
		Mode         string `json:"mode"`
		Folder       string `json:"folder"`
		Tag          string `json:"tag"`
		MaxPerNote   int    `json:"max_per_note"`
		SnippetChars int    `json:"snippet_chars"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	r, err := e.Search(ctx, SearchOpts{Query: a.Query, Limit: a.Limit, Mode: a.Mode, Folder: a.Folder,
		Tag: a.Tag, MaxPerNote: a.MaxPerNote, SnippetChars: a.SnippetChars})
	if err != nil {
		return "", err
	}
	return fmtSearch(a.Query, r), nil
}

func fmtSearch(q string, r *SearchResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Search %q — mode %s · %d result(s) · index: %d notes, %d chunks\n", q, r.Mode, len(r.Hits), r.Stats.Notes, r.Stats.Chunks)
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", w)
	}
	if len(r.Hits) == 0 {
		b.WriteString("\nNo results. Try different words, mode=semantic, or drop the filters.\n")
		return b.String()
	}
	b.WriteString("\n")
	for i, h := range r.Hits {
		loc := h.Path
		if h.Heading != "" {
			loc += " › " + h.Heading
		}
		score := fmt.Sprintf("%.3f", h.Score)
		if h.Cos > 0 {
			score += fmt.Sprintf(" · cos %.2f", h.Cos)
		}
		fmt.Fprintf(&b, "%d. %s (L%d) · %s · %s\n", i+1, loc, h.Line, h.Via, score)
		if len(h.Tags) > 0 {
			fmt.Fprintf(&b, "   %s\n", tagsStr(h.Tags))
		}
		if h.Snippet != "" {
			fmt.Fprintf(&b, "   %q\n", h.Snippet)
		}
		if len(h.Similar) > 0 {
			fmt.Fprintf(&b, "   near-duplicate passage also in: %s\n", wl(h.Similar))
		}
		if len(h.Out) > 0 {
			fmt.Fprintf(&b, "   → %s\n", wl(h.Out))
		}
		if len(h.Back) > 0 {
			fmt.Fprintf(&b, "   ← %s\n", wl(h.Back))
		}
	}
	return b.String()
}

func (e *Engine) toolRead(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path     string `json:"path"`
		Heading  string `json:"heading"`
		Outline  bool   `json:"outline"`
		MaxChars int    `json:"max_chars"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	rel, err := e.ResolveNote(a.Path)
	if err != nil {
		return "", err
	}
	src, err := e.V.ReadRaw(rel)
	if err != nil {
		return "", err
	}
	pn := note.Parse(rel, src, e.Cfg.ChunkMax)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\netag: %s · %d characters · %d words", rel, note.Etag(src), len(src), pn.Words)
	if len(pn.Tags) > 0 {
		fmt.Fprintf(&b, " · %s", tagsStr(pn.Tags))
	}
	b.WriteString("\n")
	if len(pn.Props) > 0 {
		keys := make([]string, 0, len(pn.Props))
		for k := range pn.Props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var kv []string
		for _, k := range keys {
			kv = append(kv, k+"="+pn.Props[k])
		}
		fmt.Fprintf(&b, "properties: %s\n", strings.Join(kv, " · "))
	}
	if a.Outline {
		items := note.Outline(pn.Body, pn.BodyLine)
		if len(items) == 0 {
			b.WriteString("(no headings)\n")
		}
		for _, it := range items {
			fmt.Fprintf(&b, "L%d %s %s (%d car.)\n", it.Line, strings.Repeat("#", it.Level), it.Title, it.Chars)
		}
		return b.String(), nil
	}
	content := src
	if a.Heading != "" {
		sec, ok := note.ExtractSection(pn.Body, a.Heading)
		if !ok {
			var hs []string
			for _, it := range note.Outline(pn.Body, pn.BodyLine) {
				hs = append(hs, it.Title)
			}
			return "", fmt.Errorf("heading %q not found in %s. Headings: %s", a.Heading, rel, strings.Join(hs, " | "))
		}
		content = sec
		fmt.Fprintf(&b, "section: %s\n", a.Heading)
	}
	max := a.MaxChars
	if max <= 0 {
		max = 15000
	}
	trunc := ""
	if len(content) > max {
		cut := max
		for cut > 0 && !isRuneStart(content[cut]) {
			cut--
		}
		trunc = fmt.Sprintf("\n[truncated: %d characters left — use outline=true, then heading=…]", len(content)-cut)
		content = content[:cut]
	}
	b.WriteString("---\n")
	b.WriteString(content)
	b.WriteString(trunc)
	return b.String(), nil
}

func (e *Engine) toolList(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Folder string `json:"folder"`
		Tag    string `json:"tag"`
		Sort   string `json:"sort"`
		Limit  int    `json:"limit"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.Limit <= 0 {
		a.Limit = 100
	}
	e.maybeSync(ctx)
	folder := strings.Trim(a.Folder, "/ ")
	tag := strings.ToLower(strings.TrimLeft(a.Tag, "#"))
	e.IX.mu.RLock()
	var rows []*NoteRec
	for _, n := range e.IX.Notes {
		if folder != "" && !vault.HasPrefixFold(n.Path, folder) {
			continue
		}
		if tag != "" {
			ok := false
			for _, t := range n.Tags {
				if strings.ToLower(t) == tag || strings.HasPrefix(strings.ToLower(t), tag+"/") {
					ok = true
				}
			}
			if !ok {
				continue
			}
		}
		rows = append(rows, n)
	}
	e.IX.mu.RUnlock()
	switch a.Sort {
	case "modified":
		sort.Slice(rows, func(i, j int) bool { return rows[i].MTime > rows[j].MTime })
	case "size":
		sort.Slice(rows, func(i, j int) bool { return rows[i].Size > rows[j].Size })
	default:
		sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d note(s)", len(rows))
	if len(rows) > a.Limit {
		fmt.Fprintf(&b, " (showing the first %d)", a.Limit)
		rows = rows[:a.Limit]
	}
	b.WriteString("\n")
	for _, n := range rows {
		fmt.Fprintf(&b, "%s · %s · %s", n.Path, fmtSize(n.Size), fmtDate(n.MTime))
		if len(n.Tags) > 0 {
			fmt.Fprintf(&b, " · %s", tagsStr(n.Tags))
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

func (e *Engine) toolLinks(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	rel, err := e.ResolveNote(a.Path)
	if err != nil {
		return "", err
	}
	e.IX.mu.RLock()
	defer e.IX.mu.RUnlock()
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", rel)
	out := append([]string(nil), e.IX.out[rel]...)
	back := append([]string(nil), e.IX.back[rel]...)
	unres := append([]string(nil), e.IX.unres[rel]...)
	sort.Strings(out)
	sort.Strings(back)
	fmt.Fprintf(&b, "Outgoing (%d): %s\n", len(out), orNone(wl(out)))
	fmt.Fprintf(&b, "Backlinks (%d): %s\n", len(back), orNone(wl(back)))
	if len(unres) > 0 {
		var ts []string
		for _, t := range unres {
			ts = append(ts, "[["+t+"]]")
		}
		fmt.Fprintf(&b, "Broken (%d): %s\n", len(unres), strings.Join(ts, ", "))
	}
	return b.String(), nil
}

func orNone(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func (e *Engine) toolRelated(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path  string `json:"path"`
		Limit int    `json:"limit"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.Limit <= 0 {
		a.Limit = 8
	}
	rel, err := e.ResolveNote(a.Path)
	if err != nil {
		return "", err
	}
	items, hasVec := e.RelatedNotes(rel, a.Limit)
	var b strings.Builder
	fmt.Fprintf(&b, "Notes related to %s\n", rel)
	if !hasVec {
		b.WriteString("warning: no embeddings for this note; only explicit links are listed\n")
	}
	if len(items) == 0 {
		b.WriteString("None.\n")
	}
	for _, it := range items {
		l := it.Linked
		if l == "" {
			l = " "
		}
		if it.Cos > 0 {
			fmt.Fprintf(&b, "%s cos %.2f  %s\n", l, it.Cos, it.Path)
		} else {
			fmt.Fprintf(&b, "%s link       %s\n", l, it.Path)
		}
	}
	b.WriteString("(→ this note links to · ← linked from · ↔ both)\n")
	return b.String(), nil
}

func (e *Engine) toolInfo(ctx context.Context, raw json.RawMessage) (string, error) {
	e.maybeSync(ctx)
	ix := e.IX
	ix.mu.RLock()
	st := ix.statsLocked()
	folders := map[string]int{}
	tags := map[string]int{}
	for _, n := range ix.Notes {
		top := "(root)"
		if i := strings.Index(n.Path, "/"); i > 0 {
			top = n.Path[:i]
		}
		folders[top]++
		for _, t := range n.Tags {
			tags[strings.ToLower(t)]++
		}
	}
	ix.mu.RUnlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Vault : %s\n", e.V.Root)
	fmt.Fprintf(&b, "Notes: %d · chunks: %d · embedded: %d/%d", st.Notes, st.Chunks, st.Embedded, st.Chunks)
	if st.Model != "" {
		fmt.Fprintf(&b, " (model %s, dim %d)", st.Model, st.Dim)
	}
	b.WriteString("\n")
	switch {
	case e.Emb == nil:
		b.WriteString("Embeddings: disabled (keyword search only)\n")
	case e.embedDown():
		fmt.Fprintf(&b, "Embeddings: unavailable — %s\n", e.embedErr())
	default:
		fmt.Fprintf(&b, "Embeddings: active (%s)\n", e.Cfg.EmbedURL)
	}
	type kv struct {
		k string
		n int
	}
	sorted := func(m map[string]int, max int) []kv {
		var out []kv
		for k, n := range m {
			out = append(out, kv{k, n})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].n != out[j].n {
				return out[i].n > out[j].n
			}
			return out[i].k < out[j].k
		})
		if len(out) > max {
			out = out[:max]
		}
		return out
	}
	var fs []string
	for _, x := range sorted(folders, 30) {
		fs = append(fs, fmt.Sprintf("%s (%d)", x.k, x.n))
	}
	fmt.Fprintf(&b, "Folders: %s\n", strings.Join(fs, ", "))
	var ts []string
	for _, x := range sorted(tags, 25) {
		ts = append(ts, fmt.Sprintf("#%s (%d)", x.k, x.n))
	}
	fmt.Fprintf(&b, "Tags: %s\n", orNone(strings.Join(ts, ", ")))
	if e.V.ReadOnly {
		b.WriteString("Writes: disabled (read-only)\n")
	} else if len(e.V.WriteScope) > 0 {
		fmt.Fprintf(&b, "Writes: limited to %s\n", strings.Join(e.V.WriteScope, ", "))
	} else {
		b.WriteString("Writes: allowed anywhere in the vault\n")
	}
	if e.V.GitCommit {
		b.WriteString("Git: each write is committed\n")
	}
	return b.String(), nil
}

var untitledRe = regexp.MustCompile(`(?i)^(sans titre|untitled|nouvelle note|new note)( \d+)?$`)

func (e *Engine) toolAudit(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Limit      int     `json:"limit"`
		Similarity float64 `json:"similarity"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.Limit <= 0 {
		a.Limit = 20
	}
	if a.Similarity <= 0 {
		a.Similarity = 0.92
	}
	e.maybeSync(ctx)
	ix := e.IX
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	paths := make([]string, 0, len(ix.Notes))
	for p := range ix.Notes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var noFM, orphans, tiny, untitled []string
	for _, p := range paths {
		n := ix.Notes[p]
		if !n.HasFM {
			noFM = append(noFM, p)
		}
		if len(ix.out[p]) == 0 && len(ix.back[p]) == 0 {
			orphans = append(orphans, p)
		}
		if n.Words < 15 {
			tiny = append(tiny, fmt.Sprintf("%s (%d words)", p, n.Words))
		}
		if untitledRe.MatchString(n.Title) {
			untitled = append(untitled, p)
		}
	}
	section := func(b *strings.Builder, title string, items []string) {
		fmt.Fprintf(b, "\n## %s : %d\n", title, len(items))
		for i, it := range items {
			if i >= a.Limit {
				fmt.Fprintf(b, "… and %d more\n", len(items)-a.Limit)
				break
			}
			fmt.Fprintf(b, "- %s\n", it)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Audit of %d notes", len(paths))
	var broken []string
	for _, p := range paths {
		for _, t := range ix.unres[p] {
			broken = append(broken, fmt.Sprintf("%s → [[%s]]", p, t))
		}
	}
	var dups []string
	for _, name := range ix.res.Names() {
		if c := ix.res.Named(name); len(c) > 1 {
			dups = append(dups, strings.Join(c, "  |  "))
		}
	}
	section(&b, "Broken links", broken)
	section(&b, "Duplicate note names", dups)
	section(&b, "Orphan notes (no incoming or outgoing links)", orphans)
	section(&b, "Notes without properties", noFM)
	section(&b, "Very short notes", tiny)
	section(&b, "Untitled notes", untitled)

	type vec struct {
		p string
		v []float32
	}
	var vs []vec
	for _, p := range paths {
		if v := ix.meanVecLocked(p); v != nil {
			vs = append(vs, vec{p, v})
		}
	}
	if len(vs) == 0 {
		b.WriteString("\n## Near-duplicates: not evaluated (no embeddings available)\n")
		return b.String(), nil
	}
	if len(vs) > 3000 {
		b.WriteString("\n## Near-duplicates: vault is too large for an exhaustive comparison\n")
		return b.String(), nil
	}
	type pair struct {
		a, b string
		c    float64
	}
	var pairs []pair
	for i := 0; i < len(vs); i++ {
		for j := i + 1; j < len(vs); j++ {
			if len(vs[i].v) != len(vs[j].v) {
				continue
			}
			if c := float64(dot(vs[i].v, vs[j].v)); c >= a.Similarity {
				pairs = append(pairs, pair{vs[i].p, vs[j].p, c})
			}
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].c > pairs[j].c })
	var ps []string
	for _, p := range pairs {
		ps = append(ps, fmt.Sprintf("%.3f  %s  ≈  %s", p.c, p.a, p.b))
	}
	section(&b, fmt.Sprintf("Near-duplicates (cosine ≥ %.2f)", a.Similarity), ps)
	return b.String(), nil
}

func (e *Engine) toolReindex(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Full bool `json:"full"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	st, err := e.Sync(ctx, nil, a.Full)
	if err != nil {
		return "", err
	}
	s := e.IX.Stats()
	msg := fmt.Sprintf("Sync in %s: %d notes read, %d changed, %d removed, %d chunks embedded (%d/%d total)",
		st.Duration.Round(time.Millisecond), st.Scanned, st.Changed, st.Removed, st.Embedded, s.Embedded, s.Chunks)
	if st.EmbedErr != "" {
		msg += "\nwarning: embeddings: " + st.EmbedErr
	}
	return msg, nil
}

// ---------------------------------------------------------------------------
// Write tools
// ---------------------------------------------------------------------------

func (e *Engine) exactPath(rel string) (string, bool) {
	e.IX.mu.RLock()
	p, ok := e.IX.res.Lookup(strings.ToLower(note.TrimMD(rel)))
	e.IX.mu.RUnlock()
	if ok {
		return p, true
	}
	if _, ok := e.V.Stat(rel); ok {
		return rel, true
	}
	return rel, false
}

func checkEtag(src, ifMatch string) error {
	if ifMatch != "" && note.Etag(src) != ifMatch {
		return errors.New("the note changed since it was read (etag mismatch): read it again with read_note before retrying")
	}
	return nil
}

func ensureNL(s, nl string) string {
	if s == "" || strings.HasSuffix(s, "\n") {
		return s
	}
	return s + nl
}

func (e *Engine) toolWrite(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		Overwrite bool   `json:"overwrite"`
		IfMatch   string `json:"if_match"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	e.V.Lock()
	defer e.V.Unlock()
	rel, err := e.V.NotePath(a.Path)
	if err != nil {
		return "", err
	}
	rel, exists := e.exactPath(rel)
	if err := e.V.CheckWrite(rel); err != nil {
		return "", err
	}
	verb := "created"
	if exists {
		if !a.Overwrite {
			return "", fmt.Errorf("%s already exists: use edit_note or append_to_note, or overwrite=true with if_match", rel)
		}
		if a.IfMatch == "" {
			return "", errors.New("overwrite=true requires if_match (the etag from read_note) so an unread version is not overwritten")
		}
		cur, err := e.V.ReadRaw(rel)
		if err != nil {
			return "", err
		}
		if err := checkEtag(cur, a.IfMatch); err != nil {
			return "", err
		}
		verb = "replaced"
	}
	content := ensureNL(a.Content, "\n")
	if err := e.V.WriteFile(rel, content); err != nil {
		return "", err
	}
	e.afterWrite(ctx, "write "+rel, rel)
	return fmt.Sprintf("note %s: %s (%d characters) — etag %s", verb, rel, len(content), note.Etag(content)), nil
}

func isListLine(l string) bool {
	t := strings.TrimLeft(l, " \t")
	if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "+ ") {
		return true
	}
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	return i > 0 && i+1 < len(t) && t[i] == '.' && t[i+1] == ' '
}

func (e *Engine) toolAppend(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Heading string `json:"heading"`
		IfMatch string `json:"if_match"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Content) == "" {
		return "", errors.New("empty content")
	}
	e.V.Lock()
	defer e.V.Unlock()
	rel, err := e.ResolveNote(a.Path)
	if err != nil {
		return "", err
	}
	if err := e.V.CheckWrite(rel); err != nil {
		return "", err
	}
	src, err := e.V.ReadRaw(rel)
	if err != nil {
		return "", err
	}
	if err := checkEtag(src, a.IfMatch); err != nil {
		return "", err
	}
	nl := note.DetectNL(src)
	add := strings.TrimRight(strings.ReplaceAll(a.Content, "\r\n", "\n"), "\n")
	if nl == "\r\n" {
		add = strings.ReplaceAll(add, "\n", "\r\n")
	}
	var out string
	if a.Heading == "" {
		base := strings.TrimRight(src, "\r\n \t")
		switch {
		case base == "":
			out = add + nl
		default:
			sep := nl + nl
			lastLine := base[strings.LastIndex(base, "\n")+1:]
			if isListLine(lastLine) && isListLine(strings.SplitN(add, "\n", 2)[0]) {
				sep = nl
			}
			out = base + sep + add + nl
		}
	} else {
		lines := strings.Split(src, "\n")
		pt, ok := note.SectionInsertPoint(lines, a.Heading)
		if !ok {
			pn := note.Parse(rel, src, e.Cfg.ChunkMax)
			var hs []string
			for _, it := range note.Outline(pn.Body, pn.BodyLine) {
				hs = append(hs, it.Title)
			}
			return "", fmt.Errorf("heading %q not found in %s. Headings: %s", a.Heading, rel, strings.Join(hs, " | "))
		}
		before := append([]string(nil), lines[:pt]...)
		after := lines[pt:]
		var ins []string
		lastLine := strings.TrimRight(before[len(before)-1], "\r")
		firstAdd := strings.SplitN(add, "\n", 2)[0]
		isHeadingLine := note.Heading.MatchString(lastLine)
		if strings.TrimSpace(lastLine) != "" && !(isListLine(lastLine) && isListLine(firstAdd)) && !isHeadingLine {
			ins = append(ins, strings.TrimSuffix(nl, "\n"))
		}
		if isHeadingLine {
			ins = append(ins, strings.TrimSuffix(nl, "\n"))
		}
		ins = append(ins, strings.Split(add, "\n")...)
		if len(after) > 0 && strings.TrimSpace(after[0]) != "" {
			ins = append(ins, strings.TrimSuffix(nl, "\n"))
		}
		out = strings.Join(append(append(before, ins...), after...), "\n")
	}
	if err := e.V.WriteFile(rel, out); err != nil {
		return "", err
	}
	e.afterWrite(ctx, "append "+rel, rel)
	where := "end of note"
	if a.Heading != "" {
		where = fmt.Sprintf("section %q", a.Heading)
	}
	return fmt.Sprintf("appended to %s (%s) — etag %s", rel, where, note.Etag(out)), nil
}

func (e *Engine) toolEdit(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path       string `json:"path"`
		Old        string `json:"old"`
		New        string `json:"new"`
		ReplaceAll bool   `json:"replace_all"`
		IfMatch    string `json:"if_match"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.Old == "" {
		return "", errors.New("`old` cannot be empty")
	}
	if a.Old == a.New {
		return "", errors.New("`old` and `new` are identical")
	}
	e.V.Lock()
	defer e.V.Unlock()
	rel, err := e.ResolveNote(a.Path)
	if err != nil {
		return "", err
	}
	if err := e.V.CheckWrite(rel); err != nil {
		return "", err
	}
	src, err := e.V.ReadRaw(rel)
	if err != nil {
		return "", err
	}
	if err := checkEtag(src, a.IfMatch); err != nil {
		return "", err
	}
	n := strings.Count(src, a.Old)
	if n == 0 {
		return "", fmt.Errorf("text not found in %s (check spaces, newlines, and accents; re-read the note if needed)", rel)
	}
	if n > 1 && !a.ReplaceAll {
		return "", fmt.Errorf("%d occurrences in %s: add context to `old`, or set replace_all=true", n, rel)
	}
	var out string
	if a.ReplaceAll {
		out = strings.ReplaceAll(src, a.Old, a.New)
	} else {
		out = strings.Replace(src, a.Old, a.New, 1)
	}
	if err := e.V.WriteFile(rel, out); err != nil {
		return "", err
	}
	e.afterWrite(ctx, "edit "+rel, rel)
	return fmt.Sprintf("%s updated (%d replacement(s)) — etag %s", rel, n, note.Etag(out)), nil
}

func (e *Engine) toolProps(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path    string         `json:"path"`
		Set     map[string]any `json:"set"`
		Remove  []string       `json:"remove"`
		IfMatch string         `json:"if_match"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if len(a.Set) == 0 && len(a.Remove) == 0 {
		return "", errors.New("nothing to do: provide `set` and/or `remove`")
	}
	e.V.Lock()
	defer e.V.Unlock()
	rel, err := e.ResolveNote(a.Path)
	if err != nil {
		return "", err
	}
	if err := e.V.CheckWrite(rel); err != nil {
		return "", err
	}
	src, err := e.V.ReadRaw(rel)
	if err != nil {
		return "", err
	}
	if err := checkEtag(src, a.IfMatch); err != nil {
		return "", err
	}
	nl := note.DetectNL(src)
	fmLines, body, _, has := note.SplitFrontmatter(src)
	var fm []note.FMEntry
	if has {
		fm = note.ParseFM(fmLines)
	}
	keys := make([]string, 0, len(a.Set))
	for k := range a.Set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := a.Set[k]
		if lk := strings.ToLower(k); lk == "tags" || lk == "tag" {
			var list []any
			switch x := v.(type) {
			case string:
				for _, f := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == ' ' }) {
					list = append(list, strings.TrimLeft(f, "#"))
				}
			case []any:
				for _, it := range x {
					list = append(list, strings.TrimLeft(fmt.Sprint(it), "#"))
				}
			default:
				return "", errors.New("tags: expected a list of strings")
			}
			v = list
		}
		if fm, err = note.SetProp(fm, k, v); err != nil {
			return "", err
		}
	}
	var removed []string
	for _, k := range a.Remove {
		var ok bool
		if fm, ok = note.RemoveProp(fm, k); ok {
			removed = append(removed, k)
		}
	}
	out := note.JoinNote(fm, body, nl)
	if out == src {
		return fmt.Sprintf("no changes in %s", rel), nil
	}
	if err := e.V.WriteFile(rel, out); err != nil {
		return "", err
	}
	e.afterWrite(ctx, "properties "+rel, rel)
	return fmt.Sprintf("properties of %s updated (set: %s; removed: %s) — etag %s",
		rel, orNone(strings.Join(keys, ", ")), orNone(strings.Join(removed, ", ")), note.Etag(out)), nil
}

type moveArg struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (e *Engine) planMove(m moveArg) (from, to string, folder bool, err error) {
	if m.From == "" || m.To == "" {
		return "", "", false, errors.New("`from` and `to` are required")
	}
	if c, cerr := e.V.CleanRel(m.From); cerr == nil && e.V.IsDir(c) {
		f := strings.TrimSuffix(c, "/")
		t, err := e.V.CleanRel(m.To)
		if err != nil {
			return "", "", false, err
		}
		if e.V.Excluded(f) || e.V.Excluded(t) {
			return "", "", false, errors.New("hidden or excluded folder")
		}
		if e.V.IsDir(t) && !strings.HasSuffix(m.To, "/") && !strings.EqualFold(f, t) {
			t = path.Join(t, path.Base(f)) // move into an existing folder
		}
		return f, t, true, nil
	}
	from, err = e.ResolveNote(m.From)
	if err != nil {
		return "", "", false, err
	}
	toRaw := strings.TrimSpace(m.To)
	if strings.HasSuffix(toRaw, "/") || e.V.IsDir(strings.Trim(toRaw, "/")) {
		d, err := e.V.CleanRel(strings.TrimSuffix(toRaw, "/"))
		if err != nil {
			return "", "", false, err
		}
		if e.V.Excluded(d) {
			return "", "", false, errors.New("hidden or excluded folder")
		}
		to = path.Join(d, path.Base(from))
	} else if to, err = e.V.NotePath(toRaw); err != nil {
		return "", "", false, err
	}
	return from, to, false, nil
}

func (e *Engine) toolMove(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Moves  []moveArg `json:"moves"`
		DryRun bool      `json:"dry_run"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if len(a.Moves) == 0 {
		return "", errors.New("`moves` is empty")
	}
	if a.DryRun {
		e.maybeSync(ctx)
	}
	e.V.Lock()
	defer e.V.Unlock()
	var b strings.Builder
	var gitPaths []string
	done := 0
	for i, m := range a.Moves {
		from, to, folder, err := e.planMove(m)
		if err == nil {
			err = e.V.CheckWrite(from, to)
		}
		if err != nil {
			if a.DryRun {
				fmt.Fprintf(&b, "failed #%d %s → %s: %v\n", i+1, m.From, m.To, err)
				continue
			}
			fmt.Fprintf(&b, "failed #%d %s → %s: %v\n", i+1, m.From, m.To, err)
			fmt.Fprintf(&b, "stopped after %d successful move(s).\n", done)
			e.Sync(ctx, nil, false)
			e.V.Commit("move", gitPaths...)
			return b.String(), errors.New(strings.TrimSpace(b.String()))
		}
		if a.DryRun {
			if folder {
				fmt.Fprintf(&b, "• folder %s/ → %s/ (wikilinks in affected notes will be rewritten)\n", from, to)
				continue
			}
			e.IX.mu.RLock()
			nb := len(e.IX.back[from])
			e.IX.mu.RUnlock()
			_, exists := e.V.Stat(to)
			extra := ""
			if exists && !strings.EqualFold(from, to) {
				extra = " — destination already exists"
			}
			rename := ""
			if !strings.EqualFold(path.Base(note.TrimMD(from)), path.Base(note.TrimMD(to))) {
				rename = " (rename: wikilinks will be rewritten)"
			}
			fmt.Fprintf(&b, "• %s → %s · %d backlink(s)%s%s\n", from, to, nb, rename, extra)
			continue
		}
		if folder {
			results, others, err := e.V.MoveFolder(from, to)
			for _, r := range results {
				for _, w := range r.Warnings {
					fmt.Fprintf(&b, "  warning: %s\n", w)
				}
			}
			links := 0
			for _, r := range results {
				links += r.Links
			}
			if err != nil {
				fmt.Fprintf(&b, "failed #%d folder %s → %s: %v\n", i+1, from, to, err)
				e.Sync(ctx, nil, false)
				e.V.Commit("move folder", from, to)
				return b.String(), errors.New(strings.TrimSpace(b.String()))
			}
			fmt.Fprintf(&b, "folder %s/ → %s/: %d note(s), %d other file(s), %d link(s) rewritten\n", from, to, len(results), len(others), links)
			gitPaths = append(gitPaths, from, to)
			done++
			continue
		}
		r, err := e.V.MoveNote(from, to)
		if err != nil {
			fmt.Fprintf(&b, "failed #%d %s → %s: %v\n", i+1, from, to, err)
			fmt.Fprintf(&b, "stopped after %d successful move(s).\n", done)
			e.Sync(ctx, nil, false)
			e.V.Commit("move", gitPaths...)
			return b.String(), errors.New(strings.TrimSpace(b.String()))
		}
		fmt.Fprintf(&b, "%s → %s", from, to)
		if r.Links > 0 {
			fmt.Fprintf(&b, " · %d link(s) rewritten in %d note(s)", r.Links, len(r.Updated))
		}
		b.WriteString("\n")
		for _, w := range r.Warnings {
			fmt.Fprintf(&b, "  warning: %s\n", w)
		}
		gitPaths = append(gitPaths, from, to)
		gitPaths = append(gitPaths, r.Updated...)
		done++
	}
	if a.DryRun {
		return "Dry run (nothing was changed):\n" + b.String(), nil
	}
	if _, err := e.Sync(ctx, nil, false); err != nil {
		logf("sync after move: %v", err)
	}
	if err := e.V.Commit("move", gitPaths...); err != nil {
		logf("%v", err)
	}
	return b.String(), nil
}

func (e *Engine) toolDelete(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	e.V.Lock()
	defer e.V.Unlock()
	rel, err := e.ResolveNote(a.Path)
	if err != nil {
		return "", err
	}
	if err := e.V.CheckWrite(rel); err != nil {
		return "", err
	}
	e.IX.mu.RLock()
	back := append([]string(nil), e.IX.back[rel]...)
	e.IX.mu.RUnlock()
	dest, err := e.V.Trash(rel)
	if err != nil {
		return "", err
	}
	e.afterWrite(ctx, "delete "+rel, rel)
	msg := fmt.Sprintf("%s moved to %s (recoverable)", rel, dest)
	if len(back) > 0 {
		sort.Strings(back)
		msg += fmt.Sprintf("\nwarning: %d note(s) still link to it: %s", len(back), wl(back))
	}
	return msg, nil
}
