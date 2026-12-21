# R1052: протокольные правила для агентов, агент-независимый контракт и аудит Cline-заплаток

**Дата:** 2026-12-21. **Статус:** в работе (документация и правила).  
**Цель:** зафиксировать обязательные правила для всех будущих сессий и
агентов, чтобы новые исправления делались на правильном слое, а не
накапливали Cline-специфичные заплатки в общем ядре.

## 1. Проблема, которую закрывает план

Живой цикл Cline 2026-12-20 показал цепочку ошибок:

1. Модель получала противоречивый `<TASK CONTRACT>` с
   `Original request: Summarize this session for continuation...` вместо
   реальной задачи. Причина — R900 принимал Cline-запрос суммаризации
   (`tools=0`, 2 сообщения) за новую задачу.
2. R1051 склеивал `commands[]` с отдельным `cd` по семантике Cline
   `run_commands` и тем самым подменял смысл аргументов в общем worker.
3. R1050/R898 останавливал точный 4-шаговый цикл, но это лишь предохранитель.
4. R1049 strict policy добавлял инструкцию, которая не могла исправить
   испорченный task contract.

Это не одна «плохая модель» и не один «баг Cline». Это отсутствие
инвариантов между протокольным слоем, каноническим слоем и адаптерами.

## 2. Решение (зафиксировано)

- **Протокол первичен, агент вторичен.** Core не знает Cline/Roo/OpenHands
  и не содержит их строк/имён инструментов/compaction-эвристик.
- **Канонический Agent Tool Contract** описан в
  [agent-protocol-contract.ru.md](../architecture/agent-protocol-contract.ru.md)
  и [agent-protocol-contract.md](../architecture/agent-protocol-contract.md).
- **Адаптеры** владеют форматом поверхности и agent-specific деталями.
- **Tool definitions/arguments/ids** — passthrough; разрешены только
  протокольные преобразования формы. Семантическая «починка» аргументов
  запрещена.
- **Task/context state** — только явные метаданные/адаптер; скрытые инъекции
  по тексту запрещены.
- **Guards** — safety nets, не root fix.
- **AGENTS.md** в корне задаёт обязательный процесс для будущих сессий.

## 3. Чек-лист выполнения

### Этап 0. Анализ и фиксация правил

- [x] Провести исследование стандартов (OpenAI tool calling, Ollama,
  Anthropic, MCP, ACP, A2A) и разграничить слои.
- [x] Найти реальную причину R900-порчи task contract по захваченному
  prompt (`Original request: Summarize this session...`).
- [x] Разделить root cause / safety net / workaround для R900, R1049,
  R1050/R898, R1051, R1047/R1048.
- [x] Создать корневой [AGENTS.md](../../AGENTS.md) с обязательными
  правилами, антипаттернами, порядком работы и чек-листом.
- [x] Создать нормативный [Agent Tool Contract (RU)](../architecture/agent-protocol-contract.ru.md)
  и [EN](../architecture/agent-protocol-contract.md).
- [x] Создать этот план-трекинг с аудитом и чек-листами.

### Этап 1. Документация и индексация

- [x] Добавить документ в архитектурный индекс `docs/README.ru.md` и
  `docs/README.md`.
- [x] Добавить строку плана в `docs/plans/README.ru.md`.
- [x] Обновить `CHANGELOG.md` записью R1052.
- [x] Проверить docs gates: пары RU/EN, относительные ссылки, i18n/структура.
  Результат 2026-12-21: `verify-doc-pairs` — 0 проблем (108 пар),
  `verify-docs-complete` — 0 (1442 ссылки), `check_docs_claims` — 0.

### Этап 2. Миграция существующих Cline-специфичных обходов

- [x] R900: убрать текстовую реконструкцию task/compaction из core.
  Сделано в R1053: `task_contract.go` принимает только явные
  `taskContextR1053` metadata; без них — no-op. Текстовые compaction-строки
  Cline в core не читаются. Cline-адаптер, заполняющий metadata, ещё не
  реализован — это отдельный пункт этапа адаптеров.
