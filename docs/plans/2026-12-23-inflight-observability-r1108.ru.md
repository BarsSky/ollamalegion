# R1108 — единый in-flight реестр и корректная активность чатов

**Дата:** 2026-12-23, сверено 2026-12-24. **Статус:** код, тесты, выпуск r1108 и локальная live-проверка закрыты; остаются внешние Qwen4/второй стенд.

**Основание:** разбор диагностических архивов `2026-12-23 09:06Z` и `09:25Z`
(balancer r1107, worker gpu-r1101):

- OpenWebUI non-stream запрос `08:13:34–08:58:16Z` (44м42с, HTTP 200) не был
  активным: `session` удалялась через 5 минут idle, `recentClients` — через 60 секунд;
- в `recent_model_requests` было 9 chat_id OpenWebUI и 2 chat_id Cline, а
  `recentClients` содержал по одной записи на `clientIP::clientName`;
- `cluster.totalRequests=0` при 271 `request trace` и 56 `totalAttempts`;
- ping/health при отказе probe лока отвечали 503 без записи в лог;
- shutdown писал `active_streams_remaining=unknown` и не ждал non-stream запросы;
- 503 Qwen3.8-9B были вызваны запрошенными 14 GPU-слоями, а подсказка memfit
  отправляла оператора к `n_ctx=3101194`.

## Решение

- Добавлен `internal/balancer/inflight.go`: один реестр для stream и non-stream
  запросов, с `requestId`, session/chat, client, model, stream, phase, startedAt,
  lastActivityAt. Запись создаётся в `serveHTTP` и снимается в `defer`.
- `SetStageR477` обновляет фазу записи; `getSessionIDWithModel` и
  `bindSessionChatR910` дописывают session/chat.
- `SessionManager.cleanup` не удаляет сессию, пока `inflight.HasSession(id)` истинно.
- `recentClients` сливает активные записи реестра и отдаёт `activeRequests`/
  `activeStreams`; `/api/v1/sessions` отдаёт `activeRequests`, `activeStreams`,
  `phase` и обновляет `lastRequestAt` по активному запросу.
- `/api/v1/cluster` получил `activeRequestList`; монитор и страница Sessions
  показывают активность non-stream, несколько чатов и chatId в топологии.
- `/api/v1/ping` и `/api/v1/health` логируют неудачный lock-probe с ожиданием и
  числом in-flight запросов; shutdown ждёт in-flight и пишет реальные счётчики.
- `totalRequests` инкрементируется в общем `defer` успешного inference-запроса
  (вместо только generic-прокси); `LB_SHUTDOWN_DRAIN_SEC` включён в diag flags.
- Memfit: подсказка при `requested_gpu_layers_do_not_fit` говорит о `gpuLayers`,
  а не о `n_ctx`; ложный `not_enough_ram_for_cpu_part` больше не добавляется,
  когда CPU-часть помещается.

## Чек-лист

- [x] Причина подтверждена архивами и кодом, а не только описанием.
- [x] Реестр создан и покрыт unit-тестами (`inflight_r1108_test.go`).
- [x] Сессии, recentClients, sessions API и shutdown читают реестр.
- [x] Монитор/Sessions показывают activeRequests/phase и chatId.
- [x] Ping/health логируют lock_stuck и in-flight.
- [x] Memfit-подсказка исправлена и покрыта тестом (`fit_r1108_test.go`).
- [x] WebUI-тест `monitor-active-r1108.test.js`; полный WebUI — 274/274.
- [x] Go: `internal/balancer`, `internal/api`, `internal/memfit`, `pkg/types` — зелёные.
- [x] Документация: `request-lifecycle` (RU/EN), CHANGELOG.
- [x] Собрать `balancer:r1108`/`webui:r1108` и раскатать на стенд.
- [x] Live-проверка: длинный non-stream запрос и монитор; health при блокировке p.mu. Подтверждено 2026-12-24: запрос 6000 токенов шёл 82.7 с, на 68-й секунде `/api/v1/sessions` и `/api/v1/cluster` показывали `activeRequests=1`, `phase=upstream`, активный чат; после завершения — 0. `R284`-тесты ping/health при удержанной блокировке зелёные (`internal/api`, `internal/balancer`).

## Выпуск

2026-12-23: `balancer:r1108` и `webui:r1108` собраны из `bf7ab4cb` и раскатаны на
текущий `ol-stack`; cppworker остаётся `gpu-r1101`. Идентичность обоих образов —
`r1108`/`bf7ab4cb`; `/api/v1/ping` отвечает `{"status":"ok"}`, контейнеры healthy,
`scripts/check-image-tags.ps1` — OK. На стенде нет загруженной модели, поэтому
живой длинный non-stream сценарий ещё не проверялся.

2026-12-24 (r1111/r1112): Qwen3-4B загружена, non-stream `/api/generate` с
`num_predict=6000` выполнялся 82.7 с; на 68-й секунде запись оставалась в
`/api/v1/sessions` (curl, `activeRequests=1`, `phase=upstream`) и в
`/api/v1/cluster` (`activeRequestList`), после завершения счётчики вернулись в 0.
Ping/health при удерживаемой `p.mu` покрыты R284-тестами; в живом простое
`/api/v1/ping` — `{"status":"ok"}`.
