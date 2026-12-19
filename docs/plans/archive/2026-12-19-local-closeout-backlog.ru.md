# R911+: локальный closeout остатков, обдув и UniMate

> **Дата:** 2026-12-19 · **Статус:** ✅ локально закрыт 2026-12-20; физический PWM/IPMI — отдельная Linux-hardware приёмка, второй стенд не проверялся.
> **Связь:** продолжение [R910-плана](2026-12-18-r910-model-policy.md) после закрытия
> R909/R910 item 4. Второй стенд и реальная приёмка Qwen4/Cline/OpenWebUI в этот
> план не входят.

## 1. Что уже закрыто

- R909/R910 item 1–3, 5, 6 закрыты локально; `webui:r910.17`, `balancer:r910.14`.
- Legacy-заслоны `SafeForm`/`FormDirty`/`RefreshGuard` удалены, основная форма
  «Настроек» использует `settings-form-drafts.js` + `settings.formDraft`.
- GGUF special snapshot/restore и guard-era status удалены.
- Все локальные ворота на `3a4de431` зелёные (211 WebUI, полный Go,
  `run-checks.ps1`, static, live smoke 12/12, settings live-check 10/10).

## 2. Общий остаток

| Пункт | Локально закрываем? | Состояние / источник |
|---|---|---|
| Проверка/диагностика управления вентиляторами | Локально — да; физические обороты на Windows/WSL — нет (Linux-hardware acceptance) | ✅ локально закрыто 2026-12-20: target/hostId/диагностика/UI; физический PWM/IPMI — отдельная Linux-приёмка — [thermal-hosts-rework](../2026-12-17-thermal-hosts-rework.md) + §3 |
| UniMate: поднять worker+engine, проверить mock и/или GPU | Да, если хватает диска/сети/весов | ✅ закрыто локально 2026-12-19: supported-риги, превью, GPU, отмена, артефакты; [ТЗ UniMate](2026-12-16-unimate-animation-service.ru.md) + §4 |
| Оптимизация страницы UniMate | Да | ✅ закрыто локально 2026-12-19: keyed jobs/assets, фокус при poll, без роста запросов; §4.4 + §4.6 |
| Совместимость клиентов/агентов R247 | — | ✅ выполнен в объёме плана (R247-план); открытые хвосты E3 golden-фикстуры/телеметрия strict — вне текущего объёма |
| Vision mmproj B3/B4 | Да | ✅ закрыто 2026-12-19: stream с картинками на OpenAI SSE и Ollama NDJSON, `capabilities.vision` по факту mmproj, gate default-on выровнен в коде/compose/шаблоне; [R248](2026-10-27-mmproj-vision-and-tools-cancel-r248.md) |
| Полный `leastconn` (локальная реализация) | Реализация и тесты — да; multi-node замер — нет | ✅ локально закрыто: P1/P3/P4/free, нормализованная доля слотов, id-тай-брейк; живой замер на двух-трёх узлах и решение о включении — операционная проверка вне локального объёма (без второго стенда), `unified` — дефолт — [selection-order-plan](../2026-11-17-selection-order-plan.md) |
| Оптимизатор контекста | Да | C2/C3 + admin dry-run предпросмотр + C4-укрепление закрыты локально 2026-12-19: конфиг/WebUI/off/справка, trim/hybrid с relevance-scored victim selection, async-сводка, dedicated/fallback, self-compaction детект и auto-disable до TTL, TTL/LRU, лимит сжатий, runtime/сессии, preview без побочных эффектов, тесты нагрузки/рестарта/sticky; живой прогон r917.2/r917.2; live-проверка качества C3 на Qwen3-4B — 10/10 — [context-optimizer](2026-11-27-context-optimizer.ru.md) |
| WebUI Stage 5 Query invalidation | Да | ✅ локально закрыт 2026-12-19: [modern-runtime](../../architecture/webui-modern-runtime.md) |
| llama.cpp CI-матрица старый/новый `LLAMA_REF` | ✅ закрыто локально 2026-12-19: reusable `test-c-bridge`, matrix `current`/`v1.0.0`, CMake feature probe; CPU-сборка и ctest 11/11 на обоих ref; выкат на второй стенд — вне объёма | [llama.cpp v1](2026-11-14-llama-cpp-v1-upgrade.md) |
| Актуализация roadmap и baseline-долгов документации | Да (roadmap — сделано; baseline 32/19 → 8/5 → 0/0) | [README.md](../README.md), [README.ru.md](../README.ru.md) |
| Второй стенд, реальная приёмка Qwen4/Cline/OpenWebUI | Нет — вне плана | R910 §4 |
| Owner `num_ctx`/`parallel`, автоподбор под свободную копию, ручной выбор слоёв, переработка обдува, lease-приоритет/авто-владелец | Нет — продуктовые решения | R910 §4 |

