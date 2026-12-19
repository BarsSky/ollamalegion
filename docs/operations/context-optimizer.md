# Context optimizer (R914): setup and management

**Status:** C0 — configuration, WebUI form, master off switch, diagnostics/audit
and help. Request body integration (C1) and summarization (C2) are still in
progress; until C1, saved settings do not change requests. The WebUI block says
so explicitly.

**Why.** Agent sessions grow to tens of thousands of tokens. On the second stand,
`Qwen3.8-27B` with a 131072 window and Cline with a 96k client window was sending
80–90k prompts per turn. The optimizer is meant to shrink the outgoing history by
budget before the client hits overflow, and to work both on 8 GB (deterministic
trimming only) and on stronger configurations (summaries on a dedicated
executor).

**It does not replace window growth.** The balancer still decides window growth
first. `context_guard` verifies the client's original history; once C1 lands, the
optimizer may only change the outgoing body and must stay consistent with the
guard. Session state and summaries are not persisted: memory only, TTL and LRU.

## Where to find it

WebUI → **Settings** → **Context optimizer**. The block is visible to every
signed-in user; only an administrator can change parameters (viewer fields are
disabled). Changes apply without restarting containers.

Configuration lives in `context-optimizer.json` next to `state.json`, in the
balancer's writable volume (usually `/app/data/context-optimizer.json`). Without
the file, defaults apply: `mode=off`. A broken file does not crash the balancer:
a warning is logged and defaults are used.

API (for automation and diagnostics; writes are admin-only):

- `GET /api/v1/context-optimizer` — config, defaults, stage, warnings and the
  latest audit entries;
- `PUT /api/v1/context-optimizer` — save the **complete** config;
- `POST /api/v1/context-optimizer/reset` — restore defaults (including `mode=off`).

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

## Parameters

| JSON field | Default | Meaning |
|---|---|---|
| `mode` | `off` | Mode from the table above. |
| `policy` | `trim` | `trim` — deterministic trimming without model calls; `hybrid` — trim plus summaries. |
| `summary` | `off` | `off` or `async`: summaries only between turns, not in the synchronous response. |
| `executor` | `same_backend` | Who compacts: the request's backend/model, or a dedicated one (`dedicated`) with `backend`/`model`. |
| `backend` | empty | Required for `dedicated`; a backend labeled `optimizer`. |
| `model` | empty | Required for `dedicated`. |
| `window` | `0` | Executor window in tokens; 0 → take it from the selected backend/model. |
| `maxPromptTokens` | `0` | Hard prompt budget; 0 → automatic (window minus reserve). Example for the second stand: 96000 for Cline's client window. |
| `triggerPct` | `100` | Percentage of the budget at which compaction starts; 100 → only at overflow. |
| `targetPct` | `80` | Target percentage of the budget after compaction; must be below `triggerPct`. |
| `reserveTokens` | `1024` | Room reserved for the answer. |
| `keepRelevancePct` | `80` | How much content to keep; 40–99, 100 is forbidden, above 90 almost nothing is compacted. |
| `toolTrimChars` | `1200` | Cap for long tool output (head + tail); 0 → leave untouched. |
| `ttlSec` | `1800` | Lifetime of session state in memory. |
| `maxSessions` | `512` | LRU limit for sessions in memory. |
| `clientsAllow` | `[]` | Client allowlist (comma-separated in WebUI); `auto` requires a non-empty list. |
| `clientsDeny` | `[]` | Client denylist; takes precedence over allowlist. |
| `maxCompactionsPerTurn` | `0` | Limit on compactions per turn; 0 → no separate limit. |

Validation rejects 100% `keepRelevancePct`, `targetPct >= triggerPct`, unsupported
modes/policies, empty `backend`/`model` for `dedicated`, and negative budgets.
Non-blocking warnings are shown for `keepRelevancePct > 90`, empty allowlist with
`auto`, `summary` on `same_backend`, and similar combinations.

## Reference profiles

These are starting points, not gospel; verify on measurements.

- **8 GB / 8–32k:** `policy=trim`, `summary=off`, `executor=same_backend`,
  `maxPromptTokens=0`, `triggerPct=100`, `targetPct=80` — compact only at
  overflow. Do not enable synchronous summarization on this class.
- **Second stand (2×A10 24 GB, server window 131072, Cline 96k):**
  `window=131072`, `maxPromptTokens=96000`, `triggerPct=85`, `targetPct=70`.
  `summary=off` or `async`; for `async`, use `executor=dedicated` with a backend
  and model for the summary (an idle 8-GB node can be used). Start with
  `shadow`. These values follow the [second stand summary](model-tuning-reference.md).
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
   ```
5. To disable completely, select `off` and save. Do not rely on deleting the file
   alone: the running process keeps the config in memory.

Automated checks:
```text
go test -tags llama_stub ./internal/contextopt ./internal/api ./cmd/balancer
node webui/tests/context-optimizer-r914.test.js
```

## Limitations

- Summaries are lossy and irreversible. Test `trim`/`shadow` first.
- Session state and summaries live in memory only; after a restart the context is
  rebuilt from the client's current history. This is a deliberate decision.
- There is no synchronous summarization in C0/C1; `summary` allows `off|async`
  only.
- In C0 the request body is not changed yet. Enabling modes takes effect after
  C1; the WebUI shows the stage notice.
- Budgets and per-stand profiles are configured manually for now; authored presets
  will follow measurements.

## Related documents

- [Plan and owner decisions](../plans/archive/2026-11-27-context-optimizer.ru.md)
- [Model tuning reference](model-tuning-reference.md)
- [Second stand analysis](../plans/2026-11-16-second-stand-qwen38-speed.md)
- [R910: model, ownership and capacity](../plans/2026-12-18-r910-model-policy.md)
