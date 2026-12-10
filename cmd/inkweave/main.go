// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/multi-medium/inkweave/internal/embed"
	"github.com/multi-medium/inkweave/internal/engine"
	"github.com/multi-medium/inkweave/internal/mcp"
	"github.com/multi-medium/inkweave/internal/vault"
)

var version = "0.1.0" // overridden at release time with -ldflags "-X main.version=..."

// pluginOption maps a setting to the variable the Claude plugin sets for it:
// the plugin directory accepts only CLAUDE_PLUGIN_OPTION_<userConfig key>.
var pluginOption = map[string]string{
	"VAULT_PATH":        "CLAUDE_PLUGIN_OPTION_VAULT_PATH",
	"VAULT_WRITE_SCOPE": "CLAUDE_PLUGIN_OPTION_WRITE_SCOPE",
	"EMBED_URL":         "CLAUDE_PLUGIN_OPTION_EMBEDDINGS",
	"EMBED_MODEL":       "CLAUDE_PLUGIN_OPTION_EMBED_MODEL",
	"VAULT_EXCLUDE":     "CLAUDE_PLUGIN_OPTION_EXCLUDE",
}

// env reads a setting from its own variable, else from the plugin option
// for it. A value left as "${...}" comes from a plugin host that does not
// fill in user settings (Codex, ChatGPT): it counts as unset.
func env(k, def string) string {
	for _, name := range []string{k, pluginOption[k]} {
		if name == "" {
			continue
		}
		if v := strings.TrimSpace(os.Getenv(name)); v != "" && !strings.HasPrefix(v, "${") {
			return v
		}
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func defaultIndexPath(vaultAbs string) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	h := sha1.Sum([]byte(vaultAbs))
	return filepath.Join(dir, "inkweave", hex.EncodeToString(h[:])[:12]+".gob")
}

func main() {
	log.SetFlags(log.Ltime)
	log.SetPrefix("[inkweave] ")
	log.SetOutput(os.Stderr) // stdout is reserved for the MCP protocol

	var cfg engine.Config
	var exclude, scope, doSearch string
	var showVersion, info bool
	fs := flag.NewFlagSet("inkweave", flag.ExitOnError)
	fs.StringVar(&cfg.Vault, "vault", env("VAULT_PATH", ""), "path to the Obsidian vault (env VAULT_PATH; default: the vault open in Obsidian)")
	fs.StringVar(&cfg.Name, "name", env("VAULT_NAME", ""), "MCP server name (default: vault-<folder>)")
	fs.StringVar(&cfg.EmbedURL, "embed-url", env("EMBED_URL", "auto"), "embeddings server: auto (LM Studio, then Ollama), lmstudio, ollama, off, or an OpenAI-compatible URL (env EMBED_URL)")
	fs.StringVar(&cfg.EmbedModel, "embed-model", env("EMBED_MODEL", ""), "embedding model id (env EMBED_MODEL; empty = auto-detect)")
	fs.StringVar(&cfg.EmbedKey, "embed-key", env("EMBED_API_KEY", ""), "API key, when the endpoint requires one (env EMBED_API_KEY)")
	fs.StringVar(&cfg.DocPrefix, "doc-prefix", env("EMBED_DOC_PREFIX", ""), "prefix added to documents (e.g. \"search_document: \" for nomic)")
	fs.StringVar(&cfg.QueryPrefix, "query-prefix", env("EMBED_QUERY_PREFIX", ""), "prefix added to queries (e.g. \"search_query: \")")
	fs.BoolVar(&cfg.NoEmbed, "no-embed", false, "disable embeddings (BM25 only)")
	fs.BoolVar(&cfg.ReadOnly, "readonly", false, "do not expose write tools")
	fs.StringVar(&exclude, "exclude", env("VAULT_EXCLUDE", ""), "comma-separated folders to ignore (hidden folders are always ignored)")
	fs.StringVar(&scope, "write-scope", env("VAULT_WRITE_SCOPE", ""), "comma-separated folders writes are limited to; empty = the whole vault")
	fs.StringVar(&cfg.IndexPath, "index", env("VAULT_INDEX", ""), "index file (default: user cache directory)")
	fs.IntVar(&cfg.ChunkMax, "chunk-max", 1500, "maximum chunk size in bytes")
	fs.BoolVar(&cfg.GitCommit, "git-commit", false, "commit each write when the vault is a git repository")
	fs.StringVar(&doSearch, "search", "", "CLI mode: index the vault, print results for this query, and exit")
	fs.BoolVar(&info, "info", false, "CLI mode: index the vault, print statistics, and exit")
	fs.BoolVar(&showVersion, "version", false, "print the version and exit")
	fs.Parse(os.Args[1:])

	if showVersion {
		fmt.Println("inkweave", version)
		return
	}
	if cfg.Vault == "" {
		p, err := vault.FindObsidianVault()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: no vault given and %v. Set the vault folder in the plugin settings, or pass --vault.\n", err)
			os.Exit(2)
		}
		log.Printf("using the vault open in Obsidian: %s", p)
		cfg.Vault = p
	}
	switch strings.ToLower(cfg.EmbedURL) {
	case "off", "none", "no", "false":
		cfg.NoEmbed = true
	}
	cfg.Exclude = splitList(exclude)
	cfg.WriteScope = splitList(scope)

	v, err := vault.NewVault(cfg.Vault)
	if err != nil {
		log.Fatalf("invalid vault: %v", err)
	}
	v.Exclude, v.ReadOnly, v.WriteScope, v.GitCommit = cfg.Exclude, cfg.ReadOnly, cfg.WriteScope, cfg.GitCommit
	if cfg.Name == "" {
		cfg.Name = "vault-" + strings.ToLower(strings.ReplaceAll(filepath.Base(v.Root), " ", "-"))
	}
	if cfg.IndexPath == "" {
		cfg.IndexPath = defaultIndexPath(v.Root)
	}
	ix, err := engine.LoadIndex(cfg.IndexPath)
	if err != nil {
		log.Printf("%v", err)
	}
	var emb embed.Embedder
	if !cfg.NoEmbed {
		emb = embed.NewOpenAIEmbedder(cfg.EmbedURL, cfg.EmbedModel, cfg.EmbedKey, cfg.DocPrefix, cfg.QueryPrefix)
	}
	e := engine.NewEngine(v, ix, emb, cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if doSearch != "" || info {
		st, err := e.Sync(ctx, nil, false)
		if err != nil {
			log.Fatalf("sync: %v", err)
		}
		log.Printf("sync: %d notes, %d changed, %d chunks embedded in %s", st.Scanned, st.Changed, st.Embedded, st.Duration.Round(1e6))
		if doSearch != "" {
			out, err := e.SearchQuery(ctx, doSearch)
			if err != nil {
				log.Fatal(err)
			}
			fmt.Println(out)
		}
		if info {
			out, _ := e.InfoText(ctx)
			fmt.Println(out)
		}
		return
	}

	srv := &mcp.Server{Name: cfg.Name, Version: version, Instructions: engine.Instructions, Tools: e.BuildTools()}
	log.Printf("vault %s · %d tools · index %s", v.Root, len(srv.Tools), cfg.IndexPath)
	go func() { // index in the background: the server answers immediately
		st, err := e.Sync(ctx, nil, false)
		if err != nil {
			log.Printf("initial sync: %v", err)
			return
		}
		log.Printf("initial sync: %d notes, %d changed, %d removed, %d chunks embedded in %s",
			st.Scanned, st.Changed, st.Removed, st.Embedded, st.Duration.Round(1e6))
	}()
	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		log.Fatalf("server: %v", err)
	}
}
