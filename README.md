# LLM Proxy

Lightweight LLM API proxy with OpenAI-compatible endpoints and a web dashboard. Supports multi-level chaining, automatic timeout/disconnect propagation, and compiles to a single Go binary with embedded SQLite logging.

## Features

- **OpenAI-Compatible Proxy** — Transparent forwarding of `/v1/*` to upstream LLMs (chat/completions, embeddings, etc.)
- **Streaming** — Full SSE support with hop-by-hop forwarding and incremental `usage`/`model` parsing
- **Automatic Protocol Conversion** — Bidirectional `Chat Completions` (`/v1/chat/completions`) ↔ `Responses` (`/v1/responses`) conversion, plus full `Claude Messages` (`/v1/messages`) support in both directions (Claude Code ↔ OpenAI-compatible upstreams), including streaming and tool calls
- **Multi-Provider Management** — Configure multiple upstreams with automatic fallback along a candidate chain
- **Virtual Keys** — fixed `sk-proxy-` key prefix (auto-prepended to custom values), with per-provider authorization and fine-grained access control
- **Model Fallback** — If the requested model is not in the provider's `models` list, automatically substitutes `defaultModel`
- **Circuit Breaker & Concurrency Control** — Per-provider cooldown and semaphore-based concurrency limits
- **Per-Provider Timeout** — Independent upstream timeout per provider; timeout returns `504` downstream and propagates disconnect
- **Disconnect Propagation** — Disconnect at any hop propagates to both ends to prevent hanging connections
- **Web Dashboard** — React SPA for managing providers/keys, live logs, API Playground, and usage stats
- **Model Hello Test** — One-click ⚡ `hello` probe: model names turn green/red in the Selected Models list
- **SQLite Log Store** — System logs + request usage logs, filterable by key/model/provider/status/time; streaming rows record TTFT (time to first content token) and output speed (tok/s), with averages shown in the Request Logs dashboard
- **Optional Admin Auth** — Password-protected dashboard
- **Single Binary** — Go build with embedded frontend, no Node/Python runtime required

## Quick Start

```bash
git clone https://github.com/scyslz/llmproxy && cd llmproxy
cp config.json.example config/config.json
# edit config/config.json
npm run build:go && ./dist/llmproxy
```

Open `http://localhost:3000` for the dashboard.

## Deployment

```bash
# Production build (frontend + Go binary)
npm run build:go

# Run directly
./dist/llmproxy

# Docker
docker build -t llmproxy .
docker run -d -p 3000:3000 \
  -v $PWD/config:/app/config \
  -v $PWD/logs:/app/logs \
  llmproxy
```

> **Important**: Request usage data (SQLite) is stored at `/app/logs/requests.db` and system logs at `/app/logs/system_logs.db`. When using `docker run`, you must mount the `logs` directory or data will be lost on container recreation. The same applies to `config` (`-v $PWD/config:/app/config`).

Docker Compose uses image `scyslz/llmproxy` without local build. Inside the container config is at `/app/config` (host `config/`) and logs/SQLite at `/app/logs`; `compose.yaml` already mounts both. After config changes, restart: `docker compose restart`.

## Configuration

```jsonc
{
  "listen": ":3000",
  "enableVirtualKey": false,
  "enableAdminAuth": true,
  "adminPassword": "your-password",
  "debug": false,
  "logDetail": "basic",          // off | basic | error | all
  "logBody": false,              // log request/response bodies (requires logDetail=all)
  "maxLogSizeMB": 10,            // system log DB size limit
  "maxRequestLogs": 100000,      // max retained request logs (oldest pruned)
  "activeLogFile": 1,            // log bucket 1|2, toggled on rotation
  "providers": [
    {
      "id": "my-provider",
      "name": "My Provider",
      "baseUrl": "https://api.example.com/v1",
      "apiKey": "sk-xxx",
      "enabled": true,
      "models": [                 // each model carries its own metadata
        {"id": "gpt-4o", "contextLength": 128000, "maxOutputTokens": 16384},
        {"id": "gpt-4o-mini", "protocol": "chat"}   // protocol auto-filled by the probe when omitted
      ],
      "defaultModel": "gpt-4o",   // fallback when requested model not in models, defaults to models[0].id
      "protocol": "chat",         // provider default: "chat" (default) | "responses" | "claude" — per-model protocol overrides it
      "concurrency": 0,           // 0 = unlimited
      "timeout": 120000,          // upstream timeout in ms, 0 = no timeout
      "chatEndpoint": "/chat/completions",       // optional override
      "responsesEndpoint": "/responses",         // optional override
      "messagesEndpoint": "/messages"             // optional override for Claude Messages
    }
  ],
  "keys": [
    {
      "key": "sk-proxy-xxx",
      "name": "all",
      "providerIds": ["all"]     // specific provider ids or ["all"] for all enabled
    }
  ]
}
```

