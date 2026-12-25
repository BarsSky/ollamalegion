# R1120: lock_stuck p.mu, 404 Nemotron и раскладка Qwen4 на двух A10

**Дата:** 2026-12-25. **Статус:** код и локальные тесты выполнены; образы
подготовлены для переноса на офлайн-стенд; живая проверка на втором стенде —
вручную, доступа к нему отсюда нет.

**Основание:** `ollamalegion-diag-1d4539fecb2a-20261225-072102.zip` (балансер
`r1112`, commit `3da0a3d7`, cppworker `r1111`, Qwen4 на втором стенде).

## 1. Что произошло (архив, без догадок)

- **Балансер завис на `p.mu`.** С 06:23:35Z по 07:16:19Z — 316 WARN
  `health: ping lock probe failed … reason=lock_stuck`; `inflight_requests`
  выросло с 3 до 12. `/api/v1/ping` не взял лок за 2 с, Docker пометил контейнер
  unhealthy, и в 07:14:23Z процесс завершился принудительно:
  `shutdown deadline exceeded … active_requests_remaining=32`.
- **Контекст дедлока.** В это время у мастера `cppworker-gpu-bundled-agent`
  была включена RPC-раскладка Qwen4 (`A10-126`, `ASTRA-I9`, `WIN-I9`); доноры
  заняты слоями и отчитываются `rpcServer.listening=false`.
- **Nemotron не поднялся.** В 07:18:56Z выбор сначала указал `cppworker-gpu`
  (файл есть), затем fallback после неудачного слота выбрал `HOST-RTX-1`, где
  файла нет. Воркер ответил 404 `model not found in ./models`, хотя
  `nodes_with_file=["cppworker-gpu-bundled-agent","WIN-I9"]`.
- **Qwen4 размазан по всем GPU.** Факт раскладки: локально 18 слоёв, на донорах
  24 (`A10-126` 6, `ASTRA-I9` 3, `WIN-I9` 15) вместо двух A10-серверов.

## 2. Причина lock_stuck

`sync.RWMutex` не рекурсивен. Если горутина уже держит `p.mu.RLock`, а писатель
(метрики/health/state-save) ждёт `p.mu.Lock`, повторный `RLock` не выдаётся
никогда: писатель ждёт первого читателя, читатель ждёт писателя. R284 уже
описывал этот класс; прямой сторож `lockorder_r284_test.go` ловил только
целевые методы. В этом инциденте вложенный захват шёл **через цепочку helpers**:

1. `cannotHostModelR304` → `isGroupWorkerR92` →
   `derivedBackendGroupsFromRolesR1013` → `donorServingLayersR885` → `GetBackend`
   (именно этот путь активен, когда RPC-доноры заняты и `listening=false`);
2. `backendRejectionsR460` / `sessionMoveGateR480` (уже под `p.mu.RLock`) →
   `sessionMoveKeepsWindowNeedR480` → `GetBackend` (проверка типа Ollama);
3. `findLessLoadedBackendAnyWhere` (под `p.mu.RLock`) → `warmupModel` →
   `GetBackend` (прогрев на новом бэкенде).

Любой из них достаточно, чтобы первый же писатель в очереди остановил
health-пробы, классическую очередь и весь трафик — ровно `lock_stuck` из
скриншота.


## 3. Что исправлено

- **`donorServingLayersR885`** больше не читает `p.backends` через `GetBackend`:
  host донора хранится в неизменяемом снимке `donorIndexR304` (`hosts`).
  `cannotHostModelR304` снова не берёт `p.mu` повторно.
- **`sessionMoveKeepsWindowNeedR480`** определяет отсутствие llama.cpp-метрик
  (фактическое условие R478) под `metricsMgr.mu`, а не через `GetBackend`.
  Порядок локов остаётся `p.mu → metricsMgr.mu`.
- **`findLessLoadedBackendAnyWhere`** запоминает цель прогрева под локом и
  вызывает `warmupModel` только после `p.mu.RUnlock()`.
- **Статический сторож** `lockorder_transitive_r1120_test.go` считает транзитивное
  замыкание синхронных вызовов `p.method` и запрещает любой вложенный захват
  `p.mu`; горутины и func-литералы (callbacks/`time.AfterFunc`) в граф не входят,
  чтобы не давать ложных срабатываний.
- **Fallback-выбор без файла модели.** `selectByResourcesExcludingModel` и
  `selectByResourcesModel` не выбирают узел, про который каталог достоверно
  знает, что файла там нет, **если файл подтверждён хотя бы на одном узле**.
  Неопрошенный каталог, `dirError` и «файла нет нигде» сохраняют прежнее
  поведение. Это закрывает 404 Nemotron на холодном fallback-пути, не ломая
  стенды без поллера каталога.

## 4. Политика Qwen4: только два A10

Политика выражается уже существующей явной связкой R862 «мастер → доноры», а не
новым хардкодом имени модели в ядре:

```json
{
  "cppworker-gpu-bundled-agent": ["A10-126"]
}
```

- мастер `cppworker-gpu-bundled-agent` (локальный A10) получает ровно одного
  донора `A10-126` (второй A10, `192.168.50.126:50052`);
