# Планы и отчёты сессий (каталог)

Каталог всех файлов `docs/plans/`: дата, заголовок, ссылки RU/EN. Планы - исторические записи: они не входят в двуязычные док-ворота и остаются на языке оригинала. Новые планы добавляйте сюда же строкой с датой.

## Текущее состояние (2026-12-19)

- **Активный локальный план:** [R911+ локальный closeout остатков](2026-12-19-local-closeout-backlog.ru.md).
- R909/R910 закрыты локально; развёрнутые образы: `webui:r917.2`,
  `balancer:r917.2`, `unimateworker:r911.2`, `unimate-engine:r911.1`.
- Локальные ворота зелёные: полный Go (до C3; после C3 — контекстный пакет,
  весь API и целевые balancer-тесты), WebUI 214/214, `run-checks.ps1`,
  live smoke, settings live-check, doc/i18n/asset/ctx-проверки.
- В R911 локально закрыты: target/диагностика обдува и честный UI «каналов нет»;
  UniMate worker+engine (mock и реальный GPU: preprocess, генерация, отмена,
  артефакты); keyed-обновление заданий и ригов UniMate.
- В R912 закрыт пункт страницы UniMate после скриншота: исправлена маршрутизация
  превью через nginx, загружены реальные риги UniMate с превью, исправлена
  очистка temp после неудачной разметки и сохранение фокуса в keyed-карточках.
  Страница отдаёт `preview.png` ригов и артефактов; синтетический
  `humanoid.glb` остаётся mock-фикстурой и реальным движком не поддерживается.
- R248 сверен и закрыт 2026-12-19: stream с картинками работает на OpenAI SSE и
  Ollama NDJSON, `capabilities.vision` следует за реально загруженным mmproj,
  default-on гейт выровнен с compose fallback, bundled env-шаблоном и
  документацией переключателей.
- Оптимизатор контекста C0–C4 закрыт локально 2026-12-19: relevance-выбор жертв,
  async-сводка, self-compaction детект, dry-run предпросмотр, укрепление и
  live-проверка C3 **10/10** на локальной Qwen3-4B; `balancer:r917.2` /
  `webui:r917.2`.
- llama.cpp CI-матрица закрыта локально 2026-12-19: reusable
  `test-c-bridge` + `llama-cpp-matrix` для `current`/`v1.0.0`, CMake feature
  probe; CPU-сборка и ctest 11/11 на обоих ref. На v1.0.0 нет
  `common_chat_templates_set_specials`/`common_peg_tokens`; мост использует
  legacy-ветку, specials-специфичная проверка пропускается. Удалённый
  GitHub Actions прогон не запускался; выкат на второй стенд вне объёма.
- Остаётся локально: физический `apply/restore` обдува на Linux-хосте с
  hwmon/IPMI (hostId и физическая приёмка вне Windows-стенда); baseline-долг
  документации (8 doc-pair и 5 docs-complete записей пока фильтруются как
  известный долг). R247 закрыт в объёме своего плана.
- Операционная проверка вне локального объёма: живой замер `leastconn` на
  двух-трёх узлах и решение о включении; реализация завершена, `unified`
  остаётся дефолтом.
- Вне текущей цели: второй стенд, реальная приёмка Qwen4/Cline/OpenWebUI, R908
  `on`-калибровка, owner `num_ctx`/`parallel`, автоподбор под свободную копию,
  ручной выбор слоёв, продуктовая переработка обдува, lease-приоритет/авто-владелец.
- English entry point: [README.md](README.md).

Исторические планы (с датой до декабря 2026) перенесены в `docs/plans/archive/`; ссылки в таблице ниже указывают на новый путь. В `docs/plans/` остаются только индекс и планы текущего релиза. Часть планов оставлена на месте, потому что на них ссылаются комментарии в коде (`internal/`, `cmd/`, `webui/`) — такие ссылки в этой задаче не правились.

