# Тренер: дообучение под домен (SFT/DPO) — опциональный модуль

> **Версия:** 1.0 (2026-11-27) · **Статус:** костяк собран и проверен (контракт,
> очередь, отмена, артефакты, VRAM-гейт); torch-образ собирается целью `torch` и
> подключён сервисом `trainer` в `deployments/docker-compose.stack.yml` (профиль
> `train`); настоящий прогон (Unsloth/LLaMA-Factory) — фаза A1 плана
> [`2026-11-25-finetune-and-media-backends.md`](../plans/2026-11-25-finetune-and-media-backends.md).
> **Связанные документы:** [`gguf-reexport.ru.md`](gguf-reexport.ru.md) (та же
> схема «Go-хост + python-работа + профиль compose»),
> [`media-generation.ru.md`](../features/media-generation.ru.md) (соседний
> генеративный воркер: тот же каркас `genapi`/`genjob`).

## 1. Задача и почему отдельный сервис

Тренер нужен, чтобы «дообучить под домен» (C++, инструменты, компаньон) было
операцией, а не проектом: поставить задание, увидеть прогресс, отменить, забрать
адаптер и `run.json`. Он **не** должен жить в воркере инференса по трём причинам:

- **VRAM.** 9B в QLoRA на 8 ГБ занимает всю карту (план §2.2): одновременно с
  текстовыми слотами это OOM у обоих. Тренер — эксклюзивный владелец GPU.
  **Проверено живьём (2026-11-28, RTX 3070 8 ГБ, smoke
  [`tools/trainer-qlora-smoke/qlora_smoke.py`](../../tools/trainer-qlora-smoke/qlora_smoke.py)):**
  обучение НЕ укладывается в 8 ГБ даже для 4-bit весов:

  | База (4-bit NF4) | Загрузка VRAM | Пик обучения (alloc / reserved) | Шаг | Вердикт |
  |---|---|---|---|---|
  | 9B, seq 128 | 8.06 ГиБ | 11.94 / 15.56 ГиБ | 10.9–15.5 с | **не влезает** (на Windows выжил WDDM-спиллом, на Linux — OOM) |
  | 4B, seq 256 | 2.90 ГиБ | 5.50 / 5.90 ГиБ | 1.35–2.7 с | **влезает с запасом** |
  | 4B, seq 512 | 2.90 ГиБ | 6.53 / 7.32 ГиБ | 3.6–5.5 с | влезает в притирку |

  **Вывод для A1:** на этой карте база — **4B** (окно до 512 токенов), 9B — только
  на карте **≥12–16 ГБ**. Активационный оффлоад (DeepSpeed ZeRO-Offload) переносит
  активации и состояния оптимизатора, но пик на карте не уменьшает.
  RAM стенда — **50 ГБ** (метрика агента показывала урезанные 25): её хватает,
  чтобы держать веса и спилл, но пик VRAM она не уменьшает — это разные бюджеты.
- **Зависимости.** Настоящему прогону нужны torch, CUDA-библиотеки и
  Unsloth/LLaMA-Factory — 8–12 ГБ образа (план §2.7). Образ текстового воркера
  от этого расти не должен.
- **Время.** Прогон идёт часами; его нельзя ставить в ту же очередь, что
  инференс: один 6-часовой прогон вытеснил бы все слоты.

Отсюда: отдельный образ, отдельный профиль compose `train`, отдельная очередь и
**VRAM-гейт**, который отказывает ДО старта, а не через час OOM.

## 2. Контракт API

Каркас — общий с медиа-воркером (`internal/genapi` + `internal/genjob`): отличаются
только префикс (`/api/train`) и набор возможностей. Один каркас — чтобы «у медиа
202, у тренера 200» не разъезжалось.

```
GET    /health                        → 200 {"status":"ok","active":N}   (HEALTHCHECK, без токена)
GET    /api/version                   → запечённая идентичность образа (R486)
GET    /api/train/capabilities        → surface, engines, limits, vramGate, gpu
GET    /api/train/jobs                → {"jobs":[...],"count":N}
POST   /api/train/jobs                → 202 карточка задания | 400 | 429 | 503
GET    /api/train/jobs/{id}           → карточка: state, progress, stage, artifacts, error
DELETE /api/train/jobs/{id}           → 200 | 404 job_not_found | 409 job_finished
GET    /api/train/artifacts/{job}/{name} → файл (Range поддерживается)
```

Авторизация — `X-API-Token` (или `Authorization: Bearer`), как у остальных
воркеров; пустой `TRAINER_API_TOKEN` = dev-режим без проверки (контейнер на
loopback, в лог пишется WARN).

`capabilities` — источник истины для UI и оператора:

```json
{
  "surface": "/api/train",
  "engines": [{"name":"qlora","kind":"train","status":"ready","methods":["sft"],
               "note":"настоящий прогон: python + transformers + peft + bitsandbytes (QLoRA 4-bit)"}],
  "limits": {"maxActive":1, "methods":["sft"], "vramRequiredMb":6400},
  "vramGate": {
    "enabled": true, "strict": false,
    "requiredMb": 6400, "headroomMb": 512,
    "freeMb": 7308, "freeSource": "nvidia_smi",
    "measuredAt": "2026-11-28T09:31:02Z"
  },
  "gpu": "exclusive",
  "cancel": "queued+running",
  "datasets": ["sft-demo"],
  "baseModel": "/app/models/train/qwen35-4b-bnb4",
  "datasetsDir": "/app/datasets",
  "seqLen": 512,
  "steps": 50
}
```

`vramGate` есть затем, чтобы `503 insufficient_vram` не выглядел поломкой:
оператор видит, включён ли гейт, какое число он требует и что намерил.

**Два движка, один контракт.** Движок выбирает `TRAINER_ENGINE` (флаг `-engine`
перекрывает env), и это осознанное действие, а не догадка:

| Движок | Что делает | Методы | Нужен GPU | Где живёт |
|---|---|---|---|---|
| `mock` (default) | синтетика: шаги + `run.json`, без весов и python | `sft`, `dpo` | нет | лёгкий образ, `trainer-e2e-smoke.ps1`, разработка контракта |
| `qlora` | настоящий прогон: `sft_qlora.py` в torch-образе (transformers + peft + bitsandbytes) | `sft` (`dpo` → 400) | да | сервис `trainer`, профиль `train`, стенд с картой |

Опечатка в `TRAINER_ENGINE` не переключает движок молча: бинарь пишет WARN и
остаётся на `mock` — иначе «настоящий прогон» вернул бы синтетический артефакт,
и это выглядело бы как успех. При `qlora` в `capabilities` появляются `datasets`,
`baseModel`, `datasetsDir`, `seqLen`, `steps`: оператор видит, какие наборы
запечены в образ и какую базу возьмёт прогон, не читая Dockerfile.

## 3. VRAM-гейт: правила, коды, числа

Код: `internal/traingate` (измерение и кэш) + `pkg/types.DecideTrainVRAM`
(чистое решение, покрыто тестами). Проверка стоит **между** разбором тела и
созданием задания:

- **400 важнее 503.** Опечатка в модели должна вернуть 400 со списком моделей, а
  не «нехватку VRAM»: иначе оператор пойдёт выгружать текстовый воркер вместо
  того, чтобы исправить имя.
- **503 — до очереди.** Поставить задание (202) и уронить его через секунду
  значило бы соврать о приёме работы.

| Условие | Решение | Код (тело ошибки) | HTTP |
|---|---|---|---|
| `TRAINER_VRAM_GATE=false` | разрешено | `gate_disabled` | — |
| потребность не задана (`0`), мягкий режим | разрешено | `ok` | — |
| потребность не задана, `TRAINER_VRAM_STRICT=true` | отказ | `unknown_vram_estimate` | 503 |
| свободная VRAM не измерена, мягкий режим | разрешено | `ok` | — |
| свободная VRAM не измерена, строгий режим | отказ | `unknown_free_vram` | 503 |
| `потребность + запас > свободно` | отказ | `insufficient_vram` | 503 |

