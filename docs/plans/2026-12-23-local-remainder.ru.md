# Локальный остаток 2026-12-23: что можно закрыть без внешнего стенда

**Статус:** открыт; это очередь работ, которые можно выполнить на текущем
Windows-стенде и в репозитории без второго стенда, Qwen4/Nemotron/Muse-файлов
и отдельного remote-окна. CI-инфраструктура уже поправлена (Go 1.25.2, `npm ci`,
`.env.example`, copylock), но первый прогон на `2789718b` был красным; после
повторного прогона остаются структурные стражи и, возможно, lint.

## Основание

После R1109/R1110 фактический остаток разделился на два класса:

- **можно делать локально:** тесты/guard'ы R1101, live-проверки R1108, часть
  приёмки R1100 на доступных моделях, CI/CD и актуализация `centurion`;
- **нельзя закрыть без внешнего артефакта:** реальные GGUF Nemotron/Muse
  (R1095), Qwen4/Qwen3.5 (R1100 и R1101), remote CI и живая приёмка Muse
  Glimmer 1.5 (llama.cpp), второй A10-стенд, PR #35154.

## Приоритет и объём

### 0. CI-зелёный: структурные стражи (приоритет 0, блокирует CI)

Первый CI-прогон после push (`2789718b`, run 51424394147) был красным.
Инфраструктурные причины исправлены в `5bac2b99`: Go 1.22 → 1.25.2,
golangci-lint v1.61.0 → v1.64.8, `npm ci` для runtime-test,
`UNIMATE_WORKER_TAG`/`UNIMATE_ENGINE_TAG` в `.env.example`, copylock в
`envWithReloadReclaimR900`. Второй прогон (`5bac2b99`, CI
51428542774, test 51428542560) дал зелёные lint, i18n, WebUI static/JS,
C-bridge; ubuntu/test упали на структурных стражах и R340, self-hosted —
на data race `LoadSources`. R340 и race исправлены в коде; структурные
пункты остаются (они и есть следующий локальный этап):

- [ ] `TestR506_NoRoundNamedProdFiles`: остались 17 боевых файлов с `_rNNN` в
  имени (наш `ownership_policy_r1109.go` уже переименован в
  `ownership_policy.go`). Остальные переименовать по теме, без изменения
  логики; проверить ссылки в docs/CHANGELOG.
- [ ] `TestR628_NoNewGiantFiles`: 14 файлов ≥1500 строк против базы 3:
  `handlers_cppworker_profiles.go`, `llamacpp_backend_helpers.go`, `proxy.go`,
  `handlers_model.go`, три `gguf-detail-*`, `gguf-reexport`,
  `gguf-renderer-detail-render`, `studio2d-page`, `unimate-viewer.bundle.js`.
  Не расширять baseline; резать на слои. Для vendored bundle отдельно решить,
  исключать ли `webui/js/vendor` из метрики читаемости (это не наш модуль).
- [x] `TestR340_ClientAbortMidSSE`: `startStreamSession` теперь использует
  точный `X-Session-ID` уже созданной сессии, а не пересчитывает его с
  model/endpoint второй раз; race-прогон зелёный.
- [x] Data race `applyClientAutoloadBuiltinDefaultsR910` vs
  `decorateModelRequestDiagR910`: `executeLlamaCppLoadOnce` копирует
  `LoadSources` в локальный `ModelOpRequest`; race-прогон зелёный.
- [ ] Проверить после этих правок `go test -tags llama_stub -short ./tests/...`
  и полный `go test ./...`; отдельно разобрать тайминговые падения
  `TestHF_BundleReturns202AndRegistersModel` и
  `TestR493_ExactTokenizeNoTokenizerSource`, если они повторятся в CI.
- [ ] После зелёного CI зафиксировать SHA/URL прогонов в плане и CHANGELOG.

### 1. R1101 — оставшиеся локальные пункты (приоритет 1)

- [ ] Property-тесты `internal/slotplan` для произвольных планов: 1 класс,
      много классов, разные окна, не 8 слотов, границы `sum(count×ctx)+reserve`.
- [ ] Точный KV-preview в WebUI/API (`q8_0`/`f16`) и жёсткая проверка памяти
      профиля до сохранения; не подменять точный расчёт «процентом».
