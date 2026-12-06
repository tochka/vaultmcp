package vault_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tochka/vaultmcp/internal/testvault"
	"github.com/tochka/vaultmcp/internal/vault"
)

func open(t *testing.T, dir string, exclude ...string) (*vault.Index, *vault.Snapshot) {
	t.Helper()
	ix, err := vault.Open(vault.Options{Root: dir, Exclude: exclude, MaxAge: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	s, err := ix.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return ix, s
}

func TestIndex(t *testing.T) {
	dir := testvault.Make(t)
	_, s := open(t, dir, "Secret")

	for _, p := range []string{".trash/Old.md", "Secret/hidden.md", ".agents/skills/note-taking/SKILL.md"} {
		if s.Note(p) != nil {
			t.Errorf("%s indexed, should be hidden", p)
		}
	}
	if s.Opts.TemplatesFolder != "Templates" {
		t.Errorf("templates folder = %q", s.Opts.TemplatesFolder)
	}
	if s.Opts.Types["rating"] != "number" {
		t.Errorf("types.json not read: %v", s.Opts.Types)
	}

	nfd := s.Note("Projects/" + testvault.NFDName)
	if nfd == nil {
		t.Fatal("NFD file not indexed under its NFC path")
	}
	if nfd.Real == nfd.Path {
		t.Error("expected the on-disk name to differ from the NFC path")
	}

	bad := s.Note("Bad.md")
	if bad.PropsErr == "" || bad.Props != nil {
		t.Error("invalid YAML should be reported, not parsed")
	}

	beta := s.Note("Projects/Beta.md")
	if beta.HasTag("not-a-tag") {
		t.Error("tag inside a code block was indexed")
	}
	if text, ok := beta.Section("Log"); !ok || !strings.Contains(text, "blocked on review") {
		t.Errorf("section = %q", text)
	}
}

func TestLookupAndResolve(t *testing.T) {
	_, s := open(t, testvault.Make(t))
	cases := map[string]string{
		"Alpha":             "Projects/Alpha.md",
		"[[Alpha|x]]":       "Projects/Alpha.md",
		"Projects/Alpha":    "Projects/Alpha.md",
		"Projects/Alpha.md": "Projects/Alpha.md",
		"alpha":             "Projects/Alpha.md",
		"Ежик":              "", // ё and е are different in names
		"Ёжик":              "Projects/Ёжик.md",
		"Alpha#Log":         "Projects/Alpha.md",
		"2026-12-05":        "Daily/2026-12-05.md",
	}
	for ref, want := range cases {
		got := s.Lookup(ref)
		switch {
		case want == "" && len(got) != 0:
			t.Errorf("Lookup(%q) = %s, want nothing", ref, got[0].Path)
		case want != "" && (len(got) != 1 || got[0].Path != want):
			t.Errorf("Lookup(%q) = %v, want %s", ref, got, want)
		}
	}
	if p := s.Resolve("Home", "Projects"); p != "Home.md" {
		t.Errorf("Resolve(Home) = %q", p)
	}
	if bl := s.Backlinks("Projects/Beta.md"); len(bl) != 2 {
		t.Errorf("backlinks of Beta = %d, want 2 (Home, daily)", len(bl))
	}
}

func TestReadFileSafety(t *testing.T) {
	dir := testvault.Make(t)
	outside := filepath.Join(filepath.Dir(dir), "outside-secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(outside) })
	if err := os.Symlink(outside, filepath.Join(dir, "escape.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(dir, "up")); err != nil {
		t.Fatal(err)
	}
	_, s := open(t, dir)

	for _, p := range []string{"../outside-secret.txt", "/etc/passwd", "escape.md", "up/outside-secret.txt", ".obsidian/app.json", "Projects/../../x", "C:/x"} {
		if data, _, err := s.ReadFile(p); err == nil {
			t.Errorf("ReadFile(%q) succeeded: %q", p, data)
		}
	}
	if s.Note("escape.md") != nil {
		t.Error("symlink pointing outside the vault was indexed")
	}
	if _, _, err := s.ReadFile(".agents/skills/note-taking/helper.py"); err == nil {
		t.Error("dot folders must not be readable through ReadFile")
	}
	data, p, err := s.ReadFile("Projects/" + testvault.NFDName)
	if err != nil || !strings.Contains(string(data), "Декомпозированное") {
		t.Errorf("NFC path to NFD file: %v %q", err, p)
	}
}

func TestRefreshPicksUpChanges(t *testing.T) {
	dir := testvault.Make(t)
	ix, s1 := open(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "New.md"), []byte("#fresh"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "Projects", "Gamma.md")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	s2, err := ix.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if s2.Note("New.md") == nil || !s2.Note("New.md").HasTag("fresh") {
		t.Error("new note not indexed")
	}
	if s2.Note("Projects/Gamma.md") != nil {
		t.Error("deleted note still indexed")
	}
	if s1.Note("Projects/Gamma.md") == nil {
		t.Error("old snapshot must stay unchanged")
	}
	if s1.Note("Home.md") != s2.Note("Home.md") {
		t.Error("unchanged note was re-parsed")
	}
}

func TestRefreshSteps(t *testing.T) {
	dir := testvault.Make(t)
	ix, _ := open(t, dir)
	put := func(p, content string) func(*testing.T) {
		return func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	steps := []struct {
		name    string
		change  func(t *testing.T)
		wantNew bool // a new snapshot rather than the previous one
		check   func(t *testing.T, s *vault.Snapshot)
	}{
		{"a re-scan that finds nothing changed keeps the snapshot and its caches",
			func(*testing.T) {}, false, nil},
		{"an edited note gives a new snapshot with the new text",
			put("Home.md", "# Home\n\nNow links to [[Beta]].\n"), true,
			func(t *testing.T, s *vault.Snapshot) {
				for _, n := range s.Backlinks("Projects/Alpha.md") {
					if n.Path == "Home.md" {
						t.Error("Home dropped its link to Alpha but is still a backlink")
					}
				}
				if s.Note("Home.md").Links[0].Target != "Beta" {
					t.Errorf("Home links = %v, want Beta", s.Note("Home.md").Links)
				}
			}},
		{"a deleted note gives a new snapshot without it",
			func(t *testing.T) {
				if err := os.Remove(filepath.Join(dir, "Projects", "Gamma.md")); err != nil {
					t.Fatal(err)
				}
			}, true,
			func(t *testing.T, s *vault.Snapshot) {
				if s.Note("Projects/Gamma.md") != nil {
					t.Error("deleted note still indexed")
				}
			}},
		{"an edited .obsidian/types.json is applied without a restart",
			put(".obsidian/types.json", `{"types": {"rating": "text"}}`), true,
			func(t *testing.T, s *vault.Snapshot) {
				if s.Opts.Types["rating"] != "text" {
					t.Errorf("types = %v, want rating: text", s.Opts.Types)
				}
			}},
		{"a templates folder changed in Obsidian is hidden from search instead of the old one",
			put(".obsidian/templates.json", `{"folder": "Daily"}`), true,
			func(t *testing.T, s *vault.Snapshot) {
				if s.Opts.TemplatesFolder != "Daily" || !slices.Contains(s.Opts.SearchHidden, "Daily") || slices.Contains(s.Opts.SearchHidden, "Templates") {
					t.Errorf("templates folder %q, search hides %v; want Daily", s.Opts.TemplatesFolder, s.Opts.SearchHidden)
				}
			}},
		{"options set at run time hide a newly excluded folder",
			func(*testing.T) {
				ix.SetOptions(vault.Options{Root: dir, Exclude: []string{"Projects/"}, MaxAge: time.Nanosecond})
			}, true,
			func(t *testing.T, s *vault.Snapshot) {
				if s.Note("Projects/Alpha.md") != nil || s.Note("Home.md") == nil {
					t.Error("Projects should be excluded and the rest still indexed")
				}
				if got := ix.Options().Exclude; !slices.Equal(got, []string{"Projects"}) {
					t.Errorf("exclude = %v, want [Projects]", got)
				}
			}},
		{"options set at run time cannot move the vault root",
			func(*testing.T) {
				ix.SetOptions(vault.Options{Root: t.TempDir(), MaxAge: time.Nanosecond})
			}, true,
			func(t *testing.T, s *vault.Snapshot) {
				if s.Note("Projects/Alpha.md") == nil {
					t.Error("the vault opened at start should still be indexed")
				}
			}},
	}
	prev, err := ix.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			st.change(t)
			s, err := ix.Fresh()
			if err != nil {
				t.Fatal(err)
			}
			if got := s != prev; got != st.wantNew {
				t.Errorf("new snapshot = %v, want %v", got, st.wantNew)
			}
			if st.check != nil {
				st.check(t, s)
			}
			prev = s
		})
	}
}

func FuzzCleanPath(f *testing.F) {
	for _, seed := range []string{"a/b.md", "../x", "/abs", "a/../../b", `a\..\..\b`, "./a", "C:/x", ".."} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		c, err := vault.CleanPath(p)
		if err != nil {
			return
		}
		if c == ".." || strings.HasPrefix(c, "../") || strings.HasPrefix(c, "/") || strings.Contains(c, "/../") {
			t.Fatalf("CleanPath(%q) = %q escapes the vault", p, c)
		}
	})
}
