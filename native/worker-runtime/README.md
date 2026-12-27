# OllamaLegion worker runtime (C++)

New native worker runtime module for the R1119 plan. It is intentionally
separate from the Go build and Docker images and may be developed in parallel
with the current stack.

## Status

Increment 1 (2026-12-24):

- HTTP/1.1 async server skeleton on Boost.Beast/Boost.Asio;
- `/health`-style route support via a generic handler;
- request body limit with `413 Payload Too Large`;
- keep-alive and concurrent requests;
- tests for health, 404, echo, body limit and concurrency.

Increment 2 (2026-12-24):

- exact-path `Router` (method/path, query ignored, 404, 405 + `Allow`);
- `ApiAuth`: `Authorization: Bearer` priority, `X-API-Token` fallback,
  case-insensitive header lookup, empty token = dev mode, constant-time token
  compare, optional handler wrapper;
- CTest: **2/2** tests pass under MinGW and MSVC.

Increment 3 (2026-12-24):

- `WorkerAdapter` interface (name, route registration, lifecycle hooks);
- `WorkerRuntime` composition: adapter routes → common router/auth → HTTP
  server; start/stop ordering; one runtime per worker process;
- CTest: **3/3** tests pass under MinGW and MSVC.

Increment 4 (2026-12-24):

- vendored nlohmann/json 3.12.0 header (MIT), dependency inventory in README;
- `BackendRegistration` payload builder for `POST /api/v1/backends` with
  worker-specific `extra` fields and configurable port field;
- synchronous `register_backend()` HTTP client (http:// only in this
  increment), `X-API-Token`, 200/201/409 handling;
- tests: payload shape, 201/409 success, 400/500/401 failure, unsupported
  https; CTest **4/4** under MinGW and MSVC.

Plan increment 5 is the first adapter skeleton:
[`native/adapters/sdworker`](../adapters/sdworker/README.md), health and
capabilities; MinGW/MSVC CTest 1/1. Plan increment 8 adds the standalone
`SdEngineClient` capabilities probe (`GET /sdcpp/v1/capabilities`), now 2/2
adapter tests; it is not wired into the routes yet.

Increment 6 (2026-12-24):

- `JobStore`: queued/running/completed/failed/canceled transitions, active-job
  limit, newest-first list, stats, progress/stage, cancel request tokens and
  token inspection, purge, RFC3339-style timestamps, artifact path redaction;
- `Router::add_prefix`: longest-prefix routes after exact matches, method
  mismatch 405, tests for prefix/query/Allow;
- CTest: **5/5** under MinGW and MSVC.

Increment 7 (2026-12-24):

- synchronous `HttpClient` (`HttpRequest`/`HttpResponse`) on Boost.Beast with
  http:// URL parsing, custom headers, query preservation, status/header/body
  return, and transport errors;
- registration now reuses the common client instead of its private HTTP code;
- tests: GET/POST, custom request/response headers, query, 404, unsupported
  https, invalid URL; CTest **6/6** under MinGW and MSVC;
- timeout is enforced since increment 14.

Increment 10 (2026-12-24, auth policy):

- `ApiAuth` supports `ApiAuthOrder::bearer_first` (cppworker default) and
  `x_api_token_first` (genapi), `UnauthorizedFormat::generic/genapi`, and
  `before_routing`; `WorkerRuntime` authenticates non-`/health` requests before
  route/method matching in that mode;
- mediaworker/unimateworker compose genapi policy via `make_api_auth`;
- tests cover header precedence, fallback, nested 401, health exemption and
  unknown-path 401; common **6/6** and each adapter **1/1** under MinGW/MSVC.

Increment 11 (2026-12-24, reliability fix):

- `HttpServer` now keeps acceptor/options/handler in a shared `State`, uses an
  atomic stopped flag and posts the acceptor close onto the io_context. This
  closes the stop/accept race and avoids the accept loop spinning after stop.
- `HttpClient` uses a plain `tcp::socket`; stress testing showed that
  `beast::tcp_stream`'s Win IOCP timer thread could hang in
  `win_iocp_io_context::shutdown` when a local client io_context was destroyed.
  The registration test now passes 50/50 consecutive runs (MinGW debug and
  release) after the change.
- The enforced client deadline is implemented in increment 14.

Increment 12 (2026-12-24, streaming):

- `StreamWriter` for thread-safe chunked output; `StreamResponse` carries
  status/content-type/extra headers and an async start callback;
- `Router::dispatch` + `add_stream`/`stream_get`/prefix streams;
  `HttpServer` Dispatcher path; `WorkerRuntime` uses dispatch;
- chunked framing, 8 MiB output queue cap, close after final chunk; SSE/NDJSON
  content types are supplied by adapters;
- tests: synchronous and cross-thread streaming, custom headers; CTest **7/7**
  under MinGW and MSVC.
- Stream auth wrapper (`ApiAuth::wrap_stream`) added in increment 24;
  `StreamWriter::closed()` was added later for adapter-side cooperative
  disconnect cancellation; keep-alive streaming and proactive socket-read
  cancellation remain open.

Increment 14 (2026-12-24, enforced HTTP timeout):

