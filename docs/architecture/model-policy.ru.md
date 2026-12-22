# Параметры модели и владение чатом (R910)

Карта и правила R910: что клиентский запрос применяет при автозагрузке модели,
кто становится владельцем загруженной копии, как операторский лимит ёмкости
соотносится с заявкой узла и где всё это видно в диагностике.

Интерактивная версия: вкладка **«Параметры и владение»** на странице
`webui/scheme.html#scheme-model-policy`. Структура вкладки — единственный
источник случаев — лежит в `webui/docs/scheme-model-policy.json`; связь карты с
кодом и документами держит `webui/tests/scheme-model-policy-r910.test.js`.

Соседние документы: [жизненный цикл запроса](request-lifecycle.ru.md) и
[карта действий балансера](balancer-behavior-map.ru.md).

Документ описывает только реально выполненный код. Всё, что в R910 ещё не
сделано, вынесено в §8 и не выдаётся за работающее поведение.

> **R1100 (2026-12-22):** правило `parallel=1` для клиентской автозагрузки
> отменено. Автозагрузка уважает `parallel` pinned/default-профиля, а
> операторские `maxConcurrentRequests`/`maxModels` не являются потолком
> фактических слотов llama.cpp. Актуальная схема —
> [parallelism.ru.md](parallelism.ru.md); узлы R910 ниже сохранены как
> исторический контракт.

## 1. Что входит в R910

- Клиентская автозагрузка: явные load-поля запроса, окно на слот, `parallel=1`
  и явное решение по `enableBatchedParallel`.
- Идентичность чата, отдельная от внутреннего `sessionID`; владелец копии —
  чат, а не пользователь и не сессия.
- Аренда владельца и owner-default reasoning без перезагрузки модели.
- Операторский лимит ёмкости как источник `operator` и отказ от стартовой
  перезаписи runtime-значения (R71/R501 в редакции R910).
- Выбор подходящей копии модели, очередь вместо второй загрузки и idle reclaim.
- Диагностика: `recent_model_requests`, `model_ownership` и chat-поля сессий.

## 2. Вход клиента и идентичность

### 2.1. Явные load-поля запроса

**Случай карты: «Явные load-поля запроса» (`req-load-fields`).**

`ResolveRequestLoadSpec` собирает `ModelOpRequest` с `LoadOrigin=request`.
Значения приходят из `ExtractRequestLoadParams` (Ollama `options.*` и
OpenAI/generic корень): `batch_size`, `gpu_layers`, `kv_cache_type`,
`flash_attn`, `use_mmap`, `advanced`; `num_ctx` берётся через
`ExtractNumCtxFromBody`. Явные `false` и `0` сохраняются как значения, а не как
«не задано».

`parallel` из тела читается и попадает в диагностику, но в загрузку не
переносится: `ResolveRequestLoadSpec` принудительно ставит `Parallel=1`.
Источники стартовых полей кладутся в `LoadSources`, чтобы `finalize` не выдал
профильный fallback за `request`.

### 2.2. Пользователь, чат и кандидаты идентичности

**Случай карты: «Кандидаты идентичности в запросе» (`req-identity-diag`).**

Пользователь ищется в заголовках `X-User-Id`, `X-OpenWebUI-User-Id`,
`X-User-Email`, затем в теле (`user`, `user_id`, `metadata.*`). Чат ищется в
заголовках `X-Chat-Id`, `X-Conversation-Id`, затем в теле/`metadata`
(`chat_id`, `conversation_id`, `session_id`).

Диагностическая запись сохраняет кандидатов раздельно: `client_ip`,
`client_name`, `client_fingerprint`, `x_client_id`, `user_id`, `user_source`,
`chat_id`, `chat_key`, `chat_source`, `client_key`, `session_key`,
`session_source`. Тексты сообщений и промпты в диагностику не попадают.

### 2.3. Ключ чата и хранение в сессии

**Случай карты: «Ключ чата: user+chat, начало разговора, sessionID» (`chat-key`).**

Порядок источников идентичности чата:

- явный `chat_id` из заголовка, затем из тела или `metadata`;
- начало разговора (`conversationFingerprintFromRequest`) — для Cline и
  OpenWebUI без `chat_id`;
- разрешённый `sessionID` — последний рубеж.

Ключ чата — хеш вида `chat|conv|session` + ключ клиента + значение. Он не
включает модель, эндпоинт, `X-Request-ID` и `X-Tab-ID`. Ключ клиента строится
по порядку: `user+client@ip`, `user`, `client@ip`, `fingerprint`, `ip`.
Человекочитаемый `ChatID` для вычисленных вариантов имеет вид `conv:<hash>` или
`session:<hash>`, а `Source` — `header`, `body`, `conversation` или `session`.

