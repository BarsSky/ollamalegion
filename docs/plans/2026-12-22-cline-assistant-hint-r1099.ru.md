# R1099: Cline-specific strict-assistant hint out of core R1049

**Дата:** 2026-12-22. **Статус:** реализовано; unit + full Go tests зелёные
(`artifacts/r1095-r1099-full-tests.log`).

## Причина

R1049 strict assistant policy остаётся включённой (операторское решение), но
её текст в `cmd/cppworker/assistant_policy.go` содержал Cline/PowerShell-
специфику: `here-string @'...'@`, `python -c`, «большие here-string». Это
вмешивалось в других агентов с теми же именами tool'ов и нарушало правило
«протокол первичен, клиент вторичен».

## Решение

- Ядро R1049 (`assistantStrictPolicyR1049`) теперь только capability-aware:
  называет объявленные файловые/командные инструменты и требует использовать
  их по назначению. Никаких Cline/PowerShell-конструкций в ядре нет.
- `internal/agentadapter` (Cline) владеет текстом
  `clineStrictAssistantHintR1099` и отдаёт его через
  `AssistantHintForRequest(r, body)` только при явном Cline system-маркере.
- `internal/balancer/assistant_policy.go` очищает входящий
  `X-OllamaLegion-Adapter-Hint` и выставляет его только для strict-assistant
  запроса с `tools[]`; другие агенты его не получают.
- `pkg/types/agent_hint.go` — base64url JSON-конверт
  `X-OllamaLegion-Adapter-Hint` (agent + strictAssistant hint).
- `cmd/cppworker` декодирует заголовок и добавляет hint в system **только**
  при `StrictAssistant=true` и непустых `tools[]`; R1049 policy остаётся
  активной и не отключается.
- В prompt-order hint идёт после R1049, до рендера tools[]; лог
  `R1099: adapter strict-assistant hint added to system`.

## Проверки

- `pkg/types/agent_hint_test.go` — round-trip/валидация заголовка.
- `internal/agentadapter/cline_adapter_test.go` — Cline hint есть, non-Cline
  пусто.
- `internal/balancer/assistant_policy_r1099_test.go` — strict Cline получает
  заголовок, non-Cline и non-strict — нет, подделанный заголовок стирается.
- `cmd/cppworker/agent_hint_r1099_test.go` — декод, условие strict+tools,
  попадание hint в prompt, R1049 policy остаётся, Cline-слов в core нет.
