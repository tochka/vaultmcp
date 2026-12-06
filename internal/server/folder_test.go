package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tochka/vaultmcp/internal/server"
)

func TestReadFolder(t *testing.T) {
	cs, dir := connectVault(t, func(c *server.Config) { c.Exclude = []string{"Secret"}; c.Trash = "Trash" })
	runSteps(t, cs, dir, []step{
		{name: "an empty path lists the vault root: folders with note counts first, then files",
			tool: "read", args: map[string]any{"path": ""},
			want: []string{
				"/ (vault root) · folder: 4 folders, 3 files · entries 1–7 of 7\n",
				"     1\tDaily/ · 2 notes\n     2\tFiles/ · 0 notes\n     3\tProjects/ · 4 notes\n     4\tTemplates/ · 1 note · templates folder\n",
				"     5\tAGENTS.md\n     6\tBad.md\n     7\tHome.md\n",
			}},
		{name: "a single slash lists the vault root too",
			tool: "read", args: map[string]any{"path": "/"}, want: []string{"/ (vault root) · folder: 4 folders"}},
		{name: "dot folders and excluded folders are left out of the listing",
			tool: "read", args: map[string]any{"path": ""},
			check: func(t *testing.T, _, out string) {
				for _, deny := range []string{".obsidian", ".trash", ".agents", "Secret"} {
					if strings.Contains(out, deny) {
						t.Errorf("listing shows %s:\n%s", deny, out)
					}
				}
			}},
		{name: "a folder lists its files with full paths and the notes' tags",
			tool: "read", args: map[string]any{"path": "Projects"},
			want: []string{
				"Projects/ · folder: 0 folders, 4 files · entries 1–4 of 4\n",
				"     1\tProjects/Alpha.md · #project #work/meeting\n",
				"     4\tProjects/Ёжик.md\n",
			}},
		{name: "a trailing slash names the same folder",
			tool: "read", args: map[string]any{"path": "Projects/"}, want: []string{"Projects/ · folder: 0 folders, 4 files"}},
		{name: "files other than notes are listed without tags",
			tool: "read", args: map[string]any{"path": "Files"}, want: []string{"     1\tFiles/image.png\n"}},
		{name: "offset and limit page through entries and say where to continue",
			tool: "read", args: map[string]any{"path": "", "offset": 2, "limit": 2},
			want: []string{"entries 2–3 of 7 (more entries follow: read again with offset 4)", "     2\tFiles/", "     3\tProjects/"},
			check: func(t *testing.T, _, out string) {
				if strings.Count(out, "\n") != 3 {
					t.Errorf("want a header and 2 entries:\n%s", out)
				}
			}},
		{name: "an offset past the last entry is an error",
			tool: "read", args: map[string]any{"path": "Projects", "offset": 9}, wantErr: "has 4 entries, offset 9 is past the end"},
		{name: "a subfolder counts the notes inside it recursively",
			tool: "write", args: map[string]any{"path": "Projects/Old/Deep/Delta.md", "content": "#old\n"}},
		{name: "the parent shows the subfolder first with its recursive note count",
			tool: "read", args: map[string]any{"path": "Projects"},
			want: []string{"Projects/ · folder: 1 folder, 4 files", "     1\tProjects/Old/ · 1 note\n"}},
		{name: "a note with the same name as a folder can exist",
			tool: "write", args: map[string]any{"path": "Daily.md", "content": "the daily index\n"}},
		{name: "the exact folder path wins over the same-named note",
			tool: "read", args: map[string]any{"path": "Daily"}, want: []string{"Daily/ · folder:", "Daily/2026-11-01.md · #daily"}},
		{name: "the note is read with its extension",
			tool: "read", args: map[string]any{"path": "Daily.md"}, want: []string{"Daily.md · etag", "the daily index"}},
		{name: "a visible trash folder is listed and marked",
			tool: "write", args: map[string]any{"path": "Trash/Gone.md", "content": "gone\n"}},
		{name: "the trash folder carries its mark",
			tool: "read", args: map[string]any{"path": ""}, want: []string{"Trash/ · 1 note · trash folder"}},
		{name: "a missing folder is not found",
			tool: "read", args: map[string]any{"path": "Empty"}, wantErr: "not found"},
		{name: "a dot folder cannot be listed",
			tool: "read", args: map[string]any{"path": ".obsidian"}, wantErr: "not accessible"},
		{name: "an excluded folder cannot be listed",
			tool: "read", args: map[string]any{"path": "Secret"}, wantErr: "not accessible"},
		{name: "a parent folder part never lists a folder outside the vault",
			tool: "read", args: map[string]any{"path": "../"}, wantErr: "outside the vault"},
	})
	if err := os.Mkdir(filepath.Join(dir, "Empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	runSteps(t, cs, dir, []step{
		{name: "an empty folder is listed as empty",
			tool: "read", args: map[string]any{"path": "Empty"}, want: []string{"Empty/ · folder: 0 folders, 0 files · empty"}},
	})
}