**Случай карты: «SessionManager хранит ChatKey за sessionID» (`chat-store`).**

`attachChatIdentityR910` возвращает уже сохранённый для `sessionID` ключ чата,
иначе вычисляет и сохраняет его. `resolveInferenceKeysR378` и
`bindSessionChatR910` кладут identity в контекст запроса и продлевают аренду,
если этот чат уже владеет моделью.

`SessionManager` хранит отдельную карту `chat` и переносит поля `chatId`,
`chatKey`, `chatSource` в `types.Session`. Ключ переиспользуется, пока R252
переиспользует `sessionID`; при смене разговора и нового `sessionID` владелец не
переносится — это ограничение этапа.

## 3. Политика клиентской автозагрузки

### 3.1. Приоритет источников окна

**Случай карты: «Источники окна: request > pinned > default > builtin» (`policy-sources`).**

| Слой | Что даёт | `source` в provenance |
|---|---|---|
| Явный `num_ctx` запроса | окно на слот равно `num_ctx` | `request` |
| Pinned-профиль | `ContextPerSeq` или `ContextLength / Parallel` | `profile` |
| Default-профиль | то же, если pinned не просит `IgnoreDefaults` | `default_profile` |
| Встроенный fallback | `32768` | `builtin` |

`clientAutoloadPerSeqWindowR910` не использует env или backend-default воркера.
`IgnoreDefaults=true` у pinned-профиля гасит только default-профиль. Переходный
случай, когда профиль уже посчитан в `ResolvedNumCtx`, допускает источник
`profile`, но в бою окно читается профилями выше. Применение pinned/default к
пустым полям загрузки идёт через `applyProfileLoadParams`, явные поля запроса
при этом не перетираются.

### 3.2. Окно на слот и parallel=1

**Случай карты: «Окно на слот: num_ctx, профиль и P=1» (`policy-window`).**

`profilePerSlotWindowR910` считает окно одного слота: сначала `ContextPerSeq`,
затем `ContextLength`. Если профиль задаёт суммарное окно и `Parallel>1`, оно
делится на число слотов профиля; при `Parallel<1` делитель равен 1.

Для клиентской автозагрузки всегда `Parallel=1`. Клиентский `num_ctx` — окно
его сессии, а на бэкенде это окно одного слота; суммарное окно равно этому же
значению, профильное суммарное окно не раздувает загрузку. `ResolveRequestLoadSpec`
игнорирует клиентский `parallel`, а `normalizeClientAutoLoadR910` после
профильных слоёв жёстко ставит `Parallel=1` и `EnableBatchedParallel=false`.

Если окна нет ни в запросе, ни в pinned/default-профиле, остаётся встроенное
окно `32768`. Скомпилированные дефолты остальных полей клиентской автозагрузки:
`batch=512`, `gpuLayers=-2` (AUTO), `flashAttn=-1` (auto), `useMmap=true`,
`kvCacheType=q8_0`, reasoning `false`, `placementPolicy=auto`,
`offload_kqv=true`, `rope_scaling_type=none` и YaRN-факторы `1/1/32/1`. Они применяются в
`applyClientAutoloadBuiltinDefaultsR910` после R900-плана, поэтому R900 успевает
выбрать явное число GPU-слоёв для `partial_cpu`/`multi_node`; `-2` остаётся
только fallback-ом для `full_gpu`/неизвестной геометрии и не берётся из env.
Профильные и явные значения не перетираются. В R659/R876b дефолты добавляются
в warmup-payload через `applyBuiltinLoadFieldsToWarmupPayloadR910` после
профильных hints, а окно по-прежнему приходит из плана очереди. R900-план
(`resolveAutoLoadPlanParamsR909`) для request-origin тоже обязан видеть
`parallel=1`, иначе оценка KV разойдётся с фактом. Расширенные advanced-поля и
`placementPolicy` без профиля/запроса по-прежнему остаются за worker-конфигом.

### 3.3. Batched и фиксация parallel

**Случай карты: «Batched и parallel: явная политика» (`policy-batched`).**

Для каждой загрузки, которой управляет балансер, `finalizeBalancerLoadDefaultsR910`
явно передаёт `parallel` и `enableBatchedParallel`: env воркера
`CPPWORKER_N_PARALLEL` и `ENABLE_BATCHED_PARALLEL` больше не решают за эту
загрузку. Клиентская автозагрузка всегда даёт `P=1` и batched `false` с
источником `autoload_policy`. Ручная загрузка сохраняет профильные значения;
если batched не задан, он выводится из итогового `parallel > 1`.

## 4. Ручная загрузка

### 4.1. Чем отличается от автозагрузки

**Случай карты: «Ручная загрузка: pinned-профиль перекрывает параметры» (`manual-load`).**

