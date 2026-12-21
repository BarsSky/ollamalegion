# Контракт JSON Schema validation

**Статус:** V1/R1067, 2026-12-21. Валидируются все объявленные инструменты с
разбираемой схемой; `strict:true` — клиентский hint, а не переключатель
серверной проверки.

**Связано:** [AGENTS.md](../../AGENTS.md), [Agent Tool Contract](agent-protocol-contract.ru.md),
[канал model-facing инструкций](prompt-instruction-channel.ru.md).

## 1. Правило

Перед отдачей `tool_calls` клиенту воркер проверяет аргументы каждого
известного инструмента по объявленной JSON Schema. Невалидный вызов не
доставляется: сначала (если безопасно) одна repair-попытка модели, затем
явная ошибка протокола/поверхности.

- Клиентские `tools[]`, имена, описания и схемы не переписываются.
- `strict:true` не ослабляет и не включает проверку: она общая.
- Неизвестное имя инструмента обрабатывается существующим declared-tool
  фильтром, а не угадывается по схеме.
- Проверка не подменяет семантику аргументов и не дописывает поля.

## 2. Поддерживаемое подмножество

Проверяются:

- `type`: строка или массив строк (например `["string","null"]`);
- `enum`, `const`;
- `properties`, `required`, `additionalProperties:false`;
- `items` для массивов;
- `anyOf` (хотя бы одна ветка), `oneOf` (ровно одна ветка).

Не поддерживаются и **не угадываются**: `allOf`, `$ref`, `pattern`,
числовые/строковые ограничения (`min*`/`max*`), `format`, schema-вариант
`additionalProperties`, условные `if/then/else`. Для таких схем проверяется
только поддерживаемая часть; это фиксируется как ограничение, а не выдаётся
за полную JSON Schema.

## 3. Поток

1. Модель сгенерировала вывод.
2. Парсер поверхности извлёк `tool_calls` (протокольные преобразования
   формы разрешены, смысловая подмена — нет).
3. `toolCallViolationsR1067` проверяет все известные tools.
4. Если есть нарушения:
   - при `emittedLen==0 && !anyStreamed` и включённом
     `CPPWORKER_STRICT_ARGS_RETRY` (историческое имя; общий retry-свитч) —
     одна repair-попытка с system-инструкцией `appendToolRepairInstruction`;
   - после неё проверка повторяется;
   - если нарушения остались (или retry недоступен) — **явная ошибка**, а
     `tool_calls` не отдаются.
5. Валидные вызовы идут обычным путём.

## 4. Форма ошибки

- `/api/chat` nonstream: HTTP 422, JSON `{error, code:"tool_schema_invalid",
  model, violations}`.
- `/api/chat` tools-stream: NDJSON error-кадр (`done:true`,
  `done_reason:"error"`, `error`, без `tool_calls`).
- `/v1/chat/completions` nonstream: HTTP 422, OpenAI-style
  `{error:{message,type,code}, violations}`.
- `/v1/chat/completions` stream: SSE error-кадр `finish_reason:"error"` с
  `error`/`code`, затем `[DONE]`, без `tool_calls`.

Ошибка содержит пути/причины нарушений, но не сырые аргументы клиента.
`strict:true` сохраняет смысл клиентского structured-output требования, но
больше не является единственным гейтом проверки.

## 5. Проверки

- `TestV1_NonStrictToolValidated` — non-strict инструмент с `required`
  проверяется.
- `TestV1067_TypeArrayAndOneOf` — `type` массивом и точная семантика `oneOf`.
- `TestR247_StrictViolations`, `TestR247_AnyOfAccepted` — required/type/enum/
  items/additionalProperties/anyOf.
- `TestV1067_ExplicitErrorWritersDoNotEmitToolCalls` — 422/NDJSON/SSE-ошибка
  без `tool_calls`.
- `TestV1067_...` / full `go test -tags llama_stub ./cmd/cppworker` — общий
  прогон; live-проверка выполняется на текущем стенде после раскатки.

## 6. Открыто

- `CPPWORKER_STRICT_ARGS_RETRY` сохраняет историческое имя; в D1 или
  отдельном изменении решить, нужно ли переименование/alias ретрай-свитча.
- Live-проверка принудительно невалидного вывода модели не является
  детерминированной; контракт и ошибки покрыты unit-тестами, live-проверка
  выполняется при следующем реальном невалидном вызове.
