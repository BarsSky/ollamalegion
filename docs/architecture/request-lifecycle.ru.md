# Жизненный цикл запроса: нормативная схема (R417)

**Статус:** действующая схема. Любая правка пути запроса/ответа обязана обновить этот
файл в том же коммите (см. §14).

**Зачем этот документ.** Серия правок «по месту» (R394–R401) лечила симптомы, но не
фиксировала контракт: где считается окно контекста, кто и когда его меняет, какие
поля и в каком порядке уходят клиенту, где именно принимается решение о завершении.
Из-за этого один и тот же класс дефекта всплывал на другом маршруте (native
`/api/chat` починен в R394, а OpenAI-стрим продолжал врать про `finish_reason`).
Здесь зафиксированы **все** маршруты, их ответы и точки решений, с привязкой к коду.

**Как читать.** §0 — инварианты (нарушение = дефект). §1 — единицы измерений
(главный источник путаницы). §4–§9 — конвейер по стадиям. §10 — реестр ошибок.
§11 — таблица «симптом → где смотреть». §12 — карта кода.

**Второй документ:** `request-lifecycle-guide.ru.md` — то же для человека, с Mermaid/UML
диаграммами. Интерактивная версия — WebUI → Настройки → Справка → «Схема работы».

---

## 0. Инварианты

| # | Инвариант | Где закреплён |
|---|---|---|
| I1 | **Ровно один терминатор** на ответ: native `done:true`-чанк, OpenAI `choices[0].finish_reason` + `[DONE]`, не-stream — финальный JSON. Дублирование терминатора запрещено. | `cmd/cppworker/handlers_chat.go` (`writeChatStreamResponse`), `handlers_openai.go` (`writeOpenAIChatStream`), `internal/balancer/llamacpp_transport.go` (`stripNativeDoneContent`) |
| I2 | **Окно клиента — на последовательность (слот).** Суммарное окно модели = окно слота × число слотов (`parallel`). Клиентский `num_ctx` сравнивается с окном слота. | `internal/balancer/preflight_nctx.go` (`perClientToTotal`), `internal/cppbackend` (`resolveNParallel`, `ContextPerSlot`) |
| I3 | **Потолок клиента** = `min(GGUF_max, max(contextLengthMax, contextLength), env_потолок)`. Если `contextLengthMax` не задан (0) — профиль не ограничивает (R68); заявленное окно не режется устаревшим максимумом (R400). | `internal/balancer/preflight_helper.go` (`resolvePhysicalMaxContext`, `profileCapCtx`), `nctx_reload_handlers.go` (`resolveModelMaxContext`) |
| I4 | **Политика окна:** холодный запрос грузит модель под окно запроса; простаивающая копия растёт до окна запроса, если физика позволяет; занятая копия — не растёт (клиент получает 503 с числами); **вниз окно никогда не растёт** ради меньшего запроса. | `internal/balancer/preflight_nctx.go` (ветки (3)–(5)), `nctx_reload.go` (`RunPreflight`), `internal/balancer/stream_growth.go` |
| I5 | **usage честный:** `eval_count`/`completion_tokens` включают все сгенерированные токены, включая размышления; `prompt_eval_count`/`prompt_tokens` — весь промпт запроса. | `cmd/cppworker/handlers_chat.go`, `handlers_openai.go` (`buildUsage`, `emitOpenAIUsageChunkSafe`) — исправлено в R402 |
| I6 | **Причина завершения честная:** упор в бюджет вывода или незакрытый блок размышлений даёт `length`/`finish_reason=length`, а не `stop`. Считается токенизатором по сырому выводу, **не** числом callback'ов. | `handlers_chat.go` (`toolsBudgetExhaustedR394`), `handlers_openai.go` (R402), `handlers_generate.go` (R402) |
| I7 | **Отказ всегда с числами и кодом:** `requested/loaded/ceiling/limited_by` + машиночитаемый `error`. Без «попробуйте позже» без причины. | `nctx_reload.go` (`makeRejectPlan`), `preflight_nctx.go` (`makeWindowTooBigReject`), `internal/balancer/nctx_ceiling_source.go` |
| I8 | **Флаг `primary` не действует** (R401): ни рост, ни подмена `num_ctx`, ни AutoTune по нему не решаются. | `internal/balancer/primary_model_policy.go` (`isPrimaryModel` → false) |

---

## 1. Единицы: окно «на слот» и суммарное

Главный источник ошибок в отчётах клиентов — смешение двух чисел.

| Величина | Смысл | Кто задаёт | Где используется |
|---|---|---|---|
| `num_ctx` / `options.num_ctx` (клиент) | окно **одной** последовательности | клиент | `ResolveNumCtx`, preflight |
| `contextLength` профиля | заявленное окно модели (для загрузки) | оператор | `applyProfileLoadParams`, `declaredWindowTotal` |
| `contextPerSeq` | окно слота при загрузке | загрузка | `model_management.go`, cppworker `loadWithParams` |
| `contextSize` (суммарное) | `contextPerSeq × slots` | cppworker | `/api/models`, `/api/show` (поле `context_size_total`) |
| `parallel` / `num_parallel` | число слотов | профиль / `CPPWORKER_N_PARALLEL` (по умолчанию **1**, R403) | загрузка, preflight |
| GGUF training context | максимум модели (суммарно) | GGUF-заголовок | потолок |
| `LB_NCTX_RELOAD_MAX_N_CTX` | защитный потолок АВТО-роста | env | `effectiveAutoReloadCeiling` |