- the blocking `HttpClient` now drives an Asio exchange with `async_connect`,
  `http::async_write`, `http::async_read` and a `steady_timer` deadline on the
  calling thread;
- timeout covers connect/write/read after synchronous DNS resolution; timeout
  closes the socket and returns `request timed out`;
- test server `/slow` verifies a 20 ms deadline; registration stress 50/50.

Increment 17 (2026-12-25, registration lifecycle):

- `RegistrationSession`: background POST with configurable retry policy,
  optional backend GET heartbeat, optional best-effort DELETE on stop,
  409 conflict policy for auto-registered vs operator-owned records,
  best-effort error state;
- tests: retry, heartbeat, stop/unregister, conflict and max-attempt policies;
  initially CTest **8/8** under MinGW and MSVC.

Increment 23 (2026-12-25, child process supervisor):

- `ProcessSupervisor`: start/observe/wait/force-stop one child process, with
  executable/arguments/working-directory spec;
- Windows uses `CreateProcessW` and `TerminateProcess`; POSIX uses
  `fork`/`execvp`, a CLOEXEC exec-error pipe, SIGTERM and SIGKILL;
- tests: start, duplicate start, marker/wait, natural exit code, timeout,
  missing executable, unstarted wait; CTest **9/9** under MinGW/MSVC and
  initial Linux build;
- limitations: inherited stdout/stderr/environment, no output capture, no
  environment overrides, no restart/backoff, no job-object/process-group
  orphan guard.

Increment 24 (2026-12-25, stream auth wrapper):

- `ApiAuth::wrap_stream(StreamHandler)`: rejects unauthenticated stream routes
  with a 401 `StreamResponse` carrying the configured generic/genapi body and
  content type, then writes and finishes it through the common stream writer;
- authenticated requests delegate to the inner stream handler;
- tests: generic and genapi 401 envelopes, valid token, stream body/finish;
  CTest **9/9** under MinGW/MSVC and Linux;
- limitation: the 401 is still sent chunked because it travels through the
  streaming route; it is not yet wired into an adapter stream endpoint.

Increment 27 (2026-12-25, genapi router error format):

- `Router::set_error_format(RouterErrorFormat::genapi)` makes unmatched
  404/405 responses use the nested `error.code`/`error.message` envelope with
  `application/json; charset=utf-8`; the compact default is unchanged;
- mediaworker and unimateworker select it; route-specific genapi messages and
  method-agnostic `/health` remain adapter differences;
- tests: nested/compact 404/405, Allow header, media/unimate adapter suites;
  common **9/9** under MinGW/MSVC and Linux.

Increment 28 (2026-12-25, graceful drain):

- `HttpServer::drain(on_drained)`: stops accepting, tracks in-flight requests
  atomically with the drain decision, invokes the callback on the io_context
  after the last active request completes, closes keep-alive connections after
  their active response, and rejects requests arriving on idle connections
  after drain starts;
- test: blocked in-flight request completes before callback; new connections
  are rejected; common **10/10** under MinGW/MSVC and Linux;
- initial limitation: idle keep-alive sockets were not proactively closed when
  no request was in flight; increment 29 closes them on drain.

Increment 29 (2026-12-25, proactive idle-connection drain):

- drain now snapshots accepted sessions on the io_context: idle keep-alive
  sessions are closed immediately; active ones finish their current request
  and close; the callback still waits for every in-flight request and for the
  session-drain phase;
- new accepts that race with drain are closed without entering the router;
- tests: idle keep-alive socket is closed by drain; drain stress 5/5 passing;
  CTest **10/10** under MinGW/MSVC and Linux.

Increment 32 (2026-12-25, HEAD suppression):

- `HttpServer` answers HEAD with status and headers only, preserving the
  GET-body `Content-Length` (except 204/304); handler bodies are not written;
- `HttpClient` reads only the header block for HEAD and returns an empty body;
- tests: server HEAD body/content-length, client HEAD parsing, unimate asset
  HEAD helper; common **10/10** and unimate **4/4** under MinGW/MSVC/Linux;
- limitation: Router has no HEAD→GET fallback for GET-only routes, and HEAD
  against streaming routes is not body-suppressed.

Increment 37 (2026-12-25, any-method routes):

- `Router::add_any(path, handler)` accepts every HTTP method for an exact path;
- mediaworker/unimateworker register `/health`, `/api/version` and
  capabilities with it, matching genapi's method-agnostic handlers while
  job/asset routes stay method-explicit;
- tests: router any-method, media/unimate POST health/version/capabilities;
  common **10/10**, media **3/3**, unimate **4/4** under MinGW/MSVC/Linux.

Increment 39 (2026-12-25, async response):

- `AsyncResponse`/`AsyncHandler`/`Router::add_async`: a handler starts work on
  another thread and completes with a normal `Response`; completion is posted
  to the session executor with request version/keep-alive and `prepare_payload`;
- request stays active until completion, so drain waits for it; duplicate
  completion is ignored; HEAD works through the normal head path;
- new CTest proves an async request does not block a synchronous request, and
  common is **11/11** under MinGW/MSVC/Linux;
