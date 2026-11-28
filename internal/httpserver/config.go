// Package httpserver serves the MCP server over authenticated Streamable
// HTTP (task 22, docs/tasks/22-http-transport/TASK.md). Division of labour:
// a reverse proxy (Caddy) owns TLS, Host checking, client IP and the access
// log; this package owns the bearer token, stateless mode, the concurrency
// cap and per-tool-call logging.
package httpserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

// minTokenLen is the shortest accepted token: 43 base64url characters is
// 256 bits, so online guessing is infeasible and no in-process rate limiter
// is needed.
const minTokenLen = 43

// LoadToken resolves the bearer token. A token file (preferred; must not be
// group/world-accessible on Unix) beats the environment value. Surrounding
// whitespace is trimmed; the token must be at least minTokenLen visible
// ASCII characters. Error messages never contain the token.
func LoadToken(envValue, filePath string) (string, error) {
	tok := envValue
	if filePath != "" {
		info, err := os.Stat(filePath)
		if err != nil {
			return "", fmt.Errorf("token file: %w", err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			return "", fmt.Errorf("token file %s must not be accessible by group/others (chmod 600)", filePath)
		}
		b, err := os.ReadFile(filePath)
		if err != nil {
			return "", fmt.Errorf("token file: %w", err)
		}
		tok = string(b)
	}
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return "", errors.New("no auth token: set MCP_AUTH_TOKEN_FILE (preferred) or MCP_AUTH_TOKEN")
	}
	if len(tok) < minTokenLen {
		return "", fmt.Errorf("auth token too short: need at least %d characters (try: openssl rand -base64 48)", minTokenLen)
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] < 0x21 || tok[i] > 0x7e {
			return "", errors.New("auth token must be visible ASCII with no whitespace or control characters")
		}
	}
	return tok, nil
}

// ValidateAddr accepts only loopback or private-network (RFC 1918 / ULA)
// listen addresses, never 0.0.0.0, a wildcard, or a public IP. TLS is the
// reverse proxy's job; exposing this listener on a public interface would
// put a plaintext bearer token on the internet. Private addresses are
// allowed so a reverse proxy running in a Docker container (Traefik) can
// reach the host over the bridge network's gateway IP, which a container
// cannot do with the host's loopback.
func ValidateAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid listen address (want host:port): %w", err)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return errors.New("invalid listen address: bad port")
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		return nil
	}
	return errors.New("listen address must be loopback or a private-network IP (e.g. 127.0.0.1, 10.0.1.1); put a TLS-terminating reverse proxy such as Traefik or Caddy in front")
}

// newVerifier returns the bearer-token verifier. Both sides are hashed so
// the comparison is constant-time regardless of length, and the returned
// error is the SDK's generic ErrInvalidToken because the SDK writes
// err.Error() into the 401 body. The SDK rejects a TokenInfo without an
// Expiration, so each accepted request gets a short one.
func newVerifier(token string) auth.TokenVerifier {
	want := sha256.Sum256([]byte(token))
	return func(_ context.Context, got string, _ *http.Request) (*auth.TokenInfo, error) {
		have := sha256.Sum256([]byte(got))
		if subtle.ConstantTimeCompare(have[:], want[:]) != 1 {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{Expiration: time.Now().Add(time.Hour)}, nil
	}
}
