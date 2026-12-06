package vault

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// MaxWriteSize is the largest file the server writes.
const MaxWriteSize = 4 << 20

// CaseConflictError reports a path that differs from an existing one only in
// letter case. On case-insensitive file systems (macOS, Windows) both name the
// same file, so writing it would silently change the other one.
type CaseConflictError struct {
	Path     string // the requested path
	Existing string // the NFC vault path that exists
}

func (e *CaseConflictError) Error() string {
	return fmt.Sprintf("%s differs only in letter case from the existing %s: use that path", e.Path, e.Existing)
}

// locate maps an NFC vault path to its on-disk form. Existing components keep
// their on-disk spelling (which may be NFD); the missing rest is taken as
// given. exists reports whether the whole path exists.
func (ix *Index) locate(p string) (real string, exists bool, err error) {
	fsys := ix.root.FS()
	real = "."
	parts := strings.Split(p, "/")
	for i, part := range parts {
		entries, err := fs.ReadDir(fsys, real)
		if errors.Is(err, fs.ErrNotExist) {
			return path.Join(append([]string{real}, parts[i:]...)...), false, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("%s: %s is not a folder", p, strings.Join(parts[:i], "/"))
		}
		found, fold := "", ""
		for _, e := range entries {
			name := norm.NFC.String(e.Name())
			if name == part {
				found = e.Name()
				break
			}
			if fold == "" && strings.EqualFold(name, part) {
				fold = name
			}
		}
		if found == "" {
			if fold != "" {
				existing := strings.Join(append(append([]string{}, parts[:i]...), fold), "/")
				return "", false, &CaseConflictError{Path: p, Existing: existing}
			}
			return path.Join(append([]string{real}, parts[i:]...)...), false, nil
		}
		real = path.Join(real, found)
	}
	return real, true, nil
}

// StrictPath validates a path for the write tools. Unlike CleanPath it fixes
// nothing up: the path must be the full path from the vault root to the
// file, extension included, with "/" between folders and no ".", ".." or
// empty parts. It returns the path in NFC.
func StrictPath(p string) (string, error) {
	p = norm.NFC.String(p)
	const form = "give the full path from the vault root, like Projects/Alpha.md"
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
	if path.Ext(p) == "" {
		return "", fmt.Errorf("%q has no extension: %s", p, form)
	}
	return p, nil
}

// checkWritable rejects paths that are not strict or that the server never
// serves (dot folders, excluded folders).
func (ix *Index) checkWritable(p string) error {
	if c, err := StrictPath(p); err != nil {
		return err
	} else if c != p {
		return fmt.Errorf("%s: path is not in NFC", p)
	}
	if ix.opts.Load().Hidden(p) {
		return fmt.Errorf("%s: not accessible (hidden or excluded folder)", p)
	}
	return nil
}

// changed makes the next Snapshot re-scan and re-read the file at real.
func (ix *Index) changed(real ...string) {
	ix.mu.Lock()
	for _, r := range real {
		ix.stale[r] = true
	}
	ix.mu.Unlock()
	ix.dirty.Store(true)
}

// ReadCurrent reads a file from disk, bypassing the index, so that checks
// before a write see the latest content. exists is false for a missing file.
func (ix *Index) ReadCurrent(p string) (data []byte, exists bool, err error) {
	if err := ix.checkWritable(p); err != nil {
		return nil, false, err
	}
	real, exists, err := ix.locate(p)
	if err != nil || !exists {
		return nil, false, err
	}
	data, err = ix.root.ReadFile(real)
	if err != nil {
		return nil, true, fmt.Errorf("%s: %w", p, errors.Unwrap(err))
	}
	return data, true, nil
}

