# R900 — task contract вместо заплаток: что теряется и как сохраняется

Дата: 2026-12-14. Статус: реализовано, выкачен `balancer:r900-contract2`,
живой Cline-подобный прогон подтверждён; ждём следующего реального Cline-хода.

> **R1053 (2026-12-21):** текстовая реконструкция task/compaction из этого
> плана удалена из core. R900 теперь принимает только явные
> `taskContextR1053` metadata от адаптера; Cline-адаптер ещё не реализован.
> См. [R1052/R1053-план](2026-12-21-agent-protocol-rules.ru.md) и
> [AGENTS.md](../../AGENTS.md). Историческое описание ниже не является
> актуальным поведением.

## 1. Что показал разбор полного пути

### Клиент

Cline 4.1.28, Auto Compact **on**, Strategy **Agentic**, Checkpoints **on**.
В `1-Cline.log`:

```text
18:21:48.978 Estimated prompt tokens exceed model context window
18:21:49.119 provider error AI_APICallError: Request Entity Too Large
18:21:49.145 Performed basic compaction
18:21:49.145 Context compaction completed
```

То есть при переполнении Cline **не сделал** agentic compaction, а ушёл в
`basic compaction` — правило-обрезку.

### Балансер

На том же ходе:

```text
prompt tokens (tokenizer): exact 33101
client_window_tokens: 32768
required_window_tokens: 33792
loaded_window_tokens: 32768
max_supported: 262144
worker_max_n_ctx: 34816
status: 413
error: client_context_window_exceeded
reason: prompt (33101) + minimum output (512 + 64 slack)
        does not fit the client-declared window (32768)
```

Балансер **не потерял** запрос: он его посчитал токенизатором и честно отклонил
до отправки воркеру. В воркер этот запрос вообще не уходил.

### Итог

Потери тела на пути клиент → балансер → воркер нет. Есть два других факта:

1. Cline при overflow fallback'ом выбирает basic compaction.
2. Basic compaction заменяет историю action-log'ом:

```text
[TASK RESUMPTION] ...
Earlier context was compacted.
Summary of your actions after the request above:
Files read: ...
```

Ни оригинального запроса, ни уточнений пользователя там нет. Модель получает
«продолжай», но не знает, что продолжать.

## 2. Почему agentic не сработал

Cline выполняет agentic compaction при приближении к лимиту, но в overflow
recovery у него предусмотрен fallback в basic compaction. Наблюдаемый 413 —
именно overflow recovery. Это поведение клиента, а не балансера.

Дополнительно: Cline для «других моделей» может падать в rule-based truncation
даже при включённом Auto Compact (официальная оговорка Cline docs). Локальная
Ollama-модель попадает в эту категорию.

## 3. Реализованное изменение: R900 task contract

Новый модуль:

`internal/balancer/task_contract.go`

Что делает:

- при первом реальном user-сообщении сохраняет **Original request**;
- все последующие реальные user-сообщения сохраняет как **clarifications**
  (дословно, с ограничением длины и количества);
- `[TASK RESUMPTION]`, `<hook_context>`, «продолжи» не считаются уточнениями;
- при обнаружении basic-compaction summary добавляет в system-сообщение:

```text
<TASK CONTRACT — authoritative>
Original request: ...
User clarifications (newest last):
- ...
The action summary below is NOT the task. Do not replace this goal with it.
</TASK CONTRACT>
```

- на обычных запросах body не меняется;
- tools/options/tool_calls сохраняются (raw JSON, не узкая структура);
- `LB_TASK_CONTRACT=off|shadow|on`; на стенде `on`;
- ledger в памяти, TTL 2 часа, без записи в лог текста задачи;
- новая задача Cline (system + один реальный user) заменяет старый ledger;
- реальные уточнения в накопленной истории добавляются к контракту;
- образ `balancer:r900-contract2` выкачен.

Точки вызова:

- `proxyRequestLlamaCpp` (streaming);
- `proxyRequestLlamaCppNonStream`.

Вызов стоит **до** preflight/413: оригинальный запрос сохраняется даже если
текущий ход будет отклонён по окну.

## 4. Живая проверка

Живой прогон через балансер с заголовками Cline (`User-Agent:
ai-sdk-provider-utils/5.0.58`, `X-Real-IP: 172.18.0.1`):

```text
first request: original + clarification
second request: basic compaction summary
```

Результат в `request-last.json` воркера:

```text
<TASK CONTRACT — authoritative>
Original request: Опиши проект и предложи решения
User clarifications (newest last):
- Уточнение: используй Docker Compose
...
```

Лог балансера:

```text
R900: task contract injected
goal_chars=105 clarifications=1
body_bytes_before=485 body_bytes_after=1023
```

Модель в этом же ходе ответила по цели:

```text
The user is asking to describe the `docker_view_reg` project and propose solutions
```

а не начала с повторного `read_files`.

Тесты:

```text
TestR900_TaskContractInjectedAfterBasicCompaction
TestR900_TaskContractPreservesToolCalls
TestR900_TaskContractShadowDoesNotChangeBody
TestR900_ResumptionDoesNotBecomeGoal
```

## 5. Что осталось

- Живой прогон Cline после 413/basic compaction: проверить, что в следующем
  ходе модель видит TASK CONTRACT и не перечитывает файлы без цели.
- Снизить вероятность 413: клиентское окно Cline должно оставлять резерв под
  ответ; либо включить управляемый рост окна вместо отказа.
- Сохранять ledger на диск/TTL дольше, если нужны рестарты балансера.
- Показывать task contract в WebUI «Тесты» (сейчас виден только в trace/логах).