### Startup Robustness

The proxy always starts: a missing, unreadable, malformed or invalid `config.json` no longer aborts startup. Instead the file is preserved as `config.json.broken-<timestamp>`, the built-in defaults are used, a `[Warn]` line explains why, and a clean `config.json` is written so the next start is normal.

Legacy configs keep working: a model list written as bare ids is upgraded in memory to model objects, and a leftover `keyPrefix` (or other retired field) is ignored. The refreshed shape is written back on the next dashboard save.

### Top-Level Fields

| Field | Type | Description |
|-------|------|-------------|
| `listen` | string | Listen address, default `:3000` |
| `enableVirtualKey` | boolean | Enable virtual key validation |
| `enableAdminAuth` | boolean | Password-protect dashboard |
| `adminPassword` | string | Dashboard password, default `admin` |
| `logDetail` | string | Log verbosity: `off`/`basic`/`error`/`all` |
| `logBody` | boolean | Log request/response bodies (requires `logDetail=all`) |
| `maxLogSizeMB` | number | System log DB size limit (MB), auto-rotated |
| `maxRequestLogs` | number | Max retained request logs |
| `activeLogFile` | number | Active log bucket (1/2) |
| `providers` | array | Upstream provider list |
| `keys` | array | Virtual key list |

### Provider Fields

| Field | Type | Description |
|-------|------|-------------|
| `id` | string | Unique identifier |
| `name` | string | Display name |
| `baseUrl` | string | Upstream base URL, auto-appends `/v1` if needed |
| `apiKey` | string | Upstream API key |
| `enabled` | boolean | Join the global default routing pool. Virtual keys bound to this provider (`providerIds` or a group entry) use it even when `false` |
| `models` | Model[] | Supported models in fallback order (see Model Fields); request falls back to `defaultModel` on mismatch |
| `defaultModel` | string | Fallback model, defaults to `models[0].id` |
| `protocol` | string | Provider-wide default protocol: `chat` (default), `responses`, or `claude` (Anthropic Messages); a model's own `protocol` overrides it |
| `concurrency` | number | Concurrency limit, `0` = unlimited |
| `timeout` | number | Upstream timeout in ms, `0` = no timeout |
| `chatEndpoint` | string | Optional override for chat path (e.g. `/chat/completions`) |
| `responsesEndpoint` | string | Optional override for responses path (e.g. `/responses`) |
| `messagesEndpoint` | string | Optional override for Claude Messages path (e.g. `/messages`) |

### Model Fields

| Field | Type | Description |
|-------|------|-------------|
| `id` | string | Upstream model id (required); duplicates are dropped, first occurrence wins |
| `contextLength` | number | Context window in tokens; exposed by `/v1/models` as `limit.context` / `context_length` |
| `maxOutputTokens` | number | Max output tokens; exposed as `limit.output` / `max_output_tokens` |
| `protocol` | string | Per-model upstream protocol (`chat` / `responses` / `claude`); empty = auto-probe |

When a provider is created or saved, discovered per-model `protocol` values are reset so the next request probes again.

### Virtual Key Fields

| Field | Type | Description |
|-------|------|-------------|
| `key` | string | Client key; always starts with `sk-proxy-` (generated, or auto-prepended to custom values) |
| `name` | string | Display name |
| `providerIds` | string[] | Authorized provider ids; `["all"]` or `["*"]` means all enabled |
| `groupId` | string | Optional group id (takes precedence over `providerIds`) |

**Binding rules**: If `providerIds` has specific values, the provider's `enabled` flag is ignored and the array order defines fallback priority; `["all"]` or unbound uses the global enabled set.

### Virtual Key Prefix

The prefix is **fixed to `sk-proxy-`** and cannot be changed through the config or the dashboard.