Практическое следствие: при `parallel=2` и training-context 131072 **один** клиент
может получить максимум 65536 на слот; чтобы одна сессия (Cline) получила все
131072, модель должна быть загружена с `parallel=1`. Это не дефект балансера, а
следствие политики слотов; §10 объясняет, что видит клиент.

---

## 2. Входные точки (клиентские маршруты)

| Маршрут | Протокол ответа | Первый байт/финал | Терминатор |
|---|---|---|---|
| `POST /api/chat` | Ollama NDJSON | стрим `message.content`/`message.thinking` | `done:true` + `done_reason` |
| `POST /api/generate` | Ollama NDJSON | `response` | `done:true` + `done_reason`, `context[]` |
| `POST /v1/chat/completions` | OpenAI SSE / JSON | `data: {...delta...}` | `finish_reason` → `data: [DONE]` |
| `POST /v1/completions` | OpenAI SSE / JSON | `text` | `finish_reason` → `[DONE]` |
| `POST /v1/messages` | Anthropic SSE/JSON | `content_block_delta` | `message_stop` (трансляция в Anthropic) |
| `POST /api/embeddings`, `/v1/embeddings` | JSON | — | один JSON |
| `POST /api/show`, `/api/tags`, `/api/ps` | JSON | — | один JSON |
| `/api/image/*` | JSON/SSE | — | imageworker |

Балансер проксирует маршрут по пути; native-пути сохраняют формат клиента
(`internal/api/api_v1_forward*.go`, `internal/balancer/llamacpp_transport.go`).
Анthropic-маршрут переводится в OpenAI внутри (`internal/balancer/anthropic_api.go`) и обратно.

---

## 3. Стадия A — вход и допуск (балансер)

1. **Разбор запроса** `extractRequestMeta` (`internal/balancer/preflight_helper.go`):
   модель, `num_ctx`/`contextPerSeq`, `num_predict`/`max_tokens`, tools, картинки,
   оценка промпта. Результат — `RequestMeta`.
2. **Выбор бэкенда** (`internal/balancer/admission_queue.go`, `internal/balancer/unified_queue.go`,
   `a`-селекторы): модель/тип/метки/роль донора, свободные слоты, очередь допуска.
3. **Занятость**: если слотов нет — запрос ждёт в **очереди допуска**
   (`LB_ADMISSION_WAIT_SEC`, default 300 c; FIFO по сессиям), либо получает 503
   с `X-Queue-*`.
4. **Нет ни одного подходящего бэкенда** (все offline/disabled/доноры) — запрос
   ждёт в **отдельной очереди ожидания бэкенда** (`LB_BACKEND_WAIT_SEC`,
   default 120 c; FIFO по модели, R403). Это не то же самое, что очередь слота:
   там бэкенд уже выбран, здесь его ещё нет. После таймаута — 503 `no_backend`
   с `Retry-After`, `X-Backend-Queue-Position`, `X-Backend-Queue-Wait-Ms`.
   Тумблер «не использовать бэкенд» (R250) действует и на llama.cpp-пути
   (R403.1/R403.2): выключенный узел не выбирается ни обработчиками роутера, ни
   выбором «копии под окно», ни live-пробой R303, и запрос встаёт в эту очередь.
   В смешанном режиме (`mode=standard`) тот же смысл выполняет единая
   admission-очередь (`internal/balancer/unified_queue.go`): она ждёт «любой бэкенд + слот» с
   бюджетом `max(LB_ADMISSION_WAIT_SEC, LB_AUTO_LOAD_WAIT_SEC)`; отдельная
   очередь R403 применяется на llama.cpp-router пути (engine-locked) и в его
   обработчиках.
5. **preflight** (§5) — до проксирования: может отказать (413/503), перезагрузить
   модель (202/асинхронно) или пропустить как есть.

**Границы:** балансер не считает токены модели; он принимает решение по окну и
памяти, но фактическую генерацию и честные счётчики даёт cppworker.

### 3.1 In-flight наблюдаемость (R1108)

R1108 убрал три независимых представления об активности (`recentClients` с TTL 60 с,
`SessionManager.HasActiveStream` только для SSE и метрики агента) и ввёл один реестр
живых inference-запросов в `internal/balancer/inflight.go`:

- запись создаётся в `serveHTTP` для каждого inference-запроса до выбора бэкенда
  (stream и non-stream) и снимается в `defer`; `SetStageR477` обновляет её `phase`;
- `sessionID`, chat identity, `clientKey` и модель дописываются по мере разрешения;
  пока запись есть в реестре, `SessionManager.cleanup` не удаляет сессию по idle TTL;
- `recentClients`, `/api/v1/sessions` (`activeRequests`/`activeStreams`/`phase`) и
  `/api/v1/cluster` (`activeRequestList`) читают один и тот же снимок;
