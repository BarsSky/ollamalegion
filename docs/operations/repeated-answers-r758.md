# The model answers twice: how to investigate (R758)

**Audience.** An operator who sees the model "repeat the same answer" several
times and/or the agent re-editing the same files.

## In short

There is no second answer "out of nowhere". If an answer arrived several times
with the same meaning, then **the request reached the model several times** -
usually because the client did not wait for the first answer and repeated the
turn. The model deterministically answers the same prompt with the same meaning,
and the agent (Cline/DSH) re-applies the same file edits - it looks like a loop,
but it is a repeated generation.

## Three mechanisms behind the symptom

1. **The client repeated the turn** (most common). The reason is waiting: queue,
   gates (disk/RAM/VRAM), slow generation, stream abort/502. A client with a
   60-180 s timeout gives up and sends the same request again.
2. **`auto-continue`** (`LB_AUTO_CONTINUE_ON_TRUNCATION=1`) - the balancer itself
   asks the model to continue when it considers the answer truncated. It fires at
   most once per answer and suppresses a continuation that looks like a
   regeneration (`smart` policy). With policy `always` duplicates are possible on
   purpose - the log says `regeneration suppression disabled`.
3. **FORMAT loop** (do not confuse) - the model reopens the thinking block,
   `R757: модель переоткрывает блок размышлений` (counter `reasoning_starts`).
   This is about the template/stop strings, not about the request repeat.

## What is now visible in the balancer log

```
R758: клиент ПОВТОРЯЕТ тот же запрос (второй и следующий ответ модели - это новая генерация по тому же телу)
        session=... model=... backend=... repeat_count=3 elapsed_sec=410 last_status=502
R758: первый байт пришёл поздно - клиент может отвалиться по таймауту и повторить ход
        first_byte_ms=68492 stage=upstream backend=... model=...
R757: модель переоткрывает блок размышлений - похоже на цикл формата
        reasoning_starts=4 reasoning_ends=4
```

The first line answers "why did the model answer the same thing": it is a request
repeat. The second - "why did the client repeat": the first byte took too long.
The third - "this is a real model loop" (then the cause is the template, not the
client).

## What to do, in order

1. Find `R758: первый байт пришёл поздно` and `why_queued` around those requests
   in the log - the CAUSE OF WAITING is fixed first, not the model "loop".
2. Typical waiting causes on a stand with partial offload: `gpu_layers` is less
   than the total layer count (for example 24 of 48) at `n_ctx=32768`. Reduce the
   window (16384/8192) and/or `kvCacheType=q8_0/q4_0` in the model profile - more
   layers move to the GPU, the first token comes earlier.
3. Check the gates: `GET /api/v1/queue/stats` -> `gates.notices` and the warning
   panel above the page (R758). Low disk space excludes the node from selection -
   "Мало места на диске" with numbers until you free space.
4. If the client still repeats: raise its request timeout (Cline:
   `requestTimeout`) or wait until the queue drains.

## Why "just cut the repeats" is not allowed

A repeat is a new client HTTP request; the balancer has no right to drop it
silently (the client waits for an answer, and a dropped request looks like a
hang). Therefore R758 only NAMES the fact in the log; it is fixed by answer speed
and by clearing the gates.

## Related documents

- [gpu-temperature-r757.ru.md](gpu-temperature-r757.ru.md) - temperature threshold
  and throttling (the second cause of slow generation).
- [troubleshooting.ru.md](troubleshooting.ru.md) - general incident analysis.
- [model-tuning-reference.ru.md](model-tuning-reference.ru.md) - window, KV-cache,
  layers.