package server

import (
	"bytes"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"obsidian-mcp/internal/vault"
)

// Config is the server configuration file.
type Config struct {
	Vault        string   `yaml:"vault"`
	Instructions []string `yaml:"instructions"` // first existing file wins
	Skills       []string `yaml:"skills"`       // folders whose subfolders hold SKILL.md; none by default
	Memory       Memory   `yaml:"memory"`
	Exclude      []string `yaml:"exclude"` // folders never indexed nor served
	Trash        string   `yaml:"trash"`
	// HideFromSearch: folders search skips unless a request includes them.
	// Unset means the templates folder found in .obsidian/ and the trash.
	HideFromSearch []string `yaml:"hide_from_search"`
	Timezone       string   `yaml:"timezone"`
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
	if c.Instructions == nil {
		c.Instructions = []string{"AGENTS.md", "AGENT.md", "CLAUDE.md"}
	}
	if c.Memory.Dir != "" && c.Memory.Index == "" {
		c.Memory.Index = "MEMORY.md"
	}
	return c, nil
}

// Memory is a folder of notes the agent keeps about working with the user,
// one fact per file, with an index file that is sent on connect.
type Memory struct {
	Dir   string `yaml:"dir"`
	Index string `yaml:"index"` // default MEMORY.md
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
