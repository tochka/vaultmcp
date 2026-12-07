package server

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/tochka/vaultmcp/internal/auth"
	"github.com/tochka/vaultmcp/internal/vault"
)

// Config is the server configuration file.
type Config struct {
	Vault        string   `yaml:"vault"`
	Instructions []string `yaml:"instructions"` // first existing file wins
	Skills       []string `yaml:"skills"`       // folders whose subfolders hold SKILL.md; none by default
	Exclude      []string `yaml:"exclude"`      // folders never indexed nor served
	Trash        string   `yaml:"trash"`
	// HideFromSearch: folders search skips unless a request includes them.
	// Unset means the templates folder found in .obsidian/ and the trash.
	HideFromSearch []string `yaml:"hide_from_search"`
	Timezone       string   `yaml:"timezone"`
	// ReadOnly leaves out the write tools (write, edit, move, delete).
	ReadOnly   bool       `yaml:"read_only"`
	WriteLimit WriteLimit `yaml:"write_limit"`
	// AuditLog is a file outside the vault where every tool call (reads,
	// searches and writes, refused ones too) is appended as a JSON line.
	// Unset means standard error. It is opened at startup.
	AuditLog string `yaml:"audit_log"`
	// WriteLog is the old name of AuditLog, still accepted.
	WriteLog string `yaml:"write_log"`

	HTTP HTTPConfig `yaml:"http"`
	Auth AuthConfig `yaml:"auth"`
}

// HTTPConfig configures the http command.
type HTTPConfig struct {
	// Listen: addresses to listen on, such as 127.0.0.1:8080 behind a
	// reverse proxy on the same host. Default 127.0.0.1:8080.
	Listen []string `yaml:"listen"`
	// TrustedProxies: reverse proxies whose X-Forwarded-For is believed when
	// checking a token's from list. Default: none.
	TrustedProxies []string `yaml:"trusted_proxies"`
	// PublicURL: the address clients reach the server at, such as
	// https://vault.example.com, used in upload URLs. Default: taken from
	// each request (Host, X-Forwarded-Host and X-Forwarded-Proto).
	PublicURL string `yaml:"public_url"`
}

// AuthConfig holds the tokens of the HTTP mode.
type AuthConfig struct {
	Tokens []auth.Token `yaml:"tokens"`
}

// LoadConfig reads a YAML config; an empty path gives the defaults.
func LoadConfig(path string) (*Config, error) {
	c := &Config{}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(c); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if _, err := auth.NewSet(c.Auth.Tokens); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := auth.ParseNetworks(c.HTTP.TrustedProxies); err != nil {
		return nil, fmt.Errorf("%s: http.trusted_proxies: %w", path, err)
	}
	if c.HTTP.PublicURL != "" {
		u, err := url.Parse(c.HTTP.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("%s: http.public_url must be an http(s) URL like https://vault.example.com", path)
		}
	}
	if c.AuditLog != "" && c.WriteLog != "" && c.AuditLog != c.WriteLog {
		return nil, fmt.Errorf("%s: audit_log and write_log (its old name) name different files: keep audit_log", path)
	}
	if c.Timezone != "" {
		if _, err := time.LoadLocation(c.Timezone); err != nil {
			return nil, fmt.Errorf("%s: timezone: %w", path, err)
		}
	}
	if c.Instructions == nil {
		c.Instructions = []string{"AGENTS.md", "CLAUDE.md"}
	}
	return c, nil
}

// AuditLogFile is the audit log file: audit_log, or its old name write_log;
// "" means standard error.
func (c *Config) AuditLogFile() string {
	if c.AuditLog != "" {
		return c.AuditLog
	}
	return c.WriteLog
}

// VaultOptions turns the config into index options.
func (c *Config) VaultOptions() (vault.Options, error) {
	o := vault.Options{Root: c.Vault, Exclude: c.Exclude, Trash: c.Trash, SearchHidden: c.HideFromSearch}
	if c.Timezone != "" {
		loc, err := time.LoadLocation(c.Timezone)
		if err != nil {
			return o, fmt.Errorf("timezone: %w", err)
		}
		o.Location = loc
	}
	return o, nil
}

// ConfigFile is a config file that is re-read when it changes (checked at
// most once a second, by size and mtime), so that edits, such as a token
// created or revoked with the CLI, take effect without a restart.
type ConfigFile struct {
	path   string
	adjust func(*Config) // re-applies command-line overrides to each read
	now    func() time.Time

	mu      sync.Mutex
	checked time.Time
	mtime   time.Time
	size    int64
	cfg     *Config // the last valid config
	tokens  *auth.Set
	err     error // why the file as it is now cannot be used
}

// NewConfigFile loads the config at path. adjust, if not nil, is applied to
// every config read from the file, the first one included.
func NewConfigFile(path string, adjust func(*Config)) (*ConfigFile, error) {
	c := &ConfigFile{path: path, adjust: adjust, now: time.Now}
	if _, err := c.Get(); err != nil {
		return nil, err
	}
	return c, nil
}

// Get returns the current config. While the file is missing or invalid it
// returns the last valid config together with the error. The pointer stays
// the same until the file changes.
func (c *ConfigFile) Get() (*Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.cfg != nil || c.err != nil {
		if now.Sub(c.checked) < time.Second {
			return c.cfg, c.err
		}
	}
	c.checked = now
	st, err := os.Stat(c.path)
	if err != nil {
		c.err = err
		return c.cfg, err
	}
	if (c.cfg != nil || c.err != nil) && st.ModTime().Equal(c.mtime) && st.Size() == c.size {
		return c.cfg, c.err
	}
	c.mtime, c.size = st.ModTime(), st.Size()
	cfg, err := LoadConfig(c.path)
	if err != nil {
		c.err = err
		return c.cfg, err
	}
	if c.adjust != nil {
		c.adjust(cfg)
	}
	tokens, err := auth.NewSet(cfg.Auth.Tokens)
	if err != nil {
		c.err = err
		return c.cfg, err
	}
	c.cfg, c.tokens, c.err = cfg, tokens, nil
	return cfg, nil
}

// Tokens returns the current tokens. If the file becomes invalid, it returns
// an error, and every request is refused until the file is fixed: a broken
// edit must not leave a revoked token working.
func (c *ConfigFile) Tokens() (*auth.Set, error) {
	if _, err := c.Get(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokens, nil
}
