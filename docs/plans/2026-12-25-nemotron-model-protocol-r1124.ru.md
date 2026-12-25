# R1124 — модельные настройки вне env, диагностика RPC, универсальный ответ

Дата: 2026-12-25.

## Цель

Убрать жёстко заданные модельные переключатели (env и глобальные подмены),
перенести модельное поведение в профиль модели (WebUI/API), расширить
семейства и универсальный разбор ответа, сделать полный сбор только
worker/RPC-логов для разбора стабильности, без привязки к конкретным
моделям, железу или второму стенду.

## Порядок

- [x] N1. Диагностика: полный RPC-лог и worker-логи в архиве, увеличенные
      хвосты crash-evidence, счётчики `logLines`/`logDropped`; содержимое
      запросов не собирается; текст логов — только то, что реально пишет
      воркер. Различение busy/lost — по факту слоёв и полному RPC-логу.
- [x] N2. R840 признан ненужным: глобальный подменный chat-шаблон и
      env `CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE` удалены, без переноса в
      профиль.
- [x] N3. Убран env-список reasoning-архитектур; новые типы моделей
      добавляются data-модулем семейства (`ReasoningDefault`); профиль
      по-прежнему переопределяет reasoning/sampling.
- [x] N4. Фильтр зарезервированных токенов-заглушек `<SPECIAL_n>`: только
      маркеры, объявленные активным chat-шаблоном, остаются видимыми; поток
      удерживает возможный хвост маркера и пишет факт фильтрации в worker-лог.
      Именованные маркеры шаблона (`<think>`, tool и др.) не затрагиваются.
      Проверка generic-фикстурами, не привязанными к железу.
- [x] N5. RPC: различать занятую раскладку и потерю узла; не делать
      бессмысленный local fallback; сохранять автоматический возврат узла.
      R1125 добавляет `summary.state` (busy/idle/unavailable/down/restarting)
      из worker RPC-лога. Существующие R885/R1095 уже сохраняют занятого
      донора и не делают локальный retry без подтверждённого плана; тесты
      `TestR1095_RPCFailureWithoutLocalPlanFailsFast`, `TestR901_*` зелёные.
      Автоматика layout не менялась — факт проверяем по будущим worker-логам.
      R1125-код готов, но в собранный r1124 не входит: образ r1125 не
      пересобирался (полная CUDA-сборка не выполнялась).
- [x] N6. WebUI/API профиля: нужные модельные настройки (без R840) уже есть в
      профиле; исправлена таблица рекомендаций сэмплинга.
- [x] N7. Generic-тесты, документация, CHANGELOG и релизная подготовка для
      ручной проверки на другом хосте. Тесты/доки/CHANGELOG зелёные; образы
      `r1124` собраны, пакет переноса — `dist/second-stand-r1124/`. Живой
      прогон и разбор N5 — на стороне оператора.

## Аудит env (R1124)

Удалены из env/кода:

- `CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE` — глобальный R840, больше не нужен;
- `CPPWORKER_REASONING_ARCHS` — env-список под имена моделей больше не читается.

Модельное поведение задаётся профилем (API/WebUI): уже существующие
`enableReasoning` и `recommendedSampling` + data-модули `internal/modelfamily`.
Остальные env (`CPPWORKER_ENABLE_REASONING`, бюджеты reasoning, history-compact,
tools-thinking и т.п.) — общеворкерные операции/умолчания, не привязанные к
конкретному имени модели. Прямых `Getenv` с именами моделей в коде воркера нет.
При добавлении нового типа модели используется data-модуль семейства, а не
новая env-переменная.

## Инварианты

- В env не задаётся поведение конкретной модели.
- Глобальные модельные подмены (включая R840) не возвращаются.
- Модельное поведение задаётся профилем модели через API/WebUI; воркер
  получает его через `profileSyncer`.
- `modelfamily` — данные/способности семейства; `cppbackend` — загрузка и
  геометрия; универсальный парсер/фильтр — общий.
- Ошибки RPC и спецтокены фиксируются с `request_id`, моделью и узлом.
- Никаких привязок к конкретной видеокарте/хосту; живой прогон делает
  оператор на своём хосте, результат смотрим по worker/RPC-логам.
- Второй стенд не трогается без отдельного окна/решения.

## Артефакты

- текущий диагноз: зарезервированный `<SPECIAL_n>` проходил в видимый ответ;
  RPC-состояние узла требует worker-логов, а не догадок по одному TCP-пробнику;
- проверка на живом хосте — оператором вручную; смотрим только worker/RPC-логи,
  без prompt/request-текста и без привязки к конкретной модели или железу;
- unit-тесты generic: фильтр маркеров, диагностический архив, семейства,
  steward env/документации.

## R1125: локальный прогон

- r1125-образы собраны (CUDA 12.8.0, arch 75;86;120, коммит образа
  `874bf11e`), теги r1125 записаны в `.env`/`.env.example`/манифест.
- Локальный `ol-stack` пересоздан на r1125; RPC-раскладка не включалась.
- Проверено: Qwen3-4B non-stream/stream/tools, Nemotron-3-Nano-4B с
  thinking; потоковый ответ — 3 корректных NDJSON-кадра; tool-call
  `get_weather(city=Moscow)` распознан; модель, получившая задание выдать
  `<SPECIAL_30>`, вернула пустой content, а worker записал ровно одну строку
  `R1124: reserved SPECIAL marker filtered from model output`.
- Worker bundle: `TEXT-REDACTED.txt`, `last-prompt.json` с
  `text_redacted=true`, `rpc-server-log.json` с `summary.state=disabled`;
  `prompt-last.txt`/`request-last.json` в архив не попали.