- `/api/v1/sessions` дополнительно отдаёт chat identity, поэтому монитор показывает
  несколько чатов одного клиента, а non-stream запрос — как активный, а не idle;
- shutdown дожидается не только SSE (`activeStreams.Wait`), но и всех in-flight
  записей; в лог пишутся реальные `active_requests_remaining`/`active_streams_remaining`;
- `/api/v1/ping` и `/api/v1/health` при отказе probe лока логируют `lock_stuck`,
  длительность ожидания и число in-flight запросов.

Следствие для диагностики: `activeRequests` и `totalRequests` не должны расходиться
из-за разных путей. `totalRequests` инкрементируется в общем `defer` после успешного
inference-ответа (кроме read-only/mgmt endpoint), а не только в generic-прокси.

### 3.2 Режимы владения копией (R1109)

- Владение — это не всегда один чат. Режим определяется plan-ом:
  `exclusive` — один слот/класс без mixed `slotPlan`; `shared` — смешанный
  `slotPlan` с несколькими слотами/классами. Legacy `parallel>1` без плана
  остаётся exclusive для совместимости R910.
- В `exclusive` chat-владелец получает R910-права только при живом lease:
  shape, owner-window, owner-reasoning, защита от reclaim.
- В `shared` `Chat*` — это `loadInitiator` (наблюдаемость), а не владелец.
  `configAuthority=operator`: окно/shape/reasoning/перезагрузку задаёт
  pinned/default-профиль, а не клиентский чат. Клиентский preflight не может
  перезагрузить shared-копию; `assign owner` для неё запрещён.
- Ручной `apply/reload`/ручная load-операция снимает старого chat-владельца:
  операторская конфигурация не наследует владение от предыдущего запроса.
- Cold-load R659/R876b пишет `loadInitiator` только после подтверждённой
  загрузки: `200` — сразу, `202` — после фактического `state=loaded`. До
  подтверждения initiator не записывается, поэтому провалившаяся асинхронная
  загрузка не оставляет ghost-владельца.
- Монитор/API отдают `ownershipMode`, `configAuthority`, `loadInitiatorChat*`;
  в shared-режиме показывается «общая копия», а не бейдж одного чата.

R900 при request-origin auto-load больше не фиксирует GPU-слои partial-плана,
если оператор/запрос их не задали и нет RPC/доноров: воркер получает AUTO и
выбирает фактическую раскладку по живому memfit. При RPC/донорах R900-план
слоёв сохраняется.

---

## 4. Стадия B — где модель и в каком состоянии

- `backendStatus`/`models` — поллер `/api/models` (30 c) + push-факты загрузки.
- Для каждой копии известны: `contextSize` (суммарное), `contextPerSeq`, `parallel`,
  `kvCacheType`, `reasoning`, `feasibleMaxContext`, `ggufMaxContext`, `loadedAt`.
- «Свободная копия» = `activeQueries == 0` и нет активных стримов по модели
  (`growthBlockersR288`, `beginClientStreamR271`).
- Источники окна: `loadedWindowNCtx` (метрики + координатор), `nctxReload.LastKnownNCtx`
  (живёт на бэкенд, для per-model решений не используется — R398.1).

---

## 5. Стадия C — решение об окне (сердце схемы)

Порядок проверок в `preflightNCtxReloadIfNeeded`
(`internal/balancer/nctx_reload_handlers.go`) и `RunPreflight`
(`internal/balancer/nctx_reload.go`):

```
(0) модель отсутствует на бэкенде            → 404 + available_models (R119)
(1) primary                                   → ОТКЛЮЧЁН (R401)
(2) клиент не сообщил окно:
      окно выведено из промпта (R253/R294)    → кандидат на рост
      иначе                                   → NoOp
(3) модель не загружена                       → NoOp: cppworker грузит по окну запроса
(4) окно слота >= запроса                     → NoOp (вниз не перезагружаем)
(5) нужен рост:
      target_total = per_seq × slots
      target_total > physical_ceiling         → 413 (числа + причина)
      target_total > effective_ceiling        → 413 (env/profile, limited_by)
      иначе                                   → async reload (202/503), клиент ждёт/повторяет
```

**Формулы потолков** (единая точка — `preflight_helper.go`):

```
profile_cap       = contextLengthMax, но не ниже contextLength (R400); 0 = профиль не ограничивает
env_cap           = LB_NCTX_RELOAD_MAX_N_CTX (0 = без ограничения)
physical_ceiling  = min( GGUF_max, max(profile_cap, env_cap) )
effective_ceiling = max(env_cap, declared_window)          // для авто-роста (R255/R267)
client_cap        = min( physical_ceiling, effective_ceiling )
```

**Решения по росту окна:**

| Ситуация | Действие | Что видит клиент |
|---|---|---|
| модель не загружена | загрузка под окно запроса (auto-load) | ожидание/202, затем 200 |
| загружена, окно слота < запроса, копия свободна, физика позволяет | async reload до окна запроса | 503 + Retry-After с числами; повтор → 200 |
| загружена, окно слота < запроса, есть активный стрим | рост отложен | обслуживание в текущем окне или 503 с числами |
| загружена, окно слота >= запроса | без перезагрузки | 200 |
| физика не позволяет | отказ 413 (`n_ctx_infeasible` / `prompt_exceeds_context`) | числа: requested/loaded/ceiling/limited_by |
| слотов нет | очередь/503 | `X-Queue-*`/Retry-After |

