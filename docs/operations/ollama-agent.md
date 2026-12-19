# Separate agent for the Ollama backend

Date: 2026-11-02. Service: `ollama-agent` in `deployments/docker-compose.stack.yml`
(profile `ollama`), image `ollama-legion/agent`.

## Why a separate container

The balancer has two different "observers":

| Agent | Purpose | Where it runs |
| --- | --- | --- |
| built into `cppworker` | llama.cpp worker metrics (slots, VRAM, loads) | inside the worker container |
| `agent` (profile `legacy-agent`) | observer of a physical cppworker | next to the worker |
| **`ollama-agent` (profile `ollama`)** | **Ollama backend**: host GPU load, models (`/api/tags`, `/api/ps`), `ollama serve` launch arguments | on the machine running Ollama |

`ollama-agent` is needed where Ollama itself runs: it has none of our Go code,
so metrics are collected from outside — NVML for the GPU and the Ollama HTTP API for models.

## Its own parameters (no overlap with others)

| Parameter | Default | Comment |
| --- | --- | --- |
| `AGENT_ID` | `ollama-agent` | its own backendId; the cppworker agent uses a different one (`cppworker-gpu-bundled-agent`) |
| `AGENT_PORT` / `AGENT_PUBLIC_PORT` | `18036` | built-in cppworker — 18034, legacy `agent` — 18032 |
| `AGENT_PUBLIC_HOST` | `ollama-agent` | address for the agent's own health check |
| `BACKEND_TYPE` | `ollama` | registration mode |
| `OLLAMA_URL` | `http://host.docker.internal:11434` | **Ollama address**; R392: its host is what the balancer receives as the backend address |
| `NODE_LABELS` | `gpu,ollama` | node labels |
| `AGENT_MAX_CONCURRENT_REQUESTS` | `0` = auto | operator capacity limit |
| `AGENT_WEIGHT` | `1` | balancing weight |
| `COLLECT_INTERVAL` / `HEARTBEAT_INTERVAL` | `15` / `30` s | frequencies |
| `BALANCER_URL` | `http://loadbalancer:18081` | balancer admin API |
| `BALANCER_TOKEN` / `API_TOKEN` | `CPPWORKER_API_TOKEN` | one stack token |

### Important about the Ollama address (R392)

Before R392, for `BACKEND_TYPE=ollama` the agent registered the backend at **its own**
address (`AGENT_PUBLIC_HOST`), so the balancer got "Ollama on the agent's host" and could
not reach it. Now the host is taken from `OLLAMA_URL`.

Rules:

- `OLLAMA_URL=http://192.168.13.5:11434` → the balancer sees backend
  `192.168.13.5:11434` — this address must be reachable **from the balancer**;
- `localhost` / `127.0.0.1` inside the container point to the agent container
  itself, so `AGENT_PUBLIC_HOST` is used for them (set it to an address reachable
  from the balancer);
- for Ollama on the same host as the agent but in another network — set
  `host.docker.internal` (Docker Desktop) or a LAN address.

## Running

On the machine running Ollama (it needs access to its API and to the GPU):

```
OLLAMA_URL=http://<ollama-address>:11434 \
BALANCER_URL=http://<balancer-address>:18081 \
docker compose -f docker-compose.stack.yml --profile ollama up -d ollama-agent
```

or in `deployments/.env`:

```
OLLAMA_URL=http://192.168.13.5:11434
BALANCER_URL=http://192.168.13.12:18081   # if the balancer is on another machine
```

The container needs: `runtime: nvidia` (NVML → host GPU/VRAM) and `pid: host`
(so `ps` sees the `ollama serve` process and its arguments: `num_ctx`, `num_gpu`,
`kv-cache`). Without `pid: host`, Ollama runtime flags will be `default`.

## Capacity (important for Ollama)

If `AGENT_MAX_CONCURRENT_REQUESTS=0` ("auto"), for Ollama the agent cannot
ask for the number of slots (it has no such API), and the balancer receives the
type default — currently **10**. Ollama, however, serves `OLLAMA_NUM_PARALLEL`
requests by default (often 1–4). If left at 10, the balancer will think it can send
ten parallel requests, while Ollama puts them into its internal queue.

Recommendation: set
`OLLAMA_AGENT_MAX_CONCURRENT_REQUESTS = OLLAMA_NUM_PARALLEL` (for example `1`,
if Ollama is configured for one request).
## What the agent sends to the balancer

- registration: `backendId`, `host` (from `OLLAMA_URL`), `ollamaPort`, `agentPort`,
  `backendType=ollama`, `nodeLabels`, capacity, worker token;
- heartbeat (30 s): GPU (usage, VRAM), system (CPU/RAM/disk),
  Ollama: version, `AvailableModels` from `/api/tags`, `RunningModels` from `/api/ps`
  (including `size_vram`), runtime flags (from process arguments or `OLLAMA_*`);
- `OllamaAvailable` — whether Ollama is available as an API.

From these metrics the balancer computes node load (resource-aware) and sees which
models are actually loaded in Ollama memory.

## How to check

```
# 1. Registration: an ollama record with the address from OLLAMA_URL
curl -s -H "X-API-Token: $TOKEN" http://<balancer>:18081/api/v1/backends | jq '.backends[] | select(.id=="ollama-agent")'

# 2. Metrics arrived (GPU, models)
docker logs ol-stack-ollama-agent | tail -20
#   "Registering ollama backend at 192.168.13.5:11434 (agent at ollama-agent)"
```

In the WebUI: "Backends" → `ollama-agent` entry (Ollama type, health, GPU load),
"Monitor" → loaded Ollama models.

Typical errors:

- **backend unhealthy, log says "failed to connect to Ollama"** — `OLLAMA_URL`
  points to the wrong place or Ollama is unreachable from the agent machine;
- **balancer does not see the backend** — check `BALANCER_URL`/token; the agent must
  reach the admin API `:18081`;
- **GPU metrics are zero** — the container was started without `--gpus`/`runtime: nvidia`
  or without `NVML_ENABLED=true`;
- **runtime flags = default** — no `pid: host` (or `ollama serve` is not running
  on this host).
