// Package testvault builds a small vault on disk for tests.
package testvault

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/text/unicode/norm"
)

// Files is the fixture vault. Paths use NFC unless noted.
var Files = map[string]string{
	".obsidian/templates.json": `{"folder": "Templates"}`,
	".obsidian/types.json":     `{"types": {"rating": "number", "due": "date"}}`,
	".obsidian/app.json":       `{}`,
	"AGENTS.md":                "# Agents\n\nKeep notes short.\n",
	"Home.md":                  "---\naliases: [home]\n---\n# Home\n\nSee [[Alpha]] and [[Projects/Beta|beta]].\n",
	"Projects/Alpha.md": "---\ntags:\n  - project\nstatus: active\nup: \"[[Home]]\"\nstart: 2026-11-01\nrating: \"4\"\n---\n" +
		"# Alpha\n\n## Log\n- 2026-12-01 — shipped v1\n- 2026-11-20 — started\n\n## Notes\nВстреча с командой прошла хорошо. #work/meeting\n",
	"Projects/Beta.md":                     "---\ntags: [project]\nstatus: waiting\nup: '[[Home]]'\ndue: 2026-12-24\n---\n# Beta\n\n## Log\n- 2026-11-02 — blocked on review\n\n```\n#not-a-tag [[NotALink]]\n```\nЁлка на складе.\n",
	"Projects/Gamma.md":                    "---\ntags: project\nstatus: done\n---\nLinks to [[Alpha#Log]] and [md](../Home.md).\n",
	"Daily/2026-12-05.md":                  "---\ntags: [daily]\ndate: 2026-12-05\n---\nWorked on [[Alpha]].\n",
	"Daily/2026-11-01.md":                  "---\ntags: [daily]\ndate: 2026-11-01\n---\nWorked on [[Alpha]] and [[Beta]].\n",
	"Templates/Project.md":                 "---\ntags: [project]\nstatus: active\n---\n# Template\n",
	"Bad.md":                               "---\nup: \"[[Cell \"Biology\"]]\"\n---\nbroken yaml\n",
	".agents/skills/note-taking/SKILL.md":  "---\nname: note-taking\ndescription: How to write notes.\n---\n# Note taking\n\nWrite short notes.\n",
	".agents/skills/note-taking/helper.py": "print('hi')\n",
	"Agent/memory/MEMORY.md":               "- [Short notes](short-notes.md) — user prefers short notes\n",
	"Agent/memory/short-notes.md":          "---\nname: short-notes\n---\nThe user prefers short notes.\n",
	".trash/Old.md":                        "old\n",
	"Secret/hidden.md":                     "secret\n",
	"Files/image.png":                      "\x89PNG\x00\x01",
}

// NFDName is stored decomposed on disk, as macOS sometimes does.
const NFDName = "Ёжик.md"

// Make writes the fixture into a temp dir and returns its path.
func Make(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	for p, content := range Files {
		write(t, filepath.Join(dir, p), content)
	}
	write(t, filepath.Join(dir, "Projects", norm.NFD.String(NFDName)), "---\nup: \"[[Alpha]]\"\n---\nДекомпозированное имя.\n")
	return dir
}

func write(t testing.TB, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
