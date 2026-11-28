package httpserver

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/johncegom/go-youtube-mcp-cli/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const listBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

// newTestServer serves the production handler chain over httptest.
func newTestServer(t *testing.T, srv *mcp.Server, cfg Config) *httptest.Server {
	t.Helper()
	if cfg.Token == "" {
		cfg.Token = goodToken
	}
	ts := httptest.NewServer(Handler(cfg, srv))
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url, token, body string, mutate func(*http.Request)) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if mutate != nil {
		mutate(req)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestAuthMatrix(t *testing.T) {
	ts := newTestServer(t, mcpserver.NewRemoteServer("test"), Config{})
	sameLenWrong := strings.Repeat("x", len(goodToken))

	cases := []struct {
		name   string
		mutate func(*http.Request)
		token  string
		want   int
	}{
		{"no header", nil, "", http.StatusUnauthorized},
		{"wrong scheme", func(r *http.Request) { r.Header.Set("Authorization", "Basic "+goodToken) }, "", http.StatusUnauthorized},
		{"wrong token", nil, "nope", http.StatusUnauthorized},
		{"same-length wrong token", nil, sameLenWrong, http.StatusUnauthorized},
		{"token as prefix of longer", nil, goodToken + "x", http.StatusUnauthorized},
		{"correct token", nil, goodToken, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := post(t, ts.URL, c.token, listBody, c.mutate)
			if res.StatusCode != c.want {
				t.Errorf("status = %d, want %d", res.StatusCode, c.want)
			}
			b, _ := io.ReadAll(res.Body)
			if c.want == http.StatusUnauthorized && (bytes.Contains(b, []byte(goodToken)) || bytes.Contains(b, []byte(c.token)) && c.token != "") {
				t.Errorf("401 body echoes a token: %q", b)
			}
		})
	}
}

func TestOriginAndHost(t *testing.T) {
	ts := newTestServer(t, mcpserver.NewRemoteServer("test"), Config{})

	t.Run("cross-site fetch metadata rejected", func(t *testing.T) {
		res := post(t, ts.URL, goodToken, listBody, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") })
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d, want 403", res.StatusCode)
		}
	})
	t.Run("foreign Origin rejected", func(t *testing.T) {
		res := post(t, ts.URL, goodToken, listBody, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d, want 403", res.StatusCode)
		}
	})
	t.Run("no Origin passes", func(t *testing.T) {
		if res := post(t, ts.URL, goodToken, listBody, nil); res.StatusCode != http.StatusOK {
			t.Errorf("status = %d, want 200", res.StatusCode)
		}
	})
	// The SDK 403s a loopback listener addressed by a non-loopback Host.
	// Behind Caddy that is every request unless the proxy rewrites Host
	// (deploy/Caddyfile: header_up Host {upstream_hostport}).
	t.Run("public Host on loopback listener rejected", func(t *testing.T) {
		res := post(t, ts.URL, goodToken, listBody, func(r *http.Request) { r.Host = "mcp.example.com" })
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d, want 403", res.StatusCode)
		}
	})
	t.Run("rewritten loopback Host passes", func(t *testing.T) {
		res := post(t, ts.URL, goodToken, listBody, func(r *http.Request) { r.Host = "127.0.0.1:8080" })
		if res.StatusCode != http.StatusOK {
			t.Errorf("status = %d, want 200", res.StatusCode)
		}
	})
}

func TestBodyCapAndStateless(t *testing.T) {
	ts := newTestServer(t, mcpserver.NewRemoteServer("test"), Config{})

	t.Run("body over 1 MiB rejected with 413", func(t *testing.T) {
		big := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"` + strings.Repeat("a", 2<<20) + `"}}`
		res := post(t, ts.URL, goodToken, big, nil)
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want 413", res.StatusCode)
		}
	})
	t.Run("stateless: no session id issued", func(t *testing.T) {
		res := post(t, ts.URL, goodToken, listBody, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", res.StatusCode)
		}
		if id := res.Header.Get("Mcp-Session-Id"); id != "" {
			t.Errorf("Mcp-Session-Id = %q, want none in stateless mode", id)
		}
	})
	t.Run("GET is 405", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		req.Header.Set("Authorization", "Bearer "+goodToken)
		req.Header.Set("Accept", "text/event-stream")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("status = %d, want 405", res.StatusCode)
		}
	})
}

func TestConcurrencyCap(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, nil)
	var inflight, maxSeen int32
	mcp.AddTool(srv, &mcp.Tool{Name: "slow", Description: "blocks briefly"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			n := atomic.AddInt32(&inflight, 1)
			for {
				m := atomic.LoadInt32(&maxSeen)
				if n <= m || atomic.CompareAndSwapInt32(&maxSeen, m, n) {
					break
				}
			}
			time.Sleep(80 * time.Millisecond)
			atomic.AddInt32(&inflight, -1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	ts := newTestServer(t, srv, Config{MaxConcurrent: 2})

	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"slow","arguments":{}}}`
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := post(t, ts.URL, goodToken, call, nil)
			io.Copy(io.Discard, res.Body)
			if res.StatusCode != http.StatusOK {
				t.Errorf("status = %d, want 200 (queued calls must still succeed)", res.StatusCode)
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&maxSeen); got != 2 {
		t.Errorf("max concurrent tool calls = %d, want exactly the cap (2)", got)
	}
}

func TestLogNeverContainsToken(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	logger := slog.New(slog.NewJSONHandler(&lockedWriter{&buf, &mu}, nil))
	ts := newTestServer(t, mcpserver.NewRemoteServer("test"), Config{Logger: logger})

	post(t, ts.URL, "wrong-"+goodToken, listBody, nil) // auth failure
	call := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_metadata","arguments":{"url":"not a url"}}}`
	res := post(t, ts.URL, goodToken, call, nil) // a tool call that fails validation offline
	io.Copy(io.Discard, res.Body)

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if strings.Contains(out, goodToken) || strings.Contains(out, "Bearer") || strings.Contains(out, "wrong-") {
		t.Errorf("log output contains token material: %s", out)
	}
	if !strings.Contains(out, `"tool":"get_metadata"`) {
		t.Errorf("no per-tool-call log line for get_metadata: %s", out)
	}
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// A real MCP client, over real Streamable HTTP, sees the 12-tool profile.
func TestClientListsRemoteTools(t *testing.T) {
	ts := newTestServer(t, mcpserver.NewRemoteServer("test"), Config{})
	client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   ts.URL,
		HTTPClient: &http.Client{Transport: bearerTransport{goodToken}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) != 12 {
		t.Errorf("tools over HTTP = %d, want 12", len(res.Tools))
	}
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}
