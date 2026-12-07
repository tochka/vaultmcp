package server

import (
	"fmt"
	"strings"
	"sync"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/time/rate"
)

type caller struct {
	name       string
	writePaths []string // folders it may change; nil: anywhere
	base       string   // where the HTTP mode is reached, for upload URLs; "" over stdio
}

// inside reports whether p is dir or lies under it. Letter case is ignored,
// as on the file systems vaults usually live on (macOS, Windows), so that a
// different spelling cannot slip past a check.
func inside(p, dir string) bool {
	p, dir = strings.ToLower(norm.NFC.String(p)), strings.ToLower(norm.NFC.String(strings.Trim(dir, "/")))
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}

// protected tells why p must not be changed by a write tool, or "". The
// vault's instructions file and its skills are sent to every agent as
// instructions: a note edited there would be a prompt injection that
// persists for every later session. Every candidate instructions file is
// protected, not only the one found, since creating an earlier candidate
// would replace it.
func (s *Server) protected(p string) string {
	for _, f := range s.state().cfg.Instructions {
		if inside(p, f) {
			return "it is the vault's instructions file for agents"
		}
	}
	for _, d := range s.state().cfg.Skills {
		if strings.Trim(d, "/") != "" && inside(p, d) {
			return "it is in the skills folder " + strings.Trim(d, "/")
		}
	}
	return ""
}

func (s *Server) writable(c caller, p string) error {
	if why := s.protected(p); why != "" {
		return fmt.Errorf("%s cannot be changed through this server: %s; edit it by hand", p, why)
	}
	if !c.allowed(p) {
		return fmt.Errorf("%s is outside the folders this token may change (%s)", p, strings.Join(c.writePaths, ", "))
	}
	return nil
}

// folderWritable checks that c may move the folder dir: dir itself, and
// everything inside it.
func (s *Server) folderWritable(c caller, dir string) error {
	if err := s.writable(c, dir); err != nil {
		return err
	}
	for _, f := range s.state().cfg.Instructions {
		if inside(f, dir) {
			return fmt.Errorf("%s holds %s, the vault's instructions file for agents, which cannot be changed through this server", dir, f)
		}
	}
	for _, d := range s.state().cfg.Skills {
		if d = strings.Trim(d, "/"); d != "" && inside(d, dir) {
			return fmt.Errorf("%s holds the skills folder %s, which cannot be changed through this server", dir, d)
		}
	}
	return nil
}

func (c caller) allowed(p string) bool {
	if len(c.writePaths) == 0 {
		return true
	}
	for _, d := range c.writePaths {
		if inside(p, d) {
			return true
		}
	}
	return false
}

// WriteLimit caps what one client may write per hour. A write token can
// otherwise create any number of large files, which then sync to every
// device. Unset fields take the defaults; 0 means no limit.
type WriteLimit struct {
	FilesPerHour *int   `yaml:"files_per_hour"` // new files created (default 100)
	BytesPerHour *int64 `yaml:"bytes_per_hour"` // bytes written by write and edit (default 50 MiB)
}

const (
	defaultFilesPerHour = 100
	defaultBytesPerHour = 50 << 20
)

func (l WriteLimit) files() int {
	if l.FilesPerHour == nil {
		return defaultFilesPerHour
	}
	return *l.FilesPerHour
}

func (l WriteLimit) bytes() int64 {
	if l.BytesPerHour == nil {
		return defaultBytesPerHour
	}
	return *l.BytesPerHour
}

// volume holds a pair of token buckets per client (golang.org/x/time/rate):
// each starts full at the hourly limit and refills at that limit per hour,
// so a client can spend its hour at once but not keep that pace.
type volume struct {
	mu sync.Mutex
	by map[string]*clientVolume
}

type clientVolume struct {
	files, bytes *rate.Limiter
}

// limiter returns client's buckets, rebuilt when the limits changed in a
// config reload. 0 (no limit) gets nil.
func (v *volume) limiter(client string, files int, bytes int64) *clientVolume {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.by == nil {
		v.by = map[string]*clientVolume{}
	}
	c := v.by[client]
	if c == nil || burst(c.files) != files || int64(burst(c.bytes)) != bytes {
		c = &clientVolume{files: newHourly(files), bytes: newHourly(int(bytes))}
		v.by[client] = c
	}
	return c
}

func newHourly(n int) *rate.Limiter {
	if n <= 0 {
		return nil
	}
	return rate.NewLimiter(rate.Limit(float64(n)/3600), n)
}

func burst(l *rate.Limiter) int {
	if l == nil {
		return 0
	}
	return l.Burst()
}

// checkVolume refuses a write that would take the client over its limits
// without spending anything; countVolume spends once the write succeeded,
// so a refused or failed write costs nothing.
func (s *Server) checkVolume(client string, create bool, bytes int) error {
	lim := s.state().cfg.WriteLimit
	now := s.now()
	v := s.vol.limiter(client, lim.files(), lim.bytes())
	if create && v.files != nil && v.files.TokensAt(now) < 1 {
		return fmt.Errorf("write limit reached: %d new files per hour; try again later", lim.files())
	}
	if v.bytes != nil && v.bytes.TokensAt(now) < float64(bytes) {
		left := max(0, int64(v.bytes.TokensAt(now)))
		return fmt.Errorf("write limit reached: %d bytes per hour, %d left now and this write needs %d; try again later", lim.bytes(), left, bytes)
	}
	return nil
}

func (s *Server) countVolume(client string, create bool, bytes int) {
	lim := s.state().cfg.WriteLimit
	now := s.now()
	v := s.vol.limiter(client, lim.files(), lim.bytes())
	if create && v.files != nil {
		v.files.AllowN(now, 1)
	}
	if v.bytes != nil {
		v.bytes.AllowN(now, bytes)
	}
}
