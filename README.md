# bore

`bore` is an MVP service for exposing local HTTP services through transient public tunnels.

## MVP Decisions

- Go server binary and Go CLI client.
- One HTTP listener behind Caddy.
- `bore.rselbach.com` serves the API and built-in pages.
- `*.bore.rselbach.com` serves active tunnel traffic.
- CLI login uses a custom OAuth 2.0 Device Authorization flow backed by GitHub social login.
- Access tokens and browser sessions last 30 days.
- Device codes last 10 minutes.
- GitHub access is restricted with `BORE_GITHUB_ALLOWED_USERS`.
- Active tunnels are transient and stored in memory.
- Auth/device/session/token state is stored in SQLite using a pure Go driver.
- Public HTTPS is terminated by Caddy and forwarded to the server over HTTP.

## Configuration

Required environment variables:

```sh
BORE_GITHUB_CLIENT_ID=...
BORE_GITHUB_CLIENT_SECRET=...
BORE_GITHUB_ALLOWED_USERS=rselbach,alice
```

Useful defaults:

```sh
BORE_HTTP_ADDR=:3000
BORE_BASE_DOMAIN=bore.rselbach.com
BORE_PUBLIC_SCHEME=https
BORE_DATABASE_PATH=bore.db
BORE_COOKIE_NAME=bore_session
BORE_COOKIE_SECURE=true
```

## Device Login API

Create a device code:

```http
POST /api/device-codes
```

Response:

```json
{
  "device_code": "secret-device-token",
  "user_code": "ABCD-EFGH",
  "verification_uri": "https://bore.rselbach.com/device",
  "expires_in": 600,
  "interval": 5
}
```

Poll until approved:

```http
POST /api/device-codes/poll
Content-Type: application/json

{"device_code":"secret-device-token"}
```

The successful response returns a 30-day bearer token.

## Tunnel API

Connect a tunnel WebSocket:

```http
GET /api/tunnels/connect
Authorization: Bearer <token>
Upgrade: websocket
```

The first frame from the server is:

```json
{
  "type": "hello",
  "tunnel_id": "k8f3xq9pab",
  "public_url": "https://k8f3xq9pab.bore.rselbach.com"
}
```

The protocol uses JSON frames with logical `stream_id` values:

- `request_head`
- `request_body`
- `response_head`
- `response_body`
- `error`

Body chunks are base64 encoded for the MVP. This keeps the first client implementation simple while preserving streaming semantics.

## Client

Build the CLI:

```sh
go build ./cmd/bore
```

Login:

```sh
bore login
```

The CLI prints a verification URL and device code. After GitHub authorization, it stores a 30-day token in:

```text
~/.config/bore/config.json
```

Override the config path with `BORE_CONFIG`.

Connect a local HTTP server:

```sh
bore connect 3000
```

Useful flags:

```sh
bore login --server https://bore.rselbach.com
bore connect --host 127.0.0.1 --server https://bore.rselbach.com 3000
bore logout
```

## Deployment

See:

- `deploy/Caddyfile`
- `deploy/bore.service`

The VPS needs DNS records pointing both `bore.rselbach.com` and `*.bore.rselbach.com` to the server.
