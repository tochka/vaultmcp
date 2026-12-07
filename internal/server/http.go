package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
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
// The config, the instructions and the skills are re-read while it runs
// (see Server.Watch): each request is served by servers built for the
// current state.
//
// The transport is stateless with plain JSON responses: no session state
// to hijack or lose on restart, no long-lived streams, so ordinary timeouts
// and proxies work. The server sends nothing unprompted, so it loses nothing.
func (s *Server) HTTPHandler(version string, tokens func() (*auth.Set, error), logger *slog.Logger) (http.Handler, error) {
	limiter := auth.NewLimiter(20, 10*time.Minute) // kept across config reloads
	var (
		mu   sync.Mutex
		last *httpGen
	)
	// current returns the servers and the token check for the current
	// state, rebuilt when a config reload or a change in the vault (new
	// skill, new instructions file) changes it.
	current := func() (*httpGen, error) {
		st := s.state()
		mu.Lock()
		defer mu.Unlock()
		if last != nil && last.st == st {
			return last, nil
		}
		g, err := s.newHTTPGen(st, version, tokens, limiter, logger)
		if err != nil {
			if last != nil {
				logger.Error("config not applied", "error", err)
				return last, nil
			}
			return nil, err
		}
		last = g
		return g, nil
	}
	if _, err := current(); err != nil {
		return nil, err
	}
	return http.MaxBytesHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g, err := current()
		if err != nil { // only possible before the first build
			http.Error(w, "server misconfigured", http.StatusServiceUnavailable)
			return
		}
		g.handler.ServeHTTP(w, r)
	}), maxBody), nil
}

// httpGen is what the HTTP mode serves for one state of the server.
type httpGen struct {
	st      *state
	handler http.Handler
}

func (s *Server) newHTTPGen(st *state, version string, tokens func() (*auth.Set, error), limiter *auth.Limiter, logger *slog.Logger) (*httpGen, error) {
	proxies, err := auth.ParseNetworks(st.cfg.HTTP.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("http.trusted_proxies: %w", err)
	}
	read := s.mcpServer(st, version, false)
	write := read
	if !st.cfg.ReadOnly {
		write = s.mcpServer(st, version, true)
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
	m := &auth.Middleware{Tokens: tokens, Proxies: proxies, Limiter: limiter, Log: logger}
	checked := m.Wrap(h)
	mux := http.NewServeMux()
	mux.Handle(MCPPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Set here, over anything the client sent, for the write tool's
		// upload URLs: tool handlers see the headers but not the host.
		r.Header.Set(baseURLHeader, publicURL(st.cfg.HTTP.PublicURL, r))
		checked.ServeHTTP(w, r)
	}))
	mux.Handle(UploadPath, s.uploadHandler(tokens))
	return &httpGen{st: st, handler: mux}, nil
}

// publicURL is the address the client reached the server at: the
// configured one, or the one in the request. The forwarded headers are
// believed from anyone: they only shape the URL in that client's own
// answer.
func publicURL(configured string, r *http.Request) string {
	if configured != "" {
		return configured
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "http" || p == "https" {
		scheme = p
	}
	host := r.Host
	if h := r.Header.Get("X-Forwarded-Host"); h != "" {
		host, _, _ = strings.Cut(h, ",")
	}
	return scheme + "://" + strings.TrimSpace(host)
}
