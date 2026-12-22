# R1097: previous-session balancer logs after restart

**Дата:** 2026-12-22. **Статус:** реализовано; full Go tests и live restart check зелёные.

## Дефект

`/ws/logs`, `GET /api/v1/logs/export` и WebUI «Логи → Скачать логи сервера»
читают только **in-memory** ring buffer `logger.LogBroker`. После перезапуска
или пересоздания контейнера этот буфер пуст, а stdout старого контейнера
(вместе с его Docker logs) может быть уже удалён. Поэтому последние логи
предыдущей сессии через WebUI/API не достать.

## Решение

- `pkg/logger/log_journal.go`: JSONL-журнал на persistent-томе
  (`/app/data/logs` по умолчанию; `LB_LOG_HISTORY_DIR` — override).
  - `balancer-logs-current.jsonl` — журнал текущей сессии;
  - `balancer-logs-previous.jsonl` — предыдущая сессия/последний сегмент.
  - При старте непустой current ротируется в previous, previous-записи
    читаются в новый `LogBroker` (last N по размеру буфера) и не пишутся
    заново в current.
  - В hot path пишутся raw entries; при превышении 32 MiB текущий сегмент
    ротируется, чтобы файл не рос бесконечно.
  - Ошибка журнала не валит балансер (наблюдаемость не должна быть SPOF).
- `pkg/logger/broker.go`: `AttachJournal`, `RestoreHistory`; `Publish` пишет
  raw entry в журнал; `Stop` закрывает файл.
- `cmd/balancer/main.go`: открывает журнал по пути рядом с `LB_STATE_PATH`,
  восстанавливает предыдущий хвост в живой broker до `SetBroker`; после
  старта пишет маркер `R1097: previous-session logs restored`.
- WebUI/API менять не нужно: существующие `/ws/logs`, `/api/v1/logs/export`,
  «Скачать логи сервера» и диагностический архив после рестарта уже видят
  previous+current в одном буфере.

## Проверка

- Unit: `pkg/logger/log_journal_test.go` — ротация current→previous, метаданные
  записей, восстановление без повторной записи в журнал.
- Unit: `cmd/balancer/log_history_test.go` — путь по `LB_LOG_HISTORY_DIR` и от
  `LB_STATE_PATH`.
- Full Go после R1097/R1098: `pkg/types` 1.53 с, `pkg/logger` 1.30 с,
  `internal/balancer` 409.23 с, `internal/api` 98.94 с, `cmd/cppworker`
  18.99 с, `internal/runtimeoverrides` 0.65 с, `cmd/balancer` 0.62 с — зелёные.
- Live: собрать/раскатать r1097, выполнить запросы, пересоздать балансер и
  проверить, что `/api/v1/logs/export` и WebUI-панель содержат записи до
  перезапуска (маркер R1097).
- Полный Go-прогон после R1097.
- CHANGELOG + `docs/webui/logs/README.ru.md`.

## Live

Локальный `balancer:r1098` (commit `4b3e047f`) развёрнут; запрос
`req350e0bdc` попал в `/app/data/logs/balancer-logs-current.jsonl` (2 записи,
37 883 байта). После `docker compose up -d --force-recreate loadbalancer`
current ротирован в previous; `/api/v1/logs/export` содержал старый
`request trace req350e0bdc` и маркер
`R1097: previous-session logs restored entries=132`; health 200. Это
подтверждает сохранение/восстановление через тот же broker, который читает
WebUI `/ws/logs` и кнопка «Скачать логи сервера».
