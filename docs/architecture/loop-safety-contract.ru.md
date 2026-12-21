# Контракт безопасности агентского цикла

**Статус:** L1, нормативный черновик на 2026-12-21. Этот документ фиксирует
термины, порядок слоёв и инварианты; поведение guards им не меняется.
Открытые решения перечислены в §6 и должны быть приняты до изменения
семантики.

**Связанные документы:** [AGENTS.md](../../AGENTS.md),
[Agent Tool Contract](agent-protocol-contract.ru.md),
[диагностика агентского цикла](agent-loop-diagnostics.ru.md),
[feature switches](feature-switches.ru.md).

## 1. Зачем нужен контракт

R776, R887, R890, R891 и R898 исторически добавлялись как отдельные
предохранители. Они смотрят на разные представления одного и того же хода:
на текущие сгенерированные tool calls (R776), на исходную историю запроса
(R898), на классификацию хода (R890) и на применение reset (R891). Без
общего контракта их пороги и действия начинают противоречить друг другу:
один guard считает попытки, другой — доставленные пары, третий — результат
наблюдения.

Предохранители не являются исправлением причины. Они обязаны быть
детерминированными, наблюдаемыми и проверяемыми фикстурами. Любая новая
эвристика в этом слое — отдельная safety-net функция, а не подмена
протокола.

## 2. Термины

- **call signature** — имя инструмента + канонизированный JSON аргументов
  (`toolCallSignatureR776`). Семантика аргументов не меняется; канонизация
  нужна только для сравнения.
- **observation signature** — call signature + хеш фактически доставленного
  tool result (`analyzeHistoryR889`).
- **доставленный вызов (delivery)** — tool call, реально отправленный
  клиенту в ответе модели.
- **сгенерированная попытка (attempt)** — вызов, который модель
  сгенерировала, но guard мог не доставить.
- **соседняя пара** — assistant-сообщение с tool call и следующий за ним
  tool-результат.
- **периодический цикл** — повторяющаяся последовательность observation
  signatures (R898).
- **polling** — одинаковые аргументы при меняющихся результатах: это не
  цикл, а ожидание изменения состояния.
- **turn policy** — классификация хода R890 (`normal`, `clean_reset`,
  `hold`); само решение ещё не означает действия.
- **reset/terminal** — явное действие R891, включаемое отдельно от R890.

## 3. Порядок слоёв

1. **Вход:** модель, `tools[]`, история сообщений и исходные tool results.
2. **R890 — классификация хода** по исходной истории (`req.Messages`).
   По умолчанию `shadow`: пишет трассу/лог и не меняет поведение.
   Решение применяется только через R891.
3. **R898 — full-history guard** по исходной истории, до reset и до R887.
   Он может вернуть guard-ответ или только записать трассу в `shadow`;
   историю не переписывает.
4. **R891 — turn reset** (если явно включён): clean reset / continuation /
   terminal; на compaction reset не срабатывает.
5. **Сборка prompt:** R887 удаляет synthetic R776 guard-текст из prompt и
   схлопывает повторные **неудачные** командные пары. R887 не меняет
   историю клиента и не добавляет service text в user/tool.
6. **Генерация** модели.
7. **R776 — delivery guard** на сгенерированных tool calls: разрешает
   доставить `limit` одинаковых вызовов, блокирует следующий.
8. **Клиент** исполняет доставленные вызовы; результаты возвращаются в
   следующем запросе.

## 4. Инварианты

| ID | Инвариант |
|---|---|
| LS-1 | Guard не переписывает определения клиентских инструментов, их аргументы и tool results по смыслу. Он может подавить вызов, вернуть собственный текст или выполнить только явно перечисленную prompt-гигиену. |
| LS-2 | Для R776 `limit=N` означает N **доставленных** вызовов; N+1 блокируется. Текст/лог называют число доставленных и отдельно — остановленную попытку. |
| LS-3 | Действие применяется только при явной политике: R890 в `shadow` не действует; R891 по умолчанию выключен; compaction никогда не является reset-ом. |
| LS-4 | Одинаковые аргументы с меняющимся результатом — polling, а не цикл. R898/R890 учитывают output; R776 с R1064 считает polling по последним двум наблюдениям сигнатуры и сбрасывает delivery-счётчик. |
| LS-5 | Порог и действие имеют один источник истины для своего слоя: R776 владеет consecutive delivery, R898 — циклами/read-only; consecutive-ветка из R898 удалена (R1064). |
| LS-6 | Состояние guard имеет явную область: `(model, session/task)`. R776 с R1064 ключуется по `(model, X-Session-ID)`; прямой вызов воркера без заголовка сохраняет model-only fallback. |
| LS-7 | В user/tool-сообщения не попадает service text bridge; R887 guidance удалён в R1063, `[BRIDGE RESET R891]` в R1064 перенесён в system-политику. |
| LS-8 | Наблюдаемость: request_id, mode, signature, delivered/blocked count, действие и причина; пользовательский/инструментальный текст в логи по умолчанию не пишется. |
| LS-9 | Guard — safety net, а не root fix. Изменение поведения требует failing fixture, проверки слоя и live/Conformance-проверки. |
| LS-10 | Проверка как минимум двух протоколов/поверхностей, если меняется общий tool/context-путь; для loop guard — OpenAI/Ollama и не-Cline клиент. |
| LS-11 | Имена инструментов не являются признаком платформы. Read-only для R898: сначала явная metadata (`readOnlyHint` / `annotations.readOnlyHint`, tool или function); name-fallback — только если metadata отсутствует (D-L1-5 принято). |
| LS-12 | TTL/eviction и сброс состояния документированы; TTL не должен маскировать другой слой. |

