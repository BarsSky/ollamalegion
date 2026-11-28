# qlora_smoke.py — QLoRA-smoke 9B на живой карте 8 ГБ (RTX 3070).
#
# ЧТО ПРОВЕРЯЕТСЯ: 9B в 4-bit (NF4) грузится и ОБУЧАЕТСЯ: LoRA-адаптер получает
# градиенты, оптимизатор делает шаг, loss считается. Плюс замеры VRAM/RAM и
# времени шага.
#
# РЕЗУЛЬТАТ ЗАМЕРА (2026-11-28, RTX 3070 8 ГБ, seq 256, batch 1 — если не указано):
#   * 9B 4-bit (Qwen3.5-text-9B-bnb-4bit), seq 128: загрузка 15.0 с, VRAM alloc
#     8.06 ГиБ / reserved 8.12 ГиБ — уже больше 8 ГиБ (Linux OOM, Windows выжил
#     WDDM-спиллом); обучение — пик 11.94 / 15.56 ГиБ, RSS 10.74 ГБ, шаг 10.9-15.5 с,
#     trainable 43.3M из 5.54B (0.78%). НЕ влезает;
#   * 4B 4-bit (Qwen3.5-text-4B-bnb-4bit): загрузка 10-16 с, alloc 2.90 ГиБ;
#     обучение seq 256 — пик 5.50 / 5.90 ГиБ, шаг 1.35-2.7 с; seq 512 — пик
#     6.53 / 7.32 ГиБ, шаг 3.6-5.5 с; trainable 32.5M из 2.45B (1.32%).
#     ВЛЕЗАЕТ (seq 512 — в притирку);
#   * вывод: на 8 ГБ база 4B, окно до 512; 9B — карта ≥12-16 ГБ. RAM держит веса и
#     спилл, но пик VRAM не уменьшает.
#
# ВАЖНЫЕ РЕШЕНИЯ И ЧЕГО ЗДЕСЬ НЕТ:
#   * quant-config берётся РОДНОЙ (из чекпойнта): со снятым конфигом quant-
#     метаданные не применяются, forward падает «inner dim does not match»;
#   * CPU-оффлоад через accelerate недоступен: баг «Tensor.item() cannot be
#     called on meta tensors» в bnb+accelerate на этой связке версий. Поэтому
#     модель целиком на GPU, а нехватка VRAM покрывается WDDM-спиллом Windows;
#   * tie_word_embeddings включён в конфиге, но transformers не связывает веса:
#     в чекпойнте lm_head и embed разные. Значит экономии ~2 ГБ нет (если
#     пересобрать чекпойнт со связанным lm_head, инференс 9B влез бы в 8 ГБ);
#   * быстрые ядра (causal_conv1d, flash-linear-attention) не установлены —
#     линейное внимание считалось референсной реализацией PyTorch;
#   * seq_len 128 — не «маленький контекст ради красоты», а условие, при котором
#     активации хоть как-то влезают рядом с 7.1 ГиБ весов;
#   * данных и качества нет: проверяется механизм и арифметика памяти.
#
# ЗАПУСК (пути и модель — через окружение, чтобы файл не был привязан к машине):
#   QLORA_MODEL=<каталог 4-bit чекпойнта> QLORA_SEQ=128 QLORA_STEPS=3 python qlora_smoke.py

import json
import os
import time

import torch
from transformers import AutoConfig, AutoTokenizer, AutoModelForCausalLM

MODEL_DIR = os.environ.get("QLORA_MODEL", r"C:\Ollama\trainer-smoke\models\qwen35-9b-bnb4")
SEQ_LEN = int(os.environ.get("QLORA_SEQ", "128"))
STEPS = int(os.environ.get("QLORA_STEPS", "3"))


def rss_gb():
    try:
        import psutil  # noqa: PLC0415
        return psutil.Process(os.getpid()).memory_info().rss / 1024 ** 3
    except Exception:  # noqa: BLE001
        return float("nan")


def cuda_peak_gb():
    return torch.cuda.max_memory_allocated() / 1024 ** 3, torch.cuda.max_memory_reserved() / 1024 ** 3


