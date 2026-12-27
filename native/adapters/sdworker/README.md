# sdworker native adapter (C++17)

Status: seventh increment (2026-12-25). This is the adapter skeleton for the
native `sdworker`/`imageworker`; the Go worker remains the reference and
fallback.

## Scope

Implemented:

- `SdWorkerAdapter : ol::worker_runtime::WorkerAdapter` with `name() ==
  "sdworker"`;
- `GET /health` — public, no auth;
- `GET /api/image/capabilities` — public read-only descriptor, no auth;
- `SdWorkerConfig` and `SdWorkerState` objects for the version, uptime source,
  model state, queue counters and optional `engine_error`;
- `SdEngineClient` — synchronous client for the native sd-server capabilities
  probe and job protocol (`POST /sdcpp/v1/img_gen`,
  `GET /sdcpp/v1/jobs/{id}`, `POST /sdcpp/v1/jobs/{id}/cancel`) using the
  common runtime's `HttpClient`;
- typed img_gen request serialization, submit/job/cancel result types and
  cancel-outcome classification;
- `ImageJobService` — adapter-owned native `/api/image/*` job surface using the
  common `JobStore`, one executor thread, engine submit/polling, cancellation and
  decoded artifact files;
- adapter `start()`/`stop()` lifecycle hooks start and cleanly stop the managed
  engine process, job executor, registration session and readiness probe;
- optional outbound balancer self-registration through the common
  `RegistrationSession` (POST, retry, heartbeat, DELETE on stop), disabled by
  default;
- opt-in background engine readiness probing that overlays health/capabilities
  with engine-reported state/model/raw capabilities and safely merged limits,
  disabled by default;
- opt-in managed sd-server child lifecycle through the common
  `ProcessSupervisor` (start/stop, live PID, honest start/exit errors), disabled
  by default;
- CTest-buildable library and seven test executables.

The adapter uses the common runtime (`ol_worker_runtime`) for transport,
routing, auth primitives, JobStore, registration session, process supervision
and response delivery. It does not implement model load/unload, HF downloads,
the model registry, OpenAI Images, SDAPI, model management, or metrics/info/debug
endpoints. The engine client is wired into the native job service, the
registration session is wired into the adapter, the optional readiness probe is
wired into health/capabilities, and the optional engine process is wired into
the adapter lifecycle. Automatic process restart/backoff, engine log capture,
model registry and model loading remain out of scope.

## Routes

| Method | Path | Auth | Notes |
|---|---|---|---|
| `GET` | `/health` | public | Mirrors the Go health JSON; queue counters come from JobStore, readiness from the optional probe and live PID from the optional managed process. |
| `GET` | `/api/image/capabilities` | public | Read-only capabilities descriptor; `ready` is true only when the optional probe sees a loaded engine model and a managed process (if enabled) is running. |
| `POST` | `/api/image/generate` | public | Validates a Go-shaped image request and returns 202 with a worker job id. |
| `GET` | `/api/image/jobs` | public | Lists live JobStore jobs as `{"jobs":[...],"count":N}`. |
| `GET` | `/api/image/jobs/{id}` | public | Returns `{"job":...}` from JobStore. |
| `POST` | `/api/image/jobs/{id}/cancel` | public | Cancels queued jobs locally; running jobs call engine cancel. |

Auth decision: the Go `sdworker` has no inbound token middleware. Its
`X-API-Token` is sent outbound when registering with the balancer. Therefore
none of these routes is wrapped with common `ApiAuth`; the adapter receives
`ApiAuth` through `WorkerAdapter::register_routes` but intentionally leaves the
routes public. The tests configure a non-empty runtime token and prove that
health, capabilities, generate and job routes stay public without one.
Protected surfaces added later (model load/unload, HF) should use
`auth.wrap(...)` from the common runtime.

`POST /health` returns 405 with `Allow: GET` from the common router. There is no
`HEAD` route in this increment.

## Health contract

`GET /health` returns HTTP 200 and `application/json`:

```json
{
  "status": "ok",
  "version": "0.1.0-native-skeleton",
  "uptime_seconds": 3,
  "state": "not_loaded",
  "model_loaded": false,
  "model": "",
  "sd_server_pid": 0,
  "queue_in_flight": 0,
  "queue_size": 0,
  "models_known": 0
}
```

