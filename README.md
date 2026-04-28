# Bore

A self-hosted HTTP tunneling tool. Expose your local development server to the
internet through a public Bore server.

Think ngrok, but you own the server, the domain, and the data.

## Quick start

### 1. Build

```bash
go build ./cmd/bore/
```

### 2. Generate a token

```bash
./bore token generate
# Token:
# bor_dev_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
#
# Config:
# token_hash = "sha256:..."
```

### 3. Start the server

Create `bore.toml`:

```toml
[server]
listen = "127.0.0.1:8080"
base_domain = "dev.example.com"

[[clients]]
name = "laptop"
token_hash = "sha256:..."   # paste the hash from step 2
subdomains = ["app", "api"]
```

Start it:

```bash
./bore server serve -config bore.toml
```

### 4. Connect your local service

```bash
BORE_TOKEN=bor_dev_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx \
  ./bore connect \
  -server http://127.0.0.1:8080 \
  -subdomain app \
  -local http://localhost:3000
```

Now `http://app.dev.example.com:8080` tunnels to `localhost:3000`.

## How it works

```
Browser → https://app.dev.example.com
           → Bore server (reverse proxy)
             → WebSocket tunnel (client-initiated, outbound)
               → http://localhost:3000
```

- The client always initiates the tunnel connection **outbound** to the server.
  The developer machine does not need an inbound port open.
- A single WebSocket multiplexes all HTTP requests for one subdomain.
- Requests and responses are streamed efficiently — no buffering the whole
  body in memory.

## Configuration

| Key | Default | Description |
|-----|---------|-------------|
| `server.listen` | `127.0.0.1:8080` | Bind address |
| `server.base_domain` | *(required)* | Public domain suffix |
| `server.control_path` | `/_bore/tunnel` | WebSocket tunnel endpoint |
| `server.tls_check_path` | `""` | Optional reserved domain-check endpoint |
| `server.trusted_proxies` | `[]` | Proxy IPs/CIDRs allowed to set `X-Forwarded-For` |
| `limits.max_request_body` | `25mb` | Max body size forwarded |
| `limits.request_timeout` | `60s` | Per-request deadline; `0` disables |
| `limits.tunnel_idle_timeout` | `30s` | Disconnect silent tunnels; `0` disables |
| `limits.max_concurrent_requests_per_tunnel` | `32` | Cap in-flight requests |

### Client authorization

Each `[[clients]]` entry defines one authorized client:

```toml
[[clients]]
name = "laptop"
token_hash = "sha256:<64 hex chars>"
subdomains = ["app", "webhook"]
```

**`token_hash`** (recommended) — Server stores the SHA-256 hash. Pass the plaintext
token with the `BORE_TOKEN` environment variable. Avoid `-token` for normal use
because command-line flags can appear in shell history and process listings.

**`token_env`** (escape hatch for small deployments) — Server reads the plaintext
token from the named environment variable at auth time:

```toml
[[clients]]
name = "default"
token_env = "BORE_TOKEN"
subdomains = ["*"]
```

**`subdomains`** — Which subdomains this client may claim. The literal `"*"`
grants any single-label subdomain.

### Behind a reverse proxy

Point a wildcard DNS record at your server:

```
*.dev.example.com → your-server-ip
```

Put Bore behind nginx, Caddy, or traefik for TLS termination. Bore itself
listens on plain HTTP.

If the reverse proxy is also responsible for client IP forwarding, list its
source IP or CIDR in `server.trusted_proxies`; otherwise Bore ignores
`X-Forwarded-For` for auth rate limiting.

Remote clients must connect to Bore over HTTPS unless `bore connect -insecure`
is explicitly set. Plain HTTP remains allowed for localhost development.

If you need a domain-check endpoint for TLS automation, set
`server.tls_check_path` to a reserved path. Leave it empty to let tunneled
applications handle all non-control paths themselves.

## CLI commands

```
bore server serve      Start the server
bore connect           Connect a local service
bore token generate    Generate a token + hash
bore config validate   Validate bore.toml without starting
```

## License

MIT — see [LICENSE](LICENSE).
