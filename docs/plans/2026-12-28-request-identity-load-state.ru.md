# R1218+: единая идентичность запроса и серверное состояние загрузки

**Дата:** 2026-12-28  
**Статус:** локальная часть реализована (R1218–R1241); live/benchmark на втором стенде — owner: пользователь. Остатки вынесены в [2026-12-28-stand-remnants.ru.md](2026-12-28-stand-remnants.ru.md).
**Коммиты:** `14ffcfc9` (R1218 identity/load-state/gates/telemetry),
`62405e1e` (R1219 MTP draft), `c6334a7c` (structural session test,
переименование production-файлов по теме), `cfbf50fe` (structured profile
apply `errorCode`), `07af0fef` (identity-collision diagnostics warning),
`1a10564d` (terminal model-operation history, R1221), `f70939d5`
(R1222 failed-load watcher cleanup), `b33953b2` (R1223 legacy echoed
session IDs), `6fc3007f` (R1224 profile apply history), `a69d5c5c` (R1225 unified active/terminal
operation IDs), `422b99d1` (R1226 WebUI baked identity volume), `74dff880` (bundled compose
mirror), `ae600f50` (R1227 applyId in history), `83509fd7` (R1228 sync
applyId), `5c096637` (R1229 active operation progress), `bcfee364`
(R1230 terminal progress), `72e775bb` (R1231 identity digest), `1c942a2c`
(R1232 monitor operation progress), `69bb3778` (R1233 apply progress
summary), `b327d776` (R1234 worker identity digest), `4e3c0918` (R1235
active-calls monitor test), `01ee6bf4` (R1236 R506 file renames), `f297e9df` (R1237 bridge test CMake
parity), `272c3627` (R1238 dirty build marker), `d51e8c21` (R1239
load-failure cleanup), `5e970fa5` (R1240 plan reconciliation), `c5d1b3b7`
(R1241 batched telemetry transport), `c9e476e3` (R1250 measurement pool),
`7164d0a7` (R1251 batched Monitor badge), `e60acd29` (R1252 R628 closure).
**Основание:** диагностические архивы второго стенда 07:41/08:07/08:20 UTC и
разбор кода после теста образов с тегом `r1134` (фактический commit
`5d0d0c8d`; WebUI identity в архиве неизвестна: `version=dev`).

## 1. Подтверждённые факты

### 1.1. Клиенты и их параметры

- **Cline** — `ai-sdk/provider-utils/...node.js` с `192.168.151.151`:
  `x_client_id_present=false`, `num_ctx=80000` (40 повторов).
- **OpenWebUI** — `Python/3.11 aiohttp` с `172.19.0.1`:
  `num_ctx=12288` (4 повтора).
- Два Cline на одной машине имеют **одинаковый** `client_key`
  (`fp:fp:ae67...`), разные только conversation fingerprint/session_key.
  Это не изолированная клиентская идентичность.
- В 08:11–08:20 Cline A (`conv:2d92...`) и Cline B (`conv:78f2...`)
  одновременно занимали `agent1/agent2`; воркер зарегистрировал отдельные
  session id `31`/`32` и `seq_id 0/1`. B не завершился к 08:20.
  Прямого доказательства, что B ждал в очереди или что байты A пришли B,
  в этом архиве нет; для cross-response нужен request-level capture.

### 1.2. Двойной session ID

Один запрос получает два разных идентификатора:

- первый: `conv:09e3924b...::Qwen4...` (лог R765 / sessionMgr);
- второй: `conv:09e3924b...::Qwen4...::Qwen4...::chat`
  (`activeRequestList`, `usageBySession`).

Причина в цепочке кода:

1. `llamacpp_handlers_inference.go` вычисляет `inferenceKeys` и пишет
   `r.Header.Set("X-Session-ID", inferenceKeys.SessionID)`.
2. Ниже `proxy.go`/`proxy_request.go` снова вызывает
   `getSessionIDWithModel`.
3. `client.go:getSessionIDWithModelRaw` при наличии `X-Session-ID`
   возвращает `header + "::" + model + "::" + endpointType`.

Итог: одна сессия в `sessionMgr` и другая в in-flight/usage; отсюда
«призраки», клоны после ответа и расхождение монитора.

### 1.3. MoE/MTP гейты

- Загрузка Qwen4 падала трижды:
  `operatorLoad: nCpuMoe feature is disabled (CPPWORKER_ENABLE_N_CPU_MOE=false)`.
