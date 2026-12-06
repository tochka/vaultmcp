package server_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/server"
	"github.com/tochka/vaultmcp/internal/testvault"
)

func connect(t *testing.T, opts ...func(*server.Config)) *mcp.ClientSession {
	t.Helper()
	cs, _ := connectVault(t, opts...)
	return cs
}

// connectVault also returns the vault folder and captures the write log.
func connectVault(t *testing.T, opts ...func(*server.Config)) (*mcp.ClientSession, string) {
	t.Helper()
	cfg, err := server.LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Vault = testvault.Make(t)
	cfg.Skills = []string{".agents/skills"}
	cfg.Timezone = "UTC"
	for _, o := range opts {
		o(cfg)
	}
	srv, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuditLogFile() == "" {
		srv.SetLogOutput(io.Discard)
	}
	t.Cleanup(func() { srv.Close() })
	return connectServer(t, srv), cfg.Vault
}

// connectServer connects an in-memory client named test to srv.
func connectServer(t *testing.T, srv *server.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.MCP("test").Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestInstructionsAndPrimitives(t *testing.T) {
	cs := connect(t)
	ctx := context.Background()

	instr := cs.InitializeResult().Instructions
	for _, want := range []string{"Bases expression language", "vault://guide", "[[wikilinks]]", "Keep notes short.", "note-taking (skill://note-taking) — How to write notes."} {
		if !strings.Contains(instr, want) {
			t.Errorf("instructions lack %q:\n%s", want, instr)
		}
	}

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var searchTool *mcp.Tool
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
		readOnly := tl.Name == "read" || tl.Name == "search"
		if tl.Annotations == nil || tl.Annotations.ReadOnlyHint != readOnly {
			t.Errorf("%s: read-only hint should be %v", tl.Name, readOnly)
		}
		if tl.Name == "search" {
			searchTool = tl
		}
	}
	if strings.Join(names, ",") != "delete,edit,move,read,search,write" {
		t.Errorf("tools = %v", names)
	}
	schema, _ := json.Marshal(searchTool.InputSchema)
	var top map[string]any
	_ = json.Unmarshal(schema, &top)
	if !strings.Contains(string(schema), "Bases") || top["required"] != nil {
		t.Errorf("search schema: every parameter must be optional: %s", schema)
	}

	res, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	uris := map[string]bool{}
	for _, r := range res.Resources {
		uris[r.URI] = true
	}
	for _, u := range []string{"vault://guide", "vault://instructions", "skill://note-taking", "skill://note-taking/helper.py"} {
		if !uris[u] {
			t.Errorf("missing resource %s (have %v)", u, uris)
		}
	}
	skill, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "skill://note-taking"})
	if err != nil || !strings.Contains(skill.Contents[0].Text, "Write short notes.") {
		t.Errorf("skill resource: %v", err)
	}

	prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "note-taking", Arguments: map[string]string{"request": "tidy Alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	text := prompt.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(text, "Write short notes.") || !strings.Contains(text, "Request: tidy Alpha") {
		t.Errorf("prompt text: %s", text)
	}
}

func TestReadTool(t *testing.T) {
	cs := connect(t)
	out, isErr := call(t, cs, "read", map[string]any{"path": "Alpha"})
	if isErr || !strings.HasPrefix(out, "Projects/Alpha.md · etag ") || !strings.Contains(out, "     2\ttags:") {
		t.Errorf("read Alpha:\n%s", out)
	}
	out, _ = call(t, cs, "read", map[string]any{"path": "Projects/Alpha.md", "offset": 9, "limit": 2})
	if !strings.Contains(out, "lines 9–10 of") || !strings.Contains(out, "offset 11") || strings.Count(out, "\n") != 3 {
		t.Errorf("read with offset:\n%s", out)
	}
	for _, p := range []string{"../etc/passwd", ".obsidian/app.json", "Files/image.png", "Nope"} {
		out, isErr := call(t, cs, "read", map[string]any{"path": p})
		if !isErr {
			t.Errorf("read %s should fail, got:\n%s", p, out)
		}
	}
}