Отказ отдаёт числа, подсказку и `Retry-After: 60`:

```json
{"error":{"code":"insufficient_vram",
  "message":"прогону не хватит VRAM: потребность + запас больше свободной памяти карты",
  "hint":"остановите текстовый воркер …",
  "required_mb":7000,"headroom_mb":1024,"free_mb":4000,"free_source":"nvidia_smi"}}
```

**Почему по умолчанию мягкий.** Стенд без карты (ноутбук, CI, контейнер без
`nvidia-smi`) обязан проверять контракт, а не отказывать во всём. «Не знаю» ≠
«не влезает». Строгий режим — осознанный opt-in.

**Откуда числа:**

| Источник | Переменная | Смысл |
|---|---|---|
| потребность прогона | `TRAINER_VRAM_REQUIRED_MB` (флаг `-vram-required-mb`) | пик прогона; знает только оператор (база, метод, батч, контекст) |
| запас | `TRAINER_VRAM_HEADROOM_MB` (1024) | фрагментация аллокатора, workspace |
| свободная VRAM | `nvidia-smi --query-gpu=memory.free` | **минимум по картам**: «на второй свободно 20 ГБ» не повод разрешать прогон на занятой первой; кэш 5 с |
| подмена | `TRAINER_FREE_VRAM_MB` | проверки без GPU и стенд без `nvidia-smi` внутри контейнера |
| путь к утилите | `TRAINER_NVIDIA_SMI` | если `nvidia-smi` не в `PATH` |

**Чего гейт не делает:** не резервирует карту на всё время прогона и не держит
лок. Параллелизм ограничен `TRAINER_MAX_JOBS` (по умолчанию 1), а вопрос
«резерв + исключение из выбора бэкендов + запись в `/api/v1/metrics`» — фаза A4
плана (§2.9): тогда же появится состояние `draining` у бэкенда.

## 4. Образ: две цели сборки

`docker/trainer/Dockerfile` — multi-stage, **две** runtime-цели:

| Цель | База | Размер | Зачем |
|---|---|---|---|
| `light` | `alpine:3.20` + Go-бинарь | ~30 МБ | контракт без GPU: очередь, коды, отмена. Используется `deployments/docker-compose.trainer.yml` (отдельный dev-проект, фаза 0) |
| `torch` | `nvidia/cuda:12.6.3-runtime-ubuntu24.04` + python3.12 + torch (cu126) + стек обучения (transformers/peft/bitsandbytes/accelerate) + `sft_qlora.py` + демонстрационный датасет + тот же бинарь | 10–14 ГБ | настоящий тренер (A1). Используется сервисом `trainer` в `docker-compose.stack.yml` |

Порядок слоёв в `torch` выбран по времени пересборки: большие неизменные слои
(база CUDA → torch → пакеты обучения) идут первыми, изменчивое (скрипт прогона и
датасет) — последними. Правка `sft_qlora.py` не перекачивает 2.5 ГБ колёс torch.

Версии пакетов обучения заданы **диапазонами**, а не точным пином: точные версии
пишутся в каждый `run.json` (`torch`, `cuda`), а сборка печатает фактические
`transformers/peft/bitsandbytes/accelerate`. Пин в Dockerfile был бы третьей
правдой о версиях, которую никто не сверяет.

Почему **runtime**, а не **devel**: для `nvidia-smi` и CUDA-библиотек torch
достаточно runtime-базы, `nvcc` не нужен — колёса torch уже содержат ядра
sm_86/89/90/120. Devel добавил бы ~3 ГБ без пользы.

Идентичность (R486) есть у обеих целей: страж `GIT_COMMIT not supplied` валит
сборку с пустым build-arg, бинарник собирается с `-X pkg/version.*`, а
`/app/identity.json` пишется в каждой runtime-стадии (ARG видны только в своей
стадии, поэтому блок продублирован: базовые образы разные).

```powershell
# лёгкая цель (секунды) — проверить, что Dockerfile жив
docker build -f docker/trainer/Dockerfile --target light `
  --build-arg SERVICE=trainer --build-arg VERSION=dev --build-arg IMAGE_TAG=dev `
  --build-arg GIT_COMMIT=$(git rev-parse --short HEAD) `
  --build-arg GIT_COMMIT_FULL=$(git rev-parse HEAD) `
  --build-arg BUILD_DATE=2026-11-27T00:00:00Z -t ollama-legion/trainer:dev .

# настоящий образ (15–25 минут, ~2.5 ГБ колёс)
docker compose -f deployments/docker-compose.stack.yml --profile train build trainer
```

Обычный путь — `scripts/release-all.ps1` / compose: `build.args` там уже заданы
(`scripts/build-identity.ps1` считает значения).

## 5. Compose: профиль `train`

Сервис `trainer` в `deployments/docker-compose.stack.yml`:

- **профиль `train` и ни одного другого**: `full` его не поднимает, `--profile
  full --profile train` поднимает только если текстовый воркер остановлен или
  живёт на другой карте;
- **порт только loopback** `127.0.0.1:${TRAINER_PORT_HOST:-18097}:18097`:
  наружу модуль не публикуется, доступ — с машины оператора; балансер ходит на
  него по сети `ol-net` (`TRAINER_ADVERTISE_HOST`, по умолчанию `trainer`);
- **саморегистрация в балансере** (R853): `TRAINER_BALANCER_URL` (по умолчанию
  `${BALANCER_URL:-http://loadbalancer:18081}`), `TRAINER_BALANCER_TOKEN`,
  `TRAINER_BACKEND_ID=trainer`, `TRAINER_ADVERTISE_HOST`, `TRAINER_REGISTER_DISABLE`.
  Без неё балансер знает только `TRAINER_URL`, а страница «Обучение» не может
  выбрать тренажёр — см. §10.1;
- **тома:** `${MODELS_DIR}:/app/models:ro` (база — только чтение),
  `trainer_data:/app/data/train` (адаптеры, чекпоинты, `run.json`),
  `trainer_hf_cache:/root/.cache/huggingface` (веса баз скачиваются один раз);
- **GPU:** `deploy.resources.reservations.devices` с `driver: nvidia`,
  `capabilities: [gpu]`;
- **healthcheck** своим бинарём (`/app/trainer -healthcheck`), без `curl`:
  `/health` отвечает и при отказе гейта — «жив» и «готов принять прогон» это
  разные вопросы, второй отдаёт `/api/train/capabilities`;
- **`stop_grace_period: 60s`**: чекпоинт пишется по шагам, SIGKILL посреди
  записи оставляет битый файл.

```powershell
# только тренер (текстовый воркер не тронут — но и GPU у него на это время не делят)
docker compose -f deployments/docker-compose.stack.yml --profile train up -d --build
docker compose -f deployments/docker-compose.stack.yml --profile train logs -f trainer

# остановить и освободить карту
docker compose -f deployments/docker-compose.stack.yml --profile train down
```

Тома объявлены в `volumes:` того же файла (`ol-trainer-data`,
`ol-trainer-hf-cache`) — named volumes, **не** bind-mount Windows: на bind
датасет читается со скоростью 11–30 МиБ/с, и обучение замедляется в 5–10 раз
(`gguf-reexport.ru.md` §9).

## 6. Проверки

```powershell
# юнит-тесты: решение гейта, измерение nvidia-smi, кэш, форма отказа
go test -race ./pkg/types/ ./internal/traingate/ ./internal/genapi/ ./internal/genjob/

# настоящий прогон без GPU: разбор PROGRESS, проверка тела, argv, артефакты
go test -race ./internal/trainrun/

# сквозная проверка без Docker и без GPU (13 проверок)
powershell -ExecutionPolicy Bypass -File scripts\trainer-e2e-smoke.ps1
```

