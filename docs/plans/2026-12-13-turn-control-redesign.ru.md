# R898 — переработка turn-control: убрать конфликт reset с Cline compaction

Дата: 2026-12-13. Статус: **планирование + немедленная безопасная мера**.
Этот документ фиксирует проблему, решение и границы модулей, чтобы не
возвращаться к «латанию» R891/R892.

## 1. Наблюдаемая деградация

Живой прогон Cline после R897:

```text
10 ходов подряд
5 сообщений в промпте
prompt 5 400 / 6 749 токенов
clean_reset на каждом ходу
попеременно: continuation → rebase_reset → continuation → rebase_reset
```

Полная история Cline — 43 сообщения, но модель каждый раз получает только
system + summary + последнюю пару `read_files` + note. В истории:

```text
read_files app.py + templates/index.html
read_files builder/app_builder.py + static/app.js  → [outdated - see latest]
read_files app.py + templates/index.html
read_files builder/app_builder.py + static/app.js  → [outdated]
...
```

Нет `editor`/записи файлов; модель бесконечно перечитывает уже прочитанные
файлы. Cline параллельно сжимает свою полную историю, мост делает новый
`rebase_reset` — прогресс не накапливается. Loop-guard видит только 5 сообщений
после reset, поэтому `max_repeat=1` и цикл не ловится.

## 2. Корневая причина

Не модель и не транспорт. **Серверный reset и клиентский compaction
конкурируют за историю**:

- Cline хранит полную историю у себя и сам решает, когда её сжать;
- R891 переписывает историю только для промпта и запоминает baseline/hash;
- после Cline compaction prefix законно меняется;
- R897 пересобирает baseline, но всё равно оставляет только последнюю пару,
  поэтому модель теряет план и предыдущие результаты;
- следующий ход снова читает те же файлы, Cline снова сжимает, reset снова
  режет — **тихий цикл без terminal**.

Terminal был убран правильно, но обнажил дефект стратегии reset.

## 3. Нужен ли блок reset?

Для штатной работы Cline — **нет**. Основную защиту от реального повтора
должен давать loop-guard, который смотрит **полную присланную историю**, а не
промпт после изменения. Reset — неотъемлемая часть нормального контекста, а
не diagnóstico.

Решение:

- **R891/R892 reset по умолчанию выключен**;
- loop-guard и история остаются на полной клиентской истории;
- reset может остаться только как **экспериментальный opt-in** для явно
  выбранного сценария, не для Cline compaction;
- terminal не ставится по `prefix_mismatch`/`compaction` вовсе.

## 4. Целевая архитектура (модули)

### M1. `turn_policy` — только классификация

`CPPWORKER_TURN_POLICY=off|shadow|on`:

- `off` — не считать;
- `shadow` — считать и писать трассу, поведение не менять;
- `on` — только сигнал/подсказка, без переписывания истории.

### M2. `loop_guard_full_history` — основная защита

Анализирует **исходный** `req.Messages` до любых reset/repair:

- одинаковый вызов + тот же результат;
- переменный polling (тот же вызов, другой результат) — не loop;
- циклические пары A→B→A→B (как read_files в живом случае);
- read-only цикл (`read_files`/`read_files` без `editor`/команд) — отдельный
  класс;
- лимит задаётся `CPPWORKER_TOOL_LOOP_LIMIT`/`CPPWORKER_LOOP_GUARD_MODE`;
- при срабатывании — **явный guard-ответ клиенту**, история не переписывается.

### M3. `context_repair` — опционально, не по умолчанию

Если когда-то нужен reset:

- `CPPWORKER_TURN_RESET=off` по умолчанию;
- включается только осознанно;
- **никогда** не срабатывает на `compaction_summary`;
- сохраняет summary + последние N полных ходов (не только пару), план и
  последний успешный результат;
- никогда не ставит terminal по prefix mismatch;
- имеет отдельный лимит и dry-run/трейс.

### M4. `terminal` — только явный

Terminal допустим только как ответ на **подтверждённый повтор после уже
применённого guard**, а не на compaction/prefix. Формулировка должна говорить,
что именно повторено и что менять.

## 5. Немедленная безопасная мера

В `deployments/.env`:

```env
CPPWORKER_TURN_POLICY=shadow
CPPWORKER_TURN_RESET=off
```

