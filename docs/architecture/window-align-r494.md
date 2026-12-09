# Aligning the windows of copies of one model (R494)

This document closes an operator question about the A10 ×2 stand archive (2026-11-12):
"the monitor already pops up a notification suggesting a redistribution by models
and right now it is not correct… the same mechanism could implement a notification
with the ability to confirm a window increase, or write it in the balancer settings
and expose it for control through the webui for the balancer".

## 1. What was in the archive

| node | model | copy window | sessions | active |
|---|---|---|---|---|
| `cppworker-gpu-bundled-agent` (master) | Qwen3.8-27B-UD-Q4_K_M | 198656 | 1 | 1 |
| `A10-126` | Qwen3.8-27B-UD-Q4_K_M | 131072 | 0 | 0 |
| `WIN-I9`, `ASTRA-I9` | — | — | 0 | 0 |

One and the same model file, two different windows. Consequences from the balancer
logs:

```
session re-stick: the pinned copy does not cover the client window
R459: rebalance candidate rejected  (window 131072 < 198656)
no available backends with exclusions
```

That is, the second copy existed and was free — and useless for a live session,
because its window is smaller. From the outside this looks like "the balancer does
not use the second node".

## 2. The operator rule (verbatim)

> "if the copy is not busy with a session then take the alignment decision, but if
> it is busy and there is a backend with the needed window, then queue it there for
> processing"

Two different things follow from it, and they are implemented in different places:

1. **A busy copy** → the request waits for a slot of THIS copy or queues for another
   copy with the needed window. This is the R459 gate for the queue
   (`internal/balancer/unified_queue_gate.go`) plus the separation of "preference" /
   "window source" in `internal/balancer/availability_first.go`.
2. **A free copy** → the alignment decision may be taken: raise its window up to the
   window of the widest copy. This is R494.

A busy copy must NOT be aligned: reloading 27B means unloading the model, that is,
cutting off someone else's generation. Rule R287 ("postpone, do not break") remains
in force.

## 3. What was done

### 3.1 The balancer takes the decision, not the browser

`internal/balancer/window_align.go`:

* `windowAlignDecideR494(model, copies, cap)` — a pure decision over the copy table:
  * only copies with a KNOWN window (`Window > 0`) are counted: "unknown" is not
    "narrow", otherwise the suggestion lies;
  * the target is the window of the widest copy, but not above the operator ceiling;
  * only FREE narrow copies land in `alignable` (0 sessions, 0 active);
  * busy narrow copies go into `busy` (it is visible why they are not in the
    suggestion);
  * if there are no free narrow copies, there is no suggestion at all (rather than
    "we will suggest it and cut it off").
* `Proxy.WindowAlignSuggestionsR494(model)` — a snapshot of the metrics + sessions
  from `sessionMgr` + active requests from the backend state. No reloads and no long
  locks: the method is read by the HTTP handler and by the tests.

Why not in JS: the browser has neither the sessions with active requests nor the
`LB_WINDOW_ALIGN_MAX_N_CTX` ceiling. A second arithmetic next to R459 would diverge
from it on the first rule change.

### 3.2 The setting in the registry (visible in WebUI → "Settings")

`LB_WINDOW_ALIGN_MAX_N_CTX` — type `int`, group `nctx`, hot-reload, default `262144`.

* The default is exactly 262144 and not 131072: with a smaller default the live case
  from the archive (198656 against 131072) would give no suggestion at all — the
  target would be cut down to the already existing narrow window.
* `0` — the suggestions are turned off completely.
* This is a SETTING, not an action: the balancer only computes the ceiling from it.
  The reload itself stays with the operator.

### 3.3 The read handler

```
GET /api/v1/window/align[?model=<name>]
→ { suggestions: [ { model, cap, targetWindow,
                     copies: [ { backendId, window, sessions, active, free } ],
                     alignableBackends: [...], busyBackends: [...] } ],
    count, cap, setting: "LB_WINDOW_ALIGN_MAX_N_CTX" }
```

Read-only. The confirmation goes through the existing handler
`POST /api/v1/cluster/models/{name}/reload` with
`{"operation":"reload","backendId":"<node>","contextSize":<targetWindow>}` — we are
not introducing a second model-loading path with its own set of node state checks
(R263).

### 3.4 Monitor: a banner with a confirmation

* `webui/js/monitor/api.js` — `GET /api/v1/window/align` in the common poll; an old
  build answers 404 — there is simply no block, and no false banner appears.
* `webui/js/monitor/state.js::windowAlignAlerts` — the display rule (a pure function,
  covered by a test): the banner is built only when `alignableBackends` is non-empty,
  and the text contains the current window and the target.
* `webui/js/monitor/ui-renderer.js` — the "Align" button next to the text (an action
  index, not a string from the data: no HTML gluing from names).
* `webui/js/monitor/init.js::alignWindowAction` — `confirm()` with the numbers and
  the reload POST; the response is shown as a banner (success / postponed / error).

There is deliberately no automatic reload: 27B takes minutes to load, and the
operator would see "it came up by itself" as a hung stand.

## 4. Why this does not break the rest

* The backend selection order, the R459 gate and the queue are untouched: R494 only
  READS the state and returns a suggestion.
* A copy that has a session or an active request does not land in `alignable` —
  which means the button cannot offer to cut someone else's work off.
* The setting is enabled "softly" by default (the ceiling 262144), but the action
  still requires a confirmation; `0` fully disables the suggestions.
* An old balancer without `/api/v1/window/align` — the monitor simply does not draw
  the block (the 404 is caught).

## 5. Checks

Go (`go test -tags llama_stub ./internal/balancer`):
`internal/balancer/window_align_r494_test.go` — 12 tests: a free narrow copy is
suggested; a busy one is not; `busy` next to `alignable`; the ceiling limits the
target; a ceiling below the copies disables the suggestion; `0` disables it; equal
windows and one copy — no suggestion; an unknown window is not counted as narrow;
integration over real sessions and active requests; a session on a narrow copy
removes the suggestion; the model filter.

JS (`npm run test:webui`): `webui/js/monitor/window-align-r494.test.js` — 6 checks
of the display rule (numbers in the text, a busy copy, empty/`null`, target 0, `more`,
two models).

## 6. What was NOT verified

* No real reload of 27B on the stand with a new window was done in this round: the
  decision logic, the handler and the render were verified, not "whether the window
  came up within N minutes on a specific A10". On the stand it should be checked
  like this: `GET /api/v1/window/align` → the "Align" button → in the logs
  `cluster model operation requested` with `context_size=198656`, then
  `GET /api/v1/window/align` empty.
* The effect of a wider window on the node's free VRAM is not estimated in advance:
  the cppworker decides at load time (R248/R83). If the VRAM is not enough, the
  reload will refuse — and that will be visible in the banner as an error, not as
  "it got aligned".