`internal/trainrun` проверяется подменой процесса (`Runner`): фейковый python
печатает `PROGRESS`, пишет `run.json` и адаптер — тест видит те же переходы
`queued → running → completed`, что и живой прогон, и не требует ни torch, ни
карты. Это то, что позволяет держать `mock` в CI, а `qlora` — только на стенде.

**Живой прогон (A1) — порядок:**

```powershell
# 1) карта принадлежит тренеру: текстовый воркер останавливаем
docker compose -f deployments/docker-compose.stack.yml stop cppworker-gpu

# 2) тренер с настоящим движком (пути — внутри контейнера)
$env:TRAINER_ENGINE='qlora'
$env:TRAINER_BASE_MODEL='/app/models/train/qwen35-4b-bnb4'
$env:TRAINER_VRAM_REQUIRED_MB='6400'
$env:TRAINER_VRAM_HEADROOM_MB='512'
docker compose -f deployments/docker-compose.stack.yml --profile train up -d --build trainer

# 3) capabilities: engines[0].name == "qlora", status == "ready", datasets содержит sft-demo
# 4) POST /api/train/jobs (см. §8), дождаться completed, забрать run.json:
#    GET /api/train/artifacts/{job}/run.json

# 5) вернуть карту инференсу
docker compose -f deployments/docker-compose.stack.yml --profile train stop trainer
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker start cppworker-gpu
```

`trainer-e2e-smoke.ps1` проверяет: health, capabilities, 401 без токена, 202 на
задание, `completed` + `run.json`, лимит активных (429), DELETE в полёте и
`canceled`, состояние `vramGate` в capabilities, **503 `insufficient_vram` с
числами** при подмене свободной VRAM, пустую очередь после отказа и 202, когда
карты достаточно.

Docker-проверка костяка (без GPU):

```powershell
docker compose -f deployments/docker-compose.trainer.yml --profile train up -d --build
docker ps --filter "label=ollama-legion.dev=true"
docker compose -f deployments/docker-compose.trainer.yml --profile train down
```

## 7. Ловушки

1. **Поднять тренер рядом со стендом.** `--profile full --profile worker --profile train up` на
   одной карте = OOM у обоих: текстовый воркер держит 5–6 ГБ весов, тренеру
   нужен весь объём. Правильный порядок: `docker compose stop cppworker-gpu`,
   прогон, затем обратно.
2. **Пустая потребность при включённом гейте.** `TRAINER_VRAM_REQUIRED_MB=0`
   означает «не проверять»: гейт мягкий и пропустит прогон, которому не хватит
   карты. Для настоящей работы число нужно задать (пик прогона из первого удачного
   запуска); `nvidia-smi` во время прогона покажет фактический пик.
3. **`nvidia-smi` недоступен внутри контейнера.** Docker Desktop/WSL2 иногда не
   пробрасывает утилиту даже при работающей карте. Тогда гейт мягкий (или строгий,
   если `TRAINER_VRAM_STRICT=true`) и пишет причину в `vramGate.probeError`;
   подмена — `TRAINER_FREE_VRAM_MB`.
4. **Первый прогон длинный.** Сборка торч-образа 15–25 минут (база CUDA + torch
   + пакеты обучения), первый запуск с HF-идентификатором базы качает веса
   (4–10 ГБ) в `trainer_hf_cache`. Локальный чекпойнт в `MODELS_DIR` этого шага
   не требует. Это не зависание: `docker compose logs -f trainer` покажет
   прогресс слоёв, а прогон — стадию `loading` в карточке задания.
5. **Отмена не мгновенна.** `DELETE` в полёте отменяет ctx; синтетический прогон
   останавливается на следующем шаге. Настоящий прогон (torch) остановится на
   границе шага оптимизатора — обещать «мгновенно» нельзя.
6. **`run.json` пишется и при отмене?** Нет: отменённый прогон артефактов не
   создаёт, частичный чекпоинт не сохраняется — недописанный `safetensors` хуже
   отсутствующего. Сохранение каждые N шагов — отдельная задача (не A1).
7. **`TRAINER_ENGINE` забыт на `mock`.** Тогда прогон «успешен», но артефакт —
   синтетический `run.json` без адаптера. Проверка одна:
   `capabilities.engines[0].name == "qlora"` и `status == "ready"`. Опечатка в
   значении env не переключает движок молча: в лог идёт WARN, движок остаётся
   `mock`.
8. **База — путь ВНУТРИ контейнера.** `TRAINER_BASE_MODEL=/app/models/...` — том
   `MODELS_DIR` смонтирован read-only в `/app/models`; путь хоста (`C:\...`) не
   разрешается и даст ошибку загрузки. HF-идентификатор (`Qwen/Qwen3.5-4B`)
   работает, но требует сети и места в `trainer_hf_cache`.
9. **Лёгкий образ и `nvidia-smi`.** Цель `light` — alpine (musl): утилита
   `nvidia-smi`, которую пробрасывает nvidia-toolkit, слинкована с glibc и в
   таком образе НЕ запускается (`exec /usr/bin/nvidia-smi: no such file or
   directory` — это ошибка загрузчика, а не отсутствие файла). Следствие: в
   лёгком образе гейт всегда мягкий. Для настоящего замера VRAM используйте цель
   `torch` (Ubuntu, glibc) или задайте `TRAINER_FREE_VRAM_MB`.
   Проверено на стенде (RTX 3070, 8 ГБ): `light`-бинарь на хосте с реальным
   `nvidia-smi` отказывает `503 insufficient_vram` при потребности 9000+1024 МБ и
   принимает прогон при 4000+1024 МБ (`202` → `completed`).
10. **Пересборка торч-образа.** Долго было не бесплатно: BuildKit считал
    build-arg'и идентичности частью окружения слоёв, а `COPY` Go-бинарника стоял
    ПЕРЕД `pip install torch` — бинарник зависит от `GIT_COMMIT`, поэтому каждая
    правка кода сбрасывала кэш колёс и сборка качала ~2.5 ГБ (живой факт R801:
    20 минут и +13 ГБ на Docker-диске). **R803:** `COPY` перенесён после колёс и
    данных — пересборка тренера теперь секунды, даже после правки Go-кода.
    Правки `sft_qlora.py` и датасета по-прежнему лежат после колёс.
11. **Прогон может пережить не всё.** Живая авария R803 (2026-11-29): прогон v4
    шёл 138 минут, дошёл до шага 7141/7592 (94%) и оборвался вместе с зависанием
    машины (`Kernel-Power 41`, багчек-дампа и TDR нет; API тренера перестал
    отвечать в 17:02, машина перезагружена в 17:10). Адаптера не осталось, потому
    что `save_pretrained` вызывался только после цикла.
    **С R803** адаптер сохраняется каждые `TRAINER_SAVE_EVERY` шагов (default
    500; в прогоне v4 — 400) в `<out>/adapter` через `adapter.tmp` и подмену
    каталога: обрыв записи не убивает предыдущий целый чекпоинт, а
    `merge_generic.py` видит его по `adapter_config.json`. Рядом пишется
    `<out>/checkpoint.json` с шагом. Возобновления с чекпоинта («продолжить с шага
    N») пока НЕТ — чекпоинт спасает адаптер, но не прогон.
    **Гипотеза о причине зависания (с числами, но без дампа):** WSL2 не отдаёт
    хосту страничный кэш сам. На 1% прогона `vmmemWSL` уже занимал 18.3 ГБ при
    лимите `memory=25GB` (`.wslconfig`, хост 50 ГБ); за 2.3 часа VM почти
    наверняка подошла к лимиту, и Windows осталась без памяти. Лечение (требует
    `wsl --shutdown`, то есть простой Docker): `[wsl2] memory=16GB` и
    `[experimental] autoMemoryReclaim=gradual`.

