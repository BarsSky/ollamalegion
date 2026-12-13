# Действия балансера: что ожидается в каком случае (R841)

Карта поведения. Задача документа и одноимённой вкладки в WebUI
(`Схема работы` → вкладка **«Действия балансера»**) — за минуту локализовать
дефект: найти случай, сверить **ожидание** с **фактом** (лог/поле), затем открыть
код и тест, которые это поведение закрепляют.

Интерактивная версия: `scheme.html#scheme-balancer` (рядом с вкладкой
«Жизненный цикл запроса», R402).

> Единственный источник структуры — `webui/docs/scheme-balancer.json`
> (его читает вкладка). Таблицы ниже собраны из него, поэтому «случай» в
> документе и на вкладке называется одинаково. Правишь карту — правь JSON и
> документ вместе: тест `webui/tests/scheme-balancer-map-r841.test.js` следит,
> чтобы они не разъехались.

## Итог правок R824–R841 (что именно закреплено)

| Правка | Что исправляет | Проверка (тест / маркер) |
|---|---|---|
R824/R828 | донор по факту узла не выбирается исполнителем и не получает перенос модели | `donor_self_declared_r824_test.go:: TestR828_SelfDeclaredDonorIsNotExecutor` |
R827 | после снятия удержания в content не уходит хвост разметки вызова | `chat_stream_hold_seal_r827_test.go`, маркер `content_sealed` |
R829 | `gpu_idle` не считается троттлингом (52 °C — норма) | `webui/tests/monitor-gpu-throttle-r829.test.js` |
R830 | хвосты утёкшей разметки убираются из истории ассистента | `history_hygiene_r830_test.go:: TestR830_PureMarkupFragmentDropped` |
R831 | результаты инструментов идут нативно (`role=tool` → `<tool_response>`) | `tool_history_standalone_r831_test.go:: TestR831_StandaloneTemplateGetsNativeToolResults` |
R832 | ход без вызова после «продолжи» получает упреждающую подсказку | `turn_guard_r832_test.go:: TestR832_ContinuationAfterCallelessTurnGetsHint` |
R833 | потолок окна загрузки (65536 → 32768 = 34/34 слоя, 169 с → 5.8 с) | `nctx_cap_r833_test.go:: TestR833_ContextSizeCapped` |
R834 | план lazy-load считает ЭФФЕКТИВНЫЙ KV и отдаёт слои llama.cpp | `lazyload_layers_r834_test.go:: TestR834_AutoLayersForFitStages` |
R835 | перезагрузка окна балансером не навязывает число слоёв | `nctx_reload_layers_r835_test.go:: TestR835_FitStagesSendAuto` |
R836 | замер: префикс-KV на гибридной памяти не переиспользуется (вывод — в `prefix-cache.ru.md`) | `docs/architecture/prefix-cache.ru.md` |
R838 | сжатие истории (R864: только тела аргументов ЗАКРЫТЫХ вызовов, результаты инструментов не усекаются, активная цепочка не трогается) | `history_compact_r838_test.go:: TestR864_ClosedTurnsCompactedResultsKept` |
R839 | сжатие включается по ФАКТУ (мост наблюдал неудачный откат), а не по имени модели | `history_compact_r838_test.go:: TestR839_AutoModeByObservedReuse` |
R840 | подменный chat-шаблон: переиспользование префикса и на гибридной модели (6-7×) | `chat_template_override_r840_test.go:: TestR840_FileReadAndReload` |
R841 | эта карта: вкладка в WebUI + документ + ratchet «карта ↔ код» | `webui/tests/scheme-balancer-map-r841.test.js` |
R863 | загрузки моделей — на томе моделей (`<modelsDir>/.downloads`), не в слое контейнера | `internal/cppbackend/config_downloads_r863_test.go:: TestR863_ResolveDownloadsDir` |
R864 | (1) reasoning из истории восстанавливается в промпте; (2) пропуск reload «окно уже покрыто» — success, а не 503; (3) 409 на tool-ходе не рвёт цепочку | `cmd/cppworker/handlers_chat_reasoning_r864_test.go:: TestR864_ReasoningRestoredInPrompt`<br>`internal/balancer/nctx_reload_wait_serve_r771_test.go:: TestR864_WindowCoversTargetIsServedNot503` |

## Как пользоваться

1. Клиент жалуется: «долго», «оборвалось», «модель не загрузилась», «ответ не тот».
2. Открываем вкладку «Действия балансера», находим случай по симптомам.
3. Сверяем: строка в логе (колонка «Маркеры в логе») и поле в `/api/models` или
   `/api/v1/backends` должны соответствовать ожиданию.
