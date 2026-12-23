# R1109 — режимы владения и загрузка shared-копий

**Дата:** 2026-12-23. **Статус:** код, тесты и выпуск r1109 готовы; live shared-slotPlan и ручного снятия owner ещё ожидается.

## Основание

- При ручном `apply/reload` модели старый chat-owner сохранялся в
  `model-owners.json` и монитор продолжал показывать владельцем чат, который
  загружал копию до ручной смены профиля.
- Смешанный `slotPlan` (несколько слотов/классов) — это общая копия. Понятие
  «один чат-владелец» для неё неверно: второй чат получает другой слот, не
  является владельцем, а окно/shape/reasoning старого owner-чата могли влиять
  на всю копию.
- R900 при request-origin auto-load фиксировал GPU-слои, рассчитанные по
  снимку capacity. Снимок мог разойтись с фактической свободной VRAM воркера:
  план фиксировал 14 слоёв, воркер видел 1.31 GiB вместо 3.39 GiB и отказывал
  `requested_gpu_layers_do_not_fit`, хотя тот же запрос грузился на 7 слоях.
  Сообщение memfit про `n_ctx=3101194` было ложной диагностикой.

## Решение

- Введены явные поля записи владения: `mode` (`exclusive|shared`) и
  `configAuthority` (`operator|chat`). В `shared`-режиме `Chat*` — это
  `loadInitiator`, а не исключительный владелец.
- `shared` выбирается для смешанного `slotPlan` (несколько слотов или классов)
  по загруженной модели/профилю. Legacy `parallel>1` без плана сохраняет
  R910-совместимость.
- Права chat-владельца (shape, owner-window, owner-reasoning, reclaim-lease)
  требуют `exclusive` и живого lease. В shared-режиме окно/shape/reasoning
  управляются оператором/профилем; ручное назначение owner-чата запрещено.
- Ручной `apply/reload` и ручная операция load/reload снимают старого
  chat-владельца — операторская конфигурация не должна выглядеть владением
  старого чата.
- API сессий/монитор показывают `ownershipMode`, `configAuthority`,
  `loadInitiatorChat*`; в мониторе shared-копия помечается «общая копия»,
  не-owner строка показывает фактического владельца, для shared кнопки
  назначения скрыты.
- Для request-origin partial/multi-node плана R900 GPU-слои теперь advisory,
  если нет RPC/доноров и оператор/запрос не задали положительное число слоёв:
  воркер получает AUTO и выбирает фактическую раскладку. При RPC/донорах
  прежний R900-план сохраняется.
- R1109 собран вместе с исправлением memfit R1108 в cppworker, чтобы старая
  подсказка про гигантский `n_ctx` больше не выдавалась.

## Проверено тестами

- `internal/balancer/ownership_policy_r1109_test.go`: shared без chat-прав,
  lease-истечение, session-роли, shared window guard, R900 advisory.
- `internal/api/ownership_r1109_test.go`: ручной apply/reload снимает owner.
- Полные Go-наборы `internal/balancer`, `internal/api`, `internal/memfit`,
  `pkg/types` — см. отчёт о выпуске; WebUI — 275/275.
- `webui/tests/ownership-roles-r1109.test.js`: API/монитор/i18n-контракт.

## Осталось

- [x] Собрать и раскатать `balancer`, `webui`, `cppworker` с R1109.
- [ ] Live: два чата на mixed `slotPlan`, проверить «общая копия», отсутствие
  старого owner после ручного apply, отсутствие owner-window/shape-блокировок.
- [x] Live Qwen3.8-9B: request-origin auto-load без `num_ctx` прошёл 200; старая
  подсказка `n_ctx=3101194` не появилась. В этом прогоне план был full_gpu,
  поэтому partial advisory закрыт unit-тестом, а не этим live-прогоном.
- [ ] После подтверждения обновить каталог планов; README сейчас содержит
  незакоммиченные правки параллельной сессии.
- [x] R1110: cold-load пути R659/R876b больше не фиксируют `loadInitiator` до
  подтверждения загрузки. Claim перенесён в `warmupLlamaCppModel`: `200` —
  сразу, `202` — после `state=loaded` (poll, таймаут 15 мин); провал/таймаут
  не создаёт запись. Покрыто `cold_load_owner_r1109_test.go`.

## Выпуск

2026-12-23: `balancer:r1109`, `webui:r1109`, `cppworker:gpu-r1109` собраны из
`4760e243`; cppworker включает R1108-исправление memfit. Все три контейнера
healthy, `/api/v1/ping` — ok, `scripts/check-image-tags.ps1` — OK. Live Qwen3.8:
auto-load по запросу без `num_ctx` — HTTP 200; ownership-запись `exclusive/chat`.
Смешанный slotPlan с двумя чатами и ручной apply/reload в live ещё не проверялись.
