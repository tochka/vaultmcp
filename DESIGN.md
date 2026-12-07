# Obsidian MCP — design

> Draft v2, 2026-12-06. A generic remote MCP server for any Obsidian vault.
> The agent works with the vault almost as with plain files: it reads the vault's instructions and skills, searches, and edits Markdown.
> How a particular vault is kept is described by the vault itself (AGENTS.md / CLAUDE.md and skills), not by the server.

## 1. Scope

**In scope**
- Raw Markdown in and out. No rendering, no Canvas, no evaluation of ```` ```base ```` blocks.
- The vault's instructions and skills are served through standard MCP primitives: `instructions`, resources, prompts.
- Six tools: `read`, `write`, `edit`, `search`, `move`, `delete`. Everything else is a `search` query described in the vault's skills.
- Search by tags, folders, properties, links, words and regex — the way Obsidian's own search works, with no full-text index. The filter language is taken from Bases.
- Works remotely while the computer running Obsidian is off.

**Out of scope**
- Anything tied to one vault: folder names, tags and statuses come only from the config or from `.obsidian/`.
- Semantic search in v1 (see §9).
- Other attachments: `read` returns images, PDF text and the pictures in a PDF; other binaries only as their type and size. Pages drawn as vectors (charts, diagrams) are not rendered.
- Sync. The server only sees a folder; how the vault gets there (Obsidian Headless, git, Syncthing) is a separate process and is not shipped with the server.

## 2. Prior art

| Project | How it works | Strengths | Weaknesses |
|---|---|---|---|
| **Local REST API plugin** (+ built-in MCP since v4) and wrappers: `mcp-obsidian`, **`obsidian-mcp-server` (cyanheads)** | Calls into a running Obsidian through the plugin | Rich edits (by heading, block ref, frontmatter), errors on ambiguity; path allow/deny lists; JWT/OAuth | **Needs desktop Obsidian running.** No index of its own. The plugin has had high-severity advisories |
| **`mcpvault`** | Direct file access, stdio | Path protection (traversal, symlinks, dotfiles), read-only mode, delete with path confirmation | stdio only, no auth. Search has no tag/folder/property filters. 18 tools |
| **`fx/ob`** | Bun + Docker, vault synced through the official **Obsidian Headless**, REST + MCP over HTTP | Runs without a desktop, watchdog for a stuck `ob sync`, `/readyz` | **No auth.** Search is English embeddings + grep; tag-only filter; no frontmatter |
| **Obsidian Headless** (official, beta) | Obsidian Sync CLI without the app: `ob sync --continuous` | Official sync on a server | Beta; cannot share a device with desktop Sync |
| **Obsidian CLI** (1.12) | Drives the running app | Official `search`, `tags`, `properties` | Needs the desktop app |

**Common problem:** 14–18 tools that models confuse, and none of them serve the vault's own instructions and skills.
We take storage from fx/ob, path protection from mcpvault and cyanheads, and the filter language from Bases.

## 3. Configuration

One file; everything else is a default or detected from `.obsidian/`:

```yaml
vault: /vault

# Agent instructions: the first file that exists
instructions: [AGENTS.md, CLAUDE.md]

# Skill folders: each subfolder with a SKILL.md is a skill. No default.
skills: [.agents/skills]

# Never indexed or served (dot folders such as .obsidian and .git always are)
exclude: []

# Where delete moves a note
trash: .trash

# Indexed but left out of search unless asked for (default: templates folder + trash)
hide_from_search: [Templates]

http:                         # stage 3
  listen: [127.0.0.1:8080]
  trusted_proxies: [127.0.0.1]  # whose X-Forwarded-For counts for `from`

auth:                         # stage 3
  tokens:                     # one token per client; only the sha256 is stored
    - name: claude-ai
      hash: sha256:…
      scope: read             # read | write
      from: [160.79.104.0/21] # optional: accept only from these networks
    - name: laptop
      hash: sha256:…
      scope: write
      from: [203.0.113.0/24]
  oauth:                      # stage 4, see §6
    issuer: https://…
