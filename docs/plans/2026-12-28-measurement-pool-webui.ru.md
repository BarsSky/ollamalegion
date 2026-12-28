# Пул замеров в WebUI Tests и остатки r1241

**Дата:** 2026-12-28  
**Статус:** в работе (goal-fdd600d5); R1250 — measurement API + WebUI pool реализованы.  
**Коммит R1250:** `c9e476e3`.  
**Связанные планы:** [остатки](2026-12-28-stand-remnants.ru.md),
[R1218+](2026-12-28-request-identity-load-state.ru.md).

## 1. Цель

Превратить вкладку «Тесты» WebUI в единый пул замеров: нужные проверки
запускаются вручную из WebUI, результат сохраняется на балансере, попадает в
`/api/v1/diag/summary` и в ZIP диагностики. Будущие замеры добавляются в тот
же реестр, а не отдельными кнопками/скриптами по страницам.

Live-проверки на втором стенде остаются за пользователем. На текущем стенде
после подключения донора можно запустить симуляцию клиентов или реальный
Cline/OpenWebUI; результат того же формата.

## 2. Архитектура

- **Реестр замеров** — `webui/js/modules/measurements-pool.js` (единый список
  определений: id, title, description, scope, needsModel, run(ctx)).
- **Исполнение** — клиентская часть WebUI, потому что запросы должны идти
  через тот же внешний балансерский вход, что и реальные Cline/OpenWebUI;
  сервер не должен проксировать сам себя.
- **Сохранение** — `POST /api/v1/tests/results` (admin), `GET` — последние
  результаты; bounded in-memory store на балансере.
- **Диагностика** — результаты в `diag/summary` (`measurements_recent`) и
  в ZIP (`measurements.json`); кнопка «Скачать диагностику» на странице Тестов.
- **Безопасность** — не запускать произвольные shell-скрипты из HTTP; в пуле
  только явные JS-функции, зарегистрированные в репозитории. POST результата
  принимает только admin и ограничен по размеру/полям.
- **Будущие замеры** — добавить объект в `MeasurementsPool` и i18n-ключи;
  серверный формат результата переиспользуется автоматически.

## 3. Начальный пул

1. `rpc-link` — существующий `POST /api/v1/rpc/link/measure`; effective и
   per-node mbps.
2. `generation` — существующий quick generation через `/api/chat` для
   выбранного backend/model; prompt/eval tokens, длительности, t/s.
3. `prefix-state` — чтение `/api/infer/metrics` выбранного backend.
4. `batched-sessions` — снимок `loadedModels[].batchedSessions` из
   `/api/v1/cluster` (фазы prefill/decode, seqId, tokens).
5. `session-isolation` — симуляция **2 Cline 80k + OpenWebUI 12k**:
   два запроса к `/v1/chat/completions` с разными
   `X-Client-ID`/`X-Tab-ID`/уникальными маркерами и один к `/api/chat`
   (`options.num_ctx=12288`), одновременно; во время запросов снимается
   `/api/v1/cluster` (`activeRequestList`, слоты), после — проверяются
   заголовки `X-Session-ID`/`X-Request-Id`, свои/чужие маркеры, session
   identity и batched-сессии.
6. В будущем сюда же: load-state, MTP/MoE, RPC donor, длинные контексты и
   другие замеры; отдельные кнопки на странице Tests не плодить.

## 4. UI

- Новая карточка «Пул замеров» на вкладке «Тесты»:
  - таблица: замер, scope, описание, статус/последний результат, Run;
  - результат: checks (ok/fail/warn), метрики, параметры, ссылка на
    диагностику;
  - кнопка «Скачать диагностику (с замерами)» через существующий
    `/api/v1/diag/bundle`.
- Для замеров с моделью требуется выбранный backend/model; без них кнопка
  показывает явную причину и не запускает запрос.
- Результат сессии сохраняется в серверной истории; после обновления страницы
  последние результаты видны из `GET /api/v1/tests/results`.

## 5. Формат результата

```json
{
  "kind": "session_isolation",
  "title": "2 Cline 80k + OpenWebUI 12k",
  "status": "ok|warn|error",
  "pass": true,
  "startedAt": "RFC3339",
  "finishedAt": "RFC3339",
  "durationMs": 1234,
  "parameters": {"model": "...", "backendId": "..."},
  "metrics": {"..." : "..."},
  "checks": [{"name": "own_marker", "ok": true, "detail": "..."}],
  "details": {}
}
```

`id` присваивает сервер (`m-<seq>`); размер тела ограничен; список
результатов ограничен (последние 100).

## 6. Проверка

- Go unit: store cap, POST/GET validation/admin, summary key, bundle entry.
- JS unit: registry/pure helpers, session-isolation checks on mock responses.
- WebUI: Tests page rendering, run button, result display, diagnostic download
  button; full suite.
- Live: после подключения донора на текущем стенде — запуск
  `session-isolation` из WebUI; результат + ZIP диагностики; на втором
  стенде — реальный Cline/OpenWebUI, owner: пользователь.

## 7. Реализовано в первом этапе (R1250)

- Сервер: `internal/api/measurement_results.go` — bounded store (100 results,
  20 в summary, body 256 KiB), `GET/POST /api/v1/tests/results`, admin-only
  POST при включённой auth, `measurements.json` в diagnostic ZIP,
  `measurements_recent` в `/api/v1/diag/summary`.
- WebUI: `webui/js/modules/measurements-pool.js` — реестр из пяти замеров
  (`rpc_link`, `generation`, `prefix_state`, `batched_snapshot`,
  `session_isolation`), карточка «Пул замеров» на странице Tests, сохранение
  результата, история, кнопка диагностического архива.
- `session_isolation` отправляет 2 Cline (`/v1/chat/completions`, 80k,
  разные `X-Client-ID`/`X-Tab-ID`) и OpenWebUI (`/api/chat`, 12k) с
  уникальными маркерами; во время запросов опрашивает cluster (active
  requests/слоты/batchedSessions) и проверяет свои/чужие маркеры, отдельные
  `X-Session-ID`/`X-Request-Id`.
- Проверка: targeted API `TestR1250` (store/validation/bundle), полный
  `internal/api` (98 с) — pass; WebUI suite — 287/287;
  `measurements-pool.test.js` и `measurements-pool-session.test.js` (mock
  inference/cluster) — pass; i18n/assets/IIFE gates — pass. Live-прогон
  `session_isolation` пока не выполнялся: для него нужен загруженный Qwen4 и
  (для второго стенда) донор.
- Результаты хранятся в памяти балансера; после рестарта история теряется.
  Persist/read-only файл — следующий шаг, если понадобится.
- R1252: собраны образы с R1250–R1252 (`r1252`, clean commit `d1b50f91`,
  CUDA_ARCH=75;86;120); `dist/second-stand-r1252/` содержит README/config и
  инструкции экспорта/переноса. Live-прогон остаётся за пользователем.

## 8. Остатки r1241 в этом же goal

- R628: исключить generated build-деревья и разложить два WebUI-модуля
  (см. [stand-remnants](2026-12-28-stand-remnants.ru.md)).
- Batched UI в Monitor — badge/tooltip (или отдельная колонка после решения
  пользователя).
- Полный `go test ./...` и docs gates после R628.
