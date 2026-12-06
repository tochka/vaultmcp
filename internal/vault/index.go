package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/text/unicode/norm"
)

// Options describe a vault. Zero values are filled in by Open, partly from the
// vault's own .obsidian/ settings.
type Options struct {
	Root            string   // absolute path of the vault folder
	Exclude         []string // folders that are neither indexed nor readable
	Trash           string   // folder for deleted notes (default ".trash")
	TemplatesFolder string   // autodetected from .obsidian/ (core Templates or Templater)
	// SearchHidden lists folders that search skips unless asked to include
	// them. nil means the default: the templates folder (templates carry the
	// tags and properties of real notes) and the trash folder.
	SearchHidden []string
	Location     *time.Location // for today(), now() and dates without zone
	Types        map[string]string
	// MaxAge is how old the index may get before a request triggers a re-scan.
	MaxAge time.Duration
	// LinkFormat is how move writes a link it has to rewrite, from
	// .obsidian/app.json newLinkFormat: "shortest" (default), "relative" or
	// "absolute". Agents always see full paths; this is only what goes into
	// the notes, so they look as if Obsidian had written them.
	LinkFormat string
}

// Index keeps an up-to-date Snapshot of the vault. Re-scanning only stats
// files and re-reads those whose size or mtime changed, so it is cheap enough
// to run lazily on requests instead of relying on file-system notifications,
// which do not cross network file systems and some Docker setups. A re-scan
// that finds nothing changed keeps the snapshot, and with it the caches that
// hang off it.
type Index struct {
	root    *os.Root
	opts    atomic.Pointer[Options] // effective options: base plus .obsidian/ settings
	mu      sync.Mutex              // serialises refreshes
	current atomic.Pointer[Snapshot]
	scanned atomic.Int64    // when the vault was last scanned, Unix nanoseconds
	dirty   atomic.Bool     // the server changed files: re-scan on the next request
	base    Options         // options as given, before autodetection; guarded by mu
	sig     string          // size and mtime of the .obsidian/ settings files; guarded by mu
	stale   map[string]bool // on-disk paths to re-read even if size and mtime match; guarded by mu
}

// Open opens the vault and builds the first snapshot.
func Open(opts Options) (*Index, error) {
	if opts.Root == "" {
		return nil, errors.New("vault root is not set")
	}
	root, err := os.OpenRoot(opts.Root)
	if err != nil {
		return nil, fmt.Errorf("open vault: %w", err)
	}
	ix := &Index{root: root, base: opts, stale: map[string]bool{}}
	if _, err := ix.Refresh(); err != nil {
		return nil, err
	}
	return ix, nil
}

// SetOptions replaces the options the vault was opened with (a reloaded
// config). The next snapshot applies them; Root cannot change.
func (ix *Index) SetOptions(opts Options) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	opts.Root = ix.base.Root
	ix.base = opts
	ix.sig = "" // recompute the effective options
	ix.dirty.Store(true)
}

// effective fills in the zero values of base, partly from the vault's own
// .obsidian/ settings.
func effective(root *os.Root, base Options) *Options {
	opts := base
	opts.Exclude = append([]string(nil), base.Exclude...)
	if base.SearchHidden != nil { // empty but set means "none", not the default
		opts.SearchHidden = append(make([]string, 0, len(base.SearchHidden)), base.SearchHidden...)
	}
	if opts.Trash == "" {
		opts.Trash = ".trash"
	}
	if opts.Location == nil {
		opts.Location = time.Local
	}
	if opts.MaxAge == 0 {
		opts.MaxAge = 2 * time.Second
	}
	detectSettings(root, &opts)
	for i, e := range opts.Exclude {
		opts.Exclude[i] = strings.Trim(norm.NFC.String(e), "/")
	}
	if opts.SearchHidden == nil {
		for _, f := range []string{opts.TemplatesFolder, opts.Trash} {
			if f != "" && !strings.HasPrefix(f, ".") {
				opts.SearchHidden = append(opts.SearchHidden, f)
			}
		}
	}
	for i, f := range opts.SearchHidden {
		opts.SearchHidden[i] = strings.Trim(norm.NFC.String(f), "/")
	}
	return &opts
}

// settingsFiles are the .obsidian/ files detectSettings reads.
var settingsFiles = []string{
	".obsidian/templates.json",
	".obsidian/plugins/templater-obsidian/data.json",
	".obsidian/types.json",
	".obsidian/app.json",
}

