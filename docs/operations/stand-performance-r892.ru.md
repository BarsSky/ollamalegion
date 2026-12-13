# R892 — скорость стенда: план, замеры, решения

Статус: **завершено** (2026-12-13). Это документ сопровождения: вопросы,
замеры и принятые решения, чтобы не потерять контекст между итерациями.

## Цель

Понять, что именно ограничивает скорость Cline-шага на стенде
(`Ternary-Bonsai-2.5-27B-Q2_0`, RTX 3070 8 ГБ + RPC-донор), и довести
оптимизацию до измеримого результата:

- отдельно prefill;
- отдельно generation;
- отдельно RPC/размещение;
- отдельно idle-load и клиентский compaction.

## Исходные жалобы и вопросы

1. Cline-шаг идёт минуты при небольшом видимом ответе.
2. `tokenLatencyMs` показывает ~1.4 с/токен — но это суммарное время запроса,
   делённое на выходные токены, то есть в основном prefill.
3. Контекст часто 27k при 32k окна; Cline compaction срабатывает около 30k.
4. Модель 65/65: 36 слоёв на `CUDA0`, 29 на RPC-доноре; GPU util 0–25%.
5. После idle-паузы первый запрос получает `load_duration` ~70 с.
6. Нужно понять, где Cline-специфичные эффекты (compaction skipped, счётчик
   контекста), а где реальная скорость модели.

## Текущие измерения (до оптимизации)

| Показатель | Значение | Источник |
|---|---|---|
| Раскладка | 65/65: CUDA0=36, RPC0=29, CPU=0 | `/api/info` |
| VRAM | 6.7 / 8.2 ГБ | `/api/gpu`, nvidia-smi |
| GPU util | 0–25% на замерах | nvidia-smi |
| CPU worker | ~30% | docker stats |
| Генерация, тёплый короткий тест | 8.36 ток/с | `/api/chat` response |
| Prompt eval 21 токен | 11.1 с | `/api/chat` response |
| Cline-запрос | 27 362 prompt / 84 output / 336 389 мс | trace + summary |
| Средняя длительность | 127 869 мс/запрос | `/api/info` |
| `tokenLatencyMs` | 1 379 мс | `/api/info` (включает prefill) |
| Idle reload | `load_duration` 70 982 мс | `/api/chat` response |

### E0. Граница окна и оценка токенов (новое, важно)

Balancer уже считает prompt точным токенизатором (R473), а Cline — своей
оценкой. 2026-12-12 в `req706b011c`:

```text
Cline estimate:      ~62 993
exact prompt:         32 404
client window:        32 768
required + output:    33 024
result:               413 client_context_window_exceeded
```

То есть Cline оценивал prompt почти в 2 раза больше точного, но в тот момент
prompt всё равно был у предела: `32 404 + 512 + 64 > 32 768`. Балансер
отказал до prefill. После этого история уменьшилась до 14–16k.

Это не «медленная генерация», но прямой источник compaction/skipped/413.
Вывод: решения о контексте надо принимать по точному числу балансера,
а не по счётчику Cline.

## Гипотезы в порядке приоритета

1. **Prefill контекста** — главный вклад: 27k токенов при малом output.
2. **Нет prefix reuse** на гибридной qwen35 — каждый ход полный prefill.
3. **RPC-плечо** (29 слоёв) ограничивает generation; GPU недогружен.
4. **Контекст у предела** (83%) увеличивает и latency, и риск compaction.
5. **Idle unload** добавляет десятки секунд к первому запросу.
6. **Клиентский compaction/учёт Cline** путает счётчики, но не является
   причиной медленной генерации сам по себе.

## Эксперименты

### E1. Тайминги в трассе (код готов, ждёт выкладки)

В R889 `response/summary` добавлены:

```text
prompt_eval_count, prompt_eval_ms
eval_count, eval_ms
load_ms, total_ms
generation_tps, prefill_share_pct
```

Реализация: `traceTimingFieldsR892` в `turn_trace_r889.go`, вызов из
`handlers_chat_stream_generation.go`. Тест:
`TestR892_TimingSplitFields`.

Без этого нельзя отличить prefill от generation. Критерий: для каждого
`/api/chat` в `response/summary` есть все поля. Образ `gpu-r893-local` выкачен,
модель загружена 65/65; проверены оба пути (tools и non-tools). Живая проверка
tools-запроса (echo):

