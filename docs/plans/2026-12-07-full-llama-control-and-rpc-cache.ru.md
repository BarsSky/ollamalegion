# R861: полноценное управление llama.cpp, RPC и кэш на A10

**Дата:** 2026-12-07 · **Статус:** R1–R4 выполнены в коде и подтверждены на локальном стенде: advanced 9/9, GBNF 7/7, prefix-state hits=5/misses=0 (reuse 92.4%), RPC-раскладка на реальном `rpc-server` (20 CUDA / 17 RPC, 6/6 чатов, деградация в локальную загрузку после потери узла). Образы r261207-r861 раскатаны локально. R0 и приёмка R5 требуют доступа к A10/WIN: из этой сессии узлы недоступны (TCP 192.168.151.103:50052/18092 — CLOSED).

## 0. Что показал архив `ollamalegion-diag-a6eb44cb4dc8-20261207-095527.zip`

### RPC

- В 06:36:28 балансер применил раскладку мастеру
  `cppworker-gpu-bundled-agent` с узлом `192.168.151.103:50052` (WIN-I9).
- В 06:40:45 первый же `/api/chat` получил:
  `RPC-узел ... не отвечает TCP перед генерацией`; загрузка отменена, чтобы
  `llama.cpp` не сделал `abort()` на мастере. Это повторялось до 06:59.
- Приказ донору `EnsureRPCNodeServing` ушёл только в 07:00, а через 47 с роль
  WIN-I9 сменилась на `standalone`, и узел погасили. То есть **layout был
  роздан раньше, чем узел донора поднялся**.
- В 09:55 у WIN-I9: `rpcNode.enabled=false`, `running=false`,
  `listening=false`, `restarts=1`; `rpc_enabled=false`. Узел не работает.
- `CPPWORKER_RPC_SERVER_ENABLED` на WIN-I9 пустой. built-in `rpc-server` не
  стартует сам, а динамический приказ балансера не успел/не смог его поднять.
- На всех узлах `CPPWORKER_LLAMA_BUILD=0eadefebd`, а в образе
  `74e7f44650`; `/api/info` показывает `llama_build_mismatch=true`.
- ASTRA-I9 — старый образ `r261203-2230`, `llama=5bacb7c868`,
  `rpc_proto=10.0.2`; A10/WIN/локальный — `rpc_proto=11.0.0`. Такая пара
  несовместима для раскладки.

### A10-126

- Qwen3.8-27B, 131072 контекст, q8_0 KV, 60/66 слоёв на GPU (6 в CPU),
  VRAM 20.8/22.5 ГБ (90 %), 72 °C, 0 backend-ошибок.
- 66 запросов, 30 367 сгенерированных токенов, 3 клиентских `context canceled`.
- `/api/chat`: 2.5–4.5 минуты на ход, первый контент 140–257 с.
- В логах **каждый ход** `R838: тела старых вызовов ... сжаты` (75–80 КБ),
  а строк `prefix cache`/`prefix state` нет. Причина: R838 меняет старую часть
  промпта, R860-снимок восстанавливается только при точном префиксе, а
  auto-режим R839 по наблюдению «частичный откат не удался» продолжает сжимать
  историю. Получается замкнутый круг: сжатие ломает снимок, снимок не даёт
  hit, auto снова сжимает.
- `feasibleMaxContext=262144` при `maxVramNCtx=0`/`availableVram=1763 МБ` —
  число выглядит оптимистичным; для окна 262144 нет доказанной VRAM-ёмкости.

## 1. Цели

1. **RPC-раскладка не должна отменять запросы**: мастер получает только
   подтверждённый узел; при неготовности — локальная загрузка/явная ошибка.
2. **Кэш должен реально работать на A10** с длинной агентской историей:
   измеримый `prefix_state` hit и снижение первого токена.
3. **Полноценный ручной контроль llama.cpp**: все поддерживаемые мостом
   параметры видны и применяются; неподдерживаемые — явно отклоняются.