- `version` comes from `SdWorkerConfig::version`; the default is the skeleton
  version and a real binary should pass its own.
- `uptime_seconds` is measured from adapter construction with `steady_clock`.
- `state` uses the Go sdworker state strings (`not_loaded`, `loading`,
  `loaded`, `error`). With the probe disabled it stays `not_loaded`; with the
  probe enabled it is `loaded` when the probe sees a non-empty engine model
  name, `not_loaded` when the probe succeeds without a model, and `error` on
  probe failure. If the managed process is enabled and is not running (start
  failure or natural exit), `state` is forced to `error` regardless of a stale
  probe snapshot.
- With the probe disabled, `model_loaded` is `false`, `model` is empty and
  `models_known` is `0`. With the probe enabled, `model_loaded`/`model` come
  from the probe; `models_known` remains `0` because no model registry exists.
  `sd_server_pid` is the live managed child PID while the optional process is
  running, and `0` after exit/stop (the probe never invents a PID).
- `queue_in_flight` is the JobStore running-job count; `queue_size` is the
  JobStore queued-job count (waiting). Both are live counters from the common
  JobStore.
- `engine_error` is omitted while empty. It carries a probe failure or a managed
  process start/exit failure while `state` is `error`; health still returns 200.
- `load_stage` / `load_elapsed_ms` are omitted because there is no load
  progress tracker yet.

Health remains 200 while the model is unloaded, matching the Go semantics: an
unloaded worker is still able to accept requests.

## Capabilities contract

`GET /api/image/capabilities` returns HTTP 200 and `application/json`:

```json
{
  "ready": false,
  "state": "not_loaded",
  "models": [],
  "limits": {
    "min_width": 64,
    "max_width": 4096,
    "min_height": 64,
    "max_height": 4096,
    "size_multiple": 64,
    "max_batch_count": 8,
    "min_steps": 1,
    "max_steps": 100,
    "max_cfg_scale": 30.0,
    "queue_size": 0,
    "queue_in_flight": 0,
    "queue_waiting": 0,
    "completed_job_ttl_seconds": 0,
    "generation_timeout_seconds": 0,
    "seed_always_positive": true,
    "supports_response_format_url": false,
    "cancel_queued_only": true
  },
  "pinned_sd_server_revision": "master-929-3f8527a"
}
```

- `ready` is `state == "loaded" && model_loaded`. With the probe disabled it is
  always `false`; with the probe enabled it is true only when the probe sees a
  loaded engine model with a non-empty name. If the managed process is enabled
  and not running, `state` becomes `error` and `ready` is false even if an older
  probe snapshot looked healthy.
- `models` is always an array (empty until the model registry exists). The
  probe-derived model is exposed as top-level `model`, not added to `models`.
- The static size/step/CFG bounds mirror the Go normalization layer
  (`internal/sdbackend/normalize.go`). With the probe enabled, consistent
  engine min/max width/height and `max_batch_count` bounds are safely merged;
  inconsistent engine bounds (for example min > max) are ignored.
- `queue_in_flight` and `queue_waiting` in `limits` are JobStore-backed;
  `queue_size` remains `0` (native queue capacity is not exposed) and engine
  `max_queue_size` is never copied into native queue counters.
- `model`, `pid`, `engine`, `engine_error`, `vram` and `warnings` omit empty
  values. With the probe enabled, `model` comes from the probe, `engine` is the
  raw engine capabilities object when available, and `engine_error` is present
  on probe failure. With the managed process enabled, `pid` is the live child
  PID while running and omitted after exit/stop; stale model/engine data is
  cleared and `engine_error` is set when the process is not running. `vram` and
  `warnings` remain omitted.
- `pinned_sd_server_revision` is a config field whose default mirrors the Go
  `types.PinnedSDServerRevision`. It is contract metadata, not an engine probe;
  the engine capabilities route has no revision field, so no engine revision is
  inferred or validated.

No response hardcodes host, GPU or model-specific values; request and probe
values are reported as observed.

## Engine readiness probe (opt-in)

`EngineReadinessProbe` is configured through `SdWorkerConfig::engine_probe`
(`SdEngineProbeConfig`) and is disabled by default:

