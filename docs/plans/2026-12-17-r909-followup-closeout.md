# R909 follow-up closeout plan (2026-12-17)

Goal: `goal-49292509-bffe-4fc1-a29a-34f1680a764c`.

This plan closes the defects left open after the 2026-12-17 R908/R906/Qwen4/R909
sessions. Work is ordered so that the request path stops losing client load
parameters first, then the capacity-plan/RPC race is closed, then the live stand
is verified with the active donor (`cppworker-cyborg-bundled-agent`), and only
then are the remaining R908/R909 rollout items completed.

## 1. Request-driven auto-load (in progress)

Contract:

`explicit request load field > pinned profile (fallback) > default profile > cppworker env`

- Parse `num_batch`, `num_gpu`, `parallel`, `kv_cache_type`, `flash_attn`,
  `use_mmap`, `advanced` and `num_ctx` from both Ollama `options.*` and the
  OpenAI/generic root.
- Keep `LoadOrigin=request` for client auto-load and preserve the pinned-profile
  override only for manual loads (`LoadOrigin` empty/manual).
- Use one `ResolvedLoadSpec` for the request fields; seed provenance from it so
  a profile/backend resolver fallback is not reported as `request`.
- R900/R902 planning must use the same effective `parallel`/`kv_cache_type` as
  the final load body.
- Done in code: extractor, `ResolvedLoadSpec`, `LoadSources`, profile fallback
  branch, R900 plan parity, handler/generic wiring, provenance for
  `placementPolicy`, tests.
- R659/R876b cold-load pre-start paths now also receive the request spec; warmup
  uses the queue plan window but preserves the request's other load fields, with
  profile hints filling only missing keys.
- Still to check: live donor verification and full-suite regression run.

## 2. RPC layout / capacity-plan race (in progress)

- Build the R900/R902 capacity plan only after `EnsureRPCLayout` has applied the
  current composition.
- If a stale plan still exists when the guard degrades the layout, drop
  `plan_id` instead of sending a doomed lease.
- R870 actual-layout logging (`layoutActualFactsR870`/`noteLayoutActualR870`)
  already reads `device_layers` from worker metrics in this workspace; the old
  4/38 line is not emitted by this code. Verify on the deployed image with a real
  18/24 layout.
- Remaining: live force-degrade test with the donor active and preserving the
  worker crash stderr/abort reason across restarts.

## 3. R908 leftovers

- R909 implemented `on` for both cold-load paths (3b and 3c): potential
  recommendation now applies among all hard-eligible candidates, not only tied
  ones. `off`/`shadow`/`soft` semantics are unchanged. For the next stand
  deployment `LB_POTENTIAL_PLACEMENT=soft` is enabled (safer tie-breaker);
  switching to `on` still requires a decision on the v2 calibration gaps
  (Qwen3-4B ctx 1024 decode order mismatch, noisy prefill).
- Resolve the v2 calibration gaps (decode order 5/6, Qwen3-4B ctx 1024,
  noisy prefill, NVML `GetNumGpuCores` fallback).
- R909 safe fallback: unknown-geometry `memfit` verdict now sets
  `LoadModelOpts.PlanUnknown` and the load drops RPC servers in non-legacy
  layout modes, so the legacy tensor split cannot allocate RPC CPU/RAM layers
  blindly. Tests cover both the decision and the invalid-GGUF path.
- R909 error semantics: `require_full_vram` refusals from sync load,
  load-with-params and reload now return HTTP 422 instead of 500; tests cover
  the classifier and wiring.
- Still to do: partial-offload VRAM-shortage live run and enabling/deciding
  `on`/`soft` with calibration data.

## 4. Live stand and donor verification

- Build images for R906.3 and the new R909 follow-up code; the last archive
  showed `balancer:r906.1c` / `cppworker:gpu-r906.2`, not R906.3.
- Validate with the active donor (`cppworker-cyborg-bundled-agent`):
  - long Cline/OpenWebUI request and two slots;
  - request-load fields win over pinned profile;
  - layout degradation does not produce `409 capacity plan is no longer active`;
  - the real model decode path (not only `gcc -fsyntax-only`) works.
- The local stack currently reports healthy backends; confirm donor role before
  each destructive/live scenario.

## 5. R909 staged WebUI items

- Migrate GGUF/settings/forms to keyed rendering and finish the persistent
  UI-state store for tabs, filters and form drafts.
- Add server snapshot revisions/ETag and complete WS invalidation beyond
  `agents`/`queue`; remove legacy guards once the corresponding pages are
  migrated.

## 6. Verification and hygiene

- Keep `go test -tags llama_stub ./...`, `node scripts/run-webui-tests.js
  --quiet`, browser-smoke and asset checks green.
- Fix or document the Windows `TestProfilesPersistence_AtomicWrite` flake.
- Address the pre-existing documentation/i18n gates debt (five known
  doc-pair problems and the i18n budget 586/471) without adding new debt.
- Update `CHANGELOG.md` and the staged rollout document after each stage.
