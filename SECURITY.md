# Security

inkweave runs as the user who launched it and can read and write that user's vault. Treat the binary, the MCP client, and the embedding endpoint as the same trust boundary.

## What the process is allowed to do

- Read and write Markdown inside the vault directory given by `--vault`.
- Refuse paths that are absolute, that escape the root with `..`, that sit in a hidden or excluded folder, or that resolve through a symlink to a location outside the vault.
- With `--git-commit`, run `git` in the vault and commit only the paths a tool changed. Hooks are not disabled.
- Send chunk text to the URL in `--embed-url`. The default is a localhost endpoint. A remote URL sends note contents off the machine.

## Reporting

If you believe a path check, a write, or the embedding client can be made to touch data outside the vault, report it privately through the repository's security advisory flow once the project is published. Include the version (`inkweave --version`), the operating system, and a minimal vault that reproduces the issue. Do not include the contents of a real vault.
