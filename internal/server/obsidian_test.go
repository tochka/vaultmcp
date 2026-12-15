package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tochka/vaultmcp/internal/server"
)

func TestReadObsidianLink(t *testing.T) {
	tests := []struct {
		name   string
		vault  string            // obsidian_vault in the config; "" leaves it unset
		folder string            // name of the vault folder
		files  map[string]string // extra files written to the vault
		path   string
		want   string // the second line of the answer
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
			out, isErr := call(t, cs, "read", map[string]any{"path": tt.path})
			if isErr {
				t.Fatalf("read %s failed: %s", tt.path, out)
			}
			lines := strings.SplitN(out, "\n", 3)
			if len(lines) < 2 || lines[1] != tt.want {
				t.Errorf("read %s: second line\n got: %q\nwant: %q\nwhole answer:\n%s", tt.path, lines[min(1, len(lines)-1)], tt.want, out)
			}
		})
	}
}

func TestReadFolderHasNoObsidianLink(t *testing.T) {
	cs := connect(t)
	out, _ := call(t, cs, "read", map[string]any{"path": "Projects"})
	if strings.Contains(out, "obsidian://") {
		t.Errorf("a folder listing has no Obsidian link:\n%s", out)
	}
}
