# Сборка и запуск стенда на ЧИСТОМ хосте (без образов)

Дата: 2026-11-30. Кому: тому, кто поднимает стенд «с нуля» — на новой машине, после
`docker system prune`, или в CI-раннере без кэша образов.

ЗАЧЕМ ДОКУМЕНТ. Локальные образы `ollama-legion/*` **не лежат ни в каком реестре**:
`docker compose up -d` на чистом хосте пытается их *скачать* и падает
`authorization failed`. Порядок «сначала собрать, потом поднимать» — обязательный, а
не «на всякий случай». Второй блокер — сборка `cppworker`: Dockerfile требует
build-arg `LLAMA_BUILD` и валит сборку с `FATAL: LLAMA_BUILD not supplied`, если
его не вычислить из сабмодуля.

## 1. Предпосылки

| Что | Проверка |
| --- | --- |
| Docker + compose v2 | `docker --version`, `docker compose version` |
| NVIDIA-драйвер и runtime | `nvidia-smi`, `docker info` → `Runtimes: nvidia` |
| Сабмодуль llama.cpp | `git -C c/llama.cpp rev-parse --short HEAD` (иначе `cppworker` не собрать) |
| Файл окружения | `cp deployments/.env.example deployments/.env` (токен/пароли — свои) |
| Диск | ≥ 60 ГБ свободно под образы (torch-образ тренера ~15 ГБ, cppworker ~7 ГБ) |
| Сеть | pip/torch и CUDA-базы качаются из интернета при первой сборке |

`deployments/.env.example` проверен на «пустом хосте»: `docker compose --env-file
deployments/.env.example --profile all config --quiet` проходит без обязательных
незаданных переменных (R809).

## 2. Одна команда (Windows)

```powershell
pwsh -File scripts/clean-host-build.ps1            # identity → build all → up -d
pwsh -File scripts/clean-host-build.ps1 -SkipBuild # только поднять (образы уже есть)
pwsh -File scripts/clean-host-build.ps1 -NoUp      # только собрать
```

Скрипт делает ровно три вещи: вычисляет identity (`scripts/build-identity.ps1`:
`GIT_COMMIT*`, `BUILD_DATE`, `LLAMA_BUILD`, `LLAMA_BUILD_DATE`, `RPC_PROTO`),
экспортирует их в окружение compose и выполняет
`docker compose -f deployments/docker-compose.stack.yml --profile all build`,
затем `up -d`.

## 3. То же вручную (Linux/macOS)

```bash
cd deployments
cp -n .env.example .env                 # свои токены
export GIT_COMMIT=$(git -C .. rev-parse --short HEAD)
export GIT_COMMIT_FULL=$(git -C .. rev-parse HEAD)
export GIT_COMMIT_DATE=$(git -C .. log -1 --format=%cI)
export BUILD_DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
export LLAMA_BUILD=$(git -C ../c/llama.cpp rev-parse --short HEAD)
export LLAMA_BUILD_DATE=$(git -C ../c/llama.cpp log -1 --format=%cs)
export RPC_PROTO=$(grep -o 'RPC_PROTO_VERSION[^0-9]*[0-9.]*' ../c/llama.cpp/ggml/include/ggml-rpc.h | head -1 | grep -o '[0-9.]*$')
docker compose -f docker-compose.stack.yml --profile all build
docker compose -f docker-compose.stack.yml --profile all up -d
```

## 4. Профили

`--profile all` — весь стенд с модулями: `loadbalancer`, `webui`, `cppworker-gpu`,
`imageworker`, `mediaworker`, `trainer`, `gguf-reexport` (7 сервисов).
Профили `full`/`worker`/`balancer`/`media`/`train`/`reexport`/`rpc-node`/`ollama`/
`legacy-agent` сохранены — матрица в `deployments/README.md`.

Важно: `all` не включает `rpc-node` (это узел-донор на ДРУГОЙ машине) и `agent`/
`ollama-agent` (внешние Ollama-бэкенды) — они не часть стенда по умолчанию.

## 5. Что проверено живьём (2026-11-30, R809)

| Проверка | Результат |
| --- | --- |
| `docker compose ... --profile {balancer,worker,full,media,train,reexport,rpc-node,legacy-agent,ollama} config --quiet` | OK у всех |
| `--profile all config --quiet` и `--dry-run up -d` | OK; набор — 7 сервисов; образы собираются |
| `docker compose --profile all build --no-cache loadbalancer` | собрано с нуля (слой за слоем, без кэша) |
| `docker build --check` по Dockerfile | balancer, webui, mediaworker, trainer (target torch), gguf-reexport, agent — «no warnings»; **cppworker.gpu** — предупреждение линтера на `ENV HF_TOKEN=""` (`SecretsUsedInArgOrEnv`), сборку не блокирует |
| `--env-file .env.example` (без готового `.env`) | `config --quiet` проходит |

Ловушки, которые НЕ всплыли в этой проверке, но всплывали раньше:
`docker compose build imageworker` без compose-таргета собирает не тот вариант
(CUDA-арх) — собирайте через compose; сборка `cppworker` после смены коммита
llama.cpp перекачивает CUDA-базы; пересборка trainer-образа при смене
`GIT_COMMIT` тянула torch (~2.5 ГБ) — исправлено переносом `COPY` в Dockerfile
(R803).

## 6. Если что-то не так

| Симптом | Причина и действие |
| --- | --- |
| `authorization failed` при `up -d` | локальных образов нет, `pull` некуда идти — выполните шаг сборки (`--profile all build`) |
| `FATAL: LLAMA_BUILD not supplied` | сборка `cppworker` без `-ExtraEnv`/export из `build-identity.ps1`; не задавайте руками «на глаз» — версия должна совпадать на всех узлах раскладки |
| `GIT_COMMIT not supplied` | то же: identity не экспортирована |
| Сборка падает по диску | torch/CUDA-базы; освободите ≥ 60 ГБ или собирайте профили по одному |
| Узел-донор в раскладке не виден | на доноре нужен тот же `llama.cpp` (сверять `/api/info` → `llama_build`) и включённый RPC-сервер (`CPPWORKER_RPC_SERVER_ENABLED=true`, порт 50052) |

## 7. Связанные документы

- [deployment-stack.ru.md](deployment-stack.ru.md) — профили, порты, удалённые узлы
- [docker-compose-guide.ru.md](docker-compose-guide.ru.md) — какой compose за что отвечает
- [docker-disk-full.ru.md](docker-disk-full.ru.md) — когда место кончилось
- [trainer.ru.md](trainer.ru.md) — модуль обучения (образ torch собирается здесь же)
