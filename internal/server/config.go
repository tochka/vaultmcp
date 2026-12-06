package server

import (
	"bytes"
	"fmt"
	"os"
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
	ReadOnly bool `yaml:"read_only"`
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
	if c.AuditLog != "" && c.WriteLog != "" && c.AuditLog != c.WriteLog {
		return nil, fmt.Errorf("%s: audit_log and write_log (its old name) name different files: keep audit_log", path)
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
