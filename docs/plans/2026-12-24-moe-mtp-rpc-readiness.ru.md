# R1115 — MoE-кэш, MTP и RPC: готовность воркера и балансера

**Дата:** 2026-12-24. **Статус:** A+ принят оператором 2026-12-24; foundation
реализован и выпущен `r1115` (balancer/cppworker/webui, commit `473b2fec`).
Сначала единый memory/capability/load-контракт, затем две дорожки (локальный
Nemotron и ручной оффлайн Qwen4), RPC-донор отдельно. R1143: MTP-helper
реализован (draft/verify/rollback/streaming) и проверен на CPU на реальной
MTP-модели Qwen3.8-9B (`nextn_predict_layers=1`); live-приёмка через
worker/balancer на Qwen3.8 пройдена (load 115–145 с, nonstream/stream 200,
повторный запрос, tool-call, RPC-раскладка). Qwen4 live local/RPC пройден
(R1152), parallel MTP — R1177–R1195, R1189 включён по умолчанию с явным
opt-out; R1194 — полный Qwen4-прогон RPC + parallel MTP + slotPlan + MoE
cache + nCpuMoe. RPC-донор обновлён до RPC 12. Отметка `[x]` — только после
доказательства.

**Основание:** [R1113: разбор Qwen4](2026-12-24-sampling-and-slot-observability.ru.md),
[R1114: рекомендация окон](2026-12-24-slot-window-recommendation-r1114.ru.md),
[R1095: Nemotron/Muse](2026-12-22-load-fallback-geometry-r1095.ru.md),
[обновление llama.cpp до v1.2.0/RPC 12](2026-12-19-llama-cpp-v1.2.0-upgrade.ru.md)
и текущая проверка кода воркера/балансера.

## 1. Цель

До любых живых и скоростных прогонов довести воркер и балансер до полной
поддержки:

1. **MoE-кэша экспертов** (`moe_cache_size`, `moe_cache_cpu_share`;
   `moe-cache-mib`, `--moe-cache-cpu-share`, `--moe-cache-fit`) и размещения
   экспертов в CPU (`n_cpu_moe`/`--cpu-moe`).
2. **MTP/draft-MTP** для моделей, у которых есть MTP-слой (Qwen4). Для
   Nemotron-Labs-Cascade-3 MTP-слоя нет: функция должна явно отвечать
   «не поддерживается» и не пытаться включиться. Это утверждение проверяется
   по фактическому GGUF (`nextn_predict_layers` и наличию MTP-тензоров), а не
   по имени семейства: в пине `nemotron_h_moe` тоже есть MTP-граф. Ожидание
   «Nemotron неподдерживаем» не должно стать блокировкой по имени.
3. **RPC-раскладки** с новыми возможностями: донор на `192.168.13.34`
   обновляется до совместимой версии RPC; старый донор не должен молча
   попадать в раскладку. RPC-версия и feature-capability проверяются отдельно
   от MoE/MTP; неизвестный build/proto для feature-load не считается
   «совместимым».
4. **Прозрачного профиля модели**: поля MoE/MTP живут в профиле модели,
   сохраняются, закрепляются, доезжают до загрузки/reload/autoload/pin;
   клиент не может подставить свой план/настройки.
5. **Планирования памяти и наблюдаемости**: эксперты в RAM, MoE-кэш в VRAM,
   MTP-контекст и RPC-устройства учитываются в fit/диагностике; оператор
   видит запрошенные и фактически применённые значения без подмены
   «запрошено» на «действует».
6. **Последующего контролируемого тестирования** на локальном стенде и
   отдельно — на втором стенде Qwen4.

Это не замена [R1101/R1114](2026-12-22-per-slot-context-allocation.ru.md):
`slotPlan`, `kv_unified`, best-fit/no-spill, demand ring и рекомендация окон
остаются как есть; новые возможности должны пройти их регрессионные тесты.

### 1.1 Принятый вариант A+ и две дорожки

Принят **A+**: не просто две дорожки, а общий фундамент до фич.

1. **Единая правда о памяти.** Worker-visible `MemTotal`/`MemAvailable`,
   cgroup `memory.max - memory.current`, Docker Desktop WSL2 VM-лимит; host RAM
   Windows — только диагностика. Swap отдельно, не часть бюджета загрузки.
   `mmap/page cache`, резидентная RAM, VRAM и RPC-пулы различаются.
2. **Единый контракт загрузки.** Один канонический `LoadOptions`/merge для
   profile/explicit operator/RPC; все пути (apply, pin, autoload, reload,
   AutoTune, fallback, прямой load) используют его, а не копируют поля
   вручную. `nCpuMoe` — first-class поле; `overrideTensors` — явный ручной
   режим; конфликт — ошибка, не тихий merge. **MoE/MTP-поля не кладутся в
   `LlamaAdvanced`**: его поля читаются reflection-извлекателем inference-тела
   (`request_load_params.go`), и любое новое поле стало бы клиентски
   управляемым. Нужен отдельный operator-only блок (например `operatorLoad`)
   с явным trust-boundary; клиент inference-тела его не задаёт.
3. **Capability + feature gates + shadow mode.** Воркер сообщает поддержку
   MoE/MTP/RPC по модели/сборке; неизвестное — явный отказ. Сначала считаем
   `requested/planned/applied` в shadow-режиме, затем включаем поведение.
   Default off; клиент не управляет этими полями.
4. **MTP — изолированный слой.** Optional provider поверх обычного decode;
   baseline без MTP; MVP один sequence; no-go — штатный результат. Design gate
   (audit 2026-12-24): текущий пин имеет `load_mtp`/`ctx_type=MTP`/NextN API и
   `common_speculative`, но `common_speculative` не даёт verification/rollback;
   нужен C++-helper с target/draft контекстами и rollback. `ctx_type=mtp` на
   целевом контексте — существующая ловушка, её надо отклонить. MTP не
   совмещается с `NParallel>1`, slotPlan и batched scheduler в MVP. Qwen4
   локально отсутствует; Qwen4 MTP — только ручная проверка/RPC после
   отдельного решения.
5. **RPC — транспорт и version gate.** Обновление донора 13.34 — отдельное
   окно; локальные MoE-тесты не ждут донора; обход gate запрещён.
6. **Две дорожки приёмки.** Локальный Nemotron — автоматические тесты и live
   local; второй стенд Qwen4 — оффлайн и только ручной runbook с бэкапом/
   откатом, без зависимости от CI. Приоритет: второй стенд — Qwen4, текущий
   хост — Nemotron (уточнить, если приоритеты поменяются).

Порядок работ A+:

```text
0. Memory/capability/load foundation + факты моделей + shadow mode
1. Локальная дорожка Nemotron: baseline → memory-fit → MoE cache/nCpuMoe → local live
2. Ручная дорожка второго стенда Qwen4: оффлайн runbook → R1114 baseline → MTP spike → (go) MVP
3. RPC-донор 13.34 отдельным окном; затем интеграционные RPC negative/positive
4. Общая приёмка, релиз с flags off, canary, откат
```

## 2. Вне рамок

- **`c/llama.cpp` не патчится.** Нужные возможности уже есть в текущем пине;
  если для MTP понадобится C++-helper, это отдельный файл моста/обёртки, а не
  правка llama.cpp.
- **Strata** и другие внешние движки не рассматриваются.
- **Второй стенд** (2×A10/donor) не трогается без отдельного решения (P-8).
  Тесты на нём — отдельный этап после согласования.
- **Обучение/квантизация** моделей и выбор кванта не входят; квантизация
  Nemotron/Qwen4 фиксируется как входной артефакт.
- **MTP для Nemotron** не реализуется: у модели нет MTP-слоя. Внешний
  DFlash/draft-драфтер — отдельный проект.
- **Протокол агентов/инструментов** не меняется; это инфраструктурная
  возможность воркера/балансера.

## 3. Исходное состояние

### 3.1. Движок и воркер

llama.cpp в текущем пине уже содержит нужные примитивы:

- `llama_context_params.moe_cache_size` и `moe_cache_cpu_share` —
  [llama.h](../../c/llama.cpp/include/llama.h);
- `--moe-cache-mib`, `--moe-cache-cpu-share`, `--moe-cache-fit`,
  `--n-cpu-moe` — [server README](../../c/llama.cpp/tools/server/README.md);
- MTP/draft-MTP — `common_speculative` и `draft-mtp` в
  [speculative.cpp](../../c/llama.cpp/common/speculative.cpp);
