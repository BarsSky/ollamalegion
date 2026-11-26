# Переключатели возможностей: что включено, что выключено, что теряется

Дата: 2026-11-02. Зачем файл: половина «пропавшего» функционала — это не
сломанный код, а **флаг, который по умолчанию выключен** или **политика,
которая режим заменяет**. Оператор видит «не работает», разработчик — «так и
задумано».

Правило: каждый `LB_*`/`CPPWORKER_*`, который читает код, обязан быть в этом
файле. Проверяет стюард
`internal/balancer/feature_switches_steward_test.go` (переменная без записи
здесь или запись без переменной в коде — падение CI).

## А. Опасные умолчания: функционал есть, но по умолчанию выключен

Если вам кажется, что «фича не работает» — сначала проверьте этот список.

| Переключатель | Умолчание | Что не работает, пока выключено |
| --- | --- | --- |
| `LB_AUTO_CONTINUE_ON_TRUNCATION` | **выкл** | авто-продолжение обрезанного ответа (модель не «дотягивает» финальный блок; клиент получает обрезанный ответ как есть) |
| `LB_OPENAI_AUTO_STREAM` | **выкл** | non-stream запросы `/v1` ждут заголовки до таймаута, вместо «внутренний стрим, клиенту один JSON» |
| `LB_OPENAI_AUTO_STREAM_MAX_SEC` | **0 = без предела** (R548, было 300) | предел ВРЕМЕНИ буферизации не-стрим ответа. 300 с рубили законную длинную генерацию (27B на A10 отвечает минутами, клиент рвёт на ~480 с — балансер ошибался раньше клиента). Зависшего воркера ловит сторож ТИШИНЫ `LB_STREAM_STALL_ABORT_SEC` (ответ `auto_stream_stalled`). Дефолт живёт в реестре настроек (`internal/settings/builtin.go`), константа балансера обязана с ним совпадать — проверяется тестом |
| `CPPWORKER_RPC_REQUIRE_VERSION` | **выкл** | узел раскладки с другим коммитом llama.cpp допускается в раскладку (протокол RPC версионно-чувствителен — риск abort'а) |
| `LB_RESOURCE_LIMITS_HARD_BLOCK` | **выкл** | жёсткая блокировка по VRAM/RAM — мягкая: предупреждение в лог, но запрос пропускается |
| `LB_STREAM_FIRST_FRAME_ABORT_SEC` | **0 = выкл** | тишина ДО первого байта не обрывается: клиент ждёт свой таймаут (а не наш) |
| `CPPWORKER_VISION_MMPROJ` | **выкл** | capability vision не публикуется, даже если mmproj загружен (картинки → 415) |
| `CPPWORKER_ENABLE_BATCHED_PARALLEL` | **выкл** | параллельные слоты сериализуются legacy-путём (`parallel=1` для клиента) |
| `LB_ALLOW_REQUEST_TIMEOUTS` | **выкл** | per-model таймауты запросов не применяются (инференс без ограничения времени) |
| `LB_ALLOW_PROFILE_TIMEOUTS` | **выкл** | таймауты из профиля модели игнорируются |
| `LB_ALLOW_NCTX_RELOAD_TIMEOUT` | **выкл** | таймаут перезагрузки окна не применяется |
| `LB_ALLOW_LOAD_WAIT_CAP_SEC` | **выкл** | верхний предел ожидания загрузки не применяется |
| `LB_CAPACITY_SINGLE_SOURCE` | `shadow` (R501) | единый резолвер вместимости (оператор выше заявки узла) считается и пишет расхождения в лог, но решения принимает исторический резолвер. `on` — решения принимает он; `off` — прежнее поведение |
| `LB_CAPACITY_NODE_CLAIM_TTL_SEC` | 900 c (работает при `on`) | возраст заявки узла не проверяется: `nodeClaimedCapacity`, посчитанная один раз при старте агента, участвует в решении, пока агент не перезапустится. Со значением `>0` заявка старше TTL исключается из решения (`0` — не проверять) |

## Б. Что включено по умолчанию и может «мешать» оператору

| Переключатель | Умолчание | Поведение |
| --- | --- | --- |
| `LB_OLLAMA_NATIVE_PATH` | **вкл** | нативная поверхность Ollama: ответ воркера идёт как есть (без перевода OpenAI→Ollama) |
| `LB_OLLAMA_DONE_CONTENT` | **вкл** (снятие дубля) | из финального кадра снимается текст, уже отданный дельтами; `=keep` возвращает как есть |
| `LB_NCTX_GROW_FOR_AGENTS` | **вкл** | агентский запрос без `num_ctx` получает окно с резервом вывода (`LB_AGENT_OUTPUT_RESERVE_TOKENS`) |
| `LB_NCTX_GROW_FOR_STREAM` | **вкл** (R385) | стриминговый запрос с большим окном поднимает модель перезагрузкой |
| `LB_UNIFIED_ADMISSION` | 0 (историческое) | R493-12p, этап 4 «два мозга»: `1` — путь обработчиков (`/v1/*`) входит в единую admission-очередь (общий бюджет, справедливость по сессиям, видимость в `/queue`); `0` — ждёт появления бэкенда своей очередью (`LB_BACKEND_WAIT_SEC`). «Тени» нет: ожидание занимает слот |
| `LB_WINDOW_UNIFIED` | 0 (историческое) | R493-12n, этап 3 «два мозга»: `1` — вид вердикта об окне (обслужить / ждать / расти до цели / расти нельзя) считает одна функция `decideWindowR493` на ВСЕХ путях; `2` — «тень»: единое решение считается, расхождения пишутся в лог (`R493-12n shadow divergence`), поведение остаётся историческим |
| `LB_TOOL_GUARD` | `off` (R496) | сторож «слабый ход агента»: `warn` — ход окончен без вызова инструмента (были `tools[]`, `done_reason=stop`, `tool_calls=0`, текст пустой или «сейчас сделаю» без действия) помечается заголовком `X-Tool-Guard: unresolved` + `X-Tool-Guard-Reason`, Warn в лог и счётчик; решения не меняет. `retry` — зарезервирован под одно продолжение хода (отдельный шаг). Пусто/`off` — прежнее поведение |
| `LB_LAYOUT_HEAL` | **вкл** (R383) | автолечение вырожденной раскладки (перезапуск узла + reload) |
| `LB_AUTO_LOAD_ASYNC` | **вкл** | авто-загрузка асинхронная: клиент получает 503+Retry-After, а не ждёт загрузку |
| `LB_NCTX_RELOAD_ASYNC` | **вкл** | перезагрузка окна асинхронная (503+Retry-After) |
| `CPPWORKER_RPC_SESSION_AUTO_UNLOAD` | **вкл** | потеря сессии RPC выгружает модель на мастере (иначе висит «загружена» без узла) |
| `LB_ADMISSION_KEEPALIVE_SEC` | **вкл (5 c)** | байты keepalive, пока запрос ждёт слот; `0` — молчать |
| `LB_STREAMING_NEVER_TIMEOUT` | **выкл** (opt-in) | R498: стрим без общего таймаута. Включён (`=1`) — балансер не обрывает стрим по своему таймауту, ждёт cancel клиента или EOF. Раньше здесь было написано «вкл», хотя код по умолчанию выключен (`proxy_timeout.go:40`): док расходился с поведением, и оператор считал защиту включённой, когда её не было |
| `LB_AUTO_TUNE` | **вкл** | AutoTune может перезагружать модель под план |
| `LB_RPC_PROBE_CACHE_SEC` | **вкл (20 c)** | результат пробы узлов кэшируется; `0` — пробить каждый раз |
| `LB_LOG_BUFFER_ENTRIES` | 5000 (R715; было 2000) | сколько записей держит кольцевой буфер брокера логов (для /ws/logs, `logs/export` и `balancer-logs.txt` в архиве); больше 20000 обрезается. **Повторы схлопываются**: одинаковые события занимают одну запись с полями `repeated` / `first_time` / `last_time`, поэтому окно покрывает больше времени при меньшем расходе памяти (≈1 КБ на запись, 5000 ≈ 5 МБ) |
| `CPPWORKER_UNPARSED_CAPTURE_FILE` | `/app/diag/unparsed-tool-calls.jsonl` (R427) | сохраняется СЫРОЙ вывод модели в нераспознанном формате вызова — для разбора «почему инструмент не вызван». Пишет файлы на диск (до 512 КБ на случай, кольцо из 5): путь задаётся здесь, содержимое смотрится через `GET /api/v1/cppworker/debug/unparsed` (`?clear=1` — очистить) |
| `CPPWORKER_DEBUG_PROMPT_FILE` | **выкл** (R442) | путь (например `/app/diag/prompt-last.txt`) — писать ПОЛНЫЙ собранный промпт последнего запроса. Нужно, чтобы доказывать по байтам, что доехало до модели (результат инструмента, дубли контента). Содержит переписку — включать адресно |
| `CPPWORKER_DEBUG_REQUEST_FILE` | **выкл** (R442) | путь (например `/app/diag/request-last.json`) — писать тело запроса клиента после декодирования (`messages`, `tools`). Пара к предыдущему: видно, что прислал клиент и что мы отправили в модель |
| `CPPWORKER_TOOLS_THINKING` | `auto` (R470) | отдавать ли клиенту РАЗМЫШЛЕНИЯ на пути с `tools[]`. `auto` — только если клиент попросил явно (`think:true`); `on` — прежнее поведение (эхо всегда), `off` — не отдавать никогда. Живой повод: Cline присылает `tools[]` без `think`, а `message.thinking` он сохраняет как ТЕКСТ сообщения ассистента — в истории следующего хода размышления предыдущего выглядят как наш ответ, и модель продолжает «планировать вслух», смешивая языки. Сам разбор вывода и промпт не меняются: размышления по-прежнему генерируются и учитываются в бюджете |
| `CPPWORKER_CLIENT_HINTS` | **вкл** (R445) | добавлять в system короткую инструкцию по ОТКАЗАМ клиента, которые уже лежат в истории (`role:"tool"`): файл существует → сначала `read_files`, затем `editor` с точным `old_text`; `new_text` больше лимита клиента (~6000) → дробить на несколько вызовов. `0` — выключить. Сами результаты инструментов не меняются, подсказка только помогает слабой модели их применить |
| `CPPWORKER_DEBUG_TOOL_ARGS` | **выкл** (R440) | `1` — писать в лог исходящие аргументы `tool_call` (имя, форма, длина, первые 400 символов). Нужно, когда клиент отвергает вызов («expected string, received undefined → at new_text»), а по сводке видна только форма аргументов. Содержит содержимое файлов пользователя — включать по необходимости |
| `CPPWORKER_TEMPLATE_TOOLS`' | **native** (R434) | `native` — tools[] уходят в chat template, и если шаблон нарисовал секцию инструментов, текстовая преамбула НЕ добавляется (модель видит формат вызова, которому обучена); `prompt` — прежнее поведение (только текстовая преамбула). Рубильник на случай шаблона, который от инструментов портит промпт |

## В. Сетевые/поведенческие пороги (значения по умолчанию)

| Переключатель | Умолчание | Смысл |
| --- | --- | --- |
| `LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC` | 180 | сколько ждать первый байт стрима, если профиль/env не задали иное |
| `LB_STREAMING_IDLE_TIMEOUT_SEC` | резолвер (120 c) | пауза между кадрами, после которой стрим считается зависшим |
| `LB_REQUEST_TIMEOUT_SEC` | 0 = без лимита | общий таймаут не-стримингового запроса |
| `LB_MAX_REQUEST_BODY_MB` | см. код | предел тела запроса |
| `LB_AUTO_LOAD_WAIT_SEC` | 180 (нижняя граница, растёт по размеру модели) | R498: сколько клиент ждёт авто-загрузку модели. `0` — не ждать (503 сразу), `-1` — ждать, пока есть прогресс, до потолка бездействия (24 ч). Раньше док обещал 900 с, а код держал 180: три дефолта одной переменной (`autoload_wait.go`, `stack.yml`, этот док) |
| `LB_BACKEND_WAIT_SEC` | 120 | R403: сколько ждёт свободный **бэкенд** (все offline/disabled/доноры), FIFO по модели; `0` = сразу 503 |
| `LB_LOADING_RETRY_MAX_SEC` | оценка по размеру модели (2 ГБ → 300 с, 16 ГБ → 1800 с, неизвестно → 900 с), минимум 30 с | R547 (T-9 аудита): бюджет ожидания lazy-загрузки, когда бэкенд уже ответил 503 «model is loading» (`waitForBackendModelLoaded`, путь `/v1/*`). До R547 — КОНСТАНТА 30 с (60 попыток × 500 мс) при живых 140–485 с на 16–27B, и текст отказа называл выдуманное число. Явное значение сильнее оценки. **Не** зависит от `LB_STREAMING_NEVER_TIMEOUT`: тот про таймауты стрима |
| `LB_NCTX_PREFLIGHT_WAIT_SEC` | см. код | ожидание preflight перед ростом окна |
| `LB_NCTX_RELOAD_WAIT_SEC` | 120 (R771) | сколько ДЕРЖАТЬ пришедший запрос, пока идёт перезагрузка окна, вместо немедленного `503 + Retry-After`. Работает на обоих путях: реактивном (воркер ответил `413 prompt/ctx too long`) и preflight (клиент заявил большее окно). Живой повод: на стенде клиент получал 503 «повторите через 30-60 секунд» при перезагрузке 9B-модели, которая занимала 1.1 с. `0` — прежнее поведение (сразу 503, повтор делает клиент). Повтор ровно один: если после роста окна промпт всё равно не помещается, отказ терминальный и с числами (см. [nctx-reload-wait-serve-r771.ru.md](../operations/nctx-reload-wait-serve-r771.ru.md)) |
| `LB_ROLE_CHANGE_WAIT_SEC` | 300 (R770) | сколько ждать конца генерации перед сменой роли узла: «Применить» на странице «Бэкенды» не обрывает ответ клиенту. `0` — менять роль сразу |
| `LB_THERMAL_AUTO` | **выкл** (R774) | автоматический обдув: температура GPU (снимок кластера) → кривая → обороты вентиляторов. Включение переводит вентиляторы в ручной режим на узле, поэтому по умолчанию выключено. Ручное управление и возврат автоматики — `/api/v1/thermal/*` |
| `LB_THERMAL_INTERVAL_SEC` | 5 (R774) | период обхода обдува; значения меньше 2 с поднимаются до 5 (NVML не даёт чаще) |
| `LB_FAN_SYSFS_ROOT` | `/sys/class/hwmon` (R774) | корень sysfs для поиска каналов `pwmN` |
| `LB_FAN_PROFILES_PATH` | `data/fan-profiles.json` (R774) | файл профиля обдува в записываемом томе |
| `LB_THERMAL_AGENT_TOKEN` | не задан (R775b) | токен, которым балансер обращается к агенту за обдувом. **Основной исполнитель обдува — cppworker** (тот же `CPPWORKER_API_TOKEN`); агент остаётся только резервом для хоста без cppworker |
| `CPPWORKER_FAN_SYSFS_ROOT` | `/sys/class/hwmon` (R775b) | где cppworker ищет каналы `pwmN`; без монтирования `/sys/class/hwmon` в контейнер каналов не будет — статус честно скажет «управление недоступно» |
| `CPPWORKER_FAN_PROFILES_PATH` | `data/fan-profiles.json` (R775b) | файл профиля обдува в записываемом томе воркера || `LB_AGENT_OUTPUT_RESERVE_TOKENS` | 4096 | резерв вывода при расчёте окна для агентов |
| `LB_PREFLIGHT_EXACT_TOKENS` | **вкл** (R473) | спрашивать у токенизатора модели ТОЧНОЕ число токенов промпта (`POST /api/tokenize`, R467) и заменять им оценку `pkg/tokencount`. Живое завышение эвристики на стенде: 49731 против 9816, 36601 против ~20.7k — из него рождались отказы 413 (до R466), отменённый рост окна (до R472) и перезагрузки на окно больше нужного (40k там, где хватало ~33k). `0` — прежнее поведение (только эвристика + калибровка). Образец включает `tools[]` (у DSH 35 схем ≈ 12k токенов); мелкие промпты (<4 КБ) токенизатор не спрашивают, таймаут 1.5 с, при любом отказе остаётся оценка |
| `LB_REQUEST_TRACE` | `summary` (R476) | строка `request trace` в логе балансера на каждый запрос: `request_id`, метод, путь, статус, `duration_ms`, объём, `backend`. По этому `request_id` ход находится в сводке воркера (`/api/chat stream response summary`) — раньше логи двух сторон жили отдельно. `off` — строк нет (заголовок `X-Request-ID` остаётся), `full` — ещё и DEBUG-строка о старте (клиент, размер тела) |
| `CPPWORKER_LOG_BUFFER_ENTRIES` | 2000 (R476) | кольцевой буфер логов воркера — источник `logs.txt` в его диагностическом архиве (`/api/v1/cppworker/debug/bundle`). До R476 буфера не было вовсе: логи воркера жили только в stdout и были доступны лишь тому, у кого есть docker на стенде. `0` — выключить |
| `SDWORKER_LOG_BUFFER_ENTRIES` | 2000 (R715) | кольцевой буфер логов image-воркера — источник `logs.txt` в его архиве (`/api/v1/sdworker/debug/bundle`, алиас `/api/debug/bundle`). До R715 буфера не было: логи жили только в stdout, и в архив стенда для `image_cpp` попадал лишь `note.txt`, то есть разобрать «почему не грузится image-модель» было нельзя. Буфер агрегирующий (повторы схлопываются в запись с `repeated`); в архив отдаётся хвост ≤2000 строк / 2 МБ с явной пометкой усечения. `0` — выключить |
| `CPPWORKER_LOG_LEVEL` | `info` (R476) | уровень логирования воркера без правки command: `debug` / `info` / `warn` / `error`. Раньше единственным способом был флаг `-verbose`, недоступный в compose. Неизвестное значение не меняет уровень (пишется предупреждение в stderr) |
| `LB_DIAG_RING` | не задан (R476) | псевдоним размера кольцевого буфера логов балансера. **`LB_LOG_BUFFER_ENTRIES` главнее**; `LB_DIAG_RING` читается, только если основная не задана или задана мусором |
| `CPPWORKER_DIAG_RING` | не задан (R476) | псевдоним размера кольцевого буфера логов воркера (`CPPWORKER_LOG_BUFFER_ENTRIES` главнее) |
| `CPPWORKER_STREAM_TRACE` | `0` (R476) | побайтовое доказательство отдачи: в сводке хода появляются `stream_chunks`, `stream_bytes`, `stream_sha256` — хеш ВСЕГО записанного в сокет. Нужен, когда спорят «клиент получил неполный ответ»: хеш можно сверить с тем, что видит клиент. Выключено по умолчанию — хеширование на каждом чанке лишняя работа |
| `CPPWORKER_DIAG_KEEP_FILES` | `0` (R476) | сколько ПРОШЛЫХ версий дампов `prompt-last.txt`/`request-last.json` держать (`path.1` … `path.N`, максимум 50). `0` — прежнее поведение (только последний файл). Живой повод: дефект «ход назад» уже не разобрать, потому что дамп перезаписан || `LB_AGENT_WINDOW_BUDGET` | `minimal` | R451: что входит в «нужное окно» при росте под агентский ход. `minimal` — только минимальный осмысленный вывод (256): `max_tokens` клиента — «сколько я готов принять», а не «сколько модели нужно места». `client` — прежнее поведение (промпт + весь бюджет клиента), платит перезагрузками (живой случай: `max_tokens=15393` раздул окно до 40134 при загруженных 32768 → unload+load 243 с, хотя промпт влезал) |
| `LB_ADMISSION_KEEPALIVE_SEC` | 5 | см. раздел Б |
| `LB_R459_REQUEST_NEED` | **вкл** (R480) | при переезде сессии «нужное окно» = `max(потребность запроса + резерв, окно АКТИВНОЙ сессии в пределах TTL)`. `off` — поведение R459 (только окно сессии/клиента): короткий запрос снова не сможет уехать с занятой широкой копии |
| `LB_R459_NEED_RESERVE` | 4096 (R480) | резерв к промпту в «нужном окне»; `0` — ровно промпт (меньше запас на ответ → выше риск 413 на генерации) |
| `LB_R459_SESSION_TTL_SEC` | 900 (R480) | сколько сессия считается активной: её окно диктует переезд. Сессия простояла дольше — переезд решает потребность запроса. `0` — окно сессии учитывать всегда (поведение R459) |
| `LB_R459_COLD_TTL_SEC` | 90 (R480) | срок годности метрики окна. Свежая метрика без модели = «точно нет» → переезд отклонён; устаревшая/отсутствующая = «неизвестно» → кандидат допускается с WARN. `0` — не считать метрику устаревшей |
| `LB_GHOST_BACKEND_TTL_SEC` | 1800 | через сколько пропавший бэкенд удаляется |
| `LB_RPC_NODE_PORT` | 50052 | порт узла раскладки |
| `CPPWORKER_RPC_READY_WAIT_SEC` | см. R215 | сколько ждать готовности узла перед загрузкой |
| `CPPWORKER_LOAD_STALL_SEC` | см. код | застой загрузки модели |
| `CPPWORKER_LOAD_FLIGHT_WAIT_SEC` | см. код | ожидание «загрузка в полёте» между запросами |
| `CPPWORKER_IDLE_UNLOAD_MINUTES` | 10 | выгрузка простаивающей модели |
| `CPPWORKER_N_PARALLEL` | 1 | слотов на модель (window делится между слотами!) |
| `CPPWORKER_MAX_PARALLEL_PER_USER` | см. код | предел параллельных запросов одного пользователя |
| `CPPWORKER_MAX_N_PREDICT` | 16384 (R463) | верхний предел бюджета ответа, который воркер поднимает САМ (для reasoning-моделей — до `CPPWORKER_DEFAULT_N_PREDICT_REASONING`, 8192). Правило одностороннее: бюджет только ПОВЫШАЕТСЯ (клиентский `num_predict`/`max_tokens` не понижается), поэтому `0`/несознанное значение не ломает не-reasoning модели. Живой повод: `max_output_tokens` исторически мог только уменьшать бюджет, и reasoning-модель на `/api/chat` обрывала размышления на 2048 токенах («модель сгенерировала только размышления») |
| `CPPWORKER_VRAM_OVERHEAD_MB` | см. код | запас VRAM, вычитаемый из бюджета |
| `CPPWORKER_COMPUTE_BUFFER_MB` | пусто | резерв VRAM под compute buffer (R521): пусто = 1536 МБ до 12 ГБ весов, 2048 МБ для тяжёлых |
| `CPPWORKER_TOOLS_HOLD_MAX_SEC` | 20 (R482) | сколько секунд допускается удерживать видимый вывод на tools-пути, пока открыт блок размышлений. Если шаблон модели не закрывает канал (живой случай: Qwen3.8-27B на A10 — «ответ пришёл одним огромным куском»), удержание снимается: накопленное не отдаётся, но следующие токены идут клиенту нормально. `0` — сторож выключен (поведение R190/R471: держать до конца хода). **R485**: снятие НЕ применяется, если удержание вызвано размышлениями (см. следующий тумблер) |
| `CPPWORKER_TOOLS_HOLD_MAX_BYTES` | 32768 (R482) | то же по объёму: столько байт можно удержать, дальше удержание снимается (срабатывание видно в сводке хода: `hold_released`/`hold_released_bytes`; удержанное по причине размышлений видно как `hold_kept_reasoning=true`) |
| `CPPWORKER_TOOLS_HOLD_RELEASE_REASONING` | `0` (R485) | аварийный тумблер: снимать ли удержание, вызванное РАЗМЫШЛЕНИЯМИ. По умолчанию `0` — не снимать: иначе размышления уходят в `content`, клиент сохраняет их как прошлый ответ модели, и следующий ход начинается с этого загрязнения. Живой архив второго стенда: assistant-сообщения с `tool_calls` несли `content_len=65109/18720/12113` с текстом планирования («Alright. Let me check the target name…») — модель «замыкалась в себя», инструменты применялись всё хуже. `1` — прежнее поведение R482 (ход снова потоковый, но с риском загрязнения истории клиента). Видимость размышлений без загрязнения даёт `CPPWORKER_TOOLS_THINKING=on` (размышления в поле `thinking`, отдельно от `content`) |
| `LB_AUTOTUNE_APPLY` | **recommend** (R444) | может ли AutoTune применять свой план (`слои`/`KV`/`окно`) САМ. `recommend` — план только показывается (панель, `POST /api/v1/admin/autotune/{id}/apply` — вручную); `auto` — прежнее поведение: reload запускается автоматически. Живой повод: агентский цикл Cline платил 43–67 с за unload+load перед каждым ходом, потому что план строился по сиюминутной свободной VRAM |
| `LB_AUTOTUNE_KV_MODE`' | `recommend` | R419: может ли AutoTune САМ менять тип KV-cache. `recommend` — только рекомендация в панели (применение вручную); `auto` — прежнее поведение с профилем и гистерезисом R416. Меняется без рестарта |
| `LB_CONTEXT_GUARD` | **strict** (R765) | строгая сверка контекста клиента и модели. Журнал ходов помнит последний выданный ответ (отпечатки content/tool_calls, отпечаток последнего вопроса, `turn_id`). На новом запросе история клиента сверяется с ним: `same_turn_replay` (идемпотентный повтор, не отказ), `assistant_modified` (клиент прислал ДРУГОЙ ответ ассистента за тот же ход), `tool_result_mismatch` (результат инструмента без выданного вызова), `assistant_missing` (история обрезана), `foreign_assistant`, `no_prior_turn`/`state_unknown` (сверять не с чем — не отказ). `strict` — при ДОКАЗАННОМ расхождении 409 с `code`/`turn_id`/`detail`, `warn` — только журнал и лог, `off` — выключено. Форс-мажор — заголовок `X-Context-Divergence-Accept: <turn_id>` (фиксируется как `accepted`). Журнал и счётчики по кодам — в `/api/v1/diag/summary` → `context_guard`; текста клиента нет (R761) |
| `LB_ALLOW_SENSITIVE_LOG_TEXT` | **0** (R761) | единственное согласие на ТЕКСТ клиента и ответа модели в журналах и диагностике. `0` — в лог идут длина и отпечаток (`128 B sha256=1a2b3c4d5e6f`), а в ZIP диагностики нет `prompt-last.txt`, `request-last.json` и `unparsed-tool-calls.jsonl` (вместо них `TEXT-REDACTED.txt`); `1` — прежнее поведение, тексты пишутся целиком. Живая причина: «периодически в логах бэкенда появляются записи с частью текстов клиента». Правило одно на весь стек (`pkg/redact`): `CPPWORKER_DEBUG_TOOL_PROMPT` сам по себе текст больше НЕ раскрывает. Включать только на время адресного разбора |

## Г. Инфраструктурные и параметрические переменные

Две категории в одном списке:

- **сантехника** (токены, пути, порты, сборка) — значение задаётся окружением
  контейнера;
- **параметры загрузки модели** (`CPPWORKER_CTX_SIZE`, `*_GPU_LAYERS`,
  `CPPWORKER_KV_CACHE_TYPE`, `CPPWORKER_FLASH_ATTN*`, `*_N_PARALLEL`,
  `*_USE_MMAP`, `*_NO_KV_OFFLOAD`, RoPE/YaRN и т.п.) — это ДЕФОЛТ ОКРУЖЕНИЯ,
  который перекрывается профилем модели и явным параметром запроса (порядок
  R364: запрос → профиль → env). Проверять «почему окно не то» надо сверху
  вниз по этому порядку, а не только в `.env`.

Присутствие каждого имени в этом файле проверяется стюардом.

- `CPPWORKER_API_TOKEN`
- `CPPWORKER_AUTO_GPU_DIST`
- `CPPWORKER_AVAILABLE_RAM_BYTES`
- `CPPWORKER_BATCH_SIZE`
- `CPPWORKER_CACHE_DIR`
- `CPPWORKER_CONFIG_DIR`
- `CPPWORKER_CTX_SIZE`
- `CPPWORKER_DEFAULT_CTX_SIZE`
- `CPPWORKER_DEFAULT_ENABLE_REASONING`
- `CPPWORKER_DEFAULT_REASONING_BUDGET`
- `CPPWORKER_DOWNLOADS_DIR`
- `CPPWORKER_ENABLE_METRICS`
- `CPPWORKER_ENABLE_REASONING`
- `CPPWORKER_FLASH_ATTN`
- `CPPWORKER_FLASH_ATTN_TYPE`
- `CPPWORKER_GPU_LAYERS`
- `CPPWORKER_HOST`
- `CPPWORKER_KV_CACHE_TYPE`
- `CPPWORKER_LLAMA_BUILD`
- `CPPWORKER_LLAMA_BUILD_DATE`
- `CPPWORKER_MAIN_GPU`
- `CPPWORKER_METRICS_PORT`
- `CPPWORKER_MODELS_DIR`
- `CPPWORKER_N_THREADS`
- `CPPWORKER_NO_KV_OFFLOAD`
- `CPPWORKER_NO_MEMORY_MAP`
- `CPPWORKER_NUMA`
- `CPPWORKER_PORT`
- `CPPWORKER_REASONING_BUDGET`
- `CPPWORKER_RMS_NORM_EPS`
- `CPPWORKER_ROPE_FREQ_BASE`
- `CPPWORKER_ROPE_FREQ_SCALE`
- `CPPWORKER_ROPE_SCALING_FACTOR`
- `CPPWORKER_ROPE_SCALING_TYPE`
- `CPPWORKER_RPC_BACKEND`
- `CPPWORKER_RPC_EXPECT_BUILD`
- `CPPWORKER_RPC_EXTERNAL_ADDR`
- `CPPWORKER_RPC_SERVER_BIN`
- `CPPWORKER_RPC_SERVER_BIND`
- `CPPWORKER_RPC_SERVER_DEBUG`
- `CPPWORKER_RPC_SERVER_ENABLED`
- `CPPWORKER_RPC_SERVER_PORT`
- `CPPWORKER_RPC_SERVER_RESTART`
- `CPPWORKER_TENSOR_SPLIT_STRATEGY`
- `CPPWORKER_USE_MLOCK`
- `CPPWORKER_USE_MMAP`
- `CPPWORKER_YARN_ATTN_FACTOR`
- `CPPWORKER_YARN_BETA_FAST`
- `CPPWORKER_YARN_BETA_SLOW`
- `CPPWORKER_YARN_EXT_FACTOR`
- `LB_ADMIN_ENV_SYNC`
- `LB_ADMIN_PASSWORD`
- `LB_ADMIN_USER`
- `LB_API_TOKEN`
- `LB_AUTO_CONTINUE_CHAT_POLICY`
- `LB_AUTO_CONTINUE_MAX_TOKENS`
- `LB_AUTO_CONTINUE_TIMEOUT_SEC`
- `LB_LLAMA_UPSTREAM_REPO`
- `LB_PORT`
- `LB_RPC_LINK_MBPS`
- `LB_RPC_LINK_MEASURE_SEC`
- `LB_RPC_LINK_MEASURED_AT`
- `LB_RPC_LINK_SOURCE`
- `LB_SELF_BASE_URL`
- `LB_SESSIONS_FILE`
- `LB_USERS_FILE`

### cmd

- `CPPWORKER_ADVERTISE_HOST`
- `CPPWORKER_ADVERTISE_PORT`
- `CPPWORKER_AUTO_KV_CACHE`
- `CPPWORKER_AUTO_OFFLOAD`
- `CPPWORKER_AUTO_TUNE_NCTX`
- `CPPWORKER_AUTO_TUNE_NCTX_ON_LOAD`
- `CPPWORKER_BALANCER_TOKEN`
- `CPPWORKER_BALANCER_URL`
- `CPPWORKER_CPU_ONLY_MAX_NCTX`
- `CPPWORKER_DEBUG_TOOL_PROMPT`
- `CPPWORKER_DEFAULT_N_PREDICT_REASONING`
- `CPPWORKER_EMPTY_OUTPUT_RETRY`
- `CPPWORKER_FALLBACK_ESTIMATED_LAYERS`
- `CPPWORKER_FALLBACK_KV_RESERVE_MB`
- `CPPWORKER_FALLBACK_OVERHEAD_MB`
- `CPPWORKER_FALLBACK_SAFETY_FACTOR`
- `CPPWORKER_FREE_VRAM_BYTES`
- `CPPWORKER_LAZY_LOAD_TIMEOUT_SEC`
- `CPPWORKER_LOAD_WAIT_SEC`
- `CPPWORKER_RAM_FALLBACK_ALLOW_TOOLS`
- `CPPWORKER_RAM_FALLBACK_GPU_LAYERS`
- `CPPWORKER_RAM_FALLBACK_MAX_N_CTX`
- `CPPWORKER_RAM_FALLBACK_N_CTX`
- `CPPWORKER_READ_TIMEOUT`
- `CPPWORKER_REASONING_ARCHS`
- `CPPWORKER_REGISTER_DISABLE`
- `CPPWORKER_REGISTER_GPU_MODE`
- `CPPWORKER_REGISTER_HEARTBEAT`
- `CPPWORKER_REGISTER_MAX_RETRIES`
- `CPPWORKER_REGISTER_NAME`
- `CPPWORKER_REGISTER_RETRY_INTERVAL`
- `CPPWORKER_STREAM_TRACE`
- `CPPWORKER_SPLIT_MODE`
- `CPPWORKER_STRICT_ARGS_RETRY`
- `CPPWORKER_TOOLS_HOLD_MAX_BYTES`
- `CPPWORKER_TOOLS_HOLD_MAX_SEC`
- `CPPWORKER_TOOLS_HOLD_RELEASE_REASONING`
- `CPPWORKER_TOOLS_STREAM_CONTENT`
- `CPPWORKER_TOOLS_THINKING`
- `CPPWORKER_UNPARSED_CAPTURE_FILE`
- `CPPWORKER_VRAM_BYTES`
- `CPPWORKER_WRITE_TIMEOUT`
- `LB_ALGORITHM`
- `LB_ASYNC_WORK_SHUTDOWN_WAIT_SEC`
- `LB_AUTH_TOKENS`
- `LB_DATA_DIR`
- `LB_MODEL_AFFINITY`
- `LB_SESSION_STICKINESS`
- `LB_SHUTDOWN_DRAIN_SEC`

### Идентичность сборки — не переключатель, а build-time (R486)

В разделах А–Г её нет и быть не может: переключать нечего. Восемь build-аргументов
— `SERVICE`, `VERSION`, `IMAGE_TAG`, `GIT_COMMIT`, `GIT_COMMIT_FULL`,
`GIT_COMMIT_DATE`, `BUILD_DATE`, `BUILD_AUTHOR` — плюс три llama.cpp-ных
(`LLAMA_BUILD`, `LLAMA_BUILD_DATE`, `RPC_PROTO`, только cppworker) и `RELEASE`
(только webui) задаются один раз на сборке. Дальше они живут в `-ldflags`,
`/app/identity.json` и OCI-метках образа и на запуске не переопределяются: env
остаётся последним источником только для `go run` в dev. Вычислитель один —
`scripts/build-identity.ps1`; если значение не посчиталось, он бросает исключение,
а Dockerfile падает на страже до `go build`, а не печёт «unknown».

Пары `<СЕРВИС>_GIT_COMMIT` / `<СЕРВИС>_BUILD_DATE` (`BALANCER_GIT_COMMIT`,
`BALANCER_BUILD_DATE`, `CPPWORKER_GIT_COMMIT`, `CPPWORKER_BUILD_DATE`,
`WEBUI_GIT_COMMIT`, `WEBUI_BUILD_DATE`, `AGENT_GIT_COMMIT`, `AGENT_BUILD_DATE`)
УДАЛЕНЫ из compose-файлов: в `.env` они больше ничего не настраивают и ничего не
включают. `CPPWORKER_LLAMA_BUILD` и `CPPWORKER_LLAMA_BUILD_DATE` остались, но
только как переопределение оператора: пусто = намерение не заявлено, факт
берётся из запечённого образа.

## Д. Что уже управляется из WebUI (реестр горячих настроек)

Панель **«Горячие настройки»** (`GET/PUT /api/v1/settings`) рисует реестр
целиком: значение, источник (панель → env → умолчание) и признак «применяется
без рестарта». Поэтому выключатель, зарегистрированный в реестре, появляется в
UI автоматически — отдельного кода панели не нужно.

Зарегистрировано (на 2026-11-02): 18 настроек R278 + 5 поведенческих R388:

| Настройка | Горячая | Умолчание |
| --- | --- | --- |
| `LB_LAYOUT_HEAL` | да | 1 (вкл) |
| `LB_NCTX_GROW_FOR_STREAM` | да | 1 (вкл) |
| `LB_WINDOW_UNIFIED` | да | 0 (историческое поведение; 1 — единое решение, 2 — «тень») |
| `LB_UNIFIED_ADMISSION` | да | 0 (два механизма ожидания; 1 — путь обработчиков в единой admission-очереди) |
| `LB_ONE_INFERENCE` | да | 0 (историческое: `/api/chat` без image-инструмента; 1 — паритет R86 на generic-пути) |
| `LB_STREAM_PIPE` | да | 0 (историческое: каждый цикл пишет напрямую; 1 — один сток стрима: правило кадра, счётчик, флаш) |
| `LB_OPENAI_AUTO_STREAM` | да | 0 (выкл) |
| `LB_AUTO_CONTINUE_ON_TRUNCATION` | да | 0 (выкл) |
| `LB_OLLAMA_NATIVE_PATH` | **нет** (только с рестартом) | 1 (вкл) |

Остальные переключатели из разделов А–Г в реестр не входят: они читаются
`os.Getenv` при старте/на каждом запросе и меняются только через env и
пересоздание контейнера. Панель их не показывает — и это честнее, чем кнопка,
которая «не применяется».
## Е. Переменные контейнера WebUI (не балансера)

WebUI — статика + nginx-прокси; учётные данные он не читает. Ему нужны только
адрес балансера и токен:

| Переменная | Умолчание | Смысл |
| --- | --- | --- |
| `LB_API_URL` | нет | адрес балансера `http://host:18081`; R391: читается entrypoint (раньше передавался, но игнорировался) |
| `API_HOST` / `API_PORT` | `loadbalancer` / `18081` | то же по частям; имя `loadbalancer` существует только в compose-сети |
| `API_TOKEN` | пусто | токен для проверки доступа и аварийного входа; fallback `WEBUI_API_TOKEN` → `LB_API_TOKEN` → `BALANCER_API_TOKEN` |
| `LB_ADMIN_USER` / `LB_ADMIN_PASSWORD` | — | **здесь НЕ читаются**: учётки принадлежат балансеру, см. docs/operations/webui-auth.ru.md |
## Ж. Отдельный агент Ollama-бэкенда (`ollama-agent`)

Своя идентичность и порт, чтобы не пересекаться с встроенным агентом воркера
(18034) и legacy-агентом (18032): `AGENT_ID=ollama-agent`, `AGENT_PORT=18036`,
`BACKEND_TYPE=ollama`, `NODE_LABELS=gpu,ollama`. Адрес бэкенда берётся из
`OLLAMA_URL` (R392), а не из адреса агента. Подробности и проверка —
`docs/operations/ollama-agent.ru.md`.
## Как это связано с правилами оператора

`docs/architecture/operator-rules.ru.md` фиксирует **требования** (что должно
работать), а этот файл — **переключатели** (чем это можно выключить). Новый
флаг без записи здесь или правило без теста роняют CI, поэтому «потерялось»
больше не означает «никто не заметил».
