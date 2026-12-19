# Future plan: thermal-hosts module rework (verification)

Status: **future development backlog; local verification/check plan added
2026-12-19**. Not part of the old goal
`goal-49292509-bffe-4fc1-a29a-34f1680a764c`; physical fan apply/restore remains
Linux-hardware acceptance. The new consolidated plan is
[2026-12-19-local-closeout-backlog.ru.md](archive/2026-12-19-local-closeout-backlog.ru.md).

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

## Проверка на локальном стенде (2026-12-19)

Факты, снятые с текущего стенда (Windows + Docker Desktop/WSL2, RTX 3070):

- `GET /api/v1/thermal/hosts` вернул GPU-группу с подписью `imageworker`;
  запрос статуса пошёл на `http://imageworker:18092/api/v1/cppworker/thermal/status`
  и получил `connection refused`. Это ложная цель: фактический cppworker-хост
  группы — `cppworker-gpu`, а не короткая подпись `imageworker`.
- В ответе видны отдельные карточки `imageworker`, `mediaworker`, `trainer`;
  физическая идентичность Docker-хоста не сведена.
- В контейнере `ol-stack-cppworker-gpu` `/sys/class/hwmon` пуст, `/dev/ipmi*`
  отсутствует; `LB_THERMAL_AGENT_TOKEN` не задан (`controlLocked=true`).
- На Windows-хосте `nvidia-smi` показывает `fan.speed`, но hwmon/IPMI внутри
  контейнера к вентиляторам доступа не даёт.

Что уже исправлено 2026-12-19: target cppworker-вызова берётся из фактического
`llama_cpp`-бэкенда (`cppWorkerHost`), а не из подписи группы. После выката
`balancer:r911.1` локальный `GET /api/v1/thermal/hosts` показывает
`cppWorkerHost=cppworker-gpu`, `agentError` пуст, `channels=0` и hint про
hwmon/IPMI; UI блокирует «Обдув». Проверочный скрипт без записи:
`scripts/verify_thermal_control.ps1`. Остаётся физический hostId/маршрутизация
на Linux-хосте с железом.

Вывод по выполнимости:

- **Можно:** исправить выбор цели (worker host + port), ввести `hostId`,
  показывать точную диагностику и честный «каналов нет»; это проверяется
  локально.
- **Можно на Linux с железом:** hwmon (`/sys/class/hwmon` rw) или
  IPMI/BMC (`/dev/ipmi0` + `ipmitool`), с проверкой apply/restore и возвратом
  автоматики.
- **Нельзя на этом стенде:** физически менять обороты; текущий `fanctl` также
  не управляет вентилятором NVIDIA через NVML.

## Not in the current goal

The old current goal only included the visual correction: local service-name
groups are merged into one «Локальный хост» card so the operator does not see
one card per worker. No thermal control, collector or identity-contract rework
is part of that change. Physical fan control remains a Linux-hardware
acceptance item.
