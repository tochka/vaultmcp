package server_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/auth"
	"github.com/tochka/vaultmcp/internal/server"
	"github.com/tochka/vaultmcp/internal/testvault"
)

// syncBuffer is a write log that tests read while the server writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type httpVault struct {
	url        string // the MCP endpoint
	config     string // the config file
	dir        string // the vault folder
	log        *syncBuffer
	read       string // a read token, from any address
	write      string // a write token, from any address
	elsewhere  string // a write token accepted only from 10.0.0.0/8
	viaProxies string // a write token accepted only from 160.79.104.0/21
}

// startHTTP serves the fixture vault over HTTP with four tokens. The test
// client connects from 127.0.0.1, which is a trusted proxy.
func startHTTP(t *testing.T, opts ...func(*server.Config)) *httpVault {
	t.Helper()
	v := &httpVault{dir: testvault.Make(t), log: &syncBuffer{}}
	v.config = filepath.Join(t.TempDir(), "vaultmcp.yaml")
	if err := os.WriteFile(v.config, []byte("# test config\nvault: "+v.dir+"\nhttp:\n  trusted_proxies: [127.0.0.1]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tk := range []struct {
		dst   *string
		name  string
		scope string
		from  []string
	}{
		{&v.read, "reader", "read", nil},
		{&v.write, "writer", "write", nil},
		{&v.elsewhere, "elsewhere", "write", []string{"10.0.0.0/8"}},
		{&v.viaProxies, "cloud", "write", []string{"160.79.104.0/21"}},
	} {
		token, hash, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := server.AddToken(v.config, auth.Token{Name: tk.name, Hash: hash, Scope: tk.scope, From: tk.from}); err != nil {
			t.Fatal(err)
		}
		*tk.dst = token
	}
	cf, err := server.NewConfigFile(v.config, func(cfg *server.Config) {
		cfg.Timezone = "UTC"
		for _, o := range opts {
			o(cfg)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := cf.Get()
	srv, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.Watch(cf)
	srv.SetLogOutput(v.log)
	t.Cleanup(func() { srv.Close() })
	h, err := srv.HTTPHandler("test", cf.Tokens, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	v.url = ts.URL + server.MCPPath
	return v
}

type rawResponse struct {
	status int
	header http.Header
	body   string
}

func post(t *testing.T, url, token, body string, header map[string]string) rawResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return rawResponse{resp.StatusCode, resp.Header, string(data)}
}

const (
	listTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	callWrite = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write","arguments":{"path":"Inbox/From HTTP.md","content":"hello\n"}}}`
)

func TestHTTPAuth(t *testing.T) {
	v := startHTTP(t)
	cases := []struct {
		name       string
		token      string            // "" sends no Authorization header
		header     map[string]string // extra headers; Authorization here replaces the token
		path       string            // default the MCP endpoint
		body       string
		wantStatus int
		want       []string // substrings of the body
		dontWant   []string
	}{
		{name: "a request without a token is refused with a Bearer challenge",
			body: listTools, wantStatus: 401, want: []string{"no bearer token"}},
		{name: "an unknown token is refused",
			token: auth.Prefix + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", body: listTools, wantStatus: 401, want: []string{"invalid token"}},
		{name: "a token's hash is not accepted as the token",
			token: auth.Hash(v.read), body: listTools, wantStatus: 401},
		{name: "a scheme other than Bearer is refused",
			header: map[string]string{"Authorization": "Basic " + v.read}, body: listTools, wantStatus: 401},
		{name: "a read token sees only read and search",
			token: v.read, body: listTools, wantStatus: 200,
			want: []string{`"name":"read"`, `"name":"search"`}, dontWant: []string{`"name":"write"`, `"name":"edit"`, `"name":"move"`, `"name":"delete"`}},
		{name: "a read token cannot call write",
			token: v.read, body: callWrite, wantStatus: 200, want: []string{"unknown tool"}},
		{name: "a write token sees all six tools",
			token: v.write, body: listTools, wantStatus: 200,
			want: []string{`"name":"write"`, `"name":"edit"`, `"name":"move"`, `"name":"delete"`}},
		{name: "the scheme name is case-insensitive",
			header: map[string]string{"Authorization": "bearer " + v.read}, body: listTools, wantStatus: 200},
		{name: "a token used outside its networks is refused like an unknown one",
			token: v.elsewhere, body: listTools, wantStatus: 401, want: []string{"invalid token"}},
		{name: "a token is accepted when a trusted proxy forwards an address in its networks",
			token: v.viaProxies, header: map[string]string{"X-Forwarded-For": "160.79.104.20"}, body: listTools, wantStatus: 200},
		{name: "an allowed address the client wrote itself before the real one does not help",
			token: v.viaProxies, header: map[string]string{"X-Forwarded-For": "160.79.104.20, 198.51.100.1"}, body: listTools, wantStatus: 401},
		{name: "a valid token on another path gets 404",
			token: v.read, path: "/other", body: listTools, wantStatus: 404},
		{name: "initialize works and names the server",
			token: v.read, body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}`,
			wantStatus: 200, want: []string{`"name":"vaultmcp"`, "Obsidian vault"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			url := v.url
			if c.path != "" {
				url = strings.TrimSuffix(v.url, server.MCPPath) + c.path
			}
			r := post(t, url, c.token, c.body, c.header)
			if r.status != c.wantStatus {
				t.Fatalf("status %d, want %d: %s", r.status, c.wantStatus, r.body)
			}
			if r.status == 401 && !strings.HasPrefix(r.header.Get("WWW-Authenticate"), "Bearer") {
				t.Errorf("401 without a Bearer challenge: %q", r.header.Get("WWW-Authenticate"))
			}
			for _, w := range c.want {
				if !strings.Contains(r.body, w) {
					t.Errorf("body lacks %q:\n%s", w, r.body)
				}
			}
			for _, w := range c.dontWant {
				if strings.Contains(r.body, w) {
					t.Errorf("body has %q:\n%s", w, r.body)
				}
			}
		})
	}
}

func TestHTTPReadOnlyConfigHidesWriteToolsFromWriteTokens(t *testing.T) {
	v := startHTTP(t, func(c *server.Config) { c.ReadOnly = true })
	r := post(t, v.url, v.write, listTools, nil)
	if r.status != 200 || strings.Contains(r.body, `"name":"write"`) {
		t.Fatalf("status %d, a write token on a read-only server should see no write tools:\n%s", r.status, r.body)
	}
}

// bearerTransport adds a token to every request, as a client configured
// with a static Authorization header does.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestHTTPWithSDKClientLogsTokenName(t *testing.T) {
	v := startHTTP(t)
	ctx := context.Background()
	transport := &mcp.StreamableClientTransport{Endpoint: v.url, HTTPClient: &http.Client{Transport: bearerTransport{v.write}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "sdk-client"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	steps := []step{
		{name: "a write token creates a note over HTTP", tool: "write",
			args: map[string]any{"path": "Inbox/Over HTTP.md", "content": "hello\n"}, want: []string{"Created Inbox/Over HTTP.md"},
			check: fileIs("Inbox/Over HTTP.md", "hello\n")},
		{name: "the note is found by search in the next request", tool: "search",
			args: map[string]any{"text": "hello", "where": `file.inFolder("Inbox")`}, want: []string{"Inbox/Over HTTP.md"}},
		{name: "the write log names the token, not the client's self-reported name", tool: "read",
			args: map[string]any{"path": "Inbox/Over HTTP.md"},
			check: func(t *testing.T, _, _ string) {
				log := v.log.String()
				if !strings.Contains(log, `"client":"writer"`) || strings.Contains(log, "sdk-client") {
					t.Errorf("write log should name the token writer:\n%s", log)
				}
			}},
	}
	runSteps(t, cs, v.dir, steps)
}

func TestHTTPFailuresAreRateLimited(t *testing.T) {
	v := startHTTP(t)
	// 20 wrong tokens from 127.0.0.1, as anyone in a shared egress network
	// could send them.
	for i := range 20 {
		if r := post(t, v.url, "vmcp_wrong", listTools, nil); r.status != 401 {
			t.Fatalf("attempt %d: status %d, want 401", i+1, r.status)
		}
	}
	other := map[string]string{"X-Forwarded-For": "198.51.100.7"}
	cases := []struct {
		name       string
		token      string
		header     map[string]string
		wantStatus int
	}{
		{"after 20 failures a valid token from the same address is still served", v.read, nil, 200},
		{"after 20 failures a wrong token from the same address gets 429", "vmcp_wrong", nil, 429},
		{"a request without a token is not counted and still gets 401", "", nil, 401},
		{"a wrong token from a different address gets 401", "vmcp_wrong", other, 401},
		{"a valid token from a different address is served", v.read, other, 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if r := post(t, v.url, c.token, listTools, c.header); r.status != c.wantStatus {
				t.Fatalf("status %d, want %d: %s", r.status, c.wantStatus, r.body)
			}
		})
	}
}

func TestHTTPRequestWithoutTokenIsNotAFailure(t *testing.T) {
	v := startHTTP(t)
	for range 30 {
		post(t, v.url, "", listTools, nil)
	}
	if r := post(t, v.url, v.read, listTools, nil); r.status != 200 {
		t.Fatalf("status %d after requests without a token, want 200: they are discovery, not guesses", r.status)
	}
}

func TestHTTPConfigChangesApplyWithoutRestart(t *testing.T) {
	v := startHTTP(t)
	// The config is re-read at most once a second.
	wait := func() { time.Sleep(1100 * time.Millisecond) }
	steps := []struct {
		name       string
		change     func(t *testing.T)
		token      *string
		wantStatus int
	}{
		{"a token works before it is revoked", func(*testing.T) {}, &v.read, 200},
		{"a revoked token is refused without a restart", func(t *testing.T) {
			if err := server.RemoveToken(v.config, "reader"); err != nil {
				t.Fatal(err)
			}
		}, &v.read, 401},
		{"other tokens keep working after a revoke", func(*testing.T) {}, &v.write, 200},
		{"a config broken by hand refuses every request", func(t *testing.T) {
			if err := os.WriteFile(v.config, []byte("vault: [unclosed\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, &v.write, 503},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			s.change(t)
			wait()
			if r := post(t, v.url, *s.token, listTools, nil); r.status != s.wantStatus {
				t.Fatalf("status %d, want %d: %s", r.status, s.wantStatus, r.body)
			}
		})
	}
}

func TestHTTPSettingsApplyWithoutRestart(t *testing.T) {
	v := startHTTP(t)
	editConfig := func(edit func(string) string) func(t *testing.T) {
		return func(t *testing.T) {
			data, err := os.ReadFile(v.config)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(v.config, []byte(edit(string(data))), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	appendLine := func(line string) func(*testing.T) {
		return editConfig(func(s string) string { return s + line + "\n" })
	}
	dropLine := func(line string) func(*testing.T) {
		return editConfig(func(s string) string { return strings.Replace(s, line+"\n", "", 1) })
	}
	writeFile := func(p, content string) func(*testing.T) {
		return func(t *testing.T) {
			full := filepath.Join(v.dir, p)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	const (
		listPrompts = `{"jsonrpc":"2.0","id":1,"method":"prompts/list"}`
		initialize  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
		searchAll   = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"where":"file.inFolder(\"Projects\")"}}}`
	)
	steps := []struct {
		name     string
		change   func(t *testing.T)
		body     string
		want     []string
		dontWant []string
	}{
		{"before any change a write token sees the write tools", func(*testing.T) {},
			listTools, []string{`"name":"write"`}, nil},
		{"read_only set in the file hides the write tools", appendLine("read_only: true"),
			listTools, []string{`"name":"read"`}, []string{`"name":"write"`}},
		{"read_only removed from the file brings them back", dropLine("read_only: true"),
			listTools, []string{`"name":"write"`}, nil},
		{"a folder added to exclude disappears from search", appendLine("exclude: [Projects]"),
			searchAll, nil, []string{"Alpha.md"}},
		{"the folder removed from exclude is found again", dropLine("exclude: [Projects]"),
			searchAll, []string{"Projects/Alpha.md"}, nil},
		{"skills set in the file appear as prompts", appendLine("skills: [.agents/skills]"),
			listPrompts, []string{`"name":"note-taking"`}, nil},
		{"a skill created in the vault appears without a restart", writeFile(".agents/skills/review/SKILL.md", "---\ndescription: Weekly review.\n---\nReview.\n"),
			listPrompts, []string{`"name":"review"`, "Weekly review."}, nil},
		{"instructions switched to a file created in the vault", func(t *testing.T) {
			writeFile("HOWTO.md", "Use the inbox.\n")(t)
			appendLine("instructions: [HOWTO.md]")(t)
		}, initialize, []string{"Use the inbox."}, []string{"Keep notes short."}},
		{"a changed vault folder is kept until a restart", editConfig(func(s string) string {
			return strings.Replace(s, "vault: "+v.dir, "vault: /nonexistent", 1)
		}), searchAll, []string{"Projects/Alpha.md"}, nil},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			s.change(t)
			time.Sleep(1100 * time.Millisecond) // the config is re-read at most once a second
			r := post(t, v.url, v.write, s.body, nil)
			if r.status != 200 {
				t.Fatalf("status %d: %s", r.status, r.body)
			}
			for _, w := range s.want {
				if !strings.Contains(r.body, w) {
					t.Errorf("body lacks %q:\n%s", w, r.body)
				}
			}
			for _, w := range s.dontWant {
				if strings.Contains(r.body, w) {
					t.Errorf("body has %q:\n%s", w, r.body)
				}
			}
		})
	}
}

func TestTokenConfigEdits(t *testing.T) {
	h1, h2 := auth.Hash("one"), auth.Hash("two")
	cases := []struct {
		name     string
		initial  string // config before; "-" means no file
		edit     func(path string) error
		wantErr  string
		want     []string // substrings of the config after
		dontWant []string
	}{
		{name: "creating a token in a missing file creates the file",
			initial: "-",
			edit:    func(p string) error { return server.AddToken(p, auth.Token{Name: "a", Hash: h1, Scope: "read"}) },
			want:    []string{"auth:", "tokens:", "name: a", "hash: " + h1, "scope: read"}},
		{name: "creating a token keeps the other settings and their comments",
			initial: "# my vault\nvault: /v # where it is\ntrash: .trash\n",
			edit: func(p string) error {
				return server.AddToken(p, auth.Token{Name: "a", Hash: h1, Scope: "write", From: []string{"10.0.0.0/8"}})
			},
			want: []string{"# my vault", "vault: /v # where it is", "trash: .trash", "scope: write", "from: [10.0.0.0/8]"}},
		{name: "a second token is appended after the first",
			initial: "vault: /v\nauth:\n  tokens:\n    - name: a\n      hash: " + h1 + "\n",
			edit:    func(p string) error { return server.AddToken(p, auth.Token{Name: "b", Hash: h2, Scope: "read"}) },
			want:    []string{"name: a", "name: b"}},
		{name: "an empty auth section is filled in",
			initial: "vault: /v\nauth:\n",
			edit:    func(p string) error { return server.AddToken(p, auth.Token{Name: "a", Hash: h1, Scope: "read"}) },
			want:    []string{"name: a"}},
		{name: "a token name that exists is refused",
			initial: "auth:\n  tokens:\n    - name: a\n      hash: " + h1 + "\n",
			edit:    func(p string) error { return server.AddToken(p, auth.Token{Name: "a", Hash: h2, Scope: "read"}) },
			wantErr: "already exists"},
		{name: "a token that would make the config invalid is refused and the file is unchanged",
			initial: "vault: /v\n",
			edit:    func(p string) error { return server.AddToken(p, auth.Token{Name: "a", Hash: "plain", Scope: "read"}) },
			wantErr: "would not load", dontWant: []string{"plain"}},
		{name: "revoking removes only that token",
			initial: "auth:\n  tokens:\n    - name: a\n      hash: " + h1 + "\n    - name: b\n      hash: " + h2 + "\n",
			edit:    func(p string) error { return server.RemoveToken(p, "a") },
			want:    []string{"name: b"}, dontWant: []string{"name: a", h1}},
		{name: "revoking an unknown token is an error",
			initial: "auth:\n  tokens:\n    - name: a\n      hash: " + h1 + "\n",
			edit:    func(p string) error { return server.RemoveToken(p, "zzz") },
			wantErr: `no token named "zzz"`, want: []string{"name: a"}},
		{name: "revoking in a config without tokens is an error",
			initial: "vault: /v\n",
			edit:    func(p string) error { return server.RemoveToken(p, "a") },
			wantErr: "no token named"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "vaultmcp.yaml")
			if c.initial != "-" {
				if err := os.WriteFile(p, []byte(c.initial), 0o640); err != nil {
					t.Fatal(err)
				}
			}
			err := c.edit(p)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("want error with %q, got %v", c.wantErr, err)
			}
			data, _ := os.ReadFile(p)
			for _, w := range c.want {
				if !strings.Contains(string(data), w) {
					t.Errorf("config lacks %q:\n%s", w, data)
				}
			}
			for _, w := range c.dontWant {
				if strings.Contains(string(data), w) {
					t.Errorf("config has %q:\n%s", w, data)
				}
			}
			if c.initial != "-" && err == nil {
				if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
					t.Errorf("mode %v, want the file's own 0640", st.Mode().Perm())
				}
			}
			if _, err := server.LoadConfig(p); c.initial != "-" && err != nil {
				t.Errorf("config does not load after the edit: %v", err)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(p), ".vaultmcp-config-*")); len(leftovers) > 0 {
				t.Errorf("temporary files left: %v", leftovers)
			}
		})
	}
}