Коды отказа — §10. Сообщение обязано содержать числа и код (I7), а не общий совет.

---

## 6. Стадия D — загрузка/перезагрузка

- **Холодная загрузка**: `ensureModelLoadedOnBackend` → `loadWithParams`
  (`internal/balancer/model_management.go`): профиль заполняет только недостающие поля
  (R397), окно запроса имеет приоритет.
- **Перезагрузка по окну**: `nctxReload` координатор; `reloadDedup` не даёт запустить
  вторую; тело reload собирается из хинтов профиля (`reloadHintsFor`): kvCacheType,
  parallel, reasoning, gpuLayers, useMmap, override-тензоры.
- **Асинхронность**: `LB_NCTX_RELOAD_ASYNC` → 202/503 + `progressUrl`; клиент либо
  ждёт внутри балансера (`LB_AUTO_LOAD_WAIT_SEC`), либо повторяет.
- **Гейты**: memfit (`internal/cppbackend/memfit_adapter.go`, `internal/memfit`),
  R297 `WindowFeasibility` (до разрушительного unload), R383 layout heal, R380/R382.
- **Отказ не имеет права оставить стенд без модели** (R297): проверка до unload.
- **AutoTune reload (R412).** Unload в `ApplyAutoTunePlan` обязан нести токен ЭТОГО
  бэкенда. До R412 в `ModelManager.executeLlamaCppUnload` третьим аргументом уходило
  имя модели вместо `backendID`: `workerAdminToken()` не находил бэкенд, заголовок
  `X-API-Token` не ставился, воркер отвечал `401 invalid or missing API token`, и
  `kv_cache q4_0 → f16` не применялся, повторяясь на каждом запросе. «Занято» (409)
  и «сломано» (401) различаются: первое откладывается с backoff
  (`internal/balancer/autotune_defer.go`), второе — ошибка конфигурации.
- **AutoTune не перезагружает модель без причины (R416/R416b/R416c/R416d).**
  Анализ строит «оптимальный» KV-cache по свободной VRAM, поэтому после каждой
  перезагрузки получалось обратное состояние: `q8_0 → q4_0 → q8_0 …`, unload+load
  на каждом запросе. Теперь: (R416) явный `kvCacheType` профиля не оспаривается,
  а тип KV меняется не чаще раза в 30 мин на пару backend+model; (R416b)
  `layers=-1` не цель reload, если модель уже полностью на GPU; (R416c)
  рекомендация по окну не строится при неизвестном фактическом `n_ctx` (0 в
  метриках); (R416d) план, в котором после гардов остался только «сохранённый»
  `ContextSize` (== текущему окну), не применяется. Код:
  `internal/balancer/autotune_kv_guard.go`.
- **KV-cache автоматически не меняется (R419).** По умолчанию
  `LB_AUTOTUNE_KV_MODE=recommend`: AutoTune только рекомендует тип KV (панель,
  `POST /api/v1/admin/autotune/{id}/apply` — вручную), а автоматический reload
  ради KV не выполняется. `auto` возвращает прежнее поведение (с профилем и
  гистерезисом R416). Причина: смена KV — выбор качества, а «свободная VRAM»
  меняется после каждой перезагрузки и делает рекомендацию самопротиворечивой.
  Код: `internal/balancer/autotune_kv_mode.go`.

---

## 7. Стадия E — генерация и состав ответа (cppworker)

1. `handleChat`/`handleV1ChatCompletions` → `bridge.GenerateStream*`.
2. Стрим-парсер `FinalizeForStream`/`rsParser` делит вывод на `thinking` и `content`,
   отслеживает незакрытый блок размышлений (`Unclosed`) и длину (`ReasoningChars`).
3. Инструменты: буферизация, `parseToolCallsFromOutput`, удержание маркеров
   (`toolsStreamHoldback`), терминальный чанк `tool_calls`.
3a. **Структурный разбор ответа (R867, 2026-12-09).** Границы
   `reasoning_content` / `content` / `tool_calls` на tools-пути задаёт
   **chat-шаблон модели**, а не наш текстовый парсер. Мост создаёт
   `common_chat_session` (auto-parser llama.cpp), воркер кормит его фрагментами текста и
   получает готовые каналы: `content` уходит клиенту **сразу** (удержания и
   `contentSealed` на этом пути не включаются), `reasoning_content` — в
   `message.thinking` (только при `think:true`, R470), `tool_calls` — структурой
   в терминальном чанке. Удержание/запечатывание (R414/R482/R827) осталось
   **фолбэком**: нет шаблона, шаблон не описывает вызовы
   (`supports_tool_calls=false`), не описывает блок размышлений при включённых
   размышлениях, либо generation prompt сессии не совпал с хвостом реального
   промпта. Причина фолбэка видна в сводке хода (`chat_parse=false` +
   `chat_parse_fallback`), успешный разбор — `chat_parse=true` и байты каналов.
   Инвариант метрики: `streamed_content_bytes + final_content_len` = весь видимый
   текст; на структурном пути `content_sealed` всегда `false`. Живой архив A10
   (2026-12-09, Qwen3.8-27B): 33 хода с `final_content_len=0`, 8 из них отдали
   клиенту ~2 байта при 1.1–1.6 КБ накопленного текста. Код:
   `c/bridge/csrc/chat_parse.cpp`, `cmd/cppworker/handlers_chat_parse.go`;
   тест: `c/bridge/tests/test_chat_parse_r867.cpp` (CI job `test-c-bridge`).
   Если модель не закрыла блок вызова (`</function>` без `</tool_call>`),
   разметка не попадает в поток content: хвост удерживается небольшим окном,
   отдача прекращается на маркере, а вызов восстанавливается текстовым
   парсером (аргументы в блоке полные). Не восстановился - клиент получает
   пояснение, а не тело вызова.