// settingsSig identifies the current state of the settings files, so that a
// re-scan re-reads them only when one changed.
func settingsSig(root *os.Root) string {
	var b strings.Builder
	for _, f := range settingsFiles {
		if st, err := root.Stat(f); err == nil {
			fmt.Fprintf(&b, "%d:%d;", st.Size(), st.ModTime().UnixNano())
		} else {
			b.WriteString("-;")
		}
	}
	return b.String()
}

// Options returns the effective options.
func (ix *Index) Options() Options { return *ix.opts.Load() }

// Root returns the vault root handle; all file access goes through it, so no
// path can escape the vault, symlinks included.
func (ix *Index) Root() *os.Root { return ix.root }

// Snapshot returns the current snapshot, re-scanning first if it is older
// than MaxAge.
func (ix *Index) Snapshot() (*Snapshot, error) {
	s := ix.current.Load()
	if s != nil && !ix.dirty.Load() && ix.sinceScan() < ix.opts.Load().MaxAge {
		return s, nil
	}
	return ix.Refresh()
}

func (ix *Index) sinceScan() time.Duration {
	return time.Duration(time.Now().UnixNano() - ix.scanned.Load())
}

func detectSettings(root *os.Root, o *Options) {
	readJSON := func(p string, v any) {
		data, err := fs.ReadFile(root.FS(), p)
		if err == nil {
			_ = json.Unmarshal(data, v)
		}
	}
	if o.TemplatesFolder == "" {
		var core struct {
			Folder string `json:"folder"`
		}
		readJSON(".obsidian/templates.json", &core)
		var templater struct {
			Folder string `json:"templates_folder"`
		}
		readJSON(".obsidian/plugins/templater-obsidian/data.json", &templater)
		o.TemplatesFolder = core.Folder
		if o.TemplatesFolder == "" {
			o.TemplatesFolder = templater.Folder
		}
		o.TemplatesFolder = strings.Trim(norm.NFC.String(o.TemplatesFolder), "/")
	}
	if o.Types == nil {
		var types struct {
			Types map[string]string `json:"types"`
		}
		readJSON(".obsidian/types.json", &types)
		o.Types = types.Types
	}
	if o.LinkFormat == "" {
		var app struct {
			NewLinkFormat string `json:"newLinkFormat"`
		}
		readJSON(".obsidian/app.json", &app)
		o.LinkFormat = app.NewLinkFormat
	}
}

// Hidden reports whether a vault-relative NFC path is never served: dot
// files and folders (.obsidian, .trash, .git, …) and excluded folders.
func (o *Options) Hidden(p string) bool {
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	for _, e := range o.Exclude {
		if e != "" && (p == e || strings.HasPrefix(p, e+"/")) {
			return true
		}
	}
	return false
}

