# Планы и отчёты сессий (каталог)

Каталог всех файлов `docs/plans/`: дата, заголовок, ссылки RU/EN. Планы - исторические записи: они не входят в двуязычные док-ворота и остаются на языке оригинала. Новые планы добавляйте сюда же строкой с датой.

## Актуальный снимок (2026-12-24)

- **Последний выпуск:** `balancer:r1112` (`3da0a3d7`), `webui:r1111`,
  `cppworker:gpu-r1111` (оба из `a5d33e9b`); R1111 закрыл структурные стражи
  CI, R1101 property/KV-preview/auto-grow, R1108 и локальную часть R1100.
- **CI:** `CI` 51518697244 и `test` 51518697163 на `3da0a3d7` — success (lint,
  i18n, WebUI static/JS, C-bridge, ubuntu fallback, self-hosted Windows);
  структурные R506/R628 зелёные; `llama.cpp pin matrix` — success.
- **Per-model admission:** Stages 0–3 (R1071/R1072) реализованы; локально
  подтверждены две модели на одном бэкенде (слоты `1+1`, `maxModels=1` не
  режет), отсутствие лишней очереди. Вторая копия на втором узле и
  Qwen4/Qwen3.5 — внешние хвосты.
- **Per-slot context:** R1101/R1107/R1109/R1111 закрыты локально: property-тесты,
  точный KV-preview f16/q8_0, auto-grow/AutoTune guard, pinned slotPlan fix;
  live на Qwen3-4B подтвердил `kv_unified`, классы и `num_ctx=8192 → agent`.
  Остаются live Qwen4 и сравнение 2×131k+6×16k.
- **Live/external tails:** R1108 длинный non-stream и lock/health подтверждены
  (6000 токенов, 82.7 с); R1095 Nemotron/Muse GGUF, Qwen4/Qwen3.5, вторая копия,
  remote CI/Muse Glimmer 1.5/vision/RPC и второй стенд — внешние.
- **2D/OpenBone:** полный `@openbone/cli` путь осознанно отложен: CLI 0.4.21 не
  читает `.obonb`, потребителя зависимостей нет; patch сохранён в
  `artifacts/openbone-package-proposal.patch`. Следующий шаг — `.obonb → .obone`
  через `parseDocument`/`serialize` или runtime/player.
- **Локальный план:** [локальный остаток 2026-12-23](2026-12-23-local-remainder.ru.md)
  — локальные пункты 0–4 закрыты, внешние хвосты отмечены явно; актуальный
  каталог выпусков и планов — ниже.
- **R1113 (2026-12-24):** [диапазоны сэмплинга и «сессия → слот»](2026-12-24-sampling-and-slot-observability.ru.md)
  — разбор архива Qwen4: 8k-chat-классы не вмещают запросы с `max_tokens`;
  активны только agent1/agent2. Исправлены `waiting`, добавлены ActiveSlots,
  диапазоны/валидация и сохранность рекомендаций; `top_p/top_k` в batched-режиме
  пока не применяются. Сборка/раскатка на стенд ожидает запуска Docker.
- **R1114 (2026-12-24):** [live-рекомендация окон](2026-12-24-slot-window-recommendation-r1114.ru.md)
  — кольцо точного спроса воркера, p50/p95/p99/max, отдельный live-блок с
  headroom 2%/256 и кнопкой «Подставить» (без автоприменения); runtime `need`
  не меняется.
- **Второй стенд Qwen4 (2026-12-24):** [оффлайн-ручной runbook](2026-12-24-second-stand-qwen4-manual-runbook.ru.md)
  — preflight, R1114 baseline, замеры, MTP go/no-go, rollback и шаблон отчёта;
  без CI и без автоматического изменения профиля.
- **R1115 (2026-12-24):** [MoE-кэш, MTP и RPC](2026-12-24-moe-mtp-rpc-readiness.ru.md)
  — A+ выполняется: memory/capability/load foundation и operator-only
  MoE-поля уже внесены, MTP design gate дал no-go для Qwen4 в этой фазе;
  далее shadow mode, MTP helper, полный профиль/UI/rebuild-пути, RPC и ручной
  оффлайн-runbook. Worker-visible RAM ~19,54 GiB (Docker/WSL2 20GB), локальный
  Nemotron Q5_K_M 26,04 ГБ, Qwen4 локально отсутствует.

## Исторический снимок (2026-12-20)