```

**Detected from `.obsidian/`**, so nothing needs to be set by hand:
- property types (`types.json`) → numbers, dates and lists compare correctly in filters;
- templates folder (`templates.json`, Templater settings) → hidden from search by default;
- attachments folder (`app.json → attachmentFolderPath`) → not searched as text;
- link format (`app.json → newLinkFormat`, wikilinks or Markdown) → used by `move`.

## 4. Context: instructions, resources, prompts

MCP has three primitives for context, and we use all three:

| What | MCP primitive | How it reaches the agent |
|---|---|---|
| Instructions file (`AGENTS.md` / `CLAUDE.md`) | **`instructions`** in the `initialize` result + resource `vault://instructions` | Clients that support `instructions` (Claude Code) put it into the system prompt |
| Skills | **resources** `skill://<name>` (the `SKILL.md`; extra files at `skill://<name>/<file>`) | The `name + description` list from skill frontmatter is appended to `instructions`, so the agent knows what exists and when to use it |
| Skills (mirror) | **prompts** `<name>` | In Claude Code these are slash commands `/mcp__<server>__<name>` |
| Server guide | resource `vault://guide` + a short version at the top of `instructions` | How to use the tools and the filter language |

Resulting `instructions`:
```
[server guide: a few lines — tools, where, examples]
[content of AGENTS.md / CLAUDE.md]
# Skills (resource skill://<name>, read before starting)
- note-taking — How to write notes.
```

## 5. Tools

| Tool | What it does |
|---|---|
| `read(path, offset?, limit?)` | Raw text with line numbers + `etag`. `path` is a path or a note name as in `[[…]]` (`Home`). Long files are read in parts. A folder (or `""` for the vault root) is listed instead, see below. |
| `write(path, content, etag?, encoding?, upload?)` | Create a note. Overwriting an existing one requires the `etag` from the last `read`. Images and PDFs too, see below. |
| `edit(path, old, new, replace_all?, etag?)` | Replace a fragment, like Edit in Claude Code: `old` must occur exactly once. Frontmatter properties are edited the same way, and text is inserted under a heading (`old: "## Log\n"`, `new: "## Log\n- 2026-12-06 — …\n"`). |
| `search(...)` | The only search tool, see §6. Replaces list, grep, tags, properties, backlinks. |
| `move(from, to)` | Rename and/or move a file or a whole folder **and rewrite links** in every note. Both are full paths from the vault root. |
| `delete(path)` | Move to the configured `trash` (never erase), keeping the folder structure there (`.trash/Projects/Alpha.md`, then `Alpha 2.md`). Returns the notes that linked to it — those links are now broken. |

