# Разбор второго стенда 2026-12-29: идентичность, слоты, окно и монитор

**Дата:** 2026-12-29  
**Статус:** исследование + исправления R1253 (`bf73da37`), R1254
(`ae4035be`, `d2e57347`), R1255 (`c86a1e51`) и R1256 (prefill chunk cap);
образы `r1256` собраны из clean R1256 (CUDA_ARCH=75;86;120); live-проверка
остаётся за пользователем.
**Вход:** архивы `ollamalegion-diag-be94c1bac6af-20261229-071055.zip`,
`080033.zip`, `095012.zip`, `095046.zip` и скриншоты 09:44 / 10:10 / 10:36.

## 1. Подтверждённые факты из архивов

### 1.1. Окно OpenWebUI 12288 и «ответ обрезан при слоте 16k»

- Запрос `req70bf5aae` (Python/aiohttp, OpenWebUI) на `/api/chat`:
  `requestedNCtx=12288`, слот `chat2` с `ctx=16384`, prompt 11059,
  completion 2329, `done_reason=length`.
- Worker-лог того же запроса:
  `handleChat: clamping n_predict to fit n_ctx ... n_ctx=12288
  new_n_predict=1165 old_n_predict=8192 prompt_tokens=11059`;
  затем R406-повтор без thinking; итог `generated_tokens=2329`
  (1164 reasoning + 1165 ответ), финальный видимый ответ 1165 токенов.
- Вывод: для запроса действует **num_ctx запроса = 12288**, а не
  физический слот 16384. 11059 + 1165 + служебные ≈ 12224 < 12288;
  обрезка на `length` здесь ожидаема. `2329` — сумма двух попыток, а не
  длина финального ответа. Слот 16k — ёмкость, а не автоматическое
  увеличение клиентского окна. Чтобы получить больше, OpenWebUI должен
  прислать `num_ctx=16384` (или меньше промпт/история).
- Дополнительно: `req09b1ba7a` (OpenWebUI) получил `client_context canceled`
  через ~198 с; `req12799e14` жил 20 мин. Это не потеря серверного ответа:
  в трейсах есть `stage_final` и `client_context`/`client_cancel`.

### 1.2. Слоты 4, но одновременно 3 и ожидание агентского 32k

- `slotPlan` Qwen4: `agent1 98304`, `agent2 98304`, `chat1 16384`,
  `chat2 16384` (всего 4 слота).
- В 07:23:02 в логе: `заняты все слоты ... (4/4)`, а запрос
  `conv:9510acce...` (32k, ollama-js, tools) имеет `need=98304`;
  после освобождения chat-слота он всё равно ждёт agent-слот.
  Один из таких запросов (`req48bb03e0`) получил слот только к 07:23:47,
  `first_byte_ms=44129`, `stage_final=done`, status 200.
- Вывод: это не «4 слота не работают», а **классовая ёмкость**:
  2 agent + 2 chat. Три agent-классовых запроса (2 Cline + 32k
  tool-agent) + один chat не могут идти все одновременно; третий
  agent ждёт agent-слот. Если нужен 3-й agent-класс, надо менять
  `slotPlan` (3 agent + 1 chat) или уменьшать окно/need.
- `R406`-повтор `req09b1ba7a` упал с
  `all compatible slots busy and context cancelled` уже после
  `client_context canceled`; это следствие отмены клиентом, а не причина
  отсутствия ответа.

### 1.3. MoE/MTP и physical context

- Worker: Qwen4 `contextSize=393216`, `contextPerSeq=98304`,
  `parallel=4`, `slotPlan.total_ctx=229376`.
- Причина не MoE/MTP: `NormalizeSlotPlanLoadOptsR1101` выделяет
  `max_slot_ctx * slots` (98304 * 4 = 393216), потому что llama.cpp
  ограничивает `n_ctx_seq` делением n_ctx на n_seq_max и для
  неоднородного slotPlan нужен максимальный слот на каждой seq.
  `slotPlan.total_ctx=229376` остаётся логическим бюджетом admission.
  Это осознанная плата за разные окна; не баг контекста модели.
