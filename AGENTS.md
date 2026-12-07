# AGENTS.md

Guidance for coding agents working on this repository.

## What this is

`vaultmcp` is an MCP server that gives AI agents access to an Obsidian vault as plain Markdown files. It reads the vault folder directly; Obsidian does not need to run. It is generic: nothing in the code may depend on one particular vault (folder names, tags, statuses). Vault-specific behaviour comes from the config file or from the vault's own `.obsidian/` settings.

Design and roadmap: [DESIGN.md](DESIGN.md). Current stage: reading and writing over stdio and over HTTP with per-client tokens.

## Layout

- `cmd/vaultmcp/` — the binary: flags, `serve` (MCP over stdio), `http` and `token create|revoke|list` (`http.go`), and the debug subcommands `search`, `read`, `instructions`, `skills`.
- `internal/auth/` — tokens of the HTTP mode: generation and hashes, checking scope and `from` networks, the client address behind trusted proxies, the failure counter and the HTTP middleware.
- `internal/vault/` — the in-memory index: walking the vault, parsing notes (frontmatter, tags, links, headings), link resolution, safe file access through `os.Root`, Unicode NFC handling; atomic writes, moves and the trash (`write.go`); folder listing and folder moves (`folder.go`); rewriting links when notes move (`links.go`).
- `internal/query/` — the Bases expression language: parser (`parse.go`), values (`value.go`), interpreter (`eval.go`), functions and methods (`funcs.go`), filters (`filter.go`).
- `internal/search/` — the `search` tool: text, regex, filter, fields, sorting, grouping and output formatting.
- `internal/server/` — config, MCP wiring (tools, resources, prompts, instructions), the write tools (`write.go`), one-time upload URLs for images and PDFs (`upload.go`), the audit log of every tool call (`audit.go`), the HTTP handler and config reload (`http.go`), token edits in the config file (`tokens.go`), and `guide.md`, the reference served to agents as `vault://guide`.
- `internal/testvault/` — the fixture vault used by all tests.

## Commands

```bash
go build ./...
```

```bash
go vet ./... && go test ./...
```

```bash
gofmt -l .
```

```bash
go test -run '^$' -fuzz FuzzParse -fuzztime 30s ./internal/query/
```

```bash
go test -run '^$' -fuzz FuzzCleanPath -fuzztime 30s ./internal/vault/
```

Try a change against a real vault without an MCP client: `go run ./cmd/vaultmcp -vault <dir> search '{"where": "file.hasTag(\"x\")"}'`.

## Rules

- **English only** in code, comments, docs, commit messages and test names. Non-English text is fine as test data (the fixture deliberately has Cyrillic and NFD file names).
- **Security first.** Every file access goes through the vault's `os.Root`; never build paths with `filepath.Join` on user input and open them directly. Dot folders and excluded folders must stay unreadable and unwritable. Writes go through `vault.Index` (atomic, etag-checked, logged); nothing is ever erased, `delete` moves to the trash. Regex is RE2 only. Expressions run in our interpreter with a step budget — never add anything like `eval`, shell-outs or network access.
- **Reuse tested libraries.** Prefer a well-maintained, widely used module over writing the same thing ourselves; `govulncheck` and Dependabot watch them.
- **Bases compatibility.** The filter language follows Obsidian Bases. Anything beyond Bases is an explicit extension and is listed as such in `internal/server/guide.md`. Unknown functions and methods are parse errors, not silent nulls.
- **Keep `guide.md` in sync.** It is what agents read to use the server; any change to tools, parameters or the expression language updates it in the same change.
- **Few tools.** New behaviour should be a `search` parameter or an expression function before it is a new tool. See DESIGN.md §5 for why.
- **Tests.** Add a case to the table tests (`query_test.go`, `server_test.go`, `http_test.go`, `auth_test.go`) for every new function, parameter or bug fix. If the fixture vault needs a new note, add it to `internal/testvault` and check that existing counts in tests still hold.
- **Tokens.** Never log a token or put one in an error message; only names and hashes. A read token must never reach a write tool.
- **Comments only where they help.** No comment on code that reads plainly. Explain logic that is not clear at first read, and always explain a hack or non-obvious behaviour (why, not what).
- **No personal data.** Examples and fixtures use made-up notes (`Projects/Alpha.md`, `Home.md`), never anyone's real vault.
