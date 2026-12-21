# Архитектурные блоки loop safety и model-facing контуров

**Статус:** предложенный порядок пройден с оговорками. L1 закрыт по
D-L1-1..D-L1-4 и live; D-L1-5 (read-only классификация R898) принят:
explicit metadata + name-fallback. P1:
контракт/helper/тесты/Qwen3.8 live готовы; Qwen4 проверяет пользователь
(второй стенд отсюда недоступен). T1 builder/тесты
готовы; T1b потоковый server-tool loop закрыт и live; `LB_ONE_INFERENCE=1`.
V1 и D1 закрыты в коде/тестах; live invalid V1 проверен (422 + NDJSON/SSE).
D-L1-5/D1 worker-образ ещё не раскатан: direct Docker Hub pull CUDA base
сработал, но полная CUDA-сборка R1080 прервана на 30% (долгая); текущий worker
r1067. M1: 9B/4B forced tool probes и 9B R776
same/polling выполнены; Qwen4 на
стенде нет. D-PM-1 принято (backend-wide throttle 0=auto). PM Stage 1
(core/keyed queue/selectors/WebUI) и live на 9B+4B; Stage 2 закрыт: окно,
reload-циклы, reload_pending-consumer, growth guard и destructive guards по
целевой модели; Stage 3 integration `/api/chat`+`/v1` live и WebUI закрыты.
PM Stages 0–3 закрыты. 4B R776 same/polling после T1b закрыт. D-L1-5 закрыт
(explicit metadata + name-fallback). D1 retry-свитч удалён (использовался только
как исторический env-выключатель). V1 live invalid проверен (nonstream 422,
stream error-кадры); `/v1` stream fix R1090. Qwen4-проверку пользователь берёт
на себя (второй стенд отсюда недоступен). `tools_thinking` отдельно не
прогнан; cppworker-образ с D-L1-5/D1 ждёт
успешной сборки (registry timeout).

## Общий план продолжения (2026-12-21)

Этот раздел объединяет остатки текущего плана с новым замечанием:
**две модели на одном cppworker под управлением балансера должны иметь
раздельный допуск, очередь и state, а не один backend-слот**. Отдельный
детальный план нового блока:
[2026-12-21-per-model-slot-admission.ru.md](2026-12-21-per-model-slot-admission.ru.md)
(открыт, код/тесты/стенд не менялись). Файл принадлежит параллельной сессии;
здесь он не переписывается, а сводится в общую очередь.

### Приоритет 0 — T1b: streaming server-tool loop (закрыт)

Было: `LB_ONE_INFERENCE=0`; `/api/chat` видел 6 клиентских tools, `/v1` — 9.
При `1` generic `/api/chat` с UniMate-целью уходил в `runImageToolLoopOllama`
(non-stream `postOllamaChat` без session/policy headers), теряя streaming и
R776. Direct worker блокировал 4-й вызов, через balancer с flag=1 — нет.

- [x] Streaming first turn (`runOllamaStreamingFirstTurnR1070`): контент-кадры
  идут клиенту сразу, финальный tool_calls-кадр удерживается; server-tool
  исполняется после streamed `tool_calls`, follow-up добавляется как
  continuation.
- [x] `postOllamaChat`/`postOllamaChatStream` пробрасывают `X-Session-ID`,
  `X-OllamaLegion-Runtime-Policy`, `X-Request-ID` (общий
  `copyLoopWorkerHeadersR1070`).
- [x] R298 watch подключён к streaming-пути; registry обновлён.
- [x] Live `balancer:r1070` + `cppworker:...-r1067`, flag=1: R776 блокирует
  4-й одинаковый вызов; `list_animation_rigs` исполнен UniMate-циклом и
  возвращён в финальном тексте; фактический prompt — 9 имён; streaming-ответ
  (3 кадра) без утечки server tool call.
- [x] `LB_ONE_INFERENCE=1` возвращён после T1b.

### Приоритет 1 — PM: per-model admission на одном бэкенде

