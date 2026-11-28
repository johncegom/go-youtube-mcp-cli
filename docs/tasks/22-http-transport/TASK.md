# Task 22: Authenticated Streamable-HTTP transport for `youtube-mcp` (remote access)

**Status:** IMPLEMENTED on branch `feat/task-22-http-transport` (human approved rev 2 and said "start coding", 2026-11-28); open: 22.10 `-race` (CI only) and 22.12 live VPS smoke (human-run).
Rev 2 applies an Advise call (logged in `docs/eagd-log.md`, 2026-11-28). Supersedes the
"deferred" state of DECISION-011 (DECISION-023 to be logged on approval).

## User need

The human owns a VPS (public IP, DNS name already pointing at it) and wants to use the MCP
server from anywhere instead of spawning it locally over stdio. Requirement: **strong
cybersecurity posture**. Their main consumer is the `youtube-video-critic` skill, which uses
only `get_video_brief`, `get_transcript_range`, `search_transcript`, `get_chapters`,
`list_playlist`, `search_playlist`, `get_metadata` — all read-only, all kept.

## What "compliance" means here

No framework was mandated. Target: **OWASP ASVS Level 2 + OWASP API Security Top 10**, as
technical controls plus a deployment recipe. This is not a certification or an audit, and
`docs/SECURITY.md` says so. SOC 2 / ISO 27001 are organizational and would be a separate
project if ever needed.

## Threat model

Internet-facing endpoint, one trust domain (everyone holding the token is the operator).
Actors: anonymous scanners, a holder of a leaked token, a malicious web page (DNS
rebinding/CSRF), a caller sending hostile tool arguments, a caller exhausting CPU/bandwidth
or the VPS IP's YouTube reputation.
Out of scope: multi-tenant isolation, OAuth (claude.ai remote connectors need it — separate
task; Claude Code `--transport http --header` does not), DDoS mitigation, certification.

## Design (DECISION-023 on approval)

Principle after Advise: **Caddy owns TLS, Host checking, client IP and the request access
log. The Go process owns the token, stateless mode, the concurrency cap and argument
validation.**

1. **Opt-in `-http <addr>`; stdio stays the default** and behaves exactly as today.
2. **Remote profile registers 12 tools; the six file-writing/job tools are not registered
   over HTTP, with no flag to re-enable** (`download_video`, `download_audio`,
   `get_download_status`, `list_downloads`, `download_transcript`,
   `download_transcript_timed`). They only write files on the VPS that a remote client can't
   fetch, so they're useless remotely; not registering them closes DECISION-011's blocker.
   Honest wording: the profile has *no caller-directed writes*; it still writes a per-fetch
   temp dir, appends to `errors.log`, and does the first-call yt-dlp/ffmpeg auto-install.
3. **Mandatory token.** HTTP mode refuses to start without one. Source: `MCP_AUTH_TOKEN_FILE`
   (preferred; trailing newline trimmed; mode 0600 enforced on Unix, skipped on Windows) or
   `MCP_AUTH_TOKEN`; never a flag. Length < 43 chars rejected. Verifier is our own
   `auth.TokenVerifier`: `subtle.ConstantTimeCompare(sha256(got), sha256(want))`, returns
   `auth.ErrInvalidToken` (generic message — the SDK writes `err.Error()` into the 401
   body), and a `TokenInfo` with a far-future `Expiration` (the SDK 401s a zero
   `Expiration` unless `AllowMissingExpiration`).
4. **Loopback bind only.** `ValidateAddr` rejects any non-loopback address. No native TLS
   flags — Caddy terminates TLS. (Docker HTTP recipe deferred; not in this task.)
5. **Stateless mode** (`StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: 1<<20}`):
   no sessions to hijack or leak, GET/DELETE return 405, and a client disconnect cancels the
   request context (which kills the yt-dlp child).
6. **Browser-origin protection:** wrap the handler with `http.NewCrossOriginProtection()`
   (no trusted origins) — the SDK's own `CrossOriginProtection` option is deprecated in
   v1.7.0. Keep the SDK's DNS-rebinding protection ON. Consequence: the SDK 403s any request
   whose local address is loopback but whose `Host` isn't, which is every Caddy-proxied
   request, so the Caddyfile must send `header_up Host {upstream_hostport}`.