Ручная загрузка (WebUI, админский API, применение профиля, reload) приходит с
`LoadOrigin` пустым или `manual`. Для неё pinned-профиль перекрывает параметры
загрузки через `applyPinnedProfileLoadParamsR901`; для клиентской автозагрузки
тот же профиль применяется через `applyProfileLoadParams` как fallback и только
заполняет пустые поля. Если pinned-копия уже живёт на другом узле, профиль не
применяется.

Ручная загрузка сохраняет профильные `parallel` и batched. Если оператор не
задал `parallel`, `finalizeBalancerLoadDefaultsR910` ставит 1; если профиль
задал `parallel > 1` без явного batched, `applyProfileLoadParams` включает
batched, а явный `false` в профиле сохраняется.

## 5. Владение чатом и reasoning

### 5.1. Когда и кому назначается владелец

**Случай карты: «Владелец назначается при загрузке по запросу чата» (`owner-claim`).**

Владелец — чат (`ChatKey`), а не пользователь целиком и не `sessionID`.
В `ensureModelLoadedOnBackend` `claimModelOwnershipR910` вызывается только после
подтверждённого успеха загрузки: проигравший дедупликацию чат не перезаписывает
владельца, а провал не оставляет призрачную запись. В холодных путях R659/R876b
владелец передаётся через `ResolvedLoadSpec.Owner`, взятый из сохранённой
identity чата, и фиксируется при старте асинхронного прогрева; там неудачный
прогрев всё ещё может оставить запись до истечения аренды.

Уже загруженная копия владельца не меняет: при подтверждении готовности лишь
продлевается аренда, если чат уже владеет этой копией. Если другой чат
инициирует новую загрузку той же пары backend+model, владельцем становится он,
а состояние reasoning сбрасывается; тот же чат при перезагрузке сохраняет
`Since` и reasoning. Запись сериализуется не в state.json, а в отдельный
`model-owners.json` рядом с ним (см. §5.2), поэтому владение переживает рестарт
балансера.

### 5.2. Аренда 30 минут

**Случай карты: «Аренда 30 минут продлевается владельцем» (`owner-lease`).**

`modelOwnershipLeaseR910` — продуктовый дефолт 30 минут, не env. `claim`
выставляет `LeaseUntil`, а `touchOwnerForChatModelR910` и
`touchModelOwnershipIfOwnedR910` продлевают аренду при запросах владельца и при
подтверждении загруженной копии. Явный reasoning владельца тоже продлевает
аренду.

Аренда уже участвует в idle-reclaim: `reclaimableIdleModelsForBackendR910` не
вытесняет копию, у которой `LeaseUntil` ещё в будущем, даже при нулевых
active_queries. После истечения аренды копия снова обычный кандидат. Успешная
выгрузка через `executeLlamaCppUnload` и idle-unload снимает запись владения
(`ReleaseModelOwnershipR910`). Аренда всё ещё не является отдельным
вытеснителем и не даёт приоритета при выборе копии.

Снимок владения (включая reasoning, shape-историю и аренду) атомарно пишется в
`model-owners.json` рядом с `state.json`: при claim/assign/release, смене
owner-reasoning и shape — сразу, при обычном продлении lease — не чаще раза в
минуту, а на graceful shutdown — дополнительно. На старте
`LoadModelOwnershipsFromFile` подгружает файл; запись, уже созданная в памяти
процесса, приоритетнее файла. Ошибка записи логируется и не ломает ownership в
памяти. Провалившаяся асинхронная загрузка по-прежнему может оставить запись
(теперь и на диске) до release/перезаписи владельцем.

### 5.3. Явный reasoning и OpenAI-алиасы

**Случай карты: «Явный reasoning владельца: think и OpenAI-алиасы» (`owner-reasoning`).**

`clientReasoningR910` разбирает явный сигнал так же, как воркер R777/R778:

| Поле | Поверхность | Выключено | Включено |
|---|---|---|---|
| `think` | обе | `false`, `""`, `none`, `off` | `true` и прочие строки |
| `chat_template_kwargs.enable_thinking` | только OpenAI | `false`, `0`, `off`, `no`, `none` | `true`, `1`, `on`, `yes` |
| `reasoning_effort` | только OpenAI | `none`, `minimal` | `low`, `medium`, `high` |

Приоритет — `think`, затем `enable_thinking`, затем `reasoning_effort`; на
нативной поверхности `/api/chat` учитывается только `think`. `null` и
отсутствие поля означают «клиент не задавал». Явный сигнал владельца сохраняется
в записи владения вместе с источником; явный сигнал чужого чата состояние
владельца не меняет и тело запроса не подменяется.

### 5.4. Подмешивание без перезагрузки