- У Qwen4: `loadCapabilities.moe=true`, `moeCache=false`, `nCpuMoe=false`,
  `mtpModel=true`, `mtpFeature=false`, `mtp=false`.
- В `flags_dump.go` эффективный снимок не содержит
  `enableMoECache`, `enableNCPUMoe`, `enableMTP`, `operatorLoadShadow`,
  `enableBatchedParallel`.
- В WebUI gate-поля есть в настройках GGUF-бэкенда, но MTP-подсказки
  устарели: «MTP helper unavailable / not implemented», хотя в коде MTP
  уже реализован и работает только при `mtpModel && enableMTP`.
- `CPPWORKER_ENABLE_BATCHED_PARALLEL=false` в env не отключает batched:
  балансер автоматически включает его при `parallel>1`/`slotPlan`.
  DIAG-снимок этого эффективного значения не показывает.

### 1.4. Зависшая загрузка в WebUI

`gguf-renderer-actions.js:markLoadFailed` оставляет запись в
`state.loadingModels` (state=error), а `pruneLoadingModels` удаляет
записи только когда сервер сообщил модель loaded. Сервер удаляет
провалившийся инстанс (`removeOwnInstance`), поэтому UI и сервер
расходятся. Профильный apply возвращает HTTP 200 с
`backends[].status=error`, но локальная строка загрузки не становится
терминальной.

### 1.5. Qwen4 и параллельность

Профиль Qwen4: `parallel=6`, `slotPlan` 2×98304 + 4×16384, `total_ctx`
262144, фактически `contextSize=589824`, `context_per_seq=98304`.
Cline 80k требует agent-слоты (2 шт.), OpenWebUI 12k — chat-слоты
(4 шт.). Заявленные 6 слотов ≠ 6 длинных слотов. Reasoning включён,
`CPPWORKER_REASONING_TOKEN_BUDGET=1024`; R1193 блокирует MTP на время
reasoning-сессии. Включение MTP без изменения reasoning-политики
ускорения не даст.

## 2. Архитектурные решения

1. **Один расчёт идентичности.** Для запроса один раз вычисляется
   `InferenceIdentity`: `RequestID`, `RoutingSessionID`, `QueueKey`,
   `ChatKey`, `ClientKey`, `Source`. Он неизменяем и передаётся через
   контекст; downstream не пересчитывает session ID и не переписывает
   `X-Session-ID` как входной заголовок.
2. **Явная идентичность клиента.** Cline/OpenWebUI не должны
   различаться только по conversation fingerprint. Поддерживаем
   `X-Client-ID` + `X-Tab-ID` (и существующие пользовательские/чат
   заголовки), документируем настройку отдельного экземпляра Cline через
   адаптер/локальный прокси. Conversation fingerprint остаётся только
   fallback/alias, не границей изоляции.
3. **Канонические сессии.** SessionManager хранит canonical ID и
   aliases; `/api/v1/sessions`, `activeRequestList`, `usageBySession`,
   `recentCalls`, sticky и owner используют canonical RoutingSessionID.
4. **Единый capability/gate-контракт.** Effective-снимок воркера
   включает все operator-гейты и `enableBatchedParallel`; WebUI,
   diagnostics и preflight используют один источник. MoE/MTP-поля
   проверяются до загрузки; при выключенном гейте — явная ошибка
   `gate_disabled`, без 500 после запуска. Гейты не включаются скрыто.
5. **Серверное состояние загрузки.** Для загрузки/перезагрузки есть
   `LoadOperation` с состояниями `queued/preflight/loading/loaded/failed/canceled`,
   ошибкой, прогрессом и `requested/planned/applied`. UI показывает
   только его и не хранит собственный вечный loading. Провал — терминальное
   состояние, запись не остаётся в `loadingModels`.
6. **Наблюдаемость параллельности.** В `BatchedScheduler` и снимок
   модели добавляются per-session `queueWaitMs`, `slotClass`, `seqId`,
   `prefillDone`, `generatedTokens`, `lastTokenAt`, `phase`. Monitor
   показывает `queued`/`prefill`/`decode`/`client_write`, а не только
   «активен». Без этих данных не менять планировщик.
7. **Версии и диагностика.** Immutable build ID = commit + dirty marker;
   WebUI получает baked identity; диагностика показывает commit, digest,
   effective gates, aliases и LoadOperation. Тег `r1134` не является
   доказательством версии.
