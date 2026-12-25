# Второй стенд Qwen4 — оффлайн-ручной runbook (R1115)

**Дата:** 2026-12-24. **Статус:** заготовлен, не выполнялся. Второй стенд
оффлайн, поэтому проверки только ручные, в согласованном окне, без GitHub
Actions, без удалённых runner'ов и без автоматического изменения рабочего
профиля. Приоритет второго стенда — Qwen4; текущий хост — Nemotron.

## 0. Правила

- Не трогать рабочий Qwen4-профиль без бэкапа и явного подтверждения оператора.
- Не запускать destructive/negative-тесты на рабочем профиле: использовать
  копию/лабораторный профиль или отдельное окно.
- Никаких 1M-контекстов в этой задаче.
- Каждый результат — с identity образа, профилем до/после, командами/шагами UI
  и сырыми логами. Не отмечать «проверено» без артефакта.
- R1115 MTP в этой фазе не включать: design gate дал no-go для Qwen4 до
  появления Qwen4-файла/разрешённого RPC и Qwen4-специфичных parity/rollback
  тестов. `ctx_type=mtp` на целевом контексте запрещён.

## 1. Preflight (только чтение)

1. Зафиксировать дату/время, оператора и окно обслуживания.
2. Identity:
   - `docker inspect` контейнеров `webui/balancer/cppworker` (image, tag, id);
   - `curl -fsS http://127.0.0.1:<webui-port>/identity.json`;
   - `/api/info` воркера: `build_version`, `commit`, `llama_build`, `rpc_proto`;
   - `/api/v1/ping` и `/api/v1/backends` (health/version).
3. Память:
   - внутри worker: `/proc/meminfo` (`MemTotal`, `MemAvailable`, `SwapTotal`),
     `memory.max`, `memory.current`;
   - Docker: `docker info` MemTotal/NCPU, `docker inspect` HostConfig.Memory;
   - отдельно записать, что worker видит Linux VM Docker, а не host Windows.
4. Модель: имя файла, квант, размер, SHA256; фактический
   `nextn_predict_layers`/`expert_count` (если доступны в API/заголовке).
5. Профиль Qwen4 до теста: полный JSON + SHA256; `slotPlan`, `contextLength`,
   `parallel`, `contextPerSeq`, `advanced`, `operatorLoad`, `recommendedSampling`.
   Если профиль pinned — сохранить и не менять до благословения.
6. Убедиться, что на втором стенде нет активных длинных запросов Qwen4; не
   прерывать пользовательскую работу.

## 1a. R1120: политика раскладки Qwen4 — только два A10

Перед любым замером Qwen4 на втором стенде зафиксировать явную связку
«мастер ↔ донор» (R862), а не полагаться на вывод «все доноры всем мастерам»:

- мастер — `cppworker-gpu-bundled-agent` (локальный A10);
- донор раскладки — только `A10-126` (`192.168.50.126:50052`);
- `ASTRA-I9` и `WIN-I9` остаются в кластере, но в `rpcServers` мастера не
  входят: у них нет файла Qwen4, а объединение их VRAM с A10 не должно
  размазывать тяжёлую модель по всем GPU.

Проверка и применение (через WebUI ту же связку делает карточка «Связка
«мастер ↔ доноры»» на странице «Бэкенды»):

```bash
# 1) GET — какие связки сейчас и статус узлов
curl -fsS -H "X-API-Token: $LB_API_TOKEN" \
  http://<balancer>/api/v1/backends/bindings

# 2) dryRun — ничего не меняет, показать план и отказы
curl -fsS -X POST -H "X-API-Token: $LB_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"bindings":{"cppworker-gpu-bundled-agent":["A10-126"]},"dryRun":true}' \
  http://<balancer>/api/v1/backends/bindings

# 3) применение (роли main/donor, персист в backend-bindings.json, гард раскладки)
curl -fsS -X POST -H "X-API-Token: $LB_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"bindings":{"cppworker-gpu-bundled-agent":["A10-126"]},"dryRun":false}' \
  http://<balancer>/api/v1/backends/bindings
```

