package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/johncegom/go-youtube-mcp-cli/internal/core"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Config configures Handler/Run.
type Config struct {
	Token         string       // required bearer token (see LoadToken)
	MaxConcurrent int          // in-flight MCP requests; <= 0 means 4
	Logger        *slog.Logger // nil means JSON to stderr
}

const (
	defaultMaxConcurrent = 4
	maxBodyBytes         = 1 << 20 // 1 MiB; the SDK answers 413 beyond this
)

// Handler builds the production request chain:
//
//	CrossOriginProtection -> RequireBearerToken -> concurrency cap -> Streamable HTTP (stateless)
//
// Stateless mode means no sessions to hijack or leak, GET/DELETE answer 405,
// and a client disconnect cancels the request context (killing the yt-dlp
// child). The SDK's DNS-rebinding protection stays on, so behind a proxy the
// upstream Host must be loopback (Caddy: header_up Host {upstream_hostport});
// that check only applies when listening on loopback, so on a private bridge
// IP (Traefik) the reverse proxy's router is what pins the Host.
// It also installs the per-tool-call log middleware on srv.
func Handler(cfg Config, srv *mcp.Server) http.Handler {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = defaultMaxConcurrent
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	srv.AddReceivingMiddleware(toolCallLogger(logger))

	var h http.Handler = mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: maxBodyBytes},
	)
	h = limitConcurrency(cfg.MaxConcurrent, h)
	h = auth.RequireBearerToken(newVerifier(cfg.Token), nil)(h)
	return http.NewCrossOriginProtection().Handler(h)
}

// limitConcurrency lets at most n requests run at once; the rest wait (and
// give up if their client disconnects). Each request is one MCP call, so
// this bounds concurrent yt-dlp subprocesses. search_playlist can run up to
// 26 yt-dlp invocations sequentially inside one request.
func limitConcurrency(n int, next http.Handler) http.Handler {
	sem := make(chan struct{}, n)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
			next.ServeHTTP(w, r)
		case <-r.Context().Done():
			http.Error(w, "request cancelled while waiting", http.StatusServiceUnavailable)
		}
	})
}

// toolCallLogger logs one line per tools/call: tool name, the video or
// playlist ID (only if it parses as one), error flag and duration. It never
// sees the Authorization header, and never logs raw tool arguments.
func toolCallLogger(logger *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			start := time.Now()
			res, err := next(ctx, method, req)
			var tool, id string
			if r, ok := req.(*mcp.CallToolRequest); ok && r.Params != nil {
				tool, id = r.Params.Name, targetID(r.Params.Arguments)
			}
			failed := err != nil
			if cr, ok := res.(*mcp.CallToolResult); ok && cr != nil && cr.IsError {
				failed = true
			}
			logger.Info("tool_call", "tool", tool, "id", id, "error", failed,
				"duration_ms", time.Since(start).Milliseconds())
			return res, err
		}
	}
}

// targetID extracts a validated video or playlist ID from tool arguments,
// or "" if there is none; garbage never reaches the log.
func targetID(args json.RawMessage) string {
	var a struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(args, &a) != nil {
		return ""
	}
	if id := core.ExtractVideoID(a.URL); id != "" {
		return id
	}
	return core.ExtractPlaylistID(a.URL)
}

// Run validates addr, serves Handler on it, and shuts down gracefully when
// ctx is cancelled. No WriteTimeout: a tool call (search_playlist) can
// legitimately run for minutes.
func Run(ctx context.Context, addr string, cfg Config, srv *mcp.Server) error {
	if err := ValidateAddr(addr); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	hs := &http.Server{
		Handler:           Handler(cfg, srv),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	fmt.Fprintf(os.Stderr, "youtube-mcp listening on http://%s/ (non-public address; put a TLS reverse proxy in front)\n", ln.Addr())

	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := hs.Shutdown(shutCtx); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return nil
	}
}
