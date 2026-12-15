// Package server wires the vault index to MCP tools, resources and prompts.
package server

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"

	"github.com/tochka/vaultmcp/internal/search"
	"github.com/tochka/vaultmcp/internal/vault"
)

//go:embed guide.md
var guide string

const (
	readDefaultLines = 2000
	readMaxBytes     = 256 << 10
	maxSkillFiles    = 50
)

// Server holds the index and the vault-provided context.
type Server struct {
	ix  *vault.Index
	now func() time.Time

	st      atomic.Pointer[state]
	checked atomic.Int64 // when state was last checked, Unix nanoseconds
	smu     sync.Mutex   // serialises state checks
	cfgFile *ConfigFile  // nil: the config never changes
	seen    *Config      // the config last taken from cfgFile; guarded by smu
	// wmu makes each write tool call one step: its checks (etag, existence,
	// the link plan of a move) and the writes based on them. vault.Index
	// locks only around single operations, so two calls could otherwise both
	// pass their checks and then overwrite each other.
	wmu    sync.Mutex
	log    *auditLog
	closer io.Closer
	vol    volume
}

// Close releases the audit log.
func (s *Server) Close() error {
	if s.closer != nil {
		return s.closer.Close()
	}
	return nil
}

// SetLogOutput sends the audit log to w (tests, the CLI).
func (s *Server) SetLogOutput(w io.Writer) { s.log = newAuditLog(w) }

// Skill is a folder with SKILL.md.
type Skill struct {
	Name        string
	Description string
	Dir         string   // vault-relative folder
	Files       []string // paths relative to Dir, SKILL.md first
}

// New opens the vault and discovers instructions and skills.
func New(cfg *Config) (*Server, error) {
	opts, err := cfg.VaultOptions()
	if err != nil {
		return nil, err
	}
	ix, err := vault.Open(opts)
	if err != nil {
		return nil, err
	}
	s := &Server{ix: ix, now: time.Now, log: newAuditLog(os.Stderr)}
	// The audit log records reads too, so it is opened in read-only mode as
	// well.
	if file := cfg.AuditLogFile(); file != "" {
		f, err := openAuditLog(file, cfg.Vault)
		if err != nil {
			return nil, err
		}
		s.log = newAuditLog(f)
		s.closer = f
	}
	s.st.Store(s.discover(cfg))
	s.checked.Store(s.now().UnixNano())
	return s, nil
}

// state is what the server serves under one config: the config itself and
// what it found in the vault with it. It never changes; a reload or a change
// in the vault makes a new one.
type state struct {
	cfg   *Config
	instr string // path of the instructions file, "" if none
	skill []Skill
}

// discover finds the instructions file and the skills for cfg.
func (s *Server) discover(cfg *Config) *state {
	st := &state{cfg: cfg}
	fsys := s.ix.Root().FS()
	for _, p := range cfg.Instructions {
		if fi, err := fs.Stat(fsys, p); err == nil && !fi.IsDir() {
			st.instr = p
			break
		}
	}
	st.skill = discoverSkills(fsys, cfg.Skills)
	return st
}

// Watch makes the server follow the config file: an edit takes effect
// within a second, without a restart, except for the settings listed in
// restartOnly. While the file is invalid the server keeps the last valid
// config (and the HTTP mode refuses every request, see ConfigFile.Tokens).
func (s *Server) Watch(cf *ConfigFile) {
	s.smu.Lock()
	defer s.smu.Unlock()
	s.cfgFile = cf
	s.seen, _ = cf.Get()
}

// reloadEvery is how often the config file and the vault's instructions
// and skills are checked for changes.
const reloadEvery = time.Second

// state returns the current state, checking first, at most once every
// reloadEvery, whether the config, the instructions file or the skills
// changed.
func (s *Server) state() *state {
	if time.Duration(s.now().UnixNano()-s.checked.Load()) < reloadEvery {
		return s.st.Load()
	}
	s.smu.Lock()
	defer s.smu.Unlock()
	cur := s.st.Load()
	now := s.now().UnixNano()
	if time.Duration(now-s.checked.Load()) < reloadEvery {
		return cur
	}
	s.checked.Store(now)
	cfg := cur.cfg
	if s.cfgFile != nil {
		if c, err := s.cfgFile.Get(); err == nil && c != s.seen {
			s.seen = c
			cfg = s.apply(cur.cfg, c)
		}
	}
	next := s.discover(cfg)
	if next.cfg == cur.cfg && next.instr == cur.instr && reflect.DeepEqual(next.skill, cur.skill) {
		return cur
	}
	s.st.Store(next)
	return next
}