func TestMoveFolder(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "writes.jsonl")
	cs, dir := connectVault(t, func(c *server.Config) {
		c.Trash = "Trash"
		c.Exclude = []string{"Daily/Private"}
		c.WriteLog = logFile
	})
	runSteps(t, cs, dir, []step{
		{name: "a renamed folder takes all its files and links to its notes are rewritten",
			tool: "move", args: map[string]any{"from": "Projects", "to": "Work"},
			want: []string{"Moved folder Projects/ → Work/ (4 files, 4 notes).", "Updated links in 1 note: Home.md"},
			check: func(t *testing.T, dir, out string) {
				present(map[string]bool{"Projects": false, "Work/Alpha.md": true, "Work/Gamma.md": true})(t, dir, out)
				fileHas("Home.md", "See [[Alpha]] and [[Beta|beta]].")(t, dir, out)
				fileHas("Work/Gamma.md", "[md](../Home.md)")(t, dir, out)
			}},
		{name: "backlinks follow the moved notes",
			tool: "search", args: map[string]any{"where": `file.hasLink(link("Work/Alpha.md"))`}, want: []string{"5 notes match"}},
		{name: "a folder moved deeper keeps the relative links of its notes working",
			tool: "move", args: map[string]any{"from": "Work", "to": "Archive/2026/Work"},
			want:  []string{"→ Archive/2026/Work/", "Archive/2026/Work/Gamma.md"},
			check: fileHas("Archive/2026/Work/Gamma.md", "[md](../../../Home.md)")},
		{name: "a folder cannot move into itself",
			tool: "move", args: map[string]any{"from": "Archive", "to": "Archive/Inner"}, wantErr: "cannot move into itself"},
		{name: "an existing folder is never replaced",
			tool: "move", args: map[string]any{"from": "Archive", "to": "Daily"}, wantErr: "already exists"},
		{name: "a folder cannot be moved into a dot folder",
			tool: "move", args: map[string]any{"from": "Archive", "to": ".obsidian/Archive"}, wantErr: "not accessible"},
		{name: "a folder path with a parent part is refused",
			tool: "move", args: map[string]any{"from": "Archive", "to": "../Archive"}, wantErr: `".."`},
		{name: "the templates folder cannot be moved",
			tool: "move", args: map[string]any{"from": "Templates", "to": "Tpl"}, wantErr: "the templates folder"},
		{name: "a file in the trash folder is created for the next case",
			tool: "write", args: map[string]any{"path": "Trash/Gone.md", "content": "gone\n"}},
		{name: "the trash folder cannot be moved",
			tool: "move", args: map[string]any{"from": "Trash", "to": "Bin"}, wantErr: "the trash folder"},
		{name: "a folder holding an excluded folder cannot be moved, so the excluded files never change place",
			tool: "move", args: map[string]any{"from": "Daily", "to": "Journal"}, wantErr: "the excluded folder Daily/Private"},
		{name: "a rename that only changes the letter case of a folder is allowed",
			tool: "move", args: map[string]any{"from": "Files", "to": "files"},
			want: []string{"Moved folder Files/ → files/ (1 file, 0 notes).", "Links to files other than notes are not rewritten"}},
		{name: "a path that is neither a folder nor a file with extension is refused with both forms explained",
			tool: "move", args: map[string]any{"from": "Nope", "to": "Other"}, wantErr: `"Nope" is not a folder and has no extension`},
	})

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, c := range []struct{ name, want string }{
		{"each moved file has its own log entry", `"tool":"move","path":"Projects/Ёжик.md","to":"Work/Ёжик.md","note":"folder Projects → Work"}`},
		{"the link rewrite in another note is logged as a change", `"tool":"move","path":"Home.md","bytes_before":`},
		{"a refused folder move is logged as a warning", `"level":"WARN","msg":"refused","client":"test","tool":"move","error":"Archive/Inner lies inside Archive`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(log, c.want) {
				t.Errorf("write log lacks %s:\n%s", c.want, log)
			}
		})
	}
}
