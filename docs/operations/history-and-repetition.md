# Dialogue history and "logical repetitions" (R830–R864, 2026-12-08)

**For whom.** For an operator who sees the agent repeating the same reads,
commands, or answers and wants to understand whether the model, the client, or
the prompt mechanics is to blame. The document describes how the worker assembles
history from what the client sent, what R830/R838 do **now**, how this shows up
in the logs with numbers, and what is not implemented yet.

**In short.** The dialogue history belongs to the CLIENT: on every turn the
server receives it in full and feeds it to the model the way it was assembled.
So "repetitions" are always a consequence of one of three things: (1) the client
sent the same turn again, (2) the server itself changed the history so the model
lost information it had already received, (3) the model does not see its own plan
(reasoning was not returned to the prompt). R864 removes causes (2) and (3)
within what the client returns; a complete solution requires server-side session
history (not implemented, see §7).

## 1. How the prompt is assembled (step order)

Both assembly paths (native chat template and legacy fallback) go through
`buildChatPromptWithOptions` in `cmd/cppworker/handlers_chat_prompt.go`:

| Step | What it does | Where to look |
|---|---|---|
| 1. R830 hygiene | cleans tails of leaked call markup in assistant messages with `tool_calls` | `history_hygiene.go` |
| 2. R838 compaction | replaces ARGUMENT bodies of closed calls with a stable digest; does not touch tool results | `history_compact.go` |
| 3. System and instructions | `system` is extracted from history, JSON/thinking instructions are added | `handlers_chat_prompt.go` |
| 4. Reasoning mode | priority: client `think` → model profile → `CPPWORKER_ENABLE_REASONING` | `requestReasoningMode` |
| 5. Template rendering | `msgsToBridge` assembles messages; for assistant the think-block is restored from `thinking`/`reasoning`/`reasoning_content` (R864) | `handlers_chat_prompt.go: assistantReasoningR864`, `withReasoningR864`, `msgsToBridge` |
| 6. Prompt | the model template is applied to the messages (`tools[]` are rendered before R777 blocks) | `bridge.ApplyChatTemplate` |

Important: steps 1–2 run BEFORE rendering, so history edits are visible in
`GET /api/v1/cppworker/debug/last-prompt` and in `prompt-last.txt` of the
diagnostics archive. No step writes to the client's history: the server only
reads it.

## 2. R830: history hygiene (what it cleans and how to disable it)

R830 (2026-12-03) removes from the history what past builds returned with leaked
call markup: closing tags (`</function>`, `</parameter>`) at the tail of
`content`, tails duplicating the end of this call's arguments (threshold 24
characters, 10 if the tag has already been found), incomplete fragment lines
(`.io` from `mirror.gcr.io`, `.1.0` from `-dotenv>=1.0.0`), and messages
consisting entirely of a fragment (`"ion>"`).

Boundaries: ONLY assistant messages with `tool_calls` are touched (there
`content` was not the answer); `system`/`user`/`tool` and messages without calls
are not changed.

| Handle | Value | Meaning |
|---|---|---|
| `CPPWORKER_HISTORY_HYGIENE` | `off`/`0`/`false`/`no` | disable cleaning |

In the log there is a line with `messages_changed` and `bytes_removed` (live run
2026-12-03: 7 messages, **2855 bytes**, prompt 35726 → 31204).

## 3. R838: history compaction — what it does NOW (R864)

R838 itself has existed since 2026-12-03 and answers the question "the agent
history is too large": file bodies in the arguments of past calls weigh tens of
kilobytes (live dump: 71827 characters in one `editor`).

**What it was (before R864).** Compaction also worked inside the active agent
chain: carefully selected tool results were replaced with a "fetch it again"
hint. The model honestly repeated reads and commands — from the outside this
looked like "logical repetitions", although it did exactly what it was told to
do.

**What it is now (R864).**

| Rule | Detail |
|---|---|
| Compaction boundary | index of the LAST `user` message: everything after it (the current chain) is not changed at all |
| No `user` in history | compaction is forbidden: it is unclear what the model considers fresh |
| Tool results | are NEVER truncated (`tool_results=kept_verbatim`) |
| Argument bodies | are replaced with the string `[тело аргумента было передано инструменту: N символов, sha256=…]` (first 4 bytes of sha256) — with no "re-read" prompt |
| Stability | the digest depends only on the original string, so the prompt does not change between turns and the prefix/snapshot are not broken |
| Anchor keys | `path`, `file_path`, `filename`, `name`, `url`, `query`, `command(s)` remain as they are |
| Threshold | a string shorter than 1200 characters is not compacted |

