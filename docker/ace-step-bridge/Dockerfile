# syntax=docker/dockerfile:1
# =============================================================================
# ACE-Step bridge — перевод нашего протокола (http_json) в REST API ACE-Step 1.5.
# =============================================================================
# ЧТО ЭТО. Крошечный python-сервис (stdlib, без torch и CUDA): принимает
# /generate в формате медиа-воркера, зовёт /release_task → /query_result →
# /v1/audio у настоящего ACE-Step и кладёт файл в каталог задания. Подробности и
# таблица перевода — tools/ace-step-bridge/bridge.py и
# docs/features/media-engines.ru.md.
#
# ПОЧЕМУ НЕ В ОБРАЗЕ ДВИЖКА. Настоящий ACE-Step — это torch + 6–10 ГБ весов
# (свой образ, своя машина/карта). Мост не считает музыку и потому собирается за
# секунды: его можно пересобрать и перезапустить, не трогая движок, и проверить
# весь путь без GPU (scripts/media-engines-ace-step-e2e-smoke.ps1).
#
# UID ВАЖЕН. uid 10001 совпадает с mediaworker: оба пишут в один том артефактов,
# и разными uid они бы «не видели» файлов друг друга (мост кладёт файл в каталог
# задания, воркер его читает).
# =============================================================================
FROM python:3.12-slim

ENV PYTHONUNBUFFERED=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1

WORKDIR /app

COPY tools/ace-step-bridge/bridge.py /app/bridge.py

# Каталог артефактов монтируется томом (см. docker-compose.ace-step.yml).
RUN useradd -u 10001 -M -s /usr/sbin/nologin bridge \
    && mkdir -p /app/data/media \
    && chown -R bridge:bridge /app

USER bridge

# Мост не должен зависеть от секретов для собственного healthcheck: /health
# проверяет АПСТРИМ и отвечает 503, если тот недоступен — «мост жив, движка нет»
# это состояние, которое оператор обязан видеть.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD python3 -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:18098/health', timeout=3).status == 200 else 1)"

EXPOSE 18098

ENTRYPOINT ["python3", "/app/bridge.py"]
