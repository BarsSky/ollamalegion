#!/usr/bin/env python3
"""embed.py — R851: эмбеддинги (движок `embed`).

ЗАЧЕМ. Контрастивное обучение: модель учится класть близкие по смыслу тексты
рядом, а разные — далеко. Это поиск, кластеризация и дедупликация, а не
генерация: выход — вектор, и оценивать его надо recall@k, а не глазами.

ДАННЫЕ: `pairs` — {"anchor": …, "positive": …, "negative": …?}. Без negative
используется in-batch негатив (другие positive того же батча).

ВЫХОД: mean-pooling модель + config.json/model.safetensors (как у
sentence-transformers), tokenizer рядом.

  python3 embed.py --dataset /app/datasets/pairs-demo.jsonl --base Qwen/Qwen3.5-0.6B \
      --out /app/data/train/job-x --steps 100
  python3 embed.py --dataset ... --validate
"""

import argparse
import os
import sys

import _train_common as C


def parse_args():
    ap = argparse.ArgumentParser(description="Контрастивные эмбеддинги (пары)")
    C.add_common_args(ap, dataset_help="датасет pairs: anchor/positive[/negative]")
    ap.add_argument("--temperature", type=float, default=0.05, help="температура InfoNCE")
    return ap.parse_args()


def mean_pool(last_hidden, attention_mask):
    import torch
    mask = attention_mask.unsqueeze(-1).to(last_hidden.dtype)
    return (last_hidden * mask).sum(1) / mask.sum(1).clamp(min=1e-6)


def encode(model, tok, texts, seq, device):
    import torch.nn.functional as F
    enc = C.tokenize_pairs(tok, texts, seq, device)
    out = model(**enc)
    vec = mean_pool(out.last_hidden_state, enc["attention_mask"])
    return F.normalize(vec, p=2, dim=-1)


def main():
    args = parse_args()
    allowed = [C.FORMAT_PAIRS]
    if args.validate:
        return C.validate_only("embed", args.dataset, allowed, extra={"temperature": args.temperature})
    rows, fmt = C.load_dataset(args.dataset, allowed)
    base = C.require_base(args)
    out_dir = C.require_out(args)

    try:
        import torch
        import torch.nn.functional as F
        from transformers import AutoModel
    except Exception as exc:  # noqa: BLE001
        C.die(2, "нет зависимостей эмбеддингов (torch/transformers): %s" % exc)

    torch.manual_seed(args.seed)
    dtype, device = C.dtype_and_device()
    C.stage("load_base")
    try:
        model = AutoModel.from_pretrained(
            base, torch_dtype=dtype, low_cpu_mem_usage=True, trust_remote_code=True)
    except Exception as exc:  # noqa: BLE001
        C.die(2, "база не загрузилась (%s): %s" % (base, exc))
    model.to(device)
    tok = C.load_tokenizer(base)

    summary = C.started_summary("embed", args, fmt, len(rows))
    summary["temperature"] = args.temperature
    C.write_run_json(out_dir, summary)

    opt = torch.optim.AdamW(model.parameters(), lr=args.lr)
    model.train()
    for step in range(1, args.steps + 1):
        batch = [rows[(step - 1 + i) % len(rows)] for i in range(max(2, args.batch))]
        anchors = [r["anchor"] for r in batch]
        positives = [r["positive"] for r in batch]
        a = encode(model, tok, anchors, args.seq, device)
        p = encode(model, tok, positives, args.seq, device)
        # In-batch негативы: чужие positive в батче — негатив для данного anchor.
        logits = (a @ p.T) / args.temperature
        labels = torch.arange(len(batch), device=device)
        loss = F.cross_entropy(logits, labels)
        loss.backward()
        opt.step()
        opt.zero_grad(set_to_none=True)
        C.print_progress(step, args.steps, float(loss.detach().cpu()), args.lr)

    C.stage("save")
    try:
        model.save_pretrained(out_dir, safe_serialization=True)
        tok.save_pretrained(out_dir)
    except Exception as exc:  # noqa: BLE001
        C.die(1, "не сохранить модель в %s: %s" % (out_dir, exc))
    summary = C.finish_summary(summary, extra={"files": sorted(os.listdir(out_dir))})
    C.write_run_json(out_dir, summary)
    C.log("готово: %s" % out_dir)
    return 0


if __name__ == "__main__":
    sys.exit(main())
