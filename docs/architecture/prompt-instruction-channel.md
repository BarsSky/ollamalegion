# Model-facing prompt instruction channel

**Status:** P1/R1065, 2026-12-21. Channel contract and movement of dynamic
bridge policies into system; client messages and tool results are unchanged.

**Related:** [AGENTS.md](../../AGENTS.md), [Agent Tool Contract](agent-protocol-contract.md),
[Loop Safety Contract](loop-safety-contract.md),
[agent loop diagnostics](agent-loop-diagnostics.md).

## 1. Rule

Model-facing content has three different sources:

1. **Client messages** (`user`, `assistant`, `tool`, client `tool_calls` and
   results) — passthrough. The bridge does not substitute them and does not
   add service instructions to them.
2. **System policy** — the only channel for operator/bridge instructions:
   output format, tools, loop/turn policy, schema repair, reset explanation.
   Such text is appended only to the existing system message (or creates a
   system message) via `appendSystemPolicyR1065`.
3. **Model output** — parsed and, when needed, repaired on its own layer; the
   repair instruction is also system, not user/tool.

Service markers and fake user/tool messages are forbidden:
`[BRIDGE GUIDANCE …]`, `[BRIDGE RESET R891]`, "bridge service instruction" in
history, and any new markers of that class. Qwen4-like models recognise such
text as an injection and refuse to follow it.

## 2. Inventory (2026-12-21)

| Source | Purpose | Channel | Status |
|---|---|---|---|
| R887 (`repairLoopHistoryR887`) | removes synthetic R776 guard and collapses repeated failed pairs | prompt-only, adds no messages | guidance removed in R1063; R1098 strips legacy markers from old history |
| R891 (`withResetPolicyR891`) | clean_reset/continuation explanation | system | `[BRIDGE RESET R891]` removed in R1064; R891 off |
| R445 (`clientErrorHintsR445`) | client errors (e.g. old_text conflict) | system via helper | P1/R1065 |
| R455/R456/R457 (`clientToolGuidanceHint…`) | last command failed / repeated call / file body as text | system via helper | P1/R1065 |
| R1049 (`injectStrictAssistantPolicyR1049`) | strict policy based on actual tools | system via helper | P1/R1065; R1099 made core capability-only |
| R1099 `X-OllamaLegion-Adapter-Hint` | Cline/PowerShell refinement for strict policy | system via helper; strict + tools only | wording lives in `internal/agentadapter`, not core |
| R832 (`injectTurnGuardHintR832`) | empty continuation without a tool call | system via helper | P1/R1065 |
| `appendToolRepairInstruction` | schema violations for a retry generation | system via helper | P1/R1065 |
| R1053 (`applyTaskContractR900`) | task contract after explicit compaction metadata | system (balancer) | explicit adapter metadata; not text heuristics |
| `injectJSONInstruction`, thinking/tools preamble | answer format and tool contract | system | format/protocol, not hidden policy |

`[TASK RESUMPTION]` and `Continue` in history are Cline client messages; the
bridge does not create them and leaves them as history. R887 may recognise
them for cleanup but neither rewrites nor adds them.

**R1098 (2026-12-22):** the current code no longer emits `[BRIDGE GUIDANCE]`
or `[BRIDGE RESET]`, but old Cline histories may still contain those blocks
(for example from the R887 injection into a user message).
`stripLegacyBridgeBlocksR1098` removes the service tail from user/tool messages
before prompt rendering; assistant/system messages are not rewritten. This is
not a new injection or client-data removal — only legacy-patch cleanup in the
model-facing prompt.

**R1099 (2026-12-22):** Cline/PowerShell specificity (`here-string @'...'@`,
`python -c`) was removed from core R1049. Its wording lives in
`internal/agentadapter/cline_adapter.go`; the balancer encodes it into
`X-OllamaLegion-Adapter-Hint` only for strict-assistant tool requests after an
explicit Cline detector. The worker adds the hint to system only when
`StrictAssistant=true` and `tools[]` is non-empty; R1049 policy stays enabled
and capability-aware, and other agents receive no hint. Any incoming header is
cleared by the balancer and set only from the adapter.

## 3. Invariants

- **P1-1:** bridge policy never appears in user/tool messages.
- **P1-2:** system policy is appended via `appendSystemPolicyR1065`; it keeps
  the existing system message and does not duplicate text already present.
- **P1-3:** client messages, tool definitions, arguments, and results pass
  through without semantic substitution.
- **P1-4:** service text does not expose internal change numbers in
  model-facing form (R832); numbers stay in code/logs/CHANGELOG.
- **P1-5:** task state/compaction uses explicit adapter metadata only (P-3).
- **P1-6:** the actual prompt is checked by a capture test/`prompt-last`;
  Qwen4 compatibility is a separate live check, not a substitute for tests.

## 4. Checks

- `TestR1063_PromptHasNoBridgeGuidanceInjection` — R887 adds no
  `[BRIDGE GUIDANCE]`.
- `TestR1098_StripsLegacyBridgeServiceTextFromHistory` — old
  `[BRIDGE GUIDANCE R887]`/`[BRIDGE RESET R891]` blocks are removed from the
  user/tool prompt history; assistant replies and system are unchanged.
- `TestR891_FirstRequestResetsAndDropsHistory`, `TestR891_ContinuationKeepsOnlySuffix`
  — reset explanation is system-only; no marker in messages.
- `TestR1099StrictPromptIncludesAdapterHint`, `TestR1099AdapterHintOnlyForStrictToolRequests`,
  `TestR1099ClineStrictGetsAdapterHint`, `TestR1049CorePolicyHasNoClineShellSyntax`
  — the Cline hint reaches strict prompts, non-Cline/non-strict requests do not
  get it, and core R1049 contains no Cline/PowerShell constructs.
- `TestR1065_SystemPolicyChannelOnly`, `TestR1065_SystemPolicyCreatesSystemBeforeUser`,
  `TestR1065_TurnGuardHintStaysInSystem`, `TestR1065_ToolRepairInstructionStaysInSystem`
  — helper preserves user/tool and does not duplicate policy.
- Live on the current stand (Qwen3.8): after R887 the actual `prompt-last.txt`
  has no `[BRIDGE GUIDANCE`; `[BRIDGE RESET R891]` is absent from user/tool.

**Open:** Qwen4 on the second stand has not been checked (the stand is not
touched without a separate decision); R891 remains off.
