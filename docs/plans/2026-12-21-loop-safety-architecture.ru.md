# Архитектурные блоки loop safety и model-facing контуров

**Статус:** в работе. L1 закрыт по D-L1-1..D-L1-4 и live; D-L1-5 (read-only
классификация R898) остаётся открытым. P1: контракт, helper и тесты готовы;
Qwen4 live открыт. Следующий блок — T1. Цель — пройти блоки
L1 → P1 → T1 → V1 → D1 → M1 без новых заплаток: сначала контракт и фикстуры,
затем изменение поведения.

## L1 — Loop Safety Contract

- [x] Новый нормативный контракт:
  [loop-safety-contract.ru.md](../architecture/loop-safety-contract.ru.md) /
  [EN](../architecture/loop-safety-contract.md).
- [x] Conformance-фикстура остаточного паттерна второго стенда:
  `TestL1_SecondStandResidualPattern` (2 доставленные пары + synthetic guard;
  R898 не срабатывает, R890 видит clean_reset candidate, R887 удаляет guard,
  сохраняя успешные пары).
- [x] Решения D-L1-1 (R776 учитывает последние два результата), D-L1-2
  (`(model, X-Session-ID)` + fallback), D-L1-3 (R898 только циклы/read-only),
  D-L1-4 (R891 off, policy в system, marker удалён) — приняты пользователем
  2026-12-21.
- [x] R776: polling по последним двум наблюдениям, session-scoped state;
  `X-Session-ID` передаётся балансером в воркер; тесты
  `TestR1064_R776SessionScope`,
  `TestR1064_R776PollingResetsCounterAndStableTailCountsAgain`,
  `TestR1064_LoopSessionKeyFromHeader`.
- [x] R898: consecutive-ветка удалена; `TestR898_ConsecutivePairsAreNotFullHistoryLoop`.
- [x] R891: `[BRIDGE RESET R891]` удалён; политика reset в system; тесты R891
  обновлены.
- [ ] D-L1-5 (read-only классификация R898) — открыто; не блокирует P1, решить
  до расширения R898.
- [x] Собрать/раскатать `balancer:r1064` (commit `eef94a3c`) и
  `cppworker:gpu-muse15-cd2112-r1064` (commit `50948dc6`), live-проверить
  session isolation R776 и polling:
  - две разные беседы (разные system/первый user) получили разные
    `X-Session-ID`; в первой четвёртый одинаковый вызов (limit=3) заблокирован,
    первая попытка второй прошла tool_calls;
  - 4 одинаковых вызова с меняющимися результатами — все 4 доставлены
    (output-aware polling);
  - явный `X-Session-ID` также изолирует состояние; `LB_ONE_INFERENCE` оставлен
    `0`;
  - `[BRIDGE RESET R891]` отсутствует в user/tool; R891 по-прежнему off.
  Финальный коммит L1 — `eef94a3c` и последующий docs-коммит.

## P1 — Prompt Instruction Channel

- [x] Инвентаризация model-facing источников: новый контракт
  [prompt-instruction-channel.ru.md](../architecture/prompt-instruction-channel.ru.md)
  / [EN](../architecture/prompt-instruction-channel.md).
- [x] `[BRIDGE RESET R891]`: удалён из user-сообщений, политика reset — в
  system (R1064; тесты R891).
- [x] Единый helper `appendSystemPolicyR1065`: R445, R455/R456/R457, R1049,
  R832, schema-repair и R891 добавляют политику только в system; тесты
  `TestR1065_*`.
- [ ] Проверка на Qwen4/Qwen3.8: Qwen3.8 prompt-last проверен (нет
  `[BRIDGE GUIDANCE]` и `[BRIDGE RESET]` в user/tool); Qwen4 на втором стенде
  не проверялся (стенд не трогаем).

## T1 — Tool Surface Single Path

- [x] Один общий builder состава server-tools:
  `internal/balancer/server_tools_r1066.go`; поверхностные инжекторы image и
  UniMate сохранены. Handler `/v1/chat/completions`, handler `/api/chat` и
  generic `/api/chat` используют один `injectServerToolsR1066`.
- [x] `chooseGenericImageToolR493` стал image-only view того же builder;
  расхождение 6/7/9 больше не может появиться из двух композиций.
- [x] Решение пользователя: на текущем стенде `LB_ONE_INFERENCE=1`, дефолт
  реестра остаётся `0` как явный операторский rollback.
- [ ] Live-проверка фактического prompt после раскатки `balancer:r1066`:
  6 клиентских + 3 UniMate = 9; headers `X-Unimate-Tool`; `/v1` тоже 9.

## V1 — JSON Schema Validation Contract

- [ ] Решение: валидировать все tools или только `strict:true`.
- [ ] Явное поведение при ошибке: ошибка/repair/отказ без тихой починки.
- [ ] Тесты required/type на обоих протоколах.

## D1 — Documentation/API Sync

- [ ] API-документация: `/assistant-policy`, `/runtime-policy`.
- [ ] policy-заголовки в balancer↔cppworker contract.
- [ ] `LB_ONE_INFERENCE` в `internal/settings/builtin.go`, `LB_IMAGE_TOOL_INJECT`,
  `CPPWORKER_TURN_POLICY=on` docs/code.

## M1 — Model / Reasoning Characterization

- [ ] Qwen3.8-9B, Qwen3.4B, Qwen4-35B: одинаковый сценарий, temperature=0.
- [ ] `think`/reasoning on/off, `tools_thinking=on/off`, visible vs generated.
- [ ] Same args + changing output (polling) vs same output; фиксация результатов.

## Ссылки

- [L1 contract (RU)](../architecture/loop-safety-contract.ru.md)
- [L1 contract (EN)](../architecture/loop-safety-contract.md)
- [AGENTS.md](../../AGENTS.md)
- [Agent Tool Contract (RU)](../architecture/agent-protocol-contract.ru.md)
- [Предыдущий R1063](2026-12-21-loop-guard-fourth-attempt.ru.md)
