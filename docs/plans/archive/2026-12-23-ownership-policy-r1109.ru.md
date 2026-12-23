# R1109 — режимы владения и загрузка shared-копий

**Дата:** 2026-12-23. **Статус:** закрыт: код, тесты, выпуск r1110 и live-проверки shared-slotPlan, ручного снятия initiator и partial R900 advisory выполнены.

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
- R1110: cold-load R659/R876b больше не пишет `loadInitiator` до подтверждения
  загрузки. `200` фиксирует initiator сразу, `202` ждёт фактического
  `state=loaded` (poll, таймаут 15 мин); провал/таймаут не создаёт запись.

## Проверено тестами

- `internal/balancer/ownership_policy_r1109_test.go`: shared без chat-прав,
  lease-истечение, session-роли, shared window guard, R900 advisory.
- `internal/api/ownership_r1109_test.go`: ручной apply/reload снимает owner.
- `internal/balancer/cold_load_owner_r1109_test.go`: cold-load не claim-ит
  owner до 200; 202 при `loading` не создаёт owner, после `loaded` создаёт.
- `internal/balancer/owner_window_preflight_r910_test.go`: новая копия
  получает owner после подтверждённой загрузки, а не в ответе 503/202.
- Полные Go-наборы `internal/balancer`, `internal/api`, `internal/memfit`,
  `pkg/types` — зелёные; WebUI — 275/275.
- `webui/tests/ownership-roles-r1109.test.js`: API/монитор/i18n-контракт.

## Осталось

- [x] Собрать и раскатать `balancer`, `webui`, `cppworker` с R1109.
- [x] Live: два чата на mixed `slotPlan` (Qwen3-4B, временный профиль
  `2×4096 + 1×8192`, 3 слота): чаты с разными `X-Client-ID` дали две сессии
  `ownershipMode=shared`, `configAuthority=operator`, общий
  `loadInitiatorChatId` первого чата, `isModelOwner=false`; второй чат
  обслужился. Ручной apply профиля снял initiator; повторная загрузка создала
  initiator заново. Window/shape для shared остаются operator-only (unit-guard).
- [x] Live Qwen3.8-9B: request-origin auto-load без `num_ctx` прошёл 200; старая
  подсказка `n_ctx=3101194` не появилась. Отдельный прогон при загруженной
  pinned Qwen3-4B дал R900 `partial_cpu` (11/33 слоёв), лог
  `R1109: R900 GPU plan is advisory...`, `gpuLayers=null` (воркер AUTO) и
  успешный ответ 200 — partial advisory проверен live.
- [x] Каталог планов обновлён: добавлены R1108 и R1109; R1109 перенесён в
  `archive/` как закрытый. Незакоммиченные правки README другой сессии
  сохранены в рабочем дереве и не попали в коммит.
- [x] R1110: cold-load пути R659/R876b больше не фиксируют `loadInitiator` до
  подтверждения загрузки. Claim перенесён в `warmupLlamaCppModel`: `200` —
  сразу, `202` — после `state=loaded` (poll, таймаут 15 мин); провал/таймаут
  не создаёт запись. Покрыто `cold_load_owner_r1109_test.go`.

## Выпуск

2026-12-23: `balancer:r1109`, `webui:r1109`, `cppworker:gpu-r1109` собраны из
`4760e243`; cppworker включает R1108-исправление memfit. Все три контейнера
healthy, `/api/v1/ping` — ok, `scripts/check-image-tags.ps1` — OK.

R1110 (остаток R1109, cold-load owner): `balancer:r1110` собран из `5f7e0baf`
и раскатан; `webui:r1109` и `cppworker:gpu-r1109` не менялись. После
live-проверок оба тестовых Qwen3-4B/Qwen3.8 выгружены, временный профиль
Qwen3-4B удалён, оригинальный профиль восстановлен без изменений, тестовые
сессии очищены; на стенде снова 0 загруженных моделей.

## Live-проверка R1109 (2026-12-23)

- Временный профиль Qwen3-4B `Qwen3-4B-Instruct-2507-Q4_K_M`:
  `slotPlan {version:1, total_ctx:16384, classes:[small 2×4096, large 1×8192]}`.
  После apply worker показал `parallel=3`, `max_slots=3`, `context_size=16384`,
  `context_per_seq=8192`; профиль pinned.
- Ручной apply этого профиля снял прежний shared-initiator (запись
  `cppworker-gpu` исчезла из `model-owners.json`).
- После unload два чата с разными `X-Client-ID` (`r1110-live-A`,
  `r1110-live-B`) и `X-Chat-ID` получили две сессии:
  `ownershipMode=shared`, `configAuthority=operator`,
  `loadInitiatorChatId=r1110-chat-A2`, `isModelOwner` пустой/ложный;
  оба запроса вернули 200. Owner-запись: `mode=shared`,
  `configAuthority=operator`, `chatId=r1110-chat-A2`.
- Qwen3.8 при загруженной pinned Qwen3-4B получил R900
  `partial_cpu`, `gpu_layers=11/33`, свободно 3151 MB VRAM; в логе
  `R1109: R900 GPU plan is advisory...` и `gpuLayers=null`, воркер сам выбрал
  раскладку; запрос вернул 200 без `requested_gpu_layers_do_not_fit`/`3101194`.
- Cold-load owner проверен unit-тестами: R1109 claim после `200`/`loaded`, до
  этого записи нет.
