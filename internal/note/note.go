// SPDX-License-Identifier: AGPL-3.0-or-later

// Package note parses the Markdown a vault needs: frontmatter, headings,
// wikilinks, tags, and bounded chunks.
package note

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Text helpers
// ---------------------------------------------------------------------------

func sha(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func etagOf(content string) string { return sha(content)[:12] }

var foldMap = strings.NewReplacer(
	"à", "a", "â", "a", "ä", "a", "á", "a", "ã", "a", "å", "a",
	"é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "î", "i", "ï", "i", "ì", "i",
	"ó", "o", "ô", "o", "ö", "o", "ò", "o", "õ", "o",
	"ú", "u", "ù", "u", "û", "u", "ü", "u",
	"ç", "c", "ñ", "n", "œ", "oe", "æ", "ae", "ÿ", "y", "’", "'",
)

// fold lowercases and strips accents.
func fold(s string) string { return foldMap.Replace(strings.ToLower(s)) }

var stopwords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`le la les un une des du de d l et ou en au aux a est sont ce cet cette ces
		se sa son ses sur dans par pour avec sans que qui quoi ne pas plus il elle ils elles on nous vous je tu
		mais donc or ni car si comme the of and to in is are for on with as at by an be this that it or`) {
		m[w] = true
	}
	return m
}()

func isDigits(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return s != ""
}

func stem(t string) string {
	if len(t) > 3 && strings.HasSuffix(t, "s") && !strings.HasSuffix(t, "ss") {
		return t[:len(t)-1]
	}
	return t
}

