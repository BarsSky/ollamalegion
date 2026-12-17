# Future plan: thermal-hosts module rework (OUTSIDE the current goal)

Status: **future development backlog**. Not part of the active goal
`goal-49292509-bffe-4fc1-a29a-34f1680a764c`; the only current-goal item is the
visual grouping fix in the WebUI (see `2026-12-17-r909-followup-closeout.md`,
section 8).

## Why the module is on the back burner

The «Обдув по хостам» card currently has no operational use:

- `/api/v1/thermal/hosts` groups backends by GPU UUID when metrics exist, and by
  worker `Host` otherwise. On one Docker host this produces worker cards
  (`imageworker`, `mediaworker`, `trainer`, `cppworker-gpu`) instead of one
  physical-host card.
- Backends without metrics/agent (mediaworker, trainer) have no physical host
  identity at all; their names are container service names.
- The displayed label is chosen as the shortest backend host in a group
  (`imageworker`), not a host name.
- The thermal command is sent to a worker-derived host; for the local group it
  can target `http://imageworker:18092/...` and fail with connection refused.
  This is not a cosmetic failure — the control path itself is not trustworthy.
- There is no shared host-level thermal/resource contract between cppworker,
  imageworker, mediaworker, trainer and the balancer; per-worker-type tasks
  legitimately have different resource formulas, but physical-host facts must
  agree.

## Required design work (future)

1. **Physical host identity contract.**
   - Stable `hostId` for a machine, supplied by agent/worker registration or an
     explicit deployment mapping; do not use Docker service names, container
     IPs, or GPU UUID alone as the host key.
   - Persist it in the backend registry, expose it in APIs, and define a clear
     fallback when missing (unknown host must stay visibly unknown, not merge
     unrelated machines).
   - Cover multi-worker and multi-GPU machines, containers on one host,
     remote donors, and stacks that advertise service names.
2. **Host-level telemetry.**
   - One collector contract for CPU/RAM/GPU/temperature/fan facts on the host,
     with source and age markers.
   - Per-worker-type potential/placement scoring may stay task-specific, but
     common cards must read one shared host snapshot.
3. **Thermal module state and control.**
   - Route fan control to the host's cppworker/agent, verify reachability and
     permissions, report the exact target and error.
   - Define aggregation for multi-worker hosts and conflict/lock semantics.
   - Decide whether mediaworker/trainer hosts without cppworker can be
     controlled at all; if not, show a clear non-controllable state.
4. **WebUI.**
   - One card per real host with worker chips; real host label.
   - Replace the transitional “Локальный хост” visual merge heuristic with the
     host identity contract.
   - Keep action/feedback/hot-path behavior deterministic and testable.
5. **Rollout and tests.**
   - Backend/API tests for grouping, missing identity, multi-GPU and remote
     hosts.
   - Browser smoke: one host card, correct target, no false merging.
   - Migration/rollback notes for existing deployments.

## Not in the current goal

The current goal only includes the visual correction: local service-name
groups are merged into one «Локальный хост» card so the operator does not see
one card per worker. No thermal control, collector or identity-contract rework
is part of that change.
