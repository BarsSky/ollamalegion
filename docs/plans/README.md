# Plans and session reports (catalog)

Plans are historical records: they are not part of the bilingual documentation
gate and remain in their original language. This English page is the entry point;
the complete dated catalog is maintained in [README.ru.md](README.ru.md).

## Current status (2026-12-19)

- **Active local plan:** [R911+ local closeout backlog](2026-12-19-local-closeout-backlog.ru.md).
- R909/R910 were closed locally; deployed images: `webui:r917.2`,
  `balancer:r917.2`, `unimateworker:r911.2`, `unimate-engine:r911.1`.
- The local test gates are green: full Go before C3, then the context-optimizer
  package, all of the API and the targeted balancer tests; WebUI 214/214,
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
- Still open locally: physical fan `apply/restore` on a Linux host with
  hwmon/IPMI (hostId and physical acceptance are outside the Windows stand);
  documentation baseline debt (8 doc-pair and 5 docs-complete entries remain
  filtered as known debt). R247 is complete within its plan's scope.
- Operational validation outside the local scope: `leastconn` live distribution
  measurement on two or three nodes and the enable decision; the implementation
  is complete and `unified` remains the default.
- Out of scope for the current goal: the second stand, real Qwen4/Cline/OpenWebUI
  acceptance, R908 on-calibration, owner `num_ctx`/`parallel`, automatic
  selection for a free copy, manual donor layer selection, functional fan
  rework, lease priority/auto-owner.

## Current release plans

| Date | Plan |
|---|---|
| 2026-12-19 | [2D image animation in imageworker and WebUI menu structure (proposal)](2026-12-19-image-animation-and-menu.ru.md) |
| 2026-12-19 | [R911+ local closeout backlog, fan verification and UniMate](2026-12-19-local-closeout-backlog.ru.md) |
| 2026-12-18 | [R910: model parameters, chat ownership and capacity](2026-12-18-r910-model-policy.md) |
| 2026-12-16 | [UniMate animation service specification](2026-12-16-unimate-animation-service.ru.md) |
| 2026-12-16 | [R906: VRAM-first tiered allocation](2026-12-16-vram-first-tiered-allocation.ru.md) |
| 2026-12-16 | [R907: memory scenarios](2026-12-16-memory-scenarios-r907.ru.md) |
| 2026-12-08 | [WebUI technical debt snapshot](2026-12-08-webui-debts.ru.md) |
| 2026-12-08 | [Repository cleanup before 0.7.621](2026-12-08-repo-cleanup.ru.md) |
| 2026-12-07 | [R861: llama.cpp control, RPC and A10 cache](2026-12-07-full-llama-control-and-rpc-cache.ru.md) |
| 2026-12-04 | [Trainer engines and media/HuggingFace sources](2026-12-04-trainer-engines-and-media-hf.ru.md) |

## Historical material

- Complete dated list (including all older plans and their RU/EN links):
  [README.ru.md](README.ru.md).
- The former "live roadmap" frozen at R82 (2026-09-25):
  [archive/2026-09-25-roadmap-r82.md](archive/2026-09-25-roadmap-r82.md).
  It is kept as history; the current status is above and in the R911 plan.