- `enabled` — false by default;
- `interval` — delay between background probes, default 5000 ms (the first
  probe runs immediately on start).

The probe deliberately has no separate URL or timeout: it uses
`SdWorkerConfig::jobs.engine` (the same `SdEngineClientConfig` endpoint and
request timeout used by the job service), so there is one authoritative engine
URL. It polls `GET /sdcpp/v1/capabilities` in a background thread and never
blocks HTTP handlers.

Result mapping:

- probe success with a non-empty `model.name` → `state = "loaded"`,
  `model_loaded = true`, `model = <engine model>`;
- probe success with an empty/missing model → `state = "not_loaded"`,
  `model_loaded = false`, `model` omitted; reachable engine `engine` raw and
  limits may still be exposed;
- probe failure (transport, HTTP status, parse or invalid config) → `state =
  "error"`, `model_loaded = false`, stale model/engine data cleared and
  `engine_error` set; health remains HTTP 200 and capabilities `ready` is false.

The probe never invents `sd_server_pid`: health/capabilities expose the managed
process PID only when the optional process is enabled and running, otherwise 0.
The probe does not validate engine revision: the engine capabilities payload
has no revision field, so `pinned_sd_server_revision` remains static contract
metadata. With `engine_probe.enabled == false` and no managed process, health/
capabilities keep their previous unloaded contract exactly. `stop()` wakes the
probe sleep and joins the thread; an in-flight synchronous probe is bounded by
the engine request timeout.

## Managed engine process (opt-in)

`EngineProcess` is configured through `SdWorkerConfig::engine_process`
(`SdEngineProcessConfig`) and is disabled by default:

- `enabled` — false by default;
- `executable` — executable path;
- `arguments` — argument vector after argv[0];
- `working_directory` — optional child working directory.

There are no executable, argument, model-path or port defaults. The composition
root supplies the complete sd-server command line. The process config does not
introduce a second engine URL: `jobs.engine` remains the engine endpoint used by
the job service and readiness probe.

Lifecycle:

- adapter `start()` starts the child first (synchronous CreateProcessW/fork+exec,
  not a readiness wait), then the job service, probe and registration;
- adapter `stop()` order is registration → probe → job service → process, so
  background engine callers stop before the child is force-stopped; the common
  `ProcessSupervisor` waits/terminates the child and releases handles;
- `snapshot()` performs a non-blocking liveness check. While running it exposes
  the real PID; after natural exit it records `engine process exited with code N`
  and returns PID 0; after intentional stop the process error is cleared and PID
  is 0. Health and capabilities use this snapshot, so a stale PID is never
  exposed;
- a start failure (including a missing executable) records `engine_error`,
  returns PID 0 and is reported as `state = "error"` / `ready = false`; no
  process is claimed to be running;
- when the managed process is enabled and not running, it overrides probe
  readiness with an error and clears stale model/engine data. When it is running
  but the probe is disabled, `state` remains `not_loaded`, the live PID is
  exposed and `ready` stays false.

Automatic restart/backoff, output/log capture and readiness gating inside
`start()` are not implemented. The process tests use a simple long-running
helper child and rely on the probe tests for HTTP readiness behavior.

## Engine client component

`SdEngineClient` is a standalone adapter component under
`include/ol/adapters/sdworker/sd_engine_client.hpp`. It performs the same
readiness probe as Go's `SDServerClient.Capabilities`:

```text
GET <base_url>/sdcpp/v1/capabilities
Accept: application/json
```

This route is the real sd-server contract: the engine has no `/health`, so
capabilities is the cheap GET that proves the engine is listening and reports
limit/model data. The Go worker polls it during readiness and tolerates
non-200 responses (e.g. 503 `{"error":"model is loading"}`) while the model is
loading.

Configuration (`SdEngineClientConfig`):

- `base_url` — default `http://127.0.0.1:18094`, matching the Go
  `--sd-server-port 18094` default. Only `http://` is supported by the common
  `HttpClient`; trailing slashes are stripped when building the endpoint.
- `timeout` — per-request deadline, default 30 seconds, matching Go's
  `sdcppRequestTimeout`. A non-positive timeout is reported as
  `invalid_config`; the common `HttpClient` enforces it for connect/write/read.

