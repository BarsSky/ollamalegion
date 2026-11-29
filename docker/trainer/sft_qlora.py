#!/usr/bin/env python3
# sft_qlora.py — настоящий QLoRA-SFT прогон внутри torch-образа тренера.
#
# ЧЕМ ЭТО НЕ ЯВЛЯЕТСЯ. Это не «обучение модели проекта»: набор демонстрационный
# (40 коротких пар из собственной документации проекта), шагов — сколько скажет
# оператор. Цель прогона — доказать и измерить: адаптер получает градиенты,
# оптимизатор делает шаг, веса сохраняются, байты едут через тот же контракт
# /api/train, а пик VRAM совпадает с тем, что мы мерили смоуком (QLoRA 4B,
# seq 512 ≈ 6.5 ГиБ alloc / 7.3 ГиБ reserved на RTX 3070 8 ГБ).
#
# КОНТРАКТ С Go-БИНАРЁМ (internal/trainrun):
#   stdin  — нет;
#   stdout — ТОЛЬКО числа и стадии, формат стабилен:
#              STAGE loading
#              PROGRESS step=3/50 loss=1.2345 lr=0.000200 tok_s=812.5
#              STAGE saving
#            Никакого текста примеров: stdout попадает в карточку задания, а
#            данные обучения в карточку и логи попадать не должны (R761).
#   stderr — предупреждения библиотек (уходят в train.log);
#   файлы  — <out>/run.json, <out>/adapter_model.safetensors,
#            <out>/adapter_config.json (последние два — копии из <out>/adapter).
#
# КОДЫ ВЫХОДА: 0 — успех; 2 — плохой датасет/аргументы; 3 — нет CUDA;
# 1 — прочие ошибки (в stderr — причина).
#
# ЗАПУСК (обычно запускает бинарь, вручную — для отладки):
#   python3 sft_qlora.py --dataset /app/datasets/sft-demo.jsonl \
#     --base /app/models/qwen35-4b-bnb4 --out /app/data/train/job-x \
#     --steps 50 --seq 512 --lr 2e-4 --batch 1 --seed 42

import argparse
import json
import os
import shutil
import sys
import time
from datetime import datetime, timezone


def parse_args():
    ap = argparse.ArgumentParser(description="QLoRA SFT run (trainer adapter)")
    ap.add_argument("--dataset", required=True, help="JSONL: messages[] либо prompt/response")
    ap.add_argument("--base", required=True, help="каталог 4-bit чекпойнта или HF repo id")
    ap.add_argument("--out", required=True, help="каталог прогона (run.json, адаптер)")
    ap.add_argument("--steps", type=int, default=50)
    ap.add_argument("--seq", type=int, default=512)
    ap.add_argument("--lr", type=float, default=2e-4)
    ap.add_argument("--batch", type=int, default=1)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--lora-r", type=int, default=16)
    ap.add_argument("--lora-alpha", type=int, default=32)
    ap.add_argument("--warmup-ratio", type=float, default=0.03)
    # R803: как часто сохранять адаптер ПОСРЕДИ прогона (0 = только на финише,
    # прежнее поведение). Живой случай: прогон v4 шёл 139 минут и умер на шаге
    # 7141 из 7592 (94%) вместе с зависанием машины — адаптера не осталось,
    # потому что save_pretrained вызывался только после цикла. С чекпоинтом та
    # же авария стоила бы ≤ N шагов, а не двух с половиной часов.
    ap.add_argument("--save-every", type=int, default=500)
    # R806: продолжение с чекпоинта. Живой случай: прогон v4 умер на 94% (шаг
    # 7141/7592) вместе с зависанием машины. Тогда адаптера не было вовсе; теперь
    # чекпоинт есть, но БЕЗ этих аргументов его можно только слить в базу, а не
    # продолжить расписание. --start-step задаёт глобальный шаг (LR-косинус
    # считается от него), --resume-adapter — каталог адаптера предыдущего прогона.
    ap.add_argument("--resume-adapter", default="")
    ap.add_argument("--start-step", type=int, default=0)
    return ap.parse_args()


