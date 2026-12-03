#!/usr/bin/env python3
"""sft_full.py — R851: полный fine-tune (движок `sft-full`).

ЗАЧЕМ ОТДЕЛЬНЫЙ СКРИПТ, А НЕ ФЛАГ QLORA. Полный fine-tune отличается не
настройкой, а тем, что обновляются ВСЕ веса: нет 4-bit квантования, нет LoRA-
адаптера, чекпоинт весит как база, а VRAM нужна в 3-4 раза больше. Это другой
режим работы и другая цена ошибки — держать его флагом в QLoRA значило бы
однажды запустить «полный» прогон на 8 ГБ и ждать OOM.

ЗАПУСК:
  python3 sft_full.py --dataset /app/datasets/sft-demo.jsonl \
      --base Qwen/Qwen3.5-4B --out /app/data/train/job-x \
      --steps 50 --seq 512 --lr 1e-5 --batch 1

  python3 sft_full.py --dataset ... --validate   # проверка данных без CUDA
"""

import argparse
import os
import sys

import _train_common as C


def parse_args():
    ap = argparse.ArgumentParser(description="SFT полным fine-tune (все веса)")
    C.add_common_args(ap, dataset_help="датасет messages/prompt/text/alpaca/sharegpt")
    return ap.parse_args()


def main():
    args = parse_args()
    allowed = [C.FORMAT_MESSAGES, C.FORMAT_PROMPT, C.FORMAT_TEXT, C.FORMAT_ALPACA, C.FORMAT_SHAREGPT]
    if args.validate:
        return C.validate_only("sft-full", args.dataset, allowed)
    rows, fmt = C.load_dataset(args.dataset, allowed)
    base = C.require_base(args)
    out_dir = C.require_out(args)

    try:
        import torch
        from transformers import AutoModelForCausalLM
    except Exception as exc:  # noqa: BLE001
        C.die(2, "нет зависимостей полного fine-tune (torch/transformers): %s" % exc)

    torch.manual_seed(args.seed)
    dtype, device = C.dtype_and_device()
    C.stage("load_base")
    try:
        model = AutoModelForCausalLM.from_pretrained(
            base, torch_dtype=dtype, low_cpu_mem_usage=True, trust_remote_code=True)
    except Exception as exc:  # noqa: BLE001
        C.die(2, "база не загрузилась (%s): %s" % (base, exc))
    model.to(device)
    tok = C.load_tokenizer(base)

    texts = []
    for rec in rows:
        text = C.to_text_row(rec)
        if text:
            texts.append(text[1])
    if not texts:
        C.die(2, "в датасете нет пригодных строк")

    summary = C.started_summary("sft-full", args, fmt, len(texts))
    summary["full_finetune"] = True
    C.write_run_json(out_dir, summary)

    opt = torch.optim.AdamW(model.parameters(), lr=args.lr)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=max(1, args.steps))
    model.train()
    cursor = 0
    for step in range(1, args.steps + 1):
        batch_texts = [texts[(cursor + i) % len(texts)] for i in range(args.batch)]
        cursor = (cursor + args.batch) % len(texts)
        enc = C.tokenize_pairs(tok, batch_texts, args.seq, device)
        enc["labels"] = enc["input_ids"]
        out = model(**enc)
        loss = out.loss
        loss.backward()
        opt.step()
        sched.step()
        opt.zero_grad(set_to_none=True)
        C.print_progress(step, args.steps, float(loss.detach().cpu()), sched.get_last_lr()[0])
        if args.save_every and step % args.save_every == 0:
            C.stage("checkpoint")
            model.save_pretrained(out_dir, safe_serialization=True)

    C.stage("save")
    try:
        model.save_pretrained(out_dir, safe_serialization=True)
        tok.save_pretrained(out_dir)
    except Exception as exc:  # noqa: BLE001
        C.die(1, "не сохранить веса в %s: %s" % (out_dir, exc))

    summary = C.finish_summary(summary, extra={"files": sorted(os.listdir(out_dir))})
    C.write_run_json(out_dir, summary)
    C.log("готово: %s" % out_dir)
    return 0


if __name__ == "__main__":
    sys.exit(main())
