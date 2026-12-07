package server_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tochka/vaultmcp/internal/auth"
	"github.com/tochka/vaultmcp/internal/server"
)

// fileBytes checks the bytes of a file on disk.
func fileBytes(p string, want []byte) func(*testing.T, string, string) {
	return func(t *testing.T, dir, _ string) {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s: %d bytes (err %v), want the %d bytes sent", p, len(got), err, len(want))
		}
	}
}

func TestWriteBinary(t *testing.T) {
	cs, dir := connectVault(t)
	png := pngImage(t, 30, 20, false)
	png2 := pngImage(t, 10, 10, true)
	pdf := testdata(t, "text.pdf")
	b64 := base64.StdEncoding.EncodeToString
	runSteps(t, cs, dir, []step{
		{name: "a PNG sent in base64 is created with its bytes, type, size and etag",
			tool: "write", args: map[string]any{"path": "Files/Shot.png", "content": b64(png), "encoding": "base64"},
			want: []string{"Created Files/Shot.png · image/png · ", " · etag "}, check: fileBytes("Files/Shot.png", png)},
		{name: "read of the image returns its etag",
			tool: "read", args: map[string]any{"path": "Files/Shot.png"}, want: []string{"Files/Shot.png · image/png · ", " · etag "}},
		{name: "overwriting the image with the etag from read succeeds",
			tool: "write", args: map[string]any{"path": "Files/Shot.png", "content": b64(png2), "encoding": "base64", "etag": "$etag"},
			want: []string{"Updated Files/Shot.png"}, check: fileBytes("Files/Shot.png", png2)},
		{name: "overwriting the image without an etag is refused",
			tool: "write", args: map[string]any{"path": "Files/Shot.png", "content": b64(png), "encoding": "base64"},
			wantErr: "already exists", check: fileBytes("Files/Shot.png", png2)},
		{name: "a data URL is accepted: its prefix is not written",
			tool: "write", args: map[string]any{"path": "Files/Data.png", "content": "data:image/png;base64," + b64(png), "encoding": "base64"},
			check: fileBytes("Files/Data.png", png)},
		{name: "base64 split over lines, as base64 tools print it, is accepted",
			tool: "write", args: map[string]any{"path": "Files/Lines.pdf", "content": wrapLines(b64(pdf), 76), "encoding": "base64"},
			want: []string{"Created Files/Lines.pdf · application/pdf"}, check: fileBytes("Files/Lines.pdf", pdf)},
		{name: "the extension may be in capitals",
			tool: "write", args: map[string]any{"path": "Files/Upper.PNG", "content": b64(png), "encoding": "base64"},
			want: []string{"Created Files/Upper.PNG · image/png"}},
		{name: "text sent to an image name is refused with a pointer to base64",
			tool: "write", args: map[string]any{"path": "Files/Text.png", "content": "hello"},
			wantErr: "pass their bytes in base64", check: present(map[string]bool{"Files/Text.png": false})},
		{name: "base64 for a note is refused: notes are text",
			tool: "write", args: map[string]any{"path": "Files/Note.md", "content": b64([]byte("# hi\n")), "encoding": "base64"},
			wantErr: "not .md files", check: present(map[string]bool{"Files/Note.md": false})},
		{name: "base64 for a file type other than images and PDFs is refused",
			tool: "write", args: map[string]any{"path": "Files/run.exe", "content": b64([]byte("MZ")), "encoding": "base64"},
			wantErr: "for images", check: present(map[string]bool{"Files/run.exe": false})},
		{name: "bytes that are not of the extension's type are refused",
			tool: "write", args: map[string]any{"path": "Files/Fake.png", "content": b64([]byte("<html><script>x</script></html>")), "encoding": "base64"},
			wantErr: "the content is text/html", check: present(map[string]bool{"Files/Fake.png": false})},
		{name: "a PNG under a JPEG name is refused",
			tool: "write", args: map[string]any{"path": "Files/Photo.jpg", "content": b64(png), "encoding": "base64"},
			wantErr: "the content is image/png, not image/jpeg", check: present(map[string]bool{"Files/Photo.jpg": false})},
		{name: "a truncated image is refused",
			tool: "write", args: map[string]any{"path": "Files/Cut.png", "content": b64(png[:20]), "encoding": "base64"},
			wantErr: "not a valid image/png", check: present(map[string]bool{"Files/Cut.png": false})},
		{name: "content that is not base64 is refused",
			tool: "write", args: map[string]any{"path": "Files/Bad.png", "content": "not base64!", "encoding": "base64"},
			wantErr: "not valid base64"},
		{name: "empty content is refused",
			tool: "write", args: map[string]any{"path": "Files/Empty.png", "content": "", "encoding": "base64"},
			wantErr: "empty"},
		{name: "an unknown encoding is refused",
			tool: "write", args: map[string]any{"path": "Files/X.png", "content": "x", "encoding": "hex"},
			wantErr: `unknown encoding "hex"`},
		{name: "a file over the size limit is refused",
			tool: "write", args: map[string]any{"path": "Files/Huge.pdf", "content": b64(append(append([]byte{}, pdf...), make([]byte, 4<<20)...)), "encoding": "base64"},
			wantErr: "the limit is 4.0 MB", check: present(map[string]bool{"Files/Huge.pdf": false})},
		{name: "upload is refused over stdio with a pointer to base64",
			tool: "write", args: map[string]any{"path": "Files/Up.png", "upload": true}, wantErr: "pass the file in base64"},
		{name: "upload with content is refused",
			tool: "write", args: map[string]any{"path": "Files/Up.png", "upload": true, "content": b64(png)}, wantErr: "upload takes no content"},
		{name: "upload of a note is refused",
			tool: "write", args: map[string]any{"path": "Files/Up.md", "upload": true}, wantErr: "upload is for images"},
	})
}

