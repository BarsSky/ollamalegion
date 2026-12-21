# Канонический Agent Tool Contract: протоколы, адаптеры и запрет agent-заплаток

**Статус:** действует с 2026-12-21. **Нормативный документ.**  
**Связанные документы:** [AGENTS.md](../../AGENTS.md),
[план-трекинг](../plans/2026-12-21-agent-protocol-rules.ru.md),
[агентский цикл](agent-loop-diagnostics.ru.md).

---

## 1. Зачем нужен контракт

OllamaLegion находится между разными агентами и разными модельными API.
Попытки «подлечить» конкретного агента в общем ядре уже приводили к
противоречиям:

- R900 восстановление задачи по тексту Cline compaction приняло запрос
  суммаризации за новую задачу и подставило модели противоречивый
  `<TASK CONTRACT>`;
- R1051 склеивал `commands[]` по семантике Cline `run_commands` и молча менял
  аргументы инструмента;
- R1050/R898 останавливал точный цикл, но не объяснял, почему модель его
  начала;
- R1049 добавлял строгую инструкцию, которая не исправляет испорченный
  контекст.

Такие правки лечат симптом на одном клиенте и ломают/искажают поведение
другого. Настоящий контракт фиксирует границу между ядром и адаптерами.

**Главный принцип: протокол первичен, агент вторичен.**

---

## 2. Какие стандарты существуют (и где они заканчиваются)

Единого стандарта на весь путь «клиент → агент → LLM → инструмент» нет.
Нельзя считать один слой заменой другого.

