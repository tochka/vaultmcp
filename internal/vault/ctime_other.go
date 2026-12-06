//go:build !darwin

package vault

import (
	"io/fs"
	"time"
)

// birthTime falls back to mtime where the creation time is not available.
func birthTime(info fs.FileInfo) time.Time { return info.ModTime() }
