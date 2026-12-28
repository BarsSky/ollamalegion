#!/bin/sh
set -e

# === WebUI Docker Entrypoint ===
# 1. Генерирует nginx.conf из шаблона с envsubst
# 2. Генерирует js/modules/config.js с рантайм параметрами API
# 3. Запускает nginx

NGINX_TEMPLATE="/etc/nginx/conf.d/default.conf.template"
NGINX_CONF="/etc/nginx/conf.d/default.conf"

# Параметры по умолчанию
: "${NGINX_PORT:=80}"

# R391 (2026-11-02): LB_API_URL — ЕДИНЫЙ адрес балансера из compose.
#
# ЖИВОЙ ДЕФЕКТ. compose передавал контейнеру `LB_API_URL=http://loadbalancer:18081`,
# но НИКТО его не читал: entrypoint брал API_HOST/API_PORT (дефолт
# `loadbalancer:18081`). На «родном» compose это совпадало случайно; при переносе
# образа на другую машину и запуске `docker run` имени `loadbalancer` в сети нет,
# nginx проксировал в никуда — вход в WebUI «не воспринимал» ни новые имя, ни
# пароль (запрос логина просто не доходил до балансера).
#
# Теперь: если LB_API_URL задан и API_HOST не задан явно — берём host:port из него.
if [ -n "${LB_API_URL:-}" ] && [ -z "${API_HOST:-}" ]; then
    _api_url="${LB_API_URL#*://}"
    _api_url="${_api_url%%/*}"
    case "$_api_url" in
        *:*) API_HOST="${_api_url%%:*}"; API_PORT="${_api_url##*:}" ;;
        "")  : ;;
        *)   API_HOST="$_api_url" ;;
    esac
fi

: "${API_HOST:=loadbalancer}"
: "${API_PORT:=18081}"
: "${LB_PORT:=18080}"
: "${CPPWORKER_HOST:=cppworker-gpu}"
: "${CPPWORKER_PORT:=18092}"
# R709: ОПЦИОНАЛЬНЫЙ модуль ре-экспорта GGUF. Профиль compose `reexport` по
# умолчанию ВЫКЛЮЧЕН, поэтому контейнера с таким именем на стенде обычно нет —
# и это нормально: nginx резолвит upstream в момент запроса, а не на старте
# (см. location /api/reexport/ в webui/nginx.conf). Defaults обязательны: без них
# sed оставил бы в шаблоне литерал ${REEXPORT_HOST}, nginx счёл бы его неизвестной
# переменной и НЕ СТАРТОВАЛ — то есть отсутствие опционального модуля ломало бы
# панель. Значение совпадает с именем сервиса в docker-compose.stack.yml.
: "${REEXPORT_HOST:=gguf-reexport}"
: "${REEXPORT_PORT:=18095}"
# R1017: опциональный studio2dworker (профиль compose studio2d).
: "${STUDIO2D_HOST:=studio2dworker}"
: "${STUDIO2D_PORT:=18110}"
# === API_TOKEN fallback chain (Round 32 #7, 2026-08-10) ===
# Исторически compose files используют `API_TOKEN`, но некоторые операторы
# (и я сам при ручном docker run) задают `WEBUI_API_TOKEN` — оба варианта
# должны работать. Приоритет: API_TOKEN > WEBUI_API_TOKEN (для обратной
# совместимости с compose-файлами, которые уже передают API_TOKEN).
# Без этого fallback'а webui стартует с пустым токеном и все proxy-запросы
# (load/save/unload/config update) получают HTTP 401 от balancer'а, и
# пользователь видит "ошибка при сохранении настроек".
: "${API_TOKEN:=${WEBUI_API_TOKEN:=$LB_API_TOKEN:=$BALANCER_API_TOKEN:=}}"
: "${REFRESH_INTERVAL:=5000}"
: "${MAX_RECONNECT_ATTEMPTS:=10}"
: "${RECONNECT_INTERVAL_BASE:=3000}"
# === R232: ДЕМО-РЕЖИМ (только через env, без переключателя в UI) ===
#
# WEBUI_DEMO_MODE=1 → панель показывает синтетический сценарий (клиенты, очередь,
# распределение, донор RPC, AutoTune) и НЕ обращается к балансеру: все /api/
# запросы перехватываются в браузере, мутации запрещены (read-only). Нужен для
# показа/обучения без реального стенда; по умолчанию выключен.
case "$(printf '%s' "${WEBUI_DEMO_MODE:-0}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|on) DEMO_MODE=true ;;
    *) DEMO_MODE=false ;;
