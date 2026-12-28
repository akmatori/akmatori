<div align="center">

# Akmatori

**Self-hosted, AI-powered AIOps platform for SRE teams.**

Ingests alerts from your monitoring stack, investigates them with LLM agents that reach your
infrastructure through real tools, and reports the likely root cause or what is still unknown,
with suggested next steps.

[![GitHub release](https://img.shields.io/github/v/release/akmatori/akmatori)](https://github.com/akmatori/akmatori/releases/latest)
[![License](https://img.shields.io/github/license/akmatori/akmatori)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25-00ADD8?logo=go&logoColor=white)](go.mod)
[![Docker](https://img.shields.io/badge/images-GHCR-2496ED?logo=docker&logoColor=white)](https://github.com/orgs/akmatori/packages)
[![Discord](https://img.shields.io/badge/Discord-join-5865F2?logo=discord&logoColor=white)](https://discord.gg/fMbAqqp7nY)

[Website](https://akmatori.com) · [Documentation](https://akmatori.com/docs) · [Quick Start](#quick-start) · [Architecture](#architecture) · [Issues](https://github.com/akmatori/akmatori/issues) · [Discord](https://discord.gg/fMbAqqp7nY)

<img width="1440" alt="Akmatori incident view: the agent found the root cause of an HTTP 502 alert" src="docs/assets/incident-view.webp" />

**▶ [Watch the 3-minute demo](https://img.akmatori.com/akmatori-demo-2026-11.mp4)**: a tour of the product, then a real HTTP 502 incident on a Linux server, investigated live (alert to root cause in 2 min 26 s).

<a href="https://img.akmatori.com/akmatori-demo-2026-11.mp4"><img width="600" alt="Watch the 3-minute Akmatori demo" src="docs/assets/demo-poster.webp" /></a>

</div>

## How It Works

1. **An alert fires** — from an Alertmanager, PagerDuty, Grafana, Datadog, or Zabbix webhook, a monitored Slack channel, or a cron schedule.
2. **An agent investigates** — a full LLM agent session queries your infrastructure through gateway tools (SSH, Kubernetes, Zabbix, Grafana, VictoriaMetrics, …) and consults your runbooks and cross-incident memory through built-in search tools.
3. **You get a report** — the likely root cause or what is still unknown, with the evidence, and suggested next steps by priority.
4. **Results land where you work** — findings go to the dashboard and, if you connect them, to your Slack channels. Durable learnings can be saved to memory for the next incident.

## Key Features

- **Multi-LLM**: OpenAI, ChatGPT sign-in for Codex subscriptions, Anthropic, Google, OpenRouter, or any OpenAI-compatible on-prem endpoint (GLM, Kimi, Mistral, LLaMA, …)
- **Multi-source alert ingestion**: Alertmanager, PagerDuty, Grafana, Datadog, and Zabbix webhooks, plus Slack channel monitoring
- **Agentic investigation**: an incident investigation is a full agent session that is told to search your runbooks and past incidents first
- **Reviewed suggestions**: an optional job suggests cron jobs and skill prompt changes from past incidents. Each one waits for your approval in the UI
- **No approval step**: commands and connector actions run without asking you, as far as the connector allows them. Give the agent its own SSH user without write rights and without `sudo` (if you leave the user of a host empty, Akmatori logs in as `root`)
- **Connectors**: one page for everything the agent connects to: tools (monitoring, Kubernetes, SSH, databases, ticketing, HTTP APIs), alert webhooks, messaging (Slack; Telegram, Discord and Zulip for posting) and custom remote MCP servers (URL + token, API key header or OAuth sign-in). Channels and alert webhooks live inside their connector; every enabled connector is available to every skill
- **Guarded SSH**: hosts are read-only by default; per SSH connector you can allow specific commands (`systemctl restart nginx`) on read-only hosts and deny commands (`reboot`) on every host
- **Host notes for the agent**: on the first SSH command of an incident on a host, Akmatori reads the host's `/etc/agents` file and the `agents.d` drop-in directories ([etc-agents.org](https://etc-agents.org), a draft spec) and gives the text to the agent as context: what the machine is for, who owns it, what not to touch. A file counts only if root owns it and group and others cannot write it. If the first command is a write command, it is held once so that the agent reads the notes first. [Details](docs/host-document.md)
- **Pre-merge review**: the GitHub (github.com, GHE.com, Enterprise Server) and Gitea/Forgejo connectors let the agent read a pull request, its changed files, per-file diffs (cut at a byte budget), reviews and repository files, so it can review infrastructure changes (Puppet/Hiera, alert rules) before merge. Repositories can be limited per connector; commenting is off by default
- **Git repositories**: the Git repository connector keeps a read-only, shallow mirror of any git repository (network device configs, runbooks, IaC), fetched every few minutes over https (token) or ssh (deploy key). Agents read it on disk at `/akmatori/repos/<name>` with git and rg: grep every config, see who changed what, diff around the incident start. History is trimmed to a window of days
- **Google Drive and Sheets**: the Google Drive connector signs in as a Google service account and lets the agent search and read Drive files (Docs and Slides as text, Sheets as CSV) and read Sheets ranges. With writes enabled per connector it can append or update Sheets rows, for example to log the results of every check in a shared spreadsheet. The agent sees only the files shared with the service account; it uses the runtime `HTTPS_PROXY` to reach Google
- **Agent messages**: during a run the agent can send a message to a Telegram chat of the Telegram connector (`telegram.send_message`), for example to warn the on-call team before the final answer
- **Cron jobs**: schedule recurring agent investigations that post results to a Channel, each with its own prompt and tool access
- **[Agent Skills](https://github.com/agentskills/agentskills) format**: skills follow the open Agent Skills specification for portability across AI agents
- **Context files**: upload reference documents the agent uses during incident analysis
- **Web dashboard**: manage incidents, skills, tools, and settings through a modern, mobile-responsive UI
- **Self-hosted**: you run Akmatori yourself, and it stores incidents, runbooks and memory in your own database. What the agent reads goes to the LLM you choose, a hosted one or your own

## Supported LLM Providers

| Provider | Models |
|----------|--------|
| **OpenAI** | GPT-6.1 Sol, GPT-6 (Sol / Astra / Luna), GPT-5.6 (Terra / Sol / Luna), GPT-5.5, GPT-5.5 Pro, GPT-5.4, GPT-5.4 Mini, GPT-5.3 Codex, GPT-5 Mini |
| **Codex Subscription** | GPT-6.1 Sol, GPT-6 (Sol / Astra / Luna), GPT-5.6 (Terra / Sol / Luna), subject to your ChatGPT account's access |
| **Anthropic** | Claude Fable 5.1 / 5, Opus 5.5, Sonnet 5.5, Opus 5, Sonnet 5, Opus 4.8 / 4.7, Sonnet 4.6, Haiku 5.5 / 4.5 |
| **Google** | Gemini 3.1 Pro Preview, Gemini 3.5 – 3.8 Flash, Gemini 3.1 Flash Lite, Gemini 3 Flash Preview, Gemini 2.5 Pro / Flash |
| **OpenRouter** | 100+ models from every major lab |
| **Custom / On-prem** | Any OpenAI-compatible endpoint (GLM, Kimi, Mistral, LLaMA, vLLM, …) |

These are examples; the in-app picker shows the current list. API-key providers also accept custom model IDs.

## Quick Start

The recommended install pulls pre-built multi-arch images from GHCR — no `git clone`, no local build.

**Prerequisites:** Docker with Compose v2+, a supported LLM API key, a ChatGPT account with Codex access, or an OpenAI-compatible on-prem endpoint. A Slack App is optional.

1. Download the release assets (compose file + nginx config):

   ```bash
   mkdir akmatori && cd akmatori
   curl -fsSLO https://github.com/akmatori/akmatori/releases/latest/download/docker-compose.yml
   mkdir proxy && curl -fsSL -o proxy/nginx.conf \
     https://github.com/akmatori/akmatori/releases/latest/download/nginx.conf
   ```

2. (Optional) Create an `.env` to pin a specific version, set the admin password in advance or configure a corporate proxy. You can skip this step: the database password and the JWT secret are generated on the first start, and you choose the admin password in step 4.

   ```bash
   cat > .env <<'EOF'
   # AKMATORI_VERSION=1.2.0
   # ADMIN_PASSWORD='choose-a-password'
   # HTTP_PROXY=http://proxy.corp:3128
   # HTTPS_PROXY=http://proxy.corp:3128
   EOF
   ```

   `AKMATORI_VERSION` defaults to `latest`. `ADMIN_PASSWORD` replaces the setup wizard and always wins over a password chosen there. It is read on every start and not saved, so keep it in `.env`. See [Behind an HTTP proxy](#behind-an-http-proxy) for proxy details.

3. **Whoever opens the page first sets the admin password.** So don't let others reach port 8080 before you have done step 4, or set `ADMIN_PASSWORD` in step 2. Then pull and start, and verify all services show "Up":

   ```bash
   docker compose pull
   docker compose up -d
   docker compose ps
   ```

4. Open the web dashboard at `http://localhost:8080`. A one-time setup wizard asks you to choose the admin password (at least 8 characters, at most 72 bytes) and logs you in. The username is `admin`. If you set `ADMIN_PASSWORD` in step 2, there is no wizard: log in with that password.

5. Configure your LLM provider in **Settings → AI models**. For ChatGPT sign-in, follow [Use a Codex subscription](#use-a-codex-subscription).

6. (Optional) Connect Slack:
   - **Connectors → Add → Browse connectors → Slack** to register your bot/signing/app tokens.
   - On the Slack connector, **Channels → New channel** to attach posting and listening destinations. Tick `is_default_post` on the channel that should receive alerts when an alert source does not pin one explicitly. `can_post` / `can_listen` decide whether the channel appears in the alert-source picker or is monitored for inbound mentions.

7. (Optional) Schedule recurring runs in **Cron Jobs**: pick a schedule, write a prompt, choose whether the run may call your connector tools and which built-in tools it gets, and point it at one of your Channels. Every tick runs as a full agent investigation under the `cron-agent` system skill.

### Use a Codex subscription

1. Enable device code authorization in ChatGPT security settings or ask your workspace admin to enable it. [OpenAI authentication guide](https://developers.openai.com/codex/auth#preferred-device-code-authentication-beta)
2. In **Settings → AI models**, click **Add Configuration**, select **Codex Subscription**, and click **Connect ChatGPT**. Open the device sign-in link and enter the displayed code.
3. Choose a model, save the configuration, and click **Activate**. You can also use a connected Codex configuration as a fallback.

Each Akmatori installation shares one ChatGPT account across its Codex configurations. The worker refreshes the OAuth credentials as needed. **Reconnect** replaces the account after successful approval and **Disconnect** removes its saved credentials from the worker.

ChatGPT is the only subscription that Akmatori supports; the other hosted providers need an API key. Codex configurations use the quota of your ChatGPT plan, which is separate from OpenAI API credits.

If you marked another configuration as the fallback, Akmatori uses it when a run starts and the worker finds that the saved sign-in is missing or cannot be refreshed, and logs the switch. The fallback can be a paid API key, so these runs can cost money. Once Akmatori knows that the account is disconnected, for example after **Disconnect**, new runs on an active Codex configuration fail without using the fallback until you connect ChatGPT again or activate another configuration.

Docker Compose preserves the worker's credential file in the `agent_sessions` volume. The default Helm chart uses an ephemeral worker volume, so a replacement pod requires signing in again. The worker stores this file with owner-only permissions. Processes running as the worker user, including its shell tools, share that filesystem access.

### Upgrade

Read the [release notes](https://github.com/akmatori/akmatori/releases) first: some releases need a new `docker-compose.yml` or a database backup. Then bump `AKMATORI_VERSION` in `.env` (or leave it unset to track `latest`) and:

```bash
docker compose pull
docker compose up -d
```

### Uninstall

This deletes Akmatori with **all its data**: database, settings, API keys and incidents. Run it in the folder with `docker-compose.yml`:

```bash
docker compose down -v --remove-orphans
docker run --rm -v "$PWD/akmatori_data:/data" alpine:3.19 find /data -mindepth 1 -delete
rmdir akmatori_data
```

The first command removes the containers, networks and volumes. On Linux, the files in `akmatori_data` usually belong to the users of the containers (UID 1000 and 1001) and not to you. So a container deletes them, and you need no `sudo`.

The images stay on the machine. To delete Akmatori's own:

```bash
docker rmi -f $(docker images -q 'ghcr.io/akmatori/*' | sort -u)
```

For the Helm chart, see [docs/kubernetes.md](docs/kubernetes.md#uninstall).

### Kubernetes

The Helm chart ([`charts/akmatori`](charts/akmatori)) installs the same services and images. Each release publishes it to GHCR:

```bash
helm upgrade --install akmatori oci://ghcr.io/akmatori/charts/akmatori --version 0.6.0 \
  --namespace akmatori --create-namespace --wait
kubectl -n akmatori port-forward svc/akmatori 8080:80
```

See [docs/kubernetes.md](docs/kubernetes.md) for Ingress, external PostgreSQL, proxies and upgrades.

### Behind an HTTP proxy

<details>
<summary>Corporate proxy setup — image pulls and runtime egress</summary>

There are two independent concerns: pulling images through the proxy (a Docker daemon setting) and the running services egressing through the proxy at runtime (a compose `environment:` setting). Both must be configured or you'll get stuck partway through.

#### A. Pulling images through the proxy

This is a Docker daemon-level setting — compose can't fix it from inside the file.

**Linux + systemd:**

```ini
# /etc/systemd/system/docker.service.d/http-proxy.conf
[Service]
Environment="HTTP_PROXY=http://proxy.corp:3128"
Environment="HTTPS_PROXY=http://proxy.corp:3128"
Environment="NO_PROXY=localhost,127.0.0.1,.svc,.local"
```

Then:

```bash
sudo systemctl daemon-reload
sudo systemctl restart docker
```

**Docker Desktop (macOS / Windows):** Settings → Resources → Proxies.

**Allowlist note:** your corporate proxy allowlist must include `pkg-containers.githubusercontent.com` alongside `ghcr.io`. GHCR stores image manifests on `ghcr.io` and the actual blob layers on `pkg-containers.githubusercontent.com` — the most common GHCR-through-corporate-proxy footgun is "manifest pulls but blob downloads hang."

#### B. Runtime egress through the proxy

Set `HTTP_PROXY` / `HTTPS_PROXY` once in your `.env` (or in the shell that runs `docker compose up`); the `api`, `mcp-gateway`, and `agent` containers inherit them via the compose file. The default `NO_PROXY` bypasses internal service-to-service traffic (api↔postgres, agent↔gateway, etc.) so internal hops never hit the corporate proxy.

```dotenv
# .env
HTTP_PROXY=http://proxy.corp:3128
HTTPS_PROXY=http://proxy.corp:3128
# NO_PROXY defaults to the internal service names; override only if you need to add hosts.
```

The runtime `HTTP_PROXY` covers the API server's outbound calls (Slack), the agent worker's LLM API calls, and the MCP Gateway's HTTP-connector tools. Remote MCP servers (custom connectors) are reached directly, never through the env proxy: the gateway checks the resolved destination address (no loopback, link-local or cloud metadata addresses; set `MCP_BLOCK_PRIVATE_NETWORKS=true` to also refuse private ranges). The MCP Gateway's built-in monitoring/CMDB tools (Zabbix, Grafana, VictoriaMetrics, PagerDuty, NetBox, Kubernetes, Catchpoint, Jira, GitHub) ignore the env-var proxy by design and have their own per-tool proxy toggle in **Settings → Proxy**; the Gitea tool always connects directly; the Google Drive tool uses the runtime `HTTPS_PROXY` (Google is a fixed public endpoint, like the LLM APIs); git repository mirrors are fetched by the API server directly, never through the env proxy (the destination address is checked and pinned), so the git host needs direct egress — enable those if your monitoring endpoints also need to go through the corporate proxy.

</details>

## Architecture

Akmatori uses a secure multi-container architecture:

```
┌─────────────────┐     ┌─────────────────┐     ┌─────────────────┐
│  Alert Sources  │────▶│    API Server   │◀───▶│   PostgreSQL    │
│  (Prometheus,   │     │  (Go backend)   │     │   (incidents,   │
│   PagerDuty,    │     │                 │     │   credentials)  │
│   Datadog...)   │     │                 │     └─────────────────┘
└─────────────────┘     │                 │
┌─────────────────┐     │                 │
│  Slack Bot      │◀───▶│                 │
└─────────────────┘     └────────┬────────┘
                                 │ WebSocket
                                 ▼
                        ┌─────────────────┐     ┌─────────────────┐
                        │  Agent Worker   │◀───▶│   MCP Gateway   │
                        │  (pi-mono)      │     │  (SSH, APIs,    │
                        │                 │     │   runbooks,     │
                        │                 │     │   memory)       │
                        └────────┬────────┘     └─────────────────┘
                                 │
                                 ▼
                        ┌─────────────────┐
                        │  LLM Providers  │
                        │  (OpenAI,       │
                        │   Anthropic,    │
                        │   Google, etc.) │
                        └─────────────────┘
```

**Security by design:**

- The agent worker has no database credentials
- The MCP Gateway loads the credentials for connector tools
- Network isolation between containers
- API keys passed per-incident via WebSocket

**Runbook and memory search:** runbooks and cross-incident memory live in Postgres. The agent reaches them through built-in MCP Gateway tools: `runbooks.search` / `runbooks.get` for SOP lookup, `memory.search` / `memory.get` for prior-incident recall, and `memory.write` / `memory.delete` to record durable findings. Search is ranked keyword search (BM25) with no extra LLM calls. Operator-written memories are never changed by the agent.

## Development

Working on Akmatori itself? Build from source with the dev override, which restores the per-service `build:` blocks:

```bash
git clone https://github.com/akmatori/akmatori.git
cd akmatori
cp .env.example .env   # optional: set ADMIN_PASSWORD to skip the setup wizard
make dev               # docker compose -f docker-compose.yml -f docker-compose.dev.yml up -d --build
```

`make dev` is the canonical maintainer entry point. The base `docker-compose.yml` alone has only `image:` references (the end-user pull flow); the `docker-compose.dev.yml` override adds the `build:` blocks back. Without the `-f docker-compose.dev.yml` argument, `docker compose build` is a no-op against a release install.

## Documentation

- [Getting Started](https://akmatori.com/docs/getting-started)
- [Architecture](https://akmatori.com/docs/architecture)
- [Alert Integrations](https://akmatori.com/docs/integrations)
- [API Reference](https://akmatori.com/docs/api)
- [Skills Guide](https://akmatori.com/docs/skills)

**Self-hosted API docs:** every install serves interactive documentation — Swagger UI at `http://localhost:8080/api/docs` and the raw OpenAPI 3.1 spec at `http://localhost:8080/api/openapi.yaml` (no login needed, but only after the admin password is set).

## Community

Questions, setup help, and feature ideas: join the [Akmatori Discord](https://discord.gg/fMbAqqp7nY).
Ask in `#help`, share your skills in `#skills-and-runbooks`, and talk about the code in `#dev`.

## Contributing

Contributions are welcome! Start with [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md) and the
[`good first issue`](https://github.com/akmatori/akmatori/labels/good%20first%20issue) label.

## License

Licensed under the [Apache License 2.0](LICENSE).
