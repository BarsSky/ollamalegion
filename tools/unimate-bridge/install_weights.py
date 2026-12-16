#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""install_weights.py - скачать чекпойнты UniMate в раскладку hfpull.

ЗАЧЕМ. unimateworker пускает задание только если веса модели есть на томе по
манифесту hfpull (`internal/hfpull`, та же раскладка, что у media):
    <root>/<owner>/<name>/<revision>/hf-manifest.json
    <root>/<owner>/<name>/<revision>/<model>/config.json
    ...
Этот скрипт качает ВЫБРАННЫЕ чекпойнты (не весь репозиторий: десять .pt по
0.8-1.2 ГБ не нужны) и пишет hf-manifest.json последним, атомарно - как Pull в
hfpull, чтобы прерванная загрузка не выглядела установленной.

Запуск (нужен huggingface_hub; он есть в образе unimate-engine):
    python install_weights.py --root /weights --models unimate_uniml3d_f60_v3
или в контейнере:
    docker run --rm -v ol-unimate-weights:/weights \\
        -v "$PWD/tools/unimate-bridge:/bridge:ro" ollama-legion/unimate-engine:dev \\
        python3 /bridge/install_weights.py --root /weights --models unimate_uniml3d_f60_v3
"""
import argparse
import json
import os
import sys
import time

# Проверенный выбор чекпойнта на модель (docs/features/unimate.ru.md, §2 плана).
DEFAULT_FILES = {
    "unimate_uniml3d_f60_v3": [
        "unimate_uniml3d_f60_v3/config.json",
        "unimate_uniml3d_f60_v3/dataset_stats.npy",
        "unimate_uniml3d_f60_v3/checkpoints/checkpoint_step_150000.pt",
    ],
    "unimate_mixamo_f60_v2": [
        "unimate_mixamo_f60_v2/config.json",
        "unimate_mixamo_f60_v2/dataset_stats.npy",
        "unimate_mixamo_f60_v2/checkpoints/checkpoint_step_120000.pt",
    ],
    "unimate_truebones_f60_v2": [
        "unimate_truebones_f60_v2/config.json",
        "unimate_truebones_f60_v2/dataset_stats.npy",
        "unimate_truebones_f60_v2/checkpoints/checkpoint_step_80000.pt",
    ],
}
ALLOW_EXTRA = {
    "unimate_uniml3d_f60_v3": ["unimate_uniml3d_f60_v3/checkpoints/checkpoint_step_150000.pt"],
    "unimate_mixamo_f60_v2": ["unimate_mixamo_f60_v2/checkpoints/checkpoint_step_120000.pt"],
    "unimate_truebones_f60_v2": ["unimate_truebones_f60_v2/checkpoints/checkpoint_step_80000.pt"],
}


def write_manifest(root, repo, revision, token=None, endpoint=None):
    files = []
    total = 0
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = [d for d in dirnames if d != ".cache"]
        for fn in filenames:
            if fn == "hf-manifest.json" or fn.endswith(".part"):
                continue
            full = os.path.join(dirpath, fn)
            rel = os.path.relpath(full, root).replace(os.sep, "/")
            size = os.path.getsize(full)
            files.append({"path": rel, "size": size})
            total += size
    files.sort(key=lambda x: x["path"])
    manifest = {
        "version": 1,
        "repo": repo,
        "revision": revision,
        "totalBytes": total,
        "installedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "files": files,
    }
    if endpoint:
        manifest["endpoint"] = endpoint
    tmp = os.path.join(root, "hf-manifest.json.tmp")
    with open(tmp, "w", encoding="utf-8") as fh:
        json.dump(manifest, fh, ensure_ascii=False, indent=2)
    os.replace(tmp, os.path.join(root, "hf-manifest.json"))
    return manifest


def main():
    ap = argparse.ArgumentParser(description="Download UniMate checkpoints into hfpull layout")
    ap.add_argument("--root", default="/weights", help="hfpull root (same as UNIMATE_HF_ROOT)")
    ap.add_argument("--repo", default="Linzhan/UniMate")
    ap.add_argument("--revision", default="main")
    ap.add_argument("--models", nargs="+", default=["unimate_uniml3d_f60_v3"])
    ap.add_argument("--token", default=os.environ.get("HF_TOKEN", ""))
    ap.add_argument("--endpoint", default=os.environ.get("HF_ENDPOINT", ""))
    args = ap.parse_args()
    try:
        from huggingface_hub import snapshot_download
    except ImportError:
        print("нужен huggingface_hub (он есть в образе unimate-engine)", file=sys.stderr)
        return 2
    unknown = [m for m in args.models if m not in DEFAULT_FILES]
    if unknown:
        print("неизвестные модели: " + ", ".join(unknown), file=sys.stderr)
        return 2
    owner, name = args.repo.split("/", 1)
    dest = os.path.join(args.root, owner, name, args.revision)
    os.makedirs(dest, exist_ok=True)
    patterns = []
    for m in args.models:
        patterns.extend(DEFAULT_FILES[m])
    if args.endpoint:
        os.environ["HF_ENDPOINT"] = args.endpoint
    print("downloading %s@%s -> %s" % (args.repo, args.revision, dest))
    snapshot_download(
        repo_id=args.repo,
        revision=args.revision,
        local_dir=dest,
        allow_patterns=patterns,
        token=args.token or None,
    )
    manifest = write_manifest(dest, args.repo, args.revision, args.token, args.endpoint or None)
    print("installed %d files, %.2f GB; manifest: %s"
          % (len(manifest["files"]), manifest["totalBytes"] / (1024 ** 3),
             os.path.join(dest, "hf-manifest.json")))
    return 0


if __name__ == "__main__":
    sys.exit(main())