**Случай карты: «Owner-default думает без перезагрузки» (`owner-inject`).**

Если у запроса нет явного reasoning, а у владельца сохранён
`ReasoningOverride`, `applyOwnerReasoningR910` подмешивает top-level `think` в
тело через `injectTopLevelThinkR910`. Это работает для любого чата, пришедшего
на эту копию, но явный выбор клиента всегда главнее. Перезагрузка модели не
требуется; меняется только тело запроса.

Подмешивание включено только для `/api/chat` и `/v1/chat/completions`;
`/api/generate` и `/v1/completions` не затрагиваются. Тело пересобирается как
JSON-объект, остальные поля и типы сохраняются, порядок ключей не гарантируется.
Хуки стоят после `ensureModelLoadedOnBackend`, поэтому у первого запроса владелец
уже зафиксирован.

### 5.5. Shape-параметры владельца через reload

**Случай карты: «Владелец меняет batch/KV/flash/mmap/advanced и gpu_layers» (`owner-shape`).**

`applyOwnerShapeParamsR910` вызывается после preflight и применяет только
различия по полям `batch_size`, `kv_cache_type`, `flash_attn`, `use_mmap`,
`gpu_layers` и `advanced`. Значения берутся из `ExtractRequestLoadParams` (Ollama
`options.*` или OpenAI-корень). Текущее состояние читается из
`GET /api/v1/cppworker/config/runtime` (batch/KV/flash/mmap/batched/окно/
gpu_layers), а `advanced` — из метрик `/api/models` (поллер сохраняет его с R910).

- Менять может только чат, чей `ChatKey` совпадает с владельцем backend+model.
  Явные shape-поля не-владельца игнорируются, его запрос идёт как раньше.
- Перед reload проверяются `activeStreamsOnModel` и чужие недавние сессии на
  этой копии; текущая сессия и тот же чат не считаются чужими. При занятости
  возвращается структурированный 409 `owner_shape_busy` с `blocking[]`
  (`active_streams`, `other_active_sessions`, preferred=0) и списком сессий.
- Набор изменений минимален: равные поля не отправляются. В тело reload
  уходит `name`, `force=true`, изменённые поля и сохранённый
  `enableBatchedParallel`; `parallel` и `num_ctx` не уходят. `gpu_layers`
  принимается только явным неотрицательным числом (`-1`/`-2` — «все слои»/
  «auto» — не сравниваются с фактическим числом и не отправляются). `advanced`
  склеивается с текущим (меняются только присланные поля).
- Для `gpu_layers` воркер вправе снизить запрошенное значение по памяти. Тогда
  владелец хранит последнее **запрошенное** число (`shapeGpuLayers`) и фактическое
  после reload (`shapeGpuLayersEffective`), а повтор того же значения при
  неизменном фактическом отличии пропускается с заголовком
  `X-LB-Owner-Shape: gpu_layers_requested_<N>_effective_<M>`: это защищает от
  reload-цикла. Другое запрошенное значение снова применяется.
- Reload синхронный: `POST /api/models/reload?wait=true&waitTimeoutSec=300`.
  После успеха кэш модели обновляется из ответа (`updateOwnerShapeMetricsR910`),
  а в записи владения фиксируются `shapeChangedAt`, `shapeParams` и (для GPU)
  `shapeGpuLayers`/`shapeGpuLayersEffective`. Ошибка
  воркера возвращает структурированный отказ с `blocking[]` и `preferred`; 202
  означает «перезагрузка ещё идёт» (503 + Retry-After). Если текущие параметры
  прочитать нельзя (нет runtime config), изменение пропускается с логом и
  заголовком `X-LB-Owner-Shape: ignored_current_unavailable`, а inference-запрос
  обслуживается как раньше.

**Monitor-адаптер.** `POST /api/v1/model-ownership` с `action=shape`,
`backendId`, `model` и `options` (те же поля, что в Ollama `options.*`) применяет
shape текущего владельца через `ApplyOwnerShapeFromMonitorR910`. Адаптер
подставляет владельца в chat-контекст и вызывает тот же
`applyOwnerShapeParamsR910`, поэтому owner-only правило, `owner_shape_busy`,
diff, sync reload и `X-LB-Owner-Shape` остаются едиными. Без владельца API
отвечает 409 `no_owner`; без `options` — 400.

В строке чата-владельца Monitor есть кнопка `shape`: она открывает форму
`batchSize`, `gpuLayers` (только ≥ 0), `kvCacheType`, `flashAttn`, `useMmap` и
`advanced` JSON. Пустое поле означает «не менять»; форма собирает `options` и
вызывает тот же `action=shape` с отдельным fetch-таймаутом 300 с (reload
синхронный и может идти минуты). При ошибке форма остаётся открытой с текстом
причины; после успеха Monitor обновляет снимок.