// restartOnly lists the settings that take effect only on a restart: the
// vault opened, the sockets listened on and the audit log opened at start.
var restartOnly = []struct {
	name string
	get  func(*Config) any
	set  func(dst, src *Config)
}{
	{"vault", func(c *Config) any { return c.Vault }, func(d, s *Config) { d.Vault = s.Vault }},
	{"http.listen", func(c *Config) any { return c.HTTP.Listen }, func(d, s *Config) { d.HTTP.Listen = s.HTTP.Listen }},
	{"audit_log", func(c *Config) any { return c.AuditLogFile() }, func(d, s *Config) { d.AuditLog, d.WriteLog = s.AuditLog, s.WriteLog }},
}

// apply switches from the running config old to the reloaded next and
// returns the config now in effect: next, with the restart-only settings of
// old.
func (s *Server) apply(old, next *Config) *Config {
	c := *next
	for _, r := range restartOnly {
		if !reflect.DeepEqual(r.get(old), r.get(&c)) {
			slog.Warn("config: setting changed, restart to apply it", "setting", r.name)
			r.set(&c, old)
		}
	}
	if opts, err := c.VaultOptions(); err == nil { // LoadConfig checked it
		s.ix.SetOptions(opts)
	}
	slog.Info("config reloaded")
	return &c
}

// snapshot returns the current snapshot, applying a reloaded config first.
func (s *Server) snapshot() (*vault.Snapshot, error) {
	s.state()
	return s.ix.Snapshot()
}

// fresh re-scans the vault, applying a reloaded config first.
func (s *Server) fresh() (*vault.Snapshot, error) {
	s.state()
	return s.ix.Fresh()
}

// Index exposes the vault index (for the CLI).
func (s *Server) Index() *vault.Index { return s.ix }

// Skills returns the discovered skills.
func (s *Server) Skills() []Skill { return s.state().skill }