## 3. Управление вентиляторами: проверка и выполнимость

### 3.1 Что показал локальный стенд 2026-12-19

- `GET /api/v1/thermal/hosts` вернул группу GPU-хоста с подписью `imageworker`;
  статус обдува пытался идти на `http://imageworker:18092/...` и получил
  `connection refused`. Это воспроизводит старый дефект: цель строится по
  короткой подписи группы, а не по реальному cppworker-хосту
  (`cppworker-gpu`). В списке также видны отдельные карточки `imageworker`,
  `mediaworker`, `trainer` — разные сервисы одной машины не сведены в один
  физический хост.
- У `ol-stack-cppworker-gpu` пуст `/sys/class/hwmon` и нет `/dev/ipmi*`;
  контейнер не видит вентиляторы хозяина.
- `LB_THERMAL_AGENT_TOKEN` не задан → агентский путь честно `locked`.
- Локальный хост — Windows + Docker Desktop (WSL2), GPU RTX 3070 8 ГБ.
  `nvidia-smi` показывает `fan.speed`, но запись оборотов через hwmon/IPMI
  недоступна; текущий `fanctl` не умеет управлять кулером NVIDIA через NVML.

### 3.2 Что реально возможно

- **hwmon (Linux):** да — если в контейнер cppworker/хостового агента
  смонтирован `/sys/class/hwmon` с правом записи и у процесса есть доступ к
  `pwmN`/`pwmN_enable`. Нужен Linux-хост и правильная физическая идентичность.
- **Supermicro/BMC IPMI:** да — при `/dev/ipmi0` + `ipmitool`, но управление
  зонами, не отдельными вентиляторами.
- **NVIDIA GPU fan:** в текущем `fanctl` не реализовано; на потребительской
  карте через NVML обычно недоступно. Для этого нужен отдельный
  Linux-драйвер/X11-инструмент или вендорский контроллер; вне локального
  Windows-стенда.
- **На текущем локальном стенде физически выставить обороты нельзя.** Можно и
  нужно проверить корректность выбора цели, API, честный статус «каналов нет»,
  отсутствие ложного `connection refused` и безопасный отказ apply/restore.

### 3.3 Проверка, которую надо закрыть

1. Ввести/подтвердить `hostId` физического хоста; не использовать Docker
   service name, container IP или один GPU UUID как ключ хоста.
2. Исправить target для cppworker: брать фактический backend-host/порт
   (`cppworker-gpu`), а не `hostLabel` группы (`imageworker`).
3. Добавить в ответ хоста поля диагностики: `target`, `workerId`,
   `controlLocked`, `channels`, `hint`; ошибка связи должна содержать точный
   URL/цель.
4. На локальном Windows/WSL-стенде принять: правильный target, HTTP-ответ
   cppworker, «каналов не найдено» с подсказкой, безопасные `apply`/`restore`
   без ложного `connection refused`; физический PWM/IPMI — только на
   Linux-хосте с реальным железом.
5. Проверить в UI: карточка одного физического хоста, корректные чипы
   воркеров, disabled/понятный статус при отсутствии каналов, отсутствие
   опасных действий при `locked`.
6. Не считать physical fan apply/restore проверенным на Windows-стенде.

## 4. UniMate: образы, тест и страница

### 4.1 Состояние

