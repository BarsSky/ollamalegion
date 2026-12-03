#!/usr/bin/env python3
"""classify.py — R851: классификационная голова (движок `classify`).

ЗАЧЕМ. Лёгкий supervised: поверх модели ставится голова на N меток. Дешевле
генерации и точнее её там, где ответ — одна из закрытых меток (тональность,
категория обращения, спам/не спам). Обратная сторона: набор меток фиксирован
датасетом, «новый класс» требует нового прогона.

ДАННЫЕ: `classified` — {"text": …, "label": …}; метки — `--labels a,b,c`
(по умолчанию собираются из данных по алфавиту).

ВЫХОД: config.json/model.safetensors (sequence classification) + tokenizer.

  python3 classify.py --dataset /app/datasets/labeled-demo.jsonl --base Qwen/Qwen3.5-0.6B \
      --out /app/data/train/job-x --steps 100 --labels negative,neutral,positive
  python3 classify.py --dataset ... --validate
"""

import argparse
import os
import sys

import _train_common as C


def parse_args():
    ap = argparse.ArgumentParser(description="Классификационная голова поверх модели")
    C.add_common_args(ap, dataset_help="датасет classified: text/label")
    ap.add_argument("--labels", default="", help="метки через запятую (по умолчанию — из данных)")
    return ap.parse_args()


def main():
    args = parse_args()
    allowed = [C.FORMAT_CLASSIFIED]
    if args.validate:
        labels = [x.strip() for x in args.labels.split(",") if x.strip()]
        return C.validate_only("classify", args.dataset, allowed, extra={"labels": labels})
    rows, fmt = C.load_dataset(args.dataset, allowed, min_rows=2)
    base = C.require_base(args)
    out_dir = C.require_out(args)

    labels = [x.strip() for x in args.labels.split(",") if x.strip()]
    if not labels:
        labels = sorted({str(r["label"]) for r in rows if r.get("label") is not None})
    if len(labels) < 2:
        C.die(2, "нужно минимум две метки, получено %d (%s)" % (len(labels), ",".join(labels)))
    label_to_id = {name: i for i, name in enumerate(labels)}
    for rec in rows:
        if str(rec.get("label")) not in label_to_id:
            C.die(2, "в датасете метка %r, которой нет в --labels (%s)"
                  % (rec.get("label"), ",".join(labels)))

    try:
        import torch
        from transformers import AutoModelForSequenceClassification
    except Exception as exc:  # noqa: BLE001
        C.die(2, "нет зависимостей классификации (torch/transformers): %s" % exc)

    torch.manual_seed(args.seed)
    dtype, device = C.dtype_and_device()
    C.stage("load_base")
    try:
        model = AutoModelForSequenceClassification.from_pretrained(
            base, num_labels=len(labels), torch_dtype=dtype,
            low_cpu_mem_usage=True, trust_remote_code=True)
    except Exception as exc:  # noqa: BLE001
        C.die(2, "база не загрузилась (%s): %s" % (base, exc))
    model.to(device)
    tok = C.load_tokenizer(base)

    summary = C.started_summary("classify", args, fmt, len(rows))
    summary["labels"] = labels
    C.write_run_json(out_dir, summary)

    opt = torch.optim.AdamW(model.parameters(), lr=args.lr)
    model.train()
    correct = 0
    for step in range(1, args.steps + 1):
        batch = [rows[(step - 1 + i) % len(rows)] for i in range(max(1, args.batch))]
        texts = [str(r["text"]) for r in batch]
        enc = C.tokenize_pairs(tok, texts, args.seq, device)
        targets = torch.tensor([label_to_id[str(r["label"])] for r in batch], device=device)
        out = model(**enc, labels=targets)
        loss = out.loss
        loss.backward()
        opt.step()
        opt.zero_grad(set_to_none=True)
        correct += int((out.logits.argmax(-1) == targets).sum().item())
        C.print_progress(step, args.steps, float(loss.detach().cpu()), args.lr)

    accuracy = correct / max(1, args.steps * max(1, args.batch))
    C.stage("save")
    try:
        model.save_pretrained(out_dir, safe_serialization=True)
        tok.save_pretrained(out_dir)
    except Exception as exc:  # noqa: BLE001
        C.die(1, "не сохранить модель в %s: %s" % (out_dir, exc))
    summary = C.finish_summary(summary, extra={"trainAccuracy": round(accuracy, 4),
                                              "files": sorted(os.listdir(out_dir))})
    C.write_run_json(out_dir, summary)
    C.log("готово: %s (accuracy по ходу прогона: %.3f)" % (out_dir, accuracy))
    return 0


if __name__ == "__main__":
    sys.exit(main())
