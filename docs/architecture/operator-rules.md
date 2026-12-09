# Operator rules (balancer behaviour registry)

Date: 2026-11-02. Why this file exists: **a rule that lives only in code and only
in a test is lost at the next edit.** Live case R385: the rule "a request with a
larger window raises the model" was replaced in R301 by the opposite ("streaming
does not grow the window"), and the tests locked the replacement in - the tests
were green while the operator requirement was broken.

This file lists the RULES the operator stated explicitly. Each one must have a
test, and the reference to that test is checked by the steward
`internal/balancer/operator_rules_steward_test.go`: deleting/renaming a test or
removing a rule without a test is forbidden - CI fails.

## How to use

- Changing behaviour that touches a rule obliges you to **explicitly** update the
  rule row (text and/or test) in the same commit. Silently cancelling a rule is
  forbidden.
- New operator requirement -> a new `OR-N` row + a test.
- If a rule is temporarily disabled (flag/policy), that is written in the rules,
  not left only in the code.

## Registry

| ID | Rule | Where it lives | Test |
| --- | --- | --- | --- |
| OR-1 | A request that needs a LARGER window than loaded raises the model by reload - both streaming and non-streaming - if the model supports it and there are no active streams/reload. The answer while reloading: 503 + Retry-After + "required/loaded" numbers. The refusal "raise the window in the model card" remains only when growth is forbidden or physically impossible. | `internal/balancer/stream_growth.go`, `internal/balancer/growth_stream_guard.go` | `TestR385_StreamingGrowsInsteadOfServing` |
| OR-2 | Exactly ONE terminator per stream: SSE - a single `data: [DONE]` as the last event, NDJSON - a single final `{"done":true}`. A second terminator after the reason frame is forbidden. | `internal/balancer/terminal_frame.go`, `internal/balancer/stream_abort_frames.go` | `TestR384_StallAbortEmitsExactlyOneTerminator` |
| OR-3 | A degenerate layout (`layout_degraded`) is healed automatically: restart rpc-server of donor nodes + reload the idle model, with cooldown and attempt limit. Healing does not break live streams. | `internal/balancer/layout_heal.go` | `TestR383_PollerTriggersHeal` |
| OR-4 | A layout node that did not accept the load (readiness gate) is NOT handed to the bridge on that load: otherwise llama.cpp crashes with SIGSEGV in cgo and the worker restarts. | `internal/cppbackend/load_without_unready_node.go` | `TestR380_UnreadyNodeIsNotHandedToBridge` |
| OR-5 | A layout donor does not hold its own model copies: its VRAM is given to the master's layers. A load/reload refusal on a donor is normal, not a failure. | `internal/balancer/donor_exclusive.go` | `TestR304_ModelLoadRefusedOnDonor` |
| OR-6 | Saving a model profile from the WebUI does not zero fields absent from the form (kvCacheType, flashAttn, parallel, per-model timeouts, etc.). A profile is a merge, not a replacement. | `internal/api/handlers_cppworker_profiles.go` | `TestMergeProfileUpdate_WebUISaveKeepsEverythingElse` |
| OR-7 | The window declared by the operator (model profile) is stronger than the env auto-growth ceiling; the env ceiling only protects against growth from a client request. The physical limit (GGUF/VRAM) is checked separately and named by its own reason. | `internal/balancer/nctx_declared.go`, `internal/balancer/nctx_ceiling_source.go` | `TestR267_ResolverUsesDeclaredWindowNotEnvCeiling` |
| OR-8 | Cancellation by the `request_id` given to the client works: the balancer stamps its id into every outgoing inference request, so the worker finds the generation by it. | `internal/balancer/upstream_request_id.go` | `TestR376_StampSetsHeader` |
| OR-9 | The stream silence watchdog must close the stream with a reason and a terminator instead of waiting for the client timeout. Thresholds are set by `LB_STREAM_STALL_ABORT_SEC` / `LB_STREAM_FIRST_FRAME_ABORT_SEC`. | `internal/balancer/stream_stall.go` | `TestR298_StallWatch_MidFrameFires` |
| OR-10 | Auto-continue of a truncated answer is an operator OPTION (`LB_AUTO_CONTINUE_ON_TRUNCATION`, off by default). An agent turn is never continued: the client drives the dialogue. | `internal/balancer/auto_continue.go` | `TestR187_AgentTurnForbidsAutoContinue` |
| OR-11 | Window for an agent request without `num_ctx`: the balancer adds an output reserve (`LB_AGENT_OUTPUT_RESERVE_TOKENS`, 4096 by default). Disabled by a single variable `LB_NCTX_GROW_FOR_AGENTS`; disabling must be backward compatible. | `internal/balancer/preflight_agent_window.go` | `TestR253_GrowForAgentsDisabledIsBackwardCompatible` |
| OR-12 | Hard blocking by VRAM/RAM/disk is an option (`LB_RESOURCE_LIMITS_HARD_BLOCK`, soft mode with a warning by default); enabling the flag must restore the previous hard behaviour. | `internal/balancer/slot_manager.go` | `TestR118_HardBlockFlagRestoresOldBehaviour` |

## What the steward checks

1. Every `OR-N` rule row references at least one existing test.
2. Every `Test...` mentioned in this file actually exists in the repository -
   renaming or deleting a test breaks CI and requires updating the rule.

Thus "a rule without a test" and "a test without a rule" become visible in one
commit instead of a month later in an operator complaint.