- initially not used by adapters; cppworker Stage 2a now uses it for async
  generation. Async auth/cancel/timeout remain pending.

Increment 40 (2026-12-25, async auth + runtime work guard):

- `ApiAuth::wrap_async(AsyncHandler)` completes rejected async requests with
  the normal 401 Response and delegates valid tokens;
- `WorkerRuntime` creates an executor work guard in start() and releases it
  only after adapter stop() has joined adapter workers, so delayed async
  completions can still be posted and delivered;
- tests: async auth 401/200; common **11/11**; cppworker Stage 2a async route
  tests exercise the guard with a real scheduler;
- limitation: adapters must finish/join their own async work before stop()
  returns; the guard is not a replacement for a request timeout.

Increment 42 (2026-12-25, hybrid dispatch routes):

- `Router::add_dispatch(method, path, handler)` returns a `DispatchResult` and
  lets one route choose `Response`, `AsyncResponse` or `StreamResponse` per
  request (for example stream/non-stream on the same `/api/generate` path);
- method matching, 404/405/Allow and auth wrapping remain the caller's
  responsibility for dispatch routes;
- router tests cover Response dispatch and method enforcement; common remains
  **11/11** under MinGW/MSVC/Linux.

Adapter skeletons: [`sdworker`](../adapters/sdworker/README.md),
[`mediaworker`](../adapters/mediaworker/README.md),
[`unimateworker`](../adapters/unimateworker/README.md),
[`cppworker`](../adapters/cppworker/README.md). `sdworker` has health/
capabilities, the sd-engine probe/job protocol, the first image job service on
JobStore, opt-in self-registration, opt-in engine readiness probe and managed
engine process; mediaworker has health/version/capabilities/auth, opt-in
registration, and the built-in synthetic media job/artifact service;
unimateworker has health/version/capabilities/auth, opt-in registration and the
built-in synthetic asset store/preprocess plus built-in jobs/artifacts;
cppworker has health/version, opt-in registration, an opt-in Stage 0
CPU/CUDA/Vulkan smoke, Stage 1a `LlamaEngine`, Stage 1b engine routes and
Stage 2a async generation queue (`/api/generate` via AsyncResponse). Streaming,
slots, full model lifecycle, external media engines remain pending.

Linux compile/test passed for common runtime and all four adapters in WSL
(GCC 15.2, initial validation; pinned Linux Boost still pending).

Still pending: metrics/identity/service integration, downloads, HEAD→GET for
GET-only routes, production pinned Boost, registration wiring for remaining
systems, process-supervisor integration into other adapters, async/cancel/
scheduler wiring, and the remaining engine/model lifecycle work.

## Dependencies

- Boost.Beast/Asio — header-only, no compiled Boost libraries;
- nlohmann/json 3.12.0 — vendored at `third_party/nlohmann/json.hpp` (MIT,
  see `third_party/nlohmann/LICENSE.MIT`);
- no curl/OpenSSL link dependency yet; TLS and async engine clients are not
  part of this increment.

## Build

Boost.Beast/Asio are header-only here; do not link a compiled Boost library.
Point CMake at the pinned Boost headers with `OL_BOOST_INCLUDE_DIR` or
`BOOST_ROOT`.

Windows, MinGW:

```powershell
cmake -S native/worker-runtime -B native/worker-runtime/build-mingw -G Ninja `
  -DCMAKE_CXX_COMPILER=C:/MinGW/bin/g++.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/worker-runtime/build-mingw -j 4
ctest --test-dir native/worker-runtime/build-mingw --output-on-failure
```

Windows, MSVC: open a Visual Studio developer shell, pass `-DCMAKE_CXX_COMPILER=cl.exe`
and the pinned header path, then build/test the same way. The initial compile
check used MSVC 19.44 with header-only Boost; the production dependency must be
a pinned/vendored Boost header set, not a system installation.

Linux (GCC/Clang, Make or Ninja): use the same CMake project with a Linux Boost
include tree, for example:

```sh
cmake -S native/worker-runtime -B /tmp/ol-worker-runtime-linux \
  -DCMAKE_BUILD_TYPE=Release -DOL_BOOST_INCLUDE_DIR=/path/to/boost/include
cmake --build /tmp/ol-worker-runtime-linux -j 4
ctest --test-dir /tmp/ol-worker-runtime-linux --output-on-failure
```

Initial Linux compile/test was verified in WSL with GCC 15.2 against the
header-only Boost 1.84 tree from the MinGW prefix; the temporary build was in
`/tmp` and was removed. GCC 15 emitted a Boost.Asio resolver
`-Wstringop-overflow` warning in those headers; tests passed. A pinned Linux
Boost tree is still required for production.

Build directories are ignored by `.gitignore` (`build-*`). Remove them when
they are no longer needed to keep disk usage under control.

## Scope note

This module is the common runtime, not a worker adapter. The balancer and Go
workers are not changed. See
[docs/architecture/windows-worker-runtime.ru.md](../../docs/architecture/windows-worker-runtime.ru.md)
and [R1119](../../docs/plans/2026-12-24-common-windows-worker-runtime.ru.md).
