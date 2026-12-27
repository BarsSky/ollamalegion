# R1119 — общий C++ Windows-слой воркеров: runtime, адаптеры и архитектурная схема

**Дата:** 2026-12-24. **Статус:** план, архитектурная схема и каркас common
runtime созданы; тесты (HTTP, router/auth, WorkerAdapter/Runtime, registration,
JobStore/prefix, HTTP client, auth-policy, streaming, enforced timeout,
registration session, process supervisor, stream-auth wrapper, graceful drain с
proactive idle close, HEAD suppression, genapi error format, async response)
проходят под MinGW и MSVC (11/11); initial Linux build проверен в WSL
(GCC 15.2, common 11/11 + все адаптеры). Skeletons всех четырёх воркеров созданы:
`sdworker` (skeleton + SdEngineClient capabilities/job protocol + image job
service + registration + engine readiness probe + managed engine process, 7/7),
`mediaworker` (health/version/capabilities/auth + registration + built-in
synthetic jobs/artifacts, 3/3), `unimateworker` (health/version/capabilities/auth + registration + synthetic
asset store/preprocess + built-in jobs/artifacts, 4/4), `cppworker`
(health/version + registration, 2/2; opt-in Stage 0 CPU/CUDA/Vulkan llama.cpp
smoke, Stage 1a `LlamaEngine`, Stage 1b engine routes, Stage 2a async
generation queue и Stage 2b NDJSON streaming для `/api/generate` — opt-in
cppworker CTest 6/6 на tiny GGUF). Работать можно параллельно
с текущей разработкой: модуль новый и не меняет Go-код, Docker-образы и
balancer.

**Цель программы:** реализовать общий C++ Windows-слой и поэтапно перевести
на него `cppworker`, `sdworker`, `mediaworker`, `unimateworker` (и следующих
воркеров — по отдельным решениям) по их блок-схемам, с conformance-тестами,
подагентами по модулям и финальной проверкой соответствия схемам; balancer
не менять.

**Связь:** [R1118 — C++ cppworker](2026-12-24-cpp-worker-network.ru.md) —
первый адаптер/потребитель; [R1117](2026-12-24-gpu-backend-cuda-vulkan.ru.md) —
GPU backend; [R1116](2026-12-24-native-install-offline-updates.ru.md) —
упаковка. Архитектурная схема и карта Go-компонентов:
[windows-worker-runtime.ru.md](../architecture/windows-worker-runtime.ru.md)
([EN](../architecture/windows-worker-runtime.md)).

**Границы:** balancer/WebUI не меняются; меняются только воркеры. План не
привязан к конкретной ОС-версии, карте, объёму RAM или модели: решения идут
по capability и контракту адаптера.

## 1. Цель

Сделать **один общий C++-слой для воркеров** (Windows в первую очередь,
Linux — та же кодовая база), чтобы:

- не переписывать сеть/HTTP/JSON/жизненный цикл в каждом воркере отдельно;
- не тащить Go/cgo/MSVC ABI-шов в Windows-сборку;
- переводить воркеры по одному, сохраняя их контракты с balancer;
- использовать существующую Go-архитектуру как источник истины и карту
  модулей, а не начинать с чистого листа;
- иметь поддерживаемую блок-схему: при замене/добавлении модуля обновляются
  схема, интерфейс адаптера и тесты, а не весь Windows-код.

**Первая волна адаптеров:** `cppworker` (llama.cpp), `sdworker`/imageworker
(обвязка над sd-server), `mediaworker` (обвязка над медиа-движками),
`unimateworker` (обвязка над unimate-engine).  
**Позже, по ценности:** `trainer`, `agent`, `gguf-reexport`, `studio2dworker`,
`rpcworker` и другие; для каждого — отдельное решение по адаптеру.
`balancer` и `webui` в этот слой не входят.

**Отдельные блок-схемы и планы адаптеров (первая волна):**

- [cppworker](../architecture/workers/cppworker.ru.md) — llama.cpp/слоты/RPC;
  [R1118](2026-12-24-cpp-worker-network.ru.md) — подробный план;
- [sdworker/imageworker](../architecture/workers/sdworker.ru.md);
- [mediaworker](../architecture/workers/mediaworker.ru.md);
- [unimateworker](../architecture/workers/unimateworker.ru.md).

Разработка каждого адаптера ведётся по его схеме; изменение схемы — до
изменения кода и с обновлением conformance-тестов.

## 2. Вне рамок

- **Balancer/WebUI остаются Go** — они не связаны с CUDA/MSVC и не требуют
  переноса ради сборки.
- Не менять протоколы клиентов и canonical-слой; адаптеры обязаны сохранять
  существующие поверхности и семантику.
- Не переписывать движки (llama.cpp, sd.cpp, ACE-Step, UniMate, torch) — они
  остаются нативными/внешними процессами.
- Не обещать, что все воркеры перейдут одновременно; миграция по одному.
- Не делать этот слой «умным» относительно конкретных моделей/движков:
  engine-specific поведение остаётся в адаптерах.
- Не решать здесь GPU backend-выбор — это R1117.

## 3. Go-архитектура как основа

Сейчас общие для воркеров вещи уже существуют в Go, но размазаны по `cmd/*`
и внутренним пакетам. Их нужно сначала описать как контракт, затем перенести
в общий C++ runtime:

| Go-компонент | Роль | Куда идёт в C++ |
|---|---|---|
| `cmd/*/main.go` | флаги/env, порт, healthcheck, запуск | runtime: config/lifecycle/health |
| `internal/workersrv/serve.go` | Serve, graceful shutdown, env-дефолты | runtime: serve/shutdown/config |
| `net/http` + роутеры `cmd/sdworker/router.go`, `cmd/mediaworker/main.go`, `cmd/unimateworker/main.go` | HTTP/JSON/SSE/админ-поверхности | common `http` (Boost.Beast) + router |
| `internal/genapi`, `internal/genjob` | job API, очередь, cancel, artifacts | common `jobs`; адаптеры специфики |
| регистрация в `cmd/*/registration.go`/`balancer_register.go` | backend ID, advert host, регистрация | common `registry` |
| `internal/cppbackend` | llama.cpp, слоты, RPC, модель | adapter `cppworker` (R1118) |
| `internal/sdbackend` | sd-server client, очереди/прогресс | adapter `sdworker` |
| `internal/mediaengine` | каталог/движки медиа | adapter `mediaworker` |
| `internal/unimate` | движки/ассеты анимации | adapter `unimateworker` |
| `internal/hfpull`, HF-хендлеры | загрузка/кэш весов, прогресс | common `download` (опционально) |
| `pkg/version` / identity | версия, commit, проверка штампа | common identity/metrics |
| `internal/balancer` | маршрутизация, очередь, профили | **не трогаем** |

- Таблица должна поддерживаться вместе с архитектурной схемой: при
  переименовании/переносе Go-пакета или C++ модуля обновляется и она.
- Общий слой не копирует **бизнес-логику** движка; он даёт инфраструктуру и
  интерфейсы. Специфика (слоты cppworker, job-модель media/unimate, image
  formats) — в адаптерах.
- Если две поверхности совпадают по контракту (auth, health, metrics,
  регистрация, cancel, JSON ошибки), это выносится в common; если различаются
  — адаптер сохраняет своё поведение.

### 3.1. Модель исполнения: lead и подагенты

