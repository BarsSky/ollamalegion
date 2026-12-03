#!/usr/bin/env python3
"""dpo.py — R851: DPO (движок `dpo`).

ЗАЧЕМ. Выравнивание без RL-инфраструктуры: модель учится предпочитать выбранный
ответ отвергнутому, а «опорная» (reference) модель не даёт уйти далеко от базы.
Формула DPO считается на лог-вероятностях двух ответов: отдельного reward-модели
и PPO здесь нет — это и есть весь смысл метода.

ДАННЫЕ: `preference` — {"prompt": …, "chosen": …, "rejected": …}.
Опорная модель — копия базы (frozen), обучается LoRA-адаптер.

ЗАПУСК:
  python3 dpo.py --dataset /app/datasets/pref-demo.jsonl --base Qwen/Qwen3.5-4B \
      --out /app/data/train/job-x --steps 50 --beta 0.1
  python3 dpo.py --dataset ... --validate   # проверка формата preference
"""

import argparse
import os
import sys

import _train_common as C


def parse_args():
    ap = argparse.ArgumentParser(description="DPO: предпочтения (chosen/rejected)")
    C.add_common_args(ap, dataset_help="датасет preference: prompt/chosen/rejected")
    ap.add_argument("--beta", type=float, default=0.1, help="сила привязки к опорной модели")
    ap.add_argument("--lora-r", type=int, default=16)
    ap.add_argument("--lora-alpha", type=int, default=32)
    return ap.parse_args()


def sequence_logprob(model, tok, prompt, answer, seq, device):
    """Сумма лог-вероятностей answer при данном prompt."""
    import torch
    prompt_ids = tok(prompt, return_tensors="pt", truncation=True, max_length=max(1, seq // 2)).input_ids
    full = tok(prompt + answer, return_tensors="pt", truncation=True, max_length=seq)
    input_ids = full.input_ids.to(device)
    labels = input_ids.clone()
    labels[:, : prompt_ids.shape[1]] = -100
    with torch.no_grad() if not model.training else torch.enable_grad():
        out = model(input_ids=input_ids, labels=labels)
    # loss — среднее по токенам; сумма = loss * число предсказанных токенов.
    pred = int((labels[:, 1:] != -100).sum().item())
    return -out.loss * max(1, pred)


def main():
    args = parse_args()
    allowed = [C.FORMAT_PREFERENCE]
    if args.validate:
        return C.validate_only("dpo", args.dataset, allowed, extra={"beta": args.beta})
    rows, fmt = C.load_dataset(args.dataset, allowed)
    base = C.require_base(args)
    out_dir = C.require_out(args)

    try:
        import torch
        from peft import LoraConfig, get_peft_model
        from transformers import AutoModelForCausalLM
    except Exception as exc:  # noqa: BLE001
        C.die(2, "нет зависимостей DPO (torch/peft/transformers): %s" % exc)

    torch.manual_seed(args.seed)
    dtype, device = C.dtype_and_device()
    C.stage("load_base")
    try:
        policy = AutoModelForCausalLM.from_pretrained(
            base, torch_dtype=dtype, low_cpu_mem_usage=True, trust_remote_code=True)
        ref = AutoModelForCausalLM.from_pretrained(
            base, torch_dtype=dtype, low_cpu_mem_usage=True, trust_remote_code=True)
    except Exception as exc:  # noqa: BLE001
        C.die(2, "база не загрузилась (%s): %s" % (base, exc))

    C.stage("prepare_lora")
    lora = LoraConfig(r=args.lora_r, lora_alpha=args.lora_alpha, lora_dropout=0.05,
                      bias="none", task_type="CAUSAL_LM")
    policy = get_peft_model(policy, lora).to(device)
    ref = ref.to(device)
    ref.eval()
    for p in ref.parameters():
        p.requires_grad_(False)
    tok = C.load_tokenizer(base)

    summary = C.started_summary("dpo", args, fmt, len(rows))
    summary["beta"] = args.beta
    C.write_run_json(out_dir, summary)

    opt = torch.optim.AdamW([p for p in policy.parameters() if p.requires_grad], lr=args.lr)
    policy.train()
    for step in range(1, args.steps + 1):
        rec = rows[(step - 1) % len(rows)]
        prompt, chosen, rejected = rec["prompt"], rec["chosen"], rec["rejected"]
        logp_c = sequence_logprob(policy, tok, prompt, chosen, args.seq, device)
        logp_r = sequence_logprob(policy, tok, prompt, rejected, args.seq, device)
        with torch.no_grad():
            ref_c = sequence_logprob(ref, tok, prompt, chosen, args.seq, device)
            ref_r = sequence_logprob(ref, tok, prompt, rejected, args.seq, device)
        margin = (logp_c - logp_r) - (ref_c - ref_r)
        loss = -torch.nn.functional.logsigmoid(args.beta * margin)
        loss.backward()
        opt.step()
        opt.zero_grad(set_to_none=True)
        C.print_progress(step, args.steps, float(loss.detach().cpu()), args.lr)

    C.stage("save")
    try:
        policy.save_pretrained(out_dir)
    except Exception as exc:  # noqa: BLE001
        C.die(1, "не сохранить адаптер в %s: %s" % (out_dir, exc))
    summary = C.finish_summary(summary, extra={"files": sorted(os.listdir(out_dir))})
    C.write_run_json(out_dir, summary)
    C.log("готово: %s" % out_dir)
    return 0


if __name__ == "__main__":
    sys.exit(main())