`probe_capabilities()` returns `SdEngineProbeResult` (`ok`, parsed
`capabilities`, `error`) and does not throw for transport/HTTP/parse failures.
Error kinds:

- `invalid_config` — empty or non-`http://` base URL, non-positive timeout;
- `transport` — resolve/connect/write/read/timeout failure from the common
  `HttpClient` (no HTTP status, no body excerpt);
- `status` — non-200 response; `http_status`, engine error `code` and `message`
  are extracted from `{"error":"..."}` or
  `{"error":{"code":"...","message":"..."}}`, matching Go's `upstreamError`;
- `parse` — malformed JSON, a non-object top-level value, or a known field with
  the wrong JSON type; the HTTP status and a truncated body excerpt are kept.

Parsed fields mirror the Go `Capabilities` structure:

- `model {name, stem, path}`, `current_mode`, `supported_modes`;
- `defaults`, `defaults_by_mode`, `features` (raw JSON objects);
- `output_formats`, `output_formats_by_mode`;
- `features_by_mode` as `mode -> feature -> bool` (including
  `img_gen.cancel_generating`);
- `samplers`, `schedulers`, `loras`, `upscalers`, `upscale`;
- `limits` (`min_width`, `max_width`, `min_height`, `max_height`,
  `max_batch_count`, `max_queue_size`, `max_upscale_width`,
  `max_upscale_height`);
- `raw` — the untouched JSON object, so unknown fields are preserved for future
  aggregation into `/api/image/capabilities` under `engine`.

Missing fields become zero/empty values, matching Go's zero-value behavior.
The engine capabilities response has no revision field; the Go worker keeps
`types.PinnedSDServerRevision` as static metadata. This client therefore does
not invent or map an engine revision from the probe; unknown future fields are
retained in `raw`.

### Native job protocol

The same client now exposes the native sd-server job protocol read from Go's
`internal/sdbackend/client.go` and `internal/sdbackend/jobs.go`:

```text
POST <base_url>/sdcpp/v1/img_gen
GET  <base_url>/sdcpp/v1/jobs/{id}
POST <base_url>/sdcpp/v1/jobs/{id}/cancel
```

`SdImgGenRequest` mirrors the relevant Go `ImgGenRequest` fields:
`prompt`, `negative_prompt`, `clip_skip`, `width`, `height`, `seed`,
`batch_count`, `sample_params` (`scheduler`, `sample_method`, `sample_steps`,
`eta`, `shifted_timestep`, `flow_shift`, `guidance{txt_cfg,img_cfg}`),
`lora[{path,multiplier,is_high_noise}]`, `output_format`,
`output_compression`, `init_image`, `mask_image` and `strength`.
`serialize_img_gen_request()` produces deterministic compact JSON and follows
Go omitempty semantics: `prompt` and `seed` are always present;
`width`/`height`/`batch_count` omit zero; string fields and the LoRA array omit
empty; pointer-equivalent optional fields (`clip_skip`, `output_compression`,
`strength`, `eta`, `flow_shift`, `txt_cfg`, `img_cfg`) serialize explicit zero
values when present; a present empty `sample_params` or `guidance` emits `{}`.
No fields outside that contract are added.

- `submit_img_gen()` sends `POST /sdcpp/v1/img_gen` with JSON (`Content-Type:
  application/json`) and parses `{id, kind, status, created, poll_url}`. It
  accepts 202 or 200 like Go and requires a non-empty `id`; a missing id is a
  parse error. `result.http_status` preserves the response status.
- `get_job()` sends `GET /sdcpp/v1/jobs/{id}` (the id is path-escaped) and
  parses the engine job: `id`, `kind`, `status`, `created`, optional
  `started`/`completed`, `queue_position`, optional
  `result{output_format, images[{index, b64_json}], b64_json, mime_type,
  frame_count}` and optional `error{code, message}`. The complete response
  object stays in `job.raw` for unknown fields. The caller performs the polling
  loop; `get_job()` is one snapshot.
- `cancel_job()` sends `POST /sdcpp/v1/jobs/{id}/cancel` without a body. Any
  2xx is `accepted`; 404/409/410 are classified as `not_found`/`conflict`/
  `gone`; other non-2xx responses are `other_status`; transport failures are
  `transport_error`; invalid client/job-id configuration is `invalid_config`.
  The underlying status/code/message is retained in the reused
  `SdEngineError`. No transport/status case throws.