- Собраны и подняты `unimateworker:r911.2` и `unimate-engine:r911.1`;
  локальный `deployments/.env` содержит раздельные
  `UNIMATE_WORKER_TAG`/`UNIMATE_ENGINE_TAG`, `UNIMATE_ENGINE_ENABLED=true`,
  `UNIMATE_MOCK_ENABLED=false` и локальный `UNIMATE_ENGINE_TOKEN`.
- GPU RTX 3070 8 ГБ доступна; engine 10.5 ГБ, веса 1.10 ГБ; проверка реального
  GPU-прогона выполнена.
- В `deployments/docker-compose.stack.yml` есть профили `unimate` и
  `unimate-engine`; worker умеет mock-режим, engine требует веса CC BY-NC 4.0.
  Основной compose теперь поддерживает раздельные теги воркера и движка
  (общий `UNIMATE_TAG` — fallback).

### 4.2 План запуска и проверки

- [x] Собрать `unimateworker` и `unimate-engine` (с корректной identity;
      base-образы по возможности из локального кэша).
      Собраны `unimateworker:r911.2` и `unimate-engine:r911.1`; engine 10.5 GB.
- [x] Поднять worker в mock-режиме, проверить саморегистрацию в балансере,
      `/v1/unimate/*`, `/api/unimate/*`, WebUI.
- [x] Установить веса (`scripts/setup_unimate_engine.ps1`), включить engine
      (`UNIMATE_ENGINE_ENABLED=true`, `UNIMATE_MOCK_ENABLED=false`), проверить
      `/health`, загрузку рига, `preprocess`, `generate`, отмену и артефакты.
      Веса `unimate_uniml3d_f60_v3` (1.10 GB) в `ol-unimate-weights`; engine
      `ready`, mock выключен. Реальный preprocess синтетического `humanoid.glb`
      не проходит (UniMate: `2 joints outside [4, 180]`), это ограничение
      mock-фикстуры, а не API; реальный пример `assets/examples/eagle/Eagle.glb`
      размечен (51 сустав). Для реального движка нужен полноценный риг.
      Реальные `generate`, отмена (`job-c31580398ac7`, DELETE 200, `cancelled`
      за 7.1 с) и артефакты проверены.
- [x] Проверить реальный GPU-прогон на RTX 3070 8 ГБ; при нехватке памяти
      зафиксировать точную причину (гейт/VRAM/веса), не выдавая mock за GPU.
      Задание `job-82eb2fcfe2e7` на `eagle-f58a` завершено (`done`, 155.0 с,
      stage `animating`), получены GLB 1.42 МБ и PNG; артефакты скачаны через
      балансер (HTTP 200). Первый запуск включал загрузку `flan-t5-base`.
      Отдельно проверена реальная отмена GPU-задания.
- [x] Зафиксировать результат в `docs/features/unimate.ru.md` и планах.

### 4.3 Ограничения

- Если сборка engine не влезает в диск/сеть или веса не скачиваются, закрыть
  mock-контур и честно оставить GPU-приёмку незакрытой.
- Второй стенд для UniMate не требуется; проверка локальная.

### 4.4 Страница UniMate: оптимизация

Сейчас страница-legacy рисует списки через `innerHTML`:
`renderJobs` перерисовывает все задания каждые ~2.5 с, `renderAssets` — весь
список; DOM-узлы и состояние прокрутки не keyed. Выборы backend/model/asset уже
в UIState, но это не keyed-рендер.

План:

- [x] Перевести список заданий на keyed-обновление (DOM-узлы по ID задания,
      менять только изменённые карточки/прогресс; не пересоздавать весь список).
      Сделано: `syncKeyedCards` + `data-job-id`; тест
      `tests/unimate-page-keyed-r911.test.js`.
- [x] То же для списка ригов/ассетов: обновлять по ID, сохранять выбранный
      asset и позицию списка. Сделано: `data-asset-id`, контейнер
      `.unimate-asset-list` переиспользуется.
- [x] Убрать лишние полные `innerHTML`-перерисовки при polling; оставить
      polling только пока есть активные задания/видимая страница. Полной
      перерисовки списка больше нет; polling уже был ограничен активными
      заданиями и видимой страницей.