- [x] R1051: вывести склейку `commands[]` из общего core-пути или закрыть
  отдельным Cline-адаптером. Не считать её решением цикла. Сделано в R1055:
  R1051 удалён из `cmd/cppworker`; семантическая склейка больше не выполняется
  в core. Если реальному Cline она понадобится, реализовать её только в
  Cline-адаптере с явным capability-сигналом.
- [x] R1050/R898: оставить как safety net, проверить отсутствие семантических
  правок tool-аргументов; не использовать как закрытие root cause. Проверено:
  guard анализирует пары вызов/результат и возвращает текст; аргументы не
  переписывает. См. `turn_loop_guard.go`, `turn_loop_guard_r898_test.go`.
- [x] R1049: проверить, что strict policy schema/capability-aware и не
  подменяет task state; оставить опциональной. Проверено: политика строится
  по фактическому `tools[]` (`assistant_policy.go`), task state не меняет;
  остаётся opt-in политикой бэкенда.
- [x] R1047/R1048 и парсеры вывода модели: проверить generic-тесты формата,
  не завязанные на одного клиента. Проверено: тесты работают с аргументами
  tool-call/JSON/XML и raw-выводом модели, а не с Cline-именами; это слой
  парсера вывода модели, не семантика агента.

### Этап 3. Реализация канонического слоя и адаптеров

- [x] Ввести явный канонический envelope (protocol, messages, tools,
  metadata) и адаптеры поверхностей OpenAI Chat/Responses, Ollama native,
  Anthropic Messages (в объёме реально поддерживаемых поверхностей).
  Сделано в R1056: `internal/agentprotocol`; Cline-адаптер использует его.
- [x] Для каждого адаптера зафиксировать, какие поля он преобразует
  (только протокольные) и какие agent-specific события передаёт явно.
  Проверено conformance-тестами четырёх поверхностей (tools/schema,
  tool_calls/tool_call_id, arguments/results без смысловой подмены).
- [x] Убрать из core функции, зависящие от имён инструментов конкретного
  агента; оставить capability/schema-слой. Сделано в R1055 и R1057:
  - R1055 убрал semantic rewrite `commands[]`;
  - R1057 убрал alias-подмену `write_file → editor` и переписывание аргументов
    (`declared_tool_filter.go`): неизвестный вызов теперь только отбрасывается;
  - подсказки `client_tool_guidance`/`client_error_hints` больше не называют
    конкретные инструменты в тексте; оставшиеся списки имён — capability
    классификаторы (command/file-tool) и шаблоны ошибок клиента, не выбор
    агента/протокола.
- [x] Cline-адаптер: явно определять compaction и передавать
  `taskContextR1053`; без адаптера R900-контракт для Cline не инжектится
  (сознательно, чтобы не было ложной реконструкции task). Сделано в R1054:
  `internal/agentadapter/cline_adapter.go`.

### Этап 4. Conformance и проверка

- [x] Добавить фикстуры минимум для двух протоколов/агентов:
  OpenAI-compatible Chat, Ollama native; дополнительно Anthropic/MCP при
  наличии поверхности. Сделано: `internal/agentprotocol/envelope_test.go`
  покрывает OpenAI Chat, Responses, Ollama native, Anthropic Messages.
- [x] Round-trip тест: tools definitions / tool_call_id / arguments / results
  без смысловых изменений. Проверено теми же conformance-тестами и
  `TestR1053`/`TestClineAdapter`.
- [x] Отрицательные тесты:
  - Cline compaction-summary запрос не меняет task state — covered
    `TestClineAdapterSummaryRequestDoesNotReplaceTask` и `TestR1053_*`;
  - `Context summary`/`<SYSTEM_NOTICE>` не становятся clarifications —
    covered `TestClineAdapterSyntheticContextSummaryNotClarification` и
    `TestClineAdapterTaskStartAndCompaction`;
  - несуществующий tool не подменяется похожим — covered
    `TestR1055_UnknownToolNameIsPreserved`;
  - семантический rewrite аргументов не происходит — covered
    `TestR1055_CommandArrayIsNotRewrittenByCore`.
