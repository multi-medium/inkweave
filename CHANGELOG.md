# Changelog

## 0.3.4

One desktop-extension file per computer, attached to the GitHub Release. The plugin is unchanged.

- Each tag uploads `inkweave-mac-apple-silicon.mcpb`, `inkweave-mac-intel.mcpb`, `inkweave-windows.mcpb`, `inkweave-windows-arm.mcpb`, `inkweave-linux.mcpb` and `inkweave-linux-arm.mcpb`. The link is a direct download: no GitHub account and no token. GitHub Packages is not used.
- A bundle contains only that system's binary. Installing it asks for the notes folder, the folders the agent may edit, the folders to exclude from search, search by meaning, and an optional embedding model. Empty still means the vault open in Obsidian.
- The MCP Registry lists those same files.

## 0.3.3

Fixes for starting and stopping the server. Settings, tools and the index are unchanged.

- The plugin starts even when Claude Code runs in a project whose `package.json` npm cannot read, for example a pnpm workspace with `catalog:` versions and npm `overrides` (`npm error code EOVERRIDE`). `npx` read the `package.json` of the current folder before starting the server; the plugin now runs it with `--prefix ${CLAUDE_PLUGIN_ROOT}`, so the user's project no longer matters.
- Ctrl+C (SIGINT) and SIGTERM stop the server, also when started with `npx -y @multi-medium/inkweave`. The server kept waiting on stdin after the signal, and the npm launcher caught its own re-raised signal and never exited. The launcher also forwards SIGHUP (terminal closed).

## 0.3.2

Plugin settings improvements, no change from 0.3.0 on how it works.

- Added a setting to exclude folders from search.
- The plugin reads its settings as `CLAUDE_PLUGIN_OPTION_VAULT_PATH`, `…_WRITE_SCOPE`, `…_EMBEDDINGS`, `…_EMBED_MODEL` and `…_EXCLUDE`, the only names the directory accepts. The server reads them as well as `VAULT_PATH`, `VAULT_WRITE_SCOPE`, `EMBED_URL`, `EMBED_MODEL` and `VAULT_EXCLUDE`, which keep working and take precedence.

## 0.3.1

Plugin packaging that follows the Claude plugin directory rules. The server behaves as in 0.3.0.

- The plugin passes its settings as `CLAUDE_PLUGIN_OPTION_VAULT_PATH`, `…_WRITE_SCOPE`, `…_EMBEDDINGS` and `…_EMBED_MODEL`, the only names the directory accepts. The server reads them as well as `VAULT_PATH`, `VAULT_WRITE_SCOPE`, `EMBED_URL` and `EMBED_MODEL`, which keep working and take precedence.
- Every plugin setting has a default, so the server also starts in Cowork, which skips a server whose settings have none.
- "Search by meaning" is a text setting (`auto`, `lmstudio`, `ollama` or `off`) instead of a list of choices, which the directory refuses when passed to a server.
- Removed the `network` field from `plugin.json`: the directory accepts it only from Verified organizations.
- The release fails when the npm package declares dependencies or install scripts: `npx @multi-medium/inkweave@<version>` runs only the published, provenance-signed package.

## 0.3.0

vaultmcp becomes **Inkweave**, ready for the Claude plugin directory, with nothing to configure.

### Renamed

- The project, the binary, the plugin and the Go module are now `inkweave` (`github.com/multi-medium/inkweave`). The previous name was too close to an existing trademark for the plugin directories.
- The MCP Registry entry is now `io.github.multi-medium/inkweave`.
- The skill is now `inkweave:notes`.
- The search index moves to the `inkweave/` user cache folder: the vault is indexed again, once, on first start.
- Commits made with `--git-commit` start with `inkweave:`.

### Simpler setup

- No setting is required any more. Without a vault path, Inkweave uses the vault open in Obsidian (or the one opened last).
- Search by meaning finds LM Studio or Ollama by itself: `--embed-url` (`EMBED_URL`) now defaults to `auto`, and also accepts `lmstudio`, `ollama` and `off`. Any URL still works as before.
- Only embedding models are picked automatically; chat models listed by LM Studio or Ollama are skipped.
- The prefixes that nomic, E5 and mxbai-embed-large models expect are applied automatically when `--doc-prefix` and `--query-prefix` are empty. Vaults embedded without them are re-embedded once.
- When no embedding model is found, search and `vault_info` say how to install one, and keyword search keeps working.
- The plugin settings are plain choices: notes folder, folders Claude may edit, search by meaning (`auto`, `lmstudio`, `ollama`, `off`), and an optional model.

### Distribution

- The Claude plugin declares its server inline and starts it with `npx -y @multi-medium/inkweave@0.3.0`, instead of downloading an MCPB bundle, which the plugin directory refuses from unverified organizations. The plugin needs Node.js 18 or later.
- New npm package `@multi-medium/inkweave`, with binaries for macOS, Linux and Windows (x64 and arm64), published with provenance by the release workflow.
- The MCPB bundle (`inkweave.mcpb`) is still attached to each release, for Claude Desktop and the MCP Registry.
- The release fails early when `plugin.json` does not pin the version being tagged.
- Added a privacy policy (`PRIVACY.md`) and the plugin directory fields: documentation, support, privacy policy and network hosts.

## 0.2.0

Claude plugin, MCPB bundle and MCP Registry.

- Created a setup process to configure VaultMCP from scratch.
- Added a process to register VaultMCP automatically in the public MCP Registry.

## 0.1.0

First public release.

- MCP tools server for one Obsidian vault: hybrid search, section reads, link graph, and scoped writes.
- BM25 plus an OpenAI-compatible embeddings client, with keyword fallback when the endpoint is down.
- Wikilink rewrite on move and rename, etag checks on overwrite, atomic writes, trash instead of unlink.
- In-memory index persisted as a gob snapshot in the OS user cache directory.