- **Lead** владеет общим runtime, интерфейсом адаптеров, архитектурной
  документацией, интеграцией и финальной проверкой соответствия схемам.
- **Один подагент — один адаптер/модуль** (`cppworker`, `sdworker`,
  `mediaworker`, `unimateworker`), когда начинается реализация. Подагент
  меняет только свой модуль и его тесты; общие файлы runtime/контракт —
  только через lead. Для крупных изменений — отдельная ветка/worktree, затем
  ревью и интеграция lead'ом.
- **Общий контракт фиксируется до параллельной работы**: интерфейс адаптера,
  HTTP-фильтры/auth/health/registration, формат ошибок. Без этого подагенты
  будут расходиться в поведении.
- **Порядок:** сначала common runtime + один простой адаптер как вертикальный
  срез; `cppworker` — параллельно после фиксации контракта (R1118); затем
  mediaworker/unimateworker. Подагент не переписывает balancer и не
  дублирует common-слой.
- **После каждого модуля:** сравнение реализации с его блок-схемой, прогон
  conformance/тестов, обновление схемы/карты при изменении интерфейса.
  Финальная общая проверка — lead: все адаптеры, отсутствие изменений
  balancer, единый контракт, зависимости/место на диске.
- Подагенты не запускаются «вслепую» до готовности контракта common runtime;
  план допускает запуск по одному модулю после этого.

## 4. Состав общего C++ runtime

- **Transport/runtime:** Boost.Beast + Boost.Asio, HTTP/1.1, chunked/SSE/
  NDJSON, keep-alive, TLS (OpenSSL), асинхронность, backpressure, таймауты,
  отмена/закрытие соединений.
- **API/observability:** health, metrics, version/identity, auth, JSON-ошибки,
  capabilities, debug bundle, лимиты тел/соединений, graceful drain.
- **Registry:** регистрация в balancer, advertise host/port, heartbeat/retry,
  backend ID, capabilities; тот же контракт, что у Go-воркеров.
- **Jobs:** общая очередь/job-state/cancel/artifacts для media/image/unimate;
  cppworker использует свои слоты/батч-планировщик, а не навязчивую job-модель.
- **Engine adapter interface:** load/unload, list/models, capabilities,
  generate (включая streaming), cancel, health; adapters for native
  llama.cpp and HTTP engines. Выбор/маршрутизация — в адаптере, не в common.
- **Download/cache:** опциональный общий клиент для весов/HF (libcurl,
  прогресс, отмена, лимиты); не тащить, если воркеру это не нужно.
- **Данные/процессы:** пути конфигов/артефактов/моделей, identity, логи,
  дочерние процессы только там, где это нужно воркеру (например, RPC-server
  у cppworker).
- **Windows-интеграция:** служба/консоль, MSVC, приватные runtime-каталоги,
  app-local DLL, корректная остановка и логи; без MinGW+CUDA.
- **Linux:** та же кодовая база на GCC/Clang; systemd/CLI-совместимость.

## 5. Модуль сборки и границы

- Отдельный новый C++-модуль, например `native/worker-runtime/` и
  `native/adapters/<worker>/` (имя зафиксировать в этапе 0).
- Собственный CMake; не входит в Go-сборку и Docker-образы, пока адаптер не
  готов; CI-задание опциональное/новое.
- Общий runtime — библиотека; каждый воркер — отдельный исполняемый файл,
  который линкует runtime + свой адаптер.
- Изменения в Go по возможности не требуются; при необходимости — только
  документация/интеграционный адаптер, без переписывания balancer.
- Старый Go-воркер остаётся fallback и эталоном поведения до приёмки.

## 6. Boost и управление зависимостями

**Политика Boost:**

- Предпочтение **header-only**: Boost.Beast и Boost.Asio использовать без
  компилируемых Boost-библиотек; Boost.System — header-only; проверять на
  выбранной версии.
- Не тащить весь Boost: собирать/поставлять только необходимые заголовки
  (например, через `bcp` или минимальный pinned-набор); в runtime не
  класть исходники Boost.
- Если конкретный модуль Boost требует компиляции — собирать **только этот
  модуль**; избегать `Boost.Filesystem/Thread/ProgramOptions`, где хватает
  `std::filesystem`, `std::thread`/Asio, собственного разбора CLI.
- `nlohmann/json` — header-only; OpenSSL/libcurl — только необходимые
  компоненты. Версии закреплены; notices/лицензии сохраняются.

**Дисциплина диска и зависимостей:**

- Отдельный build-каталог/зависимости; не ставить их глобально в систему.
- Не оставлять неудачно скачанные/собранные пакеты, ненужные toolchain-
  каталоги и дубли; удалять, если никто не использует.
- Хранить manifest зависимостей (имя, версия, источник, лицензия, зачем).
- CI-проверка свободного места перед сборкой и после очистки; бюджет места
  для CMake/Boost/OpenSSL/libcurl; чистить объектные/временные файлы и
  устаревшие кэши.
- Не добавлять зависимость «на всякий случай»; при отказе от библиотеки
  удалить её из manifest и сборочных файлов.

## 7. Архитектурная схема и документация

- Парная документация:
  [RU](../architecture/windows-worker-runtime.ru.md) /
  [EN](../architecture/windows-worker-runtime.md).
- На схеме: клиенты → balancer (Go, без изменений) → общий C++ runtime →
  adapters → engines (native llama.cpp / HTTP sd/media/unimate).
- На схеме и в таблице явно отмечено, что общий слой не знает модель/движок,
  а знает контракт; adapter-specific части вынесены.
- **Правило изменения:** если меняется/добавляется модуль, сначала
  обновляются схема + карта Go→C++ + интерфейс адаптера + conformance-тесты,
  затем код. Это защищает от «потеряться» при переписывании.
- Документ не привязан к конкретному хосту/модели; примеры — только
  архитектурные роли.

## 8. Этапы

### Этап 0. Архитектура и контракт (параллельно с текущей разработкой)

- [ ] Зафиксировать инвентарь воркеров и матрицу «какие поверхности/фичи
  нужны»; отметить must-have первой волны.
- [ ] Утвердить архитектурную схему и таблицу Go→C++.
- [ ] Зафиксировать интерфейс адаптера и границы common vs adapter; отдельно
  проверить, что cppworker-слоты не ломаются общей job-моделью.
- [x] Выбрать имя/расположение отдельного модуля, CMake-структуру, политику
  Boost (header-only/minimal) и список зависимостей. Каркас:
  `native/worker-runtime`; см. инкремент 1.
- [x] Проверить build на Windows MSVC (каркас) и Linux (WSL GCC 15.2,
  header-only Boost 1.84 из MinGW-prefix; Linux Boost pinned ещё нужен);
  требования к месту/зависимостям зафиксированы.

**Выход:** утверждённые схема/контракт; каркас собирается, Go-сборка и
balancer не затронуты.

### Этап 1. Common runtime

- [ ] config/env/flags, logging, identity, health/healthcheck, graceful
  shutdown, service/console режим.
- [ ] HTTP/1.1 server, router, auth, лимиты, JSON-ошибки, metrics, SSE/NDJSON,
  backpressure/cancel/timeouts.
- [ ] registration/heartbeat/backend capabilities; совместимость с текущим
  balancer-контрактом.