4. **Размышления на tools-пути (R404).** `thinking` — не вызов инструмента,
   поэтому уходит клиенту **дельтами сразу** (`message.thinking`, `done:false`),
   не дожидаясь закрытия блока. Удержание остаётся только для `content`: там
   действительно может начаться разметка tool call. До R404 старт блока
   размышлений включал удержание всего вывода: при исчерпании бюджета ВНУТРИ
   блока клиент минутами не получал ни байта, затем получал пустой финальный
   чанк и повтор R188 с тем же бюджетом. Повтор теперь не запускается, если
   клиенту уже ушёл хотя бы один кадр (thinking или content).
5. **Бюджет съеден размышлениями (R406).** Если `n_predict` клиента исчерпан, а
   видимого текста нет (только thinking), делается **один** повтор с
   `enable_thinking=false` в chat template (тот же запрос и бюджет). Иначе
   `done_reason=length` на пустом ответе Cline трактует как «output token limit»
   и запускает overflow-recovery: compacting → compacted → потеря части
   переписки и «text part … not found». `eval_count` после повтора — сумма
   обеих попыток (клиент видел thinking первой и ответ второй).
6. **Политика `n_predict` — ОДНА на оба протокола (R411).** Порядок:
   явный `num_predict`/`max_tokens` клиента → `ResolveNPredict` (reasoning-модель
   без явного значения получает 8192 или `CPPWORKER_DEFAULT_N_PREDICT_REASONING`)
   → дефолт моста 4096. Верхняя граница `max_output_tokens` может только
   уменьшить результат. До R411 native `/api/chat` оставлял 4096 даже для
   reasoning-моделей, а `/v1/chat/completions` давал 8192: gemma-4 обрывалась на
   4096-м токене посреди ответа, Cline получал `done_reason=length` и запускал
   overflow-recovery при `inputTokens≈1700` — то есть компактил почти пустую
   историю (живая сессия 1793704404258_l9pcu). R415 добавил `qwen3.8` в
   `ReasoningArchPrefixes`: без этого 9B/27B Qwen3.8 на `/api/chat` снова получали
   4096 и обрывались посреди ответа.
7. **Служебные маркеры не уходят в `content` (R414).** На tools-пути поток
   режется как сырой буфер (`buf[emittedLen:cut]`) и не проходит через
   `ReasoningStreamState`, поэтому закрывающий маркер канала gemma-4
   (`<channel|>`) утекал в видимый ответ. Теперь перед выдачей дельты хвост,
   который может быть началом маркера, удерживается
   (`toolsStreamMarkerPrefixHoldbackR414`), а первый полный маркер
   пропускается (`toolsStreamMarkerScanR414`).
8. **Слот воркера (R413).** `SlotManager.Acquire` блокируется на слоте; отмена
   клиента в момент освобождения слота не имеет права терять слот: waiter,
   получивший резервирование, но уже отменённый, обязан вернуть слот в оборот.
   Нарушение этого правила клинит воркер навсегда (`active_queries=1`, GPU
   простаивает, новых `stream response summary` нет), а не «просто задерживает»
   запрос.
9. **Вызов инструмента — это ответ хода (R417).** Если `tool_calls` распознаны,
   в `content` НЕ подставляется пояснение «модель сгенерировала только
   размышления»: клиент сохраняет `content` как сообщение ассистента и получает
   предупреждение рядом с валидным вызовом (живой случай: Qwen3.8-9B + `read_files`
   на native `/api/chat`, stream:false). Для случая без tool_calls поведение
   прежнее (R314/R394.1).
10. Пустой видимый ответ при непустых размышлениях → пояснение клиенту
    (`emptyAnswerNoticeForNativeR314`) или `error`-терминатор.

---

## 8. Стадия F — матрица причин завершения