8. **MTP-настройки.** Обновить устаревшие тексты UI; показывать статус
   `mtpModel`/`mtpFeature`/`mtp`, параллельный гейт и ограничение по
   reasoning. `operatorLoad.mtpMaxDraft` (1..16, пусто = 3) вынесен в
   профиль и WebUI; draft reserve 256 MiB/slot остаётся фиксированным.

## 3. Этапы реализации

### P1 — Identity/session core

- [x] `request_identity` в контексте: один расчёт в `serveHTTP`,
      повторные вызовы возвращают сохранённый ID; `X-Session-ID` не
      пересчитывается после внутренней установки.
- [x] Убрать/изолировать внутреннюю мутацию `r.Header.Set("X-Session-ID")`
      в inference-обработчиках; worker-заголовок ставить из identity.
- [x] Canonical/alias в SessionManager; объединить legacy ID. R1223:
      входящий echoed legacy ID вида `...::model::model::endpoint`
      канонизируется до `...::model` до создания сессии. R1240: SessionManager
      хранит строки только в памяти (нет persistence-файла), поэтому старые
      legacy-строки не переживают рестарт; alias-таблица намеренно не
      добавляется. Покрыто `TestR1218_TwoClineAndOpenWebUISeparateSessions` и
      R1223-тестами канонизации.
- [x] В `recent_model_requests`/diagnostics показывать canonical
      session/queue/chat/client; различать source.
- [x] Тесты: idempotence одного запроса; два Cline с одинаковым
      fingerprint, но разными `X-Client-ID`/`X-Tab-ID`; тот же запрос →
      одна строка session; два чата → разные ChatKey; `X-Session-ID`
      echo не размножает суффикс.
- [x] Structural test: `TestR1218_OneRequestOneSessionRecord` — один запрос,
      внутренний `X-Session-ID` и повторный resolve дают одну строку
      SessionManager (`RequestCount=2`, один canonical ID).

### P2 — Client identity для двух Cline

- [x] Поддержать `X-Client-ID`/`X-Tab-ID` как приоритетную identity;
      `client_key` включать в queue/owner/fairness (это уже было; R1218
      закрепил тестом и убрал ephemeral-порт из stable client key).
- [x] В документации и примерах описать per-instance адаптер/прокси для
      Cline, который добавляет уникальный `X-Client-ID`; не определять
      клиента по тексту/имени проекта.
- [x] Если два Cline всё же без заголовка: warning в diagnostics о
      collision-prone identity (same fingerprint, different conversation
      prefixes); не обещать изоляцию. Реализовано
      `identity_collision_warnings` в `/api/v1/diag/summary` (R1218):
      группировка recent ring по fingerprint без `X-Client-ID`; warning
      появляется при двух и более разных `ChatKey`/`ChatID`.
- [ ] Проверка: одновременно 2 Cline 80k + OpenWebUI 12k; слоты
      agent1/agent2/chat; в логах разные client/session ID, нет cross-
      delivery по request_id. Unit-часть идентичностей закрыта тестом
      `TestR1218_TwoClineAndOpenWebUISeparateSessions`: два Cline с разными
      `X-Client-ID`/`X-Tab-ID` и OpenWebUI без заголовка получают три разные
      сессии; live-слоты и cross-delivery остаются открытыми.

### P3 — Feature gates, MoE/MTP, diagnostics

- [x] `flags_dump.go`: добавить effective `enableMoECache`,
      `enableNCPUMoe`, `enableMTP`, `operatorLoadShadow`,
      `enableBatchedParallel`; env-снимок этих переменных — в
      `env_effective`. Явный источник runtime-override не добавлялся.
- [x] `loadCapabilities` и `/api/v1/diagnostics` показать gates/model
      capability/requested/applied; `flags.txt`/summary не терять.
- [x] Preflight в балансере/worker: `operatorLoad.nCpuMoe` при
      `enableNCPUMoe=false` → явный `gate_disabled` до запуска загрузки;
      то же для moeCache/MTP; ошибка не 500.
- [x] WebUI: gate-контролы показывать рядом с operatorLoad, disabled
      fields при выключенном gate, источник effective-значения; обновить
      устаревшие MTP-тексты и `gguf.moe_help_body`.
- [x] `MTPMaxDraft` 1..16 (пусто = 3) вынесен в `operatorLoad.mtpMaxDraft`
      и WebUI-поле; draft reserve остаётся 256 MiB/slot и не масштабируется
      по глубине; «helper unavailable» убрано.
- [x] Тесты: gate off + operatorLoad field → preflight error; gate on →
      worker accepts; diagnostics contains gate; no pending profile load.
