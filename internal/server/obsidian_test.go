package server_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/server"
)

func TestReadObsidianLink(t *testing.T) {
	tests := []struct {
		name   string
		vault  string            // obsidian_vault in the config; "" leaves it unset
		folder string            // name of the vault folder
		files  map[string]string // extra files written to the vault
		path   string
		want   string // the text of the second content block
	}{
		{name: "a note's path loses .md and its slashes, spaces and Cyrillic are percent-encoded like in Obsidian's own links",
			vault: "My", folder: "vault",
			files: map[string]string{"04_Заметки/Занятие 1 — карточки, цены и листы.md": "text\n"},
			path:  "04_Заметки/Занятие 1 — карточки, цены и листы.md",
			want:  "obsidian://open?vault=My&file=04_%D0%97%D0%B0%D0%BC%D0%B5%D1%82%D0%BA%D0%B8%2F%D0%97%D0%B0%D0%BD%D1%8F%D1%82%D0%B8%D0%B5%201%20%E2%80%94%20%D0%BA%D0%B0%D1%80%D1%82%D0%BE%D1%87%D0%BA%D0%B8%2C%20%D1%86%D0%B5%D0%BD%D1%8B%20%D0%B8%20%D0%BB%D0%B8%D1%81%D1%82%D1%8B"},
		{name: "a note found by name links to its full path",
			vault: "My", folder: "vault", path: "Alpha",
			want: "obsidian://open?vault=My&file=Projects%2FAlpha"},
		{name: "without obsidian_vault the vault folder's name is used, encoded too",
			folder: "Мои заметки", path: "Home.md",
			want: "obsidian://open?vault=%D0%9C%D0%BE%D0%B8%20%D0%B7%D0%B0%D0%BC%D0%B5%D1%82%D0%BA%D0%B8&file=Home"},
		{name: "characters that mean something in a URL are encoded",
			vault: "A&B", folder: "vault",
			files: map[string]string{"Q&A #1 + 50%?.md": "text\n"},
			path:  "Q&A #1 + 50%?.md",
			want:  "obsidian://open?vault=A%26B&file=Q%26A%20%231%20%2B%2050%25%3F"},
		{name: "a file other than a note keeps its extension",
			vault: "My", folder: "vault", path: "Files/image.png",
			want: "obsidian://open?vault=My&file=Files%2Fimage.png"},
		{name: "a text file other than a note keeps its extension",
			vault: "My", folder: "vault", files: map[string]string{"Data/list.csv": "a,b\n"}, path: "Data/list.csv",
			want: "obsidian://open?vault=My&file=Data%2Flist.csv"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cs, _ := connectVault(t, func(c *server.Config) {
				c.ObsidianVault = tt.vault
				dir := filepath.Join(t.TempDir(), tt.folder)
				if err := os.Rename(c.Vault, dir); err != nil {
					t.Fatal(err)
				}
				c.Vault = dir
				for p, content := range tt.files {
					full := filepath.Join(dir, filepath.FromSlash(p))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			})
			blocks := readBlocks(t, cs, tt.path)
			if len(blocks) < 2 || blocks[1] != tt.want {
				t.Errorf("read %s: content blocks %q, want the second to be %q", tt.path, blocks, tt.want)
			}
			if strings.Contains(blocks[0], "obsidian://") {
				t.Errorf("read %s: the link is also in the note's text:\n%s", tt.path, blocks[0])
			}
		})
	}
}

func TestReadFolderHasNoObsidianLink(t *testing.T) {
	cs := connect(t)
	if blocks := readBlocks(t, cs, "Projects"); len(blocks) != 1 || strings.Contains(blocks[0], "obsidian://") {
		t.Errorf("a folder listing is one text block without an Obsidian link, got %q", blocks)
	}
}

// readBlocks reads path and returns its content blocks: text as is, an image as "image".
func readBlocks(t *testing.T, cs *mcp.ClientSession, path string) []string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "read", Arguments: map[string]any{"path": path}})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			out = append(out, c.Text)
		case *mcp.ImageContent:
			out = append(out, "image")
		}
	}
	if res.IsError {
		t.Fatalf("read %s failed: %q", path, out)
	}
	return out
}