### 5.6. Чужое окно: новая копия вместо reload

**Случай карты: «Окно принадлежит другому чату: новая копия вместо reload» (`owner-window`).**

Если preflight собирается вырастить окно (`DecidePreflight` → reload), а
владелец загруженной копии — другой чат, `interceptNonOwnerWindowReloadR910` не
допускает reload этой копии. Если уже есть другая загруженная копия с нужным
окном, клиент получает 503 `owner_window_other_copy_available` и повторяет
запрос. Иначе балансер пытается поднять новую копию через R659
(`maybeStartColdLoadR659`) с окном из решения; она принадлежит чату-инициатору.
Клиент получает 503 `owner_window_new_copy_loading`; после готовности копии
повторный запрос может выбрать её. Если новую копию поднять нельзя, возвращается
503 `owner_window_locked` с `blocking[]` (num_ctx requested/available/preferred),
`owner`, `request_chat` и `backend_rejections`.

Legacy-путь `preflightNCtxReloadIfNeeded` при том же условии возвращает 409 с
JSON `owner_window_locked`, не запуская reload. Реактивный `handleNCtxReload`
после ошибки upstream тоже отказывает (409; для streaming — NDJSON). Владелец
своей копии по-прежнему проходит штатный preflight/reload; уменьшение окна
через owner-запрос не делается.

### 5.7. Monitor: назначение и освобождение владельца

**Случай карты: «Monitor: назначение и освобождение владельца» (`owner-manual`).**

WebUI Monitor в строке активного чата показывает кнопку «назначить», если чат
ещё не владелец копии, и «освободить», если он владелец. Кнопки есть только у
локальной копии с известными `backendId`, `model` и `ChatKey`; облачные строки и
чаты без `ChatKey` их не получают.

Операции идут через `POST /api/v1/model-ownership` с телом
`{"action":"assign|release","backendId":...,"model":...,"chatKey":...}` (для
`assign`). Ручка защищена `AuthMiddleware`; модель передаётся в теле, чтобы
имена со слэшами не ломали разбор пути. `assign` принимает только `ChatKey`
активной сессии этой копии `backend+model` (`GetSessionSnapshotsR910`); иначе
возвращается 409 `chat_not_active`. Повторное назначение того же чата сохраняет
его `ReasoningOverride` и shape-историю, смена чата начинает запись владельца
заново (без reasoning/shape предыдущего). `release` снимает запись и
идемпотентен: 200 с `released:true|false`.

Ручные операции не заменяют управление reasoning/shape через запросы владельца;
они меняют ту же персистентную запись `model-owners.json` (см. §5.2), поэтому
назначение и освобождение также переживают рестарт балансера.

## 6. Ёмкость, копии и reclaim

### 6.1. R71/R501: операторский лимит

**Случай карты: «R71/R501: операторский лимит важнее заявки узла» (`capacity-operator`).**

С R910 режим `LB_CAPACITY_SINGLE_SOURCE` по умолчанию `on`. Единый резолвер
`ResolveEffectiveCapacityV2WithSourceR501` применяет порядок:

- фактические слоты загруженной модели: оператор может только понизить, выше
  слотов подняться нельзя;
- операторский лимит (`RuntimeMaxConcurrentRequests`, источник `operator`);
- свежая заявка узла (`NodeClaimedCapacity`, источник `node`);
- статический лимит (`MaxConcurrentReqs`, источник `static`).

Операторский лимит может быть выше заявки узла. Источник отдаётся в
`/api/v1/backends` полем `maxConcurrentRequestsSource`. R910 убрал стартовую
перезапись: `reconcileNodeCapacity` больше не подгоняет runtime к статике, а
`LoadState` сохраняет значение оператора. Перерегистрация/heartbeat
(`markCapacityFromNode`, `refreshRegisteredBackend`) не перетирает уже заданный
runtime-лимит и помечает значение как node-owned только при стартовом
заполнении. `UpdateBackendLimits` снимает признак node-owned. Если в старом
state.json runtime помечен как значение узла, резолвер не считает его
операторским. Режимы `off` и `shadow` оставлены для отката и диагностики.

### 6.2. Неизвестные слоты и TTL заявки узла

**Случай карты: «Нет слотов и лимита: 1 слот; старая заявка узла игнорируется» (`capacity-unknown`).**

Если у llama.cpp-бэкенда нет загруженной модели, нет операторского лимита и
свежей заявки узла, а статика больше 1, `ResolveCapacity` отдаёт 1 слот с
источником `model_slots_unknown`. Заявка узла старше TTL не участвует: TTL
задаёт `LB_CAPACITY_NODE_CLAIM_TTL_SEC`, дефолт 15 минут; `0` отключает проверку
возраста, а отрицательное значение считается некорректным и даёт дефолт.
Отсутствие отметки времени считается свежим, но `LoadState` проставляет её.
Источники ёмкости в отчёте:
`model_slots`, `model_slots_unknown`, `operator`, `node`, `static`.