- Generated keys (`POST /api/keys` without a `key` field) are always `sk-proxy-<random>`, e.g. `sk-proxy-DMaEBifVlVKwUnLCIcznlLL3jJ5chRxv`.
- Custom keys (`POST /api/keys {"name":"team","key":"team-abc"}`) are stored as given, but **`sk-proxy-` is prepended when missing** → `sk-proxy-team-abc`. A value that already starts with `sk-proxy-` is kept verbatim (never doubled).
- Allowed characters: letters, digits, `-`, `_`, `.`; max 128 characters including the prefix. Duplicates return `409`.
- Changing or removing this prefix is intentionally unsupported; existing keys are never rewritten.
- A legacy `keyPrefix` field in an old `config.json` is ignored (and dropped on the next save).

## Protocol Auto-Conversion (Chat / Responses / Claude)

LLM Proxy speaks OpenAI Chat Completions and Responses on the client side and converts automatically when the upstream protocol differs (including SSE streaming and tool calls). Claude Messages is supported as an **upstream output protocol**: point a provider at an Anthropic-compatible endpoint with `"protocol": "claude"`.

- **Inbound** is determined by request path: `/v1/responses` → `responses`, `/v1/chat/completions` → `chat`
- **Upstream** is determined per `(provider, model)` as `models[].protocol ?? provider.protocol ?? "chat"` (defaults to `chat`)

| Inbound | Upstream | Action |
|---------|----------|--------|
| `chat` | `chat` | Passthrough (zero-copy) |
| `responses` | `responses` | Passthrough |
| `responses` | `chat` | `input`/`instructions`/`tools` → `messages`/`tools`; `max_output_tokens`→`max_tokens`; response `choices`/`tool_calls` → `output`/`function_call` |
| `chat` | `responses` | `messages`/`tools` → `input`/`tools`; `max_tokens`→`max_output_tokens`; response `output` → `choices` |
| `chat` | `claude` | `messages`/`tools` → Claude `messages`/`tools`, `system`; `max_tokens` defaulted; response content blocks → `choices`/`tool_calls` |
| `responses` | `claude` | `input`/`instructions`/`tools` → chat → Claude Messages; Claude content blocks → chat → `output` |
| `claude` | `claude` | Passthrough |
| `claude` | `chat` | Claude `messages`/`tools`/`system` → chat `messages`/`tools`; chat chunks → Anthropic SSE |
| `claude` | `responses` | Claude request → chat → Responses; Responses events → chat → Anthropic SSE |

Requests to a `claude` upstream use `POST <baseUrl>/v1/messages` (or `messagesEndpoint`) with `x-api-key`, `Authorization: Bearer`, and `anthropic-version: 2023-06-01`. Inbound Claude clients authenticate with either `x-api-key` or `Authorization: Bearer`.

### Claude Code

Claude Code can talk to LLM Proxy directly; leave the provider protocol as `chat`/`responses` to use OpenAI-compatible upstreams, or pin `claude` to forward to an Anthropic-compatible upstream:

```bash
export ANTHROPIC_BASE_URL=http://127.0.0.1:3000
export ANTHROPIC_API_KEY=sk-proxy-xxx
claude
```

`POST /v1/messages/count_tokens` is answered locally with a character-based estimate so Claude Code's context accounting keeps working even when the upstream has no Anthropic tokenizer.

`GET /v1/models` and `GET /v1/models/{id}` are shape-compatible with both OpenAI and Anthropic: requests carrying `anthropic-version`, `x-api-key`, or `?beta=true` receive Anthropic model objects (`type` / `display_name` / `created_at`, `has_more` + `first_id`/`last_id` pagination), while plain OpenAI clients keep the original `object: "list"` response.

**Per-model auto-probe**: When a model's `protocol` is unknown (`probe=true`), the proxy first tries the inbound protocol. If upstream returns **any non-`200`** status, it flips to the other protocol **once** per request, converts the body, and retries (`buildTargetURL` + `convertRequestBody`). On `2xx` success it persists `models[].protocol=flipped` to `config.json` and logs `protocol probe succeeded by flipping to '...'`. Subsequent requests for that model go directly to the discovered protocol.

**Clear on save**: Creating or updating a provider via `POST /api/providers` or `PUT /api/providers/:id` clears every model's discovered `protocol`, so the next request re-probes. This is intentional—editing a provider resets per-model discoveries.

