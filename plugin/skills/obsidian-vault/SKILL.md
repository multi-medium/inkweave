---
name: obsidian-vault
description: Work in the user's Obsidian vault through the vaultmcp tools. Use when the user asks about their notes, wants to find, summarise, capture, link, clean up or reorganise notes, or refers to "my vault", "my notes", "Obsidian" or "my second brain".
---

# Working in an Obsidian vault with vaultmcp

The vault is the user's source of truth. Read little, cite precisely, write carefully.

## Finding and reading

1. Start with `search`. It returns snippets, heading paths and neighbouring links, not whole notes.
2. If a hit looks right, call `read_note` with `outline=true`, then `read_note` with `heading=` for the one section you need.
3. Read a whole note only when it is short or the user asked for all of it.
4. Cite every claim as `[[Note name#Heading]]` so the user can jump to it in Obsidian.
5. If `search` says it fell back to keyword search, rephrase with the exact words the notes are likely to use.

## Writing

- New content: `write_note` for a new note, `append_to_note` (with `heading=` when it belongs to a section) for an existing one.
- Changes: `edit_note` with an exact, unique `old` string. Never rewrite a whole note to change one paragraph.
- Replacing a note: `read_note` first, then `write_note` with `overwrite=true` and the `if_match` etag. If the etag is refused, the user edited the note meanwhile: read it again, do not force.
- Metadata: `set_properties` for tags, status, dates. Do not edit frontmatter by hand.
- Reorganising: `move_notes` with `dry_run=true`, show the plan to the user, then run it for real.
- Deleting: `delete_note` moves to `.trash`. Tell the user which notes still link to it.
- A refusal because of the write scope is a setting chosen by the user. Report it; do not try another path.

## Recipes

- **Answer from my notes**: search, read the best sections, answer with citations, say plainly when the notes do not cover the question.
- **Capture**: put new material in the inbox folder the user uses (check `vault_info` for write scope), with `type`, `tags` and `created` properties, and link it to the two or three closest notes found by `search`.
- **Weekly review**: `list_notes` with `sort=modified`, summarise what changed, propose links with `related_notes`.
- **Clean-up**: `vault_audit`, then propose fixes in small batches; apply only what the user approves.