- [x] Проверить, что при обновлении прогресса не теряются кнопки отмены/скачивания
      и фокус; покрыть тестом/живым smoke. В R912 фокус внутри изменённой
      карточки восстанавливается в `syncKeyedCards` (кнопка отмены/ссылка
      скачивания); живой Playwright-smoke — §4.6.
- [x] Замерить: число DOM-мутаций/полных перерисовок на один poll и отсутствие
      роста числа запросов. В R912: изменившаяся карточка — ровно 1 запись
      `innerHTML`, неизменённая — 0; после refresh сохранены 3/3 карточек ригов
      и 2/2 заданий, число preview-запросов не выросло (3 → 3); §4.6.

## 4.5. Ход выполнения 2026-12-19

- **Обдув:** безопасная проверка добавлена как
  `scripts/verify_thermal_control.ps1` (только чтение; `-RequireChannels` — для
  Linux-хоста с реальным железом). Target исправлен (`cppWorkerHost`), Go-тесты
  `TestR775_SharedGPUMeansSameHost` и `TestR774p_WorkerTargetUsesBackendHost`
  зелёные. На новом `balancer:r911.1` локальный `GET /api/v1/thermal/hosts`
  больше не ходит на `imageworker:18092`: `cppWorkerHost=cppworker-gpu`,
  `agentError` пуст, `channels=0`, `hint` про hwmon/IPMI. UI «Бэкенды» показывает
  «каналы обдува не найдены…» и блокирует кнопку «Обдув»; это ожидаемо для
  Windows/WSL-хоста. Физическая проверка PWM/IPMI остаётся отдельной
  Linux-hardware задачей.
- **Развёрнутые образы:** `webui:r911.2` (commit `316c43e1`), `balancer:r911.4`
  (commit `d1a67628`), `unimateworker:r911.2`, `unimate-engine:r911.1`. В локальном `deployments/.env`
  закреплены раздельные теги UniMate и рабочее переключение на реальный движок;
  `docker compose config` подтверждает образы `unimateworker:r911.2` и
  `unimate-engine:r911.1`.
- **UniMate mock:** сначала собран/поднят `unimateworker:r911.1` (затем
  пересобран `r911.2` с исправлением preprocess); он
  зарегистрировался в балансере. Через `/api/v1/unimate/*` проверены
  capabilities/engines/assets/jobs, загружен `tools/unimate-fixtures/humanoid.glb`
  (asset `humanoid-7232`), выполнен preprocess (20 суставов), создано задание
  `job-b8abf9f8335d` (mock, статус `done`), получены GLB/PNG артефакты; скачивание
  артефакта через балансер — HTTP 200, 5268 байт.
- **UniMate engine:** `unimate-engine:r911.1` собран (10.5 GB), поднят и
  healthy; веса `unimate_uniml3d_f60_v3` (1.10 GB) установлены в
  `ol-unimate-weights`, `unimate-uniml3d` в статусе `ready`, mock выключен.
  Реальный `preprocess` синтетического `humanoid.glb` не проходит на настоящем
  UniMate (`stage 4 produced no cond`, `2 joints outside [4, 180]`) — фикстура
  годна только для mock; реальный `Eagle.glb` из примеров UniMate размечен
  (asset `eagle-f58a`, 51 сустав).
  Попутно исправлен контракт воркера: `rig_preprocess` получает чистый временный
  output-dir, результаты переносятся в каталог актива. Без этого реальный
  движок отвечал `holds upload.glb ... choose another --output_dir`
  (`316c43e1`, тест `TestAssetPreprocess_UsesCleanOutputDirAndCopiesBack`).
  GPU-задание `job-82eb2fcfe2e7` (`eagle-f58a`) завершено за 155.0 с
  (первый запуск скачал `flan-t5-base`), артефакты
  `upload-an-eagle-flies-forward.glb` (1 424 732 Б) и `.png` (258 715 Б)
  скачаны через балансер с HTTP 200; WebUI показывает задание без pageerror.
  Реальная отмена GPU-задания проверена: `job-c31580398ac7` (2 репликации),
  `DELETE /api/v1/unimate/jobs/{id}` — HTTP 200, статус `cancelled` за 7.1 с,
  артефактов нет.
