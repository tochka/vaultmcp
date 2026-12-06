package server_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/text/unicode/norm"

	"github.com/tochka/vaultmcp/internal/server"
	"github.com/tochka/vaultmcp/internal/testvault"
)

// step is one tool call in a table test. Steps of one table run in order
// against the same vault, so later steps see what earlier ones changed.
type step struct {
	name    string                                     // what is tested and the behaviour we expect
	tool    string                                     // tool to call
	args    map[string]any                             // its arguments; "$etag" is replaced by the last etag seen
	want    []string                                   // substrings of the result
	wantErr string                                     // non-empty: the call must fail with this substring
	check   func(t *testing.T, dir string, out string) // extra checks on the vault folder
}

var etagRe = regexp.MustCompile(`etag ([0-9a-f]{16})`)

func runSteps(t *testing.T, cs *mcp.ClientSession, dir string, steps []step) {
	t.Helper()
	etag := ""
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			args := map[string]any{}
			for k, v := range s.args {
				if v == "$etag" {
					v = etag
				}
				args[k] = v
			}
			out, isErr := call(t, cs, s.tool, args)
			if m := etagRe.FindStringSubmatch(out); m != nil && !isErr {
				etag = m[1]
			}
			switch {
			case s.wantErr != "" && !isErr:
				t.Fatalf("%s %v should fail with %q, got:\n%s", s.tool, args, s.wantErr, out)
			case s.wantErr != "" && !strings.Contains(out, s.wantErr):
				t.Fatalf("%s %v: error %q lacks %q", s.tool, args, out, s.wantErr)
			case s.wantErr == "" && isErr:
				t.Fatalf("%s %v: unexpected error: %s", s.tool, args, out)
			}
			for _, w := range s.want {
				if !strings.Contains(out, w) {
					t.Errorf("result lacks %q:\n%s", w, out)
				}
			}
			if s.check != nil {
				s.check(t, dir, out)
			}
		})
	}
}

func readDisk(t *testing.T, dir, p string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(data)
}

// fileIs checks the content of a file on disk.
func fileIs(p, want string) func(*testing.T, string, string) {
	return func(t *testing.T, dir, _ string) {
		if got := readDisk(t, dir, p); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
}

// fileHas checks that a file on disk contains a substring.
func fileHas(p, want string) func(*testing.T, string, string) {
	return func(t *testing.T, dir, _ string) {
		if got := readDisk(t, dir, p); !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", p, want, got)
		}
	}
}

// present checks which files exist (true) or not (false).
func present(files map[string]bool) func(*testing.T, string, string) {
	return func(t *testing.T, dir, _ string) {
		for p, want := range files {
			_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
			if got := err == nil; got != want {
				t.Errorf("%s exists = %v, want %v", p, got, want)
			}
		}
	}
}

func TestReadOnlyLeavesOutWriteTools(t *testing.T) {
	cs := connect(t, func(c *server.Config) { c.ReadOnly = true })
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 2 {
		t.Errorf("read-only server has %d tools, want read and search", len(tools.Tools))
	}
	if strings.Contains(cs.InitializeResult().Instructions, "edit(") {
		t.Error("read-only instructions mention edit")
	}
}