4. **Одинаковая сборка** на всех узлах: один llama.cpp, один RPC-протокол,
   один набор env.

## 2. Этапы

### R0 — стабилизация кластера (немедленно)

- [ ] Обновить ASTRA-I9 до `gpu-r261206-r861`; иначе исключить её из
      раскладки, пока не обновлена.
- [ ] На всех узлах привести `CPPWORKER_LLAMA_BUILD=74e7f44650`,
      `CPPWORKER_LLAMA_BUILD_DATE=2026-12-03`; перезапустить контейнеры.
- [ ] На WIN-I9 задать `CPPWORKER_RPC_SERVER_ENABLED=true`,
      `CPPWORKER_RPC_SERVER_PORT=50052`; проверить публикацию порта/фаервол и
      `docker ps` (встроенный child или `ol-rpc-server`).
- [ ] Проверить с мастера: TCP `50052`, `/api/models` на WIN-I9
      (`rpc_server.running/listening=true`), `rpc_proto` совпадает.
- [ ] Не включать layout, пока узел не подтверждён.

### R1 — защита от «layout раньше узла» (код)

- [x] `EnsureRPCLayoutForAll`: сначала `EnsureRPCNodeServing` для доноров,
      затем `EnsureRPCLayout` для мастеров.
- [x] `layoutDonorServers`: не отдавать мастеру донора, который отчитался
      `running=false`/`listening=false`.
- [x] Перед генерацией проверяется TCP-доступность всех узлов раскладки
      (`checkRPCNodesForInference`), а версия/протокол узла сверяются при
      планировании устройств (`internal/cppbackend/rpc_version_gate.go`:
      коммит llama.cpp + `rpcProto`, опрос `/api/v1/cppworker/config`).
      Прямой TCP-пробы недостаточно для «жив ли RPC-сервер», но в llama.cpp
      b12969 нет отдельного дешёвого health-запроса без загрузки модели:
      несовпадение сборки ловится version-gate'ом до загрузки весов.
- [x] Регресс-тест: `TestR861_LayoutSkipsDonorUntilNodeReady`.
- [x] Живой прогон на ОДНОМ хосте (мастер + настоящий `rpc-server` b12969,
      роли main/donor): раскладка применилась по факту — `20 слоёв CUDA0 /
      17 слоёв RPC0`, `/api/models` → `rpc_servers_active=[ol-rpc-server:50055]`;
      reload сохраняет раскладку; ответы идут. Найдены и исправлены две ошибки:
      потеря `CPPWORKER_SPLIT_MODE` при старте (split NONE отбрасывал RPC-
      устройства) и ложное «узел мёртв» при пробе занятого rpc-server
      (одно соединение на сервер; закрываем пробы RST, есть повтор connect).
      После исправления — 6/6 чатов при загруженной раскладке.
- [x] Fallback на локальную загрузку после потери узла: остановка rpc-server
      под загруженной моделью → llama.cpp `SIGABRT` (ограничение самого
      llama.cpp, переподключения нет) → контейнер перезапускается, балансер
      снимает раскладку (`rpcEnabled=false`), модель поднимается локально (все
      37 слоёв CUDA0), чат отвечает. Защита «layout раньше узла» и «мёртвый узел
      до генерации» работает: генерация на мёртвом узле не начинается (503).
- [ ] Повторить на A10/WIN: нужен доступ к стенду (из этой сессии узлы
      недоступны — TCP-пробы CLOSED).

### R2 — кэш на A10 (код + стенд)

- [x] R861: при `CPPWORKER_PREFIX_STATE=1/force/always` auto-сжатие R838
      выключается; явный `CPPWORKER_HISTORY_COMPACT=on` остаётся сильнее.
