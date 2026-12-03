#!/usr/bin/env python3
"""pretrain.py — R851: продолжение предобучения / CPT (движок `pretrain`).

ЗАЧЕМ. CPT учит модель ПРОДОЛЖАТЬ сырой текст, а не отвечать в диалоге. Так
добавляют домен (документы, код, предметную область), не ломая инструкции: после
CPT модель знает больше слов и связей, но не «переучивается» на стиль ответов.

ВАЖНО ЧЕСТНО: здесь CPT делается LoRA-адаптером (r=64), а не полным весом —
полный CPT 4B требует десятков ГБ VRAM и часов, и обещать его на одной карте
было бы враньём. LoRA-CPT добавляет домен заметно дешевле и остаётся снимаемым.

ДАННЫЕ: `text` — одна строка текста на пример.
  python3 pretrain.py --dataset /app/datasets/text-demo.jsonl --base Qwen/Qwen3.5-0.6B \
      --out /app/data/train/job-x --steps 100 --seq 1024
  python3 pretrain.py --dataset ... --validate
"""

import argparse
import os
import sys

import _train_common as C


def parse_args():
    ap = argparse.ArgumentParser(description="CPT: продолжение предобучения на сыром тексте")
    C.add_common_args(ap, dataset_help="датасет text: одна строка текста на пример")
    ap.add_argument("--lora-r", type=int, default=64)
    ap.add_argument("--lora-alpha", type=int, default=128)
    return ap.parse_args()


def main():
    args = parse_args()
    allowed = [C.FORMAT_TEXT]
    if args.validate:
        return C.validate_only("pretrain", args.dataset, allowed)
    rows, fmt = C.load_dataset(args.dataset, allowed)
    base = C.require_base(args)
    out_dir = C.require_out(args)

    try:
        import torch
        from peft import LoraConfig, get_peft_model
        from transformers import AutoModelForCausalLM
    except Exception as exc:  # noqa: BLE001
        C.die(2, "нет зависимостей CPT (torch/peft/transformers): %s" % exc)

    torch.manual_seed(args.seed)
    dtype, device = C.dtype_and_device()
    C.stage("load_base")
    try:
        model = AutoModelForCausalLM.from_pretrained(
            base, torch_dtype=dtype, low_cpu_mem_usage=True, trust_remote_code=True)
    except Exception as exc:  # noqa: BLE001
        C.die(2, "база не загрузилась (%s): %s" % (base, exc))

    C.stage("prepare_lora")
    lora = LoraConfig(r=args.lora_r, lora_alpha=args.lora_alpha, lora_dropout=0.0,
                      bias="none", task_type="CAUSAL_LM")
    model = get_peft_model(model, lora).to(device)
    tok = C.load_tokenizer(base)

    texts = [rec["text"] for rec in rows if isinstance(rec.get("text"), str) and rec["text"].strip()]
    if not texts:
        C.die(2, "в датасете нет текстовых строк")

    summary = C.started_summary("pretrain", args, fmt, len(texts))
    summary["mode"] = "cpt-lora"
    C.write_run_json(out_dir, summary)

    opt = torch.optim.AdamW([p for p in model.parameters() if p.requires_grad], lr=args.lr)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=max(1, args.steps))
    model.train()
    for step in range(1, args.steps + 1):
        text = texts[(step - 1) % len(texts)]
        enc = C.tokenize_pairs(tok, [text], args.seq, device)
        enc["labels"] = enc["input_ids"]
        loss = model(**enc).loss
        loss.backward()
        opt.step()
        sched.step()
        opt.zero_grad(set_to_none=True)
        C.print_progress(step, args.steps, float(loss.detach().cpu()), sched.get_last_lr()[0])

    C.stage("save")
    try:
        model.save_pretrained(out_dir)
    except Exception as exc:  # noqa: BLE001
        C.die(1, "не сохранить адаптер в %s: %s" % (out_dir, exc))
    summary = C.finish_summary(summary, extra={"files": sorted(os.listdir(out_dir))})
    C.write_run_json(out_dir, summary)
    C.log("готово: %s" % out_dir)
    return 0


if __name__ == "__main__":
    sys.exit(main())
