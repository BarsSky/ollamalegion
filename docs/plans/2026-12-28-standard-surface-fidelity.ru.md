# R1220 — стандартная поверхность: буферизованный OpenAI SSE и reasoning

**Дата:** 2026-12-28  
**Статус:** первый исправленный дефект закрыт; остальные проверки открыты.  
**Коммит:** `99b9d1ba` (R1220).  
**Основание:** архив второго стенда `ollamalegion-diag-51907b1f01a5-20261228-100335.zip`
(образ cppworker `r1134`, без R1218/R1219) и правило AGENTS **P-9**.

## 1. Дефект

DSH отправлял 16 запросов через `/v1/chat/completions`. Все они попали в
серверный image/UniMate tool-loop (16 событий `image tool: инструменты
объявлены модели`), а worker получил их с `stream=false`:

- `image_tool_loop.go` принудительно делает первый ход non-stream;
- `writeBufferedChatResponse` переизлучает его как SSE через
  `synthesizeChatSSEWithSchemas`;
- синтезатор переизлучал только `content` и `tool_calls`;
- `message.reasoning_content`, который worker кладёт в non-stream JSON
  (`handlers_openai_chat.go`), терялся.

Это не особенность DSH: стандартный OpenAI-клиент получал неполный ответ на
стандартном транспорте. Исправление не содержит DSH-ветки.

## 2. Что изменено

- `emitBufferedMessageFieldsR1220` в `image_tool_loop.go` переизлучает все
  поля сообщения, кроме `role`, `content` и `tool_calls`:
  `reasoning_content` идёт первым, остальные — в детерминированном порядке.
  `content` и `tool_calls` остаются в канонических позициях и с прежней
  нормализацией схемы.
- Ollama-путь уже копирует поля сообщения в NDJSON; закреплён тестом, чтобы
  `message.thinking` не потерялся.
- Правило зафиксировано в `AGENTS.md` P-9: клиент-специфичное — только в
  адаптере с явным признаком; стандартные поля нельзя скрывать под клиента.

## 3. Тесты

- `TestR1220_BufferedSSEPreservesReasoningAndOtherMessageFields` — проверяет
  `reasoning_content`, `refusal`, `annotations`, `content`, порядок reasoning
  до content и отсутствие дубля content.
- `TestR1220_BufferedOllamaNDJSONKeepsThinking` — закрепляет `message.thinking`
  на Ollama-пути.
- `go test -tags llama_stub ./internal/balancer -run 'TestR1220|TestSynthesizeChatSSE'`
  — pass.

## 4. Открытые вопросы

- DSH: в image-логе `client_tools=0`, хотя worker видит `tools=39`. Это
  отдельный дефект композиции/наблюдаемости tools; нужно снять сырое тело
  запроса и проверить состав `client tools + server tools`.
- R470 (`CPPWORKER_TOOLS_THINKING=auto`) скрывает reasoning на `/api/chat` для
  tool-клиентов. Под P-9 это кандидат на пересмотр: стандартное поле
  `thinking` не должно скрываться в ядре; решение — через capability/адаптер
  или явный запрос клиента, после контрактного теста.
- Cline: повторные `run_commands` в архиве — отдельная тема; R776/R890
  остаются safety net, а не заменой проверке стандартной поверхности.
- Нужна матрица одной фикстуры по путям: direct stream, buffered tool-loop,
  non-stream, auto-stream для OpenAI и Ollama.

## 5. Проверка

- `go test -tags llama_stub ./internal/balancer` — pass (366 с).
- `go test -tags llama_stub ./internal/balancer -run 'TestR1220|TestSynthesizeChatSSE'`
  — pass.
- docs gates (`verify-docs-complete.py`, `check_docs_claims.py`) — pass.
- Structural-стражи `TestR506_NoRoundNamedProdFiles` и
  `TestR628_NoNewGiantFiles` остаются красными на **предсуществующем** долге
  (`internal/cppbackend/*_r11xx.go`, native build trees, разросшиеся WebUI
  файлы); наших новых production-файлов в их выводе нет.
