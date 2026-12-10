// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import "testing"

func TestEnvReadsPluginOptions(t *testing.T) {
	t.Setenv("VAULT_PATH", "")
	t.Setenv("CLAUDE_PLUGIN_OPTION_VAULT_PATH", "/notes")
	if got := env("VAULT_PATH", ""); got != "/notes" {
		t.Fatalf("plugin option not read: %q", got)
	}
	t.Setenv("VAULT_PATH", "/direct")
	if got := env("VAULT_PATH", ""); got != "/direct" {
		t.Fatalf("own variable should win: %q", got)
	}
	t.Setenv("CLAUDE_PLUGIN_OPTION_EMBEDDINGS", "${user_config.embeddings}")
	if got := env("EMBED_URL", "auto"); got != "auto" {
		t.Fatalf("unfilled placeholder should count as unset: %q", got)
	}
	t.Setenv("CLAUDE_PLUGIN_OPTION_EXCLUDE", "Inbox,Drafts")
	if got := env("VAULT_EXCLUDE", ""); got != "Inbox,Drafts" {
		t.Fatalf("plugin option not read: %q", got)
	}
}
