# Privacy

Inkweave runs on your computer. MultiMedium does not receive, collect or store any of your data. There is no account, no telemetry, and no analytics.

- **Your notes** are read and written in the folder you choose (or the vault open in Obsidian). They stay there.
- **The search index** is stored in your user cache folder, under `inkweave/`. Delete that folder to remove it.
- **Search by meaning** sends the text of your notes to the embeddings server set in the plugin settings. By default that is LM Studio or Ollama on your own computer (`127.0.0.1`), so nothing leaves it. If you set a remote URL instead, that service receives your notes under its own privacy policy.
- **Installation**: the Claude plugin downloads the server from the npm registry (`registry.npmjs.org`) the first time it starts. npm sees that download as it sees any other.
- **Your AI assistant** (Claude, Codex…) receives the excerpts of your notes that it asks Inkweave for, to answer you. Its provider's privacy policy applies to that conversation.

Questions: open an issue at https://github.com/multi-medium/inkweave/issues.