// WriteFile writes data to the file at the NFC vault path p atomically:
// a temporary file in the same folder is renamed over the target, so a
// reader never sees half a file. Missing folders are created.
func (ix *Index) WriteFile(p string, data []byte) error {
	if err := ix.checkWritable(p); err != nil {
		return err
	}
	if len(data) > MaxWriteSize {
		return fmt.Errorf("%s: content is %d bytes, the limit is %d", p, len(data), MaxWriteSize)
	}
	real, exists, err := ix.locate(p)
	if err != nil {
		return err
	}
	perm := os.FileMode(0o644)
	if exists {
		st, err := ix.root.Stat(real)
		if err != nil {
			return fmt.Errorf("%s: %w", p, errors.Unwrap(err))
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		perm = st.Mode().Perm()
	}
	dir := path.Dir(real)
	if err := ix.root.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("%s: create folder: %w", p, errors.Unwrap(err))
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmp := path.Join(dir, ".vaultmcp-"+hex.EncodeToString(rnd[:])+".tmp")
	f, err := ix.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("%s: %w", p, errors.Unwrap(err))
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = ix.root.Rename(tmp, real)
	}
	if err != nil {
		_ = ix.root.Remove(tmp)
		return fmt.Errorf("%s: write: %w", p, err)
	}
	ix.changed(real)
	return nil
}

// Rename moves the file at from to the NFC vault path to, creating folders
// as needed. It never replaces an existing file. A rename that only changes
// the letter case of the name is allowed.
func (ix *Index) Rename(from, to string) error {
	for _, p := range []string{from, to} {
		if err := ix.checkWritable(p); err != nil {
			return err
		}
	}
	return ix.rename(from, to)
}

func (ix *Index) rename(from, to string) error {
	realFrom, ok, err := ix.locate(from)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s: not found", from)
	}
	if st, err := ix.root.Lstat(realFrom); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", from)
	}
	realTo, exists, err := ix.locate(to)
	var cc *CaseConflictError
	if errors.As(err, &cc) && cc.Existing == from {
		realTo, exists, err = path.Join(path.Dir(realFrom), path.Base(to)), false, nil
	}
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%s already exists", to)
	}
	if err := ix.root.MkdirAll(path.Dir(realTo), 0o755); err != nil {
		return fmt.Errorf("%s: create folder: %w", to, errors.Unwrap(err))
	}
	if err := ix.root.Rename(realFrom, realTo); err != nil {
		return fmt.Errorf("move %s to %s: %w", from, to, errors.Unwrap(err))
	}
	ix.changed(realFrom, realTo)
	return nil
}

// MoveToTrash moves the file at p into the trash folder, keeping its folder
// structure there, and returns its new path. A name already taken in the
// trash gets a number: "Note 2.md".
func (ix *Index) MoveToTrash(p string) (string, error) {
	if err := ix.checkWritable(p); err != nil {
		return "", err
	}
	trash := ix.opts.Load().Trash
	if p == trash || strings.HasPrefix(p, trash+"/") {
		return "", fmt.Errorf("%s is already in the trash", p)
	}
	ext := path.Ext(p)
	stem := strings.TrimSuffix(path.Join(trash, p), ext)
	for i := 1; i < 1000; i++ {
		dest := stem + ext
		if i > 1 {
			dest = stem + " " + strconv.Itoa(i) + ext
		}
		_, exists, err := ix.locate(dest)
		if err != nil && !errors.As(err, new(*CaseConflictError)) {
			return "", err
		}
		if exists || err != nil {
			continue
		}
		return dest, ix.rename(p, dest)
	}
	return "", fmt.Errorf("%s: too many files with this name in the trash", p)
}

var yamlLineRe = regexp.MustCompile(`^yaml: line (\d+): `)

// CheckFrontmatter returns an error, with the file line number, when content
// starts with a frontmatter block that is not a valid YAML mapping.
func CheckFrontmatter(content string) error {
	fm, ok := Frontmatter(content)
	if !ok {
		return nil
	}
	var props map[string]any
	err := yaml.Unmarshal([]byte(fm), &props)
	if err == nil {
		return nil
	}
	msg := err.Error()
	if m := yamlLineRe.FindStringSubmatch(msg); m != nil {
		n, _ := strconv.Atoi(m[1])
		return fmt.Errorf("frontmatter is not valid YAML: line %d: %s", n+1, msg[len(m[0]):])
	}
	return fmt.Errorf("frontmatter is not valid YAML: %s", strings.TrimPrefix(msg, "yaml: "))
}

// Frontmatter returns the YAML between the opening and closing "---" lines,
// the way the index reads it. ok is false when there is no closed block.
func Frontmatter(content string) (string, bool) {
	lines := strings.Split(content, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	if len(lines) == 0 || lines[0] != "---" {
		return "", false
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			return strings.Join(lines[1:i], "\n"), true
		}
	}
	return "", false
}