In the worker log:

```
R838: тела закрытых вызовов сжаты до стабильного дайджеста
  model=... messages_changed=7 bytes_removed=... boundary=last_user_turn
  tool_results=kept_verbatim
```

Mode — `CPPWORKER_HISTORY_COMPACT`:

| Value | Behavior |
|---|---|
| `on`/`1`/`true` | compact always |
| `off`/`0`/`false` | never compact |
| empty/`auto` | compact only if the bridge has already observed an UNSUCCESSFUL prefix rollback (the model does not reuse it); the first prompt after loading is not compacted |

A separate R861 rule: with `CPPWORKER_PREFIX_STATE=1` (full state snapshot),
auto-compaction stays silent — otherwise the snapshot would never match, and
auto mode would compact history on every turn (live A10 archive 2026-12-07:
first token 140–250 s).

## 4. Reasoning: why "the model does not see its plan"

In the live A10 archive **47 out of 47** agent turns had `reasoning_sent=false`:
the model generated 9.4K characters of reasoning (up to 34.8K), the client did
not receive them, and they did not get into history. On the next turn the model
did not see its own plan and produced it again — this is the second source of
"logical repetitions".

What was done (R864, input side only):

- if the client sent `thinking` / `reasoning` / `reasoning_content`, then when
  building the prompt the think-block is restored BEFORE `content` (Qwen
  format): empty `content` → block only, otherwise block + `content`; there is
  no duplicate if a reasoning markup block is already present in `content`;
- the reasoning echo to the CLIENT is still not enabled by default: the live
  R470 defect (Cline puts `thinking` into the answer TEXT, and the model sees
  reasoning as a previous answer) is confirmed;
- in the worker log there is the pair "separation of reasoning from the answer"
  and `reasoning_sent` (`writeChatStreamResponseWithTools: reasoning отделён от
  ответа`, `reasoning_len`, `content_len`, `reasoning_echo`).

Full reasoning transfer requires server-side session history storage — this is
the next stage (§7), it cannot be solved with a toggle.

## 5. What causes "logical repetitions" (summary of causes)

| Cause | Sign in the logs | What it means after R864 |
|---|---|---|
| The client did not wait for the answer and repeated the turn | `R758: первый байт пришёл поздно` with `first_byte_ms`; `R758: клиент ПОВТОРЯЕТ тот же запрос` with `repeat_count` | this is NOT a model loop; it is treated by waiting/settings (see `repeated-answers-r758.ru.md`) |
| History compaction inside the chain | `R838: … messages_changed/bytes_removed` on every turn | no longer happens: the boundary is the last `user`, tool results are verbatim |
| Reasoning is not visible to the model | `reasoning_sent=false` in the reasoning separation line | fixed on the input side: the think-block is restored from history if the client sent it |
| `503` from nctx reload for a turn already being served | `nctx_reload: … reload …` + `503` + `Retry-After` in the trace | skipping the reload = success: the window is fixed, the waiting request is replayed (`nctx_reload: окно уже покрывает цель … (R864)`) |
| `409` on an agent turn | `R765: контекст расходится — запрос отклонён (409)`, reason `assistant_modified` | for turns with tools this is a `warn` (`AcceptedBy=agent_tools_r864`), the chain is not broken; the strict 409 remains for prose |
| The same tool call in a row | `R776: инструмент вызывается повторно с теми же аргументами — цикл остановлен` (`repeat_count`), in the summary `tool_loop_breaker=true` | the third identical call is not returned to the client; since R883 the explanation goes out as a content delta, the final frame is empty (`final_content_len=0`), there are no `tool_calls` — otherwise Cline lost part of the message (`text part … not found`) |
| `auto-continue` on a truncated answer | a line about auto-continuation/`regeneration suppression` | as before: no more than one continuation per answer |

## 6. How to confirm on a stand (markers and numbers)

The live A10 archive (2026-12-07), which became the reason for R864, is a
reference for what to compare your stand against:

| Metric | Value in the archive |
|---|---|
| chat turns | 225: 211×`200`, 12×`503`, 2×`409` |
| turn duration | p50 **164 s**, p90 **519 s** |
| reasoning to the client | 47/47 turns `reasoning_sent=false` |
| R838 | 98 triggers, 10.58 MB removed, `keep_last_calls=2` (before R864) |
| late first byte (R758) | 8 cases |
| repeat detector | `repeat_count=2` on session `conv:f5ab69d36cb86787` |

Troubleshooting order:

1. **Is there a client request repeat** (rather than a "loop"):

   ```bash
   docker logs loadbalancer 2>&1 | grep -E 'R758'
   # R758: первый байт пришёл поздно — клиент может отвалиться по таймауту и повторить ход
   # R758: клиент ПОВТОРЯЕТ тот же запрос ... repeat_count=2 elapsed_sec=... last_status=503
   ```

   The same numbers without grep are in the diagnostics summary:
   `GET /api/v1/diag/summary` → section `repeats` (`count`, `model`,
   `backend_id`, `path`, `elapsed_sec`).

2. **What the model sees from history** (compaction): the line to look for is
   `R838: тела закрытых вызовов сжаты до стабильного дайджеста`. It must
   contain `boundary=last_user_turn` and `tool_results=kept_verbatim`. If you
   see `bytes_removed` growing on EVERY turn with an unchanged history, check
   `CPPWORKER_HISTORY_COMPACT` and `CPPWORKER_PREFIX_STATE` (see §3).

3. **Does reasoning reach the client**: in the worker log
   `writeChatStreamResponseWithTools: reasoning отделён от ответа` →
   `reasoning_sent=false` means "the model thought, the client did not
   receive". If the client does send `thinking`/`reasoning` back in history,
   R864 will restore the block in the prompt; if it does not, there is no
   source, and this is expected (see §7).

4. **Was there a 503 on a window reload**: in the request trace look for
   `nctx_reload` and `Retry-After`. After R864, skipping the reload when the
   window is already sufficient is success (`nctx_reload: окно уже покрывает
   цель — перезагрузка не нужна, запрос будет обслужен (R864)`), not a 503.

5. **Was there a 409**: `R765: контекст расходится — запрос отклонён (409)` with
   the reason in the body (`assistant_modified`, `tool_result_without_call`, …).
   For an agent turn with tools there will now be `R864: assistant-сообщение
   изменено на агентском ходу — обслуживаем без 409`, and in the log —
   `AcceptedBy=agent_tools_r864`.

6. **Was a tool loop stopped**: one summary line of `/api/chat stream response
   summary` contains `tool_loop_breaker=true`, `tool_loop_signature`,
   `tool_loop_repeat_count`, `streamed_content_bytes`, `final_content_len=0`,
   and `request_id`. After R883 this is a normal text turn: the explanation has
   already arrived as a delta, the final frame is empty, there are no
   `tool_calls`. If the same line has `final_content_len>0` or `tool_calls>0`,
   the old defect is back, and the client may again receive
   `text part … not found`.

7. **Take the archive and attach it to the analysis**: `GET /api/v1/diag/bundle`
   (zip: `summary.json`, `balancer-logs.txt`, `backends/<id>.info.json` and
   worker archives) — the listed lines are already there, no separate log
   collection is needed.

## 7. What is NOT implemented (honestly)

- **Option A: canonical session history on the server.** Idea: the balancer
  stores the dialogue history itself (including reasoning) and feeds it to the
  model regardless of what the client returned. This removes reasoning loss,
  `assistant_modified` discrepancies, and "the client trimmed the history".
  **Not implemented**: today the history is always what the client sent.
- **Keepalive in the stream while reasoning is held.** Not done: before the
  first byte the answer has not started yet, and a service frame would send
  `WriteHeader(200)`.
- **A 409 policy for agent sessions as a whole** (not only for turns with
  tools). Currently R864 relaxes exactly an agent turn with tools; for prose
  the strict 409 remains.
- **Full reasoning transfer to the client by default.** Remained opt-in because
  of the live R470 defect; without server history (option A) it is unsafe.

## Related documents

- [repeated-answers-r758.ru.md](repeated-answers-r758.md) — "the answer arrived
  twice": a client request repeat and what to do about it.
- [troubleshooting.ru.md](troubleshooting.md) — §2b "Logical repetitions in
  model answers": a short diagnostic chain.
- [model-tuning-reference.ru.md](model-tuning-reference.ru.md) — reasoning
  budget, turn cost, and repetitions (§2.1).
- [nctx-reload-wait-serve-r771.ru.md](nctx-reload-wait-serve-r771.md) —
  waiting instead of 503; R864 adds "reload not needed = success".
- [../architecture/context-numbers.ru.md](../architecture/context-numbers.ru.md) —
  where the window numbers come from.
- [../api/api.ru.md](../api/api.md) — `/api/v1/diag/summary`,
  `/api/v1/diag/bundle`, `/api/v1/cppworker/debug/last-prompt`.