Это останавливает тихий reset-цикл. Guard R776 остаётся включённым и
продолжает ловить точные повторы; при необходимости его лимит настраивается.

## 5.1 Текущее состояние после безопасной меры

```text
CPPWORKER_TURN_RESET=off
CPPWORKER_TURN_POLICY=shadow
cppworker:gpu-r897-local
model: loaded 65/65
```

Серверный reset больше не переписывает историю. Это останавливает тихий
read-only цикл, но пока не даёт full-history loop guard — следующий этап.

## 6. План работ

### Этап 1 — остановить деградацию

- [x] Зафиксировать проблему и решение в этом документе.
- [x] Выставить `CPPWORKER_TURN_RESET=off` на стенде и перезапустить воркер.
- [x] Убедиться, что воркер поднялся с `CPPWORKER_TURN_RESET=off`; модель 65/65.
- [x] Убедиться на новом Cline-запросе, что compaction не получает reset/terminal.
- [x] Реализован R898 full-history guard: `CPPWORKER_LOOP_GUARD_MODE=on`,
  детектор точного повтора, polling-safe пар, read-only A/B-цикла и длинной
  read-only серии (>=12).
  `go test -tags llama_stub ./cmd/cppworker` — ok.
- [x] Живой прогон на 20 read-only парах: `action=stop`,
  `reason=read_only_streak`, модель не вызывалась, terminal=false.

### Этап 2 — full-history loop guard

- [x] Вынести анализ исходной истории из reset-пути (`turn_loop_guard_r898.go`).
- [x] Добавить детектор точного повтора, polling и read-only A/B-цикла.
- [x] Тесты: `TestR898_*` — точный повтор, polling, A/B, разные чтения.
- [x] Живой прогон: guard срабатывает один раз, история не теряется
  (образ `gpu-r898-final`, commit `30e652c2`).

### Этап 3 — модульность и удаление старого поведения

- [x] `CPPWORKER_TURN_RESET=off` — дефолт; описано в feature-switches/env.
- [x] Не вызывать reset на `compaction_summary` ни при каких флагах:
  `compaction_never_reset`.
- [x] prefix_mismatch больше не даёт terminal: только rebase без остановки.
- [x] Reset оставлен только экспериментальным модулем; guard — основной путь.

### Этап 4 — WebUI «Тесты» (после стабилизации)

- [x] Вкладка `#tests` показывает ВСЕ llama.cpp-бэкенды (main/donor/standalone),
  версии, `llama_commit`, `rpc_proto`, `rpcNode` и загруженную модель.
- [x] Выбор бэкенда: последний ход (`loop_guard`/`turn_policy`/`turn_reset`/
  generation summary), prefix-state и per-node RPC-замер.
- [x] Кнопка «Замерить RPC-канал» через существующий
  `POST /api/v1/rpc/link/measure`; показывается **минимум** по main/donor,
  источник и per-node замеры; ничего не перезагружается.
- [x] Предупреждение `workerReleaseMismatch` в строке узла.
- [x] Prefill/generation: кнопка «Тест генерации» с подтверждением; показывает
  wall, prompt_eval_count/duration, eval_count/duration, t/s, done_reason.
  Если модель занята — тест не запускается.
- [x] Prefix-state: чтение `/api/infer/metrics` через GGUF-прокси; saves/skips,
  restores/hits/misses, reused tokens, bytes, save/restore ms.
- [x] История последних ходов (ring воркера, до 32): время, длительность,
  outcome, модель, клиент (IP/User-Agent), сообщения, turn_policy, loop_guard,
  turn_reset; фильтры «только активную сессию» и «только проблемы».
- [x] Сводка сессии: модель, клиент, начало, непрерывная длительность, число
  ходов; разрыв >10 минут считается новой сессией.
- [ ] Экспорт истории (пока нет).

## 7. Критерии готовности

- Cline compaction не приводит к reset, terminal или потере прогресса.
- Реальный повтор одного и того же вызова с тем же результатом ловится
  guard'ом из полной истории.
- A/B-цикл read_files ловится отдельно.
- Reset по умолчанию выключен; включается только явно.
- WebUI «Тесты» даёт оператору измеримые метрики без ручных скриптов.