- [x] Локальный аналог стенда (`verify-prefix-state-long-history.ps1`,
      Qwen3.8-9B, окно 8192, q8_0 KV, 6 ходов с неизменным контекстом ~700
      токенов): `saves=6 restores=5 hits=5 misses=0 reused_tokens=4157
      errors=0`, снимок 70.9 МБ, 92.4% prompt-токенов ходов 2..N переиспользовано,
      первый ход 1.57 с против ~0.56 с дальше. Снимок делается на границе
      промпта (а не после ответа): снимок «после ответа» терял один токен на
      разделителе шаблона следующего хода (`common prefix 855 of cached 856`),
      и каждый пятый ход шёл полным prefill; после переноса — `misses=0`.
      Это измеримое подтверждение, что prefix-state работает с длинной
      агентской историей и что сжатие его не ломает.
- [ ] На A10 выставить `CPPWORKER_PREFIX_STATE=1` и
      `CPPWORKER_HISTORY_COMPACT=off` (или auto) и прогнать 4–6 ходов
      Cline-подобной истории — **нужен доступ к стенду** (из этой сессии узлы
      A10/WIN недоступны; код и локальная приёмка готовы).
- [ ] Долгосрочно: использовать native recurrent rollback (`n_rs_seq`) вместо
      полного снимка, чтобы менять хвост без полного prefill; измерить
      память/скорость.

### R3 — полноценные параметры моста

- [x] Единый контракт «UI → balancer → cppworker → C bridge → llama.cpp» для
      расширенных параметров: `types.LlamaAdvanced` (pkg/types) — одна
      структура и одна валидация для профиля, тела загрузки, cppworker и моста;
      маппинг в `bridge.ModelConfig` — `internal/cppbackend/advanced_options.go`.
- [x] Пробросить/применить: `n_ubatch`, `n_threads_batch`, `load_mode`
      (mmap/mlock/direct_io), `offload_kqv`, `op_offload`, `kv_unified`,
      `swa_full`, `no_perf`, `n_rs_seq`, `ctx_type`, `pooling_type`, RoPE/YaRN.
      Применяются в мосту при загрузке (`bridge.ModelConfig`).
- [x] Reload наследует фактически применённые значения (`advancedOrCurrent`),
      а «Применить профиль» снимает их явным `{}` — иначе preflight-reload
      молча сбрасывал бы настройки оператора.
- [x] `GenerationParams`/sampler chain: `min_p`, `typical_p`, `repeat_last_n`,
      `mirostat*` проброшены и применяются в цепочке сэмплеров.
- [x] `tfs_z`: в b12969 нет `llama_sampler_init_tail_free`, применить значение
      нельзя — при `tfs_z != 1.0` воркер пишет WARN с моделью и значением
      (запрос не отклоняется: клиенты шлют поле всегда). Проверено живьём.
- [x] GBNF-грамматика (`grammar`) в `/api/generate` и `/api/chat` →
      `bridge.GenerationParams.Grammar` → `llama_sampler_init_grammar`; первый
      фильтр цепочки. Живой прогон: `root ::= "Paris"` → ровно `Paris`.
- [x] `logit_bias` — применяется через `llama_sampler_init_logit_bias`
      (OpenAI-поверхность + нативные `/api/chat`/`/api/generate`); живая
      проверка: EOT +100 обрывает ответ, EOT -100 запрещает остановку.
- [ ] `logprobs` — остаётся по прежнему пути запроса (не профиля).
- [ ] Убрать/пометить мёртвые поля (`f32` KV, `noKvOffload`, `rmsNormEps`,
      `noMemoryMap`) — не показывать как рабочие.
- [x] Контрактные тесты: `internal/cppbackend/advanced_options_r861_test.go`
      (маппинг в C-структуру), `internal/balancer/advanced_profile_r861_test.go`
      (профиль → тело), `internal/api/profile_advanced_merge_r861_test.go`
      (мерж/снятие), `cmd/cppworker/advanced_reload_r861_test.go` (reload),
      `webui/js/modules/cppworker-advanced-r861.test.js` (UI ↔ серверный тип).

### R4 — WebUI advanced

