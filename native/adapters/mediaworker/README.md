# mediaworker native adapter (C++17)

Status: built-in synthetic media job service + opt-in balancer self-registration
(2026-12-25). This is the native `mediaworker` adapter; the Go worker
(`cmd/mediaworker`) remains the reference and fallback. The common runtime is
[`native/worker-runtime`](../../worker-runtime/README.md); its files are not
modified by this module.

## Scope

Implemented in this increment:

- `MediaWorkerAdapter : ol::worker_runtime::WorkerAdapter` with `name() ==
  "mediaworker"`;
- `GET /health` — public, `status: "ok"` and `active` from the common
  `JobStore`;
- `GET /api/version` — Go-shaped service/version identity fields;
- `GET /api/media/capabilities` — built-in synthetic engines, `source:
  "builtin"`, `cancel: "queued+running"` and limits;
- `MediaJobService` — adapter-owned job service on the common `JobStore` with a
  bounded worker queue (`max_active` bounds queued+running), job creation,
  progress, cancellation and artifact records;
- built-in synthetic engines:
  - `mock-audio` / `mock-tone` → `wav`;
  - `mock-mesh` / `mock-cube` → `glb`;
- Go-like model resolution: empty model selects the kind's default, and
  `engine/model`, a bare model id or a bare engine id are accepted; unknown
  format/model, kind mismatch and unsupported model format are rejected
  explicitly;
- minimal valid WAV/GLB artifacts ported from `internal/genartifact` and written
  to `artifacts_dir/<job>/`;
- routes `POST/GET /api/media/jobs`, `GET /api/media/jobs/{id}`,
  `DELETE /api/media/jobs/{id}`, `GET /api/media/artifacts/{job}/{name}`;
- opt-in balancer self-registration through the common
  `ol::worker_runtime::RegistrationSession`;
- CMake static library `ol_mediaworker_adapter` and three CTest executables.

Explicitly out of scope:

- external engine catalog (`config/media-engine-catalog.json`), HTTP engine
  clients, engine lifecycle, VRAM probing, engine selection beyond the built-in
  two;
- `/api/media/engines` and `/api/media/hf` admin surfaces, HF/weight store and
  downloads;
- job slices `/jobs/{id}/log` and `/jobs/{id}/progress`, job filters/limits,
  job-card views, admission/refusal gates beyond validation and queue-full, and
  full `genapi` parity (for example Range/HEAD artifact serving);
- common identity/ldflags loading (commit/build-date fields), env/flag binding,
  logging, registration status/observability and a standalone executable.

The adapter uses the common runtime for transport, routing, auth and job
storage. It contains no host-, GPU- or model-specific values.

## Routes

| Method | Path | Auth | Response |
|---|---|---|---|
| `GET` | `/health` | public | `200` JSON `{"status":"ok","active":N}` |
| `GET` | `/api/version` | common `ApiAuth` | `200` identity JSON |
| `GET` | `/api/media/capabilities` | common `ApiAuth` | `200` capabilities JSON |
| `POST` | `/api/media/jobs` | common `ApiAuth` | `202` job card + `Location`; `400`/`429`/`500` nested error |
| `GET` | `/api/media/jobs` | common `ApiAuth` | `200` `{jobs,count,stats}` |
| `GET` | `/api/media/jobs/{id}` | common `ApiAuth` | `200` job card; `404` |
| `DELETE` | `/api/media/jobs/{id}` | common `ApiAuth` | `200` job card; `404`/`409` |
| `GET` | `/api/media/artifacts/{job}/{name}` | common `ApiAuth` | `200` file; `400`/`404`/`410` |

The common router is exact-path against the path part (queries ignored) and
method-aware:

- `/api/media/jobs/{id}` and `/api/media/artifacts/{job}/{name}` use prefix
  routes; trailing slashes are trimmed for id/name extraction like Go;
