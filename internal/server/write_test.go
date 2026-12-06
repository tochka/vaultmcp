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

func readDisk(t *testing.T, dir, p string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(data)
}

func exists(dir, p string) bool {
	_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
	return err == nil
}

type clientSession = *mcp.ClientSession

var etagRe = regexp.MustCompile(`etag ([0-9a-f]{16})`)

func etagOf(t *testing.T, out string) string {
	t.Helper()
	m := etagRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no etag in %q", out)
	}
	return m[1]
}

// mustCall calls a tool and fails the test on a tool error.
func mustCall(t *testing.T, cs clientSession, tool string, args map[string]any) string {
	t.Helper()
	out, isErr := call(t, cs, tool, args)
	if isErr {
		t.Fatalf("%s %v: %s", tool, args, out)
	}
	return out
}

func mustFail(t *testing.T, cs clientSession, tool string, args map[string]any, want string) {
	t.Helper()
	out, isErr := call(t, cs, tool, args)
	if !isErr {
		t.Errorf("%s %v should fail, got: %s", tool, args, out)
	} else if !strings.Contains(out, want) {
		t.Errorf("%s %v: error %q lacks %q", tool, args, out, want)
	}
}

func TestReadOnly(t *testing.T) {
	cs := connect(t, func(c *server.Config) { c.ReadOnly = true })
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 2 {
		t.Errorf("read-only server has %d tools", len(tools.Tools))
	}
	if strings.Contains(cs.InitializeResult().Instructions, "edit(") {
		t.Error("read-only instructions mention edit")
	}
}

func TestWriteTool(t *testing.T) {
	cs, dir := connectVault(t)

	out := mustCall(t, cs, "write", map[string]any{"path": "Inbox/Idea", "content": "---\ntags: [idea]\n---\nLinks to [[Alpha]].\n"})
	if !strings.HasPrefix(out, "Created Inbox/Idea.md · etag ") {
		t.Errorf("write: %s", out)
	}
	if readDisk(t, dir, "Inbox/Idea.md") != "---\ntags: [idea]\n---\nLinks to [[Alpha]].\n" {
		t.Error("content not written")
	}
	if out := mustCall(t, cs, "search", map[string]any{"where": `file.hasTag("idea")`}); !strings.Contains(out, "Inbox/Idea.md") {
		t.Errorf("new note not found right after the write:\n%s", out)
	}
	if out := mustCall(t, cs, "search", map[string]any{"where": `file.hasLink(link("Alpha"))`}); !strings.Contains(out, "6 notes match") {
		t.Errorf("backlinks not updated:\n%s", out)
	}

	mustFail(t, cs, "write", map[string]any{"path": "Inbox/Idea.md", "content": "x"}, "already exists")
	mustFail(t, cs, "write", map[string]any{"path": "Inbox/Idea.md", "content": "x", "etag": "0000000000000000"}, "changed since")
	read := mustCall(t, cs, "read", map[string]any{"path": "Inbox/Idea.md"})
	out = mustCall(t, cs, "write", map[string]any{"path": "Inbox/Idea.md", "content": "new\n", "etag": etagOf(t, read)})
	if !strings.HasPrefix(out, "Updated Inbox/Idea.md") || readDisk(t, dir, "Inbox/Idea.md") != "new\n" {
		t.Errorf("overwrite: %s", out)
	}
	mustFail(t, cs, "write", map[string]any{"path": "Inbox/Gone.md", "content": "x", "etag": etagOf(t, read)}, "does not exist")

	mustFail(t, cs, "write", map[string]any{"path": "Bad2.md", "content": "---\na: 1\nb: [\n---\nbody\n"}, "frontmatter is not valid YAML: line 3")
	if exists(dir, "Bad2.md") {
		t.Error("note with invalid frontmatter was written")
	}
	for _, p := range []string{".obsidian/app.json", ".obsidian/x.md", "../outside.md", "/etc/x.md", "Secret/x.md"} {
		mustFail(t, connectExclude(t), "write", map[string]any{"path": p, "content": "x"}, "")
	}
	mustFail(t, cs, "write", map[string]any{"path": "projects/New.md", "content": "x"}, "letter case")
	mustFail(t, cs, "write", map[string]any{"path": "Projects/alpha.md", "content": "x"}, "Projects/Alpha.md")

	// Temporary files never stay behind.
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if strings.Contains(p, ".vaultmcp-") {
			t.Errorf("temporary file left: %s", p)
		}
		return nil
	})
}

func connectExclude(t *testing.T) clientSession {
	return connect(t, func(c *server.Config) { c.Exclude = []string{"Secret"} })
}

