# Obsidian vault over MCP

The vault is a folder of Markdown notes. Tools return and take raw Markdown, nothing is rendered. The write tools (`edit`, `write`, `move`, `delete`) are missing when the server is read-only.

The write tools take only the full path from the vault root, extension included, exactly as `read` and `search` show it: `Projects/Alpha.md`. Note names, `.`, `..`, empty parts, leading `/` and `\` are refused.

## Obsidian in brief
Obsidian keeps notes as plain Markdown files in a folder, the vault. On top of Markdown it adds:
- Wikilinks: `[[Note]]` links a note by file name, without folder or `.md`. `[[Note|shown text]]`, `[[Note#Heading]]`, `[[Note#^id]]` (a block id is `^id` at the end of a paragraph). Use them inside the vault, `[text](https://…)` for the web. In a table escape the pipe: `[[Note\|text]]`. `move` rewrites them.
- Embeds: `![[Note]]`, `![[Note#Heading]]`, `![[image.png|300]]` show a note or file inline.
- Properties: YAML frontmatter between `---` lines at the top. Built in: `tags`, `aliases` (other names; links still use the file name), `cssclasses`; the rest are the vault's own. Quote links in YAML: `up: "[[Projects]]"`.
- Tags: `#tag` or `#area/sub` in text, or in the `tags` property without `#`. Not digits only; a space ends a tag.
- Callouts: `> [!note] Title`, `> [!warning]-` (folded).
- Tasks `- [ ]` / `- [x]`, highlights `==text==`, hidden comments `%%text%%`.
- Daily notes: one note per day named by date (often `YYYY-MM-DD`) in a folder the vault chooses.
- Bases: `.base` files and ```` ```base ```` blocks are saved views over notes' properties, in the expression language `search` takes in `where`.

Follow the conventions the vault already uses (look at similar notes) over these defaults.

## Tools
- `read(path)` — a note or file with line numbers and its etag. `path` is a vault path (`Folder/Note.md`) or a note name as written in `[[…]]` (`Note`). Long files: `offset` / `limit` in lines.
- `read` of an attachment: PNG, JPEG, GIF and WebP come back as an image you can see, after a line with the path, type, size and dimensions; large images are scaled down (to 1568 px on the long side, about 700 KB) and turned upright. A PDF returns the text of its pages, each after a `--- page N` line; `offset` / `limit` count pages (default 20). Pictures in it are marked where the page ends, `[image 300×200: picture 1 below]`, and come after the text as images: up to 8 per answer, while they fit; the marker of one left out says which `offset` returns it. A scanned PDF has no text, only those pictures, and the first line says so. Formats that cannot be shown (JBIG2, JPEG 2000) get a marker only. Other binary files (audio, archives) return only the first line: their content is not available.
- `read` of a folder lists it: `read("/")` or `read("")` for the vault root, `read("Projects")` for a folder. One entry per line, folders first: `Projects/Old/ · 3 notes` (notes inside, subfolders included), then files with their tags: `Projects/Alpha.md · #project`. `offset` / `limit` count entries (default 500). When a folder and a note share a name, `read("Daily")` lists the folder and `read("Daily.md")` reads the note. Use it to look around a vault you do not know; use `search` to find notes by content or properties.
- `edit(path, old, new, replace_all?, etag?)` — replace text, like a code editor: `old` is copied exactly from `read` (without line numbers) and must occur once, or set `replace_all`. Use it for every change to an existing note:
  - set a property: `old: "status: active"`, `new: "status: done"`; add one: `old: "tags: [project]\n"`, `new: "tags: [project]\ndue: 2026-12-31\n"`; remove one: its line in `old`, empty `new`;
  - add under a heading: `old: "## Log\n"`, `new: "## Log\n- 2026-12-06 — …\n"`.
- `write(path, content, etag?)` — create a file; missing folders are created. Overwriting an existing file needs the `etag` from your last `read` of it; prefer `edit`.
  - an image (PNG, JPEG, GIF, WebP) or a PDF, such as a screenshot, at most 4 MB. If you have it as a file and can run commands, `write(path, upload: true)` returns a one-time URL, valid 10 minutes: send the file with `curl -sS -T <file> <url>`, and the answer is the write's result. This works with the remote server only. Otherwise pass the bytes in base64: `write(path, content: "<base64>", encoding: "base64")` (a `data:` URL works too). The bytes must be of the type the extension names: a PNG saved as `.jpg` is refused. `read` of an image or PDF gives its `etag` for overwriting it.
- `move(from, to)` — rename or move: `from: "Projects/Alpha.md", to: "Archive/Alpha v1.md"`; the extension stays the same. Links to the note are rewritten in every note, as Obsidian does. Never replaces an existing file.
  - a whole folder: `from: "Projects", to: "Archive/Projects"` moves everything in it and rewrites the links to every moved note. Refused when `to` exists or lies inside `from`, and for the trash and templates folders.
- `delete(path)` — move to the vault's trash folder; nothing is erased. Lists the notes whose links to it are now broken.
- Writes are refused when they would leave the frontmatter invalid YAML, and when the file changed since the `etag` you pass. When a write fails, `read` the note again and retry.
- The vault's instructions file (`AGENTS.md`, `CLAUDE.md`) and the skills folders cannot be changed through the server: ask the user to edit them. A token may also be limited to some folders, and each client to a number of new files and bytes written per hour; the error says which limit was hit.
- `search(...)` — the only search tool. Combine any of:
  - `text`: words like Obsidian search — case-insensitive substrings, all required, `"exact phrase"`, `-exclude`. `ё` = `е`. No stemming: search a stem (`встреч` finds встреча, встречи) and synonyms yourself.
  - `regex`: RE2, line by line, returns matching lines. `(?i)` for case-insensitive.
  - `where`: filter in the Obsidian Bases expression language (below), as a string or `{and|or|not: [...]}` exactly like `filters:` in a ```base block.
  - `fields`: values to show per note — property names or expressions.
  - `sort`: `[{property: "start", direction: "DESC"}]`. Default: relevance for text, else path.
  - `group_by`: count notes per value instead of listing them.
  - `include`: folders hidden by default (the templates folder) to search too.

## Recipes
- What is in a folder: `read("Projects")`; every note under it, subfolders included: `where: 'file.inFolder("Projects")'`
- All tags with counts: `group_by: "file.tags"`
- Values of a property: `where: 'file.hasProperty("status")', group_by: "status"`
- Backlinks of a note: `where: 'file.hasLink(link("Note"))'`
- Properties of one note: `where: 'file.path == "Folder/Note.md"', fields: ["status", "up"]`
- Lines matching a pattern in tagged notes: `regex: "^Measure:", where: 'file.hasTag("experiment")'`

## Expression language (subset of Obsidian Bases)
- Properties by bare name (`status`), `note.status` or `note["my prop"]`. Missing properties are `null`.
- `file.name` (with extension), `file.basename`, `file.path`, `file.folder`, `file.ext`, `file.size`, `file.ctime`, `file.mtime`, `file.tags` (without `#`), `file.links`, `file.embeds`, `file.backlinks`, `file.properties`.
- `file.hasTag("a", "b")` — any of the tags, nested tags included; `file.inFolder("A/B")` — subfolders included; `file.hasLink(link("Note"))`; `file.hasProperty("x")`.
- `this` — the note given as `context_path`.
- Operators: `== != < <= > >= && || ! + - * / %`, parentheses, list literals `["a", "b"]`.
- Dates: `today()`, `now()`, `date("2025-01-31")`, `today() - "14d"`; units y M w d h m s ("2 weeks", "1M"). Fields `.year .month .day`, `.format("YYYY-MM-DD")`, `.date()`, `.relative()`.
- Links: `link("Note")`; a property holding `[[Note]]` is a link and equals `link("Note")` and the file itself. `.asFile()` gives the note.
- Strings: `.contains() .containsAll() .containsAny() .startsWith() .endsWith() .lower() .upper() .title() .trim() .replace() .split() .slice() .repeat() .reverse() .length`.
- Lists: `.contains() .containsAll() .containsAny() .filter(expr) .map(expr) .reduce(expr, init) .join() .sort() .unique() .flat() .reverse() .slice() .length`; inside `filter`/`map` use `value` and `index`, in `reduce` also `acc`.
- Any value: `.isEmpty() .isTruthy() .isType("date") .toString()`; global `if(c, a, b)`, `list()`, `number()`, `max()`, `min()`, `file("Note")`, `duration("1d")`; `/regex/i.matches(s)`.
- Extensions beyond Bases: `file.section("Heading")` — text under a heading; `"…".dates()` — dates found in a text; `list.max()` / `list.min()`; any other member of a file is that note's property (`value.asFile().status`).

Not supported: `formula.*` and rendering functions (`image`, `icon`, `html`).

## Example
Active projects with the date of their latest log entry and this week's daily notes that mention them:
```
search(
  where: 'file.hasTag("project") && ["active", "waiting"].contains(status)',
  fields: [
    'status',
    'file.section("Log").dates().filter(value <= today()).max()',
    'file.backlinks.filter(value.asFile().hasTag("daily") && value.asFile().date >= today() - "7d").map(value.asFile().basename)'
  ])
```
