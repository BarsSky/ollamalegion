# History and logical repetitions (R864)

Why the model starts repeating itself in long sessions and how the 2026-12-08
release (R864) changed it. Russian original: [history-and-repetition.ru.md](history-and-repetition.md).

## 1. How the prompt is assembled

`R830 hygiene` (strip leaked tool markup) -> `R838 compaction` (closed turns only) ->
system/instructions -> reasoning mode -> `R864 think-block restore` (assistant
`thinking`/`reasoning`/`reasoning_content` from the client) -> chat template.

## 2. R838 compaction (R864 rules)

- boundary = the LAST user message; the active agent chain is never touched;
- tool results are never truncated;
- argument bodies of closed calls are replaced with a stable digest
  `[тело аргумента было передано инструменту: N символов, sha256=...]` without
  "fetch it again";
- switch `CPPWORKER_HISTORY_COMPACT=on|off|auto` (auto = only when the bridge has
  already observed an unsuccessful prefix rollback);
- log: `R838: тела закрытых вызовов сжаты до стабильного дайджеста`,
  `boundary=last_user_turn`, `tool_results=kept_verbatim`.

## 3. Reasoning

Since R470 the reasoning echo is opt-in (Cline puts `thinking` into the answer
text). R864 restores a think-block in the prompt only if the client returned the
reasoning field. Live A10 archive: 47/47 turns `reasoning_sent=false`.

## 4. Why repetitions appear

| Cause | Log marker | What changed in R864 |
|---|---|---|
| Client retries a slow turn | `R758 ... first byte`, `repeat_count=N` | not code - client timeout; see turn duration |
| History was compacted inside the chain | `R838` with `keep_last_calls=2` (before R864) | compaction only before the last user message |
| Reasoning was dropped | `reasoning_sent=false` | think-block restored from client history |
| Pointless n_ctx reload answered 503 | `reload skipped ... window would not change` | treated as success, request replayed |
| 409 broke the agent chain | `assistant_modified` | warn for tool turns (`AcceptedBy=agent_tools_r864`) |
| The same tool call repeats | `tool_loop_breaker=true`, `tool_loop_signature`, `tool_loop_repeat_count` | R883: the third identical call is stopped; the explanation is a content delta, the final frame is empty and carries no `tool_calls` (`final_content_len=0`) |

## 5. Stand check

`GET /api/v1/diag/bundle` -> balancer logs: `R758`, `assistant_modified`,
`reasoning_sent=false`, `R838` events; worker logs: `stream response summary`
with `generated_tokens`, `done_reason`, `reasoning_chars_raw`. A stopped tool
loop is one such line with `tool_loop_breaker=true` and `final_content_len=0`:
the explanation already went out as a content delta, so a non-zero
`final_content_len` or a `tool_calls` field there means the old mixed-channel
defect is back.

## 6. Not implemented

Server-owned session history (variant A) - reasoning and tool results would no
longer depend on the client. Planned, not implemented.