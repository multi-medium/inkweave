// SPDX-License-Identifier: AGPL-3.0-or-later

package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// FindObsidianVault returns the vault open in Obsidian, or the one opened
// last, from Obsidian's own list of vaults. It lets a user skip the setting.
func FindObsidianVault() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return findObsidianVault(filepath.Join(dir, "obsidian", "obsidian.json"))
}

func findObsidianVault(configFile string) (string, error) {
	b, err := os.ReadFile(configFile)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("Obsidian does not seem to be installed on this computer")
	}
	if err != nil {
		return "", err
	}
	var cfg struct {
		Vaults map[string]struct {
			Path string `json:"path"`
			TS   int64  `json:"ts"`
			Open bool   `json:"open"`
		} `json:"vaults"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return "", fmt.Errorf("unreadable Obsidian settings %s: %w", configFile, err)
	}
	best, bestOpen, bestTS := "", false, int64(-1)
	for _, v := range cfg.Vaults {
		if st, err := os.Stat(v.Path); err != nil || !st.IsDir() {
			continue
		}
		// An open vault wins over a closed one; then the most recent wins.
		if (v.Open && !bestOpen) || (v.Open == bestOpen && v.TS > bestTS) {
			best, bestOpen, bestTS = v.Path, v.Open, v.TS
		}
	}
	if best == "" {
		return "", errors.New("Obsidian has no vault yet")
	}
	return best, nil
}
