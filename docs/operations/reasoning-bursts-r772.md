# "Answers in bursts and without reasoning": what the numbers mean and how to make them visible (R772)

**Audience.** An operator reading the `/api/chat stream response summary` line in
the worker log (or in the diagnostic bundle) and trying to understand why the
client got the answer in one piece and never saw the model's reasoning.

## In short

On the tools path (`/api/chat` with `tools[]`, `/v1/chat/completions` with
`tools[]`) the worker **holds** the beginning of the output while the thinking
block is open: otherwise the reasoning would reach the client as answer text, and
on the next turn the model would see its own thoughts as the previous answer
(this is the live R470 defect that already happened with Cline).

Result: while the block is not closed, the client receives **nothing** except
heartbeat frames `{"keepalive":true}` once every 15 seconds. If the model does not
close the channel until the end of the turn, the whole answer arrives in the final
frame.

**Reasoning is not sent to a client that did not ask for it.** This is the
`CPPWORKER_TOOLS_THINKING=auto` policy (R470), not a failure: a client that needs
the echo must send `think:true`.

## How to read the summary

| Field | Meaning |
|---|---|
| `streamed_content_bytes` | how many bytes of the VISIBLE answer went out as deltas. `0-2` with `emitted_len` in kilobytes means the client received the answer in one piece |
| `emitted_len` | parse position in the buffer: how many characters passed the guards (may be more than was sent if the reasoning was filtered) |
| `reasoning_chars_raw` / `thinking_len` | how much reasoning was GENERATED (in the raw output and in the cleaned one) |
| `hold_released` / `hold_released_ms` / `hold_released_bytes` | whether the R482 watchdog released the hold, how long it lasted and how many bytes it held. Empty `hold_released` + `hold_released_ms=0` means the hold was released **by itself** (the block closed with a marker) |
| `hold_kept_reasoning=true` | the watchdog fired on timeout, but the hold was KEPT because its cause is reasoning (R485) |
| `first_content_ms` | after how many milliseconds the client got the first delta of the visible answer |
| `stream_chunks` / `stream_bytes` / `stream_sha256` | byte-level proof of delivery - only with `CPPWORKER_STREAM_TRACE=1` |

## What to enable to see the reasoning

| Variable | Action | Risk |
|---|---|---|
| `CPPWORKER_TOOLS_THINKING=on` | echo reasoning into the `thinking` field (Ollama API) separately from `content` | Cline (ollama provider) stores `message.thinking` as the answer TEXT - the model starts seeing its reasoning as the previous answer (R470) |
| `CPPWORKER_TOOLS_HOLD_RELEASE_REASONING=1` | emergency release of the hold even for reasoning (behaviour before R485) | reasoning goes into `content` and into the client history |
| `CPPWORKER_STREAM_TRACE=1` | hash and size of everything written to the socket | extra work on every chunk |

Recommended order: first `CPPWORKER_TOOLS_THINKING=on` on one test client that
shows `thinking` as a separate block (Open WebUI can); for agent clients
(Cline/DSH) keep `auto`.

## Why "no reasoning" is often correct behaviour

An agent turn ends with `tool_calls`: the model plans aloud (this is `reasoning`)
and then emits the call. The client gets the **call**, not text, so
`final_content_len=0` in the summary is normal. Live archive 2026-11-26
(Qwen3.8-27B): 29 turns, all with `done_reason=tool_calls`, `final_content_len=0`
in all 29 - the agent was working, and the "empty answer" in the chat is a
consequence of all its work being a tool call.

## What was fixed in R772

1. The closing-marker search for reasoning became robust: `</think >`,
   `</THINK>`, `<|end_thinking|>`, `<|im_end|>` now count as closing the channel
   (before - a substring search, so the block looked open forever).
2. `hold_released_ms` is no longer negative: the duration is recorded at the
   moment of release instead of being computed later from the marks (the archive
   had `-1800`).

## Related documents

- [repeated-answers-r758.ru.md](repeated-answers-r758.ru.md) - repeated model
  answers (another class of defect).
- [nctx-reload-wait-serve-r771.ru.md](nctx-reload-wait-serve-r771.ru.md) - why
  some turns waited minutes due to window re-allocation.
- [gpu-temperature-r757.ru.md](gpu-temperature-r757.ru.md) - why generation on the
  same stand ran at 2.5 tok/s (overheat and `sw_power_cap`), making the hold
  silence look like a "hang".