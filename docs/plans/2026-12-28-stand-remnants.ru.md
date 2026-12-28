# Остатки R1218+ (второй стенд) — предлагаемая задача

**Дата:** 2026-12-28  
**Статус:** локальная часть выполнена (R1251/R1252, образы r1252); live/benchmark — owner: пользователь.  
**Связанный план:** [2026-12-28-request-identity-load-state.ru.md](2026-12-28-request-identity-load-state.ru.md)
**Пул замеров:** [2026-12-28-measurement-pool-webui.ru.md](2026-12-28-measurement-pool-webui.ru.md)

## 1. Цель

Довести локальные остатки после R1218–R1241 до полностью зелёных
structural/WebUI-ворот и сделать batched-телеметрию видимой в Monitor, не
меняя уже проверенные контракты идентичности, загрузки и версий. Live-проверка
и benchmark на втором стенде остаются за пользователем: стенд агенту
недоступен.

## 2. Что уже закрыто и не переделывается

- Идентичность запроса/сессии/клиента, canonical legacy ID, `X-Client-ID`/
  `X-Tab-ID`, collision warnings.
- Feature-гейты MoE/MTP, preflight и диагностика.
- LoadOperation: active/recent, единый `id`, `applyId`, progress, errorCode,
  requested/applied, удаление loading-строки при ошибке.
- Worker/WebUI/balancer identity digest, WebUI identity volume, dirty build
  marker.
- R506 (тематические имена файлов) и R734 (CMake parity) — зелёные.
- Batched telemetry доставлена до `/api/v1/cluster`:
  `loadedModels[].batchedSessions` (R1241).

## 3. Остатки и предложения

### 3.1. P1 — закрыть R628 без ослабления ratchet

**Статус:** реализовано в R1252 (`e60acd29`).

- `tests/structure_ratchet_r628_test.go` и `scripts/structure_report.ps1` узко
  игнорируют generated build-деревья `native/adapters/*/build-*`.
- `gguf-detail-settings.js` — 1498 непустых строк; RPC-панель вынесена в
  `gguf-detail-rpc.js` (224 строки), script-тег до settings.
- `gguf-detail-models.js` — 1229; layout-хелперы (`exactLayerPlanJS`,
  `deriveLayerPlanJS`, `firstLayerFrom`, `buildLayoutFlags`) вынесены в
  `gguf-model-layout-helpers.js` (286 строк), script-тег до models.
- `size-baseline-r628.txt` не менялся (3 записи).
- Проверка: `go test -tags llama_stub ./tests -run 'TestR628|TestR506|TestR734'`
  — pass; полный WebUI — 287/287; `structure_report.ps1`: giant-файлов 3
  (цель <=3), старый долг по длине функций не относится к R628.
- Полный `go test -tags llama_stub ./...`: пакет `tests` зелёный; остаются
  несвязанные `artifacts` (C++ файлы без Go-пакета) и флак
  `cmd/sdworker/TestHF_BundleReturns202AndRegistersModel` (повторный запуск
  pass).

**Факт (до R1252).** `TestR628_NoNewGiantFiles` был красный:

- 6 файлов в `native/adapters/cppworker/build-llama-vulkan-msvc/...` —
  gitignored generated build-tree (`build-*/`), не отслеживаемый исходный код;
  на CI этих каталогов нет, но локальный страж сканирует файловую систему;
- `webui/js/modules/gguf-detail-settings.js` — 1702 непустых строки;
- `webui/js/modules/gguf-detail-models.js` — 1501 непустая строка;
- в baseline остаются 3 осознанных гиганта (`ui-renderer.js`,
  `cppworker-params.js`, `image-models-hf.js`); baseline не трогаем.

Сейчас страж видит 11 файлов ≥1500 строк. После узкого исключения
gitignored build-деревьев останутся 5 (3 baseline + 2 WebUI); после раскладки
двух WebUI-модулей — 3, то есть R628 станет зелёным без правки baseline.

