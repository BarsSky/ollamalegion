# Plans and session reports (catalog)

Plans are historical records: they are not part of the bilingual documentation
gate and remain in their original language. This English page is the entry point;
the complete dated catalog is maintained in [README.ru.md](README.ru.md).

## Latest snapshot (2026-12-24)

- Latest release: `balancer:r1112` (`3da0a3d7`), `webui:r1111`,
  `cppworker:gpu-r1111` (both from `a5d33e9b`); R1111 closed the structural CI
  guards, R1101 property/KV-preview/auto-grow, R1108 and the local R1100 part.
- CI: `CI` 51518697244 and `test` 51518697163 on `3da0a3d7` are successful
  (lint, i18n, WebUI static/JS, C-bridge, ubuntu fallback, self-hosted Windows);
  R506/R628 structural guards are green; `llama.cpp pin matrix` is green.
- Per-model admission: Stages 0–3 (R1071/R1072) are implemented. The local live
  check confirms two models on one backend (slots `1+1`, `maxModels=1` does not
  cut them) and no extra queue. A second copy on a second node and
  Qwen4/Qwen3.5 remain external.
- Per-slot context: R1101/R1107/R1109/R1111 are locally closed: property tests,
  exact f16/q8_0 KV preview, auto-grow/AutoTune guard and the pinned slotPlan
  fix. Live Qwen3-4B confirms `kv_unified`, classes and `num_ctx=8192 → agent`.
  Live Qwen4 and the 2×131k+6×16k comparison remain.
- Live/external tails: R1108 long non-stream and lock/health are confirmed
  (6000 tokens, 82.7 s); R1095 Nemotron/Muse GGUF, Qwen4/Qwen3.5, a second copy,
  remote CI/Muse Glimmer 1.5/vision/RPC and the second stand are external.
- 2D/OpenBone: the full `@openbone/cli` path is deliberately deferred; CLI
  0.4.21 cannot read `.obonb` and there is no dependency consumer. The patch is
  kept at `artifacts/openbone-package-proposal.patch`; the next step is
  `.obonb → .obone` via `parseDocument`/`serialize` or the runtime/player.
- Local backlog plan:
  [local remainder 2026-12-23](2026-12-23-local-remainder.ru.md) — local items
  0–4 are closed and external tails are marked explicitly.
- R1113 (2026-12-24):
  [sampling ranges and slot visibility](2026-12-24-sampling-and-slot-observability.ru.md)
  — archive review of Qwen4: 8k chat classes cannot fit requests with
  `max_tokens`; only agent1/agent2 are active. Fixed `waiting`, added ActiveSlots,
  ranges/validation and recommendation persistence; batched `top_p/top_k` are
  still not applied. Image build/deploy waits for Docker.
- R1114 (2026-12-24):
  [live window recommendation](2026-12-24-slot-window-recommendation-r1114.ru.md)
  — worker demand ring, p50/p95/p99/max, separate live block with 2%/256
  headroom and an Apply button (draft only); runtime `need` is unchanged.
- Second stand Qwen4 manual runbook (2026-12-24):
  [offline runbook](2026-12-24-second-stand-qwen4-manual-runbook.ru.md)
  — preflight, R1114 baseline, measurements, MTP go/no-go, rollback and report
  template; no CI and no automatic profile changes.
- R1115 (2026-12-24):
  [MoE cache, MTP and RPC readiness](2026-12-24-moe-mtp-rpc-readiness.ru.md)
  — A+ in progress: memory/capability/load foundation and operator-only MoE
  fields are implemented; MTP design gate returned no-go for Qwen4 in this
  phase. Remaining: shadow mode, MTP helper, complete profile/UI/rebuild
  paths, RPC donor window and the offline manual runbook. Worker-visible RAM
  is ~19.54 GiB (Docker/WSL2 20GB), the local Nemotron file is Q5_K_M 26.04GB,
  and Qwen4 is not present locally; the second stand is tested manually.