## 8. Настоящий прогон (фаза A1)

## 8. Настоящий прогон (фаза A1)

С `TRAINER_ENGINE=qlora` тренер не изображает обучение, а обучает: Go-бинарь
запускает `python3 /app/train/sft_qlora.py` (transformers 5.x + peft +
bitsandbytes, QLoRA 4-bit), разбирает его `PROGRESS`-строки в карточку задания и
возвращает артефакты прогона. Контракт, гейт и коды ответов — те же, что у
синтетики; меняется только «кто считает».

**Что именно обучается.** Базовые веса заморожены в 4-bit (NF4), обучаются
только LoRA-адаптеры (`r=16`, `alpha=32`, `target_modules="all-linear"`).
`gradient_checkpointing` включён, длина последовательности фиксирована (паддинг):
на 8 ГБ пик VRAM определяется самым длинным примером в батче, и «случайная длина»
превращает замер в лотерею.

**Датасет.** `/app/datasets/sft-demo.jsonl` — 43 пары из собственной
документации проекта (формат tool-call, маршрутизация, коды ответов, ловушки
сборки). Формат строки — либо `{"messages":[…]}` (последнее сообщение обязано
быть `assistant`; обучаемся на нём, вопрос маскируется `-100`), либо
`{"prompt":"…","response":"…"}`. Набор демонстрационный: 43 примера меняют
поведение на этих 43 примерах, а не «знание C++» — это проверка механики и
арифметики памяти, а не качества.

**Запрос прогона:**

```powershell
$tok = (Select-String -Path deployments\.env -Pattern '^CPPWORKER_API_TOKEN=(.*)$').
    Matches[0].Groups[1].Value
Invoke-RestMethod -Uri http://127.0.0.1:18097/api/train/jobs -Method Post `
  -Headers @{ 'X-API-Token' = $tok; 'Content-Type' = 'application/json' } -Body (@{
    model   = 'qwen35-4b-bnb4'
    dataset = 'sft-demo'                                  # имя из capabilities.datasets
    base    = '/app/models/train/qwen35-4b-bnb4'          # путь ВНУТРИ контейнера
    method  = 'sft'
    steps   = 50
    seq     = 256
    lr      = 0.0002
    batch   = 1
  } | ConvertTo-Json -Compress)
```

Необязательные поля берут значения по умолчанию (`TRAINER_SEQ_LEN`,
`TRAINER_STEPS`, `TRAINER_LR`, `TRAINER_BASE_MODEL`, `TRAINER_SEED`). `method`
поддержан только `sft`: `dpo` вернёт 400 до постановки задания — обещать
несуществующее обучение хуже, чем отказать.

**Замер на живой карте (RTX 3070 8 ГБ, 2026-11-28, образ `trainer:dev`,
transformers 5.24.1 / peft 0.22.0 / bitsandbytes 0.50.2 / torch 2.14.1+cu126):**

| Прогон | seq | шагов | загрузка | шаг (мин/сред/макс) | ток/с | пик VRAM alloc/reserved | loss (первый → последний) | всего |
|---|---|---|---|---|---|---|---|---|
| 50 шагов | 256 | 50 | 64.1 с | 1.19 / 1.49 / 3.36 с | 34.7 | **5.50 / 5.90 ГиБ** | 3.2611 → 0.7415 | 140.4 с |
| 30 шагов | 512 | 30 | 43.3 с | 2.24 / 3.04 / 4.72 с | 16.7 | **6.53 / 7.32 ГиБ** | 3.2593 → 2.8829 | 136.1 с |

Адаптер: `adapter_model.safetensors` **129 927 008 Б** (32 464 896 обучаемых
параметров из 2 453 670 912 = **1.32%**, fp32), плюс `adapter_config.json`.
`run.json` — 2 634 Б. Числа совпадают с замером смоуком на хосте (там было
5.50/5.90 и 6.53/7.32 ГиБ) — то есть контейнер не добавляет ни VRAM, ни
замедления, и замер воспроизводим.

**Гейт на этом стенде.** `TRAINER_VRAM_REQUIRED_MB=6400` +
`TRAINER_VRAM_HEADROOM_MB=512` = 6912 МБ ≤ 7118 свободных → `202`. С дефолтным
запасом 1024 (7424 МБ) гейт отказал бы `503 insufficient_vram`: на карте 8 ГБ
запас в гигабайт съедает половину преимущества 4B перед 9B. Это политика, а не
дефект — снижать запас можно только на свободной карте.

**Что в `run.json`.** `engine`, `method`, `base`, `dataset`, `dataset_samples`,
`steps`, `seq_len`, `batch`, `lr`, `warmup_ratio`, `lora {r, alpha,
target_modules}`, `trainable_params`, `total_params`, `trainable_pct`, `losses[]`,
`step_seconds[]`, `tokens_per_second[]`, `avg_tokens_per_second`,
`peak_alloc_gib`, `peak_reserved_gib`, `rss_gb`, `load_seconds`, `train_seconds`,
`total_seconds`, `device`, `cuda`, `torch`, `adapter_dir`, `adapter_files`,
`created_at`. Версии библиотек — в файле, а не «в README»: следующий прогон на
другой связке видно по `run.json`, и не нужно верить Dockerfile.

**Артефакты и том.** Каталог прогона — `ol-trainer-data:/app/data/train/<job>`:
`run.json`, `adapter/` (полный вывод `save_pretrained`), копии
`adapter_model.safetensors`/`adapter_config.json` в корне (чтобы отдавались по
`/api/train/artifacts/{job}/{name}`) и `train.log` (stdout+stderr python).
`Range` поддерживается (`206`, `Content-Range`): адаптер в 130 МБ не нужно
качать целиком, чтобы проверить, что он есть.

### Экспорт адаптера в GGUF (фаза A2, проверено 2026-11-28)

Адаптер из прогона A1 конвертируется родным инструментом llama.cpp
(`c/llama.cpp/convert_lora_to_gguf.py`) — путь «адаптер, а не merge» не заблокирован
ни гибридной архитектурой, ни форматом.

```powershell
# интерпретатор нужен с torch+transformers+safetensors; gguf-py берётся из самого
# репозитория llama.cpp (sys.path в конвертере), отдельная установка gguf не нужна
& 'C:\Ollama\trainer-smoke\Scripts\python.exe' c\llama.cpp\convert_lora_to_gguf.py `
    D:\ollama-a1\adapter-4b-seq256 `
    --base D:\ollama-a1\base-config `
    --outfile D:\ollama-a1\adapter-4b-seq256.gguf --outtype f16
```

**Ловушка 1: base-чекпойнт квантован.** Если `--base` указывает на bnb-4bit
чекпойнт, конвертер падает на
`NotImplementedError: Quant method is not yet supported: 'bitsandbytes'` — он
видит `quantization_config` в `config.json`. Обход (только для конвертера):
каталог с тем же `config.json` без `quantization_config` и **hardlink** на
`model.safetensors` (адаптерные тензоры от базовых весов не зависят; снимать
quant-конфиг для ЗАГРУЗКИ модели нельзя — forward падает «inner dim does not
match», это уже проверено на смоуке).

**Ловушка 2: BOM.** Правка `config.json` через `Set-Content -Encoding utf8` в
Windows PowerShell добавляет BOM, и конвертер падает
`JSONDecodeError: Unexpected UTF-8 BOM`. Писать через
`[System.IO.File]::WriteAllText($p, $raw, (New-Object System.Text.UTF8Encoding($false)))`.