**Предложение:**

1. В `tests/structure_ratchet_r628_test.go` и `scripts/structure_report.ps1`
   добавить **узкое** исключение для generated build-деревьев
   `native/adapters/*/build-*` (не глобальный `build-*` и не удаление
   каталогов). Это не production-код и не должно влиять на метрику §5.
2. `gguf-detail-settings.js`: вынести RPC-панель
   (`renderRpcServerState`, `renderRpcPeers`, `measureLinkSpeed`) в новый
   `webui/js/modules/gguf-detail-rpc.js` по существующему фабричному паттерну
   (`window.GgufDetailRpc({...})` + lazy `require` как у
   `gguf-slot-plan-editor.js`). Добавить script-тег до settings в
   `webui/index.html`; обновить тесты, которые грузят settings напрямую.
   Функции и их экспорт в `M.*` сохранить с теми же именами.
3. `gguf-detail-models.js`: вынести чистые layout-хелперы
   (`exactLayerPlanJS`/`deriveLayerPlanJS`/`firstLayerFrom`/`buildLayoutFlags`
   либо эквивалентный связный блок) в
   `webui/js/modules/gguf-model-layout-helpers.js`; подключение — до models,
   в Node-тестах — через тот же lazy `require`/явный `require`.
4. Baseline не расширять и не удалять существующие записи. Оба новых
   WebUI-файла должны быть < 1500 непустых строк; намеренно не дробить
   `ui-renderer.js`/`cppworker-params.js`/`image-models-hf.js` в этой задаче.

**Приёмка:**

- `TestR506_NoRoundNamedProdFiles`, `TestR734_*`,
  `TestR628_NoNewGiantFiles`, `TestR628_NonBlankLinesMetricMatchesReport` —
  pass;
- локальный `scripts/structure_report.ps1` согласен с тестом по числу
  гигантов;
- полный WebUI suite и затронутые GGUF-тесты — pass;
- baseline остаётся с 3 записями, новые giant-файлы не появляются.

### 3.2. P2 — показать batched prefill/decode в Monitor

**Статус:** реализовано в R1251 — badge `⚡ Pn/Dn` + per-session tooltip в
ячейке Models; отдельная колонка не добавлялась (рекомендованный вариант).

**Факт.** R1241 уже положил per-session данные в
`b.llamaCpp.loadedModels[].batchedSessions` (`seqId`, `phase`,
`promptTokens`, `generatedTokens`, `maxTokens`, `prefillDone`, timing/flags).
UI их пока не показывает.

**Предложение:**

- Добавить в ячейку **Models** компактный бейдж на загруженную модель:
  `P<n>/D<n>` (prefill/decode) или `N sessions`, и tooltip с
  per-session строками: `seq=<id> phase=<...> tokens=<generated>/<max>
  prefillDone=<...>`. Без prompt text и без имён клиентов.
- Не добавлять новую колонку в `backendsTable`: таблица уже широкая, а
  header/row/empty-row нужно синхронно менять. Если отдельная колонка
  принципиальна — сначала выровнять header/row/colspan и покрыть тестом, затем
  добавлять. Рекомендуемый вариант — badge/tooltip в Models.
- Метрику считать из `b.llamaCpp.loadedModels`; при отсутствии данных
  показывать `—`/не рисовать бейдж, а не ноль.
- Вынести чистую функцию `batchedSummary(sessions)` и покрыть её Node-тестом
  на fixture с двумя сессиями (prefill + decode).

**Приёмка:**

- Monitor показывает фазы и счётчики для активных batched-сессий;
- tooltip содержит seq/phase/tokens, без prompt text;
- нет данных — нет ложного `0`;
- полный WebUI suite — pass.

### 3.3. P0 — live acceptance на втором стенде (owner: пользователь)

**Предложение по сценарию:**

