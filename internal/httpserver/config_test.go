package httpserver

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const goodToken = "Zk3vQ9mT1xB7nR5wY2cL8dF4hJ6pS0aUeGiOtKbNqMs" // 43 chars

func TestLoadToken(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("env token accepted", func(t *testing.T) {
		got, err := LoadToken(goodToken, "")
		if err != nil || got != goodToken {
			t.Errorf("LoadToken = %q, %v", got, err)
		}
	})
	t.Run("file token accepted, trailing newline trimmed", func(t *testing.T) {
		p := write("ok", goodToken+"\n", 0o600)
		got, err := LoadToken("", p)
		if err != nil || got != goodToken {
			t.Errorf("LoadToken = %q, %v", got, err)
		}
	})
	t.Run("file beats env", func(t *testing.T) {
		p := write("pref", goodToken+"\n", 0o600)
		got, err := LoadToken("some-other-env-token-that-is-long-enough-123456", p)
		if err != nil || got != goodToken {
			t.Errorf("LoadToken = %q, %v, want the file's token", got, err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if _, err := LoadToken("", ""); err == nil {
			t.Error("want error when no token is configured")
		}
	})
	t.Run("too short", func(t *testing.T) {
		short := strings.Repeat("a", 42)
		_, err := LoadToken(short, "")
		if err == nil {
			t.Fatal("want error for a 42-char token")
		}
		if strings.Contains(err.Error(), short) {
			t.Error("error message contains the token")
		}
	})
	t.Run("whitespace only", func(t *testing.T) {
		if _, err := LoadToken(strings.Repeat(" ", 60), ""); err == nil {
			t.Error("want error for a whitespace-only token")
		}
	})
	t.Run("inner whitespace or control chars rejected", func(t *testing.T) {
		for _, bad := range []string{goodToken[:20] + " " + goodToken[20:], goodToken + "\x00", goodToken[:20] + "\t" + goodToken[20:]} {
			if _, err := LoadToken(bad, ""); err == nil {
				t.Errorf("want error for token %q", bad)
			}
		}
	})
	t.Run("unreadable file", func(t *testing.T) {
		if _, err := LoadToken("", filepath.Join(dir, "does-not-exist")); err == nil {
			t.Error("want error for a missing token file")
		}
	})
	t.Run("group/world-readable file rejected on unix", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("file modes are not meaningful on Windows")
		}
		p := write("loose", goodToken, 0o644)
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadToken("", p)
		if err == nil {
			t.Fatal("want error for a 0644 token file")
		}
		if strings.Contains(err.Error(), goodToken) {
			t.Error("error message contains the token")
		}
	})
}

func TestValidateAddr(t *testing.T) {
	// Private (RFC 1918 / ULA) addresses are allowed so a Docker-hosted reverse
	// proxy such as Traefik can reach the host over its bridge gateway IP.
	ok := []string{
		"127.0.0.1:8080", "[::1]:8080", "localhost:8080", "127.0.0.1:0", "127.5.5.5:9",
		"10.0.1.1:18080", "172.17.0.1:18080", "192.168.1.5:8080", "10.0.0.1:80", "[fd8a:e711:544::1]:18080",
	}
	for _, a := range ok {
		if err := ValidateAddr(a); err != nil {
			t.Errorf("ValidateAddr(%q) = %v, want nil", a, err)
		}
	}
	bad := []string{
		"0.0.0.0:8080", ":8080", "[::]:8080", "8.8.8.8:8080", "203.0.113.7:8080", "[2606:4700::1111]:80",
		"169.254.1.1:80", "100.64.0.1:80", "example.com:8080", "127.0.0.1", "", "127.0.0.1:notaport", "127.0.0.1:99999",
	}
	for _, a := range bad {
		if err := ValidateAddr(a); err == nil {
			t.Errorf("ValidateAddr(%q) = nil, want error", a)
		}
	}
}

// The SDK's RequireBearerToken answers 401 "token missing expiration" for a
// TokenInfo with a zero Expiration, so every accepted token must carry one
// (this is what keeps correct tokens from being rejected in TestAuthMatrix).
func TestVerifier(t *testing.T) {
	v := newVerifier(goodToken)
	info, err := v(context.Background(), goodToken, nil)
	if err != nil {
		t.Fatalf("correct token: %v", err)
	}
	if info.Expiration.IsZero() || !info.Expiration.After(time.Now()) {
		t.Errorf("Expiration = %v, want a non-zero future time", info.Expiration)
	}
	for _, bad := range []string{"", "x", goodToken + "x", goodToken[:len(goodToken)-1], strings.Repeat("x", len(goodToken))} {
		if _, err := v(context.Background(), bad, nil); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("token %q: err = %v, want auth.ErrInvalidToken", bad, err)
		}
	}
}