func TestSearchTool(t *testing.T) {
	cs := connect(t)
	cases := []struct {
		args       map[string]any
		want, deny []string
	}{
		{map[string]any{"where": `file.hasTag("project")`, "fields": []string{"status"}},
			[]string{"3 notes match", "Projects/Alpha.md\n  status: active", "1 more in Templates"}, []string{"Templates/Project.md"}},
		{map[string]any{"where": `file.hasTag("project")`, "include": []string{"Templates"}},
			[]string{"4 notes match", "Templates/Project.md"}, nil},
		{map[string]any{"where": map[string]any{"and": []any{`file.hasTag("project")`, map[string]any{"not": []any{`status == "done"`}}}}},
			[]string{"2 notes match"}, []string{"Gamma"}},
		{map[string]any{"text": "встреч команд"},
			[]string{"1 notes match", "Projects/Alpha.md", "16: Встреча с командой"}, nil},
		{map[string]any{"text": "елка"}, // ё = е in text search
			[]string{"Projects/Beta.md", "Ёлка на складе"}, nil},
		{map[string]any{"text": `"shipped v1" -blocked`}, []string{"Projects/Alpha.md"}, []string{"Beta"}},
		{map[string]any{"regex": `^- \d{4}-11-\d\d`, "where": `file.inFolder("Projects")`},
			[]string{"2 notes match", "13: - 2026-11-20 — started", "10: - 2026-11-02"}, nil},
		{map[string]any{"group_by": "file.tags"}, []string{"project: 3", "daily: 2"}, nil},
		{map[string]any{"where": `file.hasLink(link("Alpha"))`, "sort": []map[string]string{{"property": "file.path", "direction": "DESC"}}},
			[]string{"5 notes match.\n\nProjects/Ёжик.md"}, nil},
		{map[string]any{"where": `file.hasTag("project") && !file.inFolder("Templates")`, "fields": []string{`last = file.section("Log").dates().max()`}, "sort": []map[string]string{{"property": `file.section("Log").dates().max()`, "direction": "DESC"}}},
			[]string{"Projects/Alpha.md\n  last: 2026-12-01", "Projects/Gamma.md\n  last: null"}, nil},
		{map[string]any{"where": `file.path == "Projects/Beta.md"`, "fields": []string{"status", "due", "up"}},
			[]string{"status: waiting · due: 2026-12-24 · up: [[Home]]"}, nil},
		{map[string]any{"where": `file.hasTag("daily")`, "limit": 1}, []string{"2 notes match, showing 1"}, nil},
		{map[string]any{"regex": `^- \d{4}`, "where": `file.path == "Projects/Alpha.md"`, "lines": 1},
			[]string{"12: - 2026-12-01", "… 1 more matching lines"}, []string{"13:"}},
		{map[string]any{"text": "Alpha", "lines": 0}, []string{"Daily/2026-12-05.md\n"}, []string{"1: "}},
	}
	for i, c := range cases {
		out, isErr := call(t, cs, "search", c.args)
		if isErr {
			t.Errorf("case %d: error %s", i, out)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("case %d: output lacks %q:\n%s", i, w, out)
			}
		}
		for _, d := range c.deny {
			if strings.Contains(out, d) {
				t.Errorf("case %d: output has %q:\n%s", i, d, out)
			}
		}
	}

	for _, args := range []map[string]any{
		{"where": `file.hasTagg("x")`},
		{"regex": `(`},
		{"where": map[string]any{"xor": []any{}}},
		{"context_path": "Nope", "where": "true"},
	} {
		if out, isErr := call(t, cs, "search", args); !isErr {
			t.Errorf("%v should fail, got:\n%s", args, out)
		}
	}
}
