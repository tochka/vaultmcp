package server

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/tochka/vaultmcp/internal/auth"
)

// AddToken appends a token to auth.tokens of the config file at path,
// creating the file or the section if needed. Comments are kept; the
// layout is rewritten with two-space indents.
func AddToken(path string, t auth.Token) error {
	return editConfig(path, func(doc *yaml.Node) error {
		tokens, err := tokensNode(doc, true)
		if err != nil {
			return err
		}
		for _, item := range tokens.Content {
			if n := mapValue(item, "name"); n != nil && n.Value == t.Name {
				return fmt.Errorf("a token named %q already exists: revoke it first", t.Name)
			}
		}
		var item yaml.Node
		if err := item.Encode(t); err != nil {
			return err
		}
		if len(t.From) > 0 {
			mapValue(&item, "from").Style = yaml.FlowStyle
		}
		tokens.Content = append(tokens.Content, &item)
		tokens.Style = 0 // block style, one token per item
		return nil
	})
}

// RemoveToken deletes the token called name from the config file.
func RemoveToken(path, name string) error {
	return editConfig(path, func(doc *yaml.Node) error {
		tokens, err := tokensNode(doc, false)
		if err != nil {
			return err
		}
		if tokens != nil {
			for i, item := range tokens.Content {
				if n := mapValue(item, "name"); n != nil && n.Value == name {
					tokens.Content = append(tokens.Content[:i], tokens.Content[i+1:]...)
					return nil
				}
			}
		}
		return fmt.Errorf("no token named %q in %s", name, path)
	})
}

// ListTokens returns the tokens of the config file.
func ListTokens(path string) ([]auth.Token, error) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	return cfg.Auth.Tokens, nil
}

func editConfig(path string, change func(doc *yaml.Node) error) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	if err := change(&doc); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	// Check the result the way the server will read it before replacing
	// the file: a broken config would refuse every request.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vaultmcp-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if _, err := LoadConfig(tmp.Name()); err != nil {
		return fmt.Errorf("the edited config would not load, left unchanged: %w", err)
	}
	return os.Rename(tmp.Name(), path)
}

// tokensNode finds the auth.tokens sequence, creating it if create is set.
func tokensNode(doc *yaml.Node, create bool) (*yaml.Node, error) {
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("the config is not a YAML mapping")
	}
	authN := mapValue(root, "auth")
	if authN == nil || authN.Kind == yaml.ScalarNode && authN.Tag == "!!null" {
		if !create {
			return nil, nil
		}
		if authN == nil {
			authN = &yaml.Node{Kind: yaml.MappingNode}
			root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "auth"}, authN)
		} else {
			*authN = yaml.Node{Kind: yaml.MappingNode}
		}
	}
	if authN.Kind != yaml.MappingNode {
		return nil, errors.New("auth in the config is not a mapping")
	}
	tokens := mapValue(authN, "tokens")
	if tokens == nil || tokens.Kind == yaml.ScalarNode && tokens.Tag == "!!null" {
		if !create {
			return nil, nil
		}
		if tokens == nil {
			tokens = &yaml.Node{Kind: yaml.SequenceNode}
			authN.Content = append(authN.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "tokens"}, tokens)
		} else {
			*tokens = yaml.Node{Kind: yaml.SequenceNode}
		}
	}
	if tokens.Kind != yaml.SequenceNode {
		return nil, errors.New("auth.tokens in the config is not a list")
	}
	return tokens, nil
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