def main():
    t_start = time.time()
    print(f"[smoke] модель={MODEL_DIR} seq={SEQ_LEN} steps={STEPS}", flush=True)
    tokenizer = AutoTokenizer.from_pretrained(MODEL_DIR, trust_remote_code=True)
    if tokenizer.pad_token is None:
        tokenizer.pad_token = tokenizer.eos_token

    cfg = AutoConfig.from_pretrained(MODEL_DIR, trust_remote_code=True)
    # Родной quantization_config НЕ трогаем. tie — попытка сэкономить 2 ГБ;
    # transformers честно предупредит, что не связывает (в чекпойнте оба разные).
    cfg.tie_word_embeddings = True
    model = AutoModelForCausalLM.from_pretrained(
        MODEL_DIR, config=cfg, device_map={"": 0},
        attn_implementation="sdpa", dtype=torch.bfloat16, low_cpu_mem_usage=False,
    )
    load_s = time.time() - t_start
    alloc, reserved = cuda_peak_gb()
    print(f"[smoke] загружено за {load_s:.1f}с: VRAM alloc={alloc:.2f} reserved={reserved:.2f} ГиБ, RAM={rss_gb():.2f} ГБ", flush=True)

    from peft import LoraConfig, get_peft_model, prepare_model_for_kbit_training  # noqa: PLC0415
    model = prepare_model_for_kbit_training(model, use_gradient_checkpointing=True)
    model.gradient_checkpointing_enable()
    lora = LoraConfig(
        r=16, lora_alpha=32, lora_dropout=0.0, bias="none",
        task_type="CAUSAL_LM", target_modules="all-linear",
    )
    model = get_peft_model(model, lora)
    trainable = sum(p.numel() for p in model.parameters() if p.requires_grad)
    total = sum(p.numel() for p in model.parameters())
    print(f"[smoke] trainable {trainable:,} из {total:,} ({100.0 * trainable / total:.3f}%)", flush=True)

    samples = [
        "Пользователь: как собрать проект на C++ с CMake?\nАссистент: cmake -S . -B build && cmake --build build",
        "Пользователь: что такое RAII?\nАссистент: привязка времени жизни ресурса к объекту.",
        "Пользователь: как запустить тесты Go?\nАссистент: go test ./... -race",
        "Пользователь: что делает git rebase?\nАссистент: переносит коммиты на новую базу.",
        "Пользователь: как измерить VRAM?\nАссистент: nvidia-smi --query-gpu=memory.used --format=csv",
        "Пользователь: зачем n_ctx?\nАссистент: окно контекста модели в токенах.",
        "Пользователь: что такое LoRA?\nАссистент: низкоранговые адаптеры к замороженным весам.",
        "Пользователь: как кешировать KV?\nАссистент: переиспользовать состояния внимания между токенами.",
    ]
    batches = []
    for text in samples:
        enc = tokenizer(text, return_tensors="pt", max_length=SEQ_LEN, truncation=True, padding="max_length")
        batches.append({"input_ids": enc["input_ids"], "attention_mask": enc["attention_mask"]})

    opt = torch.optim.AdamW([p for p in model.parameters() if p.requires_grad], lr=2e-4)
    model.train()
    torch.cuda.reset_peak_memory_stats()
    step_times, losses = [], []
    for step in range(STEPS):
        batch = batches[step % len(batches)]
        input_ids = batch["input_ids"].to("cuda")
        attention = batch["attention_mask"].to("cuda")
        labels = input_ids.clone()
        labels[attention == 0] = -100

        t0 = time.time()
        out = model(input_ids=input_ids, attention_mask=attention, labels=labels)
        loss = out.loss
        loss.backward()
        opt.step()
        opt.zero_grad(set_to_none=True)
        torch.cuda.synchronize()
        dt = time.time() - t0
        step_times.append(dt)
        losses.append(float(loss.detach().float().cpu()))
        alloc, reserved = cuda_peak_gb()
        print(f"[smoke] шаг {step + 1}/{STEPS}: loss={losses[-1]:.4f} {dt:.2f}с "
              f"VRAM peak alloc={alloc:.2f} reserved={reserved:.2f} ГиБ RAM={rss_gb():.2f} ГБ", flush=True)

    alloc, reserved = cuda_peak_gb()
    summary = {
        "model": MODEL_DIR,
        "load_seconds": round(load_s, 1),
        "trainable_params": int(trainable),
        "total_params": int(total),
        "steps": STEPS,
        "losses": losses,
        "step_seconds": [round(x, 2) for x in step_times],
        "peak_alloc_gib": round(alloc, 2),
        "peak_reserved_gib": round(reserved, 2),
        "rss_gb": round(rss_gb(), 2),
        "seq_len": SEQ_LEN,
    }
    print("[smoke] SUMMARY " + json.dumps(summary, ensure_ascii=False), flush=True)


if __name__ == "__main__":
    main()
