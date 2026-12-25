# Context optimizer (R914): setup and management

**Status:** C3 — deterministic `trim` with relevance-scored victim selection,
`hybrid` with async summaries, a dedicated executor with fallback to
`same_backend`, `keepRelevancePct`, TTL/LRU sessions, `maxCompactionsPerTurn` and
self-compaction detection are implemented; an admin-only dry-run preview is
added. The WebUI shows settings, the session list, runtime statistics and help;
summary text is not written to the API, logs or disk. The summary runs in the
background and is applied from the next request; until it is ready,
deterministic trimming is used.

**Why.** Agent sessions grow to tens of thousands of tokens. On the second stand,
`Qwen3.8-27B` with a 131072 window and Cline with a 96k client window was sending
80–90k prompts per turn. The optimizer is meant to shrink the outgoing history by
budget before the client hits overflow, and to work both on 8 GB (deterministic
trimming) and on stronger configurations.

**It does not replace window growth.** By default (`maxPromptTokens=0`,
`triggerPct=100`) the optimizer acts only when the R493 window decision says
`defer`/`refuse` — growth is impossible or blocked. An explicit
`maxPromptTokens` or `triggerPct < 100` is a deliberate budget-first
(proactive) mode. `context_guard` checks the client's original history: it is
kept in the request context even when the outgoing body is already trimmed.
Session state and summaries are not persisted.

## Where to find it

WebUI → **Settings** → **Context optimizer**. The block is visible to every
signed-in user; only an administrator can change parameters (viewer fields are
disabled). Changes apply without restarting containers.

Configuration lives in `context-optimizer.json` next to `state.json`, in the
balancer's writable volume (usually `/app/data/context-optimizer.json`). Without
the file, defaults apply: `mode=off`. A broken file does not crash the balancer:
a warning is logged and defaults are used.

API (for automation and diagnostics; writes are admin-only):

- `GET /api/v1/context-optimizer` — config, defaults, stage, warnings, the
  latest audit entries, session count and runtime statistics (`calls`, `applied`,
  `tokensSaved`, summary/fallback counters, etc., with no chat text);
- `PUT /api/v1/context-optimizer` — save the **complete** config;
- `POST /api/v1/context-optimizer/reset` — restore defaults (including `mode=off`);
- `GET /api/v1/context-optimizer/sessions` — metadata for in-memory sessions
  (id hash, source, model, client, compaction count, summary state; no text);
- `DELETE /api/v1/context-optimizer/sessions/{id}` and
  `DELETE /api/v1/context-optimizer/sessions` — close one/all sessions (admin);
- `POST /api/v1/context-optimizer/preview` — admin dry-run: trim plan,
  `resultBody`, dropped messages, cached summary state/text; it saves nothing,
  changes no sessions, and calls no model.

## Modes

| Mode | Behavior | When to use |
|---|---|---|
| `off` | Module is not called; requests are unchanged. The master switch. | Default; whenever in doubt. |
| `shadow` | Computes plans and metrics without changing the request body. | First enablement, measuring savings and errors. |
| `auto` | Runs only for clients in `clientsAllow`. | Limited rollout to selected clients (Cline, OpenWebUI). |
| `on` | Runs for everyone except `clientsDeny`. | After validation on the stand. |

To disable completely, choose `off` in WebUI and click Save. “Reset to defaults”
returns all parameters, including `mode=off`, and applies them without a restart.
Deleting the file while the balancer is running does not change the loaded
config; after a restart without the file, defaults return.

### Integration and clients without their own compaction (R1123)

- **Where it runs.** R914 applies to OpenAI/Ollama handler paths and to generic
  `/api/chat` (OpenWebUI) before preflight/slot acquisition. Before R1123 the
  generic path skipped the optimizer, so OpenWebUI with a long history could
  receive 413 even with the mode enabled.
- **Mode.** The default remains `mode=off`; for OpenWebUI the simplest choice is
  `mode=on`. For `mode=auto`, `clientsAllow` must match the client name. The
  OpenWebUI backend may send no `X-Client-Name` by default (and its User-Agent
  may be `aiohttp`): set `X-Client-Name: OpenWebUI` in OpenWebUI connection
  settings and add `OpenWebUI` to `clientsAllow`.