4. Не соответствует — открываем «Код» и «Проверка» (тест). Если тест зелёный, а
   факт другой — расхождение в ДАННЫХ (окно, VRAM, конфиг), а не в логике; если
   тест красный — регрессия логики.

## Опорные живые цифры (RTX 3070 8 ГБ, Qwen3.8-9B Q4, kv=q8_0)

- окно 65536 → 30/34 слоя в VRAM, первый контент 169 с;
- окно 32768 → 34/34 слоя, первый контент 5.8 с;
- переиспользование префикса: не-гибридная модель — ход 96-110 мс; гибридная —
  1.2-1.4 с (полный префилл), с подменным шаблоном R840 — 152-192 мс.

## 1. Вход — какой маршрут и какие числа пришли от клиента

| Случай | Ожидание | Код | Проверка | Маркеры в логе |
|---|---|---|---|---|
| POST /api/chat (Ollama) | Клиент присылает model, messages, stream, options.num_ctx, num_predict, tools[]. Ожидание: NDJSON-поток; content идёт дельтами, tool_calls — отдельным финальным кадром, done:true + done_reason. Cline по умолчанию ходит сюда (провайдер Ollama). | `cmd/cppworker/handlers_chat.go: handleChat`<br>`internal/balancer/llamacpp_transport.go: proxyRequestLlamaCpp` | — | `/api/chat stream response summary` |
| POST /v1/chat/completions | OpenAI-совместимый маршрут: переводится в нативный запрос тем же путём (tools, stop, num_ctx). Ожидание: SSE с delta.content / delta.reasoning_content; tool_calls в delta (один кадр). | `internal/balancer/llamacpp_translate_req.go`<br>`cmd/cppworker/handlers_openai_chat.go: handleV1ChatCompletions` | — | `handleOpenAIChatCompletions` |

## 2. Предохранители — что отклоняется или воспроизводится до апстрима

| Случай | Ожидание | Код | Проверка | Маркеры в логе |
|---|---|---|---|---|
| Повтор того же тела | Ожидание: идемпотентный повтор НЕ считается расхождением; повторная генерация по тому же телу помечается в логе (R758), клиент получает 409 только когда это уже явный цикл. Смотреть: repeat_count и first_at/last_at в строке R758. | `internal/balancer/request_repeat_guard.go`<br>`internal/balancer/context_guard.go` | `internal/balancer/disk_load_failure_r758_test.go:: TestR758_RepeatTrackerCountsSameBody` | `R758: клиент ПОВТОРЯЕТ тот же запрос` |
| Расхождение контекста | Балансер помнит ответ ассистента за ход. Если клиент прислал ДРУГОЙ ответ за тот же ход — это assistant_modified. Ожидание: 409 assistant_modified с подсказкой и заголовком X-Context-Divergence-Accept (осознанно принять расхождение). | `internal/balancer/context_guard.go: ctxReasonAssistantModified` | `internal/balancer/context_guard_r765_test.go:: TestR765_SameTurnReplayIsNotDivergence` | `assistant_modified` |
| Circuit breaker загрузки | После серии неудачных загрузок модели на бэкенде балансер не долбит апстрим, а отвечает 503 с Retry-After. Ожидание: причина с числами в логе, повтор — после истечения окна. | `internal/balancer/llamacpp_backend_helpers.go: shouldSkip` | — | `circuit breaker open` |

## 3. Выбор бэкенда — куда уйдёт запрос и почему

| Случай | Ожидание | Код | Проверка | Маркеры в логе |
|---|---|---|---|---|
| Выбор бэкенда | Считаются активные запросы и вместимость (max_slots), загрузка, наличие модели и совместимость окна. Донор (по роли R304 или по факту узла R824/R828) НЕ выбирается исполнителем: у него нет своей копии модели. | `internal/balancer/donor_exclusive.go: cannotHostModelR304`<br>`internal/balancer/backend_selector.go` | `internal/balancer/donor_self_declared_r824_test.go:: TestR828_SelfDeclaredDonorIsNotExecutor` | `selectBackend` |
| Окно клиента против загруженного | Резолвер берёт num_ctx из тела, поднимает до окна слота и НЕ опускает ниже загруженного. Ожидание: X-Cpp-Ctx — верхний предел; эффективное окно = min(клиент, загруженное). | `internal/balancer/num_ctx_resolver.go: ResolveNumCtx` | — | `ResolveNumCtx` |

## 4. Загрузка и окно — что грузим, с каким окном и раскладкой