Ожидаемый факт: в `/api/v1/backends` у мастера
`rpcServersActive=["192.168.50.126:50052"]`; в логах —
`раскладка фактическая …` с ненулевыми слоями только на локальном A10 и
`A10-126`, без `ASTRA-I9`/`WIN-I9`. Если Qwen4 уже загружена, смена состава
раскладки откладывается (R901): выгрузить её или применить связку в окно без
активных стримов, затем загрузить штатно — иначе `rpcServersActive` изменится
только после выгрузки/перезагрузки. Для Nemotron связка не требуется
(локальная загрузка без RPC) — если менялось, вернуть профиль/связку после
замеров.

Дополнительно к preflight (R1120): `/api/v1/ping` и `/api/v1/health` должны
отвечать 200; WARN `health: ping lock probe failed … reason=lock_stuck` в кольце
логов после установки образа быть не должно. Если он появился — не продолжать
замеры, снять `docker logs`/`/api/v1/diag/summary` и приложить к отчёту.

## 2. R1114 baseline (ручной, чтение)

1. Открыть карточку Qwen4 в WebUI, раскрыть редактор параметров.
2. Зафиксировать demand: p50/p95/p99/max prompt/output/need, samples,
   firstAt/lastAt, количество слотов по классам, текущие `fit` и рекомендацию.
   Сохранить JSON `/api/models` и `/api/v1/gguf/backends`.
3. Ничего не нажимать «Подставить» и не сохранять профиль. Это baseline.
4. Отдельно записать: какие классы не вмещают `max_tokens` (если ещё 8k-классы),
   сколько слотов реально используется одновременно.
5. Если need изменился после прогрева — повторить чтение и сохранить оба снимка.

## 3. Замеры Qwen4 (одинаковые условия)

- Один файл/квант, KV, контекст, `temperature=0`, одинаковые prompts.
- Минимум 3 повтора после прогрева; отдельно prefill/TTFT, decode, aggregate,
  VRAM/RAM/swap, cgroup headroom, cache hit, ошибки/отмены.
- Prompt-набор: 512, 4k, 32k, 64k, 131k (без 1M). Output: фиксированный
  небольшой и отдельно длинный (например 128 и 2048), если профиль это допускает.
- Не менять `slotPlan`/профиль между парными замерами.
- Записывать `request_id`, модель, `num_ctx`, `max_tokens`, длительность,
  фактический output, TTFT/первый content.

## 4. MTP (только после отдельного go)

1. Сначала read-only: проверить реальный Qwen4 GGUF (`nextn_predict_layers` и
   MTP-тензоры) и загруженный `llama_model_n_layer_nextn`; подтвердить,
   что MTP-слой загружается.
2. Проверить Qwen4-специфичные parity/rollback/cancel/tool/streaming тесты на
   лабораторном профиле. Qwen3.5-4B-MTP — только smoke движка, не доказательство
   для Qwen4.
3. MTP включать только явным feature flag + профилем, только `NParallel=1`,
   без multi-slot/slotPlan/batched/RPC/vision/embedding в MVP.
4. Любое несовпадение greedy-вывода, поломка stop/EOG/n_predict/usage/tool
   calls, утечка draft-токенов, зависание cancel или рост памяти — no-go;
   зафиксировать и откатить.

## 5. Rollback

- Вернуть сохранённый профиль (PUT/импорт), снять feature flags, вернуть теги
  образов из манифеста и пересоздать затронутые контейнеры.
- Проверить `/api/v1/ping`, нагрузку Qwen4, отсутствие stale-профиля и
  оставшихся MTP/MoE-флагов.
- Приложить diff профиля до/после и identity откаченных образов.

## 6. Шаблон отчёта

```text
Дата/окно:
Оператор:
Images: webui=..., balancer=..., cppworker=... (commit=...)
Worker RAM: MemTotal=..., MemAvailable=..., swap=..., cgroup=...
Model: file=..., quant=..., sha256=..., nextn=..., expert_count=...
Profile before/after: sha256=... / sha256=...
R1114 demand: samples=..., prompt p50/p95/p99/max=..., output=..., need=...
Classes/fit: ...
Замеры: prompt/output/ttft/decode/aggregate/VRAM/RAM/swap/errors
MTP: not run / no-go / go (with evidence)
Rollback: выполнено/не требовалось; identity=
Артефакты (пути/checksum):
```

Артефакты переносятся с оффлайн-стенда вручную; checksum фиксируется в отчёте.