esac
# === Build info: ЗАПЕЧЕНО в образ (R486), env — только fallback ===
#
# ПОРЯДОК ИСТОЧНИКОВ:
#   1. /app/identity.json — манифест, записанный при СБОРКЕ образа (канонический
#      путь контракта, см. docker/webui/Dockerfile). Это факт образа: он не может
#      разойтись с тем, что реально собрано.
#   2. /usr/share/nginx/html/identity.json — тот же файл в корне статики (копия из
#      той же сборки): нужна, если /app в образе нет или файл там не читается.
#   3. VERSION / GIT_COMMIT / BUILD_DATE из env — только если файла НЕТ
#      (локальный запуск, отладка).
#
# ЗАЧЕМ ТАК. Раньше значения целиком приходили из env (deployments/.env →
# compose environment), и одно устаревшее значение давало образ, который
# «честно» сообщал ЧУЖОЙ коммит: живой случай — образ с 850923d7 при HEAD
# 8b246ffe. Имя переменной то же, что у Go-сервисов (pkg/version: IDENTITY_FILE).
IDENTITY_FILE="${IDENTITY_FILE:-/app/identity.json}"
IDENTITY_HTTP_COPY="/usr/share/nginx/html/identity.json"
if [ ! -f "$IDENTITY_FILE" ] && [ -f "$IDENTITY_HTTP_COPY" ]; then
    IDENTITY_FILE="$IDENTITY_HTTP_COPY"
fi
IDENTITY_SOURCE="env"

# json_str <ключ> — строковое поле из однострочного JSON БЕЗ jq/python:
# в nginx:alpine их нет, а `grep -o '"commit":"[^"]*"'` не отличает `commit`
# от `commit_full`/`commit_date` (подстрока). sed с якорем на `"ключ":`
# различает их; пробелы вокруг ':' допускаются — файл могут переформатировать.
json_str() {
    sed -n 's/.*"'"$1"'"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$IDENTITY_FILE" | head -n 1
}

# VERSION: git tag (v0.5.0, v0.4.12, ...) или "dev" для локальных сборок
# GIT_COMMIT: короткий SHA (abc1234) или "unknown"
# BUILD_DATE: ISO 8601 timestamp или "unknown"
if [ -f "$IDENTITY_FILE" ]; then
    _id_version="$(json_str version)"
    _id_commit="$(json_str commit)"
    _id_build_date="$(json_str build_date)"
    if [ -n "$_id_version" ]; then VERSION="$_id_version"; fi
    if [ -n "$_id_commit" ]; then GIT_COMMIT="$_id_commit"; fi
    if [ -n "$_id_build_date" ]; then BUILD_DATE="$_id_build_date"; fi
    IDENTITY_SOURCE="$IDENTITY_FILE"
fi
# Ключи в config.js не меняются (их читают webui/index.html и
# webui/js/modules/diagnostics.js): VERSION / GIT_COMMIT / BUILD_DATE.
: "${VERSION:=dev}"
: "${GIT_COMMIT:=unknown}"
: "${BUILD_DATE:=unknown}"

# R1226: if a shared identity volume is mounted (the stack mounts it at
# /identity), publish the baked manifest byte-for-byte for the balancer's
# services.webui diagnostics. Standalone runs without the mount keep working.
if [ -f "$IDENTITY_FILE" ] && [ -d /identity ]; then
    if cp "$IDENTITY_FILE" /identity/identity.json 2>/dev/null; then
        chmod 0644 /identity/identity.json 2>/dev/null || true
        echo "[entrypoint] shared identity: /identity/identity.json"
    fi
fi

