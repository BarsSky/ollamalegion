#!/usr/bin/env bash
# setup_unimate_engine.sh - скачать веса UniMate в том hfpull для unimate-engine.
#
# См. docs/features/unimate.ru.md §8. Нужен собранный образ unimate-engine.
#   docker build -t ollama-legion/unimate-engine:dev -f docker/unimate-engine/Dockerfile .
#   scripts/setup_unimate_engine.sh unimate_uniml3d_f60_v3
set -euo pipefail
IMAGE="${UNIMATE_ENGINE_IMAGE:-ollama-legion/unimate-engine:dev}"
VOLUME="${UNIMATE_WEIGHTS_VOLUME:-ol-unimate-weights}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [ "$#" -eq 0 ]; then
  MODELS=(unimate_uniml3d_f60_v3)
else
  MODELS=("$@")
fi
docker_args=(run --rm -v "${VOLUME}:/weights" -v "${ROOT}/tools/unimate-bridge:/bridge:ro")
if [ -n "${HF_TOKEN:-}" ]; then docker_args+=(-e "HF_TOKEN=${HF_TOKEN}"); fi
docker "${docker_args[@]}" "$IMAGE" python3 /bridge/install_weights.py --root /weights --models "${MODELS[@]}"
echo "Готово. Проверьте веса: docker run --rm -v ${VOLUME}:/weights alpine ls /weights/Linzhan/UniMate/main"