**Результат:** `adapter-4b-seq256.gguf` — **64.9 МБ**, **496 тензоров**,
`adapter.type = lora`, `adapter.lora.alpha = 32.0`, `general.architecture = qwen35`,
имена `blk.N.<module>.weight.lora_a/b`. Сверка форм на слое 9 / `ffn_gate`:
PEFT `lora_A (16, 2560)`, `lora_B (9216, 16)` ↔ GGUF `(2560, 16)`, `(16, 9216)` —
обратный (ggml) порядок, совпадает. В `target_modules` попали и гибридные модули
(`in_proj_qkv`, `in_proj_a/b/z`, `ssm_out`) — конвертер их отобразил, то есть риск
§2.11 «гибридная архитектура не конвертируется» на этом шаге НЕ реализовался.

**Чего не хватает для загрузки в кластер** (проверено, а не предположено):
`cppworker` не реализует `--lora` вообще (0%); в образе воркера нет CLI llama.cpp
(только `cppworker` и `rpc-server`), поэтому живую проверку «адаптер подхватился»
сделать нечем; базового GGUF для `qwen35` локально нет, а сконвертировать bnb-4bit
чекпойнт нельзя — нужны bf16-веса (~8 ГБ загрузки). Порядок следующего шага:
`--lora` в `cppworker` → конвертация базы из bf16 → живой прогон с адаптером.

**Путь A на этой архитектуре не работает; работает путь B (проверено 2026-11-28).**
Сверка GGUF-адаптера с базовым GGUF (та же конвертация из bf16): **192 из 496**
тензоров адаптера не имеют пары в базе — конвертер адаптера берёт имена модулей
из PEFT (`attn_qkv`, `attn_gate`, `ssm_alpha`, `ssm_beta`), а `convert_hf_to_gguf`
для `qwen35` фузит их в `attn_qkv_gate`, `ssm_a`, `ssm_beta_alpha`. Применить
такой адаптер llama.cpp не сможет: имена не совпадают, поэтому `--lora` в
`cppworker` до починки маппинга имён смысла не имеет.

Поэтому проверен **путь B** плана §2.6: `peft.merge_and_unload` в HF-пространстве
(49.7 с на CPU: база 4.206B, адаптер применён, merged сохранён) → обычная
конвертация → **GGUF 7.85 ГБ**. Числовая сверка merged против базы: целевые
тензоры изменились (`blk.9.ssm_out` mean|diff| 6.1e-5, `blk.9.ffn_gate` 8.0e-5,
`blk.9.attn_qkv_gate` 7.7e-5), а нормы — нет (`attn_norm`, `output_norm` — ровно 0).
Адаптер лёг ровно туда, куда его целил LoRA, и никуда больше.

Побочный факт, который нельзя замалчивать: у merged-модели **нет 15 тензоров
`blk.32.*`** (MTP/nextn-голова) — `save_pretrained` в HF их не сохраняет, потому
что это не часть класса модели. Для инференса допустимо (MTP — слой
спекулятивного декодирования), но «merged = база во всём» утверждать нельзя.

**Следствие для кластера:** путь B не требует `--lora` в воркере вообще — на
выходе обычный GGUF, который текущий `cppworker` грузит как модель. `--lora`
остаётся нужен только пути A (адаптер отдельным файлом).

**Живая загрузка merged-GGUF (проверено 2026-11-28).** POST /api/models/load с
gpuLayers: 20: состояние loaded за **140.7 с**, раскладка CPU 0–13 / CUDA0 14–32
(20 слоёв, **5.0 ГиБ** VRAM, offload_degraded: true), head_dim_source: gguf
(256), kv q8_0, contextSize: 2048. Генерация 32 токенов — **13.2 с и 11.7 с**
(≈2.4–2.7 ток/с при 20/32 слоях на карте), ответы связные; /api/models/unload
вернул VRAM (0 моделей, фон 950 МиБ). Важно для ожиданий: **эффект 50 шагов на
43 примерах в ответах не виден** — это проверка механизма (модель грузится и
отвечает), а не качества; для качества нужны данные и eval (см. план §A3).

**Что этот прогон НЕ доказывает.** Качество модели не проверено: 43 примера и
один проход — это проверка обучения, а не eval (для eval нужен held-out набор и
метрика, план §2.3).

## 8.1. Результат переобучения v4 (2026-11-29): production переключён

Прогон: 1 эпоха (7592 шага) на пересобранных метках Food, база
`qwen25-1.5b-instruct`, seq 1024, lr 1e-4 (косинус), LoRA r16 → 2.04 %
обучаемых весов. Обучение 122 мин, loss 0.78 → 0.002, пик VRAM 4.22 GiB alloc.

Оценка — **на одной и той же новой выборке** (1062 примера): v4 против v2,
которая была в production.

| задача | n | exact v4 | exact v2 | product v4/v2 | numbers v4/v2 |
| --- | --- | --- | --- | --- | --- |
| ingredient_parsing | 311 | 97 % | 98 % | 99 / 100 % | 98 / 98 % |
| price_card | 351 | **76 %** | **0 %** | 81 / 78 % | 100 / 99 % |
| receipt_line | 200 | 96 % | 100 % | 96 / 100 % | 100 / 100 % |
| receipt_parsing | 200 | **84 %** | **6 %** | 84 / 61 % | 100 / 96 % |

Итог по всем 1062: **87.4 % exact против 48.7 %**. Прирост — ровно там, где v2
проваливалась (`price_card`, `receipt_parsing`); просадки (−1…−4 пт) — на
задачах, где v2 уже был на потолке. `json_ok` у v4 — 100 % по всем задачам.

**Что сделано на стенде.** `food-1.5b-v4-f16.gguf` (2.88 ГБ, F16) лежит в корне
каталога моделей (виден в WebUI с размером и квантованием). Food переключён:
`D:\Food\.env` → `LLM_MODEL`/`LLM_MODEL_EXTRACT` = `food-1.5b-v4-f16`,
`menu-nedeli` пересоздан, `/api/health` и `/api/model/test` отвечают, загружена
именно v4. Бэкап `.env` — `D:\Food\.env.bak-v2-2026-11-29`: откат на v2 —
одна строка и рестарт, файл модели остался на месте.

**Побочная проверка R801.** Прогрев Food (`num_predict=1`) больше не поднимает
предупреждение «не хватает размера на полный ответ»: `truncations.total = 0`
после старта приложения (до R801 этот же прогрев давал warning).
## 9. Чего ещё нет

- **Пути «адаптер → кластер»** (фаза A2): merge в базу или конвертация адаптера
  в GGUF и загрузка в `cppworker`. Сейчас прогон заканчивается адаптером на
  томе; `--lora` воркер пока не умеет, а совместимость конвертера с
  `qwen3_5`/DeltaNet не проверена — это следующий шаг, а не «само заработает».
- **Возобновление с чекпоинта.** Сделано в R806: тело задания принимает
  `resumeFrom: "<job-id>"` — адаптер берётся из `<runs>/<job>/adapter`, шаг — из
  `checkpoint.json` (или из `progress.jsonl`), LR-косинус продолжается с
  глобального шага. Проверка «продолжать нечем» приходит 400 ДО старта.
  Отмена/падение по-прежнему не оставляют частичный адаптер, но теперь есть
  чекпоинт каждые `TRAINER_SAVE_EVERY` шагов (R803), с которого можно продолжить.
- **DPO/ORPO/GRPO.** Метод только `sft`; `dpo` отвечает 400, а не «когда-нибудь».
- **Eval.** Ни held-out набора, ни метрики, ни сравнения с базой: `run.json`
  фиксирует обучение, а не «стало лучше».
