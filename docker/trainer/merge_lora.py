#!/usr/bin/env python3
"""merge_lora.py — R845: слияние LoRA-адаптера с базой (движок `merge-export`).

ЗАЧЕМ. Обученный адаптер инференсу не годится: воркер грузит веса базы (GGUF или
safetensors), а адаптер — это отдельные низкоранговые матрицы. Слияние
(`merge_and_unload`) превращает «база + адаптер» в обычные веса, то есть
замыкает цикл «обучили → запустили».

ПОЧЕМУ НЕ В САМОМ SFT. Слияние — не обучение: оно не делает шагов, ему не нужна
карта (грузим на CPU) и его можно повторять с разными dtype. Держать его в
train.py значило бы обещать «прогон», который на самом деле пост-обработка, и
путать в карточке задания две разные операции.

ЧЕСТНЫЕ ОГРАНИЧЕНИЯ.
  * База должна быть ТОЙ ЖЕ архитектуры и размера, что при обучении: иначе
    peft откажет «size mismatch», и это не лечится.
  * GGUF здесь не собирается: конвертер llama.cpp в образе тренера не лежит.
    На выходе — safetensors + config.json, которые воркер понимает напрямую (или
    которые можно сконвертировать отдельно).

ЗАПУСК:
  python3 merge_lora.py --adapter /app/data/train/job-x/adapter \
      --base /app/models/qwen35-4b --out /app/data/train/job-y/merged \
      [--dtype bfloat16] [--device cpu]

Код возврата: 0 — успех, 2 — неверные входы, 1 — ошибка слияния.
"""

import argparse
import json
import os
import sys
import time

MAX_SHARD_BYTES = 5 * 1024 * 1024 * 1024  # 5 ГиБ: один файл, а не шарды


def log(message):
    print(message, flush=True)


def die(code, message):
    sys.stderr.write(message.rstrip() + "\n")
    sys.exit(code)


def write_run_json(path, payload):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(payload, fh, ensure_ascii=False, indent=2)
    return path


def parse_args():
    ap = argparse.ArgumentParser(description="Слияние LoRA-адаптера с базой")
    ap.add_argument("--adapter", required=True, help="каталог адаптера (adapter_config.json + веса)")
    ap.add_argument("--base", required=True, help="каталог базы или HF repo id")
    ap.add_argument("--out", required=True, help="каталог результата (config.json + model.safetensors)")
    ap.add_argument("--dtype", default="bfloat16", choices=["bfloat16", "float16", "float32"])
    ap.add_argument("--device", default="cpu", help="cpu (по умолчанию) или cuda:0")
    ap.add_argument("--max-shard-bytes", type=int, default=MAX_SHARD_BYTES)
    # run.json — в КОРЕНЬ прогона, а не в каталог результата: по нему коллектор
    # артефактов и карточка задания понимают, что прогон состоялся. Каталог
    # результата (--out) вложен, и искать там run.json значило бы иметь два
    # разных соглашения у двух движков.
    ap.add_argument("--run-json", default="", help="куда писать run.json (по умолчанию рядом с --out)")
    return ap.parse_args()


def main():
    args = parse_args()
    out_dir = os.path.abspath(args.out)
    os.makedirs(out_dir, exist_ok=True)
    run_json_path = os.path.abspath(args.run_json) if args.run_json else os.path.join(os.path.dirname(out_dir), "run.json")

    # run.json пишется ДО тяжёлой работы: если слияние упадёт, карточка задания
    # всё равно покажет, с какими входами его запускали (иначе разбор ошибки
    # начинается с «а что там было на входе?»).
    started = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    run = {
        "engine": "merge-export",
        "adapter": os.path.abspath(args.adapter),
        "model": args.base,
        "out": out_dir,
        "out_name": os.path.basename(out_dir),
        "dtype": args.dtype,
        "device": args.device,
        "status": "started",
        "started_at": started,
    }
    write_run_json(run_json_path, run)

    if not os.path.isdir(args.adapter):
        die(2, "каталог адаптера не найден: %s" % args.adapter)
    config_path = os.path.join(args.adapter, "adapter_config.json")
    if not os.path.isfile(config_path):
        die(2, "в адаптере нет adapter_config.json: %s (это не LoRA-адаптер)" % args.adapter)

    try:
        import torch
        from peft import PeftModel
        from transformers import AutoModelForCausalLM, AutoTokenizer
    except Exception as exc:  # noqa: BLE001
        die(2, "нет зависимостей слияния (torch/peft/transformers): %s — образ trainer:torch" % exc)

    dtype = {"bfloat16": torch.bfloat16, "float16": torch.float16, "float32": torch.float32}[args.dtype]

    log("STAGE load_base")
    try:
        base = AutoModelForCausalLM.from_pretrained(args.base, torch_dtype=dtype, low_cpu_mem_usage=True)
    except Exception as exc:  # noqa: BLE001
        die(2, "база не загрузилась (%s): %s. Укажите каталог базы или HF repo id" % (args.base, exc))

    log("STAGE load_adapter")
    try:
        model = PeftModel.from_pretrained(base, args.adapter)
    except Exception as exc:  # noqa: BLE001
        die(1, "адаптер не совместим с базой: %s (нужна та же архитектура и размер)" % exc)

    log("STAGE merge")
    try:
        merged = model.merge_and_unload()
    except Exception as exc:  # noqa: BLE001
        die(1, "слияние не удалось: %s" % exc)

    if args.device != "cpu":
        merged = merged.to(args.device)

    log("STAGE save")
    try:
        merged.save_pretrained(out_dir, max_shard_size=args.max_shard_bytes, safe_serialization=True)
    except Exception as exc:  # noqa: BLE001
        die(1, "не сохранить результат в %s: %s" % (out_dir, exc))

    # Токенизатор кладём рядом: без него веса не загрузятся в воркер.
    try:
        tok = AutoTokenizer.from_pretrained(args.base)
        tok.save_pretrained(out_dir)
    except Exception as exc:  # noqa: BLE001
        sys.stderr.write("WARN: токенизатор не сохранён (%s): веса есть, для запуска его нужно доложить\n" % exc)

    files = sorted(
        name for name in os.listdir(out_dir)
        if name.endswith((".safetensors", ".json")) and name != "run.json"
    )
    run.update({
        "status": "completed",
        "finished_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "files": files,
    })
    write_run_json(run_json_path, run)
    log("PROGRESS step=1 total=1 loss=0 lr=0 tok_s=0")
    log("готово: %s (%d файлов)" % (out_dir, len(files)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
