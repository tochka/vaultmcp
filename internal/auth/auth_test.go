package auth

import (
	"errors"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestNewToken(t *testing.T) {
	a, ha, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := NewToken()
	if !strings.HasPrefix(a, Prefix) || len(a) != len(Prefix)+43 {
		t.Errorf("token %q: want vmcp_ and 43 base64url characters (256 bits)", a)
	}
	if a == b {
		t.Error("two tokens are equal")
	}
	if ha != Hash(a) || !strings.HasPrefix(ha, "sha256:") || len(ha) != 7+64 {
		t.Errorf("hash %q does not match Hash(token)", ha)
	}
}

func TestNewSet(t *testing.T) {
	h1, h2 := Hash("one"), Hash("two")
	cases := []struct {
		name    string
		tokens  []Token
		wantErr string // empty: the set is valid
	}{
		{"an empty list is valid and accepts no token", nil, ""},
		{"read, write and default scopes with networks are valid", []Token{
			{Name: "a", Hash: h1, Scope: "read", From: []string{"160.79.104.0/21", "2001:db8::/32"}},
			{Name: "b.c_d-1", Hash: h2, Scope: "write", From: []string{"203.0.113.7"}},
		}, ""},
		{"an empty name is refused", []Token{{Hash: h1}}, "token name"},
		{"a name with a space is refused, since names go into logs", []Token{{Name: "my laptop", Hash: h1}}, "token name"},
		{"two tokens with one name are refused", []Token{{Name: "a", Hash: h1}, {Name: "a", Hash: h2}}, "used twice"},
		{"two tokens with one hash are refused", []Token{{Name: "a", Hash: h1}, {Name: "b", Hash: h1}}, "same hash"},
		{"a hash without the sha256: prefix is refused", []Token{{Name: "a", Hash: strings.TrimPrefix(h1, "sha256:")}}, "sha256:<64 hex digits>"},
		{"a short hash is refused", []Token{{Name: "a", Hash: "sha256:abcd"}}, "sha256:<64 hex digits>"},
		{"the token itself in place of its hash is refused", []Token{{Name: "a", Hash: "vmcp_abc"}}, "sha256:<64 hex digits>"},
		{"an unknown scope is refused", []Token{{Name: "a", Hash: h1, Scope: "admin"}}, "scope must be read or write"},
		{"a malformed network is refused", []Token{{Name: "a", Hash: h1, From: []string{"10.0.0.0/33"}}}, "from"},
		{"a host name in from is refused", []Token{{Name: "a", Hash: h1, From: []string{"example.com"}}}, "from"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewSet(c.tokens)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("want error with %q, got %v", c.wantErr, err)
			}
		})
	}
}