- [ ] Полный guard auto-reload/auto-grow для смешанных классов: ручной
      `slotPlan` не должен перетираться эвристикой/1M-ростом. R1109 уже закрыл
      shared window guard; остаётся проверить reload/auto-grow.
- [ ] Обновить тесты slotplan/профиля/WebUI, CHANGELOG и план R1101; сделать
      локальный выпуск (balancer/webui) после зелёных проверок.

Блокер: live Qwen4 и сравнение 2×131k+6×16k требуют Qwen4-файла и отдельного
стенда; property/guard/KV-preview — нет.

### 2. R1108 — локальная live-проверка (приоритет 2)

- [ ] Длинный non-stream запрос (>60 c) с загруженной моделью: монитор/Sessions
      показывает активный чат, `activeRequests`/`phase`, запись не исчезает по
      idle-TTL.
- [ ] Health/ping при удерживаемой блокировке `p.mu`: структурированный
      `lock_stuck`/`lock_wait_ms`/`inflight_requests` без ложного 503-без-лога.
- [ ] Зафиксировать логи/артефакт, отметить пункт R1108 и обновить план.

Для проверки подходят Qwen3-4B/Qwen3.8 на текущем `cppworker-gpu`; модели
выгрузить после теста.

### 3. R1100 — локальная часть приёмки (приоритет 3)

- [ ] Две загруженные модели на одном llama-бэкенде: сумма `max_slots`,
      `runtimeModelSlotsByModel`, отдельные `ActiveReqsByModel`, отсутствие
      лишней очереди между моделями.
- [ ] Вторая копия при занятой подходящей копии; проверить, что `Max Models`
      и операторские лимиты не режут известные слоты.
- [ ] Результат записать в R1100; Qwen4/Qwen3.5-часть остаётся внешней.

Доступные локальные модели: Qwen3-4B, Qwen3.8-9B; Qwen4/Qwen3.5 на стенде
отсутствуют, поэтому их пункты не закрывать.

### 4. CI/CD и главная ветка (приоритет 4)

- [x] `centurion` — default branch GitHub; локальная ветка является
      fast-forward продолжением `github/centurion`.
- [x] `2789718b` запушен в `github/centurion`; запущены `CI`, `test` и
      `llama.cpp pin matrix`; `llama.cpp pin matrix` зелёный.
- [ ] Повторно запушить после CI-фиксов и добиться зелёного `CI`/`test`;
      self-hosted Windows и ubuntu-fallback, lint/i18n/WebUI checks.
- [ ] Отдельно проверить `llama-cpp-matrix.yml` (push/path-trigger) и
      `test-c-bridge.yml` (workflow_call); удалённый CI на 1.5-ref относится к
      llama-плану и не считается локально закрытым.
- [ ] После зелёного CI зафиксировать SHA и результат прогонов в CHANGELOG
      или плане релиза.

### 5. 2D/OpenBone CLI — отдельный локальный кандидат (приоритет 5)

- [ ] Решить, нужен ли полный `@openbone/cli` путь внутри `studio2dworker`.
      Зависимости `@openbone/cli/core/runtime` 0.4.21 были добавлены другой
      сессией, но кода-потребителя не было; изменения откатаны, patch сохранён
      в `artifacts/openbone-package-proposal.patch`.
- [ ] Если делать: `.obonb → .obone` через `parseDocument`/`serialize` либо
      runtime/player, безопасный серверный запуск CLI, лимиты входа/выхода,
      тесты и только потом возврат зависимостей в `package.json`.
- [ ] До решения не включать CLI-зависимости в релиз: CLI 0.4.21 не читает
      `.obonb` (см. §11 плана 2D-студии).

## Не входит в локальный план

- R1095: реальные GGUF-заголовки Nemotron/Muse и Muse-файл.
- R1100/R1101: Qwen4/Qwen3.5 live и сравнение памяти/скорости.
- llama.cpp: удалённый `llama-cpp-matrix` на 1.5-ref, live Muse Glimmer
  1.5/vision/RPC, PR #35154; второй стенд.
- Любая проверка на 2×A10/донорах и remote-окнах.

## Критерий закрытия

Пункты 1–4 дают локально проверяемый результат и зелёные docs/Go/WebUI/CI
проверки; пункты 5 и внешние хвосты остаются явно отмеченными, а не
маскируются «ожиданием». После CI-прогона обновить каталог и отчёт.
