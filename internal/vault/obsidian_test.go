// SPDX-License-Identifier: AGPL-3.0-or-later

package vault

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestFindObsidianVault(t *testing.T) {
	dir := t.TempDir()
	closedRecent, open, gone := filepath.Join(dir, "recent"), filepath.Join(dir, "open"), filepath.Join(dir, "gone")
	os.Mkdir(closedRecent, 0o755)
	os.Mkdir(open, 0o755)
	cfg := filepath.Join(dir, "obsidian.json")
	write := func(s string) {
		if err := os.WriteFile(cfg, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	q := strconv.Quote

	write(fmt.Sprintf(`{"vaults":{"a":{"path":%s,"ts":300},"b":{"path":%s,"ts":100,"open":true},"c":{"path":%s,"ts":900,"open":true}}}`,
		q(closedRecent), q(open), q(gone)))
	if got, err := findObsidianVault(cfg); err != nil || got != open {
		t.Fatalf("open vault: got %q, %v", got, err)
	}

	write(fmt.Sprintf(`{"vaults":{"a":{"path":%s,"ts":300},"b":{"path":%s,"ts":100}}}`, q(closedRecent), q(open)))
	if got, err := findObsidianVault(cfg); err != nil || got != closedRecent {
		t.Fatalf("most recent vault: got %q, %v", got, err)
	}

	write(`{"vaults":{}}`)
	if _, err := findObsidianVault(cfg); err == nil {
		t.Fatal("expected an error when Obsidian lists no vault")
	}
	if _, err := findObsidianVault(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("expected an error when Obsidian is not installed")
	}
}
