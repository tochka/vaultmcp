// Package search runs the `search` tool: text and regex matching like
// Obsidian's own search, filters in the Bases expression language, projected
// fields, sorting and grouping.
package search

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tochka/vaultmcp/internal/query"
	"github.com/tochka/vaultmcp/internal/vault"
)

type Request struct {
	Text    string    `json:"text,omitempty" jsonschema:"Words to find, like Obsidian search: case-insensitive substrings, all required; \"exact phrase\"; -word excludes. Matches the note name and content."`
	Where   any       `json:"where,omitempty" jsonschema:"Filter in the Obsidian Bases expression language, evaluated for each note: a bare name (status) is that note's frontmatter property; file is the note itself (file.path, file.folder, file.tags, file.links, file.backlinks, file.mtime) with tests file.hasTag(\"t\"), file.inFolder(\"F\"), file.hasLink(link(\"Note\")) (links to Note), file.hasProperty(\"p\"). Example: 'file.hasTag(\"project\") && status == \"done\"'. Also accepts the filter object of a .base file: {and|or|not: [...]}. Reference: resource vault://guide."`
	Regex   string    `json:"regex,omitempty" jsonschema:"RE2 regular expression matched line by line; returns matching lines with line numbers. Use (?i) for case-insensitive."`
	Fields  []string  `json:"fields,omitempty" jsonschema:"Values to return per note: property names (status) or expressions (file.mtime, file.backlinks.length). Prefix with 'label = ' to name a long expression: 'last = file.section(\"Log\").dates().max()'."`
	Sort    []SortKey `json:"sort,omitempty" jsonschema:"Sort keys, as in Bases: [{property: \"start\", direction: \"DESC\"}]. property may be any expression."`
	GroupBy string    `json:"group_by,omitempty" jsonschema:"Count notes by this property or expression instead of listing them; list values are counted per element (e.g. file.tags)."`
	Limit   int       `json:"limit,omitempty" jsonschema:"Maximum notes (or groups) to return. Default 50, maximum 500. The answer always says how many matched in total."`
	Lines   *int      `json:"lines,omitempty" jsonschema:"Matching lines to show per note for text and regex searches. Default 5, maximum 50; 0 lists notes only."`
	Context string    `json:"context_path,omitempty" jsonschema:"Note used as 'this' in expressions (path or name)."`
	Include []string  `json:"include,omitempty" jsonschema:"Folders hidden by default to search in as well, e.g. the templates folder."`
}

type SortKey struct {
	Property  string `json:"property" jsonschema:"Property name or expression."`
	Direction string `json:"direction,omitempty" jsonschema:"ASC (default) or DESC."`
}

const (
	defaultLimit  = 50
	maxLimit      = 500
	defaultLines  = 5
	maxLines      = 50
	maxLineRunes  = 200
	maxRegexLen   = 1000
	maxTextLen    = 1000
	maxFields     = 20
	maxSortFields = 5
)

type term struct {
	s   string
	neg bool
}

func parseTerms(s string) []term {
	var out []term
	s = vault.FoldText(s)
	for i := 0; i < len(s); {
		for i < len(s) && s[i] == ' ' {
			i++
		}
		if i >= len(s) {
			break
		}
		neg := false
		if s[i] == '-' && i+1 < len(s) && s[i+1] != ' ' {
			neg = true
			i++
		}
		if s[i] == '"' {
			end := strings.IndexByte(s[i+1:], '"')
			var phrase string
			if end < 0 {
				phrase, i = s[i+1:], len(s)
			} else {
				phrase, i = s[i+1:i+1+end], i+end+2
			}
			if phrase = strings.TrimSpace(phrase); phrase != "" {
				out = append(out, term{s: phrase, neg: neg})
			}
			continue
		}
		end := strings.IndexByte(s[i:], ' ')
		if end < 0 {
			end = len(s) - i
		}
		out = append(out, term{s: s[i : i+end], neg: neg})
		i += end
	}
	return out
}

type hit struct {
	n      *vault.Note
	score  int
	lines  []int // 0-based matched lines
	more   int   // matched lines beyond those shown
	fields []any
	keys   []any
}

// Run executes a search and renders the answer as text for the model.
func Run(s *vault.Snapshot, req Request, now time.Time) (string, error) {
	text, _, err := Exec(s, req, now)
	return text, err
}

