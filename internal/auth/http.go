package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
)

// Proxies is the list of reverse proxies (such as Caddy) whose
// X-Forwarded-For header is believed.
type Proxies []netip.Prefix

// ClientIP is the address a request comes from. If it arrives from a
// trusted proxy, X-Forwarded-For is read from the right, skipping trusted
// proxies: the first other address is the client. Entries to its left were
// written by the client itself and are ignored, so a client cannot pretend
// to come from an allowed network.
func (p Proxies) ClientIP(r *http.Request) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	ip := ap.Addr().Unmap()
	if !p.trusted(ip) {
		return ip, true
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		h := strings.TrimSpace(hops[i])
		if h == "" {
			continue
		}
		a, err := netip.ParseAddr(h)
		if err != nil {
			return netip.Addr{}, false // a proxy wrote garbage: refuse rather than guess
		}
		ip = a.Unmap()
		if !p.trusted(ip) {
			return ip, true
		}
	}
	return ip, true // every hop is a trusted proxy: the request started there
}

func (p Proxies) trusted(ip netip.Addr) bool {
	for _, n := range p {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Limiter counts failed token checks per address within a window. Once an
// address has used up its failures, further wrong tokens from it get 429
// instead of a check; a valid token is still served. It saves resources and
// keeps logs readable; it does not protect a 256-bit token, which cannot be
// guessed anyway.
type Limiter struct {
	Max    int           // failures allowed per window
	Window time.Duration // how long failures are remembered
	now    func() time.Time

	mu    sync.Mutex
	fails map[netip.Addr]*failures
}

type failures struct {
	n     int
	since time.Time
}

// maxTracked bounds the memory a flood from many addresses can take.
const maxTracked = 10000

// NewLimiter allows max failures per address per window.
func NewLimiter(max int, window time.Duration) *Limiter {
	return &Limiter{Max: max, Window: window, now: time.Now, fails: map[netip.Addr]*failures{}}
}

// Blocked reports whether ip has used up its failures.
func (l *Limiter) Blocked(ip netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.fails[ip]
	if f == nil {
		return false
	}
	if l.now().Sub(f.since) >= l.Window {
		delete(l.fails, ip)
		return false
	}
	return f.n >= l.Max
}

// Fail counts a failed attempt from ip.
func (l *Limiter) Fail(ip netip.Addr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	f := l.fails[ip]
	if f == nil || now.Sub(f.since) >= l.Window {
		if len(l.fails) >= maxTracked {
			for a, g := range l.fails {
				if now.Sub(g.since) >= l.Window {
					delete(l.fails, a)
				}
			}
			if len(l.fails) >= maxTracked {
				return // still full of live entries: do not grow
			}
		}
		f = &failures{since: now}
		l.fails[ip] = f
	}
	f.n++
}

// Middleware checks the bearer token of every request before next sees it.
// Tokens is called on each request and returns the current token set (the
// config is re-read when it changes, so a revoked token stops working
// without a restart); an error refuses every request.
type Middleware struct {
	Tokens  func() (*Set, error)
	Proxies Proxies
	Limiter *Limiter
	Log     *slog.Logger
}

type requestKey struct{}

// verdict is the outcome of the token check, made before the SDK's
// middleware runs and handed to it through the request context.
type verdict struct {
	info *sdkauth.TokenInfo // nil: refused
}

// Wrap returns next behind the token check. A verified request carries the
// SDK's TokenInfo (CallToolRequest.Extra.TokenInfo in tool handlers): UserID
// is the token name, Scopes are read, plus write for write tokens.
//
// The token is checked first: a valid token from an allowed address is
// served whatever the failure count of that address. Only failed checks are
// counted, and only a failed check from an address over the limit gets 429.
// Anthropic's egress network is shared by every claude.ai user, so a
// limiter that ran first would let anyone lock out the real client by
// sending wrong tokens from there.
func (m *Middleware) Wrap(next http.Handler) http.Handler {
	// The SDK's middleware parses the header, answers 401 with
	// WWW-Authenticate and stores TokenInfo where the SDK reads it.
	checked := sdkauth.RequireBearerToken(m.verify, &sdkauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, ok := m.Proxies.ClientIP(r)
		if !ok {
			m.Log.Warn("refused", "reason", "unreadable client address", "remote", r.RemoteAddr)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		set, err := m.Tokens()
		if err != nil {
			m.Log.Error("refused: tokens unavailable", "error", err)
			http.Error(w, "server misconfigured", http.StatusServiceUnavailable)
			return
		}
		token, ok := bearer(r)
		if !ok {
			// A request without a token is a client discovering that it
			// needs one, not a failure. RFC 6750 §3: a 401 names the scheme;
			// the SDK's middleware adds the header only when it has
			// parameters to put in it.
			w.Header().Set("WWW-Authenticate", `Bearer realm="vaultmcp"`)
			checked.ServeHTTP(w, r)
			return
		}
		var v verdict
		c, err := set.Verify(token, ip)
		if err == nil {
			v.info = &sdkauth.TokenInfo{UserID: c.Name, Scopes: []string{ScopeRead}}
			if c.Write {
				v.info.Scopes = append(v.info.Scopes, ScopeWrite)
			}
			if len(c.WritePaths) > 0 {
				v.info.Extra = map[string]any{ExtraWritePaths: c.WritePaths}
			}
		} else {
			if m.Limiter != nil {
				if m.Limiter.Blocked(ip) {
					w.Header().Set("Retry-After", "60")
					http.Error(w, "too many failed attempts", http.StatusTooManyRequests)
					return
				}
				m.Limiter.Fail(ip)
			}
			// Never log the token itself. The client gets the same answer
			// either way, so it cannot tell a wrong token from a wrong network.
			m.Log.Warn("refused", "reason", err.Error(), "client", c.Name, "ip", ip.String())
		}
		checked.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestKey{}, v)))
	})
}

func bearer(r *http.Request) (string, bool) {
	f := strings.Fields(r.Header.Get("Authorization"))
	if len(f) != 2 || !strings.EqualFold(f[0], "bearer") {
		return "", false
	}
	return f[1], true
}

// verify hands the SDK's middleware the verdict Wrap reached. The SDK calls
// it only for requests that carry a bearer token, with the same header
// parsing as bearer.
func (m *Middleware) verify(ctx context.Context, _ string, _ *http.Request) (*sdkauth.TokenInfo, error) {
	v, ok := ctx.Value(requestKey{}).(verdict)
	if !ok {
		return nil, errors.New("token check without a verdict")
	}
	if v.info == nil {
		return nil, sdkauth.ErrInvalidToken
	}
	return v.info, nil
}

// ExtraWritePaths is the TokenInfo.Extra key holding a token's write_paths
// ([]string). Absent: the token may write anywhere its scope allows.
const ExtraWritePaths = "write_paths"

// WritePaths returns the folders info may change; nil means anywhere.
func WritePaths(info *sdkauth.TokenInfo) []string {
	if info == nil {
		return nil
	}
	p, _ := info.Extra[ExtraWritePaths].([]string)
	return p
}

// HasWrite reports whether info allows writes. No info (stdio) allows them:
// there the -read-only flag decides.
func HasWrite(info *sdkauth.TokenInfo) bool {
	return info == nil || slices.Contains(info.Scopes, ScopeWrite)
}