| Слой | Стандарт / формат | Что стандартизует | Чего не стандартизует |
|---|---|---|---|
| Модельный tool calling | OpenAI Chat Completions / Responses (`tools`, `tool_calls`, `tool_call_id`, `function_call_output`) | Обмен определениями функций, вызовами и результатами с моделью; де-факто его копируют многие API | Имена и семантику инструментов конкретного агента, compaction-формат, cwd/параллельность shell |
| Модельный tool calling (варианты) | Anthropic Messages (`tools[].input_schema`, `tool_use`, `tool_result`); Ollama native `/api/chat` | Свои формы представления tools/tool calls | Не являются единым кросс-вендорным протоколом; требуют адаптера поверхности |
| Доступ к инструментам | [MCP Tools](https://modelcontextprotocol.io/specification/2025-06-18/server/tools): `tools/list`, `tools/call`, JSON Schema `inputSchema` | Discovery и вызов инструментов, схема аргументов | Модельный чат-протокол; семантику исполнения (cwd, права, параллельность) |
| Редактор ↔ агент | [ACP](https://agentclientprotocol.com/protocol/v1/overview) (JSON-RPC) | Сессии, tool calls, разрешения, поток событий | Формат `/api/chat` конкретного LLM-сервера |
| Агент ↔ агент | [A2A](https://a2a-protocol.org/latest/specification/) | Делегирование задач, состояния задач, streaming | Формат вызова tool у LLM |

Официальные ориентиры:

- OpenAI function calling: <https://platform.openai.com/docs/guides/function-calling>
- Anthropic tool definitions: <https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools.md>
- MCP Tools: <https://modelcontextprotocol.io/specification/2025-06-18/server/tools>
- ACP: <https://agentclientprotocol.com/protocol/v1/overview>
- A2A: <https://a2a-protocol.org/latest/specification/>

Вывод: для OllamaLegion нужен **собственный канонический контракт** и
**адаптеры протоколов**, а не поиск «универсального» поведения конкретного
клиента.

---

## 3. Слои и владение особенностями

```text
Агент/клиент (Cline, Roo, OpenHands, Claude Code, Codex, ...)
   │  surface: OpenAI Chat / OpenAI Responses / Ollama native / Anthropic / ...
   ▼
Адаптер протокола/клиента        ← только здесь допустимы agent-specific детали
   │  (session/task metadata, compaction events, особые поверхности)
   ▼
Канонический слой OllamaLegion   ← agent-agnostic
   │  messages, tool definitions, tool calls, results, явные metadata
   ▼
cppworker / llama.cpp / Ollama   ← модель и её шаблон
```

Клиент/исполнитель инструментов выполняет вызовы и возвращает результаты.
Ядро не исполняет семантику инструмента и не должно её предполагать.

| Компонент | Отвечает | Не должен знать |
|---|---|---|
| Клиент/агент | Свои tools/schema, исполнение, compaction, cwd, права | Внутренние R-флаги балансера |
| Адаптер | Формат поверхности, нормализация tools/messages, явные task/session signals | Реализацию маршрутизации моделей сверх необходимого |
| Канонический слой | Инварианты сообщений, tools, tool calls | Имена вроде `run_commands`/`editor`, тексты `Summarize this session...` |
| cppworker/модель | Сборка промпта из объявленных tools, разбор вывода модели | Семантику исполнения tool у конкретного агента |
| Исполнитель инструментов | Реальное cwd/права/параллельность | Как балансер собирает prompt |

---

## 4. Канонический контракт

### 4.1. Запрос

Минимальные поля канонического запроса:

- `protocol`: поверхность входа (`openai-chat`, `openai-responses`,
  `ollama-native`, `anthropic-messages`, ...);
- `model`;
- `messages[]`: роли, content, tool calls, tool results, `tool_call_id`;
- `tools[]`: `name`, `description`, `input_schema` (JSON Schema);
- `tool_choice` и protocol-специфичные параметры — как есть;
- `metadata` (если доступны явно): `task_id`, `session_id`, `compaction`,
  `continuation`, версия адаптера.

`metadata` **не выводятся из текста сообщений**. Если клиент их не прислал,
поле отсутствует.

### 4.2. Инварианты (обязательны)

| ID | Инвариант |
|---|---|
| I-1 | Определения `tools[]` (имя, описание, JSON Schema) доходят до модели без смысловой подмены. |
| I-2 | Меняются только поля, необходимые для формы целевой поверхности (например, `arguments` string ↔ object). |
| I-3 | `tool_call_id`, имена и порядок tool calls/results сохраняются. |
| I-4 | Семантика аргументов не переписывается: никакой склейки `commands[]`, нормализации `cd`, замены путей, «улучшения» параметров. |
| I-5 | Валидация аргументов по JSON Schema даёт явную ошибку; нельзя выдавать невалидный вызов за валидный. |
| I-6 | Context/task state не создаётся по текстовым совпадениям (`Summarize this session...`, `Context summary:`, `[Bot tool calls]` и т.п.). |
| I-7 | Источником task/compaction/continuation служат явные метаданные или адаптер, знающий протокол; иначе инъекция не делается. |
| I-8 | Guards (loop guard, повторы, обрезка истории) — safety nets, а не исправление причины; они не должны менять semantic payload инструментов. |
| I-9 | Любое изменение prompt-контекста имеет имя, наблюдаемость (лог/трасса) и выключатель/условие применения. |
| I-10 | Новая логика проверяется минимум на двух протоколах/агентах, если меняется tool/context-путь. |
| I-11 | Потоковый адаптер не шлёт content после закрытия text part: остаток/пояснение уходит обычной content-дельтой до финального `done`-кадра, а не в его `message.content`. |

### 4.3. Ошибки и отказы

Ошибка протокола/валидации должна быть видимой: код, поле, причина,
`request_id`. Нельзя «чинить» вызов догадкой и отправлять клиенту другой
смысл.

---

## 5. Context / task state

### 5.1. Нельзя

- определять новую задачу по количеству сообщений (Cline compaction-запрос
  может иметь ровно system+user и `tools=0`, как обычная задача);
- извлекать task goal из текста суммаризации/compaction;
- класть фрагменты старого summary в `User clarifications` и выдавать их за
  слова пользователя;
- считать «авторитетным» контракт, который противоречит текущему запросу.

### 5.2. Можно

- принимать `task_id`/`session_id`/capability-флаги от адаптера;
- в **адаптере Cline** опознавать его compaction и передавать нормализованное
  событие `compaction`/`continuation` в канонический слой;
- использовать task state только как явную, логируемую функцию; при
  отсутствии сигнала — не вмешиваться.

### 5.3. Живой пример ошибки (R900)

В захваченном промпте модели было:

```text
<TASK CONTRACT — authoritative>
Original request: Summarize this session for continuation. Be concise and factual.
```

Хотя реальная задача — `app.py` в `D:\docker_view_reg\hub-server`.
Cline-запрос суммаризации с `tools=0` и двумя сообщениями был принят R900 за
новую задачу. Правка «добавить строку в фильтр Cline-текста» не является
архитектурным решением: это снова Cline-специфика в core. Правильный путь —
явные метаданные/адаптер или отказ от инъекции.

---

## 6. Tool definitions и tool calls

### 6.1. Разрешено

- нормализация формы для целевой поверхности;
- проверка JSON Schema и явная ошибка;
- сохранение `id`, порядка, имени и аргументов;
- capability-aware инструкции, построенные по фактическому `tools[]`
  (например, «используй один из объявленных файловых инструментов» без
  упоминания отсутствующих).

### 6.2. Запрещено

- вставлять имена инструментов, которых нет в `tools[]`;
- переименовывать/подменять инструмент;
- склеивать, разбивать или переписывать аргументы по смыслу;
- молча менять `commands[]`, `cd`, пути, `patch`, `content` и т.п.;
- опираться на имена `editor`/`run_commands` как на общесистемные;
- считать, что MCP/агентский стандарт задаёт cwd/параллельность shell —
  это не так.

### 6.3. Что делать с Cline-спецификой

Особенности Cline (имена `editor`/`apply_patch`, его `run_commands`,
compaction-строки) допустимы только в **Cline-адаптере**. В core их нет.

---

## 7. Аудит уже существующих обходов

| Механизм | Классификация | Статус / следующий шаг |
|---|---|---|
| R900 task contract | нарушал I-6/I-7: текстовая реконструкция задачи | **исправлено в core (R1053)** и Cline-адаптере (R1054): core принимает только явные `taskContextR1053` metadata; без них no-op, Cline-специфика — в `internal/agentadapter` |
| R1051 merge `commands[]` | нарушал I-4: semantic rewrite аргументов | **удалено из core (R1055)**: worker больше не склеивает команды; если Cline-адаптеру это понадобится — только явный adapter, не core |
| R428 alias `write_file → editor` | нарушал I-1/I-4: молчаливая подмена имени инструмента и аргументов | **удалено из core (R1057)**: неизвестный вызов только отбрасывается с явной причиной; подсказки generic |
| R1060 финальный `done` с хвостом content | нарушал I-11: после text-end клиенту уходил text-delta; Cline показывал `text part … not found` | **исправлено (R1060)**: хвост/пояснение отдаётся content-дельтой до пустого `done`-кадра |
| R1050/R898 loop guard | safety net, нарушает I-8 только если использован как root fix | оставить как защиту, не закрывать им причину |
| R1049 strict assistant | capability-aware policy; допустима как opt-in | проверить, что не подменяет task state; держать выключенной/выборной |
| R1047/R1048 | ремонт **вывода модели** (Qwen XML/JSON) на слое парсера | допустимо, если тесты generic по формату, не по одному клиенту |
| R887/R455/R457 etc. | подсказки по истории | проверить отсутствие agent-specific имён/строк в core; оставить только как явные safety/policy |

Полная миграция — в [плане](../plans/2026-12-21-agent-protocol-rules.ru.md).

---

## 8. Тестирование и conformance

Для любого изменения tool/context-пути требуется:

1. **Failing fixture до правки**, проходящая после.
2. **Round-trip проверка**: tools definitions, сообщения, tool calls и results
   доходят без изменения смысла; меняется только форма поверхности.
3. **Минимум два протокола/агента**:
   - OpenAI-compatible Chat/Responses;
   - Ollama native;
   - Anthropic Messages (если поддерживается поверхностью);
   - MCP-клиент/инструмент, если затронут MCP.
4. **Capture-проверка**: в собранном prompt нет чужих task-контрактов,
   старых summary/команд, подменённых tools definitions.
5. **Негативные тесты**: compaction-summary-запрос не меняет task state;
   текст с маркерами другого агента не становится «новой задачей»; вызов
   несуществующего инструмента не подменяется похожим.
6. **Документация**: RU/EN-пара, ссылки, CHANGELOG, чек-лист плана.

---

## 9. Наблюдаемость

Логи/трассы должны позволять ответить на вопросы:

- какой адаптер и protocol surface приняли запрос;
- какие tools names/schema пришли и ушли (без утечки секретов/содержимого);
- был ли task metadata/compaction event явным;
- какие поля были преобразованы протокольно;
- какой guard сработал и почему.

Нельзя логировать полный пользовательский текст по умолчанию; debug-capture —
отдельным флагом.

---

## 10. Миграционный план

См. [docs/plans/2026-12-21-agent-protocol-rules.ru.md](../plans/2026-12-21-agent-protocol-rules.ru.md).
План содержит чек-листы по R900/R1051, адаптерам, conformance-фикстурам
и независимому от Cline smoke-тесту.

---

## 11. Стандарты

- OpenAI function calling: <https://platform.openai.com/docs/guides/function-calling>
- Anthropic tool definitions: <https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools.md>
- MCP Tools: <https://modelcontextprotocol.io/specification/2025-06-18/server/tools>
- ACP: <https://agentclientprotocol.com/protocol/v1/overview>
- A2A: <https://a2a-protocol.org/latest/specification/>