## Adapter image job service

`ImageJobService` (`include/ol/adapters/sdworker/image_job_service.hpp`) owns
the native worker job surface and the in-memory common `JobStore`.
`SdImageJobConfig` is embedded at `SdWorkerConfig::jobs`:

- `engine` — `SdEngineClientConfig` (loopback engine endpoint and per-call
  timeout);
- `artifacts_dir` — decoded result directory, default `./data/images`,
  configurable for tests;
- `poll_interval` — engine job-status polling interval, default 500 ms;
- `max_active_jobs` — JobStore queued+running limit, default 32.

Execution model:

- `POST /api/image/generate` parses the Go-shaped request, validates/normalizes
  it and creates a queued JobStore job. It returns 202 with `id`, `state`,
  `model`, `queue_position`, `created`, `seed`, `width`, `height`, `steps`,
  `batch`, `notes` and `poll_url` (`/api/image/jobs/<id>`). The engine submit is
  performed by the job executor, not inside the HTTP handler, so queued jobs
  have not reached the engine yet.
- One executor thread processes queued jobs serially. It marks the worker job
  running, calls `SdEngineClient::submit_img_gen`, records `engine_job_id` and
  engine status, then polls `get_job`. Engine `queued`/`generating` update the
  worker stage; engine `completed` decodes `result.images[].b64_json` and
  completes the worker job with artifacts; engine `failed` fails the worker job
  with the engine error code/message; engine `cancelled` marks it canceled.
- A worker job is completed only after an engine `completed` result and
  successful artifact writing. A missing result, empty image list, invalid
  base64 or file-write failure fails the job and records no artifacts.
- Artifact files are named `<worker-job-id>-<index>.<ext>` under
  `artifacts_dir`; the job JSON exposes artifact `name`, `format` and `size`
  (never the local filesystem path).
- `POST /api/image/jobs/{id}/cancel`: queued jobs are canceled locally and
  returned as `{"status":"cancelled","job":...}`. Running jobs call engine
  `cancel_job`: a 2xx returns 200 with `{"status":"canceling","job":...}` and
  leaves final cancellation to the poller (which marks the job canceled when the
  engine reports `cancelled`); 409 returns 409 `cannot_cancel_generating`;
  404/410 return 404 `job_not_found`/`job_gone`; other engine statuses return
  502; transport/config failures return 503. A job without an engine id yet is
  reported as `cannot_cancel_generating` (409). Finished jobs return 409
  `job_already_finished`; unknown ids return 404 `job_not_found`.
- If the engine is unreachable, generate still returns 202 and the queued job
  later fails with `errorCode: "engine_unavailable"` (Go-like async job
  behavior). Engine submit/status errors are mapped to explicit worker job
  errors rather than throwing.
- `stop()` drains queued jobs (marking them canceled), wakes polling sleeps,
  fails a running job with `worker_stopped` and joins the executor thread. No
  engine process supervision exists yet, so an already-submitted engine job may
  outlive the adapter stop.
- Request validation mirrors the no-registry part of Go normalization:
  prompt is required; `size` accepts `WxH`/`W*H`/`auto`; width/height are
  clamped to 64..4096 and rounded to 64 (default 512x512); steps clamp to
  1..100 (default 20); batch/n clamp to 1..8 (default 1); cfg default 7 and
  clamp to 30; output format is png/jpeg/webp (jpg alias, default png); seed is
  randomized to a positive value when missing/non-positive. There is no model
  registry, so `model` is stored as provided (possibly empty) and not resolved.
- `sync: true` and `responseFormat: "url"` are rejected with HTTP 501
  `not_implemented` in this increment.

Job snapshot shape uses the common `job_to_json` fields (`id`, `kind`, `model`,
`state`, `stage`, `progress`, `createdAt`, `params`, `artifacts`, `error`,
`errorCode`, timestamps) plus promoted image fields (`width`, `height`, `steps`,
`cfg`, `seed`, `batch_count`, `sampler`, `scheduler`, `clip_skip`,
`output_format`, `prompt`, `negative_prompt`, `notes`), `engine_job_id` and
`engine_status`. `GET /api/image/jobs` wraps the list as
`{"jobs":[...],"count":N}`; `GET /api/image/jobs/{id}` returns
`{"job":...}`. Worker job states use the common JobStore spelling
(`queued`, `running`, `completed`, `failed`, `canceled`); engine status is
separate.