7. **Concurrency:** a semaphore (default 4, `-max-concurrent`) counts in-flight tool calls.
   Worst case is stated in SECURITY.md: `search_playlist` is up to 26 sequential yt-dlp
   runs, so at most 4 processes run at once. `http.Server` sets `ReadHeaderTimeout`,
   `IdleTimeout`, `MaxHeaderBytes` and **no** `WriteTimeout` (calls can run for minutes).
8. **Argument validation** (attacker-controlled now). Not argv-flag injection (go-ytdlp
   passes the value as its own argv element) but: `--sub-langs` treats the value as a
   regex/list, so `all`, `.*`, `en.*,de.*` fan out to every auto-translated track (429s,
   IP reputation); and newlines/long values flow into `errors.log` (log injection/growth).
   Add `core.ValidateLanguage`: `^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$` (this also admits
   `-orig`), applied wherever a caller-supplied language reaches yt-dlp, including
   `ResolveLanguage`'s requested path and `search_playlist`. Video IDs and playlist IDs
   are already gated by `ExtractVideoID` / `ExtractPlaylistID`; no new validator for them.
9. **Logging:** Caddy's access log is the request audit log (real IP, status, 401s); Caddy
   redacts `Authorization` unless `log_credentials` — verified live in 22.12. Go side keeps
   one `slog` JSON line per tool call (tool, video/playlist ID, outcome, duration), never
   the token. fail2ban on Caddy's JSON log is documented for ban-on-401; no in-process limiter.
10. **SSRF:** none — all fetched URLs are `https://www.youtube.com/...` built from
    regex-validated IDs; stated in SECURITY.md, no code.
11. **Memory:** already bounded (transcript cache 32, memos 256, job registry 100 and not
    registered remotely). Nothing added.
12. **Runtime/supply chain:** the deploy recipe pre-installs yt-dlp **and** ffmpeg on PATH
    (the lazy auto-install downloads and executes code on first call, and the first-request
    `sync.Once` can fail permanently — BUG-014, undecided, not fixed here). `govulncheck`
    added to CI. systemd: dedicated user, `NoNewPrivileges`, `ProtectSystem=strict`,
    `ProtectHome`, `PrivateTmp`, `MemoryMax`, `CacheDirectory=youtube-mcp` +
    `Environment=XDG_CACHE_HOME=/var/cache` (otherwise `os.UserCacheDir()` breaks under
    `ProtectHome` and `errors.log` has nowhere to go).

## Program design

- `cmd/youtube-mcp/main.go` — flags `-http`, `-max-concurrent`; stdio path unchanged.
- `internal/mcpserver/tools.go` — `NewServer(version)` unchanged (18 tools); add
  `NewRemoteServer(version)` (12 tools); both call an unexported
  `register(server, includeLocalFS bool)`. `TestNewServer_ToolCount` keeps pinning 18; a new
  test pins 12 and asserts the six names are absent.
- `internal/httpserver/config.go` — `LoadToken(env, file) (string, error)` (pure),
  `ValidateAddr(addr) error` (pure), `newVerifier(token) auth.TokenVerifier`.
- `internal/httpserver/server.go` — `Handler(cfg, *mcp.Server) http.Handler` (pure; the exact
  production chain: CrossOriginProtection → RequireBearerToken → semaphore →
  StreamableHTTPHandler) and `Run(ctx, cfg, srv)` wrapping it with `http.Server` + graceful
  shutdown. Tests exercise `Handler`, so tests run the production chain.
- `internal/core/validate.go` — `ValidateLanguage`.
- `deploy/Caddyfile`, `deploy/youtube-mcp.service`, README "Hosting remotely",
  `docs/SECURITY.md`.

## Definition of Done

- [x] 22.0 Human approves this DoD. Decided so far: ASVS L2 target; limiter lives in
      Caddy/fail2ban; `-allow-downloads` cut. Still open: BUG-014 decision (not blocking).
