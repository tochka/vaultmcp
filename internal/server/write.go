package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"unicode/utf8"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/auth"
	"github.com/tochka/vaultmcp/internal/vault"
)

// writeLog records every change as a JSON line (slog's JSON handler),
// outside the vault, so that it is clear what to roll back from the sync
// history and when. Refused writes are recorded too, at level WARN.
type writeLog struct {
	l *slog.Logger
}

func newWriteLog(w io.Writer) *writeLog {
	return &writeLog{l: slog.New(slog.NewJSONHandler(w, nil))}
}

type logEntry struct {
	Client string
	Tool   string
	Path   string
	To     string // the new path of a move or delete
	Before *int   // size before; nil for a new file
	After  *int   // size after; nil for a move
	Note   string
}

func (l *writeLog) add(e logEntry) {
	attrs := []slog.Attr{slog.String("tool", e.Tool), slog.String("path", e.Path)}
	if e.Client != "" {
		attrs = append([]slog.Attr{slog.String("client", e.Client)}, attrs...)
	}
	if e.To != "" {
		attrs = append(attrs, slog.String("to", e.To))
	}
	if e.Before != nil {
		attrs = append(attrs, slog.Int("bytes_before", *e.Before))
	}
	if e.After != nil {
		attrs = append(attrs, slog.Int("bytes_after", *e.After))
	}
	if e.Note != "" {
		attrs = append(attrs, slog.String("note", e.Note))
	}
	l.l.LogAttrs(context.Background(), slog.LevelInfo, "change", attrs...)
}

// refused records a write tool call that changed nothing.
func (l *writeLog) refused(client, tool string, err error) {
	l.l.LogAttrs(context.Background(), slog.LevelWarn, "refused",
		slog.String("client", client), slog.String("tool", tool), slog.String("error", err.Error()))
}

func intp(n int) *int { return &n }

// WriteArgs are the arguments of the write tool.
type WriteArgs struct {
	Path    string `json:"path" jsonschema:"Full path from the vault root, extension included: Projects/New idea.md."`
	Content string `json:"content" jsonschema:"The whole file content."`
	ETag    string `json:"etag,omitempty" jsonschema:"Required to overwrite an existing file: the etag from your last read of it."`
}

