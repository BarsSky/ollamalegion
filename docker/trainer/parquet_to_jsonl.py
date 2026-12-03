#!/usr/bin/env python3
"""parquet_to_jsonl.py — R844: конвертер датасета обучения из parquet в jsonl.

ЗАЧЕМ. Открытые наборы на HuggingFace всё чаще лежат только в parquet, а тренер
читает jsonl (`internal/trainrun/datasets.go`: messages / prompt+response /
text / alpaca / conversations). Конвертация — шаг воркера, а не оператора:
pyarrow уже в образе trainer:torch.

ЧТО ДЕЛАЕТ. Читает parquet одним проходом (батчами), определяет формат строки по
колонкам и пишет jsonl, который тренер понимает:

    messages            [{role, content}, …]     → {"messages": [...]}
    conversations       [{from, value}, …]       → {"messages": [{role, content}]}
    prompt + response   (или prompt + completion) → {"prompt": …, "response": …}
    instruction + output                          → {"instruction", "input"?, "output"}
    text / content      одна строка               → {"text": …}

Ничего не додумывает сверх этого: колонку, которую не понял, не «склеивает» в
текст — лучше внятная ошибка со списком колонок, чем датасет-мусор, на котором
модель обучится неизвестно чему.

ПОЧЕМУ БЕЗ pandas. pandas тянет ~120 МБ и numpy-зависимости ради read_parquet +
iter_batches; pyarrow умеет и то, и другое. Меньше веса — меньше поводов не
собрать образ.

ЗАПУСК: python3 parquet_to_jsonl.py <input.parquet> <output.jsonl> [--max-rows N]
Код возврата: 0 — успех, 2 — формат не распознан / pyarrow нет, 1 — ошибка чтения.
"""

import json
import sys

ROLE_ALIASES = {
    "gpt": "assistant",
    "assistant": "assistant",
    "bot": "assistant",
    "model": "assistant",
    "human": "user",
    "user": "user",
    "system": "system",
    "tool": "tool",
}

MESSAGES_COLUMNS = ("messages", "conversations", "conversation", "dialogue")
PROMPT_COLUMNS = ("prompt", "instruction", "question", "query", "input_text")
RESPONSE_COLUMNS = ("response", "completion", "output", "answer", "chosen", "target")
TEXT_COLUMNS = ("text", "content", "document", "body")


def fail(message, code=2):
    sys.stderr.write(message.rstrip() + "\n")
    sys.exit(code)


def import_pyarrow():
    try:
        import pyarrow.parquet as pq  # noqa: WPS433 (импорт внутри функции — см. сообщение)
    except Exception as exc:  # pyarrow может отсутствовать или быть битым
        fail(
            "pyarrow не импортируется (%s). Конвертер запускается в образе "
            "trainer:torch, где pyarrow ставится в Dockerfile." % exc
        )
    return pq


def as_text(value):
    """Значение колонки → строка (или None, если пусто)."""
    if value is None:
        return None
    if isinstance(value, str):
        return value if value.strip() else None
    if isinstance(value, (bytes, bytearray)):
        try:
            text = value.decode("utf-8", "replace")
        except Exception:
            return None
        return text if text.strip() else None
    return None


def normalize_messages(value):
    """Список сообщений в форму [{role, content}], иначе None."""
    if not isinstance(value, list) or not value:
        return None
    out = []
    for item in value:
        if isinstance(item, dict):
            role = item.get("role") or item.get("from")
            content = item.get("content")
            if content is None:
                content = item.get("value")
        elif isinstance(item, (list, tuple)) and len(item) == 2:
            role, content = item[0], item[1]
        else:
            return None
        role = str(role or "").strip().lower()
        role = ROLE_ALIASES.get(role, role or "user")
        text = as_text(content)
        if text is None:
            continue
        out.append({"role": role, "content": text})
    return out or None


def pick(record, columns):
    """Первая непустая текстовая колонка из набора."""
    for name in columns:
        if name in record:
            text = as_text(record[name])
            if text is not None:
                return name, text
    return None, None


def to_jsonl_record(record):
    """Строка parquet → объект jsonl для тренера (или None, если строку не взять)."""
    for name in MESSAGES_COLUMNS:
        if name in record:
            messages = normalize_messages(record[name])
            if messages:
                return {"messages": messages}
    # Alpaca проверяется ДО общей пары prompt+response: у него есть третий
    # обязательный кусок (input), и «prompt: инструкция» без него потеряло бы
    # контекст задания — модель училась бы отвечать без входных данных.
    if "instruction" in record:
        instruction = as_text(record.get("instruction"))
        output = as_text(record.get("output"))
        if instruction and output:
            item = {"instruction": instruction, "output": output}
            extra = as_text(record.get("input"))
            if extra:
                item["input"] = extra
            return item
    prompt_col, prompt = pick(record, PROMPT_COLUMNS)
    response_col, response = pick(record, RESPONSE_COLUMNS)
    if prompt and response and prompt_col != response_col:
        return {"prompt": prompt, "response": response}
    text_col, text = pick(record, TEXT_COLUMNS)
    if text:
        return {"text": text}
    return None


def describe_columns(names):
    return ", ".join(sorted(names)) or "(нет колонок)"


def main(argv):
    args = [a for a in argv[1:] if not a.startswith("--")]
    max_rows = 0
    for arg in argv[1:]:
        if arg.startswith("--max-rows="):
            try:
                max_rows = int(arg.split("=", 1)[1])
            except ValueError:
                fail("--max-rows: ожидалось число", 1)
    if len(args) != 2:
        fail("использование: parquet_to_jsonl.py <input.parquet> <output.jsonl> [--max-rows=N]", 1)
    src, dst = args[0], args[1]

    pq = import_pyarrow()
    try:
        handle = pq.ParquetFile(src)
    except Exception as exc:
        fail("не открыть parquet %s: %s" % (src, exc), 1)

    written = 0
    skipped = 0
    try:
        out = open(dst, "w", encoding="utf-8", newline="\n")
    except OSError as exc:
        fail("не создать %s: %s" % (dst, exc), 1)

    with out:
        try:
            for batch in handle.iter_batches(batch_size=512):
                for record in batch.to_pylist():
                    converted = to_jsonl_record(record)
                    if converted is None:
                        skipped += 1
                        continue
                    out.write(json.dumps(converted, ensure_ascii=False) + "\n")
                    written += 1
                    if max_rows and written >= max_rows:
                        break
                if max_rows and written >= max_rows:
                    break
        except Exception as exc:
            fail("ошибка чтения строк: %s" % exc, 1)

    if written == 0:
        fail(
            "в parquet не нашлось ни одной строки обучения. Колонки: %s. "
            "Нужны messages / conversations / prompt+response / instruction+output / text."
            % describe_columns(handle.schema_arrow.names),
            2,
        )
    sys.stdout.write(
        "parquet_to_jsonl: %d строк → %s (пропущено пустых: %d)\n" % (written, dst, skipped)
    )
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