- [x] Docs: `feature-switches`, `rpc-layout-rules`, `use-off`, MTP/MoE
      раздел, API/диагностика.

### P4 — LoadOperation / WebUI failure state

- [x] Серверный реестр `LoadOperation` для load/reload/apply (минимум:
      terminal state + error + progress + requested/applied). R1221 закрыл
      первую часть для ModelManager-операций: активные остаются в
      `operations`, завершённые — в `/api/v1/models/operations.recent`
      (status/error/requested/duration/workerStatus); R1224 добавляет туда же
      terminal-результаты profile apply по каждому бэкенду (errorCode,
      requested/applied profile); R1225: активная ModelManager-операция и её
      terminal-запись используют один `id`, активная запись отдаёт
      `requested`. R1227: async `apply-profile` записи несут публичный
      `applyId` (тот же, что в `202` ответе), поэтому job можно связать с
      историей. R1228: sync apply также возвращает и пишет в историю
      `applyId`; R1229: активные ModelManager-операции получают
      `progress` (worker state/loadingStartedAt/elapsedMs/error) из
      существующего poller-кэша. R1230: terminal-запись сохраняет последний
      снимок progress. R1233: apply-история получает компактный progress
      (state + статусы backends), а живой progress по-прежнему доступен по
      `applyId` через apply/progress endpoint; live-замеры остаются
      открытыми.
- [x] `markLoadFailed` больше не оставляет запись в `loadingModels`;
      ошибка идёт в LoadOperation/лог/тост; `refreshBackends` не создаёт
      естественную «вечную загрузку». R1222: watcher 202-загрузки снимается
      сразу при ошибке. R1239: `markLoadFailed` удаляет и саму локальную
      loading-строку; ошибка остаётся в toast/log и серверной истории
      операций, а не в loaded-панели.
- [x] WebUI: cppworker `state="failed"` нормализуется в terminal error;
      ошибка не рисуется спиннером и удаляется на серверном refresh
      (тест `gguf-load-progress-failed-r1218` + R395 prune).
- [x] Профильный apply: failure возвращает структурированный
      `backends[].status=error` + `errorCode`; UI показывает ошибку и
      очищает loading. Worker `code=operator_gate_disabled` сохраняется
      в sync и async ответе; transport/fallback получают стабильные коды
      (`cppworker_unreachable`, `cppworker_reload_failed`, `apply_timeout`,
      `backend_not_found`).
- [x] Тесты WebUI/Go: failed → error; серверный failed progress не
      оставляет спиннер; gate preflight; успешные loaded/202/stillLoading
      не изменены.
- [x] Не менять существующие успешные сценарии (loaded/202/stillLoading).

### P5 — Parallel/Qwen4 observability

- [x] Per-session поля в `BatchedScheduler`/snapshot: queueWait,
      prefillDone, generated, lastTokenAt, batch size, phase.
- [x] Monitor: queued vs active vs client_write; slot class/seq. R1232:
      таблица model operations показывает worker-state/elapsed из `progress`
      (активные R1229 и terminal R1230); R1235: `usage-calls` рендеринг
      active-calls покрыт тестом на phase/stream/slot class#seq/ctx.
      R1241: worker `batchedSessions` (phase/promptTokens/generatedTokens/
      seqId) проходят через poller в `loadedModels[].batchedSessions` и
      `/api/v1/cluster`. R1251: Monitor показывает compact badge `⚡ Pn/Dn` и
      tooltip по сессиям; отдельная колонка не добавлялась.
- [x] Docs: how to read; Qwen4 target: 2 Cline 80k → 2 agent slots,
      OpenWebUI 12k → chat slots; MTP vs reasoning policy; measured
      prefill/decode before changing slotPlan.
- [ ] Benchmark: two independent 80k Cline, one 12k OpenWebUI; latency/
      tokens/s; verify no cross-response and correct slot assignment.
      Owner: пользователь — второй стенд недоступен со стороны агента;
      прогон выполняется пользователем отдельно.

### P6 — Versioning and docs

- [x] Immutable build ID/commit for balancer/cppworker/WebUI; WebUI
      `/identity.json`; diagnostics digest. R1226: основной stack монтирует
      общий том `webui_identity`; webui entrypoint публикует
      `/identity/identity.json`, балансер читает его через
      `WEBUI_IDENTITY_FILE`, поэтому `services.webui` получает
      `source=identity_file` без ручного `docker cp`. То же подключено и в
      alternate bundled compose. R1231: `identity_digest` (sha256 файла
      identity) добавлен для balancer и WebUI; R1234: воркеры публикуют
      `build_identity_digest` в `/api/info`, агент передаёт
      `workerIdentityDigest` в регистрации, диагностика показывает его у
      cppworker/imageworker. R1238: build identity короткого коммита получает
      `-dirty` при отслеживаемых изменениях; `check-image-tags.ps1` принимает
      суффикс.
