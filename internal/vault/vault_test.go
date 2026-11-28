// SPDX-License-Identifier: AGPL-3.0-or-later

package vault

import (
	"strings"
	"testing"
)

func TestRewriteLinks(t *testing.T) {
	r := NewResolver([]string{"A/Old.md", "B/Other.md"})
	src := "[[Old]] [[A/Old|alias]] [[Old#Titre]] ![[Old]] [[Other]] `[[Old]]`\n"
	out, n := rewriteLinks(src, r, "A/Old.md", "C/New.md")
	want := "[[New]] [[C/New|alias]] [[New#Titre]] ![[New]] [[Other]] `[[Old]]`\n"
	if out != want || n != 4 {
		t.Fatalf("got %q (%d)\nwant %q", out, n, want)
	}
	out, n = rewriteLinks(src, r, "A/Old.md", "C/Old.md") // pure move: names unchanged
	if n != 1 || !strings.Contains(out, "[[C/Old|alias]]") || !strings.Contains(out, "[[Old]]") {
		t.Fatalf("pure move: %q (%d)", out, n)
	}
}

func TestResolverPrefersShortestName(t *testing.T) {
	r := NewResolver([]string{"a/Note.md", "b/nested/Note.md", "Other.md"})
	p, cands := r.Resolve("Note")
	if p != "a/Note.md" || len(cands) != 2 {
		t.Fatalf("ambiguous name: %q %v", p, cands)
	}
	if p, cands = r.Resolve("Other"); p != "Other.md" || cands != nil {
		t.Fatalf("unique name: %q %v", p, cands)
	}
	if p, _ = r.Resolve("missing"); p != "" {
		t.Fatalf("missing resolved to %q", p)
	}
	if p, _ = r.Resolve("nested/Note"); p != "b/nested/Note.md" {
		t.Fatalf("path suffix: %q", p)
	}
}