- **Локальный closeout:** [R911+ локальный closeout остатков](archive/2026-12-19-local-closeout-backlog.ru.md) — ✅ локально закрыт 2026-12-20; физический PWM/IPMI — отдельная Linux-приёмка.
- **2D-студия — проверка формата (2026-12-19, завершено):** OpenBone 0.4.21 проверен: `.obonb` (8 кадров, `sequence`, встроенный WAV) валиден; событие `footstep` и звук — 0.5 с (кадр 4 при 8 fps); web-плеер и WebM (onset 0.500 с) подтверждают синхронизацию; спрайт-листы и экспорт работают. Ограничения: CLI 0.4.21 не читает `.obonb`, дефолт экспорта 30 fps, для альфы нужен `--transparent`, engine packs не содержат звук/события. Код и WebUI не менялись; результаты — §11 [плана 2D-студии](2026-12-19-2d-character-studio.ru.md). **Сейчас в работе по 2D-потоку:** R957–R1041 — прототип страницы `#studio2d` (импорт/просмотр OpenBone, сводка и события), сборка `.obonb/.obone` из PNG-спрайт-листа по сетке или JSON (TexturePacker/Aseprite, FPS из длительностей), до двух звуков/событий с несколькими кадрами, имя/режим анимации, минимальная T2I-форма через `/v1/images/generations` с подсказкой image-моделей, клиентский проект `.studio2d.json`, переход «сгенерированное изображение → лист», скачивание PNG и история генераций, серверное хранилище проектов (`studio2dworker`/`/api/v1/studio2d/projects`, R1015) и очередь универсального экспорта (`/api/v1/studio2d/jobs`, R1016), деплой-обвязка `studio2dworker` (R1017), WebUI-интеграция серверных проектов/экспорта (R1018), движковые паки Godot/Unity/Flutter/generic (R1019–R1022), удаление серверного проекта в WebUI (R1025), release-интеграция (R1026), выбор image-бэкенда в T2I (R1029), история экспорта в WebUI (R1035), live smoke всех движков (R1039); полный путь `@openbone/cli` не начат.
- **Параллельная модель:** [2D-студия: спрайты, персонажи, звук и формат для 2D-игр](2026-12-19-2d-character-studio.ru.md) — отдельный поток: новая страница WebUI, генерация картинок/спрайтов/кадров, звук и единый формат персонажа (OpenBone); `imageworker` не расширяется. Статус: формат проверен, рекомендуется принять; R957–R1039 — прототип страницы, сборка из PNG-сетки или JSON-листа кадров (до двух звуков/событий и несколькими кадрами, FPS из JSON, режимом анимации), минимальная T2I-форма с подсказкой моделей, клиентский проект, переход T2I→лист, скачивание PNG и история генераций, серверное хранилище проектов, очередь экспорта, деплой и WebUI-интеграция (`studio2dworker`), движковые паки Godot/Unity/Flutter/generic (R1019–R1022), удаление серверного проекта в WebUI (R1025), release-интеграция (R1026), выбор image-бэкенда (R1029), история экспорта в WebUI (R1035), live smoke всех движков (R1039), полный путь `@openbone/cli` не начат; не пересекается с UniMate-engine/API, общие только WebUI-оболочка/меню.
- **UniMate: API для моделей, справка и просмотр:** [план](2026-12-19-unimate-model-api-and-viewer.ru.md) — этап 1 (внешний API) опубликован; GLB-viewer добавлен (R947), расширенная справка — R948; затем интеграция по варианту B (инструмент объявляется и исполняется балансером) и внешний live smoke.
- R909/R910 закрыты локально; развёрнутые образы: `webui:r917.2`,
  `balancer:r917.2`, `unimateworker:r911.2`, `unimate-engine:r911.1`.
- Локальные ворота зелёные: полный Go (до C3; после C3 — контекстный пакет,
  весь API и целевые balancer-тесты), WebUI 216/216, `run-checks.ps1`,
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
- **Документация:** baseline закрыт 2026-12-20 — `verify-doc-pairs` 0, `verify-docs-complete` 0, `check_docs_claims` 0 (107 пар, 1414 относительных ссылок). Добавлены английские пары `context-numbers`, `feature-switches`, `debts`, `operations/trainer`; `troubleshooting.md` синхронизирован с RU; `request-lifecycle` разделён на техническую и человекочитаемую (с диаграммами) пары. `scripts/docs-gate-baseline.json` теперь пуст.
- Остаётся локально: физический `apply/restore` обдува на Linux-хосте с hwmon/IPMI (hostId и физическая приёмка вне Windows-стенда). R247 закрыт в объёме своего плана.
- Операционная проверка вне локального объёма: живой замер `leastconn` на
  двух-трёх узлах и решение о включении; реализация завершена, `unified`
  остаётся дефолтом.
- Вне текущей цели: второй стенд, реальная приёмка Qwen4/Cline/OpenWebUI, R908
  `on`-калибровка, owner `num_ctx`/`parallel`, автоподбор под свободную копию,
  ручной выбор слоёв, продуктовая переработка обдува, lease-приоритет/авто-владелец.
