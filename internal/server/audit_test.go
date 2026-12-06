package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tochka/vaultmcp/internal/server"
)

func readLines(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestAuditLogReadOnly(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "audit.jsonl")
	cs := connect(t, func(c *server.Config) {
		c.ReadOnly = true
		c.Exclude = []string{"Secret"}
		c.AuditLog = logFile
	})
	long := strings.Repeat("я", 300)
	cases := []struct {
		name     string
		tool     string
		args     map[string]any
		want     []string // substrings of the call's log line
		dontWant []string
	}{
		{name: "a read by note name in read-only mode logs the client, the requested and resolved paths and the bytes, not the content",
			tool: "read", args: map[string]any{"path": "Alpha"},
			want:     []string{`"level":"INFO","msg":"call","client":"test","tool":"read","outcome":"ok","path":"Alpha","resolved":"Projects/Alpha.md","bytes":`},
			dontWant: []string{"Встреча", "shipped", `"offset"`, `"limit"`}},
		{name: "a read with offset and limit logs both",
			tool: "read", args: map[string]any{"path": "Projects/Beta.md", "offset": 2, "limit": 3},
			want: []string{`"path":"Projects/Beta.md","offset":2,"limit":3,"resolved":"Projects/Beta.md","bytes":`}},
		{name: "a folder listing logs the folder instead of a resolved file",
			tool: "read", args: map[string]any{"path": "Projects/"},
			want: []string{`"tool":"read","outcome":"ok","path":"Projects/","folder":"Projects","bytes":`}, dontWant: []string{`"resolved"`}},
		{name: "a read of an excluded folder is logged as refused with the error and no content",
			tool: "read", args: map[string]any{"path": "Secret/hidden.md"},
			want:     []string{`"level":"WARN","msg":"refused","client":"test","tool":"read","outcome":"refused","path":"Secret/hidden.md","error":"Secret/hidden.md: not accessible`},
			dontWant: []string{`"bytes"`, `"secret`}},
		{name: "a search logs its text and filter, the number of notes matched and the bytes, not the matching lines",
			tool: "search", args: map[string]any{"text": "встреча", "where": `file.hasTag("project")`},
			want:     []string{`"level":"INFO","msg":"call","client":"test","tool":"search","outcome":"ok","text":"встреча","where":"file.hasTag(\"project\")","matched":1,"bytes":`},
			dontWant: []string{"прошла хорошо"}},
		{name: "a grouped search logs group_by and counts every matching note",
			tool: "search", args: map[string]any{"where": `file.inFolder("Projects")`, "group_by": "status"},
			want: []string{`"group_by":"status","matched":4,`}},
		{name: "a filter given as an object is logged as JSON",
			tool: "search", args: map[string]any{"where": map[string]any{"and": []any{`status == "done"`}}},
			want: []string{`"where":"{\"and\":[\"status == \\\"done\\\"\"]}","matched":1`}},
		{name: "a long text is cut to 200 characters in the log",
			tool: "search", args: map[string]any{"text": long},
			want: []string{`"text":"` + strings.Repeat("я", 200) + `…"`}, dontWant: []string{strings.Repeat("я", 201)}},
		{name: "a refused search is logged as a warning with its request and the error",
			tool: "search", args: map[string]any{"regex": "("},
			want: []string{`"level":"WARN","msg":"refused","client":"test","tool":"search","outcome":"refused","regex":"(","error":"regex:`}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			call(t, cs, c.tool, c.args)
			lines := readLines(t, logFile)
			if len(lines) != i+1 {
				t.Fatalf("log has %d lines after %d calls, want one line per call:\n%s", len(lines), i+1, strings.Join(lines, "\n"))
			}
			line := lines[i]
			for _, w := range c.want {
				if !strings.Contains(line, w) {
					t.Errorf("log line lacks %s:\n%s", w, line)
				}
			}
			for _, w := range c.dontWant {
				if strings.Contains(line, w) {
					t.Errorf("log line has %s:\n%s", w, line)
				}
			}
		})
	}
	if st, err := os.Stat(logFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("audit log mode %v (%v), want 0600", st.Mode().Perm(), err)
	}
}

func TestAuditLogConfig(t *testing.T) {
	cases := []struct {
		name    string
		config  string // keys added to the config; LOG is replaced by the log file
		wantErr string // empty: the server starts and logs to LOG
	}{
		{"audit_log names the log file", "audit_log: LOG\n", ""},
		{"the old name write_log still works", "write_log: LOG\n", ""},
		{"the old name write_log works in read-only mode too", "write_log: LOG\nread_only: true\n", ""},
		{"both names may be given for the same file", "audit_log: LOG\nwrite_log: LOG\n", ""},
		{"both names for different files are refused", "audit_log: LOG\nwrite_log: /elsewhere.jsonl\n", "different files"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			logFile := filepath.Join(dir, "audit.jsonl")
			cfgFile := filepath.Join(dir, "vaultmcp.yaml")
			vaultDir := filepath.Join(dir, "vault")
			if err := os.MkdirAll(vaultDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(vaultDir, "Note.md"), []byte("hello\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			body := "vault: " + vaultDir + "\n" + strings.ReplaceAll(c.config, "LOG", logFile)
			if err := os.WriteFile(cfgFile, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := server.LoadConfig(cfgFile)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("want error with %q, got %v", c.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			srv, err := server.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			if _, err := srv.Read(server.ReadArgs{Path: "Note.md"}); err != nil {
				t.Fatal(err)
			}
			// Read is the CLI's entry, which does not log; a tool call does.
			cs := connectServer(t, srv)
			call(t, cs, "read", map[string]any{"path": "Note.md"})
			if lines := readLines(t, logFile); len(lines) != 1 || !strings.Contains(lines[0], `"tool":"read","outcome":"ok","path":"Note.md"`) {
				t.Errorf("log file should hold the read:\n%s", strings.Join(lines, "\n"))
			}
		})
	}
}
