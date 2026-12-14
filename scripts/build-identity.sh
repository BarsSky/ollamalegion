#!/usr/bin/env sh
# build-identity.sh — R788 (2026-11-27): идентичность сборки для Linux/macOS.
#
# ЗАЧЕМ. Docker-файлы требуют build-args GIT_COMMIT / GIT_COMMIT_FULL / BUILD_DATE
# (страж R486): без них образ «успешно» собирается и врёт про себя — сообщает
# unknown. На Windows эти значения вычислял scripts/build-identity.ps1, а на
# Linux/macOS не было ничего, поэтому чистая сборка
#   docker compose -f docker-compose.stack.yml --profile full --profile worker up -d
# падала на страже:
#   FATAL: GIT_COMMIT not supplied (build arg) — identity must be baked
#
# ЧТО ДЕЛАЕТ. Считает ту же идентичность, что PowerShell-скрипт, и умеет три вещи:
#
#   1) напечатать export-строки (по умолчанию):
#        eval "$(./scripts/build-identity.sh)"
#        docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d
#   2) записать значения в deployments/.env (--write) — тогда обычный
#      `docker compose up -d` подхватит их сам (compose читает .env);
#   3) напечатать флаги docker build (--build-args) для ручной сборки.
#
# ПРИОРИТЕТ: уже заданные в окружении GIT_COMMIT/GIT_COMMIT_FULL/BUILD_DATE не
# перетираются — скрипт дополняет только отсутствующие. Это позволяет CI
# подставлять свои значения и не зависеть от git в контейнере сборки.
#
# Без git (архив исходников) значения = dev: сборка возможна, но образ честно
# помечен как dev-сборка, а не как выпуск.
set -eu

REPO_ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
ENV_FILE="$REPO_ROOT/deployments/.env"
MODE="export"

for arg in "$@"; do
    case "$arg" in
        --write) MODE="write" ;;
        --build-args) MODE="build-args" ;;
        -h|--help)
            cat <<'USAGE'
Usage: scripts/build-identity.sh [--write | --build-args]

  (без флагов)  напечатать export-строки: eval "$(scripts/build-identity.sh)"
  --write       записать идентичность в deployments/.env (блок R788)
  --build-args  напечатать флаги --build-arg K=V для docker build
USAGE
            exit 0
            ;;
        *)
            echo "неизвестный аргумент: $arg" >&2
            exit 2
            ;;
    esac
done

git_value() {
    # $1 — набор аргументов git; пусто, если git недоступен
    if ! command -v git >/dev/null 2>&1; then
        return 0
    fi
    git -C "$REPO_ROOT" "$@" 2>/dev/null | tr -d '\r' || true
}

GIT_COMMIT=${GIT_COMMIT:-$(git_value rev-parse --short HEAD)}
GIT_COMMIT_FULL=${GIT_COMMIT_FULL:-$(git_value rev-parse HEAD)}
GIT_COMMIT_DATE=${GIT_COMMIT_DATE:-$(git_value log -1 --format=%cI)}
BUILD_DATE=${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
if [ -z "${BUILD_AUTHOR:-}" ]; then
    BUILD_AUTHOR=$(git_value config user.name)
    [ -n "$BUILD_AUTHOR" ] || BUILD_AUTHOR=${USER:-unknown}
fi

# Пустые значения заменяем на dev: страж Dockerfile отвергает пустоту, а «dev» —
# честная пометка локальной сборки (не выпуск).
GIT_COMMIT=${GIT_COMMIT:-dev}
GIT_COMMIT_FULL=${GIT_COMMIT_FULL:-dev}
GIT_COMMIT_DATE=${GIT_COMMIT_DATE:-}
BUILD_DATE=${BUILD_DATE:-dev-build}
BUILD_AUTHOR=${BUILD_AUTHOR:-unknown}

write_env_block() {
    marker_begin='# >>> build-identity (R788) >>>'
    marker_end='# <<< build-identity (R788) <<<'
    block="$marker_begin
GIT_COMMIT=$GIT_COMMIT
GIT_COMMIT_FULL=$GIT_COMMIT_FULL
GIT_COMMIT_DATE=$GIT_COMMIT_DATE
BUILD_DATE=$BUILD_DATE
BUILD_AUTHOR=$BUILD_AUTHOR
$marker_end"
    mkdir -p "$(dirname -- "$ENV_FILE")"
    if [ ! -f "$ENV_FILE" ]; then
        : > "$ENV_FILE"
    fi
    # Вырезаем прошлый блок (если был) и дописываем новый. awk выбран, чтобы не
    # зависеть от GNU-sed: на macOS sed -i требует аргумент.
    awk -v begin="$marker_begin" -v end="$marker_end" '
        $0 == begin {skip=1; next}
        $0 == end {skip=0; next}
        !skip {print}
    ' "$ENV_FILE" > "$ENV_FILE.tmp"
    printf '%s\n' "$block" >> "$ENV_FILE.tmp"
    mv "$ENV_FILE.tmp" "$ENV_FILE"
}

case "$MODE" in
    export)
        printf 'export GIT_COMMIT=%s\n' "$GIT_COMMIT"
        printf 'export GIT_COMMIT_FULL=%s\n' "$GIT_COMMIT_FULL"
        printf 'export GIT_COMMIT_DATE=%s\n' "$GIT_COMMIT_DATE"
        printf 'export BUILD_DATE=%s\n' "$BUILD_DATE"
        printf 'export BUILD_AUTHOR=%s\n' "$BUILD_AUTHOR"
        ;;
    build-args)
        printf -- '--build-arg GIT_COMMIT=%s\n' "$GIT_COMMIT"
        printf -- '--build-arg GIT_COMMIT_FULL=%s\n' "$GIT_COMMIT_FULL"
        printf -- '--build-arg GIT_COMMIT_DATE=%s\n' "$GIT_COMMIT_DATE"
        printf -- '--build-arg BUILD_DATE=%s\n' "$BUILD_DATE"
        printf -- '--build-arg BUILD_AUTHOR=%s\n' "$BUILD_AUTHOR"
        ;;
    write)
        write_env_block
        echo "идентичность записана в $ENV_FILE (GIT_COMMIT=$GIT_COMMIT, BUILD_DATE=$BUILD_DATE)"
        ;;
esac
