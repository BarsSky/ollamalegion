# deployments/ — что здесь лежит

**Канонический файл — `docker-compose.stack.yml`.** Всё остальное в этой папке
либо историческое, либо узкоспециальное. Если вы разворачиваете стек впервые —
читайте [../README.md](../README.md) и [../docs/operations/deployment-stack.ru.md](../docs/operations/deployment-stack.ru.md),
а из этой папки вам нужны только `docker-compose.stack.yml` и `.env`:

```bash
# из корня репозитория; сабмодуль c/llama.cpp обязателен
git clone --recurse-submodules <repo> ollamalegion && cd ollamalegion
cp deployments/.env.example deployments/.env  # один раз: задать CPPWORKER_API_TOKEN
pwsh -File scripts/up-stack.ps1               # или: ./scripts/up-stack.sh
```

Почему не прямой `docker compose up -d`: на машине без образов он уходит в
сборку и падает на «страже идентичности» — build-args (`GIT_COMMIT`,
`GIT_COMMIT_FULL`, `BUILD_DATE`, для cppworker ещё `LLAMA_BUILD` и `RPC_PROTO`)
считает из git скрипт `scripts/up-stack.ps1` (bash-близнец `scripts/up-stack.sh`).
Порядок и частые отказы — в [docs/operations/up-from-scratch.ru.md](../docs/operations/up-from-scratch.ru.md).
Если образы уже собраны, прямой `up -d` тоже работает: compose ничего не
пересобирает, пока образ есть.

## Профили stack.yml

| Профиль | Что поднимает | Когда |
|---|---|---|
| `all` | **весь стенд**: balancer + webui + cppworker-gpu + imageworker + mediaworker + trainer + gguf-reexport | полный набор с модулями |
| `full` | balancer + webui | **control plane**; worker запускается отдельно или профилем `worker` |
| `worker` | cppworker + imageworker | эта машина — только бэкенд, балансер на другой |
| `full` + `worker` | balancer + webui + cppworker + imageworker | базовый all-in-one без media/train |
| `balancer` | balancer + webui | эта машина — управление, воркеры подключаются сами |
| `media` | mediaworker (музыка/3D) | отдельный профиль: карта нужна движкам ACE-Step/Hunyuan3D |
| `train` | trainer (QLoRA/SFT) | прогон обучения; GPU занят эксклюзивно |
| `reexport` | gguf-reexport | пересборка/конвертация GGUF |
| `rpc-node` | rpc-node | узел раскладки (донор VRAM) |
| `ollama` | ollama-agent | внешние Ollama-бэкенды |
| `legacy-agent` | внешний `agent` | только для **Ollama**-бэкендов; воркерам он не нужен |

`all` добавлен в R809: до этого «полного» профиля с модулями не было —
`full` поднимал только текст и картинки, а `media`/`train`/`reexport`
приходилось включать отдельными `--profile`. Проверка: `--profile all config`
и `--dry-run up -d` проходят, набор сервисов — 7.

## Переменные окружения

| Файл | Для чего |
|---|---|
| `.env.example` → `.env` | **основной источник**: интерполяция `${...}` в compose, токен, теги образов |
| `.env.bundled-with-agent.example` | `env_file` для старых compose (модели, GPU, лимиты). `environment:` в compose переопределяет его — см. docs/operations/deployment-stack.ru.md §6 |
| `.env.bundled-full.example`, `.env.bundled.example`, `.env.llama.example`, `.env.cppworker-remote.example` | под свои исторические compose-файлы |
| `.env` и остальные `.env.*` без `.example` | **локальные**, в git не попадают (там токены). Восстанавливаются из `.example` |

## Остальные compose-файлы