- **Вкладки в WebUI.** Сделано в R802: страница «Обучение» (`#training`),
  200 на `GET /api/v1/train/capabilities` → вкладка есть, 503 → вкладки нет
  вообще (флаг в `.env` был бы вторым источником правды, `gguf-reexport.ru.md` §4).
- **Тип бэкенда `trainer`** — СДЕЛАНО в R853 (см. §10.1): тренажёр регистрируется
  сам (`POST /api/v1/backends`, `backendType: "trainer"`, `trainerPort: 18097`) и
  маршрутизируется `TrainRouter` (`/v1/train/*`, `/api/train/*`), но текст и
  VRAM-пулы инференса его не видят: он остаётся контроль-плоскостью.
- **Расписания прогонов** (старт в 02:00, стоп в 08:00, продолжение с чекпоинта).
- **Метрик тренера** в `/api/v1/metrics`: счётчики истории (total/queued/
  running/completed/failed/canceled) отдаются воркером в ответе `/jobs` (R806) и
  показываются на странице — но не агрегируются балансером в отдельную секцию
  `trainer`. Внешний мониторинг потребует этой секции, это осознанно не сделано.
  (R853: сам тренажёр теперь бэкенд типа `trainer` и виден в `/api/v1/cluster` /
  `/api/v1/metrics` как запись — но без GPU-метрик: агента у него нет.)
- **Перевода сообщений на i18n-каталог** (русские литералы — как во всём
  генеративном каркасе; см. долг медиа-слоя в
  [`media-engines.ru.md`](../features/media-engines.ru.md) §10).

### 9.1. Долги вкладки «Обучение» — реестр

Закрыто ранее: R802 — страница, прокси, гейт по `capabilities`, форма задания,
список, отмена, ссылки на артефакты; R803 — чекпоинты; R805 — история заданий
переживает перезапуск; R806 — продолжение с чекпоинта и счётчики истории.

| долг | что значит на практике | цена |
| --- | --- | --- |
| ~~Кривая прогресса~~ | СДЕЛАНО R807: `GET /api/train/jobs/{id}/progress?tail=N` + график loss на странице | — |
| ~~Хвост лога~~ | СДЕЛАНО R807: `GET /api/train/jobs/{id}/log?tail=N` + просмотр в карточке «Ход задания» | — |
| ~~Выбор задания для resume~~ | СДЕЛАНО R807: `capabilities.resumable` + выпадающий список | — |
| **Merge/GGUF из UI** | слияние адаптера в базу и конвертация — по-прежнему скрипт (`merge_generic.py` + `convert_hf_to_gguf.py`), хотя это следующий шаг после каждого прогона | большая |
| **Расписание прогонов** | старт/стоп по времени, авто-продолжение с чекпоинта | средняя |
| **Пауза активного прогона** | есть только отмена (DELETE); пауза/резюме активного задания отсутствует | средняя |
| **Больше одного задания** | `TRAINER_MAX_JOBS=1`: очередь ждёт, пока освободится слот | средняя |
| **Метрики и индикация** | `stats` есть в `/jobs`, но нет секции `trainer` в `/api/v1/metrics`, нет карточки «идёт обучение» на дашборде/мониторе, нет счётчика отказов VRAM-гейта | средняя |
| **Уведомления о финише** | тренер не публикует события в шину балансера: страница узнаёт о завершении поллингом, колокольчик молчит | средняя |
| **История без предела** | `jobs.json` растёт: нет TTL/purge и кнопки «очистить историю» | малая |
| **Eval из UI** | оценка делается скриптом (`eval_food_model.py`); в странице нет ни запуска, ни сравнения моделей | средняя |
| **i18n страницы** | тексты — русские литералы (переведён только `nav.training`), как у медиа-слоя | средняя |

**Порядок, который я считаю правильным** (дешёвое и заметное раньше дорогого):
хвост лога → кривая прогресса → выбор задания для resume → уведомление о финише →
история с лимитом. Merge/GGUF и eval — отдельные фичи, не «долг вкладки».

## 10. Страница «Обучение» в WebUI (R802)

ЗАЧЕМ. До R802 прогон запускался только скриптом из PowerShell: у воркера давно
были `capabilities` и `jobs` с прогрессом, но в WebUI их не было видно («не видел
в webui отображения форм новых модулей»).

ЧТО ЕСТЬ НА СТРАНИЦЕ (`#training`, модуль `webui/js/modules/training-page.js`):

- **Состояние воркера** — версия, движок (`qlora`, статус), база, `seqLen`/`steps`
  по умолчанию, каталог датасетов, лимиты (`limits.maxSteps`), VRAM-гейт
  (включён/свободно/требуется/резерв/строгий).
- **Форма задания** — имя модели, датасет (из `caps.datasets`), шаги, seq, lr →
  `POST /api/v1/train/jobs` (202). База подставляется из capabilities.
- **Список заданий** — состояние (бейдж), стадия, прогресс (полоса + %),
  параметры, ошибка, отмена (`DELETE /api/v1/train/jobs/{id}`), ссылки на
  артефакты готового прогона (`/api/v1/train/artifacts/{job}/{name}`).
- **Где идёт обучение** (R807) — воркер (сервис/версия/образ/коммит/хост), адрес
  из заголовка `X-Trainer-URL`, GPU занято/всего и кто занимает карту
  (`/api/v1/backends`: загруженные модели текстовых воркеров), предупреждения из
  `capabilities.warnings` (VRAM-гейт откажет с числами, датасетов нет, база не
  задана).
- **Ход задания** (R807) — кривая loss по `progress.jsonl`, последний шаг/loss/
  tok_s, ETA по фактическому темпу, хвост `train.log` (50/200/500 строк).
- **Справка на странице** (R807) — основа, данные, параметры, что делать после
  прогона, предупреждения; пути берутся из `capabilities` (`baseModel`,
  `datasetsDir`).
- **Выбор тренажёра** (R853) — выпадающий список в шапке страницы, если в
  реестре больше одного бэкенда типа `trainer`; выбор уходит в `?backend=`
  каждой ручки обучения (capabilities, задания, датасеты, артефакты). Подробно —
  §10.1.
- **Гейт** — пункт меню и страница видны, только пока `/api/v1/train/capabilities`
  отвечает 200; проверка раз в 15 с, поэтому поднять/остановить контейнер можно
  без перезагрузки WebUI. Если оператор стоял на скрытой странице — его возвращает
  на дашборд.

КАК ХОДИТ. Браузер → балансер (`/api/v1/train/*`, сессия WebUI) → тренажёр
(`/api/train/*`, `X-API-Token`). Токена в браузере нет и быть не должно (R222).
Адрес выбирается так: `?backend=<id>` → первый здоровый бэкенд типа `trainer` →
первый зарегистрированный → `TRAINER_URL` (compose: `http://trainer:18097`).
Токен — `TRAINER_API_TOKEN` → `CPPWORKER_API_TOKEN` → `LB_API_TOKEN`, а если у
записи бэкенда задан свой токен, он сильнее.

ПРОВЕРКА ЖИВЬЁМ:

```powershell
$t = (Select-String -Path deployments/.env -Pattern '^CPPWORKER_API_TOKEN=(.*)$').Matches[0].Groups[1].Value.Trim()
Invoke-RestMethod -Uri 'http://127.0.0.1:18080/api/v1/train/backends' -Headers @{ 'X-API-Token' = $t }
# source=registry|env, selected=<id>, backends[].trainerPort
Invoke-RestMethod -Uri 'http://127.0.0.1:18080/api/v1/train/capabilities?backend=trainer' -Headers @{ 'X-API-Token' = $t }
# без токена — 401: прокси не открывает обучение всем, кто дотянулся до WebUI
```

## 10.1. Тренажёр как бэкенд и несколько тренажёров (R853)

