# VibeAmp

VibeAmp exposes Mistral Vibe to Amp as an MCP server. It is written in Go, runs
as a Docker container, and hands coding, refactoring, and analysis tasks to the
Vibe CLI. Every delegation runs through the Vibe CLI itself, not through the
chat API directly.

```
Amp ──MCP (stdio or HTTP)──> vibe-mcp ──exec──> vibe … --output json -p   (prompt on stdin)
                                 │                        │
                                 │                        └──> Mistral API
                                 └──> usage.jsonl (runs, tokens, cost)
```

## Tools

| Tool | Purpose |
| --- | --- |
| `vibe_delegate` | Delegates a task. `task` is `code`, `refactor`, or `analyze`. Optional: `paths`, `workdir`, `model`, `thinking`, `max_turns`, `time_limit_seconds`, `session_id`. |
| `vibe_usage` | Reports the Vibe version, authentication source, workspace, and what this bridge has used: today, last 7 days, total. |

`code` and `refactor` change files in the mounted repository and may run shell
commands. `analyze` is read-only: Vibe gets no editing or shell tools (`edit`,
`write_file`, and `bash` are disabled), does not load project configuration from
`.vibe/`, and reports findings with file and line references. There is no
repo-wide search in this mode: pass the `paths` to inspect, and directories are
expanded into a file list in the prompt.

Every run returns the answer, session ID, tokens, cost, and the files the run
changed, created, or deleted in the working tree. Paths in the result are
relative to the `workdir` you passed. Without a Git workspace the file list is
omitted and the run adds a warning. Continue a delegation with `session_id`.

The tool call blocks until Vibe finishes. `time_limit_seconds` bounds the run
(default 900, maximum 3600). If the call is cancelled, the bridge stops Vibe
with SIGTERM, so the export and session ID survive and you can resume with
`session_id`.

## Quota