Почему следующим: это **корневой дефект маршрутизации/допуска**, доказанный
кодом, независимо от T1b. Воркер считает слоты на модель, а балансер — один
`ActiveReqs`/очередь на бэкенд; поллер берёт `max` слотов вместо состава
моделей. Две модели A и B с `parallel=1` сериализуются, хотя обе свободны.
Дополнительно смешаны `LastKnownNCtx`, reload-циклы, `reload_pending` и
guard'ы роста окна.

- [x] **Этап 0:** артефакт `TestR1071_TwoModelsOneSlotEachDoNotSerialize`:
  один бэкенд, A и B с `max_slots=1`; после правки оба получают слот, второй
  A — нет. Реального падения процесса не было; crash-evidence не требуется.
- [x] **Решение D-PM-1 (принято пользователем 2026-12-21):**
  `RuntimeMaxConcurrentRequests` остаётся отдельным backend-wide верхним
  троттлингом; `0=auto`. Capacity модели берётся из слотов модели и не
  заменяется лимитом оператора.
- [x] **Этап 1:** слоты каждой модели (`RuntimeModelSlotsByModel`), сумма в
  `RuntimeModelSlots`, per-model `ActiveReqsByModel`,
  `tryAcquireSlotForModel`/lease/`releaseSlotForModel`, проброс модели через
  admission/native/OpenAI/multi-queue, ключ очереди `(backend, model)` и
  per-model загрузка/`leastconn` в селекторах выполнены;
  `runtimeModelSlotsByModel` отдаётся в API; ожидающие B не стоят за A.
  WebUI «Лимиты бэкендов» показывает слоты по моделям в ячейке и tooltip;
  `modern-ui.js` пересобран.
- [x] **Этап 2:** `LastKnownNCtx` и счётчик reload-циклов переведены на
  `(backend, model)` (`Set/LastKnownNCtxForModel`,
  `RecordCycleAttemptForModel`, `IsCycleDetectedForModel`,
  `ResetCycleCounterForModel`); production-чтения/записи в preflight, reload
  wait, handlers, owner shape и unload обновлены; legacy backend-wide getter
  оставлен для совместимости только при отсутствии model-entry. Артефакт
  `TestR1072_LastKnownNCtxIsPerModel`. `growthBlockersR288` проверяет активные
  стримы целевой модели (`TestR1072_GrowthGuardUsesTargetModel`);
  `waitStreamsIdleR271` и `guardModelOpR292` ждут только стримы целевой модели
  (R292 обновлён: стрим m2 не блокирует unload m1). Worker сохраняет
  single-flight загрузки и одно поле `reload_pending`; sync preflight сверяет
  `reload_pending.model` с целевой моделью (`reloadPendingForModelR1072`,
  тест `TestR1072_ReloadPendingOnlyBlocksSameModel`), поэтому reload B не
  блокирует запрос к уже загруженной A.
- [x] **Этап 3:** unit-тесты Stage 0–2; live на двух моделях с временным
  backend-wide лимитом 2: `/api/chat` 9B (0.47 c) и `/v1/chat/completions` 4B
  (8.65 c) прошли одновременно без admission-очереди; первый прогон `/v1` 4B
  дал пустой ответ модели (не admission), повтор с простым промптом — 353 B,
  `ok=true`. Лимит возвращён в 1. WebUI slots view и CHANGELOG обновлены;
  PM Stages 0–3 закрыты.
- [ ] Не считать `max` слотов суммой без per-model счётчика и не поднимать
  `parallel` как обход; не убирать R271/R292.

### Приоритет 2 — остаточные проверки loop/schema

- [x] **D-L1-5:** read-only классификация R898: явные
  `annotations.readOnlyHint`/`readOnlyHint` (tool/function) авторитетны,
  name-fallback сохранён для клиентов без metadata; тесты
  `TestD_L1_5_ExplicitReadOnlyHint`,
  `TestD_L1_5_CustomReadToolCycleNeedsMetadata`.