// tokenize lowercases, folds Latin accents, applies a trailing-s stem, and
// drops English and French stopwords. The stemmer is intentionally shallow:
// it is the same rule for both languages and does not try to be a lemmatizer.
func tokenize(s string) []string {
	s = fold(s)
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		t := b.String()
		b.Reset()
		if stopwords[t] {
			return
		}
		if utf8.RuneCountInString(t) < 2 && !isDigits(t) {
			return
		}
		out = append(out, stem(t))
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Frontmatter (minimal YAML: top-level keys kept as raw lines)
// ---------------------------------------------------------------------------

// FMEntry is one top-level key of a YAML frontmatter, kept as raw lines so
// that untouched entries are written back byte for byte. Key=="" holds
// preamble lines (comments) found before the first key.
type FMEntry struct {
	Key   string
	Lines []string
}

var fmKeyRe = regexp.MustCompile(`^([^\s#:\-][^:]*?):(\s.*|)$`)

// splitFrontmatter returns the raw frontmatter lines and the body.
// bodyLine is the 1-based line number where the body starts.
func splitFrontmatter(src string) (fm []string, body string, bodyLine int, ok bool) {
	if !strings.HasPrefix(src, "---") {
		return nil, src, 1, false
	}
	lines := strings.SplitAfter(src, "\n")
	if strings.TrimRight(lines[0], "\r\n") != "---" {
		return nil, src, 1, false
	}
	for i := 1; i < len(lines); i++ {
		t := strings.TrimRight(lines[i], "\r\n")
		if t == "---" || t == "..." {
			fm = make([]string, 0, i-1)
			for _, l := range lines[1:i] {
				fm = append(fm, strings.TrimRight(l, "\r\n"))
			}
			return fm, strings.Join(lines[i+1:], ""), i + 2, true
		}
	}
	return nil, src, 1, false
}

func parseFM(lines []string) []FMEntry {
	var out []FMEntry
	for _, l := range lines {
		if m := fmKeyRe.FindStringSubmatch(l); m != nil {
			out = append(out, FMEntry{Key: strings.TrimSpace(m[1]), Lines: []string{l}})
			continue
		}
		if len(out) == 0 {
			out = append(out, FMEntry{Key: "", Lines: []string{l}})
			continue
		}
		out[len(out)-1].Lines = append(out[len(out)-1].Lines, l)
	}
	return out
}

func unquote(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func (e FMEntry) inline() string {
	if len(e.Lines) == 0 {
		return ""
	}
	l := e.Lines[0]
	i := strings.Index(l, ":")
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(l[i+1:])
}

// List returns the value as a list (inline [a, b], block "- a", or scalar).
func (e FMEntry) List() []string {
	v := e.inline()
	switch {
	case strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]"):
		inner := strings.TrimSpace(v[1 : len(v)-1])
		if inner == "" {
			return nil
		}
		var out []string
		for _, p := range strings.Split(inner, ",") {
			out = append(out, unquote(strings.TrimSpace(p)))
		}
		return out
	case v == "" || v == "|" || v == ">":
		var out []string
		for _, l := range e.Lines[1:] {
			t := strings.TrimSpace(l)
			if strings.HasPrefix(t, "- ") {
				out = append(out, unquote(strings.TrimSpace(t[2:])))
			}
		}
		return out
	default:
		return []string{unquote(v)}
	}
}

func (e FMEntry) Flat() string { return strings.Join(e.List(), ", ") }

var isoDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2})?)?$`)

func yamlScalar(s string) string {
	if s == "" {
		return `""`
	}
	if isoDateRe.MatchString(s) {
		return s // Obsidian date / datetime property
	}
	needs := strings.ContainsAny(s, ":#\"'[]{}&*!|>%@`,") ||
		s != strings.TrimSpace(s) || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "?") ||
		strings.Contains(s, "\n")
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "~", "on", "off":
		needs = true
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		needs = true
	}
	if !needs {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

func renderProp(key string, v any) ([]string, error) {
	switch x := v.(type) {
	case nil:
		return []string{key + ":"}, nil
	case string:
		return []string{key + ": " + yamlScalar(x)}, nil
	case bool:
		return []string{key + ": " + strconv.FormatBool(x)}, nil
	case float64:
		return []string{key + ": " + strconv.FormatFloat(x, 'f', -1, 64)}, nil
	case []any:
		if len(x) == 0 {
			return []string{key + ": []"}, nil
		}
		lines := []string{key + ":"}
		for _, it := range x {
			lines = append(lines, "  - "+yamlScalar(fmt.Sprint(it)))
		}
		return lines, nil
	}
	return nil, fmt.Errorf("unsupported value type for %q (expected a string, number, boolean, or list of strings)", key)
}

func setProp(fm []FMEntry, key string, v any) ([]FMEntry, error) {
	lines, err := renderProp(key, v)
	if err != nil {
		return fm, err
	}
	for i := range fm {
		if fm[i].Key == key {
			fm[i].Lines = lines
			return fm, nil
		}
	}
	return append(fm, FMEntry{Key: key, Lines: lines}), nil
}

func removeProp(fm []FMEntry, key string) ([]FMEntry, bool) {
	for i := range fm {
		if fm[i].Key == key {
			return append(fm[:i], fm[i+1:]...), true
		}
	}
	return fm, false
}

func joinNote(fm []FMEntry, body, nl string) string {
	if len(fm) == 0 {
		return body
	}
	var b strings.Builder
	b.WriteString("---" + nl)
	for _, e := range fm {
		for _, l := range e.Lines {
			b.WriteString(l + nl)
		}
	}
	b.WriteString("---" + nl)
	b.WriteString(body)
	return b.String()
}

func detectNL(s string) string {
	if i := strings.Index(s, "\n"); i > 0 && s[i-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

// ---------------------------------------------------------------------------
// Code masking, links, tags
// ---------------------------------------------------------------------------

var inlineCodeRe = regexp.MustCompile("`[^`\n]*`")

func isFence(line string) (string, bool) {
	t := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(t, "```") {
		return "```", true
	}
	if strings.HasPrefix(t, "~~~") {
		return "~~~", true
	}
	return "", false
}

func blank(s string) string { return strings.Repeat(" ", len(s)) }

// maskCode blanks fenced and inline code with spaces, keeping byte offsets.
func maskCode(s string) string {
	lines := strings.Split(s, "\n")
	fence := ""
	for i, ln := range lines {
		if f, ok := isFence(ln); ok {
			if fence == "" {
				fence = f
			} else if fence == f {
				fence = ""
			}
			lines[i] = blank(ln)
			continue
		}
		if fence != "" {
			lines[i] = blank(ln)
			continue
		}
		lines[i] = inlineCodeRe.ReplaceAllStringFunc(ln, blank)
	}
	return strings.Join(lines, "\n")
}

// wikiRe groups: 1 "!" embed, 2 target, 3 anchor (#heading or ^block), 4 |alias
var wikiRe = regexp.MustCompile(`(!?)\[\[([^\[\]|#^]*)((?:[#^])[^\[\]|]*)?(\|[^\[\]]*)?\]\]`)

var attachExt = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true, ".webp": true, ".bmp": true,
	".pdf": true, ".mp3": true, ".mp4": true, ".mov": true, ".wav": true, ".m4a": true, ".webm": true,
	".canvas": true, ".base": true, ".excalidraw": true, ".docx": true, ".xlsx": true, ".pptx": true,
	".csv": true, ".json": true, ".zip": true,
}

func trimMD(p string) string {
	if strings.EqualFold(path.Ext(p), ".md") {
		return p[:len(p)-3]
	}
	return p
}

// linkTarget normalizes a wikilink target; ok=false for attachments/empty.
func linkTarget(raw string) (string, bool) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "", false
	}
	if attachExt[strings.ToLower(path.Ext(t))] {
		return "", false
	}
	return trimMD(t), true
}

func extractLinks(masked string) []string {
	var out []string
	for _, m := range wikiRe.FindAllStringSubmatch(masked, -1) {
		if t, ok := linkTarget(m[2]); ok {
			out = append(out, t)
		}
	}
	return uniq(out)
}

