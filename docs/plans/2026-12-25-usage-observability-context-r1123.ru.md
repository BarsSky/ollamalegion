# R1123: контроль вызовов/затрат, понятный 413 и сжатие для клиентов без компакции

**Дата:** 2026-12-25. **Статус:** код, тесты и документация готовы; сборка
образов и пакет переноса — после полного прогона (см. §5).

**Основание:** запрос оператора: нужен контроль всех вызовов клиента и
подагентов (какой запрос, к какому родителю/сессии относится, сколько
потребляет, какой слот занимает), понятный ответ OpenWebUI при 413
`client_context_window_exceeded` и ясность со сжатием контекста для клиентов,
у которых своей компакции нет.

## 1. Наблюдаемость вызовов и затрат

### 1.1. Что было

- `/api/v1/cluster` отдавал активные запросы со слотом, но без токенов;
  завершённые вызовы не сохранялись, кроме per-model счётчика
  `/api/v1/stats/tokens` — без привязки к клиенту, сессии и слоту.
- `recordTokenUsage` не знал request_id: usage воркера нельзя было привязать к
  конкретному вызову, даже если он уже есть в inflight.
- В Monitor не было таблицы активных/завершённых вызовов и расхода по
  клиенту/сессии.

### 1.2. Что сделано

- В `InflightRequest` добавлены `path`, `parentSessionId`, `promptTokens`,
  `completionTokens`, `totalTokens`, `promptTokensSource`, `requestedNCtx`,
  `outputBudget`, `status`, `finishedAt`, `durationMs`. Текст промпта/ответа
  не хранится.
- `inflightRegistry` хранит ограниченную ленту `recentCalls` (128 завершённых
  вызовов), а `serveHTTP` фиксирует финальный HTTP-статус и слот. При наличии
  `X-OllamaLegion-Parent-Session`/`X-Parent-Session-ID` в запись попадает явный
  `parentSessionId`.
- Usage воркера (`prompt_eval_count`/`eval_count` и OpenAI `usage`) теперь
  передаёт request_id в `recordTokenUsageForRequestR1123` и обновляет активную
  запись; источники токенов помечены `estimate`, `tokenizer` или `worker`.
- `Proxy` накапливает `usageByClient`/`usageBySession` (запросы, prompt,
  completion, total, lastSeen) с момента старта; тексты не сохраняются.
  Неуспешные 413/4xx/5xx видны в `recentCalls`, но их токены не входят в
  cost-суммы. Concurrent-доступ — под отдельным `usageMu`.
- `/api/v1/cluster` отдаёт `activeRequestList`, `recentCalls`,
  `usageByClient`, `usageBySession`. Monitor получил панели Active calls,
  Recent calls и Usage (по клиенту и по сессии) с `slot class#index`, окном
  слота, prompt/completion/total, статусом и временем.
- Тесты: `TestR1123_GenericOllamaChatAppliesContextOptimizer` (worker usage
  доезжает до recentCalls), `TestR1123_CallUsageSlotAndTotals`,
  `TestR1123_FailedPreflightNotInCostTotals`, `TestR1123_UsageTotalsBounded`,
  `webui/tests/monitor-usage-calls-r1123.test.js`.

### 1.3. Границы

- Per-call лента и накопленные суммы — только память процесса; рестарт их
  очищает.
- Слот (`slot.ctx`) — окно плана, а не фактическое потребление. Фактическое
  потребление — в токенных полях; `≈` в Monitor означает оценку.
- `parentSessionId` не угадывается по тексту (P-1/P-3). Установленный DSH
  сейчас не отдаёт session-заголовок локальному OpenAI-провайдеру:
  spawn-подагенты видны как отдельные сессии, fork-подагент делит `sessionId`
  с родителем. Для точного родителя нужен явный заголовок от клиента
  (например, будущий DSH-плагин); API к этому готов.
- Внутренние вызовы фоновой сводки R914 (`policy=hybrid`,
  `summary=async`) учитываются в runtime `summaryInputTokens`/
  `summaryOutputTokens`, но пока не входят в per-call ledger. Это отдельный
  шаг, если включать hybrid на стенде.

## 2. Понятный 413