- [ ] **R891/R890:** остаются off/shadow; любое включение reset — отдельный
  live A/B и policy-контракт.
- [x] **V1 live invalid:** принудительный const-mismatch на 9B:
  `/api/chat` и `/v1` nonstream — 422 `tool_schema_invalid` + violations;
  `/api/chat` stream — NDJSON error frame без `tool_calls`; `/v1` stream —
  SSE `finish_reason:error` с `tool_schema_invalid`/violations, без пустого
  completion. Обнаруженный баг буферизованного OpenAI-loop исправлен R1090
  (`synthesizeChatSSEErrorR1090`).
- [x] **4B R776:** повторён после T1b (flag=1, r1078): same 3/4, changing 4/4.
- [x] **M1 Qwen4-35B:** пользователь разрешил проверку на втором стенде и
  проводит её сам: стенд с рабочей машины недоступен. Наша сторона — код/тесты
  Qwen3.8/4B; Qwen4 live остаётся за пользователем.
- [ ] **M1 `tools_thinking=on/off`:** отдельный контролируемый env-прогон.
- [x] **D1:** исторический env-выключатель `CPPWORKER_STRICT_ARGS_RETRY`
  удалён (пользователь: «если не используется — убрать»); repair-попытка —
  часть V1-контракта.

### Рекомендуемый порядок и развилки

1. T1b — закрыт: flag 1, streaming/R776 и managed tool loop проверены.
2. PM Stage 0 + D-PM-1 — до любой правки admission; затем PM Stages 1–3.
3. Остаточные loop/schema/4B/Qwen4 проверки.
4. D1-хвост закрыт: удалён исторический retry-env.

PM можно начинать с уровня фикстуры и решения D-PM-1; код затрагивает
balancer и должен интегрироваться последовательно. Второй стенд,
`parallel`-обходы и новые guard'ы в план не входят.

## L1 — Loop Safety Contract

- [x] Новый нормативный контракт:
  [loop-safety-contract.ru.md](../architecture/loop-safety-contract.ru.md) /
  [EN](../architecture/loop-safety-contract.md).
- [x] Conformance-фикстура остаточного паттерна второго стенда:
  `TestL1_SecondStandResidualPattern` (2 доставленные пары + synthetic guard;
  R898 не срабатывает, R890 видит clean_reset candidate, R887 удаляет guard,
  сохраняя успешные пары).
- [x] Решения D-L1-1 (R776 учитывает последние два результата), D-L1-2
  (`(model, X-Session-ID)` + fallback), D-L1-3 (R898 только циклы/read-only),
  D-L1-4 (R891 off, policy в system, marker удалён) — приняты пользователем
  2026-12-21.
- [x] R776: polling по последним двум наблюдениям, session-scoped state;
  `X-Session-ID` передаётся балансером в воркер; тесты
  `TestR1064_R776SessionScope`,
  `TestR1064_R776PollingResetsCounterAndStableTailCountsAgain`,
  `TestR1064_LoopSessionKeyFromHeader`.
- [x] R898: consecutive-ветка удалена; `TestR898_ConsecutivePairsAreNotFullHistoryLoop`.
- [x] R891: `[BRIDGE RESET R891]` удалён; политика reset в system; тесты R891
  обновлены.
- [x] D-L1-5: explicit read-only metadata на tool/function + name-fallback;
  явный `false` перекрывает fallback; тесты D-L1-5 добавлены.
- [x] Собрать/раскатать `balancer:r1064` (commit `eef94a3c`) и
  `cppworker:gpu-muse15-cd2112-r1064` (commit `50948dc6`), live-проверить
  session isolation R776 и polling:
  - две разные беседы (разные system/первый user) получили разные
    `X-Session-ID`; в первой четвёртый одинаковый вызов (limit=3) заблокирован,
    первая попытка второй прошла tool_calls;
  - 4 одинаковых вызова с меняющимися результатами — все 4 доставлены
    (output-aware polling);
  - явный `X-Session-ID` также изолирует состояние; `LB_ONE_INFERENCE` оставлен
    `0`;
  - `[BRIDGE RESET R891]` отсутствует в user/tool; R891 по-прежнему off.
  Финальный коммит L1 — `eef94a3c` и последующий docs-коммит.