1. Загрузить Qwen4 с планом слотов, где есть 2 слота agent/80k и chat/12–16k.
2. Запустить одновременно:
   - два Cline с разными `X-Client-ID`/`X-Tab-ID` и `num_ctx=80000`;
   - один OpenWebUI с `num_ctx=12288`.
3. В каждом запросе — уникальный маркер; собрать:
   - `/api/v1/cluster` → `activeRequestList`:
     `requestId`, `sessionId`, `clientKey`, `slot.class`, `slot.slot`,
     `slot.ctx`;
   - `/api/v1/sessions` и `usageBySession` за этот интервал;
   - логи балансера/воркера с `request_id` → `session` → `slot`.
4. Проверить: три разных session/client; два agent-слота и chat-слот; каждый
   ответ содержит только свой маркер; нет cross-delivery; зафиксировать
   latency/tokens/s.

**Приёмка:** есть архив/лог-строки с request/session/slot, нет cross-response,
слоты соответствуют плану, latency/tokens/s записаны в план. Это внешний
acceptance-шаг; агент стенд не трогает.

### 3.4. P3 — финальная локальная сверка (после P1/P2)

**Статус:** локальная сверка выполнена (R1252):

- `go test -tags llama_stub ./...`: пакет `tests` зелёный (298 с); полный
  прогон также показал несвязанные `artifacts` (C++ probe без Go-пакета) и
  флак `cmd/sdworker/TestHF_BundleReturns202AndRegistersModel` (повторный
  targeted-прогон — pass).
- WebUI — 287/287; R628/R506/R734 targeted — pass; structure_report: giant=3
  и старый долг по длине функций.
- Docs/IIFE/assets/i18n gates — pass.
- Образы собраны: `balancer:r1252`, `webui:r1252`, `cppworker:gpu-r1252`,
  `agent:r1252`; clean worktree на `d1b50f91`, CUDA_ARCH=75;86;120,
  CUDA 12.8.0. Identity-метки проверены (commit `d1b50f91`, version `r1252`,
  без `-dirty`); webui содержит `measurements-pool.js`/`gguf-detail-rpc.js`,
  balancer — `/api/v1/tests/results`. Пакет для переноса:
  `dist/second-stand-r1252/`; экспорт tar — за пользователем.

- `go test -tags llama_stub ./...` после R628: `tests` должен стать зелёным;
  зафиксировать вывод.
- Docs gates.
- По желанию — пересобрать один образ и проверить `identity.json`
  (`-dirty` на грязном worktree, чистый — после коммита) и
  `services.*.identity_digest`.
- Обновить этот план и основной план статусом/логами.

## 4. Порядок работ

1. **P1 (R628)** — агент; это единственный красный локальный structural-ворота.
2. **P2 (Monitor batched)** — агент; небольшой UI-слой после R1241.
3. **P0 (live)** — пользователь, параллельно; результаты добавить в план.
4. **P3** — финальный полный прогон после P1/P2.

Оценка: P1 — средняя (два WebUI-модуля + две matcher-строки + тесты),
P2 — малая, P0 — внешняя, P3 — короткая.

## 5. Решения, которые нужны от пользователя

1. Подтвердить узкое исключение `native/adapters/*/build-*` из R628 (рекомендуется:
   это gitignored generated build-деревья; альтернатива — удалить их вручную,
   но агент этого делать не должен).
2. Подтвердить формат P2: compact badge/tooltip в Models (рекомендуется) или
   именно отдельная колонка.
3. Live-сценарий и сбор артефактов — за пользователем; агент после P1/P2
   останавливается до результатов стенда.

## 6. Non-goals

- Не менять `size-baseline-r628.txt` для сокрытия новых гигантов.
- Не удалять/не перезаписывать чужие gitignored native build-деревья.
- Не менять контракты API идентичности/загрузки/LoadOperation и не добавлять
  client-specific обходы в core (AGENTS P-1/P-2/P-9).
- Не запускать live/benchmark на втором стенде со стороны агента.
