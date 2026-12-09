# VibeAmp

VibeAmp exposes Mistral Vibe to Amp as an MCP server. It is written in Go, runs
as a Docker container, and hands coding, refactoring, and analysis tasks to the
Vibe CLI. Every delegation runs through the Vibe CLI itself, not through the
chat API directly.

```
Amp ──MCP (stdio or HTTP)──> vibe-mcp ──exec──> vibe … --output streaming -p   (prompt on stdin)
                                 │                        │
                                 │                        └──> Mistral API
                                 └──> usage.jsonl (runs, tokens, cost)
```

## Tools

| Tool | Purpose |
| --- | --- |
| `vibe_analyze` | Reads code and returns findings with file and line references. Start with `prompt` and focused `paths`. |
| `vibe_code` | Implements a change in the mounted workspace and can run tests. Set `refactor: true` to preserve behavior. Hidden when `VIBE_READ_ONLY=true`. |
| `vibe_usage` | Reports CLI version, credential source, workspace, active runs, and recorded usage. It does not validate the API key or report the remaining Mistral quota. |

Migrating from `vibe_delegate`: use `vibe_analyze` for `task: "analyze"` or
`vibe_code` for `task: "code"`. For `task: "refactor"`, use `vibe_code` with
`refactor: true`. Drop `task` from the arguments and refresh Amp's tool list.

Both delegation tools accept `prompt`, optional `paths` relative to `workdir`, and
optional model, thinking, and run limits. `workdir` is relative to the bridge's
workspace, which may differ from Amp's checkout on a remote server. Give Vibe a
self-contained brief: it cannot see the Amp thread. Analysis can list directories
but has no content search, so pass the relevant files rather than the whole repo.

Results include `answer`, `outcome`, `session_id`, usage, and any detected Git
changes as paths relative to `workdir`. Check the diff yourself before accepting
edits. Saved remote MCP definitions return these fields directly in Amp's
`code_exec`; text-only clients receive a short summary.

Calls wait for completion. The bridge sends MCP progress with tool names and a
15-second heartbeat when the client supplies a progress token. This does not
override client or proxy deadlines. For a long task, delegate a bounded slice
with `time_limit_seconds` (30–3600, default 900) and `max_turns` (1–60, default 12).
If the result includes a `stop_reason` and `session_id`, inspect partial edits,
then resume with that ID and the same `workdir`. On disconnect the bridge
requests a graceful stop, but the client may never receive the session ID.
Inspect the working tree and check `vibe_usage` before retrying a write.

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
stores it in `usage.jsonl` under `VIBE_HOME`.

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

The image already contains the Vibe CLI, so there is nothing else to install.
In this stdio setup the only required setting is `MISTRAL_API_KEY`.

