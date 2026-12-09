# A10 acceptance for R864 (diagnostic bundle)

Short operator guide: what to run on the stand and how to verify that "logical
repetitions" are gone for internal reasons (not client timeouts). Read-only.

## 1. What to run

1. Confirm 0.7.622 (R867): worker `GET /api/info` -> `llama_build_source=ldflags`,
   `llama_build_mismatch=false`; balancer `GET /api/version` -> `r261209-r867`.
2. Remove `CPPWORKER_LLAMA_BUILD` / `_DATE` from node env if present (ignored, WARN).
3. Repeat the session that produced repetitions: at least 10-15 turns with tools.
4. Capture the bundle: `GET /api/v1/diag/bundle` (WebUI: Diagnostics -> download).
5. Run: `powershell -NoProfile -File scripts/verify-a10-r864.ps1 -Bundle <bundle>.zip`.

## 2. Expected after R864

- `R838` absent or every event has `boundary=last_user_turn` and
  `tool_results=kept_verbatim`; `keep_last_calls=` or "fetch ... again" means an old image.
- `409 assistant_modified` on a tool turn: `refused=false` (warning), not a refusal.
- `503` on `/api/chat`: no clusters caused by `reload skipped ... window would not
  change`; instead `window already covers the target - reload not needed`.
- R867: structured parsing is active: tool turns show `chat_parse=true`, and
  `streamed_content_bytes + final_content_len` covers the visible text with
  `content_sealed=false`. A fallback is allowed (see `chat_parse_fallback`); if
  it happens on every turn, check section 6.3 of the troubleshooting guide.
  Summaries without `chat_parse` mean an old cppworker image; only summaries
  from tool turns are counted (the `(no tools)` summary does not carry these
  fields, and the script skips it).
- Report counters: turns/statuses, duration p50/p90, `R758` late first byte,
  timeout retries (`repeat_count`), `generated_tokens`, `done_reason`.

## 3. If it fails

- Old-style `R838` -> update cppworker on the node.

- `structured parsing never turned on` -> check `chat_parse_fallback` in the turn
  summary: the template has no PEG parser, does not describe calls/reasoning, or
  the generation prompt did not match.
- `content_sealed=true` on the structured path -> image and bridge are out of
  sync: rebuild cppworker (R867).
- `409 assistant_modified` -> balancer older than R864: update it.
- Repetitions with clean R838/409 -> look at `R758` and turn duration: this is a
  client timeout, not the mechanism (reduce reasoning budget/window).

## 4. Boundaries

The script analyses the bundle, it does not replace a live run. Variant A
(server-owned session history) is not implemented; reasoning is returned to the
prompt only when the client sends it back.