- **Страница UniMate:** списки заданий/ригов переведены на keyed-обновление
  (`syncKeyedCards`, `data-job-id`/`data-asset-id`); полный WebUI — 212/212,
  отдельный тест `unimate-page-keyed-r911.test.js` зелёный. На живом
  `webui:r911.2` карточка реального задания имеет
  `data-job-id=job-82eb2fcfe2e7`, страница без pageerror. Это оптимизация
  polling/DOM, не перенос на Preact: активная карточка при смене прогресса всё
  ещё обновляет свой innerHTML.
- **Roadmap:** устаревший `docs/plans/README.md` (live-roadmap на R82) перенесён
  в `archive/2026-09-25-roadmap-r82.md`; вместо него — актуальный English entry
  point с текущим статусом и ссылками на активный план и полный каталог.
  `README.ru.md` дополнен разделом «Текущее состояние» и строкой архива.
  Baseline-долг документации (`verify-doc-pairs` 32, `verify-docs-complete` 19)
  пока не сокращался.
- **WebUI Stage 5:** проверен локальный объём: backend-WS инвалидирует
  `agents`/`queue`/`sessions` с дебаунсом; legacy backends/models получают
  WS-refresh, логи идут потоком; `/api/v1/cluster` отдаёт `snapshotRevision` и
  `ETag`. Тесты `modern-runtime-r909`, `legacy-invalidation-r909`,
  `cluster-snapshot-revision-r909` зелёные. Документация рантайма и
  `webui/src/modern/README.md` обновлены; polling остаётся fallback.
- **Сверка R247/R248 (обновлено 2026-12-19):** R247 помечен выполненным в объёме
  своего плана. R248 закрыт: B4 и не-стриминговый passthrough были сделаны
  ранее, теперь подтверждены stream с картинками на обеих поверхностях и
  включение vision по умолчанию. Живая проверка на `cppworker:gpu-r910.7`:
  SmolVLM-256M + mmproj → `/v1/models` `capabilities.vision=true`; не-стрим
  `content[]` + data-URL → `OK`; OpenAI SSE и Ollama NDJSON с картинкой приняты
  без `400`; после проверки модель выгружена. Целевые `TestR248_*` в
  `internal/cppbackend`, `internal/balancer`, `cmd/cppworker` зелёные. В
  `deployments/docker-compose.stack.yml` default `CPPWORKER_VISION_MMPROJ`
  исправлен `0 → 1`, в `.env.bundled-with-agent.example` добавлен явный `=1`,
  `docs/architecture/feature-switches.ru.md` переведён на «вкл (kill switch
  0/false/off)». Общий план исправлен, чтобы не числить уже закрытые этапы как
  остаток.
- **Документация:** добавлены английские пары `operations/clean-host-build.md`,
  `operations/ollama-agent.md`, `operations/webui-auth.md`,
  `operations/model-8gb.md`, `features/image-components.md` и
  `operations/gguf-reexport.md` (структурный и числовой паритет проверен); индексы
  `docs/README*.md` обновлены. Дополнительно выровнены числа в EN-переводах
  release notes 0.7.235/0.7.236, rpc-coordinator, up-from-scratch (добавлен
  раздел R788), deployment-stack (идентичность R486 и ручная сборка),
  balancing-guide (R118/R551, R493-блок, `selectionOrder`),
  backend-type-isolation (таблица фактических поверхностей R459/R479/R480),
  image-generation (живой CUDA-прогон, R715/R751/R755), configuration
  (R551/R498/R523/R549, актуальный default Retry-After), добавлены EN-переводы
  `features/media-generation.md`, `features/trainer-engines.md` и
  `architecture/agent-loop-diagnostics.md` и
  `operations/model-tuning-reference.md` и
  `architecture/availability-first-r493.md` и
  `architecture/stats-and-context-check.md`, `features/media-engines.md` и
  `architecture/refactoring-plan.md`. Baseline уменьшен с 32/19 до 8/5
  (doc-pairs/docs-complete) и пересчитан через `--update-baseline`; финальное
  закрытие до 0/0 — в §4.7.
