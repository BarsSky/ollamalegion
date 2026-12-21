# Архитектурные блоки loop safety и model-facing контуров

**Статус:** в работе. Цель — пройти блоки L1 → P1 → T1 → V1 → D1 → M1 без
новых заплаток: сначала контракт и фикстуры, затем изменение поведения.

## L1 — Loop Safety Contract

- [x] Новый нормативный контракт:
  [loop-safety-contract.ru.md](../architecture/loop-safety-contract.ru.md) /
  [EN](../architecture/loop-safety-contract.md).
- [x] Conformance-фикстура остаточного паттерна второго стенда:
  `TestL1_SecondStandResidualPattern` (2 доставленные пары + synthetic guard;
  R898 не срабатывает, R890 видит clean_reset candidate, R887 удаляет guard,
  сохраняя успешные пары).
- [ ] Решения D-L1-1 (output-aware R776), D-L1-2 (область состояния),
  D-L1-3 (пересечение R776/R898), D-L1-4 (R891/service text),
  D-L1-5 (read-only классификация).
- [ ] После решений: minimal code changes + tests, без нового guard.

## P1 — Prompt Instruction Channel

- [ ] Инвентаризация всех model-facing service-текстов: R887, R891, R455/R457.
- [ ] `[BRIDGE RESET R891]`: решение — system-канал, отдельная политика или
  отказ от инъекции.
- [ ] Проверка на Qwen4/Qwen3.8: в user/tool нет service text; системная
  политика явная и документированная.

## T1 — Tool Surface Single Path

- [ ] Один tool-set builder для `/v1/chat/completions` и `/api/chat`.
- [ ] Решение по `LB_ONE_INFERENCE`: transitional flag или единый путь.
- [ ] Тест фактического prompt: 6 клиентских + 3 UniMate = 9.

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