### 6.3. Выбор копии: свободная раньше занятой

**Случай карты: «Подходящая свободная копия выбирается раньше занятой» (`copy-preference`).**

Кандидаты собираются только среди здоровых, включённых, разрешённых по типу
бэкендов с моделью, у которых не донор и не превышены лимиты. Сначала берутся
копии, чьё окно на слот не меньше запрошенного. Внутри подходящих порядок:
меньшая загрузка запрошенной модели (`LoadRatio`; R1096 — по per-model слотам,
если воркер их сообщил, иначе по общему лимиту бэкенда), затем роль main, затем
score, затем id. Роль
main больше не важнее свободной копии. Если ни одна копия окно не покрывает,
выбирается копия с самым большим окном на слот. Если выбранная копия всё равно
не покрывает окно, R869 ищет размещение на другом узле. Владелец и аренда в
этом выборе не участвуют.

### 6.4. Подходящая копия: свободный слот или вторая копия

**Случай карты: «Подходящая копия: свободный слот или вторая копия» (`copy-queue` / `copy-spillover`).**

Перед запуском второй копии `startColdLoadR659` проверяет
`loadedCopyCoversWindowR910`. Если на кластере уже есть загруженная копия с
подходящим окном на слот:

* пока у неё есть свободный слот **именно этой модели** (`allCoveringCopiesBusyR1094`
  вернул false; R1096 считает per-model occupancy, а не общую загрузку узла),
  новая загрузка не запускается — заявка использует свободный слот; в лог
  пишется маркер «R910: вторая копия не запускается — есть загруженная копия
  с подходящим окном; заявка ждёт слот»;
* если ВСЕ подходящие копии заняты, R1094 снова спрашивает политику
  `LB_DUPLICATE_COPY_POLICY` через `duplicateCopyAllowedR817`:
  `fit_only` (дефолт) разрешает вторую копию, когда веса влезают в свободную
  VRAM выбранного узла без частичной выгрузки в RAM; `always` — разрешает
  всегда; `never` — запрещает и оставляет очередь. При разрешённой второй
  копии в лог пишется «R1094: все подходящие копии заняты — поднимаем вторую
  копию на свободном узле».

Если подходящей по окну копии нет, R659 поднимает вторую как раньше. R876b
загружает отсутствующую модель, если её нет нигде. Прежние предохранители
R659 остаются: breaker после неудачной загрузки, дедупликация 120 секунд и
запрет грузить неподходящее окно. Живой архив 2026-12-22: 4B на занятой
HOST-RTX-1 (1/1) и свободный `cppworker-gpu-bundled-agent` (A10, 22 ГБ); до
R1094 заявка ждала 163 с, после чего снова обслуживалась той же RTX.

Если ожидание слота всё же истекло, 503-ответ (writeAdmissionUnavailable) несёт
`backend_rejections` и отдельный `blocking[]`: по каждой причине — `param`,
`requested`, `available`, `preferred`, `backend_id`, `reason`. Для окна
предпочтительное значение — окно готовой копии, для VRAM/диска/RAM — требуемый
порог, для слотов — 0 активных запросов. Те же поля добавлены в отказ preflight
413 и в context-growth 503.

### 6.5. Idle reclaim

**Случай карты: «Idle reclaim: незакреплённые копии без активных запросов» (`idle-reclaim`).**

`reclaimIdleModelsForLoadR901` срабатывает перед новой загрузкой, когда
свободной VRAM меньше размера модели. Кандидаты — только загруженные
незакреплённые модели, у которых `ActiveQueries` известно и равно 0, размер
известен, а имя не совпадает с целевым. R910 добавляет защиту активной
owner-аренды: копия, чей `LeaseUntil` ещё в будущем, не вытесняется даже при
нулевых запросах. После истечения аренды она снова кандидат. Успешная выгрузка
снимает запись владельца (`ReleaseModelOwnershipR910`). Кандидаты выгружаются по
убыванию освобождаемой VRAM через `/api/models/unload`; после каждой выгрузки
ёмкость пересчитывается. Закреплённые, активные и с неизвестной занятостью копии
не трогаются. Reclaim использует planning-снимок с допустимым last-known.

## 7. Диагностика

### 7.1. recent_model_requests

**Случай карты: «recent_model_requests: что прислал клиент» (`diag-requests`).**