- [x] Update CHANGELOG, plan status, API and feature-switch docs.
      `docs/plans/README.ru.md` не трогал: файл содержит чужие
      незакоммиченные правки; план виден по имени файла и в CHANGELOG.
- [ ] Full suite + docs gates + live check; record archive references
      and log lines. Live/benchmark на втором стенде — owner: пользователь
      (стенд недоступен агенту); локальные unit/structural/docs-ворота
      остаются на агенте.

## 4. Verification gates

- `go test -tags llama_stub ./internal/balancer ./internal/api ./internal/cppbackend ./cmd/cppworker`
- `go test -tags llama_stub ./...` (or at least all affected packages)
- WebUI JS tests for loading/session identity (if present)
- docs: `python scripts/verify-docs-complete.py`,
  `python scripts/check_docs_claims.py`, feature-switch steward
- Live: two Cline instances on one machine (unique `X-Client-ID`),
  OpenWebUI 12k concurrently; capture request_id → session → slot →
  response; no cross response; failed MoE load cleaned.

## 5. Qwen4: практическая настройка параллельной генерации

Ниже — не «магические числа», а правило выбора и проверки. Qwen4 в архиве:
35B-A3B MoE, 40 слоёв, split GGUF, 2 CPU + 22 CUDA + 18 RPC слоя,
`parallel=6`, slotPlan 2×98304 + 4×16384, `contextSize=589824`,
`contextPerSeq=98304`, `kv_unified=true`, `flashAttn=true`, KV q8_0,
`enableReasoning=true`, env `CPPWORKER_REASONING_TOKEN_BUDGET=1024`.

### 5.1. Что реально означает «параллельно»

- `parallel=6` — это 6 `seq_id`, но не 6 равных длинных слотов. В slotPlan
  два `agent`-слота по 98k и четыре `chat`-слота по 16k. Cline 80k
  помещается только в `agent`, OpenWebUI 12k — в `chat`.
- Для двух Cline 80k + OpenWebUI 12k текущая раскладка **уже даёт**
  два длинных и один короткий активный слот. Если оба Cline стартуют
  одновременно, они должны занимать `agent1/agent2`; третий Cline 80k
  будет ждать.
- `CPPWORKER_ENABLE_BATCHED_PARALLEL=false` не отключает batched-путь:
  при `parallel>1`/slotPlan балансер выставляет `enableBatchedParallel=true`.
  Проверять надо `flags.effective.enable_batched_parallel` (R1218), а не
  только env.
- Один `BatchedScheduler` делает один decode на тик для всех активных
  сессий: generation-сессии сначала получают по 1 токену, остаток
  `n_batch` идёт на prefill. Длинный prefill одной сессии ограничивает
  prefill остальных, но не должен останавливать generation.

### 5.2. MTP vs reasoning

- MTP включается только при `enableMTP=true` + `operatorLoad.mtp=true` +
  `mtpModel=true`. Параллельный MTP по умолчанию разрешён
  (`CPPWORKER_ENABLE_MTP_PARALLEL=1`), но текущий профиль Qwen4 его не
  включает: `mtpFeature=false`, `mtp=false`.
- Если в батче есть reasoning-сессия (`reasoning budget`), R1193 отключает
  batched MTP для **всего** батча. В текущем профиле
  `CPPWORKER_REASONING_TOKEN_BUDGET=1024` и `enableReasoning=true` — значит
  включать MTP без решения по reasoning бессмысленно.
- Решение: либо reasoning ограничивается/отключается для тех запросов, где
  нужен MTP, либо MTP остаётся off и не считается выигрышем. Замерять
  отдельно `prefill`, `decode` и `reasoning` расход; MTP-выигрыш проверять
  только на одинаковой политике reasoning.
- `operatorLoad.mtpMaxDraft` (1..16, пусто = 3) задаёт глубину draft и
  доступен в профиле/WebUI; draft-резерв остаётся 256 MiB VRAM + 256 MiB RAM
  на слот и не масштабируется по глубине (это консервативный резерв).

### 5.3. MoE и память

- `nCpuMoe`/`moeCache` включаются только явными гейтами. В текущем
  состоянии оба выключены, а Qwen4 работает с 2 CPU-слоями по расчёту fit.