## P1 — Prompt Instruction Channel

- [x] Инвентаризация model-facing источников: новый контракт
  [prompt-instruction-channel.ru.md](../architecture/prompt-instruction-channel.ru.md)
  / [EN](../architecture/prompt-instruction-channel.md).
- [x] `[BRIDGE RESET R891]`: удалён из user-сообщений, политика reset — в
  system (R1064; тесты R891).
- [x] Единый helper `appendSystemPolicyR1065`: R445, R455/R456/R457, R1049,
  R832, schema-repair и R891 добавляют политику только в system; тесты
  `TestR1065_*`.
- [x] Qwen3.8 live: после раскатки `cppworker:...-r1065` в prompt-last с
  упавшей командой R455-политика находится в system; `[BRIDGE GUIDANCE]` и
  `[BRIDGE RESET]` — 0; клиентский user/tool сохранён.
- [x] Qwen4 на втором стенде: пользователь разрешил проверку и проводит её
  сам (стенд отсюда недоступен); наша сторона не запускала второй стенд.

## T1 — Tool Surface Single Path

- [x] Один общий builder состава server-tools:
  `internal/balancer/server_tools_r1066.go`; поверхностные инжекторы image и
  UniMate сохранены. Handler `/v1/chat/completions`, handler `/api/chat` и
  generic `/api/chat` используют один `injectServerToolsR1066`.
- [x] `chooseGenericImageToolR493` стал image-only view того же builder;
  расхождение 6/7/9 больше не может появиться из двух композиций.
- [x] Решение пользователя (первичное): на текущем стенде `LB_ONE_INFERENCE=1`;
  дефолт реестра остаётся `0` как явный операторский rollback.
- [x] Live-проверка после раскатки `balancer:r1066` (commit `88033ead`) и
  `cppworker:gpu-muse15-cd2112-r1065` (commit `6891701d`): `LB_ONE_INFERENCE=1`
  через compose; `/api/chat` и `/v1/chat/completions` с 6 клиентскими tools
  показали в фактическом `prompt-last.txt` ровно 9 уникальных имён (6 + 3
  UniMate), headers `X-Unimate-Tool` — 3 имени; дефолт реестра оставлен `0`.
- [x] **T1b:** регрессия при `LB_ONE_INFERENCE=1` (non-stream loop без
  session/policy headers) исправлена потоковым first turn; live R776, streaming
  и managed tool loop проверены; флаг снова `1`.

## T1b — Server-tool loop в streaming-пути (закрыт)

- [x] Не форсировать nonstream, если модель не вызвала server tool; исполнять
  server-tool loop после streamed tool_calls.
- [x] Пробрасывать `X-Session-ID`, `X-OllamaLegion-Runtime-Policy`,
  `X-Request-ID` в `postOllamaChat`/loop-запросы.
- [x] Сохранить streaming, V1 schema validation и R776 на пути с внедрёнными
  server tools; live 6+3 + R776 + managed `list_animation_rigs` проверены.
- [x] `LB_ONE_INFERENCE=1` возвращён; default реестра остаётся 0.

## V1 — JSON Schema Validation Contract

- [x] Решение пользователя: валидировать **все** tools с разбираемой схемой
  (поддерживаемое подмножество); `strict:true` — только client hint.
- [x] Решение: после repair-попытки — **явная ошибка клиенту**, невалидный
  tool call не отдаётся.
- [x] Контракт [schema-validation-contract.ru.md](../architecture/schema-validation-contract.ru.md)
  / [EN](../architecture/schema-validation-contract.md): supported subset,
  type-массивы, anyOf/oneOf, форма ошибок 422/NDJSON/SSE.
