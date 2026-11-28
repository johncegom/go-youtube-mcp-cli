# Security notes for the remote (HTTP) mode

Applies to `youtube-mcp -http` (task 22). The default stdio mode never opens a
network port and is out of scope here.

**This is not an audit or a certification.** It lists the technical controls
this repo implements, mapped at chapter level to OWASP ASVS 4.0 (target: Level
2) and the OWASP API Security Top 10 (2023), plus what is deliberately not
covered. SOC 2 / ISO 27001 are organizational and cannot be satisfied by code.

## Threat model

One trust domain: everyone holding the token is the operator. Actors:
anonymous scanners, a holder of a leaked token, a malicious web page (DNS
rebinding / CSRF), a caller sending hostile tool arguments, a caller
exhausting CPU, bandwidth or the server IP's YouTube reputation.

## What the remote mode exposes

12 tools with **no caller-directed writes**: transcripts, search, metadata,
chapters, brief, playlists. It is not "read-only" in the strict sense — each
transcript fetch uses a temp dir, failures are appended to `errors.log`, and
the first call may auto-install `yt-dlp`/`ffmpeg` (the deployment pre-installs
them). The six tools that write files on the host are not registered.

## Controls

| Control | Where | ASVS 4.0 chapter | API Top 10 |
|---|---|---|---|
| Mandatory bearer token, ≥ 43 chars (256 bits), from a 0600 file or env, never a flag; constant-time compare (SHA-256 of both sides); generic 401 body | `internal/httpserver/config.go` | V2 Authentication | API2 Broken Authentication |
| TLS 1.2+ and HSTS at the reverse proxy; the app refuses public and wildcard listen addresses (loopback and private-network IPs only) | `deploy/Caddyfile`, `deploy/traefik-youtube-mcp.yml`, `ValidateAddr` | V9 Communication | API8 Misconfiguration |
| Stateless mode: no sessions to hijack, no session store to grow; GET/DELETE answer 405 | `Handler` | V3 Session Management | API2 |
| Cross-origin requests rejected (`http.CrossOriginProtection`); SDK DNS-rebinding protection kept on | `Handler`, Caddyfile `header_up Host` | V13 API and Web Service | API8 |
| One privilege level: a valid token can call the 12 tools, nothing else is registered | `NewRemoteServer` | V4 Access Control | API1/API5 (n/a: no per-object ownership) |
| Argument validation: URL → `ExtractVideoID`/`ExtractPlaylistID`; language → `ValidateLanguage` (blocks `all`, regexes, lists, newlines, > 8-char subtags) | `internal/core` | V5 Validation | API4, API10 |
| Body cap 1 MiB; concurrency cap (default 4); header read/idle timeouts | `Handler`, `Run` | V13 | API4 Unrestricted Resource Consumption |
| One JSON log line per tool call (tool, validated ID, error flag, duration); token never logged; proxy access log records client IP and status | `toolCallLogger`, Caddy | V7 Error Handling and Logging | — |
| Least privilege and sandboxing: dedicated user, `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `MemoryMax`, `TasksMax` | `deploy/youtube-mcp.service` | V14 Configuration | API8 |
| Known-vulnerability scan on every push/PR | `govulncheck` in CI | V10 Malicious Code / V14 | API9, API10 |

## Reasoning notes

- **Private bind (Traefik/Docker).** When the app listens on a private bridge
  IP instead of loopback, the SDK's DNS-rebinding check (which only fires for
  loopback listeners) is inactive; the proxy's router `Host(...)` rule pins the
  hostname, cross-origin protection and the token still apply, and any other
  container on the same Docker network could reach the port (it still needs the
  token). Keep the firewall rule scoped to that one bridge and port.
- **No in-process rate limiter.** Behind a proxy the app sees only loopback
  client addresses, and a 256-bit token cannot be guessed online. Ban repeated
  401s with fail2ban on Caddy's JSON access log if you want one.
- **No SSRF.** Every URL fetched is `https://www.youtube.com/...` built from a
  regex-validated ID; no caller-supplied URL is forwarded.
- **Not argv injection.** `go-ytdlp` passes the language as its own argv
  element. The real risks of an unvalidated language are `--sub-langs`
  regex/list fan-out (`all`, `.*`) and log injection/growth, which
  `ValidateLanguage` blocks.
- **Bounded memory.** Transcript cache 32 entries, language memos 256 each.
  Download job registry is not registered in this mode.
- **Fan-out worst case.** `search_playlist` runs up to 26 yt-dlp invocations
  sequentially in one request; with the default cap at most 4 yt-dlp processes
  run at once. Do not set a server `WriteTimeout`: calls can run for minutes.
- **Error text.** Some tool errors echo raw yt-dlp output, which can include
  temp paths. Acceptable inside one trust domain (the token holder is the
  operator); not acceptable if you ever add untrusted users.

## Not covered

OAuth (claude.ai remote connectors need it), multi-tenant isolation, DDoS
mitigation (use your provider/CDN), request signing, secrets-manager
integration, and any certification or audit. Known open issue: BUG-014
(`EnsureYtDlp` first-request context) — avoided by pre-installing yt-dlp and
ffmpeg.

## Operations

- **Rotate the token:** write a new 0600 token file, `systemctl restart
  youtube-mcp`, update clients. Do it immediately if the token appears in a
  log, chat or screenshot.
- **Suspected compromise:** stop the service, rotate the token, review
  `/var/log/caddy/youtube-mcp.access.log` and `journalctl -u youtube-mcp`,
  check `/var/cache/youtube-mcp/errors.log`.
- **Verify exposure:** `ss -tlnp` should show 8080 only on `127.0.0.1`; from
  another host only 22, 80 and 443 should answer.
- **Verify log redaction:** send one request with a bearer token and grep
  Caddy's access log for it; it must not appear.
- **Keep `yt-dlp` current** (YouTube changes break it), and re-run
  `govulncheck` after dependency updates.
