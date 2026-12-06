// Command obsidian-mcp serves an Obsidian vault over MCP.
//
//	obsidian-mcp -vault ~/Notes                 # MCP over stdio
//	obsidian-mcp -vault ~/Notes search '{"where": "file.hasTag(\"project\")"}'
//	obsidian-mcp -vault ~/Notes read "Note name"
//	obsidian-mcp -vault ~/Notes instructions    # what clients get on connect
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/search"
	"obsidian-mcp/internal/server"
)

var version = "0.1.0-dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "obsidian-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "", "YAML config file")
	vaultPath := flag.String("vault", "", "vault folder (overrides the config)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: obsidian-mcp [-config file] [-vault dir] [serve | search JSON | read PATH | instructions | skills]\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	cfg, err := server.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	if *vaultPath != "" {
		cfg.Vault = *vaultPath
	}
	if cfg.Vault == "" {
		return fmt.Errorf("no vault: pass -vault or set vault in the config")
	}
	if cfg.Vault, err = filepath.Abs(cfg.Vault); err != nil {
		return err
	}
	srv, err := server.New(cfg)
	if err != nil {
		return err
	}

	args := flag.Args()
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
		slog.SetDefault(logger)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return srv.MCP(version).Run(ctx, &mcp.StdioTransport{})
	case "search":
		if len(args) != 2 {
			return fmt.Errorf("usage: search '<JSON request>'")
		}
		var req search.Request
		if err := json.Unmarshal([]byte(args[1]), &req); err != nil {
			return fmt.Errorf("request: %w", err)
		}
		out, err := srv.Search(req)
		if err != nil {
			return err
		}
		fmt.Print(out)
	case "read":
		if len(args) != 2 {
			return fmt.Errorf("usage: read PATH")
		}
		out, err := srv.Read(server.ReadArgs{Path: args[1]})
		if err != nil {
			return err
		}
		fmt.Print(out)
	case "instructions":
		fmt.Print(srv.Instructions())
	case "skills":
		for _, s := range srv.Skills() {
			fmt.Printf("%s\t%s\t%s\n", s.Name, s.Dir, strings.Join(s.Files, ", "))
		}
	default:
		flag.Usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
	return nil
}