def save_adapter(model, out_dir, step):
    """Сохранить адаптер в <out>/adapter, не оставляя половины файла.

    Пишем в adapter.tmp и подменяем каталог: если машина/контейнер умрёт во
    время записи, предыдущий целый чекпоинт останется на месте (проверка
    `adapter_config.json` в merge_generic.py его увидит).
    """
    final = os.path.join(out_dir, "adapter")
    tmp = final + ".tmp"
    shutil.rmtree(tmp, ignore_errors=True)
    model.save_pretrained(tmp)
    shutil.rmtree(final, ignore_errors=True)
    os.replace(tmp, final)
    for name in ("adapter_model.safetensors", "adapter_config.json"):
        src = os.path.join(final, name)
        if os.path.isfile(src):
            shutil.copy2(src, os.path.join(out_dir, name))
    try:
        with open(os.path.join(out_dir, "checkpoint.json"), "w", encoding="utf-8") as f:
            json.dump({"step": step, "saved_at": datetime.now(timezone.utc).isoformat()}, f)
    except OSError:
        pass
    return final


def die(code, message):
    sys.stderr.write("ERROR %s\n" % message)
    sys.stderr.flush()
    raise SystemExit(code)


# --- данные ----------------------------------------------------------------

def load_samples(path):
    """JSONL → список (prompt_messages, assistant_text).

    Два формата, оба встречаются в реальных наборах:
      {"messages":[{"role":"user","content":"…"},{"role":"assistant","content":"…"}]}
      {"prompt":"…","response":"…"}
    Ответ считается последним сообщением ассистента: обучение на нём, а не на
    всём диалоге (иначе модель училась бы пересказывать вопрос).
    """
    samples = []
    with open(path, "r", encoding="utf-8") as fh:
        for lineno, raw in enumerate(fh, 1):
            raw = raw.strip()
            if not raw:
                continue
            try:
                obj = json.loads(raw)
            except json.JSONDecodeError as exc:
                die(2, "датасет %s: строка %d — не JSON (%s)" % (path, lineno, exc))
            if isinstance(obj.get("messages"), list) and obj["messages"]:
                messages = [
                    {"role": str(m.get("role", "user")), "content": str(m.get("content", ""))}
                    for m in obj["messages"]
                ]
                if messages[-1]["role"] != "assistant":
                    die(2, "датасет %s: строка %d — последнее сообщение не assistant" % (path, lineno))
                samples.append((messages[:-1], messages[-1]["content"]))
            elif "prompt" in obj and "response" in obj:
                samples.append(([{"role": "user", "content": str(obj["prompt"])}], str(obj["response"])))
            else:
                die(2, "датасет %s: строка %d — нужен messages[] или prompt/response" % (path, lineno))
    if not samples:
        die(2, "датасет %s пуст" % path)
    return samples


def encode_sample(tok, prompt_msgs, answer, seq):
    """(input_ids, attention, labels) фиксированной длины seq.

    Длина фиксирована намеренно: на 8 ГБ форма активаций должна быть
    предсказуемой, а не зависеть от длины случайного примера.
    """
    import torch

    def render(messages, generation_prompt):
        if hasattr(tok, "apply_chat_template") and tok.chat_template:
            return tok.apply_chat_template(messages, tokenize=False, add_generation_prompt=generation_prompt)
        text = "".join("%s: %s\n" % (m["role"], m["content"]) for m in messages)
        return text + ("assistant: " if generation_prompt else "")

    prompt_text = render(prompt_msgs, True)
    full_text = render(prompt_msgs + [{"role": "assistant", "content": answer}], False)

    prompt_ids = tok(prompt_text, add_special_tokens=False)["input_ids"]
    full = tok(full_text, add_special_tokens=False, max_length=seq, truncation=True)["input_ids"]
    if not full:
        die(2, "пример не токенизируется (пустой после шаблона)")
    labels = list(full)
    keep = min(len(prompt_ids), len(full))
    for i in range(keep):
        labels[i] = -100

    pad_id = tok.pad_token_id if tok.pad_token_id is not None else tok.eos_token_id
    pad = seq - len(full)
    input_ids = full + [pad_id] * pad
    attention = [1] * len(full) + [0] * pad
    labels = labels + [-100] * pad
    return torch.tensor([input_ids]), torch.tensor([attention]), torch.tensor([labels])


# --- обучение --------------------------------------------------------------

