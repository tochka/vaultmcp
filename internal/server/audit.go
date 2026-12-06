package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tochka/vaultmcp/internal/search"
)

// auditLog records every tool call as a JSON line (slog's JSON handler),
// outside the vault: what an agent read or searched for, and every change,
// so that it is clear what to roll back from the sync history and when.
// Refused calls are recorded too, at level WARN. Note content and tokens
// never go into it: only paths, request summaries and sizes.
type auditLog struct {
	l *slog.Logger
}

func newAuditLog(w io.Writer) *auditLog {
	return &auditLog{l: slog.New(slog.NewJSONHandler(w, nil))}
}

// maxLoggedQuery caps each part of a search request in the log, in
// characters: enough to tell what was searched for, without letting a
// client fill the log.
const maxLoggedQuery = 200

const (
	outcomeOK      = "ok"
	outcomeRefused = "refused"
)

// openAuditLog opens the audit log for appending. It must lie outside the
// vault: a log inside would be synced, searched and writable by agents.
func openAuditLog(file, vaultDir string) (*os.File, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(vaultDir)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(root, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("audit_log %s must be outside the vault", file)
	}
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("audit_log: %w", err)
	}
	return f, nil
}

// callClient names the client of a tool call: the token name over HTTP, the
// name the client gives over stdio. token is nil over stdio.
func callClient(req *mcp.CallToolRequest) (client string, token *sdkauth.TokenInfo) {
	if req != nil && req.Extra != nil {
		token = req.Extra.TokenInfo
	}
	if token != nil {
		return token.UserID, token
	}
	if req != nil && req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.ClientInfo != nil {
			client = p.ClientInfo.Name
		}
	}
	return client, nil
}

// logEntry is one change made by a write tool.
type logEntry struct {
	Client string
	Tool   string
	Path   string
	To     string // the new path of a move or delete
	Before *int   // size before; nil for a new file
	After  *int   // size after; nil for a move
	Note   string
}

// change records one change of a write tool. A move writes one line per
// file moved and per note whose links it rewrote.
func (l *auditLog) change(e logEntry) {
	attrs := []slog.Attr{slog.String("tool", e.Tool), slog.String("outcome", outcomeOK), slog.String("path", e.Path)}
	if e.Client != "" {
		attrs = append([]slog.Attr{slog.String("client", e.Client)}, attrs...)
	}
	if e.To != "" {
		attrs = append(attrs, slog.String("to", e.To))
	}
	if e.Before != nil {
		attrs = append(attrs, slog.Int("bytes_before", *e.Before))
	}
	if e.After != nil {
		attrs = append(attrs, slog.Int("bytes_after", *e.After))
	}
	if e.Note != "" {
		attrs = append(attrs, slog.String("note", e.Note))
	}
	l.l.LogAttrs(context.Background(), slog.LevelInfo, "change", attrs...)
}

// refused records a call that was refused and changed nothing.
func (l *auditLog) refused(client, tool string, err error, attrs ...slog.Attr) {
	head := []slog.Attr{slog.String("client", client), slog.String("tool", tool), slog.String("outcome", outcomeRefused)}
	attrs = append(append(head, attrs...), slog.String("error", err.Error()))
	l.l.LogAttrs(context.Background(), slog.LevelWarn, "refused", attrs...)
}

// readTarget is what a read resolved to.
type readTarget struct {
	path   string // the file read, or the folder listed
	folder bool
}

// read records a read call.
func (l *auditLog) read(client string, a ReadArgs, t readTarget, bytes int, err error) {
	attrs := []slog.Attr{slog.String("path", a.Path)}
	if a.Offset != 0 {
		attrs = append(attrs, slog.Int("offset", a.Offset))
	}
	if a.Limit != 0 {
		attrs = append(attrs, slog.Int("limit", a.Limit))
	}
	if err != nil {
		l.refused(client, "read", err, attrs...)
		return
	}
	if t.folder {
		attrs = append(attrs, slog.String("folder", t.path))
	} else {
		attrs = append(attrs, slog.String("resolved", t.path))
	}
	attrs = append(attrs, slog.Int("bytes", bytes))
	l.call(client, "read", attrs)
}

// search records a search call: the request summarised, each part clipped.
func (l *auditLog) search(client string, req search.Request, matched, bytes int, err error) {
	var attrs []slog.Attr
	if req.Text != "" {
		attrs = append(attrs, slog.String("text", clipLogged(req.Text)))
	}
	if req.Regex != "" {
		attrs = append(attrs, slog.String("regex", clipLogged(req.Regex)))
	}
	if req.Where != nil {
		w, ok := req.Where.(string)
		if !ok {
			data, _ := json.Marshal(req.Where)
			w = string(data)
		}
		attrs = append(attrs, slog.String("where", clipLogged(w)))
	}
	if req.GroupBy != "" {
		attrs = append(attrs, slog.String("group_by", clipLogged(req.GroupBy)))
	}
	if err != nil {
		l.refused(client, "search", err, attrs...)
		return
	}
	attrs = append(attrs, slog.Int("matched", matched), slog.Int("bytes", bytes))
	l.call(client, "search", attrs)
}

func (l *auditLog) call(client, tool string, attrs []slog.Attr) {
	head := []slog.Attr{slog.String("client", client), slog.String("tool", tool), slog.String("outcome", outcomeOK)}
	l.l.LogAttrs(context.Background(), slog.LevelInfo, "call", append(head, attrs...)...)
}

// clipLogged shortens s to maxLoggedQuery characters.
func clipLogged(s string) string {
	if utf8.RuneCountInString(s) <= maxLoggedQuery {
		return s
	}
	n := 0
	for i := range s {
		if n == maxLoggedQuery {
			return s[:i] + "…"
		}
		n++
	}
	return s
}