- wrong methods return `405` with `Allow` (`GET, POST` for
  `/api/media/jobs`; `GET, DELETE` for a job id; `GET` for an artifact);
- unknown paths, `/api/media/engines`, `/api/media/hf`, job slices and
  `/api/media/capabilities/` return `404`;
- `HEAD` is not registered in this increment.

Auth is enforced by the common runtime before routing for every non-`/health`
request, so unknown paths and wrong methods also return `401` without a token.
See [Auth decision](#auth-decision).

### `GET /health`

Mirrors the Go `genapi` health contract:

```json
{
  "status": "ok",
  "active": 0
}
```

`active` is `JobStore::active()` (queued + running). It is `0` before any job,
increases while jobs are queued/running and returns to `0` after terminal
states. `/health` stays public and does not depend on the worker token.

### `GET /api/version`

Go `genapi.handleVersion` returns `pkg/version.About.Fields()` and adds
`service` from `About.Service`. With only `MediaWorkerConfig::service` and
`::version` available, the Go-shaped response is:

```json
{
  "service": "mediaworker",
  "build_service": "mediaworker",
  "build_version": "0.1.0-native-skeleton",
  "build": "0.1.0-native-skeleton"
}
```

- `build_version` / `build` carry the version; the Go genapi version endpoint
  has no plain `version` key. `build_service` and `service` carry the service.
- Empty `service` / `version` values are omitted (including the summary `build`
  field), matching `About.Fields()` not publishing empty/"unknown" values.
- Commit, commit date, build date, author, image tag and llama/RPC fields are
  omitted because the skeleton has no common identity/ldflags loader yet. They
  must not be invented.

### `GET /api/media/capabilities`

Mirrors `cmd/mediaworker`: `registry.Capabilities()` (`source`, `engines`,
`formats`) plus `surface`, `kind`, `version`, `cancel` and `limits`:

```json
{
  "surface": "/api/media",
  "kind": "media",
  "version": "0.1.0-native-skeleton",
  "source": "builtin",
  "cancel": "queued+running",
  "engines": [
    {
      "id": "mock-audio",
      "kind": "audio",
      "protocol": "builtin_mock",
      "status": "ready",
      "cancelGenerating": true,
      "models": [
        {
          "id": "mock-tone",
          "formats": ["wav"],
          "vramEstimateMb": 512,
          "default": true
        }
      ]
    },
    {
      "id": "mock-mesh",
      "kind": "mesh",
      "protocol": "builtin_mock",
      "status": "ready",
      "cancelGenerating": true,
      "models": [
        {
          "id": "mock-cube",
          "formats": ["glb"],
          "vramEstimateMb": 512,
          "default": true
        }
      ]
    }
  ],
  "formats": {
    "audio": ["wav", "flac", "mp3"],
    "mesh": ["glb", "obj", "stl"]
  },
  "limits": {
    "maxActive": 8,
    "formats": ["wav", "glb"],
    "vramEstimateMb": 512
  }
}
```

- `source` is always `"builtin"` while only the two synthetic engines exist.
- `formats` is the Go `kindFormats` table; `limits.formats` is the union of
  formats actually offered by enabled engines (wav/glb). `limits.maxActive` is
  the effective `MediaJobConfig::max_active` (0 is normalized to the common
  `JobStore` default of 32).
- `limits.vramEstimateMb` is the maximum model estimate (512), read by the
  balancer media gate. No GPU probe or external model data is involved.
- Empty engine lists, external catalog entries and source/HF metadata are not
  invented.

## Media job contract

### `POST /api/media/jobs`

The body must be a JSON object. It is the same body `mediaengine.Factory`
accepts; `model`, `format`, `steps`, `prompt`, `lyrics`, `durationSec`, `seed`
and unknown fields are preserved in `job.params`.

Resolution mirrors Go `mediaengine.Registry.Resolve`:

1. `format` is trimmed and normalized: `""`/`"wav"`/`"audio"` → `wav`,
   `"mesh"`/`"3d"`/`"glb"` → `glb`; other names are accepted only if a built-in
   engine can write them (the built-in engines only write wav/glb, so `flac`,
   `mp3`, `obj`, `stl` and unknown formats are rejected by resolution).
2. Format selects the kind (`wav` → audio, `glb` → mesh).
3. Empty `model` selects the default model of the first engine of that kind
   (`mock-audio/mock-tone` for wav, `mock-mesh/mock-cube` for glb).
4. A non-empty `model` may be:
   - `engine/model` — the engine must exist, have the format's kind, contain the
     model and the model must list the canonical format;
   - a bare model id — searched among engines of the format's kind;
   - a bare engine id — selects the engine's default model.
5. `mock-audio/mock-tone` and `mock-mesh/mock-cube` are the only accepted
   references. Unknown engine/model/format, kind mismatch, engine-model missing
   and model-format unsupported all return `400`.

The resolved reference is written back into the body as `model` (the
`engine/model` reference) and `engine` (the engine id), so the job card
shows what was really selected. `format` and `steps` are not rewritten (same as
Go). `steps` defaults to the model's `Steps` (0 for the built-ins) and then to
`MediaJobConfig::mock_steps` (4).

Success is `202` with the newly created job card (state `queued`) and
`Location: /api/media/jobs/<id>`. Error shapes follow `genapi.writeError`:

```json
{"error":{"code":"bad_request","message":"unknown model \"sdxl\" ..."}}
```

- `400 bad_json` — malformed/absent JSON or a non-object body;
- `400 bad_request` — model/format resolution or validation failure;
- `429 queue_full` — queued+running already reached `max_active` (Go's media
  default queue-full status; message is English in this increment);
- `500 create_failed` — unexpected `JobStore`/worker start failure.

The message text is English; `error.code` and the HTTP statuses match the
`genapi` contract.

### Job card, list and progress

The card is the common `ol::worker_runtime::job_to_json` shape (the same fields
as `genjob.Job`):

```json
{
  "id": "job-0123456789abcdef",
  "kind": "media",
  "model": "mock-audio/mock-tone",
  "state": "completed",
  "stage": "completed",
  "progress": 100,
  "params": {"format": "wav", "model": "mock-audio/mock-tone", "engine": "mock-audio"},
  "artifacts": [{"name": "output.wav", "format": "wav", "size": 88244}],
  "createdAt": "2026-12-25T00:00:00Z",
  "startedAt": "2026-12-25T00:00:00Z",
  "finishedAt": "2026-12-25T00:00:00Z"
}
```

- States are `queued`, `running`, `completed`, `failed`, `canceled`.
- Stages: each progress update uses `stages[0]` until the final step and
  `stages[last]` on the final step (audio: `rendering` → `finalizing`; mesh:
  `shaping` → `finalizing`), with the same stage arrays as
  `mediaengine/mock.go` (which also declares `texturing` for mesh).
- Progress is `step * 100 / steps`; a running job sets progress and stage through
  `JobStore::set_progress` at each mock step. Completion sets progress 100 and
  stage `completed`; cancellation sets stage `canceled`.
- `error`/`errorCode` are added by the store when a job fails; artifact records
  never include the filesystem path.
- `GET /api/media/jobs` returns `{jobs, count, stats}` with newest jobs first.
  `stats` is the Go counter map: `total`, `queued`, `running`, `completed`,
  `failed`, `canceled`.
- `GET /api/media/jobs/{id}` returns the card or `404 job_not_found`.
- `DELETE /api/media/jobs/{id}`:
  - queued → `200` and state `canceled` immediately;
  - running → `200` with state `running`/stage `canceling`; the worker marks the
    job `canceled` at its next step checkpoint (mock delay is polled in 5 ms
    slices);
  - completed/failed/canceled → `409 job_finished`;
  - missing → `404 job_not_found`.
- Job slices (`/log`, `/progress`) and job filters are not implemented; a
  suffix path returns `404 not_found`. Job ids are opaque common `JobStore` ids
  (`job-<hex>`).

`JobStore` bounds queued+running jobs; the service's pending deque is therefore
bounded by `max_active` (a third job with `max_active=2` is rejected with
`queue_full`). `worker_threads` defaults to `max_active`, matching Go's
concurrent goroutine-per-job behavior; lowering it leaves jobs in `queued` and
is used by tests for deterministic cancellation behavior.

### Artifacts

`GET /api/media/artifacts/{job}/{name}` serves an artifact recorded in the job
card, never an arbitrary path constructed from the URL:

- `job` must exist and contain an artifact whose name matches exactly; otherwise
  `404 job_not_found` / `404 artifact_not_found`;
- the name is percent-decoded and rejected with `400 bad_artifact_name` if it
  contains `/`, `\`, NUL or is `.`/`..`; path.Base-style segment validation
  mirrors Go's `bad_artifact_name`;
- the filesystem path comes from the stored `Artifact` (`job.artifacts[i]`),
  which is written by the service under `artifacts_dir/<job>/`;
- an existing record whose file disappeared returns `410 artifact_missing`
  (Go behavior);
- `Content-Type` is `audio/wav` for wav and `model/gltf-binary` for glb; the
  response body is the file and the common server sets `Content-Length`;
- `Range` and `HEAD` are not implemented in this increment; only `GET` is
  routed.

Built-in artifacts are the Go `genartifact` containers:

- WAV: canonical 44-byte header plus one second of mono 16-bit silence at
  44100 Hz → 88244 bytes, magic `RIFF`/`WAVE`;
- GLB: 12-byte header (`glTF`, version 2), one 4-byte-padded JSON chunk with
  `{"asset":{"version":"2.0"},"scene":0,"scenes":[{"nodes":[]}],"nodes":[]}`
  and chunk type `JSON`.

Artifacts are written only after all mock steps complete. A job canceled before
that point reports `canceled` and has no artifact; the per-job directory may
remain on disk after a late cancellation.

### Stop behavior

`MediaWorkerAdapter::stop()` (called by `WorkerRuntime::stop()`) stops the job
service and the registration session. The job service sets its stop flag,
cancels every queued/running job in the `JobStore`, wakes workers and joins
them; queued jobs are canceled immediately, running jobs are interrupted at the
next 5 ms mock checkpoint and marked canceled. The service is not restartable
after stop, matching the common runtime's lifecycle. A stop with a long running
job is covered by the jobs test.

## Auth decision

- `/health` is public. The Go `genapi` handler skips token checks for `/health`
  so Docker `HEALTHCHECK` and the balancer health probe do not depend on the
  secret.
- `/api/version`, `/api/media/capabilities`, all `/api/media/jobs` routes and
  `/api/media/artifacts/...` are protected by the common
  `ol::worker_runtime::ApiAuth`.
- `make_api_auth(config)` selects the genapi policy: `X-API-Token` is checked
  before `Authorization: Bearer`, authentication runs before routing (with
  `/health` exempt), and the 401 body is the nested Go genapi error.
- A non-empty token accepts either header; `X-API-Token` lookup is
  case-insensitive and the compare is constant-time. Another header does not
  rescue a wrong prioritized header, matching genapi.
- An empty token enables common dev mode (all requests allowed), matching Go
  `genapi.authorized`.

Remaining differences from Go `genapi`:

- the adapter now selects the common router's genapi error format, so unknown
  paths and wrong methods use the nested `error.code`/`error.message` envelope
  like job/artifact handlers and auth 401; the generic message may differ from
  genapi's route-specific text;
- `/health`, `/api/version` and `/api/media/capabilities` accept every method
  like genapi; job/artifact routes remain method-explicit;
- successful JSON responses have no trailing newline (Go's encoder adds one);
- queue-full and validation messages are English rather than the Go i18n text;
- `HEAD` and Range are not implemented for artifacts;
- Go `genapi` reads POST bodies with a 1 MiB limit; this adapter relies on the
  common server's 8 MiB request-body limit.

The token is never placed in `MediaWorkerState`, logged, or included in a
response. Error messages and job cards never contain the inbound or registration
token. The outbound registration token is used only in `X-API-Token` requests to
the balancer.

## Balancer self-registration (opt-in)

`MediaWorkerAdapter` owns the common `ol::worker_runtime::RegistrationSession`.
It is created only when `MediaWorkerConfig::registration.enabled` is true and
`balancer_url`, `backend_id`, `advertise_host` and `advertise_port` are all set
(leading/trailing whitespace is trimmed for the string fields). All these
defaults are empty/zero, so registration is disabled by default and no host or
backend-id default is synthesized. The outbound API token is sent only as
`X-API-Token` and is never serialized into worker responses.

Configuration (`MediaWorkerRegistrationConfig`):

- `enabled` (default `false`);
- `balancer_url` (`http://host[:port][/path]`), `api_token`, `timeout`
  (default 5 s, matching the Go `http.Client`);
- `backend_id`, `advertise_host`, `advertise_port` (the advertised `mediaPort`;
  the WorkerRuntime listener may still bind port 0);
- `labels` (default `["auto-registered"]`) and an optional `extra` metadata JSON
  object;
- `retry_interval` (default 5 s), `max_attempts` (default 12, matching the Go
  media worker; 0 means unlimited) and `heartbeat_interval` (default 0 =
  disabled; the Go media worker has no heartbeat).

The payload mirrors `cmd/mediaworker/registration.go`: `id`, `name` (fixed
`"mediaworker"`, not the backend id), `host`, `mediaPort` (via
`BackendRegistration::port_field`), `backendType: "media_gen"`,
`apiStyle: "openai-compatible"`, `labels` and any configured `extra` fields.
Known fields take precedence over `extra` because the common
`build_registration_payload` applies them last.

`RegistrationSession` runs `POST /api/v1/backends` with retries and an optional
`GET /api/v1/backends/{id}` heartbeat. The adapter sets
`treat_conflict_as_done = true` and `unregister_on_stop = false`, matching the
Go media worker: a 409 means the record already exists and is an idempotent
success, and a mediaworker never removes its backend on shutdown (liveness is
the balancer's own `/health` polling). `start()` starts the job service and the
session; `stop()` stops both; registration does not change health, version,
capabilities, jobs or their auth policy.

## Config and state objects

`include/ol/adapters/mediaworker/media_job_service.hpp`:

```cpp
struct MediaJobConfig {
    std::size_t max_active = 8;
    std::string artifacts_dir = "./data/media";
    int mock_steps = 4;
    std::chrono::milliseconds mock_delay{40};
    std::size_t worker_threads = 0; // 0 => max_active; capped at max_active
};
```

`include/ol/adapters/mediaworker/mediaworker_adapter.hpp`:

```cpp
struct MediaWorkerConfig {
    std::string service = "mediaworker";
    std::string version = "0.1.0-native-skeleton";
    std::string api_token;
    MediaJobConfig jobs;
    MediaWorkerRegistrationConfig registration;
};

struct MediaWorkerCapabilities {
    std::string surface = "/api/media";
    std::string kind = "media";
    std::string version;
    std::string source = "builtin";
    std::string cancel = "queued+running";
    std::size_t max_active = 0;
    std::vector<std::string> formats; // limits.formats
    int vram_estimate_mb = 0;
    nlohmann::json engines = nlohmann::json::array();
    nlohmann::json format_table = nlohmann::json::object();
};

struct MediaWorkerState {
    std::int64_t active_jobs = 0;
};

ol::worker_runtime::ApiAuth make_api_auth(const MediaWorkerConfig& config);
```

- `MediaWorkerConfig` is immutable after construction and drives version,
  capabilities, the job service and the optional registration session. The
  adapter constructor creates `MediaJobService(config.jobs)`; registration is
  created only for a complete enabled config.
- `MediaJobConfig` defaults mirror Go: `max_active=8`, `artifacts_dir=./data/media`,
  `mock_steps=4`, `mock_delay=40 ms`. `max_active == 0` normalizes to the common
  `JobStore` default of 32; `worker_threads == 0` means `max_active`.
- `MediaWorkerCapabilities` now carries the built-in engine table, kind-format
  table and limits; `capabilities()` builds it from the built-in specs and the
  live job-service config.
- `MediaWorkerState` is a read-only snapshot: `active_jobs` is always
  `JobStore::active()`. It is not an input to the constructor.
- `api_token` is consumed only by the common `ApiAuth` at the composition root.
  The adapter receives the already-built `ApiAuth` through
  `WorkerAdapter::register_routes`.

`include/ol/adapters/mediaworker/media_builtin_engines.hpp` holds the two
built-in engine specs, Go-compatible format normalization and resolution, and
the capabilities helpers. `media_artifact.hpp` ports `genartifact` WAV/GLB
writers. `media_job_service.hpp` exposes `submit`, `get`, `list`, `stats`,
`active`, `cancel`, `lookup_artifact`, `start` and `stop`.

## Build and test

Boost.Beast/Asio must stay header-only; do not link a compiled Boost library.
The common runtime resolves Boost from `OL_BOOST_INCLUDE_DIR` (preferred) or
`BOOST_ROOT` and exports the include path. No machine path is hardcoded in the
CMake project. The adapter configures `../../worker-runtime` with
`OL_WORKER_RUNTIME_BUILD_TESTS=OFF`, so CTest runs only the adapter tests
(`ol_mediaworker_adapter`, `ol_mediaworker_registration`,
`ol_mediaworker_jobs`).

Windows, MinGW (verified with GCC 13.2.0, CMake 4.2.0-rc2, Ninja 1.13.2):

```powershell
cmake -S native/adapters/mediaworker -B native/adapters/mediaworker/build-mingw -G Ninja `
  -DCMAKE_CXX_COMPILER=C:/MinGW/bin/g++.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/adapters/mediaworker/build-mingw -j 4
ctest --test-dir native/adapters/mediaworker/build-mingw --output-on-failure
```

Result: static library and all three test executables built; **CTest 3/3
passed** (adapter 0.07 s, registration 1.22 s, jobs 0.22 s in the recorded run).

Windows, MSVC (verified with MSVC 19.44.35229.0 from VS 2022 Build Tools,
using the same header-only Boost headers):

```bat
call "C:\Program Files (x86)\Microsoft Visual Studio\2022\BuildTools\VC\Auxiliary\Build\vcvars64.bat"
cmake -S native/adapters/mediaworker -B native/adapters/mediaworker/build-msvc -G Ninja -DCMAKE_CXX_COMPILER=cl.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/adapters/mediaworker/build-msvc -j 4
ctest --test-dir native/adapters/mediaworker/build-msvc --output-on-failure
```

Result: static library and all three test executables built; **CTest 3/3
passed** (adapter 0.08 s, registration 1.22 s, jobs 0.30 s in the recorded run).

Linux, WSL Ubuntu (GCC 15.2.0, CMake 4.2.3, Unix Makefiles; Boost headers from
`/mnt/c/MinGW/include` because the distribution had no Boost packages
installed):

```bash
cmake -S native/adapters/mediaworker -B /tmp/ol_mediaworker_linux_build \
  -DCMAKE_CXX_COMPILER=g++ -DOL_BOOST_INCLUDE_DIR=/mnt/c/MinGW/include
cmake --build /tmp/ol_mediaworker_linux_build -j 4
ctest --test-dir /tmp/ol_mediaworker_linux_build --output-on-failure
```

Result: built and **CTest 3/3 passed** (adapter 0.02 s, registration 1.02 s,
jobs 0.07 s).

Build directories are ignored by `.gitignore` (`build-*`). To build only the
library, pass `-DOL_MEDIAWORKER_ADAPTER_BUILD_TESTS=OFF`.

## Test coverage

`tests/test_mediaworker_adapter.cpp` starts `WorkerRuntime` on `127.0.0.1:0`
with a non-empty token and verifies the existing auth/health/version/capability
contract:

- `/health` is public with no token, with a wrong Bearer token and with a wrong
  `X-API-Token`; it returns `status: "ok"` and `active: 0`;
- `/api/version` and `/api/media/capabilities` return `401` without a token,
  with a wrong `X-API-Token` and with a wrong Bearer token; job/artifact routes
  also return `401` without a token because auth runs before routing;
- `X-API-Token` priority, Bearer acceptance, lower-case header lookup and
  empty-token dev mode behave per genapi;
- capabilities contain the built-in `source`, engines, formats, cancel and
  limits; response JSON never contains the token;
- query strings are ignored for matching, unknown/out-of-scope paths and
  trailing-slash paths return `404`, and wrong methods return `405` with
  `Allow: GET`;
- direct `Router` usage with injected config proves version fields come from
  config and the empty identity omits fields.

`tests/test_mediaworker_jobs.cpp` verifies the vertical slice:

- built-in defaults (`max_active=8`, `artifacts_dir=./data/media`,
  `mock_steps=4`, `mock_delay=40 ms`, auto workers) and the full capabilities
  shape (two engines, models, formats, limits);
- creating audio (`wav`) and mesh (`glb`) jobs, polling to `completed`, valid
  WAV/GLB bytes (RIFF/WAVE, 88244-byte WAV, glTF v2 JSON chunk, 410 on a
  disappeared file), exact artifact download with content type and
  `Content-Length`, and artifact safety (traversal, unknown names, missing
  jobs);
- list/count/stats, get by id, missing job, completed-job `409`, empty id and
  unimplemented job slices, invalid/malformed POSTs using the nested error
  shape, and method mismatch `Allow` headers;
- direct `MediaJobService` resolution cases: empty model, engine/model, bare
  model, bare engine, format aliases (`audio`, `mesh`, `3d`), and explicit
  rejections for unknown format/model, kind mismatch, missing engine model and
  model-format unsupported;
- max-active queue full with `429 queue_full`, canceling a queued job
  immediately and a running job at the next checkpoint, active counts moving
  through `/health`, and a clean stop with a long running job (canceled within
  the 2-second bound, idempotent stop). Both `MediaJobService::stop()` and
  `WorkerRuntime::stop()`/adapter stop are covered; after the runtime stop the
  adapter snapshot reports zero active jobs;
- job creation, job cards, lists and error bodies exclude the API token (the
  registration test separately checks health/version/capabilities/401 for both
  inbound and registration tokens).

`tests/test_mediaworker_registration.cpp` remains the opt-in registration
coverage (defaults, payload, retry, 409 idempotency, heartbeat, token absence,
clean stop) and stays green.

## Next increments

1. External engine catalog and HTTP engine client, `/api/media/engines` admin,
   engine selection/capabilities from the catalog (keeping built-in as the
   no-catalog default).
2. HF/weight store and `/api/media/hf`.
3. Job slices `/log` and `/progress`, job filters/limits and optional job-card
   views; Range/HEAD artifact serving if clients need it.
4. Common identity loader for commit/build fields, env/CLI binding for job and
   registration config, logging, registration status/observability and a
   standalone executable with graceful shutdown.
5. Additional conformance work against the Go mediaworker (error text/i18n,
   HEAD/health method behavior) if required; any common-runtime change stays a
   separate reviewed increment.

This module adds no standalone binary yet: it is a static library plus tests.
It does not modify Go code, the balancer, Docker files, docs/plans,
`native/worker-runtime/` or any other adapter.