- архитектуры `nemotron_h`, `nemotron_h_moe` уже проходят разбор
  `ggufModelArchs`/KV, но живая загрузка реальных файлов не подтверждена
  ([R1095](2026-12-22-load-fallback-geometry-r1095.ru.md#L26-L38)).

В **текущем воркере/мосте** этого нет:

- в `c/bridge` (`ModelConfig`, `bridge_load_model`, контекстные параметры)
  нет `moe_cache_size`/`moe_cache_cpu_share`;
- в `internal/cppbackend`/`pkg/types.LlamaAdvanced` и WebUI нет полей MoE-кэша
  и MTP;
- `GenerationParams.n_draft` есть в заголовке, но speculative-пути в
  `BatchedScheduler`/bridge нет;
- `overrideTensors` и `load_mode` уже позволяют частично выразить
  `--n-cpu-moe` (шаблоны экспертов → CPU), но это не оформлено как
  поддерживаемая возможность с валидацией, merge-правилами и тестами;
- при RPC донор старый: текущий мастер собран с RPC **12.0.0**, последний
  известный донор `192.168.13.34` — `gpu-r896-sm120`/RPC **11.0.0**.
  Протоколы 12 и 11 несовместимы; гейт
  [rpc_version_gate_r115.go](../../internal/cppbackend/rpc_version_gate.go)
  не должен обходиться. До обновления донора RPC-тесты с ним запрещены.

### 3.2. Балансер и WebUI

- Профиль модели, `LlamaAdvanced`, apply/pin/autoload/reload и WebUI уже
  поддерживают большое число load-параметров, но не новые поля.
- Есть `R1114` demand ring и рекомендация окон; профиль и загрузка должны
  сохранить их без изменений.
- RPC-раскладка и version gate уже есть; нужно расширить проверку на новые
  данные о версиях/возможностях и не допускать смешанный кластер.
- Нужно перечислить **все** пути загрузки, где поля могут потеряться:
  ручной apply, pinned-профиль, auto-load, reload по `n_ctx`/slotPlan,
  AutoTune, RPC fallback и прямой вызов воркера. Аналогичный дефект уже был с
  `slotPlan` в R1101.

### 3.3. Ограничения текущих данных

- В разборе R1113 Qwen4-профиль: `agent1 131072`, `agent2 98304`,
  `4×8192`, пул 262144. 8k-чаты не вмещают запросы с `max_tokens=8192/16384`;
  активны только agent1/agent2; при 2 активных скорость decode ≈13,3 т/с
  против ≈29 т/с при 1.
- Nemotron-Labs-Cascade-3: 52 слоя (23 Mamba-2, 23 MoE, 6 attention),
  30B total/3B active, 1M контекст, **без MTP-слоя**. Q4_K_M ~24,6 ГБ,
  IQ4_NL ~17,6 ГБ.
- На локальном хосте 8 ГБ VRAM; **worker-visible RAM измерена 2026-12-24:
  MemTotal 20 484 192 KiB (~19,54 GiB), MemAvailable 18 484 892 KiB (~17,63 GiB)**.
  Это Docker Desktop WSL2 VM (`memory=20GB`, `processors=6`, swap=6GB,
  `autoMemoryReclaim=gradual`); Windows host при этом показывает 53,66 ГБ.
  Нельзя считать fit по 24,5 GiB или по host RAM. Донор 13.34 доступен, но
  требует обновления RPC; локальная проверка возможна до RPC-этапа.
- В `/app/models` локально сейчас есть `Nemotron-Labs-Cascade-3-30B-A3B-Q5_K_M.gguf`
  (26 040 169 088 B, 24,25 GiB, `nemotron_h_moe`, 52 слоя, 6 KV-слоёв,
  maxContext 1M). Это больше worker-visible MemTotal: полностью резидентный
  Q5_K_M в 20GB WSL2 не помещается. Qwen4 локально отсутствует; его проверки —
  на втором стенде (оффлайн, вручную). Профиля Nemotron на локальном стенде
  сейчас нет.
- Ранее (архив `diag-105501`, 2026-12-22) Q5_K_M уже пытались грузить: падало
  `unable to allocate CUDA0 buffer` при неизвестной геометрии и отключённом
  RPC. R1095 добавил геометрию `nemotron_h_moe`; live-загрузка T4 ещё не
  подтверждена.

## 4. Инварианты и обязательные решения

1. **Один источник настроек — профиль модели** (и явные поля загрузки
   оператора). Клиент не может присылать MoE/MTP/план; неизвестные поля
   отклоняются или игнорируются явно, без скрытого включения.
2. **Нет тихого fallback.** Неподдерживаемая модель/версия/донор дают
   понятную ошибку; откат возможен только явным режимом и виден в
   диагностике.
3. **RPC-версии должны совпадать.** Текущий мастер RPC 12; донор 13.34
   нужно привести к совместимому RPC и тому же `llama.cpp` build. Обход
   version gate запрещён.
4. **MTP — только при наличии MTP.** Для Nemotron всегда `unsupported`;
   для Qwen4 — capability-based gate. MTP не должен включаться по одному
   имени модели или клиентскому заголовку.
5. **Функции выключены по умолчанию** до приёмки:
   - MoE-кэш включается только явными полями профиля;
   - MTP — отдельный feature flag + профиль модели; default off.
6. **Запрошено ≠ действует.** API/WebUI показывают источник и, где возможно,
   фактическое применение; не выдавать `advanced` за read-back.
7. **Память считается до загрузки.** CPU-эксперты, MoE-кэш, MTP-контекст и
   RPC-устройства входят в fit; ошибка `insufficient_vram/ram` лучше OOM.
8. **Сохранность чужих изменений.** Не менять второй стенд, не трогать
   `c/llama.cpp`, не откатывать R1101/R1113/R1114.

## 5. Этапы

Порядок: сначала возможности и unit/fixture-тесты, затем живые прогоны.
Живые/скоростные тесты начинаются только после этапов 1–5 и go/no-go по
этапу 4 (MTP). Исключение — короткий **design gate** этапа 4: он проверяет
только принципиальную доступность API MTP и не является приёмочным или
скоростным тестом.

### Этап 0. Memory/capability/load foundation, версии и контракт

- [ ] Добавить единый worker-visible memory budget: `MemTotal`, `MemAvailable`,
  cgroup `memory.max`/`memory.current`, источник, swap отдельно; не
  использовать host RAM. Проверить, что `CPPWORKER_MEM_LIMIT` действительно
  входит в `UsableRAM`/fit и не является ложным предохранителем.
- [ ] Зафиксировать capability-контракт MoE/MTP/RPC по модели/сборке и
  shadow-режим `requested/planned/applied`; default off.
- [ ] Ввести/зафиксировать единый canonical LoadOptions/merge и матрицу всех
  путей загрузки; `nCpuMoe` и `moeCache*` не теряются, конфликты с
  `overrideTensors`/loadMode/RPC дают явную ошибку.
- [ ] Подготовить оффлайн-ручной runbook второго стенда Qwen4 (preflight,
  бэкап/откат профиля, фиксированные замеры, artifacts, без CI).
- [ ] Зафиксировать фактические версии: мастер (`cppworker`/`llama.cpp`/
  RPC 12), донор `192.168.13.34` (RPC/build/arch). До этапа 6 — только
  чтение версий/config, без RPC-загрузки. Ожидаемое поведение старого донора
  (`rpc_proto_mismatch`) зафиксировать как negative-сценарий T3/T5; не
  обходить гейт.
- [ ] Решить и записать: донор 13.34 обновляется до RPC 12 и того же
  `llama.cpp` build (локальный донор — в объёме; второй стенд — нет).
- [ ] Зафиксировать реальные Nemotron GGUF-заголовки и Qwen4-файл; проверить
  `n_layers`, expert/MoE метаданные, MTP-слой. Локальный Nemotron — Q5_K_M
  (см. §3.3), Qwen4 — на втором стенде; без реальных header-фикстур — только
  синтетические фикстуры.
- [ ] Зафиксировать API-контракт новых полей (предлагаемые имена):
  - `moeCacheMib` (int, 0 = off) — размер GPU-кэша экспертов;
  - `moeCacheCpuShare` (float 0..1) — доля промахов, считаемых CPU;
  - `nCpuMoe` (int, 0..block_count) — сколько первых слоёв держать эксперты в
    CPU; возможный отдельный `cpuMoe` для всех;
  - `mtp` (bool) — включение MTP для модели; capability/версия draft — в
    ответе воркера.
  Уточнить единицы, JSON-имена, значения по умолчанию и способ отображения
  «запрошено/факт».
- [ ] Составить список путей загрузки и для каждого — тест на сохранение
  новых полей (apply/pin/autoload/reload/AutoTune/fallback/прямой load).
- [ ] Проверить существующие `overrideTensors`/`loadMode` и решить: выражать
  `n_cpu_moe` через отдельное поле с генерацией overrides или оставить
  ручные overrides как основной путь. Зафиксировать правило приоритета и
  конфликтов.
- [ ] Проверить, какие метаданные о MTP/Nemotron отдаёт реальный GGUF; MTP
  для Nemotron ожидаемо unsupported.

**Критерий выхода:** версии и контракт известны; донор либо готов к RPC 12,
либо RPC-этап явно заблокирован; реальные header/MTP-факты записаны; код не
менялся.

### Этап 1. Воркер: MoE-кэш и размещение экспертов в CPU

- [ ] В `c/bridge`:
  - добавить поля `moe_cache_size` (байты/MiB), `moe_cache_cpu_share` в
    `ModelConfig`/Go binding;
  - передавать их в `llama_context_params` при создании контекста;
  - добавить/сгенерировать CPU-размещение экспертов для `n_cpu_moe` через
    tensor buft overrides; корректно слить с существующими
    `overrideTensors`, не допускать противоречий;
  - проверить совместимость с `load_mode` (`none`/`mlock`/`mmap`) и RPC
    (MoE-кэш требует экспертов в host memory);
  - возвращать capability/причину отказа для моделей без MoE.
- [ ] В Go-слое воркера:
  - добавить поля в `LoadModelOpts`/`bridge.ModelConfig`;
  - валидировать диапазоны: `moeCacheMib ≥ 0`, `0 ≤ share ≤ 1`,
    `nCpuMoe` в пределах `block_count`;
  - добавить их в load body и диагностику `/api/models` (запрошено и
    источник; факт — только если реально прочитан/подтверждён).
- [ ] Feature gate и capability:
  - MoE-поля не включают MTP;
  - при модели без MoE/экспертов — явная ошибка или `unsupported`, не
    игнорировать молча;
  - старый `overrideTensors` не ломать.
- [ ] Подготовить тестовые артефакты для локального Nemotron-Q5_K_M и Qwen4
  (реальные GGUF-заголовки, ожидаемые GEOMETRY/capability), **без live-загрузки**;
  live-загрузка и сравнение off/on — только T4–T6 этапа 6.
- [ ] **Тесты:** failing Go/C-тесты на маппинг и валидацию; C-bridge
  unit/фикстуры; stub-сборка; проверка, что старые модели и старые
  `overrideTensors` не затронуты.

**Критерий выхода:** воркер принимает, валидирует и доводит параметры до
llama.cpp; модель без MoE получает явный отказ; unit/C-тесты зелёные. MTP
ещё не реализован.

### Этап 2. Балансер, API и WebUI: профиль MoE

- [ ] Ввести operator-only `OperatorLoadOptions` (MoE cache/`nCpuMoe`/MTP) в
  профиль/API/загрузочные DTO, **не** в `LlamaAdvanced`; сохранить обратную
  совместимость старых профилей и не делать поля клиентски управляемыми через
  inference-тело.
- [ ] Протащить поля через **все** пути загрузки: ручной apply, pinned,
  auto-load, reload, AutoTune, RPC fallback, прямой load; обновить
  `applyPinnedProfileLoadParamsR901`/аналоги, если они копируют поля
  по списку.
- [ ] Валидация на balancer/API/WebUI:
  - integer/float range, `moeCacheCpuShare` только при включённом кэше;
  - `nCpuMoe` не больше `block_count`, если геометрия известна;
  - конфликты с `overrideTensors`/load mode — явная ошибка;
  - неизменность клиентского контракта: клиент не задаёт поля.
- [ ] WebUI: поля в карточке/редакторе профиля, подсказки, источник,
  «запрошено/факт», feature-gate; без автоприменения к чужим профилям.
- [ ] Capability-обнаружение: балансер показывает, поддерживает ли воркер
  MoE и MTP; при отсутствии — поля недоступны/явная ошибка.
- [ ] Сохранить R1114: demand ring, рекомендация окон и `slotPlan` не должны
  перезаписываться новыми полями.
- [ ] **Тесты:** roundtrip профиля, pin/reload/autoload paths, API
  validation, WebUI-тесты, регрессия R1101/R1114; i18n без мёртвых ключей.

**Критерий выхода:** оператор может настроить MoE-кэш/размещение в профиле;
настройки доходят до воркера во всех путях; клиент не может их подменить.

### Этап 3. RPC, донор 13.34 и планирование памяти

- [ ] RPC-совместимость:
  - проверить фактический RPC-протокол донора 13.34;
  - зафиксировать negative-тест: старый донор исключается, ошибка понятна,
    нет падения/зависания;
  - обновить донор до того же `llama.cpp` build/RPC 12 (локальный донор,
    отдельное окно; второй стенд не трогать). Это подготовка среды, а не
    приёмочный тест; проверка handshake/раскладки — T5 этапа 6.
- [ ] Пропускать MoE/MTP-поля через RPC-раскладку и проверять:
  - CPU-эксперты + RPC-устройства;
  - `moe_cache_size` при split по устройствам;
  - отсутствие тихой подмены старым донором.
- [ ] Memory fit:
  - учесть RAM под host experts (по `nCpuMoe`/override), VRAM под
    `moeCacheMib`, MTP-контекст/состояния и RPC-устройства;
  - не выдавать план, который физически не влезает; ошибки с числами;
  - проверить AUTO/`-2`, `GPULayers`, `R906/R909`-fallback и новые поля.
- [ ] **Тесты:** unit/фикстуры `rpc_version_gate` (старый/новый протокол),
  memfit-матрица и load body; реальная RPC-нагрузка на локальном доноре после
  обновления — T5 этапа 6; при недоступном доноре — только local-only.

**Критерий выхода:** RPC с новыми возможностями работает только с
совместимым донором; старый донор даёт явный отказ; память рассчитывается до
загрузки.

### Этап 4. MTP/draft-MTP: design gate и реализация в воркере

> **Актуально на 2026-12-27:** ранний no-go снят. Helper реализован
> R1142–R1143; Qwen4 live пройден R1152; parallel MTP — R1167–R1195
> (R1189: default on, явный opt-out `CPPWORKER_ENABLE_MTP_PARALLEL=0`);
> полный Qwen4-прогон RPC + parallel MTP + slotPlan + MoE cache + nCpuMoe —
> R1194. Ниже сохранён исторический чек-лист design gate; актуальный
> native-контракт — Appendix A и R1118 §0.1.

Исторический **time-boxed feasibility spike**, затем реализация:

- [ ] Проверить на Qwen4, что текущий пин реально поддерживает MTP/draft-MTP
  через C API/`common_speculative`; зафиксировать требуемые контексты,
  параметры, draft-модель/слой, память. Учесть: upstream-тесты MTP покрывают
  Qwen3.5-4B-MTP, но не Qwen4; Qwen4-файла локально нет.
- [x] **Design gate (read-only, 2026-12-24):** пин `cd2112d` имеет
  `load_mtp`, `ctx_type=MTP`, NextN API и `common_speculative`/`draft-mtp`;
  но `common_speculative` не содержит verification/rollback — нужен
  изолированный C++ helper с target/draft контекстами и checkpoint-логикой.
  Исторический design gate (2026-12-24) фиксировал **no-go до появления
  Qwen4-файла/разрешённого RPC**; после R1152 Qwen4 live пройден, R1167–R1195
  закрыли per-seq/parallel MTP. Nemotron не блокируется по имени: решение
  только по `nextn_predict_layers`/фактическим MTP-тензорам. Публичный
  `ctx_type=mtp` на целевом контексте — ловушка, он отклоняется.
- [ ] Сравнить два пути:
  1. C++-helper поверх `common_speculative` (изолированный wrapper, без
     правок llama.cpp);
  2. прямая реализация MTP через `llama_context`/`ctx_type=MTP` и
     `llama_get_embeddings_nextn`-API.
  Выбрать по критериям: совместимость с per-sequence/BatchedScheduler,
  streaming/cancel, sampling, tool calls, RPC.
- [ ] Если spike неуспешен — зафиксировать no-go и не выпускать частичную
  «MTP-кнопку»; MoE/RPC-этапы при этом не блокируются.
- [ ] При go:
  - добавить per-model capability и flag MTP (default off, feature gate);
  - встроить speculative-цикл в bridge/`BatchedScheduler` (MVP: один
    активный sequence; затем расширение на batched/multi-slot);
  - сохранять `seq_id` слота, sampling, stop/antiprompt, usage,
    cancellation, tool-call parsing;
  - добавить MTP-статистику (acceptance rate, draft/verify timings, fallback)
    в диагностику;
  - проверить память MTP-контекста/состояний в fit (этап 3);
  - проверить, что Nemotron получает `mtp.unsupported`, а не ошибку загрузки.
- [ ] **Тесты:** unit для capability/gate; bridge/scheduler тесты на
  fallback, cancel, streaming, multi-slot; сравнение вывода и качества;
  RPC-вариант после обновления донора; регрессия без MTP.

**Критерий выхода:** MTP поддержан для Qwen4 только при явном включении и
capability; без MTP поведение байт-в-байт/conformant к текущему; no-go также
является допустимым результатом этапа.

### Этап 5. Балансер, API и WebUI: MTP и capability

- [ ] Добавить MTP-поля/флаг в профиль/advanced и capability в
  `/api/models`/`/api/v1/backends`; no client control.
- [ ] Провести через все load paths, pin, reload, autoload, AutoTune;
  сохранить R1114 demand/slotPlan.
- [ ] WebUI: явный feature-gate, «модель не поддерживает MTP» для Nemotron,
  запрошено/факт, предупреждение о reload/памяти.
- [ ] **Тесты:** профиль/API/UI, include/exclude capability, отсутствие
  случайного включения, pin/autoload, ошибки.

**Критерий выхода:** MTP включается только оператором, только для модели с
MTP, виден во всех путях; Nemotron не даёт ложных возможностей.

### Этап 6. Интеграционная и live-приёмка (после этапов 1–5)

Начинать после go/no-go по MTP и после готовности RPC-донора. Для второго
стенда это **ручной оффлайн-runbook**, не CI-прогон: preflight-снимок,
бэкап профиля, фиксированные prompts/output, ручной отчёт и откат.

**6.1. Локальный стенд (RTX 3070 8 ГБ; worker-visible RAM ~19,54 GiB
в Docker Desktop WSL2 20GB, Windows host 53,66 ГБ; донор 13.34):**

- [ ] Negative: старый RPC-донор → явный отказ; мастер healthy.
- [ ] Новая версия донора: handshake/версия/раскладка; без MoE/MTP.
- [ ] Nemotron Q5_K_M (локальный файл 26,04 ГБ; IQ4_NL/Q4_K_M — только после
  доставки): local-only, затем RPC; MoE cache off/on, `nCpuMoe`
  0/частично/все, load mode none/mmap; зафиксировать скорость, VRAM/RAM,
  cache hit, oom/ошибки. Учитывать, что Q5_K_M больше worker-visible RAM.
- [ ] Qwen4 (если локально помещается) или минимальный MoE-фолбэк: MoE-кэш
  и MTP; отдельно RPC.
- [ ] Регрессия: Qwen3-4B/9B, slotPlan, две модели, очередь, tool calls,
  streaming/non-stream, reload/reload-pending.

**6.2. Второй стенд Qwen4 (ручной, оффлайн, по отдельному окну):**

- [ ] Preflight: identity образа, RPC/llama build, `docker inspect`/worker
  `/proc/meminfo`/cgroup, `/api/info`, файл модели, бэкап рабочего профиля и
  способ откатa. Только после этого — тесты.
- [ ] Снять базовый профиль/спрос (R1114); проверить, что тесты не меняют
  рабочий профиль без согласования; рабочий Qwen4-профиль не трогать без
  бэкапа и явного подтверждения.
- [ ] Сравнить размеры классов по p95/need; убрать/заменить 8k-классы;
  проверить `2×~69–72k + 4×~24k` против `2×131k + 6×16k` (и вариант с
  1M не использовать).
- [ ] 1 vs 2 активных больших слота; 2 vs 3 A10 (если применимо); MTP
  off/on; MoE cache off/on; зафиксировать TTFT/prefill/decode/aggregate.
- [ ] Проверить 131k-контекст на реальном Qwen4 и отсутствие выхода за
  память; 1M не тестировать без отдельной задачи.

**6.3. Общая приёмка:**

- [ ] Все Go/C/WebUI-тесты, docs gates, RPC negative/positive.
- [ ] Не отмечено `[x]` без теста, лога, capture или коммита.
- [ ] Результаты и сырые замеры — в `artifacts/`/отчёте плана.

### Этап 7. Оптимизация Qwen4 по нагрузке

- [ ] Использовать R1114 demand ring: p50/p95/p99/max `need`, число каналов,
  `fit` по пулу; не резать профиль по одному архиву.
- [ ] Зафиксировать целевой SLO: latency одного ответа vs throughput
  нескольких агентов. Архив R1113: 1 активный ≈29 т/с, 2 активных ≈13,3 т/с
  на каждый; больше слотов не гарантируют больше скорости.
- [ ] Проверить влияние MoE-кэша/MTP на decode и на prefill отдельно.
  MTP не ускоряет prefill; при 40k prompt ≈108 с до первого токена
  узкое место — prompt/история/prefix cache.
- [ ] Проверить 3 A10: выигрыш по весам/контексту/скорости против RPC-
  оверхеда; результат записать, а не предполагать.
- [ ] Обновить план слотов и/или профиль только по результатам тестов;
  второй стенд — по отдельному решению.

### Этап 8. Документация, релиз и откат

- [ ] Обновить `CHANGELOG.md`, README/страницу параметров, архитектуру
  RPC/памяти; зафиксировать новые env/feature gates.
- [ ] Собрать образы с новыми возможностями, проверить identity/RPC proto.
- [ ] Раскатать сначала локально/canary; feature flags по умолчанию off;
  процедура отката — вернуть прежний образ/профиль.
- [ ] Обновить чек-лист плана только после доказательств; перенести план в
  архив при закрытии.

## 6. Тестовая матрица

| ID | Среда | Конфигурация | Что проверяем |
|---|---|---|---|
| T0 | unit | версии/фикстуры | RPC 12 vs 11, MTP/Nemotron capability, реальные GGUF-заголовки |
| T1 | Go/C unit | bridge/Go mapping | новые поля, диапазоны, merge override, `nCpuMoe`, load body |
| T2 | Go/API/WebUI | профиль | roundtrip, pin/autoload/reload/AutoTune, отсутствие client-control |
| T3 | C/Go | RPC gate | старый донор исключён; новый проходит; нет смешанного кластера |
| T4 | live local | Nemotron Q5_K_M, no RPC | MoE cache off/on; nCpuMoe; load mode; output/VRAM/RAM; Q5 > VM RAM — фиксировать mmap/RPC/квант |
| T5 | live local + donor | Nemotron, RPC 12 | RPC + MoE cache; скорость/стабильность; старый донор negative |
| T6 | live local/second | Qwen4 | MTP off/on; capability; streaming/cancel/tool calls; память |
| T7 | live second | Qwen4 slotPlan | классы по demand; 1/2 активных слота; 2/3 A10; prefill/decode |
| T8 | regression | Qwen3-4B/9B, slotPlan, RPC | очередь, слоты, две модели, старые поля, отсутствие регрессий |

**Протокол замеров:** одинаковый файл/квант, KV, контекст, `temperature=0`,
фиксированные prompt (например 512/4k/32k/64k/131k) и output, не менее 3
повторов после прогрева; отдельно prefill, decode, TTFT/первый content,
aggregate, VRAM/RAM, RPC-версия/линк, cache hit/MTP acceptance. Без
одинаковых условий скорость не сравнивать.

## 7. Критерии приёмки

1. **Функциональность:** поля MoE-кэша/размещения экспертов и MTP
   принимаются воркером/балансером, сохраняются в профиле, доходят до
   загрузки во всех путях и не подменяются клиентом.
2. **MTP:** Qwen4 поддерживается только явным включением; Nemotron
   `unsupported`; без MTP поведение не меняется; MTP не ломает
   поток/cancel/usage/tool calls.
3. **RPC:** старый донор 13.34 явно отклонён; после обновления до RPC 12
   раскладка работает; mixed cluster невозможен; ошибки читаемы.
4. **Память:** до загрузки учитываются host experts, MoE-кэш, MTP и RPC;
   нет OOM при корректном плане; `insufficient_*` с числами.
5. **Скорость:** для MoE-кэша/MTP есть воспроизводимый выигрыш на
   одинаковых условиях (порог фиксируется после baseline до live-тестов);
   нет ухудшения качества/стабильности; Qwen4-классы соответствуют спросу,
   лишние слоты не ускоряют ответ.
6. **Регрессии:** R1101/R1114, две модели, очередь, RPC, slot plan,
   streaming/non-stream и протокол инструментов — зелёные.
7. **Документация/тесты:** CHANGELOG, docs gates, тесты, отчёт с замерами;
   ни один `[x]` без доказательства.

## 8. Риски и контрмеры

| Риск | Контрмера |
|---|---|
| RPC 12 vs старый донор 11: RPC-тесты заблокированы | Negative-тест и обновление донора 13.34 до RPC 12; без обхода gate; не трогать второй стенд без решения |
| MoE-кэш требует host experts и хорошо работает только с подходящим load mode | Валидация, явные предупреждения, замеры none/mmap/mlock; не включать авто-режим без baseline |
| `n_cpu_moe` конфликтует с `GPULayers`/overrideTensors/RPC | Один приоритет/merge-правило, тесты конфликтов, явный отказ |
| MTP сложно встроить в BatchedScheduler/слоты | Design gate, MVP single-sequence, отдельный feature flag, fallback; no-go допустим |
| RPC + MoE cache/MTP не проверены | Отдельные T5/T6, начать с local-only, затем RPC |
| Nemotron-заголовки/архитектура не проверены | Реальные header-фикстуры до live; иначе только synthetic и fail-closed |
| WSL2/Docker RAM ≠ Windows host RAM; Q5_K_M больше worker-visible MemTotal | Fit только по worker/cgroup-бюджету; не поднимать WSL вслепую после R803; Q5 — RPC/квант/mmap/отдельное окно |
| Второй стенд оффлайн | Явный ручной runbook; preflight, бэкап/откат, artifacts; никаких CI-зависимостей |
| Приоритет Qwen4 на втором стенде | Не блокировать его локальным Nemotron/RPC; R1114 baseline и MTP spike — отдельной ручной дорожкой |
| Профиль/Qwen4 перезаписан автоматикой | R1114 no-autapply, pin/roundtrip tests, отдельный этап 7 |
| Смешанный RPC-кластер | Version/build gate остаётся обязательным; не обходить |

## 9. Открытые решения

1. Обновляем донор `192.168.13.34` до RPC 12 **сейчас** или откладываем и
   делаем только локальные (без RPC) тесты? Без обновления RPC-этап заблокирован.
2. Фактический локальный Nemotron-файл — Q5_K_M (26 040 169 088 B) в
   `/app/models`; Q4_K_M/IQ4_NL локально не лежат. Нужно решить: тестировать
   Q5_K_M (mmap/частичная загрузка/RPC) или доставить меньший квант; Qwen4 —
   только на втором стенде.
3. MTP: внедряем через `common_speculative`-wrapper или через
   `llama_context`/NextN API? Решение принимается после spike; multi-slot
   сразу или после single-slot MVP.
4. Нужен ли auto-fit для `moe_cache_size` (по свободной VRAM) в первом
   этапе, или только ручной параметр?
5. Второй стенд оффлайн и ручной: объём/окно задаются оператором; 1M-контекст
   в этой задаче не проверяем. Рабочий Qwen4-профиль не менять без бэкапа.
6. Точные имена/формат полей профиля и feature gates — финализировать в
   этапе 0 до кода.

## 10. Журнал

- 2026-12-24: план зафиксирован; до принятия A+ код, тесты и стенды не
  менялись. Донор 13.34 доступен, но требует обновления RPC; текущий мастер —
  RPC 12.
- 2026-12-24: принят A+; измерено worker-visible RAM ~19,54 GiB (Docker/WSL2
  20GB, host 53,66 ГБ), локальный Nemotron — Q5_K_M 26,04 ГБ, Qwen4 локально
  отсутствует; второй стенд оффлайн/вручную. Приоритет: локально Nemotron,
  второй стенд Qwen4. Начато выполнение этапов 0+.
- 2026-12-24 (прогресс A+): `ProbeRAM` дополнен swap, cgroup edge исправлены
  (limit known даже при headroom=0, unreadable current fail-closed);
  `/api/models` отдаёт cgroup/swap/source. `ram_available.go` остаётся
  устаревшим неиспользуемым путём; legacy/agent raw-RAM источники ещё не
  сведены к одному бюджету. Введён operator-only `operatorLoad` (отдельно от
  `LlamaAdvanced`), профиль/API/load-пути и bridge MoE cache/nCpuMoe с
  feature-gates (deferred MTP: явный отказ). Добавлены `loadCapabilities`,
  метаданные `expert_count`, MoE-гейт по модели. MTP design gate:
  conditional-go только для helper/фикстуры, Qwen4-приёмка — no-go до
  локального Qwen4/RPC; `ctx_type=mtp` опасен и не является MTP-включателем.
  Остаётся: сведение всех RAM-источников к бюджету, shadow mode, MTP helper,
  полный профиль/UI/rebuild-пути, RPC, оффлайн-runbook, live.
- 2026-12-24 (продолжение): operator-only UI-блок добавлен в редактор
  параметров (`gguf-operator-load.js`, WebUI 279/279); pre-load memfit резервирует
  `moeCacheMib` в VRAM; `lazyload`/reload hints/rollback сохраняют operatorLoad;
  `ram_effective_avail_mb`/`ram_usable_mb` используются в balancer fit.
  `ctx_type=mtp` удалён из advanced UI и отклоняется. Добавлен shadow-режим
  `CPPWORKER_OPERATOR_LOAD_SHADOW` (валидирует, но не применяет; capability
  `mode=shadow`). Выпуск r1115 раскатан и проверен live (worker r1115,
  `ram_usable_mb=14062`, loadCapabilities Qwen3 `mode=off`; UI отдаёт
  `gguf-operator-load.js`). Профильный API live принял/вернул operatorLoad и
  удалил тестовый профиль. Введено разделение `operatorLoad` (requested) и
  `operatorLoadApplied` (actual), shadow/disabled дают пустой applied.
  MTP helper и полная live-приёмка Nemotron/Qwen4 остаются; ручной второй
  стенд — вне сессии. Patch-выпуск `r1115.1` (из `5c3746e3`) раскатан и
  проверен live: worker r1115.1, memory budget, `operator_load_applied` в API.
  Добавлен `operator_load_planned`: в shadow виден план, applied пустой.
  Live RPC: `rpc_enabled=false`, `ram_remote_known=false`, донор 13.34 не
  активен/не обновлён — отдельное окно остаётся.
- 2026-12-24: config-reload defaults сохраняет `operatorLoad` загруженной
  модели; CLI auto-load/отдельные startup-пути без профиля остаются
  вне профильного контракта. Patch `r1115.2` из `0f837797` раскатан и
  проверен live: planned/applied поля присутствуют, Qwen3 загружена и
  выгружена.
- 2026-12-24: `/api/v1/cppworker/capacity/plan` получил effective/usable
  RAM, cgroup/swap/source паритет с `/api/models`. Live RPC endpoints:
  `rpcEnabled=false`, `rpc-devices.enabled=false`, `remote RAM` unknown;
  донор 13.34 не опрашивался. RPC-окно остаётся отдельным внешним шагом.
- 2026-12-25 (RPC-окно, разрешено оператором): донор `CYBORG` обновлён до
  `ollama-legion/cppworker:gpu-r1115.3` (commit `489ea487`, RPC `12.0.0`);
  контейнер `cppworker-node2` healthy, `rpc_server.running=true`,
  `devices=[CUDA0,CPU]`. Мастер: `rpc_enabled=true`,
  `rpc_servers_active=["192.168.13.34:50052"]`; `rpc-peers.reachable=1`;
  capacity/plan `rpc_ready=true`, remote VRAM `7033/8123 MiB`, remote RAM
  `7792/7792 MiB`. Проверка доступа: `192.168.13.12` и старый `:18092`
  недоступны; `192.168.13.34` и Tailscale `100.64.0.7` доступны; в контейнер
  заданы `CPPWORKER_ADVERTISE_HOST=100.64.0.7` и
  `AGENT_PUBLIC_HOST=100.64.0.7`. Rollback: остановленный
  `cppworker-node2-bak` с `gpu-r906.1c` сохранён. Загрузка Qwen3-4B и
  Qwen3.8-9B с RPC-включённым мастером прошла, но `device_layers_exact`
  показал только `CUDA0`; реальное распределение слоёв на RPC0 и
  negative-тест старого донора ещё не выполнялись. Модели выгружены
  (`loaded=0`).
  Patch `r1115.3` из `489ea487` раскатан: capacity/plan live отдаёт
  effective/usable RAM и swap, `rpc_enabled=false`.

## 11. RPC-окно (не выполнялось; внешняя зависимость)

Условие входа: отдельное решение оператора, второй стенд/донор `13.34`
доступен, нет активных запросов и модель на мастере выгружена.

1. Зафиксировать текущие `build_version/rpc_proto` мастера и донора.
2. Сделать backup compose/env/манифеста донора и мастера; не менять
   раскладку через WebUI в этом окне.
3. Обновить донор до того же RPC-пина `cd2112d`/RPC 12 (или отдельного
   проверенного пина); RPC 11 → 12 без обновления обеих сторон — отказ.
4. После старта проверить `/api/info`: `rpc_proto=12.0.0`;
   `/api/v1/cppworker/rpc-peers` — reachable и rpcEnabled; `/api/models`
   — `ram_remote_known=true`/remote RAM.
5. Negative: старый донор должен давать явный version-refusal, не тихий
   fallback. Positive: один load с `rpc_enabled=true` и remote VRAM/RAM в
   плане; вернуть модель/настройки в исходное состояние, если приёмка не
   пройдена.
6. Rollback: вернуть прежние образы/теги/env донора и мастера, проверить,
   что локальный режим снова работает; отчёт — в этот план/CHANGELOG.

Пока окно не открыто, локальный `r1115.2` остаётся без RPC-донора.

### Результат RPC-окна 2026-12-25 (R1128, выполнено)

- Донор `192.168.13.34` обновлён с `gpu-r1115.3` до `gpu-r1127`
  (commit `e395c320`, RPC `12.0.0`, llama `cd2112da81`); старый контейнер
  сохранён как `cppworker-node2-bak-r1127-20261225`.
- Мастер — локальный `r1127`; RPC-донор активен. Чтобы получить реальную
  раскладку, на время теста `CPPWORKER_MAX_N_CTX` поднимался до `131072`
  (9B при 128K не помещается локально), затем возвращён в `34816`.
- Фактическая раскладка: `CUDA0=19(0-18)` + `RPC0[192.168.13.34:50052]=15(19-33)`,
  `layout_degraded=false`; inference HTTP 200.
- Busy: донор `summary.state=busy`, `listening=false`, `openConnections=1`
  при загруженной модели — не потеря.
- Lost до inference и mid-generation: HTTP 503 `rpc_session_lost`, модель
  выгружена; после рестарта донора peers снова reachable, reload снова дал
  RPC-раскладку, inference прошёл.
- Логи: `dist/rpc-13.34-r1127/`.
- Дополнительно (R1130, локальный мастер r1130):
  - потеря донора через 5 с после старта load при `MAX_N_CTX=131072`:
    load оставался `loading` >120 с, затем
    `rpc_load_failed_local_insufficient` / `unable to allocate RPC0 buffer`;
    модель не осталась, тихого local fallback нет;
  - старый backup `gpu-r906.1c` (RPC 11.0.0) временно поднимался вместо r1127:
    reachable; `capacity/plan` с `fresh-rpc` вернул `rpc_ready=true` и
    `remote_vram=0`; в логе моста `RPC server version mismatch: 11.0.0`,
    `RPC handshake failed`; load 9B при 128K завершился
    `insufficient_memory` (несовместимый донор не использован, тихого fallback
    нет);
  - диагностический хвост: capacity plan не отдаёт явный `version_mismatch`
    в ответе (только в логе) — кандидат на доработку;
  - Локальный `MAX_N_CTX` возвращён в `34816`, r1131-worker пересоздан,
    r1127-донор восстановлен.
- Ещё не выполнено: конкурентная загрузка второго мастера при занятом доноре,
  автоматическая перезагрузка по запросу клиента без ручного reload; отдельно
  — явный `version_mismatch` в ответе capacity plan.

### Live-проверка MoE Cascade 3 (2026-12-25)

- Скачан лёгкий (9.05 GiB) `Nemotron-Labs-Cascade-3-30B-A3B-LayerFit-Q2_0.gguf`
  из `netprojects/Nemotron-Labs-Cascade-3-30B-A3B-GGUF`; SHA256 сверен.
- Фактический заголовок: `nemotron_h_moe`, 52 слоя, 6 KV-слоёв, 128 экспертов
  (6 активных), 23 MoE-слоя, `nextn_predict_layers=0` (MTP-слоя нет).
- Локальный worker r1133, донор r1127. Временно включались
  `CPPWORKER_ENABLE_MOE_CACHE=true` и `CPPWORKER_ENABLE_N_CPU_MOE=true`;
  после проверки env возвращён (`false`), worker и донор восстановлены.
- RPC baseline 32768: `CUDA0=29 + RPC0=24`, 53 GPU-слоя; загрузка успешна.
- RPC + `operatorLoad {moeCacheMib:512, moeCacheCpuShare:0.5, nCpuMoe:8}`:
  `operator_load_planned/applied` совпали; мост применил 8 tensor overrides и
  `moe_cache_size=536870912 cpu_share=0.50`; inference успешен.
- Локально без донора (`rpc_ready=false`), с `nCpuMoe:23`:
  `CPU=19 (0..18) + CUDA0=34 (19..52)`, `offload_degraded=true`,
  `layout_degraded=false`; inference успешен.
- MTP capability: `false` (model has no MTP layer). Ранее сделанный вывод о
  `NVIDIA-Nemotron-3-Nano-4B-Q4_K_M` как MoE не подтвердился: в этом файле нет
  expert-тензоров; для MoE-проверки используется Cascade 3.
- Отчёт и логи: `dist/cascade3-moe-r1133/`.
- Это закрывает первый live-прогон MoE cache/nCpuMoe на Cascade 3, но не полную
  приёмку: не измерены cache hit/скорость, не пройдены Q4_K_M/Q5_K_M и Qwen4,
  не проверены все paths pin/reload/autoload и конкурентная RPC-загрузка.

### R1134: гейты через API/WebUI и ключевая матрица Cascade 3 (2026-12-25/26)

- `enableMoECache`, `enableNCPUMoe`, `enableMTP`, `operatorLoadShadow` вынесены
  в Config/API/WebUI; backend получает их через `SetOperatorFeatureGates`.
  `/api/models/files` и карточка диска показывают `MoE ✓/—`, `MTP ✓/—`,
  `expertCount`, `expertUsedCount`.
- Матрица 8 конфигов (контекст 32768, `gpuLayers=-2`):
  - RPC: baseline 225.5 с; cache512 255.7 с; cache2048 255.7 с;
    cache512/loadMode none 225.6 с; все 53 слоя (CUDA0=29 + RPC0=24),
    `offload_degraded=false`.
  - local: baseline 145.4 с (CPU=16 + CUDA0=37); cache512/nCpuMoe23 125.3 с
    (CPU=19 + CUDA0=34); cache2048/nCpuMoe23 125.3 с (CPU=28 + CUDA0=25);
    cache512/nCpuMoe23/loadMode none 115.3 с; `offload_degraded=true`.
  - `local-baseline` загрузился без operatorLoad — Cascade 3 помещается
    локально с автоматическим CPU-оффлоадом.
  - Гейты включались через API без перезапуска worker'а и возвращены в false.
- Cache hit (llama_moe_cache, малый ubatch): RPC cache512 54.76%,
  cache2048 76.50%, cache512/nommap 54.44%; local cache512 84.62%,
  cache512/nommap 83.33%. На ubatch > 8 попаданий не было; для local
  cache2048 статистика при выгрузке не появилась.
- Скорость (один prompt, `num_predict=64`): RPC 5.32 tok/s (auto) →
  9.11 tok/s (loadMode none); local 2.79 → 3.44 tok/s.
- После освобождения D (VHDX сжат со 108.12 до 51.32 GiB) скачан
  `Nemotron-Labs-Cascade-3-30B-A3B.Q4_K_M.gguf` (22.83 GiB, SHA256
  `422bc7c5…408f`, `nemotron_h_moe`, 128 экспертов, MTP-слоя нет).
  Offload/MoE-проверка Q4 (ctx 8192):
  - локально с `nCpuMoe=23`/cache512 — отказ за 5.3 с
    `insufficient_local_memory`: одной машины не хватает;
  - RPC baseline — `CPU=23 + CUDA0=17 + RPC0=13`, 0.176 tok/s, load 330.9 с;
  - RPC + cache1024/nCpuMoe23/mmap — `CPU=25 + CUDA0=16 + RPC0=12`,
    0.246 tok/s, load 325.9 с;
  - RPC + то же + `loadMode=none` — 1.506 tok/s, load 511.1 с,
    container mem 11.78 GiB; основной выигрыш дал `loadMode=none`.
  - Cache-hit строки для Q4 не появились; hit rate не получен.
- Q4 через балансер (не прямым HTTP к worker'у): гейты и load через
  `/api/v1/gguf/backends/cppworker-gpu-bundled-agent/proxy/...`, инференс через
  клиентские порты 18079/18080. Load 582.5 с, тот же `CPU=25 + CUDA0=16 +
  RPC0=12`; OpenAI 200 за 16.07 с, Ollama 200 за 15.84 с (1.076 tok/s).
  Логи балансера подтверждают маршрутизацию в мастера. После инференса
  балансер кратковременно отключал/возвращал RPC-раскладку — наблюдение для
  отдельного разбора. `balancerSeesModel=false` в сыром JSON — ошибка
  тестовой проверки формы `models`; скрипт исправлен.
  Q4_K_S не скачивался. Qwen4 локально нет, MTP helper отсутствует — отложено.
  Отчёт: `dist/cascade3-q4/README.md`.

### Решения оператора 2026-12-26 и контракт R1135

1. **MTP — capability-gated.** Поле `mtp` и соответствующая логика загрузки
   применяются только к модели, у которой по фактическим метаданным есть
   MTP-слой (`nextn_predict_layers > 0`). Для Nemotron Cascade 3 и dense-моделей
   MTP не передаётся в загрузку и не показывается в WebUI.
   `ValidateOperatorLoadModelR1115` теперь отклоняет `mtp=true` для модели без
   MTP-слоя; UI скрывает поле, если capability `mtpModel` равна false или
   неизвестна. Помощник MTP (target/draft контексты, verification/rollback)
   остаётся открытой частью этапа 4; live-проверка — после Qwen4 и памяти.
2. **MoE — без автовключения.** Гейты и параметры остаются явными
   operator-настройками. В WebUI добавлена раскрывающаяся инструкция:
   включение гейтов, `moeCacheMib`/`moeCacheCpuShare`/`nCpuMoe`, обязательный
   `load_mode=none` при CPU-экспертах, проверка requested/planned/applied,
   локальный vs RPC-режим, ограничение MTP по MTP-слою. Автовыбор параметров
   (advisor) — следующий шаг, но без автоматического применения.
3. **Нативный C++ cppworker — отдельная сессия после MoE и MTP.** Документация
   должна фиксировать контракт, чтобы порт не менял семантику:
   - `OperatorLoadOptions`: `moeCacheMib`, `moeCacheCpuShare`, `nCpuMoe`, `mtp`;
   - `LoadCapabilities`: `moe`, `moeCache`, `nCpuMoe`, `mtpModel`, `mtpFeature`,
     `mtp`, `mode`, `reason`;
   - гейты `enableMoECache`, `enableNCPUMoe`, `enableMTP`,
     `operatorLoadShadow` (defaults off, API/WebUI → runtime overrides);
   - bridge-поля: `moe_cache_size`, `moe_cache_cpu_share`, tensor override для
     `nCpuMoe`, `load_mode`;
   - RPC-раскладка и feature-capability отдельно от версии RPC-протокола;
     отдельного feature-bit negotiation в RPC нет: build/proto должны
     совпадать, иначе донор исключается, а новые возможности требуют бампа
     build/proto (R1138/R1151);
   - operator-only trust boundary: inference-клиент эти поля не задаёт;
   - requested/planned/applied и честный отказ при отсутствии capability.
   Ориентиры для отдельной сессии: R1118 (C++ cppworker), R1119 (общий
   Windows-runtime), R1116 (нативная установка/офлайн-обновления).
4. **R1136 — lazy capability.** `/api/models/files` использовал копию
   `GGUFModelMeta` из индекса скана; до ленивого чтения header в ней
   `ExpertCount`/`NextNPredictLayers` были нулями, поэтому Cascade 3 Q2/Q4
   показывали `capabilities.moe=false`, а Qwen4 до загрузки потерял бы
   MTP-поле. Теперь `modelsDirPayload` резолвит метаданные до формирования
   capability; есть регрессионный тест на ленивый скан.

### Чек-лист закрытия MoE и MTP после решений 2026-12-26

**MoE (полное закрытие):**

- [x] A1. Advisor загрузки: R1141 — endpoint
  `/api/v1/cppworker/operator-load/advice` + WebUI-кнопка; оценка `nCpuMoe`
  по `FFNPerLayer`/VRAM/RAM/RPC, `moeCacheMib` стартово 0, `loadMode` и
  предупреждения; поля подставляются только отдельной кнопкой, Apply
  остаётся ручным. Оценка эвристическая (Q2 `nCpuMoe=32`, Q4 local —
  `rpcRecommended=true`); live-проверка advisor'а — при наличии памяти.
- [x] A2. Все пути загрузки: manual, profile/pin, autoload, reload, AutoTune,
  RPC fallback, gateway/balancer — roundtrip и проверка operator-only.
  R1139: добавлен autoload-путь; operatorLoad доносится из профиля.
  R1140: adaptive reload не добавляет автоматические overrideTensors, если
  operatorLoad уже задан (иначе конфликт nCpuMoe+overrideTensors).
  R1145: тест `TestR1145_ReloadProfileCarriesMTP` подтверждает, что
  «Применить профиль» передаёт `operatorLoad.mtp=true` в `/api/models/reload`;
  live Qwen3.8 profile/apply перезагрузил модель с MTP-helper.
  R1148: AutoTune reload явно копирует `operatorLoad` из профиля модели в
  `/api/models/load`; расширенный тест `TestExecuteAutoTuneReload_AppliesPlan`
  проверяет `operatorLoad.mtp=true` в теле загрузки.
  RPC fallback покрыт R1095-тестами (`load_plan_r1095_test.go`);
  gateway/balancer-путь подтверждён live Qwen3.8/Q4-прогонами. Поля
  operatorLoad остаются только в operator-входе, клиентские запросы их не
  задают.
- [x] A3. Fit/validation: host experts, cache, KV, RPC; `nCpuMoe` по числу
  MoE-слоёв; `moeCacheMib` по размеру экспертов; конфликт с overrideTensors;
  fail-closed на неизвестной capability. R1139: `OperatorLoadOptions.Validate`
  вызывается до модели; `moeCacheMib` ограничен размером модели (если известен).
  R1144: host-эксперты `nCpuMoe` вынесены в `memfit.ModelSpec.HostExperts` —
  `gpuPart` не считает их GPU-кандидатами, exact_fit/Ceilings не выдают
  VRAM-потолок при наличии host-experts. Оценка согласована с advisor R1141;
  тесты R1144 зелёные.
- [x] A4. Handoff в WebUI: гейты, поля, load_mode=none, requested/applied,
  локальный vs RPC, MTP только по MTP-слою (R1135). Осталось: встроенный
  advisor и ссылки на примеры.
- [x] A5. RPC: version_mismatch/feature-capability в capacity plan; конкурентная
  загрузка; auto-fallback с явной причиной; отдельный feature negotiation.
  R1138: `rpc_servers`/`rpc_excluded` с причинами version/proto gate уже в
  capacity plan; R1095: конкурентная загрузка/auto-fallback с явной причиной
  (`rpc_load_failed`, `rpc_unavailable`, `rpc_not_configured`, `rpc_disabled`).
  Отдельного feature-bit negotiation в RPC-протоколе нет и он не вводится:
  мастер и донор обязаны совпадать по build/proto, иначе `rpc_excluded`;
  новые возможности требуют бампа build/proto. Это зафиксировано в native
  handoff; `feature-capability` = version/proto gate + capacity plan.
- [ ] A6. Наблюдаемость: cache hit/acceptance, фактический loadMode, причина
  выбора; UI-сессии не выдавать за уникальных клиентов. R1137: в WebUI
  показаны requested/planned/applied operatorLoad и capability (mode/reason);
  cache hit/acceptance и фактический loadMode ещё открыты.
- [ ] A7. Live/регрессия: Q2/Q4/Q5, local/RPC, cache/nCpuMoe/loadMode,
  Qwen4/память; balancer-порты; Qwen3-4B/9B, slotPlan, tool calls, очередь.
  Доп. локальный Q4-прогон 2026-12-26: `nCpuMoe=42`/cache 0/`loadMode=none`
  тоже `insufficient_local_memory` за 5.1 с — локальный fit упирается в
  суммарный бюджет, а не в `nCpuMoe=23`. См. `dist/cascade3-q4/README.md`.
  R1143: локальный Qwen3.8-9B-Distill имеет `nextn_predict_layers=1` и
  использован как реальная MTP-фикстура для CPU-проверки helper'а; это не
  Qwen4, но подтверждает работу draft/verify на MTP-GGUF. Live R1143:
  worker-образ gpu-r1143, load через balancer proxy с RPC-раскладкой,
  nonstream/stream 200; после теста worker возвращён на r1134.
  R1152: Qwen4-35B-A3B-UD-Q4_K_M (2 части, 32.77 ГБ, 41 слой,
  256×8 экспертов, nextn=1) на локальном worker r1143 с VM 36 ГБ:
  local-only — CPU=34 + CUDA0=8, load 290.6 с, nonstream `Jupiter` 6.47 с,
  stream 200/12 чанков 9.42 с; RPC — CPU=26 + CUDA0=9 + RPC0=7
  (`192.168.13.34:50052`), load 386.5 с, nonstream `Jupiter` 12.04 с,
  stream 200/10 чанков 10.93 с. В обоих режимах
  `operator_load_applied.mtp=true`, capability `mtp=true`, helper
  инициализирован. R1153: локальный MTP-off baseline — helper не создан,
  infer 5.23 с, stream 16.96 с; RPC MoE-прогон загрузился и выполнил
  cancel+повтор; Qwen4 tool-call/repeat на 16k — `get_weather(Paris)`,
  `finish=tool_calls`; Qwen4 MoE cache/nCpuMoe локально не поместился, на RPC
  загрузился, но llama отключил cache (`no layer has all experts in CPU`);
  acceptance-метрики и параллельные слоты ещё не реализованы.
- [x] A8. Документация: справочник оператора + native handoff; default off.
  Справочник оператора — этот план, `docs/architecture/feature-switches.md`,
  WebUI-подсказки operatorLoad/MTP, `README-transfer.ru.md` пакета.
  Native handoff — Appendix A. Для Qwen4-прогона в пакете второго хоста
  добавлен `run-qwen4-mtp.ps1` (параметры модели/GPU/backend, MTP on/off);
  скрипт проверен парсером PowerShell, живой Qwen4-файл ещё не запускался.

**MTP (интеграция кода; live позже):**

- [x] B0. Capability-gated model check: `mtp=true` запрещён без MTP-слоя;
  WebUI скрывает поле (R1135).
- [x] B1. C++ helper target/draft: `load_mtp`, `ctx_type=MTP`, NextN API,
  verification/rollback; не менять основной decode-цикл без необходимости.
  R1142 (Stage 1): `c/bridge/csrc/mtp_helper.cpp` создаёт draft/MTP-контекст
  и `common_speculative`; target outputs/n_rs_seq подготовлены.
  R1143: добавлен `bridge_mtp_generate`: draft -> target verify -> accept/
  rollback, chunked prefill, antiprompts, streaming callback, M-RoPE reset
  между запросами. Проверено на CPU llama.cpp/WSL на Qwen3.8-9B
  (`nextn=1`): helper create, 8 greedy tokens, antiprompt stop без маркера,
  800-токенный chunked prefill, повторный запрос, grammar (`yes`), streaming
  callback. Дополнительно C-мост (`bridge_infer`/`bridge_infer_stream`) на
  том же CPU-стенде дал nonstream и два stream-вызова. Логи: local
  `%TEMP%/mtp-probe6.log`, `%TEMP%/mtp-probe7.log`, `%TEMP%/bridge-mtp-probe.log`;
  worker/balancer live ещё не гонялось.
- [x] B2. OperatorLoadMTP: gate/profile/API/UI/capability; `ctx_type=mtp` на
  целевом контексте запрещён; MVP один sequence.
  R1143: `enableMTP` + `operatorLoad.mtp` для модели с nextn>0 теперь
  устанавливают `bridge.ModelConfig.LoadMTP`; capability/mtp и applied
  обновлены; чужие модели без слоя по-прежнему отклоняются. Live Qwen3.8:
  worker r1143, load через balancer proxy, `operator_load_applied.mtp=true`,
  `load_capabilities.mtp=true`, inference nonstream/stream 200; раскладка
  CPU=14 + CUDA0=11 + RPC0=9. Расширенный прогон: nonstream 18 токенов за
  8.65 с, streaming 14 data-чанков за 4.96 с, повторный запрос `Jupiter`,
  tool-call `get_weather(Paris)` finish=`tool_calls`. Сравнение MTP on/off:
  nonstream 8.65 с vs 11.71 с (18 vs 19 токенов), streaming 4.96 с vs
  12.25 с (14 vs 16 чанков); baseline helper не создаёт. R1145 live:
  профиль с `operatorLoad.mtp=true` применён через profile/apply — worker
  перезагрузил модель, helper инициализирован, inference вернул `Jupiter`.
  После теста worker возвращён на r1134, gate выключен. Артефакты:
  `dist/qwen38-mtp/qwen38-mtp.json`, `dist/qwen38-mtp/qwen38-baseline.json`,
  `dist/qwen38-mtp/qwen38-profile-apply.json`.
- [ ] B3. Streaming/cancel/tool-call/usage/память/fit/метрики acceptance.
  R1143: helper поддерживает streaming callback/abort/antiprompts/grammar/
  logit_bias; C-мост вызывает его для одного sequence и на CPU-стенде прошёл
  nonstream + stream + повторный stream. Live Qwen3.8 через balancer:
  nonstream 200 (18 completion tokens) и streaming 200 (14 data-чанков);
  usage отдан. Live tool-call: `get_weather({"city":"Paris"})`,
  finish=`tool_calls`. MTP on/off на одном профиле: nonstream 8.65 с /
  11.71 с (18/19 токенов), streaming 4.96 с / 12.25 с (14/16 чанков);
  MTP-off не создаёт helper. Reasoning budget и `seq_id>0` — fallback на
  обычный путь; MTP-load с `n_parallel>1` отклоняется. Live R1147: запрос с
  `reasoning_budget=0` при включённых размышлениях прошёл обычным путём —
  content `Jupiter`, forced reasoning message, usage; helper при этом был
  инициализирован. R1153: Qwen4 tool-call на 16k — `get_weather(Paris)`;
  cancel через curl max-time завершился `ActiveGenerations: cancelled by ID`,
  после чего повторный запрос дал `Jupiter`. Оператор решил: нужна
  поддержка параллельных слотов MTP (сейчас `n_parallel>1` отклоняется),
  draft-память измерить и добавить резерв в fit, в UI добавить
  helper-status и acceptance. R1154: helper ведёт атомарные
  requests/drafted/accepted/generated; `/api/models` отдаёт `mtp_stats`, UI
  показывает helper/acceptance. R1155: `ApplyOperatorMemoryBudgetR1115`
  резервирует 256 MiB VRAM + 256 MiB RAM для draft-контекста при
  `operatorLoad.mtp=true` (по allocation-логам Qwen4; тест R1155).
  R1163: live Qwen3.8 на worker r1162: stats до запроса нулевые,
  после `requests=1/drafted=3/accepted=3/generated=2`; ответ `Jupiter`.
  Остаются параллельные слоты.
- [x] B4. Unit/synthetic тесты; Qwen4 live — после файла и памяти; Nemotron
  всегда `mtp.unsupported`.
  R1143: CPU-проба и live-прогон Qwen3.8-9B через worker/balancer пройдены
  (см. B1/B2). R1152: Qwen4 live пройден в local-only и RPC-раскладке;
  Qwen4 имеет nextn=1, Nemotron — nextn=0 (MTP только capability-based).
  Qwen4 tool-call/cancel всё ещё проверяются в B3.
- [x] B5. UI: показывать MTP только при layer capability; статус helper;
  запрошено/факт. R1143: capability `mtp` теперь true только при layer +
  enableMTP; UI-поле уже gated по mtpModel; live-факты
  (`operator_load_applied.mtp`, `mtpFeature`) видны через API. R1154:
  `/api/models.mtp_stats` (active/requests/drafted/accepted/generated) и
  строка helper/acceptance в operator facts; WebUI-тест R1154. Live-проверка
  после пересборки образа ещё нужна.

### Решения оператора R1153

- MTP разрешён любой модели с фактическим `nextn>0`; Qwen3.8-9B остаётся
  MTP-кандидатом, отдельного запрета нет.
- Для MTP нужна поддержка параллельных слотов: текущий MVP с
  `n_parallel>1` не закрывает требование; это отдельная доработка
  BatchedScheduler/helper.
- Память draft-контекста измерить и добавить резерв в fit; предупреждения
  недостаточно.
- Qwen4 MoE cache + nCpuMoe: тестировать; локальный прогон с
  `moeCacheMib=2048,nCpuMoe=10` отклонён по памяти, RPC-прогон загрузился,
  но llama отключил cache (`no layer has all experts in CPU`). R1156:
  advisor предупреждает, что cache требует GPU-слой с полностью CPU-экспертами
  и `nCpuMoe` должен покрывать такие слои (часто все). R1160: RPC-прогон с
  максимальным `nCpuMoe=41` и `moeCacheMib=2048` загрузился (858 с):
  CPU=28 + CUDA0=8 + RPC0=6, MTP helper активен, cache активен:
  CUDA0 1106.16 MiB / RPC0 939.15 MiB; hit rate ubatch<=8 — 80.16%,
  ubatch>8 — 24.91%; cancel max-time и повторный `Jupiter` прошли.
- Контекст: 16k для tool-call, 4k для обычных проверок; 131k/1M сейчас не
  являются блокером.
- Второго хоста с 2/3 A10 для закрытия Qwen4 достаточно local+RPC.
- RPC: build/proto gate остаётся; per-feature negotiation не вводится.
- UI: добавить helper-status и acceptance.
- Модели для регрессии пока не возвращать; Qwen4 должен закрыться первым.

### MTP и многомерные параллельные слоты (R1157)

Сейчас MTP с `slotPlan`/многомерными параллельными слотами **не поддерживается**:

- MTP MVP работает только для одного sequence; `n_parallel>1` отклоняется
  на загрузке (`bridge_load_model`).
- Многомерный `slotPlan` (несколько классов с разными окнами) требует
  `enableBatchedParallel=true` и `n_parallel>=2`; MTP-путь в `BatchedScheduler`
  не интегрирован.
- `bridge_mtp_generate` очищает память целиком (`llama_memory_clear`), использует
  только `seq_id=0`, один `common_prompt_checkpoint` и один MTP-helper; при
  нескольких активных слотах это повредило бы чужие KV/verify-состояния.
- `n_outputs_max_per_seq`, draft-контекст и память считаются для одного
  sequence; для N слотов нужны отдельные per-seq draft/verify-состояния,
  per-seq checkpoints/rollback, корректные лимиты классов `slotPlan`,
  изоляция cancel и резерв draft-памяти на каждый слот.

Поэтому R1157 вводит fail-closed: загрузка с `operatorLoad.mtp=true` и
заданным `slotPlan` отклоняется явной ошибкой, а не управляет слотами
нестабильно. Реальное включение требует отдельной фазы: параллельный MTP
(per-seq speculative state в BatchedScheduler) + проверка на разных классах
слотов; до этого MTP разрешён только с `n_parallel=1` и без `slotPlan`.

Фазовая архитектура (не реализовано; R1157/R1158 держат fail-closed):

1. **P0 — тестовая матрица.** Загрузка `n_parallel=2` без slotPlan и с
   slotPlan из двух классов (например 8k+24k), два одновременных MTP-слота,
   cancel одного слота, EOG одного слота, reasoning-fallback второго,
   N=1/N=2/N=4, память draft на слот. Каждый тест должен фиксировать
   отсутствие порчи KV второго слота.
2. **P1 — per-seq helper state.** `common_speculative` уже принимает `n_seq`;
   helper'у нужны per-seq draft params, sampler/checkpoint/rollback и
   `llama_memory_seq_rm` только своего `seq_id`; нельзя делать общий
   `llama_memory_clear`. Draft-контекст создаётся с `n_seq_max=N`,
   target-контекст — с `n_seq_max=N` и достаточными
   `n_outputs_max/n_outputs_max_per_seq/n_rs_seq`.
3. **P2 — batched draft/verify API.** C-мост должен уметь отдать logits
   verify-батча для нескольких sequence и принять/откатить draft per-seq;
   текущий `bridge_batched_decode` выдаёт один logits на sequence и для
   verify недостаточен. `BatchedScheduler` (streaming) и nonstream-путь
   должны использовать один и тот же MTP-планировщик, иначе «parallel»
   останется только для streaming.
4. **P3 — slotPlan.** Per-seq KV/окно ограничивается классом слота;
   `NCtxOverride`/`SlotCap` и draft-длина проверяются до verify; при
   нехватке окна — fallback на обычный decode этого слота, не на весь
   процесс. `n_parallel` и `slotPlan` не должны silently менять окно.
5. **P4 — память и наблюдаемость.** Резерв R1155 (256 MiB) — базовый на
   один MTP-контекст; для N слотов нужен `N × draft` резерв (или
   фактическое per-seq измерение), плюс acceptance counters per helper/slot.
   UI показывает `mtp_stats` и причину fallback.
6. **P5 — снятие fail-closed.** Только после зелёных P0–P4 и live-прогона
   с двумя разными классами окон; до этого MTP+slotPlan и MTP+n_parallel>1
   остаются явными ошибками.

Альтернатива «N независимых single-seq helper-контекстов» отвергается как
основной путь: она дублирует KV/compute и плохо ложится на общий
`BatchedScheduler`; при N=2 и Qwen4 35B это ухудшает память и не решает
per-seq class limits.

### P3 live: первый параллельный путь (R1178)

R1177/R1178: `CPPWORKER_ENABLE_MTP_PARALLEL=1` (default off) создаёт helper
`n_seq=n_parallel` и MTP-путь в BatchedScheduler. Live Qwen3.8 на r1177,
два одновременных streaming-запроса, `parallel=2`, `temperature=0`:

- `requests=2, drafted=18, accepted=12, generated=19`;
- оба потока завершились `stop` (`Jupiter` и предложение про море);
- исправлены две реальные ошибки: draft-контекст не восстанавливался после
  draft, и Qwen3.8 использует RS (`n_rs_seq>0`), для которого нужен
  checkpoint, а не только FULL/seq_rm.

R1179: nonstream также переведён на `BatchedScheduler`; live Qwen3.8 r1179,
два одновременных nonstream-запроса дали тот же результат
(`requests=2, drafted=18, accepted=12, generated=19`, оба `stop`).

R1182: MTP + slotPlan проверен live на Qwen3.8 r1182: классы
`small=1024`/`large=3072` с `allow_spill` на small, два одновременных
streaming-запроса получили seq 0/1, `requests=2, drafted=18, accepted=12,
generated=19`, оба `stop`. Исправлен reset draft/spec state при повторном
использовании seq_id.

R1183: Qwen4-35B-A3B local (RPC disabled), `parallel=2`, MTP: `requests=2,
drafted=39, accepted=3, generated=17`, оба ответа `stop`. RPC + parallel MTP
для Qwen4 ещё требует отдельного прогона.

Попытка Qwen4 RPC + parallel MTP (2026-12-27) не дала результата: load
request завершился `timed out`, а worker r1134 при старте получил
`context deadline exceeded` при версионной пробе донора
`192.168.13.34:50052`. Донор в этот момент не отвечал; это не подтверждает
и не опровергает RPC+parallel MTP — нужен доступный донор.

Повтор на r1184 при доноре, отвечающем HTTP 200: worker не записал даже
`loading model`; balancer-прокси `/api/models/load` получил
`Post ... context canceled` через 120 с, после чего прогресс-запросы
получали 404. Это отдельный незакрытый путь загрузки Qwen4 RPC+parallel
(не MTP-тик и не slotPlan). Для восстановления стенда rpc временно выключен,
worker r1134 healthy.

Прямая загрузка Qwen4 на worker (в обход balancer-прокси) с RPC+parallel+MTP
завершилась `loaded` за ~450 с, но фактическая раскладка —
`CPU=35(0-34) CUDA0=7(35-41)`, `remote_layers=0`, `rpc_servers_requested=[]`.
То есть модель поднялась локально, несмотря на `plan_source: rpc`; RPC-донор
в раскладку не вошёл. RPC+parallel MTP для Qwen4 остаётся неподтверждённым:
нужен реально участвующий донор, а не только отвечающий HTTP.

R1184: длинный запрос (2522 токена) в `large=3072` ранее падал на позиции
2048 (`failed to find a memory slot`): llama.cpp ограничивает `n_ctx_seq`
дробью `n_ctx / n_seq_max`. Теперь slotPlan выделяет
`PAD(maxSlotCtx) * slots` (в live-тесте actual `total_ctx=6144`, plan
`total_ctx=4096`) и `ContextPerSeq=PAD(maxSlotCtx)`. Live r1184: long + short
одновременно на seq 0/1, `requests=2, drafted=9, accepted=3, generated=7`,
оба `stop`.

R1185: Qwen3.8 r1184, `parallel=4`, четыре одновременных streaming-запроса:
`requests=4, drafted=27, accepted=9, generated=21`, все ответы `stop`.
Артефакт `dist/qwen38-mtp/qwen38-mtp-n4.json`.

R1186: cancel одного из четырёх MTP-слотов (seq 1 через 0.5 с): остальные три
дошли до `stop`, ошибок MTP/декода нет, все сессии штатно unregistered.
Артефакт `dist/qwen38-mtp/qwen38-mtp-n4-cancel.json`.

R1187: dense regression Qwen3-4B на r1184: `operatorLoad.mtp=true` даёт
400 `model has no MTP layer (nextn_predict_layers=0)`; обычная загрузка и
inference (`Jupiter`) работают. Старый r1134 этот MTP-запрос принимал, т.е.
production baseline после закрытия нужно поднимать на r1184.

R1188: Qwen4 slotPlan подтверждён local: direct load с классами
`small=1024`/`large=3072`, actual `contextSize=6144`, MTP gate on; длинный
(2522 токена) + короткий запрос одновременно дали
`requests=2, drafted=39, accepted=6, generated=21`, оба `stop`.

R1189: параллельный MTP включён по умолчанию для MTP-моделей; явный
`CPPWORKER_ENABLE_MTP_PARALLEL=0` возвращает fail-closed. Это соответствует
решению оператора «параллельные слоты обязательны» и убирает per-feature
negotiation. Live r1189 без env: `gate_env_absent`, Qwen3.8 `parallel=4`,
`requests=4, drafted=24, accepted=12, generated=21`, все `stop`.

R1190: Qwen4 RPC + parallel MTP подтверждён при активном доноре: загрузка
через balancer, `plan_source=rpc`, фактическая раскладка
`CPU=26 CUDA0=9 RPC0=7`; два одновременных streaming-запроса дали
`requests=2, drafted=21, accepted=6, generated=14`, оба `stop`.

R1191: Qwen4 RPC + slotPlan + long prompt: `plan_source=rpc`, layout
`CPU=26 CUDA0=9 RPC0=7`, slotPlan actual `total_ctx=6144` (plan 4096);
длинный (2522) + короткий: `requests=2, drafted=30, accepted=3,
generated=12`, оба `stop`. Artifact
`dist/qwen38-mtp/qwen4-mtp-slotplan-rpc-long.json`.

R1192: Qwen3.8, gate default, `parallel=2`, `enableReasoning=true`, одна
сессия с `reasoning_budget=0`, вторая с `-1`: обе вернули content и
reasoning_content, обе `stop`; budget-0 сессия сначала прошла MTP, затем
R783-retry с thinking disabled дал видимый ответ (stats requests=3 на две
сессии). Это fallback уровня handler; бюджет внутри BatchedScheduler MTP не
принуждается (в single-seq R1147 MTP пропускался). Артефакт
`dist/qwen38-mtp/qwen38-mtp-reasoning-parallel.json`.

R1193: MTP-fallback для reasoning-бюджета: при active reasoning-сессии
BatchedScheduler блокирует MTP на весь батч до его завершения; live r1193
Qwen3.8 `parallel=2`, slot0 `reasoning_budget=0`, slot1 `-1` — оба вернули
content+reasoning, оба `stop`, MTP stats остались нулевыми (MTP обойдён).
R783 handler-retry всё ещё отвечает за сам reasoning-бюджет; внутри обычного
batched-decoder бюджет не принуждается.

R1194: полный совместный Qwen4-прогон: RPC + `parallel=2` MTP + slotPlan
`1024/3072` + MoE cache `2048 MiB` + `nCpuMoe=41`. Раскладка
`CUDA0=23 RPC0=19`, CPU-слоёв 0; оба запроса `stop`;
`requests=2, drafted=30, accepted=3, generated=16`. Артефакт
`dist/qwen38-mtp/qwen4-mtp-slotplan-moe-rpc.json`.

R1195: live draft-memory на N=4 (Qwen3.8, ctx 4096, gpuLayers 20):
MTP off -> on дал +187 MiB GPU и +91 MiB RSS на весь батч (~47/23 MiB на
слот); резерв 256 MiB/slot остаётся консервативным. Замер включает
дополнительный target/spec KV, не только helper. Артефакт
`dist/qwen38-mtp/qwen38-mtp-draft-memory-n4.json`.

Ограничения: MTP-тик запускается, когда все активные сессии прошли
prefill/begin; balancer-прокси загрузки с активным донором проходит.

### P3 handoff (R1176)

Готовые кирпичи (не включены в продукт; fail-closed сохранён):

- `bridge_mtp_create_nseq` + per-seq `begin/process/draft/accept/checkpoint`
  в `c/bridge/csrc/mtp_helper.cpp`;
- `bridge_batched_decode_all` / Go `BatchedDecodeAll` — logits для всех
  verify-позиций;
- `ModelHandle.MTPSeq*` обёртки;
- `PlanMTPVerifyR1174` и `PlanMTPReplayR1175` с unit-тестами;
- R1166: резерв draft-памяти масштабируется на число слотов.

Ещё не подключено к `BatchedScheduler`:

1. Разрешить `bridge_load_model` для MTP + `n_parallel>1`, создать helper
   с `n_seq=n_parallel`, включить BatchedScheduler; проверить, что
   legacy-путь при этом не вызывается.
2. В `registerSession` делать `MTPSeqBegin(prompt)`; после каждого prefill
   decode — `MTPSeqProcessBatch` для тех же токенов.
3. В generation tick: `MTPSeqDraft` → собрать `[NextToken]+drafts` →
   `BatchedDecodeAll` → `MTPSeqProcessBatch` → sample по logits →
   `PlanMTPVerifyR1174` → `MTPSeqCheckpointSave` до verify и restore/replay
   через `PlanMTPReplayR1175` и `MTPSeqCheckpointRestore*` → `MTPSeqAccept`.
4. Per-seq sampler: BatchedScheduler сейчас использует общий
   `sampleFromLogits`; нужно хранить seed/цепочку на sequence, иначе
   temperature>0 acceptance некорректен.
5. `tick` с mixed prefill/generation: MTP только когда все активные
   sequence уже в generation, иначе обычный decode; отдельно проверить
   EOG/stop/max_tokens для каждого слота.
6. Nonstream-путь не использует BatchedScheduler — нужен отдельный
   `GenerateWithContext` MTP-путь или перевод его на общий планировщик.
7. Снять fail-closed только после live-тестов: Qwen3.8/MTP N=2, Qwen4/MTP
   N=2, partial acceptance, cancel одного слота, разные окна slotPlan.

Тестовая матрица P0 из R1162 остаётся обязательной; без неё параллельный
MTP не включать.

### Qwen4 live checklist (понедельник, второй хост)

- Образ с R1143 (bridge+helper) на втором хосте; архитектура GPU должна входить
  в образ (локально проверен sm_86; для другой карты — пересобрать).
- Включить `enableMTP=true`; `CPPWORKER_N_PARALLEL=1`; загрузить Qwen4 с
  `operatorLoad.mtp=true` и `gpuLayers` по бюджету второго хоста.
  MoE-поля включать только при необходимости (иначе шумят в сравнении).
- Зафиксировать: load time, `operator_load_applied.mtp`, `load_capabilities`
  (`mtpModel/mtpFeature/mtp`), наличие `[bridge] MTP helper initialized` в логе,
  раскладку CPU/CUDA/RPC и `reasoning_budget=-1` в запросе.
- Проверить nonstream, streaming, повторный запрос и tool-call; сравнить
  latency/usage с MTP=false (baseline) на коротком промпте.
- Отдельно проверить отказ `mtp=true` для Nemotron/dense (capability false);
  Qwen4-файл/память — вне этой проверки.
- Fit пока не учитывает draft-контекст MTP; при OOM/нехватке памяти снизить
  `gpuLayers`, добавить RPC/память и записать факт, не маскировать fallback'ом.
- Результат и логи — в отдельный артефакт (по аналогии с
  `dist/qwen38-mtp/qwen38-mtp.json`).
- Локальный пакет для второго хоста:
  `dist/second-stand-r1143` (образы r1143, checksums, transfer-manifest,
  README-transfer.ru.md с этим чек-листом). Второй хост не изменялся.
- Live negative R1143: Qwen3-4B (`nextn=0`) с `enableMTP=true` и
  `operatorLoad.mtp=true` отклонён worker'ом:
  `operatorLoad: model has no MTP layer (nextn_predict_layers=0)`;
  MTP-helper не создавался. После проверки worker возвращён на r1134.
- Qwen4 live — понедельник, второй хост; отдельный прогон после появления
  файла/памяти.

**Нативный C++ cppworker:**

- [x] N1. Заморозить API/поля/инварианты (см. контракт выше и приложение A).
- [ ] N2. R1119 runtime + R1118 adapter/engine; Go worker остаётся fallback.
- [ ] N3. Parity-тесты MoE/MTP/RPC/streaming/tool calls; MSVC+CUDA/Vulkan.
- [ ] N4. R1116 installer/offline; затем canary/cutover отдельной сессией.

## Приложение A. Handoff для нативного C++ cppworker

Этот раздел — краткая карта того, что обязана воспроизвести отдельная
сессия R1118/R1119, чтобы порт не менял семантику MoE/MTP/RPC.

### A.1. Публичные поля и trust boundary

| Где | Поле | Смысл |
|---|---|---|
| `operatorLoad` (профиль/админ load) | `moeCacheMib`, `moeCacheCpuShare`, `nCpuMoe`, `mtp` | только оператор; inference-клиент не задаёт |
| Config/API/WebUI | `enableMoECache`, `enableNCPUMoe`, `enableMTP`, `operatorLoadShadow`, `CPPWORKER_ENABLE_MTP_PARALLEL` | feature gates; MoE/MTP default off; parallel MTP default on with explicit opt-out |
| `/api/models/files` capabilities | `moe`, `mtpModel`, `expertCount`, `expertUsedCount`, `nextnPredictLayers` | по реальному GGUF; ленивый header обязан резолвиться до capability (R1136) |
| `/api/models` | `operator_load`, `operator_load_planned`, `operator_load_applied`, `load_capabilities`, `expert_count`, `nextn_predict_layers`, `mtp_stats` | запрос / план / факт, не подменять одно другим; stats helper/acceptance |
| `/api/v1/cppworker/operator-load/advice` | `recommendedOperatorLoad`, `recommendedLoadMode`, `rpcRecommended`, budget/warnings | рекомендация оператору; не автоприменение |
| `/api/v1/cppworker/capacity/plan` | `rpc_servers`, `rpc_excluded`, `rpc_ready` | RPC build/proto gate отдельно от MoE/MTP; без per-feature negotiation |
| bridge ModelConfig | `moe_cache_size`, `moe_cache_cpu_share`, `load_mode`, `override_tensor_*`, `load_mtp`, `mtp_max_draft` | реальный путь в llama.cpp; `nCpuMoe` компилируется в tensor overrides |

Инварианты:

- неизвестная capability — отказ, не молчаливый no-op;
- MTP допускается только при `nextn_predict_layers > 0` (Qwen4; локальная
  Qwen3.8-9B тоже имеет nextn=1); Nemotron и dense получают
  `mtp.unsupported`, MTP-поле скрыто;
- `loadMode=none` рекомендуется при CPU-экспертах (измерено Q2/Q4); это
  operator-настройка, не авто-принуждение;
- R1144: host-эксперты `nCpuMoe` учитываются в fit как CPU-only
  (`memfit.ModelSpec.HostExperts`), не как кандидаты на GPU/RPC; нативный
  порт обязан сохранить это распределение и не объявлять exact_fit при
  наличии host-экспертов;
- если `operatorLoad` задан, adaptive legacy `overrideTensors` не
  подмешиваются (R1140);
- RPC build/proto проверяются version gate; donor того же build, `rpcProto`
  совпадает; `rpc_excluded` показывает причину.

### A.2. Пути загрузки и приоритет

Ручной apply, pinned-профиль, autoload, reload по n_ctx, AutoTune, RPC
fallback и прямой load обязаны использовать один canonical merge:
явные операторские поля запроса > профиль модели / pinned > default-профиль >
env воркера. `operatorLoad` не входит в `LlamaAdvanced` и не извлекается из
inference-тела.

### A.3. MTP-контракт (актуально на 2026-12-27)

R1142/R1143: helper реализован в `c/bridge/csrc/mtp_helper.cpp`
(`bridge_mtp_create`/`bridge_mtp_generate`). Это C++-логика; нативный воркер
должен перенести её как прямую engine-операцию, а не вызывать C ABI-мост.
Ключевые инварианты:

- target-контекст имеет `n_outputs_max`/`n_outputs_max_per_seq`, `n_rs_seq`;
  draft/MTP-контекст создаётся с `ctx_type=MTP` против target model;
  `ctx_type=MTP` на целевом контексте запрещён;
- verification/accept/rollback — per-sequence: checkpoints для hybrid/RS,
  `seq_rm`, восстановление draft-состояния; нельзя делать общий
  `llama_memory_clear` при нескольких активных слотах;
- R1167–R1184: per-seq MTP foundation, batched verify logits, per-seq
  sampler/seed, nonstream через BatchedScheduler, MTP+slotPlan и
  `ContextPerSeq=PAD(maxSlotCtx) * slots` (R1184); один MTP-тик только когда
  все активные sequence прошли prefill/begin;
- R1189: parallel MTP включён по умолчанию для моделей с `nextn>0`; явный
  `CPPWORKER_ENABLE_MTP_PARALLEL=0` возвращает fail-closed. Гейт не относится
  к моделям без MTP; `mtp=true` на dense/Nemotron — явный отказ;
- R1193: при активной reasoning-budget сессии MTP-тик блокируется на весь
  батч, обычный batched decode обрабатывает сессию; MTP возобновляется после
  drain. R783 handler-retry остаётся частью visible-answer fallback;
- память: R1155 резерв 256 MiB VRAM + 256 MiB RAM на слот; R1166 масштабирует
  его на effective slots; R1195 измерил ~47 MiB GPU + 23 MiB RSS на слот
  (консервативный резерв сохраняется). `mtp_stats` обнажает
  active/requests/drafted/accepted/generated;
- live: Qwen3.8 CPU/worker/balancer R1143/R1152; Qwen4 local/RPC R1152;
  N=2/N=4, cancel, reasoning-budget, slotPlan — R1178/R1184/R1185/R1186/
  R1192/R1193; полный Qwen4-комбо RPC + parallel MTP + slotPlan + MoE cache
  + nCpuMoe=41 — R1194. При отсутствии MTP-слоя capability `mtp=false`.

### A.4. Что переносить после MoE/MTP

Поля/пути выше заморожены; live-матрица MoE/MTP в основном закрыта (остаются
отдельные регрессии/наблюдаемость). Go worker остаётся fallback и reference
для conformance-тестов; R1119 runtime, R1118 adapter/engine и R1116
installer/offline — следующие шаги. Strata — отдельная ветка, не часть этого
контракта. Сверка с последними изменениями Go-воркера (R1124, R1123,
R1196–R1217) и актуальные native parity-требования — R1118 §0.1; native
реализация не должна переносить в воркер balancer-owned exclusion или
model-specific env.
### A.5. Backend exclusion и model protocol (2026-12-27)

- **Backend exclusion (R1196–R1217)** — контракт балансера
  (`observed`/`eligible`/`reserved`, `LB_BACKEND_DISABLED_SCOPE=selection` как
  rollback). Воркер не владеет флагом `disabled` и не должен сам фильтровать
  доноров/модели: он обязан честно отдавать роль, `rpc_server`,
  `rpc_servers`/`rpc_excluded`, capacity/plan и identity, а выбор и
  дренаж выполняет балансер.
- **R1124/R1126** — data-driven фильтр `<SPECIAL_n>` по реальному словарю и
  активному шаблону; `/api/v1/cppworker/rpc-server/log` с summary
  busy/idle/unavailable/down; профиль/reasoning-default вместо
  model-specific env; единый структурный chat parser с legacy-fallback;
  R840/глобальный chat-template override не возвращается.
- **R1123/R1124** — worker usage/counts должны доходить до call-ledger
  балансера; generic `/api/chat` context optimizer включается на стороне
  балансера и не переносится в core как Cline-эвристика.
- Отчёт: `dist/cascade3-moe-matrix/README.md`.
