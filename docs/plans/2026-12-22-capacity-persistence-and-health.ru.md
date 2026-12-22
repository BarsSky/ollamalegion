# Ёмкость балансера: сохранение, auto и health (R1093)

**Дата:** 2026-12-22. **Статус:** выполнено на локальном стенде; удалённый кластер из архивов не переразвёрнут (нет доступа).
**Основание:** архивы 065616/070128: две модели `Qwen4-35B` и `Qwen3.5-4B`
с `parallel=1` на одном `cppworker-gpu-bundled-agent`; `runtimeModelSlots=2`,
но `runtimeMaxConcurrentRequests=1` и `maxConcurrentRequestsSource=operator`.
Операторский лимит терялся после пересоздания образа/перерегистрации, а
`AdoptCapacityFromNode` писал INFO на каждый heartbeat. Отдельно: 35B-запрос с
54k prompt не дал первого токена за 185 с и был отменён при compose-дефолте
`LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC=180`.

## Что меняем

- [x] `runtime-overrides/capacity-limits.json` + restore/reapply loop: лимит
  оператора переживает рестарт, обновление образа и перерегистрацию backend.
- [x] `RuntimeCapacityOperatorSet`: `0=auto` — явное решение оператора;
  heartbeat узла не превращает auto в `n_parallel=1`.
- [x] Node-owned `runtimeMax` не считается operator-cap при известных слотах
  моделей (fixed legacy slot branch); источник `operator` больше не ложный.
- [x] Compose: `LB_CAPACITY_SINGLE_SOURCE` по умолчанию `on`; legacy-ветка
  также не сжимает два слота до одного.
- [x] WebUI: раздел переименован в «Пропускная способность», добавлен прямой
  вход с страницы «Бэкенды»; сохранение сообщает о неудачной персистенции.
- [x] Sampling warning: загрузка модели предупреждает, если у профиля нет
  `recommendedSampling`; загрузка не блокируется.
- [x] Длительный prefill: compose больше не фиксирует 180 с (оценка R498);
  `LB_FIRST_BYTE_WARN_SEC` только предупреждает; request timeout не переводит
  backend в `unhealthy`, не делает failover/дубль.
- [x] `AdoptCapacityFromNode`: INFO только при изменении claim/ownership, логи
  вне `p.mu/state.mu`; TTL-шум не размножается heartbeat.
- [x] `/api/v1/diag/bundle`: параллельный сбор backend-архивов с коротким
  таймаутом, детерминированный ZIP.
- [x] Go/WebUI full suites и live-проверка локального стенда.
- [ ] Раскатка на удалённый кластер из архивов (A10/2×A10 и др.): нужны новые
  `balancer:r1093` и `webui:r1093`; доступ к этому стенду из текущей сессии
  отсутствует. Worker-образ не менялся — можно оставить действующий r1092.

## Инварианты

```text
effective = min(sum(slots загруженных моделей), operatorLimit)
operatorLimit absent/0 = auto (только слоты моделей)
nodeClaim = fallback только при неизвестных слотах
```

Персистентный record с `maxConcurrentRequests=0` означает auto и не должен
затираться heartbeat. Explicit operator-лимит меньше слотов остаётся
намеренным троттлингом и отображается с источником `operator`.

## Проверка

- `pkg/types`: node-owned runtime + два слота → 2/model_slots во всех режимах;
  explicit operator cap 1 остаётся 1.
- `internal/api`: PUT 2 → sidecar → имитация рестарта/перерегистрации → 2;
  PUT 0 auto → heartbeat 1 не меняет.
- `internal/balancer`: heartbeat с тем же claim не пишет INFO; timeout-helper
  не классифицируется как backend failure.
- `tests`: first-byte timeout не помечает backend unhealthy.
- WebUI: warning при отсутствии recommendedSampling, полный набор.
- Docs: parallelism RU/EN, feature-switches, CHANGELOG.


## Результаты проверки (2026-12-22)

- Go: `pkg/types` 1.4s, `internal/balancer` 488s, `internal/api` 101s,
  `cmd/cppworker` 18.9s, `internal/runtimeoverrides` 0.4s — все зелёные
  (`llama_stub`, полный прогон).
- WebUI: 266/266 зелёные; отдельно проходит
  `gguf-sampling-warning-r1093.test.js`.
- Docs gates: `verify-doc-pairs.py`, `verify-docs-complete.py`,
  `check_docs_claims.py` — exit 0.
- Собраны и локально раскатаны `ollama-legion/balancer:r1093` и
  `ollama-legion/webui:r1093` из коммита `ed7f123f`.
- Live локально: PUT лимита 2 → sidecar `capacity-limits.json` → recreate
  контейнера → `runtimeMaxConcurrentRequests=2`,
  `runtimeCapacityOperatorSet=true`; PUT 0 → recreate → `runtimeMax=0`,
  `operatorSet=true`, `effective=1`, `source=model_slots`,
  `nodeClaimedCapacity=1` (заявка узла отдельно, не в поле оператора).
- Live env: `LB_CAPACITY_SINGLE_SOURCE=on`,
  `LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC=` (пусто → оценка R498),
  `LB_FIRST_BYTE_WARN_SEC=120`.
- Live WebUI: `openBackendCapacityBtn`, обработчик в `app.js`, новые русские
  подписи и `warnIfNoSamplingR1093` в отдаваемых ассетах.
- Live diagnostics: `/api/v1/diag/bundle` — 16.4 с, 18 файлов; раньше
  последовательный per-backend timeout мог превышать клиентские 180 с.
- Удалённый кластер: образы не переразвёрнуты (нет доступа из сессии).