- [ ] Опциональные jobs/downloads; базовые тесты.
- [ ] **Тесты:** сеть/стриминг/отмена/health/регистрация; Windows/Linux;
  отсутствие ненужных Boost-библиотек.

### Этап 2. Адаптеры первой волны

- [ ] `sdworker` adapter: HTTP-клиент sd-server, job/queue/cancel, текущие
  image-поверхности; conformance с Go-воркером.
- [ ] `mediaworker` adapter: engines/catalog/jobs/artifacts; conformance.
- [ ] `unimateworker` adapter: assets/engines/jobs; conformance.
- [ ] `cppworker` adapter: использовать R1118; common runtime не дублировать.
- [ ] Каждый адаптер можно собрать/запустить отдельно; Go-воркер остаётся
  fallback.

### Этап 3. Windows-сборка и чистка зависимостей

- [ ] MSVC-сборка common + адаптеров; OpenSSL/libcurl/Boost только нужные
  части; CUDA/Vulkan — через R1117.
- [ ] CI-проверки: Windows/Linux, header-only Boost, отсутствие лишних
  бинарников/библиотек, диск-бюджет, manifest.
- [ ] Проверка, что runtime не требует глобального Python/Node/Boost/OpenSSL/
  CUDA; приватные каталоги.

### Этап 4. Canary и расширение

- [ ] один воркер на отдельном порту/узле; сравнение с Go-воркером;
- [ ] перевод по одному adapter; откат на Go;
- [ ] trainer/agent/gguf/studio/rpcworker — только отдельным решением;
- [ ] обновление архитектурной схемы и планов после каждого изменения.

## 9. Тесты

- common: HTTP/1.1, chunked/SSE/NDJSON, keep-alive, slow client, cancel,
  timeouts, body limits, auth, TLS, health, metrics, registration.
- jobs: queue/ordering/limits/cancel/artifacts; для cppworker — отдельные
  slot/scheduler-тесты (R1118).
- adapters: контрактные/ golden-тесты против Go-воркеров; коды/заголовки/
  JSON/streaming; отсутствие изменений в balancer-контракте.
- build: MSVC/Linux; header-only Boost; dependency manifest; disk/cleanup;
  отсутствие глобальных установок.
- миграция: canary, откат, одновременная работа Go/C++ на разных портах;
  тяжёлые тесты — на отдельных ресурсах, без конфликта за карту.

## 10. Риски и решения

1. **Слишком общий слой** — попытка закодировать все воркеры в common.
   Контрмера: common только инфраструктура; adapter-specific — в адаптерах;
   контрактные тесты.
2. **Повторение Go-кода/дрейф** — использовать Go как эталон и
   conformance-тесты; не копировать бизнес-логику без тестов.
3. **Boost/зависимости раздувают диск и сборку** — header-only/минимальный
   набор; manifest; удаление ненужного; CI-бюджет; не тащить весь Boost.
4. **Windows CUDA** — остаётся R1117; common-слой не обязан знать CUDA, но
   сборка должна быть MSVC-совместима.
5. **Несколько процессов/воркеров** — не менять balancer; регистрация и
   порты как сейчас; canary на отдельных портах.
6. **Долгий параллельный период** — Go и C++ версии должны иметь общий
   контракт и тесты; не удалять Go до приёмки.

## 11. Открытые решения

1. Точный список воркеров первой волны (предложение: cppworker, sdworker,
   mediaworker, unimateworker).
2. Общий runtime как библиотека + отдельные exe (рекомендую) или один
   универсальный exe с адаптерами?
3. Использовать ли `bcp`/pinned Boost-заголовки; какие Boost-модули
   реально нужны (Beast/Asio/System only?).
4. Объём common для job/download: выносить ли HF/кэш/архивы или оставить
   адаптерам.
5. Windows-служба: один С++-сервис на воркер или общий launcher/супервизор
   (обсуждается с R1116).
6. Нужны ли trainer/agent/gguf-reexport в этом слое или это отдельные
   long-term планы.
7. Точные версии Boost/OpenSSL/libcurl и политика обновления/лицензий.

## 12. Инкременты

### Инкремент 1 — каркас common runtime (2026-12-24)

- [x] Создан отдельный модуль `native/worker-runtime` с собственным CMake;
  Go-сборка, Docker и balancer не затронуты.
- [x] Boost.Beast/Asio используются только как заголовки; CMake ищет
  `boost/beast.hpp`, компилируемые Boost-библиотеки не линкуются.
- [x] Реализован асинхронный HTTP/1.1-сервер: generic handler, keep-alive,
  лимит тела (413), обработка конкурентных запросов, остановка listener.
- [x] Тесты: health, 404, echo, body limit, 8 параллельных клиентов; CTest
  **1/1** под MinGW 13.2 (Boost 1.84 headers) и MSVC 19.44 (header-only Boost).
  Build-каталоги `build-mingw`/`build-msvc` игнорируются git; ~27/88 MiB,
  удалить после стабилизации при необходимости.
- [x] Зафиксирована политика Boost/диска в R1119 §6 и
  `native/worker-runtime/README.md`.

### Инкремент 2 — router и auth (2026-12-24)

- [x] `Router`: exact-path маршруты, метод/путь, query не участвует в матчинге,
  `404`, `405` с `Allow`, настраиваемый not-found.
- [x] `ApiAuth`: `Authorization: Bearer` приоритетнее `X-API-Token`,
  case-insensitive lookup заголовка, fallback при неверной схеме/пустом
  Bearer, пустой токен = dev-режим, constant-time сравнение.
- [x] Тесты: health/404/405/query + auth-приоритеты/fallback/dev/401 wrapper;
  CTest **2/2** под MinGW и MSVC.

### Инкремент 3 — WorkerAdapter/Runtime (2026-12-24)

- [x] `WorkerAdapter`: name, `register_routes`, `start`/`stop`;
- [x] `WorkerRuntime`: adapter routes → common router/auth → HTTP server,
  единый lifecycle; adapter-owned health/routes сохраняют контракт воркера;
- [x] compositional test: health, protected route 401/200, adapter start/stop
  exactly once; CTest **3/3** под MinGW и MSVC.

### Инкремент 4 — registration и JSON (2026-12-24)

- [x] Вендорен `nlohmann/json` 3.12.0 (header-only, MIT, notices) для общих
  JSON-поверхностей; см. `native/worker-runtime/third_party/nlohmann`.
- [x] `build_registration_payload` + `register_backend`: POST
  `/api/v1/backends`, worker-specific `extra`, настраиваемое поле порта,
  `X-API-Token`, статусы 200/201/409 как done; `http://` в этом инкременте.
- [x] Тесты: форма payload, 201/409, ошибки 400/500/401 и неподдерживаемый
  `https`; CTest **4/4** под MinGW и MSVC.
- [ ] Ещё не реализовано: metrics/identity/healthcheck, graceful drain,
  jobs/download; initial Linux build проверен в инкременте 22,
  производственный pinned/vendored Boost остаётся открытым.

### Инкремент 5 — первый адаптер `sdworker` (2026-12-24)

- [x] Подагент `sdworker-dev` реализовал отдельный модуль
  [`native/adapters/sdworker`](../../native/adapters/sdworker/README.md):
  `SdWorkerAdapter`, `SdWorkerConfig`/`SdWorkerState`, CMake, тесты.