- `loadCapabilities`: `moe=true`, `moeCache=true`, `nCpuMoe=true`,
  `mtpModel=true`, `mtpFeature=true`, `mtp=true`, но `mode=shadow`;
  `flags.effective.operator_load_shadow=true`; `operatorLoad`
  (`moeCacheMib=0`, `nCpuMoe=3`) не применён. MTP/MoE-кэш в этом
  прогоне **не активны**, поэтому и не могут быть причиной 393216.
  Для реального MTP-бенчмарка нужен `CPPWORKER_OPERATOR_LOAD_SHADOW=false`
  (осознанное решение оператора) и проверка MTP/reasoning.

### 1.4. JSON Schema `read_files.start_line`

- В 07:10:10 worker: `tool args invalid, retrying generation once ...`
  `tool args still invalid — explicit error`; балансер получил
  `upstream done-chunk carries error ... start_line: не соответствует
  ни одной ветке anyOf`.
- Хэш нарушения `107 B sha256=93b5d570feb8` совпадает ровно с одной
  строкой `read_files: arguments.files[0].start_line: не соответствует
  ни одной ветке anyOf`.
- Cline advertises optional `start_line`/`end_line` как integer/null
  (`anyOf`), но в рантайме Cline использует `z.coerce.number()`
  и принимает числовые строки. Наш `coerceToolCallsToSchema` приводит
  только верхний уровень; вложенное поле `files[0].start_line` остаётся
  строкой и `toolCallViolationsR1067` отвергает вызов до клиента.
- Вывод (гипотеза, воспроизводимая тестом): модель отдала числовую
  строку в `start_line` (например `"1"`); это регрессия серверного
  coercion/validator для вложенных `anyOf`, а не обязательный отказ.
  Нужно детерминированно приводить числовые строки по типам вложенной
  схемы и проверять это тестом; для нечисловых строк явная ошибка
  остаётся.

### 1.5. Плашка `node` с пустыми параметрами

- `recordRecentClient` вызывается для **любого** HTTP-запроса, включая
  `GET /api/tags|/api/ps|/api/version`; модель в таком запросе пустая.
- `ui-renderer` R1108 создаёт synthetic session для каждого recentClient
  без сессии. Поэтому служебный клиент (в скрине — `node`, 4 запроса,
  `--`) появляется рядом с реальным `ai-sdk` клиентом.
- В архиве 07:10 такой записи уже нет (TTL 60 с), есть только ai-sdk;
  в 08:00 — ai-sdk, ollama-js, Python, deepseek-harness.
- Вывод: это не идентичность запроса и не дубль сессии, а служебный
  probe-клиент без модели. Нужно не создавать клиентскую плитку для
  recentClient без модели (или не учитывать non-inference запросы в
  клиентской топологии).

### 1.6. Монитор: RPS/обработка/активные вызовы

- `queue_stats` в архивах не содержит `processing_count`; монитор берёт
  `queueStats.processing_count || 0` → «ОБРАБОТКА» всегда 0, хотя
  `cluster.activeRequests` = 1/2.
- `cluster.rps` = 0.0167/0.0333; монитор форматирует `toFixed(1)` →
  `0.0`. Тот же вопрос к `statRate` при низком темпе/длинном стриме.
- `activeRequestList` в архиве 07:10 содержит 1 активный запрос; код
  `usage-calls.js` читает именно его, и существующий R1123-тест проверяет
  `activeCallsCount=1`. Воспроизвести «панель показывает 0 при
  activeRequestList=1» по архиву не удалось: серверная сторона поле
  отдаёт. Если на стенде всё ещё 0, проверить версию WebUI и кэш
  `usage-calls.js`/`monitor.html`; это не подтверждённый серверный дефект.
  Отдельно `ОБРАБОТКА` действительно была 0 из-за отсутствующего
  `processing_count` — исправлено.

## 2. План исправлений

- [x] R1253: вложенное приведение аргументов tool-call по JSON Schema
      (числовые строки → integer/number, булевы) с сохранением явной
      ошибки для нечисловых значений; тест на `read_files.start_line`.
      Реализовано: `tool_args_nested_r1253.go`, тесты `TestR1253_*`.
- [x] R1253: монитор — `statProcessing` из unified active (при отсутствии
      `processing_count`), формат RPS с двумя знаками для малых значений.
      Реализовано в `webui/js/monitor/ui-renderer.js`;
      `ui-renderer-smoke.test.js` проверяет 1 при active=1 и 0.03 для
      0.033333.