var tagRe = regexp.MustCompile(`(?:^|[\s(,;])#([\p{L}_][\p{L}\p{N}_\-/]*)`)
var hexRe = regexp.MustCompile(`^[0-9a-fA-F]{3,8}$`)

// ---------------------------------------------------------------------------
// Sections and chunking
// ---------------------------------------------------------------------------

type section struct {
	heading string // full heading path "A > B"
	title   string // own heading text
	level   int
	line    int
	text    string
}

var headingRe = regexp.MustCompile(`^(#{1,6})[ \t]+(.+?)[ \t]*#*[ \t]*$`)

func splitSections(body string, firstLine int) []section {
	lines := strings.Split(body, "\n")
	var secs []section
	cur := section{line: firstLine}
	var titles [7]string
	var buf []string
	fence := ""
	flush := func() {
		cur.text = strings.Join(buf, "\n")
		secs = append(secs, cur)
		buf = buf[:0]
	}
	for i, ln := range lines {
		lineNo := firstLine + i
		if f, ok := isFence(ln); ok {
			if fence == "" {
				fence = f
			} else if fence == f {
				fence = ""
			}
			buf = append(buf, ln)
			continue
		}
		if fence == "" {
			if m := headingRe.FindStringSubmatch(strings.TrimRight(ln, "\r")); m != nil {
				flush()
				lvl := len(m[1])
				titles[lvl] = strings.TrimSpace(m[2])
				for j := lvl + 1; j <= 6; j++ {
					titles[j] = ""
				}
				var parts []string
				for j := 1; j <= lvl; j++ {
					if titles[j] != "" {
						parts = append(parts, titles[j])
					}
				}
				cur = section{heading: strings.Join(parts, " > "), title: titles[lvl], level: lvl, line: lineNo}
				continue
			}
		}
		buf = append(buf, ln)
	}
	flush()
	return secs
}

// Chunk is a piece of a note: a heading path and a bounded amount of text.
type Chunk struct {
	Heading string
	Text    string
	Line    int
	hTitle  string
	hLevel  int
}