- [x] `GET /health` и `GET /api/image/capabilities` (public, как у Go
  sdworker), JSON в форме Go-контракта для unloaded-состояния.
- [x] Lead независимо проверил сборку/тесты: MinGW и MSVC; CTest **1/1**
  адаптера; общий runtime не изменялся.
- [ ] Адаптер пока не реализует sd-server/engine wiring, job queue, HF,
  registry и registration; это следующие инкременты.
- [ ] `cppworker` впереди; skeletons `mediaworker`/`unimateworker` — см.
  инкремент 9.

### Инкремент 6 — JobStore и prefix-маршруты (2026-12-24)

- [x] `JobStore`: состояния queued/running/completed/failed/canceled,
  лимит активных, create/get/list/stats/active, mark_running, progress/stage,
  complete/fail, cancel queued/request/cancel-flag, mark_canceled, purge,
  timestamps и JSON с скрытием локального пути артефакта.
- [x] `Router::add_prefix`: longest-prefix после exact; 405/`Allow` для
  префиксных маршрутов; query не участвует в матчинге.
- [x] Тесты JobStore и prefix-роутера; CTest **5/5** под MinGW и MSVC.
- [ ] Ещё не подключены к адаптеру `sdworker` и не реализованы общие
  job-HTTP-эндпоинты/движок-клиент; SSE/NDJSON, retry/heartbeat, metrics,
  downloads и graceful drain остаются впереди.

### Инкремент 7 — общий HTTP-клиент (2026-12-24)

- [x] `HttpClient`: синхронный HTTP/1.1-клиент на Boost.Beast, разбор
  `http://host[:port][/path][?query]`; headers/body; статус, ответные headers
  и body; transport/parse errors; поле timeout enforced с инкремента 14.
- [x] `register_backend` переведён на общий клиент; отдельный HTTP-код
  регистрации удалён.
- [x] Тесты: GET/POST, custom headers, query, 404, https и invalid URL;
  CTest **6/6** под MinGW и MSVC.
- [ ] TLS/curl, async-клиент, SSE/NDJSON, retry/heartbeat, downloads и
  graceful drain остаются впереди.

### Инкремент 8 — sd-engine client (sdworker, подагент) (2026-12-24)

- [x] `SdEngineClient` на общем `HttpClient`: `GET /sdcpp/v1/capabilities`
  с `Accept: application/json`, base URL/поле timeout, разбор model/defaults/
  features/limits/loras/upscalers и сохранение `raw`;
- [x] явные ошибки invalid_config/transport/status/parse; status-коды и
  upstream error code/message; без выдуманной revision (в контракте движка её
  нет);
- [x] тесты с fake engine на общем `HttpServer`: успех, missing fields,
  unreachable, invalid JSON/wrong types, 503/400/500, invalid config;
  MinGW/MSVC **2/2** теста адаптера;
- [ ] Не подключён к `/health` и `/api/image/capabilities`; process
  spawn/supervision, job submission/polling/cancel и model registry впереди.

### Инкремент 9 — skeletons mediaworker/unimateworker (подагенты) (2026-12-24)

- [x] `mediaworker-dev`: `MediaWorkerAdapter` — public `/health`,
  auth-protected `/api/version` и `/api/media/capabilities`, CMake/tests;
  MinGW/MSVC CTest **1/1**.
- [x] `unimateworker-dev`: `UnimateWorkerAdapter` — public `/health`,
  auth-protected `/api/version` и `/api/unimate/capabilities`, CMake/tests;
  MinGW/MSVC CTest **1/1**.
- [x] Оба адаптера не меняли common runtime и честно не изобретают
  engines/models/job-данные; omissions описаны в их README.
- [x] Content-type 401 в common `ApiAuth` выровнен до
  `application/json; charset=utf-8` (как genapi).
- [x] Известные conformance-различия common auth (порядок `X-API-Token`/
  `Bearer`, auth до маршрутизации, форма 401) решены в инкременте 10.
- [x] Подагенты по модулям запущены: `sdworker-dev`, `mediaworker-dev`,
  `unimateworker-dev`; `cppworker` пока нет.

### Инкремент 10 — auth-policy и conformance (2026-12-24)

- [x] `ApiAuthOrder` (`bearer_first` / `x_api_token_first`),
  `UnauthorizedFormat` (`generic` / `genapi`) и флаг `before_routing`;
  пустой токен по-прежнему dev-режим.
- [x] `WorkerRuntime` при `before_routing` проверяет auth до маршрутизации,
  кроме `/health`; для genapi-воркеров это даёт 401 на неизвестный путь без
  токена.
- [x] mediaworker/unimateworker используют `make_api_auth` с
  `x_api_token_first`, `before_routing`, `UnauthorizedFormat::genapi`;
  cppworker-семейство сохраняет прежний `bearer_first` по умолчанию.
- [x] Тесты common: порядок заголовков, fallback, genapi-envelope,
  before-routing/health-exempt; CTest **6/6** под MinGW и MSVC.
- [x] Тесты media/unimate обновлены под genapi-политику; по **1/1** под
  MinGW и MSVC.
- [ ] Остаются conformance-различия: компактные 404/405 тела common router
  против nested genapi-envelope; `POST /health` 405 против Go health-path;
  отсутствие завершающего newline в JSON.

### Инкремент 11 — надёжность HTTP-клиента/сервера (2026-12-24)

- [x] Найдена причина периодического зависания/повреждения heap в
  `test_registration` (стресс 50 прогонов): sync-запросы через
  `beast::tcp_stream` + уничтожение локального `io_context` зависали в
  `win_iocp_io_context::shutdown`/`win_thread::join` (timer thread Asio).
- [x] `HttpClient` переведён на plain `tcp::socket`; стресс MinGW debug/release
  **50/50** и общий CTest **6/6**.
- [x] `HttpServer` хранит acceptor/options/handler в общем `State`, использует
  atomic stopped и закрывает acceptor через `asio::post` — устранена гонка
  stop/accept и UAF posted-handler.
- [x] Enforced timeout клиента реализован в инкременте 14.

### Инкремент 12 — SSE/NDJSON streaming (2026-12-24)

- [x] `StreamWriter` (thread-safe write/finish), `StreamResponse`
  (status/content-type/headers/start), chunked framing, async start после
  отправки headers, queue cap 8 MiB, закрытие после final chunk.
- [x] `Router::dispatch`, `stream_get`/`add_stream`/prefix-stream;
  `HttpServer` Dispatcher-constructor с `DispatcherTag`; `WorkerRuntime`
  использует dispatch (обычные и streaming-маршруты).
- [x] Тесты: sync stream, custom headers/content-type, запись из отдельного
  потока; CTest **7/7** под MinGW и MSVC.
- [ ] Auth-wrapper для streaming-маршрутов, keep-alive streaming,
  streaming-specific cancel/backpressure и подключение к адаптерам впереди.

### Инкремент 13 — skeleton cppworker (подагент) (2026-12-24)

- [x] `cppworker-dev`: `CppWorkerAdapter` — public `/health`, `/api/health`,
  `/api/v1/cppworker/health`, `/api/version`; identity/version config;
  CMake/tests; MinGW/MSVC CTest **1/1**.
- [x] Общий runtime не менялся; llama.cpp/cgo, модели, inference/streaming,
  admin-auth и registration не реализованы.
