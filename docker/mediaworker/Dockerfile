# syntax=docker/dockerfile:1
# =============================================================================
# MediaWorker — бэкенд медиа-генерации (музыка/3D), Go-бинарник без cgo.
# =============================================================================
# ЧТО СОБИРАЕТСЯ: только Go-воркер. Движки (ACE-Step, Hunyuan3D) — отдельные
# образы/процессы, которые подключаются адаптерами на фазе B1/C1. Поэтому образ
# маленький (alpine + статический бинарник ~30 МБ), а не 10-15 ГБ с torch.
#
# ПОЧЕМУ БЕЗ CGO: воркер не линкуется ни с ggml, ни с CUDA — он говорит с
# движком по HTTP (тот же принцип, что у sdworker с sd-server). Это позволяет
# собирать и тестировать контракт на любой машине, без GPU.
#
# ИДЕНТИЧНОСТЬ (R486). Образ обязан доказать, чем собран: /app/identity.json +
# -X pkg/version.*. Стража `GIT_COMMIT not supplied` валит сборку с пустым arg —
# иначе на стенд молча уезжает образ с чужим штампом (это уже случалось).
# =============================================================================
ARG GO_BASE=golang:1.22-alpine
ARG ALPINE_BASE=alpine:3.20

FROM ${GO_BASE} AS build
# ARG для FROM объявлены до первого FROM; стадийные ARG — здесь.
ARG SERVICE=mediaworker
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

# CGO_ENABLED=0: статический бинарник, на runtime-стадии не нужны libc-зависимости.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-w -s \
      -X ollama-loadbalancer/pkg/version.Service=${SERVICE} \
      -X ollama-loadbalancer/pkg/version.Version=${VERSION} \
      -X ollama-loadbalancer/pkg/version.ImageTag=${IMAGE_TAG} \
      -X ollama-loadbalancer/pkg/version.Commit=${GIT_COMMIT} \
      -X ollama-loadbalancer/pkg/version.CommitFull=${GIT_COMMIT_FULL} \
      -X ollama-loadbalancer/pkg/version.CommitDate=${GIT_COMMIT_DATE} \
      -X ollama-loadbalancer/pkg/version.BuildDate=${BUILD_DATE}" \
      -o /out/mediaworker ./cmd/mediaworker

FROM ${ALPINE_BASE}
RUN adduser -D -u 10001 app && apk add --no-cache ca-certificates

COPY --from=build /out/mediaworker /app/mediaworker

# Каталог движков (R-media, фаза B1): воркер ищет его в config/ относительно
# WORKDIR. В образе файл ОБЯЗАТЕЛЕН: без него воркер молча поднимется на
# встроенной синтетике — то есть контейнер будет «здоров» и генерировать тишину
# вместо музыки. Явный COPY делает это состояние невозможным.
COPY config/media-engine-catalog.json /app/config/media-engine-catalog.json

# Каталог артефактов монтируется томом в compose; создаём заранее, чтобы
# воркер не зависел от прав на точку монтирования.
# /app/hf — том источников весов (R843): воркер качает сюда модели с HuggingFace.
# Каталог создаётся ДО монтирования тома: при первом подключении named volume
# Docker копирует в него содержимое с правами app, и воркер сразу может писать
# (иначе 10 ГБ качались бы в «permission denied» на точке монтирования).
RUN mkdir -p /app/data/media /app/models /app/hf && chown -R app:app /app

# R843: корень весов по умолчанию — ВНУТРИ образа абсолютным путём. Дефолт
# бинаря (./data/media-hf) нужен для `go run` на хосте; в контейнере
# относительный путь значил бы «в слой контейнера», и `docker run` без compose
# терял бы 10 ГБ при пересоздании — при этом том /app/hf оставался бы пустым.
ENV MEDIA_HF_ROOT=/app/hf

USER app
WORKDIR /app

# R486: ARG объявлены повторно (Docker видит ARG только в своей стадии) и сразу
# перед использованием, чтобы смена коммита не сбрасывала кэш слоёв.
ARG SERVICE=mediaworker
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR

# /app/identity.json — запечённый манифест сборки; pkg/version сверяет его с
# бинарём на старте (VerifyR486). Пишем после USER app: файл сразу принадлежит app.
RUN printf '{"service":"%s","version":"%s","image_tag":"%s","commit":"%s","commit_full":"%s","commit_date":"%s","build_date":"%s","author":"%s","llama_commit":"","llama_date":"","rpc_proto":""}\n' "$SERVICE" "$VERSION" "$IMAGE_TAG" "$GIT_COMMIT" "$GIT_COMMIT_FULL" "$GIT_COMMIT_DATE" "$BUILD_DATE" "$BUILD_AUTHOR" > /app/identity.json && chmod 0644 /app/identity.json

LABEL org.opencontainers.image.title="Ollama Legion Media Worker"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${GIT_COMMIT_FULL}"
LABEL org.opencontainers.image.created="${BUILD_DATE}"
LABEL org.opencontainers.image.source="https://github.com/BarsSky/ollamalegion"
LABEL org.opencontainers.image.authors="${BUILD_AUTHOR}"
LABEL ru.ollamalegion.git.commit="${GIT_COMMIT}"
LABEL ru.ollamalegion.image.tag="${IMAGE_TAG}"

EXPOSE 18096

ENTRYPOINT ["/app/mediaworker"]