1. Create a key under [Code › Vibe CLI](https://chat.mistral.ai/code/extensions).
2. Create `.env` and set `MISTRAL_API_KEY` in it:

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

If you only use Vibe occasionally, follow [Amp's MCP recommendation](https://ampcode.com/docs/customize/mcp#mcp-best-practices):
put the `vibe` server entry above directly in a skill's `mcp.json` next to its
`SKILL.md` (omit the outer `amp.mcpServers` key). Amp exposes the tools only
when you load the skill. For an always-available workspace configuration, use
`.amp/settings.json` and approve it when prompted. `amp mcp doctor vibe` checks
discovery. In an orb, Docker, the checkout and credentials must be available to
the orb executor; it cannot read the settings or mounts on your own machine.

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
- Every `/mcp` call needs `Authorization: Bearer <VIBE_MCP_TOKEN>`; the token must be
  at least 32 characters. Generate one with `openssl rand -hex 32`.

Without `VIBE_MCP_TOKEN` the container exits with an error instead of starting
a code-running service unprotected.

For an Amp executor on the same machine, use this `amp.mcpServers` entry
with `VIBE_MCP_TOKEN` set in Amp's environment. Do not commit the token itself.

```json
{
  "amp.mcpServers": {
    "vibe": {
      "url": "http://127.0.0.1:8765/mcp",
      "headers": { "Authorization": "Bearer ${VIBE_MCP_TOKEN}" }
    }
  }
}
```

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

`.env` for production needs three values:

```bash
MISTRAL_API_KEY=...
VIBE_MCP_TOKEN=...   # openssl rand -hex 32
VIBE_DOMAIN=vibe.example.com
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
amp mcp remote --personal check Vibe
amp mcp remote --personal tools Vibe --refresh
```

Saved remote definitions connect from Amp's servers and work across clients.
For a write-enabled server, set `vibe_code` to **Ask First** in Integrations &
MCP and turn off **Use in Multiplayer Threads** unless you intend to share
access to the mounted workspace. VibeAmp uses a static bearer token; it does
not accept OAuth or Amp workload identity tokens.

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

## Hosting on Amp Boxes

[Amp Boxes](https://ampcode.com/docs/boxes) build from a pushed branch on a
Linux x64 build machine. The [Box config](.amp/box.yaml) ships only the release:
the Go bridge, Vibe CLI, bundled Python and their launchers. The build uses `uv`
and downloads Go and Python; the Box needs no Docker, Caddy, Go, Python or Vibe
installation. Amp provides HTTPS and the service's `PORT`.

For a future deployment on an existing Box:

1. Deploy the reviewed branch with `amp boxes deploy --on <namespace>/<box> --name vibeamp --branch <branch> --public` from the VibeAmp checkout. Public routing is required for headless MCP; the application still authenticates `/mcp`.
2. Set `MISTRAL_API_KEY` and `VIBE_MCP_TOKEN` as **deployment secrets**, not build variables or YAML values. Use `amp secrets set <NAME> --box <namespace>/<box> --deployment vibeamp --secret --data-file <path>` on your machine, or ask Amp to set them in a masked dialog. The first deploy can fail to start until both secrets exist; deploy again after setting them. Use a distinct token of at least 32 characters, for example from `openssl rand -hex 32`.
3. Put the target repositories in `workspace/` under the deployment's data directory. That directory starts empty: the Box release does not include the VibeAmp checkout. Repositories, Vibe sessions and the usage ledger persist across releases. Only put trusted repositories there, keep credentials out of the workspace, and set `VIBE_READ_ONLY=true` as a deployment environment variable if you only need analysis.
4. Check `https://<deployment>--<namespace>.onamp.dev/healthz`, then register the `/mcp` URL as a saved remote server:

   ```sh
   amp mcp remote --personal add VibeBox 'https://vibeamp--<namespace>.onamp.dev/mcp' \
     --auth bearer --bearer-token-file /path/to/vibe-token
   amp mcp remote --personal check VibeBox
   amp mcp remote --personal tools VibeBox --refresh
   ```

A **private Box app** requires an Amp browser session before requests even
reach VibeAmp. The bearer token does not bypass that gate, so saved remote MCP
definitions and other headless clients cannot use it with bearer auth alone.
`amp boxes sign-in` can provide a short-lived session for manual checks; it is
not a lasting MCP credential. If workspace policy disallows public Box apps,
use one of the other hosting options for headless MCP.

## Security

- `vibe_code` runs with `--auto-approve` and `--trust`. Vibe can run
  arbitrary shell commands in the container, write to the mounted repository,
  and load its `.vibe/` configuration including MCP servers. Mount only
  repositories you trust with this, and never your home directory.
- `vibe_analyze` disables editing and shell tools and runs without `--trust`. A
  `.vibe/config.toml` in the repo is therefore not loaded and cannot start MCP
  servers.
- The prompts forbid commits, pushes, and history rewrites. The container also
  has no Git credentials, so it cannot push.
- `VIBE_READ_ONLY=true` removes `vibe_code` from tool discovery and rejects
  write runs. This setting is not a filesystem sandbox.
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
- The bearer token is not passed to the Vibe process as an environment variable.
  That is hygiene, not protection: a `code` run executes under the same UID and
  can read the bridge's `/proc/<pid>/environ` and `MISTRAL_API_KEY`. The
  container boundary does not protect against a malicious repo or prompt. Expose
  `vibe_code` publicly only with a trusted workspace, ideally with
  restricted network egress.

## Configuration

Only `MISTRAL_API_KEY` is always required. HTTP mode and both compose files
also need `VIBE_MCP_TOKEN`, and `compose.prod.yaml` needs `VIBE_DOMAIN`.
Everything else has a default that works in the image and the compose files.

| Variable | Default | Meaning |
| --- | --- | --- |
| `MISTRAL_API_KEY` | – | Required. Key from Code › Vibe CLI. |
| `VIBE_MCP_TOKEN` | – | Required in HTTP mode, at least 32 characters. Bearer token for all `/mcp` calls. |
| `VIBE_DOMAIN` | – | Required for `compose.prod.yaml`; Caddy obtains the TLS certificate for it. |
| `VIBE_WORKSPACE_PATH` | `./workspace` | Host directory the compose files mount at `/workspace`. |
| `VIBE_MODEL` | Vibe default | Default model alias, for example `mistral-medium-3.5`. |
| `VIBE_READ_ONLY` | `false` | Forbids writing tasks. |
| `VIBE_MAX_CONCURRENT` | `5` | Parallel runs (1–16); at most one `code`/`refactor` run. |
| `VIBE_MAX_TURNS` | `12` | Default turn limit (1–60). |
| `VIBE_TIME_LIMIT` | `900` | Default time limit in seconds (30–3600). |
| `VIBE_IMAGE` | `ghcr.io/lorenzfon/vibeamp:latest` | Image used by `compose.prod.yaml`. |
| `VIBE_MCP_HTTP` | stdio; `:8765` in the compose files | HTTP listen address. Empty means stdio. |
| `VIBE_WORKSPACE` | working directory, `/workspace` in the image | Root in which tasks may run. |
| `VIBE_HOME` | `~/.vibe`, `/data/vibe` in the image | Vibe configuration, sessions, usage ledger. |

The image installs the latest Vibe CLI at build time. Pin a version instead:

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

Locally without Docker, install the Vibe CLI first:

```bash
uv tool install mistral-vibe
export MISTRAL_API_KEY=...
make run          # the current directory is the workspace
```

## Limits

- The remaining quota cannot be queried; `vibe_usage` shows only this bridge's
  runs. Costs from `export.json` are indicative.
- Analysis does not search file contents; `paths` focuses file discovery and
  does not act as a filesystem access boundary.
- Parallel runs are capped (`VIBE_MAX_CONCURRENT`, default 5), and at most one
  `code`/`refactor` run is active at a time. When the bridge is busy, the tool
  answers immediately with an error instead of waiting.
