# syntax=docker/dockerfile:1
# =============================================================================
# Trainer — дообучение под домен (SFT/DPO). ДВЕ runtime-стадии.
# =============================================================================
# ЧТО СОБИРАЕТСЯ. Один Go-бинарник `trainer` (очередь прогонов, прогресс, отмена,
# артефакты, VRAM-гейт) и две обвязки вокруг него:
#
#   target light  — alpine + статический бинарник (~30 МБ). Сборка секунды, GPU
#                   не нужен. Это то, чем проверяется контракт: очередь, коды
#                   ответов, отмена, /health. Используется
#                   deployments/docker-compose.trainer.yml (отдельный dev-проект).
#
#   target torch  — nvidia/cuda runtime + python3.12 + torch (cu126) + стек
#                   обучения (transformers/peft/bitsandbytes/accelerate) +
#                   адаптер sft_qlora.py + демонстрационный датасет + тот же
#                   бинарник. Это настоящий тренер (фаза A1). Используется
#                   сервисом `trainer` в deployments/docker-compose.stack.yml
#                   (профиль train).
#
# ПОЧЕМУ TORCH-ОБРАЗ НЕ ПЕРЕПИСЫВАЕТ КОНТРАКТ. Go-бинарь остаётся точкой входа:
# /api/train/*, очередь, отмена и артефакты не зависят от того, кто считает.
# При TRAINER_ENGINE=qlora бинарник запускает python-адаптер вместо синтетики
# (internal/trainrun: argv, PROGRESS, run.json, адаптер) — поверхность та же
# (genapi), поэтому WebUI, VRAM-гейт и клиенты не меняются.
#
# ПОЧЕМУ NVIDIA/CUDA RUNTIME, А НЕ DEVEL. Для nvidia-smi и CUDA-библиотек torch
# достаточно runtime-образа (nvcc не нужен: колёса torch уже содержат ядра
# sm_86/89/90/120). Devel добавил бы ~3 ГБ без пользы для прогонов.
#
# ИДЕНТИЧНОСТЬ (R486). Обе runtime-стадии пишут /app/identity.json, бинарник
# собирается с -X pkg/version.*; стража `GIT_COMMIT not supplied` валит сборку с
# пустым arg — иначе на стенд молча уезжает образ с чужим штампом. Блок identity
# продублирован в обеих стадиях намеренно: ARG видны только в своей стадии, а
# вынести их в общую базу нельзя — базовые образы разные (alpine vs ubuntu).
#
# СБОРКА:
#   docker build -t ollama-legion/trainer:dev --target light \
#       --build-arg GIT_COMMIT=$(git rev-parse --short HEAD) ... -f docker/trainer/Dockerfile .
#   docker build -t ollama-legion/trainer:dev --target torch ... (TORCH_INDEX_URL)
# Обычный путь — scripts/release-all.ps1 или compose (build.args заданы там).
# =============================================================================
ARG GO_BASE=golang:1.22-alpine
ARG ALPINE_BASE=alpine:3.20
ARG CUDA_BASE=nvidia/cuda:12.6.3-runtime-ubuntu24.04

# --- сборка Go-бинарника (общая для обеих стадий) ---------------------------
FROM ${GO_BASE} AS build
ARG SERVICE=trainer
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR

WORKDIR /src

# Зависимости отдельным слоем: go.mod/go.sum меняются редко, исходники — часто.
COPY go.mod go.sum ./
RUN go mod download

COPY pkg ./pkg
COPY internal ./internal
COPY cmd ./cmd

# R486: СТРАЖ перед go build. Без него сборка «успешна», а образ сообщает
# unknown/пустоту — то есть молча врёт, и это выясняется только на стенде.
RUN test -n "$GIT_COMMIT" && test "$GIT_COMMIT" != "unknown" || \
        (echo "FATAL: GIT_COMMIT not supplied (build arg) — identity must be baked, see scripts/build-identity.ps1" >&2; exit 1)