func TestVerify(t *testing.T) {
	set, err := NewSet([]Token{
		{Name: "anywhere", Hash: Hash("t-any"), Scope: "read"},
		{Name: "writer", Hash: Hash("t-write"), Scope: "write", From: []string{"160.79.104.0/21", "2001:db8::/32"}},
		{Name: "default-scope", Hash: Hash("t-default")},
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name      string
		token, ip string
		want      Client
		wantErr   error
	}{
		{"a token without from is accepted from any address", "t-any", "198.51.100.1", Client{Name: "anywhere"}, nil},
		{"a write token inside its network is accepted with write", "t-write", "160.79.105.9", Client{Name: "writer", Write: true}, nil},
		{"an IPv6 address inside an IPv6 network is accepted", "t-write", "2001:db8::5", Client{Name: "writer", Write: true}, nil},
		{"an IPv4-mapped IPv6 address matches its IPv4 network", "t-write", "::ffff:160.79.104.1", Client{Name: "writer", Write: true}, nil},
		{"a token used outside its networks is refused but named for the log", "t-write", "198.51.100.1", Client{Name: "writer", Write: true}, ErrWrongSource},
		{"a token without scope is read-only", "t-default", "198.51.100.1", Client{Name: "default-scope"}, nil},
		{"an unknown token is refused", "t-other", "198.51.100.1", Client{}, ErrUnknown},
		{"the hash itself is not a token", Hash("t-any"), "198.51.100.1", Client{}, ErrUnknown},
		{"an empty token is refused", "", "198.51.100.1", Client{}, ErrUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := set.Verify(c.token, netip.MustParseAddr(c.ip))
			if !errors.Is(err, c.wantErr) || (c.wantErr == nil) != (err == nil) {
				t.Fatalf("error %v, want %v", err, c.wantErr)
			}
			if got != c.want {
				t.Errorf("client %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestClientIP(t *testing.T) {
	proxies, err := ParseNetworks([]string{"10.0.0.0/8", "::1"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		proxies Proxies
		remote  string
		xff     []string // X-Forwarded-For header values
		want    string   // empty: the address is refused
	}{
		{"without proxies the peer is the client", nil, "203.0.113.5:4000", nil, "203.0.113.5"},
		{"without proxies X-Forwarded-For is ignored", nil, "203.0.113.5:4000", []string{"160.79.104.1"}, "203.0.113.5"},
		{"a peer that is not a trusted proxy is the client, whatever it forwards", proxies, "203.0.113.5:4000", []string{"160.79.104.1"}, "203.0.113.5"},
		{"from a trusted proxy the forwarded address is the client", proxies, "10.0.0.2:4000", []string{"160.79.104.1"}, "160.79.104.1"},
		{"addresses a client prepends itself are ignored", proxies, "10.0.0.2:4000", []string{"160.79.104.1, 198.51.100.9"}, "198.51.100.9"},
		{"trusted proxies in the chain are skipped from the right", proxies, "10.0.0.2:4000", []string{"198.51.100.9, 10.0.0.7"}, "198.51.100.9"},
		{"several X-Forwarded-For headers are read as one list", proxies, "10.0.0.2:4000", []string{"160.79.104.1", "198.51.100.9"}, "198.51.100.9"},
		{"an IPv6 trusted proxy is recognised", proxies, "[::1]:4000", []string{"2001:db8::7"}, "2001:db8::7"},
		{"a trusted proxy without X-Forwarded-For is the client", proxies, "10.0.0.2:4000", nil, "10.0.0.2"},
		{"garbage in X-Forwarded-For from a proxy is refused", proxies, "10.0.0.2:4000", []string{"unknown"}, ""},
		{"an unparseable peer address is refused", proxies, "pipe", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/mcp", nil)
			r.RemoteAddr = c.remote
			for _, v := range c.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			got, ok := c.proxies.ClientIP(r)
			if c.want == "" {
				if ok {
					t.Fatalf("got %v, want refusal", got)
				}
				return
			}
			if !ok || got != netip.MustParseAddr(c.want) {
				t.Fatalf("got %v (ok %v), want %s", got, ok, c.want)
			}
		})
	}
}

func TestLimiter(t *testing.T) {
	a, b := netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("198.51.100.2")
	cases := []struct {
		name   string
		fails  int           // failures from a
		after  time.Duration // time passed after them
		blockA bool
	}{
		{"fewer failures than the limit do not block", 2, 0, false},
		{"reaching the limit blocks the address", 3, 0, true},
		{"the block lasts while the window is open", 3, 59 * time.Second, true},
		{"the block ends when the window passes", 3, time.Minute, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now := time.Unix(1_000_000, 0)
			l := NewLimiter(3, time.Minute)
			l.now = func() time.Time { return now }
			for range c.fails {
				l.Fail(a)
			}
			now = now.Add(c.after)
			if got := l.Blocked(a); got != c.blockA {
				t.Errorf("blocked %v, want %v", got, c.blockA)
			}
			if l.Blocked(b) {
				t.Error("another address is blocked too")
			}
		})
	}
}
