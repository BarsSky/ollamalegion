# unimate-bridge

HTTP-мост `unimate-engine`: принимает запросы `unimateworker` по протоколу
`http_json` и запускает UniMate (Python/torch/CUDA/bpy) подпроцессами.

- `POST /preprocess` — `python -m data_process.rig_preprocess run ...` (синхронно;
  если `cond.npy` уже есть, повторяет с `--overwrite`; `annotation`/`faceR`/
  `faceL`/`noReview` пробрасываются);
- `POST /generate` — `unimate.inference.sample` → для каждого motion
  `data_process.mesh_animation.animate_motion`; результат раскладывается в
  `outputDir` именами `<assetName>-<slug>[-repN].glb/.fbx/.png`;
- `POST /cancel` — убивает подпроцесс задания (отмена также приходит закрытием
  соединения);
- `POST /load|/unload` — 501 `lifecycle_unsupported` (мост грузит чекпойнт на
  каждый прогон и не держит модель в VRAM);
- `GET /health` — 200, если каталоги репозитория и весов доступны.

## Запуск

Обычно через `docker/unimate-engine/Dockerfile` и
`deployments/docker-compose.unimate.yml` (профиль `engine`). Вручную:

```bash
python tools/unimate-bridge/server.py --port 18101 --token secret \
    --repo-dir /opt/unimate --runs-dir /weights/Linzhan/UniMate/main
```

`--runs-dir` — каталог, в котором лежат папки чекпойнтов
(`<model>/config.json`, `dataset_stats.npy`, `checkpoints/*.pt`). В compose это
`/weights/Linzhan/UniMate/main` (раскладка hfpull).

## Веса

`install_weights.py` скачивает выбранные чекпойнты через `huggingface_hub` в
раскладку hfpull и пишет `hf-manifest.json` (по нему воркер проверяет
готовность). В образе движка:

```bash
python3 /bridge/install_weights.py --root /weights --models unimate_uniml3d_f60_v3
```

или с хоста: `scripts/setup_unimate_engine.ps1` / `.sh`.

## Окружение

`requirements-unimate.txt` — пины, синхронизированные с `requirements.txt`
UniMate (Python 3.10, torch 2.5.1+cu124, bpy 4.0.0, transformers 5.16.1).
Ставится с `--no-build-isolation` и `setuptools<81` (Motion legacy setup.py).

## Границы

Промпт не печатается в лог и вырезается из хвостов ошибок (`***`). Файлы в
`assetDir`/`outputDir` должны быть видны по тем же путям в воркере и движке:
в compose оба монтируют общий том `/app/data`. Если движок на другой машине,
нужен общий том с одинаковыми путями (или отдельный env для assetDir, в этом
срезе не делался).
