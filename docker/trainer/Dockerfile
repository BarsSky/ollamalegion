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
#   target torch  — nvidia/cuda runtime + python3.12 + torch (cu126) + тот же
#                   бинарник. Это ОСНОВА настоящего тренера (фаза A1: адаптер
#                   Unsloth/LLaMA-Factory). Используется сервисом `trainer` в
#                   deployments/docker-compose.stack.yml (профиль train).
#
# ПОЧЕМУ TORCH-ОБРАЗ НЕ ПЕРЕПИСЫВАЕТ КОНТРАКТ. Go-бинарь остаётся точкой входа:
# /api/train/*, очередь, отмена и артефакты не зависят от того, кто считает. На
# фазе A1 бинарник будет запускать python-адаптер вместо синтетики — поверхность
# при этом та же (genapi), поэтому WebUI и гейт не меняются.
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

COPY --from=build /out/trainer /app/trainer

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