| Путь | Поле | `stop` | `length` | `tool_calls` | `error` |
|---|---|---|---|---|---|
| native `/api/chat` non-stream | `done_reason` | модель закончила | бюджет/незакрытый think | — | пустой вывод |
| native `/api/chat` stream | `done_reason` | модель закончила | бюджет (`toolsBudgetExhaustedR394`) или `Unclosed` | — | пустой вывод |
| OpenAI `/v1/chat/completions` stream | `finish_reason` | модель закончила | бюджет (R402: токены, не callback'и) или `Unclosed` | вызовы инструментов | пустой вывод/обрыв |
| OpenAI non-stream | `finish_reason` | закончила | бюджет | tool_calls | error |
| `/api/generate` stream | `done_reason` | закончила | бюджет/Unclosed (R402) | — | пустой вывод |

Правило: «кап бюджета» считается **токенизатором по сырому выводу**
(`countTokensSafe(modelName, fullOutput)`), потому что callback'ов меньше, чем
токенов (живой факт R394: `num_predict=16` → `eval_count=17`, callback'ов 14).

---

## 9. Стадия G — выход и usage

### 9.1 usage-поля

| Поле | Значение | Источник |
|---|---|---|
| `prompt_eval_count` / `prompt_tokens` | токены всего промпта | `countTokensSafe(model, prompt)` |
| `eval_count` / `completion_tokens` | все сгенерированные токены, **включая reasoning** | `countTokensSafe(model, fullOutput)` (R402 — native stream и generate) |
| `total_tokens` | prompt + completion | `handlers_openai.go` |
| `eval_duration`, `prompt_eval_duration` | время генерации / TTFT | замер в хендлере |

Клиенты (Cline/OpenWebUI) считают «заполненность контекста» из этих полей; поэтому
занижение `eval_count` (без reasoning) приводило к переполнению реального окна и
к ошибке «увеличьте контекст вручную».

### 9.2 `/api/show`

| Поле | Смысл | R402 |
|---|---|---|
| `context_size` | окно, доступное **одному клиенту** (на слот) | исправлено: `total/parallel`; раньше отдавалось суммарное |
| `context_size_total` | суммарное окно загруженной модели | добавлено |
| `parallel` | число слотов | добавлено |
| `model_info.<arch>.context_length` | training context из GGUF | без изменений (физический максимум модели) |
| `model_info.context_size` | то же, что `context_size` | для совместимости |
| `parameters` | Modelfile-параметры: `num_ctx <окно>` | R403: раньше здесь лежал размер модели («3.3B»), и клиенты, читающие `num_ctx` из `parameters`, не получали окно вовсе. `details.parameter_size` остаётся размером |

### 9.3 Трансформации

- OpenAI→Ollama: `translateUsageChunkToOllama`, `stripNativeDoneContent`
  (`internal/balancer/llamacpp_transport.go`): один терминатор, usage из OpenAI-чанка.
- Ollama→OpenAI: `llamacpp_translate_resp.go`; Anthropic — `internal/balancer/anthropic_api.go`.
- Egress-фильтр `filterAssistantEgressForClient` режет служебные токены, не теряя текст.

---

## 10. Реестр отказов

| Код / HTTP | Когда | Тело (обязательные поля) | Где строится |
|---|---|---|---|
| 404 `model_missing` | модели нет на бэкенде | `available_models` | `nctx_reload_handlers.go` |
| 413 `n_ctx_infeasible` | окно выше физики/потолка | `requested_n_ctx`, `current_n_ctx`, `max_vram_n_ctx`, `safe_max_n_ctx`, `suggestion`, `limited_by` | `makeRejectPlan` (`nctx_reload.go`) |
| 413 `prompt_exceeds_context` | промпт + вывод > текущего окна, расти некуда | те же + объяснение «историю/инструменты/системный промпт» | там же |
| 413 `auto_reload_ceiling_reason` | окно выше `effective_ceiling` | `auto_reload_max_n_ctx`, `limited_by` | `preflight_nctx.go` |
| 503 `reload_pending` | идёт рост окна | `estimated_prompt_tokens`, `loaded_window_tokens`, `required_tokens`, Retry-After | `nctx_reload_handlers.go` |
| 503 `no_free_slots` / очередь | нет слотов | `X-Queue-Wait-Ms`, Retry-After | `admission_queue.go` |
| 503 `no_backend` | нет ни одного подходящего бэкенда (offline/disabled/донор), ожидание истекло | `waited_ms`, `position`, `X-Backend-Queue-*`, Retry-After | `internal/balancer/backend_wait_queue.go` |
| 400/413 `params_mismatch` | клиент просит параметры, несовместимые с загруженной копией (tools/reasoning/vision) | `differences` | `makeParamMismatchReject` |

**Правило R402:** сообщение об отказе роста обязано объяснять **единицы**: окно на
слот, `parallel`, суммарное окно и training context. Общий совет «сохраните профиль и
перезагрузите вручную» запрещён, если балансер мог вырасти сам (I4/I7).

---

## 11. Диагностика: симптом → доказательство

| Симптом клиента | Что смотреть в логе балансера | Файлы |
|---|---|---|
| «ответ обрезан, но завершён» | `finish_reason`, `done_reason`, `budget_exhausted`, `generated_tokens`, `tokens_sent` | `handlers_openai.go`, `handlers_chat.go`, `handlers_generate.go` |
| «клиент не получает маркеров Think, потом обрыв» | `tools_reasoning_split` → появились ли `message.thinking`-дельты; `retry skipped — stream already started (R404)`; `thinking_len` в summary | `handlers_chat.go` (`writeChatStreamResponseWithTools`), `cmd/cppworker/tools_stream_reasoning.go` |
| «не тот объём контекста» | `prompt_eval_count`/`eval_count`, `/api/show.context_size`, `parallel` | `handlers_chat.go`, `handlers_model.go` |
| «не даёт поднять окно» | `physical_ceiling`, `limited_by`, `auto_reload_max_n_ctx`, `context_per_seq`, `slots` | `preflight_nctx.go`, `nctx_reload.go` |
| «окно не растёт» | `growth_blockers`, `active_streams`, `reload_pending`, `WindowFeasibility` | `internal/balancer/growth_guard.go`, `internal/balancer/growth_stream_guard.go` |
| «модель не загрузилась» | `memfit` verdict, `feasible`, `stage`, `reason` | `internal/memfit`, `memfit_gate.go` |
| «primary мешает» | `primary is deprecated and ignored (R401)` | `primary_model_policy.go` |
| «воркер завис: active_queries=1, GPU простаивает» | `inference: all slots busy, request will wait` (R413) → есть ли `inference: slot acquired after waiting`; отсутствие `stream response summary` при завершённых HTTP-запросах | `internal/cppbackend/slot_manager.go` (`Acquire`, `releaseInternal`), `backend.go` (`GenerateStreamWithAbort`) |
| «AutoTune reload: 401 invalid or missing API token» | `autotune reload failed … unload failed: cppworker error (HTTP 401)`; в `unload` нет `X-API-Token` | `internal/balancer/autotune.go` (`executeLlamaCppUnload`), `internal/balancer/worker_admin_token.go` |
| «в ответе виден `<channel\|>` / `</think>`» | `streamed_content_bytes`, сырой хвост дельты; на tools-пути искать `toolsStreamMarkerScanR414` | `cmd/cppworker/tools_stream_markers.go`, `handlers_chat.go` |
| «Cline компактит при малом usage» / «ответ обрезан на 4096» | `budget_exhausted`, `n_predict` в summary; сравнить с `max_output_tokens` запроса | `handlers_generate.go` (`buildGenerationParams`), `reasoning_content.go` (`ResolveNPredict`) |
| «модель перезагружается после каждого ответа» | `autotune: triggering async reload … kv_cache q8_0 → q4_0` (и обратно); `loaded_at` меняется | `internal/balancer/autotune_kv_guard.go`, `autotune.go` (`triggerAutoTuneReload`, план-билдер) |
| «content = пояснение, но tool_calls валидны» | `terminalContentR417`/`nonStreamContentR417`; content-пояснение рядом с вызовом | `cmd/cppworker/tools_terminal_reason.go`, `handlers_chat.go` |
| «инструмент не вызван, а в ответе — его тело / сырой JSON» | `tool_calls=0` при `raw_len` ≫ `streamed_content_bytes`; `flushed held tail before done` + `call_start`; `markup_unparsed` / `markup_stripped` (R427/R430) | `cmd/cppworker/visible_tail.go`, `cmd/cppworker/escaped_call_markup.go`, `cmd/cppworker/declared_tool_filter.go`, `handlers_chat.go` |
| «какой именно сырой вывод не распознан» | `GET /api/v1/cppworker/debug/unparsed` (R427): `reason`, `raw_len`, `raw_file`; файл `$CPPWORKER_UNPARSED_CAPTURE_FILE` | `cmd/cppworker/unparsed_capture.go` |
| «`streamed_content_bytes` не сходится с тем, что получил клиент» | R429: поле = реально отданные дельтами байты; рядом `emitted_len` — позиция разбора в буфере (по ней видно, где остановлены дельты) | `handlers_chat.go` (сводка `/api/chat stream response summary`) |

---

## 12. Карта кода

| Блок | Файл (пакет) | Ключевые функции |
|---|---|---|
| Разбор запроса | `internal/balancer/preflight_helper.go` | `extractRequestMeta`, `collectPreflightState`, `profileCapCtx`, `resolvePhysicalMaxContext` |
| Решение об окне | `internal/balancer/preflight_nctx.go` | `RunPreflight`, `perClientToTotal`, `makeWindowTooBigReject` |
| Перезагрузка окна | `internal/balancer/nctx_reload.go`, `nctx_reload_handlers.go`, `nctx_reload_adaptive.go` | `RunPreflight`, `preflightNCtxReloadIfNeeded`, `makeRejectPlan` |
| Потолки | `internal/balancer/nctx_ceiling_source.go`, `internal/balancer/nctx_ceiling_cluster.go`, `internal/balancer/nctx_declared.go` | `effectiveAutoReloadCeiling`, `ReloadCeiling` |
| Рост на стриме | `internal/balancer/stream_growth.go`, `internal/balancer/growth_stream_guard.go` | `streamGrowthCheckR385`, `growthVerdictR301` |
| Загрузка/профиль | `model_management.go` | `applyProfileLoadParams`, `resolveDeclaredWindow` |
| Память | `internal/memfit/*`, `internal/cppbackend/memfit_adapter.go`, `memfit_gate.go` | `Evaluate`, `Ceilings`, `Policy` |
| Генерация (native) | `cmd/cppworker/handlers_chat.go` | `handleChat`, `writeChatStreamResponse*` |
| Генерация (OpenAI) | `cmd/cppworker/handlers_openai.go` | `handleV1ChatCompletions`, `writeOpenAIChatStream`, `emitOpenAIUsageChunkSafe` |
| Генерация (`/api/generate`) | `cmd/cppworker/handlers_generate.go` | `handleGenerate`, стрим-ветка |
| Терминальные причины | `cmd/cppworker/tools_terminal_reason.go` | `toolsBudgetExhaustedR394`, `toolsTerminalReasonR394` |
| Слоты воркера | `internal/cppbackend/slot_manager.go`, `backend.go` | `Acquire`, `releaseInternal`, `GenerateStreamWithAbort` |
| Маркеры в потоке | `cmd/cppworker/tools_stream_markers.go` | `toolsStreamMarkerScanR414`, `toolsStreamMarkerPrefixHoldbackR414` |
| Политика n_predict | `cmd/cppworker/reasoning_content.go` | `ResolveNPredict`, `DefaultNPredictReasoning`, `ReasoningArchPrefixes` |
| AutoTune: нижняя граница окна | `internal/balancer/autotune.go` | `autoTuneMinContextR425`, `PlanApplyAutoTuneWithMinContext` |
| Профили моделей (замок) | `internal/balancer/model_profiles_guard.go`, `internal/api/model_profiles.go` | `profilesSnapshotR423`, `ReplaceModelProfiles`, `UpdateModelProfile`, `SwapConfigContentR423` |
| AutoTune: гарды KV/слоёв/окна | `internal/balancer/autotune_kv_guard.go`, `autotune.go` | `guardAutoTuneKVPlanR416`, `autoTunePlanHasRealChangeR416d`, `PlanApplyAutoTuneWithMinContext` |
| Терминальный content с tool_calls | `cmd/cppworker/tools_terminal_reason.go` | `terminalContentR417`, `nonStreamContentR417` |
| Метаданные модели | `cmd/cppworker/handlers_model.go` | `handleOllamaShow`, `writeOllamaShowLoadedResponse` |
| Транспорт/трансляции | `internal/balancer/llamacpp_transport.go`, `llamacpp_translate_resp.go`, `internal/balancer/anthropic_api.go` | `stripNativeDoneContent`, `translateUsageChunkToOllama` |
| Очередь/допуск | `internal/balancer/admission_queue.go`, `internal/balancer/unified_queue.go` | admission, `X-Queue-*` |
| Ожидание бэкенда | `internal/balancer/backend_wait_queue.go` | `waitBackendR403`, `waitForLlamaCppBackendR403` |
| Статистика токенов | `internal/balancer/stats*.go`, `llamacpp_transport.go` | `recordTokenUsage` |

---

## 13. Открытые решения (требуют явного выбора оператора)

1. **Семантика суммарного окна.** Сейчас: клиентский `num_ctx` — на слот, суммарное =
   слот × `parallel` (как у Ollama при загрузке), но `/api/show` и часть расчётов
   отдают суммарное как «окно клиента». Варианты:
   (a) оставить и доносить до клиента «на слот» (сделано в R402 для `/api/show`);
   (b) перейти к «`num_ctx` = на слот, суммарное не ограничивается training-context»
       (как Ollama) — потребует пересчёта memfit и проверки VRAM.
2. **`parallel` по умолчанию = 1** (R403). Больше оператор ставит сам в панели
   (профиль модели `parallel`) или в `CPPWORKER_N_PARALLEL`; слоты делят окно.
3. **Семантика окна по протоколам.** Решено: переключение семантики (per-seq как
   в Ollama vs total как сейчас) не должно быть глобальным — оно изолируется по
   протоколу (ollama-путь / openai-путь), чтобы правка одного не меняла решения
   другого, а новые маршруты выбирали семантику явно. Механизм: отдельный
   резолвер семантики по `request path`; **реализация — следующий шаг**, до неё
   оба пути работают на текущей (total) семантике.
4. **Авто-снижение `parallel`** под запрос одного клиента (если других сессий нет) —
   не реализовано; обсуждается.
5. **Очередь «нет свободного бэкенда»** — реализована в R403
   (`internal/balancer/backend_wait_queue.go`, `LB_BACKEND_WAIT_SEC`).
6. **Потолок `n_predict` для reasoning-моделей.** R411 даёт 8192
   (`CPPWORKER_DEFAULT_N_PREDICT_REASONING`). На слабой карте 8192 токена — это
   десятки минут на один ход; альтернатива — 4096 и регулярные обрывы
   `done_reason=length` с overflow-recovery у Cline. Оператор выбирает значением
   env (или профилем), серверное значение лишь не должно молча занижать
   объявленный клиентом бюджет.

---

## 14. Чек-лист изменения пути запроса/ответа

1. Найди стадию (§4–§9) и функцию в §12; не меняй формулу в двух местах.
2. Обнови инвариант/таблицу в этом файле и диаграмму в `request-lifecycle-guide.ru.md`.
3. Обнови `webui/docs/scheme.json` (узел/ребро/поля), если меняется контракт.
4. Тесты: native + OpenAI + generate (минимум три пути), плюс регресс на единицы
   (per-slot vs total).
5. Живая проверка: `/api/show`, стрим с малым бюджетом, запрос на рост окна.
6. Только после этого — деплой и отчёт.

