# JSON Schema validation contract

**Status:** V1/R1067, 2026-12-21. All declared tools with a parseable schema are
validated; `strict:true` is a client hint, not a server-validation switch.

**Related:** [AGENTS.md](../../AGENTS.md), [Agent Tool Contract](agent-protocol-contract.md),
[model-facing prompt channel](prompt-instruction-channel.md).

## 1. Rule

Before delivering `tool_calls` to the client, the worker checks the arguments
of each known tool against its declared JSON Schema. An invalid call is never
delivered: one repair attempt is made when safe, then an explicit protocol/
surface error is returned.

- Client `tools[]`, names, descriptions, and schemas are not rewritten.
- `strict:true` neither weakens nor enables validation: validation is shared.
- Unknown tool names are handled by the existing declared-tool filter, not
  guessed from a schema.
- Validation does not substitute argument semantics or invent fields.

## 2. Supported subset

Validated:

- `type`: string or array of strings (for example `["string","null"]`);
- `enum`, `const`;
- `properties`, `required`, `additionalProperties:false`;
- `items` for arrays;
- `anyOf` (at least one branch), `oneOf` (exactly one branch).

Not supported and **not guessed**: `allOf`, `$ref`, `pattern`, numeric/string
bounds (`min*`/`max*`), `format`, schema-form `additionalProperties`,
conditional `if/then/else`. Only the supported part is checked; this is a
documented limitation, not a claim of full JSON Schema.

## 3. Flow

1. The model produced output.
2. The surface parser extracted `tool_calls` (protocol shape transformations
   are allowed; semantic substitution is not).
3. `toolCallViolationsR1067` validates all known tools.
4. On violations:
   - when `emittedLen==0 && !anyStreamed` and
     `CPPWORKER_STRICT_ARGS_RETRY` is enabled (historical name; shared retry
     switch) — one repair attempt with the system instruction from
     `appendToolRepairInstruction`;
   - validation is then repeated;
   - if violations remain (or retry is unavailable) — an **explicit error** is
     returned and `tool_calls` are not delivered.
5. Valid calls proceed normally.

## 4. Error shape

- `/api/chat` nonstream: HTTP 422, JSON `{error, code:"tool_schema_invalid",
  model, violations}`.
- `/api/chat` tools stream: NDJSON error frame (`done:true`,
  `done_reason:"error"`, `error`, no `tool_calls`).
- `/v1/chat/completions` nonstream: HTTP 422, OpenAI-style
  `{error:{message,type,code}, violations}`.
- `/v1/chat/completions` stream: SSE error frame `finish_reason:"error"` with
  `error`/`code`, then `[DONE]`, no `tool_calls`.

The error carries paths/reasons, not raw client arguments. `strict:true`
retains its client structured-output meaning, but is no longer the only
validation gate.

## 5. Checks

- `TestV1_NonStrictToolValidated` — a non-strict tool with `required` is
  validated.
- `TestV1067_TypeArrayAndOneOf` — type arrays and exact `oneOf` semantics.
- `TestR247_StrictViolations`, `TestR247_AnyOfAccepted` — required/type/enum/
  items/additionalProperties/anyOf.
- `TestV1067_ExplicitErrorWritersDoNotEmitToolCalls` — 422/NDJSON/SSE errors
  contain no `tool_calls`.
- `TestV1067_...` / full `go test -tags llama_stub ./cmd/cppworker`; live
  verification is performed on the current stand after rollout.

## 6. Open

- `CPPWORKER_STRICT_ARGS_RETRY` keeps its historical name; D1 or a separate
  change decides whether the retry switch needs renaming or an alias.
- A forced-invalid model output is not deterministic; the contract and error
  paths are covered by unit tests, while live verification is performed on the
  next real invalid call.