RUN test -n "$GIT_COMMIT_FULL" && test "$GIT_COMMIT_FULL" != "unknown" || \
        (echo "FATAL: GIT_COMMIT_FULL not supplied (build arg) — identity must be baked, see scripts/build-identity.ps1" >&2; exit 1)
RUN test -n "$BUILD_DATE" && test "$BUILD_DATE" != "unknown" || \
        (echo "FATAL: BUILD_DATE not supplied (build arg) — identity must be baked, see scripts/build-identity.ps1" >&2; exit 1)

# CGO_ENABLED=0: статический бинарник; на runtime-стадиях не нужны libc-зависимости
# (в torch-стадии системная libc есть, но статика снимает вопрос целиком).
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-w -s \
      -X ollama-loadbalancer/pkg/version.Service=${SERVICE} \
      -X ollama-loadbalancer/pkg/version.Version=${VERSION} \
      -X ollama-loadbalancer/pkg/version.ImageTag=${IMAGE_TAG} \
      -X ollama-loadbalancer/pkg/version.Commit=${GIT_COMMIT} \
      -X ollama-loadbalancer/pkg/version.CommitFull=${GIT_COMMIT_FULL} \
      -X ollama-loadbalancer/pkg/version.CommitDate=${GIT_COMMIT_DATE} \
      -X ollama-loadbalancer/pkg/version.BuildDate=${BUILD_DATE}" \
      -o /out/trainer ./cmd/trainer

# --- light: контракт без GPU (dev-проект, smoke) ---------------------------
FROM ${ALPINE_BASE} AS light
RUN adduser -D -u 10001 app && apk add --no-cache ca-certificates

COPY --from=build /out/trainer /app/trainer

# Том прогонов: адаптеры, чекпоинты, логи. На Windows bind-mount даёт 11–30 МиБ/с
# (gguf-reexport.ru.md §9), поэтому в compose это named volume.
RUN mkdir -p /app/data/train && chown -R app:app /app
USER app
WORKDIR /app

ARG SERVICE=trainer
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR

RUN printf '{"service":"%s","version":"%s","image_tag":"%s","commit":"%s","commit_full":"%s","commit_date":"%s","build_date":"%s","author":"%s","llama_commit":"","llama_date":"","rpc_proto":""}\n' "$SERVICE" "$VERSION" "$IMAGE_TAG" "$GIT_COMMIT" "$GIT_COMMIT_FULL" "$GIT_COMMIT_DATE" "$BUILD_DATE" "$BUILD_AUTHOR" > /app/identity.json && chmod 0644 /app/identity.json

LABEL org.opencontainers.image.title="Ollama Legion Trainer (light)"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${GIT_COMMIT_FULL}"
LABEL org.opencontainers.image.created="${BUILD_DATE}"
LABEL org.opencontainers.image.source="https://github.com/BarsSky/ollamalegion"
LABEL ru.ollamalegion.git.commit="${GIT_COMMIT}"
LABEL ru.ollamalegion.image.tag="${IMAGE_TAG}"
LABEL ru.ollamalegion.image.variant="light"

EXPOSE 18097
ENTRYPOINT ["/app/trainer"]

# --- torch: основа настоящего тренера (фаза A1) ----------------------------
FROM ${CUDA_BASE} AS torch

# PYTHON_VERSION не параметризуем: в ubuntu24.04 python3 — это 3.12, и torch для
# cu126 собран под неё. Смена базового образа — отдельная задача (A1), а не arg.
ARG TORCH_INDEX_URL=https://download.pytorch.org/whl/cu126
ARG SERVICE=trainer
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1 \
    NVIDIA_VISIBLE_DEVICES=all \
    NVIDIA_DRIVER_CAPABILITIES=compute,utility