ЗАЧЕМ. До R853 у тренажёра был РОВНО ОДИН адрес (`TRAINER_URL`): на стенде из
нескольких тренажёров (разные карты/очереди) нельзя было ни выбрать, кому
отдать задание, ни увидеть в «Кластере», кто вообще существует. Один адрес не
описывает стенд, а «почему задание ушло не туда» не имело ответа.

ЧТО СДЕЛАНО:

- **Тип бэкенда `trainer`** (`pkg/types`): свой порт `TrainerPort` (default
  18097), движок `EngineTrainer`, `EffectiveTrainerPort()`, метка/эмодзи, тип
  разрешён во всех режимах. Запись НЕ попадает в выбор текста: `getDefaultAllowedTypes`
  вычищает `trainer` так же, как `image_cpp`/`media_gen`, — иначе `/api/generate`
  мог бы уйти в контроль-плоскость.
- **Саморегистрация** (`cmd/trainer/registration.go`): `POST /api/v1/backends`
  с `backendType: "trainer"`, `trainerPort`, меткой `auto-registered`; 12 попыток
  по 5 с, 409 считается успехом (запись уже есть).
- **Маршрутизация** (`internal/balancer/train_router.go`): `TrainRouter` для
  `/v1/train/*` и `/api/train/*`, выбор — `selectByResources` → `selectFreeBackendAny`
  по типу `trainer`. VRAM-гейта у балансера НЕТ намеренно: у тренажёра свой гейт
  (`internal/traingate`), и второй гейт отказывал бы по устаревшему кэшу.
- **Админ-поверхность** (`internal/api/handlers_train.go`): `GET
  /api/v1/train/backends` (список + `selected` + `source`), `?backend=` в каждой
  ручке. Неизвестный id — 404, чужой тип — 400: опечатка не должна молча уводить
  обучение на другой воркер. Заголовок ответа `X-Trainer-Backend` называет
  запись, которая обслужила запрос (`X-Trainer-URL` — её адрес).
- **WebUI**: селектор тренажёра в шапке страницы «Обучение»; выбранный id
  подставляется во ВСЕ ручки, включая карточку датасетов (`training-datasets.js`
  делегирует в `TrainingPage.trainURL`), иначе список датасетов показывал бы один
  воркер, а задание уходило на другой.

ПРАВИЛА ВЫБОРА (одинаковые у страницы и у прокси): явный `?backend=` → первый
ЗДОРОВЫЙ → первый зарегистрированный → `TRAINER_URL`. Пустой реестр — не ошибка:
это стенд, где тренажёр ещё не саморегистрируется, и поведение прежнее.

ВКЛЮЧЕНИЕ. В compose переменные уже проброшены (§5); для ручного стенда:

```powershell
docker run -d --name trainer --network ol-net -p 127.0.0.1:18097:18097 `
  -e TRAINER_BALANCER_URL=http://loadbalancer:18081 `
  -e TRAINER_BALANCER_TOKEN=$t -e TRAINER_ADVERTISE_HOST=trainer `
  -e TRAINER_BACKEND_ID=trainer ollama-legion/trainer:r261204-r853
```

ПРОВЕРКИ:

```powershell
go test -tags llama_stub ./pkg/types ./cmd/trainer ./internal/api -run "Train"
go test -tags llama_stub ./internal/balancer -run "Train"
node webui/tests/training-backends-r853.test.js
```

ЧЕГО ПОКА НЕТ: GPU-метрик тренажёра (нет встроенного агента — `hasAgent=false`,
VRAM показывает сам тренажёр в `capabilities.vramGate`), отдельной секции
`trainer` в `/api/v1/metrics` и балансировки по фактической занятости очереди
(выбор идёт по active requests, а не по длине очереди заданий).

ЧЕГО НЕТ НА СТРАНИЦЕ СЕЙЧАС (полный реестр — §9.1): расписаний, паузы активного
прогона, уведомления о финише (страница узнаёт опросом), секции `trainer` в
`/api/v1/metrics`. Продолжение с чекпоинта, история после перезапуска, счётчики,
график прогресса, хвост лога и выбор движка — СДЕЛАНЫ (R805–R853).


## 11. Данные обучения: папка, форматы, цели, смена базы, своя модель (R820–R822)

### 11.1. Где лежит датасет

Датасеты — **bind-том хоста**, а не named volume: датасет готовят ВНЕ контейнера
(блокнот, Excel, скрипт на машине), и «положил файл — он в списке» должно работать
без `docker cp`.

| Что | Путь на машине | Путь в контейнере |
|---|---|---|
| датасеты (`*.jsonl`) | `datasets/` рядом с `deployments/` | `/app/datasets` |
| прогоны (адаптер, `run.json`, лог) | named volume `trainer_data` | `/app/data/train` |
| кэш HF (веса баз) | named volume `trainer_hf_cache` | `/root/.cache/huggingface` |

Переопределяется `TRAINER_DATASETS_HOST` (compose) и `TRAINER_DATASETS_DIR`
(внутри образа). Пример готового файла лежит в `datasets/sft-demo.jsonl`,
описание форматов и объёмов — `datasets/README.md`.

Цена bind-тома на Windows — 11–30 МиБ/с (`gguf-reexport.ru.md` §9), но датасет
читается ОДИН раз на старте прогона: 5 МБ — доли секунды. Чекпоинты и адаптеры
по-прежнему пишутся в named volume, bind их не касается.

### 11.2. Форматы и как проверить файл до запуска

Три формата, по одному примеру в строке:

```jsonl
{"messages":[{"role":"system","content":"…"},{"role":"user","content":"…"},{"role":"assistant","content":"…"}]}
{"prompt":"вопрос + контекст","response":"эталонный ответ"}
{"text":"длинный текст для продолжения в вашем стиле"}
```

`GET /api/train/datasets` (страница «Обучение» → карточка «Датасеты») по каждому
файлу отдаёт: размер, число строк, число ГОДНЫХ примеров, формат (в том числе
`messages+prompt`, если форматы смешаны), первые три примера и предупреждения:

- `bad_lines` — строки не JSON или без обязательного поля. Самая частая причина —
  файл собран как JSON-массив: после каждого объекта стоит запятая;
- `small` — меньше 20 примеров: для стиля хватает, для фактов мало;
- `empty` — ни одной строки;
- `format` — формат не распознан.

`GET /api/train/datasets?install=1` кладёт в каталог пять готовых примеров по
целям (`style-chat`, `knowledge-qa`, `tool-calling`, `classification`,
`text-continuation`). Существующие файлы НЕ перезаписываются.

### 11.3. Цели и объёмы

| Цель | Что в данных | Примеров | Чего ждать |
|---|---|---|---|
| тон и стиль | диалоги в нужной манере | 200–2000 | быстрый результат, знаний не добавляет |
| факты по базе | вопрос + контекст + ответ | 300–3000 | нужен контекст в `prompt`, иначе выдумывание |
| инструменты | вызовы с реальными именами/аргументами | 100–1000 | стабильный tool-calling |
| разметка | короткий ответ-метка | 100–1000 | дешёвая задача, учится быстро |
| продолжение текста (CPT) | сырой текст | мегабайты | это дообучение на тексте, не инструкции |

10–15 % данных откладывают отдельным файлом на оценку. Один пример — один ход.
Чистые 500 примеров сильнее 5000 с разной терминологией.

### 11.3a. Движки обучения (R845)

Витрина движков: `GET /api/train/engines` (список с честными статусами),
`GET /api/train/engines/{id}` (карточка), `POST /api/train/engines/validate`
(dry-run: собранный argv и проблемы до запуска). Подробно — 
[`docs/features/trainer-engines.ru.md`](../features/trainer-engines.ru.md).