```text
prompt_eval_count=282  prompt_eval_ms=17 927
eval_count=24          eval_ms=5 283
generation_tps=4.54   load_ms=0
prefill_share_pct=77
```

`response/summary` содержит все поля; E1 выполнен на tools-пути.

### E2. Матрица prompt × output (скрипт готов)

`scripts/perf_stand_r892.ps1` — прямой `/api/chat`, сохраняет
`prompt_eval_count/ms`, `eval_count/ms`, `load_ms`, `tokens_per_second` в
`artifacts/perf-r892/matrix-*.json`.

Короткий прогон:

```powershell
pwsh -File scripts/perf_stand_r892.ps1 -Prompts 64,2048,8192 -Outputs 1,64
```

Полная матрица (долго):

```text
prompt: 64, 2048, 8192, 16384, 24576
output: 1, 64, 256
temperature: 0
```

Критерий: таблица prefill tok/s и generation tok/s по размерам.

Живые замеры на `r892-local`, 65/65:

```text
prompt  prefill_ms  prefill_tok/s  output  generation
    66      12 332        5.4          1     —
 1 592      27 372       58.2          1     —
 1 592      14 141      112.6         64     (ответ короткий)
 6 319      75 294       83.9          1     —
12 620     141 865       88.9          1     —
18 922     229 984       82.3          1     —
  282      17 927       15.7         24     4.54 ток/с
   30      12 061        2.5*        77     4.93 ток/с
```

`*` для 30 токенов доминирует фиксированный overhead ~12 с, не throughput.
Чистая генерация на 77 токенах — **4.93 ток/с**; на коротком 4-токенном тесте
было 8.36, то есть короткие замеры завышают.

Вывод: при 27k prompt prefill ≈ 5.5 минуты; output 84 токена ≈ 17 с. Prefill —
главная составляющая, generation — вторая.

### E3. RPC vs локальные слои (первые данные)

Сравнить раскладки на одном промпте:

- 36 local + 29 RPC (текущая);
- больше local / меньше RPC, если позволяет VRAM;
- donor off + CPU;
- donor off + только GPU.

Первые данные из `/api/v1/backends` (2026-12-12):

```text
main worker link:   4455 Mbps
donor RPC link:       50 Mbps   ← измерено lb-rpc-link-probe
main GPU:              9% util, memBusy 12%, 1178 MB free
donor GPU:             0% util, 4822/8151 MB used
rpc layers:           29 (donor), 36 local
active requests:       1
```

`scripts/perf_rpc_link_r892.ps1` (8 МиБ с `/api/rpc-link-probe`):

```text
host PowerShell → donor:        396 Mbps
balancer container → donor:      56 Mbps
cppworker container → donor:     75 Mbps
host-network container → donor:  53 Mbps
```

Проверка через временный TCP-proxy и прямой HTTP на Windows-хосте:

```text
host → proxy → donor:                       404 Mbps
container → host.docker.internal:15092 → donor: 64 Mbps
host local HTTP (8 MiB):                    588–601 Mbps
cppworker container → host local HTTP:       44–58 Mbps
```

То есть ограничение не в LAN и не в donor, а в **пути контейнер ↔ Windows-host
(Docker/WSL2)**: даже host-network контейнер, host-proxy и прямой HTTP с хоста
дают ~50–64 Mbps. Это и есть потолок RPC-плеча.
Именно этим путём идёт RPC раскладки: 29 слоёв на доноре, GPU обоих узлов
простаивает (9% / 0%). Прокси проблему не решает; уменьшать число RPC-слоёв
или выносить RPC-клиент из контейнера.

Это сильный кандидат на узкое место generation; контекст/prefill остаётся
отдельным узким местом для длинного prompt. Проверка host-network не помогла:
контейнер всё равно в Linux-VM, а не в сети Windows.

Критерий: понять, является ли RPC каналом, а не GPU, узким местом.

Практический тест раскладки (после выкладки E1, на idle):

```text
POST /api/models/load-with-params
{"name":"Ternary-Bonsai-2.5-27B-Q2_0",
 "gpuLayers":-1,"contextSize":32768,
 "tensorSplit":[0.65,0.35]}
```

