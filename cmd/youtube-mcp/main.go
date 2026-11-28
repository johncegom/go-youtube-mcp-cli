// Command youtube-mcp is an MCP server exposing YouTube
// transcript/metadata/download tools. By default it speaks stdio; with
// -http it serves the read-only tool profile over authenticated
// Streamable HTTP on a loopback or private-network address (see docs/SECURITY.md).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/johncegom/go-youtube-mcp-cli/internal/httpserver"
	"github.com/johncegom/go-youtube-mcp-cli/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// version is overridable at build time via:
//
//	go build -ldflags "-X main.version=1.2.3" ./cmd/youtube-mcp
var version = "dev"

func main() {
	httpAddr := flag.String("http", "", "serve over authenticated Streamable HTTP on this loopback or private address (e.g. 127.0.0.1:8080) instead of stdio; "+
		"requires MCP_AUTH_TOKEN_FILE or MCP_AUTH_TOKEN, and a TLS reverse proxy in front")
	maxConcurrent := flag.Int("max-concurrent", 4, "with -http: maximum in-flight requests (each may run yt-dlp)")
	flag.Parse()

	if *httpAddr == "" {
		server := mcpserver.NewServer(version)
		if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			fatal(err)
		}
		return
	}

	token, err := httpserver.LoadToken(os.Getenv("MCP_AUTH_TOKEN"), os.Getenv("MCP_AUTH_TOKEN_FILE"))
	if err != nil {
		fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := httpserver.Config{Token: token, MaxConcurrent: *maxConcurrent}
	if err := httpserver.Run(ctx, *httpAddr, cfg, mcpserver.NewRemoteServer(version)); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "Fatal error: %s\n", err)
	os.Exit(1)
}
