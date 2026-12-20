# OllamaLegion — балансировщик для llama.cpp / Ollama-стека

[English version](README.md)

OllamaLegion собирает одну или несколько машин с потребительскими GPU в единый пул вывода
за одним адресом. Балансировщик распределяет запросы между бэкендами `llama.cpp` (текст) и
`stable-diffusion.cpp` (картинки), сам выбирает узел по свободным ресурсам, поднимает модель
там, где её нет в памяти, и отдаёт WebUI для управления кластером. Клиенты работают через
привычные API: **Ollama**, **OpenAI** и A1111 (`/sdapi/v1/*`).

Что берёт на себя балансировщик:

- **Маршрутизация** — выбор бэкенда по GPU/VRAM/CPU/RAM, привязка модели и сессии клиента.
- **Очередь допуска** — вместо мгновенного 503 ждём слот (`LB_ADMISSION_WAIT_SEC`) или бэкенд (`LB_BACKEND_WAIT_SEC`).
- **Окно контекста на слот** — при нескольких слотах суммарное окно делится между ними.
- **Холодная загрузка** — модель, которой нет в памяти, поднимается на свободном бэкенде.
- **WebUI** — узлы и раскладка, очередь, сессии, модели, логи, диагностика, роли `admin`/`viewer`.

Архитектура коротко: клиент -> балансер (`:18080` Ollama, `:18079` OpenAI) -> выбор бэкенда,
preflight окна и очередь -> `cppworker` (llama.cpp, `:18092`) или `imageworker` (sd.cpp,
`:18093`); часть слоёв может уйти на донорный узел по llama.cpp RPC. Подробнее —
[жизненный цикл запроса](docs/architecture/request-lifecycle-guide.ru.md) и
[балансировка и сессии](docs/architecture/balancing-guide.ru.md).

## Текущий выпуск

| Что | Значение |
|---|---|
| Версия / раунд | `0.7.623` / R868 (2026-12-10) |
| `cppworker` | образ `ollama-legion/cppworker:gpu-r261210-r868`, `sha256:7807349b5347…` |
| `balancer` | образ `ollama-legion/balancer:r261210-r868`, `sha256:e688e4edf898…` |
| `webui` | образ `ollama-legion/webui:r261210-r868`, `sha256:239354e13331…` |
| llama.cpp в образах | `cd2112da81` (цель Muse Glimmer 1.5, 2026-12-19), `rpc_proto=12.0.0` |

Что изменилось в R868:

- **R868 — split GGUF переносится всеми частями.** «Поделиться моделью» раньше
  копировала один файл (первую часть split-модели): на приёмнике оставалась
  модель без остальных shard'ов, llama.cpp её не грузил, а отчёт задания был
  зелёным. Теперь воркер отдаёт манифест состава
  (`GET /api/models/export/manifest`) и файлы по частям (`export?part=N`; для
  split-модели без `part` — 409), а балансер качает части по одной, считает
  прогресс по сумме байтов и сверяет состав на приёмнике. Старый источник без
  манифеста получает отказ вместо молчаливой неполной копии. Одиночный `.gguf` и
  image-bundle идут прежними путями. Подробнее —
  [release notes](docs/releases/v0.7.623-release-notes.ru.md).
- **R865–R867** (структурный разбор ответа, выравнивание UTF-8, приёмка по
  архиву) — в [release notes v0.7.622](docs/releases/v0.7.622-release-notes.ru.md).
- **R862–R864** (идентичность из образа, явные связки мастер↔донор, загрузки вне
  слоя контейнера, история без «получи заново») — в
  [release notes v0.7.621](docs/releases/v0.7.621-release-notes.ru.md).

## Быстрый старт

### Требования

- Docker 24+ с Compose v2; для GPU-воркера — драйвер NVIDIA и `nvidia-container-toolkit`.
- Git с сабмодулями: `c/llama.cpp` — фиксированный сабмодуль, без него `cppworker` не собрать.
- Минимальный готовый пресет — 8 ГБ VRAM (`rtx30-8gb`); балансеру хватает ~512 МБ ОЗУ.
- Команды даны для Windows/PowerShell 7 (`pwsh`), bash-эквиваленты — в комментариях.

### Окружение (один раз)

