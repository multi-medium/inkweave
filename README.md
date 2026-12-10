# Inkweave

[![CI](https://github.com/multi-medium/inkweave/actions/workflows/ci.yml/badge.svg)](https://github.com/multi-medium/inkweave/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/multi-medium/inkweave)](https://github.com/multi-medium/inkweave/releases)
[![License: AGPL v3](https://img.shields.io/badge/license-AGPL--3.0-blue)](LICENSE)

**Let an AI agent work in your [Obsidian](https://obsidian.md) vault without flooding its context window and without overwriting your notes.**

Inkweave is an [MCP](https://modelcontextprotocol.io) server in a single Go binary. No Python, no Obsidian plugin, no database. Point it at a folder of Markdown files and connect Claude Code, Claude Desktop, Cursor, or any MCP client.

- **Frugal.** Search returns a snippet, the heading path and the neighbouring links. The agent then asks for an outline, then for one section. It never has to pull whole notes to find an answer.
- **Safe to write.** Overwrites need the etag from `read_note`. Inexact edits are rejected. Deletes go to `.trash`. Moves rewrite `[[wikilinks]]` and can be previewed with `dry_run`. Writes can be limited to chosen folders.
- **Local by default.** Hybrid search (BM25 plus embeddings) works with LM Studio, Ollama, llama.cpp, vLLM, or any OpenAI-compatible endpoint. If the embedding server is down, keyword search keeps working.
- **Made for real vaults.** Accent-insensitive search with English and French stopwords, a link graph, and a `vault_audit` tool that finds broken links, duplicates and orphans.

**Your AI agent, working in your Obsidian vault. Reads only what it needs. Never clobbers a note.**

Ask Claude or Codex *"what did I decide about pricing last spring?"* and get an answer with links to the exact sections, without pasting notes into the chat, without opening Obsidian, and without sending your notes anywhere.

### Install

On the [Releases page](https://github.com/multi-medium/inkweave/releases), download the file for your computer. Each file is the program for that system only. The link is a direct download: no account and no token.

| Your computer | File |
|---|---|
| Mac, Apple silicon (M1 or later) | `inkweave-mac-apple-silicon.mcpb` |
| Mac, Intel | `inkweave-mac-intel.mcpb` |
| Windows | `inkweave-windows.mcpb` |
| Windows on ARM | `inkweave-windows-arm.mcpb` |
| Linux | `inkweave-linux.mcpb` |
| Linux on ARM | `inkweave-linux-arm.mcpb` |

Leave every setting empty to use the vault open in Obsidian, the whole vault for edits, and LM Studio or Ollama when one of them is running.

| Setting | Leave it as is, or… |
|---|---|
| Notes folder | Empty: the vault open in Obsidian. Pick a folder to use another one. |
| Folders the agent may edit | Empty: the whole vault. `Inbox,Drafts` limits writes to those folders. |
| Folders to exclude from search | Empty: every folder. `Archive,Templates` skips those. |
| Search by meaning | `auto`: LM Studio, then Ollama. `lmstudio`, `ollama`, or `off` for keywords only. |
| Embedding model | Empty: the embedding model installed in LM Studio or Ollama. |

**Claude Desktop** is the one that shows these settings as a form. In the app: Settings, Desktop app, Manage next to Extensions, Advanced settings, Install Extension, and choose the file. claude.ai in the browser cannot start a program on your computer.

**Claude Code** and Cowork can install the plugin instead, with no file. It needs [Node.js](https://nodejs.org) 18 or later, and the same settings are on the plugin page:

    /plugin marketplace add multi-medium/inkweave
    /plugin install inkweave@multi-medium

**ChatGPT.** The desktop app, Codex, and the IDE extension share one setup. ChatGPT in the browser cannot start a local program. With Node.js 18 or later, add this to `~/.codex/config.toml`. In the desktop app: Settings, MCP servers, Add server, STDIO, command `npx`, arguments `-y` and `@multi-medium/inkweave`, then Restart.

```toml
[mcp_servers.inkweave]
command = "npx"
args = ["-y", "@multi-medium/inkweave"]
```

To choose a folder, add `[mcp_servers.inkweave.env]` with `VAULT_PATH`. The other names are `VAULT_WRITE_SCOPE`, `VAULT_EXCLUDE`, `EMBED_URL` and `EMBED_MODEL`, matching the table.

**Gemini.** The Gemini app cannot start a local program. Gemini CLI can. With Node.js 18 or later:

    gemini mcp add -s user inkweave npx -y @multi-medium/inkweave

Add `-e VAULT_PATH=/path/to/notes` (and the same names as above) when you need a setting other than the default.

#### Search by meaning

Inkweave always searches by keywords. To also search by meaning ("notes about pricing" finds "how much we charge"), install one embedding model:

- **Ollama**: install [Ollama](https://ollama.com), then run `ollama pull nomic-embed-text`.
- **LM Studio**: in [LM Studio](https://lmstudio.ai), search for `nomic-embed-text-v1.5` in the Discover tab, download it, and turn on the local server (Developer tab).

Inkweave finds the model by itself, applies the prefixes that model expects, and embeds your notes in the background. `vault_info` tells you which model it uses. Until a model is available, search says so and keeps working by keywords.

Cursor, VS Code and any other client: see [Connect a client](#connect-a-client).

### What changes compared to what you use today

| You use today | What goes wrong | With Inkweave |
|---|---|---|
| Copy-pasting notes into the chat | Slow, partial, and the agent never sees the links | The agent searches the whole vault and cites `[[Note#Section]]` |
| A filesystem MCP server | Reads whole files, `write_file` replaces a note with no check | Snippets first, one section at a time; overwrites need an etag, deletes go to `.trash` |
| An Obsidian AI plugin | Locked inside Obsidian, one model, one chat box | Any MCP agent, in your terminal or editor, Obsidian closed |
| Obsidian REST-API bridges | Obsidian must be running with a plugin | One local binary on a folder of Markdown |

## Install the binary

The `.tar.gz` and `.zip` archives on the same [Releases page](https://github.com/multi-medium/inkweave/releases) are the program itself, for an app that does not install a `.mcpb`. Unpack the archive for your system and put `inkweave` on your `PATH`. Or, with Go 1.22 or later:

```bash
go install github.com/multi-medium/inkweave/cmd/inkweave@latest
```

Check it against your vault before wiring a client:

```bash
inkweave --vault "$HOME/notes" --no-embed --info
```

Then connect it, for example to Claude Code:

```bash
claude mcp add notes -- inkweave --vault "$HOME/notes" --write-scope "Inbox,Drafts"
```

More client examples, every flag and the full tool list are below.

## What it is for

Agents fail on a vault in two predictable ways.

They read too much. A search that returns full notes burns the context window on the third question. Inkweave returns a short snippet, the heading path, and the neighbouring links. The agent then asks for an outline, then for one section.

They write too boldly. Replacing a note from memory clobbers edits made in Obsidian a minute earlier. Overwrite requires the etag from `read_note`. An inexact edit is rejected when the text is missing or appears twice. Delete moves the file to `.trash`. A reorganisation can be previewed with `dry_run` before any wikilink is rewritten.

Keyword search keeps working when the embedding server is down. Missing vectors are filled in when it comes back. Changing `--embed-model` re-embeds the vault; identical chunks are not embedded twice, including across restarts.

One process serves one vault. A second vault is a second process, with its own index and its own permissions.

## Layout

```
client ── MCP over stdio ──▶ inkweave ── *.md ──▶ vault (source of truth)
                                │
                                ├─ in-memory index: BM25, vectors, link graph
                                │    stored under the OS user cache directory
                                └─ POST {embed-url}/embeddings
```

Stdout is reserved for JSON-RPC. Logs go to stderr.

## Requirements

- Go 1.22 or later, to build from source
- A folder of Markdown files (an Obsidian vault, or any tree that uses `[[wikilinks]]`)
- Optional: an embeddings server that implements `POST /v1/embeddings`

## Build from source

```bash
go build -trimpath -o inkweave ./cmd/inkweave
go test ./...
```

`make build` does the same. `make test` runs the suite with the race detector.

## Run

```bash
export VAULT="$HOME/notes"   # your vault, not this repository

inkweave --vault "$VAULT" \
  --embed-url http://127.0.0.1:1234/v1 \
  --embed-model text-embedding-3-small
```

Without an embedding server:

```bash
inkweave --vault "$VAULT" --no-embed
```

The same binary can answer one question and exit. Useful for checking the index before wiring a client:

```bash
inkweave --vault "$VAULT" --no-embed --search "quarterly review"
inkweave --vault "$VAULT" --info
inkweave --version
```

## Connect a client

Claude Desktop, Claude Code, ChatGPT and Gemini CLI are covered in [Install](#install). Any other MCP client that launches a stdio server can use the same program. With Node.js installed, `npx -y @multi-medium/inkweave` downloads and starts it.

The examples below run a binary you downloaded or built. Point `--vault` at your notes, and `command` at that binary.

Claude Code:

```bash
claude mcp add notes -- "$PWD/inkweave" \
  --vault "$VAULT" \
  --embed-model text-embedding-3-small \
  --exclude archive \
  --write-scope "Inbox,Drafts"
```

A generic `mcp.json` (Cursor, VS Code, and others use the same shape):

```json
{
  "mcpServers": {
    "notes": {
      "command": "/absolute/path/to/inkweave",
      "args": [
        "--vault", "/absolute/path/to/vault",
        "--embed-model", "text-embedding-3-small",
        "--exclude", "archive"
      ]
    }
  }
}
```

A second vault is a second entry, with its own `--vault`. Give the read-only one `--readonly`. Give the working one `--write-scope` if the agent should not edit the whole tree. Set `--name` when the default `vault-<folder>` would collide.

## Embeddings

`--embed-url` defaults to `auto`: Inkweave asks LM Studio (`http://127.0.0.1:1234/v1`), then Ollama (`http://127.0.0.1:11434/v1`), and uses the first one that has an embedding model. `lmstudio` and `ollama` pick one of them, `off` turns embeddings off, and any other value is the base URL of an OpenAI-compatible API (a llama.cpp server, vLLM, the OpenAI API…). Set `--embed-key` (or `EMBED_API_KEY`) when the endpoint requires a bearer token.

If `--embed-model` is empty, Inkweave picks the first embedding model the server lists (an id containing `embed` or `minilm`, or the word `bge`, `e5` or `gte`), so chat models are never used by mistake. To choose one, list the ids:

```bash
curl -s http://127.0.0.1:11434/v1/models   # Ollama
curl -s http://127.0.0.1:1234/v1/models    # LM Studio
```

Some models were trained with prefixes. When `--doc-prefix` and `--query-prefix` are both empty, Inkweave applies them for nomic (`search_document: ` / `search_query: `), E5 (`passage: ` / `query: `) and mxbai-embed-large. Setting either flag turns this off.

The text of each chunk is sent to that endpoint. Keep the URL on localhost unless you intend to send notes to a remote API.

If the server is down, search falls back to BM25 and says so in the result. Vectors are filled in on a later call. A different model invalidates every vector and rebuilds them.

## Flags

| Flag | Role |
|---|---|
| `--vault` | Vault directory. Default: the vault open in Obsidian. `VAULT_PATH` |
| `--name` | MCP server name. Default `vault-<folder>`. `VAULT_NAME` |
| `--embed-url` | `auto` (default), `lmstudio`, `ollama`, `off`, or an OpenAI-compatible base URL. `EMBED_URL` |
| `--embed-model` | Model id. Empty picks the embedding model the server has. `EMBED_MODEL` |
| `--embed-key` | Bearer token. `EMBED_API_KEY` |
| `--doc-prefix`, `--query-prefix` | Strings prepended before embedding. Empty: the model family's own. `EMBED_DOC_PREFIX`, `EMBED_QUERY_PREFIX` |
| `--no-embed` | BM25 only |
| `--readonly` | Do not advertise write tools |
| `--exclude` | Comma-separated folders to skip. Hidden folders (`.obsidian`, `.trash`, `.git`, …) are always skipped. `VAULT_EXCLUDE` |
| `--write-scope` | Comma-separated folders the write tools may touch. Empty means the whole vault. `VAULT_WRITE_SCOPE` |
| `--index` | Index file. Default is the OS user cache directory, keyed by a hash of the vault path. `VAULT_INDEX` |
| `--chunk-max` | Maximum chunk size in bytes. Default 1500 |
| `--git-commit` | After each write, `git add` and `git commit` only the paths that changed, when the vault is a repository. Hooks run |
| `--search`, `--info` | Index, print, and exit |
| `--version` | Print the version and exit |

## Tools

Read: `search`, `read_note`, `list_notes`, `note_links`, `related_notes`, `vault_info`, `vault_audit`, `reindex`.

Write (omitted with `--readonly`): `write_note`, `append_to_note`, `edit_note`, `set_properties`, `move_notes`, `delete_note`.

`search` accepts `mode` `hybrid` (default), `keyword`, or `semantic`, plus `folder`, `tag`, and a cap on chunks per note. Hybrid ranking is reciprocal-rank fusion of the BM25 list and the cosine list, so neither signal can drown the other just by having a larger raw score.

`read_note` can return the outline, or one heading (subsections included). The etag in the header is what `if_match` checks.

`vault_audit` lists broken wikilinks, duplicate note names, orphans, notes without frontmatter, very short notes, untitled notes, and near-duplicates by embedding cosine. The near-duplicate pass is exhaustive and stops above 3000 embedded notes.

Paths are relative to the vault root. The `.md` suffix and the folder are optional when the note name is unambiguous. A bare name that matches two notes is rejected with the candidates, rather than silently picking one.

## Writes

- `write_note` creates a file. Replacing an existing file requires `overwrite` and `if_match`.
- `edit_note` replaces an exact string. Zero matches is an error. More than one match is an error unless `replace_all` is set.
- `append_to_note` adds text at the end of the note or at the end of a heading. A list item appended to a list stays in the list.
- `set_properties` edits YAML frontmatter keys and writes every other key back as it was stored.
- `move_notes` moves notes or folders and rewrites `[[wikilinks]]` that resolve to them. Aliases and `#anchors` are kept. `dry_run` prints the plan.
- `delete_note` moves the file to `.trash/` and reports notes that still link to it.
- A write is a temp file in the same directory, then `rename`. Paths must stay inside the vault: no absolute paths, no `..`, no hidden or excluded folders, no symlink that resolves outside the root.
- `--git-commit` commits only the paths the tool touched. Other dirty files in the vault are left alone. `git` hooks are not skipped.

## How the index works

Sync is two steps. The first walks the vault, hashes files whose size or mtime changed, and updates notes, BM25 postings, and the link graph under one lock. Search is useful as soon as that step finishes. The second step embeds chunks that have no vector, in batches, and keeps each batch. A long embedding run does not block a search that only needs keywords.

Chunk vectors are cached by a hash of `title + heading + text`. Editing one note re-embeds that note. Restarting the process reloads the cache from a gob file written with a temp file and `rename`. An unreadable or version-mismatched file is discarded and the vault is reindexed.

Chunks follow headings, then split on paragraph boundaries up to `--chunk-max`. A heading path such as `Plan > Risks` is stored with the chunk so a hit can be cited and then read back as a section.

Wikilink resolution follows Obsidian for the cases that matter here: a unique note name, or a path suffix. When several notes share a name, the shortest path is the one a name-only link points at, and the ambiguity is reported. Links inside fenced or inline code are ignored. Attachment extensions (images, pdf, canvas, …) are not notes.

Keyword tokens are lowercased, stripped of Latin accents, and passed through a trailing-s stem. English and French stopwords are removed. That is a search aid for notes written in those languages, not a language detector and not a lemmatizer.

## Limits

- Only `[[wikilinks]]` are rewritten. Markdown links of the form `[label](note.md)` are left as they are.
- Frontmatter support is a small subset: top-level keys, scalars, and lists. Unknown keys are preserved as raw lines. It is not a YAML parser, and it will not round-trip every document a YAML library would accept.
- The index lives in memory, with a gob snapshot. That is comfortable into the tens of thousands of chunks. Past that, the design to move to is a disk-backed vector store, not a larger gob file.
- The MCP implementation covers the tools subset: `initialize`, `ping`, `tools/list`, `tools/call`, and cancellation. It does not implement resources, prompts, or sampling.
- The embedding client is tested against a local fake of the OpenAI HTTP shape. Point it at the server you actually run and confirm `--embed-model` before trusting semantic search on a large vault.

## Repository

```
cmd/inkweave/     command line and process wiring
internal/mcp/     JSON-RPC server (the MCP tools subset)
internal/engine/  sync, hybrid search, tool handlers, in-memory index
internal/vault/   path checks, atomic writes, wikilink edits, trash
internal/note/    Markdown: frontmatter, headings, chunks, tokens
internal/embed/   OpenAI-compatible embeddings client
```

The index stays next to the engine. Sync and search share its lock, and splitting them would only add getters.

## Development

```bash
make test
```

The tests cover parsing, chunking, frontmatter round-trip, wikilink rewrite, moves, hybrid search and fallback, the embedding HTTP client, write safety (including symlinks and write scope), git commits, and a scripted MCP session.

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md). Security reports: [SECURITY.md](SECURITY.md).

## License

Copyright (C) 2026 MultiMedium.

Licensed under the GNU Affero General Public License, version 3 or later. See [LICENSE](LICENSE).

The Affero clause matters if you run a modified copy as a network service: users of that service must be able to get the corresponding source.

## Author

Inkweave is built and maintained by [MultiMedium](https://github.com/multi-medium), an independent consultancy for product, software and AI automation. If you want agents working reliably on your team's knowledge base, [get in touch](https://github.com/multi-medium).
