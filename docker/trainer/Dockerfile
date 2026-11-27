# syntax=docker/dockerfile:1
# =============================================================================
# Trainer — костяк тренера (очередь прогонов, прогресс, отмена, артефакты).
# =============================================================================
# ЧТО СОБИРАЕТСЯ: Go-бинарник без cgo и БЕЗ torch. Это осознанно: костяк
# доказывает контракт и доступ из WebUI, не занимая GPU и не скачивая 10 ГБ
# весов. Настоящий образ тренера (python3 + torch cu12x + Unsloth) — фаза A1:
# он подключается как отдельный сервис/движок, а не переписывает этот.
#
# ПОЧЕМУ ТАК: если начать с torch-образа, то первый же прогон упрётся в сборку
# 8-12 ГБ и в «а есть ли GPU», хотя проверить надо совсем другое — что вкладка
# WebUI появляется при живом контейнере и что прогон можно отменить.
# =============================================================================
FROM golang:1.22-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY pkg ./pkg
COPY internal ./internal
COPY cmd ./cmd

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
      -o /out/trainer ./cmd/trainer

FROM alpine:3.20
RUN adduser -D -u 10001 app && apk add --no-cache ca-certificates

COPY --from=build /out/trainer /app/trainer

# Том прогонов: адаптеры, чекпоинты, логи. Для настоящего тренера сюда же
# ляжет кэш HF — на Windows bind-mount даёт 11-30 МиБ/с (gguf-reexport.ru.md §9),
# поэтому в compose это named volume, а не путь на хосте.
RUN mkdir -p /app/data/train && chown -R app:app /app
USER app
WORKDIR /app
EXPOSE 18097

ENTRYPOINT ["/app/trainer"]
