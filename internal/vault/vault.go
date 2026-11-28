// SPDX-License-Identifier: AGPL-3.0-or-later

// Package vault is the filesystem boundary: path checks, atomic writes,
// wikilink edits, and trash.
package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/multi-medium/vault-mcp/internal/note"
)

// ---------------------------------------------------------------------------
// Link resolver (Obsidian semantics: by name, or by path suffix)
// ---------------------------------------------------------------------------

type Resolver struct {
	byName map[string][]string // lowercase basename -> paths (shortest first)
	byPath map[string]string   // lowercase path without .md -> path
}

func NewResolver(paths []string) *Resolver {
	r := &Resolver{byName: map[string][]string{}, byPath: map[string]string{}}
	for _, p := range paths {
		np := strings.ToLower(note.TrimMD(p))
		r.byPath[np] = p
		name := path.Base(np)
		r.byName[name] = append(r.byName[name], p)
	}
	for k := range r.byName {
		c := r.byName[k]
		sort.Slice(c, func(i, j int) bool {
			if len(c[i]) != len(c[j]) {
				return len(c[i]) < len(c[j])
			}
			return c[i] < c[j]
		})
	}
	return r
}

// Count is the number of notes the resolver knows.
func (r *Resolver) Count() int { return len(r.byPath) }

// Lookup returns the note stored at a lowercased path without the .md suffix.
func (r *Resolver) Lookup(pathKey string) (string, bool) {
	p, ok := r.byPath[pathKey]
	return p, ok
}