- **Cost of compaction.** `policy=trim` is deterministic and calls no model.
  `policy=hybrid` + `summary=async` makes background summary calls; their tokens
  are visible in runtime fields `summaryInputTokens`/`summaryOutputTokens`, but
  are not yet part of the R1123 per-call ledger.
- **413.** When the optimizer is off, the refusal remains 413 but now includes
  human-readable `error`/`message`/`detail` plus the machine `code`; a client can
  show an understandable message and still parse the code.

## Parameters

| JSON field | Default | Meaning |
|---|---|---|
| `mode` | `off` | Mode from the table above. |
| `policy` | `trim` | `trim` — deterministic trimming without model calls; `hybrid` — trim plus background summary (when `summary=async`). |
| `summary` | `off` | `off` or `async`: with `policy=hybrid`, dropped messages go to a background model call; `policy=trim` does not use summaries. |
| `executor` | `same_backend` | Who compacts: the request's backend/model, or a dedicated one with `backend`/`model`. An unavailable dedicated backend falls back to `same_backend`. |
| `backend` | empty | Required for `dedicated`: backend id with the `optimizer` label in `Labels`. |
| `model` | empty | Required for `dedicated`; the model must be loaded on that backend, otherwise fallback. |
| `window` | `0` | Window for the budget/executor in tokens; 0 → automatic: from request/loaded window/config. |
| `maxPromptTokens` | `0` | Hard prompt budget; 0 → automatic (window minus reserve). Example for the second stand: 96000 for Cline's client window. |
| `triggerPct` | `100` | Percentage of the budget at which compaction starts; 100 → only at overflow. |
| `targetPct` | `80` | Target percentage of the budget after compaction; must be below `triggerPct`. |
| `reserveTokens` | `1024` | Room reserved for the answer. |
| `keepRelevancePct` | `80` | 40–99; 100 is forbidden, above 90 warns. In `trim` it caps the target (60 trims deeper than 80); in `hybrid` it sets the summary budget (80% of source tokens), hard-fitted into the window. |
| `toolTrimChars` | `1200` | Cap for long tool output (head + tail); 0 → leave untouched. |
| `ttlSec` | `1800` | Lifetime of a session in memory; checked on access; after expiry context is rebuilt from the client's current history. |
| `maxSessions` | `512` | LRU limit for sessions in memory. |
| `clientsAllow` | `[]` | Client allowlist (comma-separated in WebUI); `auto` requires a non-empty list. |
| `clientsDeny` | `[]` | Client denylist; takes precedence over allowlist. |
| `maxCompactionsPerTurn` | `0` | Limit on applied compactions per turn (by the last user-message fingerprint); 0 → no separate limit. |

Validation rejects 100% `keepRelevancePct`, `targetPct >= triggerPct`, unsupported
modes/policies, empty `backend`/`model` for `dedicated`, and negative budgets.
Non-blocking warnings are shown for `keepRelevancePct > 90`, empty allowlist with
`auto`, `summary` on `same_backend`, and for the non-working combinations
`summary=async` with `policy=trim` and `policy=hybrid` with `summary=off`.

## Summary and sessions (C2)

- **When a summary runs.** Only with `mode=on|auto`, `policy=hybrid`,
  `summary=async` and a changed trim plan. Messages dropped from the prefix go to
  a background call of the selected model; the client response does not wait for
  that call. For a real HTTP request the call starts after that request's context
  is done, so with `same_backend` it does not take the slot from the current
  response. Until the summary is ready, the marker and deterministic trim apply.
- **Application.** A ready summary is tied to the hash of the dropped prefix and
  is appended to the system message on the next request with the same prefix. No
  second system message is created (cppworker crashes on two). A changed dropped
  prefix invalidates the old summary and starts a new one.
- **Budget.** `keepRelevancePct` sets the upper bound of summary tokens (percentage
  of the dropped chunk). The summary input is truncated if needed so that
  `prompt + max_tokens + reserve` fits the executor window; the client keeps the
  full history.
- **Executor.** `same_backend` uses the request's backend/model. `dedicated`
  requires a healthy backend with the `optimizer` label and a loaded `model`;
  otherwise it falls back to `same_backend` and emits runtime
  `summaryFallbacks`/`lastSummaryFallback`. The internal call goes directly to
  cppworker, bypassing self-proxy, guard and the retry tracker; it never recurses
  into the optimizer.
