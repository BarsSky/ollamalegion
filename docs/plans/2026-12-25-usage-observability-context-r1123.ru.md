# R1123: контроль вызовов/затрат, понятный 413 и сжатие для клиентов без компакции

**Дата:** 2026-12-25. **Статус:** код, тесты, документация, образы
`balancer:r1123`/`webui:r1123` и пакет переноса выполнены; живая проверка
второго стенда — вручную (доступа к нему отсюда нет).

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
- [x] Образы `balancer:r1123` и `webui:r1123` собраны из `aaa3bbdd`; пакет
  переноса — см. §5.

## 5. Выпуск

- [x] `ollama-legion/balancer:r1123`: `sha256:e53905db155e1ec2c71c263b7849a41dbef1c0f26a436d50796e8c9b7eb17760`,
  buildDate `2026-12-25T10:04:35Z`, tar sha256
  `67e779efcc7295a1072f42b70e98ca49c78d999ca348ea66e34bb24d52908f7a`.
- [x] `ollama-legion/webui:r1123`: `sha256:07f1c3fb7c3a6130cb88f289c35ebde159e046d07cde5266f3bd0f790d1a0f1d`,
  buildDate `2026-12-25T10:05:19Z`, tar sha256
  `30693234871c7b0c7382fa4c7599a730645d4b7b710ea972675ca22f8bbb3e28`.
- [x] `ollama-legion/cppworker:gpu-r1120` (`489ea487`) не пересобирался: его
  исходники в R1123 не менялись. В пакете он лежит для стенда, где ещё нет
  r1120 (hardlink, sha256 `236e2f3c…`).
- [x] `deployments/.env`, `.env.example`, `release-manifest.json`:
  `BALANCER_TAG=r1123`, `WEBUI_TAG=r1123`, `CPPWORKER_GPU_TAG=r1120`;
  `check-image-tags.ps1` для `.env` и `.env.example` — OK (смешанные теги
  согласованы, llama/RPC-штампы cppworker сходятся). Временное исключение
  `/native/` в `.dockerignore` на время сборки снято, SHA256 файла совпал с
  исходным.
- [x] Локальный стек: `ol-stack-balancer` и `ol-stack-webui` пересозданы на
  r1123, healthy; `/api/v1/ping` → `{"status":"ok"}`; `/api/v1/diag/summary`
  → `balancer r1123 / aaa3bbdd`; `/app/identity.json` обоих образов совпадает;
  `/monitor.html` (18083) отдаёт `panelActiveCalls`/`panelRecentCalls`/
  `panelUsage` и `js/monitor/usage-calls.js` (HTTP 200).
- [x] Пакет `dist/second-stand-r1123/`: `images/balancer-r1123.tar`,
  `images/webui-r1123.tar`, `images/cppworker-gpu-r1120.tar` (hardlink),
  `config/*` (включая необязательный `context-optimizer.openwebui.example.json`),
  `checksums.sha256`, `transfer-manifest.json`, `README-transfer.ru.md`;
  `checksums.sha256` проверен по всем файлам.
- [ ] Второй стенд: `docker load`, перепин тегов, `up -d loadbalancer webui`,
  живые проверки Monitor/413/оптимизатора — вручную; стенд отсюда недоступен.

## 6. Что осталось за рамками

- Точный `parentSessionId` для DSH spawn-подагентов: нужен явный заголовок от
  DSH (плагин/адаптер на стороне DSH); в балансере такой эвристики нет.
- Внутренние вызовы фоновой сводки R914 (`policy=hybrid`, `summary=async`):
  расход виден в runtime оптимизатора, но не в per-call ledger R1123.
- Qwen4 slotPlan и donor-связка не менялись; решение о большем числе тяжёлых
  слотов — отдельное решение оператора.