| Случай | Ожидание | Код | Проверка | Маркеры в логе |
|---|---|---|---|---|
| Модель не загружена → lazy-load | План считает адаптивная стратегия: тип KV берётся ТОТ ЖЕ, что применит загрузка (эффективный), иначе план считал KV по f16 и резал слои. Раскладку слоёв по умолчанию выбирает llama.cpp (gpu_layers=-1): он считает по фактическим буферам, а не по размеру .gguf. Ожидание: offloaded N/N (все слои), в логе planned_gpu и auto_gpu=true. | `cmd/cppworker/lazyload.go: chooseLazyLoadWindow`<br>`cmd/cppworker/lazyload_layers.go: lazyLoadAutoLayersR834` | `cmd/cppworker/lazyload_layers_r834_test.go:: TestR834_AutoLayersForFitStages` | `lazy-load: adaptive SelectStrategy applied` |
| Нужно БОЛЬШЕЕ окно → reload | Перезагрузка запускается только если prompt + n_predict не влезают в загруженное окно. Ожидание: в загрузку уходит gpuLayers -1 (или -2 = AUTO), число слоёв не навязывается балансером. | `internal/balancer/nctx_reload_execute.go: executeAsyncReload`<br>`internal/balancer/nctx_reload_layers.go: reloadGPULayersR835` | `internal/balancer/nctx_reload_layers_r835_test.go:: TestR835_FitStagesSendAuto` | `preflightNCtxReload(async): starting reload` |
| Окно выше потолка оператора | CPPWORKER_MAX_N_CTX режет клиентское окно ДО гейта n_ctx, чтобы гейт видел ровно то, что уйдёт в llama.cpp. Ожидание: requested_window и applied_window в одной строке лога. | `cmd/cppworker/nctx_cap.go: applyNCtxCapR833` | `cmd/cppworker/nctx_cap_r833_test.go:: TestR833_ContextSizeCapped` | `R833: окно загрузки ограничено CPPWORKER_MAX_N_CTX` |
| Не влезает целиком → partial offload | Ожидание: часть слоёв уходит в RAM, и это ВИДНО: gpu_layers_actual < n_layers, offload_degraded=true, offload_note с числами. Диагностика: GPU util падает, CPU растёт; префилл замедляется в разы, когда на CPU остаются слои при большом окне. | `cmd/cppworker/handlers_model_list.go: handleListModels` | — | `partial GPU offload: model does not fit VRAM` |

## 5. Генерация — что держим и что отдаём клиенту

| Случай | Ожидание | Код | Проверка | Маркеры в логе |
|---|---|---|---|---|
| Стрим: удержание и печать | Пока в хвосте возможна разметка вызова, content держится; по таймауту/объёму — снимается и НЕ отдаётся как content (R827). Ожидание: content = только проза; tool_calls — отдельным кадром; в сводке content_sealed/hold_released. | `cmd/cppworker/handlers_chat_stream_generation.go: releaseHoldIfOverdue` | `cmd/cppworker/chat_stream_hold_seal_r827_test.go` | `content_sealed` |
| Инструменты: формат модели | tools[] уходят в chat template; если шаблон их нарисовал — текстовая преамбула не добавляется. Результаты инструментов отдаются НАТИВНО (role=tool → <tool_response>), если шаблон это умеет; плоский вид — только fallback. Ожидание в промпте: <tool_response> N раз, без «tool result (…):». | `cmd/cppworker/template_tools.go: tryRenderToolsPromptR434`<br>`cmd/cppworker/tool_history.go: buildTemplateToolHistoryR831` | `cmd/cppworker/tool_history_standalone_r831_test.go:: TestR831_StandaloneTemplateGetsNativeToolResults` | `R434: prompt rendered with tools in template` |
| Ход без вызова после «продолжи» | Для Cline ответ без tool_calls = «задача завершена». Если клиент просит продолжить, а прошлый ход не сделал ни одного вызова — в system добавляется подсказка продолжать вызовом. Ремонт постфактум невозможен: на no-thinking пути content уже у клиента (R404). | `cmd/cppworker/turn_guard.go: turnGuardHintForR832` | `cmd/cppworker/turn_guard_r832_test.go:: TestR832_ContinuationAfterCallelessTurnGetsHint` | `turn guard hint injected (R832)` |
| Повтор одного и того же вызова | Один и тот же вызов (имя + аргументы) разрешён N раз подряд (CPPWORKER_TOOL_LOOP_LIMIT), затем цикл останавливается текстом-объяснением. R883: объяснение уходит content-дельтой, финальный кадр пуст (`final_content_len=0`), без `tool_calls` — иначе Cline получает два разных текста одного хода и падает на `text part … not found`. Это защита от цикла, а не лечение причины: причину ищем в истории и промпте. | `cmd/cppworker/tool_loop_guard.go: applyToolLoopGuardR776` | `cmd/cppworker/tool_loop_breaker_r883_test.go` | `tool_loop_breaker=true` (плюс `R776: инструмент вызывается повторно …`) |
| Клиент ушёл раньше | Отмена клиента должна останавливать генерацию на воркере, а не оставлять её крутиться. Ожидание: cancel upstream + освобождение слота; в сводке — duration и bytes. | `internal/balancer/cancel_upstream.go` | — | `cancel upstream: генерация отменена на воркере` |

