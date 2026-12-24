# Локальный остаток 2026-12-23: что можно закрыть без внешнего стенда

**Статус:** локальная часть R1111 (2026-12-24) реализована: структурные
стражи разложены, R1101 property/KV-preview/auto-grow guard добавлены,
OpenBone CLI осознанно отложен до отдельного `.obone`-шага. Остаются live
проверки доступных Qwen3-моделей, зелёный CI и сборка образов r1111; Qwen4/
Nemotron/Muse/remote/второй стенд — внешние хвосты.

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

- [x] `TestR506_NoRoundNamedProdFiles`: все 17 оставшихся боевых файлов
  переименованы по теме; `go test -short ./tests/...` зелёный.
- [x] `TestR628_NoNewGiantFiles`: 14 файлов разложены на слои (Go — вынесены
  типы/функции, WebUI — чистые helper-фабрики с прежним API и порядком
  подключения); vendored `webui/js/vendor` осознанно исключён из метрики:
  это чужой бандл, не наш исходник. Новых гигантов нет, baseline не расширялся.
- [x] `TestR340_ClientAbortMidSSE`: `startStreamSession` теперь использует
  точный `X-Session-ID` уже созданной сессии, а не пересчитывает его с
  model/endpoint второй раз; race-прогон зелёный.
- [x] Data race `applyClientAutoloadBuiltinDefaultsR910` vs
  `decorateModelRequestDiagR910`: `executeLlamaCppLoadOnce` копирует
  `LoadSources` в локальный `ModelOpRequest`; race-прогон зелёный.
- [x] Проверено локально: `go test -tags llama_stub -short ./tests/...` —
  зелёный; WebUI — 276/276; Go-пакеты R1101/API/balancer — зелёные. Тайминговые
  `TestHF_BundleReturns202AndRegistersModel` и
  `TestR493_ExactTokenizeNoTokenizerSource` в этом прогоне не повторились.
- [ ] После зелёного CI зафиксировать SHA/URL прогонов в плане и CHANGELOG.

### 1. R1101 — оставшиеся локальные пункты (приоритет 1)

- [x] Property-тесты `internal/slotplan` для произвольных планов: 1 класс,
      много классов, разные окна, не 8 слотов, границы `sum(count×ctx)+reserve`.
- [x] Точный KV-preview в WebUI/API (`q8_0`/`f16`, SWA-окно) и жёсткая проверка
      памяти профиля до сохранения; «процентом» не подменяется.
- [x] Полный guard auto-reload/auto-grow для ручного `slotPlan` (включая
      single-slot): stream/background growth и AutoTune reload не перетирают
      план. R1109 shared window guard сохранён.
- [x] Обновить тесты slotplan/профиля/WebUI, CHANGELOG и план R1101.
- [x] Локальный выпуск: `balancer:r1112`, `webui:r1111`,
      `cppworker:gpu-r1111`; webui/cppworker собраны из `a5d33e9b`, balancer —
      из `3da0a3d7` (pinned-профиль slotPlan), все три раскатаны на `ol-stack`.

Блокер: live Qwen4 и сравнение 2×131k+6×16k требуют Qwen4-файла и отдельного
стенда; property/guard/KV-preview — нет.

### 2. R1108 — локальная live-проверка (приоритет 2)

- [x] Длинный non-stream запрос (>60 c) с загруженной моделью: 6000 токенов,
      82.7 с; на 68-й секунде `/api/v1/sessions` и `/api/v1/cluster` показывали
      `activeRequests=1`, `phase=upstream`, активный чат; после завершения — 0.
      Запись не исчезла по idle-TTL.
- [x] Health/ping при удерживаемой блокировке `p.mu`: R284-тесты
      `internal/api`/`internal/balancer` зелёные; живой `/api/v1/ping` в простое
      отвечает `{"status":"ok"}`.
- [x] Артефакты: `artifacts/r1108-response2.json`, `r1108-request2.json`,
      замеры 82.7 с и снимки sessions/cluster зафиксированы в отчёте; план R1108
      обновлён.

Для проверки подходят Qwen3-4B/Qwen3.8 на текущем `cppworker-gpu`; модели
выгрузить после теста.

### 3. R1100 — локальная часть приёмки (приоритет 3)

- [x] Две загруженные модели на одном llama-бэкенде: Qwen3-4B + food-1.5b-v2,
      `runtimeModelSlotsByModel=1+1`, `runtimeModelSlots=2`,
      `effectiveMaxConcurrentRequests=2`; параллельные non-stream запросы не
      сериализовались (Qwen 11.1 с, food 100.2 с, `queuedRequests=0`).
- [x] `Max Models=1` не помешал загрузке двух моделей и не урезал известные
      слоты; после проверки `maxModels` возвращён в 0.
- [ ] Вторая копия при занятой подходящей копии: на стенде один здоровый
      llama-узел (донор unhealthy), Qwen4/Qwen3.5 отсутствуют; это внешний
      хвост, а не локальный результат.
- [x] Результат записан в R1100 и CHANGELOG; Qwen4/Qwen3.5-часть остаётся
      внешней.

Доступные локальные модели: Qwen3-4B, Qwen3.8-9B; Qwen4/Qwen3.5 на стенде
отсутствуют, поэтому их пункты не закрывать.

### 4. CI/CD и главная ветка (приоритет 4)

- [x] `centurion` — default branch GitHub; локальная ветка является
      fast-forward продолжением `github/centurion`.
- [x] `2789718b` запушен в `github/centurion`; запущены `CI`, `test` и
      `llama.cpp pin matrix`; `llama.cpp pin matrix` зелёный.
- [x] `CI` 51518697244 и `test` 51518697163 на `3da0a3d7` — success;
      self-hosted Windows, ubuntu-fallback, lint/i18n/WebUI/C-bridge зелёные.
- [x] `llama.cpp pin matrix` — success (51424393796; repeat не требовался:
      пути llama.cpp не менялись); `test-c-bridge.yml` выполнен как job CI.
      Удалённый CI на 1.5-ref остаётся внешним хвостом llama-плана.
- [x] SHA и результаты прогонов зафиксированы в CHANGELOG и README планов.

### 5. 2D/OpenBone CLI — отдельный локальный кандидат (приоритет 5)

- [x] Решение 2026-12-24: полный `@openbone/cli` путь сейчас не включаем.
      CLI 0.4.21 не читает `.obonb` и не имеет потребителя; зависимости
      `@openbone/cli/core/runtime` 0.4.21 не возвращаем. Patch сохранён в
      `artifacts/openbone-package-proposal.patch`.
- [ ] Отдельный будущий шаг: `.obonb → .obone` через `parseDocument`/`serialize`
      либо runtime/player, безопасный серверный запуск CLI, лимиты входа/выхода,
      тесты и только потом возврат зависимостей в `package.json`.
- [x] До отдельного шага CLI-зависимости в релиз не включены: CLI 0.4.21 не
      читает `.obonb` (см. §11 плана 2D-студии).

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