Полная таблица «файл → назначение → статус» — в
[docs/operations/deployment-stack.ru.md §9](../docs/operations/deployment-stack.ru.md#9-остальные-compose-файлы-в-папке).
Коротко о том, что чаще всего ищут:

| Файл | Что это |
|---|---|
| `docker-compose.agent.yml` | только агент (в stack то же самое — `--profile legacy-agent`) |
| `docker-compose.agent.gpu.yml` | **оверлей** к `agent.yml`, не самостоятельный: `-f docker-compose.agent.yml -f docker-compose.agent.gpu.yml` |
| `docker-compose.test-stub.yml` | стаб-стенд для тестов; им пользуется `playwright.config.js` |
| `docker-compose.cppworker.yml` | ⚠️ не проходит `compose config` (пустой `networks:` у `cppworker-stub`) — исторический |
| `docker-compose.full.yml`, `…bundled-full.yml`, `…cppworker-bundled*.yml`, `…llama.*.yml`, `…rpc.yml` | исторические |
| `examples/docker-compose.*.yml` | документированные примеры сценариев (`cppworker-with-agent`, `…standalone`, `cppworker-remote`, `mediaworker`, `cocoindex`): на них ссылается только документация, поэтому они вынесены в [examples/](examples/README.md) — там же индексы и порядок запуска |

## Теги `latest` для локального стенда

Если стенд должен ходить на «последней собранной» сборке, не меняя compose, теги
`latest` ставятся на текущие образы, а `.env` переключается на них:

```powershell
docker tag ollama-legion/balancer:<tag>    ollama-legion/balancer:latest
docker tag ollama-legion/webui:<tag>       ollama-legion/webui:latest
docker tag ollama-legion/cppworker:gpu-<tag> ollama-legion/cppworker:gpu-latest
docker tag ollama-legion/imageworker:<tag> ollama-legion/imageworker:latest
docker tag ollama-legion/mediaworker:<tag> ollama-legion/mediaworker:latest
docker tag ollama-legion/trainer:<tag>     ollama-legion/trainer:latest
# .env (локальный, в git не попадает):
#   BALANCER_TAG=latest WEBUI_TAG=latest CPPWORKER_GPU_TAG=latest
#   IMAGE_WORKER_TAG=latest MEDIA_WORKER_TAG=latest TRAINER_TAG=latest
docker compose -f docker-compose.stack.yml up -d `
  loadbalancer webui cppworker-gpu imageworker mediaworker trainer
```

Ловушки:
- `CPPWORKER_GPU_TAG` подставляется как `gpu-<значение>`, поэтому тег образа —
  `cppworker:gpu-latest`, а не `cppworker:latest`;
- `gguf-reexport` в списке выше нет, пока у него нет локального образа
  (иначе `up -d` попытается скачать его из реестра и упадёт `authorization failed`);
- `latest` — указатель, а не версия: в `docker inspect`/логах остаётся identity,
  вшитая в образ (коммит/дата), поэтому «какая это сборка» видно по
  `/api/info` (cppworker) и `identity.json` внутри контейнера.
## Локальные (не в git) файлы

| Что | Почему здесь |
|---|---|
| `data/` | рабочая директория балансера при локальном запуске; перечислена в `.gitignore` и специально исключается из релизных архивов (`scripts/release-sources.ps1`) |
| `.env*` без `.example` | ваши токены и адреса |

## Сборка на чистом хосте

Полная последовательность (identity → сборка всех образов → `--profile all up`)
и проверки — [docs/operations/clean-host-build.ru.md](../docs/operations/clean-host-build.ru.md).
Коротко: `pwsh scripts/clean-host-build.ps1` (Linux/macOS — те же команды
вручную, см. документ).
## Сборка образов: imageworker собирайте ЧЕРЕЗ compose

Ловушка, проверенная на стенде (R88, 2026-10-08): ручная сборка

```powershell
# ТАК НЕЛЬЗЯ для CUDA-образа
docker build -f docker/imageworker/Dockerfile --target imageworker-cuda -t ollama-legion/imageworker:vNN .
```

даёт образ, где у `sd-server` **нет CUDA-библиотек**, и движок падает уже в рантайме:

```
/app/sd-server/sd-server: error while loading shared libraries:
libcublasLt.so.12: cannot open shared object file
```

Причина: compose передаёт `RUNTIME_BASE` из `.env`
(`IMAGE_WORKER_RUNTIME_BASE=dockerhub.timeweb.cloud/nvidia/cuda:12.2.0-runtime-ubuntu22.04`),
а ручной `docker build` берёт дефолт `ubuntu:24.04`, в котором CUDA-runtime нет.
Правильно — тем же способом, что и развёртывание:

```powershell
docker compose -p ollama-legion-stack --env-file deployments/.env `
  -f deployments/docker-compose.stack.yml --profile full --profile worker build imageworker
```

Проверка, что образ собран верно (до запуска): `libcublasLt.so.12` присутствует.

```powershell
docker run --rm --entrypoint sh ollama-legion/imageworker:<tag> `
  -c 'find / -name "libcublasLt.so.12" 2>/dev/null | head -1'
```

Для `balancer` и `webui` ручная сборка безопасна (внешних runtime-зависимостей нет).
| `.env*.bak*` | резервные копии env; под них отдельное правило в `.gitignore`, потому что в них те же секреты |