- [x] Capture-проверка реального prompt: нет чужого task contract, старых
  summary/команд, подменённых tool definitions. Проверено 2026-12-21 на
  Cline-подобной паре task start + explicit compaction через balancer/worker:
  prompt-last содержит `Original request: Write app.py in ...`, не содержит
  `Original request: Summarize this session`, tool definition `editor` на месте.
- [x] Живой smoke на **не-Cline** агенте/клиенте (минимум один): стандартный
  OpenAI-compatible tool-loop (`scripts/smoke_openai_tool_agent.py`) вернул
  `tool=echo id=call_echo args={"value":"ok"}` и финальный ответ после
  tool_result; Cline-специфика не участвовала.

## 4. Как понять, что план закрывает проблему (а не маскирует)

| Прошлая проблема | Что в плане закрывает её |
|---|---|
| R900 подменил задачу на Cline summary | I-6/I-7 + удаление текстовой реконструкции из core + явные metadata/адаптер |
| R1051 менял смысл `commands[]` | I-4 + запрет semantic rewrite + quarantine/перенос в адаптер |
| R1050 guard только останавливал цикл | P-4: guard не считается root fix; обязательна фикстура и слой поломки |
| R1049 не лечил испорченный контекст | P-3: task state только явный; strict — opt-in policy, не замена контракту |
| Cline-строки/имена в core | P-1/P-2 + conformance на двух протоколах + аудит |
| Потеря правил между сессиями | AGENTS.md + этот план с чек-листами + docs index/CHANGELOG |

Этапы 1–4 закрыты в R1053–R1057: R900 переведён на явные metadata, Cline-
адаптер добавлен, R1051 и R428 alias-подмена удалены из core, канонический
слой и conformance-тесты добавлены, live capture и non-Cline smoke выполнены.
Открытых чек-листов в плане нет. Остаточные проверки вне чек-листа: повторный
реальный прогон Cline после R1055/R1057 (особенно отброшенные необъявленные
вызовы) и полноценный сторонний агент, а не только protocol client.

## 5. Риски и ограничения

- Компакция Cline не является частью стандарта LLM tool calling; её
  распознавание возможно только в Cline-адаптере или по явному сигналу.
- MCP/ACP/A2A не определяют семантику shell/cwd; нельзя выводить её из
  имени инструмента.
- Модель может не следовать инструкциям даже при корректном контракте;
  это фиксируется на слое модели/оценки, но не оправдывает подмену
  аргументов в core.
- Живой smoke выполнен на независимом OpenAI-совместимом protocol client
  (`scripts/smoke_openai_tool_agent.py`), а не на полноценном стороннем агенте
  вроде Roo/Claude Code/OpenHands; отдельный прогон такого агента остаётся
  ручной проверкой.
- MCP/ACP/A2A не являются модель-фейсинг поверхностями OllamaLegion и не
  реализованы как адаптеры; покрыты OpenAI Chat/Responses, Ollama native и
  Anthropic Messages.
- Канонический envelope используется Cline-адаптером; существующие
  трансляторы балансера (`anthropic_api.go`, `responses_api.go`) пока
  сохраняют собственную логику и не переведены целиком на canonical Request.

## 6. Артефакты

- [AGENTS.md](../../AGENTS.md)
- [Agent Tool Contract (RU)](../architecture/agent-protocol-contract.ru.md)
- [Agent Tool Contract (EN)](../architecture/agent-protocol-contract.md)
- [Диагностика агентского цикла](../architecture/agent-loop-diagnostics.ru.md)
- [Каталог планов](README.ru.md)

## 7. Продолжение (2026-12-21): loop safety architecture

Текущие задачи и открытые хвосты вынесены в отдельный трекинг
[2026-12-21-loop-safety-architecture.ru.md](2026-12-21-loop-safety-architecture.ru.md)
и контракт [loop-safety-contract.ru.md](../architecture/loop-safety-contract.ru.md).
Закрыто в L1/R1064: R776 session-scoped и output-aware; R898 больше не
дублирует consecutive; R891 marker перенесён в system-политику. Открыто:
D-L1-5 (read-only классификация R898), затем блоки P1/T1/V1/D1/M1.
