# vaultmcp

**Give your AI agents your Obsidian vault.** `vaultmcp` is an [MCP](https://modelcontextprotocol.io) server that lets Claude, Devin and other agents read and search an Obsidian vault as plain Markdown files, and follow your vault's own rules for how notes are kept.

- **No Obsidian needed.** It reads the vault folder directly, so it works on a server while your laptop is off.
- **Your vault explains itself.** On connect the agent gets your `AGENTS.md` (or `CLAUDE.md`) and the list of your skills, so it knows your folders, tags and habits without you repeating them.
- **One search tool that does it all.** Text search works like Obsidian's search box. Filters use the same expression language as Obsidian [Bases](https://help.obsidian.md/bases), so a `filters:` block from a `.base` file can be pasted as is.
- **Edits like code.** `edit` replaces an exact fragment, as coding agents already do; `move` rewrites links across the vault, as Obsidian does; `delete` only moves to the trash.
- **Raw Markdown.** No rendering, no Canvas, no plugins. What the agent reads is what is on disk.

> **Status: early.** Stage 3: reading and writing over stdio, or remotely over HTTPS with per-client tokens. OAuth sign-in is next. See [DESIGN.md](DESIGN.md) for the plan.

## Quick start

You need [Go](https://go.dev/dl/) 1.26 or newer.

```bash
go install github.com/tochka/vaultmcp/cmd/vaultmcp@latest
```

Check that it sees your vault:

```bash
vaultmcp -vault ~/Notes search '{"text": "meeting", "limit": 5}'
```

Add it to Claude Code:

```bash
claude mcp add vault -- vaultmcp -vault ~/Notes
```

Then ask Claude something like *"find my active projects and what happened in them this week"*.

## What the agent gets

| | |
|---|---|
| **Instructions** | A short guide to the tools, then your vault's instructions file (`AGENTS.md` or `CLAUDE.md`) and a list of your skills. Clients such as Claude Code put this into the agent's context automatically. |
| **`read`** | One note or text file with line numbers. Accepts a path (`Projects/Alpha.md`) or a note name as you would write it in a link (`Alpha`). A folder (`Projects`, or `/` for the vault root) is listed instead: subfolders with their note counts, files with their tags. |
| **`search`** | Text, regex and Bases filters, with fields to show, sorting, grouping and limits. |
| **`edit`** | Replace an exact fragment of a note: text, a frontmatter property, a new line under a heading. |
| **`write`** | Create a note or file. Overwriting needs the `etag` from the last `read`, so a change made meanwhile is not lost. Images and PDFs (a screenshot, say) come in base64 or, from an agent with a shell, through a one-time upload URL for `curl`. |
| **`move`** | Rename or move a note or a whole folder and rewrite the links to the moved notes in every note. |
| **`delete`** | Move a note to the trash folder; lists the notes whose links it breaks. |
| **Skills** | Every folder with a `SKILL.md` becomes a resource (`skill://<name>`) and a prompt (a slash command in Claude Code). |
| **Guide** | `vault://guide` — the full reference for search and the expression language. |

## Search examples

The examples below show the JSON a client sends; agents build these themselves after reading the guide.

Words, like the Obsidian search box (case-insensitive substrings, `"exact phrase"`, `-exclude`):

```json
{"text": "budget \"next quarter\" -draft"}
```

Active projects with their parent note, newest first:

```json
{"where": "file.hasTag(\"project\") && status == \"active\"", "fields": ["up"], "sort": [{"property": "file.mtime", "direction": "DESC"}]}
```

All tags with counts, or all values of a property:

```json
{"group_by": "file.tags"}
```

```json
{"where": "file.hasProperty(\"status\")", "group_by": "status"}
```

Notes linking to `Home`:

```json
{"where": "file.hasLink(link(\"Home\"))"}
```

The latest date mentioned in the `Log` section of each project:

```json
{"where": "file.hasTag(\"project\")", "fields": ["last = file.section(\"Log\").dates().max()"]}
```

Results show how many notes matched in total. Use `limit` (notes, default 50) and `lines` (matching lines per note, default 5) to keep answers short.

## Configuration

A YAML file, all optional except `vault`. See [config.example.yaml](config.example.yaml).

```yaml
vault: /path/to/vault
instructions: [AGENTS.md, CLAUDE.md]   # first file found is sent to the agent
skills: [.agents/skills]               # folders with <skill>/SKILL.md
exclude: [Private]                     # never indexed or readable
hide_from_search: [Templates]          # searchable only when asked for
timezone: Europe/London                # for today() and dates without a zone
trash: .trash                          # where delete moves files
read_only: false                       # true leaves out edit, write, move and delete
audit_log: /var/log/vaultmcp/audit.jsonl  # every tool call as a JSON line, outside the vault; default: stderr
```

```bash
vaultmcp -config config.yaml
```

Things read from the vault's `.obsidian/` folder, so you do not have to configure them:
- property types (`types.json`), so numbers and dates compare correctly;
- the templates folder (core Templates or Templater), hidden from search by default so templates do not show up as real notes;
- the link format for new links (`newLinkFormat`), used when `move` rewrites a link that would no longer resolve.

### Changes while it runs

Nothing needs a restart when the vault changes, including when another program or container (Obsidian Sync, Syncthing, git) writes to it. Before a request, if the index is more than 2 seconds old, the server walks the vault, compares each note's size and mtime and re-reads only the notes that changed. Links, backlinks and tags are updated in the same pass. Because nothing depends on file-system notifications, this also works where they do not arrive: network shares (NFS, SMB), Docker Desktop bind mounts, and a vault shared between containers through a volume. The `.obsidian/` settings above, the instructions file and the skills folders are picked up the same way.

The config file is re-read within a second of an edit, so `token create` and `revoke`, `read_only`, `exclude`, `hide_from_search`, `timezone`, `instructions`, `skills`, `trash`, `write_limit`, `http.trusted_proxies` and `http.public_url` apply without a restart. `vault`, `http.listen` and `audit_log` (or `write_log`) take effect only on a restart; the server logs a warning when they change. If an edit leaves the file invalid, the server keeps the last valid settings, and the HTTP mode refuses every request until the file is fixed, so that a broken edit cannot leave a revoked token working. Over stdio the client's session keeps the tools, instructions and skills it started with; the other settings still apply to it.

## Remote mode

Run the server where the vault is synced (a VPS, a home server) and connect from claude.ai, Claude Code, Managed Agents or Devin. Each client gets its own token: read or write, optionally accepted only from listed networks, revoked with one command.

```bash
vaultmcp -config vaultmcp.yaml token create claude-ai -from 160.79.104.0/21   # read-only, from Anthropic's network
vaultmcp -config vaultmcp.yaml token create laptop -scope write
vaultmcp -config vaultmcp.yaml token list
vaultmcp -config vaultmcp.yaml token revoke laptop
vaultmcp -config vaultmcp.yaml http                                           # serves https://…/mcp behind a proxy
```

`token create` prints the token once (`vmcp_…`) and stores only its sha256 hash in the config. A running server re-reads the config within a second, so new and revoked tokens apply without a restart (see [Changes while it runs](#changes-while-it-runs)). Clients send the token as a header: `Authorization: Bearer vmcp_…`. A read token sees only `read` and `search`.

```yaml
http:
  listen: [127.0.0.1:8080]          # default
  trusted_proxies: [127.0.0.1]      # whose X-Forwarded-For to believe for `from`
  public_url: https://vault.example.com  # optional: host of upload URLs (default: from the request)
auth:
  tokens:                           # written by `token create`
    - name: claude-ai
      hash: sha256:…
      scope: read                   # read | write
      from: [160.79.104.0/21]       # optional
    - name: inbox-bot
      hash: sha256:…
      scope: write
      write_paths: [Inbox]          # optional: folders a write token may change (token create -write-paths)
write_limit:                        # per client, per hour; 0 means no limit
  files_per_hour: 100               # new files (default 100)
  bytes_per_hour: 52428800          # bytes written by write and edit (default 50 MiB)
```

Write tokens are limited three ways. The instructions file (`AGENTS.md`/`CLAUDE.md` in the vault root) and the `skills` folders cannot be changed through the server at all: they are sent to every agent as instructions, so an edited one would be a prompt injection that persists for every later session; edit them by hand. `write_paths` keeps a token to some folders (moves need both ends inside them, and links in notes outside are left for you to fix). `write_limit` caps new files and bytes written per client per hour (a client may use its hour at once, then it refills gradually), so a runaway agent cannot fill the vault, and every synced device, with large files.

The audit log (`audit_log`, formerly `write_log`, which still works) records every tool call as one JSON line, read-only mode included: the token name as `client`, the tool, `outcome` (`ok` or `refused`), and for `read` the requested and resolved path (or the folder listed), `offset`, `limit` and bytes returned; for `search` the `text`, `regex` and `where` (each cut to 200 characters), `group_by`, the number of notes matched and bytes returned; for the write tools the path and the sizes before and after. Note content and tokens are never logged. So you can tell which notes an agent read and what it searched for, which a reverse proxy's access log (`POST /mcp 200`) cannot show:

```json
{"time":"…","level":"INFO","msg":"call","client":"claude-ai","tool":"read","outcome":"ok","path":"Alpha","resolved":"Projects/Alpha.md","bytes":412}
{"time":"…","level":"INFO","msg":"call","client":"claude-ai","tool":"search","outcome":"ok","text":"meeting","where":"file.hasTag(\"project\")","matched":3,"bytes":980}
```

Failed token checks are counted per client address. A valid token is always served, even from an address that has used up its failures: claude.ai connectors share Anthropic's network with every other user, so a limit that blocked the address would let anyone lock out your agent. Once an address has 20 failures in 10 minutes, further wrong tokens from it get 429 until the window passes; requests without any token are not counted.

**With Docker and Caddy** ([deploy/](deploy/)): Caddy gets a Let's Encrypt certificate and forwards only `/mcp` requests that carry a token of the right shape, and the one-time upload URLs of `write`; vaultmcp runs in a read-only `scratch` container (nothing but the binary) with no capabilities and no route to the internet, and sees only the vault folder. The audit log goes to `deploy/log/audit.jsonl`.

```bash
cd deploy
echo "DOMAIN=mcp.example.com" > .env
echo "VAULT=/srv/vault" >> .env
docker compose pull
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD/config:/config" ghcr.io/tochka/vaultmcp -config /config/vaultmcp.yaml token create claude-ai -from 160.79.104.0/21
docker compose up -d
```

The image `ghcr.io/tochka/vaultmcp` is built by CI for `linux/amd64` and `linux/arm64`. `latest` follows `main`; to update only when you choose, pin a release (`VAULTMCP_TAG=1.2.3` in `.env`) or a commit (`VAULTMCP_TAG=sha-abc1234`). To build the image yourself: `docker build -t ghcr.io/tochka/vaultmcp ..` from `deploy/`.

Open ports 80 and 443 only to the networks your clients use, in the provider's firewall or with nftables, so that the rest of the internet cannot even connect:

```
table inet filter {
  chain input {
    type filter hook input priority 0; policy drop;
    ct state established,related accept
    iif lo accept
    tcp dport 22 accept                                                 # or only your own networks
    tcp dport { 80, 443 } ip saddr { 160.79.104.0/21, 203.0.113.0/24 } accept   # Anthropic + yours
  }
}
```

(Docker publishes ports through its own chains, so with Docker the provider's firewall, or rules in the `DOCKER-USER` chain, are the place for this.) Port 80 is used only for the certificate.

**Connecting clients:**
- claude.ai and Claude Desktop: Settings → Connectors → Add custom connector, URL `https://mcp.example.com/mcp`, with the header `Authorization: Bearer vmcp_…`.
- Claude Code: `claude mcp add --transport http vault https://mcp.example.com/mcp --header "Authorization: Bearer $VAULTMCP_TOKEN"` (keep the token in an environment variable, never in a repository).
- Managed Agents, Devin, scripts: the same URL and header.

## Writing instructions and skills for your vault

The server knows nothing about how you organise notes; your vault tells the agent. A good `AGENTS.md` at the vault root says:
- what the main folders are for, and where new notes go;
- which tags and properties mean what (for example `status` values on projects);
- house rules: how links are written, what goes into a daily note.

Skills are for repeated work — a weekly review, filing an inbox, closing a project. Put the search queries the skill needs right into its `SKILL.md`; the agent will run them through `search`.

## Security

Over stdio the server is a local process, so only programs you start can use it. Run it with `-read-only` (or `read_only: true`) for agents that should not change notes. In remote mode every request needs a token; give write tokens only to clients that need them.

- Files are opened through Go's `os.Root`: nothing outside the vault folder can be read, symlinks included.
- Dot folders (`.obsidian`, `.git`, `.trash`, …) and `exclude` folders cannot be read.
- Writes are atomic (a temporary file renamed over the note), refuse to overwrite a file changed since it was read, refuse frontmatter that is not valid YAML, and never erase: `delete` moves to the trash. The instructions file and skills cannot be changed through the server; write tokens can be kept to folders (`write_paths`) and to a volume per hour (`write_limit`). Every tool call, reads and searches included, is logged outside the vault as a JSON line (refused calls too, at level WARN), so you know what an agent saw and what to roll back from your sync history.
- Regex uses RE2 (no catastrophic backtracking). Filter expressions run in a small interpreter with a step limit; nothing is ever evaluated as code.
- Tokens: 256 random bits, only the hash is stored, compared in constant time; a token can be limited to networks (`from`), and an address with 20 failed attempts in 10 minutes gets 429 for further wrong tokens, while a valid token from it is still served. A wrong token and a right token from the wrong network get the same answer.
- The HTTP transport is stateless: no sessions to hijack, nothing lost on restart.

[DESIGN.md §7](DESIGN.md#7-authentication-and-security) explains the threat model.

## Development

```bash
go test ./...
```

Guidance for coding agents and contributors is in [AGENTS.md](AGENTS.md).

## License

[0BSD](LICENSE): use, copy, change and redistribute the code for any purpose, with or without credit. No warranty.