- [x] 22.1 `core.ValidateLanguage` test-first. Accept: `en`, `vi`, `de-DE`, `pt-BR`,
      `en-orig`, `zh-Hans`. Reject: `all`, `.*`, `en.*`, `en,de`, `--exec=x`, `-x`,
      `en\n`, empty-after-trim, unicode, a 10 KB string. Wired into every handler path that
      forwards a language to yt-dlp; a test proves a rejected language never reaches yt-dlp.
      Existing tests unchanged.
- [x] 22.2 `NewRemoteServer` registers exactly 12 tools, none of the six; `NewServer` still 18.
- [x] 22.3 `LoadToken`: rejects empty, < 43 chars, whitespace-only; trims trailing newline;
      file beats env; world/group-readable file rejected on Unix (skipped on Windows); no
      error message contains the token.
- [x] 22.4 `ValidateAddr`: `127.0.0.1:N`, `[::1]:N`, `localhost:N` OK; `0.0.0.0:N`, `:N`,
      `[::]:N`, public/private non-loopback IPs rejected.
- [x] 22.5 Auth matrix against `Handler`: no header, wrong scheme, wrong token, same-length
      wrong token → 401 with a generic body (no token echo); correct token → request reaches
      the MCP handler (zero-`Expiration` case proves the far-future expiry works).
- [x] 22.6 Origin/Host: `Sec-Fetch-Site: cross-site` (or foreign `Origin`) → 403; request with
      no `Origin` passes; a loopback local address + public `Host` → 403 (documents why the
      Caddyfile needs `header_up Host`); the same request with the rewritten loopback Host passes.
- [x] 22.7 Limits: body > 1 MiB → 413; the (N+1)th concurrent tool call waits rather than
      spawning an extra subprocess (test with a blocking stub tool); GET → 405 and
      stateless mode pinned (no `Mcp-Session-Id` issued).
- [x] 22.8 Per-tool-call `slog` line exists and a test proves neither the token nor the
      `Authorization` header value appears in any log output, including on auth failure.
- [x] 22.9 `httptest` integration with a real MCP client over Streamable HTTP: `tools/list`
      returns 12; stdio tests unchanged and green.
- [~] 22.10 `go build ./... && go vet ./... && gofmt -l .` (prints nothing) && `go test ./... -race`
      pass; `govulncheck ./...` clean and added to `.github/workflows/ci.yml` and `Taskfile.yml`.
- [x] 22.11 Deploy artifacts: `deploy/Caddyfile` (`reverse_proxy 127.0.0.1:8080 { header_up
      Host {upstream_hostport} }`, TLS defaults, HSTS, only `/mcp` proxied, JSON access log);
      `deploy/youtube-mcp.service` (hardening above incl. `CacheDirectory`/`XDG_CACHE_HOME`);
      README "Hosting remotely": token generation (`openssl rand -base64 48`), yt-dlp/ffmpeg
      pre-install, rotation (replace token file, `systemctl restart`), firewall
      (`ufw allow 22,80,443` only), fail2ban note, client config
      (`claude mcp add --transport http youtube https://<host>/mcp --header "Authorization: Bearer <token>"`).
- [ ] 22.12 Live smoke on the human's VPS (human-run/observed): no token → 401; token → 12
      tools and a `get_video_brief` call works; request with a different `Host` → rejected by
      Caddy; `ss -tlnp` shows 8080 only on 127.0.0.1 and only 22/80/443 external; `errors.log`
      lands in `/var/cache/youtube-mcp`; Caddy's access log does NOT contain the bearer token.
- [x] 22.13 `docs/SECURITY.md`: threat model, control → ASVS L2 / API Top 10 mapping, the
      "no caller-directed writes" wording, SSRF/memory/fan-out notes (worst case 4 × 26),
      what is NOT covered (OAuth, multi-tenant, DDoS, certification), rotation and
      incident steps. States it is not an audit.
- [x] 22.14 DECISION-023 logged (supersedes DECISION-011); LEDGER row + current status updated.

## Test Plan