RUN apt-get update && apt-get install -y --no-install-recommends \
        python3 python3-pip python3-venv ca-certificates tini \
    && rm -rf /var/lib/apt/lists/*

# R803 (2026-11-29): COPY Go-бинарника перенесён ПОСЛЕ тяжёлых pip-слоёв.
#
# ЗАЧЕМ. Бинарник собирается в стадии build с -X version.Commit=${GIT_COMMIT},
# то есть его содержимое меняется от коммита к коммиту. Пока COPY стоял ПЕРЕД
# `pip install torch`, ЛЮБАЯ правка кода инвалидировала слой torch — и сборка
# заново качала ~2.5 ГБ колёс (живой факт: правка балансера в R801 раздула
# Docker-диск на 13 ГБ и заняла 20 минут). Здесь COPY меняет только последние
# маленькие слои: пересборка тренера — секунды, колеса берутся из кэша.

# torch ставим ОДНИМ слоем и без кэша pip: колесо ~2.5 ГБ, кэш удвоил бы слой.
# --break-system-packages: ubuntu24.04 помечает системный python как externally
# managed (PEP 668); venv здесь не нужен — в образе нет других python-приложений.
# Версия torch НЕ фиксируется здесь намеренно: её фиксирует TORCH_INDEX_URL и
# манифест выпуска; «последняя из индекса» в образе без адаптера — достаточный
# минимум, а точная версия появится вместе с адаптером (A1).
RUN python3 -m pip install --no-cache-dir --break-system-packages \
        --index-url "${TORCH_INDEX_URL}" torch

# Проверка, что torch вообще импортируется: битый wheel-слой иначе выяснится
# только на первом прогоне, то есть через час после старта.
RUN python3 -c "import torch; print('torch', torch.__version__, 'cuda', torch.version.cuda)"

# --- стек настоящего прогона (фаза A1) -------------------------------------
# QLoRA: transformers (загрузка/шаблон чата), peft (LoRA), bitsandbytes (4-bit
# NF4), accelerate (нужен peft для квантованных весов). Без этих пакетов
# torch-образ умеет только `import torch` — то есть ровно ничего.
#
# ПОЧЕМУ ВЕРСИИ ДИАПАЗОНОМ, А НЕ ТОЧНЫМ ПИНОМ. Точный пин в Dockerfile — это
# третья правда о версиях (первой нет: lock-файла нет; вторая — факт из run.json).
# Замер 2026-11-28 сделан на transformers 5.x / peft 0.22 / bitsandbytes 0.50, а
# фактические версии образа теперь пишутся в каждый run.json (поля torch/cuda и
# печать `train deps` на сборке). Диапазоны держат сборку живой, а факт —
# проверяемым: «собралось на чём-то» больше не выглядит как «собралось на том же».
#
# НИЖНЯЯ ГРАНИЦА transformsers = 5.0 — НЕ ПРИХОТЬ. Чекпойнты Qwen3.5 объявляют
# tokenizer_class "TokenizersBackend" и model_type "qwen3_5_text"; на transformers
# 4.x загрузка падает ДО первого шага: «Tokenizer class TokenizersBackend does not
# exist or is not currently imported» (проверено живым прогоном, а не чтением
# документации). Диапазон 4.x означал бы образ, который «собрался и
# импортируется», но не умеет загрузить базу.
#
# R844: pyarrow — ради parquet-датасетов. Открытые наборы на хабе всё чаще лежат
# ТОЛЬКО в parquet (jsonl бывает отдельной конфигурацией или её нет вовсе), а
# тренер читает jsonl. Вместе с pyarrow приезжает и конвертер
# (docker/trainer/parquet_to_jsonl.py), поэтому «скачал датасет» и «датасет
# читается» — один шаг воркера, а не ручная конвертация оператором.
#
# Отдельный слой: колёса этих пакетов ~1 ГБ и меняются редко; слой torch выше
# (~2.5 ГБ) при их обновлении не пересобирается.
RUN python3 -m pip install --no-cache-dir --break-system-packages \
        "transformers>=5.0,<6" \
        "peft>=0.13,<1" \
        "bitsandbytes>=0.43,<1" \
        "accelerate>=0.33,<2" \
        "pyarrow>=15,<22" \
    && python3 -c "import transformers, peft, bitsandbytes, accelerate, pyarrow; \
print('train deps:', 'transformers', transformers.__version__, 'peft', peft.__version__, \
'bitsandbytes', bitsandbytes.__version__, 'accelerate', accelerate.__version__, \
'pyarrow', pyarrow.__version__)"

# Адаптер прогона и демонстрационный набор — ПОСЛЕ колёс: код и данные меняются
# каждый день, а слой зависимостей не должен пересобираться из-за правки датасета.
#
# ВАЖНО: путь скрипта — /app/train/sft_qlora.py, а НЕ /app/trainer/… : /app/trainer
# занят Go-бинарём (COPY --from=build), и COPY в «каталог» поверх файла падает
# «mkdir /app/trainer: not a directory» — проверено сборкой, а не предположением.
COPY docker/trainer/sft_qlora.py /app/train/sft_qlora.py
# R844: конвертер parquet → jsonl (используется при загрузке датасета с хаба;
# путь объявлен в ENV ниже, чтобы воркер и образ не разошлись).
COPY docker/trainer/parquet_to_jsonl.py /app/train/parquet_to_jsonl.py
# R845: движок merge-export — слияние LoRA с базой (CPU, пост-обработка). Лежит
# рядом с sft_qlora.py: реестр движков выводит его путь из каталога
# TRAINER_SCRIPT, поэтому «доложить скрипт в другое место» — это одна переменная.
COPY docker/trainer/merge_lora.py /app/train/merge_lora.py
COPY docker/trainer/seed/ /app/datasets/

# R803: Go-бинарник — здесь, ПОСЛЕ колёс и данных (см. комментарий выше про
# кэш): он единственный зависит от коммита, и его пересборка не должна тянуть
# за собой torch.
COPY --from=build /out/trainer /app/trainer

# Пути прогона по умолчанию — те же, что дефолты бинаря (internal/trainrun),
# чтобы `docker run` без compose работал предсказуемо.
ENV TRAINER_PYTHON=/usr/bin/python3 \
    TRAINER_SCRIPT=/app/train/sft_qlora.py \
    TRAINER_PARQUET_SCRIPT=/app/train/parquet_to_jsonl.py \
    TRAINER_DATASETS_DIR=/app/datasets

# Пользователя НЕ создаём: прогон пишет чекпоинты в named volumes, кэш HF — в
# /root/.cache/huggingface, и на Windows-томах UID-маппинг только добавляет
# головную боль. Контейнер не публикуется наружу (loopback + профиль train).
RUN mkdir -p /app/data/train /app/models /root/.cache/huggingface
WORKDIR /app

RUN printf '{"service":"%s","version":"%s","image_tag":"%s","commit":"%s","commit_full":"%s","commit_date":"%s","build_date":"%s","author":"%s","llama_commit":"","llama_date":"","rpc_proto":""}\n' "$SERVICE" "$VERSION" "$IMAGE_TAG" "$GIT_COMMIT" "$GIT_COMMIT_FULL" "$GIT_COMMIT_DATE" "$BUILD_DATE" "$BUILD_AUTHOR" > /app/identity.json && chmod 0644 /app/identity.json

LABEL org.opencontainers.image.title="Ollama Legion Trainer (torch)"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${GIT_COMMIT_FULL}"
LABEL org.opencontainers.image.created="${BUILD_DATE}"
LABEL org.opencontainers.image.source="https://github.com/BarsSky/ollamalegion"
LABEL ru.ollamalegion.git.commit="${GIT_COMMIT}"
LABEL ru.ollamalegion.image.tag="${IMAGE_TAG}"
LABEL ru.ollamalegion.image.variant="torch"
LABEL org.opencontainers.image.description="python3 + torch (cu126); trainer API is the Go binary"

EXPOSE 18097

# tini как init: настоящий тренер будет запускать дочерний python-процесс, и без
# init осиротевшие дети остаются зомби после отмены прогона.
ENTRYPOINT ["/usr/bin/tini", "--", "/app/trainer"]
