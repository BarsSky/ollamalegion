# R1096: per-model occupancy for R1094 spillover and window-copy selection

**Дата:** 2026-12-22. **Статус:** реализовано, полный Go-прогон и live-проверка r1096 зелёные.

**Основание:** локальный прогон r1094 с двумя моделями (`Qwen3-4B-Instruct-2507-Q4_K_M`
и `food-0.5b-v2-f16`), двумя клиентами и дополнительными одновременными
запросами к обеим моделям. В логах r1094:

- при занятости обоих слотов (2/2) R1094 запускает вторые копии на свободном
  узле для обеих моделей;
- после освобождения слота одной модели `R910` каждые 5 с пишет «есть
  загруженная копия с подходящим окном; заявка ждёт слот» для второй, хотя
  её собственная копия всё ещё занята, а свободный узел есть;
- заявка на 4B ждала **150 с**, пока вторая модель уже освободила свой слот.

## Причина

`allCoveringCopiesBusyR1094` (`internal/balancer/model_copy_window.go`) считает
занятость по `modelCopyCandidate.LoadRatio`, а `collectModelCopyCandidates`
заполняет его как `ActiveReqs / EffectiveMaxConcurrentRequests` **всего
бэкенда**. При двух моделях на одном бэкенде это не равно занятости модели:

- 4B занята, вторая модель простаивает → `ActiveReqs=1`, общий лимит `2`,
  `LoadRatio=0.5`; R1094 считает покрывающую копию свободной и не поднимает
  вторую, хотя слот 4B занят;
- обратная сторона: занятость соседней модели может скрыть свободный слот
  рассматриваемой модели.

R1094 должен использовать **per-model occupancy** — тот же
`BackendState.usageForModelR1071`, который уже использует выбор бэкенда
(R1071). Тот же per-model `LoadRatio` нужен и `selectModelCopyForWindow`:
иначе занятая main-копия выигрывает ничью у свободной standalone-копии, пока
соседняя модель простаивает на main и занята на standalone. `calculateScore`
(общие метрики/score) остаётся без изменений.

## Правки

- [x] В `modelCopyCandidate` добавить per-model `Busy` и пересчитать
  `LoadRatio` под `state.mu` через `usageForModelR1071(modelName)`.
- [x] `allCoveringCopiesBusyR1094` решает «все покрывающие копии заняты» по
  `Busy`, а не по общему `LoadRatio`; `selectModelCopyForWindow` получает
  per-model `LoadRatio`.
- [x] Failing-тесты: `TestR1096_TwoModelsBusyCopyStartsSecondLoad` (падал до
  правки) и `TestR1096_TwoModelsWindowSelectionUsesRequestedModelLoad`.
- [x] Регрессионный тест: `TestR1096_TwoModelsFreeRequestedCopyQueues`.
- [x] CHANGELOG R1096, обновление этого плана и ссылка в R1094 plan;
  targeted-тесты `internal/balancer` зелёные.
- [x] Полный Go-прогон, сборка и live-проверка локального r1096.

## Проверка

- Failing-тесты до правки: `TestR1096_TwoModelsBusyCopyStartsSecondLoad` падал
  с «вторая копия 4B не запущена: занятость модели подменена общей занятостью
  бэкенда»; `TestR1096_TwoModelsWindowSelectionUsesRequestedModelLoad` до
  правки выбирал занятую main-копию.
- Targeted после правки: R1096 (3), R1094 (4), R118.5 (8), R910 — зелёные.
- Полный Go-прогон после R1096: `pkg/types` 1.06 с, `internal/balancer`
  496.79 с, `internal/api` 100.35 с, `cmd/cppworker` 27.36 с,
  `internal/runtimeoverrides` 0.51 с — все зелёные (`llama_stub`).
- `verify-doc-pairs` и `verify-docs-complete` — зелёные; i18n-бюджет остаётся
  на ранее зафиксированном превышении (480/471; R1096 новых Go-сообщений не
  добавляет).

## Live-проверка

- Собран и раскатан локальный `ollama-legion/balancer:r1096` (commit
  `a8f5db74`); `/api/v1/diag/summary` подтвердил `build_version=r1096`,
  `/api/v1/health` — 200.
- Временный CPU-only `cppworker-test` (образ `cppworker:muse15-cd2112`) был
  добавлен как свободный второй узел; после теста удалён. Сценарий: 0.5B занят
  на GPU (`cppworker-gpu-bundled-agent`), 4B простаивает; второй запрос 0.5B
  от другого клиента получил `R817: вторая копия разрешена` (vram_unknown),
  `R1094 ... target_backend=cppworker-test` и `R659` на `cppworker-test`.
  Воркер поднял копию в CPU (0 GPU-слоёв, `partial_offload`), запрос получил
  HTTP 200 от `cppworker-test`; первый длинный запрос — HTTP 200 от GPU.
  Ложного R910 «есть свободная копия» не было; health/diag оставались 200.
- После проверки 4B и 0.5B возвращены на GPU в штатные окна 32768; 4B — все
  слои на GPU. Финальный smoke двумя клиентами через `/api/chat` к 4B и 0.5B —
  оба HTTP 200 за 6.5 с.

## Отдельно от R1095

В локальном прогоне 4B + 9B на 8 ГБ вторая модель получила только 7/32
GPU-слоёв (`25` CPU), и запрос 512 токенов занял **247 с**; health и
`/api/v1/diag/bundle` при этом отвечали (200, 16.5 с), процесс балансера не
падал. Это другой слой (worker placement/partial offload); его не смешивать с
R1096. Если в отчёте есть именно падение процесса балансера, нужен его
stack/log после падения — локально падение не воспроизведено.