Still out of scope:

- no model load/unload; process start/stop is optional and covered by the
  managed-process section above, without automatic restart/backoff or log
  capture;
- no artifact HTTP serving, inline `b64_json` job images, progress percentages
  or SSE, job TTL cleanup, or OpenAI Images / SDAPI surfaces;
- the probe never invents `sd_server_pid` (only the managed process PID is
  exposed) or validates engine revision (the capabilities route exposes none);
  when probe and process are disabled, health/capabilities keep the old
  unloaded contract.

## Balancer self-registration (opt-in)

`SdWorkerAdapter` owns the common `ol::worker_runtime::RegistrationSession`.
It is created only when `SdWorkerConfig::registration.enabled` is true and
`balancer_url`, `backend_id`, `advertise_host` and `advertise_port` are all set.
All these defaults are empty/zero, so registration is disabled by default and
no host or backend-id default is synthesized. The API token is outbound-only
(`X-API-Token`) and is never serialized into health, capabilities or job
responses.

Configuration (`SdRegistrationConfig`):

- `balancer_url`, `api_token`, `timeout` (default 10 s);
- `backend_id`, `advertise_host`, `advertise_port` (explicit advertised port;
  the WorkerRuntime listener may still bind port 0);
- `labels` (default `["sdworker", "auto-registered", "image"]`) and an optional
  `extra` metadata JSON object;
- `gpu_mode` (default `auto`), `weight` (default 100),
  `max_concurrent_requests` (0 derives from `SdImageJobConfig::max_active_jobs`)
  and `max_models` (default 1);
- release identity: `worker_version` (falls back to `SdWorkerConfig::version`),
  `worker_commit`, `worker_build_date`, `worker_rpc_proto`,
  `worker_identity_source` (included only when non-empty);
- `retry_interval` (default 30 s), `heartbeat_interval` (default 60 s) and
  `max_attempts` (0 = unlimited).

The payload mirrors the Go sdworker registration from
`cmd/sdworker/balancer_register.go`: `id`, `name` (= `id`), `host`,
`imagePort` (via `BackendRegistration::port_field`), `backendType: "image_cpp"`,
`gpuMode`, `weight`, `maxConcurrentRequests`, `maxModels`, `labels`, release
identity fields where available, and extra metadata. `apiStyle` is intentionally
cleared: the Go image worker does not send it and the balancer derives the
effective style from `backendType`.

`RegistrationSession` runs `POST /api/v1/backends` with retries, optional
`GET /api/v1/backends/{id}` heartbeats and best-effort
`DELETE /api/v1/backends/{id}` on stop. The adapter uses
`treat_conflict_as_done = false` and `unregister_on_stop = true` to match
sdworker: a 409 means the ID belongs to a non-auto-registered record, so it is
not retried, no heartbeat starts, and stop does not delete it. Adapter
`start()` starts the managed process (if enabled), then the job service, probe
and registration session; `stop()` stops registration (including DELETE), then
the probe, job service and managed process. Registration does not alter
health/capabilities/job state.

## Build and test

Boost.Beast/Asio must be header-only; do not link a compiled Boost library.
The common runtime resolves Boost from `OL_BOOST_INCLUDE_DIR` (preferred) or
`BOOST_ROOT` and exports the include path. No machine path is hardcoded in the
project; the command-line flags below are build-time arguments only.

Windows, MinGW:

```powershell
cmake -S native/adapters/sdworker -B native/adapters/sdworker/build-mingw -G Ninja `
  -DCMAKE_CXX_COMPILER=C:/MinGW/bin/g++.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/adapters/sdworker/build-mingw -j 4
ctest --test-dir native/adapters/sdworker/build-mingw --output-on-failure
```

Windows MSVC uses the same configure/build/test sequence from a Visual Studio
developer command prompt with `-DCMAKE_CXX_COMPILER=cl.exe`. Linux was verified
under WSL Ubuntu with g++ 15 and the Boost headers; the generator can be the
platform default:

```bash
cmake -S native/adapters/sdworker -B native/adapters/sdworker/build-linux \
  -DOL_BOOST_INCLUDE_DIR=/path/to/boost/include
