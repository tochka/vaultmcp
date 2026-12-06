package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/auth"
)

// MCPPath is where the HTTP mode serves MCP.
const MCPPath = "/mcp"

// maxBody caps a request: the largest is a write with a whole note.
const maxBody = 16 << 20

// HTTPHandler serves MCP over Streamable HTTP behind the token check.
// Read tokens get a server without the write tools; so does every token
// when the config is read-only.
//
// The transport is stateless with plain JSON responses: no session state
// to hijack or lose on restart, no long-lived streams, so ordinary timeouts
// and proxies work. The server sends nothing unprompted, so it loses nothing.
func (s *Server) HTTPHandler(version string, tokens func() (*auth.Set, error), logger *slog.Logger) (http.Handler, error) {
	proxies, err := auth.ParseNetworks(s.cfg.HTTP.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("http.trusted_proxies: %w", err)
	}
	read := s.mcpServer(version, false)
	write := read
	if !s.cfg.ReadOnly {
		write = s.mcpServer(version, true)
	}
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		// Never nil behind the middleware; nil gets the read server anyway.
		if info := sdkauth.TokenInfoFromContext(r.Context()); info != nil && auth.HasWrite(info) {
			return write
		}
		return read
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// DNS rebinding protection rejects localhost requests whose Host is
		// not localhost, which is every request from a reverse proxy on the
		// same host. A browser tricked by rebinding has no token, and every
		// request here needs one, so the check adds nothing.
		DisableLocalhostProtection: true,
	})
	mux := http.NewServeMux()
	mux.Handle(MCPPath, h)
	m := &auth.Middleware{Tokens: tokens, Proxies: proxies, Limiter: auth.NewLimiter(20, 10*time.Minute), Log: logger}
	return http.MaxBytesHandler(m.Wrap(mux), maxBody), nil
}

// TokenFile serves the tokens of a config file and re-reads it when it
// changes (checked at most once a second), so that a token created or
// revoked with the CLI takes effect without a restart. If the file becomes
// invalid, every request is refused until it is fixed: a broken edit must
// not leave a revoked token working.
type TokenFile struct {
	path string
	now  func() time.Time

	mu      sync.Mutex
	checked time.Time
	mtime   time.Time
	size    int64
	set     *auth.Set
	err     error
}

// NewTokenFile loads the tokens of the config at path.
func NewTokenFile(path string) (*TokenFile, error) {
	t := &TokenFile{path: path, now: time.Now}
	if _, err := t.Get(); err != nil {
		return nil, err
	}
	return t, nil
}

// Get returns the current tokens.
func (t *TokenFile) Get() (*auth.Set, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.set != nil || t.err != nil {
		if now.Sub(t.checked) < time.Second {
			return t.set, t.err
		}
	}
	t.checked = now
	st, err := os.Stat(t.path)
	if err != nil {
		t.set, t.err = nil, err
		return nil, err
	}
	if (t.set != nil || t.err != nil) && st.ModTime().Equal(t.mtime) && st.Size() == t.size {
		return t.set, t.err
	}
	t.mtime, t.size = st.ModTime(), st.Size()
	cfg, err := LoadConfig(t.path)
	if err != nil {
		t.set, t.err = nil, err
		return nil, err
	}
	t.set, t.err = auth.NewSet(cfg.Auth.Tokens)
	return t.set, t.err
}