func TestEditTool(t *testing.T) {
	cs, dir := connectVault(t)

	out := mustCall(t, cs, "edit", map[string]any{"path": "Alpha", "old": "status: active", "new": "status: done"})
	if !strings.HasPrefix(out, "Edited Projects/Alpha.md: 1 replacement · etag ") {
		t.Errorf("edit: %s", out)
	}
	if out := mustCall(t, cs, "search", map[string]any{"where": `file.path == "Projects/Alpha.md"`, "fields": []string{"status"}}); !strings.Contains(out, "status: done") {
		t.Errorf("index not updated after edit:\n%s", out)
	}
	mustCall(t, cs, "edit", map[string]any{"path": "Projects/Alpha.md", "old": "## Log\n", "new": "## Log\n- 2026-12-06 — edited\n"})
	if !strings.Contains(readDisk(t, dir, "Projects/Alpha.md"), "## Log\n- 2026-12-06 — edited\n- 2026-12-01") {
		t.Error("insert under heading failed")
	}

	mustFail(t, cs, "edit", map[string]any{"path": "Alpha", "old": "no such text", "new": "x"}, "not found")
	mustFail(t, cs, "edit", map[string]any{"path": "Alpha", "old": "- 2026", "new": "x"}, "occurs 3 times")
	out = mustCall(t, cs, "edit", map[string]any{"path": "Alpha", "old": "- 2026", "new": "* 2026", "replace_all": true})
	if !strings.Contains(out, "3 replacements") {
		t.Errorf("replace_all: %s", out)
	}
	mustFail(t, cs, "edit", map[string]any{"path": "Alpha", "old": "status: done", "new": "status: [done"}, "frontmatter is not valid YAML")
	mustFail(t, cs, "edit", map[string]any{"path": "Alpha", "old": "Alpha", "new": "A", "etag": "0000000000000000"}, "changed since")
	mustFail(t, cs, "edit", map[string]any{"path": "Alpha", "old": "", "new": "x"}, "old is empty")
	mustFail(t, cs, "edit", map[string]any{"path": "Files/image.png", "old": "PNG", "new": "x"}, "binary")

	// A note whose frontmatter was already broken can still have its body edited.
	mustCall(t, cs, "edit", map[string]any{"path": "Bad.md", "old": "broken yaml", "new": "still broken"})

	// The NFD file keeps its on-disk name.
	mustCall(t, cs, "edit", map[string]any{"path": "Ёжик", "old": "Декомпозированное", "new": "Изменённое"})
	entries, _ := os.ReadDir(filepath.Join(dir, "Projects"))
	count := 0
	for _, e := range entries {
		if norm.NFC.String(e.Name()) == testvault.NFDName {
			count++
			if e.Name() != norm.NFD.String(testvault.NFDName) {
				t.Error("NFD file name was changed")
			}
		}
	}
	if count != 1 {
		t.Errorf("%d files named %s after edit", count, testvault.NFDName)
	}

	// Windows line ends: old is given with \n, as read shows it.
	if err := os.WriteFile(filepath.Join(dir, "Win.md"), []byte("a\r\nb\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCall(t, cs, "edit", map[string]any{"path": "Win.md", "old": "a\nb", "new": "a\nc"})
	if got := readDisk(t, dir, "Win.md"); got != "a\r\nc\r\n" {
		t.Errorf("CRLF edit: %q", got)
	}
}

func TestMoveTool(t *testing.T) {
	cs, dir := connectVault(t)

	out := mustCall(t, cs, "move", map[string]any{"from": "Alpha", "to": "Alpha One"})
	if !strings.HasPrefix(out, "Moved Projects/Alpha.md → Projects/Alpha One.md.") || !strings.Contains(out, "Updated links in 5 notes") {
		t.Errorf("move: %s", out)
	}
	if exists(dir, "Projects/Alpha.md") || !exists(dir, "Projects/Alpha One.md") {
		t.Error("file not renamed")
	}
	checks := map[string]string{
		"Home.md":                       "See [[Alpha One]] and [[Projects/Beta|beta]].",
		"Projects/Gamma.md":             "Links to [[Alpha One#Log]] and [md](../Home.md).",
		"Daily/2026-11-01.md":           "Worked on [[Alpha One]] and [[Beta]].",
		"Projects/" + testvault.NFDName: "up: \"[[Alpha One]]\"",
	}
	for p, want := range checks {
		real := p
		if p == "Projects/"+testvault.NFDName {
			real = "Projects/" + norm.NFD.String(testvault.NFDName)
		}
		if got := readDisk(t, dir, real); !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", p, want, got)
		}
	}
	if out := mustCall(t, cs, "search", map[string]any{"where": `file.hasLink(link("Alpha One"))`}); !strings.Contains(out, "5 notes match") {
		t.Errorf("backlinks after move:\n%s", out)
	}

	// A path-style link that no longer resolves becomes the shortest unique form.
	out = mustCall(t, cs, "move", map[string]any{"from": "Projects/Beta.md", "to": "Archive/"})
	if !strings.Contains(out, "→ Archive/Beta.md") {
		t.Errorf("move to folder: %s", out)
	}
	if got := readDisk(t, dir, "Home.md"); !strings.Contains(got, "[[Beta|beta]]") {
		t.Errorf("Home after moving Beta:\n%s", got)
	}

	// The moved note's own relative markdown links are kept working.
	mustCall(t, cs, "move", map[string]any{"from": "Gamma", "to": "Archive/Old/Gamma.md"})
	if got := readDisk(t, dir, "Archive/Old/Gamma.md"); !strings.Contains(got, "[md](../../Home.md)") || !strings.Contains(got, "[[Alpha One#Log]]") {
		t.Errorf("Gamma after move:\n%s", got)
	}

	// Two notes with one name: links get the path where the name is ambiguous.
	mustCall(t, cs, "write", map[string]any{"path": "Archive/Home.md", "content": "other home\n"})
	mustCall(t, cs, "move", map[string]any{"from": "Home.md", "to": "Start"})
	if got := readDisk(t, dir, "Projects/Alpha One.md"); !strings.Contains(got, `up: "[[Start]]"`) {
		t.Errorf("Alpha One after renaming Home:\n%s", got)
	}

	mustFail(t, cs, "move", map[string]any{"from": "Start", "to": "Archive/Home.md"}, "already exists")
	mustFail(t, cs, "move", map[string]any{"from": "Start", "to": ".obsidian/Start.md"}, "not accessible")
	mustFail(t, cs, "move", map[string]any{"from": "Nope", "to": "X"}, "not found")
	mustFail(t, cs, "move", map[string]any{"from": "Start", "to": "../Start.md"}, "outside")
}

func TestDeleteTool(t *testing.T) {
	cs, dir := connectVault(t)
	out := mustCall(t, cs, "delete", map[string]any{"path": "Beta"})
	if !strings.Contains(out, "(.trash/Projects/Beta.md)") || !strings.Contains(out, "2 notes linked to it") || !strings.Contains(out, "Home.md") {
		t.Errorf("delete: %s", out)
	}
	if exists(dir, "Projects/Beta.md") || !exists(dir, ".trash/Projects/Beta.md") {
		t.Error("not moved to the trash")
	}
	mustFail(t, cs, "delete", map[string]any{"path": "Projects/Beta.md"}, "not found")

	mustCall(t, cs, "write", map[string]any{"path": "Projects/Beta.md", "content": "again\n"})
	if out := mustCall(t, cs, "delete", map[string]any{"path": "Projects/Beta.md"}); !strings.Contains(out, ".trash/Projects/Beta 2.md") {
		t.Errorf("second delete: %s", out)
	}
	mustFail(t, cs, "delete", map[string]any{"path": ".trash/Old.md"}, "not accessible")
	mustCall(t, cs, "delete", map[string]any{"path": "Files/image.png"})
}

func TestTrashFolderVisible(t *testing.T) {
	cs, dir := connectVault(t, func(c *server.Config) { c.Trash = "Trash" })
	mustCall(t, cs, "delete", map[string]any{"path": "Gamma"})
	if !exists(dir, "Trash/Projects/Gamma.md") {
		t.Fatal("not moved to the configured trash")
	}
	mustFail(t, cs, "delete", map[string]any{"path": "Trash/Projects/Gamma.md"}, "already in the trash")
}

func TestWriteLog(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "writes.jsonl")
	cs, _ := connectVault(t, func(c *server.Config) { c.WriteLog = logFile })
	mustCall(t, cs, "write", map[string]any{"path": "New.md", "content": "hello\n"})
	mustCall(t, cs, "edit", map[string]any{"path": "New", "old": "hello", "new": "hi"})
	mustCall(t, cs, "move", map[string]any{"from": "New", "to": "Newer"})
	mustCall(t, cs, "delete", map[string]any{"path": "Newer"})
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{
		`"client":"test","tool":"write","path":"New.md","bytes_after":6}`,
		`"tool":"edit","path":"New.md","bytes_before":6,"bytes_after":3}`,
		`"tool":"move","path":"New.md","to":"Newer.md"}`,
		`"tool":"delete","path":"Newer.md","to":".trash/Newer.md","bytes_before":3}`,
	}
	if len(lines) != len(want) {
		t.Fatalf("log has %d lines:\n%s", len(lines), data)
	}
	for i, w := range want {
		if !strings.HasSuffix(lines[i], w) {
			t.Errorf("log line %d = %s, want suffix %s", i, lines[i], w)
		}
	}

	cfg, _ := server.LoadConfig("")
	cfg.Vault = testvault.Make(t)
	cfg.WriteLog = filepath.Join(cfg.Vault, "log.jsonl")
	if _, err := server.New(cfg); err == nil || !strings.Contains(err.Error(), "outside the vault") {
		t.Errorf("write_log inside the vault: %v", err)
	}
}