func wrapLines(s string, n int) string {
	var b strings.Builder
	for len(s) > n {
		b.WriteString(s[:n] + "\n")
		s = s[n:]
	}
	return b.String() + s + "\n"
}

var uploadURLRe = regexp.MustCompile(`https?://[^\s"\\]+/upload/[A-Z2-7]+`)

func TestHTTPUpload(t *testing.T) {
	v := startHTTP(t)
	inboxToken, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddToken(v.config, auth.Token{Name: "inbox-only", Hash: hash, Scope: "write", WritePaths: []string{"Inbox"}}); err != nil {
		t.Fatal(err)
	}
	doomed, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddToken(v.config, auth.Token{Name: "doomed", Hash: hash, Scope: "write"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // the config is re-read at most once a second
	png := pngImage(t, 30, 20, false)

	write := func(t *testing.T, token string, args map[string]any, header map[string]string) string {
		t.Helper()
		a, _ := json.Marshal(args)
		r := post(t, v.url, token, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"write","arguments":`+string(a)+`}}`, header)
		if r.status != 200 {
			t.Fatalf("write: status %d: %s", r.status, r.body)
		}
		return r.body
	}
	offer := func(t *testing.T, token, p string, header map[string]string) string {
		t.Helper()
		body := write(t, token, map[string]any{"path": p, "upload": true}, header)
		u := uploadURLRe.FindString(body)
		if u == "" {
			t.Fatalf("no upload URL in:\n%s", body)
		}
		return u
	}
	send := func(t *testing.T, method, url string, data []byte) rawResponse {
		t.Helper()
		// The URL names the client's own view of the server; the test
		// server is at v.url.
		url = strings.TrimSuffix(v.url, server.MCPPath) + url[strings.Index(url, server.UploadPath):]
		req, err := http.NewRequest(method, url, strings.NewReader(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return rawResponse{resp.StatusCode, resp.Header, string(b)}
	}

	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a file sent to the upload URL is written and the answer is the write's result", func(t *testing.T) {
			r := send(t, http.MethodPut, offer(t, v.write, "Inbox/Shot.png", nil), png)
			if r.status != 200 || !strings.Contains(r.body, "Created Inbox/Shot.png · image/png") {
				t.Fatalf("status %d: %s", r.status, r.body)
			}
			fileBytes("Inbox/Shot.png", png)(t, v.dir, "")
		}},
		{"an upload URL works once", func(t *testing.T) {
			u := offer(t, v.write, "Inbox/Once.png", nil)
			send(t, http.MethodPut, u, png)
			if r := send(t, http.MethodPut, u, png); r.status != 404 {
				t.Fatalf("second upload: status %d, want 404: %s", r.status, r.body)
			}
		}},
		{"a GET does not use up the URL", func(t *testing.T) {
			u := offer(t, v.write, "Inbox/Get.png", nil)
			if r := send(t, http.MethodGet, u, nil); r.status != 405 {
				t.Fatalf("GET: status %d, want 405", r.status)
			}
			if r := send(t, http.MethodPut, u, png); r.status != 200 {
				t.Fatalf("PUT after GET: status %d: %s", r.status, r.body)
			}
		}},
		{"bytes of the wrong type are refused and nothing is written", func(t *testing.T) {
			r := send(t, http.MethodPut, offer(t, v.write, "Inbox/Fake.png", nil), []byte("#!/bin/sh\necho hi\n"))
			if r.status != 422 || !strings.Contains(r.body, "the content is text/plain") {
				t.Fatalf("status %d, want 422: %s", r.status, r.body)
			}
			present(map[string]bool{"Inbox/Fake.png": false})(t, v.dir, "")
		}},
		{"a URL for an existing file needs its etag", func(t *testing.T) {
			if body := write(t, v.write, map[string]any{"path": "Inbox/Shot.png", "upload": true}, nil); !strings.Contains(body, "already exists") {
				t.Fatalf("want already exists:\n%s", body)
			}
		}},
		{"a file created after the URL was given is not overwritten", func(t *testing.T) {
			u := offer(t, v.write, "Inbox/Race.png", nil)
			write(t, v.write, map[string]any{"path": "Inbox/Race.png", "content": base64.StdEncoding.EncodeToString(png), "encoding": "base64"}, nil)
			if r := send(t, http.MethodPut, u, pngImage(t, 5, 5, false)); r.status != 409 {
				t.Fatalf("status %d, want 409: %s", r.status, r.body)
			}
			fileBytes("Inbox/Race.png", png)(t, v.dir, "")
		}},
		{"a token limited to Inbox gets no URL for another folder", func(t *testing.T) {
			if body := write(t, inboxToken, map[string]any{"path": "Projects/Shot.png", "upload": true}, nil); !strings.Contains(body, "outside the folders") || uploadURLRe.MatchString(body) {
				t.Fatalf("want a refusal without URL:\n%s", body)
			}
		}},
		{"a token revoked after it got the URL cannot use it", func(t *testing.T) {
			u := offer(t, doomed, "Inbox/Doomed.png", nil)
			if err := server.RemoveToken(v.config, "doomed"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(1100 * time.Millisecond)
			if r := send(t, http.MethodPut, u, png); r.status != 403 {
				t.Fatalf("status %d, want 403: %s", r.status, r.body)
			}
			present(map[string]bool{"Inbox/Doomed.png": false})(t, v.dir, "")
		}},
		{"the URL follows the proxy's forwarded host and scheme", func(t *testing.T) {
			u := offer(t, v.write, "Inbox/Proxied.png", map[string]string{"X-Forwarded-Host": "vault.example.com", "X-Forwarded-Proto": "https"})
			if !strings.HasPrefix(u, "https://vault.example.com/upload/") {
				t.Fatalf("URL %s", u)
			}
		}},
		{"a client cannot set the base URL header itself", func(t *testing.T) {
			u := offer(t, v.write, "Inbox/Spoof.png", map[string]string{"X-Vaultmcp-Base-Url": "https://evil.example"})
			if strings.Contains(u, "evil") {
				t.Fatalf("URL %s", u)
			}
		}},
		{"the audit log names the token and marks the upload", func(t *testing.T) {
			if log := v.log.String(); !strings.Contains(log, `"client":"writer","tool":"write","outcome":"ok","path":"Inbox/Shot.png"`) ||
				!strings.Contains(log, `"note":"upload image/png"`) {
				t.Fatalf("audit log:\n%s", log)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, c.run)
	}
}

func TestHTTPUploadPublicURL(t *testing.T) {
	v := startHTTP(t, func(c *server.Config) { c.HTTP.PublicURL = "https://notes.example.org" })
	a, _ := json.Marshal(map[string]any{"path": "Inbox/A.png", "upload": true})
	r := post(t, v.url, v.write, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"write","arguments":`+string(a)+`}}`,
		map[string]string{"X-Forwarded-Host": "other.example"})
	if u := uploadURLRe.FindString(r.body); !strings.HasPrefix(u, "https://notes.example.org/upload/") {
		t.Fatalf("http.public_url should win over forwarded headers, got %q:\n%s", u, r.body)
	}
}
