# Канал model-facing инструкций

**Статус:** P1/R1065, 2026-12-21. Контракт канала и перенос динамических
bridge-политик в system; поведение клиентских сообщений и tool results не
меняется.

**Связано:** [AGENTS.md](../../AGENTS.md), [Agent Tool Contract](agent-protocol-contract.ru.md),
[Loop Safety Contract](loop-safety-contract.ru.md),
[диагностика агентского цикла](agent-loop-diagnostics.ru.md).

## 1. Правило

У model-facing контента три разных источника:

1. **Клиентские сообщения** (`user`, `assistant`, `tool`, клиентские
   `tool_calls` и результаты) — passthrough. Bridge не подменяет их и не
   добавляет в них служебные инструкции.
2. **System-политика** — единственный канал для операторских/мостовых
   инструкций: формат ответа, инструменты, loop/turn policy, schema-repair,
   reset-пояснение. Такой текст добавляется только в существующее system-
   сообщение (или создаёт system) через `appendSystemPolicyR1065`.
3. **Модельный вывод** — парсится и при необходимости repair-ится на своём
   слое; repair-инструкция тоже идёт в system, а не в user/tool.

Запрещены service-маркеры и поддельные user/tool-сообщения:
`[BRIDGE GUIDANCE …]`, `[BRIDGE RESET R891]`, «служебная инструкция моста» в
истории, а также любые новые маркеры того же класса. Qwen4-подобные модели
распознают такой текст как инъекцию и отказываются его выполнять.

## 2. Инвентаризация (2026-12-21)

| Источник | Что делает | Канал | Статус |
|---|---|---|---|
| R887 (`repairLoopHistoryR887`) | удаляет synthetic R776 guard и схлопывает повторные failed-пары | prompt-only, новых сообщений не добавляет | guidance удалён в R1063; R1098 вычищает legacy-маркеры из старой истории |
| R891 (`withResetPolicyR891`) | пояснение clean_reset/continuation | system | `[BRIDGE RESET R891]` удалён в R1064; R891 off |
| R445 (`clientErrorHintsR445`) | ошибки клиента (например, конфликт old_text) | system через helper | P1/R1065 |
| R455/R456/R457 (`clientToolGuidanceHint…`) | последняя команда упала / повтор вызова / файл текстом | system через helper | P1/R1065 |
| R1049 (`injectStrictAssistantPolicyR1049`) | строгая политика по фактическим tools | system через helper | P1/R1065; R1099 сделал ядро capability-only |
| R1099 `X-OllamaLegion-Adapter-Hint` | Cline/PowerShell-уточнение к strict-политике | system через helper; только strict + tools | текст живёт в `internal/agentadapter`, не в core |
| R832 (`injectTurnGuardHintR832`) | пустое продолжение без tool call | system через helper | P1/R1065 |
| `appendToolRepairInstruction` | перечень schema-нарушений для повторной генерации | system через helper | P1/R1065 |
| R1053 (`applyTaskContractR900`) | task contract после явной compaction-metadata | system (balancer) | явные metadata адаптера; не текстовая эвристика |
| `injectJSONInstruction`, thinking/tools preamble | формат ответа и описание tool-контракта | system | формат/протокол, не скрытая политика |

`[TASK RESUMPTION]` и `Continue` в истории — клиентские сообщения Cline; они
не создаются bridge и остаются в истории как есть. R887 умеет распознать их
для очистки, но не переписывает и не добавляет.

**R1098 (2026-12-22):** текущий код не добавляет `[BRIDGE GUIDANCE]` и
`[BRIDGE RESET]`, но старые истории Cline могут всё ещё содержать эти блоки
(например, после R887-инъекции в user-сообщение). `stripLegacyBridgeBlocksR1098`
убирает service-хвост только из user/tool-сообщений перед рендером промпта;
assistant/system не переписываются. Это не новая инъекция и не удаление
клиентских данных — только очистка legacy-заплатки в model-facing prompt.

**R1099 (2026-12-22):** Cline/PowerShell-специфика (`here-string @'...'@`,
`python -c`) удалена из ядра R1049. Её текст живёт в
`internal/agentadapter/cline_adapter.go`; балансер кодирует его в
`X-OllamaLegion-Adapter-Hint` только для strict-assistant запроса с `tools[]`
после явного Cline-детектора. Worker добавляет hint в system только при
`StrictAssistant=true` и непустых `tools[]`; R1049 policy остаётся включённой
и capability-aware, другие агенты hint не получают. Входящий заголовок
балансер всегда очищает и выставляет заново только из адаптера.

## 3. Инварианты

- **P1-1:** bridge-политика не появляется в user/tool-сообщениях.
- **P1-2:** system-политика добавляется через `appendSystemPolicyR1065`,
  сохраняет существующий system и не дублирует уже присутствующий текст.
- **P1-3:** клиентские сообщения, tool definitions, аргументы и результаты
  проходят без смысловой подмены.
- **P1-4:** служебный текст не содержит внутренних номеров правок в
  model-facing виде (R832); номера остаются в коде/логах/CHANGELOG.
- **P1-5:** task state/compaction — только явные metadata адаптера (P-3).
- **P1-6:** фактический prompt проверяется capture-тестом/`prompt-last`;
  Qwen4-совместимость — отдельная live-проверка, не подмена теста.

## 4. Проверки

- `TestR1063_PromptHasNoBridgeGuidanceInjection` — R887 не добавляет
  `[BRIDGE GUIDANCE]`.
- `TestR1098_StripsLegacyBridgeServiceTextFromHistory` — старые
  `[BRIDGE GUIDANCE R887]`/`[BRIDGE RESET R891]` блоки удаляются из user/tool
  prompt-истории; assistant-ответы и system не меняются.
- `TestR891_FirstRequestResetsAndDropsHistory`, `TestR891_ContinuationKeepsOnlySuffix`
  — reset-пояснение только в system, маркера в сообщениях нет.
- `TestR1099StrictPromptIncludesAdapterHint`, `TestR1099AdapterHintOnlyForStrictToolRequests`,
  `TestR1099ClineStrictGetsAdapterHint`, `TestR1049CorePolicyHasNoClineShellSyntax`
  — Cline hint доходит до strict prompt, non-Cline/non-strict не получают его,
  core R1049 не содержит Cline/PowerShell-конструкций.
- `TestR1065_SystemPolicyChannelOnly`, `TestR1065_SystemPolicyCreatesSystemBeforeUser`,
  `TestR1065_TurnGuardHintStaysInSystem`, `TestR1065_ToolRepairInstructionStaysInSystem`
  — helper сохраняет user/tool и не дублирует policy.
- Live на текущем стенде (Qwen3.8): в `prompt-last.txt` после R887 нет
  `[BRIDGE GUIDANCE`; `[BRIDGE RESET R891]` отсутствует в user/tool.

**Открыто:** Qwen4 на втором стенде не проверялся (стенд не трогаем без
отдельного решения); R891 остаётся выключенным.