```powershell
git clone --recurse-submodules https://github.com/BarsSky/ollamalegion.git
cd ollamalegion
Copy-Item deployments/.env.example deployments/.env              # bash: cp deployments/.env.example deployments/.env
Copy-Item deployments/.env.bundled-with-agent.example deployments/.env.bundled-with-agent
```

Обязательное в `deployments/.env`:

| Переменная | Зачем |
|---|---|
| `CPPWORKER_API_TOKEN` | единый токен стека (балансер, воркеры, WebUI); публичный дефолт `changeme-bundled-with-agent-token` — смените |
| `LB_ADMIN_USER`, `LB_ADMIN_PASSWORD` | первый администратор WebUI (логин живёт в балансере, не в WebUI) |
| `BALANCER_TAG`, `WEBUI_TAG`, `CPPWORKER_GPU_TAG`, `IMAGE_WORKER_TAG`, `AGENT_TAG` | теги образов; скрипт выпуска пишет их сам |

`CUDA_ARCH` (в примере `75;86;120`) задаётся там же и определяет архитектуры сборки `cppworker`.

**Версию llama.cpp в `.env` не задают.** Коммит/дата llama.cpp и версия протокола RPC
пекутся в образ на сборке (build-аргументы `LLAMA_BUILD` / `LLAMA_BUILD_DATE` /
`RPC_PROTO` → `ENV CPPWORKER_LLAMA_BUILD_BAKED` + ldflags). Если добавить в
`deployments/.env` `CPPWORKER_LLAMA_BUILD` или `CPPWORKER_LLAMA_BUILD_DATE`, воркер
напишет WARN «заданы, но ИГНОРИРУЮТСЯ», а `scripts/check-image-tags.ps1` упадёт:
версия меняется только пересборкой образа. Фактическое значение — в `/api/info`
(`llama_build`, `llama_build_date`, `llama_build_source`, `rpc_proto`).

### Запуск

```powershell
pwsh -File scripts/release-all.ps1 -Tag <тег>   # сборка с идентичностью, теги в .env, раскатка
```

Когда образы нужных тегов уже есть, достаточно compose:

```bash
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d
```