- [x] R1253: не синтезировать плитку клиента для recentClient без модели
      (служебные `/api/tags` probes); тест.
      Реализовано в `ui-renderer.js`; smoke-тест `node` больше не попадает
      в `topoSessions`, клиент с моделью остаётся.
- [x] R1253: в truncation event/уведомление добавить `requested_n_ctx`,
      чтобы оператор видел, что 12288 — клиентское окно, а слот 16k не
      является эффективным окном. Реализовано; тест
      `TestR1253_TruncationMessageNamesRequestedNCtx`.
- [x] R1253: проверить/зафиксировать в отчёте, что R406-повтор после
      отмены клиента и slotPlan-классы не являются потерянными ответами.
      Архив: `req09b1ba7a` — client_context canceled до R406-повтора;
      `req48bb03e0` — 200/`stage_final=done` после ожидания agent-слота;
      три agent-классовых запроса не могут идти одновременно при плане
      2 agent + 2 chat.
- [x] Решение пользователя 2026-12-29: slotPlan задаётся в WebUI и не
      меняется агентом; настройки OpenWebUI не трогать; при окне выше
      возможного клиент получает ошибку/предложение, а не правку клиента.
      MTP/MoE operatorLoad остаётся операторским решением после отдельного
      benchmark; в R1253 не включал.
- [x] Тесты: Go tool-schema, monitor JS, docs/CHANGELOG.
      `cmd/cppworker` полный — pass; `internal/balancer` полный — pass;
      WebUI 287/287; targeted R1253 — pass.

## 3. Что не является ошибкой (по фактам)

- 16k-слот — ёмкость, а не принудительное окно: запрос с `num_ctx=12288`
  идёт в chat-слот 16k, но worker работает с эффективным окном 12288 и режет
  `n_predict` до остатка окна; 2329 — сумма thinking и retry. Слот при этом
  используется; «не используется» было неточной формулировкой. Настройки
  OpenWebUI не меняются; если пользователь заявит окно выше возможного,
  он получает ошибку/предложение (политика R858/413), а не тихую правку его
  настроек.
- 4 слота = 2 agent + 2 chat; третий agent-классовый запрос (32k) ждёт
  agent-слот, даже если chat-слот свободен.
- contextSize 393216 — не MoE/MTP, а max(98304) × 4 из-за неоднородного
  slotPlan; MTP/MoE operatorLoad в этом архиве вообще shadow.

## 4. Решения пользователя (2026-12-29)

- slotPlan — настройка WebUI; агент его не меняет и не предлагает
  переписывать под сценарий.
- OpenWebUI — настройки клиента; агент их не меняет. Запрос с окном меньше
  слота идёт в слот со своим эффективным окном; окно выше возможного
  должно давать ошибку с числами и предложением.
- MTP/MoE — операторский feature gate. В R1253 не включал; выбранный shadow
  не является причиной contextSize 393216. Включать только после отдельного
  benchmark с `CPPWORKER_OPERATOR_LOAD_SHADOW=false` и проверкой цены/выгоды.
- Сборка R1253 выполнена с тегом `r1253`, CUDA_ARCH=75;86;120, CUDA 12.8.0,
  clean commit `a4891e12`; ID/metadata и инструкции — в
  `dist/second-stand-r1253/README-transfer.ru.md`; перенос и экспорт выполняет
  пользователь.

### 4.1. Что даёт MTP/MoE и какие ограничения

- **MTP** (draft-MTP) — speculative decoding: модель с nextn-слоем
  предсказывает несколько токенов, target-модель проверяет их одним батчем.
  Потенциальный выигрыш — decode tokens/s; prefill не ускоряет. Нужен
  `mtpModel`+`enableMTP`, для slotPlan/parallel — `CPPWORKER_ENABLE_MTP_PARALLEL`
  (в R1189 default on, явный opt-out); при активной reasoning-сессии MTP
  обходится (R1193). Резерв draft-памяти — 256 MiB/слот. В R1253 не включался.
- **MoE cache** (`moeCacheMib`) — GPU-кэш экспертов: может ускорить
  MoE-модель, но занимает VRAM; `moeCacheMib=0` — выключен.
- **nCpuMoe** — сколько первых слоёв держать эксперты на CPU: снижает
  VRAM-давление, но добавляет CPU/RAM и обычно замедляет decode. Это
  осознанный обмен, не автоматическое ускорение.