`/api/v1/diag/summary` отдаёт `recent_model_requests` — кольцо последних 32
записей на процесс. В записи есть `requested` (поля `num_ctx`, `parallel`,
`batch_size`, `gpu_layers`, `kv_cache_type`, `flash_attn`, `use_mmap`,
`advanced`, а также сырые `think`, `chat_template_kwargs`, `reasoning_effort`),
`reasoning` (`effective`, `source`), `identity` и итог маршрутизации
(`backend`, `status`, `stage`, `duration_ms`). Дополнительно записываются
`decision` (например, `owner_shape_reload`, `owner_window_new_copy_loading`,
`preflight_reload`, `owner_shape_busy`), `load_origin`, `resolved` (финальные
значения параметров), `resolved_from` (источник каждого параметра) и `owner`
(чат-владелец копии). У каждого поля есть `present`,
поэтому `false` и `0` отличимы от «не прислали». Запись создаётся на входе и
обновляется тем же `request_id`; `decision`, `owner` и `resolved` дописываются
через `updateModelRequestDiagR910Ctx` даже при выключенной трассировке, а
финальные `status`/`backend` без трассировки могут остаться пустыми. Текст
сообщений не сохраняется.

### 7.2. model_ownership

**Случай карты: «model_ownership: кто владеет копией и до когда» (`diag-ownership`).**

`/api/v1/diag/summary` отдаёт `model_ownership` — стабильно отсортированный
список записей `backend|model`: `backendId`, `model`, `chatId`, `chatKey`,
`chatSource`, `clientKey`, `clientSource`, `since`, `lastSeenAt`, `leaseUntil`,
`reasoningOverride`, `reasoningSource`, `reasoningUpdatedAt`, `shapeChangedAt`,
`shapeParams`, `shapeGpuLayers`, `shapeGpuLayersEffective`. Успешная выгрузка (ручная или idle-reclaim) снимает запись; claim
до асинхронной загрузки может остаться после её провала. Записи подгружаются из
`model-owners.json` на старте и переживают рестарт; потребитель всё равно обязан
сверять их с фактически загруженной моделью.

### 7.3. sessions и chat-поля

**Случай карты: «sessions: chatId, chatKey, chatSource, hasActiveStream» (`diag-sessions`).**

`GET /api/v1/sessions` отдаёт по каждой сессии прежние поля и новые `chatId`,
`chatKey`, `chatSource`, `hasActiveStream`. С R910 добавлены
`modelOwnerChatId`, `modelOwnerChatKey`, `modelOwnerChatSource`,
`modelOwnerLeaseUntil` и `isModelOwner`: владелец копии backend+model этой
сессии. WebUI Monitor показывает бейдж «владелец» только у чата, чей `ChatKey`
совпал с владельцем; остальные чаты на той же копии его не получают. В той же
строке доступны ручные кнопки назначения и освобождения владельца (см. §5.7).
Снимки
берутся под блокировкой (`GetSessionSnapshotsR910` → `GetAllSnapshots`) и затем
обогащаются ownership-полями. Chat-поля появляются и при создании сессии, и когда
identity чата сохраняется позже. Это идентификаторы
группировки, а не содержимое промпта.

### 7.4. Provenance загрузки

**Случай карты: «Provenance загрузки: источник каждого параметра» (`diag-provenance`).**

`RecordLoadProvenance` сохраняет для пары backend+model карту
«параметр → {value, source}». Источники: `request`, `profile`,
`default_profile`, `backend`, а с R910 также `autoload_policy` и `builtin`.
`LoadProvenanceJSON` отдаёт её API/UI, в частности в параметрах загруженных
моделей. Слои измеряются сравнением снимков до и после применения, поэтому
профильный fallback не подписывается как `request`, а незаполненное поле
остаётся `backend`.

## 8. Ограничения текущего этапа

**Случай карты: «Границы этапа: что пока не сделано» (`limits`).**

- Владелец не меняет `num_ctx` и `parallel` через owner-shape и не умеет
  уменьшать окно: рост окна идёт штатным preflight/R385, параллельность —
  оператор. `gpu_layers` меняется только явным неотрицательным числом; `-1`/`-2`
  (все слои/auto) остаются за preflight/R900/оператором. Non-owner window
  preflight больше не перезагружает чужую копию:
  primary-путь поднимает новую копию или возвращает структурированный 503,
  legacy/reactive возвращают структурированный конфликт. Автоматического
  подбора параметров под конкретную свободную копию по-прежнему нет.
- Shape-изменение работает через обычный inference-запрос, через
  `POST /api/v1/model-ownership` с `action=shape` и через кнопку `shape` в строке
  владельца Monitor; отдельного shape-эндпоинта нет. Для
  `flash_attn`/`use_mmap`/`advanced` текущее состояние должно быть известно
  воркеру (runtime config и `/api/models`).