- **leastconn (локальная реализация закрыта):** действующий режим теперь виден в
  `GET /api/v1/cluster/config` (`selectionOrder`) и `/api/v1/diag/summary`
  (`selection_order`); тест `TestR911_SelectionOrderVisibleInConfigAndDiag`.
  P3 sync-load использует тот же шов `orderCandidatesForSelectionR493`, что и
  свободный выбор; в `unified` это прежний VRAM-fit. P1 (загруженные) в режиме
  `leastconn` выбирает первого кандидата с запасом слота по тому же порядку
  (тест `TestR911_LeastConnLoadedSelection`), в `unified` — прежний score.
  Resource-scoring в `leastconn` выбирает по доле занятых слотов
  (`TestR911_LeastConnResourceScoring`), при равной доле — по score/LastUsed/id;
  порядок кандидатов нормализован по effective capacity и детерминирован по id
  (`TestR911_LeastConnNormalizedOccupancy`). Живой `balancer:r911.4`:
  `GET /api/v1/cluster/config` → `selectionOrder=unified`,
  `/api/v1/diag/summary` → `selection_order=unified`. Локальная реализация
  закрыта; живой замер распределения на двух-трёх узлах и включение остаются
  операционной проверкой вне локального объёма; `unified` остаётся дефолтом.
- **Проверки 2026-12-19:** полный Go (`go test -tags llama_stub ./...`) — зелёный;
  WebUI — 212/212; live smoke r911.2 — 12/12 (в логе smoke 4 console-ошибки
  401/405 на авторизационных пробах; JS-исключений нет); settings live-check — 10/10;
  реальные артефакты UniMate через балансер — HTTP 200; статические doc/i18n/
  asset/ctx-ворота — зелёные. Полный `scripts/run-checks.ps1` — зелёный
  (0 провалов). Live-check настроек не меняет конфиг: `gpuMaxTemp=85`,
  `contextLength=2048`.

### 4.6. Повторная приёмка UniMate после скриншота (R912, 2026-12-19)

- **Симптом:** на странице «Анимация» у карточек ригов не было превью, а на
  синтетическом `humanoid` висела ошибка `preprocess_failed`.
- **Причина:** nginx-статический regex перехватывал
  `/api/v1/unimate/.../preview.png` и отдавал 404; исправлено локацией
  `location ^~ /api/v1/unimate/` раньше статики. Ошибка `preprocess_failed` —
  реальный отказ движка на mock-фикстуре (`2 joints outside [4, 180]`), а не сбой
  страницы. Синтетическая фикстура и mock-актив забэкаплены в
  `artifacts/unimate-test/` и убраны из стенда; загружены реальные примеры
  UniMate `Eagle.glb` (51 сустав), `unitree_go2.glb` (18), `shark.glb` (16) —
  все `preprocessed` с `preview.png`.
- **Страница (WebUI r912.1):** три карточки ригов с превью (HTTP 200);
  PNG-превью завершённого задания загружается после прокрутки. В браузере
  сохранены 3/3 keyed-узлов ригов и 2/2 заданий после `refreshAssets/refreshJobs`,
  preview-запросы не выросли (3 → 3). Фокус на кнопке отмены и ссылке скачивания
  сохраняется при keyed-перерисовке (`focusSelectorInCard`/`restoreCardFocus`;
  unit-тест и Playwright-smoke).
- **GPU-цикл:** `job-e05ec73e781b` (Eagle) — `done` за 64.563 с, GLB 1 424 732 Б
  + PNG 258 715 Б; отмена `job-bbd5582080b5` (4 репликации) — `cancelled` за
  4.025 с; после смены gid/umask движка `job-c6c68862ce52` (Unitree Go2) —
  `done` за 69.643 с, GLB 8 830 792 Б + PNG 205 970 Б.
- **Очистка после сбоя:** движок запущен `user: "0:10001"`, `umask 002`;
  guard-тест `TestR912UnimateEngineRunsWithWorkerGIDForCleanup`. Повторная
  разметка `humanoid-verify-22b4` упала ожидаемо, временный `.preprocess-*`
  удалён автоматически, `DELETE` — HTTP 200; затем актив удалён, остались только
  3 поддерживаемых рига.
