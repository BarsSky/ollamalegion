# R1063 — R776: лимит доставок и блок на N+1; удаление Bridge guidance

**Статус:** код и тесты готовы; ждёт раскатки/live-проверки.

## 1. Две причины, обе подтверждены

### R776 считал попытки, а не доставки

При `CPPWORKER_TOOL_LOOP_LIMIT=3` доставлялись только **две** одинаковые
команды: третья генерация блокировалась, но в счётчике и тексте было «3».
Второй стенд: `failures.json` `tool_loop_breaker` с `repeat_count=3`, а R890
позже показывает `max_repeat=2` и `guard_texts=1` по той же сигнатуре
`run_commands:68336795708d`.

Исправление: R776 хранит число **доставленных** одинаковых вызовов; первые
`limit` доставляются, `limit+1` блокируется. В сообщении и логах — число
доставленных, отдельно сказано, что следующая попытка остановлена. При
`limit=3` четыре вызова: три уходят, четвёртый блокируется.

### Bridge guidance в user/tool — service text, который модель отвергает

R887 дописывал в последнее user/tool-сообщение блок
`[BRIDGE GUIDANCE R887] Служебная инструкция моста; это не сообщение
пользователя.` Qwen4 распознаёт это как инъекцию через служебный текст и
отказывается выполнять. R887 оставлен только как очистка промпта (удаление
synthetic R776 guard-текста и схлопывание повторных неудачных пар);
инъекция guidance удалена. R455/R457 остаются явной system-политикой.

## 2. Чек-лист

- [x] R776: первые `limit` вызовов доставляются, `limit+1` блокируется.
- [x] R776: текст/лог называют число доставленных и остановленную попытку.
- [x] Unit/integration tests: R776, R883, R1061 shadow, R887, R1047.
- [x] R887: `[BRIDGE GUIDANCE]` больше не попадает в user/tool;
  cleanup guard-текста/неудачных пар сохранён; regression test проверяет
  отсутствие marker в prompt.
- [x] Документация: feature-switch R776, contract audit R887/R1063.
- [ ] Раскатать cppworker на текущий стенд и проверить live.
- [ ] Финальные Go/docs gates и коммит.

## 3. Проверка

- `go test -tags llama_stub ./cmd/cppworker` — целевые тесты R776/R883/R887/R1047.
- Live: Qwen3.8-9B на текущем стенде; отдельно проверить блокировку 4-го
  одинакового вызова с `limit=3` и отсутствие Bridge guidance в prompt.
- docs gates: `verify-doc-pairs.py`, `verify-docs-complete.py`,
  `check_docs_claims.py`.

## 4. Ссылки

- [AGENTS.md](../../AGENTS.md)
- [Agent Tool Contract (RU)](../architecture/agent-protocol-contract.ru.md)
- [Feature switches (RU)](../architecture/feature-switches.ru.md)
- [Предыдущий план R1062](2026-12-21-tool-set-exception.ru.md)