func TestWritePathsMustBeFullAndStrict(t *testing.T) {
	cs, dir := connectVault(t, func(c *server.Config) { c.Exclude = []string{"Secret"} })
	var steps []step
	for _, tool := range []string{"write", "edit", "move", "delete"} {
		for _, c := range []struct{ name, path, wantErr string }{
			{"a note name instead of a path is refused", "Alpha", "no extension"},
			{"a path without extension is refused", "Projects/Alpha", "no extension"},
			{"a parent folder part is refused", "Projects/../Home.md", `".."`},
			{"an escape from the vault is refused", "../outside.md", `".."`},
			{"a current folder part is refused", "./Home.md", `"."`},
			{"an empty part is refused", "Projects//Alpha.md", "empty"},
			{"a trailing slash is refused", "Projects/", "empty"},
			{"an absolute path is refused", "/etc/passwd.md", "absolute"},
			{"a Windows drive path is refused", "C:/x.md", "absolute"},
			{"backslashes are refused", `Projects\Alpha.md`, "use /"},
			{"spaces around a name are refused", " Home.md", "space"},
			{"a dot folder is not accessible", ".obsidian/app.json", "not accessible"},
			{"an excluded folder is not accessible", "Secret/hidden.md", "not accessible"},
		} {
			args := map[string]map[string]any{
				"write":  {"path": c.path, "content": "x"},
				"edit":   {"path": c.path, "old": "a", "new": "b"},
				"move":   {"from": c.path, "to": "Moved.md"},
				"delete": {"path": c.path},
			}[tool]
			steps = append(steps, step{name: tool + ": " + c.name, tool: tool, args: args, wantErr: c.wantErr})
		}
	}
	steps = append(steps,
		step{name: "move: the target path is checked the same way", tool: "move",
			args: map[string]any{"from": "Home.md", "to": "../Home.md"}, wantErr: `".."`},
		step{name: "move: a note keeps its extension", tool: "move",
			args: map[string]any{"from": "Home.md", "to": "Home.txt"}, wantErr: "keep the extension .md"},
		step{name: "nothing was changed by the refused calls", tool: "search",
			args: map[string]any{"where": "true", "include": []string{"Templates"}}, want: []string{"10 notes match"},
			check: present(map[string]bool{"Home.md": true, "Moved.md": false, "x.md": false})},
	)
	runSteps(t, cs, dir, steps)
}

func TestWriteTool(t *testing.T) {
	cs, dir := connectVault(t)
	idea := "---\ntags: [idea]\n---\nLinks to [[Alpha]].\n"
	runSteps(t, cs, dir, []step{
		{name: "a new file is created with its folders and the result has its etag",
			tool: "write", args: map[string]any{"path": "Inbox/Idea.md", "content": idea},
			want: []string{"Created Inbox/Idea.md · etag "}, check: fileIs("Inbox/Idea.md", idea)},
		{name: "search sees the new note right away, without waiting for a re-scan",
			tool: "search", args: map[string]any{"where": `file.hasTag("idea")`}, want: []string{"Inbox/Idea.md"}},
		{name: "links of the new note count as backlinks right away",
			tool: "search", args: map[string]any{"where": `file.hasLink(link("Alpha"))`}, want: []string{"6 notes match"}},
		{name: "overwriting without an etag is refused",
			tool: "write", args: map[string]any{"path": "Inbox/Idea.md", "content": "x"}, wantErr: "already exists"},
		{name: "overwriting with a stale etag is refused",
			tool: "write", args: map[string]any{"path": "Inbox/Idea.md", "content": "x", "etag": "0000000000000000"}, wantErr: "changed since"},
		{name: "read returns the current etag",
			tool: "read", args: map[string]any{"path": "Inbox/Idea.md"}, want: []string{"etag "}},
		{name: "overwriting with the etag from the last read succeeds",
			tool: "write", args: map[string]any{"path": "Inbox/Idea.md", "content": "new\n", "etag": "$etag"},
			want: []string{"Updated Inbox/Idea.md"}, check: fileIs("Inbox/Idea.md", "new\n")},
		{name: "an etag for a file that does not exist is refused",
			tool: "write", args: map[string]any{"path": "Inbox/Gone.md", "content": "x", "etag": "0000000000000000"}, wantErr: "does not exist"},
		{name: "invalid frontmatter YAML is refused with the file line number and nothing is written",
			tool: "write", args: map[string]any{"path": "Bad2.md", "content": "---\na: 1\nb: [\n---\nbody\n"},
			wantErr: "frontmatter is not valid YAML: line 3", check: present(map[string]bool{"Bad2.md": false})},
		{name: "a folder differing only in letter case is refused (same folder on macOS)",
			tool: "write", args: map[string]any{"path": "projects/New.md", "content": "x"}, wantErr: "letter case"},
		{name: "a file differing only in letter case is refused and the existing path is named",
			tool: "write", args: map[string]any{"path": "Projects/alpha.md", "content": "x"}, wantErr: "Projects/Alpha.md"},
		{name: "files other than notes can be created",
			tool: "write", args: map[string]any{"path": "Views/Projects.base", "content": "filters: {}\n"},
			check: fileIs("Views/Projects.base", "filters: {}\n")},
		{name: "no temporary files are left behind",
			tool: "search", args: map[string]any{"where": "true"},
			check: func(t *testing.T, dir, _ string) {
				_ = filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error {
					if strings.Contains(p, ".vaultmcp-") {
						t.Errorf("temporary file left: %s", p)
					}
					return nil
				})
			}},
	})
}