func TestHTTPAuditLogReadOnly(t *testing.T) {
	v := startHTTP(t, func(c *server.Config) { c.ReadOnly = true })
	cases := []struct {
		name     string
		token    *string
		body     string
		want     []string // substrings of the audit log after the call
		dontWant []string
	}{
		{name: "a read on a read-only server is logged with the token name, the tool and the path, without content or token",
			token:    &v.read,
			body:     `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"path":"Projects/Alpha.md"}}}`,
			want:     []string{`"client":"reader","tool":"read","outcome":"ok","path":"Projects/Alpha.md","resolved":"Projects/Alpha.md"`},
			dontWant: []string{"Встреча", v.read, auth.Hash(v.read)}},
		{name: "a search by a write token on a read-only server is logged with its query",
			token:    &v.write,
			body:     `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search","arguments":{"text":"ёлка"}}}`,
			want:     []string{`"client":"writer","tool":"search","outcome":"ok","text":"ёлка","matched":1`},
			dontWant: []string{"на складе", v.write}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if r := post(t, v.url, *c.token, c.body, nil); r.status != 200 {
				t.Fatalf("status %d: %s", r.status, r.body)
			}
			log := v.log.String()
			for _, w := range c.want {
				if !strings.Contains(log, w) {
					t.Errorf("audit log lacks %s:\n%s", w, log)
				}
			}
			for _, w := range c.dontWant {
				if strings.Contains(log, w) {
					t.Errorf("audit log has %q:\n%s", w, log)
				}
			}
		})
	}
}
