# Obsidian vault over MCP

The vault is a folder of Markdown notes. Tools return raw Markdown, nothing is rendered.

## Tools
- `read(path)` — a note or file with line numbers and its etag. `path` is a vault path (`Folder/Note.md`) or a note name as written in `[[…]]` (`Note`). Long files: `offset` / `limit` in lines.
- `search(...)` — the only search tool. Combine any of:
  - `text`: words like Obsidian search — case-insensitive substrings, all required, `"exact phrase"`, `-exclude`. `ё` = `е`. No stemming: search a stem (`встреч` finds встреча, встречи) and synonyms yourself.
  - `regex`: RE2, line by line, returns matching lines. `(?i)` for case-insensitive.
  - `where`: filter in the Obsidian Bases expression language (below), as a string or `{and|or|not: [...]}` exactly like `filters:` in a ```base block.
  - `fields`: values to show per note — property names or expressions.
  - `sort`: `[{property: "start", direction: "DESC"}]`. Default: relevance for text, else path.
  - `group_by`: count notes per value instead of listing them.
  - `include`: folders hidden by default (the templates folder) to search too.

## Recipes
- List a folder: `where: 'file.inFolder("Projects")'`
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