func discoverSkills(fsys fs.FS, dirs []string) []Skill {
	var out []Skill
	seen := map[string]bool{}
	for _, dir := range dirs {
		dir = strings.Trim(dir, "/")
		entries, err := fs.ReadDir(fsys, dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			skillDir := path.Join(dir, e.Name())
			data, err := fs.ReadFile(fsys, path.Join(skillDir, "SKILL.md"))
			if err != nil {
				continue
			}
			sk := Skill{Name: e.Name(), Dir: skillDir}
			var meta struct {
				Name        string `yaml:"name"`
				Description string `yaml:"description"`
			}
			if fm, ok := frontmatter(string(data)); ok && yaml.Unmarshal([]byte(fm), &meta) == nil {
				if meta.Name != "" {
					sk.Name = meta.Name
				}
				sk.Description = meta.Description
			}
			if seen[sk.Name] {
				continue
			}
			seen[sk.Name] = true
			sk.Files = []string{"SKILL.md"}
			_ = fs.WalkDir(fsys, skillDir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() && strings.HasPrefix(d.Name(), ".") && p != skillDir {
					return fs.SkipDir
				}
				rel := strings.TrimPrefix(p, skillDir+"/")
				if d.IsDir() || rel == "SKILL.md" || strings.HasPrefix(d.Name(), ".") || len(sk.Files) >= maxSkillFiles {
					return nil
				}
				sk.Files = append(sk.Files, rel)
				return nil
			})
			out = append(out, sk)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func frontmatter(text string) (string, bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return "", false
	}
	end := strings.Index(text[4:], "\n---")
	if end < 0 {
		return "", false
	}
	return text[4 : 4+end], true
}

func skillURI(name string, file string) string {
	u := "skill://" + url.PathEscape(name)
	if file != "" && file != "SKILL.md" {
		parts := strings.Split(file, "/")
		for i, p := range parts {
			parts[i] = url.PathEscape(p)
		}
		u += "/" + strings.Join(parts, "/")
	}
	return u
}

// Instructions composes the text sent in the MCP initialize response.
func (s *Server) Instructions() string { return s.instructions(s.state()) }

func (s *Server) instructions(st *state) string {
	var b strings.Builder
	// Each tool describes itself in tools/list; this only adds what spans
	// the tools, so nothing here needs to change with read-only mode.
	b.WriteString("This server gives access to an Obsidian vault: a folder of Markdown notes, returned raw. ")
	b.WriteString("Obsidian adds [[wikilinks]], YAML frontmatter properties, #tags and ![[embeds]] to Markdown; ")
	b.WriteString("resource vault://guide explains them and the Obsidian Bases expression language that search filters use: read it before writing notes or filters. ")
	b.WriteString("Paths are full paths from the vault root, as read and search show them (Projects/Alpha.md).\n")
	if st.instr != "" {
		if data, err := fs.ReadFile(s.ix.Root().FS(), st.instr); err == nil {
			fmt.Fprintf(&b, "\n# How this vault is kept (%s)\n\n", st.instr)
			b.Write(data)
			b.WriteString("\n")
		}
	}
	if len(st.skill) > 0 {
		b.WriteString("\n# Skills\n\nBefore doing one of these kinds of work, read the skill's resource (skill://<name>) and follow it. Each is also a prompt.\n")
		for _, sk := range st.skill {
			fmt.Fprintf(&b, "- %s (%s) — %s\n", sk.Name, skillURI(sk.Name, ""), oneLine(sk.Description))
		}
	}
	return b.String()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// MCP builds the MCP server, with the write tools unless the config is
// read-only.
//
// Over stdio a client keeps one session, which this server is built for:
// tools, instructions and skills are those of the moment it starts. A
// reloaded config still applies to the index (exclude, hide_from_search,
// timezone) and so do the .obsidian/ settings.
func (s *Server) MCP(version string) *mcp.Server {
	st := s.state()
	return s.mcpServer(st, version, !st.cfg.ReadOnly)
}

func (s *Server) mcpServer(st *state, version string, writeTools bool) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "vaultmcp", Version: version}, &mcp.ServerOptions{
		Instructions: s.instructions(st),
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "read",
		Description: "Read a note or any text file of the vault, raw, with line numbers and an etag. " +
			"A file's answer has a second text block, an obsidian:// link that opens the file in Obsidian, for the user. " +
			"path is a vault path (Folder/Note.md) or a note name as written inside [[…]]. " +
			"Use offset and limit (in lines) for long files. " +
			"An image (PNG, JPEG, GIF, WebP) comes back as an image, scaled down if large; a PDF as the text of its pages with the pictures in them (offset and limit then count pages); other binary files only as their type and size. " +
			"A folder path (Projects or Projects/) lists the folder instead, and \"\" lists the vault root: " +
			"subfolders with the number of notes inside, files with their tags; offset and limit then count entries.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.readTool)

	mcp.AddTool(srv, &mcp.Tool{
		Name: "search",
		Description: "Search the vault. Combine text (Obsidian-style words: substrings, all required, \"phrase\", -exclude), " +
			"regex (RE2, per line), where (Obsidian Bases filter expression or {and|or|not: [...]}), " +
			"fields (properties or expressions to show), sort, group_by (counts instead of a list). " +
			"In expressions each note is checked in turn: a bare name (status) is a frontmatter property of that note, " +
			"and file is the note itself: file.path, file.folder, file.tags (tags without #), file.links (notes it links to), file.backlinks (notes linking to it), file.mtime. " +
			"So: list a folder with where: 'file.inFolder(\"Projects\")'; count tags with group_by: \"file.tags\"; " +
			"values of a property with group_by: \"status\"; notes linking to Note with where: 'file.hasLink(link(\"Note\"))'. " +
			"The templates folder is skipped unless included. Full expression reference: resource vault://guide.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.searchTool)

	if writeTools {
		s.addWriteTools(srv)
	}

	srv.AddResource(&mcp.Resource{
		URI: "vault://guide", Name: "guide", Title: "How to use this server",
		Description: "Tools, search recipes and the Bases expression reference.", MIMEType: "text/markdown",
	}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return textResource("vault://guide", guide), nil
	})

	if instr := st.instr; instr != "" {
		srv.AddResource(&mcp.Resource{
			URI: "vault://instructions", Name: "instructions", Title: "How this vault is kept",
			Description: "The vault's own instructions for agents (" + instr + ").", MIMEType: "text/markdown",
		}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			data, err := fs.ReadFile(s.ix.Root().FS(), instr)
			if err != nil {
				return nil, err
			}
			return textResource("vault://instructions", string(data)), nil
		})
	}

	for _, sk := range st.skill {
		for _, f := range sk.Files {
			uri := skillURI(sk.Name, f)
			file := path.Join(sk.Dir, f)
			res := &mcp.Resource{URI: uri, Name: sk.Name + "/" + f, MIMEType: mimeFor(f)}
			if f == "SKILL.md" {
				res.Name = sk.Name
				res.Title = "Skill: " + sk.Name
				res.Description = oneLine(sk.Description)
			}
			srv.AddResource(res, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				data, err := fs.ReadFile(s.ix.Root().FS(), file)
				if err != nil {
					return nil, mcp.ResourceNotFoundError(uri)
				}
				return textResource(uri, string(data)), nil
			})
		}
		skillFile := path.Join(sk.Dir, "SKILL.md")
		name := sk.Name
		srv.AddPrompt(&mcp.Prompt{
			Name:        sk.Name,
			Description: oneLine(sk.Description),
			Arguments:   []*mcp.PromptArgument{{Name: "request", Description: "What to do (optional)."}},
		}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			data, err := fs.ReadFile(s.ix.Root().FS(), skillFile)
			if err != nil {
				return nil, err
			}
			text := "Follow the skill \"" + name + "\" below.\n\n" + string(data)
			if r := strings.TrimSpace(req.Params.Arguments["request"]); r != "" {
				text += "\n\nRequest: " + r
			}
			return &mcp.GetPromptResult{
				Description: oneLine(sk.Description),
				Messages:    []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}},
			}, nil
		})
	}
	return srv
}

