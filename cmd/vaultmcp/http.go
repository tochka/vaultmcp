package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tochka/vaultmcp/internal/auth"
	"github.com/tochka/vaultmcp/internal/server"
)

func serveHTTP(srv *server.Server, cfg *server.Config, cf *server.ConfigFile, configPath string) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)
	if set, _ := cf.Tokens(); set.Len() == 0 {
		return fmt.Errorf("%s has no tokens: create one with `vaultmcp -config %s token create <name>`", configPath, configPath)
	}
	h, err := srv.HTTPHandler(version, cf.Tokens, logger)
	if err != nil {
		return err
	}
	addrs := cfg.HTTP.Listen
	if len(addrs) == 0 {
		addrs = []string{"127.0.0.1:8080"}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, len(addrs))
	var servers []*http.Server
	for _, a := range addrs {
		ln, err := net.Listen("tcp", strings.TrimSpace(a))
		if err != nil {
			return err
		}
		hs := &http.Server{
			Handler:           h,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       60 * time.Second,
			WriteTimeout:      120 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 << 10,
			ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		}
		servers = append(servers, hs)
		logger.Info("listening", "addr", ln.Addr().String(), "path", server.MCPPath, "vault", cfg.Vault, "read_only", cfg.ReadOnly)
		go func() { errc <- hs.Serve(ln) }()
	}
	select {
	case err = <-errc:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, hs := range servers {
		_ = hs.Shutdown(shutdown)
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func tokenCmd(configPath string, args []string) error {
	usage := "usage: vaultmcp [-config file] token create NAME [-scope read|write] [-from CIDR,...] [-write-paths FOLDER,...] | token revoke NAME | token list"
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("token create", flag.ContinueOnError)
		scope := fs.String("scope", auth.ScopeRead, "read or write")
		from := fs.String("from", "", "comma-separated networks the token is accepted from (default: any)")
		writePaths := fs.String("write-paths", "", "comma-separated folders a write token may change (default: the whole vault)")
		name, err := parseNamed(fs, args[1:])
		if err != nil {
			return fmt.Errorf("%w\n%s", err, usage)
		}
		if err := auth.ValidName(name); err != nil {
			return err
		}
		if *scope != auth.ScopeRead && *scope != auth.ScopeWrite {
			return fmt.Errorf("-scope must be read or write")
		}
		t := auth.Token{Name: name, Scope: *scope}
		if *from != "" {
			t.From = strings.Split(*from, ",")
			for i := range t.From {
				t.From[i] = strings.TrimSpace(t.From[i])
			}
			if _, err := auth.ParseNetworks(t.From); err != nil {
				return fmt.Errorf("-from: %w", err)
			}
		}
		if *writePaths != "" {
			t.WritePaths = strings.Split(*writePaths, ",")
			for i := range t.WritePaths {
				t.WritePaths[i] = strings.TrimSpace(t.WritePaths[i])
			}
		}
		token, hash, err := auth.NewToken()
		if err != nil {
			return err
		}
		t.Hash = hash
		if _, err := auth.NewSet([]auth.Token{t}); err != nil {
			return err
		}
		if configPath != "" {
			if err := server.AddToken(configPath, t); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "Added token %q (%s) to %s. A running server picks it up within a second.\n", name, *scope, configPath)
		} else {
			fmt.Fprintf(os.Stderr, "No -config given: add this to auth.tokens in your config:\n\n  - name: %s\n    hash: %s\n    scope: %s\n", name, hash, *scope)
			if len(t.From) > 0 {
				fmt.Fprintf(os.Stderr, "    from: [%s]\n", strings.Join(t.From, ", "))
			}
			if len(t.WritePaths) > 0 {
				fmt.Fprintf(os.Stderr, "    write_paths: [%s]\n", strings.Join(t.WritePaths, ", "))
			}
			fmt.Fprintln(os.Stderr)
		}
		fmt.Fprintln(os.Stderr, "The token is shown only now; the config keeps only its hash. Give it to the client as the header")
		fmt.Fprintln(os.Stderr, "Authorization: Bearer <token>")
		fmt.Println(token)
		return nil
	case "revoke":
		if configPath == "" {
			return errors.New("token revoke needs -config")
		}
		if len(args) != 2 {
			return errors.New(usage)
		}
		if err := server.RemoveToken(configPath, args[1]); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Revoked token %q. A running server refuses it within a second.\n", args[1])
		return nil
	case "list":
		if configPath == "" {
			return errors.New("token list needs -config")
		}
		tokens, err := server.ListTokens(configPath)
		if err != nil {
			return err
		}
		for _, t := range tokens {
			scope := t.Scope
			if scope == "" {
				scope = auth.ScopeRead
			}
			from := "any"
			if len(t.From) > 0 {
				from = strings.Join(t.From, ",")
			}
			fmt.Printf("%s\t%s\t%s\n", t.Name, scope, from)
		}
		return nil
	}
	return errors.New(usage)
}

// parseNamed parses "NAME [flags]" or "[flags] NAME".
func parseNamed(fs *flag.FlagSet, args []string) (string, error) {
	fs.SetOutput(os.Stderr)
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	rest := fs.Args()
	if name == "" && len(rest) == 1 {
		name, rest = rest[0], nil
	}
	if name == "" || len(rest) > 0 {
		return "", errors.New("give exactly one token name")
	}
	return name, nil
}
