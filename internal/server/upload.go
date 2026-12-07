package server

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/tochka/vaultmcp/internal/auth"
	"github.com/tochka/vaultmcp/internal/vault"
)

const (
	// UploadPath is where the HTTP mode takes the files of write's upload.
	UploadPath = "/upload/"
	uploadTTL  = 10 * time.Minute
	// maxPendingUploads caps the URLs one client may hold at a time.
	maxPendingUploads = 20
	// baseURLHeader carries the server's public address from the HTTP
	// handler to the write tool, which sees only the request headers.
	baseURLHeader = "X-Vaultmcp-Base-Url"
)

// uploads are the upload URLs write handed out and not yet used. Each is a
// secret, valid once and for uploadTTL, for one path: like the upload URLs of
// the Figma and Miro MCP servers, it lets an agent send a file with curl
// instead of writing it out in base64 in a tool call, which a model would
// have to generate token by token.
type uploads struct {
	mu sync.Mutex
	by map[string]*upload
}

type upload struct {
	client  string // the token that asked for it
	path    string
	etag    string // "" for a new file
	expires time.Time
}

func (u *uploads) offer(c caller, p, etag string, now time.Time) (string, error) {
	if c.base == "" {
		return "", errors.New("upload works only with the remote (HTTP) server: pass the file in base64 with encoding base64")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.by == nil {
		u.by = map[string]*upload{}
	}
	pending := 0
	for id, up := range u.by {
		if now.After(up.expires) {
			delete(u.by, id)
		} else if up.client == c.name {
			pending++
		}
	}
	if pending >= maxPendingUploads {
		return "", fmt.Errorf("%d upload URLs are already waiting: use them or wait until they expire", pending)
	}
	id := rand.Text()
	u.by[id] = &upload{client: c.name, path: p, etag: etag, expires: now.Add(uploadTTL)}
	url := strings.TrimSuffix(c.base, "/") + UploadPath + id
	return fmt.Sprintf("Send the file within %d minutes, once, with:\ncurl -sS -T <local file> %s\n"+
		"The answer is the result of the write (path, type, size, etag). The bytes must be a %s; at most %s.",
		int(uploadTTL.Minutes()), url, binaryTypes[strings.ToLower(path.Ext(p))], humanSize(vault.MaxWriteSize)), nil
}

// take removes the upload id and returns it if it has not expired.
func (u *uploads) take(id string, now time.Time) *upload {
	u.mu.Lock()
	defer u.mu.Unlock()
	up := u.by[id]
	delete(u.by, id)
	if up == nil || now.After(up.expires) {
		return nil
	}
	return up
}

// uploadHandler takes the files of upload URLs. It is not behind the token
// check: the URL is the secret. The token that asked for it must still
// exist with the write scope, and every check of write is made again
// against the vault and the config as they are now.
func (s *Server) uploadHandler(tokens func() (*auth.Set, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut && r.Method != http.MethodPost {
			w.Header().Set("Allow", "PUT, POST")
			http.Error(w, "send the file with PUT (curl -T file URL)", http.StatusMethodNotAllowed)
			return
		}
		up := s.uploads.take(strings.TrimPrefix(r.URL.Path, UploadPath), s.now())
		if up == nil {
			http.Error(w, "unknown or expired upload URL: call write with upload again", http.StatusNotFound)
			return
		}
		status, text, err := s.receive(up, r.Body, tokens)
		if err != nil {
			s.log.refused(up.client, "write", err)
			http.Error(w, err.Error(), status)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, text)
	})
}

func (s *Server) receive(up *upload, body io.Reader, tokens func() (*auth.Set, error)) (int, string, error) {
	set, err := tokens()
	if err != nil {
		return http.StatusServiceUnavailable, "", errors.New("server misconfigured")
	}
	tok, ok := set.Client(up.client)
	if !ok || !tok.Write || s.state().cfg.ReadOnly {
		return http.StatusForbidden, "", errors.New("this token may no longer write")
	}
	data, err := io.ReadAll(io.LimitReader(body, vault.MaxWriteSize+1))
	if err != nil {
		return http.StatusBadRequest, "", fmt.Errorf("reading the file: %v", err)
	}
	ext := strings.ToLower(path.Ext(up.path))
	if err := checkBinary(ext, data); err != nil {
		return http.StatusUnprocessableEntity, "", fmt.Errorf("%s: %w; nothing written", up.path, err)
	}

	s.wmu.Lock()
	defer s.wmu.Unlock()
	c := caller{name: tok.Name, writePaths: tok.WritePaths}
	if err := s.writable(c, up.path); err != nil {
		return http.StatusForbidden, "", err
	}
	cur, exists, err := s.ix.ReadCurrent(up.path)
	if err != nil {
		return http.StatusInternalServerError, "", err
	}
	if exists && up.etag == "" {
		return http.StatusConflict, "", fmt.Errorf("%s was created meanwhile: read it and ask for a new upload URL with its etag", up.path)
	}
	if err := checkWriteETag(up.path, up.etag, cur, exists); err != nil {
		return http.StatusConflict, "", err
	}
	if err := s.checkVolume(c.name, !exists, len(data)); err != nil {
		return http.StatusTooManyRequests, "", err
	}
	text, err := s.store(c, up.path, cur, exists, data, binaryTypes[ext], "upload "+binaryTypes[ext])
	if err != nil {
		return http.StatusInternalServerError, "", err
	}
	return http.StatusOK, text, nil
}