For each delegation the bridge starts exactly the headless mode `vibe -p`, with
the prompt on stdin as the Vibe docs describe. This keeps the prompt out of the
process list and avoids argument limits and flag confusion. There is no direct
API path. Create the API key under
[Code › Vibe CLI](https://chat.mistral.ai/code/extensions), not in Studio.

Mistral meters usage by harness. Since 1 December 2026, usage through
third-party coding tools counts against the monthly API allowance instead of the
Vibe allowance. This bridge runs Mistral's own CLI, so its requests should count
as Vibe usage. That is an inference from Mistral's public statements, not
something Mistral confirms for wrappers. After the first real run, check in the
Mistral Admin Panel whether the Vibe or the API usage went up. Do not put a
proxy between the CLI and Mistral that rewrites request metadata, because
Mistral recognizes its harness by that metadata.

Vibe has no headless endpoint for the remaining quota. The plan gauge in the
Mistral console shows it. `vibe_usage` only counts what this bridge used and
stores it in `usage.jsonl` under `VIBE_STATE_DIR`.

## Prebuilt image (GHCR)

A GitHub Actions workflow tests the code and publishes a multi-arch image
(`linux/amd64`, `linux/arm64`) to GitHub Container Registry on every push to
`main` and on `v*` tags:

```
ghcr.io/lorenzfon/vibeamp:latest      # latest main
ghcr.io/lorenzfon/vibeamp:sha-<short> # a specific commit
ghcr.io/lorenzfon/vibeamp:1.2.3       # a release tag v1.2.3
```

The repository is private, so the package is private too. On the server, log in
once with a personal access token that has the `read:packages` scope:

```bash
echo "$GHCR_TOKEN" | docker login ghcr.io -u LorenzFon --password-stdin
docker pull ghcr.io/lorenzfon/vibeamp:latest
```

To pull without a login, make the package public under the repository's
Packages settings. The image contains no secrets; keys come from `.env` at run
time. Use the image anywhere this README says `vibe-mcp`, for example
`docker run --rm -i --init … ghcr.io/lorenzfon/vibeamp:latest`.

## Quick start

1. Create a key under [Code › Vibe CLI](https://chat.mistral.ai/code/extensions).
2. Create `.env` and add the key:

   ```bash
   cp env.example .env
   ```

3. Build the image:

   ```bash
   docker build -t vibe-mcp .
   ```

4. Register it in Amp. The container speaks MCP over stdio by default:

   ```bash
   amp mcp add vibe -- docker run --rm -i --init \
     --env-file /absolute/path/to/.env \
     -v /absolute/path/to/repo:/workspace \
     -v vibe-home:/data/vibe \
     vibe-mcp
   ```

   Or in `~/.config/amp/settings.json`:

   ```json
   {
     "amp.mcpServers": {
       "vibe": {
         "command": "docker",
         "args": [
           "run", "--rm", "-i", "--init",
           "--env-file", "/absolute/path/to/.env",
           "-v", "/absolute/path/to/repo:/workspace",
           "-v", "vibe-home:/data/vibe",
           "vibe-mcp"
         ]
       }
     }
   }
   ```

   The named volume `vibe-home` keeps Vibe sessions and trusted folders across
   container restarts.

5. Delegate from a thread, for example:

   > Analyze `internal/server` with Vibe and name the three riskiest spots.

   > Have Vibe refactor the parser in `internal/parser`, then run the tests.

On Linux the container runs as UID 1000. If your user has a different UID, start
it with your IDs and a state directory you own:

```bash
mkdir -p ~/.vibe-mcp
docker run --rm -i --init --user "$(id -u):$(id -g)" -e HOME=/tmp \
  --env-file /absolute/path/to/.env \
  -v /absolute/path/to/repo:/workspace \
  -v "$HOME/.vibe-mcp:/data/vibe" \
  vibe-mcp
```

## HTTP mode, local

For other clients on the same machine the container can speak streamable HTTP.
In HTTP mode the server only starts with a token set:

```bash
cp env.example .env          # set MISTRAL_API_KEY and VIBE_MCP_TOKEN
mkdir -p workspace           # repos Vibe may edit
docker compose up --build
```

- MCP endpoint: `http://localhost:8765/mcp`
- Health: `http://localhost:8765/healthz`
- `compose.yaml` binds the port to `127.0.0.1` only.
- Every call needs `Authorization: Bearer <VIBE_MCP_TOKEN>`; the token must be
  at least 32 characters.

Without `VIBE_MCP_TOKEN` the container exits with an error instead of starting
a code-running service unprotected.

## Production with HTTPS

`compose.prod.yaml` runs the bridge together with Caddy. Caddy obtains and
renews the TLS certificate for `VIBE_DOMAIN`, redirects HTTP to HTTPS, and
forwards `/mcp` and `/healthz` to the internal container. The bridge itself
publishes no port.

Requirements:

- An A/AAAA record for `VIBE_DOMAIN` points to the VPS or home server.
- Ports 80 and 443 (TCP, optionally 443/UDP for HTTP/3) are open or forwarded
  on your router.
- A dedicated directory for the repos Vibe may edit. Keep no secrets there;
  Vibe can read everything in it:

  ```bash
  mkdir -p workspace
  git clone git@github.com:you/project.git workspace/project
  # The container runs as UID 1000. If you clone as root:
  chown -R 1000:1000 workspace
  ```

  This also applies to `docker compose` with a different host UID: the
  directory must be writable by UID 1000.

`.env` for production:

```bash
# Generate the token with: openssl rand -hex 32
MISTRAL_API_KEY=...
VIBE_MCP_TOKEN=...
VIBE_DOMAIN=vibe.example.com
VIBE_WORKSPACE_PATH=./workspace
```

Start and check:

```bash
docker login ghcr.io -u LorenzFon   # see "Prebuilt image"
docker compose -f compose.prod.yaml up -d
curl https://vibe.example.com/healthz   # ok
```

Register it in Amp as a remote server:

```bash
set -a; . ./.env; set +a
umask 077
printf '%s' "$VIBE_MCP_TOKEN" > ~/.config/amp/vibe-token
amp mcp remote --personal add Vibe https://vibe.example.com/mcp \
  --auth bearer --bearer-token-file ~/.config/amp/vibe-token
```

`compose.prod.yaml` uses the GHCR image by default (override with `VIBE_IMAGE`).
Update without losing sessions and certificates:

```bash
docker compose -f compose.prod.yaml pull
docker compose -f compose.prod.yaml up -d
```

To build from source instead, run `docker compose -f compose.prod.yaml up -d --build`.

`vibe-home`, `caddy-data`, and `caddy-config` are named volumes. `docker compose
down` without `-v` keeps them.

Note: Cloudflare proxy and tunnels cut off responses after about 100 s (not
verified). Long `code` runs should reach Caddy directly or be resumed with
`session_id`.

Without a public IP of your own, put a Cloudflare Tunnel or Tailscale Funnel in
front of the bridge and let it listen on `127.0.0.1` only; Caddy is then not
needed. If a reverse proxy already terminates TLS, publish `127.0.0.1:8765:8765`
instead and point the proxy at that port.

## Security

- `code` and `refactor` run with `--auto-approve` and `--trust`. Vibe can run
  arbitrary shell commands in the container, write to the mounted repository,
  and load its `.vibe/` configuration including MCP servers. Mount only
  repositories you trust with this, and never your home directory.
- `analyze` gets no write or shell tools and runs without `--trust`. A
  `.vibe/config.toml` in the repo is therefore not loaded and cannot start MCP
  servers.
- The prompts forbid commits, pushes, and history rewrites. The container also
  has no Git credentials, so it cannot push.
- `VIBE_READ_ONLY=true` forbids `code` and `refactor` entirely. Only analysis
  runs remain.
- The API key is passed as an environment variable and never logged.
- In HTTP mode `VIBE_MCP_TOKEN` is required and must be at least 32 characters.
  The comparison runs in constant time, `401` carries `WWW-Authenticate`, and
  requests are capped at 8 MiB with short header timeouts. The token is the only
  authentication; treat it like a password and rotate it if you suspect a leak.
- `compose.prod.yaml` publishes only Caddy on 80/443. The bridge runs without a
  published port on the internal network, without Linux capabilities, and with
  `no-new-privileges`.
- A publicly reachable endpoint executes code in the mounted workspace. Mount
  only repos you trust and keep credentials out of that directory. Rate limits or
  WAF rules belong in front of it, for example in the reverse proxy or at
  Cloudflare.
- For a public, read-only service also set `VIBE_READ_ONLY=true`. Only
  `analyze` runs are then possible.
- The bearer token is not passed to the Vibe process as an environment variable.
  That is hygiene, not protection: a `code` run executes under the same UID and
  can read the bridge's `/proc/<pid>/environ` and `MISTRAL_API_KEY`. The
  container boundary does not protect against a malicious repo or prompt. Expose
  `code`/`refactor` publicly only with a trusted workspace, ideally with
  restricted network egress.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `MISTRAL_API_KEY` | – | Key from Code › Vibe CLI. Required for real runs. |
| `VIBE_WORKSPACE` | working directory, `/workspace` in the image | Root in which tasks may run. |
| `VIBE_HOME` | `~/.vibe`, `/data/vibe` in the image | Vibe configuration, sessions, credentials. |
| `VIBE_STATE_DIR` | `VIBE_HOME` | Location of `usage.jsonl` and temporary runs. |
| `VIBE_MODEL` | Vibe default | Default model alias, for example `mistral-medium-3.5`. |
| `VIBE_READ_ONLY` | `false` | Forbids writing tasks. |
| `VIBE_MAX_CONCURRENT` | `2` | Parallel runs (1–16); at most one `code`/`refactor` run. |
| `VIBE_MAX_TURNS` | `12` | Default turn limit (1–60). |
| `VIBE_TIME_LIMIT` | `900` | Default time limit in seconds (30–3600). |
| `VIBE_MCP_HTTP` | empty | HTTP listen address, for example `:8765`. Empty means stdio. |
| `VIBE_MCP_TOKEN` | – | Required in HTTP mode, at least 32 characters. Bearer token for all `/mcp` calls. |
| `VIBE_IMAGE` | `ghcr.io/lorenzfon/vibeamp:latest` | Image used by `compose.prod.yaml`. |
| `VIBE_DOMAIN` | – | Domain for `compose.prod.yaml`; Caddy obtains the TLS certificate for it. |
| `VIBE_WORKSPACE_PATH` | `./workspace` | Host directory the compose files mount at `/workspace`. |

Pin the Vibe CLI at image build time:

```bash
docker build --build-arg MISTRAL_VIBE_VERSION=3.2.1 -t vibe-mcp .
```

## Development

```bash
make build        # bin/vibe-mcp
make test         # unit tests + integration test against the real Vibe CLI
make test-short   # without the CLI integration test
make http         # local HTTP server on :8765
```

The integration test starts a local OpenAI-compatible stub and runs the real
`vibe` CLI against it. It needs `vibe` on `PATH` and skips itself otherwise,
including under `make test`; Mistral is not contacted.

Locally without Docker:

```bash
export MISTRAL_API_KEY=...
export VIBE_WORKSPACE=$PWD
make run
```

## Limits

- The remaining quota cannot be queried; `vibe_usage` shows only this bridge's
  runs. Costs from `export.json` are indicative.
- `analyze` cannot search the whole repo. It reads the paths you pass; without
  `paths` it has only what is in the prompt.
- A resumed session returns its full history; the last assistant message of the
  run counts as the answer.
- Parallel runs are capped (`VIBE_MAX_CONCURRENT`, default 2), and at most one
  `code`/`refactor` run is active at a time. When the bridge is busy, the tool
  answers immediately with an error instead of waiting.
