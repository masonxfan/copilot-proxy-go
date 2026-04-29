# copilot-proxy-go

A local HTTP proxy that lets any OpenAI-compatible or Anthropic-compatible client use the GitHub Copilot API.

## Features

- **Auto-refreshes Copilot tokens** — reads a GitHub PAT from the `gh` CLI config or `GITHUB_TOKEN` env var, exchanges it for a short-lived Copilot API token, caches it, and refreshes before expiry.
- **OpenAI-compatible endpoint** (`POST /v1/chat/completions`) — transparent proxy to the Copilot backend with the required headers injected. Supports streaming.
- **Anthropic-compatible endpoint** (`POST /v1/messages`) — accepts Anthropic Messages API requests, converts them to OpenAI, calls Copilot, converts the response back. Streaming is emulated via SSE.
- **Model name mapping** — Anthropic model names (and short aliases) are mapped to the names Copilot understands.
- **Usage tracking** (`GET /usage`) — per-request token counts stored in SQLite.
- **Health check** (`GET /health`).

## Requirements

- Go 1.22+
- A GitHub account with an active [Copilot](https://github.com/features/copilot) subscription
- Either the [GitHub CLI (`gh`)](https://cli.github.com/) authenticated, or a `GITHUB_TOKEN` / `GH_TOKEN` environment variable

## Installation

```bash
git clone https://github.com/masonxfan/copilot-proxy-go.git
cd copilot-proxy-go
go build -o copilot-proxy-go .
```

## Usage

```bash
# Start the proxy (defaults to 127.0.0.1:8080)
./copilot-proxy-go

# Custom address
PROXY_ADDR=127.0.0.1:9090 ./copilot-proxy-go

# Explicit GitHub token (overrides gh CLI config)
GITHUB_TOKEN=ghp_... ./copilot-proxy-go

# Custom SQLite path for usage data
USAGE_DB_PATH=/tmp/usage.db ./copilot-proxy-go
```

## Environment Variables

| Variable        | Default                     | Description                                          |
|-----------------|-----------------------------|------------------------------------------------------|
| `PROXY_ADDR`    | `127.0.0.1:8080`            | Bind address for the proxy                           |
| `GITHUB_TOKEN`  | *(read from gh CLI config)* | GitHub Personal Access Token                         |
| `GH_TOKEN`      | *(read from gh CLI config)* | Alternative GitHub PAT env var                       |
| `GH_CONFIG_DIR` | `~/.config/gh`              | Custom gh CLI config directory                       |
| `USAGE_DB_PATH` | `usage.db`                  | Path to the SQLite database for usage tracking       |

## Endpoints

### `GET /health`
Returns `{"status":"ok"}`.

### `POST /v1/chat/completions`
OpenAI Chat Completions API — forwarded directly to the Copilot backend.

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"Hello!"}]}'
```

### `POST /v1/messages`
Anthropic Messages API — converted to OpenAI and back.

```bash
curl http://127.0.0.1:8080/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: dummy" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-sonnet-4-20250514",
    "max_tokens": 1024,
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

Set `"stream": true` for SSE streaming.

### `GET /usage?days=7&model=claude-sonnet-4`
Returns aggregated token usage grouped by date and model.

```
days  – number of past days to include (default: 7)
model – filter by model name (optional)
```

## Model Name Mapping

| Anthropic name                  | Copilot name       |
|---------------------------------|--------------------|
| `claude-sonnet-4-20250514`      | `claude-sonnet-4`  |
| `claude-sonnet-4-20250715`      | `claude-sonnet-4.6`|
| `claude-opus-4-20250514`        | `claude-opus-4.6`  |
| `claude-opus-4-20260417`        | `claude-opus-4.7`  |
| `claude-haiku-4-20250506`       | `claude-haiku-4.5` |
| `claude-opus-4` *(alias)*       | `claude-opus-4.7`  |
| `claude-sonnet-4-6` *(alias)*   | `claude-sonnet-4.6`|

## Security

- Binds to `127.0.0.1` only — not accessible from other hosts by default.
- No credentials are ever hardcoded.
- The `PROXY_ADDR` env var lets you move the port but the host should remain loopback for security.

## License

MIT — see [LICENSE](LICENSE).
