package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/vault"
)

// writeLog appends one JSON line per change, outside the vault, so that it
// is clear what to roll back from the sync history and when.
type writeLog struct {
	mu sync.Mutex
	w  io.Writer
}

type logEntry struct {
	Time   time.Time `json:"time"`
	Client string    `json:"client,omitempty"`
	Tool   string    `json:"tool"`
	Path   string    `json:"path"`
	To     string    `json:"to,omitempty"`
	Before *int      `json:"bytes_before,omitempty"` // absent for a new file
	After  *int      `json:"bytes_after,omitempty"`  // absent for a move
	Note   string    `json:"note,omitempty"`
}

func (l *writeLog) add(e logEntry) {
	if l == nil || l.w == nil {
		return
	}
	line, _ := json.Marshal(e)
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.w.Write(append(line, '\n'))
}

func intp(n int) *int { return &n }

// WriteArgs are the arguments of the write tool.
type WriteArgs struct {
	Path    string `json:"path" jsonschema:"Vault path of the file, e.g. Projects/New idea.md. .md is added when the name has no extension."`
	Content string `json:"content" jsonschema:"The whole file content."`
	ETag    string `json:"etag,omitempty" jsonschema:"Required to overwrite an existing file: the etag from your last read of it."`
}

// EditArgs are the arguments of the edit tool.
type EditArgs struct {
	Path       string `json:"path" jsonschema:"Vault path or note name as in [[…]]."`
	Old        string `json:"old" jsonschema:"Exact text to replace, without line numbers. Must occur exactly once unless replace_all is set."`
	New        string `json:"new" jsonschema:"Replacement text; empty deletes old."`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"Replace every occurrence of old."`
	ETag       string `json:"etag,omitempty" jsonschema:"Optional: fail if the file changed since the read that returned this etag."`
}

// MoveArgs are the arguments of the move tool.
type MoveArgs struct {
	From string `json:"from" jsonschema:"Vault path or note name as in [[…]]."`
	To   string `json:"to" jsonschema:"New name (renames in place), new path (Folder/Name.md), or a folder ending in / (keeps the name)."`
}

// DeleteArgs are the arguments of the delete tool.
type DeleteArgs struct {
	Path string `json:"path" jsonschema:"Vault path or note name as in [[…]]."`
}

func (s *Server) addWriteTools(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name: "write",
		Description: "Create a file, or overwrite one with the etag from your last read of it. " +
			"Prefer edit for changes to an existing note. Folders are created as needed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, wrap(s.write))
	mcp.AddTool(srv, &mcp.Tool{
		Name: "edit",
		Description: "Replace text in a note, like a code editor's edit: old must occur exactly once (or set replace_all). " +
			"Also edits frontmatter properties (old: 'status: active', new: 'status: done') and inserts under a heading " +
			"(old: '## Log\\n', new: '## Log\\n- entry\\n'). Changes that leave the frontmatter invalid YAML are refused.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, wrap(s.edit))
	mcp.AddTool(srv, &mcp.Tool{
		Name: "move",
		Description: "Rename or move a note or file and rewrite the links to it in every note, as Obsidian does. " +
			"to without a folder renames in place; Folder/ moves keeping the name. Never replaces an existing file.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, wrap(s.move))
	mcp.AddTool(srv, &mcp.Tool{
		Name: "delete",
		Description: "Move a note or file to the vault's trash folder (nothing is erased). " +
			"Lists the notes that linked to it: those links are now broken.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: false, OpenWorldHint: ptr(false)},
	}, wrap(s.delete))
}

// wrap turns a write implementation into a tool handler that knows the client.
func wrap[A any](f func(client string, a A) (string, error)) mcp.ToolHandlerFor[A, any] {
	return func(_ context.Context, req *mcp.CallToolRequest, a A) (*mcp.CallToolResult, any, error) {
		client := ""
		if req != nil && req.Session != nil {
			if p := req.Session.InitializeParams(); p != nil && p.ClientInfo != nil {
				client = p.ClientInfo.Name
			}
		}
		text, err := f(client, a)
		if err != nil {
			return nil, nil, err
		}
		return textResult(text), nil, nil
	}
}

// target finds the vault path of an existing note or file named by ref.
func target(snap *vault.Snapshot, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", errors.New("path is required")
	}
	cands := snap.Lookup(ref)
	switch {
	case len(cands) == 1:
		return cands[0].Path, nil
	case len(cands) > 1:
		paths := make([]string, len(cands))
		for i, n := range cands {
			paths[i] = n.Path
		}
		return "", fmt.Errorf("%q matches several notes, give the path: %s", ref, strings.Join(paths, ", "))
	}
	return vault.CleanPath(ref)
}

// checkFrontmatter refuses content whose frontmatter is not valid YAML,
// unless the frontmatter is exactly as it was: a note that was already broken
// can still have its body edited.
func checkFrontmatter(before, after string, existed bool) error {
	err := vault.CheckFrontmatter(after)
	if err == nil {
		return nil
	}
	if existed {
		fb, okb := vault.Frontmatter(before)
		fa, oka := vault.Frontmatter(after)
		if okb && oka && fb == fa {
			return nil
		}
	}
	return err
}

func (s *Server) write(client string, a WriteArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	p, err := vault.CleanPath(a.Path)
	if err != nil {
		return "", err
	}
	if path.Ext(p) == "" {
		p += ".md"
	}
	cur, exists, err := s.ix.ReadCurrent(p)
	if err != nil {
		return "", err
	}
	switch {
	case exists && a.ETag == "":
		return "", fmt.Errorf("%s already exists: read it and pass its etag to overwrite, or use edit", p)
	case exists && a.ETag != vault.ETag(cur):
		return "", fmt.Errorf("%s changed since it was read (etag %s, now %s): read it again", p, a.ETag, vault.ETag(cur))
	case !exists && a.ETag != "":
		return "", fmt.Errorf("%s does not exist any more: write without etag to create it", p)
	}
	if err := checkFrontmatter(string(cur), a.Content, exists); err != nil {
		return "", fmt.Errorf("%s: %w; nothing written", p, err)
	}
	if err := s.ix.WriteFile(p, []byte(a.Content)); err != nil {
		return "", err
	}
	e := logEntry{Time: s.now(), Client: client, Tool: "write", Path: p, After: intp(len(a.Content))}
	verb := "Created"
	if exists {
		e.Before = intp(len(cur))
		verb = "Updated"
	}
	s.log.add(e)
	return fmt.Sprintf("%s %s · etag %s", verb, p, vault.ETag([]byte(a.Content))), nil
}

func (s *Server) edit(client string, a EditArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	snap, err := s.ix.Fresh()
	if err != nil {
		return "", err
	}
	p, err := target(snap, a.Path)
	if err != nil {
		return "", err
	}
	data, exists, err := s.ix.ReadCurrent(p)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", fmt.Errorf("%s: not found", p)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("%s is a binary file", p)
	}
	if a.ETag != "" && a.ETag != vault.ETag(data) {
		return "", fmt.Errorf("%s changed since it was read (etag %s, now %s): read it again", p, a.ETag, vault.ETag(data))
	}
	content, old, repl := string(data), a.Old, a.New
	if old == "" {
		return "", errors.New("old is empty: give the exact text to replace (use write to create a file)")
	}
	if old == repl {
		return "", errors.New("old and new are the same")
	}
	if !strings.Contains(content, old) && strings.Contains(content, "\r\n") && !strings.Contains(old, "\r") {
		// The file has Windows line ends; read shows lines without them.
		old = strings.ReplaceAll(old, "\n", "\r\n")
		repl = strings.ReplaceAll(repl, "\n", "\r\n")
	}
	n := strings.Count(content, old)
	switch {
	case n == 0:
		return "", fmt.Errorf("%s: old text not found; read the note again and copy the text exactly, without line numbers", p)
	case n > 1 && !a.ReplaceAll:
		return "", fmt.Errorf("%s: old text occurs %d times: add surrounding lines to make it unique, or set replace_all", p, n)
	}
	updated := strings.ReplaceAll(content, old, repl)
	if err := checkFrontmatter(content, updated, true); err != nil {
		return "", fmt.Errorf("%s: %w; nothing written", p, err)
	}
	if err := s.ix.WriteFile(p, []byte(updated)); err != nil {
		return "", err
	}
	s.log.add(logEntry{Time: s.now(), Client: client, Tool: "edit", Path: p, Before: intp(len(content)), After: intp(len(updated))})
	return fmt.Sprintf("Edited %s: %d replacement%s · etag %s", p, n, plural(n), vault.ETag([]byte(updated))), nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (s *Server) move(client string, a MoveArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	snap, err := s.ix.Fresh()
	if err != nil {
		return "", err
	}
	from, err := target(snap, a.From)
	if err != nil {
		return "", err
	}
	if _, exists, err := s.ix.ReadCurrent(from); err != nil {
		return "", err
	} else if !exists {
		return "", fmt.Errorf("%s: not found", from)
	}
	raw := strings.TrimSpace(strings.ReplaceAll(a.To, "\\", "/"))
	if raw == "" {
		return "", errors.New("to is required")
	}
	to := ""
	switch {
	case strings.HasSuffix(raw, "/"):
		to = strings.TrimSuffix(raw, "/") + "/" + path.Base(from)
	case !strings.Contains(raw, "/"):
		to = path.Join(path.Dir(from), raw)
	default:
		to = raw
	}
	if to, err = vault.CleanPath(to); err != nil {
		return "", err
	}
	isNote := snap.Note(from) != nil
	if isNote && !strings.EqualFold(path.Ext(to), ".md") {
		to += ".md"
	}
	if to == from {
		return "", fmt.Errorf("%s: already at that path", from)
	}

	plan := snap.PlanMove(from, to)
	if err := s.ix.Rename(from, to); err != nil {
		return "", err
	}
	s.log.add(logEntry{Time: s.now(), Client: client, Tool: "move", Path: from, To: to})

	var updated, skipped []string
	for _, p := range vault.SortedKeys(plan) {
		dest := p
		if p == from {
			dest = to
		}
		cur, exists, err := s.ix.ReadCurrent(dest)
		if err != nil || !exists || vault.ETag(cur) != snap.Note(p).ETag {
			skipped = append(skipped, dest)
			continue
		}
		content := plan[p]
		if err := checkFrontmatter(string(cur), content, true); err != nil {
			skipped = append(skipped, dest)
			continue
		}
		if err := s.ix.WriteFile(dest, []byte(content)); err != nil {
			skipped = append(skipped, dest)
			continue
		}
		s.log.add(logEntry{Time: s.now(), Client: client, Tool: "move", Path: dest, Before: intp(len(cur)), After: intp(len(content)), Note: "links to " + to})
		updated = append(updated, dest)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Moved %s → %s.", from, to)
	if len(updated) > 0 {
		fmt.Fprintf(&b, "\nUpdated links in %d note%s: %s", len(updated), plural(len(updated)), strings.Join(updated, ", "))
	}
	if len(skipped) > 0 {
		fmt.Fprintf(&b, "\nCould not update links in (changed meanwhile or would break the frontmatter; fix by hand): %s", strings.Join(skipped, ", "))
	}
	if !isNote {
		b.WriteString("\nLinks to files other than notes are not rewritten: search for the old name and edit them.")
	}
	return b.String(), nil
}

func (s *Server) delete(client string, a DeleteArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	snap, err := s.ix.Fresh()
	if err != nil {
		return "", err
	}
	p, err := target(snap, a.Path)
	if err != nil {
		return "", err
	}
	cur, exists, err := s.ix.ReadCurrent(p)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", fmt.Errorf("%s: not found", p)
	}
	var linked []string
	for _, n := range snap.Backlinks(p) {
		linked = append(linked, n.Path)
	}
	dest, err := s.ix.MoveToTrash(p)
	if err != nil {
		return "", err
	}
	s.log.add(logEntry{Time: s.now(), Client: client, Tool: "delete", Path: p, To: dest, Before: intp(len(cur))})
	out := fmt.Sprintf("Moved %s to the trash (%s).", p, dest)
	if len(linked) > 0 {
		out += fmt.Sprintf("\n%d note%s linked to it, those links are now broken: %s", len(linked), plural(len(linked)), strings.Join(linked, ", "))
	}
	return out, nil
}