- Ограничения: `operatorLoadShadow=false` — обязательное условие применения;
  при `shadow` поля валидируются, но не применяются. MTP/MoE не меняют
  `slotPlan` и не увеличивают `num_ctx`; `contextSize 393216` — отдельная
  цена неоднородного slotPlan (max×slots).

## 5. R1254 — сохранение MoE/MTP и VRAM при выгрузке (2026-12-29)

### 5.1. Доказательства из `worker-071055/logs.txt`

- `06:42:41` модель загружена с `ctxSize=589824`, `batchSize=1024`,
  `flashAttnType=1`.
- `06:46:43.689` `operator feature gates updated via API enableMTP=true
  enableMoECache=true enableNCPUMoe=true operatorLoadShadow=true`.
- `06:46:43` `BatchedScheduler: ctx done, stopping`; `06:46:47`
  `model unloaded`; `06:49:16` `model loaded ... batchSize=512
  ctxSize=128000 flashAttnType=2`; `06:49:16.902` `reload with new
  defaults context_size=128000`.
- `06:49:59` unload; `06:50:16` снова `ctxSize=589824 batchSize=1024
  flashAttnType=1`.

Причина: WebUI `saveBackendOptions` шлёт все default-поля; обработчик
`applyInt/applyBool/...` добавляет их в `applied[]` независимо от
изменения; `hasReloadedDefaults(applied)` запускает
`reloadAllLoadedWithDefaults()`, который берёт `Default*` вместо
фактических параметров загруженной модели.

### 5.2. Выгрузка и VRAM — что показал архив

- `07:00:09.556` force-unload, отменена 1 генерация.
- `07:00:19.559` `UnloadModel: BatchedScheduler.Run() did not return within
  10s, force-detaching active_sessions=[1]`.
- `07:00:50.197` `R902 ... source=local vram_free_mb=14612` — память
  реально ещё занята.
- `07:01:19.264` `BatchedScheduler: ctx done, stopping`; `07:01:20.675`
  `model unloaded`.
- `07:04:16.878` `vram_free_mb=42345` (как до загрузки в `06:46:48`).

То есть в этом случае **не постоянная утечка и не ошибка счётчика**:
текущий batched decode не прерывается до конца чанка, `unload` ждёт
`inst.mu`/`FreeModel`, и 70 секунд VRAM действительно занята. Нефorcированный
unload при активном запросе штатно возвращает 409 и память не освобождает.

Найденные и исправленные баги этой зоны:
- `UnloadModel` не был сериализован с load single-flight: после удаления
  записи новая загрузка могла начаться до `FreeModel` → двойная аллокация.
  R1254: публичный `UnloadModel` берёт `loadSingleFlight`; внутренний
  post-load unload в `loadModelWithOptsAttempt` больше не берёт lock дважды.
- `BatchedScheduler.tick/Run` не проверяли отменённый context в начале:
  после force-detach возможен лишний tick по снимаемому handle. R1254:
  проверка `ctx.Err()` до работы и в ticker-ветке.
- Ошибка/отмена загрузки не обновляла снимок `gpuDevices`; частично
  освобождённая VRAM учитывалась следующей memfit-оценкой как занятая.
  R1254: refresh в failure path.
- Запись модели удалялась из реестра до `FreeModel`: `/api/models` показывал
  «модели нет», пока VRAM ещё занята. R1254: запись остаётся до конца
  освобождения, получает `StateUnloading`, новые запросы отклоняются
  (`getModelInstance`), `/api/models` и `ModelState` честно показывают
  `unloading`. Shutdown не делает повторный `FreeModel` для unloading-записи.
- Отдельно: `cppworker /api/gpu` — снимок `b.gpuDevices` (обновляется на
  load/unload), а локальный NVML видит память всех процессов. Если локальный
  NVML недоступен, агент использует снимок; это не ошибка unload, но может
  давать задержку/фон других процессов.

### 5.3. Статус R1254

- [x] Feature-gate-only PUT не требует reload, если default-поля не
  изменились; `reload_needed` в ответе. Тесты
  `TestR1254_FeatureGateSaveDoesNotReloadUnchangedDefaults`,
  `TestR1254_ChangedDefaultStillRequiresReload`.
