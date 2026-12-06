package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Entry is one direct child of a folder, as the read tool lists it.
type Entry struct {
	Path   string   // NFC vault path, without a trailing slash
	Dir    bool     // a folder
	Notes  int      // folders: indexed notes inside, subfolders included
	Tags   []string // notes: the note's tags
	IsNote bool     // an indexed note
	Role   string   // "templates" or "trash" for those folders, else ""
}

// FolderPath turns a folder reference given to read into an NFC vault path:
// "" or "/" is the vault root (returned as ""), a trailing slash is dropped.
// ok is false when p is not a plain folder path (it may still be a note).
func FolderPath(p string) (string, bool) {
	p = norm.NFC.String(strings.TrimSpace(p))
	if p == "" || p == "/" {
		return "", true
	}
	p = strings.TrimSuffix(p, "/")
	if p == "" || strings.ContainsAny(p, "\\\x00") || strings.HasPrefix(p, "/") {
		return "", false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return p, true
}

// IsFolder reports whether the NFC vault path p is a folder that the server
// serves. "" is the vault root.
func (s *Snapshot) IsFolder(p string) bool {
	if p == "" {
		return true
	}
	if s.Opts.Hidden(p) {
		return false
	}
	real, err := s.realPath(p)
	if err != nil {
		return false
	}
	st, err := fs.Stat(s.Root.FS(), real)
	return err == nil && st.IsDir()
}

// ListFolder returns the direct children of the folder p ("" for the vault
// root): folders first, then files, each group sorted by name. Hidden and
// excluded entries are left out.
func (s *Snapshot) ListFolder(p string) ([]Entry, error) {
	if p != "" && s.Opts.Hidden(p) {
		return nil, fmt.Errorf("%s: not accessible (hidden or excluded folder)", p)
	}
	real := "."
	if p != "" {
		var err error
		if real, err = s.realPath(p); err != nil {
			return nil, err
		}
	}
	des, err := fs.ReadDir(s.Root.FS(), real)
	if err != nil {
		return nil, fmt.Errorf("%s: not a folder", p)
	}
	var dirs, files []Entry
	for _, d := range des {
		child := norm.NFC.String(d.Name())
		if p != "" {
			child = p + "/" + child
		}
		if s.Opts.Hidden(child) {
			continue
		}
		isDir := d.IsDir()
		if d.Type()&fs.ModeSymlink != 0 {
			st, err := fs.Stat(s.Root.FS(), path.Join(real, d.Name()))
			if err != nil {
				continue // a link that leaves the vault or points nowhere
			}
			isDir = st.IsDir()
		}
		if isDir {
			e := Entry{Path: child, Dir: true, Notes: s.notesUnder(child)}
			switch child {
			case s.Opts.TemplatesFolder:
				e.Role = "templates"
			case s.Opts.Trash:
				e.Role = "trash"
			}
			dirs = append(dirs, e)
			continue
		}
		e := Entry{Path: child}
		if n := s.byPath[child]; n != nil {
			e.IsNote, e.Tags = true, n.Tags
		}
		files = append(files, e)
	}
	byPath := func(es []Entry) {
		sort.Slice(es, func(i, j int) bool { return es[i].Path < es[j].Path })
	}
	byPath(dirs)
	byPath(files)
	return append(dirs, files...), nil
}

// notesUnder counts the indexed notes inside folder p, subfolders included.
func (s *Snapshot) notesUnder(p string) int {
	prefix := p + "/"
	i := sort.Search(len(s.Notes), func(i int) bool { return s.Notes[i].Path >= prefix })
	n := 0
	for ; i < len(s.Notes) && strings.HasPrefix(s.Notes[i].Path, prefix); i++ {
		n++
	}
	return n
}

// NotesUnder returns the indexed notes inside folder p, subfolders included.
func (s *Snapshot) NotesUnder(p string) []*Note {
	prefix := p + "/"
	i := sort.Search(len(s.Notes), func(i int) bool { return s.Notes[i].Path >= prefix })
	j := i
	for j < len(s.Notes) && strings.HasPrefix(s.Notes[j].Path, prefix) {
		j++
	}
	return s.Notes[i:j]
}

// StrictFolderPath validates a folder path for move: like StrictPath, but
// without an extension.
func StrictFolderPath(p string) (string, error) {
	p = norm.NFC.String(p)
	const form = "give the full folder path from the vault root, like Projects/Old"
	switch {
	case p == "":
		return "", errors.New("empty path: " + form)
	case strings.ContainsAny(p, "\\\x00"):
		return "", fmt.Errorf("%q: use / between folders: %s", p, form)
	case strings.HasPrefix(p, "/") || len(p) > 1 && p[1] == ':':
		return "", fmt.Errorf("%q: absolute file system paths are not accepted: %s", p, form)
	}
	for _, part := range strings.Split(p, "/") {
		switch {
		case part == "" || part == "." || part == "..":
			return "", fmt.Errorf("%q: no empty, \".\" or \"..\" parts allowed: %s", p, form)
		case strings.TrimSpace(part) != part:
			return "", fmt.Errorf("%q: a name starts or ends with a space", p)
		}
	}
	return p, nil
}

// IsFolderOnDisk reports whether the NFC vault path p is an existing folder,
// looked up on disk rather than in the index. Hidden folders are reported as
// not existing.
func (ix *Index) IsFolderOnDisk(p string) bool {
	if p == "" || ix.opts.Load().Hidden(p) {
		return false
	}
	real, exists, err := ix.locate(p)
	if err != nil || !exists {
		return false
	}
	st, err := ix.root.Lstat(real)
	return err == nil && st.IsDir()
}

// within reports whether p is dir or lies inside it, ignoring letter case,
// which may not tell paths apart on the file system.
func within(p, dir string) bool {
	p, dir = strings.ToLower(p), strings.ToLower(dir)
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// RenameFolder moves the folder at from, with everything in it, to the NFC
// vault path to, in one rename. It returns the vault paths of the files it
// moved, as they were before the move (hidden files left out). It refuses
// when to exists or lies inside from, and when from is or holds the trash,
// the templates folder or an excluded folder.
func (ix *Index) RenameFolder(from, to string) ([]string, error) {
	for _, p := range []string{from, to} {
		if c, err := StrictFolderPath(p); err != nil {
			return nil, err
		} else if c != p {
			return nil, fmt.Errorf("%s: path is not in NFC", p)
		}
		if ix.opts.Load().Hidden(p) {
			return nil, fmt.Errorf("%s: not accessible (hidden or excluded folder)", p)
		}
	}
	if within(to, from) && !strings.EqualFold(to, from) {
		return nil, fmt.Errorf("%s lies inside %s: a folder cannot move into itself", to, from)
	}
	special := []struct{ dir, what string }{{ix.opts.Load().Trash, "the trash folder"}, {ix.opts.Load().TemplatesFolder, "the templates folder"}}
	for _, e := range ix.opts.Load().Exclude {
		special = append(special, struct{ dir, what string }{e, "the excluded folder " + e})
	}
	for _, sp := range special {
		if sp.dir != "" && within(sp.dir, from) {
			return nil, fmt.Errorf("%s is or holds %s: move what is inside it instead", from, sp.what)
		}
	}
	realFrom, ok, err := ix.locate(from)
	if err != nil {
		return nil, err
	}
	if st, err := ix.root.Lstat(realFrom); !ok || err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%s: folder not found", from)
	}
	realTo, exists, err := ix.locate(to)
	var cc *CaseConflictError
	if errors.As(err, &cc) && cc.Existing == from {
		realTo, exists, err = path.Join(path.Dir(realFrom), path.Base(to)), false, nil
	}
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, fmt.Errorf("%s already exists", to)
	}

	var files []string
	_ = fs.WalkDir(ix.root.FS(), realFrom, func(real string, d fs.DirEntry, err error) error {
		if err != nil || real == realFrom {
			return nil
		}
		p := path.Join(from, norm.NFC.String(strings.TrimPrefix(real, realFrom+"/")))
		if ix.opts.Load().Hidden(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)

	if err := ix.root.MkdirAll(path.Dir(realTo), 0o755); err != nil {
		return nil, fmt.Errorf("%s: create folder: %w", to, errors.Unwrap(err))
	}
	if err := ix.root.Rename(realFrom, realTo); err != nil {
		return nil, fmt.Errorf("move %s to %s: %w", from, to, errors.Unwrap(err))
	}
	ix.dirty.Store(true)
	return files, nil
}