// Refresh re-scans the vault and publishes a new snapshot if anything
// changed: a note, or the settings in .obsidian/.
func (ix *Index) Refresh() (*Snapshot, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if s := ix.current.Load(); s != nil && !ix.dirty.Load() && ix.sinceScan() < 200*time.Millisecond {
		return s, nil
	}
	ix.dirty.Store(false)
	stale := ix.stale
	ix.stale = map[string]bool{}
	start := time.Now()

	changed := false
	if sig := settingsSig(ix.root); sig != ix.sig || ix.opts.Load() == nil {
		ix.sig = sig
		ix.opts.Store(effective(ix.root, ix.base))
		changed = true
	}
	opts := ix.opts.Load()

	prev := map[string]*Note{}
	if s := ix.current.Load(); s != nil {
		for _, n := range s.Notes {
			prev[n.Real] = n
		}
	} else {
		changed = true
	}

	var notes []*Note
	fsys := ix.root.FS()
	err := fs.WalkDir(fsys, ".", func(real string, d fs.DirEntry, err error) error {
		if err != nil {
			if real == "." {
				return err
			}
			return nil // unreadable entry: skip it, keep the rest
		}
		if real == "." {
			return nil
		}
		p := norm.NFC.String(real)
		if opts.Hidden(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.EqualFold(path.Ext(p), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if old, ok := prev[real]; ok && !stale[real] && old.Size == info.Size() && old.MTime.Equal(info.ModTime()) {
			notes = append(notes, old)
			return nil
		}
		data, err := fs.ReadFile(fsys, real)
		if err != nil {
			return nil
		}
		changed = true
		notes = append(notes, parseNote(p, real, data, info.Size(), info.ModTime(), birthTime(info)))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan vault: %w", err)
	}
	// Every note kept from the previous snapshot is a distinct one of its
	// notes, so the same count means none was added or removed.
	if !changed && len(notes) == len(prev) {
		ix.scanned.Store(start.UnixNano())
		return ix.current.Load(), nil
	}
	s := newSnapshot(notes, opts, ix.root)
	ix.current.Store(s)
	ix.scanned.Store(start.UnixNano())
	return s, nil
}

// Snapshot is an immutable view of the vault, safe for concurrent use.
type Snapshot struct {
	Built time.Time
	Notes []*Note // sorted by path
	Opts  *Options
	Root  *os.Root

	byPath     map[string]*Note
	byPathFold map[string]*Note   // folded path without ".md"
	byBase     map[string][]*Note // folded basename
	resolved   map[*Note][]string // parallel to Note.Links: target path or ""
	backlinks  map[string][]*Note
	Cache      sync.Map // per-snapshot cache for other packages
}

func newSnapshot(notes []*Note, opts *Options, root *os.Root) *Snapshot {
	sort.Slice(notes, func(i, j int) bool { return notes[i].Path < notes[j].Path })
	s := &Snapshot{
		Built:      time.Now(),
		Notes:      notes,
		Opts:       opts,
		Root:       root,
		byPath:     make(map[string]*Note, len(notes)),
		byPathFold: make(map[string]*Note, len(notes)),
		byBase:     make(map[string][]*Note, len(notes)),
		resolved:   make(map[*Note][]string, len(notes)),
		backlinks:  make(map[string][]*Note),
	}
	for _, n := range notes {
		s.byPath[n.Path] = n
		s.byPathFold[foldKey(strings.TrimSuffix(n.Path, path.Ext(n.Path)))] = n
		b := foldKey(n.Basename)
		s.byBase[b] = append(s.byBase[b], n)
	}
	for _, n := range notes {
		res := make([]string, len(n.Links))
		seen := map[string]bool{}
		for i, l := range n.Links {
			from := ""
			if l.Markdown {
				from = n.Folder
			}
			res[i] = s.resolve(l.Target, from, n.Folder)
			if t := res[i]; t != "" && t != n.Path && !seen[t] {
				seen[t] = true
				s.backlinks[t] = append(s.backlinks[t], n)
			}
		}
		s.resolved[n] = res
	}
	return s
}

// Note returns the note at an exact NFC vault path.
func (s *Snapshot) Note(p string) *Note { return s.byPath[p] }

// ResolvedLinks returns, for each of n.Links, the path it resolves to or "".
func (s *Snapshot) ResolvedLinks(n *Note) []string { return s.resolved[n] }

// Backlinks returns the notes linking to the note at path p.
func (s *Snapshot) Backlinks(p string) []*Note { return s.backlinks[p] }

// Resolve resolves a link target the way Obsidian does and returns the note
// path, or "" when the link points to no indexed note. sourceFolder breaks
// ties between notes with the same name.
func (s *Snapshot) Resolve(target, sourceFolder string) string {
	return s.resolve(StripSubpath(target), "", sourceFolder)
}

func (s *Snapshot) resolve(target, relFolder, sourceFolder string) string {
	t := strings.TrimPrefix(norm.NFC.String(strings.TrimSpace(target)), "/")
	if t == "" {
		return ""
	}
	if relFolder == "" && (strings.HasPrefix(t, "./") || strings.HasPrefix(t, "../")) {
		// A wikilink written as a relative path ("Relative path to file"
		// in Obsidian's settings) is relative to the linking note.
		relFolder = sourceFolder
		if relFolder == "" {
			relFolder = "."
		}
	}
	ft := foldKey(t)
	ft = strings.TrimSuffix(ft, ".md")
	if strings.Contains(ft, "/") {
		if relFolder != "" {
			if n := s.byPathFold[path.Join(foldKey(relFolder), ft)]; n != nil {
				return n.Path
			}
		}
		if n := s.byPathFold[path.Clean(ft)]; n != nil {
			return n.Path
		}
		best := ""
		for _, n := range s.byBase[path.Base(ft)] {
			np := foldKey(strings.TrimSuffix(n.Path, path.Ext(n.Path)))
			if strings.HasSuffix(np, "/"+ft) && (best == "" || len(n.Path) < len(best)) {
				best = n.Path
			}
		}
		return best
	}
	return pick(s.byBase[ft], sourceFolder)
}

func pick(cands []*Note, sourceFolder string) string {
	if len(cands) == 0 {
		return ""
	}
	best := cands[0]
	for _, n := range cands[1:] {
		bs, ns := best.Folder == sourceFolder, n.Folder == sourceFolder
		switch {
		case ns && !bs:
			best = n
		case ns == bs && (len(n.Path) < len(best.Path) || len(n.Path) == len(best.Path) && n.Path < best.Path):
			best = n
		}
	}
	return best.Path
}

// Lookup finds notes by vault path ("Folder/Name.md", ".md" optional) or by
// note name as written inside [[…]]. It returns every candidate when a bare
// name is ambiguous.
func (s *Snapshot) Lookup(ref string) []*Note {
	ref = strings.TrimSpace(ref)
	ref = strings.TrimSuffix(strings.TrimPrefix(ref, "[["), "]]")
	ref = StripSubpath(strings.SplitN(ref, "|", 2)[0])
	ref = strings.TrimPrefix(ref, "/")
	if n := s.byPath[ref]; n != nil {
		return []*Note{n}
	}
	if n := s.byPath[ref+".md"]; n != nil {
		return []*Note{n}
	}
	f := strings.TrimSuffix(foldKey(ref), ".md")
	if n := s.byPathFold[f]; n != nil {
		return []*Note{n}
	}
	if !strings.Contains(f, "/") {
		return s.byBase[f]
	}
	if p := s.resolve(ref, "", ""); p != "" {
		return []*Note{s.byPath[p]}
	}
	return nil
}

// ReadFile reads any non-hidden file in the vault by its NFC vault path,
// mapping it to the on-disk name even if that is stored in another Unicode
// normalisation form.
func (s *Snapshot) ReadFile(p string) ([]byte, string, error) {
	clean, err := CleanPath(p)
	if err != nil {
		return nil, "", err
	}
	if s.Opts.Hidden(clean) {
		return nil, "", fmt.Errorf("%s: not accessible", clean)
	}
	if n := s.byPath[clean]; n != nil {
		return []byte(n.Content), clean, nil
	}
	real, err := s.realPath(clean)
	if err != nil {
		return nil, "", err
	}
	data, err := fs.ReadFile(s.Root.FS(), real)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", clean, errors.Unwrap(err))
	}
	return data, clean, nil
}

// realPath maps an NFC path to the on-disk path component by component.
func (s *Snapshot) realPath(p string) (string, error) {
	fsys := s.Root.FS()
	real := "."
	for _, part := range strings.Split(p, "/") {
		entries, err := fs.ReadDir(fsys, real)
		if err != nil {
			return "", fmt.Errorf("%s: not found", p)
		}
		found := ""
		for _, e := range entries {
			if norm.NFC.String(e.Name()) == part {
				found = e.Name()
				break
			}
		}
		if found == "" {
			return "", fmt.Errorf("%s: not found", p)
		}
		real = path.Join(real, found)
	}
	return real, nil
}

// CleanPath validates a vault-relative path given by a client: no absolute
// paths, no "..", forward slashes, NFC.
func CleanPath(p string) (string, error) {
	p = norm.NFC.String(strings.TrimSpace(p))
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" {
		return "", errors.New("empty path")
	}
	if strings.HasPrefix(p, "/") || (len(p) > 1 && p[1] == ':') {
		return "", errors.New("path must be relative to the vault root")
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("%s: outside the vault", p)
	}
	return c, nil
}

// foldKey normalises names for link resolution: NFC and case-insensitive,
// like Obsidian. Unlike FoldText it keeps ё and е apart.
func foldKey(s string) string { return strings.ToLower(norm.NFC.String(s)) }

// Fresh re-scans the vault now and returns the new snapshot. Writes start
// from it so that they see changes made in the last MaxAge.
func (ix *Index) Fresh() (*Snapshot, error) {
	ix.dirty.Store(true)
	return ix.Refresh()
}