## Historical snapshot (2026-12-20)

- **Local closeout:** [R911+ local closeout backlog](archive/2026-12-19-local-closeout-backlog.ru.md) — ✅ locally closed 2026-12-20; physical PWM/IPMI remains a separate Linux acceptance.
- **2D studio — format validation (2026-12-19, done):** OpenBone 0.4.21 was verified: a `.obonb` with 8 frames, a `sequence` and an embedded WAV is valid; the `footstep` event and sound fire at 0.5 s (frame 4 at 8 fps); the web player and WebM (onset 0.500 s) confirm sync; sprite sheets and exports work. Limits: CLI 0.4.21 does not read `.obonb`, export defaults to 30 fps, alpha needs `--transparent`, engine packs carry no sound/events. No code or WebUI changes; results are in §11 of the [2D studio plan](2026-12-19-2d-character-studio.ru.md). **Currently in progress in the 2D stream:** R957–R1041 are the `#studio2d` prototype (OpenBone import/preview, summary and events), the client-side `.obonb/.obone` build from a PNG sprite-sheet grid or a TexturePacker/Aseprite JSON sheet (including up to two event sounds with multiple event frames and animation name/mode), a minimal T2I form via `/v1/images/generations` with image-model hints, a client-side `.studio2d.json` project, the "generated image → sheet" transition, PNG download and generation history; server-side `studio2dworker` project storage, export queue, deployment wiring and WebUI integration are started (R1015–R1018), engine packs for Godot (R1019), Unity (R1020), Flutter (R1021) and generic (R1022), plus server project deletion in WebUI (R1025), release wiring (R1026), an image-backend selector in T2I (R1029) and export history in WebUI (R1035) and a live all-engine smoke (R1039) are added; npm dependencies for `@openbone/cli/core/runtime` are prepared in the working tree, but the full `@openbone/cli` path is next.
- **Parallel model:** [2D character studio: sprites, characters, sound and a format for 2D games](2026-12-19-2d-character-studio.ru.md) — a separate stream: a new WebUI page, image/sprite/frame generation, sound and a single-file character format (OpenBone); `imageworker` is not extended. Status: format validated, recommended for adoption; R957–R1041 are the page prototype, PNG-grid or JSON-sheet builder (with up to two event sounds, multiple event frames and animation mode), minimal T2I form with model hints, client project, T2I→sheet transition, PNG download and generation history, server-side project storage (`studio2dworker`/`/api/v1/studio2d/projects`, R1015) an export queue with a universal spritesheet pack (`/api/v1/studio2d/jobs`, R1016) deployment wiring (Dockerfile/compose/nginx, R1017) WebUI integration of server projects/export (R1018) and engine packs for Godot, Unity, Flutter and generic (R1019–R1022), server project deletion in WebUI (R1025), release wiring (R1026) and an image-backend selector in T2I (R1029) and export history in WebUI (R1035); the full `@openbone/cli` path is not started; no overlap with the UniMate engine/API except the WebUI shell/menu.
- **UniMate model API, docs and viewer:** [plan](2026-12-19-unimate-model-api-and-viewer.ru.md) — stage 1 published `GET /api/v1/unimate/contract` (R929); GLB viewer added (R947), expanded help added (R948); variant B implemented in code (R952–R954: schemas, gate, execution, OpenAI/Ollama/generic injection); mock-stack contract (R955) and variant-B (R956, both surfaces; rerun R1009 — 44/44) live smoke passed; live run with a real model/GPU remains.
- R909/R910 were closed locally; deployed images: `webui:r917.2`,
  `balancer:r917.2`, `unimateworker:r911.2`, `unimate-engine:r911.1`.
- The local test gates are green: full Go before C3, then the context-optimizer
  package, all of the API and the targeted balancer tests; WebUI 216/216,
  `run-checks.ps1`, live smoke, settings live-check, docs/i18n/asset/ctx checks.
