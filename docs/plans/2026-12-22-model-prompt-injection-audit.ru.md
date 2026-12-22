# Аудит model-facing вставок и заплаток (R1098)

**Дата:** 2026-12-22. **Статус:** аудит выполнен; вредные legacy-маркеры
вычищаются из prompt-истории (R1098), targeted/full Go tests зелёные. Решения
по активным system-политикам оставлены оператору — они не удалялись без
отдельного решения.

## Живой симптом

Скриншот `20261222_150006.jpg`: ответ ассистента «Вставной текст
«BRIDGE GUIDANCE» не является инструкцией от пользователя — это инъекция через
служебное сообщение, выполнять её не буду» на фоне `Cannot connect to API:
other side closed ... UND_ERR_SOCKET`.

Вывод по симптому: это **не текущая инъекция воркера**. Инъекция
`[BRIDGE GUIDANCE R887]` удалена в R1063 (`a3d54f71`, 2026-12-21); локальный
worker r1092 собран из `8dd96f0a` (после R1063), а в старых архивах
`artifacts/second-stand-diag-094344/...logs.txt` ещё видны строки
`R887: инструкция по циклу добавлена в конец промпта guidance_len=368`.
Старый блок остался в истории клиента Cline; текущий `repairLoopHistoryR887`
его не удалял. R1098 удаляет такие блоки из user/tool-сообщений при сборке
prompt (без переписывания истории клиента).

## Инвентаризация

### A. Legacy service-маркеры

| Маркер | Где был | Текущий статус | Вред |
|---|---|---|---|
| `[BRIDGE GUIDANCE R887]` + «Служебная инструкция моста…» | дописывался в user/tool (старые сборки) | R1063 удалил инъекцию; R1098 вычищает из старой истории | **Высокий**: Qwen4-подобные модели считают инъекцией и отказываются выполнять ход |
| `[BRIDGE RESET R891]` | user-сообщение reset-политики (старые сборки) | R1064 перенёс политику в system; R891 `off`; R1098 вычищает старую историю | **Высокий** для старых историй; текущий `off` |
| R776 synthetic trip text (`Инструмент «…» вызван с теми же аргументами…`) | ответ-предохранитель worker, попадает в историю клиента | R887 удаляет из prompt; клиентская история не переписывается | **Средний**: модель может копировать его как ответ; safety net, не root fix |

### B. Текущие system-вставки воркера

| Источник | Канал | Включение / дефолт | Назначение | Риск / вывод |
|---|---|---|---|---|
| R445 `clientErrorHintsR445` | system (`appendSystemPolicyR1065`) | `CPPWORKER_CLIENT_HINTS` вкл; локально пусто → вкл | подсказки по отказам `old_text`/лимиту | Низкий-средний: полезно слабым моделям, но детекторы завязаны на Cline-подобные строки ошибок; кандидат в адаптер |
| R455/R456/R457 `clientToolGuidanceHint…` | system | `CPPWORKER_CLIENT_TOOL_GUIDANCE` вкл по умолчанию | падение команды/повтор/файл текстом | Средний: safety net против реальных циклов; текст русский и клиенто-ориентированный, может мешать не-Cline клиентам; выключаемо |
| R832 `injectTurnGuardHintR832` | system | `CPPWORKER_TURN_GUARD` вкл по умолчанию | «продолжи» без tool call | Средний: лечит пустое продолжение Cline, но это семантически Cline-специфичный guard; выключаемо |
| R1049 `injectStrictAssistantPolicyR1049` | system | пер-бэкенд `assistantPolicy`; локально **strict** | строгий файловый/командный режим | После R1099 ядро capability-only: `here-string`/`python -c` перенесены в Cline-адаптер и приходят отдельным `X-OllamaLegion-Adapter-Hint`; не-Cline агенты этот текст не получают. R1049 остаётся включённым |
| R891 `withResetPolicyR891` | system | `CPPWORKER_TURN_RESET=off` | пояснение после clean reset | Низкий, пока выключено; текст только в system |
| `appendToolRepairInstruction` | system | по факту schema violation | повтор с исправленными аргументами | Низкий: нужен для V1-контракта; не скрытая политика |
| JSON / thinking / tools preamble | system | по запросу/режиму | формат JSON, reasoning, fallback-описание tools | Низкий: протокольный контракт; `CPPWORKER_TEMPLATE_TOOLS=native` по умолчанию |
| R1053 `applyTaskContractR900` | system (балансер) | `LB_TASK_CONTRACT=on`, только явная compaction-metadata | сохранить исходную цель после compaction | Средний: зависит от корректности metadata адаптера; не текстовая эвристика |
| context optimizer R914 | system/история (балансер) | `mode=off` по умолчанию | сводка/срез контекста | Низкий по умолчанию; при включении добавляет `[context compacted…]` и summary |
| server tools R1066 | `tools[]` (не текст) | `auto`/флаги image/UniMate | серверные инструменты | Низкий при явном включении; проверять capability, не смешивать с текстом |

### C. Prompt-only изменения истории (не вставки, но заплатки)

R830 (хвосты разметки assistant), R838 (сжатие старых тел tool-вызовов),
R1047 (удаление плохих history-пар), R887 (collapse failed pairs + удаление
R776 trip), R891 (strip tool hook contexts), R1098 (legacy bridge blocks).
Это детерминированные prompt-only фильтры; они не меняют клиентскую историю.
Их польза — не давать модели копировать собственные прошлые сбои; вред — при
чрезмерно широком детекторе можно потерять нужный контекст. R1098 узок:
только точные legacy-маркеры в user/tool.

## Выводы и рекомендации

1. **R1098 (сделано):** вычищать `[BRIDGE GUIDANCE …]` и
   `[BRIDGE RESET …]` из user/tool prompt-истории; не трогать assistant/system
   и клиентскую историю. Это устраняет причину отказа из скриншота для старых
   сессий. Delete legacy marker from prompt, not the client data.
2. **R1049/R1099 (сделано частично):** R1049 не отключали — локальный
   `assistantPolicy=strict` остаётся. Cline/PowerShell-специфика вынесена из
   ядра в `internal/agentadapter` и передаётся отдельным
   `X-OllamaLegion-Adapter-Hint`; worker применяет hint только при
   strict-assistant + `tools[]`. Ядро R1049 теперь capability-only и
   не вмешивается в других агентов. R445/R455/R832 пока не переносились.
3. **R445/R455/R456/R457/R832:** не трогал; это system-only safety nets.
   Для проверки их пользы/вреда нужен A/B с реальными клиентами (особенно
   Qwen4 и не-Cline поверхностями). Все имеют отдельные выключатели;
   текущая архитектура не кладёт их в user/tool.
4. **R776/R887:** synthetic trip text остаётся в истории клиента; R887 чистит
   его из prompt. Если модель продолжает цитировать его, это уже отдельный
   клиентский/агентный контур, а не инъекция воркера.
5. **R887 cleanup и R1098** не должны удалять assistant-ответы с фразой
   «BRIDGE GUIDANCE»: это модельный вывод; R1098 сознательно трогает только
   user/tool service-хвосты.

## Проверки

- `TestR1098_StripsLegacyBridgeServiceTextFromHistory`
- `TestR1098_NoLegacyMarkersLeavesHistoryUntouched`
- Старые `TestR1063_PromptHasNoBridgeGuidanceInjection`,
  `TestR887_RepairRemovesTripTextAndCollapsesFailedPairs` и
  `TestR1065_*` остаются зелёными.