Ожидаем ~42 локальных / 23 RPC вместо 36/29; проверить
`device_layers_exact`, VRAM (не должно быть OOM) и короткий prompt. Затем
вернуть `[0.542,0.458]`. Если 42/23 влезает — сравнить generation/prefill.

**Проверка 2026-12-13:** прямой `/api/models/load-with-params` с
`gpuLayers=65` и `-2` + `tensorSplit` всё равно дал **21 GPU-слой**
(CUDA 12–14, RPC 7–9, CPU 44): memfit этого обработчика видит только локальную
VRAM. Полные 65/65 получаются только через balancer `operation=load`
(`gpuLayers=-2`, auto memfit с RPC).

Через `/api/models/load` с `tensorSplit:[0.65,0.35]` удалось получить
**43 CUDA / 22 RPC** (65/65, VRAM 87%):

```text
6 333 prompt: prefill 59.7 s  (было 75.3 s на 36/29) — лучше
18 936 prompt: prefill 234.7 s (было 230.0 s) — хуже
generation 77→74 tok: 4.41 tok/s (было 4.93) — хуже
```

Улучшение нестабильно, VRAM-запас 1.05 ГБ; раскладка возвращена к 36/29.
Вывод: простое перекладывание слоёв не даёт устойчивого выигрыша; нужен
либо более быстрый путь контейнер→донор, либо сокращение prompt.

### E4. Prefix reuse (скрипт готов)

`scripts/perf_prefix_r892.ps1` отправляет один и тот же prompt несколько раз
и сравнивает `prompt_eval_duration` (на текущем образе эти поля уже есть в
`/api/chat`).

```powershell
pwsh -File scripts/perf_prefix_r892.ps1 -PrefixTokens 8192 -Runs 3
```

- одинаковый префикс дважды;
- `CPPWORKER_PREFIX_STATE=1` и без;
- `prefix cache: reused ...` в логах.

Критерий: hit/miss и разница prefill между ходами.

Живой результат (8 212 токенов, один и тот же prompt 3 раза):

```text
run 1: prefill 95 529 ms
run 2: prefill 65 013 ms
run 3: prefill 66 729 ms
```

Второй/третий быстрее на ~31%, но prefill не исчезает: это **частичный**
прогрев/кэш, а не полноценный prefix reuse. Для 27k всё равно остаются минуты.

### E5. Idle unload

Текущая настройка: `CPPWORKER_IDLE_UNLOAD_MINUTES=10`. После паузы уже
наблюдался `load_duration=70 982 мс` на коротком запросе; это чистый штраф
для интерактивной сессии.

- `keep_alive` / `idleUnloadMinutes`;
- первый запрос после паузы vs сразу после предыдущего;
- `load_duration`.

Действие: в `deployments/.env` выставлено
`CPPWORKER_IDLE_UNLOAD_MINUTES=120` (было 10).

**Проверка 2026-12-13:** после ~11 минут простоя модель осталась `loaded`,
короткий запрос дал `load_duration=11 058 805 ns` (~11 мс) против прежних
`70 982 мс`. Улучшение подтверждено: reload-штраф убран.

### E6. Cline end-to-end (скрипт готов, первые данные)

`scripts/perf_traces_r892.ps1` выгружает последние R889-трассы в JSON/CSV.

Текущий пример после clean reset (без E1-полей, они появятся после выкладки):

```text
reset:        6 messages / 3 983 prompt tokens
continuation: 6 messages / 4 373
continuation: 8 messages / 6 156
continuation: 10 messages / 7 214
continuation: 12 messages / 8 773
continuation: 14 messages / 10 925
continuation: 16 messages / 12 178
continuation: 18 messages / 13 291
active:       28 messages / 15 724
```

То есть после reset prompt растёт 4k → 15.7k по мере новых tool-шагов, а не
сразу возвращается к 27k. Модель продолжает работу (`run_commands`,
`read_files`), guard/terminal не срабатывают.

Предварительная оценка prefill (по `elapsed_ms` и 8.36 ток/с, до E1-полей):

```text
prompt  generation  total_ms  est prefill  share
 6156      57         81424      74606       92%
 7214      57         92611      85793       93%
 8773      56        117970     111271       94%
10925      83        125021     115093       92%
12178      43        121863     116719       96%
13291      51        176209     170109       97%
15724     218        294611     268534       91%
16220     121         94750      80276       85%
16489     328        142834     103600       73%
```