Paths in the write tools are strict: the full path from the vault root with the extension (`Projects/Alpha.md`), no note names, no `.`/`..`/empty parts, no leading `/` or `\`. Nothing is fixed up, so what the agent sends is exactly the file that changes; `read` and `search` show paths in this form. (`os.Root` keeps every access inside the vault either way; strictness is about predictability.)

**Folders** (stage 2b). The agent should be able to explore a vault it knows nothing about without guessing `search` queries:
- `read("")` or `read("/")` lists the vault root, `read("Projects")` or `read("Projects/")` lists that folder: direct children only, one line each. Subfolders with the number of notes inside (recursively); files with their tags (frontmatter + inline). Paged with `offset`/`limit` in entries, like lines of a note, but without entry numbers: no tool takes one, and the header gives the range and the next offset. Paths have no leading `/`, so they match `file.path` in filters; `/` alone is the root.
- Dot folders and `exclude` are left out, as everywhere. The templates folder and `trash` are listed and marked, so the agent knows they exist.
- An exact folder path wins over a note name: when both `Projects/` and `Projects.md` exist, `read("Projects")` lists the folder and `read("Projects.md")` reads the note.
- `move(from: "Projects", to: "Archive/Projects")` moves or renames a folder with everything in it and rewrites links to every moved note, the same way as for one note. Refused when `to` exists or lies inside `from`, and when `from` is or holds the trash, the templates folder or an excluded folder (excluded files must not change place). One write-log entry per moved file. The folder itself moves with one rename; link rewrites in other notes are separate writes, as with a single note.
- `delete` stays per file: deleting a folder is many deletions, and the agent should see each one.

**Images and PDFs** (an agent saves a screenshot or a document it made). Two ways, like the draft MCP file-upload extension (small files inline, large ones out of band) and the upload URLs of the Figma and Miro MCP servers:
- `encoding: "base64"`: the bytes in `content`. Works in every client, but the model has to generate the base64 itself, which is costly beyond small files.
- `upload: true`: no content; the answer is a one-time URL (`/upload/<128-bit random>`, valid 10 minutes, at most 20 waiting per client) to `PUT` the file to, such as `curl -T shot.png <url>`. HTTP mode only. The URL is the secret, so the upload carries no token: an agent's shell usually has none. Every check is made again when the bytes arrive: the token that asked must still exist with the write scope, the path must still be writable by it, the etag must still match (a file created meanwhile is not overwritten), and the volume limit applies. The URL's host is `http.public_url`, or the request's `X-Forwarded-Host`/`Host` and scheme.
- Only PNG, JPEG, GIF, WebP and PDF, by extension, and the bytes must be of that type (`http.DetectContentType`; images must also decode their header): nothing executable or HTML under an image name, and a truncated upload is caught. At most 4 MB, as every write. Text writes to these extensions are refused, base64 for any other extension too. The audit log notes `image/png` or `upload image/png`.

Why so few:
- Agents are trained on `Read`/`Write`/`Edit` — the same three verbs with the same semantics, nothing to learn.
- `move` is separate because rewriting links across the vault is expensive and error-prone for an agent, and in Obsidian the app does it — the app is not on the server.
- `delete` is separate so that deletion shows up as deletion in the tool list and in the log, and a client can ask for confirmation on it specifically. There is no erase: only a move to `trash`.
- **No separate tool for properties (frontmatter)** — the whole cycle is covered:
  - get: `read` (raw YAML) or `search(where: 'file.path == "…"', fields: ["status", "up"])` (parsed values, for many notes at once);
  - set or change: `edit` the frontmatter line;
  - remove: `edit` with the property line in `old` and an empty `new`.
  As a safeguard, after every `write`/`edit` the server checks that the frontmatter is valid YAML and refuses the write with the line number otherwise. Style rules such as "quote links with `"` in the name with single quotes" or "new log entries go first" belong to the vault and live in its instructions and skills.

All writes are atomic (temp + rename); a file changed since `read` is not overwritten.

## 6. `search`

```
search(
  text?,        # words as in Obsidian search: substrings, all required, "phrase", -exclude
  where?,       # Bases filter: a string or {and|or|not: [...]}
  regex?,       # line-by-line RE2 regex, returns lines with numbers
  fields?,      # what to return: properties or Bases expressions, optionally "label = expr"
  sort?,        # [{property, direction}] as in Bases
  group_by?,    # property or expression → values with counts
  limit?,       # notes to show (default 50, max 500); the total is always reported
  lines?,       # matching lines per note (default 5, max 50, 0 = none)
  include?,     # folders hidden from search by default to include
  context_path? # the note that `this` refers to in expressions
)
```

What replaces the usual separate tools:

| Need | Query |
|---|---|
| List a folder | `search(where: 'file.inFolder("Projects")')` |
| All tags with counts | `search(group_by: "file.tags")` |
| Values of a property | `search(where: 'file.hasProperty("status")', group_by: "status")` |
| Backlinks of a note | `search(where: 'file.hasLink(link("Note"))')` |
| grep | `search(regex: "^Measure", where: 'file.hasTag("experiment")')` |
| A Bases block | copy `filters:` into `where` as is |