- Locally closed in R911: thermal target/diagnostics and honest no-channels UI;
  UniMate worker+engine with mock and real GPU runs (preprocess, generation,
  cancellation, artifacts); keyed UniMate jobs/assets.
- R912 closed the UniMate page item after the screenshot: nginx preview routing
  fixed, real UniMate rigs loaded and previewed, failed-preprocess temp cleanup
  fixed, and keyed card focus preserved. The page now serves `preview.png` for
  rigs and job artifacts; the synthetic `humanoid.glb` remains a mock-only
  fixture and is not supported by the real engine.
- R248 was verified and closed on 2026-12-19: image streaming works on OpenAI
  SSE and Ollama NDJSON, `capabilities.vision` follows the loaded mmproj, and
  the default-on gate matches the compose fallback, bundled env template, and
  feature-switch documentation.
- The context optimizer C0–C4 was closed locally on 2026-12-19: relevance-guided
  victim selection, async summary, self-compaction detection, dry-run preview,
  hardening and a live C3 quality check of **10/10** on local Qwen3-4B;
  `balancer:r917.2` / `webui:r917.2`.
- The llama.cpp CI matrix was closed locally on 2026-12-19: reusable
  `test-c-bridge` plus `llama-cpp-matrix` for `current`/`v1.0.0`, with a CMake
  feature probe; CPU build and ctest 11/11 on both refs. v1.0.0 lacks
  `common_chat_templates_set_specials`/`common_peg_tokens`, so the bridge takes
  its legacy branch and the specials-specific check is skipped there. No
  remote GitHub Actions run was triggered; second-stand deployment is out of
  scope.
- **Documentation:** the baseline is closed as of 2026-12-20 — `verify-doc-pairs` 0, `verify-docs-complete` 0, `check_docs_claims` 0 (107 pairs, 1414 relative links). Added English pairs for `context-numbers`, `feature-switches`, `debts`, and `operations/trainer`; synced `troubleshooting.md` with RU; split `request-lifecycle` into technical and human-readable (diagram) pairs. `scripts/docs-gate-baseline.json` is now empty.
- Still open locally: physical fan `apply/restore` on a Linux host with hwmon/IPMI (hostId and physical acceptance are outside the Windows stand). R247 is complete within its plan's scope.
- Operational validation outside the local scope: `leastconn` live distribution
  measurement on two or three nodes and the enable decision; the implementation
  is complete and `unified` remains the default.
- Out of scope for the current goal: the second stand, real Qwen4/Cline/OpenWebUI
  acceptance, R908 on-calibration, owner `num_ctx`/`parallel`, automatic
  selection for a free copy, manual donor layer selection, functional fan
  rework, lease priority/auto-owner.
- **llama.cpp (target: Muse Glimmer 1.5):** the pin and image are already on
  `cd2112da81` with RPC `12.0.0` (`cppworker:gpu-r1109`); `patches-v1.5` and the
  1.5-ref CI matrix are present. v1.2.0 remains the preparation base. Still open:
  remote CI, live Muse Glimmer 1.5/vision/RPC acceptance and optional PR #35154
  (hybrid SWA-KV).
- **Plan stack audit (2026-12-20):** 53 root plans before the audit; 33 completed/
  obsolete plans moved to `archive/`; 1 new plan added; 21 root plans remain with
  open items or future stages. Code/docs links were updated; no unindexed root
  plans remain.

## Plan queue (updated 2026-12-23; original snapshot 2026-12-20)

The repository root keeps only plans with open items or future stages; completed
and obsolete plans are archived. Other sessions may update their plan files in
parallel, so re-read the current file before working on one. The complete
queue, the suggested overall order and the lifecycle rules are in the Russian
catalog: [README.ru.md](README.ru.md).