Даже на 6k prompt prefill — ~92%; на 16k — 73–97% в зависимости от объёма
output. Это подтверждает, что основной рычаг — история/контекст, а не
чистая генерация.

Критерий: отделить серверное время от клиентского compaction.

## Решающие правила

- Если prefill > 70% времени запроса → оптимизировать контекст/историю,
  а не GPU.
- Если generation < 5 ток/с и GPU < 50% → проверить RPC/размещение;
  текущий кандидат — донорский линк 50 Mbps.
- Если `load_duration` > 10 с при активной сессии → keep-alive/ idle policy.
- Если виноват Cline compaction → это клиентский слой, не менять
  модель/generation; фиксировать отдельно.
- Если точный prompt близок к 30k → сначала история/reset, иначе получим
  413 и compaction-хаос; оценке Cline не верить.

## Открытые вопросы

- [ ] Сколько реально даёт сокращение prompt с 27k до 12–16k?
- [ ] Есть ли prefix reuse на текущем образе qwen35?
- [ ] RPC 29 слоёв — лучше или хуже, чем больше локальных/CPU?
- [ ] Как повлияет `keep_alive` на latency активной сессии?
- [ ] Насколько Cline compaction/skipped искажает счётчик и решения?

## Вывод по узким местам (после E2/E4)

1. **Prefill контекста** — главный вклад при длинной истории:
   - 6 319 токенов → 75.3 с (84 ток/с);
   - 12 620 → 141.9 с (89 ток/с);
   - 18 922 → 230.0 с (82 ток/с);
   - 27k → ~5.5 минуты.
2. **Генерация** — ~4.9 ток/с (77 токенов / 15.6 с); 84 токена ≈ 17 с.
3. **Фиксированный overhead** — ~12 с даже на 30-токенном prompt.
4. **RPC-путь** — из контейнера 53–75 Mbps; GPU 9%/0%; 29 слоёв на доноре.
5. **Prefix reuse** — частичный: 8 212 токенов 95.5 → 65.0/66.7 с (−31%),
   но не устраняет минуты.

Практический вывод: сначала резать prompt/историю, затем RPC-слои/сеть.
Генерация 4.9 ток/с и prefill 82–89 ток/с — это уже физика текущей
раскладки, а не «медленный ответ модели».

## Состояние после выкладки

На 2026-12-13 выкачен `gpu-r893-local`, модель загружена **65/65**
(CUDA 36 / RPC 29), `CPPWORKER_IDLE_UNLOAD_MINUTES=120`. E1 проверен на
tools- и non-tools-путях; E2/E4/E5 замеры сняты. Раскладка 43/22
испытывалась и возвращена к 36/29 как нестабильная.

## Журнал решений

- 2026-12-12: план зафиксирован, начата E1 (тайминги в трассе).
- 2026-12-12: E1-код и тест готовы; E2/E4/E6-скрипты созданы.
- 2026-12-12: первые E6-трассы после reset: prompt 3 983 → 15 724 за 9
  continuation-шагов; текущая задача активна.
- 2026-12-12: E1-образ `gpu-r892-local` собран; deploy и живые замеры E1/E2/E4
  ждут завершения активного Cline-запроса (не прерываем его).
- 2026-12-12: E3 — из контейнеров донорский канал 53–75 Mbps (Windows-host
  напрямую 396 Mbps); 29 RPC-слоёв, GPU 9%/0%. Скрипт
  `scripts/perf_rpc_link_r892.ps1`, данные в документе.
- 2026-12-12: E6 — prefill 73–97% времени даже на 6–16k prompt; E1 exact
  тайминги ждут выкладки. Вывод: два узких места — prompt/prefill и RPC-путь.
- 2026-12-13: `gpu-r893-local` выкачен; E1 live на tools/non-tools.
- 2026-12-13: E2 — prefill 82–89 ток/с на 6–19k; generation 4.93 ток/с.
- 2026-12-13: E4 — 8 212 prompt: 95.5 → 65.0/66.7 с (частичный reuse).
- 2026-12-13: E5 — idle 120: `load_duration` 11 мс вместо 70 982 мс.
- 2026-12-13: E3 — 43/22: 6k prefill 59.7 с (лучше), 18.9k 234.7 с (хуже),
  generation 4.41; возвращено 36/29.
