# syntax=docker/dockerfile:1
# =============================================================================
# UniMateWorker - бэкенд генерации 3D-анимаций, Go-бинарник без cgo/GPU.
# =============================================================================
# Собирается только воркер (~30 МБ): очередь, риги-активы, разметка и адаптер
# http_json. UniMate (torch/CUDA/bpy) живёт в отдельном образе unimate-engine
# (docker/unimate-engine/Dockerfile) и подключается каталогом.
#
# Идентичность R486: /app/identity.json + -X pkg/version.*; пустой GIT_COMMIT
# валит сборку (штамп должен быть запечён, а не унаследован из .env стенда).
# =============================================================================
ARG GO_BASE=golang:1.22-alpine
ARG ALPINE_BASE=alpine:3.20

FROM ${GO_BASE} AS build
ARG SERVICE=unimateworker
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY internal ./internal
COPY cmd ./cmd

RUN test -n "$GIT_COMMIT" && test "$GIT_COMMIT" != "unknown" || \
        (echo "FATAL: GIT_COMMIT not supplied (build arg) - identity must be baked, see scripts/build-identity.ps1" >&2; exit 1)
RUN test -n "$GIT_COMMIT_FULL" && test "$GIT_COMMIT_FULL" != "unknown" || \
        (echo "FATAL: GIT_COMMIT_FULL not supplied (build arg) - identity must be baked, see scripts/build-identity.ps1" >&2; exit 1)
RUN test -n "$BUILD_DATE" && test "$BUILD_DATE" != "unknown" || \
        (echo "FATAL: BUILD_DATE not supplied (build arg) - identity must be baked, see scripts/build-identity.ps1" >&2; exit 1)

# CGO_ENABLED=0: без cgo, без GPU, без llama.cpp.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-w -s \
      -X ollama-loadbalancer/pkg/version.Service=${SERVICE} \
      -X ollama-loadbalancer/pkg/version.Version=${VERSION} \
      -X ollama-loadbalancer/pkg/version.ImageTag=${IMAGE_TAG} \
      -X ollama-loadbalancer/pkg/version.Commit=${GIT_COMMIT} \
      -X ollama-loadbalancer/pkg/version.CommitFull=${GIT_COMMIT_FULL} \
      -X ollama-loadbalancer/pkg/version.CommitDate=${GIT_COMMIT_DATE} \
      -X ollama-loadbalancer/pkg/version.BuildDate=${BUILD_DATE}" \
      -o /out/unimateworker ./cmd/unimateworker

FROM ${ALPINE_BASE}
RUN adduser -D -u 10001 app && apk add --no-cache ca-certificates
COPY --from=build /out/unimateworker /app/unimateworker

# Каталог ОБЯЗАТЕЛЕН в образе: без него воркер молча поднялся бы на встроенной
# синтетике вместо настоящего движка. Явный COPY делает это невозможным.
COPY config/unimate-catalog.json /app/config/unimate-catalog.json

# Каталоги данных создаются ДО монтирования томов, чтобы Docker скопировал
# владельца app при первом подключении named volume.
RUN mkdir -p /app/data/unimate /app/data/unimate-assets /app/data/unimate-hf && chown -R app:app /app

ENV UNIMATE_ARTIFACTS_DIR=/app/data/unimate \
    UNIMATE_ASSETS_DIR=/app/data/unimate-assets \
    UNIMATE_HF_ROOT=/app/data/unimate-hf

USER app
WORKDIR /app

ARG SERVICE=unimateworker
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR

RUN printf '{"service":"%s","version":"%s","image_tag":"%s","commit":"%s","commit_full":"%s","commit_date":"%s","build_date":"%s","author":"%s","llama_commit":"","llama_date":"","rpc_proto":""}\n' "$SERVICE" "$VERSION" "$IMAGE_TAG" "$GIT_COMMIT" "$GIT_COMMIT_FULL" "$GIT_COMMIT_DATE" "$BUILD_DATE" "$BUILD_AUTHOR" > /app/identity.json && chmod 0644 /app/identity.json

LABEL org.opencontainers.image.title="Ollama Legion UniMate Worker"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${GIT_COMMIT_FULL}"
LABEL org.opencontainers.image.created="${BUILD_DATE}"
LABEL org.opencontainers.image.source="https://github.com/BarsSky/ollamalegion"
LABEL org.opencontainers.image.authors="${BUILD_AUTHOR}"
LABEL ru.ollamalegion.git.commit="${GIT_COMMIT}"
LABEL ru.ollamalegion.image.tag="${IMAGE_TAG}"

EXPOSE 18100
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/app/unimateworker", "--healthcheck"]

ENTRYPOINT ["/app/unimateworker"]