- У всех двух 413-тел (`client_context_window_exceeded` и
  `context_window_exhausted_no_growth_request`) машинный код перенесён из
  `error` в `code`; `error`/`message`/`detail` теперь человекочитаемый текст с
  числами, `reason`/`what_to_do` сохранены.
- `client_context_window_exceeded` получил локализованные RU/EN строки
  (`messages_preflight_nctx.go`) вместо жёстко английского текста.
- Тесты обновлены: проверяют `code`, непустой человекочитаемый `error` и
  наличие `detail`; старые поля-числа сохранены.
- OpenWebUI (нативный Ollama-клиент) отображает заданный `error`, поэтому
  вместо машинного кода покажет объяснение; клиент, которому нужен код, может
  читать `code`.

## 3. Сжатие контекста на generic-пути

- До R1123 R914 вызывался только в handler-путях, поэтому OpenWebUI на
  generic `/api/chat` не оптимизировался даже при `mode=on`.
- Теперь `serveHTTP` применяет R914 к `/api/chat` после выбора бэкенда (и
  возможного R757-переезда) и до слота/preflight; исходное тело остаётся в
  контексте для `context_guard`, `parsed.RawBody` и `r.Body` заменяются на
  компактное, после чего обновляется prompt-оценка активного вызова.
- Дефолт остаётся `mode=off`. Для OpenWebUI:
  - `mode=on` — проще всего; либо `mode=auto` с `X-Client-Name: OpenWebUI` в
    настройках соединения и `OpenWebUI` в `clientsAllow` (по умолчанию бэкенд
    OpenWebUI может слать `aiohttp` User-Agent без `X-Client-Name`);
  - `policy=trim` — детерминированно, без дополнительных вызовов модели;
  - `policy=hybrid` + `summary=async` — фоновая сводка; её токены видны в
    runtime оптимизатора, см. границы §1.3.
- Документация: [context-optimizer.ru.md](../operations/context-optimizer.ru.md),
  [api.ru.md](../api/api.ru.md).

## 4. Проверки

- [x] `go test -tags llama_stub ./internal/balancer -run 'TestR1123_'` —
  зелёный; покрыты usage, слот, recentCalls, 413 и generic-оптимизатор.
- [x] `node webui/tests/monitor-usage-calls-r1123.test.js` — 5 проверок
  зелёные; i18n dead-keys/placeholders — зелёные.
- [x] Первый полный Go-прогон упал только на
  `TestR302_NoPathBypassesCalibration`: `call_usage.go` читал
  `ExtractRequestMeta` напрямую. Стартовая оценка переведена на
  `calibratedEstimateOnly` (без обхода калибровки и без лишней pending-записи);
  сторож и R1123 после правки зелёные.
- [x] Полный Go: `internal/balancer` — `379.424s`, `internal/api` —
  `100.368s`, `tests` — `285.720s`, `tests/cppworker_lazy_load` — `54.700s`,
  `tests/llamacpp_proxy` — `1.448s` (все зелёные). `go vet` затронутых
  пакетов (`balancer`, `api`, `i18n`, `pkg/types`, `contextopt`,
  `cmd/balancer`) — 0. `go vet ./...` спотыкается на посторонних
  `artifacts/fake_special_probe.cpp`/`parser_probe.cpp` (не наши файлы).
- [x] Полный WebUI: **280/280** наборов зелёные (включая новый Monitor-тест);
  `check_webui_refs.js`, `check_webui_assets.py`, `check_webui_i18n_keys.py` —
  без ошибок.
- [x] Docs gates: 117 пар, 1716 ссылок; `verify-doc-pairs.py` — all pairs OK;
  `check_docs_claims.py` — расхождений нет.
- [ ] Образы `balancer:r1123` и `webui:r1123`; пакет переноса — после прогона.

## 5. Выпуск

После полного прогона: пересобрать balancer (Go) и webui (Monitor), тег
`r1123`, обновить `deployments/.env.example`,
`deployments/release-manifest.json`, локальный стек и пакет переноса. Cppworker
не менялся и остаётся на `r1120`. Живая проверка второго стенда — вручную:
доступа к нему из этой сессии нет.
