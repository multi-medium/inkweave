// SPDX-License-Identifier: AGPL-3.0-or-later

package note

import (
	"fmt"
	"strings"
	"testing"
)

var pricing = "---\ntype: prompt\ntags: [product, pricing]\n---\n# Pricing\n\nQuote engine for field teams. Field teams own the quote. See [[Simulator]] and [[Projects/Refactor|the refactor]].\n\n## Rules\n\nA lot can be assigned to only one owner.\n\n```go\n// [[NotALink]] #notatag\n```\n"
var simulator = "The simulator prices a site vehicle. #product/sim\n"

func TestParseNote(t *testing.T) {
	p := parseNote("Projects/Pricing.md", pricing, 1500)
	if !p.HasFM || p.Props["type"] != "prompt" {
		t.Fatalf("frontmatter: %+v", p.Props)
	}
	if got := strings.Join(p.Tags, ","); got != "product,pricing" {
		t.Fatalf("tags = %q (inline tag in code block must be ignored)", got)
	}
	if got := strings.Join(p.Links, ","); got != "Simulator,Projects/Refactor" {
		t.Fatalf("links = %q (link in code block must be ignored)", got)
	}
	if len(p.Chunks) != 1 || !strings.Contains(p.Chunks[0].Text, "owner") {
		// the two short sections are merged into one chunk
		t.Fatalf("chunks = %+v", p.Chunks)
	}
	s := parseNote("Simulator.md", simulator, 1500)
	if len(s.Tags) != 1 || s.Tags[0] != "product/sim" {
		t.Fatalf("inline tag: %v", s.Tags)
	}
}

func TestChunkingBoundsAndHeadings(t *testing.T) {
	var b strings.Builder
	b.WriteString("# A\n\n")
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, "Paragraph %d with accented text café naïve résumé to fill the chunk.\n\n", i)
	}
	b.WriteString("## B\n\n" + strings.Repeat("mot ", 600) + "\n")
	cs := chunkBody(b.String(), 1, 500)
	if len(cs) < 5 {
		t.Fatalf("expected several chunks, got %d", len(cs))
	}
	for _, c := range cs {
		if len(c.Text) > 500+60 { // merged heading line may add a few bytes
			t.Fatalf("chunk too big: %d", len(c.Text))
		}
	}
	last := cs[len(cs)-1]
	if last.Heading != "A > B" {
		t.Fatalf("heading path = %q", last.Heading)
	}
	for _, c := range cs {
		if !strings.Contains(c.Text, "\uFFFD") {
			continue
		}
		t.Fatalf("invalid utf-8 cut in %q", c.Text)
	}
}

func TestExtractSectionAndInsertPoint(t *testing.T) {
	body := "# T\nintro\n## A\na1\n### A1\nx\n## B\nb1\n"
	sec, ok := extractSection(body, "A")
	if !ok || !strings.Contains(sec, "### A1") || strings.Contains(sec, "b1") {
		t.Fatalf("section A = %q", sec)
	}
	if sec, ok = extractSection(body, "T > A > A1"); !ok || strings.Contains(sec, "a1") {
		t.Fatalf("section A1 = %q", sec)
	}
	lines := strings.Split(body, "\n")
	pt, ok := sectionInsertPoint(lines, "A")
	if !ok || lines[pt-1] != "x" {
		t.Fatalf("insert point %d (%q)", pt, lines[pt-1])
	}
}

func TestFrontmatterRoundtrip(t *testing.T) {
	src := "---\n# comment\ntitle: My title\ntags:\n  - a\n  - b\nstatus: draft\n---\nBody\n"
	fmLines, body, _, ok := splitFrontmatter(src)
	if !ok || body != "Body\n" {
		t.Fatal("split failed")
	}
	fm := parseFM(fmLines)
	if got := joinNote(fm, body, "\n"); got != src {
		t.Fatalf("untouched roundtrip differs:\n%q\n%q", got, src)
	}
	fm, _ = setProp(fm, "status", "done")
	fm, _ = setProp(fm, "date", "2026-10-27")
	fm, _ = setProp(fm, "titre: x", []any{"a: b", "c"})
	fm, removed := removeProp(fm, "title")
	if !removed {
		t.Fatal("title not removed")
	}
	out := joinNote(fm, body, "\n")
	for _, want := range []string{"# comment\n", "status: done\n", "date: 2026-10-27\n", "tags:\n  - a\n  - b\n", `  - "a: b"` + "\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "My title") {
		t.Fatal("removed key still present")
	}
}

// ---------------------------------------------------------------------------
// links and moves
// ---------------------------------------------------------------------------

func TestTokenizeFoldsAccentsAndDropsStopwords(t *testing.T) {
	got := strings.Join(tokenize("The stratégie des idées"), " ")
	if got != "strategie idee" {
		t.Fatalf("tokens = %q", got)
	}
	if tokenize("a") != nil {
		t.Fatal("single letters must be dropped")
	}
}