- Замечание: локальный `.env` всё ещё задаёт `CPPWORKER_DEBUG_PROMPT_FILE` и
  `CPPWORKER_DEBUG_REQUEST_FILE`; файлы дампа лежат на диске воркера, но в
  архив без `LB_ALLOW_SENSITIVE_LOG_TEXT=1` не включаются. Это кандидат на
  удаление/ограничение в R1126.

## R1126: архитектурные остатки и объём изменений

Сделано на текущем этапе:

- data-driven фильтр спецтокенов: C-мост перечисляет special-token тексты
  словаря; воркер оставляет упомянутые шаблоном и вырезает остальные;
  fallback `<SPECIAL_n>` сохранён. Изменено 7 файлов,
  +375/−47 строк (включая unit-тесты и C).
- WebUI RPC-состояние: `/config` отдаёт `rpcServerSummary`, карточка узла
  показывает `summary.state` (busy/idle/unavailable/down/restarting/etc.)
  вместо `listening=false` → «порт открывается»; RU/EN i18n и тесты
  рендера/обратной совместимости добавлены.
- Reasoning-name данные: 36 фрагментов из `cmd/cppworker` перенесены в
  `internal/modelfamily/reasoning_names.go`; `IsReasoningModel` читает
  data-модуль, старый `ReasoningArchPrefixes` оставлен только как view.
- Onboarding семейств: в `docs/architecture/model-families.md` добавлен
  формальный чек-лист «границы → data-модуль → профиль → фикстуры →
  слабая модель → docs/C++ parity».
- Release r1126: образы `balancer/webui/cppworker` собраны
  (identity `41089037`), локальный `ol-stack` пересоздан. Живой прогон:
  non-stream/stream/tools `/api/chat`, non-stream `/v1/chat/completions`,
  Nemotron think; streaming summary `chat_parse=true`, event
  `chat_parse_active` для `/api/chat` и `/v1/chat/completions`; логи —
  `dist/r1126-local-test/`.

Осталось (обязательные остатки, не только прогоны):

1. Единый парсер ответа: non-stream `/api/chat` и `/v1/chat/completions`,
   streaming plain `/api/chat` и streaming `/v1/chat/completions` уже идут
   через структурный `common_chat_session` (R1126/R1127) с legacy-fallback.
   R1127: streaming `/v1/chat/completions` переведён на
   `writeOpenAIStructuredChatStreamR1127` (с legacy-fallback); живая проверка
   plain/tools прошла, `chat_parse_active` для `/v1/chat/completions` есть.
   R1128 удалил мёртвый `writeChatStreamResponse`/`finishChatStream`; legacy
   writer OpenAI остаётся только fallback'ом для шаблонов без PEG-парсера.
   Осталось: completion-поверхности (`/v1/completions`, `/api/generate`) и
   проверка, можно ли убрать legacy OpenAI writer после периода совместимости.
   Каналы сведены к одному контракту, fallback — только при недоступном
   PEG-парсере.
2. Профиль/API/WebUI вместо глобальных env-переключателей: 36
   reasoning-фрагментов перенесены в `internal/modelfamily/reasoning_names.go`
   (R1126). R1129/R1130/R1131 перевели в `Config`/API/WebUI:
   `chatParseEnabled`, `toolsThinking`, `toolsStreamContent`, `historyCompact`,
   `toolLoopLimit`, `defaultNPredictReasoning`, `reasoningMinNPredict`,
   `reasoningFallbackWithoutThinking`, `maxNPredict`, `reasoningTokenBudget`,
   `maxNCtx`, `reasoningBudgetMessage` (runtime-override главнее env).
   Осталось: прочие behavior-env, load/GPU defaults и protocol-marker
   fallback-списки; env оставить bootstrap/секретами.
3. Политика текста: убрать/ограничить старый opt-in
   `LB_ALLOW_SENSITIVE_LOG_TEXT` и дампы prompt/request из диагностического
   контура (сейчас r1125 их по-прежнему умеет включать; в архив без флага не
   кладёт).
4. R840 удалён полностью (R1128), включая `chatTemplateOverride` в C/Go API.

Оценка кода воркера (на 2026-12-25, без `c/llama.cpp`):

- `cmd/cppworker`: ~52,3 тыс. строк production Go + ~46,3 тыс. тестов;
- `internal/cppbackend`: ~21,7 тыс. production Go + ~17,5 тыс. тестов;
- `c/bridge`: ~8,0 тыс. C/H + ~5,0 тыс. Go-обёрток;
- `internal/modelfamily`: ~0,7 тыс. production Go + 0,2 тыс. тестов;
- суммарно ~80 тыс. production Go + ~64 тыс. Go-тестов + 8 тыс. C/H.

R1124+R1125 изменили 31 файл воркера: +727/−310 строк всего, из них
23 production-файла +460/−175 (менее 1% production-кода). Новых runtime-
зависимостей нет; бинарник/`rpc-server`/CUDA-замыкание не изменились.
Оценка оставшихся архитектурных работ до полного парсера/профиля —
примерно 5–10% production-кода воркера (точнее после декомпозиции парсера).
Для нативного развёртывания это не меняет состав пакета; для C++-воркера
(R1118) перечисленные пункты — новые parity-требования: фильтр спецтокенов,
`/rpc-server/log` + summary, профиль/reasoning-default, единый парсер.
R1116/R1117/R1119 остаются в силе; крупный Go-only рефакторинг парсера
целесообразно синхронизировать с C++-паритетом, чтобы не реализовывать его
дважды.