**С нуля (образов ещё нет):** вместо прямого `docker compose up -d` — `pwsh -File scripts/up-stack.ps1`
(или `./scripts/up-stack.sh`). Скрипт вычисляет идентичность сборки из git (её требует стража R486 в
Dockerfile'ах), собирает только недостающие образы и поднимает стек; подробнее —
[up-from-scratch.ru.md](docs/operations/up-from-scratch.ru.md).

Прямой `up -d` на машине без образов соберёт их сам: compose подставляет build-arg'и идентичности
со значением `dev`, поэтому чистая копия репозитория собирается без лишних шагов — такой образ
честно сообщает `commit=dev`. Чтобы вшить настоящий коммит (он виден в «Диагностике → Версии»),
сначала выставите идентичность:

```bash
# Linux / macOS: в текущую оболочку, затем сборка
eval "$(./scripts/build-identity.sh)"
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d

# …либо один раз записать блок в deployments/.env (compose прочитает сам)
./scripts/build-identity.sh --write
```

```powershell
# Windows: те же значения, PowerShell-вариант
pwsh -File scripts/build-identity.ps1 -BuildArgs     # строки --build-arg GIT_COMMIT=...
pwsh -File scripts/up-stack.ps1                      # или сразу собрать с идентичностью
```

`GIT_COMMIT`, `GIT_COMMIT_FULL`, `GIT_COMMIT_DATE`, `BUILD_DATE`, `BUILD_AUTHOR` берутся из
окружения процесса (не из `.env`): стража R486 требует, чтобы идентичность была ВШИТА в образ.

### Загрузки моделей: на томе моделей (R863)

Каталог загрузок по умолчанию — `<modelsDir>/.downloads`, то есть на том же томе, что и
модели. Раньше дефолтом был `./downloads` ВНУТРИ контейнера: на Windows/Docker Desktop
файл модели оставался в `docker_data.vhdx` и после удаления, а место освобождалось только
сжатием виртуального диска. Явный `CPPWORKER_DOWNLOADS_DIR` (или `downloadsDir` в конфиге
воркера) по-прежнему главнее — загрузки можно вынести на отдельный быстрый диск.
Куда качаем — видно в логе старта воркера (`huggingface: downloads dir` с `dir` и
`models_dir`); скрытый `.downloads` не попадает в инвентарь моделей. Подробности и
однократное сжатие уже раздутого vhdx — в
[docs/operations/docker-disk-full.ru.md](docs/operations/docker-disk-full.ru.md).

### Раскладка: явные связки «мастер ↔ донор» (R862.1)

Кому донор отдаёт память, задаёт оператор, а не вывод из ролей. На странице «Бэкенды»
карточка «Связка «мастер ↔ доноры»»: выбрать мастера, отметить доноров чекбоксами
(видно состояние узла, сборку и «привязан к»), нажать «Проверить статус и план» —
это `dryRun`, который ничего не меняет, — и применить только из блока подтверждения.
Результат — отдельный блок с фактическим составом и причиной деградации. Структурные
отказы (узел не найден / не `llama_cpp` / сам себе донор / донор уже мастер / разные
сборки llama.cpp или протоколы RPC) связку не применяют вообще; «узел не отчитался» —
предупреждение. Тот же API — `GET/POST /api/v1/backends/bindings`; правила и матрица
отказов — [docs/architecture/rpc-layout-rules.ru.md §6c](docs/architecture/rpc-layout-rules.ru.md),
страница и поля — [docs/webui/backends/README.ru.md](docs/webui/backends/README.ru.md).

### Адреса после старта

| Адрес | Что это |
|---|---|
| `http://localhost:18080` | Ollama-native: `/api/chat`, `/api/generate`, `/api/tags`, `/api/ps` |
| `http://localhost:18079` | OpenAI: `/v1/chat/completions`, `/v1/models`, `/v1/images/*`, `/sdapi/v1/*` |
| `http://localhost:18081` | admin API: бэкенды, очередь, метрики, WebSocket; наружу не публикуйте |
| `http://localhost:18083` | WebUI |
| `:18092`, `:18093` | `cppworker` и `imageworker` — служебные, для внутренней сети |
| `:18095`, `:18096`, `:18097`, `:18100` | `gguf-reexport`, `mediaworker`, `trainer`, `unimateworker` — модульные порты только на loopback |
| `:18101` | `unimate-engine` — движок анимаций (профиль `unimate-engine` в stack или отдельный compose, loopback) |

Внешние порты — `LB_PORT`, `LB_OPENAI_PORT`, `LB_ADMIN_PORT`, `WEBUI_PORT`, `CPPWORKER_PORT_HOST`,
`SDWORKER_PORT`, `MEDIA_WORKER_PORT`, `TRAINER_PORT_HOST`, `UNIMATE_WORKER_PORT_HOST`,
`UNIMATE_ENGINE_PORT_HOST`.

### Карта модулей

Восемь компонентов стенда: семь сервисов поднимает `--profile all` (балансер, WebUI,
cppworker, imageworker, mediaworker, trainer, gguf-reexport), а агент метрик — отдельный
сервис/роль узла. Анимация (`unimateworker` + `unimate-engine`, образ движка ~8-10 ГБ и
веса CC BY-NC 4.0) доступна явными профилями `unimate` / `unimate-engine` в stack и
отдельным compose-проектом; в `--profile all` не входит.
Подробная работа с каждым — по ссылке в последней колонке.

| Модуль | Сервис | Страница WebUI | Что делает | Документация |
| --- | --- | --- | --- | --- |
| Балансер | `loadbalancer` | все | маршрутизация, очередь допуска, окно контекста, раскладка, API-совместимость (Ollama/OpenAI/A1111), вход WebUI | [request-lifecycle-guide.ru.md](docs/architecture/request-lifecycle-guide.ru.md), [balancing-guide.ru.md](docs/architecture/balancing-guide.ru.md) |
| Текст (cppworker) | `cppworker-gpu` | Модели / GGUF | llama.cpp на GPU: окно, KV-кэш, слои, раскладка по узлам, reasoning | [cppworker-model-params.ru.md](docs/features/cppworker-model-params.ru.md), [layer-sharding.ru.md](docs/architecture/layer-sharding.ru.md) |
| Агент метрик | `agent` (и встроенный агент) | Monitor | GPU/CPU/RAM-метрики узла для балансера: внешний агент или встроенный в воркер | [agent-deployment.ru.md](docs/operations/agent-deployment.ru.md), [cppworker-metrics-collection.ru.md](docs/api/cppworker-metrics-collection.ru.md) |
| Картинки | `imageworker` | Image-модели | stable-diffusion.cpp: генерация и редактирование, bundle'ы моделей | [image-generation.ru.md](docs/features/image-generation.ru.md) |
| Медиа | `mediaworker` | Медиа | музыка (ACE-Step) и 3D (Hunyuan3D) через адаптеры движков | [media-engines.ru.md](docs/features/media-engines.ru.md) |
| Анимация | `unimateworker` + `unimate-engine` (профили `unimate` / `unimate-engine` или отдельный compose-проект) | Анимация | 3D-анимация UniMate: риг + промпт → GLB/FBX/превью; движок UniMate (torch/CUDA/bpy) и веса CC BY-NC 4.0 | [unimate.ru.md](docs/features/unimate.ru.md) |
| Обучение | `trainer` | Обучение | QLoRA/SFT прогоны: форма, прогресс, лог, чекпоинты, продолжение | [trainer.ru.md](docs/operations/trainer.ru.md), [trainer-engines.ru.md](docs/features/trainer-engines.ru.md) |
| GGUF | `gguf-reexport` | GGUF | пересборка/конвертация файлов моделей, ре-экспорт | [gguf-reexport.ru.md](docs/operations/gguf-reexport.ru.md) |
| WebUI | `webui` | — | управление кластером: пользователи и роли, модели, очередь, логи, диагностика | [webui/README.ru.md](docs/webui/README.ru.md) |

`--profile all` поднимает все модули стенда сразу. Медиа, обучение и анимация — полноценные
типы бэкендов (`media_gen`, `trainer`, `unimate`) со своим портом, поверхностью и health-check.
Если на стенде больше одного медиа-воркера, тренажёра или unimateworker'а, на странице есть
селектор воркера, а каждый запрос несёт `?backend=`; без явного выбора балансер берёт первый
здоровый. Записи тренажёров и unimate видны в «Кластере», но в текстовый пул и в VRAM-пулы
инференса они не попадают — у каждого свой гейт. Анимация включается явно:
`--profile unimate` поднимает `unimateworker` (работает на встроенной синтетике),
`--profile unimate-engine` добавляет тяжёлый GPU-движок (образ ~8-10 ГБ и веса CC BY-NC 4.0;
в `full`/`all` не входят). Тот же модуль доступен отдельным compose-проектом
`deployments/docker-compose.unimate.yml`.

Раскладка по нескольким GPU/узлам: узел-донор отдаёт VRAM мастеру по RPC
(`rpc-node` профиль / `CPPWORKER_RPC_SERVER_ENABLED`; на странице GGUF у донора видны
занятая и свободная память, роль и предупреждение «занят своими моделями»). Кто чей
донор — задаётся явно (см. «Раскладка: явные связки» выше).

Модули вынесены в отдельные профили (`media`, `train`, `reexport`), поэтому на машине с
одной картой их включают по одному: обучение и медиа-движки занимают GPU эксклюзивно.
`--profile all` — для просторной/многокарточной машины или стенда-витрины. Роли узла
(`rpc-node`, `legacy-agent`, `ollama`) в `all` НЕ входят намеренно: узел не может быть
одновременно полным стендом и донором/внешним сборщиком метрик.

**CUDA-образ imageworker.** По умолчанию собирается Vulkan (AMD/Intel и NVIDIA там, где
ICD проброшен). Там, где Vulkan-NVIDIA в контейнер не приезжает (Windows + Docker
Desktop/WSL2), собирают CUDA-вариант:

```bash
# deployments/.env
IMAGE_WORKER_BUILD_TARGET=imageworker-cuda
IMAGE_WORKER_RUNTIME_BASE=nvidia/cuda:12.2.0-runtime-ubuntu22.04
IMAGE_WORKER_CUDA_DEVEL_BASE=dockerhub.timeweb.cloud/nvidia/cuda:12.2.0-devel-ubuntu22.04
IMAGE_WORKER_CUDA_ARCH=86        # RTX 30xx; для Blackwell добавьте ;120 и CUDA 12.8+
cd deployments && docker compose -f docker-compose.stack.yml --profile full --profile worker build imageworker
```

Замер на RTX 3070 8 ГиБ: sd15-q4 512x512/6 шагов — CPU 236 с против CUDA 3.65 с;
qwen-image-2.1 (16 ГиБ весов) на 8 ГиБ идёт только со
`SDWORKER_EXTRA_ARGS=--offload-to-cpu --backend te=cpu` (248.6 с холодный, 44.8 с тёплый
на 512x512/4 шага). Подробности — `docs/features/image-generation.ru.md` §11.

Новые страницы и их долги описаны в `docs/operations/trainer.ru.md` (§9.1, §10) и
`docs/features/media-engines.ru.md`; сборка стенда с нуля — в
`docs/operations/clean-host-build.ru.md`.
### Проверка и первая модель

```bash
TOKEN=$(grep '^CPPWORKER_API_TOKEN=' deployments/.env | cut -d= -f2)
# PowerShell: $TOKEN = ((Get-Content deployments/.env | ? { $_ -match '^CPPWORKER_API_TOKEN=' }) -split '=',2)[1]
curl -s http://localhost:18081/api/v1/ping                                # 200 — балансер жив
curl -s http://localhost:18081/api/v1/health                              # здоровье без токена
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/backends   # бэкенды и статусы
curl -s http://localhost:18080/api/tags | jq -r '.models[].name'          # модели на диске
```

WebUI — `http://localhost:18083`, вход парой `LB_ADMIN_USER`/`LB_ADMIN_PASSWORD`. Первый запрос
к незагруженной модели обслуживается столько, сколько длится загрузка (27B Q4 на A10 — минуты):
балансер ждёт до `LB_AUTO_LOAD_WAIT_SEC` (в этом compose 900 с), затем отдаёт `503` с `Retry-After`.

```bash
curl -s -H "X-API-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"model":"<имя>","messages":[{"role":"user","content":"hi"}],"stream":false}' \
  http://localhost:18080/api/chat
```

**Что приложить к разбору.** `GET /api/v1/diag/bundle` — zip с `summary.json`,
логами балансера и архивами воркеров (токены и пароли не попадают). Для «агент
повторяет одно и то же» этого достаточно: в архиве есть `R758` (повтор хода
клиентом), `R838` (сжатие истории), `reasoning_sent`, `nctx_reload` и `409`; порядок
разбора — [docs/operations/history-and-repetition.ru.md](docs/operations/history-and-repetition.ru.md)
и [docs/operations/troubleshooting.ru.md §2b](docs/operations/troubleshooting.ru.md).

### Остановка и обновление

```bash
docker compose -f deployments/docker-compose.stack.yml --profile all down      # тома сохраняются
docker compose -f deployments/docker-compose.stack.yml --profile all down -v   # вместе с состоянием
```

Обновление — новый выпуск через `scripts/release-all.ps1 -Tag <новый-тег>`; только перепин тегов
без сборки и раскатки — тот же скрипт с `-SkipBuild -NoDeploy`.

## Документация

Оглавление всей документации — [docs/README.ru.md](docs/README.ru.md).

| Документ | О чём |
|---|---|
| [installation.ru.md](docs/getting-started/installation.ru.md) | требования к железу, сборка, stub-режим |
| [deployment.ru.md](docs/getting-started/deployment.ru.md) | развёртывание: профили, окружения, порты |
| [configuration.ru.md](docs/getting-started/configuration.ru.md) | `config.json` балансера и env-переопределения |
| [hardware-presets.ru.md](docs/getting-started/hardware-presets.ru.md) | пресеты под RTX 30xx/40xx/50xx и A10 |
| [deployment-stack.ru.md](docs/operations/deployment-stack.ru.md) | профили, порты, удалённые воркеры, проверки |
| [docker-compose-guide.ru.md](docs/operations/docker-compose-guide.ru.md) | какой compose-файл за что отвечает |
| [deployment-troubleshooting.ru.md](docs/operations/deployment-troubleshooting.ru.md) | живые аварии и ловушки окружения |
| [troubleshooting.ru.md](docs/operations/troubleshooting.ru.md) | общий разбор отказов по симптомам |
| [deployments/README.md](deployments/README.md) | что лежит в `deployments/`, какой файл канонический |
| [request-lifecycle-guide.ru.md](docs/architecture/request-lifecycle-guide.ru.md) | жизненный цикл запроса и его стадии |
| [balancing-guide.ru.md](docs/architecture/balancing-guide.ru.md) | выбор бэкенда и привязка сессий |
| [context-numbers.ru.md](docs/architecture/context-numbers.ru.md) | окно контекста: откуда берутся числа |
| [availability-first-r493.ru.md](docs/architecture/availability-first-r493.ru.md) | почему запрос ждёт при свободных узлах |
| [window-align-r494.ru.md](docs/architecture/window-align-r494.ru.md) | выравнивание окон копий одной модели |
| [feature-switches.ru.md](docs/architecture/feature-switches.ru.md) | флаги: что и чем включается |
| [env-vars.ru.md](docs/api/env-vars.ru.md) | все переменные окружения с дефолтами |
| [api.ru.md](docs/api/api.ru.md) | REST API управления |
| [rpc-benchmark-qwen38.ru.md](docs/features/rpc-benchmark-qwen38.ru.md) | замер раскладки слоёв по RPC на 27B |
| [webui-auth.ru.md](docs/features/webui-auth.ru.md) | вход, роли, CSRF, сессии |
| [webui-demo.ru.md](docs/features/webui-demo.ru.md) | демо-режим: WebUI без кластера |
| [image-generation.ru.md](docs/features/image-generation.ru.md) | генерация изображений на том же балансере |
| [rpc-coordinator.ru.md](docs/architecture/rpc-coordinator.ru.md) | RPC-координатор: роли, состояние, лимиты |
| [rpc-layout-rules.ru.md](docs/architecture/rpc-layout-rules.ru.md) | правила раскладки; §6c — явные связки мастер↔донор и матрица отказов |
| [layer-sharding.ru.md](docs/architecture/layer-sharding.ru.md) | раскладка слоёв по узлам; R864: пропущенная перезагрузка — успех |
| [history-and-repetition.ru.md](docs/operations/history-and-repetition.ru.md) | история диалога, R830/R838, reasoning и «логические повторы» |
| [model-tuning-reference.ru.md](docs/operations/model-tuning-reference.ru.md) | ручки профиля, бюджет размышлений и цена хода |
| [nctx-reload-wait-serve-r771.ru.md](docs/operations/nctx-reload-wait-serve-r771.ru.md) | ожидание вместо `503` на перезагрузке окна |
| [docker-disk-full.ru.md](docs/operations/docker-disk-full.ru.md) | диск Docker переполнен; куда качаются модели (R863) |
| [webui/README.ru.md](docs/webui/README.ru.md) | страницы WebUI и их блоки |
| [debts.ru.md](docs/architecture/debts.ru.md) | реестр осознанно не сделанного |

История выпусков и тегов образов — [CHANGELOG.md](CHANGELOG.md).

## Управление и эксплуатация

Ключевые группы переменных (полный список — [env-vars.ru.md](docs/api/env-vars.ru.md)):

| Группа | Переменные |
|---|---|
| Маршрутизация и очередь | `LB_MODEL_AFFINITY`, `LB_SESSION_STICKINESS`, `LB_ADMISSION_WAIT_SEC`, `LB_BACKEND_WAIT_SEC`, `LB_UNIFIED_ADMISSION` |
| Окно контекста | `LB_NCTX_RELOAD_ENABLED`, `LB_NCTX_RELOAD_MAX_N_CTX`, `LB_NCTX_PREFLIGHT_ENABLED`, `LB_PREFLIGHT_EXACT_TOKENS`, `LB_R459_NEED_RESERVE`, `LB_WINDOW_ALIGN_MAX_N_CTX` |
| Доступ | `CPPWORKER_API_TOKEN`, `LB_ADMIN_USER`, `LB_ADMIN_PASSWORD`, `LB_ADMIN_ENV_SYNC`, `LB_SESSIONS_FILE` |
| Воркер | `CPPWORKER_CTX_SIZE`, `CPPWORKER_GPU_LAYERS`, `CPPWORKER_N_PARALLEL`, `CPPWORKER_VRAM_OVERHEAD_MB` |
| Теги образов | `BALANCER_TAG`, `WEBUI_TAG`, `CPPWORKER_GPU_TAG`, `IMAGE_WORKER_TAG`, `AGENT_TAG`, `CUDA_ARCH` |

Логи и диагностика (в WebUI — страницы «Бэкенды», «Очередь», «Логи», «Диагностика»):

```bash
docker compose -f deployments/docker-compose.stack.yml logs -f loadbalancer cppworker-gpu
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/queue/stats
curl -s -H "X-API-Token: $TOKEN" -o diag.zip http://localhost:18081/api/v1/diag/bundle
```

Выпуск и проверки:

| Скрипт | Что делает |
|---|---|
| `scripts/release-all.ps1` | собрать, протегировать, раскатать; пишет `deployments/.env` и манифест |
| `scripts/check-image-tags.ps1` | согласованность тегов: compose, `.env`, манифест (docker не нужен) |
| `scripts/check_webui_assets.py`, `scripts/check_webui_i18n_keys.py`, `scripts/check_webui_refs.js` | статика WebUI: ассеты без CDN, i18n-ключи, вызовы функций |
| `scripts/check_docs_claims.py` | документация не ссылается на несуществующие файлы и переменные |

## Ограничения и известные особенности

- **Рост окна — только под заявку клиента.** Промпт не влез, а `options.num_ctx` не прислан
  (Cline не присылает) — модель не перезагружается, клиент получает 413
  `context_window_exhausted_no_growth_request` с числами `prompt_tokens`,
  `loaded_window_tokens`, `required_window_tokens`, `requested_n_ctx` и потолками; заявка окна
  выше загруженного растит окно в фоне ([context-numbers.ru.md](docs/architecture/context-numbers.ru.md)).
- **Не-стриминговый preflight — прежний контракт:** заявленное окно выше загруженного —
  синхронная перезагрузка (или `413`, если авто-reload выключен), фонового роста там нет.
- **Слоты делят окно:** `CPPWORKER_N_PARALLEL=1` по умолчанию, при `parallel=2` сессия получает
  половину суммарного окна.
- **Вход принадлежит балансеру:** пользователи и сессии — файлы на томе `balancer_data`
  (`LB_USERS_FILE`, `LB_SESSIONS_FILE`); `LB_ADMIN_*` перезаписывают пароль при
  `LB_ADMIN_ENV_SYNC=1`, удаление тома означает потерю входа.
- **Таймауты по умолчанию выключены:** инференс не ограничен (`LB_REQUEST_TIMEOUT_SEC=0`),
  зависший поток ловит `LB_STREAM_STALL_ABORT_SEC`, первый байт — `LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC`.
- **Пропущенная перезагрузка окна — не отказ:** если загруженное окно уже покрывает
  требование, перезагрузка не запускается, фактическое окно фиксируется у координатора, а
  ждущий запрос обслуживается тем же ответом. `503` с `Retry-After` на таком ходу — дефект
  (R864, [nctx-reload-wait-serve-r771.ru.md](docs/operations/nctx-reload-wait-serve-r771.ru.md)).
- **История принадлежит клиенту:** сервер собирает промпт из того, что прислал клиент
  (R830 — гигиена, R838 — сжатие только между пользовательскими ходами, результаты
  инструментов дословно; R864 — think-блок из `thinking`/`reasoning` возвращается в
  промпт). Каноническая история сессии на сервере **не реализована**; полная передача
  reasoning клиенту остаётся opt-in (R470) —
  [history-and-repetition.ru.md](docs/operations/history-and-repetition.ru.md).
- **`409` на агентском ходу — предупреждение, не отказ:** расхождение assistant-хэша при
  ходе с инструментами обслуживается (`AcceptedBy=agent_tools_r864`); строгий `409`
  остался для прозы — [troubleshooting.ru.md §2b](docs/operations/troubleshooting.ru.md).

## Статус и лицензия

- Последняя запись [CHANGELOG.md](CHANGELOG.md) — 0.7.623 (R868, 2026-12-10).
- Версия, образы и их `sha256` — в разделе [«Текущий выпуск»](#текущий-выпуск).
- Лицензия MIT — [LICENSE.md](LICENSE.md); документация ведётся на русском, часть файлов — только на нём.
