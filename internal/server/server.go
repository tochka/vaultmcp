// Package server wires the vault index to MCP tools, resources and prompts.
package server

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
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
	cfg   *Config
	ix    *vault.Index
	now   func() time.Time
	instr string // path of the instructions file, "" if none
	skill []Skill
	// wmu makes each write tool call one step: its checks (etag, existence,
	// the link plan of a move) and the writes based on them. vault.Index
	// locks only around single operations, so two calls could otherwise both
	// pass their checks and then overwrite each other.
	wmu    sync.Mutex
	log    *auditLog
	closer io.Closer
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
	s := &Server{cfg: cfg, ix: ix, now: time.Now, log: newAuditLog(os.Stderr)}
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
	fsys := ix.Root().FS()
	for _, p := range cfg.Instructions {
		if st, err := fs.Stat(fsys, p); err == nil && !st.IsDir() {
			s.instr = p
			break
		}
	}
	s.skill = discoverSkills(fsys, cfg.Skills)
	return s, nil
}

// Index exposes the vault index (for the CLI).
func (s *Server) Index() *vault.Index { return s.ix }

// Skills returns the discovered skills.
func (s *Server) Skills() []Skill { return s.skill }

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
func (s *Server) Instructions() string {
	var b strings.Builder
	// Each tool describes itself in tools/list; this only adds what spans
	// the tools, so nothing here needs to change with read-only mode.
	b.WriteString("This server gives access to an Obsidian vault: a folder of Markdown notes, returned raw. ")
	b.WriteString("Obsidian adds [[wikilinks]], YAML frontmatter properties, #tags and ![[embeds]] to Markdown; ")
	b.WriteString("resource vault://guide explains them and the Obsidian Bases expression language that search filters use: read it before writing notes or filters. ")
	b.WriteString("Paths are full paths from the vault root, as read and search show them (Projects/Alpha.md).\n")
	if s.instr != "" {
		if data, err := fs.ReadFile(s.ix.Root().FS(), s.instr); err == nil {
			fmt.Fprintf(&b, "\n# How this vault is kept (%s)\n\n", s.instr)
			b.Write(data)
			b.WriteString("\n")
		}
	}
	if len(s.skill) > 0 {
		b.WriteString("\n# Skills\n\nBefore doing one of these kinds of work, read the skill's resource (skill://<name>) and follow it. Each is also a prompt.\n")
		for _, sk := range s.skill {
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
func (s *Server) MCP(version string) *mcp.Server {
	return s.mcpServer(version, !s.cfg.ReadOnly)
}

func (s *Server) mcpServer(version string, writeTools bool) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "vaultmcp", Version: version}, &mcp.ServerOptions{
		Instructions: s.Instructions(),
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "read",
		Description: "Read a note or any text file of the vault, raw, with line numbers and an etag. " +
			"path is a vault path (Folder/Note.md) or a note name as written inside [[…]]. " +
			"Use offset and limit (in lines) for long files. " +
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

	if s.instr != "" {
		srv.AddResource(&mcp.Resource{
			URI: "vault://instructions", Name: "instructions", Title: "How this vault is kept",
			Description: "The vault's own instructions for agents (" + s.instr + ").", MIMEType: "text/markdown",
		}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			data, err := fs.ReadFile(s.ix.Root().FS(), s.instr)
			if err != nil {
				return nil, err
			}
			return textResource("vault://instructions", string(data)), nil
		})
	}

	for _, sk := range s.skill {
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

// readTool serves read and records the call in the audit log.
func (s *Server) readTool(_ context.Context, req *mcp.CallToolRequest, a ReadArgs) (*mcp.CallToolResult, any, error) {
	client, _ := callClient(req)
	text, target, err := s.read(a)
	s.log.read(client, a, target, len(text), err)
	if err != nil {
		return nil, nil, err
	}
	return textResult(text), nil, nil
}

// Read implements the read tool.
func (s *Server) Read(a ReadArgs) (string, error) {
	text, _, err := s.read(a)
	return text, err
}

// read implements the read tool and tells what the path resolved to.
func (s *Server) read(a ReadArgs) (string, readTarget, error) {
	snap, err := s.ix.Snapshot()
	if err != nil {
		return "", readTarget{}, err
	}
	if dir, ok := vault.FolderPath(a.Path); ok && snap.IsFolder(dir) {
		text, err := s.listFolder(snap, dir, a)
		return text, readTarget{path: dir, folder: true}, err
	}
	text, p, err := readFile(snap, a)
	return text, readTarget{path: p}, err
}

// readFile reads a file for the read tool and returns its resolved path.
func readFile(snap *vault.Snapshot, a ReadArgs) (string, string, error) {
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
		return "", "", fmt.Errorf("%q matches several notes, give the path: %s", a.Path, strings.Join(paths, ", "))
	default:
		clean, err := vault.CleanPath(a.Path)
		if err != nil {
			return "", "", err
		}
		if snap.Opts.Hidden(clean) {
			return "", clean, fmt.Errorf("%s: not accessible (hidden or excluded folder)", clean)
		}
		data, clean, err := snap.ReadFile(clean)
		if err != nil {
			return "", "", fmt.Errorf("%s: not found (give a vault path like Folder/Note.md or a note name)", a.Path)
		}
		if !utf8.Valid(data) {
			return "", clean, fmt.Errorf("%s is a binary file", clean)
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
		return "", p, fmt.Errorf("%s has %d lines, offset %d is past the end", p, len(lines), start)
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
	return header + "\n" + body.String(), p, nil
}

// searchTool serves search and records the call in the audit log.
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

// search implements the search tool and counts the notes that matched.
func (s *Server) search(req search.Request) (string, int, error) {
	snap, err := s.ix.Snapshot()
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
