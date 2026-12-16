# syntax=docker/dockerfile:1
# =============================================================================
# unimate-engine - тяжёлый образ UniMate (torch CUDA 12.4 + bpy 4.0 + мост).
# =============================================================================
# ВНИМАНИЕ: образ ~8-10 ГБ, в full/all не входит: собирается явно профилем
# unimate-engine в docker-compose.stack.yml или отдельным проектом
# docker-compose.unimate.yml (--profile engine). Веса (CC BY-NC 4.0) монтируются
# томом; в образ их не кладём. Один чекпойнт ~0.77-1.19 ГБ плюс текст-энкодер
# flan-t5-base скачивается при первом запуске.
#
# СБОРКА (нужен доступ к GitHub/HuggingFace/PyPI и ~20 ГБ на диске):
#   docker build -t ollama-legion/unimate-engine:dev \
#       -f docker/unimate-engine/Dockerfile .
# ЗАПУСК: deployments/docker-compose.unimate.yml, профиль engine (см. README).
#
# Известные грабли (docs/features/unimate.ru.md §7):
#   - uv pip install зависает на колесе torch 2.5 ГБ; ставим локально/через pip;
#   - pip install Motion без --no-build-isolation падает из-за pkg_resources:
#     держим setuptools<81 и ставим requirements с --no-build-isolation;
#   - bpy 4.0.0 есть только в индексе Blender: --extra-index-url;
#   - imageio-ffmpeg обязателен, иначе визуализация результата падает.
# =============================================================================
ARG CUDA_BASE=nvidia/cuda:12.4.1-runtime-ubuntu22.04
FROM ${CUDA_BASE}

# R486: та же идентичность сборки, что у остальных сервисов стека. Движок не
# Go-бинарь, но /app/identity.json нужен check-image-tags и диагностике.
ARG SERVICE=unimate-engine
ARG VERSION
ARG IMAGE_TAG
ARG GIT_COMMIT
ARG GIT_COMMIT_FULL
ARG GIT_COMMIT_DATE
ARG BUILD_DATE
ARG BUILD_AUTHOR

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    UNIMATE_REPO_DIR=/opt/unimate \
    UNIMATE_RUNS_DIR=/weights \
    UNIMATE_PYTHON=python3 \
    PYTHONPATH=/opt/unimate

RUN apt-get update && apt-get install -y --no-install-recommends \
        python3 python3-pip python3-dev python3-venv \
        git git-lfs curl ca-certificates build-essential \
        libgl1 libglib2.0-0 libsm6 libxrender1 libxext6 libxi6 \
        libxkbcommon0 libdbus-1-3 libgomp1 \
    && rm -rf /var/lib/apt/lists/* \
    && ln -sf /usr/bin/python3 /usr/local/bin/python

ARG UNIMATE_REPO=https://github.com/Friedrich-M/UniMate.git
ARG UNIMATE_REV=main
RUN git clone --depth 1 --branch "${UNIMATE_REV}" "${UNIMATE_REPO}" /opt/unimate

COPY tools/unimate-bridge /opt/bridge

# Все пины (torch cu124, bpy, Motion/clip, transformers) - в одном файле,
# синхронизированном с requirements.txt UniMate. Индексы PyTorch/Blender
# объявлены внутри файла. --no-build-isolation обязателен (pkg_resources).
RUN python3 -m pip install --upgrade pip "setuptools<81" wheel \
    && python3 -m pip install --no-build-isolation \
        -r /opt/bridge/requirements-unimate.txt

# Контрактные проверки без GPU: fastapi не нужен, мост на stdlib; но проверим,
# что Python и его пакеты импортируются в образе (быстрый fail на сборке).
RUN python3 -c "import torch, bpy, numpy; print('torch', torch.__version__, 'bpy', bpy.app.version_string)"

WORKDIR /opt/unimate
RUN mkdir -p /app && printf '{"service":"%s","version":"%s","image_tag":"%s","commit":"%s","commit_full":"%s","commit_date":"%s","build_date":"%s","author":"%s"}\n' \
      "$SERVICE" "$VERSION" "$IMAGE_TAG" "$GIT_COMMIT" "$GIT_COMMIT_FULL" "$GIT_COMMIT_DATE" "$BUILD_DATE" "$BUILD_AUTHOR" \
      > /app/identity.json && chmod 0644 /app/identity.json
EXPOSE 18101

# Скрипт моста не пишет prompt в лог; stdout/stderr - только путь/код запроса.
ENTRYPOINT ["python3", "/opt/bridge/server.py", "--host", "0.0.0.0", "--port", "18101", "--repo-dir", "/opt/unimate"]