**Playground & Direct Test**: `POST /api/providers/:id/chat/completions` always sends `chat` from the UI. If the provider is `responses` (or unknown but probed as `responses`), the server converts the request to `responses` and transpile the response back to `chat` for the UI (`internal/proxy/models.go:150` + `internal/proxy/protocol.go:179/247/276`).

### Model Hello Test

In the provider editor, the **lightning (⚡) button** (next to **Auto Context**) sends a single minimal chat request to every selected model:

```json
POST /api/models/test-chat
{
  "models": ["gpt-4o", "deepseek-chat"],
  "providerId": "my-provider",
  "baseUrl": "https://api.example.com/v1",
  "apiKey": "sk-...",
  "protocol": ""
}
```

- All **selected models** in the provider editor are tested (up to 100); the picker's search/filter only affects which model ids are shown, not which ones are probed.
- The request uses the **current, possibly unsaved** form values; omitted fields fall back to the saved provider. Supplying `"protocol": ""` explicitly selects `Auto (probe on 404)`; leaving the field out inherits the saved provider's protocol (including per-model discoveries).
- Each model gets one non-streaming `{"model":"<id>","messages":[{"role":"user","content":"hello"}],"max_tokens":32}` request over the normal forwarding path, so protocol conversion and 404 auto-probe apply as in real traffic. Probes run 6 at a time with a 20s per-model timeout.
- The response is a per-model list of `{model, ok, status, durationMs, reply?, error?}`. The dashboard **colors each model name green/red** (hover the name for status, latency, reply/error details) — no icon column, no separate result list, and the model selection is **never changed automatically**.
- Context/output inputs stay ~5 characters wide and display compact units (`128k`, `12.5k`, `1m`); the same suffixes are accepted on input while the stored values remain exact token counts.
- Like group tests, probes do not trip the global circuit breaker; each request is still written to the system/request logs.

**Stream conversion**:
- `chat` chunk `delta.content` → `response.output_text.delta` + `response.created`/`output_item` events
- `responses` event `output_text.delta` → `chat` chunk with `delta.content`; `function_call` deltas → `tool_calls`

## Multi-Level Proxy Chaining

Set a provider's `baseUrl` to another LLM Proxy instance to chain:

```
Client → Level 1 → Level 2 → Upstream API
```

- Level 2 timeout → `504` → Level 1 forwarded → client `504`
- Client disconnect → Level 1 abort → Level 2 abort → upstream closed
- Upstream disconnect → Level 2 destroy → Level 1 reader error → Level 1 destroy → client sees disconnect
- Auth: when the Level 1 provider has no `apiKey`, the client's virtual key is forwarded to Level 2; set `apiKey` to use a fixed Level 2 key instead
- `/v1/models` is answered locally by each level from its own configured models; use the provider "Fetch Models" action (with the Level 2 key filled in) to copy a downstream list

## Project Structure

```
├── cmd/llmproxy/main.go        # Entry (Go)
├── internal/
│   ├── proxy/                  # Forwarding, fallback, streaming, usage parsing, protocol conversion
│   │   ├── protocol.go         # Chat ↔ Responses conversion & auto-probe
│   │   └── models.go           # Direct provider test with conversion
│   ├── convert/                # Protocol converters (ported from QuantumNous/new-api, AGPL-3.0)
│   ├── logstore/               # SQLite stores (system_logs / request_logs)
│   ├── logging/                # Ring buffer + persistence + rotation
│   ├── config/                 # Config load/persist
│   ├── handlers/               # Admin API (providers/keys/groups/logs)
│   ├── circuit/                # Circuit breaker
│   ├── auth/                   # Admin auth & key extraction
│   └── server/                 # HTTP routing (embedded frontend)
├── src/                        # React frontend (Vite + Tailwind)
├── config/config.json          # Runtime config (not in git)
├── config.json.example         # Example config
├── logs/                       # SQLite data
├── Dockerfile
├── compose.yaml
└── dist/llmproxy               # Binary (embedded frontend)
```

## Tech Stack

Backend: Go (stdlib + `modernc.org/sqlite` pure-Go SQLite)
Frontend: React + Vite + Tailwind CSS + Lucide
Deploy: Single binary / Docker multi-arch (amd64 + arm64)

## Testing & Build

```bash
# Unit tests
go test ./...

# Lint
npm run lint

# Build
npm run build:go           # frontend + binary for current arch
npm run build:go:arm64     # arm64 binary
npm run build:go:all       # frontend + amd64 + arm64
```
