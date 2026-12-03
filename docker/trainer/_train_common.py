"""_train_common.py — R851: общий слой движков обучения образа trainer:torch.

ЗАЧЕМ. Шесть движков (sft-full, dpo, distill, pretrain, embed, classify) отличаются
лоссом и данными, а не обвязкой: разбор аргументов, чтение/проверка датасета,
печать PROGRESS, run.json, выбор dtype/device. Копировать это шесть раз — значит
иметь шесть форматов run.json и шесть разных сообщений об ошибке датасета.

ГРАНИЦА. Здесь НЕТ ни одной модели и ни одного лосса: только данные и обвязка.
Поэтому модуль можно импортировать и проверять без CUDA (`--validate`).
"""

import argparse
import json
import os
import sys
import time

# Форматы строк — те же имена, что в Go (internal/trainrun/datasets.go):
# движок и воркер должны называть данные одинаково.
FORMAT_MESSAGES = "messages"
FORMAT_PROMPT = "prompt"
FORMAT_TEXT = "text"
FORMAT_ALPACA = "alpaca"
FORMAT_SHAREGPT = "sharegpt"
FORMAT_PREFERENCE = "preference"
FORMAT_PAIRS = "pairs"
FORMAT_CLASSIFIED = "classified"
FORMAT_UNKNOWN = "unknown"

ROLE_ALIASES = {"gpt": "assistant", "human": "user", "bot": "assistant", "model": "assistant"}


def die(code, message):
    sys.stderr.write(str(message).rstrip() + "\n")
    sys.exit(code)


def log(message):
    print(message, flush=True)


def add_common_args(ap, *, need_base=True, need_out=True, dataset_help=""):
    """Аргументы, одинаковые у всех движков (R851)."""
    ap.add_argument("--dataset", default="", help=dataset_help or "файл .jsonl из каталога датасетов")
    if need_base:
        ap.add_argument("--base", default="", help="каталог базовой модели или HF repo id")
    if need_out:
        ap.add_argument("--out", default="", help="каталог прогона (run.json, артефакты)")
    ap.add_argument("--steps", type=int, default=50)
    ap.add_argument("--seq", type=int, default=512)
    ap.add_argument("--lr", type=float, default=2e-4)
    ap.add_argument("--batch", type=int, default=1)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--save-every", type=int, default=500)
    ap.add_argument("--validate", action="store_true",
                    help="проверить датасет БЕЗ прогона (CUDA и база не нужны)")
    return ap


# --- данные ------------------------------------------------------------------


def read_jsonl(path):
    rows = []
    with open(path, "r", encoding="utf-8") as fh:
        for line in fh:
            line = line.strip()
            if not line:
                continue
            try:
                rows.append(json.loads(line))
            except json.JSONDecodeError:
                continue
    return rows


def detect_format(rec):
    """Формат одной строки. Порядок — от самого явного к общему."""
    if not isinstance(rec, dict):
        return FORMAT_UNKNOWN
    if isinstance(rec.get("messages"), list) and rec["messages"]:
        return FORMAT_MESSAGES
    if isinstance(rec.get("conversations"), list) and rec["conversations"]:
        return FORMAT_SHAREGPT
    if all(k in rec for k in ("prompt", "chosen", "rejected")):
        return FORMAT_PREFERENCE
    if "anchor" in rec and "positive" in rec:
        return FORMAT_PAIRS
    if "text" in rec and "label" in rec:
        return FORMAT_CLASSIFIED
    if "prompt" in rec and ("response" in rec or "completion" in rec):
        return FORMAT_PROMPT
    if isinstance(rec.get("instruction"), str) and isinstance(rec.get("output"), str):
        return FORMAT_ALPACA
    if isinstance(rec.get("text"), str):
        return FORMAT_TEXT
    return FORMAT_UNKNOWN


def normalize_messages(items):
    out = []
    if not isinstance(items, list):
        return out
    for item in items:
        if not isinstance(item, dict):
            continue
        role = str(item.get("role") or item.get("from") or "").strip().lower()
        role = ROLE_ALIASES.get(role, role or "user")
        content = item.get("content")
        if content is None:
            content = item.get("value")
        if isinstance(content, str) and content.strip():
            out.append({"role": role, "content": content})
    return out