def build_model(base, lora_r, lora_alpha, resume_adapter=""):
    import torch
    from transformers import AutoModelForCausalLM, AutoTokenizer, BitsAndBytesConfig

    tokenizer = AutoTokenizer.from_pretrained(base, trust_remote_code=True)
    if tokenizer.pad_token is None:
        tokenizer.pad_token = tokenizer.eos_token

    with open(os.path.join(base, "config.json"), "r", encoding="utf-8") as fh:
        cfg_raw = json.load(fh) if os.path.isfile(os.path.join(base, "config.json")) else {}
    # ВАЖНО: если чекпойнт уже квантован (bnb-4bit), родной quantization_config
    # НЕ снимаем — без него forward падает «inner dim does not match». Для
    # bf16-чекпойнтов квантуем на лету.
    if cfg_raw.get("quantization_config"):
        model = AutoModelForCausalLM.from_pretrained(
            base, device_map={"": 0}, dtype=torch.bfloat16, trust_remote_code=True,
        )
    else:
        quant = BitsAndBytesConfig(
            load_in_4bit=True,
            bnb_4bit_quant_type="nf4",
            bnb_4bit_compute_dtype=torch.bfloat16,
            bnb_4bit_use_double_quant=True,
        )
        model = AutoModelForCausalLM.from_pretrained(
            base, device_map={"": 0}, quantization_config=quant, trust_remote_code=True,
        )

    from peft import LoraConfig, get_peft_model, prepare_model_for_kbit_training

    model = prepare_model_for_kbit_training(model, use_gradient_checkpointing=True)
    model.gradient_checkpointing_enable()
    lora = LoraConfig(
        r=lora_r,
        lora_alpha=lora_alpha,
        lora_dropout=0.0,
        bias="none",
        task_type="CAUSAL_LM",
        target_modules="all-linear",
    )
    model = get_peft_model(model, lora)
    if resume_adapter:
        # R806: продолжаем с адаптера предыдущего прогона. is_trainable=True —
        # обязательно: по умолчанию PeftModel читает адаптер «только на чтение»,
        # и тогда opt не увидит ни одного обучаемого параметра.
        if not os.path.isfile(os.path.join(resume_adapter, "adapter_config.json")):
            die(2, "resume: в %s нет adapter_config.json" % resume_adapter)
        try:
            from peft import PeftModel

            model = PeftModel.from_pretrained(model, resume_adapter, is_trainable=True)
        except Exception as exc:  # noqa: BLE001 — текст ошибки важнее типа
            die(1, "resume: адаптер %s не загрузился: %s" % (resume_adapter, exc))
    trainable = sum(p.numel() for p in model.parameters() if p.requires_grad)
    total = sum(p.numel() for p in model.parameters())
    return tokenizer, model, trainable, total


def cuda_mem_gib():
    import torch

    return (
        torch.cuda.max_memory_allocated() / 1024 ** 3,
        torch.cuda.max_memory_reserved() / 1024 ** 3,
    )


def rss_gb():
    try:
        with open("/proc/self/status", "r", encoding="utf-8") as fh:
            for line in fh:
                if line.startswith("VmRSS:"):
                    return int(line.split()[1]) / 1024 ** 2
    except OSError:
        pass
    return float("nan")