### Filter language — a subset of Bases
Obsidian users, and agents that see ```` ```base ```` blocks in notes, already know this syntax. It is evaluated by a small purpose-built parser and interpreter with a step budget; there is no `eval`.
- `file.name / basename / path / folder / ext / size / mtime / ctime / tags / links / backlinks / properties`
- `file.hasTag() / inFolder() / hasLink() / hasProperty()`, `link()`, `link.asFile()`
- properties by name (`status`, `note.status`), `this` = `context_path`
- `== != < <= > >= && || ! + - * / %`; `today()`, `now()`, `date()`, `this.date - "14d"`
- `.isEmpty() .contains() .containsAny() .startsWith() .lower() .split() .slice() .length .filter() .map() .reduce() .join()` and the rest of the Bases functions that make sense without rendering
- Extensions beyond Bases (marked in the guide): `file.section("Heading")` → the section text; `"…".dates()` → `YYYY-MM-DD` dates in the text; `.max()/.min()` on lists.
- An unknown function or method is a parse error, not an empty result.

### Index
In memory: thousands of notes are indexed in about a second, no database. Per note: path, frontmatter, tags (frontmatter + inline, nested), links (body + frontmatter), headings and sections, backlinks, `etag`. Updates are lazy: before a request, if the index is older than 2 seconds, the server walks the vault, compares size and mtime, and re-reads changed files (a walk over 10 000 notes takes under 20 ms). A walk that finds nothing changed keeps the snapshot, and with it the search caches. No file-system notifications: on macOS kqueue holds a descriptor per file, and inotify events do not cross NFS or SMB and are unreliable through Docker Desktop bind mounts, while the walk works everywhere, a vault shared with a sync container included. The `.obsidian/` settings (property types, templates folder, link format) are re-read when one of their files changes.
- **Unicode NFC** for paths, names and links: macOS sometimes stores names in NFD, and without normalization `[[Ёлка]]` does not find `Ёлка.md`.
- **Text search works like Obsidian's, with no index.** Obsidian's built-in search does not build a full-text index: for each query it scans the cached text of every note for case-insensitive substrings (all words required, `"phrase"` exact, `-word` excluded, `/regex/`), and takes tags, links and properties from the metadata cache. No stemming, no relevance ranking. We do the same:
  - the text of every note is kept in memory (a few MB — scanning the whole vault takes milliseconds);
  - normalization: case, `ё→е`, NFC;
  - substrings stand in for stemming: `meet` finds "meeting", "meets". The agent picks stems and synonyms itself — it does that better than a stemmer;
  - order: name matches first, then heading matches, then by number of matches; ties by `mtime`;
  - every match is returned with its line and line number, like `grep`.
  An index (BM25, stemming) only if a vault grows to hundreds of thousands of notes or ranking by meaning is needed (§9). Less code and fewer dependencies mean fewer places for bugs.

## 7. Authentication and security

### Who connects, and from where

| Client | Where requests come from | What it supports | What we use |
|---|---|---|---|
| claude.ai, Desktop, mobile (custom connector) | Anthropic's cloud (`160.79.104.0/21` per the docs), HTTPS on 443 only | OAuth (CIMD, DCR, own client id) **or** no sign-in + up to 4 static request headers (`Authorization: Bearer …`) | v1: header with a token. v2: OAuth |
| Claude Code, local | Your computer | `--header` / `headers` in `.mcp.json`, or OAuth (loopback redirect) | header, token from an environment variable |
| Claude Code in the cloud | A VM in Anthropic's cloud | The repository's `.mcp.json`; the host must be in Allowed domains. Enabled claude.ai connectors go through Anthropic's servers | To verify: claude.ai connector or `.mcp.json` + network secret |
| Managed Agents (API) | Anthropic's cloud | Vault credentials: static bearer or `mcp_oauth` with refresh, bound to the server URL | static bearer in a vault credential |
| Devin | Devin's cloud | Auth header or OAuth | header |
| Scripts and other agents | Your own machine | anything | header |

**Conclusion:** every client accepts a static bearer token in a header today, including claude.ai. So v1 uses tokens only, without OAuth. OAuth is a separate stage, for short-lived tokens or sign-in without copying a secret.

### v1: one token per client
- A separate token per client (`claude-ai`, `managed-agents`, `devin`, `laptop`): if one leaks, revoke that one; the log shows who did what.
- 256 random bits, shown once on creation (`vaultmcp token create claude-ai --scope read`); the config stores only the sha256; constant-time comparison; failures counted per address.
- Each token has a `scope` (`read`/`write`) and an optional `from` network list. For claude.ai connectors and Managed Agents `from: 160.79.104.0/21`: a stolen token does not work from elsewhere.
- A token never lives in a repository: `.mcp.json` holds only `${OBSIDIAN_MCP_TOKEN}`. In cloud environments, environment variables are visible to everyone who uses the environment — prefer a network secret or a connector there.
- **Brute force is not a concern.** 256 bits is 2^256 ≈ 10^77 values. Even at a trillion attempts per second (over a network it is thousands) it would take ~10^57 years. Rate limits and IP bans save resources; they do not protect the key. The real risk is a leaked token, not a guessed one.
- Token prefix `vmcp_…`: easy to find in logs and repositories, and to mask in the server's own log.
- `token create/revoke` edit the config file (comments kept, written atomically, checked before replacing). The server re-reads it when it changes (at most once a second), so a revoke takes effect without a restart. So does every other setting except `vault`, `http.listen` and `audit_log` (or its old name `write_log`), which are read at start (a change is logged as needing a restart); instructions and skills are re-discovered as well. Each HTTP request is served by MCP servers built for the current config. If the file becomes invalid, the last valid settings stay in effect and every request is refused until it is fixed: a broken edit must not leave a revoked token working.
- A wrong token and a right token from the wrong network get the same 401; the log tells them apart. The token is checked first: a valid token from an allowed address is always served, whatever the failure count of that address. Only failed checks are counted; requests without a token are not (that is how clients discover they need one). Once an address has 20 failures in 10 minutes, further wrong tokens from it get 429 for the rest of the window instead of 401. A limiter that blocked the address before checking the token would be a lockout tool: Anthropic's egress network is shared by every claude.ai user, so anyone could send 20 well-formed wrong tokens from it through their own connector and make the real agent get 429. The counter is bounded (10,000 addresses) so a flood from many addresses cannot grow it.
- `from` is checked against the peer address, or, when the peer is a listed `trusted_proxies` entry (Caddy), against the first address in `X-Forwarded-For` counted from the right that is not a trusted proxy. Entries further left are written by the client and ignored.
- A read token is served an MCP server without the write tools, and the write tools refuse a token without the write scope as a second line.
- **Write tokens are hardened** even though the owner's deployment is read-only for now. (1) The instructions file (every candidate in `instructions`, in any letter case) and everything under the `skills` folders cannot be written, edited, moved, deleted or moved onto, by any client: they reach every agent as instructions, so a changed one is a prompt injection that persists for every later session. A move that would rewrite links inside them leaves those links and says so. (2) Optional per-token `write_paths`: the folders a token may change; empty means the whole vault. Both ends of a move must lie inside them. (3) `write_limit`: per client, per hour, at most `files_per_hour` new files (default 100) and `bytes_per_hour` written by `write` and `edit` (default 50 MiB, each write counting the whole file), as token buckets (`golang.org/x/time/rate`): a client may spend its hour at once, after which it refills at that rate. Without it a write token could create any number of 4 MB files that then sync to every device.
- **Transport:** Streamable HTTP, stateless, with JSON responses. No session state to hijack or lose on restart, no long-lived streams, ordinary timeouts work. The server never sends anything unprompted, so it loses nothing.

### Layers: our code is not the first thing the internet sees
A bug in our code should be a nuisance, not a disaster. From the outside in:

| Layer | What it does | Battle-tested by |
|---|---|---|
| 1. Address filter | The provider's firewall (in front of the VM) or `nftables` on the host: port 443 is open only to listed networks — Anthropic (`160.79.104.0/21`), your own networks, Devin (if its addresses are fixed). The rest of the internet cannot even connect. This narrows exposure; it is not authentication: every client of a listed network can reach the port | provider firewall / Linux kernel |
| 2. TLS and a token-shaped header before our code | Caddy gets a Let's Encrypt certificate and passes on only `/mcp` requests whose `Authorization` has the shape of a token (`Bearer vmcp_` + 43 characters); everything else gets 401 or 404 and our process never sees it. Body size limits and timeouts live there too. The token itself is checked by the first, small layer of our process (hash lookup, `from`, failure counter), before any MCP code | Caddy |
| 3. Our process in a cage | A static binary in a `scratch` image: no shell, no files but the binary; non-root; **the container's system files** read-only (the binary cannot be replaced, no tools can be installed), **the vault folder** read-write — that is its job; `cap_drop: ALL`, `no-new-privileges`; **no outbound network** (the server needs none); memory and CPU limits; the only other writable path is `/log`, where the audit log is appended | Docker / kernel |
| 4. Rollback | Not the server's job: the sync system's version history (Obsidian Sync, git, Syncthing versioning). The server only keeps an audit log that shows what to roll back and when | Obsidian Sync / git |

Your own devices need not go through the internet at all: the server can listen on a second address in a Tailscale/WireGuard network that only your machines reach.

What an attacker gets from a critical bug in our code:
- **Without a token and from outside the listed networks:** nothing — they never reach our code.
- **With a stolen token, from a listed network, and RCE:** read and write access to the vault (the token already gave that), but no internet from the container and no sync credentials (those live in another container). Damage is rolled back from the sync history.

Process: few dependencies, `govulncheck` and Dependabot in CI, Go's built-in fuzzing for path normalization and the query parser, tests for traversal and symlinks.

### Cloudflare Tunnel — when it is needed
How it works: a `cloudflared` daemon on the server opens an outbound connection to Cloudflare. `mcp.example.com` points to Cloudflare; the client connects there, Cloudflare terminates TLS, applies its rules (IP filter, limits, DDoS protection) and forwards the request through the tunnel. The server has no inbound ports and its IP is hidden.
- **Pro:** works without a public IP — a home server behind a router or carrier NAT.
- **Con:** Cloudflare decrypts all traffic, so the notes pass through it in plain text. It needs a domain on Cloudflare and adds another vendor to the chain.

On a VPS with a public IP the tunnel is not needed: a firewall with a network list gives the same, and TLS terminates on your own machine. The tunnel is only for a server at home.

### v2: OAuth 2.1 (MCP spec 2025-11-25)
What the server must provide: Protected Resource Metadata (RFC 9728, `401` with `WWW-Authenticate: Bearer resource_metadata=…`), authorization server metadata (RFC 8414), PKCE S256, CIMD and/or DCR (RFC 7591), refresh token rotation, token endpoint responses within 10 seconds.
- We do not write an authorization server from scratch — it is the most dangerous part. Options: (a) an external provider with MCP support (Auth0, WorkOS, Stytch, Descope, …) and the server only validates JWTs; (b) a built-in one on top of the `auth` package of the MCP Go SDK, with sign-in delegated to GitHub and a list of allowed logins, no stored passwords.
- OAuth's advantage: tokens live for an hour, are revoked centrally, and no secret is copied by hand.

### What authentication does not cover
- **Prompt injection.** An agent with write access that has read a malicious page or email can rewrite or delete notes, and with internet access it can exfiltrate the vault. Hence: `read` by default, `write` only for clients that need it; `delete` only to `trash`; an audit log of every call; rollback from the sync history.
- **Data on the server.** The vault sits on the server's disk unencrypted; everything the agent reads goes to the model provider.
- **A token on a shared machine.** Anyone who can log in to a machine that holds a token can read the token, and with it the whole vault through MCP. That is still better than a copy of the vault on that disk (the token is revoked with one command, every access is logged, no files on disk), but it is not isolation. Mitigate with a read-only token where writes are not needed, and short-lived OAuth tokens (v2) instead of permanent ones.

### Other rules
- `.obsidian/`, `.git/`, any dot folder, paths outside the vault root and symlinks pointing outside are always closed.
- **Concurrent edits:** `etag` on `write`; `edit` fails anyway when `old` is no longer found.
- **Audit log** of every tool call, outside the vault (`audit_log`, old name `write_log`; JSON lines; stderr by default; mode 0600; read-only mode included): time, client (the token name, or the client's own name over stdio), tool, outcome (`ok`/`refused`); for `read` the requested and resolved path or folder, offset, limit, bytes returned; for `search` text, regex and where (each cut to 200 characters), group_by, notes matched, bytes returned; for writes the path and size before/after. Never note content, never a token. A reverse proxy's access log shows only `POST /mcp`, so without this nobody could tell what an agent read.
- `delete` only moves to `trash`; the API has no erase.

## 8. Language and packaging

**Go.** With sync moved to a separate process, the main argument for TypeScript (a shared runtime with `obsidian-headless`) is gone, and for "reliable, nothing to fear" Go fits better:

| | Go | TypeScript / Node | Rust | Python |
|---|---|---|---|---|
| Memory safety | yes | yes | yes | yes |
| Dependencies (supply chain risk) | the standard library covers HTTP, TLS, JSON, regex; a handful of modules | hundreds of transitive npm packages | moderate | moderate |
| User-supplied regex | `regexp` = RE2, linear time, **no ReDoS** | backtracking, ReDoS is real | `regex` is linear | backtracking |
| Image | one static binary, distroless/scratch, no shell | Node runtime in the image | one binary | interpreter |
| Official MCP SDK | `modelcontextprotocol/go-sdk` v1.x, Streamable HTTP, `auth` package | most mature | `rmcp` | yes |
| Vulnerability scanning | `govulncheck` with reachability analysis | `npm audit` (noisy) | `cargo audit` | `pip-audit` |
| Development speed | high | high | lower | high |

Rust would give slightly stronger guarantees at the cost of development speed; for a service like this the difference is smaller than what the layers in §7 give.

- Modes: `stdio` (local, vault on disk) and `http` (server).
- The Docker image contains only the server; its input is the path to the vault folder. Sync is a separate container (the README will show an example with `obsidian-headless`); the server knows nothing about it and sees changes on disk through the lazy re-scan.
- An example `compose` file: Caddy + the server with the cage settings from §7, and example firewall rules.

| Task | Uses |
|---|---|
| MCP, HTTP, OAuth | `github.com/modelcontextprotocol/go-sdk` |
| Frontmatter | `gopkg.in/yaml.v3` |
| Bases expressions | own parser and interpreter |
| Regex | standard `regexp` (RE2) |
| Path policy | `os.Root` (Go 1.24+: file access that cannot leave the root, symlinks included) + the designs of `mcpvault` and cyanheads |

Dataview and Bases are not reusable as code: both run on top of a live Obsidian's `metadataCache` (and Bases is closed source). We reuse the language, not the implementation.

## 9. Later
- A text search index (BM25 + stemming, e.g. `bleve`) — if a linear scan stops being enough.
- Semantic search: multilingual embeddings in `sqlite-vec`.
- Evaluate a note's ```` ```base ```` block by name.
- Subscriptions to note changes.
- A per-token `allow` filter in the Bases language, limiting which notes a token can see (partial access).
- **Parked (2026-12-06): note attributes in `read` and property edits.**
  - `read(path, include: ["content", "properties", "headings", "links", "backlinks", "tags"])` — a fixed set of attributes instead of the whole note; path and `etag` always in the header. Content stays raw Markdown with line numbers (frontmatter included), never JSON, so `old` for `edit` can be copied exactly.
  - `edit(path, properties: {status: "done", old_prop: null})` — set or remove frontmatter properties without `old`, keeping the order, comments and format of the other lines (`yaml.v3` nodes); links quoted by the server. The text form of `edit` stays.