// Exec is Run that also returns the number of notes that matched, counted
// before limit and outside the folders hidden from search.
func Exec(s *vault.Snapshot, req Request, now time.Time) (string, int, error) {
	if len(req.Text) > maxTextLen {
		return "", 0, fmt.Errorf("text is longer than %d characters", maxTextLen)
	}
	if len(req.Regex) > maxRegexLen {
		return "", 0, fmt.Errorf("regex is longer than %d characters", maxRegexLen)
	}
	if len(req.Fields) > maxFields || len(req.Sort) > maxSortFields {
		return "", 0, fmt.Errorf("at most %d fields and %d sort keys", maxFields, maxSortFields)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	perNote := defaultLines
	if req.Lines != nil {
		perNote = max(0, min(*req.Lines, maxLines))
	}

	filter, err := query.CompileFilter(req.Where)
	if err != nil {
		return "", 0, fmt.Errorf("where: %w", err)
	}
	fields := make([]query.Node, len(req.Fields))
	labels := make([]string, len(req.Fields))
	for i, f := range req.Fields {
		labels[i], f = splitLabel(f)
		if fields[i], err = query.Parse(f); err != nil {
			return "", 0, fmt.Errorf("fields[%d]: %w", i, err)
		}
	}
	sortNodes := make([]query.Node, len(req.Sort))
	for i, k := range req.Sort {
		if sortNodes[i], err = query.Parse(k.Property); err != nil {
			return "", 0, fmt.Errorf("sort[%d]: %w", i, err)
		}
		if d := strings.ToUpper(k.Direction); d != "" && d != "ASC" && d != "DESC" {
			return "", 0, fmt.Errorf("sort[%d]: direction must be ASC or DESC", i)
		}
	}
	var groupNode query.Node
	if req.GroupBy != "" {
		if groupNode, err = query.Parse(req.GroupBy); err != nil {
			return "", 0, fmt.Errorf("group_by: %w", err)
		}
	}
	var re *regexp.Regexp
	if req.Regex != "" {
		if re, err = regexp.Compile(req.Regex); err != nil {
			return "", 0, fmt.Errorf("regex: %w", err)
		}
	}
	terms := parseTerms(req.Text)

	env := &query.Env{S: s, Now: now}
	if req.Context != "" {
		cands := s.Lookup(req.Context)
		if len(cands) != 1 {
			return "", 0, fmt.Errorf("context_path %q: %s", req.Context, describeLookup(cands))
		}
		env.This = cands[0]
	}

	hiddenFolders := defaultHidden(s.Opts, req.Include)
	var hits []*hit
	hiddenMatches := map[string]int{}
	for _, n := range s.Notes {
		h, err := matchNote(env, n, filter, terms, re)
		if err != nil {
			return "", 0, err
		}
		if h == nil {
			continue
		}
		if f := hiddenIn(n, hiddenFolders); f != "" {
			hiddenMatches[f]++
			continue
		}
		hits = append(hits, h)
	}

	var b strings.Builder
	if groupNode != nil {
		if err := writeGroups(&b, env, hits, groupNode, req.GroupBy, limit); err != nil {
			return "", 0, err
		}
		writeHidden(&b, hiddenMatches)
		return b.String(), len(hits), nil
	}

	for _, h := range hits {
		env.Cur = h.n
		for _, f := range fields {
			v, err := env.Eval(f)
			if err != nil {
				v = "error: " + err.Error()
			}
			h.fields = append(h.fields, v)
		}
		for _, k := range sortNodes {
			v, err := env.Eval(k)
			if err != nil {
				return "", 0, fmt.Errorf("sort: %w", err)
			}
			h.keys = append(h.keys, v)
		}
	}
	sortHits(env, hits, req.Sort, len(terms) > 0)

	shown := hits
	if len(shown) > limit {
		shown = shown[:limit]
	}
	switch {
	case len(hits) == 0:
		b.WriteString("No notes match.\n")
	case len(shown) < len(hits):
		fmt.Fprintf(&b, "%d notes match, showing %d (raise limit or narrow the query).\n", len(hits), len(shown))
	default:
		fmt.Fprintf(&b, "%d notes match.\n", len(hits))
	}
	for _, h := range shown {
		b.WriteString("\n")
		b.WriteString(h.n.Path)
		b.WriteString("\n")
		if len(h.fields) > 0 {
			parts := make([]string, len(h.fields))
			for i, v := range h.fields {
				parts[i] = labels[i] + ": " + query.Format(v)
			}
			b.WriteString("  " + strings.Join(parts, " · ") + "\n")
		}
		lines := h.n.Lines()
		if len(h.lines) > perNote {
			h.more = len(h.lines) - perNote
			h.lines = h.lines[:perNote]
		}
		for _, i := range h.lines {
			fmt.Fprintf(&b, "  %d: %s\n", i+1, clip(lines[i], h.n.FoldLines()[i], terms))
		}
		if h.more > 0 {
			fmt.Fprintf(&b, "  … %d more matching lines\n", h.more)
		}
	}
	writeHidden(&b, hiddenMatches)
	return b.String(), len(hits), nil
}

func describeLookup(c []*vault.Note) string {
	if len(c) == 0 {
		return "no such note"
	}
	paths := make([]string, len(c))
	for i, n := range c {
		paths[i] = n.Path
	}
	return "ambiguous, use one of: " + strings.Join(paths, ", ")
}

// defaultHidden lists the folders search skips (Options.SearchHidden) minus
// those the request includes.
func defaultHidden(o *vault.Options, include []string) []string {
	var out []string
	for _, f := range o.SearchHidden {
		if f == "" {
			continue
		}
		included := false
		for _, inc := range include {
			if strings.Trim(inc, "/") == f {
				included = true
			}
		}
		if !included {
			out = append(out, f)
		}
	}
	return out
}

func hiddenIn(n *vault.Note, folders []string) string {
	for _, f := range folders {
		if n.InFolder(f) {
			return f
		}
	}
	return ""
}

func writeHidden(b *strings.Builder, m map[string]int) {
	for f, c := range m {
		fmt.Fprintf(b, "\n(%d more in %s, hidden by default; add include: [%q] to see them)\n", c, f, f)
	}
}

func matchNote(env *query.Env, n *vault.Note, filter *query.Filter, terms []term, re *regexp.Regexp) (*hit, error) {
	env.Cur = n
	ok, err := filter.Match(env)
	if err != nil {
		return nil, fmt.Errorf("where: %w (in %s)", err, n.Path)
	}
	if !ok {
		return nil, nil
	}
	h := &hit{n: n}
	fold := n.FoldLines()
	matched := map[int]bool{}
	for _, t := range terms {
		inName := strings.Contains(n.FoldName(), t.s)
		count := 0
		for i, l := range fold {
			if strings.Contains(l, t.s) {
				count++
				if !t.neg {
					matched[i] = true
					if n.IsHeadingLine(i) {
						h.score += 10
					}
				}
			}
		}
		if t.neg {
			if inName || count > 0 {
				return nil, nil
			}
			continue
		}
		if !inName && count == 0 {
			return nil, nil
		}
		if inName {
			h.score += 100
		}
		h.score += min(count, 20)
	}
	if re != nil {
		lines := n.Lines()
		reMatched := 0
		for i, l := range lines {
			if re.MatchString(l) {
				matched[i] = true
				reMatched++
			}
		}
		if reMatched == 0 {
			return nil, nil
		}
		h.score += min(reMatched, 20)
	}
	idx := make([]int, 0, len(matched))
	for i := range matched {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	h.lines = idx
	return h, nil
}

func sortHits(env *query.Env, hits []*hit, keys []SortKey, byScore bool) {
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		for k := range keys {
			c := env.Compare(a.keys[k], b.keys[k])
			if strings.EqualFold(keys[k].Direction, "DESC") && a.keys[k] != nil && b.keys[k] != nil {
				c = -c
			}
			if c != 0 {
				return c < 0
			}
		}
		if byScore && a.score != b.score {
			return a.score > b.score
		}
		if byScore && !a.n.MTime.Equal(b.n.MTime) {
			return a.n.MTime.After(b.n.MTime)
		}
		return a.n.Path < b.n.Path
	})
}

