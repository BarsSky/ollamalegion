#!/usr/bin/env python3
"""distill.py — R851: дистилляция учитель → ученик (движок `distill`).

ЗАЧЕМ. Ученик учится на РАСПРЕДЕЛЕНИИ вероятностей учителя, а не только на
правильных ответах: он перенимает «уверенность» и мягкие альтернативы. Это даёт
маленькой модели больше, чем обычный SFT на тех же данных, — но требует обоих
моделей в памяти одновременно, и это главная цена.

ДАННЫЕ: как у SFT (`messages`/`prompt`/`text`/`alpaca`/`sharegpt`).
Ученик — LoRA поверх `--base`, учитель — `--teacher` (каталог или HF repo id).

ЗАПУСК:
  python3 distill.py --dataset /app/datasets/sft-demo.jsonl --base Qwen/Qwen3.5-0.6B \
      --teacher Qwen/Qwen3.5-4B --out /app/data/train/job-x --steps 50 --temperature 2.0
  python3 distill.py --dataset ... --validate
"""

import argparse
import os
import sys

import _train_common as C


def parse_args():
    ap = argparse.ArgumentParser(description="Дистилляция: KL по логитам учителя")
    C.add_common_args(ap, dataset_help="датасет messages/prompt/text/alpaca/sharegpt")
    ap.add_argument("--teacher", required=False, default="", help="модель-учитель (каталог или HF id)")
    ap.add_argument("--temperature", type=float, default=2.0)
    ap.add_argument("--alpha", type=float, default=0.5, help="доля CE-лосса на жёсткие метки")
    ap.add_argument("--lora-r", type=int, default=16)
    ap.add_argument("--lora-alpha", type=int, default=32)
    return ap.parse_args()


def main():
    args = parse_args()
    allowed = [C.FORMAT_MESSAGES, C.FORMAT_PROMPT, C.FORMAT_TEXT, C.FORMAT_ALPACA, C.FORMAT_SHAREGPT]
    if args.validate:
        return C.validate_only("distill", args.dataset, allowed,
                               extra={"teacher": args.teacher, "temperature": args.temperature})
    rows, fmt = C.load_dataset(args.dataset, allowed)
    base = C.require_base(args)
    out_dir = C.require_out(args)
    if not args.teacher:
        C.die(2, "не задан --teacher (модель-учитель)")

    try:
        import torch
        import torch.nn.functional as F
        from peft import LoraConfig, get_peft_model
        from transformers import AutoModelForCausalLM
    except Exception as exc:  # noqa: BLE001
        C.die(2, "нет зависимостей дистилляции (torch/peft/transformers): %s" % exc)

    torch.manual_seed(args.seed)
    dtype, device = C.dtype_and_device()
    C.stage("load_student")
    try:
        student = AutoModelForCausalLM.from_pretrained(
            base, torch_dtype=dtype, low_cpu_mem_usage=True, trust_remote_code=True)
    except Exception as exc:  # noqa: BLE001
        C.die(2, "база ученика не загрузилась (%s): %s" % (base, exc))
    C.stage("load_teacher")
    try:
        teacher = AutoModelForCausalLM.from_pretrained(
            args.teacher, torch_dtype=dtype, low_cpu_mem_usage=True, trust_remote_code=True)
    except Exception as exc:  # noqa: BLE001
        C.die(2, "учитель не загрузился (%s): %s" % (args.teacher, exc))

    C.stage("prepare_lora")
    lora = LoraConfig(r=args.lora_r, lora_alpha=args.lora_alpha, lora_dropout=0.05,
                      bias="none", task_type="CAUSAL_LM")
    student = get_peft_model(student, lora).to(device)
    teacher = teacher.to(device)
    teacher.eval()
    for p in teacher.parameters():
        p.requires_grad_(False)
    tok = C.load_tokenizer(base)

    texts = []
    for rec in rows:
        text = C.to_text_row(rec)
        if text:
            texts.append(text[1])
    if not texts:
        C.die(2, "в датасете нет пригодных строк")

    summary = C.started_summary("distill", args, fmt, len(texts))
    summary.update({"teacher": args.teacher, "temperature": args.temperature, "alpha": args.alpha})
    C.write_run_json(out_dir, summary)

    opt = torch.optim.AdamW([p for p in student.parameters() if p.requires_grad], lr=args.lr)
    student.train()
    for step in range(1, args.steps + 1):
        text = texts[(step - 1) % len(texts)]
        enc = C.tokenize_pairs(tok, [text], args.seq, device)
        with torch.no_grad():
            teacher_logits = teacher(**enc).logits
        student_logits = student(**enc).logits
        # KL(student || teacher) по «мягким» меткам + CE на собственные токены.
        t = args.temperature
        log_p_student = F.log_softmax(student_logits / t, dim=-1)
        p_teacher = F.softmax(teacher_logits / t, dim=-1)
        kl = F.kl_div(log_p_student, p_teacher, reduction="batchmean") * (t * t)
        ce = F.cross_entropy(
            student_logits[:, :-1].reshape(-1, student_logits.shape[-1]),
            enc["input_ids"][:, 1:].reshape(-1),
            ignore_index=tok.pad_token_id or -100,
        )
        loss = (1 - args.alpha) * kl + args.alpha * ce
        loss.backward()
        opt.step()
        opt.zero_grad(set_to_none=True)
        C.print_progress(step, args.steps, float(loss.detach().cpu()), args.lr)

    C.stage("save")
    try:
        student.save_pretrained(out_dir)
    except Exception as exc:  # noqa: BLE001
        C.die(1, "не сохранить адаптер в %s: %s" % (out_dir, exc))
    summary = C.finish_summary(summary, extra={"files": sorted(os.listdir(out_dir))})
    C.write_run_json(out_dir, summary)
    C.log("готово: %s" % out_dir)
    return 0


if __name__ == "__main__":
    sys.exit(main())
