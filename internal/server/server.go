// Package server wires the vault index to MCP tools, resources and prompts.
package server

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"

	"obsidian-mcp/internal/search"
	"obsidian-mcp/internal/vault"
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
	mem   string // memory folder, "" if none
}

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
	s := &Server{cfg: cfg, ix: ix, now: time.Now}
	fsys := ix.Root().FS()
	for _, p := range cfg.Instructions {
		if st, err := fs.Stat(fsys, p); err == nil && !st.IsDir() {
			s.instr = p
			break
		}
	}
	s.skill = discoverSkills(fsys, cfg.Skills)
	if d := strings.Trim(cfg.Memory.Dir, "/"); d != "" {
		if st, err := fs.Stat(fsys, d); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("memory.dir %q: not a folder in the vault", d)
		}
		s.mem = d
	}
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
	b.WriteString("This server gives access to an Obsidian vault: Markdown notes, returned raw. ")
	b.WriteString("Tools: read(path) for a note or file; search(text, where, regex, fields, sort, group_by) for everything else — ")
	b.WriteString("text works like Obsidian search, `where` is an Obsidian Bases filter expression such as 'file.hasTag(\"project\") && status == \"done\"'. ")
	b.WriteString("Full reference: resource vault://guide.\n")
	if s.instr != "" {
		if data, err := fs.ReadFile(s.ix.Root().FS(), s.instr); err == nil {
			fmt.Fprintf(&b, "\n# How this vault is kept (%s)\n\n", s.instr)
			b.Write(data)
			b.WriteString("\n")
		}
	}
	if s.mem != "" {
		idx := path.Join(s.mem, s.cfg.Memory.Index)
		fmt.Fprintf(&b, "\n# Memory\n\nNotes kept about working with this user live in %s/, one fact per file. "+
			"Read a file when its index line is relevant: resource memory://<file> or read(%q).\n", s.mem, s.mem+"/<file>")
		if data, err := fs.ReadFile(s.ix.Root().FS(), idx); err == nil {
			fmt.Fprintf(&b, "\nIndex (%s):\n\n", idx)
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

// MCP builds the MCP server.
func (s *Server) MCP(version string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "obsidian-mcp", Version: version}, &mcp.ServerOptions{
		Instructions: s.Instructions(),
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "read",
		Description: "Read a note or any text file of the vault, raw, with line numbers and an etag. " +
			"path is a vault path (Folder/Note.md) or a note name as written inside [[…]]. " +
			"Use offset and limit (in lines) for long files.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.readTool)

	mcp.AddTool(srv, &mcp.Tool{
		Name: "search",
		Description: "Search the vault. Combine text (Obsidian-style words: substrings, all required, \"phrase\", -exclude), " +
			"regex (RE2, per line), where (Obsidian Bases filter expression or {and|or|not: [...]}), " +
			"fields (properties or expressions to show), sort, group_by (counts instead of a list). " +
			"Also lists folders (where: 'file.inFolder(\"X\")'), tags (group_by: \"file.tags\"), property values (group_by: \"status\") and backlinks (where: 'file.hasLink(link(\"Note\"))'). " +
			"The templates folder is skipped unless included. Expression reference: resource vault://guide.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.searchTool)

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

	if s.mem != "" {
		s.addMemory(srv)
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

// addMemory exposes each file of the memory folder as memory://<file>, plus
// a template so files created after start-up can be read too.
func (s *Server) addMemory(srv *mcp.Server) {
	fsys := s.ix.Root().FS()
	read := func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := req.Params.URI
		name, err := url.PathUnescape(strings.TrimPrefix(uri, "memory://"))
		if err != nil || name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		data, err := fs.ReadFile(fsys, path.Join(s.mem, name))
		if err != nil {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		return textResource(uri, string(data)), nil
	}
	entries, _ := fs.ReadDir(fsys, s.mem)
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		srv.AddResource(&mcp.Resource{URI: "memory://" + url.PathEscape(e.Name()), Name: "memory/" + e.Name(), MIMEType: mimeFor(e.Name())}, read)
	}
	srv.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "memory://{file}", Name: "memory",
		Description: "A file of the agent's memory folder (" + s.mem + ").", MIMEType: "text/markdown",
	}, read)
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
	Path   string `json:"path" jsonschema:"Vault path (Folder/Note.md) or note name as in [[…]]."`
	Offset int    `json:"offset,omitempty" jsonschema:"First line to return, counted from 1."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Number of lines to return (default 2000)."`
}

func (s *Server) readTool(_ context.Context, _ *mcp.CallToolRequest, a ReadArgs) (*mcp.CallToolResult, any, error) {
	text, err := s.Read(a)
	if err != nil {
		return nil, nil, err
	}
	return textResult(text), nil, nil
}

// Read implements the read tool.
func (s *Server) Read(a ReadArgs) (string, error) {
	snap, err := s.ix.Snapshot()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Path) == "" {
		return "", errors.New("path is required")
	}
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
		return "", fmt.Errorf("%q matches several notes, give the path: %s", a.Path, strings.Join(paths, ", "))
	default:
		clean, err := vault.CleanPath(a.Path)
		if err != nil {
			return "", err
		}
		if snap.Opts.Hidden(clean) {
			return "", fmt.Errorf("%s: not accessible (hidden or excluded folder)", clean)
		}
		data, clean, err := snap.ReadFile(clean)
		if err != nil {
			return "", fmt.Errorf("%s: not found (give a vault path like Folder/Note.md or a note name)", a.Path)
		}
		if !utf8.Valid(data) {
			return "", fmt.Errorf("%s is a binary file", clean)
		}
		content, p = string(data), clean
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
		return "", fmt.Errorf("%s has %d lines, offset %d is past the end", p, len(lines), start)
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
	return header + "\n" + body.String(), nil
}

func (s *Server) searchTool(_ context.Context, _ *mcp.CallToolRequest, req search.Request) (*mcp.CallToolResult, any, error) {
	text, err := s.Search(req)
	if err != nil {
		return nil, nil, err
	}
	return textResult(text), nil, nil
}

// Search implements the search tool.
func (s *Server) Search(req search.Request) (string, error) {
	snap, err := s.ix.Snapshot()
	if err != nil {
		return "", err
	}
	return search.Run(snap, req, s.now())
}
