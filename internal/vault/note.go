package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// Note is one parsed Markdown file. A Note is immutable once built: a changed
// file produces a new Note on the next refresh.
type Note struct {
	Path     string // vault-relative, slash-separated, NFC: "Folder/Name.md"
	Real     string // path as stored on disk (may be NFD on macOS)
	Name     string // "Name.md"
	Basename string // "Name"
	Folder   string // "Folder", "" for the vault root
	Ext      string // "md"
	Size     int64
	MTime    time.Time
	CTime    time.Time
	ETag     string

	Content string // raw file content, exactly as on disk

	Props    map[string]any // frontmatter as decoded by YAML; nil when absent
	PropsErr string         // YAML error, if the frontmatter is invalid
	BodyLine int            // 0-based index of the first line after the frontmatter

	Tags     []string  // without '#', frontmatter and inline, deduplicated
	Links    []LinkRef // outgoing links and embeds, in document order
	Headings []Heading

	lines      []string // content split by line, NFC
	foldLines  []string // lines lowercased and normalised for text search
	foldName   string
	headingSet map[int]bool
}

type LinkRef struct {
	Target      string // link target without heading/block, e.g. "Folder/Note"
	Display     string
	Embed       bool
	Frontmatter bool
	Markdown    bool // [text](target) style; target is relative to the note's folder
}

type Heading struct {
	Level int
	Text  string
	Line  int // 0-based
}

var (
	wikiLinkRe = regexp.MustCompile(`(!?)\[\[([^\[\]\n]+?)\]\]`)
	mdLinkRe   = regexp.MustCompile(`(!?)\[([^\]\n]*)\]\(\s*(<[^>\n]+>|[^)\s]+)(?:\s+"[^"\n]*")?\s*\)`)
	tagRe      = regexp.MustCompile(`(?:^|[\s(\[{,;])#([^\s#!"$%&'()*+,.:;<=>?@\[\]^` + "`" + `{|}~\\]+)`)
	inlineCode = regexp.MustCompile("`[^`\n]*`")
	headingRe  = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)[ \t]*#*[ \t]*$`)
	allDigits  = regexp.MustCompile(`^[0-9]+$`)
)