- Не включать `nCpuMoe` «для скорости»: перенос экспертов на CPU обычно
  снижает скорость (в подсказках проекта: Q2 9.1→3.4 tok/s, Q4 1.5→0.25
  tok/s при mmap). При использовании nCpuMoe нужен `load_mode=none` и
  отдельный замер; гейт должен быть включён до загрузки.
- `moeCache` — это GPU-кэш экспертов; он полезен только при подтверждённом
  выигрыше по скорости и наличии свободной VRAM. Проверять `requested /
  planned / applied` и `loadCapabilities`, а не только профиль.

### 5.4. Практический порядок тюнинга

1. Зафиксировать политику: нужны ли reasoning и MTP; они конфликтуют.
2. Замерить на двух независимых Cline 80k и одном OpenWebUI 12k:
   `queueWaitMs`, `prefillDone`, `generatedTokens`, `lastTokenAt`,
   `decode tok/s`, `first_byte_ms`; слоты `agent1/agent2/chat*`.
3. Проверить, что `flags.effective.enable_batched_parallel=true`,
   `context_per_seq=98304`, `parallel=6`, slotPlan совпадает с желаемым.
4. Только потом менять slotPlan: например, если нужен третий Cline 80k,
   добавить третий длинный слот и пересчитать `total_ctx`, VRAM/RAM/KV и
   RPC-раскладку. Не увеличивать `parallel` без длинных слотов.
5. После каждого изменения — повторить п.2 и сравнить; не делать выводов
   «последовательно/параллельно» по одному логу без `queueWaitMs` и
   `lastTokenAt`.

## 6. Текущие ограничения плана

- Полный серверный реестр `LoadOperation` не заменяет существующие
  `/api/models/load/progress`/SSE: в R1218 сначала исправлены терминальные
  состояния WebUI (`failed` → error) и очистка; отдельный реестр —
  следующий этап, если понадобится история нескольких операций.
- Canonical/alias-таблица SessionManager: единый ID уже устраняет двойной
  session ID; дополнительные legacy aliases будут добавлены только при
  наличии реальных старых записей в диагностике.
- Без `X-Client-ID` два Cline на одной машине всё ещё различаются только
  conversation fingerprint; это документировано как ограничение, а не
  обещание изоляции.

## 7. Verification status (2026-12-28)

- `go test -tags llama_stub ./internal/balancer ./internal/cppbackend ./cmd/cppworker`
  — pass (full affected packages; `balancer` ~355 s). После последнего
  переноса holder в начало `serveHTTP` повторно pass targeted
  `TestR1218|TestR378|TestR1091|TestR1108`, `TestR1218|TestR1164|TestR1177`,
  `TestR1218` в cmd/cppworker.
- JS: `gguf-loading-state-r395`, `gguf-load-progress-failed-r1218`,
  `gguf-load-progress-r936`, `gguf-backend-options-reasoning`,
  `gguf-caps-moe-r1134` — pass.
- Docs: `python scripts/verify-docs-complete.py` (117 пар, 1720 ссылок) —
  pass; `python scripts/check_docs_claims.py` — «расхождений нет».
- Live второй стенд не перезапускался: нет отдельного решения и активного
  окна; проверка двух Cline 80k + OpenWebUI 12k остаётся открытой.
- Read-only проверка локального стенда 2026-12-28: работают старые образы
  `balancer:r1216`, `webui:r1200`, `cppworker:gpu-r1193`; исходники R1218
  ещё не задеплоены, поэтому live-подтверждение новых путей не выполнялось.
- R1219 (MTP draft): добавлены `operatorLoad.mtpMaxDraft` 1..16, UI-поле,
  worker mapping и тесты `pkg/types`, `internal/cppbackend`, WebUI
  `gguf-operator-load-mtp-draft-r1219`. Полный affected suite после R1219:
  `pkg/types`, `internal/balancer`, `internal/cppbackend`, `cmd/cppworker` —
  pass (balancer ~348 s).