В образе `trainer:torch` доступны восемь движков (R851): `sft-qlora` (LoRA-
адаптер), `sft-full` (все веса), `dpo` (предпочтения), `distill`
(учитель → ученик), `pretrain` (CPT на сыром тексте), `embed` (контрастивные
эмбеддинги), `classify` (классификационная голова) и `merge-export` (слияние
адаптера с базой, CPU — замыкает цикл «обучили → запустили»). Каждый принимает
свой формат данных (`messages`/`preference`/`pairs`/`classified`/`text`), и
несовпадение формата отвергается dry-run'ом ДО загрузки модели. Скрипты живут в
`/app/train` рядом (`_train_common.py` — данные, прогресс, `run.json`); путь
выводится из каталога `TRAINER_SCRIPT`.

**Свой движок** (R846): каталог `<TRAINER_ENGINES_DIR>/<id>/engine.json` плюс
скрипт рядом, или `POST /api/train/engines/custom` (манифест записывается только
после валидации; манифест со ссылкой на отсутствующий скрипт не принимается).
Свой движок сразу появляется в витрине с пометкой «свой» и хешем манифеста; в
каталоге задания остаётся копия манифеста (`engine-manifest.json`) — прогон
воспроизводим, даже если манифест потом поправили. Удаление —
`DELETE /api/train/engines/custom/{id}`.

**Движок выбирается на задание** (R847): поле `engine` в теле
`POST /api/train/jobs` (`{"engine":"merge-export","adapter":"job-x"}`). Без поля
задание идёт активным движком (`TRAINER_ENGINE` = `sft-qlora` | `merge-export` |
`mock` | id своего движка). Неизвестный движок — 400, неготовый — 503
`engine_not_ready`. На странице «Обучение» это выпадающий список: неготовые
движки видны, но недоступны для выбора.
### 11.4. Открытые датасеты (Hugging Face Hub)

`GET /api/train/datasets/search?q=<тема|язык|задача>` — поиск по хабу
(`TRAINER_HF_URL`, по умолчанию `https://huggingface.co`);
`GET /api/train/datasets/files?repo=owner/name` — файлы репозитория с пометкой
«загружаемо»; `POST /api/train/datasets/pull {repo,file}` — скачать в каталог
датасетов. Правила:

- скачиваются `.jsonl`/`.json` до 2 ГиБ и **parquet** (R844): в образе
  `trainer:torch` есть `pyarrow`, файл конвертируется в jsonl тем же шагом, а
  parquet удаляется. CSV по-прежнему отклоняется с объяснением;
- конвертация parquet → jsonl (`docker/trainer/parquet_to_jsonl.py`) понимает
  формы `messages`, `conversations` (`from`/`value`), alpaca
  (`instruction`/`input`/`output`), `prompt`+`response`/`completion` и `text`.
  Колонку, которую не понял, скрипт НЕ склеивает в текст: падает с кодом 2 и
  списком колонок — «датасет-мусор» хуже отказа;
- путь конвертера — `TRAINER_PARQUET_SCRIPT` (дефолт
  `/app/train/parquet_to_jsonl.py`), python — `TRAINER_PYTHON`. Нет файла —
  ошибка называет переменную, а не «exit status 2»;
- недоконвертированный файл в каталог датасетов не попадает: пустой jsonl —
  ошибка, parquet удаляется, список остаётся прежним;
- имя файла — `owner__файл.jsonl`: в хабе тысячи `data.jsonl`, без владельца
  непонятно, откуда файл;
- чужие пути (`..`, абсолютные) отклоняются: репозиторий — это данные, а не
  команда файловой системе;
- приватный/лимитированный репозиторий требует `TRAINER_HF_TOKEN` (или
  `HF_TOKEN`) — ответ хаба 401 переводится в «задайте токен», а не в код.

### 11.5. Что делать, если меняется базовая модель

LoRA-адаптер связан с базой (её слои и её токенизатор) и **не переносится** на
другую базу — прогон повторяют.

| Что меняется | Что делать |
|---|---|
| та же семья и размер, новая версия | датасет тот же; прогон на новой базе; сверить шаблон чата и токенизатор |
| другое семейство (Qwen → Llama) | датасет тот же, но шаблон чата/токенизатор другие: проверить формат `messages` и переобучить |
| другой размер (1.5B → 7B) | данные те же, памяти кратно больше; seq/lr/шаги те же |
| меняется приложение | отдельный шаг: merge адаптера → GGUF → оценка → переключить `LLM_MODEL` |

Практика: датасет и «эталон оценки» держат отдельно от модели — тогда смена базы
стоит одного прогона, а не пересочинения данных.

### 11.6. Своя задумка по модели: путь по стоимости

| Шаг | Что делается | Что нужно | Ориентир |
|---|---|---|---|
| LoRA/QLoRA (эта страница) | поведение и знания поверх готовой базы | 200–3000 примеров, час-два на карте | день |
| full fine-tune | меняются все веса | в разы больше данных и памяти (bf16), часы-сутки | неделя |
| continued pretraining | язык и факты домена на сырых текстах | миллиарды токенов, много карт, дни | недели |
| дистилляция | большая модель учит маленькую | учитель, генератор данных, оценка | недели |
| своя архитектура | новая структура слоёв/внимания | исследование + поддержка в llama.cpp (конвертер, GGUF, граф C++) | месяцы |

«Своя модель с нуля» почти никогда не нужна: поведение и домен даются LoRA/CPT на
открытой базе; архитектуру меняют, когда нужна новая форма входа/выхода и когда
готовы поддерживать её в llama.cpp.

### 11.7. Железо, слабые машины и Vulkan

`GET /api/train/hardware` отдаёт ФАКТЫ (ускоритель, карты, CPU, RAM) и не содержит
ни одного «нельзя»: seq, базу и шаги выбирает оператор. Страница показывает чипы
состояния, а не запреты.

| Железо | Что реально | Как поступить |
|---|---|---|
| NVIDIA (CUDA) | полный путь: bitsandbytes 4-bit (QLoRA) | обычный прогон |
| AMD (ROCm) | torch из индекса ROCm (`TORCH_INDEX_URL=…/rocm`), bitsandbytes может отсутствовать | bf16, база и seq меньше |
| без ускорителя | CPU-прогон: часы вместо минут | маленькая база, seq 256–512, мало шагов |
| Vulkan | инференс llama.cpp на Vulkan работает (`-DGGML_VULKAN=ON`, ассеты в `docker/gguf-reexport/Dockerfile`), обучение через PyTorch — пока нет | обучать на CUDA/ROCm/CPU, готовую GGUF гонять на Vulkan |

Vulkan — это путь для машин без CUDA (AMD/Intel/старые NVIDIA): один образ
покрывает почти всё железо. Ограничение честное: PyTorch-обучение через Vulkan не
идёт, поэтому обучение и инференс здесь разделены — обучение на CUDA/ROCm/CPU,
инференс на Vulkan.

### 11.8. Страница «Обучение»: что изменилось визуально (R822)

- Сверху — **плашки состояния** (сервис, движок, VRAM, датасеты, ускоритель, RAM,
  база) вместо одной длинной строки текста: вопрос «карта есть? датасеты есть?»
  решается взглядом.
- Две колонки: **запуск** и **данные** рядом; форма разбита на три группы
  («что обучаем», «как обучаем», «продолжение») с пояснением под каждым полем.
- **Датасеты** — таблица с числом примеров, форматом, размером и предупреждениями,
  превью первых примеров по клику, кнопки «Установить примеры» и «Найти открытый
  датасет».
- **Справка** — восемь разделов (цели, форматы, объёмы, параметры, смена базы, своя
  модель, железо и Vulkan, что после прогона) с таблицами вместо абзацев.
- Общая кнопка «Обновить» в шапке обновляет и эту страницу: страница
  зарегистрирована провайдером `training` в `DataRefresh`.