- **Sessions.** In `auto`/`on` a session is created/updated on every request —
  C3 needs this to compare message counts between turns; `shadow` creates no
  sessions. They live in memory only, bounded by TTL/LRU; after a restart no
  context remains. The public id is a short key hash. The WebUI/API list shows
  metadata and summary state (`none/pending/ready/failed`), never the summary
  text. An administrator can close one session or all.
- **`maxCompactionsPerTurn`.** Limits the number of applied compactions for one
  turn (fingerprint of the last user message). A new turn resets the counter;
  0 means no separate limit.
- **Summary language.** The instruction to the executor is sent in English:
  local `Qwen3-4B-Instruct-2507` returned an empty `content` for the Russian
  instruction. The model is asked to keep the language of the excerpt; the
  summary header is always Russian. This does not change the WebUI/help language.
- **Failures.** The summary error code is stored in the session (`summaryError`)
  and the text is never logged. A retry for the same dropped prefix is allowed
  only on a new turn; the same turn does not start a paid retry loop.

## Preview (dry-run)

The WebUI “Preview” button and `POST /api/v1/context-optimizer/preview` are
available only to an administrator. Request:

```json
{
  "path": "/v1/chat/completions",
  "client": "Cline",
  "window": 4096,
  "sessionId": "optional public id hash",
  "body": { "model": "...", "messages": ["..."] },
  "config": "optional complete config; otherwise the current one"
}
```

`body` may be an object or a JSON string. `config` from the WebUI form allows
checking unsaved values. The plan is always computed with mode forced to `on`
(otherwise `mode=off` would make the preview empty), but the response honestly
reports `configuredMode`, `clientAllowed` and `wouldApply`. Message and summary
text are returned only in this admin response; the “In-memory sessions” block
still hides them. The preview never generates or starts a summary: it shows only
an already cached summary of the selected session whose prefix hash matches the
dropped prefix. `wouldFit` and `summaryBody` show whether it would fit the budget
and what the body would look like.

Preview changes no config, sessions, audit or runtime counters. Without
`sessionId`, `summary.state` is `none` / `not_needed` / `disabled`, and
`wouldSchedule` shows whether a summary would be requested on a live request.

## Relevance and self-compaction (C3)

- **Victim selection.** Before dropping, indivisible units are sorted by score:
  freshness + overlap with the latest question (words and character 4-grams,
  stopwords ignored) + role − size. Units with the lowest score are dropped
  first. System, the new question, the last two user turns and whole tool groups
  are protected; ties drop the older unit, so the plan is deterministic and
  idempotent. No message text enters the plan or logs.
- **Client-side compaction.** The optimizer yields when any signal fires:
  `X-Client-Compaction` header (any value except `0/false/no/off`); a
  system/assistant message whose trimmed start begins with `summary`,
  `compressed`, `compression`, `compacted` or `сводка`; or a smaller message
  count between requests in the same session key. The balancer's own marker
  `[context compacted by balancer ...]` and summary header
  `[сжато балансером ...]` are not treated as client compaction.
- **Reaction.** Runtime `selfCompactionDetected` grows and `lastSkipReason`
  becomes `header|marker|history_shrunk`. In `auto` the client is remembered
  until `TTL` expires; later requests from that client are not processed, and
  `GET /api/v1/context-optimizer` shows a warning with the client name. In `on`
  the current request is skipped and the global mark is also visible in
  warnings. In `shadow` the header/marker is recorded, but no session/client
  mark is created. `history_shrunk` compares the original client history's
  message count, not the body after trim.
- **Preview.** If the body contains a client marker, the response carries
  `skipReason`/a warning and `wouldApply=false`: the live optimizer would yield.
- **C4 hardening.** Tests cover the concurrent `maxSessions` bound, TTL cleanup,
  sessions and self-compaction marks not surviving a restart, the sticky session
  key across backends and separation of distinct session ids. There is still no
  persistence: with several balancers each process keeps independent sessions and
  summaries.
- **Quality check (2026-12-19).** On local
  `Qwen3-4B-Instruct-2507-Q4_K_M`, 10 synthetic “question about an old topic”
  scenarios ran with `mode=on`, `policy=trim`, `summary=off`, a 600-token budget.
  The old fact survived and irrelevant filler was dropped; exact answers were
  10/10, with 136–152 prompt tokens after trim. Runtime: `calls=10`,
  `applied=10`, `tokensSaved=59690`. Config was restored to `mode=off`, sessions
  cleared, and the model unloaded.

## Reference profiles

