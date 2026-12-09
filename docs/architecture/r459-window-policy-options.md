# R459: window semantics on a session move — solution options

**Date:** 2026-11-09. **Status:** options, the code did not change.
**Trigger:** P1-4…P1-7 from `docs/architecture/debts.ru.md`. This is the only
block of debts that cannot be closed with "the right code": it has several
reasonable policies, and the choice changes the balancer's behaviour (a 503 risk,
a risk of extra model loads, a risk of "the session is stuck on a busy copy").

---

## 0. What R459 is in fact

`internal/balancer/session_move_window.go` does not let a session move onto a copy of
the model whose window is smaller than "needed". The goal is not to break a live
request by moving it onto a truncated window.

Today "needed" = `need` = the window of the LIVE SESSION (`sessionMoveNeed`), not
the need of a SPECIFIC request. This is the deliberate caution of R459: a session
with a short request stays on the "wide" copy, even if a free "narrow" one is
nearby.

Additionally:
- `loadedPerSeqNCtx = 0` means "there is no model", and "the poller has not
  refreshed yet" (~30 s), and "a reload is in progress" — three different states
  glued into one;
- the bypass paths of a move (the "excluding a backend" selection in
  `backend_selector.go`) do not apply the R459 gate;
- the unified queue hands out a slot on any free backend without knowing about the
  R459 veto.

## 1. Option A — "need = the request need" (simple, the most useful)

`need = max(prompt + reserve, the minimum admissible window)`. A session may move
to a copy if its window covers EXACTLY this request.

**What it gives:** a short request leaves an occupied wide copy for a free narrow
one — less waiting in the queue, exactly the balancing the complaint was about.

**What we pay:** the next request of THE SAME session lands in a session whose
window is larger than the current copy's → a repeated move (ping-pong) or a 413
refusal on the client window. A counter of "how many times this session has
already moved" is needed, or a ban on a second move within the TTL.

**How to verify:** the test "a long session, a short request → a move onto a narrow
copy is allowed"; the test "the next long request of the same session is not
refused with a 413", i.e. a move back is allowed.

## 2. Option B — "a TTL on the session window" (the cautious one)

We keep `need` = the session window, but with a TTL: if a session has not sent
requests for N minutes, its window stops being a "requirement" and the session may
move.

**What it gives:** it breaks nothing for live sessions; dead sessions stop holding
a "wide" copy.

**What we pay:** it does not solve "a short request sits in the queue" at all —
this treats stuck sessions, it is not balancing.

**How to verify:** the test "a session without requests for longer than the TTL →
the move is allowed", "the session is active → it is forbidden".

## 3. Option C — "A + B together" (the recommendation)

`need = max(request need, the session window within the TTL)`. A live session
holds a wide copy (no ping-pong), and a dead one does not.

**What it gives:** balancing for short requests + protection from stuck sessions.

**What we pay:** two new knobs (the TTL and the "reserve"), more branches, harder
to explain in the log; a reason line is needed such as
`move_rejected window: need=32768 (request=4096, session=32768, ttl_left=42s)`.

## 4. Separately: the TTL of a "cold candidate" (P1-5)

Not to be confused with B. Here the TTL is about the metric, not about the
session: `loadedPerSeqNCtx=0` means "unknown", not "definitely absent". The
proposal is to store the time of the last successful slot poll and to treat `0` as
reliable only if the poll is younger than the TTL (for example 2× the poller
interval). This is pure code, it requires no product choice — but without it the
A/B/C options will refuse "unknown" more often.

## 5. Separately: a gate on the bypass paths (P1-6) and the queue (P1-7)

These are defects, not policy: the bypass paths (`selectBackendExcluding`) and the
unified queue bypass R459. They must be closed INDEPENDENTLY of the A/B/C choice —
otherwise the chosen policy acts on only one of the paths, and the behaviour again
diverges between routes (exactly what the "distribution is lost" complaint was
about).

## 6. What has to be decided

1. Which policy to take: A, B or C (C is recommended by default).
2. The reserve on top of the prompt (for A/C): fixed (for example 4096 tokens) or
   a percentage of the prompt.
3. The session TTL (for B/C): minutes.
4. Whether to allow a second move of the session back and forth within the TTL (if
   not, the session is pinned after one move).