# 1. Генерация nginx.conf из шаблона (подстановка ${VAR} — см. ниже).
#
# R67a (2026-09-23): вместо envsubst используем busybox sed.
#
# Почему: envsubst входит в пакет gettext, которого нет в nginx:alpine, и
# Dockerfile ставил его через `apk add --no-cache gettext` — то есть СБОРКА
# образа требовала сети. На машинах без интернета сборка падала, и WebUI нельзя
# было пересобрать/развернуть (стили и иконки при этом уже лежат в образе:
# css/, js/, img/, webfonts/ копируются из репозитория и внешних CDN не
# используют — см. scripts/check_webui_assets.py). Теперь образ собирается без
# единого сетевого запроса (нужен только заранее загруженный базовый образ).
#
# Подставляем РОВНО те же 6 переменных, что раньше перечислялись в envsubst:
# остальные ${...} в шаблоне (если появятся, например $host nginx) не трогаем.
echo "[entrypoint] Generating nginx config..."
export NGINX_PORT API_HOST API_PORT LB_PORT CPPWORKER_HOST CPPWORKER_PORT
# R709: ре-экспорт GGUF — переменные тоже подставляются (список sed ниже обязан
# совпадать с числом ${...} в шаблоне; это проверяет
# webui/tests/reexport-nginx-proxy-r709.test.js).
#
# R743: API_TOKEN подставляется ТОЖЕ — им nginx закрывает изменяющие запросы к
# модулю ре-экспорта (location /api/reexport/). Токен попадает в nginx.conf
# внутри контейнера, а не в отданную браузеру страницу (R222 сохраняется).
export REEXPORT_HOST REEXPORT_PORT API_TOKEN STUDIO2D_HOST STUDIO2D_PORT

# Экранирование значений для sed (значение может содержать & | \).
escape_sed_repl() {
    printf '%s' "$1" | sed -e 's/[&|\\]/\\&/g'
}

sed \
    -e "s|\${NGINX_PORT}|$(escape_sed_repl "$NGINX_PORT")|g" \
    -e "s|\${API_HOST}|$(escape_sed_repl "$API_HOST")|g" \
    -e "s|\${API_PORT}|$(escape_sed_repl "$API_PORT")|g" \
    -e "s|\${LB_PORT}|$(escape_sed_repl "$LB_PORT")|g" \
    -e "s|\${CPPWORKER_HOST}|$(escape_sed_repl "$CPPWORKER_HOST")|g" \
    -e "s|\${CPPWORKER_PORT}|$(escape_sed_repl "$CPPWORKER_PORT")|g" \
    -e "s|\${REEXPORT_HOST}|$(escape_sed_repl "$REEXPORT_HOST")|g" \
    -e "s|\${REEXPORT_PORT}|$(escape_sed_repl "$REEXPORT_PORT")|g" \
    -e "s|\${STUDIO2D_HOST}|$(escape_sed_repl "$STUDIO2D_HOST")|g" \
    -e "s|\${STUDIO2D_PORT}|$(escape_sed_repl "$STUDIO2D_PORT")|g" \
    -e "s|\${API_TOKEN}|$(escape_sed_repl "$API_TOKEN")|g" \
    < "$NGINX_TEMPLATE" > "$NGINX_CONF"

# 2. Генерация config.js для рантайм параметров
CONFIG_JS="/usr/share/nginx/html/js/modules/config.js"

cat > "$CONFIG_JS" <<EOF
/**
 * Runtime WebUI config — generated by entrypoint.sh
 */
window.WEBUI_CONFIG = window.WEBUI_CONFIG || {};
Object.assign(window.WEBUI_CONFIG, {
    // API endpoint (relative или абсолютный URL)
    API_BASE: '',
    // WebSocket endpoint
    WS_URL: null,
    // R222: API-токен в страницу БОЛЬШЕ НЕ ВШИВАЕТСЯ.
    //
    // Почему: с R201/R202 у балансера есть сессии, роли и CSRF, но пока токен
    // лежал в config.js, каждый, кто открыл панель, действовал как администратор
    // в обход входа — роль viewer ничего не ограничивала. Теперь браузер ходит
    // только сессией (cookie ol_session + X-CSRF-Token). Аварийный вход по токену
    // остался, но токен вводит сам оператор на экране входа (хранится в
    // sessionStorage вкладки, а не в отданной странице).
    API_TOKEN: '',
    // cppworker URL (через nginx proxy)
    CPPWORKER_URL: '/api/worker',
    // Интервал обновления данных (мс)
    REFRESH_INTERVAL: ${REFRESH_INTERVAL},
    // WebSocket reconnect
    MAX_RECONNECT_ATTEMPTS: ${MAX_RECONNECT_ATTEMPTS},
    RECONNECT_INTERVAL_BASE: ${RECONNECT_INTERVAL_BASE},
    // R232: демо-режим (включается ТОЛЬКО env WEBUI_DEMO_MODE=1 на контейнере).
    DEMO_MODE: ${DEMO_MODE},
    // === Build info (из Docker --build-arg VERSION=...) ===
    // Показывается в sidebar footer + page footer через JS init.
    VERSION: '${VERSION}',
    GIT_COMMIT: '${GIT_COMMIT}',
    BUILD_DATE: '${BUILD_DATE}'
});