These are starting points, not gospel; verify on measurements.

- **8 GB / 8–32k:** `policy=trim`, `summary=off`, `executor=same_backend`,
  `maxPromptTokens=0`, `triggerPct=100`, `targetPct=80` — compact only when
  window growth is impossible/blocked. For proactive budget trimming, set
  `maxPromptTokens` below the window (for example 7168 with an 8192 window) or
  `triggerPct` below 100. Enable async summarization on this class only
  deliberately: with `same_backend` it competes with the primary request.
- **Second stand (2×A10 24 GB, server window 131072, Cline 96k):**
  `window=131072`, `maxPromptTokens=96000`, `triggerPct=85`, `targetPct=70`.
  `summary=off` or `async`; for `async`, use `executor=dedicated` with a backend
  labeled `optimizer` and a loaded summary model (an idle 8-GB node can be used).
  Start with `shadow`. These values follow the [second stand summary](model-tuning-reference.md).
- **High-end stand (80+ GB / 1M):** budget 0, `triggerPct=60–80`,
  `targetPct=40–60`, a dedicated executor and `summary=async`; verify quality and
  prefill cost. Summarization remains lossy regardless of hardware.

## Management and verification

1. Sign in as administrator and open WebUI → Settings → Context optimizer.
2. Choose `shadow` on first enablement and click Save.
3. Open the block again or click Reload: status shows mode, stage, storage,
   warnings and recent audit entries. Audit records time, actor, action and
   changed fields; it never contains chat text and never logs the API token.
4. Check the API:
   ```bash
   curl -s -H 'X-API-Token: <token>' http://<host>:18081/api/v1/context-optimizer | jq
   curl -s -H 'X-API-Token: <token>' http://<host>:18081/api/v1/context-optimizer/sessions | jq
   ```
   The session list contains no chat/summary text — only the id hash, source,
   model, client, counters and summary state.
5. To disable completely, select `off` and save. Do not rely on deleting the file
   alone: the running process keeps the config in memory.
6. In the WebUI block you can close one session or all; this does not change
   configuration and does not touch the client's history.

Automated checks:
```text
go test -tags llama_stub ./internal/contextopt ./internal/balancer ./internal/api ./cmd/balancer
node webui/tests/context-optimizer-r914.test.js
```

## Limitations

- There is no synchronous summarization: `summary` allows only `off|async`. A
  summary is applied from the next request with the same dropped prefix; until
  then deterministic trim is used.
- Summarization is lossy and irreversible. The summary input is truncated when
  needed to fit the executor window; the client keeps the full history.
- `dedicated` requires the `optimizer` label and a loaded model. If unavailable,
  `same_backend` is used and `summaryFallbacks` grows; this is visible in runtime,
  but there is no separate WebUI warning.
- Sessions and TTL/LRU live only in process memory; TTL is checked on access (no
  background timer), and a restart clears everything. Summaries are never written
  to disk or included in logs/API.
- History-shrink self-compaction is tracked only in `auto`/`on`: `shadow` must
  not create state. Marker detection is a start-of-message heuristic; a client
  without a stable session key may not be recognized. The `auto` disable mark
  lasts until TTL (or config reset/restart); there is no separate "clear block"
  button yet, and the warning with the client name is visible in settings.
- The preview does not generate a new summary and calls no model: it shows only
  the plan and an already cached summary of the selected session. The
  `context_optimizer` section in `/api/v1/diag/summary` is present (without chat
  or summary text). Use shadow, runtime statistics, the session list and
  `/api/v1/context-optimizer` for observation.
- Proactive trimming requires an explicit `maxPromptTokens` or `triggerPct < 100`;
  with `maxPromptTokens=0`/`triggerPct=100` the optimizer acts only when window
  growth is impossible/blocked (R493 window decision).
- The guard checks the original client history; the plan preserves the last two
  user turns, system messages and whole tool groups. This prevents false 409s but
  does not replace the existing guard.
- Budgets and per-stand profiles are configured manually for now; authored presets
  will follow measurements.

## Related documents

- [Plan and owner decisions](../plans/archive/2026-11-27-context-optimizer.ru.md)
- [Model tuning reference](model-tuning-reference.md)
- [Second stand analysis](../plans/archive/2026-11-16-second-stand-qwen38-speed.md)
- [R910: model, ownership and capacity](../plans/archive/2026-12-18-r910-model-policy.md)