func writeGroups(b *strings.Builder, env *query.Env, hits []*hit, node query.Node, label string, limit int) error {
	counts := map[string]int{}
	for _, h := range hits {
		env.Cur = h.n
		v, err := env.Eval(node)
		if err != nil {
			return fmt.Errorf("group_by: %w", err)
		}
		vals, ok := v.([]any)
		if !ok {
			vals = []any{v}
		}
		if len(vals) == 0 {
			vals = []any{nil}
		}
		seen := map[string]bool{}
		for _, x := range vals {
			k := query.Format(x)
			if !seen[k] {
				seen[k] = true
				counts[k]++
			}
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	fmt.Fprintf(b, "%d notes, %d distinct values of %s", len(hits), len(keys), label)
	if len(keys) > limit {
		fmt.Fprintf(b, " (showing %d)", limit)
		keys = keys[:limit]
	}
	b.WriteString(":\n")
	for _, k := range keys {
		fmt.Fprintf(b, "  %s: %d\n", k, counts[k])
	}
	return nil
}

// clip shortens a long line around the first term occurrence.
func clip(line, fold string, terms []term) string {
	r := []rune(line)
	if len(r) <= maxLineRunes {
		return line
	}
	start := 0
	fr := []rune(fold)
	for _, t := range terms {
		if t.neg {
			continue
		}
		if i := strings.Index(fold, t.s); i >= 0 && len(fr) == len(r) {
			start = len([]rune(fold[:i])) - maxLineRunes/4
			break
		}
	}
	start = max(0, min(start, len(r)-maxLineRunes))
	out := string(r[start : start+maxLineRunes])
	if start > 0 {
		out = "…" + out
	}
	if start+maxLineRunes < len(r) {
		out += "…"
	}
	return out
}

var labelRe = regexp.MustCompile(`^\s*([\p{L}_][\p{L}\p{N}_ ]*?)\s*=([^=].*)$`)

// splitLabel splits "label = expression"; without a label the expression is
// its own label.
func splitLabel(f string) (string, string) {
	if m := labelRe.FindStringSubmatch(f); m != nil {
		return m[1], m[2]
	}
	return strings.TrimSpace(f), f
}