- Полный `node scripts/run-webui-tests.js --quiet`: 284/284 наборов зелёные.
- R1218 follow-up (profile apply errorCode): `go test -tags llama_stub ./internal/api` — pass; `node --check webui/js/modules/cppworker-params.js` и `cppworker-params-r400.test.js` (7/7) — pass; docs gates — pass. `backends[].errorCode` и async `applyBackendState.errorCode` проверяются тестами `profile_apply_error_code_r1218_test.go`.
- R1218 follow-up (identity collision warning): `go test -tags llama_stub ./internal/api -run 'TestR476_SummaryPayloadWithoutProxy|TestR1218'` и `go test -tags llama_stub ./internal/balancer -run 'TestR1218_IdentityCollision'` — pass; docs gates — pass. Warning строится по recent ring и не участвует в маршрутизации; тесты `identity_collision_warnings_test.go` проверяют shared fingerprint, explicit header и одну беседу.
- R1218 multi-client unit check: `go test -tags llama_stub ./internal/balancer -run 'TestR1218_TwoClineAndOpenWebUISeparateSessions'` — pass; проверяет три разные сессии для Cline A/B с явными ID и OpenWebUI без заголовка.
- R1221 terminal model-operation history: `go test -tags llama_stub ./internal/balancer` — pass (368 с); targeted `TestR1221` — pass; `internal/api` targeted tests and docs gates — pass. `/api/v1/models/operations.recent` и `model_operations_recent` в diagnostics отдают терминальные ModelManager-операции; полный единый LoadOperation для profile apply/load ещё открыт.
- После R1221 (Monitor показывает terminal-историю) полный `node scripts/run-webui-tests.js --quiet`: 284/284 наборов зелёные.
- R1222 watcher cleanup: `gguf-loading-state-r395.test.js` и `gguf-load-progress-failed-r1218.test.js` — pass; при `markLoadFailed` watcher 202-загрузки для этой модели снимается, terminal error не продолжает polling.
- R1223 legacy echoed ID: `go test -tags llama_stub ./internal/balancer -run 'TestR1218|TestR1091|TestR252'` и полный `internal/balancer` — pass (376 с); double/triple suffix `...::model::model::endpoint` нормализуется до `...::model` до session-записи, старые строки не мигрируются.
- R1224 profile apply history: targeted `TestR1224`, полный `internal/api` (100 с) и полный `internal/balancer` (420 с) — pass; sync/async `apply-profile` результаты попадают в `/api/v1/models/operations.recent` с `errorCode` и requested/applied.
- R1225 unified operation ID: targeted `TestR1225` и полный `internal/balancer` — pass (368 с); `GetActiveOps` и terminal-история используют один `id`, активная запись содержит `requested`; единый progress и ID для apply остаются открыты.
- R1226 WebUI identity volume: `bash -n docker/webui/entrypoint.sh`, `docker compose -f deployments/docker-compose.stack.yml config --quiet` и `docker compose -f deployments/docker-compose.cppworker-bundled-with-agent.yml config --quiet` — pass; webui публикует baked `/app/identity.json` в общий том, балансер читает его через `WEBUI_IDENTITY_FILE`.
- R1227 applyId link: targeted `TestR1227`, полный `internal/api` (101 с) и полный `internal/balancer` (451 с) — pass; async apply history contains `applyId`, matching the public 202 job id.
- R1228 sync applyId: targeted test и полный `internal/api` (99 с) — pass; sync apply возвращает и пишет в историю `applyId`; оба apply-пути связываются с историей по `applyId`.
- R1229 active progress: targeted `TestR1229` и полный `internal/balancer` (399 с) — pass; active operation отдаёт `progress` из poller-кэша (state/elapsedMs/error).
- R1230 terminal progress: targeted `TestR1230` и полный `internal/balancer` (399 с) — pass; terminal-запись сохраняет последний progress-снимок; apply-progress и live-замеры остаются открытыми.
- R1231 identity digest: `TestR715_SummaryWebUIFromIdentityFile` (расширен) и полный `internal/api` (100 с) — pass; `services.balancer`/`services.webui` содержат `identity_digest` файла.
- R1232 monitor model-operation progress: `node --check webui/js/monitor/ui-renderer.js` — pass; таблица показывает worker state/elapsed и error в title; отдельная batched prefill/decode колонка не добавлялась.
- R1233 apply progress summary: targeted `TestR1233`, полный `internal/api` (100 с) и полный `internal/balancer` (448 с) — pass; apply recent-запись содержит `progress.state` (`completed`/`partial`/`error`) и карту статусов backends.
- R1234 worker identity digest: targeted `TestR1234`, `TestR486`, `TestR493`, `TestR715`, полный `internal/agent` (30 с), `pkg/version`, полный `internal/api` (98 с), полный `internal/balancer` (417 с) и сборка `cmd/cppworker`/`cmd/sdworker` — pass; digest идёт из `build_identity_digest` воркера через агента в `workerIdentityDigest` и показывается в диагностике.
- R1235 active-calls monitor test: `node webui/js/monitor/usage-calls-r1235.test.js` и полный WebUI suite (285/285) — pass; phase/stream/slot class#seq/ctx зафиксированы.
- R1236 structural R506 cleanup: четыре cppbackend production-файла переименованы из `*_rNNN.go` в тематические; `TestR506_NoRoundNamedProdFiles`, `TestR1144`/`TestR1175`/`TestR1174` и полный `internal/cppbackend` (52 с) — pass. R628 закрыт в R1252.
- R1237 bridge parity: `TestR734_BridgeTestSourcesCoverBridgeSources`, `TestR734_BridgeIncludeDirsParity`, `TestR734_BridgeTestsCompileEveryCsrc` — pass; `mtp_helper.cpp` добавлен в compile-only цель тестов.
- R1238 dirty marker: временный git-репозиторий дал clean `ba3e7fd` (`GitDirty=False`) и dirty `ba3e7fd-dirty` (`GitDirty=True`); `check-image-tags.ps1` parser syntax — pass; docs gates — pass. Полная проверка образа не запускалась.
- R1239 load-failure cleanup: `gguf-loading-state-r395.test.js` и полный WebUI suite (285/285) — pass; `markLoadFailed` удаляет локальную loading-строку, watcher снят, ошибка остаётся в toast/log/серверной истории.
- R1240 plan reconciliation: checklist LoadOperation закрыт по R1221–R1239 (terminal/error/progress/requested/applied/applyId); canonical/alias закрыт решением — SessionManager memory-only, R1223 канонизирует входящие ID, заданных legacy-строк для миграции нет. Live-пункты и benchmark остаются открытыми.
- R1241 batched telemetry transport: targeted `TestR1241`, полный `internal/balancer` (382 с) и `internal/api` targeted — pass; `loadedModels[].batchedSessions` доступны в балансере/кластере; R1251 добавил compact badge/tooltip в Monitor.
- R1252 R628 closure: generated `native/adapters/*/build-*` исключены из R628-стража и structure_report; RPC-панель вынесена из settings в `gguf-detail-rpc.js` (settings 1498), layout-хелперы — из models в `gguf-model-layout-helpers.js` (models 1229); baseline не менялся. `go test -tags llama_stub ./tests -run 'TestR628|TestR506|TestR734'`, WebUI 287/287, structure_report (giant=3) — pass. Полный `./...`: `tests` pass; `artifacts` (C++ probe без Go-пакета) и флак sdworker остаются вне R628.
- R1252 images: clean worktree `d1b50f91`, tag `r1252`; собраны balancer/webui/agent/cppworker:gpu (CUDA_ARCH=75;86;120, CUDA 12.8.0); identity-метки проверены, новые файлы/endpoint присутствуют; transfer package `dist/second-stand-r1252/`.
- Полный `go test -tags llama_stub ./...`: пакет `tests` теперь зелёный
  (R1252); R506/R734 закрыты ранее. В полном `./...` остаются несвязанные
  `artifacts` (C++ probe без Go-пакета) и флак
  `cmd/sdworker/TestHF_BundleReturns202AndRegistersModel` (повторный запуск —
  pass). Задача по R628 и batched-UI закрыта в
  [2026-12-28-stand-remnants.ru.md](2026-12-28-stand-remnants.ru.md).
- В образе WebUI `/app/identity.json` уже есть (R486/R715); в архиве он не
  был подключён к `WEBUI_IDENTITY_FILE`, поэтому `services.webui` показывал
  `latest/dev`. Это operational-настройка диагностики, не отсутствие кода.

## 8. Assumptions / constraints

- Live-проверка и benchmark на втором стенде выполняются пользователем:
  со стороны агента стенд недоступен. Это внешний acceptance-шаг, а не
  блокер для локальной реализации; результаты/логи добавляются после прогона.
- Ядро не определяет клиента по тексту/имени проекта (AGENTS P-1/P-2).
  Уникальный `X-Client-ID` должен приходить от адаптера/клиента или
  локального прокси; без него conversation fallback остаётся best-effort.
- Второй стенд/донора не трогать без отдельного решения; live-проверка
  выполнения запросов на первом стенде.
- Существующие изменения других сессий (`docs/README*`,
  `docs/plans/README*`, `native/`, Windows-worker-планы) не стейджить и не
  перезаписывать.
- Не менять BatchedScheduler до появления per-session измерений; текущие
  логи показывают, что batched-путь активен.