- [ ] Основная миграция cppworker (R1118): движок, планировщик/слоты,
  inference+streaming, model lifecycle, RPC и conformance — впереди.

### Инкремент 14 — enforced HTTP timeout (2026-12-24)

- [x] `HttpClient` переведён на Asio async exchange (`async_connect`,
  `http::async_write`, `http::async_read`) с `steady_timer` deadline на
  вызывающем потоке; sync DNS resolve остаётся вне deadline.
- [x] Таймаут закрывает socket и возвращает `request timed out`; deadline
  проверен slow-handler тестом (20 ms) в `test_http_client`.
- [x] Registration/engine timeout-поля теперь реально enforced; README
  адаптеров обновлены.
- [ ] Остаётся: auth-wrapper для streaming, keep-alive streaming,
  retry/heartbeat, downloads и graceful drain.

### Инкремент 15 — sd-engine job protocol (sdworker, подагент) (2026-12-25)

- [x] `SdEngineClient`: типизированный `SdImgGenRequest`/детерминированная
  сериализация; `POST /sdcpp/v1/img_gen`, `GET /sdcpp/v1/jobs/{id}`,
  `POST /sdcpp/v1/jobs/{id}/cancel`; классификация cancel 200/204/404/409/410
  и explicit errors.
- [x] Разбор submit/job/result/error, сохранение `raw`, path escaping ID;
  adapter routes/JobStore/process supervision не затронуты.
- [x] Тесты fake engine: запросы, 202/200, polling, malformed JSON, transport
  and status errors; MinGW/MSVC CTest **3/3**.
- [x] Далее: adapter job service на JobStore, engine supervision/model
  lifecycle и подключение job-клиента к HTTP-маршрутам — первый vertical
  slice реализован в инкременте 16.

### Инкремент 16 — sdworker image job service (подагент) (2026-12-25)

- [x] `ImageJobService`: generate → JobStore → один executor → submit/poll
  engine → artifact extraction; native `/api/image/generate`,
  `/api/image/jobs`, `/api/image/jobs/{id}`, cancel; health queue counters
  обновляются из JobStore.
- [x] Отмена queued локальная; running — через engine cancel с маппингом
  409/404/410/2xx; завершённые/неизвестные — явные 409/404; artifacts только
  из completed engine result с decodable b64_json.
- [x] Тесты fake engine: generate/poll/artifacts/failure/cancel/stop/health;
  MinGW/MSVC CTest **4/4**.
- [ ] Остаётся: process supervision/model lifecycle, registry/HF, OpenAI Images
  и SDAPI, sync/url response modes, progress/SSE, TTL и concurrency.

### Инкремент 17 — registration session (2026-12-25)

- [x] `RegistrationSession`: фоновый POST с retry, optional GET-heartbeat,
  optional best-effort DELETE, conflict-policy для auto-registered/operator,
  max-attempts, stop-join.
- [x] Тесты: retry/heartbeat/unregister, conflict без retry и DELETE,
  max-attempts, heartbeat error; CTest **8/8** под MinGW и MSVC.
- [x] `sdworker` подключён к `RegistrationSession` в инкременте 18;
  media/unimate — в инкременте 19; cppworker — в инкременте 21.

### Инкремент 18 — sdworker self-registration (подагент) (2026-12-25)

- [x] `SdRegistrationConfig` и payload, совместимый с Go sdworker:
  `imagePort`, `image_cpp`, labels, gpu/weight/maxConcurrent/maxModels и
  release identity; registration disabled by default.
- [x] `SdWorkerAdapter` владеет `RegistrationSession`:
  start/stop, retry, heartbeat, DELETE; conflict policy = operator-owned 409
  без retry/DELETE; токен только в outbound `X-API-Token`.
- [x] Тесты fake balancer: payload/headers, retry, heartbeat, stop DELETE,
  conflict, disabled/missing config, clean stop с job service; MinGW/MSVC
  CTest **5/5**.
- [ ] Process supervision/model lifecycle, registry/HF, OpenAI/SDAPI,
  progress/SSE, TTL/concurrency и registration остальных адаптеров — впереди.

### Инкремент 19 — media/unimate self-registration (подагенты) (2026-12-25)

- [x] `mediaworker-reg`: mediaworker registration config/payload
  (`mediaPort`, `media_gen`, `openai-compatible`, labels), opt-in session,
  retry 12×5s, 409 as success, no DELETE; MinGW/MSVC CTest **2/2**.
- [x] `unimateworker-reg`: unimateworker registration config/payload
  (`unimatePort`, `unimate`, `openai-compatible`, labels), opt-in session,
  retry 12×5s, 409 as success, no DELETE; MinGW/MSVC CTest **2/2**.
- [x] Registration tokens remain outbound-only; health/version/capabilities and
  auth behavior preserved; disabled/missing config no-op.
- [ ] cppworker registration, engine/job services for media/unimate and process
  supervision/models remain in front.

### Инкремент 20 — sdworker engine readiness probe (подагент) (2026-12-25)

- [x] Opt-in background probe (`SdEngineProbeConfig`, disabled by default)
  переиспользует `jobs.engine`; state mapping:
  model name → loaded/model_loaded, no model → not_loaded, probe failure →
  error/engine_error; PID не выдумывается.
- [x] Health/capabilities overlay: `engine` raw, model/state/ready, safe
  engine-limit merge, JobStore-backed queue counters; остановка probe
  корректна. MinGW/MSVC CTest **6/6**.
- [ ] Process supervision/model load/unload, registry/HF и OpenAI/SDAPI — ещё
  впереди.

### Инкремент 21 — cppworker self-registration (подагент) (2026-12-25)

- [x] `CppWorkerRegistrationConfig`: `cppWorkerPort`, `llama_cpp`, labels,
  capacity/gpu/weight/buildInfo, release identity, `cppWorkerApiToken`
  (outbound only); disabled by default, no host defaults.
- [x] `RegistrationSession` integration: retry, 409 as success,
  `unregister_on_stop=true`, heartbeat default off; token isolation from
  health/version responses.
- [x] Fake-balancer tests: payload/headers/retry/409/DELETE/identity/token
  isolation/disabled config; MinGW/MSVC CTest **2/2**.
- [ ] Реальный llama.cpp bridge, model lifecycle, inference/streaming и RPC —
  основная миграция R1118 ещё впереди.

### Инкремент 22 — Linux build verification (2026-12-25)

- [x] Common runtime собран и проверен CTest **8/8** в WSL Ubuntu с GCC 15.2
  (Boost 1.84 headers из MinGW-prefix, временный build в `/tmp`).
- [x] Все четыре адаптера собраны и протестированы на Linux: sdworker
  **6/6**, mediaworker **2/2**, unimateworker **2/2**, cppworker **2/2**.
- [x] Windows MinGW/MSVC остаются зелёными; новых зависимостей/глобальных
  установок не было. Linux Boost pinned и CUDA/Vulkan остаются впереди.
- [ ] GCC 15/Boost 1.84 выдаёт `-Wstringop-overflow` warning в Asio resolver;
  тесты проходят; production Boost нужно перепроверить.

### Инкремент 23 — common process supervisor (2026-12-25)

- [x] `ProcessSupervisor`: start/observe/wait/force-stop, spec из executable,
  arguments и working directory; Windows `CreateProcessW`/`TerminateProcess`,
  POSIX `fork`/`execvp` + CLOEXEC exec-error pipe + SIGTERM/SIGKILL.