- `placementPolicy` и безопасные model-level advanced-дефолты, которые раньше
  могли приходить из worker env (`offload_kqv=true`,
  `rope_scaling_type=none`, YaRN `ext/attn/beta-fast/beta-slow = 1/1/32/1`),
  теперь получают скомпилированные дефолты балансера при клиентской
  автозагрузке, если профиль/запрос их не задали. Остальные advanced-поля
  (`n_threads_batch`, `load_mode`, `op_offload`, `kv_unified`, `swa_full`,
  `no_perf`, `n_rs_seq`, `ctx_type`, `pooling_type`, `yarn_orig_ctx`) без
  профиля/запроса остаются worker-решениями. Hardware/runtime env
  (`CPPWORKER_N_THREADS`, `CPPWORKER_NUMA`, `CPPWORKER_USE_MLOCK`,
  `CPPWORKER_MAIN_GPU`, `CPPWORKER_SPLIT_MODE`, `CPPWORKER_TENSOR_SPLIT`,
  `CPPWORKER_RPC_*`) намеренно не отправляются балансером. Worker env для
  `CPPWORKER_ROPE_FREQ_BASE/SCALE`, `CPPWORKER_ROPE_SCALING_TYPE/FACTOR`,
  `CPPWORKER_NO_KV_OFFLOAD` и `CPPWORKER_RMS_NORM_EPS` C-мост сейчас не
  форвардит; клиентская автозагрузка от них не зависит. Отдельная
  pre-existing граница: C-мост не прокидывает `rope_freq_base/scale`,
  `rope_scaling_factor` и `rms_norm_eps`; это не решается встроенными
  дефолтами и требует отдельной работы с мостом.
- WebUI Monitor показывает владельца копии бейджем и даёт кнопки
  «назначить/освободить владельца» (см. §5.7), а у владельца — кнопку `shape` с
  формой shape-полей (см. §5.5); аренда и выгрузка идут через обычные механизмы.
- Аренда участвует только в idle-reclaim, но не в вытеснении/приоритете выбора
  копии. Записи владения теперь персистентны (`model-owners.json`), но могут
  остаться после провалившейся асинхронной загрузки; lease-обновления попадают
  на диск с частотой не чаще раза в минуту и на graceful shutdown.
- Структурированный `blocking[]` есть для owner-shape (`owner_shape_busy` и
  ошибки reload), для окна preflight/context-growth и для ожидания слота
  (backend_rejections + blocking). Автоматического подбора параметров под
  конкретную свободную копию со свободными слотами пока нет; shape меняется
  через `action=shape`, форму Monitor или inference.
- Ручная или предзагруженная копия не получает владельца, пока её не перезагрузит
  чат; смена разговора без переиспользования `sessionID` (R252) создаёт новый
  ключ и не переносит владельца.
- Owner-default — только булев `think`; уровень усилия не хранится. Он не
  применяется на `/api/generate` и `/v1/completions`, явный сигнал клиента
  всегда главнее.
- `recent_model_requests[].reasoning.effective` считается по приоритету
  OpenAI-алиасов и на нативной поверхности является кандидатом, а не
  гарантированно применённым значением; owner-инъекция учитывает поверхность.
- Диагностическое кольцо хранит последние 32 записи и живёт в памяти процесса;
  карта владения не ограничена и сериализуется в `model-owners.json` (без текстов
  промптов), но её размер на диске отдельно не ограничен.

## 9. Проверка и ссылки

- Карта: [scheme-model-policy.json](../../webui/docs/scheme-model-policy.json).
- Ратчет: [scheme-model-policy-r910.test.js](../../webui/tests/scheme-model-policy-r910.test.js).
- Ключевые Go-тесты: `internal/balancer/client_autoload_policy_r910_test.go`,
  `internal/balancer/chat_identity_r910_test.go`,
  `internal/balancer/autoload_ownership_r910_test.go`,
  `internal/balancer/session_owner_r910_test.go`,
  `internal/balancer/model_request_diag_r910_test.go`,
  `internal/balancer/model_request_diag_enrich_r910_test.go`,
  `internal/balancer/reasoning_request_r910_test.go`,
  `internal/balancer/owner_shape_params_r910_test.go`,
  `internal/balancer/owner_window_preflight_r910_test.go`,
  `internal/balancer/owner_window_legacy_r910_test.go`,
  `internal/balancer/reclaim_idle_r901_test.go`,
  `internal/balancer/cold_load_placement_r659_test.go`,
  `internal/balancer/model_copy_window_r118_test.go`.
- Запуск карты: `node webui/tests/scheme-model-policy-r910.test.js`; рядом
  `node webui/js/modules/scheme-canvas.test.js` и
  `python scripts/verify-doc-pairs.py`.