def main():
    args = parse_args()
    if args.steps < 0 or args.seq < 8 or args.batch < 1:
        die(2, "некорректные аргументы: steps>=0, seq>=8, batch>=1")

    import torch  # noqa: PLC0415  (импорт здесь: сообщение об отсутствии CUDA читаемее)

    if not torch.cuda.is_available():
        die(3, "CUDA недоступна внутри контейнера: прогон невозможен (проверьте --gpus/device reservations)")

    os.makedirs(args.out, exist_ok=True)
    torch.manual_seed(args.seed)
    torch.cuda.manual_seed_all(args.seed)

    samples = load_samples(args.dataset)
    t_start = time.time()
    print("STAGE loading", flush=True)
    tokenizer, model, trainable, total = build_model(args.base, args.lora_r, args.lora_alpha, args.resume_adapter)
    load_seconds = time.time() - t_start
    encoded = [encode_sample(tokenizer, p, a, args.seq) for p, a in samples]
    print(
        "INFO dataset=%d seq=%d steps=%d start_step=%d batch=%d trainable=%d total=%d load_s=%.1f"
        % (len(samples), args.seq, args.steps, args.start_step, args.batch, trainable, total, load_seconds),
        flush=True,
    )

    params = [p for p in model.parameters() if p.requires_grad]
    opt = torch.optim.AdamW(params, lr=args.lr, betas=(0.9, 0.999), weight_decay=0.0)
    warmup = max(1, int(args.steps * args.warmup_ratio)) if args.steps > 0 else 1

    def lr_at(step):
        if step < warmup:
            return args.lr * (step + 1) / warmup
        if args.steps <= warmup:
            return args.lr
        import math

        progress = (step - warmup) / max(1, args.steps - warmup)
        return args.lr * 0.5 * (1.0 + math.cos(math.pi * progress))

    model.train()
    torch.cuda.reset_peak_memory_stats()
    t_train = time.time()
    losses, step_seconds, tok_per_sec = [], [], []
    print("STAGE training", flush=True)
    # R806: шаги считаются ГЛОБАЛЬНО, чтобы LR-косинус продолжался, а не начинался заново.
    for step in range(max(0, args.start_step), args.steps):
        lr = lr_at(step)
        for group in opt.param_groups:
            group["lr"] = lr
        start = step * args.batch
        batch_samples = [encoded[(start + i) % len(encoded)] for i in range(args.batch)]

        t0 = time.time()
        opt.zero_grad(set_to_none=True)
        total_loss = 0.0
        for input_ids, attention, labels in batch_samples:
            out = model(
                input_ids=input_ids.to("cuda"),
                attention_mask=attention.to("cuda"),
                labels=labels.to("cuda"),
            )
            loss = out.loss / len(batch_samples)
            loss.backward()
            total_loss += float(out.loss.detach().float().cpu())
        torch.nn.utils.clip_grad_norm_(params, 1.0)
        opt.step()
        torch.cuda.synchronize()
        dt = max(time.time() - t0, 1e-6)
        steps_done = step + 1

        tokens = sum(int((labels != -100).sum()) for _, _, labels in batch_samples)
        losses.append(round(total_loss / len(batch_samples), 4))
        step_seconds.append(round(dt, 3))
        tok_per_sec.append(round(tokens / dt, 1))
        alloc, reserved = cuda_mem_gib()
        print(
            "PROGRESS step=%d/%d loss=%.4f lr=%.6f tok_s=%.1f vram_alloc=%.2f vram_reserved=%.2f"
            % (steps_done, args.steps, losses[-1], lr, tok_per_sec[-1], alloc, reserved),
            flush=True,
        )
        # R803: промежуточный чекпоинт. Стоимость — секунды записи на каждые
        # N шагов; цена отсутствия — весь прогон (см. --save-every).
        if args.save_every > 0 and steps_done < args.steps and steps_done % args.save_every == 0:
            model.eval()
            save_adapter(model, args.out, steps_done)
            model.train()
            print("STAGE checkpoint step=%d" % steps_done, flush=True)

    train_seconds = time.time() - t_train
    print("STAGE saving", flush=True)
    adapter_dir = os.path.join(args.out, "adapter")
    model.save_pretrained(adapter_dir)
    for name in ("adapter_model.safetensors", "adapter_config.json"):
        src = os.path.join(adapter_dir, name)
        if os.path.isfile(src):
            shutil.copy2(src, os.path.join(args.out, name))

    alloc, reserved = cuda_mem_gib()
    summary = {
        "engine": "qlora",
        "method": "sft",
        "base": args.base,
        "dataset": args.dataset,
        "dataset_samples": len(samples),
        "steps": args.steps,
        "seq_len": args.seq,
        "batch": args.batch,
        "grad_accum": 1,
        "lr": args.lr,
        "warmup_ratio": args.warmup_ratio,
        "lora": {"r": args.lora_r, "alpha": args.lora_alpha, "target_modules": "all-linear", "dropout": 0.0},
        "trainable_params": int(trainable),
        "total_params": int(total),
        "trainable_pct": round(100.0 * trainable / max(1, total), 4),
        "losses": losses,
        "step_seconds": step_seconds,
        "tokens_per_second": tok_per_sec,
        "avg_tokens_per_second": round(sum(tok_per_sec) / len(tok_per_sec), 1) if tok_per_sec else 0.0,
        "peak_alloc_gib": round(alloc, 2),
        "peak_reserved_gib": round(reserved, 2),
        "rss_gb": round(rss_gb(), 2),
        "load_seconds": round(load_seconds, 1),
        "train_seconds": round(train_seconds, 1),
        "total_seconds": round(time.time() - t_start, 1),
        "device": torch.cuda.get_device_name(0),
        "cuda": torch.version.cuda,
        "torch": torch.__version__,
        "adapter_dir": adapter_dir,
        "adapter_files": sorted(
            n for n in os.listdir(adapter_dir) if os.path.isfile(os.path.join(adapter_dir, n))
        ),
        "created_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    }
    with open(os.path.join(args.out, "run.json"), "w", encoding="utf-8") as fh:
        json.dump(summary, fh, ensure_ascii=False, indent=2)
    print(
        "SUMMARY steps=%d loss_first=%.4f loss_last=%.4f tok_s_avg=%.1f vram_peak=%.2f/%.2f GiB train_s=%.1f"
        % (
            args.steps,
            losses[0] if losses else float("nan"),
            losses[-1] if losses else float("nan"),
            summary["avg_tokens_per_second"],
            summary["peak_alloc_gib"],
            summary["peak_reserved_gib"],
            train_seconds,
        ),
        flush=True,
    )


if __name__ == "__main__":
    main()