## 5. Текущее состояние (2026-12-21)

| Guard | Сейчас | Известный зазор |
|---|---|---|
| R776 | N доставленных, N+1 блокируется (R1063); R1064: output-aware по последним двум наблюдениям, state `(model, X-Session-ID)`, fallback per-model; TTL 30 минут | не сбрасывается R887/R890/R891; пока подключён только к native `/api/chat` tools-пути (покрытие OpenAI-поверхности — T1) |
| R898 | default on; только периодические циклы (2..4) и read-only streak 12; consecutive-ветка удалена (R1064); `shadow`/`off` доступны; read-only — explicit metadata, name-fallback при её отсутствии | цикловые пороги — константы; metadata — необязательное расширение OpenAI Chat |
| R890 | default shadow; `on` в коде тоже shadow; clean_reset candidate при повторе пары/guard-тексте | действие без R891 не применяется; большой reset-plan (в реальном кейсе drop 103–108 сообщений) не проверен как безопасный |
| R891 | default off; clean reset/continuation/terminal; compaction skip; R1064: пояснение в system-политике, `[BRIDGE RESET R891]` удалён | включать только после live A/B; reset-plan не проверен как безопасный |
| R887 | prompt-only: удаляет synthetic guard, схлопывает повторные failed-пары; guide-инъекции нет | успешные повторные пары не схлопываются; R887 не меняет историю клиента |

## 6. Принятые решения и открытый хвост

**D-L1-1 — принято: R776 учитывает результат.**
R776 сравнивает последние два наблюдения сигнатуры; если результаты
различаются, это polling, вызов доставляется, delivery-счётчик сигнатуры
сбрасывается. Стабильный одинаковый хвост снова считается циклом.

**D-L1-2 — принято: `(model, session key)`.**
Балансер передаёт `X-Session-ID` воркеру; R776 ключует состояние по
`(model, X-Session-ID)`. Прямой вызов воркера без заголовка сохраняет
model-only fallback. Task key остаётся доступным через ту же явную metadata.
R1091: `X-Session-ID` обязан быть стабильным между HTTP-запросами одного
диалога; per-request `X-Request-ID` в него не входит (иначе R776 не видит
повтор и клиент ловит собственный loop guard). Артефакт:
`TestR1091_RequestIDDoesNotSplitLoopSession`.

**D-L1-3 — принято: R898 только циклы/read-only.**
Consecutive-ветка R898 удалена; R776 владеет consecutive delivery. R898
отвечает за периодические циклы и read-only streak, использует отдельные
цикловые константы.

**D-L1-4 — принято: R891 остаётся off, marker — в system.**
`R890` остаётся shadow; R891 не включается до отдельной live-проверки.
`[BRIDGE RESET R891]` удалён из user-сообщений; пояснение reset добавляется
в system-политику. Clean reset по-прежнему не срабатывает на compaction.

**D-L1-5 — принято (2026-12-21): explicit metadata + name fallback.**
R898 принимает необязательные `annotations.readOnlyHint` / `readOnlyHint` на
tool или function; явный `true/false` авторитетен и перекрывает name-fallback.
Без metadata сохраняется прежний список read-only имён как capability-классификатор
для Cline и других клиентов, которые metadata не присылают. Новые имена
добавляются только с тестом. Артефакты: `TestD_L1_5_ExplicitReadOnlyHint`,
`TestD_L1_5_CustomReadToolCycleNeedsMetadata`.

## 7. Conformance

- R776: `TestR776_LoopGuardTripsOnIdenticalCalls`, R883 integration —
  проверяют N доставок и блок N+1.
- R1064 R776: `TestR1064_R776SessionScope`,
  `TestR1064_R776PollingResetsCounterAndStableTailCountsAgain`,
  `TestR1064_LoopSessionKeyFromHeader` — session isolation, output-aware
  polling/reset, явный header.
- R887: `TestR1063_PromptHasNoBridgeGuidanceInjection` — guard удалён,
  service-text инъекции нет.
- R890/R898: `TestR890_RepeatedSuccessfulCallsAreResetCandidate`,
  `TestR890_SameArgsChangingOutputIsPollingNotReset`,
  `TestR898_*`; `TestR898_ConsecutivePairsAreNotFullHistoryLoop` подтверждает,
  что consecutive-ветка R898 удалена.
- D-L1-5: `TestD_L1_5_ExplicitReadOnlyHint`,
  `TestD_L1_5_CustomReadToolCycleNeedsMetadata` — metadata-first, explicit
  false перекрывает name-fallback, без metadata список имён сохранён.
- R891: `TestR891_FirstRequestResetsAndDropsHistory`,
  `TestR891_ContinuationKeepsOnlySuffix` — политика reset в system, marker в
  сообщениях отсутствует.
- L1 fixture: `TestL1_SecondStandResidualPattern` — воспроизводит остаточный
  паттерн второго стенда (2 доставленные пары + synthetic guard): R898 не
  срабатывает, R890 видит clean_reset candidate, R887 удаляет guard, но
  сохраняет успешные пары.

## 8. Ссылки

- [AGENTS.md](../../AGENTS.md)
- [Agent Tool Contract (RU)](agent-protocol-contract.ru.md)
- [Agent Tool Contract (EN)](agent-protocol-contract.md)
- [Диагностика агентского цикла](agent-loop-diagnostics.ru.md)
- [Feature switches](feature-switches.ru.md)
- [План L1](../plans/2026-12-21-loop-safety-architecture.ru.md)
