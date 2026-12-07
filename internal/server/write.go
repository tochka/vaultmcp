package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/auth"
	"github.com/tochka/vaultmcp/internal/vault"
)

func intp(n int) *int { return &n }

// WriteArgs are the arguments of the write tool.
type WriteArgs struct {
	Path     string `json:"path" jsonschema:"Full path from the vault root, extension included: Projects/New idea.md."`
	Content  string `json:"content,omitempty" jsonschema:"The whole file content: text, or with encoding base64 the bytes of an image or PDF in base64."`
	Encoding string `json:"encoding,omitempty" jsonschema:"text (default) or base64, for an image (PNG, JPEG, GIF, WebP) or a PDF."`
	Upload   bool   `json:"upload,omitempty" jsonschema:"For an image or PDF you have as a file: instead of content, get a one-time URL to send its bytes to with curl (remote server only)."`
	ETag     string `json:"etag,omitempty" jsonschema:"Required to overwrite an existing file: the etag from your last read of it."`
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
			"path is the full path from the vault root, extension included. Prefer edit for changes to an existing note. Folders are created as needed. " +
			"An image (PNG, JPEG, GIF, WebP) or a PDF, such as a screenshot, at most 4 MB: if you have it as a file and can run curl, set upload and send the file to the URL returned; " +
			"otherwise set encoding to base64 and pass its bytes in base64 as content.",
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
// client (see callClient) and logs refused calls; the implementation logs
// each change it makes.
func wrap[A any](s *Server, tool string, f func(c caller, a A) (string, error)) mcp.ToolHandlerFor[A, any] {
	return func(_ context.Context, req *mcp.CallToolRequest, a A) (*mcp.CallToolResult, any, error) {
		client, token := callClient(req)
		// Read tokens are served without the write tools; this is a second
		// line in case a write tool ever reaches one.
		if !auth.HasWrite(token) {
			err := errors.New("this token is read-only")
			s.log.refused(client, tool, err)
			return nil, nil, err
		}
		c := caller{name: client, writePaths: auth.WritePaths(token)}
		if req != nil && req.Extra != nil && token != nil {
			c.base = req.Extra.Header.Get(baseURLHeader)
		}
		text, err := f(c, a)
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

func (s *Server) write(c caller, a WriteArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	p, err := vault.StrictPath(a.Path)
	if err != nil {
		return "", err
	}
	if err := s.writable(c, p); err != nil {
		return "", err
	}
	cur, exists, err := s.ix.ReadCurrent(p)
	if err != nil {
		return "", err
	}
	if err := checkWriteETag(p, a.ETag, cur, exists); err != nil {
		return "", err
	}
	if a.Upload {
		if a.Content != "" || a.Encoding != "" {
			return "", errors.New("upload takes no content or encoding: send the bytes to the URL it returns")
		}
		if _, ok := binaryTypes[strings.ToLower(path.Ext(p))]; !ok {
			return "", fmt.Errorf("%s: upload is for images (PNG, JPEG, GIF, WebP) and PDFs; write text as content", p)
		}
		return s.uploads.offer(c, p, a.ETag, s.now())
	}
	data, typ, err := writeContent(p, a)
	if err != nil {
		return "", fmt.Errorf("%s: %w; nothing written", p, err)
	}
	return s.store(c, p, cur, exists, data, typ, typ)
}

// checkWriteETag applies write's rule: an existing file is overwritten only
// with the etag of its current content, a new one is created without etag.
func checkWriteETag(p, etag string, cur []byte, exists bool) error {
	switch {
	case exists && etag == "":
		return fmt.Errorf("%s already exists: read it and pass its etag to overwrite, or use edit", p)
	case exists && etag != vault.ETag(cur):
		return fmt.Errorf("%s changed since it was read (etag %s, now %s): read it again", p, etag, vault.ETag(cur))
	case !exists && etag != "":
		return fmt.Errorf("%s does not exist any more: write without etag to create it", p)
	}
	return nil
}

// store writes data at p for write and for an upload, which have made
// their checks. typ is the MIME type of a binary file, "" for text; note
// goes to the audit log.
func (s *Server) store(c caller, p string, cur []byte, exists bool, data []byte, typ, note string) (string, error) {
	if typ == "" {
		if err := checkFrontmatter(string(cur), string(data), exists); err != nil {
			return "", fmt.Errorf("%s: %w; nothing written", p, err)
		}
	}
	if err := s.checkVolume(c.name, !exists, len(data)); err != nil {
		return "", err
	}
	if err := s.ix.WriteFile(p, data); err != nil {
		return "", err
	}
	s.countVolume(c.name, !exists, len(data))
	e := logEntry{Client: c.name, Tool: "write", Path: p, After: intp(len(data)), Note: note}
	verb := "Created"
	if exists {
		e.Before = intp(len(cur))
		verb = "Updated"
	}
	s.log.change(e)
	if typ != "" {
		return fmt.Sprintf("%s %s · %s · %s · etag %s", verb, p, typ, humanSize(len(data)), vault.ETag(data)), nil
	}
	return fmt.Sprintf("%s %s · etag %s", verb, p, vault.ETag(data)), nil
}

// binaryTypes are the files write takes in base64, by extension.
var binaryTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".pdf":  "application/pdf",
}

// writeContent returns the bytes write puts at p and, for a binary file,
// its MIME type ("" for text).
func writeContent(p string, a WriteArgs) ([]byte, string, error) {
	ext := strings.ToLower(path.Ext(p))
	want, isBinary := binaryTypes[ext]
	switch a.Encoding {
	case "", "text":
		if isBinary {
			return nil, "", fmt.Errorf("%s files are binary: pass their bytes in base64 with encoding base64", ext)
		}
		return []byte(a.Content), "", nil
	case "base64":
	default:
		return nil, "", fmt.Errorf("unknown encoding %q: use text or base64", a.Encoding)
	}
	if !isBinary {
		return nil, "", fmt.Errorf("encoding base64 is for images (PNG, JPEG, GIF, WebP) and PDFs, not %s files; write text as it is", cmp.Or(ext, "extensionless"))
	}
	b64 := a.Content
	// Agents often hold an image as a data URL; the prefix is not part of
	// the file.
	if strings.HasPrefix(b64, "data:") {
		if _, rest, ok := strings.Cut(b64, ";base64,"); ok {
			b64 = rest
		}
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, "", fmt.Errorf("content is not valid base64: %v", err)
	}
	if err := checkBinary(ext, data); err != nil {
		return nil, "", err
	}
	return data, want, nil
}

// checkBinary checks that data is a file of the type binaryTypes gives for
// ext: an agent cannot store an executable or an HTML page under an image
// name, and a truncated or mangled upload is caught before it replaces
// anything.
func checkBinary(ext string, data []byte) error {
	want := binaryTypes[ext]
	if len(data) == 0 {
		return errors.New("the file is empty")
	}
	if len(data) > vault.MaxWriteSize {
		return fmt.Errorf("the file is %s, the limit is %s", humanSize(len(data)), humanSize(vault.MaxWriteSize))
	}
	got, _, _ := strings.Cut(http.DetectContentType(data), ";")
	if got != want {
		return fmt.Errorf("the content is %s, not %s as the extension %s says", got, want, ext)
	}
	if strings.HasPrefix(want, "image/") {
		if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
			return fmt.Errorf("not a valid %s: %v", want, err)
		}
	}
	return nil
}

func (s *Server) edit(c caller, a EditArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	p, err := vault.StrictPath(a.Path)
	if err != nil {
		return "", err
	}
	if err := s.writable(c, p); err != nil {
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
	if err := s.checkVolume(c.name, false, len(updated)); err != nil {
		return "", err
	}
	if err := s.ix.WriteFile(p, []byte(updated)); err != nil {
		return "", err
	}
	s.countVolume(c.name, false, len(updated))
	s.log.change(logEntry{Client: c.name, Tool: "edit", Path: p, Before: intp(len(content)), After: intp(len(updated))})
	return fmt.Sprintf("Edited %s: %d replacement%s · etag %s", p, n, plural(n), vault.ETag([]byte(updated))), nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (s *Server) move(c caller, a MoveArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	snap, err := s.fresh()
	if err != nil {
		return "", err
	}
	if dir, err := vault.StrictFolderPath(a.From); err == nil {
		if s.ix.IsFolderOnDisk(dir) {
			return s.moveFolder(c, snap, dir, a.To)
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
	if err := s.writable(c, from); err != nil {
		return "", err
	}
	if err := s.writable(c, to); err != nil {
		return "", err
	}

	plan := snap.PlanMove(from, to)
	if err := s.ix.Rename(from, to); err != nil {
		return "", err
	}
	s.log.change(logEntry{Client: c.name, Tool: "move", Path: from, To: to})

	var b strings.Builder
	fmt.Fprintf(&b, "Moved %s → %s.", from, to)
	s.rewriteLinks(&b, c, snap, plan, map[string]string{from: to}, to)
	if !isNote {
		b.WriteString("\nLinks to files other than notes are not rewritten: search for the old name and edit them.")
	}
	return b.String(), nil
}

// rewriteLinks writes the link plan of a move whose files are already moved:
// plan is keyed by the paths before the move, moves maps old paths to new.
// A note that changed since the plan was made is skipped, not overwritten.
// It reports both lists to b.
func (s *Server) rewriteLinks(b *strings.Builder, c caller, snap *vault.Snapshot, plan, moves map[string]string, to string) {
	var updated, skipped []string
	for _, p := range vault.SortedKeys(plan) {
		dest := p
		if d, ok := moves[p]; ok {
			dest = d
		}
		if s.writable(c, dest) != nil {
			skipped = append(skipped, dest)
			continue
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
		s.log.change(logEntry{Client: c.name, Tool: "move", Path: dest, Before: intp(len(cur)), After: intp(len(content)), Note: "links to " + to})
		updated = append(updated, dest)
	}
	if len(updated) > 0 {
		fmt.Fprintf(b, "\nUpdated links in %d note%s: %s", len(updated), plural(len(updated)), strings.Join(updated, ", "))
	}
	if len(skipped) > 0 {
		fmt.Fprintf(b, "\nCould not update links in (changed meanwhile, would break the frontmatter, or not changeable by this client; fix by hand): %s", strings.Join(skipped, ", "))
	}
}

// moveFolder moves a whole folder in one rename and rewrites the links to
// every note in it.
func (s *Server) moveFolder(c caller, snap *vault.Snapshot, from, toArg string) (string, error) {
	to, err := vault.StrictFolderPath(toArg)
	if err != nil {
		return "", err
	}
	if to == from {
		return "", fmt.Errorf("%s: already at that path", from)
	}
	if err := s.folderWritable(c, from); err != nil {
		return "", err
	}
	if err := s.folderWritable(c, to); err != nil {
		return "", err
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
		s.log.change(logEntry{Client: c.name, Tool: "move", Path: f, To: dest, Note: "folder " + from + " → " + to})
		if _, ok := moves[f]; !ok {
			others++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Moved folder %s/ → %s/ (%d file%s, %d note%s).", from, to, len(files), plural(len(files)), len(moves), plural(len(moves)))
	s.rewriteLinks(&b, c, snap, plan, moves, to+"/")
	if others > 0 {
		b.WriteString("\nLinks to files other than notes are not rewritten: search for the old paths and edit them.")
	}
	return b.String(), nil
}

func (s *Server) delete(c caller, a DeleteArgs) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	snap, err := s.fresh()
	if err != nil {
		return "", err
	}
	p, err := vault.StrictPath(a.Path)
	if err != nil {
		return "", err
	}
	if err := s.writable(c, p); err != nil {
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
	s.log.change(logEntry{Client: c.name, Tool: "delete", Path: p, To: dest, Before: intp(len(cur))})
	out := fmt.Sprintf("Moved %s to the trash (%s).", p, dest)
	if len(linked) > 0 {
		out += fmt.Sprintf("\n%d note%s linked to it, those links are now broken: %s", len(linked), plural(len(linked)), strings.Join(linked, ", "))
	}
	return out, nil
}