- **llama.cpp (цель — Muse Glimmer 1.5):** подготовка начата 2026-12-20; пин пока v1.1.1 (RPC `11.0.0`). `0001` перебазирован в `patches-v1.2.0`, v1.2.0 добавлен в CI-матрицу, CPU-сборка с патчами и ctest — 11/11. Важно: v1.2.0 не содержит поддержку Muse Glimmer 1.5; при цели 1.5 обновляться сразу на коммит с поддержкой (2026-12-20 — master `cd2112da81ab533ee19315bb1dc94c128f368a44`, минимум `b4db4ebf88`; предпочтительно `d01252fb5e` с PR #35195), без промежуточного v1.2.0. Остаются GPU/CGO-слой с `vendor-wuffs`, baseline-метрики, живая RPC-раскладка/донор и согласованное окно обновления (протокол 12). Подробности — в [плане подготовки](2026-12-19-llama-cpp-v1.2.0-upgrade.ru.md).
- **Стек планов проверен 2026-12-20:** 53 корневых плана до проверки; 33 завершённых/устаревших перенесены в `archive/`; добавлен 1 новый план (llama.cpp v1.2.0); в корне осталось 21 план с открытыми пунктами или будущими этапами. Ссылки в коде и документации обновлены; неиндексированных корневых планов нет.
- English entry point: [README.md](README.md).

## Очередь планов и общий порядок (обновлено 2026-12-23; исходный снимок 2026-12-20)

В корне оставлены только планы с открытыми пунктами или будущими этапами.
Планы других сессий могут обновляться параллельно: перед работой
перечитывать актуальный файл. Ниже — полная очередь; каталог всех файлов —
в таблице ниже.

### В очереди (открыто, не начато)

- [R1115: MoE-кэш, MTP и RPC — готовность воркера и балансера](2026-12-24-moe-mtp-rpc-readiness.ru.md) — A+ выполняется с 2026-12-24: memory/operator foundation, MoE-гейты и capability уже внесены; MTP design gate дал no-go для Qwen4 в этой фазе. До live-прогонов остаются shadow mode, MTP helper, полный профиль/UI/rebuild-пути, RPC-донор и ручной оффлайн-runbook. Донор `192.168.13.34` старый: последний известный RPC 11 при мастере RPC 12, поэтому RPC-этап требует отдельного окна.

### В работе

- [Локальный остаток 2026-12-23](2026-12-23-local-remainder.ru.md) — R1111: структурные стражи, R1101 property-тесты/KV/auto-grow, R1108 live, локальная часть R1100, CI/CD; внешние хвосты вынесены отдельно.
- [Per-model admission: слоты, очередь, reload и окно — на модель, а не на бэкенд](2026-12-21-per-model-slot-admission.ru.md) — Stages 0–3 (R1071/R1072) реализованы: `RuntimeModelSlotsByModel`, `ActiveReqsByModel`, per-model lease, очередь по `(backend, model)`, селекторы, окно/reload-pending/guard по модели; unit + live 9B/4B зелёные. Остаётся только условный артефакт падения (не воспроизведён); Qwen4/multi-model — в R1101.
- [Per-slot context allocation: ручное распределение слотов из WebUI и best-fit назначение](2026-12-22-per-slot-context-allocation.ru.md) — R1101/R1107/R1109/R1111: ядро, профиль/API, воркер, WebUI, property-тесты, точный KV-preview, auto-grow/AutoTune guard и live Qwen3-4B закрыты. Открыты feasibility/live Qwen4 и сравнение 2×131k+6×16k.
- [R1052: протокольные правила для агентов, контракт и аудит Cline-заплаток](2026-12-21-agent-protocol-rules.ru.md) — зафиксированы AGENTS.md, канонический Agent Tool Contract (RU/EN), аудит R900/R1051/R1049/R1050; R900 core-миграция выполнена в R1053, Cline-адаптер — в R1054, R1051 и R428 alias-подмена удалены из core в R1055/R1057, канонический слой и conformance-тесты — в R1056, live capture и non-Cline smoke выполнены.
- [2D-студия: спрайты, персонажи, звук и формат для 2D-игр](2026-12-19-2d-character-studio.ru.md) — формат OpenBone проверен; R957–R1039 — прототип (импорт/просмотр, сборка из PNG-сетки или JSON-листа кадров, FPS из JSON, до двух звуков/событий с несколькими кадрами, режим анимации, минимальная T2I с подсказкой моделей, клиентский проект, T2I→лист, скачивание PNG, история генераций), серверное хранилище проектов (R1015), очередь/экспорт (R1016), деплой-обвязка (R1017), WebUI-интеграция (R1018), движковые паки Godot/Unity/Flutter/generic (R1019–R1022), история экспорта в WebUI (R1035), live smoke всех движков (R1039); в рабочем дереве подготовлены npm-зависимости `@openbone/cli/core/runtime`, но кода-потребителя нет — полный путь `@openbone/cli` не начат.
- [UniMate: API для моделей, справка и просмотр анимации](2026-12-19-unimate-model-api-and-viewer.ru.md) — этап 1: опубликован `GET /api/v1/unimate/contract` (R929); GLB-viewer добавлен (R947), расширенная справка — R948; вариант B реализован в коде (R952–R954: схемы, гейт, исполнение, инъекция в OpenAI/Ollama/generic); live smoke контракта (R955) и варианта B на mock-стеке (R956, обе поверхности; повторно R1009 — 44/44) пройдены; живой smoke с реальной моделью/GPU остаётся.

### Следующее крупное обновление

- [llama.cpp: обновление до коммита с Muse Glimmer 1.5](2026-12-19-llama-cpp-v1.2.0-upgrade.ru.md) — пин и образ уже обновлены на `cd2112da81` (RPC `12.0.0`): `patches-v1.5`, CI-матрица на 1.5-ref, `cppworker:gpu-r1109`; v1.2.0 остаётся базой подготовки. Остаются удалённый CI-прогон, живая приёмка Muse Glimmer 1.5/vision/RPC и опциональный PR #35154 (гибридный SWA-KV).

### Ожидают решения, условий или внешнего стенда

- [R1120: lock_stuck p.mu, 404 Nemotron и раскладка Qwen4 на двух A10](2026-12-25-lock-stuck-file-placement-r1120.ru.md) — код/тесты и образы r1120 подготовлены; перенос и живая проверка на втором стенде — вручную (стенд недоступен отсюда).

- [R1108: единый in-flight реестр и корректная активность чатов](2026-12-23-inflight-observability-r1108.ru.md) — код/образы r1108 готовы; остаётся live длинного non-stream запроса и health при блокировке `p.mu`.
- [R1100: убрать искусственные лимиты балансера и считать фактические слоты](2026-12-22-remove-artificial-balancer-limits-r1100.ru.md) — код/тесты готовы; ждёт live Qwen4/Qwen3.5, двух копий и суммы `max_slots` на стенде.
- [R1095: геометрия GGUF и локальный fallback после RPC](2026-12-22-load-fallback-geometry-r1095.ru.md) — R1095.1–4 готовы; ждут реальные GGUF-заголовки Nemotron/Muse и живую проверку.
- [P2: `sharded`/RPC на реальном транспорте](2026-09-23-multi-backend-placement-policy.md) — P0/P1/P3 реализованы; открыт выбор пути для P2 и связанные решения.
- [Подсистема решений о памяти `internal/memfit`](2026-09-25-memory-fit-subsystem.md) — шаги 3/3.1 внедрены; открыты остатки шага 3 и шаг 4 (lazyload, удаление старых оценщиков, `vram_known`, C-bridge) — §9.
- [Image-generation backend](2026-09-27-image-generation-backend-plan.md) — основные фазы закрыты; остаются редактор image-профилей и отдельные ограничения.
- [Каталог image-моделей и autoload](2026-10-06-image-tool-catalog-autoload.md) — согласовано, реализация не завершена.
- [Распределение модели по нескольким GPU/бэкендам](2026-10-07-model-distribution-multi-gpu-next-session.md) — плоскость размещения принята; двухмашинная часть/узел не подняты.
- [Порядок выбора бэкенда и `leastconn`](2026-11-17-selection-order-plan.md) — локальная реализация закрыта; живой замер на двух-трёх узлах и решение о включении вне локального объёма.
- [Readability refactor](2026-11-19-readability-refactor.md) — критерий «функции >300» вынесен в отдельный план.
- [WebUI и балансер: замечания оператора](2026-11-19-webui-and-balancer-fixes.md) — открыты §8.5 (резерв compute-buffer в потолке `n_ctx`) и handler-путь F8; живая приёмка F11 на A10 — отдельно.
- [Полноценное управление llama.cpp, RPC и кэш на A10](2026-12-07-full-llama-control-and-rpc-cache.ru.md) — R0/R5 требуют офлайн-приёмки на A10/WIN.
- [Технический долг WebUI](2026-12-08-webui-debts.ru.md) — срез долга; частично закрыт 2026-12-20: #9 (обновление статусов без сброса плана), #10 (`checkedAt` RPC-узла и снимок в карточке узлов), #11 (провайдер `DataRefresh('backends')`), #13 (чипы полноты split-набора и блокировка загрузки неполного набора), #4 (`numa` из профиля модели доезжает до загрузки и показывается в карточке), #5 (вердикт «запрошено ≠ факт» с бейджем и сводкой), #7 (`slots` + предупреждение о низком окне на клиента), #8 (журнал истории применений связки), #14 (видимость и очистка bundle-сирот, счётчик в шапке GGUF), #17 (подтверждение перед сохранением load-affecting полей), #15 (сводка перед применением параметров модели), #3 (факты раскладки/блокировки в модели и карточке), #21 (golden `/api/models` для Go и WebUI), #12 (сопоставление загруженных моделей с диском по пути и секция missing), #20 (тесты разбора прогресса загрузки + показ процента), #24 (таблица псевдонимов фактов), #1/#2 (advanced-параметры в карточке и честная граница «запрошено», без read-back), #6 (раскрытие значения источника `backend`), #16 (advanced-профиль в карточке со снятием полей), #18 (частично: advanced-схема, DEFAULTS_FIELDS, Ollama-описания, auth-подсказки, панель датасетов, страница обучения и остаточные строки media-page/image-test-page/monitor-backends/tests-page/autotune-history/autotune-badges/autotune-settings/monitor-charts/api/demo/renderers-карточки модели/OLLAMA_PARAMS/renderers-cluster/GGUF-список, инвентарь, карточка донора и force-выгрузка переведены), #19 (частично: JSON-фикстура и roundtrip render→read для advanced-схемы, прямые тесты всех пяти ранее непокрытых модулей и исполняющие тесты рендера секций диагностики load-plan/backend-flags/truncations) и #22/#23 (мелкие чистки мёртвых объявлений); остальные пункты ждут приоритизации.
- [Turn-control: убрать конфликт reset с Cline compaction](2026-12-13-turn-control-redesign.ru.md) — планирование + безопасная мера; открытые пункты, включая экспорт истории.
- [R900: RAM/VRAM и split-GGUF в планировании загрузки](2026-12-14-memory-artifact-planning-r900.ru.md) — первый этап сделан; R973/R974 уточнили причины `insufficient_vram`/`insufficient_ram`/`incomplete_split`/`rpc_not_ready`/`busy`; R975 добавил числа шардов/доноров/режима в лог и reject; R981 взял точный KV из загруженной копии при отсутствии каталога; R982 показал последний план в диагностике WebUI; R983 добавил TTL-фолбэк последней известной RAM; R988 — RAM-резерв compute/process в частичном плане; R993 — RAM-fallback в placementFit, R994 — RAM-fallback холодного старта 3c, R995 — cached worker-probe RAM в fit-путях, R996 — cached probe первым источником R787, R997 — история последних планов в диагностике; P0 multi-node Qwen4, P1 оставшиеся планировщики.
- [R900: task contract вместо заплаток](2026-12-14-task-contract-r900.ru.md) — живой Cline-прогон после 413/compaction и оставшиеся пункты §5.
- [R906: VRAM-first tiered allocation](2026-12-16-vram-first-tiered-allocation.ru.md) — реализовано; контракт следующего этапа (`GPULayersLocked`/`HasFixedGPULayers`) не реализован.
- [Thermal-hosts rework](2026-12-17-thermal-hosts-rework.md) — API/UI/диагностика частично; физический apply/restore на Linux hwmon/IPMI и hostId.

### Долгосрочные предложения и backlog

- [Дообучение под домен и медиа-бэкенды](2026-11-25-finetune-and-media-backends.md) — план/экономика, ждёт приоритета.
- [Движки обучения и источники медиа/HuggingFace](2026-12-04-trainer-engines-and-media-hf.ru.md) — план, код не начинался.
- [B8 — Tensor Parallelism](b8-tensor-parallelism-plan.md) — не начато, требует отдельного длительного окна.

### Общий порядок (предложение)

1. ✅ R911+ локально закрыт 2026-12-20 (docs-baseline — 0/0); физический обдув — отдельная Linux-приёмка.
2. Продолжать два параллельных потока: прототип 2D-студии и внешний API UniMate (затем вариант B).
3. Подготовить llama.cpp к переходу на коммит с Muse Glimmer 1.5 (v1.2.0 недостаточна): patch rebase, сборка, матрица, проверка на выбранном ref — часть для v1.2.0 выполнена 2026-12-20; обновление — только в окно с донором/вторым стендом.
4. После этого — приоритизировать backlog: WebUI-долг, память/планирование, placement P2; долгосрочные B8/trainer/media — не раньше.

### Гигиена планов

- Завершённый, устаревший или дублирующий план переносится в `archive/`; ссылки в коде, документации и таблице каталога обновляются.
- В корне не держатся отчёты и планы без открытых пунктов; в корне — только активные/ожидающие планы.
- Новый план добавляется строкой в каталог и в очередь (статус + следующий шаг); при закрытии — убирается из очереди и переносится в архив.
- Текущая проверка: 53 → 21 корневой план, 33 перенесено, 1 добавлен; полный список — выше. Отдельно отложенный реестр D13 (второй узел/диск) лежит в `archive/2026-11-24-deferred-register.md`.

Исторические планы перенесены в `docs/plans/archive/`; ссылки в таблице ниже указывают на новый путь. В `docs/plans/` остаются только активные/ожидающие планы и этот каталог; ссылки в коде и документации обновлены.

| Дата | Документ | Русский | English |
|---|---|---|---|
| 2026-12-25 | R1120: lock_stuck p.mu, 404 Nemotron и раскладка Qwen4 на двух A10 | [RU](2026-12-25-lock-stuck-file-placement-r1120.ru.md) | - |
| 2026-12-24 | R1113: диапазоны сэмплинга, сохранность рекомендаций и «сессия → слот» | [RU](2026-12-24-sampling-and-slot-observability.ru.md) | - |
| 2026-12-24 | R1114: live-рекомендация окон по измеренному спросу | [RU](2026-12-24-slot-window-recommendation-r1114.ru.md) | - |
| 2026-12-24 | R1115: MoE-кэш, MTP и RPC — подготовка воркера и балансера | [RU](2026-12-24-moe-mtp-rpc-readiness.ru.md) | - |
| 2026-12-24 | Второй стенд Qwen4 — оффлайн-ручной runbook | [RU](2026-12-24-second-stand-qwen4-manual-runbook.ru.md) | - |
| 2026-12-23 | R1108: единый in-flight реестр, чаты и активность монитора | [RU](2026-12-23-inflight-observability-r1108.ru.md) | - |
| 2026-12-23 | R1109/R1110: режимы владения, shared-копии, R900 advisory и cold-load owner | [RU](archive/2026-12-23-ownership-policy-r1109.ru.md) | - |
| 2026-12-23 | Локальный остаток: R1101/R1108/R1100 локально, CI/CD и OpenBone CLI | [RU](2026-12-23-local-remainder.ru.md) | - |
| - | План распределения моделей по нескольким машинам (RPC) | - | [EN](archive/rpc-model-distribution-plan.md) |
| - | Round 35 — CppWorker bundled-with-agent r35 (2026-08-12) | - | [EN](archive/round-35-cppworker-bundled-r35.md) |
| - | Round 35c — env-tunable async load polling timeout (2026-08-13) | - | [EN](archive/round-35c-env-tunable-polling.md) |
| - | Round 22 — Общий аудит балансера: полнота проброса Ollama API + LLama.cpp API | - | [EN](archive/round-22-balancer-general-audit.md) |
| - | Round 20: Ollama API Coverage Audit | - | [EN](archive/round-20-ollama-api-coverage-audit.md) |
| - | Round 18 P0.3 — Per-user parallel limit (`MaxParallelPerUser`) | - | [EN](archive/round-18-p0.3-user-parallel.md) |
| - | Round 18: Balancer Architecture Audit | - | [EN](archive/round-18-balancer-architecture-audit.md) |
| - | Round 17 — Multi-GPU / Multi-Backend Test Plan | - | [EN](archive/round-17-multi-gpu-test-plan.md) |
| - | Pre-existing test failures — план доработки | - | [EN](archive/pre-existing-test-failures.md) |
| - | Bug Report — 2026-07-31 — Reasoning не маршрутизируется в правильное поле | - | [EN](archive/bug-2026-07-31-reasoning-not-routed.md) |
| - | B8 — Tensor Parallelism (ПЛАН для следующей сессии) | - | [EN](b8-tensor-parallelism-plan.md) |
| - | Session F — WebUI: UI/UX quick wins (Q3 W3-4 post-final) | - | [EN](archive/2026-q3-session-f-quick-wins.md) |
| - | OllamaLegion — Roadmap Q3 2026 (после B8) | - | [EN](archive/2026-q3-roadmap.md) |
| - | Production-Ready план (Sessions G+): rpc_coordinator + virtual_router + real ggml + CI/CD | - | [EN](archive/2026-q3-production-ready-plan.md) |
| 2026-12-21 | R1052: протокольные правила для агентов, канонический контракт и аудит Cline-заплаток | [RU](2026-12-21-agent-protocol-rules.ru.md) | - |
| 2026-12-21 | R1061: per-backend runtime policy из WebUI (assistantPolicy, R776, clientGuidance) | [RU](2026-12-21-backend-runtime-policy.ru.md) | - |
| 2026-12-21 | R1062: model-facing tool set — явное исключение для балансерных инструментов | [RU](2026-12-21-tool-set-exception.ru.md) | - |
| 2026-12-21 | R1063: R776 — лимит доставок и блок на N+1; удаление Bridge guidance | [RU](2026-12-21-loop-guard-fourth-attempt.ru.md) | - |
| 2026-12-21 | Loop safety architecture: L1/P1/T1/V1/D1/M1 | [RU](2026-12-21-loop-safety-architecture.ru.md) | - |
| 2026-12-21 | Per-model admission: слоты, очередь, reload и окно — на модель, а не на бэкенд | [RU](2026-12-21-per-model-slot-admission.ru.md) | - |
| 2026-12-22 | Per-slot context allocation: ручное распределение слотов из WebUI и best-fit назначение | [RU](2026-12-22-per-slot-context-allocation.ru.md) | - |
| 2026-12-19 | 2D-студия: спрайты, персонажи, звук и формат для 2D-игр (предложение) | [RU](2026-12-19-2d-character-studio.ru.md) | - |
| 2026-12-19 | UniMate: API для моделей, справка и просмотр анимации | [RU](2026-12-19-unimate-model-api-and-viewer.ru.md) | - |
| 2026-12-19 | R911+: локальный closeout остатков, проверка обдува и UniMate | [RU](archive/2026-12-19-local-closeout-backlog.ru.md) | - |
| 2026-12-19 | llama.cpp v1.2.0: подготовка обновления (будущий план) | [RU](2026-12-19-llama-cpp-v1.2.0-upgrade.ru.md) | - |
| 2026-12-19 | 2D-анимация из изображения в imageworker (устарело; заменено 2D-студией) | [RU](archive/2026-12-19-image-animation-and-menu.ru.md) | - |
| 2026-12-18 | R910: параметры моделей, владение чатами и ёмкость — поставка и локальный closeout | [RU](archive/2026-12-18-r910-model-policy.md) | - |
| 2026-12-17 | Thermal hosts rework (future verification plan) | - | [EN](2026-12-17-thermal-hosts-rework.md) |
| 2026-12-17 | R909 follow-up closeout (закрыт) | - | [EN](archive/2026-12-17-r909-followup-closeout.md) |
| 2026-12-16 | ТЗ: сервис анимации UniMate — unimateworker + unimate-engine + страница «Анимация» в WebUI | [RU](archive/2026-12-16-unimate-animation-service.ru.md) | - |
| 2026-12-16 | R906: VRAM-first приоритет памяти, локальная RAM перед донорской, фиксация GPU-слоёв и контракт компенсирования | [RU](2026-12-16-vram-first-tiered-allocation.ru.md) | - |
| 2026-12-16 | R907: сценарный memory-стенд балансера — клиенты и бэкенды с VRAM/RAM/KV | [RU](archive/2026-12-16-memory-scenarios-r907.ru.md) | - |
| 2026-12-14 | R900: RAM/VRAM и split-GGUF в планировании загрузки | [RU](2026-12-14-memory-artifact-planning-r900.ru.md) | - |
| 2026-12-14 | R900: task contract вместо заплаток | [RU](2026-12-14-task-contract-r900.ru.md) | - |
| 2026-12-13 | R898: переработка turn-control | [RU](2026-12-13-turn-control-redesign.ru.md) | - |
| 2026-12-13 | R895: консолидация — commit, образы, WebUI P0, llama.cpp v1.1.1 (закрыт) | [RU](archive/2026-12-13-r895-consolidation.ru.md) | - |
| 2026-12-08 | Технический долг WebUI — срез 2026-12-08 (0.7.621 / R864) | [RU](2026-12-08-webui-debts.ru.md) | - |
| 2026-12-08 | Чистка репозитория перед релизом 0.7.621 (R864) — план и статус | [RU](archive/2026-12-08-repo-cleanup.ru.md) | - |
| 2026-12-07 | R861: полноценное управление llama.cpp, RPC и кэш на A10 | [RU](2026-12-07-full-llama-control-and-rpc-cache.ru.md) | - |
| 2026-12-04 | План: движки обучения (конструктор) и источники медиа (HuggingFace) | [RU](2026-12-04-trainer-engines-and-media-hf.ru.md) | - |
| 2026-11-27 | Оптимизатор контекстного окна в балансере: отдельный отключаемый модуль | [RU](archive/2026-11-27-context-optimizer.ru.md) | - |
| 2026-11-26 | Разбор замечаний владельца проекта 2026-11-26: сделано и что осталось | - | [EN](archive/2026-11-26-owner-notes-triage.md) |
| 2026-11-25 | Дообучение под домен и медиа-бэкенды (музыка, 3D): план, экономика, ресурсы | - | [EN](2026-11-25-finetune-and-media-backends.md) |
| 2026-11-24 | План: разбор оставшихся дефектов (реестр к реализации) | - | [EN](archive/2026-11-24-remaining-defects.md) |
| 2026-11-24 | План: модуль ре-экспорта моделей (GGUF / diffusion bundles) | - | [EN](archive/2026-11-24-gguf-reexport-module.md) |
| 2026-11-24 | Отложенный реестр: что осознанно НЕ закрыто и почему | - | [EN](archive/2026-11-24-deferred-register.md) |
| 2026-11-19 | WebUI: разбор страниц, скрытого и лишнего + нужна ли первичная инициализация (2026-11-19) | - | [EN](archive/2026-11-19-webui-pages-and-setup.md) |
| 2026-11-19 | Замечания оператора по WebUI и балансеру: что править и где проблемы НЕТ (2026-11-19) | - | [EN](2026-11-19-webui-and-balancer-fixes.md) |
| 2026-11-19 | RPC-раскладка по выбранной сети: интерфейсы, связи, роли (фича на будущее) | - | [EN](archive/2026-11-19-rpc-network-links-feature.md) |
| 2026-11-19 | Читаемость и разбиение перегруженных файлов (не путать с «двумя мозгами») | - | [EN](2026-11-19-readability-refactor.md) |
| 2026-11-19 | Аудит согласованности: «одна величина — разные источники» (2026-11-19) | - | [EN](archive/2026-11-19-consistency-audit.md) |
| 2026-11-18 | GPU: отличить «уперлась в память» от «уперлась в вычисления» и учесть это в выборе бэкенда (R495) | - | [EN](archive/2026-11-18-gpu-bottleneck-classifier-r495.md) |
| 2026-11-17 | Окно: один вопрос «надо ли отказывать» для всех путей (R447, вторая половина) | - | [EN](archive/2026-11-17-window-growth-unification.md) |
| 2026-11-17 | WebUI: одна кнопка «Обновить» и авто-обновление, которое обновляет страницу | - | [EN](archive/2026-11-17-webui-refresh-fixes.md) |
| 2026-11-17 | Диагностика дефектов обновления WebUI (Д1 / Д2 / Д3) | - | [EN](archive/2026-11-17-webui-refresh-diagnosis.md) |
| 2026-11-17 | Порядок выбора бэкенда: что заложено и как реализовать `leastconn` (R493) | - | [EN](2026-11-17-selection-order-plan.md) |
| 2026-11-17 | Второй стенд: четыре исправления по числам и занятости (R493, 2026-11-17) | - | [EN](archive/2026-11-17-second-stand-fixes-r493.md) |
| 2026-11-17 | Справка-рекомендации и шаблоны параметров: инвентаризация и проект контракта | - | [EN](archive/2026-11-17-reference-templates-design.md) |
| 2026-11-17 | Справка и шаблоны: страница WebUI поверх готового API | - | [EN](archive/2026-11-17-reference-page-implementation.md) |
| 2026-11-17 | Справка/рекомендации + шаблоны: реализация серверной части | - | [EN](archive/2026-11-17-reference-api-implementation.md) |
| 2026-11-16 | Второй стенд: почему 27B «думает по 5 минут» и как это ускорить | - | [EN](archive/2026-11-16-second-stand-qwen38-speed.md) |
| 2026-11-16 | Продуктовые решения: что нужно выбрать, а не «доделать» | - | [EN](archive/2026-11-16-product-decisions-r493.md) |
| 2026-11-15 | Qwen3.8-27B-FP8 на втором стенде: что получится и что проверить | - | [EN](archive/2026-11-15-qwen38-27b-fp8-second-stand.md) |
| 2026-11-14 | Обновление llama.cpp до v1.0.0: что затронет, как поддержать обе версии, когда делать | - | [EN](archive/2026-11-14-llama-cpp-v1-upgrade.md) |
| 2026-11-01 | Закрытие цели: глобальная проверка API (этапы 1–4) | - | [EN](archive/2026-11-01-goal-closure.md) |
| 2026-10-31 | Два узла: донор стал доступен — что проверено и что нашлось | - | [EN](archive/2026-10-31-two-node-donor-check.md) |
| 2026-10-31 | R364. Профиль модели на legacy-пути загрузки (`POST /api/models/load`) | - | [EN](archive/2026-10-31-load-profile-legacy-path.md) |
| 2026-10-31 | R365. Sync-загрузка (`wait=true`) больше не теряет заявку на загрузку | - | [EN](archive/2026-10-31-load-claim-sync-timeout.md) |
| 2026-10-31 | R368. `/api/generate` изредка отдавал `***` — исправлено шаблоном модели | - | [EN](archive/2026-10-31-generate-raw-prompt-degeneracy.md) |
| 2026-10-31 | R366/R367. flash attention из профиля модели: правильное значение и внятный отказ | - | [EN](archive/2026-10-31-flash-attn-profile-r366-r367.md) |
| 2026-10-30 | R340: детерминированный тест «клиент оборвал SSE-поток посреди ответа» | - | [EN](archive/2026-10-30-sse-abort-test-design.md) |
| 2026-10-30 | Карта маршрутов сообщений: вход → преобразование → воркер → обратно → клиент | - | [EN](archive/2026-10-30-route-map.md) |
| 2026-10-30 | Аудит противоречий и причин регрессии после R320/R321 | - | [EN](archive/2026-10-30-regression-audit.md) |
| 2026-10-30 | Остатки порчи комментариев: 141 строка в 10 файлах | - | [EN](archive/2026-10-30-r310-leftover-mojibake.md) |
| 2026-10-30 | R309–R310: горячие настройки в панели и восстановление комментариев | - | [EN](archive/2026-10-30-r309-hot-settings-and-comments.md) |
| 2026-10-30 | R306–R307: числа в 413 и закрытые административные ручки воркера | - | [EN](archive/2026-10-30-r306-r307-window-numbers-and-worker-auth.md) |
| 2026-10-30 | R305: сборка llama.cpp и окно клиента — что проверено на стенде | - | [EN](archive/2026-10-30-r305-llama-build-and-window.md) |
| 2026-10-30 | R304: донор держит только память мастера | - | [EN](archive/2026-10-30-r304-donor-only-memory.md) |
| 2026-10-30 | R303 — D3 (зависшая загрузка / мусор в in-flight) и D4 (5 минут ожидания + ложное «loaded=0») | - | [EN](archive/2026-10-30-r303-d3-d4.md) |
| 2026-10-30 | R303.1: проверка D3 на стенде и найденный ею дефект | - | [EN](archive/2026-10-30-r303-1-d3-load-wait.md) |
| 2026-10-30 | Решения по полям метрик: «пишется, но не показывается» | - | [EN](archive/2026-10-30-metrics-visibility-decisions.md) |
| 2026-10-30 | Аудит AUTO-PULL и ретраев в `Proxy.ServeHTTP` (2026-10-30) | - | [EN](archive/2026-10-30-autopull-audit.md) |
| 2026-10-30 | Закрытие «не покрыто» из аудита маршрутов (этап 3) | - | [EN](archive/2026-10-30-api-audit-closure.md) |
| 2026-10-30 | Аудит: доставка отмены до воркера + «записано ↔ показано» в метриках (2026-10-30) | - | [EN](archive/2026-10-30-abort-and-metrics-audit.md) |
| 2026-10-29 | Аудит настроек WebUI ↔ балансер (2026-10-29) | - | [EN](archive/2026-10-29-webui-settings-audit.md) |
| 2026-10-29 | R300 (2026-10-29): «модель ещё загружается» — 202 в HTTP-слое, а не error/500 | - | [EN](archive/2026-10-29-r300-still-loading-http.md) |
| 2026-10-29 | R299 (2026-10-29): три живых дефекта прогона `793db393` | - | [EN](archive/2026-10-29-r299-stand-defects.md) |
| 2026-10-29 | R297 (2026-10-29): четыре живых дефекта стенда — что изменено и как проверять | - | [EN](archive/2026-10-29-r297-stand-fixes.md) |
| 2026-10-29 | R297 (кандидат): «загрузка модели» отвечает HTTP 200, а провал виден только в логе | - | [EN](archive/2026-10-29-r297-load-ack-candidate.md) |
| 2026-10-28 | Чек-лист второго стенда (серия R251–R265) | - | [EN](archive/2026-10-28-stand-checklist-2.md) |
| 2026-10-28 | PR: агентские клиенты Cline/DSH — сессия, контекст, стриминг, reasoning, загрузка модели | - | [EN](archive/2026-10-28-pr-description-r251-r265.md) |
| 2026-10-28 | Памятка оператору: работа с агентскими клиентами (Cline, DSH) после R251–R265 | - | [EN](archive/2026-10-28-operator-memo-agent.md) |
| 2026-10-28 | R250 — «Не использовать бэкенд» + много-групповость (план) | - | [EN](archive/2026-10-28-backend-disable-and-multi-group-r250.md) |
| 2026-10-28 | Серия R251–R265: работа связки «балансер ↔ бэкенд» с агентскими клиентами (для PR) | - | [EN](archive/2026-10-28-agent-client-series-summary.md) |
| 2026-10-27 | R248 — Vision passthrough (mmproj) и отмена upstream при разрыве клиента в tools-пути | - | [EN](archive/2026-10-27-mmproj-vision-and-tools-cancel-r248.md) |
| 2026-10-26 | R247 — Клиенты и агенты: довести совместимость до полной (рабочий план) | - | [EN](archive/2026-10-26-clients-agents-contract-r247.md) |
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
| 2026-09-26 | §9.4 шаг 1б: отказывать или грузить в CPU-only — предложение к решению | - | [EN](archive/2026-09-26-step1b-fit-refusal-proposal.md) |
| 2026-09-26 | R83 §9.4: протокол замены legacy-оценок памяти на memfit | - | [EN](archive/2026-09-26-estimator-unification-protocol.md) |
| 2026-09-25 | Qwen3.8 на A10: загрузка, контекст, дублирование ответа + инфраструктура образов | - | [EN](archive/2026-09-25-qwen38-load-context-dup-and-infra.md) |
| 2026-09-25 | P4 — нагрузочные KPI placement-политики (замеры на стенде) | - | [EN](archive/2026-09-25-placement-p4-load-kpi.md) |
| 2026-09-25 | Roadmap R82 (архив; прежний «живой» roadmap до 2026-09-25) | [RU](archive/2026-09-25-roadmap-r82.md) | - |
| 2026-09-25 | Подсистема решений о памяти: `internal/memfit` | - | [EN](2026-09-25-memory-fit-subsystem.md) |
| 2026-09-25 | Передача в следующую сессию: R83, память и надёжность загрузки | - | [EN](archive/2026-09-25-handoff-r83-next-session.md) |
| 2026-09-23 | Совместная работа режимов при нескольких бэкендах — Placement Policy | - | [EN](2026-09-23-multi-backend-placement-policy.md) |
| 2026-09-23 | Admission-очередь и per-user сессии в балансере (R67b) | - | [EN](archive/2026-09-23-admission-queue-and-sessions.md) |
| 2026-08-04 | Settings busy + long-conversation cutoff — analysis & fix plan | - | [EN](archive/2026-08-04-settings-busy-and-streaming-cutoff.md) |
