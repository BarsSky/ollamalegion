# syntax=docker/dockerfile:1
# =============================================================================
# studio2dworker — серверное хранилище проектов и очередь экспорта 2D-студии
# =============================================================================
# Go-бинарник без cgo и без движков: проекты .studio2d.json и zip-пакеты
# лежат на named volume /app/data, imageworker не затрагивается.
# R1015–R1017 (2026-12-20): отдельный модульный сервис, не тип бэкенда.
ARG GO_BASE=golang:1.22-alpine
ARG ALPINE_BASE=alpine:3.20

FROM ${GO_BASE} AS build
ARG SERVICE=studio2dworker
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
        (echo "FATAL: GIT_COMMIT not supplied (build arg) — identity must be baked, see scripts/build-identity.ps1" >&2; exit 1)
RUN test -n "$GIT_COMMIT_FULL" && test "$GIT_COMMIT_FULL" != "unknown" || \
        (echo "FATAL: GIT_COMMIT_FULL not supplied (build arg) — identity must be baked" >&2; exit 1)
RUN test -n "$BUILD_DATE" && test "$BUILD_DATE" != "unknown" || \
        (echo "FATAL: BUILD_DATE not supplied (build arg) — identity must be baked" >&2; exit 1)

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-w -s \
      -X ollama-loadbalancer/pkg/version.Service=${SERVICE} \
      -X ollama-loadbalancer/pkg/version.Version=${VERSION} \
      -X ollama-loadbalancer/pkg/version.ImageTag=${IMAGE_TAG} \
      -X ollama-loadbalancer/pkg/version.Commit=${GIT_COMMIT} \
      -X ollama-loadbalancer/pkg/version.CommitFull=${GIT_COMMIT_FULL} \
      -X ollama-loadbalancer/pkg/version.CommitDate=${GIT_COMMIT_DATE} \
      -X ollama-loadbalancer/pkg/version.BuildDate=${BUILD_DATE} \
      -X ollama-loadbalancer/pkg/version.Author=${BUILD_AUTHOR}" \
      -o /out/studio2dworker ./cmd/studio2dworker

FROM ${ALPINE_BASE}
RUN adduser -D -u 10001 app && apk add --no-cache ca-certificates
COPY --from=build /out/studio2dworker /app/studio2dworker
RUN mkdir -p /app/data && chown -R app:app /app
ENV STUDIO2D_DATA_DIR=/app/data
USER app
WORKDIR /app

ARG SERVICE=studio2dworker
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR
RUN printf '{"service":"%s","version":"%s","image_tag":"%s","commit":"%s","commit_full":"%s","commit_date":"%s","build_date":"%s","author":"%s","llama_commit":"","llama_date":"","rpc_proto":""}\n' "$SERVICE" "$VERSION" "$IMAGE_TAG" "$GIT_COMMIT" "$GIT_COMMIT_FULL" "$GIT_COMMIT_DATE" "$BUILD_DATE" "$BUILD_AUTHOR" > /app/identity.json && chmod 0644 /app/identity.json

LABEL org.opencontainers.image.title="Ollama Legion Studio 2D Worker"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${GIT_COMMIT_FULL}"
LABEL org.opencontainers.image.created="${BUILD_DATE}"
LABEL org.opencontainers.image.source="https://github.com/BarsSky/ollamalegion"
LABEL ru.ollamalegion.git.commit="${GIT_COMMIT}"
LABEL ru.ollamalegion.image.tag="${IMAGE_TAG}"

EXPOSE 18110
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/app/studio2dworker", "-healthcheck"]
ENTRYPOINT ["/app/studio2dworker"]
