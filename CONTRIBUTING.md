# Contributing

vaultmcp is a small program on purpose. Changes should keep it that way.

## Setup

Go 1.22 or later. From a checkout of the module root:

```bash
go test ./...
```

`make test` runs the suite with the race detector. `make build` produces a `vaultmcp` binary in the working directory. That binary is gitignored.

## What to keep

- The standard library is the dependency budget. A new module needs a reason that the standard library cannot cover, stated in the pull request.
- User-facing text is English: flags, logs, tool descriptions, errors, and this repository's docs.
- A write path must keep the checks that are already there: relative paths, the symlink boundary, `if_match` on overwrite, and atomic rename. Do not add a tool that deletes a note in place.
- Behaviour changes need a test. The existing tests use a temporary vault; follow that instead of pointing tests at a real notes folder.

## Commits

One concern per commit, with a message that says why the change exists. Do not commit built binaries, index files, or vault contents.

## License

By contributing, you agree that your contribution is licensed under the GNU Affero General Public License v3.0 or later, the same license as the rest of the project.