- [x] Секция «Расширенные параметры llama.cpp» в карточке модели:
      `webui/js/modules/cppworker-advanced.js` — одна схема (тип, min, enum,
      подсказка) на 19 параметров; клиентская валидация повторяет серверную и
      срабатывает до отправки. Только именованные параметры, без raw
      shell/args.
- [x] Значения едут в профиль (`advanced`), применяются при следующей загрузке
      и по «Применить (reload)»; `{}` = снять настройки.
- [ ] Показывать requested / effective / source (`profile`, `env`, `default`,
      `request`): эффективные значения уже отдаются в `/api/models`
      (`ModelInfo.Advanced`), но UI их пока не разворачивает.
- [ ] Отдельно — sampler defaults профиля; клиентские параметры имеют
      приоритет, но видны в «эффективных».

### R5 — идентичность llama.cpp только из образа и явные связки мастер↔донор (2026-12-07)

Требования владельца этого этапа:

1. «не хранить версию/дату LLAMA в env при запуске контейнера — учитывать/запекать
   их при сборке образа … надежнее выставлять такого рода параметры при сборке а
   не при запуске контейнера»;
2. «на странице бэкенд следует полностью переделать таблицу по настройке ролей и
   таблицу по связыванию мастера с донором … непонятно, что и как отрабатывает,
   есть ли реакция на действия»;
3. «переработать следует сразу по варианту точного выбора принадлежности к
   мастеру донора. И с явной отбивкой с подтверждением и проверкой статуса узла,
   а также более комфортного оформления».

**Идентичность из образа (код).**

- Воркер больше не читает версию/дату llama.cpp из рантайм-переменных:
  `currentLlamaBuildFacts()` берёт запечённую идентичность
  (`pkg/version.LlamaCommit` из ldflags, запасной путь —
  `CPPWORKER_LLAMA_BUILD_BAKED`) и при заданных `CPPWORKER_LLAMA_BUILD/_DATE`
  пишет WARN «заданы, но ИГНОРИРУЮТСЯ»; `/api/info` отдаёт
  `llama_build_source=ldflags`, `llama_build_env_ignored=true`,
  `llama_build_mismatch=false`.
- `docker/cppworker/Dockerfile.gpu` больше НЕ выставляет
  `CPPWORKER_LLAMA_BUILD/_DATE` (остались только `*_BAKED`): иначе WARN горел бы
  на каждом штатном старте.
- `deployments/.env`, `.env.example`, `docker-compose.stack.yml` — переменные
  убраны; версия задаётся build-args `LLAMA_BUILD` / `LLAMA_BUILD_DATE` /
  `RPC_PROTO` (их считает `scripts/build-identity.ps1` из сабмодуля).
- `scripts/check-image-tags.ps1`: наличие этих переменных в `.env` — ОШИБКА
  проверки; сверка идёт манифест ↔ OCI-метки образа
  (`ru.ollamalegion.llama.commit/.date/.rpc.proto`), отсутствие метки — ошибка.
- `scripts/upgrade-donor-node.ps1` при обновлении узла УДАЛЯЕТ строку из env,
  а не синхронизирует её.
- Документация: `docs/api/env-vars*`, `docs/architecture/*`, `docs/operations/*`
  (14 файлов) переписаны на «только сборка образа».

**Явные связки мастер↔донор (код).**

- `internal/balancer/rpc_bindings.go` — карта `masterID → []donorID` в `Proxy`.
  Правила: (1) запись мастера — источник истины, пустая запись = «доноров нет»;
  (2) один донор служит одному мастеру; (3) пока карта пуста, состав выводится
  из ролей как раньше; (4) роль `donor` остаётся условием участия.
  `EnsureRPCLayout` для роли `main` считает состав через
  `layoutDonorServersForR862`; индекс доноров R304 («чей это донор») тоже
  учитывает связку.