// R222: аварийный API-токен вводит сам оператор, значение живёт в sessionStorage
// вкладки. Читаем его ЗДЕСЬ, а не только в auth.js: с R232 страница подключает
// config.js ПЕРЕД auth.js, поэтому Object.assign выше мог бы обнулить
// WEBUI_CONFIG.API_TOKEN до того, как auth.js его выставит, а модули
// (gguf-api.js и др.) читают WEBUI_CONFIG.API_TOKEN на своей загрузке.
try {
  var olBgToken = sessionStorage.getItem('ol_break_glass_token');
  if (olBgToken) { window.WEBUI_CONFIG.API_TOKEN = olBgToken; }
} catch (e) { /* приватный режим: работаем без токена */ }
EOF

echo "[entrypoint] Config generated:"
echo "  NGINX_PORT=$NGINX_PORT"
echo "  API_HOST=$API_HOST"
echo "  API_PORT=$API_PORT"
echo "  CPPWORKER_HOST=$CPPWORKER_HOST"
echo "  CPPWORKER_PORT=$CPPWORKER_PORT"
echo "  API_TOKEN=(не вшивается; вход по токену — на экране входа, R222)"
echo "  REFRESH_INTERVAL=$REFRESH_INTERVAL"
echo "  DEMO_MODE=$DEMO_MODE (WEBUI_DEMO_MODE=${WEBUI_DEMO_MODE:-0})"
# R486: откуда взялись версия/коммит — видно сразу, без docker inspect.
echo "  IDENTITY=$IDENTITY_SOURCE"
echo "  VERSION=$VERSION"
echo "  GIT_COMMIT=$GIT_COMMIT"
echo "  BUILD_DATE=$BUILD_DATE"

# === Sanity check: предупредить если API_TOKEN пустой ===
# Без токена все proxy-запросы к balancer'у возвращают HTTP 401
# (см. Round 32 #7). Запуск webui с пустым токеном — типичный
# операционный баг, лучше показать warning сразу в логах контейнера.
if [ -z "$API_TOKEN" ]; then
    echo ""
    echo "============================================================"
    echo "  WARNING: API_TOKEN is EMPTY"
    echo "  Все запросы к balancer'у (load/save/unload/config update)"
    echo "  будут возвращать HTTP 401 'invalid or missing API token'."
    echo "  Передай -e API_TOKEN=<value> при docker run или установи"
    echo "  в .env / compose. Entrypoint также принимает WEBUI_API_TOKEN"
    echo "  и BALANCER_API_TOKEN как fallback."
    echo "============================================================"
fi