- [x] Тесты: start, повторный start, marker/wait, natural exit code, timeout,
  missing executable, wait у незапущенного; CTest **9/9** под MinGW/MSVC и
  Linux (WSL GCC 15.2).
- [ ] Ограничения: stdout/stderr/environment наследуются, output capture и
  env overrides нет, restart/backoff нет, Windows job object / POSIX process
  group для внуков-сирот не реализованы. В sdworker подключён в инкременте 25.

### Инкремент 24 — stream auth wrapper (2026-12-25)

- [x] `ApiAuth::wrap_stream(StreamHandler)`: 401 для stream-маршрута в
  настроенном generic/genapi формате, запись тела и finish через
  `StreamWriter`; успешный токен делегирует внутреннему handler.
- [x] Тесты: generic/genapi 401, тело/завершение, валидный Bearer;
  existing `ol_worker_runtime_router_auth` зелёный; common **9/9** под
  MinGW/MSVC и Linux.
- [ ] 401 в stream-маршруте уходит chunked; в конкретный stream-endpoint
  адаптера пока не подключён.

### Инкремент 25 — sdworker managed engine process (подагент) (2026-12-25)

- [x] Opt-in `SdEngineProcessConfig` + `EngineProcess` на общем
  `ProcessSupervisor`; executable/arguments/working_directory полностью
  задаёт composition root, без model/port defaults.
- [x] Lifecycle start: process → jobs → probe → registration; stop:
  registration → probe → jobs → process. Live PID в health/capabilities,
  stale PID не выставляется; start failure/natural exit дают state=error,
  ready=false и `engine_error`.
- [x] Helper-child тесты: disabled default, cwd launch, PID, no orphan,
  missing executable, natural exit, clean stop с probe/registration/jobs;
  MinGW/MSVC/Linux **7/7**.
- [ ] Model registry/load/unload, restart/backoff, log capture и graceful
  engine shutdown ещё впереди.

### Инкремент 26 — mediaworker built-in synthetic job service (подагент) (2026-12-25)

- [x] Встроенные synthetic engines `mock-audio/mock-tone` (wav) и
  `mock-mesh/mock-cube` (glb); Go-совместимый выбор model/format/default и
  явные отказы; capabilities с engines/limits/source=builtin.
- [x] `MediaJobService` на JobStore: bounded queue, worker threads, progress,
  cancellation, artifacts `output.wav`/`output.glb`, health `active`.
- [x] Роуты `/api/media/jobs` create/list, `/jobs/{id}` get/cancel,
  `/artifacts/{job}/{name}`; safe artifact path; genapi auth/registration
  сохранены. MinGW/MSVC/Linux CTest **3/3**, jobs test повторён.
- [ ] Внешние engine catalogs/HTTP engines, HF, engine admin, `/log`/`/progress`,
  filters, Range/HEAD, identity/env binding — впереди; Go body limit 1 MiB
  против общего 8 MiB.

### Инкремент 27 — genapi router error format (2026-12-25)

- [x] `RouterErrorFormat::genapi`: 404/405 вложенный
  `{"error":{"code":...,"message":...}}` с `application/json; charset=utf-8`;
  compact default сохранён.
- [x] mediaworker и unimateworker выбирают genapi format; их 404/405 теперь
  используют nested envelope; route-specific тексты и method-agnostic /health
  остаются отличиями.
- [x] Тесты router/auth + media/unimate; common **9/9**, media **3/3**,
  unimate **2/2** под MinGW/MSVC.

### Инкремент 28 — graceful drain common HTTP (2026-12-25)

- [x] `HttpServer::drain(on_drained)`: остановка accept, атомарный учёт
  in-flight запросов вместе с решением о drain, callback на io_context после
  последнего активного запроса; keep-alive закрывается после ответа;
  новые запросы на idle-соединениях отклоняются.
- [x] Тест: заблокированный запрос завершается до callback, новые соединения
  после drain отклоняются; CTest **10/10** под MinGW/MSVC и Linux.
- [x] Idle keep-alive сокеты без активного запроса теперь закрываются
  проактивно (инкремент 29); streaming учитывается как in-flight и завершает
  drain при finish/close.

### Инкремент 29 — proactive idle drain (2026-12-25)

- [x] Drain собирает accepted sessions на io_context: idle keep-alive
  закрываются сразу, active завершают текущий запрос и закрываются; callback
  ждёт и in-flight запросы, и session-drain фазу.
- [x] Новые accept, гонящиеся с drain, закрываются без входа в router.
- [x] Тест: idle keep-alive сокет закрыт drain; CTest **10/10** под
  MinGW/MSVC и Linux, drain stress 5/5.
- [ ] Drain всё ещё не подключён к composition root/signal handling; отдельный
  stream-drain тест не добавлен.

### Инкремент 30 — unimateworker synthetic asset store (подагент) (2026-12-25)

- [x] `UnimateAssetStore` с персистентностью `asset.json`, reload и
  interrupted-preprocessing → failed; upload validation glb/gltf/fbx, лимиты
  150 MiB/32 актива, safe names/IDs.
- [x] Multipart parser без новых зависимостей; routes: list/upload/get/delete,
  preprocess, files (preview.png/summary.json); genapi auth/registration и
  capabilities с assets/limits сохранены.
- [x] Built-in mock preprocess: canonical GLB, `cond.npy`, `preview.png`
  (320×180), `summary.json` с name/n_joints/face_pair; failed-card semantics.
- [x] Тесты: upload/list/get/preprocess/download/delete, glTF/FBX, invalid
  extension/oversize/non-multipart/traversal/count limit, auth, busy/failed/
  interrupted, persistence, clean stop; MinGW/MSVC/Linux **3/3**.
- [ ] Jobs/engine generation, external catalogs/HF/admin, assets reviewer и
  Range/HEAD-body пока впереди (HEAD body исправлен в инкременте 32), а будущий
  executable должен поднять `max_body_bytes` под 150 MiB asset limit.

### Инкремент 31 — unimateworker built-in jobs (подагент) (2026-12-25)

- [x] `UnimateJobService` на JobStore: max_active=4, worker threads, mock
  steps/delay, owned lifecycle, queued/running cancel, autoPreprocess.
- [x] Built-in `mock-unimate`/`mock-walk`: glb/glb+fbx resolution, mock
  generation (copied canonical rig + preview + ASCII FBX), progress/stages,
  artifact contract checks, Go-shaped JobView/status/filter.
- [x] Routes POST/GET `/api/unimate/jobs`, GET/DELETE `/jobs/{id}`, GET
  `/artifacts/{job}/{name}`, `?status=` filter, limit 100, 202+Location,
  queue-full 409; health active и capabilities (engines/models/formats/cancel/
  limits) обновлены; genapi auth/registration/assets сохранены.
- [x] Тесты: upload/preprocess asset, glb и glb+fbx jobs, artifacts/downloads,
  list/filter, queued/running cancellation, queue-full, validation,
  autoPreprocess, model forms, contract failure, auth, capabilities/health,
  clean stop; MinGW/MSVC/Linux **4/4**.
- [ ] Нет synthesized animation/Go validate_glb animation contract; job history
  in-memory; artifact Range/HEAD и `/log`/`/progress` отсутствуют; external
  engines/HF/admin/assets reviewer впереди. Удаление актива при активной
  job-ссылке пока не блокируется.