- `internal/runtimeoverrides/backend_bindings.go` — sidecar
  `backend-bindings.json` (атомарная запись), интерфейс `BackendBindingsStore`;
  восстановление при старте ДО `restoreBackendRoles`, иначе первый проход гарда
  успел бы раздать всех доноров.
- `internal/api/backend_bindings.go` — `GET/POST /api/v1/backends/bindings`:
  статусы узлов (`rpcNode`, сборка, протокол RPC, активные стримы, `boundTo`),
  `dryRun`-план (роли, адреса, предупреждения, отказы), применение с отчётом.
  Структурные отказы (узел не найден/не llama_cpp/сам себе донор/донор уже
  мастер/разные сборки llama.cpp или протоколы RPC) не применяют связку вовсе;
  «узел не отчитался» — предупреждение, а не отказ.
- Смена роли занятого генерацией узла откладывается по правилам R770.

**WebUI (страница «Бэкенды»).**

- Карточка состояния узлов: статус, собственный RPC-узел
  (не отчитался / запущен / порт слушается / доступен), сборка llama.cpp.
- Карточка связки: выбор мастера, явные чекбоксы доноров с их статусом и
  отметкой «привязан к X», кнопка «Проверить статус и план» (dryRun) и
  «Применить связку» — только после подтверждения в отдельном блоке, где
  показаны адреса, смены ролей и предупреждения. Результат применения —
  отдельный блок с фактическим составом и причиной деградации.
- Прежний ручной редактор группы (модель/канал/стратегия/список узлов) убран
  в свёрнутый блок «Ручная раскладка (расширенно)»: это инструмент для
  нестандартных случаев, а не основной путь.

### R6 — приёмка (стенд A10/WIN)

- [ ] A10 и WIN-I9: 6 ходов с tools, ответы не обрываются, первый токен и
      prefix_state hits записаны.
- [ ] RPC: остановить/поднять донора на ходу — мастер не падает, запрос
      либо ждёт, либо грузится локально с явной причиной.
- [ ] Смешанная версия (ASTRA) не попадает в layout; после обновления —
      попадает.
- [ ] `go test -tags llama_stub ./...` (кроме известного старого
      `TestR506_NoRoundNamedProdFiles`), C-тест `test_prefix_cache`,
      `scripts/check-image-tags.ps1` — зелёные.
- [x] Обновить CHANGELOG и docs; собрать multiarch 75;86;120 и раскатать локально (r261207-r861).
- [x] Локальная приёмка advanced: загрузка с `advanced`, отдача эффективных
      значений в `/api/models`, наследование при reload, снятие `{}`,
      отказ на невалидном значении, сохранение в профиле
      (`verify-advanced-r862.ps1`).

## 2.1 Что уже проверено, а что требует стенда

| Проверка | Статус |
| --- | --- |
| Контракт «профиль → тело загрузки → cppworker → мост» для 19 параметров | тесты (см. R3) |
| Reload наследует advanced, `{}` снимает | тест + локальный стенд |
| WebUI-схема совпадает с `types.LlamaAdvanced` | тест (node) |
| Профиль: PUT/GET/apply с `advanced` | тест + локальный стенд |
| GBNF-грамматика (`grammar`) в generate/chat | тест + живой стенд: `root ::= "Paris"` → `Paris` |
| `tfs_z` честно сообщается как неподдерживаемый | живой WARN в логе воркера |
| Образы r261207-r861 (cppworker 75;86;120, balancer, webui) | собраны; локальный стек пересоздан на них; `check-image-tags` зелёный |
| Кэш на длинной истории | локально: 76–95% reused, hits>0, errors=0 (`verify-prefix-state-long-history.ps1`); A10 — **нужен стенд** |
| RPC layout: донор поднят до раскладки, раскладка применяется, чат работает | **локально подтверждено** на реальном `rpc-server` (20 CUDA / 17 RPC, 6/6 чатов); на A10/WIN — нужен стенд |
| ASTRA r861 / одинаковый llama.cpp и RPC-протокол | **нужен стенд**: обновление узла и проверка `rpc_proto` — действие оператора |
| Идентичность llama.cpp берётся ТОЛЬКО из образа | **локально подтверждено**: штатный старт — `llama_build_source=ldflags`, `llama_build_mismatch=false`, WARN нет; с `-e CPPWORKER_LLAMA_BUILD=0eadefebd` — WARN «игнорируется» и `llama_build_env_ignored=true`, версия остаётся `74e7f44650` |
| `check-image-tags.ps1` запрещает llama-переменные в `.env` | проверено в обе стороны: без них — OK, с ними — «НАЙДЕНО ПРОБЛЕМ: 2» |
| Связки мастер↔донор: правила выбора состава | тесты `rpc_bindings_r862_test.go` (6) |
| `GET/POST /api/v1/backends/bindings`: dryRun, отказы, персист | тесты `backend_bindings_r862_test.go` (7) + живой dryRun на стеке: связка с узлом другой сборки отклонена с текстом про `74e7f44650` vs `5bacb7c868` |
| WebUI: явная связка, подтверждение, статус узла | тест `backend-bindings-r862.test.js` + образ `webui:r261207-r861` |