- [x] `toolCallViolationsR1067` для всех tools; проверка в `/api/chat`
  stream/nonstream и `/v1/chat/completions` stream/nonstream; ошибки через
  `tool_schema_error_r1067.go`.
- [x] Тесты `TestV1_NonStrictToolValidated`, `TestV1067_TypeArrayAndOneOf`,
  `TestV1067_ExplicitErrorWritersDoNotEmitToolCalls`; старые R247-тесты
  переведены на all-tools семантику.
- [x] `cppworker:gpu-muse15-cd2112-r1067` (commit `8c44135c`) раскатан,
  healthy; полный `go test -tags llama_stub ./cmd/cppworker` — OK.
- [x] Live-проверка принудительно невалидного вывода: const-mismatch, 9B;
  422 nonstream, NDJSON/SSE stream; R1090 сохраняет `tool_schema_invalid` в
  buffered OpenAI SSE.

## D1 — Documentation/API Sync

- [x] API-документация: `/assistant-policy`, `/runtime-policy` добавлены в
  матрицу и разделы `docs/api/api.{ru,en}.md`.
- [x] policy/session headers в balancer↔cppworker contract §10.4
  (`X-OllamaLegion-Runtime-Policy`, `X-Session-ID`, `X-Request-ID`).
- [x] `LB_ONE_INFERENCE` в `internal/settings/builtin.go` описывает image+UniMate
  и общий builder; feature-switches фиксирует дефолт 0 и текущий стенд 1.
- [x] `CPPWORKER_TURN_POLICY` docs приведены к коду (`on` тоже shadow, действие
  только через R891); `LB_IMAGE_TOOL_INJECT`/retry-свитч отражены в
  feature-switches.
- [x] Docs gates — 0/0/0; коммит `a2fcedfb`; `balancer:r1068` (commit
  `a2fcedfb`) раскатан на текущем стенде.
- [x] Исторический `CPPWORKER_STRICT_ARGS_RETRY` удалён: не использовался на
  стенде и был только env-выключателем repair-попытки; V1-контракт больше не
  имеет этого переключателя. `feature-switches` и schema-contract обновлены.

## M1 — Model / Reasoning Characterization

- [x] Qwen3.8-9B forced tool call, temperature=0, `think:false`/`true`: в обоих
  случаях `done_reason=tool_calls`, tool_calls=1, content=0, видимый thinking=0;
  вызов `run_commands` с точной командой.
- [x] Qwen3-4B-Instruct-2507-Q4_K_M: те же forced tool calls, `think:false`/`true`:
  `done_reason=tool_calls`, tool_calls=1, content=0, видимый thinking=0. 4B
  загружается дольше 9B; после загрузки think=false/true — короткие вызовы.
- [x] 9B same args/same result: 3 доставки, 4-й блок (R776, flag0); 9B same
  args/changing result: 4/4 доставлены (output-aware polling). [L1 evidence]
- [x] Qwen4-35B: на текущем стенде модели нет; пользователь разрешил проверку
  на втором стенде и проводит её сам (стенд отсюда недоступен).
- [x] 4B R776 same/polling после T1b (`LB_ONE_INFERENCE=1`, balancer r1078):
  same args/same result — 3 доставки, 4-й blocked; changing result — 4/4
  доставлены (output-aware polling). Первичный flag1-прогон был confounded
  non-stream loop и заменён этим.
- [ ] `tools_thinking=on/off`: клиентский `think` проверен; отдельный env-режим
  и видимость reasoning на 4B/9B требуют отдельного контролируемого прогона.

## Ссылки

- [L1 contract (RU)](../architecture/loop-safety-contract.ru.md)
- [L1 contract (EN)](../architecture/loop-safety-contract.md)
- [AGENTS.md](../../AGENTS.md)
- [Agent Tool Contract (RU)](../architecture/agent-protocol-contract.ru.md)
- [Предыдущий R1063](2026-12-21-loop-guard-fourth-attempt.ru.md)