func TestEditTool(t *testing.T) {
	cs, dir := connectVault(t)
	if err := os.WriteFile(filepath.Join(dir, "Win.md"), []byte("a\r\nb\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfd := "Projects/" + testvault.NFDName
	runSteps(t, cs, dir, []step{
		{name: "a property is changed by editing its line",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "status: active", "new": "status: done"},
			want: []string{"Edited Projects/Alpha.md: 1 replacement · etag "}},
		{name: "search sees the new property value right away",
			tool: "search", args: map[string]any{"where": `file.path == "Projects/Alpha.md"`, "fields": []string{"status"}},
			want: []string{"status: done"}},
		{name: "a line is inserted under a heading",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "## Log\n", "new": "## Log\n- 2026-12-06 — edited\n"},
			check: fileHas("Projects/Alpha.md", "## Log\n- 2026-12-06 — edited\n- 2026-12-01")},
		{name: "text that is not in the note is refused",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "no such text", "new": "x"}, wantErr: "not found"},
		{name: "text that occurs several times is refused with the count",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "- 2026", "new": "x"}, wantErr: "occurs 3 times"},
		{name: "replace_all replaces every occurrence",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "- 2026", "new": "* 2026", "replace_all": true},
			want: []string{"3 replacements"}},
		{name: "an edit that breaks the frontmatter YAML is refused",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "status: done", "new": "status: [done"}, wantErr: "frontmatter is not valid YAML"},
		{name: "a stale etag is refused",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "Alpha", "new": "A", "etag": "0000000000000000"}, wantErr: "changed since"},
		{name: "the etag from the last change is accepted",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "# Alpha", "new": "# Alpha!", "etag": "$etag"}},
		{name: "an empty old is refused",
			tool: "edit", args: map[string]any{"path": "Projects/Alpha.md", "old": "", "new": "x"}, wantErr: "old is empty"},
		{name: "a missing file is reported",
			tool: "edit", args: map[string]any{"path": "Projects/Nope.md", "old": "a", "new": "b"}, wantErr: "not found"},
		{name: "binary files are refused",
			tool: "edit", args: map[string]any{"path": "Files/image.png", "old": "PNG", "new": "x"}, wantErr: "binary"},
		{name: "a note with already broken frontmatter can still have its body edited",
			tool: "edit", args: map[string]any{"path": "Bad.md", "old": "broken yaml", "new": "still broken"},
			check: fileHas("Bad.md", "still broken")},
		{name: "a file stored with an NFD name is edited in place and keeps its name",
			tool: "edit", args: map[string]any{"path": nfd, "old": "Декомпозированное", "new": "Изменённое"},
			check: func(t *testing.T, dir, _ string) {
				entries, _ := os.ReadDir(filepath.Join(dir, "Projects"))
				var names []string
				for _, e := range entries {
					if norm.NFC.String(e.Name()) == testvault.NFDName {
						names = append(names, e.Name())
					}
				}
				if len(names) != 1 || names[0] != norm.NFD.String(testvault.NFDName) {
					t.Errorf("files named %s after edit: %q", testvault.NFDName, names)
				}
			}},
		{name: "a file with Windows line ends is edited with \\n in old, as read shows it",
			tool: "edit", args: map[string]any{"path": "Win.md", "old": "a\nb", "new": "a\nc"},
			check: fileIs("Win.md", "a\r\nc\r\n")},
	})
}