// Names returns every note basename the resolver knows, in order.
func (r *Resolver) Names() []string {
	names := make([]string, 0, len(r.byName))
	for name := range r.byName {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Named returns the notes that share a lowercased basename.
func (r *Resolver) Named(name string) []string { return r.byName[name] }

// Resolve returns the target path ("" if none) and, when several notes match,
// the list of candidates (the first one is the one Obsidian would pick).
func (r *Resolver) Resolve(target string) (string, []string) {
	t := strings.ToLower(note.TrimMD(strings.TrimSpace(strings.ReplaceAll(target, "\\", "/"))))
	t = strings.Trim(t, "/")
	if t == "" {
		return "", nil
	}
	if strings.Contains(t, "/") {
		if p, ok := r.byPath[t]; ok {
			return p, nil
		}
		var c []string
		for np, p := range r.byPath {
			if strings.HasSuffix(np, "/"+t) {
				c = append(c, p)
			}
		}
		if len(c) == 0 {
			return "", nil
		}
		sort.Slice(c, func(i, j int) bool {
			if len(c[i]) != len(c[j]) {
				return len(c[i]) < len(c[j])
			}
			return c[i] < c[j]
		})
		if len(c) > 1 {
			return c[0], c
		}
		return c[0], nil
	}
	c := r.byName[t]
	switch len(c) {
	case 0:
		return "", nil
	case 1:
		return c[0], nil
	}
	return c[0], c
}

// rewriteLinks rewrites wikilinks of src that resolve (through r) to oldPath
// so that they point to newPath. Alias and #anchor are preserved. Name-only
// links are left untouched when the note name does not change (a pure move).
func rewriteLinks(src string, r *Resolver, oldPath, newPath string) (string, int) {
	masked := note.MaskCode(src)
	idxs := note.Wikilinks.FindAllStringSubmatchIndex(masked, -1)
	if len(idxs) == 0 {
		return src, 0
	}
	oldBase := path.Base(note.TrimMD(oldPath))
	newBase := path.Base(note.TrimMD(newPath))
	var b strings.Builder
	last, n := 0, 0
	for _, m := range idxs {
		s, e := m[4], m[5]
		if s < 0 {
			continue
		}
		raw := src[s:e]
		norm, ok := note.LinkTarget(raw)
		if !ok {
			continue
		}
		p, _ := r.Resolve(norm)
		if p != oldPath {
			continue
		}
		var nt string
		if strings.Contains(norm, "/") {
			nt = note.TrimMD(newPath)
		} else {
			if oldBase == newBase {
				continue
			}
			nt = newBase
		}
		if strings.EqualFold(path.Ext(strings.TrimSpace(raw)), ".md") {
			nt += ".md"
		}
		lead := raw[:len(raw)-len(strings.TrimLeft(raw, " "))]
		trail := raw[len(strings.TrimRight(raw, " ")):]
		b.WriteString(src[last:s])
		b.WriteString(lead + nt + trail)
		last = e
		n++
	}
	if n == 0 {
		return src, 0
	}
	b.WriteString(src[last:])
	return b.String(), n
}

// ---------------------------------------------------------------------------
// Vault: safe file access, atomic writes, move/rename, trash, git
// ---------------------------------------------------------------------------

type Vault struct {
	Root       string
	Exclude    []string
	ReadOnly   bool
	WriteScope []string
	GitCommit  bool

	wmu sync.Mutex // serializes write operations
}

// Lock and Unlock bracket a write tool so a move cannot interleave with another write.
func (v *Vault) Lock()   { v.wmu.Lock() }
func (v *Vault) Unlock() { v.wmu.Unlock() }

type FileInfo struct {
	Path  string
	MTime int64
	Size  int64
}

func NewVault(root string) (*Vault, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", abs)
	}
	return &Vault{Root: abs}, nil
}

func hiddenPath(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func HasPrefixFold(rel, p string) bool {
	return strings.EqualFold(rel, p) ||
		(len(rel) > len(p) && strings.EqualFold(rel[:len(p)], p) && rel[len(p)] == '/')
}

func (v *Vault) Excluded(rel string) bool {
	if hiddenPath(rel) {
		return true
	}
	for _, p := range v.Exclude {
		p = strings.Trim(strings.TrimSpace(p), "/")
		if p != "" && HasPrefixFold(rel, p) {
			return true
		}
	}
	return false
}

func (v *Vault) CleanRel(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return "", errors.New("empty path")
	}
	if strings.HasPrefix(p, "/") || filepath.IsAbs(p) || (len(p) > 1 && p[1] == ':') {
		return "", errors.New("absolute paths are not allowed; use a path relative to the vault root")
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", errors.New("path escapes the vault")
	}
	return c, nil
}

// NotePath validates a note path and ensures the .md extension.
func (v *Vault) NotePath(p string) (string, error) {
	c, err := v.CleanRel(p)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(path.Ext(c), ".md") {
		c += ".md"
	}
	if v.Excluded(c) {
		return "", fmt.Errorf("hidden or excluded path: %s", c)
	}
	return c, nil
}

// safeAbs returns the absolute path and verifies that, once symlinks are
// resolved, the nearest existing ancestor stays inside the vault.
func (v *Vault) safeAbs(rel string) (string, error) {
	abs := filepath.Join(v.Root, filepath.FromSlash(rel))
	dir := abs
	for {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if real != v.Root && !strings.HasPrefix(real, v.Root+string(filepath.Separator)) {
				return "", errors.New("path escapes the vault through a symlink")
			}
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return abs, nil
}

func (v *Vault) CheckWrite(rels ...string) error {
	if v.ReadOnly {
		return errors.New("vault is read-only (--readonly)")
	}
	if len(v.WriteScope) == 0 {
		return nil
	}
	for _, rel := range rels {
		ok := false
		for _, s := range v.WriteScope {
			s = strings.Trim(strings.TrimSpace(s), "/")
			if s == "" || HasPrefixFold(rel, s) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("write refused outside the allowed scope (%s): %s", strings.Join(v.WriteScope, ", "), rel)
		}
	}
	return nil
}

func (v *Vault) ReadRaw(rel string) (string, error) {
	abs, err := v.safeAbs(rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(abs)
	return string(b), err
}

func (v *Vault) Stat(rel string) (FileInfo, bool) {
	abs, err := v.safeAbs(rel)
	if err != nil {
		return FileInfo{}, false
	}
	st, err := os.Stat(abs)
	if err != nil || st.IsDir() {
		return FileInfo{}, false
	}
	return FileInfo{Path: rel, MTime: st.ModTime().UnixNano(), Size: st.Size()}, true
}

func (v *Vault) IsDir(rel string) bool {
	abs, err := v.safeAbs(rel)
	if err != nil {
		return false
	}
	st, err := os.Stat(abs)
	return err == nil && st.IsDir()
}

// WriteFile writes atomically (temp file + rename), creating parent folders.
func (v *Vault) WriteFile(rel, content string) error {
	abs, err := v.safeAbs(rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(abs); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".vaultmcp-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, abs); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// List returns all indexable notes (.md), skipping hidden and excluded paths.
func (v *Vault) List() ([]FileInfo, error) {
	var out []FileInfo
	err := filepath.WalkDir(v.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(v.Root, p)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if v.Excluded(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(path.Ext(rel), ".md") || v.Excluded(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		out = append(out, FileInfo{Path: rel, MTime: info.ModTime().UnixNano(), Size: info.Size()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// MoveResult describes the effect of a move.
type MoveResult struct {
	From, To string
	Updated  []string // notes whose links were rewritten
	Links    int
	Warnings []string
}

// MoveNote renames/moves a note and rewrites the wikilinks that point to it.
func (v *Vault) MoveNote(from, to string) (*MoveResult, error) {
	list, err := v.List()
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(list))
	for i, f := range list {
		paths[i] = f.Path
	}
	if _, ok := v.Stat(from); !ok {
		return nil, fmt.Errorf("note not found: %s", from)
	}
	caseOnly := strings.EqualFold(from, to) && from != to
	if _, exists := v.Stat(to); exists && !caseOnly && from != to {
		return nil, fmt.Errorf("destination already exists: %s", to)
	}
	if from == to {
		return nil, errors.New("source and destination are the same")
	}
	res := NewResolver(paths)

	absFrom, err := v.safeAbs(from)
	if err != nil {
		return nil, err
	}
	absTo, err := v.safeAbs(to)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(absTo), 0o755); err != nil {
		return nil, err
	}
	if err := os.Rename(absFrom, absTo); err != nil {
		return nil, err
	}

	out := &MoveResult{From: from, To: to}
	for _, p := range paths {
		cur := p
		if p == from {
			cur = to
		}
		src, err := v.ReadRaw(cur)
		if err != nil {
			continue
		}
		ns, n := rewriteLinks(src, res, from, to)
		if n == 0 {
			continue
		}
		if err := v.WriteFile(cur, ns); err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("cannot rewrite links in %s: %v", cur, err))
			continue
		}
		out.Updated = append(out.Updated, cur)
		out.Links += n
	}
	// name collision warning
	base := strings.ToLower(path.Base(note.TrimMD(to)))
	for _, p := range paths {
		if p != from && strings.ToLower(path.Base(note.TrimMD(p))) == base {
			out.Warnings = append(out.Warnings, fmt.Sprintf("the name %q also exists in %s: [[%s]] links become ambiguous", path.Base(note.TrimMD(to)), p, path.Base(note.TrimMD(to))))
			break
		}
	}
	return out, nil
}

// MoveFolder moves a whole folder: notes keep their links consistent,
// other files (attachments) are simply renamed.
func (v *Vault) MoveFolder(from, to string) ([]*MoveResult, []string, error) {
	if HasPrefixFold(to, from) {
		return nil, nil, errors.New("cannot move a folder into itself")
	}
	absFrom, err := v.safeAbs(from)
	if err != nil {
		return nil, nil, err
	}
	var files []string
	_ = filepath.WalkDir(absFrom, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(v.Root, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(files)
	var results []*MoveResult
	var others []string
	for _, f := range files {
		nf := path.Join(to, strings.TrimPrefix(f, strings.TrimSuffix(from, "/")+"/"))
		if strings.EqualFold(path.Ext(f), ".md") && !hiddenPath(f) {
			r, err := v.MoveNote(f, nf)
			if err != nil {
				return results, others, fmt.Errorf("%s : %w", f, err)
			}
			results = append(results, r)
			continue
		}
		a, err := v.safeAbs(f)
		if err != nil {
			return results, others, err
		}
		b, err := v.safeAbs(nf)
		if err != nil {
			return results, others, err
		}
		if _, err := os.Stat(b); err == nil {
			return results, others, fmt.Errorf("destination already exists: %s", nf)
		}
		if err := os.MkdirAll(filepath.Dir(b), 0o755); err != nil {
			return results, others, err
		}
		if err := os.Rename(a, b); err != nil {
			return results, others, err
		}
		others = append(others, nf)
	}
	// prune empty source folders (deepest first)
	var dirs []string
	_ = filepath.WalkDir(absFrom, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		_ = os.Remove(d) // only succeeds when empty
	}
	return results, others, nil
}

// Trash moves a note to <vault>/.trash (Obsidian's own trash folder).
func (v *Vault) Trash(rel string) (string, error) {
	absFrom, err := v.safeAbs(rel)
	if err != nil {
		return "", err
	}
	dest := path.Join(".trash", rel)
	absTo, err := v.safeAbs(dest)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(absTo); err == nil {
		ext := path.Ext(dest)
		dest = strings.TrimSuffix(dest, ext) + time.Now().Format(" 2006-01-02 150405") + ext
		absTo = filepath.Join(v.Root, filepath.FromSlash(dest))
	}
	if err := os.MkdirAll(filepath.Dir(absTo), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(absFrom, absTo); err != nil {
		return "", err
	}
	return dest, nil
}

// Commit commits only the given paths when the vault is a git repository.
// Errors are returned for logging but never fail the write.
func (v *Vault) Commit(msg string, rels ...string) error {
	if !v.GitCommit {
		return nil
	}
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); err != nil {
		return nil
	}
	if _, err := exec.LookPath("git"); err != nil {
		return err
	}
	args := append([]string{"-C", v.Root, "add", "-A", "--"}, rels...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("git add: %v: %s", err, strings.TrimSpace(string(out)))
	}
	args = append([]string{"-C", v.Root, "commit", "-m", "vaultmcp: " + msg, "--"}, rels...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		if strings.Contains(string(out), "nothing to commit") || strings.Contains(string(out), "no changes added") {
			return nil
		}
		return fmt.Errorf("git commit: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