# === R66d (2026-09-23): проверка, что токен ПРИНИМАЕТСЯ балансером ===
#
# Зачем: токен задаётся в compose (`environment:`) из `deployments/.env`, а
# значения-дубликаты лежали в `.env.bundled-with-agent` (env_file). `environment:`
# переопределяет env_file, поэтому смена токена НЕ в том файле давала молчаливый
# рассинхрон: WebUI шлёт один токен, балансер ждёт другой — и любое действие в UI
# (загрузка модели, сохранение настроек, профили) падало с
#   HTTP 401 {"error":"Unauthorized: valid API token required"}.
# Проба ниже делает проблему видимой сразу в логах контейнера.
#
# ВАЖНО (проверено в контейнере nginx:alpine): wget здесь — BusyBox, у него НЕТ
# длинных флагов GNU: `--server-response` и `--timeout` дают usage-ошибку. Нужны
# короткие `-S` (показать заголовки) и `-T SEC` (таймаут). Заголовки идут в
# stderr, поэтому 2>&1. В ответе BusyBox две строки содержат "HTTP/", вторая —
# диагностика `wget: server returned error: HTTP/1.1 401 ...`; чтобы взять код из
# заголовка, а не из текста ошибки, сравниваем именно первое поле ($1 ~ /^HTTP/).
# Без этой проверки разбор давал "server" вместо "401" и 401 не распознавался.
# R391 (2026-11-02): ВСЕГДА проверяем, что балансер вообще виден.
#
# WebUI — только прокси и статика: учётные данные (логин/пароль) живут в
# БАЛАНСЕРЕ (LB_ADMIN_USER/LB_ADMIN_PASSWORD → /app/data/users.json на томе
# ol-balancer-data), а не в этом контейнере. Если адрес недоступен, вход
# невозможен ни с каким паролем — и раньше это выяснялось только по «немому»
# экрану входа.
if command -v wget >/dev/null 2>&1; then
    ping_code=$(wget -S -O /dev/null -T 5 "http://${API_HOST}:${API_PORT}/api/v1/ping" 2>&1 \
        | awk '$1 ~ /^HTTP\//{c=$2} END{print c}')
    case "$ping_code" in
        200)
            echo "[entrypoint] balancer reachable at http://${API_HOST}:${API_PORT} (auth and API go there)"
            ;;
        "")
            echo ""
            echo "============================================================"
            echo "  WARNING: WebUI не видит балансер http://${API_HOST}:${API_PORT}"
            echo "  WebUI — только статика и прокси: вход, пароль и все /api"
            echo "  обслуживает БАЛАНСЕР. Причина обычно одна из двух:"
            echo "    1) контейнер запущен вне compose-сети, а имя"
            echo "       'loadbalancer' в ней не резолвится;"
            echo "    2) балансер не запущен / другой порт."
            echo "  Решение: -e LB_API_URL=http://<host-балансера>:18081"
            echo "  (или -e API_HOST=<host> -e API_PORT=18081)."
            echo "  Учётка администратора задаётся НА БАЛАНСЕРЕ:"
            echo "    -e LB_ADMIN_USER=... -e LB_ADMIN_PASSWORD=..."
            echo "  (в этом контейнере они не читаются)."
            echo "============================================================"
            ;;
        *)
            echo "[entrypoint] balancer probe: HTTP $ping_code at http://${API_HOST}:${API_PORT}"
            ;;
    esac
fi

if [ -n "$API_TOKEN" ]; then
    probe_host="${API_HOST:-loadbalancer}"
    probe_port="${API_PORT:-18081}"
    if command -v wget >/dev/null 2>&1; then
        probe_code=$(wget -S -O /dev/null -T 5 \
            --header "X-API-Token: $API_TOKEN" \
            "http://${probe_host}:${probe_port}/api/v1/backends" 2>&1 \
            | awk '$1 ~ /^HTTP\//{c=$2} END{print c}')
        case "$probe_code" in
            200)
                echo "[entrypoint] API token check: OK (balancer accepts API_TOKEN)"
                ;;
            401)
                echo ""
                echo "============================================================"
                echo "  ERROR: balancer rejected API_TOKEN (HTTP 401)"
                echo "  WebUI будет получать 401 на всех действиях:"
                echo "  загрузка/выгрузка модели, настройки, профили, GGUF."
                echo "  Причина: рассинхрон токена. Единый источник —"
                echo "  deployments/.env (переменная CPPWORKER_API_TOKEN);"
                echo "  она подставляется в environment: всех сервисов."
                echo "  Значение в deployments/.env.bundled-with-agent НЕ влияет"
                echo "  (environment: переопределяет env_file) — там токен"
                echo "  закомментирован, второго источника быть не должно."
                echo "  После правки: docker compose up -d --force-recreate"
                echo "============================================================"
                ;;
            "")
                echo "[entrypoint] API token check: balancer unreachable at http://${probe_host}:${probe_port} (пропускаю)"
                ;;
            *)
                echo "[entrypoint] API token check: неожиданный ответ $probe_code от балансера"
                ;;
        esac
    fi
fi

# 3. Запуск nginx (передаём аргументы CMD)
exec "$@"
