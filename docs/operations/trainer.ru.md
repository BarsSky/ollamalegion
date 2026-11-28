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
  "engines": [{"name":"mock","kind":"train","status":"ready","methods":["sft","dpo"]}],
  "limits": {"maxActive":1, "methods":["sft","dpo"], "vramRequiredMb":7000},
  "vramGate": {
    "enabled": true, "strict": false,
    "requiredMb": 7000, "headroomMb": 1024,
    "freeMb": 7801, "freeSource": "nvidia_smi",
    "measuredAt": "2026-11-27T09:12:44Z"
  },
  "gpu": "exclusive",
  "cancel": "queued+running"
}
```

`vramGate` есть затем, чтобы `503 insufficient_vram` не выглядел поломкой:
оператор видит, включён ли гейт, какое число он требует и что намерил.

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
| `torch` | `nvidia/cuda:12.6.3-runtime-ubuntu24.04` + python3.12 + torch (cu126) + тот же бинарь | 8–12 ГБ | основа настоящего тренера (A1). Используется сервисом `trainer` в `docker-compose.stack.yml` |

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
  наружу модуль не публикуется, доступ — с машины оператора;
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

# сквозная проверка без Docker и без GPU (13 проверок)
powershell -ExecutionPolicy Bypass -File scripts\trainer-e2e-smoke.ps1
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

1. **Поднять тренер рядом со стендом.** `--profile full --profile train up` на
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
4. **Первый прогон длинный.** Сборка торч-образа 15–25 минут, первый запуск
   качает веса базы (6–10 ГБ) в `trainer_hf_cache`. Это не зависание:
   `docker compose logs -f trainer` покажет прогресс слоёв.
5. **Отмена не мгновенна.** `DELETE` в полёте отменяет ctx; синтетический прогон
   останавливается на следующем шаге. Настоящий прогон (torch) остановится на
   границе шага оптимизатора — обещать «мгновенно» нельзя.
6. **`run.json` пишется и при отмене?** Нет: отменённый прогон артефактов не
   создаёт. Если нужен частичный чекпоинт — это A1 (сохранение каждые N шагов).
7. **Лёгкий образ и `nvidia-smi`.** Цель `light` — alpine (musl): утилита
   `nvidia-smi`, которую пробрасывает nvidia-toolkit, слинкована с glibc и в
   таком образе НЕ запускается (`exec /usr/bin/nvidia-smi: no such file or
   directory` — это ошибка загрузчика, а не отсутствие файла). Следствие: в
   лёгком образе гейт всегда мягкий. Для настоящего замера VRAM используйте цель
   `torch` (Ubuntu, glibc) или задайте `TRAINER_FREE_VRAM_MB`.
   Проверено на стенде (RTX 3070, 8 ГБ): `light`-бинарь на хосте с реальным
   `nvidia-smi` отказывает `503 insufficient_vram` при потребности 9000+1024 МБ и
   принимает прогон при 4000+1024 МБ (`202` → `completed`).

## 8. Чего ещё нет

- **Настоящего прогона** (Unsloth/LLaMA-Factory): сейчас синтетика (шаги +
  `run.json`). Torch в образе стоит и проверяется (`import torch` на сборке), но
  адаптера, который его использует, ещё нет — фаза A1.
- **Вкладки в WebUI.** Страница обучения появится по образцу реэкспорта:
  200 на `GET /api/train/capabilities` → вкладка есть, 424/502 → вкладки нет
  вообще (флаг в `.env` был бы вторым источником правды, `gguf-reexport.ru.md` §4).
- **Типа бэкенда `trainer` и проксирования через балансер.** Сейчас доступ — по
  loopback-порту; фаза 1 плана (§2.8, вариант 1) добавит регистрацию в балансере,
  `backendType=trainer` и админ-API `/api/v1/train/*`.
- **Расписания прогонов** (старт в 02:00, стоп в 08:00, продолжение с чекпоинта).
- **Метрик тренера** в `/api/v1/metrics`: сейчас видно `job.progress` и
  `vramGate` в capabilities; счётчиков «сколько прогонов, сколько отказано» нет —
  они появятся вместе с типом бэкенда.
- **Перевода сообщений на i18n-каталог** (русские литералы — как во всём
  генеративном каркасе; см. долг медиа-слоя в
  [`media-engines.ru.md`](../features/media-engines.ru.md) §10).
