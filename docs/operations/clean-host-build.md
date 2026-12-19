# Building and starting the stand on a CLEAN host (no images)

Date: 2026-11-30. Audience: anyone bringing the stand up from scratch — on a new machine, after
`docker system prune`, or in a CI runner without an image cache.

WHY THIS DOCUMENT. Local images `ollama-legion/*` are **not in any registry**:
`docker compose up -d` on a clean host tries to *pull* them and fails with
`authorization failed`. The order "build first, then bring up" is mandatory, not
"just in case". The second blocker is building `cppworker`: its Dockerfile requires
the `LLAMA_BUILD` build argument and fails with `FATAL: LLAMA_BUILD not supplied` if
it is not derived from the submodule.

## 1. Prerequisites

| Item | Check |
| --- | --- |
| Docker + compose v2 | `docker --version`, `docker compose version` |
| NVIDIA driver and runtime | `nvidia-smi`, `docker info` → `Runtimes: nvidia` |
| llama.cpp submodule | `git -C c/llama.cpp rev-parse --short HEAD` (otherwise `cppworker` cannot be built) |
| Environment file | `cp deployments/.env.example deployments/.env` (use your own token/passwords) |
| Disk | ≥ 60 GB free for images (trainer torch image ~15 GB, cppworker ~7 GB) |
| Network | pip/torch and CUDA bases are downloaded during the first build |

`deployments/.env.example` was checked on a "blank host": `docker compose --env-file
deployments/.env.example --profile all config --quiet` passes without mandatory
unset variables (R809).

## 2. One command (Windows)

```powershell
pwsh -File scripts/clean-host-build.ps1            # identity → build all → up -d
pwsh -File scripts/clean-host-build.ps1 -SkipBuild # only start (images already exist)
pwsh -File scripts/clean-host-build.ps1 -NoUp      # only build
```

The script does exactly three things: computes identity (`scripts/build-identity.ps1`:
`GIT_COMMIT*`, `BUILD_DATE`, `LLAMA_BUILD`, `LLAMA_BUILD_DATE`, `RPC_PROTO`),
exports it into the compose environment, and runs
`docker compose -f deployments/docker-compose.stack.yml --profile all build`,
then `up -d`.

## 3. The same manually (Linux/macOS)

```bash
cd deployments
cp -n .env.example .env                 # use your own tokens
export GIT_COMMIT=$(git -C .. rev-parse --short HEAD)
export GIT_COMMIT_FULL=$(git -C .. rev-parse HEAD)
export GIT_COMMIT_DATE=$(git -C .. log -1 --format=%cI)
export BUILD_DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
export LLAMA_BUILD=$(git -C ../c/llama.cpp rev-parse --short HEAD)
export LLAMA_BUILD_DATE=$(git -C ../c/llama.cpp log -1 --format=%cs)
export RPC_PROTO=$(grep -o 'RPC_PROTO_VERSION[^0-9]*[0-9.]*' ../c/llama.cpp/ggml/include/ggml-rpc.h | head -1 | grep -o '[0-9.]*$')
docker compose -f docker-compose.stack.yml --profile all build
docker compose -f docker-compose.stack.yml --profile all up -d
```

## 4. Profiles

`--profile all` — the whole stand with modules: `loadbalancer`, `webui`, `cppworker-gpu`,
`imageworker`, `mediaworker`, `trainer`, `gguf-reexport` (7 services).
Profiles `full`/`worker`/`balancer`/`media`/`train`/`reexport`/`rpc-node`/`ollama`/
`legacy-agent` are kept — the matrix is in `deployments/README.md`.

Important: `all` does not include `rpc-node` (that is a donor node on ANOTHER machine) or
`agent`/`ollama-agent` (external Ollama backends) — they are not part of the default stand.

## 5. What was verified live (2026-11-30, R809)

| Check | Result |
| --- | --- |
| `docker compose ... --profile {balancer,worker,full,media,train,reexport,rpc-node,legacy-agent,ollama} config --quiet` | OK for every profile |
| `--profile all config --quiet` and `--dry-run up -d` | OK; set is 7 services; images are built |
| `docker compose --profile all build --no-cache loadbalancer` | built from scratch (layer by layer, no cache) |
| `docker build --check` on Dockerfiles | balancer, webui, mediaworker, trainer (torch target), gguf-reexport, agent — "no warnings"; **cppworker.gpu** — linter warning on `ENV HF_TOKEN=""` (`SecretsUsedInArgOrEnv`), does not block the build |
| `--env-file .env.example` (without a ready `.env`) | `config --quiet` passes |

Traps that did NOT appear in this check, but did earlier:
`docker compose build imageworker` without the compose target builds the wrong variant
(CUDA arch) — build through compose; rebuilding `cppworker` after changing the
llama.cpp commit redownloads CUDA bases; rebuilding the trainer image after changing
`GIT_COMMIT` pulled torch (~2.5 GB) — fixed by moving `COPY` in the Dockerfile
(R803).

## 6. If something is wrong

| Symptom | Cause and action |
| --- | --- |
| `authorization failed` on `up -d` | local images do not exist and there is nowhere to `pull` from — run the build step (`--profile all build`) |
| `FATAL: LLAMA_BUILD not supplied` | `cppworker` build without `-ExtraEnv`/export from `build-identity.ps1`; do not set it by hand "by eye" — the version must match on all layout nodes |
| `GIT_COMMIT not supplied` | the same: identity was not exported |
| Build fails on disk space | torch/CUDA bases; free ≥ 60 GB or build profiles one at a time |
| Donor node is not visible in the layout | the donor needs the same `llama.cpp` (compare `/api/info` → `llama_build`) and the RPC server enabled (`CPPWORKER_RPC_SERVER_ENABLED=true`, port 50052) |

## 7. Related documents

- [deployment-stack.md](deployment-stack.md) — profiles, ports, remote nodes
- [docker-compose-guide.md](docker-compose-guide.md) — which compose file is responsible for what
- [docker-disk-full.md](docker-disk-full.md) — when disk space runs out
- [trainer.ru.md](trainer.ru.md) — training module (the torch image is built here as well)