- **Ворота:** WebUI 213/213; `go test -tags llama_stub ./...` — зелёный;
  `unimate-nginx-preview.test.js` — 6/6; Playwright-smoke — превью 3/3 и
  фокус/узлы сохранены. В локальном `deployments/.env` закреплены
  `webui:r912.1`, `balancer:r911.4`, `unimateworker:r911.2`,
  `unimate-engine:r911.1`.

## 4.7. Закрытие docs-baseline (2026-12-20)

- Добавлены английские пары для `architecture/context-numbers`,
  `architecture/feature-switches`, `architecture/debts` и `operations/trainer`;
  `operations/troubleshooting.md` синхронизирован с RU (разделы 2.5–2.17,
  2a/2b, 3.5 и Docker Desktop).
- `request-lifecycle` разделён на две смысловые пары: техническая
  `request-lifecycle.md/.ru.md` и человекочитаемая
  `request-lifecycle-guide.md/.ru.md` с Mermaid-диаграммами. Обновлены
  `webui/docs/scheme.json`, `webui/scheme.html`, `docker/webui/Dockerfile`,
  индексы и ссылки; WebUI scheme-тесты зелёные.
- `scripts/docs-gate-baseline.json` обнулён: `verify-doc-pairs` — 0 проблем,
  `verify-docs-complete` — 0 проблем (107 пар, 1413 относительных ссылок),
  `check_docs_claims` — 0 расхождений. Docs-baseline: 32/19 → 8/5 → 0/0.
- R911 закрыт локально 2026-12-20. Физический PWM/IPMI остаётся отдельной
  Linux-hardware приёмкой; второй стенд не затрагивался.

## 5. Порядок выполнения

1. Зафиксировать план и обновить thermal-план/каталог.
2. Закрыть локально доступную часть обдува (target/hostId/диагностика/UI),
   физический PWM/IPMI оставить как Linux-hardware acceptance.
3. Поднять и проверить UniMate worker+engine; зафиксировать mock/GPU факты.
4. Оптимизировать страницу UniMate (keyed jobs/assets, минимум перерисовок).
5. Все локальные пункты закрыты: leastconn, context optimizer, llama.cpp
   CI-матрица и baseline документации (0/0, §4.7). Документация/roadmap и WebUI
   Stage 5 закрыты, R247 закрыт в объёме плана, R248 закрыт (stream с
   картинками и default-on сверены 2026-12-19). Физический обдув остаётся
   Linux-hardware приёмкой; второй стенд — вне объёма.
6. После каждого этапа — тесты, ворота, пересборка затронутого образа и
   live-check; второй стенд не трогать.

## 6. Вне объёма

- Второй стенд и реальная приёмка Qwen4/Cline/OpenWebUI.
- R908 `on`-калибровка.
- Owner `num_ctx`/`parallel`, автоподбор под свободную копию, ручной выбор
  слоёв по донорам, функциональная переработка «Обдува по хостам»,
  lease-приоритет/авто-владелец предзагруженной копии.
- Физическое управление вентиляторами на локальном Windows/WSL-хосте без
  аппаратного доступа.

## 7. Связанные планы и параллельная работа (2026-12-19)

- **Параллельная модель:** [2D-студия: спрайты, персонажи, звук и формат для
  2D-игр](../2026-12-19-2d-character-studio.ru.md) — отдельный поток: новая
  страница WebUI, генерация картинок/спрайтов/кадров, звук и единый формат
  персонажа (предложение OpenBone); `imageworker` не расширяется. На момент
  записи это предложение, не реализовано; UniMate-поток не меняет его файлы,
  а общие точки `index.html`/i18n/меню согласуются. 2D-студия не меняет
  `unimateworker`, `unimate-engine` и UniMate API.
- **UniMate: API для моделей, справка и просмотр:** [план](../2026-12-19-unimate-model-api-and-viewer.ru.md).
  Порядок: сначала публикация API/контракта для внешних агентов; затем
  интеграция по варианту B — инструмент объявляется и исполняется балансером,
  что встроит его в балансер для локальных моделей. Страница, справка, готовые
  риги и просмотр анимации — отдельный фронт работ.