func ptr[T any](v T) *T { return &v }

func mimeFor(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".md":
		return "text/markdown"
	case ".py":
		return "text/x-python"
	case ".json":
		return "application/json"
	case ".sh":
		return "text/x-shellscript"
	}
	return "text/plain"
}

func textResource(uri, text string) *mcp.ReadResourceResult {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: mimeFor(uri), Text: text}}}
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// ReadArgs are the arguments of the read tool.
type ReadArgs struct {
	Path   string `json:"path" jsonschema:"Vault path (Folder/Note.md), note name as in [[…]], folder path (Folder) or \"\" for the vault root."`
	Offset int    `json:"offset,omitempty" jsonschema:"First line (or folder entry) to return, counted from 1."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Number of lines (default 2000) or folder entries (default 500) to return."`
}

func (s *Server) readTool(_ context.Context, req *mcp.CallToolRequest, a ReadArgs) (*mcp.CallToolResult, any, error) {
	client, _ := callClient(req)
	text, target, err := s.read(a)
	n := len(text)
	for _, img := range target.images {
		n += len(img.Data)
	}
	s.log.read(client, a, target, n, err)
	if err != nil {
		return nil, nil, err
	}
	res := textResult(text)
	if target.obsidian != "" {
		res.Content = append(res.Content, &mcp.TextContent{Text: target.obsidian})
	}
	for _, img := range target.images {
		res.Content = append(res.Content, img)
	}
	return res, nil, nil
}

// Read implements the read tool. For an image it returns only the text part.
func (s *Server) Read(a ReadArgs) (string, error) {
	text, t, err := s.read(a)
	if t.obsidian != "" {
		text += t.obsidian + "\n"
	}
	return text, err
}

func (s *Server) read(a ReadArgs) (string, readTarget, error) {
	snap, err := s.snapshot()
	if err != nil {
		return "", readTarget{}, err
	}
	if dir, ok := vault.FolderPath(a.Path); ok && snap.IsFolder(dir) {
		text, err := s.listFolder(snap, dir, a)
		return text, readTarget{path: dir, folder: true}, err
	}
	text, t, err := readFile(snap, a)
	if err == nil {
		t.obsidian = obsidianURL(s.state().cfg.ObsidianVaultName(), t.path)
	}
	return text, t, err
}

// obsidianURL is the link that opens the file p in the Obsidian app.
func obsidianURL(vaultName, p string) string {
	// Obsidian finds a note by its path without .md, while other files keep
	// their extension. It builds these links with JavaScript's
	// encodeURIComponent, which writes a space as %20 and "/" as %2F.
	// QueryEscape matches it except that it writes a space as "+", which
	// Obsidian would read literally, and also escapes !'()*, which decode
	// the same.
	enc := func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "+", "%20") }
	return "obsidian://open?vault=" + enc(vaultName) + "&file=" + enc(strings.TrimSuffix(p, ".md"))
}