func TestMoveTool(t *testing.T) {
	cs, dir := connectVault(t)
	nfdDisk := "Projects/" + norm.NFD.String(testvault.NFDName)
	runSteps(t, cs, dir, []step{
		{name: "a rename rewrites links in every note, keeping headings and display text",
			tool: "move", args: map[string]any{"from": "Projects/Alpha.md", "to": "Projects/Alpha One.md"},
			want: []string{"Moved Projects/Alpha.md → Projects/Alpha One.md.", "Updated links in 5 notes"},
			check: func(t *testing.T, dir, out string) {
				present(map[string]bool{"Projects/Alpha.md": false, "Projects/Alpha One.md": true})(t, dir, out)
				fileHas("Home.md", "See [[Alpha One]] and [[Projects/Beta|beta]].")(t, dir, out)
				fileHas("Projects/Gamma.md", "Links to [[Alpha One#Log]] and [md](../Home.md).")(t, dir, out)
				fileHas("Daily/2026-11-01.md", "Worked on [[Alpha One]] and [[Beta]].")(t, dir, out)
				fileHas(nfdDisk, `up: "[[Alpha One]]"`)(t, dir, out)
			}},
		{name: "backlinks follow the renamed note",
			tool: "search", args: map[string]any{"where": `file.hasLink(link("Alpha One"))`}, want: []string{"5 notes match"}},
		{name: "a path-style link that would no longer resolve becomes the shortest unique name",
			tool: "move", args: map[string]any{"from": "Projects/Beta.md", "to": "Archive/Beta.md"},
			want: []string{"→ Archive/Beta.md"}, check: fileHas("Home.md", "[[Beta|beta]]")},
		{name: "relative markdown links of the moved note keep pointing at the same notes",
			tool: "move", args: map[string]any{"from": "Projects/Gamma.md", "to": "Archive/Old/Gamma.md"},
			check: fileHas("Archive/Old/Gamma.md", "Links to [[Alpha One#Log]] and [md](../../Home.md).")},
		{name: "a second note with the same name can be created",
			tool: "write", args: map[string]any{"path": "Archive/Home.md", "content": "other home\n"}},
		{name: "renaming one of two same-named notes updates links to it in frontmatter",
			tool: "move", args: map[string]any{"from": "Home.md", "to": "Start.md"},
			check: fileHas("Projects/Alpha One.md", `up: "[[Start]]"`)},
		{name: "an existing file is never replaced",
			tool: "move", args: map[string]any{"from": "Start.md", "to": "Archive/Home.md"}, wantErr: "already exists"},
		{name: "a note cannot be moved into a dot folder",
			tool: "move", args: map[string]any{"from": "Start.md", "to": ".obsidian/Start.md"}, wantErr: "not accessible"},
		{name: "a missing source is reported",
			tool: "move", args: map[string]any{"from": "Nope.md", "to": "X.md"}, wantErr: "not found"},
		{name: "a rename that only changes letter case is allowed",
			tool: "move", args: map[string]any{"from": "Start.md", "to": "start.md"},
			check: present(map[string]bool{"start.md": true})},
	})
}

