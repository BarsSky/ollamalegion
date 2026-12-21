# Canonical Agent Tool Contract: protocols, adapters, and no agent-specific patches

**Status:** effective 2026-12-21. **Normative document.**  
**Related:** [AGENTS.md](../../AGENTS.md),
[tracking plan](../plans/2026-12-21-agent-protocol-rules.ru.md),
[agent loop diagnostics](agent-loop-diagnostics.md).

---

## 1. Why this contract exists

OllamaLegion sits between different agents and different model APIs. Patching a
single agent in shared core code has already created contradictory behaviour:

- R900 task restoration inferred a new task from Cline compaction text and
  injected a contradictory `<TASK CONTRACT>` into the model's system prompt;
- R1051 merged `commands[]` according to Cline `run_commands` semantics and
  silently rewrote tool arguments;
- R1050/R898 stopped an exact loop but did not explain why the model entered it;
- R1049 added a strict instruction that could not repair a poisoned context.

**Main principle: protocol first, agent second.**

---

## 2. Standards landscape

There is no single standard covering the whole path
client → agent → LLM → tool. Different layers must not be confused.

| Layer | Standard / format | Covers | Does not cover |
|---|---|---|---|
| Model tool calling | OpenAI Chat Completions / Responses (`tools`, `tool_calls`, `tool_call_id`, `function_call_output`) | Defining functions, calls and results for models; widely emulated | Agent tool names/semantics, compaction format, shell cwd/concurrency |
| Model variants | Anthropic Messages (`tools[].input_schema`, `tool_use`, `tool_result`); Ollama native `/api/chat` | Their own tool/tool-call shapes | Not a single cross-vendor wire format; needs a surface adapter |
| Tool access | [MCP Tools](https://modelcontextprotocol.io/specification/2025-06-18/server/tools): `tools/list`, `tools/call`, JSON Schema `inputSchema` | Tool discovery and invocation, argument schema | Model chat protocol; execution semantics (cwd, permissions, parallelism) |
| Editor ↔ agent | [ACP](https://agentclientprotocol.com/protocol/v1/overview) (JSON-RPC) | Sessions, tool calls, permissions, event streaming | A specific LLM server `/api/chat` format |
| Agent ↔ agent | [A2A](https://a2a-protocol.org/latest/specification/) | Task delegation, task states, streaming | LLM tool-call wire format |

References:

- OpenAI function calling: <https://platform.openai.com/docs/guides/function-calling>
- Anthropic tool definitions: <https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools.md>
- MCP Tools: <https://modelcontextprotocol.io/specification/2025-06-18/server/tools>
- ACP: <https://agentclientprotocol.com/protocol/v1/overview>
- A2A: <https://a2a-protocol.org/latest/specification/>

Conclusion: OllamaLegion needs its **own canonical contract** and **protocol
adapters**, not a guess about one client's behaviour.

---

## 3. Layers and ownership

```text
Agent/client (Cline, Roo, OpenHands, Claude Code, Codex, ...)
   │  surface: OpenAI Chat / OpenAI Responses / Ollama native / Anthropic / ...
   ▼
Protocol/client adapter          ← only place for agent-specific details
   │  (session/task metadata, compaction events, special tool surfaces)
   ▼
OllamaLegion canonical layer     ← agent-agnostic
   │  messages, tool definitions, tool calls, results, explicit metadata
   ▼
cppworker / llama.cpp / Ollama   ← model and its template
```

The client/tool executor performs client tool calls and returns results. For
explicitly declared **balancer-owned** model tools, the balancer is the
executor (§6.4); otherwise core does not execute client tool semantics and
must not assume them.

| Component | Owns | Must not know |
|---|---|---|
| Client/agent | Its tools/schema, execution, compaction, cwd, permissions | Internal balancer R-flags |
| Adapter | Surface format, tools/messages normalization, explicit task/session signals | Model routing beyond what the contract needs |
| Canonical layer | Message/tool invariants | Names such as `run_commands`/`editor`, `Summarize this session...` |
| cppworker/model | Prompt assembly from declared tools, model output parsing | A specific client's execution semantics |
| Tool executor | Actual cwd/permissions/concurrency | How the balancer assembles prompts |

---

## 4. Canonical contract

### 4.1. Request

- `protocol` surface (`openai-chat`, `openai-responses`, `ollama-native`,
  `anthropic-messages`, ...);
- `model`;
- `messages[]`: roles, content, tool calls, tool results, `tool_call_id`;
- `tools[]`: `name`, `description`, `input_schema` (JSON Schema);
- `tool_choice` and protocol-specific fields as-is;
- `metadata` when explicitly supplied: `task_id`, `session_id`, `compaction`,
  `continuation`, adapter version.

`metadata` **must not be derived from message text**. If the client did not
send it, it is absent.

### 4.2. Invariants

| ID | Invariant |
|---|---|
| I-1 | Client `tools[]` (name, description, JSON Schema) reach the model without semantic substitution. |
| I-2 | Only protocol-required shape fields change (for example `arguments` string ↔ object). |
| I-3 | `tool_call_id`, names, and order of tool calls/results are preserved. |
| I-4 | Argument semantics are not rewritten: no `commands[]` merging, `cd` normalization, path replacement, or “improvements”. |
| I-5 | JSON Schema validation returns an explicit error; invalid calls are not silently turned into valid ones. |
| I-6 | Context/task state is not inferred from text (`Summarize this session...`, `Context summary:`, `[Bot tool calls]`, etc.). |
| I-7 | Task/compaction/continuation sources are explicit metadata or an adapter that knows the protocol; otherwise no injection. |
| I-8 | Guards (loop guard, repeats, history trimming) are safety nets, not root-cause fixes, and do not alter tool semantic payloads. |
| I-9 | Every prompt-context mutation has a name, observability, and an explicit condition/switch. |
| I-10 | A tool/context-path change is tested on at least two protocols/agents. |
| I-11 | A streaming adapter does not emit content after the text part is closed: any tail/notice goes as a normal content delta before the final `done` frame, not in its `message.content`. |
| I-12 | Explicitly enabled balancer-owned model tools may be added to the model-facing set. The result is exactly the union of the client's tools and the eligible balancer-owned tools: client names/descriptions/schemas are preserved, each server tool is added once, and none is dropped or duplicated. A client-owned tool with the same name suppresses that injection set. |

### 4.3. Errors

Protocol/validation errors must be visible: code, field, reason, `request_id`.
A call must not be silently “fixed” into a different meaning.

---

## 5. Context and task state

### 5.1. Forbidden

- treating a message count as a new-task signal (a compaction summary request
  may have exactly system+user and `tools=0`);
- extracting a task goal from a summary/compaction text;
- placing old summary fragments into `User clarifications` as if they were the
  user's words;
- treating a contract that contradicts the current request as authoritative.

### 5.2. Allowed

- receiving `task_id`/`session_id`/capability flags from an adapter;
- identifying Cline compaction inside the **Cline adapter** and passing a
  normalized `compaction`/`continuation` event;
- using task state only as an explicit, logged feature; if the signal is
  missing, do not intervene.

### 5.3. Live failure example (R900)

The captured model prompt contained:

```text
<TASK CONTRACT — authoritative>
Original request: Summarize this session for continuation. Be concise and factual.
```

while the real task was `app.py` under `D:\docker_view_reg\hub-server`. Cline's
summarization request (`tools=0`, two messages) was treated by R900 as a new
task. Adding another Cline text filter in core would repeat the same mistake;
the fix is explicit metadata/adapter or no injection.

---

## 6. Tool definitions and calls

### 6.1. Allowed

- format normalization for the target surface;
- JSON Schema validation with explicit errors;
- preserving IDs, order, names and arguments;
- capability-aware instructions built from the actual `tools[]` (for example,
  “use one of the declared file tools” without naming absent tools).

### 6.2. Forbidden

- naming tools absent from the client's `tools[]`, except the explicitly
  declared balancer-owned tools in §6.4;
- renaming/substituting a client tool;
- merging, splitting, or rewriting arguments semantically;
- silently modifying `commands[]`, `cd`, paths, `patch`, `content`, etc.;
- treating `editor`/`run_commands` as platform-wide names;
- assuming MCP/agent standards define shell cwd or concurrency — they do not.

### 6.3. Cline specifics

Cline-specific details (`editor`/`apply_patch`, `run_commands`, compaction
strings) belong only in the **Cline adapter**, never in core.

### 6.4. Balancer-owned tools (explicit exception)

Some tools are owned and executed by the balancer, not by the client. Current
examples are the image tools (`generate_image`, `list_image_models`) and the
UniMate tools (`list_animation_rigs`, `generate_animation`,
`get_animation_job`). They are a planned model-facing feature, controlled by
an explicit switch and a readiness gate: the corresponding worker must be
connected, healthy, and ready to execute the call. When that gate is false,
the request keeps only the client tools.

The exception is exact, not approximate:

- client `tools[]` are preserved; the model sees `client tools ∪ eligible
  balancer-owned tools`, no duplicates, no drops, no extra names;
- if a client already declares a tool with one of the balancer's names, the
  balancer's injection set is not added (the client executes it);
- calls to balancer-owned tools are executed by the balancer and are not
  forwarded to the client as an unexecuted tool call;
- `X-Image-Tool` / `X-Unimate-Tool` and the injected names are the
  observability evidence;
- on the generic `/api/chat` path this exception requires
  `LB_ONE_INFERENCE=1`; `/v1/chat/completions` has its own surface gate.
  With `LB_ONE_INFERENCE=0`, the historical generic path does not inject
  balancer-owned tools and that is not a mismatch;
- T1/R1066: the `client ∪ server` set is composed by one builder,
  `injectServerToolsR1066`, for both handler paths and generic `/api/chat`;
  surface injectors own only the `tools[]` wire format. `LB_ONE_INFERENCE`
  remains a hot operator switch: registry default `0`; on the current stand it
  was returned to `0` until T1b, because with `1` generic `/api/chat` with a
  UniMate target enters non-streaming `runImageToolLoopOllama` and loses
  R776/session headers.

Tests must cover the exact arithmetic (for example, 6 client tools + 3
UniMate tools = 9 model-facing tools), inspect the actual prompt, and check
that all 9 names are unique and present. A result of 8 or 10 is a defect.

---

## 7. Audit of existing workarounds

| Mechanism | Classification | Status / next step |
|---|---|---|
| R900 task contract | violated I-6/I-7: text-based task reconstruction | **fixed in core (R1053) and the Cline adapter (R1054)**: core accepts only explicit `taskContextR1053` metadata; without it — no-op; Cline specifics live in `internal/agentadapter` |
| R1051 merge `commands[]` | violated I-4: semantic argument rewriting | **removed from core (R1055)**: worker no longer merges commands; if a Cline adapter needs it, explicit adapter only, not core |
| R428 alias `write_file → editor` | violated I-1/I-4: silent tool renaming and argument rewriting | **removed from core (R1057)**: unknown calls are only dropped with an explicit reason; hints are generic |
| R1060 final `done` with content tail | violated I-11: text-delta after text-end reached the client; Cline showed `text part … not found` | **fixed (R1060)**: the tail/notice is emitted as a content delta before an empty `done` frame |
| V1/R1067 JSON Schema validation | I-5: invalid arguments must not be presented as a valid call | **fixed**: every tool with a parseable schema is validated; after a repair attempt an explicit 422/NDJSON/SSE error is returned with no `tool_calls`; see [schema-validation-contract.md](schema-validation-contract.md) |
| R84/R85 image and R953/R954 UniMate model tools | explicit balancer-owned model-tool exception; not a client-tool substitution | allowed only with switch + ready executor; union is exact (I-12); see §6.4 |
| R1050/R898 loop guard | safety net; violates I-8 only if used as root fix | keep as protection, do not close the cause with it |
| R1049 strict assistant | capability-aware policy; acceptable as opt-in | verify it does not replace task state; keep optional |
| R1047/R1048 | repair of **model output** (Qwen XML/JSON) at the parser layer | acceptable if tests are format-generic, not one-client-specific |
| R887/R455/R457 etc. | history-driven hints | R887 now only cleans guard text and failed pairs; [BRIDGE GUIDANCE] in user/tool messages was removed (R1063), because Qwen4 rejects such service text as injection. R455/R457 remain explicit system policy |

Full migration: [tracking plan](../plans/2026-12-21-agent-protocol-rules.ru.md).

---

## 8. Testing and conformance

Any tool/context-path change requires:

1. a failing fixture before the fix and a passing one after;
2. round-trip checks for tools definitions, messages, tool calls and results;
   only surface shape may change;
3. at least two protocols/agents:
   - OpenAI-compatible Chat/Responses;
   - Ollama native;
   - Anthropic Messages where supported;
   - MCP client/tool where affected;
4. prompt capture checks: no foreign task contract, stale summaries/commands, or
   substituted tool definitions;
5. negative tests: a summary request does not mutate task state; another
   agent's markers do not create a “new task”; an unknown tool is not replaced
   with a similar one;
6. server-owned tool tests: exact union of client and eligible balancer-owned
   tools (no drops/duplicates), including the actual rendered prompt when the
   worker template is involved;
7. documentation: RU/EN pair, links, CHANGELOG, plan checklist.

---

## 9. Observability

Logs/traces must answer:

- which adapter and protocol surface handled the request;
- which tool names/schemas arrived and left (without leaking secrets/content),
  including client-tool count, injected balancer-owned names and the total
  model-facing count (I-12);
- whether task metadata/compaction was explicit;
- which fields were transformed as protocol shape;
- which guard fired and why.

Do not log full user text by default; debug capture is a separate flag.

---

## 10. Migration plan

See [docs/plans/2026-12-21-agent-protocol-rules.ru.md](../plans/2026-12-21-agent-protocol-rules.ru.md).
The plan tracks R900/R1051 cleanup, adapters, conformance fixtures, and a
non-Cline live smoke test.

---

## 11. Standards

- OpenAI function calling: <https://platform.openai.com/docs/guides/function-calling>
- Anthropic tool definitions: <https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools.md>
- MCP Tools: <https://modelcontextprotocol.io/specification/2025-06-18/server/tools>
- ACP: <https://agentclientprotocol.com/protocol/v1/overview>
- A2A: <https://a2a-protocol.org/latest/specification/>