// EditArgs are the arguments of the edit tool.
type EditArgs struct {
	Path       string `json:"path" jsonschema:"Full path from the vault root, as read and search show it: Projects/Alpha.md."`
	Old        string `json:"old" jsonschema:"Exact text to replace, without line numbers. Must occur exactly once unless replace_all is set."`
	New        string `json:"new" jsonschema:"Replacement text; empty deletes old."`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"Replace every occurrence of old."`
	ETag       string `json:"etag,omitempty" jsonschema:"Optional: fail if the file changed since the read that returned this etag."`
}

// MoveArgs are the arguments of the move tool.
type MoveArgs struct {
	From string `json:"from" jsonschema:"Full path from the vault root: Projects/Alpha.md, or a folder: Projects."`
	To   string `json:"to" jsonschema:"Full new path from the vault root, same extension: Archive/Alpha.md, or for a folder: Archive/Projects."`
}

// DeleteArgs are the arguments of the delete tool.
type DeleteArgs struct {
	Path string `json:"path" jsonschema:"Full path from the vault root: Projects/Alpha.md."`
}

func (s *Server) addWriteTools(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name: "write",
		Description: "Create a file, or overwrite one with the etag from your last read of it. " +
			"path is the full path from the vault root, extension included. Prefer edit for changes to an existing note. Folders are created as needed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, wrap(s, "write", s.write))
	mcp.AddTool(srv, &mcp.Tool{
		Name: "edit",
		Description: "Replace text in a note, like a code editor's edit: old must occur exactly once (or set replace_all). " +
			"Also edits frontmatter properties (old: 'status: active', new: 'status: done') and inserts under a heading " +
			"(old: '## Log\\n', new: '## Log\\n- entry\\n'). Changes that leave the frontmatter invalid YAML are refused.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, wrap(s, "edit", s.edit))
	mcp.AddTool(srv, &mcp.Tool{
		Name: "move",
		Description: "Rename or move a note, a file or a whole folder and rewrite the links to the moved notes in every note, as Obsidian does. " +
			"from and to are full paths from the vault root (a folder without a trailing slash). Never replaces an existing file or folder.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, wrap(s, "move", s.move))
	mcp.AddTool(srv, &mcp.Tool{
		Name: "delete",
		Description: "Move a note or file to the vault's trash folder (nothing is erased). " +
			"Lists the notes that linked to it: those links are now broken.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: false, OpenWorldHint: ptr(false)},
	}, wrap(s, "delete", s.delete))
}

// wrap turns a write implementation into a tool handler that knows the
// client: the token name over HTTP, the name the client gives over stdio.
func wrap[A any](s *Server, tool string, f func(client string, a A) (string, error)) mcp.ToolHandlerFor[A, any] {
	return func(_ context.Context, req *mcp.CallToolRequest, a A) (*mcp.CallToolResult, any, error) {
		client := ""
		var token *sdkauth.TokenInfo
		if req != nil && req.Extra != nil {
			token = req.Extra.TokenInfo
		}
		if token != nil {
			client = token.UserID
		} else if req != nil && req.Session != nil {
			if p := req.Session.InitializeParams(); p != nil && p.ClientInfo != nil {
				client = p.ClientInfo.Name
			}
		}
		// Read tokens are served without the write tools; this is a second
		// line in case a write tool ever reaches one.
		if !auth.HasWrite(token) {
			err := errors.New("this token is read-only")
			s.log.refused(client, tool, err)
			return nil, nil, err
		}
		text, err := f(client, a)
		if err != nil {
			s.log.refused(client, tool, err)
			return nil, nil, err
		}
		return textResult(text), nil, nil
	}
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
	p, err := vault.StrictPath(a.Path)
	if err != nil {
		return "", err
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
	e := logEntry{Client: client, Tool: "write", Path: p, After: intp(len(a.Content))}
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
	p, err := vault.StrictPath(a.Path)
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
	s.log.add(logEntry{Client: client, Tool: "edit", Path: p, Before: intp(len(content)), After: intp(len(updated))})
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
	if dir, err := vault.StrictFolderPath(a.From); err == nil {
		if s.ix.IsFolderOnDisk(dir) {
			return s.moveFolder(client, snap, dir, a.To)
		}
		if path.Ext(dir) == "" {
			return "", fmt.Errorf("%q is not a folder and has no extension: give an existing folder or the full path of a file from the vault root, like Projects/Alpha.md", dir)
		}
	}
	from, err := vault.StrictPath(a.From)
	if err != nil {
		return "", err
	}
	if _, exists, err := s.ix.ReadCurrent(from); err != nil {
		return "", err
	} else if !exists {
		return "", fmt.Errorf("%s: not found", from)
	}
	to, err := vault.StrictPath(a.To)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(path.Ext(to), path.Ext(from)) {
		return "", fmt.Errorf("%s: keep the extension %s", to, path.Ext(from))
	}
	isNote := snap.Note(from) != nil
	if to == from {
		return "", fmt.Errorf("%s: already at that path", from)
	}

	plan := snap.PlanMove(from, to)
	if err := s.ix.Rename(from, to); err != nil {
		return "", err
	}
	s.log.add(logEntry{Client: client, Tool: "move", Path: from, To: to})

	var b strings.Builder
	fmt.Fprintf(&b, "Moved %s → %s.", from, to)
	s.rewriteLinks(&b, client, snap, plan, map[string]string{from: to}, to)
	if !isNote {
		b.WriteString("\nLinks to files other than notes are not rewritten: search for the old name and edit them.")
	}
	return b.String(), nil
}

// rewriteLinks writes the link plan of a move whose files are already moved:
// plan is keyed by the paths before the move, moves maps old paths to new.
// A note that changed since the plan was made is skipped, not overwritten.
// It reports both lists to b.
func (s *Server) rewriteLinks(b *strings.Builder, client string, snap *vault.Snapshot, plan, moves map[string]string, to string) {
	var updated, skipped []string
	for _, p := range vault.SortedKeys(plan) {
		dest := p
		if d, ok := moves[p]; ok {
			dest = d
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
		s.log.add(logEntry{Client: client, Tool: "move", Path: dest, Before: intp(len(cur)), After: intp(len(content)), Note: "links to " + to})
		updated = append(updated, dest)
	}
	if len(updated) > 0 {
		fmt.Fprintf(b, "\nUpdated links in %d note%s: %s", len(updated), plural(len(updated)), strings.Join(updated, ", "))
	}
	if len(skipped) > 0 {
		fmt.Fprintf(b, "\nCould not update links in (changed meanwhile or would break the frontmatter; fix by hand): %s", strings.Join(skipped, ", "))
	}
}

// moveFolder moves a whole folder in one rename and rewrites the links to
// every note in it.
func (s *Server) moveFolder(client string, snap *vault.Snapshot, from, toArg string) (string, error) {
	to, err := vault.StrictFolderPath(toArg)
	if err != nil {
		return "", err
	}
	if to == from {
		return "", fmt.Errorf("%s: already at that path", from)
	}
	moves := map[string]string{}
	for _, n := range snap.NotesUnder(from) {
		moves[n.Path] = to + strings.TrimPrefix(n.Path, from)
	}
	plan := snap.PlanMoves(moves)
	files, err := s.ix.RenameFolder(from, to)
	if err != nil {
		return "", err
	}
	others := 0
	for _, f := range files {
		dest := to + strings.TrimPrefix(f, from)
		s.log.add(logEntry{Client: client, Tool: "move", Path: f, To: dest, Note: "folder " + from + " → " + to})
		if _, ok := moves[f]; !ok {
			others++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Moved folder %s/ → %s/ (%d file%s, %d note%s).", from, to, len(files), plural(len(files)), len(moves), plural(len(moves)))
	s.rewriteLinks(&b, client, snap, plan, moves, to+"/")
	if others > 0 {
		b.WriteString("\nLinks to files other than notes are not rewritten: search for the old paths and edit them.")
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
	p, err := vault.StrictPath(a.Path)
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
	s.log.add(logEntry{Client: client, Tool: "delete", Path: p, To: dest, Before: intp(len(cur))})
	out := fmt.Sprintf("Moved %s to the trash (%s).", p, dest)
	if len(linked) > 0 {
		out += fmt.Sprintf("\n%d note%s linked to it, those links are now broken: %s", len(linked), plural(len(linked)), strings.Join(linked, ", "))
	}
	return out, nil
}