def to_text_row(rec):
    """Строка датасета → (формат, текст для модели). None — строку не взять."""
    fmt = detect_format(rec)
    if fmt == FORMAT_MESSAGES:
        msgs = normalize_messages(rec.get("messages"))
        if not msgs:
            return None
        return fmt, "\n".join(f"{m['role']}: {m['content']}" for m in msgs)
    if fmt == FORMAT_SHAREGPT:
        msgs = normalize_messages(rec.get("conversations"))
        if not msgs:
            return None
        return fmt, "\n".join(f"{m['role']}: {m['content']}" for m in msgs)
    if fmt == FORMAT_PROMPT:
        response = rec.get("response") or rec.get("completion")
        if not isinstance(rec.get("prompt"), str) or not isinstance(response, str):
            return None
        return fmt, f"user: {rec['prompt']}\nassistant: {response}"
    if fmt == FORMAT_ALPACA:
        text = f"user: {rec['instruction']}\nassistant: {rec['output']}"
        return fmt, text
    if fmt == FORMAT_TEXT:
        return fmt, rec["text"]
    return None


def load_dataset(path, allowed, *, min_rows=1):
    """Прочитать и ПРОВЕРИТЬ датасет под требования движка.

    Возвращает (rows, format) где rows — пригодные строки. Ошибка — die(2):
    «не тот формат» должно падать до загрузки модели, а не через минуту.
    """
    if not path:
        die(2, "не задан --dataset")
    if not os.path.isfile(path):
        die(2, "датасет не найден: %s" % path)
    raw = read_jsonl(path)
    if not raw:
        die(2, "датасет пуст или не JSONL: %s" % path)
    counts = {}
    usable = []
    for rec in raw:
        fmt = detect_format(rec)
        counts[fmt] = counts.get(fmt, 0) + 1
        if allowed and fmt not in allowed:
            continue
        usable.append(rec)
    if not usable:
        die(2, "датасет %s не подходит: форматы %s, движок принимает %s"
            % (path, _counts_text(counts), "/".join(allowed) or "любой"))
    if len(usable) < min_rows:
        die(2, "в датасете %d пригодных строк, нужно минимум %d" % (len(usable), min_rows))
    return usable, most_common(counts, allowed)


def _counts_text(counts):
    return ", ".join("%s=%d" % (k, v) for k, v in sorted(counts.items())) or "нет"


def most_common(counts, allowed):
    best, best_n = FORMAT_UNKNOWN, -1
    for fmt, n in counts.items():
        if allowed and fmt not in allowed:
            continue
        if n > best_n:
            best, best_n = fmt, n
    return best


def validate_only(engine_id, dataset, allowed, *, extra=None):
    """Общий режим --validate: проверить данные, ничего не считать."""
    rows, fmt = load_dataset(dataset, allowed)
    info = {"engine": engine_id, "dataset": os.path.abspath(dataset), "format": fmt, "rows": len(rows)}
    if extra:
        info.update(extra)
    log(json.dumps(info, ensure_ascii=False))
    return 0


# --- прогон ------------------------------------------------------------------


def dtype_and_device():
    """dtype/device по факту железа: без CUDA — CPU и float32 (bf16 на CPU медленнее)."""
    import torch
    if torch.cuda.is_available():
        return torch.bfloat16, "cuda"
    return torch.float32, "cpu"


def print_progress(step, total, loss, lr, tok_s=0.0):
    log("PROGRESS step=%d total=%d loss=%.4f lr=%.6g tok_s=%.1f" % (step, total, loss, lr, tok_s))


def stage(name):
    log("STAGE %s" % name)


def write_run_json(out_dir, summary):
    os.makedirs(out_dir, exist_ok=True)
    path = os.path.join(out_dir, "run.json")
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(summary, fh, ensure_ascii=False, indent=2)
    return path


def started_summary(engine_id, args, dataset_format, rows):
    return {
        "engine": engine_id,
        "dataset": os.path.abspath(args.dataset),
        "dataset_format": dataset_format,
        "rows": rows,
        "base": getattr(args, "base", ""),
        "steps": args.steps,
        "seq": args.seq,
        "lr": args.lr,
        "batch": args.batch,
        "seed": args.seed,
        "status": "running",
        "started_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
    }


def finish_summary(summary, *, status="completed", extra=None):
    summary["status"] = status
    summary["finished_at"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    if extra:
        summary.update(extra)
    return summary


def require_base(args):
    if not getattr(args, "base", ""):
        die(2, "не задан --base (каталог базы или HF repo id)")
    return args.base


def require_out(args):
    if not getattr(args, "out", ""):
        die(2, "не задан --out (каталог прогона)")
    return args.out


def load_tokenizer(base):
    from transformers import AutoTokenizer
    try:
        from transformers import AutoProcessor  # noqa: F401  (не нужен, но проверяет наличие)
    except Exception:
        pass
    tok = AutoTokenizer.from_pretrained(base, trust_remote_code=True)
    if tok.pad_token is None:
        tok.pad_token = tok.eos_token
    return tok


def tokenize_pairs(tok, texts, seq, device):
    import torch
    enc = tok(texts, return_tensors="pt", padding=True, truncation=True, max_length=seq)
    return {k: v.to(device) for k, v in enc.items()}
