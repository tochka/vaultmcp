// Package auth checks the bearer tokens of the HTTP mode: one token per
// client, stored only as a sha256 hash, each with a scope and an optional
// list of networks it is accepted from.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// Prefix starts every token, so that a leaked one is easy to find in logs
// and repositories.
const Prefix = "vmcp_"

// Scopes a token can have.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
)

// Token is one client's token as the config file holds it.
type Token struct {
	Name  string   `yaml:"name"`
	Hash  string   `yaml:"hash"`           // sha256:<64 hex digits>
	Scope string   `yaml:"scope"`          // read | write; empty means read
	From  []string `yaml:"from,omitempty"` // networks (CIDR) or addresses; empty means any
	// WritePaths: folders (vault paths) a write token may change; empty
	// means the whole vault.
	WritePaths []string `yaml:"write_paths,omitempty"`
}

// Client is a verified token.
type Client struct {
	Name       string
	Write      bool
	WritePaths []string // folders it may change; nil: anywhere
}

// NewToken returns a new random token (256 bits) and its hash for the config.
func NewToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = Prefix + base64.RawURLEncoding.EncodeToString(b)
	return token, Hash(token), nil
}

// Hash returns the config form of a token's hash.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidName reports whether name can name a token: it shows up in logs,
// so it is kept to letters, digits, '.', '_' and '-'.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("token name %q: use 1-64 letters, digits, '.', '_' or '-', starting with a letter or digit", name)
	}
	return nil
}

// ParseNetworks parses a from list: CIDR networks or single addresses.
func ParseNetworks(from []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range from {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not a network (203.0.113.0/24) or an address", s)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

type entry struct {
	name       string
	hash       [sha256.Size]byte
	write      bool
	from       []netip.Prefix
	writePaths []string
}

// cleanFolder checks a write_paths entry: a folder path from the vault
// root, such as Inbox or Projects/Active. A trailing slash is dropped.
func cleanFolder(p string) (string, error) {
	f := strings.TrimSuffix(p, "/")
	switch {
	case f == "":
		return "", fmt.Errorf("%q: give a folder from the vault root, like Inbox; leave write_paths out to allow the whole vault", p)
	case strings.HasPrefix(f, "/") || strings.ContainsAny(f, "\\\x00"):
		return "", fmt.Errorf("%q: give a folder from the vault root with / between folders, like Projects/Active", p)
	}
	for _, part := range strings.Split(f, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("%q: no empty, \".\" or \"..\" parts allowed", p)
		}
	}
	return f, nil
}

// Set is a validated list of tokens.
type Set struct {
	entries []entry
}

// NewSet validates tokens: unique names, well-formed hashes, known scopes
// and parseable networks.
func NewSet(tokens []Token) (*Set, error) {
	s := &Set{}
	names := map[string]bool{}
	hashes := map[string]bool{}
	for i, t := range tokens {
		if err := ValidName(t.Name); err != nil {
			return nil, fmt.Errorf("auth.tokens[%d]: %w", i, err)
		}
		if names[t.Name] {
			return nil, fmt.Errorf("auth.tokens: name %q is used twice", t.Name)
		}
		names[t.Name] = true
		e := entry{name: t.Name}
		hexHash, ok := strings.CutPrefix(t.Hash, "sha256:")
		raw, err := hex.DecodeString(hexHash)
		if !ok || err != nil || len(raw) != sha256.Size {
			return nil, fmt.Errorf("auth.tokens %q: hash must be sha256:<64 hex digits>, as `vaultmcp token create` prints it", t.Name)
		}
		if hashes[strings.ToLower(hexHash)] {
			return nil, fmt.Errorf("auth.tokens %q: the same hash is used by another token", t.Name)
		}
		hashes[strings.ToLower(hexHash)] = true
		copy(e.hash[:], raw)
		switch t.Scope {
		case "", ScopeRead:
		case ScopeWrite:
			e.write = true
		default:
			return nil, fmt.Errorf("auth.tokens %q: scope must be read or write, not %q", t.Name, t.Scope)
		}
		if e.from, err = ParseNetworks(t.From); err != nil {
			return nil, fmt.Errorf("auth.tokens %q: from: %w", t.Name, err)
		}
		if len(t.WritePaths) > 0 && !e.write {
			return nil, fmt.Errorf("auth.tokens %q: write_paths needs scope write", t.Name)
		}
		for _, p := range t.WritePaths {
			f, err := cleanFolder(p)
			if err != nil {
				return nil, fmt.Errorf("auth.tokens %q: write_paths: %w", t.Name, err)
			}
			e.writePaths = append(e.writePaths, f)
		}
		s.entries = append(s.entries, e)
	}
	return s, nil
}

// Client returns the token called name.
func (s *Set) Client(name string) (Client, bool) {
	for _, e := range s.entries {
		if e.name == name {
			return Client{Name: e.name, Write: e.write, WritePaths: e.writePaths}, true
		}
	}
	return Client{}, false
}

// Len is the number of tokens.
func (s *Set) Len() int { return len(s.entries) }

// Errors of Verify. Callers answer both with the same 401, so that a caller
// cannot tell a wrong token from a right token used from the wrong network.
var (
	ErrUnknown     = errors.New("unknown token")
	ErrWrongSource = errors.New("token not accepted from this address")
)

// Verify finds the token and checks that ip may use it. Every hash is
// compared in constant time, so timing does not tell how close a guess was.
func (s *Set) Verify(token string, ip netip.Addr) (Client, error) {
	sum := sha256.Sum256([]byte(token))
	found := -1
	for i := range s.entries {
		if subtle.ConstantTimeCompare(sum[:], s.entries[i].hash[:]) == 1 {
			found = i
		}
	}
	if found < 0 {
		return Client{}, ErrUnknown
	}
	e := s.entries[found]
	c := Client{Name: e.name, Write: e.write, WritePaths: e.writePaths}
	if len(e.from) == 0 {
		return c, nil
	}
	ip = ip.Unmap()
	for _, p := range e.from {
		if p.Contains(ip) {
			return c, nil
		}
	}
	return c, ErrWrongSource
}