func readFile(snap *vault.Snapshot, a ReadArgs) (string, readTarget, error) {
	var content, p, etag string
	cands := snap.Lookup(a.Path)
	switch {
	case len(cands) == 1:
		n := cands[0]
		content, p, etag = n.Content, n.Path, n.ETag
	case len(cands) > 1:
		paths := make([]string, len(cands))
		for i, n := range cands {
			paths[i] = n.Path
		}
		return "", readTarget{}, fmt.Errorf("%q matches several notes, give the path: %s", a.Path, strings.Join(paths, ", "))
	default:
		clean, err := vault.CleanPath(a.Path)
		if err != nil {
			return "", readTarget{}, err
		}
		if snap.Opts.Hidden(clean) {
			return "", readTarget{path: clean}, fmt.Errorf("%s: not accessible (hidden or excluded folder)", clean)
		}
		data, clean, err := snap.ReadFile(clean)
		if err != nil {
			return "", readTarget{}, fmt.Errorf("%s: not found (give a vault path like Folder/Note.md or a note name)", a.Path)
		}
		if !utf8.Valid(data) {
			text, imgs, err := readBinary(clean, data, a)
			return text, readTarget{path: clean, images: imgs}, err
		}
		content, p, etag = string(data), clean, vault.ETag(data)
	}

	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	start := max(a.Offset, 1)
	limit := a.Limit
	if limit <= 0 {
		limit = readDefaultLines
	}
	if start > len(lines) && len(lines) > 0 {
		return "", readTarget{path: p}, fmt.Errorf("%s has %d lines, offset %d is past the end", p, len(lines), start)
	}
	end := min(len(lines), start-1+limit)

	var body strings.Builder
	truncated := false
	for i := start - 1; i < end; i++ {
		line := fmt.Sprintf("%6d\t%s\n", i+1, lines[i])
		if body.Len()+len(line) > readMaxBytes {
			end = i
			truncated = true
			break
		}
		body.WriteString(line)
	}
	header := p
	if etag != "" {
		header += " · etag " + etag
	}
	header += fmt.Sprintf(" · lines %d–%d of %d", start, end, len(lines))
	if end < len(lines) {
		hint := "more lines follow"
		if truncated {
			hint = "output size limit reached"
		}
		header += fmt.Sprintf(" (%s: read again with offset %d)", hint, end+1)
	}
	return header + "\n" + body.String(), readTarget{path: p}, nil
}

func (s *Server) searchTool(_ context.Context, req *mcp.CallToolRequest, r search.Request) (*mcp.CallToolResult, any, error) {
	client, _ := callClient(req)
	text, matched, err := s.search(r)
	s.log.search(client, r, matched, len(text), err)
	if err != nil {
		return nil, nil, err
	}
	return textResult(text), nil, nil
}

// Search implements the search tool.
func (s *Server) Search(req search.Request) (string, error) {
	text, _, err := s.search(req)
	return text, err
}

func (s *Server) search(req search.Request) (string, int, error) {
	snap, err := s.snapshot()
	if err != nil {
		return "", 0, err
	}
	return search.Exec(snap, req, s.now())
}

const listDefaultEntries = 500

// listFolder implements read for a folder: its direct children, one per line.
func (s *Server) listFolder(snap *vault.Snapshot, dir string, a ReadArgs) (string, error) {
	entries, err := snap.ListFolder(dir)
	if err != nil {
		return "", err
	}
	name := dir + "/"
	if dir == "" {
		name = "/ (vault root)"
	}
	nDirs := 0
	for _, e := range entries {
		if e.Dir {
			nDirs++
		}
	}
	start := max(a.Offset, 1)
	limit := a.Limit
	if limit <= 0 {
		limit = listDefaultEntries
	}
	if start > len(entries) && len(entries) > 0 {
		return "", fmt.Errorf("%s has %d entries, offset %d is past the end", name, len(entries), start)
	}
	end := min(len(entries), start-1+limit)

	var body strings.Builder
	truncated := false
	for i := start - 1; i < end; i++ {
		e := entries[i]
		line := e.Path
		switch {
		case e.Dir:
			line += fmt.Sprintf("/ · %d note%s", e.Notes, plural(e.Notes))
			if e.Role != "" {
				line += " · " + e.Role + " folder"
			}
		case len(e.Tags) > 0:
			line += " · #" + strings.Join(e.Tags, " #")
		}
		line += "\n"
		if body.Len()+len(line) > readMaxBytes {
			end = i
			truncated = true
			break
		}
		body.WriteString(line)
	}
	header := fmt.Sprintf("%s · folder: %d folder%s, %d file%s", name, nDirs, plural(nDirs), len(entries)-nDirs, plural(len(entries)-nDirs))
	if len(entries) == 0 {
		return header + " · empty\n", nil
	}
	header += fmt.Sprintf(" · entries %d–%d of %d", start, end, len(entries))
	if end < len(entries) {
		hint := "more entries follow"
		if truncated {
			hint = "output size limit reached"
		}
		header += fmt.Sprintf(" (%s: read again with offset %d)", hint, end+1)
	}
	return header + "\n" + body.String(), nil
}