// ETag identifies a version of a file's content. read returns it, and write
// needs it to overwrite a file, so a change made since the read is not lost.
func ETag(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// FoldText lowercases and normalises text for case-insensitive substring search:
// NFC, lower case, "ё" → "е".
func FoldText(s string) string {
	s = strings.ToLower(norm.NFC.String(s))
	return strings.ReplaceAll(s, "ё", "е")
}

func parseNote(p, real string, data []byte, size int64, mtime, ctime time.Time) *Note {
	content := string(data)
	n := &Note{
		Path:    p,
		Real:    real,
		Name:    path.Base(p),
		Ext:     "md",
		Size:    size,
		MTime:   mtime,
		CTime:   ctime,
		ETag:    ETag(data),
		Content: content,
	}
	n.Basename = strings.TrimSuffix(n.Name, path.Ext(n.Name))
	if dir := path.Dir(p); dir != "." {
		n.Folder = dir
	}

	nfc := norm.NFC.String(content)
	lines := strings.Split(nfc, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	n.lines = lines

	n.parseFrontmatter()
	n.parseBody()

	n.foldLines = make([]string, len(lines))
	for i, l := range lines {
		n.foldLines[i] = FoldText(l)
	}
	n.foldName = FoldText(n.Basename)
	n.headingSet = make(map[int]bool, len(n.Headings))
	for _, h := range n.Headings {
		n.headingSet[h.Line] = true
	}
	return n
}

func (n *Note) parseFrontmatter() {
	if len(n.lines) == 0 || n.lines[0] != "---" {
		return
	}
	for i := 1; i < len(n.lines); i++ {
		if n.lines[i] != "---" {
			continue
		}
		n.BodyLine = i + 1
		raw := strings.Join(n.lines[1:i], "\n")
		var props map[string]any
		if err := yaml.Unmarshal([]byte(raw), &props); err != nil {
			n.PropsErr = err.Error()
			return
		}
		n.Props = props
		for k, v := range props {
			collectFrontmatterLinks(v, &n.Links)
			if k == "tags" || k == "tag" {
				for _, t := range tagValues(v) {
					n.addTag(t)
				}
			}
		}
		return
	}
}

func tagValues(v any) []string {
	var out []string
	switch t := v.(type) {
	case string:
		for _, f := range strings.FieldsFunc(t, func(r rune) bool { return r == ',' || r == ' ' }) {
			out = append(out, f)
		}
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func collectFrontmatterLinks(v any, out *[]LinkRef) {
	switch t := v.(type) {
	case string:
		for _, m := range wikiLinkRe.FindAllStringSubmatch(t, -1) {
			if l, ok := parseWikiLink(m[2]); ok {
				l.Embed = m[1] == "!"
				l.Frontmatter = true
				*out = append(*out, l)
			}
		}
	case []any:
		for _, e := range t {
			collectFrontmatterLinks(e, out)
		}
	case map[string]any:
		for _, e := range t {
			collectFrontmatterLinks(e, out)
		}
	}
}

// parseWikiLink splits "target#heading|display" into a LinkRef.
func parseWikiLink(inner string) (LinkRef, bool) {
	target, display, _ := strings.Cut(inner, "|")
	target = StripSubpath(target)
	if target == "" {
		return LinkRef{}, false
	}
	return LinkRef{Target: target, Display: strings.TrimSpace(display)}, true
}

// StripSubpath removes "#heading" or "#^block" from a link target.
func StripSubpath(target string) string {
	if i := strings.IndexByte(target, '#'); i >= 0 {
		target = target[:i]
	}
	return strings.TrimSpace(norm.NFC.String(target))
}

func (n *Note) addTag(t string) {
	t = strings.TrimPrefix(strings.TrimSpace(norm.NFC.String(t)), "#")
	if t == "" || allDigits.MatchString(t) {
		return
	}
	for _, have := range n.Tags {
		if strings.EqualFold(have, t) {
			return
		}
	}
	n.Tags = append(n.Tags, t)
}

func (n *Note) parseBody() {
	fence := ""
	for i := n.BodyLine; i < len(n.lines); i++ {
		line := n.lines[i]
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
		if m := headingRe.FindStringSubmatch(line); m != nil {
			n.Headings = append(n.Headings, Heading{Level: len(m[1]), Text: m[2], Line: i})
		}
		code := inlineCode.ReplaceAllString(line, " ")
		for _, m := range wikiLinkRe.FindAllStringSubmatch(code, -1) {
			if l, ok := parseWikiLink(m[2]); ok {
				l.Embed = m[1] == "!"
				n.Links = append(n.Links, l)
			}
		}
		for _, m := range mdLinkRe.FindAllStringSubmatch(code, -1) {
			target := strings.Trim(m[3], "<>")
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "obsidian:") {
				continue
			}
			if dec, err := url.PathUnescape(target); err == nil {
				target = dec
			}
			target = StripSubpath(target)
			if target == "" {
				continue
			}
			n.Links = append(n.Links, LinkRef{Target: target, Display: m[2], Embed: m[1] == "!", Markdown: true})
		}
		for _, m := range tagRe.FindAllStringSubmatch(code, -1) {
			n.addTag(m[1])
		}
	}
}

// Lines returns the NFC lines of the note.
func (n *Note) Lines() []string { return n.lines }

// FoldLines returns the lines lowercased and normalised for search.
func (n *Note) FoldLines() []string { return n.foldLines }

// FoldName returns the normalised basename.
func (n *Note) FoldName() string { return n.foldName }

// IsHeadingLine reports whether the 0-based line is a heading.
func (n *Note) IsHeadingLine(i int) bool { return n.headingSet[i] }

// Section returns the text under the first heading whose text equals name
// (case-insensitive), up to the next heading of the same or a higher level.
func (n *Note) Section(name string) (string, bool) {
	want := FoldText(strings.TrimSpace(strings.TrimLeft(name, "# ")))
	for i, h := range n.Headings {
		if FoldText(h.Text) != want {
			continue
		}
		end := len(n.lines)
		for _, next := range n.Headings[i+1:] {
			if next.Level <= h.Level {
				end = next.Line
				break
			}
		}
		return strings.Trim(strings.Join(n.lines[h.Line+1:end], "\n"), "\n"), true
	}
	return "", false
}

// HasTag reports whether the note has the tag or a nested tag below it.
func (n *Note) HasTag(tag string) bool {
	tag = FoldText(strings.TrimPrefix(strings.TrimSpace(tag), "#"))
	if tag == "" {
		return false
	}
	for _, t := range n.Tags {
		ft := FoldText(t)
		if ft == tag || strings.HasPrefix(ft, tag+"/") {
			return true
		}
	}
	return false
}

// InFolder reports whether the note lies in folder or any of its subfolders.
func (n *Note) InFolder(folder string) bool {
	folder = strings.Trim(norm.NFC.String(strings.TrimSpace(folder)), "/")
	if folder == "" {
		return true
	}
	return n.Folder == folder || strings.HasPrefix(n.Folder, folder+"/")
}