| Дата | Документ | Русский | English |
|---|---|---|---|
| - | План распределения моделей по нескольким машинам (RPC) | - | [EN](archive/rpc-model-distribution-plan.md) |
| - | Round 35 — CppWorker bundled-with-agent r35 (2026-08-12) | - | [EN](archive/round-35-cppworker-bundled-r35.md) |
| - | Round 35c — env-tunable async load polling timeout (2026-08-13) | - | [EN](archive/round-35c-env-tunable-polling.md) |
| - | Round 22 — Общий аудит балансера: полнота проброса Ollama API + LLama.cpp API | - | [EN](archive/round-22-balancer-general-audit.md) |
| - | Round 20: Ollama API Coverage Audit | - | [EN](round-20-ollama-api-coverage-audit.md) |
| - | Round 18 P0.3 — Per-user parallel limit (`MaxParallelPerUser`) | - | [EN](archive/round-18-p0.3-user-parallel.md) |
| - | Round 18: Balancer Architecture Audit | - | [EN](archive/round-18-balancer-architecture-audit.md) |
| - | Round 17 — Multi-GPU / Multi-Backend Test Plan | - | [EN](archive/round-17-multi-gpu-test-plan.md) |
| - | Pre-existing test failures — план доработки | - | [EN](archive/pre-existing-test-failures.md) |
| - | Bug Report — 2026-07-31 — Reasoning не маршрутизируется в правильное поле | - | [EN](bug-2026-07-31-reasoning-not-routed.md) |
| - | B8 — Tensor Parallelism (ПЛАН для следующей сессии) | - | [EN](b8-tensor-parallelism-plan.md) |
| - | Session F — WebUI: UI/UX quick wins (Q3 W3-4 post-final) | - | [EN](archive/2026-q3-session-f-quick-wins.md) |
| - | OllamaLegion — Roadmap Q3 2026 (после B8) | - | [EN](archive/2026-q3-roadmap.md) |
| - | Production-Ready план (Sessions G+): rpc_coordinator + virtual_router + real ggml + CI/CD | - | [EN](2026-q3-production-ready-plan.md) |
| 2026-12-19 | 2D-анимация из изображения в imageworker и структура меню WebUI (предложение) | [RU](2026-12-19-image-animation-and-menu.ru.md) | - |
| 2026-12-19 | R911+: локальный closeout остатков, проверка обдува и UniMate | [RU](2026-12-19-local-closeout-backlog.ru.md) | - |
| 2026-12-18 | R910: параметры моделей, владение чатами и ёмкость — поставка и локальный closeout | [RU](2026-12-18-r910-model-policy.md) | - |
| 2026-12-16 | ТЗ: сервис анимации UniMate — unimateworker + unimate-engine + страница «Анимация» в WebUI | [RU](2026-12-16-unimate-animation-service.ru.md) | - |
| 2026-12-16 | R906: VRAM-first приоритет памяти, локальная RAM перед донорской, фиксация GPU-слоёв и контракт компенсирования | [RU](2026-12-16-vram-first-tiered-allocation.ru.md) | - |
| 2026-12-16 | R907: сценарный memory-стенд балансера — клиенты и бэкенды с VRAM/RAM/KV | [RU](2026-12-16-memory-scenarios-r907.ru.md) | - |
| 2026-12-08 | Технический долг WebUI — срез 2026-12-08 (0.7.621 / R864) | [RU](2026-12-08-webui-debts.ru.md) | - |
| 2026-12-08 | Чистка репозитория перед релизом 0.7.621 (R864) — план и статус | [RU](2026-12-08-repo-cleanup.ru.md) | - |
| 2026-12-07 | R861: полноценное управление llama.cpp, RPC и кэш на A10 | [RU](2026-12-07-full-llama-control-and-rpc-cache.ru.md) | - |
| 2026-12-04 | План: движки обучения (конструктор) и источники медиа (HuggingFace) | [RU](2026-12-04-trainer-engines-and-media-hf.ru.md) | - |
| 2026-11-27 | Оптимизатор контекстного окна в балансере: отдельный отключаемый модуль | [RU](archive/2026-11-27-context-optimizer.ru.md) | - |
| 2026-11-26 | Разбор замечаний владельца проекта 2026-11-26: сделано и что осталось | - | [EN](archive/2026-11-26-owner-notes-triage.md) |
| 2026-11-25 | Дообучение под домен и медиа-бэкенды (музыка, 3D): план, экономика, ресурсы | - | [EN](2026-11-25-finetune-and-media-backends.md) |
| 2026-11-24 | План: разбор оставшихся дефектов (реестр к реализации) | - | [EN](2026-11-24-remaining-defects.md) |
| 2026-11-24 | План: модуль ре-экспорта моделей (GGUF / diffusion bundles) | - | [EN](archive/2026-11-24-gguf-reexport-module.md) |
| 2026-11-24 | Отложенный реестр: что осознанно НЕ закрыто и почему | - | [EN](archive/2026-11-24-deferred-register.md) |
| 2026-11-19 | WebUI: разбор страниц, скрытого и лишнего + нужна ли первичная инициализация (2026-11-19) | - | [EN](archive/2026-11-19-webui-pages-and-setup.md) |
| 2026-11-19 | Замечания оператора по WebUI и балансеру: что править и где проблемы НЕТ (2026-11-19) | - | [EN](2026-11-19-webui-and-balancer-fixes.md) |
| 2026-11-19 | RPC-раскладка по выбранной сети: интерфейсы, связи, роли (фича на будущее) | - | [EN](archive/2026-11-19-rpc-network-links-feature.md) |
| 2026-11-19 | Читаемость и разбиение перегруженных файлов (не путать с «двумя мозгами») | - | [EN](2026-11-19-readability-refactor.md) |
| 2026-11-19 | Аудит согласованности: «одна величина — разные источники» (2026-11-19) | - | [EN](2026-11-19-consistency-audit.md) |
| 2026-11-18 | GPU: отличить «уперлась в память» от «уперлась в вычисления» и учесть это в выборе бэкенда (R495) | - | [EN](2026-11-18-gpu-bottleneck-classifier-r495.md) |
| 2026-11-17 | Окно: один вопрос «надо ли отказывать» для всех путей (R447, вторая половина) | - | [EN](archive/2026-11-17-window-growth-unification.md) |
| 2026-11-17 | WebUI: одна кнопка «Обновить» и авто-обновление, которое обновляет страницу | - | [EN](archive/2026-11-17-webui-refresh-fixes.md) |
| 2026-11-17 | Диагностика дефектов обновления WebUI (Д1 / Д2 / Д3) | - | [EN](2026-11-17-webui-refresh-diagnosis.md) |
| 2026-11-17 | Порядок выбора бэкенда: что заложено и как реализовать `leastconn` (R493) | - | [EN](2026-11-17-selection-order-plan.md) |
| 2026-11-17 | Второй стенд: четыре исправления по числам и занятости (R493, 2026-11-17) | - | [EN](archive/2026-11-17-second-stand-fixes-r493.md) |
| 2026-11-17 | Справка-рекомендации и шаблоны параметров: инвентаризация и проект контракта | - | [EN](2026-11-17-reference-templates-design.md) |
| 2026-11-17 | Справка и шаблоны: страница WebUI поверх готового API | - | [EN](archive/2026-11-17-reference-page-implementation.md) |
| 2026-11-17 | Справка/рекомендации + шаблоны: реализация серверной части | - | [EN](2026-11-17-reference-api-implementation.md) |
| 2026-11-16 | Второй стенд: почему 27B «думает по 5 минут» и как это ускорить | - | [EN](2026-11-16-second-stand-qwen38-speed.md) |
| 2026-11-16 | Продуктовые решения: что нужно выбрать, а не «доделать» | - | [EN](archive/2026-11-16-product-decisions-r493.md) |
| 2026-11-15 | Qwen3.8-27B-FP8 на втором стенде: что получится и что проверить | - | [EN](archive/2026-11-15-qwen38-27b-fp8-second-stand.md) |
| 2026-11-14 | Обновление llama.cpp до v1.0.0: что затронет, как поддержать обе версии, когда делать | - | [EN](archive/2026-11-14-llama-cpp-v1-upgrade.md) |
| 2026-11-01 | Закрытие цели: глобальная проверка API (этапы 1–4) | - | [EN](archive/2026-11-01-goal-closure.md) |
| 2026-10-31 | Два узла: донор стал доступен — что проверено и что нашлось | - | [EN](2026-10-31-two-node-donor-check.md) |
| 2026-10-31 | R364. Профиль модели на legacy-пути загрузки (`POST /api/models/load`) | - | [EN](2026-10-31-load-profile-legacy-path.md) |
| 2026-10-31 | R365. Sync-загрузка (`wait=true`) больше не теряет заявку на загрузку | - | [EN](2026-10-31-load-claim-sync-timeout.md) |
| 2026-10-31 | R368. `/api/generate` изредка отдавал `***` — исправлено шаблоном модели | - | [EN](2026-10-31-generate-raw-prompt-degeneracy.md) |
| 2026-10-31 | R366/R367. flash attention из профиля модели: правильное значение и внятный отказ | - | [EN](archive/2026-10-31-flash-attn-profile-r366-r367.md) |
| 2026-10-30 | R340: детерминированный тест «клиент оборвал SSE-поток посреди ответа» | - | [EN](archive/2026-10-30-sse-abort-test-design.md) |
| 2026-10-30 | Карта маршрутов сообщений: вход → преобразование → воркер → обратно → клиент | - | [EN](2026-10-30-route-map.md) |
| 2026-10-30 | Аудит противоречий и причин регрессии после R320/R321 | - | [EN](archive/2026-10-30-regression-audit.md) |
| 2026-10-30 | Остатки порчи комментариев: 141 строка в 10 файлах | - | [EN](archive/2026-10-30-r310-leftover-mojibake.md) |
| 2026-10-30 | R309–R310: горячие настройки в панели и восстановление комментариев | - | [EN](archive/2026-10-30-r309-hot-settings-and-comments.md) |
| 2026-10-30 | R306–R307: числа в 413 и закрытые административные ручки воркера | - | [EN](archive/2026-10-30-r306-r307-window-numbers-and-worker-auth.md) |
| 2026-10-30 | R305: сборка llama.cpp и окно клиента — что проверено на стенде | - | [EN](archive/2026-10-30-r305-llama-build-and-window.md) |
| 2026-10-30 | R304: донор держит только память мастера | - | [EN](archive/2026-10-30-r304-donor-only-memory.md) |
| 2026-10-30 | R303 — D3 (зависшая загрузка / мусор в in-flight) и D4 (5 минут ожидания + ложное «loaded=0») | - | [EN](archive/2026-10-30-r303-d3-d4.md) |
| 2026-10-30 | R303.1: проверка D3 на стенде и найденный ею дефект | - | [EN](archive/2026-10-30-r303-1-d3-load-wait.md) |
| 2026-10-30 | Решения по полям метрик: «пишется, но не показывается» | - | [EN](2026-10-30-metrics-visibility-decisions.md) |
| 2026-10-30 | Аудит AUTO-PULL и ретраев в `Proxy.ServeHTTP` (2026-10-30) | - | [EN](2026-10-30-autopull-audit.md) |
| 2026-10-30 | Закрытие «не покрыто» из аудита маршрутов (этап 3) | - | [EN](archive/2026-10-30-api-audit-closure.md) |
| 2026-10-30 | Аудит: доставка отмены до воркера + «записано ↔ показано» в метриках (2026-10-30) | - | [EN](2026-10-30-abort-and-metrics-audit.md) |
| 2026-10-29 | Аудит настроек WebUI ↔ балансер (2026-10-29) | - | [EN](2026-10-29-webui-settings-audit.md) |
| 2026-10-29 | R300 (2026-10-29): «модель ещё загружается» — 202 в HTTP-слое, а не error/500 | - | [EN](archive/2026-10-29-r300-still-loading-http.md) |
| 2026-10-29 | R299 (2026-10-29): три живых дефекта прогона `793db393` | - | [EN](archive/2026-10-29-r299-stand-defects.md) |
| 2026-10-29 | R297 (2026-10-29): четыре живых дефекта стенда — что изменено и как проверять | - | [EN](archive/2026-10-29-r297-stand-fixes.md) |
| 2026-10-29 | R297 (кандидат): «загрузка модели» отвечает HTTP 200, а провал виден только в логе | - | [EN](archive/2026-10-29-r297-load-ack-candidate.md) |
| 2026-10-28 | Чек-лист второго стенда (серия R251–R265) | - | [EN](archive/2026-10-28-stand-checklist-2.md) |
| 2026-10-28 | PR: агентские клиенты Cline/DSH — сессия, контекст, стриминг, reasoning, загрузка модели | - | [EN](archive/2026-10-28-pr-description-r251-r265.md) |
| 2026-10-28 | Памятка оператору: работа с агентскими клиентами (Cline, DSH) после R251–R265 | - | [EN](archive/2026-10-28-operator-memo-agent.md) |
| 2026-10-28 | R250 — «Не использовать бэкенд» + много-групповость (план) | - | [EN](archive/2026-10-28-backend-disable-and-multi-group-r250.md) |
| 2026-10-28 | Серия R251–R265: работа связки «балансер ↔ бэкенд» с агентскими клиентами (для PR) | - | [EN](archive/2026-10-28-agent-client-series-summary.md) |
| 2026-10-27 | R248 — Vision passthrough (mmproj) и отмена upstream при разрыве клиента в tools-пути | - | [EN](2026-10-27-mmproj-vision-and-tools-cancel-r248.md) |
| 2026-10-26 | R247 — Клиенты и агенты: довести совместимость до полной (рабочий план) | - | [EN](2026-10-26-clients-agents-contract-r247.md) |
| 2026-10-22 | R220–R226: что сделано, какие решения приняты, что осталось | - | [EN](archive/2026-10-22-r220-r226-summary.md) |
| 2026-10-21 | Аутентификация WebUI OllamaLegion (полноценная, вариант 2) | - | [EN](archive/2026-10-21-webui-auth.md) |
| 2026-10-18 | Раскладка исчезает при «Применить профиль»: доказательства и следующий шаг (R174, 2026-10-18) | - | [EN](archive/2026-10-18-layout-on-reload-r174-check.md) |
| 2026-10-18 | Встроенный узел раскладки: протокол разбора и гипотезы (R172, 2026-10-18) | - | [EN](archive/2026-10-18-inworker-node-r172.md) |
| 2026-10-17 | Qwen3.8-Flash-Next на двух A10 и канале 10 Гбит/с — расчёт и план (2026-10-17) | - | [EN](archive/2026-10-17-qwen38-flash-next-a10.md) |
| 2026-10-16 | Отчёт по сессии 2026-10-16: 7 пунктов стенда + устойчивость справочных путей | - | [EN](archive/2026-10-16-session-report.md) |
| 2026-10-14 | R116 — Рефактор настроек моделей: профиль как источник истины, видимый приоритет и честная проверка памяти | - | [EN](archive/2026-10-14-model-settings-refactor-r116.md) |
| 2026-10-14 | Передача R118: что закрыто по жалобе на OpenWebUI/параллельность, что открыто (2026-10-14) | - | [EN](archive/2026-10-14-handoff-r118.md) |
| 2026-10-14 | Передача R117 → R118: вместимость = факт, что осталось по очереди и сессиям (2026-10-14) | - | [EN](archive/2026-10-14-handoff-r117.md) |
| 2026-10-14 | Передача: R115/R116 — раскладка, настройки моделей, ожидание вместо 503 (2026-10-14) | - | [EN](archive/2026-10-14-handoff-r115-r116.md) |
| 2026-10-14 | Донор и раскладка слоёв: живые результаты (2026-10-14) | - | [EN](archive/2026-10-14-donor-update-and-layout.md) |
| 2026-10-13 | R115 — полный RPC-режим: план и принятые решения (2026-10-13) | - | [EN](archive/2026-10-13-rpc-full-mode.md) |
| 2026-10-07 | Распределение модели по нескольким GPU/бэкендам — план следующей сессии | - | [EN](2026-10-07-model-distribution-multi-gpu-next-session.md) |
| 2026-10-06 | План: каталог image-моделей и загрузка по запросу через инструмент | - | [EN](2026-10-06-image-tool-catalog-autoload.md) |
| 2026-10-03 | Унификация image-части WebUI в стиле «GGUF модели» (Phase 9) | - | [EN](archive/2026-10-03-image-ui-gguf-style-unification.md) |
| 2026-09-27 | План: image-generation backend (diffusion) в OllamaLegion | - | [EN](2026-09-27-image-generation-backend-plan.md) |
| 2026-09-26 | §9.4 шаг 1б: отказывать или грузить в CPU-only — предложение к решению | - | [EN](2026-09-26-step1b-fit-refusal-proposal.md) |
| 2026-09-26 | R83 §9.4: протокол замены legacy-оценок памяти на memfit | - | [EN](2026-09-26-estimator-unification-protocol.md) |
| 2026-09-25 | Qwen3.8 на A10: загрузка, контекст, дублирование ответа + инфраструктура образов | - | [EN](2026-09-25-qwen38-load-context-dup-and-infra.md) |
| 2026-09-25 | P4 — нагрузочные KPI placement-политики (замеры на стенде) | - | [EN](archive/2026-09-25-placement-p4-load-kpi.md) |
| 2026-09-25 | Roadmap R82 (архив; прежний «живой» roadmap до 2026-09-25) | [RU](archive/2026-09-25-roadmap-r82.md) | - |
| 2026-09-25 | Подсистема решений о памяти: `internal/memfit` | - | [EN](2026-09-25-memory-fit-subsystem.md) |
| 2026-09-25 | Передача в следующую сессию: R83, память и надёжность загрузки | - | [EN](2026-09-25-handoff-r83-next-session.md) |
| 2026-09-23 | Совместная работа режимов при нескольких бэкендах — Placement Policy | - | [EN](2026-09-23-multi-backend-placement-policy.md) |
| 2026-09-23 | Admission-очередь и per-user сессии в балансере (R67b) | - | [EN](archive/2026-09-23-admission-queue-and-sessions.md) |
| 2026-08-04 | Settings busy + long-conversation cutoff — analysis & fix plan | - | [EN](archive/2026-08-04-settings-busy-and-streaming-cutoff.md) |