func TestDeleteTool(t *testing.T) {
	cs, dir := connectVault(t)
	runSteps(t, cs, dir, []step{
		{name: "a note goes to the trash with its folder, and notes linking to it are listed",
			tool: "delete", args: map[string]any{"path": "Projects/Beta.md"},
			want:  []string{"(.trash/Projects/Beta.md)", "2 notes linked to it", "Home.md", "Daily/2026-11-01.md"},
			check: present(map[string]bool{"Projects/Beta.md": false, ".trash/Projects/Beta.md": true})},
		{name: "a file that is already gone is reported",
			tool: "delete", args: map[string]any{"path": "Projects/Beta.md"}, wantErr: "not found"},
		{name: "a new note with the same path can be created",
			tool: "write", args: map[string]any{"path": "Projects/Beta.md", "content": "again\n"}},
		{name: "deleting it again numbers it in the trash instead of overwriting",
			tool: "delete", args: map[string]any{"path": "Projects/Beta.md"}, want: []string{".trash/Projects/Beta 2.md"},
			check: fileIs(".trash/Projects/Beta.md", testvault.Files["Projects/Beta.md"])},
		{name: "files in the dot trash are not accessible",
			tool: "delete", args: map[string]any{"path": ".trash/Old.md"}, wantErr: "not accessible"},
		{name: "files other than notes can be deleted",
			tool: "delete", args: map[string]any{"path": "Files/image.png"},
			check: present(map[string]bool{".trash/Files/image.png": true})},
	})
}

func TestDeleteToVisibleTrash(t *testing.T) {
	cs, dir := connectVault(t, func(c *server.Config) { c.Trash = "Trash" })
	runSteps(t, cs, dir, []step{
		{name: "a configured trash folder is used",
			tool: "delete", args: map[string]any{"path": "Projects/Gamma.md"},
			check: present(map[string]bool{"Trash/Projects/Gamma.md": true})},
		{name: "a file already in the trash cannot be deleted again",
			tool: "delete", args: map[string]any{"path": "Trash/Projects/Gamma.md"}, wantErr: "already in the trash"},
	})
}

func TestWriteLog(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "writes.jsonl")
	cs, dir := connectVault(t, func(c *server.Config) { c.AuditLog = logFile })
	runSteps(t, cs, dir, []step{
		{name: "write", tool: "write", args: map[string]any{"path": "New.md", "content": "hello\n"}},
		{name: "edit", tool: "edit", args: map[string]any{"path": "New.md", "old": "hello", "new": "hi"}},
		{name: "move", tool: "move", args: map[string]any{"from": "New.md", "to": "Newer.md"}},
		{name: "delete", tool: "delete", args: map[string]any{"path": "Newer.md"}},
		{name: "refused write", tool: "write", args: map[string]any{"path": "../x.md", "content": "x"}, wantErr: ".."},
	})
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []struct{ name, suffix string }{
		{"a created file is an INFO change with the client, no size before, and the size after", `"level":"INFO","msg":"change","client":"test","tool":"write","outcome":"ok","path":"New.md","bytes_after":6}`},
		{"an edit has both sizes", `"tool":"edit","outcome":"ok","path":"New.md","bytes_before":6,"bytes_after":3}`},
		{"a move has the new path", `"tool":"move","outcome":"ok","path":"New.md","to":"Newer.md"}`},
		{"a delete has the trash path and the size", `"tool":"delete","outcome":"ok","path":"Newer.md","to":".trash/Newer.md","bytes_before":3}`},
		{"a refused call is a WARN with the error", `"level":"WARN","msg":"refused","client":"test","tool":"write","outcome":"refused","error":"\"../x.md\": no empty, \".\" or \"..\" parts allowed: give the full path from the vault root, like Projects/Alpha.md"}`},
	}
	if len(lines) != len(want) {
		t.Fatalf("log has %d lines, want %d:\n%s", len(lines), len(want), data)
	}
	for i, w := range want {
		t.Run(w.name, func(t *testing.T) {
			if !strings.HasSuffix(lines[i], w.suffix) {
				t.Errorf("log line %d = %s, want suffix %s", i, lines[i], w.suffix)
			}
		})
	}
}

func TestAuditLogMustBeOutsideVault(t *testing.T) {
	cfg, _ := server.LoadConfig("")
	cfg.Vault = testvault.Make(t)
	cfg.AuditLog = filepath.Join(cfg.Vault, "log.jsonl")
	if _, err := server.New(cfg); err == nil || !strings.Contains(err.Error(), "outside the vault") {
		t.Errorf("an audit log inside the vault must be refused, got %v", err)
	}
}
