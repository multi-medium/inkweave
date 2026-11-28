// SPDX-License-Identifier: AGPL-3.0-or-later

package note

// Names used by the other packages. The parsing code keeps its own
// unexported helpers; these are the ones the vault, the index, and the tools call.

func Hash(s string) string { return sha(s) }

func Etag(content string) string { return etagOf(content) }

func Fold(s string) string { return fold(s) }

func Tokenize(s string) []string { return tokenize(s) }

func Unique(in []string) []string { return uniq(in) }

func TrimMD(p string) string { return trimMD(p) }

func Parse(rel, src string, chunkMax int) *ParsedNote { return parseNote(rel, src, chunkMax) }

func EmbedInput(title, heading, text string) string { return embedInput(title, heading, text) }

func Outline(body string, firstLine int) []OutlineItem { return outlineOf(body, firstLine) }

func ExtractSection(body, heading string) (string, bool) {
	return extractSection(body, heading)
}

func SectionInsertPoint(lines []string, heading string) (int, bool) {
	return sectionInsertPoint(lines, heading)
}

func SplitFrontmatter(src string) (fm []string, body string, bodyLine int, ok bool) {
	return splitFrontmatter(src)
}

func ParseFM(lines []string) []FMEntry { return parseFM(lines) }

func SetProp(fm []FMEntry, key string, v any) ([]FMEntry, error) { return setProp(fm, key, v) }

func RemoveProp(fm []FMEntry, key string) ([]FMEntry, bool) { return removeProp(fm, key) }

func JoinNote(fm []FMEntry, body, nl string) string { return joinNote(fm, body, nl) }

func DetectNL(s string) string { return detectNL(s) }

func MaskCode(s string) string { return maskCode(s) }

func LinkTarget(raw string) (string, bool) { return linkTarget(raw) }

// Wikilinks matches an Obsidian wikilink. Groups: 1 embed mark, 2 target, 3 anchor, 4 alias.
var Wikilinks = wikiRe

// Heading matches an ATX heading line.
var Heading = headingRe