### Инкремент 32 — common HEAD suppression (2026-12-25)

- [x] `HttpServer` для HEAD-запросов отправляет только status/headers с
  `Content-Length` от GET-тела и не отправляет body; работает и для явных
  HEAD-маршрутов (asset files), и для ответов Router/ошибок.
- [x] `HttpClient` для HEAD читает только header block и возвращает пустое
  тело; `Content-Length` сохраняется.
- [x] Тесты: server HEAD suppress body/content-length, client HEAD без body;
  unimate asset HEAD helper обновлён; common **10/10**, unimate **4/4** под
  MinGW/MSVC/Linux.
- [ ] Router пока не делает fallback HEAD→GET для GET-only маршрутов; HEAD
  к streaming-маршрутам не подавляет тело. Нужен отдельный conformance-
  increment.

### Инкремент 33 — cppworker Stage 0 CPU llama.cpp spike (подагент) (2026-12-25)

- [x] `OL_CPPWORKER_ENABLE_LLAMA=ON` подключает `c/llama.cpp` напрямую как
  static CPU-only; common/tests/tools/server/examples/app выключены, GPU
  backends выключены.
- [x] Smoke target `ol_cppworker_llama_smoke` вызывает llama backend/API без
  модели; прошёл на MSVC 19.44, MinGW GCC 13.2 и Linux WSL GCC 15.2. MSVC
  build 138.3 MB, MinGW 38.0 MB, Linux 40 MB; каталоги после замера удалены.
- [x] Default adapter build остаётся 2/2; c/llama.cpp не изменялся.
- [ ] Vulkan, model load/context/tokenizer, inference, scheduler, routes и
  adapter lifecycle ещё не начаты; MinGW требует target-scoped
  `_WIN32_WINNT=0x0601` для ggml-cpu.

### Инкремент 34 — cppworker Stage 0 CUDA spike (подагент) (2026-12-25)

- [x] `OL_CPPWORKER_LLAMA_CUDA=ON` (только с `OL_CPPWORKER_ENABLE_LLAMA=ON` и
  MSVC): `GGML_CUDA=ON`, `GGML_CPU=ON`, NCCL off; архитектура только через
  `CMAKE_CUDA_ARCHITECTURES`; MinGW+CUDA отклоняется.
- [x] Smoke ожидает GPU/offload в CUDA-сборке, перечисляет backend devices;
  результат: CUDA 13.3.33, MSVC 19.44, RTX 3070/CC 8.6, `gpu_offload_supported=true`,
  backend_device_count=2. Build 254 edge, ~1785 с, 494.3 MB; удалён.
- [x] CPU MSVC/MinGW smoke остались false; принудительный env override
  проверяет fail; default build 2/2.
- [ ] CUDA smoke не запускает kernels и не грузит модель; CUDA runtime/cuBLAS
  DLL packaging и Vulkan/Linux GPU ещё впереди.

### Инкремент 35 — cppworker Stage 0 Vulkan spike (подагент) (2026-12-25)

- [x] `OL_CPPWORKER_LLAMA_VULKAN=ON` (MSVC, требует `OL_CPPWORKER_ENABLE_LLAMA`;
  CUDA+Vulkan и MinGW+Vulkan отклоняются): `GGML_VULKAN=ON`, `GGML_CPU=ON`.
- [x] CMake нашёл Vulkan SDK 1.4.328.1 без path override; smoke ожидает GPU,
  перечисляет Vulkan0 + CPU, `gpu_offload_supported=true`. Build 372.56 s /
  948.7 MB (основное — FetchContent Shaderc/glslang/SPIRV), удалён.
- [x] CPU MSVC/MinGW regression smoke прошли; CUDA configure-only regression
  прошёл; default adapter 2/2.
- [ ] Shaderc/SPIRV требуют сеть/кэш на build-time; runtime нужен системный
  vulkan-1.dll + NVIDIA ICD. Vulkan smoke не грузит модель/не запускает kernels.

### Инкремент 36 — cppworker Stage 1a LlamaEngine (подагент) (2026-12-25)

- [x] `LlamaEngine` (opt-in): RAII load/unload, explicit model path, context
  params, tokenize, greedy generation с EOG/max/context stop, metadata/errors;
  single-owner/не thread-safe.
- [x] Deterministic tiny synthetic Llama GGUF (1 layer, 32 vocab/embd/head,
  256 ctx, ~52 KB) генерируется в build tree через gguf-py; никаких весов в
  репозитории/сети.
- [x] Opt-in engine CTest: load/meta/tokenize/6-token deterministic generate/
  zero-token/context-limit/EOG/prompt chunking/reload/error cases; MSVC и
  MinGW **4/4**. Default build 2/2.
- [ ] Engine не подключён к adapter routes/lifecycle; нет `/api/tags`/`/api/show`,
  model registry, HTTP generation/streaming, scheduler; GPU engine inference
  не тестировался (CUDA/Vulkan configure-only).

### Инкремент 37 — any-method routes для genapi baseline (2026-12-25)

- [x] `Router::add_any(path, handler)`: точный путь принимает любой метод;
  method-specific routes остаются прежними, 404/405/Allow сохраняются.
- [x] mediaworker/unimateworker: `/health`, `/api/version`,
  `/api/{media,unimate}/capabilities` переведены на any-method, как в Go
  genapi; job/asset routes остаются method-explicit.
- [x] Тесты router any-method + media/unimate POST baseline; common **10/10**,
  media **3/3**, unimate **4/4** под MinGW/MSVC/Linux.
- [ ] cppworker health/version any-method и HEAD→GET fallback не менялись;
  неизвестные/неподдерживаемые методы job/asset routes по-прежнему 405.

### Инкремент 38 — cppworker Stage 1b engine service/routes (подагент) (2026-12-25)

- [x] `CppWorkerEngineConfig` (disabled by default, explicit model catalog/default,
  CPU-only offload default) и `EngineService` с single-model load/unload,
  serialized engine ops, health snapshots; engine disabled → явный 503.
- [x] Public `/api/tags`, `/api/show` (GET), `/api/generate` non-stream greedy;
  auth-protected `/api/models/load`/`unload`; `stream=true` → 501; Ollama-style
  done/count fields; llama.cpp real version in `/health` when available.
- [x] Opt-in CTest: catalog/auth/health/tags/show/load aliases/generate/unload/
  errors/stop/503; MSVC и MinGW **5/5**; default build 2/2.
- [ ] Нет scheduler/concurrent generation, lazy auto-load/replacement,
  streaming, cancel, sampling/context continuation, `/api/models`, `/api/ps`/
  `/api/info`, Go-exact `/api/show` POST; HTTP handler generation блокирует
  single io thread до появления scheduler.

### Инкремент 39 — common AsyncResponse (2026-12-25)

- [x] `AsyncResponse` + `AsyncHandler` + `Router::add_async`: handler запускает
  работу на другом потоке, completion постится на executor сессии и отправляет
  обычный `Response` с version/keep-alive/Content-Length.
- [x] Request остаётся active до completion; drain ждёт его; повторный/поздний
  completion игнорируется/безопасен; HEAD/async обрабатывается send_head.
- [x] Новый CTest `ol_worker_runtime_async`: async-запрос не блокирует
  synchronous request; common **11/11** MinGW/MSVC/Linux.
