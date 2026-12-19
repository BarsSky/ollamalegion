# Bringing the stack up from scratch: one script instead of raw compose

A short procedure for a clean machine that has no `ollama-legion/*` images yet.
Scenarios, profiles and ports — in [deployment-stack.md](deployment-stack.md).

## Why plain `docker compose up -d` is not enough

On a machine without images `up -d` starts building and fails on the identity
guard (R486): the Dockerfiles require the `GIT_COMMIT`, `GIT_COMMIT_FULL` and
`BUILD_DATE` build args, and cppworker also needs `LLAMA_BUILD` and `RPC_PROTO`.
`deployments/.env` does not contain these values and cannot: `env_file` has no
effect on build args, and `.git` never enters the build context. The values are
computed from git by `scripts/build-identity.ps1`, and they can only be passed
through the process environment. That is exactly what `scripts/up-stack.ps1`
does (the bash twin is `scripts/up-stack.sh`).

## Order

```bash
git clone --recurse-submodules <repo> ollamalegion   # the c/llama.cpp submodule is required
cd ollamalegion
cp deployments/.env.example deployments/.env         # once
# in deployments/.env: CPPWORKER_API_TOKEN=<your token> and CUDA_ARCH=<your GPU>
pwsh -File scripts/up-stack.ps1                      # or: ./scripts/up-stack.sh
```

The script checks git, `deployments/.env` and docker, computes the build identity
(commit, date, branch, version), shows which images are missing, and runs
`docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d`.
Compose builds only the missing images, so a second run rebuilds nothing.

## Clean build without prebuilt images (R788)

`docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d` on a machine without
images builds them itself. Compose substitutes identity build args with the value `dev`,
so a clean repository copy **does not fail** on the R486 guard (`FATAL: GIT_COMMIT not supplied`)
— but the image honestly reports `commit=dev`.

To bake in the real commit (it is visible in "Diagnostics → Versions" and in `/api/v1/diag/summary`):

```bash
# Linux / macOS — into the current shell, then build
eval "$(./scripts/build-identity.sh)"
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d

# ...or write once into deployments/.env: compose reads it itself
./scripts/build-identity.sh --write
```

```powershell
# Windows — the same values through PowerShell
pwsh -File scripts/build-identity.ps1 -Service cppworker -BuildArgs   # --build-arg lines
pwsh -File scripts/up-stack.ps1                                        # build/fill in images
```

What is baked in: `GIT_COMMIT` (short SHA), `GIT_COMMIT_FULL`, `GIT_COMMIT_DATE`,
`BUILD_DATE` (UTC build time), `BUILD_AUTHOR`. These are Dockerfile build args, not runtime
variables: they cannot be "delivered" after the build, and an image without them is
considered defective (R486) — which is why the guard stops the build instead of silently
leaving `unknown`.

Without git (an unpacked archive) the values stay `dev`: the build is possible, but marked
as local rather than a release. Releases are made with `scripts/release-all.ps1` — it
computes identity itself.

## Health check

```bash
docker ps --format '{{.Names}}\t{{.Status}}' | grep ol-stack
curl -s http://localhost:18081/api/v1/health
```

The client API is on port `18080`, the admin API and metrics on `18081`, the
WebUI dashboard on `18083`.

## Useful variants

| Task | Command |
|---|---|
| images already built — do not build | `pwsh -File scripts/up-stack.ps1 -NoBuild` (bash: `--no-build`) |
| test build of a single service | `./scripts/up-stack.sh --build-only --services webui --tag local-check-webui` |
| show identity and command only | `./scripts/up-stack.sh --dry-run` |
| git unavailable (source archive) | `--git-commit <sha> --git-commit-full <sha>` |

## Common failures

- `git not found in PATH` — install git or pass the commit flags above.
- `no deployments/.env` — copy `deployments/.env.example` and set the token.
- `CUDA_VERSION does not know sm_120` — with 100/120 in `CUDA_ARCH` set
  `CUDA_VERSION=12.8.0` or drop 100/120 from `CUDA_ARCH`.