## 6. История и префикс — что попадает в промпт и переиспользуется ли

| Случай | Ожидание | Код | Проверка | Маркеры в логе |
|---|---|---|---|---|
| Утёкшие хвосты разметки | У сообщений ассистента с tool_calls убираются хвосты разметки вызова и обрывки тел (R830) — иначе модель копирует жанр «тело файла в ответе». Границы: проза без tool_calls, system и user не меняются. | `cmd/cppworker/history_hygiene.go: historyHygieneR830` | `cmd/cppworker/history_hygiene_r830_test.go:: TestR830_PureMarkupFragmentDropped` | `R830: хвосты разметки вызова убраны из истории ассистента` |
| Сжатие старых тел (auto) | Сжимаются только тела аргументов ЗАКРЫТЫХ вызовов — стабильным дайджестом `[тело аргумента было передано инструменту: N символов, sha256=…]` без «получи заново». Результаты инструментов НЕ усекаются, активная цепочка (всё после последнего `user`) не трогается: иначе модель повторно читает файлы и повторяет команды («логические повторы», архив A10). Режим auto: включается, только когда мост уже наблюдал неудачный откат префикса. | `cmd/cppworker/history_compact.go: historyCompactR838` | `cmd/cppworker/history_compact_r838_test.go:: TestR864_ClosedTurnsCompactedResultsKept`<br>`cmd/cppworker/history_compact_r838_test.go:: TestR864_NoCompactionInsideActiveChain` | `R838: тела закрытых вызовов сжаты до стабильного дайджеста` |
| Переиспользование префикс-KV | Мост кэширует токены промпта и на следующем ходе откатывает KV до общего префикса. Обычная attention — откат работает (ход ~0.1 с). Гибридная память (qwen35) откат не умеет: каждый ход — полный префилл. Лечится подменным chat-шаблоном (пустой <think> в истории) — R840. | `c/bridge/bridge.c: bridge_prefix_reuse_status`<br>`cmd/cppworker/chat_template_override.go: chatTemplateOverrideR840` | `cmd/cppworker/chat_template_override_r840_test.go:: TestR840_FileReadAndReload` | `partial rollback unsupported`<br>`R840: используется ПОДМЕННЫЙ chat-шаблон` |

## 7. Диагностика — где смотреть факт, а не догадку

| Случай | Ожидание | Код | Проверка | Маркеры в логе |
|---|---|---|---|---|
| Где смотреть факт | /api/models: ctx, gpu_layers_actual, offload_degraded, kv_cache_type — факт раскладки. /api/v1/backends: temperature, throttleReasonsList (gpu_idle — не тревога), activeRequests. request trace: duration_ms, first_byte_ms, bytes — где именно задержка. | `cmd/cppworker/handlers_model_list.go: handleListModels`<br>`internal/api/handlers_backends_list.go` | — | `request trace` |

## Как карта не разъедется с кодом

Вкладка и этот документ — одна и та же карта. Тест
`webui/tests/scheme-balancer-map-r841.test.js` проверяет:

- JSON схемы валиден, стадии, узлы и рёбра согласованы;
- **каждый якорь кода** (`путь: символ`) существует и символ есть в файле;
- **каждый тест** из карточки существует и содержит названную функцию;
- **каждый маркер лога** встречается в коде;
- **каждый случай** из карты упомянут в этом документе своим названием
  (карта и документ не разъезжаются);
- в `scheme.html` две вкладки, canvas переключает наборы данных и умеет
  прямую ссылку `#scheme-balancer`;
- Dockerfile копирует документ в образ (ссылка со вкладки не ведёт в 404).

Так «схема — источник ожиданий» становится проверяемой: если правка ломает
поведение или переименовывает функцию/тест/маркер, тест карты краснеет первым.