Unit (test-first, pure): `ValidateLanguage`, `LoadToken`, `ValidateAddr`, tool-profile counts.
`httptest` against the production `Handler`: auth matrix, Origin/Host, body cap, concurrency
cap, stateless/405, log redaction, real MCP client `tools/list`.
Manual (22.12): TLS and Host handling at Caddy, firewall exposure, real YouTube calls.

```sh
go build ./... && go vet ./... && gofmt -l .
go test ./... -race
go test ./internal/httpserver/... ./internal/core/... ./internal/mcpserver/... -v
govulncheck ./...
MCP_AUTH_TOKEN="$(openssl rand -base64 48)" go run ./cmd/youtube-mcp -http 127.0.0.1:8080
curl -si 127.0.0.1:8080/mcp -d '{}'    # expect 401
```

## Notes / deviations

- **Grade (haiku, 2026-11-28) first pass:** PASS 22.2, 22.3, 22.4, 22.6, 22.7, 22.8, 22.9, 22.13; FAIL 22.1, 22.5, 22.10, 22.11. Targeted fixes: whitespace-only/tab/newline cases added to `TestValidateLanguage` (22.1); `TestVerifier` proves every accepted token carries a non-zero future `Expiration` and that wrong/same-length/prefix/truncated tokens return `auth.ErrInvalidToken` (22.5); fail2ban paragraph added to the README (22.11). The fixes were verified by test output, not re-graded by a second agent. 22.10 stays `[~]`: `go test -race` needs cgo and this machine has no C compiler; the CI `build-test` job runs it on Ubuntu and Windows, so tick 22.10 once CI is green.
- **22.1 evidence:** "a rejected language never reaches yt-dlp" is shown by `TestHandlers_RejectHostileLanguage` running offline and asserting the `Invalid language` text. The first run, with `all` wrongly accepted by the regex, reached the real network (66 s, a YouTube 429), which is the red result. The audit of language-forwarding paths: after the guards, the only `in.Language` uses left in `tools.go` are `FetchVideoBrief`, `SaveTranscriptFileResolved` and `SearchPlaylist`, each in a handler (`getVideoBriefHandler`, `downloadTranscript`, `searchPlaylistHandler`) that calls `languageErrorResult` first; the other four use `ResolveLanguage` after the same guard.
- **Bug caught by the test-first step:** the DoD's regex alone accepts `all` (three letters), yt-dlp's every-track keyword; `ValidateLanguage` rejects it explicitly (case-insensitive).
- **Deviation, 22.5:** the verifier sets `Expiration: now + 1h` per accepted request instead of a far-future value. Equivalent for the SDK check (non-zero, future) and simpler; the token itself does not expire.
- **Deviation, 22.7:** the concurrency cap counts in-flight HTTP requests, not parsed tool calls. In stateless mode each POST is one MCP call, so it bounds concurrent yt-dlp processes the same way with less code.
- **Deviation, 22.11:** the service file uses `CacheDirectory=youtube-mcp go-ytdlp` (two dirs) so go-ytdlp's resolver cache is writable under `ProtectSystem=strict`.
- **Local smoke (not 22.12):** the built binary refused to start without a token and on `0.0.0.0`; returned 401 with no/bad token, 403 for a public Host, and 12 tools with the right token.
- **Caddy redaction of `Authorization` in its access log is unverified** until 22.12.
- **Deviation, design item 4 / 22.4 (human request, 2026-11-28):** this VPS runs Traefik in Docker on ports 80/443, and a container cannot reach the host's loopback, so `ValidateAddr` now accepts loopback **or private-network** IPs (`IsLoopback() || IsPrivate()`); `0.0.0.0`, `:port`, public IPs, link-local, CGNAT (100.64/10) and hostnames other than `localhost` are still rejected. Test-first: the two private addresses moved from the reject list to the accept list and failed red before the change. Consequence: the SDK DNS-rebinding check only applies to loopback listeners, so behind Traefik the router's `Host()` rule pins the hostname (see `docs/SECURITY.md`). Added `deploy/traefik-youtube-mcp.yml`. Live deployment on the human's VPS: the service runs as a systemd *user* unit on `10.0.1.1:18080`; the Traefik route, firewall rule and DNS record need root and are done by the human.

