# obsidian-mcp

An MCP server for an Obsidian vault. The agent works with the vault almost as with plain files: it reads the vault's own instructions, skills and agent memory, and searches and reads Markdown. Obsidian does not need to run: the server reads the vault folder directly.

Status: **stage 1 — read-only, stdio.** Writes (`write`, `edit`, `move`, `delete`) and an HTTP mode with tokens come next, see [DESIGN.md](DESIGN.md).

## What it serves

| MCP | What |
|---|---|
| `instructions` | a short tool guide + the vault's instructions file (`AGENTS.md` / `AGENT.md` / `CLAUDE.md`) + the memory index + the list of skills |
| tool `read` | a note or text file with line numbers and an etag; a path or a note name as in `[[…]]` |
| tool `search` | text (like Obsidian search), regex, a Bases filter, fields, sorting, grouping, result limits |
| resources | `vault://guide`, `vault://instructions`, `skill://<name>` and skill files, `memory://<file>` |
| prompts | every skill is a prompt (in Claude Code: `/mcp__obsidian__<name>`) |

The full reference for `search` and the expression language is [internal/server/guide.md](internal/server/guide.md) (also served as `vault://guide`).

Property types are read from the vault's `.obsidian/types.json`, and the templates folder from `.obsidian/templates.json` or the Templater settings; nothing vault-specific is hard-coded.

## Build

```bash
go build -o bin/obsidian-mcp ./cmd/obsidian-mcp
```

Needs Go 1.25+ (the toolchain named in `go.mod` is fetched automatically).

## Run

The config is YAML, see [config.example.yaml](config.example.yaml). Without a config, `-vault` is enough.

Add it to Claude Code:

```bash
claude mcp add obsidian -- /abs/path/bin/obsidian-mcp -config /abs/path/config.yaml
```

Try it without an MCP client:

```bash
bin/obsidian-mcp -vault ~/Notes search '{"where": "file.hasTag(\"project\") && status == \"active\"", "fields": ["up"], "limit": 10}'
```

```bash
bin/obsidian-mcp -vault ~/Notes read "Note name"
```

```bash
bin/obsidian-mcp -config config.yaml instructions
```

## Security (stage 1)

- Every file is opened through `os.Root`: nothing outside the vault folder can be reached, symlinks included.
- Dot folders (`.obsidian`, `.trash`, `.git`, …) and folders listed in `exclude` are neither indexed nor readable.
- Regular expressions are RE2 (linear time, no ReDoS); Bases expressions run in a purpose-built interpreter with a step budget, no `eval`.
- The index refreshes lazily: before a request, if more than 2 seconds have passed, the server compares file sizes and mtimes and re-reads changed files.

## Tests

```bash
go test ./...
```

```bash
go test -run '^$' -fuzz FuzzParse -fuzztime 30s ./internal/query/
```

```bash
go test -run '^$' -fuzz FuzzCleanPath -fuzztime 30s ./internal/vault/
```