func hardSplit(s string, max int) []string {
	var out []string
	for len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if cut == 0 {
			cut = max
		}
		if i := strings.LastIndexAny(s[:cut], " \n\t"); i > max*6/10 {
			cut = i
		}
		out = append(out, strings.TrimSpace(s[:cut]))
		s = strings.TrimSpace(s[cut:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

func splitLong(text string, max int) []string {
	if len(text) <= max {
		return []string{text}
	}
	var out []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for _, para := range strings.Split(text, "\n\n") {
		if len(para) > max {
			flush()
			out = append(out, hardSplit(para, max)...)
			continue
		}
		if cur.Len()+len(para)+2 > max {
			flush()
		}
		if cur.Len() > 0 {
			cur.WriteString("\n\n")
		}
		cur.WriteString(para)
	}
	flush()
	return out
}

const minChunk = 200

// chunkBody splits a note body by headings, bounds chunk size to max bytes
// and merges tiny consecutive sections so that chunks carry enough context.
func chunkBody(body string, firstLine, max int) []Chunk {
	var pieces []Chunk
	for _, s := range splitSections(body, firstLine) {
		t := strings.TrimSpace(s.text)
		if t == "" {
			continue
		}
		for _, p := range splitLong(t, max) {
			pieces = append(pieces, Chunk{Heading: s.heading, Text: p, Line: s.line, hTitle: s.title, hLevel: s.level})
		}
	}
	var out []Chunk
	for _, p := range pieces {
		if n := len(out); n > 0 && len(out[n-1].Text) < minChunk && len(out[n-1].Text)+len(p.Text)+len(p.hTitle)+8 <= max {
			hl := ""
			if p.hTitle != "" {
				hl = strings.Repeat("#", p.hLevel) + " " + p.hTitle + "\n"
			}
			out[n-1].Text += "\n\n" + hl + p.Text
			continue
		}
		out = append(out, p)
	}
	return out
}

// OutlineItem describes one heading of a note.
type OutlineItem struct {
	Level int
	Title string
	Line  int
	Chars int
}

func outlineOf(body string, firstLine int) []OutlineItem {
	var out []OutlineItem
	for _, s := range splitSections(body, firstLine) {
		if s.level == 0 {
			continue
		}
		out = append(out, OutlineItem{Level: s.level, Title: s.title, Line: s.line, Chars: len(strings.TrimSpace(s.text))})
	}
	return out
}

// extractSection returns the text of the section whose heading matches
// (case-insensitive, by own title or by full "A > B" path), subsections included.
func extractSection(body, heading string) (string, bool) {
	want := strings.ToLower(strings.TrimSpace(strings.TrimLeft(heading, "# ")))
	lines := strings.Split(body, "\n")
	fence := ""
	var titles [7]string
	start, level := -1, 0
	for i, ln := range lines {
		if f, ok := isFence(ln); ok {
			if fence == "" {
				fence = f
			} else if fence == f {
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		m := headingRe.FindStringSubmatch(strings.TrimRight(ln, "\r"))
		if m == nil {
			continue
		}
		lvl := len(m[1])
		if start >= 0 && lvl <= level {
			return strings.Join(lines[start:i], "\n"), true
		}
		titles[lvl] = strings.TrimSpace(m[2])
		for j := lvl + 1; j <= 6; j++ {
			titles[j] = ""
		}
		if start < 0 {
			var parts []string
			for j := 1; j <= lvl; j++ {
				if titles[j] != "" {
					parts = append(parts, titles[j])
				}
			}
			full := strings.ToLower(strings.Join(parts, " > "))
			if strings.ToLower(titles[lvl]) == want || full == want {
				start, level = i, lvl
			}
		}
	}
	if start >= 0 {
		return strings.Join(lines[start:], "\n"), true
	}
	return "", false
}

// sectionEnd returns, for a heading, the line index where an append should be
// inserted (just after the last non-blank line of the section).
func sectionInsertPoint(lines []string, heading string) (int, bool) {
	want := strings.ToLower(strings.TrimSpace(strings.TrimLeft(heading, "# ")))
	fence := ""
	var titles [7]string
	start, level := -1, 0
	end := len(lines)
	for i, ln := range lines {
		if f, ok := isFence(ln); ok {
			if fence == "" {
				fence = f
			} else if fence == f {
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		m := headingRe.FindStringSubmatch(strings.TrimRight(ln, "\r"))
		if m == nil {
			continue
		}
		lvl := len(m[1])
		if start >= 0 && lvl <= level {
			end = i
			break
		}
		titles[lvl] = strings.TrimSpace(m[2])
		for j := lvl + 1; j <= 6; j++ {
			titles[j] = ""
		}
		if start < 0 {
			var parts []string
			for j := 1; j <= lvl; j++ {
				if titles[j] != "" {
					parts = append(parts, titles[j])
				}
			}
			if strings.ToLower(titles[lvl]) == want || strings.ToLower(strings.Join(parts, " > ")) == want {
				start, level = i, lvl
			}
		}
	}
	if start < 0 {
		return 0, false
	}
	pt := end
	for pt > start+1 && strings.TrimSpace(lines[pt-1]) == "" {
		pt--
	}
	return pt, true
}

// ---------------------------------------------------------------------------
// Note parsing
// ---------------------------------------------------------------------------

type ParsedNote struct {
	Path     string
	Title    string
	HasFM    bool
	FM       []FMEntry
	Body     string
	BodyLine int
	Tags     []string
	Links    []string
	Props    map[string]string
	Chunks   []Chunk
	Words    int
}

func parseNote(rel, src string, chunkMax int) *ParsedNote {
	p := &ParsedNote{Path: rel, Title: strings.TrimSuffix(path.Base(rel), path.Ext(rel))}
	fm, body, bodyLine, ok := splitFrontmatter(src)
	p.HasFM, p.Body, p.BodyLine = ok, body, bodyLine
	if ok {
		p.FM = parseFM(fm)
	}
	p.Props = map[string]string{}
	seen := map[string]bool{}
	addTag := func(t string) {
		t = strings.TrimLeft(strings.TrimSpace(t), "#")
		if t == "" || seen[strings.ToLower(t)] {
			return
		}
		seen[strings.ToLower(t)] = true
		p.Tags = append(p.Tags, t)
	}
	for _, e := range p.FM {
		if e.Key == "" {
			continue
		}
		v := e.Flat()
		if len(v) > 200 {
			v = v[:200]
		}
		p.Props[e.Key] = v
		if k := strings.ToLower(e.Key); k == "tags" || k == "tag" {
			for _, t := range e.List() {
				for _, f := range strings.FieldsFunc(t, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
					addTag(f)
				}
			}
		}
	}
	masked := maskCode(body)
	for _, m := range tagRe.FindAllStringSubmatch(masked, -1) {
		if !hexRe.MatchString(m[1]) {
			addTag(m[1])
		}
	}
	p.Links = extractLinks(masked)
	p.Words = len(strings.Fields(body))
	p.Chunks = chunkBody(body, bodyLine, chunkMax)
	return p
}

// embedInput is the text sent to the embedding model (and the lexical index):
// title and heading path give each chunk its context.
func embedInput(title, heading, text string) string {
	var b strings.Builder
	b.WriteString(title)
	if heading != "" {
		b.WriteString(" > ")
		b.WriteString(heading)
	}
	if text != "" {
		b.WriteString("\n")
		b.WriteString(text)
	}
	return b.String()
}