- From the Obsidian CLI comparison (2026-12-06), for the agent:
  - the daily note's path and template from `.obsidian/daily-notes.json` (and Periodic Notes) in `instructions`;
  - `OR` and parentheses in `text`, as in Obsidian search;
  - guide recipes: open tasks (`regex: "^\\s*- \\[ \\]"`), orphans (`file.backlinks.isEmpty()`), unresolved links;
  - `file.headings` in expressions;
  - appending to the end of a note or a section without `old` (CLI `append heading=`), if agents keep stumbling on it.

## 10. Open questions
1. **Data at rest:** the vault sits unencrypted on the server's disk; with end-to-end encrypted sync, the encryption password is on the server too.
2. **mtime:** should writes preserve mtime on request, or never? Depends on how the sync system carries mtime between devices — to verify.
3. **Sync conflicts:** does a merge conflict strategy break YAML when a note is edited from a phone at the same time?
4. **Claude Code in the cloud:** does a claude.ai connector reach the session, and is a network secret attached to MCP traffic from `.mcp.json` — to verify by hand in stage 3.
5. **Skill compatibility:** should skills keep both MCP queries and commands for local file access, or does local Claude Code switch to MCP too?

## 11. Stages
1. ✅ **Read-only, stdio**: index, `read`, `search`, instructions/resources/prompts.
2. ✅ **Writes:** `write`, `edit`, `move`, `delete`, `etag`, YAML check, write log (now the audit log of every call). Still to do: a trial run on a copy of a real vault.
   - 2b. ✅ **Folders:** `read` of a folder or the root, `move` of a whole folder (§5).
3. ✅ **HTTP server:** per-client tokens (scope, from), `token create/revoke/list` CLI, config reload, Docker image, Caddy for HTTPS (`deploy/`). Still to do by hand on a deployed server: verify connections from claude.ai, cloud Claude Code, Managed Agents and Devin (open question 4).
4. **OAuth 2.1** (external provider or built-in with GitHub sign-in) — when static tokens are not enough.
