# Changelog

## 0.1.0

First public release.

- MCP tools server for one Obsidian vault: hybrid search, section reads, link graph, and scoped writes.
- BM25 plus an OpenAI-compatible embeddings client, with keyword fallback when the endpoint is down.
- Wikilink rewrite on move and rename, etag checks on overwrite, atomic writes, trash instead of unlink.
- In-memory index persisted as a gob snapshot in the OS user cache directory.
