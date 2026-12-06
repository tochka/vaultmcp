package vault

import (
	"net/url"
	"path"
	"sort"
	"strings"
)

// linkSpan is one link in a note's raw content: Content[start:end] is the
// link target as written, without "#heading" and "|display".
type linkSpan struct {
	start, end int
	target     string // decoded, NFC, as the index resolves it
	markdown   bool
	angle      bool // markdown target written as <…>
}

// scanLinks finds the links of a note in its raw content, by the same rules
// as the parser: wikilinks in the frontmatter, wikilinks and markdown links in
// the body outside code blocks and inline code.
func scanLinks(content string) []linkSpan {
	var spans []linkSpan
	lines := strings.SplitAfter(content, "\n")
	inFM, fence := false, ""
	off := 0
	for i, raw := range lines {
		lineStart := off
		off += len(raw)
		line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
		if i == 0 && line == "---" {
			inFM = true
			continue
		}
		if inFM {
			if line == "---" {
				inFM = false
				continue
			}
			for _, m := range wikiLinkRe.FindAllStringSubmatchIndex(line, -1) {
				if sp, ok := wikiSpan(line, m, lineStart); ok {
					spans = append(spans, sp)
				}
			}
			continue
		}
		trimmed := strings.TrimLeft(line, " \t>")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		code := inlineCode.FindAllStringIndex(line, -1)
		inCode := func(pos int) bool {
			for _, c := range code {
				if pos >= c[0] && pos < c[1] {
					return true
				}
			}
			return false
		}
		for _, m := range wikiLinkRe.FindAllStringSubmatchIndex(line, -1) {
			if inCode(m[0]) {
				continue
			}
			if sp, ok := wikiSpan(line, m, lineStart); ok {
				spans = append(spans, sp)
			}
		}
		for _, m := range mdLinkRe.FindAllStringSubmatchIndex(line, -1) {
			if inCode(m[0]) {
				continue
			}
			s, e := m[6], m[7]
			raw := line[s:e]
			angle := strings.HasPrefix(raw, "<")
			if angle {
				s, e = s+1, e-1
				raw = line[s:e]
			}
			if strings.Contains(raw, "://") || strings.HasPrefix(raw, "mailto:") || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "obsidian:") {
				continue
			}
			if h := strings.IndexByte(raw, '#'); h >= 0 {
				e = s + h
				raw = raw[:h]
			}
			target := raw
			if dec, err := url.PathUnescape(target); err == nil {
				target = dec
			}
			target = StripSubpath(target)
			if target == "" {
				continue
			}
			spans = append(spans, linkSpan{start: lineStart + s, end: lineStart + e, target: target, markdown: true, angle: angle})
		}
	}
	return spans
}

func wikiSpan(line string, m []int, lineStart int) (linkSpan, bool) {
	s, e := m[4], m[5]
	inner := line[s:e]
	if i := strings.IndexByte(inner, '|'); i >= 0 {
		inner = inner[:i]
	}
	if i := strings.IndexByte(inner, '#'); i >= 0 {
		inner = inner[:i]
	}
	lead := len(inner) - len(strings.TrimLeft(inner, " \t"))
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return linkSpan{}, false
	}
	start := s + lead
	return linkSpan{start: lineStart + start, end: lineStart + start + len(inner), target: StripSubpath(inner)}, true
}

func (s *Snapshot) resolveSpan(sp linkSpan, folder string) string {
	rel := ""
	if sp.markdown {
		rel = folder
	}
	return s.resolve(sp.target, rel, folder)
}

// PlanMove works out which notes must change when the note at from moves to
// to, so that every link keeps pointing at the note it pointed at before:
// links to the moved note, the moved note's own relative links, and links
// whose name would resolve to the moved note at its new place. It returns the
// new content of each such note, keyed by its current path (from for the
// moved note itself). Links that resolved to nothing are left alone.
func (s *Snapshot) PlanMove(from, to string) map[string]string {
	if s.byPath[from] == nil {
		return nil
	}
	return s.PlanMoves(map[string]string{from: to})
}

// PlanMoves is PlanMove for several notes moving at once, such as the notes
// of a moved folder: moves maps each current path to its new one.
func (s *Snapshot) PlanMoves(moves map[string]string) map[string]string {
	moved := map[*Note]*Note{}
	for from, to := range moves {
		n := s.byPath[from]
		if n == nil {
			continue
		}
		c := *n
		c.Path = to
		c.Name = path.Base(to)
		c.Basename = strings.TrimSuffix(c.Name, path.Ext(c.Name))
		c.Folder = ""
		if dir := path.Dir(to); dir != "." {
			c.Folder = dir
		}
		moved[n] = &c
	}
	notes := make([]*Note, len(s.Notes))
	for i, n := range s.Notes {
		notes[i] = n
		if c := moved[n]; c != nil {
			notes[i] = c
		}
	}
	after := newSnapshot(notes, s.Opts, s.Root)
	want := func(p string) string {
		if to, ok := moves[p]; ok {
			return to
		}
		return p
	}

	out := map[string]string{}
	for _, n := range s.Notes {
		an := n
		if c := moved[n]; c != nil {
			an = c
		}
		before, now := s.resolved[n], after.resolved[an]
		affected := false
		for i := range before {
			if before[i] != "" && want(before[i]) != now[i] {
				affected = true
				break
			}
		}
		if !affected {
			continue
		}
		spans := scanLinks(n.Content)
		var b strings.Builder
		last := 0
		changed := false
		for _, sp := range spans {
			old := s.resolveSpan(sp, n.Folder)
			if old == "" || after.resolveSpan(sp, an.Folder) == want(old) {
				continue
			}
			b.WriteString(n.Content[last:sp.start])
			b.WriteString(after.linkText(sp, n.Content[sp.start:sp.end], an.Folder, want(old)))
			last = sp.end
			changed = true
		}
		if changed {
			b.WriteString(n.Content[last:])
			out[n.Path] = b.String()
		}
	}
	return out
}

// linkText writes a link target from a note in folder to the note at target,
// in the style of the original link.
func (s *Snapshot) linkText(sp linkSpan, orig, folder, target string) string {
	keepExt := strings.HasSuffix(strings.ToLower(orig), ".md")
	trim := func(p string) string {
		if !keepExt && strings.HasSuffix(strings.ToLower(p), ".md") {
			return p[:len(p)-3]
		}
		return p
	}
	if sp.markdown {
		rel := trim(relPath(folder, target))
		if sp.angle {
			return rel
		}
		return strings.NewReplacer("%", "%25", " ", "%20", "(", "%28", ")", "%29").Replace(rel)
	}
	switch s.Opts.LinkFormat {
	case "absolute":
		return trim(target)
	case "relative":
		rel := trim(relPath(folder, target))
		if !strings.Contains(rel, "/") && s.resolve(rel, "", folder) != target {
			rel = "./" + rel
		}
		return rel
	}
	base := trim(path.Base(target))
	if s.resolve(base, "", folder) == target {
		return base
	}
	return trim(target)
}

// relPath returns the slash path of target relative to the folder dir.
func relPath(dir, target string) string {
	var d []string
	if dir != "" {
		d = strings.Split(dir, "/")
	}
	t := strings.Split(target, "/")
	i := 0
	for i < len(d) && i < len(t)-1 && d[i] == t[i] {
		i++
	}
	parts := make([]string, 0, len(d)-i+len(t)-i)
	for range d[i:] {
		parts = append(parts, "..")
	}
	return strings.Join(append(parts, t[i:]...), "/")
}

// SortedKeys returns the keys of m in order.
func SortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