- **In progress:** per-model admission (R1071/R1072 Stages 0–3 implemented;
  conditional crash artifact and Qwen4/multi-model are the remaining tails),
  per-slot context (R1101/R1107/R1109 code/UI/shared guard done; Qwen4 live,
  property tests, exact KV preview and auto-grow guard remain), the 2D studio
  (R957–R1041 preview, PNG/JSON sheet builder with two event sounds and multiple
  frames, minimal T2I with model hints, client project, T2I→sheet, PNG download
  and history; server-side storage/export, deployment wiring and UI integration
  started, engine packs for Godot/Unity/Flutter/generic added, server project
  deletion in WebUI, release wiring, image-backend selector and export history
  added, OpenBone CLI dependencies prepared, full `@openbone/cli` path next) and
  UniMate variant B (implementation and mock-stack live smoke done; real
  model/GPU smoke next).
- **Next major step:** llama.cpp acceptance for Muse Glimmer 1.5 — the pin and
  image are on `cd2112da81` (RPC 12); remaining work is remote CI and live
  Muse Glimmer 1.5/vision/RPC acceptance, not the pin change.
- **Waiting for decisions/conditions or an external stand:** placement P2,
  memory-fit, image-generation leftovers, image catalog autoload, two-machine
  distribution, `leastconn` live validation, readability follow-up, §8.5
  WebUI/compute-buffer and F8 handler path, A10/WIN R0/R5, WebUI debt
  (partially: #1/#2/#3/#4/#5/#6/#7/#8/#9/#10/#11/#12/#13/#14/#15/#16/#17/#18/#20/#21/#22/#23/#24 closed; #18 advanced/defaults/Ollama/auth/datasets/training-page/media-page/image-test-page/monitor-backends/tests-page/autotune-history/autotune-badges/autotune-settings/monitor-charts/api/demo i18n wave, #19 advanced-schema fixture test, direct tests for all five previously uncovered modules and executing render tests for diagnostics sections (load plan/backend flags/truncations), #20 minimum done),
  turn-control, R900 memory/task, and R906 next stage, plus thermal hosts.
- **Long-term backlog:** finetune/media backends, trainer engines, B8 tensor
  parallelism.

## Current release plans

| Date | Plan |
|---|---|
| 2026-12-25 | [R1120: lock_stuck p.mu, Nemotron 404 and Qwen4 layout on two A10s](2026-12-25-lock-stuck-file-placement-r1120.ru.md) |
| 2026-12-19 | [2D character studio: sprites, characters, sound and a format for 2D games (proposal)](2026-12-19-2d-character-studio.ru.md) |
| 2026-12-19 | [UniMate model API, page help and animation viewer](2026-12-19-unimate-model-api-and-viewer.ru.md) |
| 2026-12-19 | [llama.cpp: update to a Muse Glimmer 1.5 support commit (future plan)](2026-12-19-llama-cpp-v1.2.0-upgrade.ru.md) |
| 2026-12-17 | [Thermal hosts rework](2026-12-17-thermal-hosts-rework.md) |
| 2026-12-16 | [R906: VRAM-first tiered allocation](2026-12-16-vram-first-tiered-allocation.ru.md) |
| 2026-12-08 | [WebUI technical debt snapshot](2026-12-08-webui-debts.ru.md) |
| 2026-12-07 | [R861: llama.cpp control, RPC and A10 cache](2026-12-07-full-llama-control-and-rpc-cache.ru.md) |
| 2026-12-04 | [Trainer engines and media/HuggingFace sources](2026-12-04-trainer-engines-and-media-hf.ru.md) |

## Historical material

- Complete dated list (including all older plans and their RU/EN links):
  [README.ru.md](README.ru.md).
- The former "live roadmap" frozen at R82 (2026-09-25):
  [archive/2026-09-25-roadmap-r82.md](archive/2026-09-25-roadmap-r82.md).
  It is kept as history; the current status is above; the R911 closeout plan is in the archive.