- [x] Сериализация unload с load single-flight; тест
  `TestR1254_UnloadSerializedWithLoad`.
- [x] Отменённый context не запускает `tick`; тест
  `TestR1254_BatchedTickHonorsCanceledContext`.
- [x] Refresh `gpuDevices` после неуспешной загрузки.
- [x] `StateUnloading` и запись в реестре до `FreeModel`; тест
  `TestR1254_UnloadingStateVisible`.
- [x] Полные `cmd/cppworker` и `internal/cppbackend` — pass (повтор после
  StateUnloading).
- [x] Сборка r1254 (75;86;120) выполнена из clean commit `d2e57347`;
  `cppworker:gpu-r1254` содержит CUDA_ARCH=75;86;120; пакет
  `dist/second-stand-r1254/`; экспорт tar — пользователь.

## 6. R1255 — остаточные дефекты unloading (продолжение)

- [x] Lock-free снимки `/api/models` не читают scheduler/handle, пока модель
  в `StateUnloading`: `fillModelInfoBatchedSessionsR1218` и
  `fillModelInfoMTPStatsR1154` проверяют `inst.unloading`.
- [x] `load`/`reload`/повторный `unload` во время unloading получают
  структурированный 409 `model_unloading` с `retryAfterMs` и подсказкой,
  а не 404/422 или попытку влезть в чужой `FreeModel`.
- [x] `GetGPUDevices`/`GetGPUMetrics` копируют `b.gpuDevices` под `b.mu.RLock`
  — refresh после load/unload пишет тот же срез.
- [x] Тесты `TestR1255_HandleUnloadModel_WhileUnloading_409`,
  `TestR1255_HandleReloadModel_WhileUnloading_409`, `TestR1254_UnloadingStateVisible`.
- [x] Сборка r1255 (75;86;120) и пакет переноса: образы из clean `c86a1e51`,
  `dist/second-stand-r1255/`; экспорт tar — пользователь.

### 6.1. `stale` GPU-снимок: что проверено

`/api/gpu` отдаёт снимок `b.gpuDevices`; после load/unload и теперь после
неуспешной загрузки он обновляется. `R902`/`MemfitBudget` читают этот снимок;
в архиве `07:00:50 vram_free_mb=14612` был физически верным (модель ещё не
освобождена), а `07:04:16 vram_free_mb=42345` — вернувшимся. Локальный NVML
агента (если доступен) видит память всех процессов и перекрывает снимок.
Если локального NVML нет, снимок может отставать от изменений *других*
процессов; это ограничение fallback-источника, а не ошибочный учёт unload.
Live-refresh по HTTP не добавлял: CUDA-вызов в `/api/gpu` мог бы блокировать
опрос агента во время инференса.

## 7. R1256 — ограничение prefill-чанка для быстрого force-unload

- R909 резал prefill по `n_batch` (в архиве 1024), но `BatchedDecode` на
  одном таком чанке — это один `llama_process`; force-unload ждёт его
  завершения. R1254 уже убрал повторные тики после отмены, но один длинный
  чанк оставался.
- R1256: `BatchedScheduler` дополнительно ограничивает prefill до
  `CPPWORKER_BATCHED_PREFILL_CHUNK` токенов на tick (default **128**).
  - `0`/`off` снимает cap и возвращает прежний `n_batch` (для throughput).
  - generation-сессии по-прежнему получают 1 токен первыми; prefill-бюджет
    распределяется между активными prefill-сессиями.
  - отмена между чанками проверяется до и после `BatchedDecode`; текущий
    чанк ограничен 128 токенами, а не 1024.
- Тесты: `TestR1256PlanPrefillCapLimitsTick`,
  `TestR1256PlanPrefillCapGenerationFirst`,
  `TestR1256SchedulerPrefillChunkDefaultsAndOverride`,
  `TestR1256PrefillChunkEnv` + прежние R909/R1254/R1255.
- [x] Сборка r1256 (75;86;120) из clean `7af19fe6`; пакет
  `dist/second-stand-r1256/`; экспорт tar — пользователь.
- [x] `CPPWORKER_BATCHED_PREFILL_CHUNK` внесён в `.env.example`,
  `feature-switches.ru/.md`, `env-vars.ru/.md`; иначе R499/R387-сторожа
  закономерно требовали документацию.