- [ ] `AsyncResponse` пока не используется адаптерами (cppworker generate всё
  ещё sync); async auth wrapper, cancel/timeout и streaming-адаптация впереди.

### Инкремент 40 — async auth wrapper + WorkerRuntime work guard (2026-12-25)

- [x] `ApiAuth::wrap_async(AsyncHandler)`: 401 завершает AsyncResponse обычным
  Response, валидный токен делегирует handler; тест на 401/200.
- [x] `WorkerRuntime` держит executor work guard до завершения adapter stop;
  delayed async completion может быть доставлен после stop, а posted handler
  удерживает io_context до выполнения. Guard снимается после adapter stop.
- [x] Common **11/11**; async auth/work-guard проверены в opt-in cppworker
  async generation тесте.
- [ ] Work guard не заменяет scheduler; adapter обязан join-ить своих
  workers/завершать accepted AsyncResponse.

### Инкремент 41 — cppworker Stage 2a bounded generation scheduler (подагент) (2026-12-25)

- [x] `GenerationScheduler`: один worker thread, bounded queue
  (`generation_queue_limit`, 0 = только active), queue full → **429**,
  stopping → **503**, admin gate для load/unload → **409 busy** при активной
  очереди/генерации.
- [x] `/api/generate` при наличии engine зарегистрирован через async route:
  handler валидирует/enqueue и немедленно возвращает AsyncResponse; worker
  завершает финальный Ollama-style Response. Health/tags/show остаются
  отзывчивыми во время генерации.
- [x] Stop: queued jobs завершаются 503, running job дожидается, worker join;
  затем engine unload и registration stop. Engine-disabled/LLAMA OFF сохраняет
  sync 503 fallback.
- [x] Opt-in CTest: HTTP async generation, queue limit, responsive health/tags,
  busy load/unload, concurrent accepted requests, clean stop; MSVC/MinGW **6/6**.
  Independent verification found a race where the queue slot was released only
  after the completion callback; slot is now released before completion and the
  route/async tests pass 5× stress.
- [ ] Streaming chat/OpenAI/cancel/timeout, slots/scheduler classes,
  multi-worker/parallel generation, sampling и lazy model lifecycle ещё впереди
  (NDJSON streaming `/api/generate` добавлен Stage 2b).

### Инкремент 42 — hybrid dispatch routes (2026-12-25)

- [x] `Router::add_dispatch(method, path, handler)`: один route может вернуть
  Response, AsyncResponse или StreamResponse в зависимости от запроса;
  используется для `/api/generate` stream/non-stream.
- [x] Method matching/404/405/Allow сохраняются; auth для dispatch route
  оборачивается caller-ом; router test на Response dispatch + method mismatch.
- [x] Common остаётся **11/11** под MinGW/MSVC/Linux.
- [ ] Нет generic auth-wrapper для dispatch route и cancel/disconnect hooks;
  streaming-политика остаётся за адаптером.

### Инкремент 43 — cppworker Stage 2b NDJSON streaming (подагент) (2026-12-25)

- [x] `LlamaEngine::generate(..., on_token)`, `EngineService` callback и
  `Router::add_dispatch` для `/api/generate`: `stream:false` → AsyncResponse,
  `stream:true` → NDJSON StreamResponse; pre-header reservation до выдачи
  статуса; queue-full/validation/admin-busy/stopping до заголовков.
- [x] Общий single worker/queue с admin gate; health/tags/show остаются
  отзывчивыми во время stream; stop дожидается running stream и завершает
  queued stream явным NDJSON error frame.
- [x] Opt-in `ol_cppworker_llama_async` покрывает stream/non-stream,
  порядок кадров, `done`/counts, queue full 429, admin 409, clean stop и
  unavailable 503; README фиксирует CTest 6/6 на MSVC/MinGW (не перезапускалось
  в этой проверке).
- [ ] Нет client-disconnect cancel, chat/OpenAI streaming, timeout, usage
  semantics, multi-slot/scheduler classes, RPC/MoE/MTP; см. R1118 §0.1.

## 13. Журнал

- 2026-12-24: план и архитектурная схема подготовлены; создан каркас common
  runtime и тесты. Balancer не затрагивается; новый C++-модуль разрабатывается
  параллельно с Go/Docker-направлением. Boost — header-only/минимальный
  набор; зависимости и место на диске — под контролем.
- 2026-12-24: каркас `native/worker-runtime` собран и проверен: MinGW и MSVC
  CTest 1/1; затем router/auth (2/2), WorkerAdapter/WorkerRuntime (3/3),
  registration/JSON (4/4), первый адаптер `sdworker` (подагент, MinGW/MSVC
  CTest 1/1), JobStore/prefix-маршруты (5/5), общий HTTP-клиент (6/6) и
  sd-engine client (2/2). Затем skeletons mediaworker и unimateworker
  (по 1/1) через подагентов; content-type 401 выровнен. Auth-policy
  (order/before-routing/envelope) реализован и проверен. Затем найден и
  исправлен периодический hang/crash HTTP-клиента (Beast tcp_stream timer);
  regression — 50/50 стресс-прогонов. Затем реализован SSE/NDJSON streaming
  (7/7 тестов). Затем skeleton `cppworker` (health/version, 1/1) через
  подагента и enforced HTTP timeout (slow-handler тест, 7/7). Затем job
  protocol sd-server в SdEngineClient (3/3) и image job service на JobStore
  (4/4). Затем registration session (8/8 common) и sdworker self-registration
  (5/5), затем self-registration media/unimate (по 2/2), engine readiness probe
  sdworker (6/6) и cppworker registration (2/2). Затем Linux build/test в WSL:
  common 8/8 и все четыре адаптера зелёные. Затем common process supervisor
  (9/9) и stream auth wrapper, затем sdworker managed engine process (7/7).
  Затем mediaworker synthetic job service (3/3), genapi router error format и
  graceful drain (10/10 common), затем proactive idle drain, unimate asset
  store (3/3), unimate built-in jobs (4/4), common HEAD suppression и cppworker
  Stage 0 CPU llama.cpp spike, затем CUDA и Vulkan MSVC spikes. Затем Stage 1a
  `LlamaEngine` с tiny GGUF (4/4 opt-in), then Stage 1b engine service и
  routes (5/5), затем any-method routes для genapi baseline и common
  AsyncResponse (11/11), async auth/work guard и cppworker Stage 2a async
  generation queue (6/6 opt-in), затем hybrid dispatch routes для
  stream/non-stream. Stage 2b NDJSON streaming `/api/generate` и common
  `AsyncResponse`/dispatch отражены выше; streaming chat/OpenAI, cancel/timeout,
  scheduler classes и внешние media engines ещё впереди.
- 2026-12-27: сверка с последними изменениями Go-воркера (R1134–R1195,
  R1124/R1126, R1123, R1196–R1217) зафиксирована в R1115 Appendix A и
  R1118 §0.1; нативные требования к RPC/MoE/MTP/operator/capability и
  backend-exclusion уточнены. Native-код в ходе проверки не менялся.
- 2026-12-27: добавлен standalone composition root `ol_cppworker` в cppworker
  adapter (не common runtime); default CTest 3/3 MinGW, CLI `/health` smoke.
  Это не меняет общий runtime и не переводит Go-воркер на native.