- `ASTRA-I9` и `WIN-I9` остаются в кластере, но в `rpcServers` мастера не входят;
- применение — через `POST /api/v1/backends/bindings` (`dryRun:true`, затем
  `false`) либо sidecar `backend-bindings.json`; проверить
  `rpcServersActive` в `/api/v1/backends` и фактическую раскладку по слоям.
- Готовый payload и команды — в пакете переноса
  `dist/second-stand-r1120/` и в runbook
  [2026-12-24-second-stand-qwen4-manual-runbook.ru.md](2026-12-24-second-stand-qwen4-manual-runbook.ru.md).

## 5. Тесты (до/после)

- `lock_deadlock_r1120_test.go`:
  - `TestR1120_CannotHostModelNoNestedLock` — RPC-донор занят, писатель ждёт
    `p.mu`, `cannotHostModelR304` не должен висеть на `GetBackend`;
  - `TestR1120_SessionMoveWindowNoNestedLock` — проверка окна из-под `p.mu` не
    читает backend через `GetBackend`;
  - `TestR1120_FindLessLoadedWarmupOutsideLock` — `warmupModel` не вызывается
    под `p.mu.RLock`.
  До правок все три падали по таймауту 2 с, после — зелёные.
- `file_absent_fallback_r1120_test.go`:
  - `TestR1120_FallbackSkipsFileAbsentBackend` — fallback после занятого узла с
    файлом не уходит на `no-file` (было 404-путь); до правки падал;
  - `TestR1120_FallbackUnknownCatalogStillWorks`;
  - `TestR1120_FallbackFileAbsentEverywhereKeepsOldBehaviour`.
- `lockorder_transitive_r1120_test.go`:
  - `TestR1120_NoTransitiveRecursiveProxyMutex` — до правок 22 находки, после — 0.
- Целевые и полные прогоны Go — см. §6.

## 6. Проверка

- [x] `go test -tags llama_stub ./internal/balancer -run 'TestR1120|TestR284_'`
  — зелёный (новые тесты до правок падали, после зелёные).
- [x] Полный `go test -tags llama_stub ./internal/balancer -count=1` —
  `ok … 309.875s`.
- [x] `go test -tags llama_stub ./internal/api -count=1` — `ok … 97.826s`;
  `go vet -tags llama_stub ./internal/balancer ./internal/api ./pkg/types` — 0.
- [x] `go test -tags llama_stub -short ./tests/... -count=1` — три пакета
  зелёные (296.1 s / 54.6 s / 1.5 s).
- [x] Docs gates: `verify-docs-complete.py` (117 пар, 1714 ссылок),
  `verify-doc-pairs.py`, `check_docs_claims.py` — без новых расхождений.
- [ ] Сборка `balancer:r1120`, identity/commit, live `/api/v1/ping` — после
  сборки (заполняется в §8).
- [ ] Живой второй стенд: связка только `A10-126`, `rpcServersActive` без
  `ASTRA-I9`/`WIN-I9`, Nemotron без 404, ping/health не залипают — вручную.

## 7. Вне объёма и ограничения

- Второй стенд недоступен из этой сессии: ничего на нём не запускалось и не
  менялось; артефакты только подготовлены для переноса.
- Это не новая политика per-model в ядре: используется существующая явная связка
  R862 и роли; новых имён моделей в балансере нет.
- Ошибка каталога (`dirError`) и неопрошенный каталог остаются «неизвестно»:
  fallback не выдумывает отсутствие файла.

## 8. Образы и пакет переноса

- [x] `ollama-legion/balancer:r1120` — собран из `f3b90f02`
  (`sha256:c203fb744992…`); `webui:r1120` — из `f3b90f02`
  (`sha256:7cfcc29bb4d5…`).
- [x] `cppworker:gpu-r1120` — тег-алиас существующего `gpu-r1115.3`
  (`sha256:60a014043ac9…`, commit `489ea487`): исходники cppworker с r1115.3 не
  менялись, пересборка CUDA-слоёв не требовалась. Это отражено в
  `release-manifest.json`.
- [x] `deployments/.env`/`.env.example` и `release-manifest.json` перепинены на
  `r1120` (manifest: balancer/webui `f3b90f02`, cppworker `489ea487`).
- [x] Локальный `ol-stack`: пересозданы `loadbalancer`, `webui`,
  `cppworker-gpu`; все healthy, `/api/v1/ping` → `{"status":"ok"}`,
  `/api/v1/diag/summary` → `balancer r1120 / commit f3b90f02`; cppworker
  отчитывается `r1115` (содержимое r1115.3).
- [x] Пакет `dist/second-stand-r1120/`: три образа, `checksums.sha256`,
  `transfer-manifest.json`, `config/backend-bindings.json`,
  `config/bindings-dry-run.json`, `config/bindings-apply.json`,
  `config/tags.env.example`, `README-transfer.ru.md`.
- [ ] Второй стенд: `docker load`, перепин, связка master→`A10-126`, живые
  проверки — вручную; стенд отсюда недоступен.