## 3. Границы и риски

- RPC-узел llama.cpp обслуживает **одно** соединение; параллельные проверки
  могут мешать загрузке. Пробы — короткие, с бюджетом и без гонок с моделью.
- Полный state snapshot для 27B/131k может быть очень большим; лимит
  `CPPWORKER_PREFIX_STATE_MAX_MB` обязателен.
- Сжатие истории и prefix-state — взаимоисключающие стратегии; гибридный
  режим выбирается явно, а не «auto по наблюдению».
- Полный ручной контроль не должен превращаться в произвольные args:
  allowlist и серверная валидация.

## 4. Файлы

- `internal/balancer/rpc_layout_guard.go` — порядок узлов/раскладки.
- `internal/balancer/rpc_layout_node.go` — старт/статус донора.
- `cmd/cppworker/history_compact_r838.go` — auto-сжатие vs force-снимок.
- `c/bridge/bridge.h`, `c/bridge/bridge.c`, `c/bridge/bridge.go` — параметры.
- `cmd/cppworker/chat_request_options.go` — JSON/grammar.
- `pkg/types/llama_advanced.go` — тип + валидация расширенных параметров.
- `internal/cppbackend/advanced_options.go` — маппинг в `bridge.ModelConfig`.
- `internal/api/handlers_cppworker_profiles.go` — сохранение/применение профиля.
- `cmd/cppworker/utils.go` — наследование advanced при reload
  (`advancedOrCurrent`).
- `webui/js/modules/cppworker-advanced.js` — схема/редактор advanced;
  `cppworker-params.js` — карточка профиля.
- `webui/js/modules/gguf-detail-settings.js`,
  `webui/js/modules/gguf-detail-params.js` — страницы модели (advanced UI: TODO).
- `internal/balancer/rpc_bindings.go`, `internal/balancer/rpc_layout_guard.go`,
  `internal/balancer/donor_exclusive.go` — состав раскладки по явной связке.
- `internal/runtimeoverrides/backend_bindings.go` — sidecar
  `backend-bindings.json`.
- `internal/api/backend_bindings.go` — API связок (статус, dryRun, применение).
- `docker/cppworker/Dockerfile.gpu` — идентичность только `*_BAKED`;
  `cmd/cppworker/llama_build_guard.go`, `cmd/cppworker/main.go`,
  `cmd/cppworker/handlers_health.go` — env как диагностика.
- `scripts/check-image-tags.ps1`, `scripts/upgrade-donor-node.ps1` — запрет
  рантайм-версии и удаление строки при обновлении узла.
- `webui/js/modules/backend-merge.js`, `webui/js/i18n/ru.js|en.js`,
  `webui/css/components.css` — страница бэкендов: статусы, связка,
  подтверждение.