cmake --build native/adapters/sdworker/build-linux -j 4
ctest --test-dir native/adapters/sdworker/build-linux --output-on-failure
```

The adapter CMake adds `../../worker-runtime` with its own tests disabled, so
CTest runs:

- `ol_sdworker_adapter_tests` — `WorkerRuntime` on `127.0.0.1:0` verifies that
  `/health` and `/api/image/capabilities` return 200 with the expected
  fields/shape, stay public when the runtime has a non-empty `ApiAuth` token,
  and that malformed methods/unknown paths follow the common router (405 +
  `Allow`, 404) while queries are ignored for matching;
- `ol_sd_engine_client_tests` — a fake engine built on the common `HttpServer`
  on `127.0.0.1:0` verifies successful capabilities mapping (model, limits,
  features, samplers/schedulers, LoRAs/upscalers, raw unknown fields), missing
  fields as zero values, unreachable engine transport errors, invalid
  JSON/wrong field types, unexpected statuses (including 503 loading), engine
  error-code extraction and invalid client configuration;
- `ol_sd_engine_jobs_tests` — a fake engine on the common `HttpServer` verifies
  deterministic img_gen request serialization, POST path/headers/body, 202/200
  submit success, submit status/parse errors and error-code extraction,
  transport failure, get_job polling snapshots (generating/completed/failed),
  unknown-field preservation, malformed/wrong-type JSON, 404 job lookup, path
  escaping, and cancel classification for 200/204/404/409/410/500 plus invalid
  configuration;
- `ol_sd_image_job_service_tests` — a fake engine on the common `HttpServer`
  verifies 202 generate, Go-shaped request-to-engine mapping, polled completion
  with decoded artifact files, engine failure, completed-with-invalid-payload
  failure, missing-engine failure, queued local cancel, running cancel conflict
  and accepted cancel, list/get/cancel 404, malformed/unsupported requests,
  public job routes with a configured token, health queue counters and clean
  stop with active/queued jobs;
- `ol_sdworker_registration_tests` — a fake balancer and fake engine on the
  common `HttpServer` verify the advertised-port payload, token headers,
  retries, heartbeat GET, DELETE on stop, conflict non-retry/no-delete,
  disabled/missing-config no-op behavior, token absence from worker responses,
  and clean stop with registration plus a running job service;
- `ol_sd_engine_readiness_tests` — a fake engine capabilities endpoint verifies
  the disabled default, loaded state and capabilities overlay, periodic
  background probing, transport failure clearing stale readiness, no-model
  `not_loaded`, parse-error state/engine_error, safe ignoring of inconsistent
  engine limits and clean probe stop;
- `ol_sdworker_process_tests` — a helper child built by the module CMake
  verifies the disabled default, executable/arguments/working-directory launch,
  live PID in health/capabilities, no orphan after adapter stop, missing
  executable failure, natural exit clearing the stale PID/error, and clean stop
  with probe, registration and job service enabled.

## Limitations and next increments

Next increments, in the order expected by the adapter architecture:

1. Model load/unload lifecycle and model registry; engine process
   restart/backoff and log capture; revision validation when the engine exposes
   one (the capabilities route has no revision field today). Managed process
   start/stop and live PID exposure are already wired; no model loading exists
   yet.
2. Image job service follow-ups: artifact HTTP serving / `responseFormat:"url"`,
   inline `b64_json` snapshots, progress/SSE, job TTL cleanup, configurable
   worker concurrency, sync generation and the OpenAI Images / SDAPI surfaces.
3. Model registry (load/unload/scan/delete/components) and HF downloads.
4. Common auth on protected routes, env/CLI binding for registration/process/
   probe config, registration status exposure, metrics/info/debug, CORS and a
   standalone worker executable. The common `HttpClient` currently supports
   `http://` only for the balancer endpoint.

This module adds no standalone binary yet: it is a library plus tests, and
does not modify the Go worker, balancer, Docker files, docs/plans or
`native/worker-runtime/`.
