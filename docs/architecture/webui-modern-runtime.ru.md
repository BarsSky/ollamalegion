# WebUI: архитектура отображения и обновления (R909)

## Что было не так

До R909 обновление страниц было устроено так:

1. `fetchQueue`, `fetchQueueDetails`, `fetchQueueHistory` (и аналогичные
   источники) обновляли общий объект `data` и **сами** вызывали
   `refreshPage(...)`. За один 5-секундный тик одна страница могла быть
   перерисована несколько раз.
2. Рендеры (`backendsPage`, `sessionsPage`, `renderLogs`, `queuePage` и др.)
   присваивали `innerHTML` целиком. Узлы строк, раскрытые панели, `<details>`,
   scroll и введённые значения — всё это исчезало.
3. Состояние строки привязывалось к индексу (`be-row-${idx}`), а серверные
   списки (`/api/v1/cluster`, агенты, сессии) обходили map без сортировки.
   Поэтому при следующем опросе строки могли перескочить, а раскрытое
   состояние — «переехать» на другую сущность.
4. Точечные заслоны (`RefreshGuard`, `FormDirty`, `SafeForm`, GGUF-снимки
   состояния) лечили отдельные поля, но не меняли контракт: новый виджет или
   новая страница снова ломались.

Вывод: проблема не в частоте опроса, а в том, что **серверные данные, UI-state
и DOM были связаны через пересоздание разметки**.

## Целевая архитектура

- **Server state** — Query-кэш (TanStack Query): ключи ресурсов, фоновый
  refetch, `isFetching` отдельно от `isPending`, структурное разделение
  ответов, отмена/версия запросов. В WebUI-бандл входят Preact и
  `@tanstack/preact-query`.
- **UI state** — отдельно от сервера: раскрытые ID строк/секций, вкладка,
  сортировка, фильтр, выбранный элемент, scroll. Для страницы очереди он пока
  не нужен; для бэкендов и системных логов используются keyed Preact-острова
  с внешними store (лог — поток WebSocket, бэкенды — уже отфильтрованный
  legacy-слоем снимок). Очередь, агенты и сессии уже полностью на Query-слое;
  модели, логи, бэкенды и левый список GGUF — keyed Preact-острова.
- **View layer** — Preact-компоненты с ключами по стабильному ID сущности
  (`backend:<id>`, `queue:<session/position>`, `log:<id>`). Опрос обновляет
  только изменившиеся значения; DOM-строка и её состояние не пересоздаются.
- **Системные события** — legacy-shell публикует `ollama:app-ready`,
  `ollama:page-change`; новый рантайм сообщает, какими страницами он владеет.
  Старый `refreshPage` эти страницы не трогает.
- **Серверные списки** — детерминированный порядок и стабильные ID. В R909
  отсортированы backend-список cluster, агенты и сессии.
- **Опрос** — один Query на ресурс; интервал зависит от активной страницы и
  глобального переключателя auto-refresh; скрытая вкладка не опрашивается.
  `DataRefresh` публикует `ollama:auth-change`, и Query-страницы выключают
  `enabled`/`refetchInterval` при истёкшей сессии, чтобы не было 401-шторма.
  Backend-события `ws-message` инвалидируют активные
  `agents`/`queue`/`sessions` сразу; polling остаётся fallback. Legacy-страницы
  `backends`/`models` тоже получают отложенный refresh по WebSocket-событию,
  не дожидаясь таймера; логи остаются событийными через
  `addLog`/`addProxyLog`. Ревизия снимка кластера и content ETag уже есть;
  WebUI шлёт `If-None-Match` и обрабатывает 304, не пропуская обогащение
  конфигурации.

## Этапы

### Этап 0 — остановить причину падений длинных промптов (сделано)

- `BatchedScheduler` режет prefill по `n_batch`, учитывает суммарный бюджет
  активных сессий, сэмплирует только на финальном чанке.
- C-мост проверяет `batch.n_tokens > ctx_n_batch` и возвращает ошибку вместо
  `GGML_ASSERT`/SIGABRT.
- Тесты: 25 057-токенный prompt при `n_batch=1024`; две одновременные сессии;
  малый prompt и неиспользованный остаток бюджета.

### Этап 1 — фундамент WebUI-рантайма (сделано)

- Сборка `scripts/build-webui-modern.js` → `webui/js/modules/modern-ui.js`
  (Preact + TanStack Query). Docker-образ остаётся offline.
- `webui/src/modern/runtime.js`: событийный мост, `QueryClient`,
  `usePageRuntime`, `usePageQuery`, политика интервала.
- `window.ModernUI`: `ownsPage`, `refreshPage`, общий `queryClient`.
- Legacy-shell: `ollama:app-ready`, `ollama:page-change`, отказ от
  перерисовки перенесённых страниц, проброс кнопки «Обновить».

### Этап 2 — очередь, агенты, сессии, модели, логи и бэкенды (сделано)

- Один Query для `queue/stats`, `queue/details` только для легаси-режима.
- Стабильные ключи строк, отсутствие page-wide `innerHTML`.
- Legacy `fetchQueueDetails`/`fetchQueueHistory` отключены для мигрированной
  страницы; `fetchQueue` не дублирует запрос, когда очередь активна.
- Агенты переведены на Query-страницу: `['agents','stats']` — единственный
  источник, Preact владеет `#agentsTableBody` и тремя счётчиками, legacy
  `fetchAgents()` отключён. Каркас таблицы/модалка деталей остались legacy.
- Сессии переведены на Query-страницу `['sessions','list']`: Preact владеет
  `#sessionsTableBody`, обновляет dashboard-метрики и зеркалит `data.sessions`
  для ещё не мигрированного дашборда. Legacy `fetchSessions()` отключён на
  открытой странице сессий; поиск остаётся DOM-фильтром и повторно применяется
  после commit.
- Системные логи вынесены в keyed Preact-остров: `renderLogs()` передаёт снимок
  в `logs-store`, строки получают стабильный ключ по содержимому, раскрытое
  сообщение и `<details>` полей переживают новые записи и смену фильтра.
  Вкладки/фильтры/экспорт пока остаются legacy-элементами страницы.
- Бэкенды вынесены в keyed Preact-таблицу: `backendsPage()` передаёт
  отфильтрованный/отсортированный снимок в `backends-store`, `Renderers.backendsRow`
  остаётся единственным источником HTML ячеек, а раскрытые ID строк и DOM-узлы
  `<tr>` переживают следующий опрос. Legacy-заголовок и фильтры не менялись.
- Модели вынесены в keyed Preact-сетку: `modelsPage()` передаёт снимок
  `{models, backendMap}` в `models-store`, карточки ключуются по
  `backend + model`, содержимое строит `Renderers.modelCardData`. После каждого
  commit компонент заново применяет legacy-сортировку, поиск и bulk-тулбар;
  выбранные модели и DOM-узел карточки переживают опрос.
- Browser-smoke проверяет DOM-идентичность строк очереди после опроса,
  обновление Query-страницы агентов без потери `<tr>` и счётчиков, паузу
  polling при истёкшей сессии и WS-инвалидацию агентов, сохранение строк и
  поиска сессий, раскрытой строки бэкенда, а также сохранение раскрытого лога
  и открытых полей после вставки новой записи. Для моделей проверяются
  keyed-карточки, выбор, сортировка, поиск и их восстановление после F5.

### Этап 3 — GGUF, settings и формы (в работе; левый список бэкендов keyed, detail/settings/forms ещё остаются)

Цель: убрать пересоздание панелей/полей и потерю раскрытого/прокрутки на
оставшихся страницах, где жалоба воспроизводится буквально.

- Левый список бэкендов GGUF теперь keyed по backend ID
  (`gguf-backends-list.jsx` + `gguf-backends-store.js`); `updateBackendsList()`
  передаёт видимые бэкенды в остров, legacy `renderBackendsList()` остаётся
  fallback'ом без ModernUI.
- Черновики формы деталей GGUF (по backend, поля, изменённые оператором)
  сохраняются в `UIState` (`gguf.formDraft`) через `gguf-form-drafts.js`;
  успешное сохранение очищает черновик backend. Special snapshot/restore-модуль
  R688/R689 удалён, поэтому GGUF больше не зависит от `RefreshGuard`,
  `FormDirty` и `SafeForm`; остаётся только помощник черновика/раскрытых секций.
- Реестр «горячих» настроек теперь рисует keyed-строки и keyed-поля
  `input`/`select` Preact-островом (`hot-settings-panel.jsx` +
  `settings-registry-store.js`); SettingsRegistry остаётся владельцем
  данных/действий и зовёт `ModernUI.settingsRegistry.refresh()`. Fallback без
  ModernUI рисует строки напрямую и восстанавливает UIState-черновики
  (`settings.drafts`); focus/dirty-заслона больше нет.
- Форма настроек GGUF-бэкенда теперь рисует верхнеуровневые `<details>`-секции
  с key по `data-acc`, а внутри секций — keyed-строки `.gguf-acc-body`
  (`gguf-settings-form.jsx` + `gguf-settings-form-store.js`). Спиннер/статус
  загрузки живут отдельно от формы, поэтому reload/автообновление не стирают
  уже нарисованные секции; раскрытые оператором секции переживают keyed-рендер,
  кнопки перепривязываются после обновлений.
- Появился общий keyed detail shell GGUF (`gguf-detail-shell.jsx` +
  `gguf-detail-store.js`): он постоянно владеет `#ggufDetailPanel`, header/tabs
  получает из legacy-рендера, а содержимое — через keyed-payload. Перенесены
  панели `about` (две колонки секций `donor/gpu/host/worker/models/access`),
  `downloads` (keyed-секции `active/history/orphans`), `hf` (search-инпут
  рисуется Preact-компонентом и синхронизируется с legacy state; результаты и
  файлы — keyed-секции `results/files`), `reexport` (keyed-хост
  `#ggufReexportHost`, в который монтируется опциональный модуль ре-экспорта),
  `models` (keyed-карточки моделей на диске + стабильный host редактора
  параметров; введённые значения переживают авто-обновление, состояние
  раскрытых редакторов хранится в `gguf.modelCardsOpen`), `loaded` (keyed-
  карточки загруженных моделей; read-only блоки «Действующие значения»/
  подсказки обновляются без замены input-узлов) и `settings` (keyed-каркас;
  backend-options форма и профили инициализируются один раз на новый DOM через
  `afterModernSettingsMountR910`, без дублей на каждом тике). Авто-обновление
  меняет только изменившиеся секции, заголовок и вкладки перерисовываются
  внутри острова. При legacy-состояниях (загрузка/ошибка/неизвестная панель)
  остров снимается до legacy-рендера. Кнопка «Обновить бэкенд» переведена на
  делегированный обработчик, чтобы переживать пересборку header.
- Карточки per-model профилей теперь keyed по имени модели
  (`cpp-profiles-list.jsx` + `cpp-profiles-store.js`); CppWorkerParams остаётся
  владельцем данных/действий и использует делегированный клик по списку.
- Override-список AutoTune по моделям теперь keyed по имени модели
  (`autotune-per-model-list.jsx` + `autotune-store.js`); локальный выбор
  оператора переживает серверные refresh без legacy focus-заслона.
- Таблица лимитов бэкендов (`#backendLimitsBody`) теперь keyed по id бэкенда
  (`backend-limits-rows.jsx` + `backend-limits-store.js`); локальные правки
  полей переживают refresh настроек и в modern-режиме больше не зависят от
  `RefreshGuard`. Все GGUF detail panes (`about/models/loaded/downloads/hf/
  settings/reexport`) теперь принадлежат keyed shell; special snapshot/restore-
  модуль GGUF (`gguf-form-drafts.js` держит только черновики/раскрытые секции)
  и guard-era `gguf-refresh-status.js` удалены. Общие legacy-заслоны
  `SafeForm`/`FormDirty`/`RefreshGuard` удалены из WebUI: поля основной формы
  «Настроек» владеют значением через `settings-form-drafts.js` +
  `settings.formDraft`, legacy-таблицы перешли на прямой/keyed-рендер, а
  страничных focus/dirty-заслонов в `app-data.js` больше нет.
- Модели уже используют keyed-карточки и сохраняют выбор/сортировку/поиск;
  агенты и сессии уже на Query; у логов и бэкендов HTML-рендер списка остался
  только как fallback без ModernUI.

### Этап 4 — формы, таблицы и UI-state store

- Черновики формы по ключу сущности; серверный ответ не перетирает dirty-поле.
- Раскрытые ряды/логи, открытые поля логов, выбор моделей (sessionStorage) и
  сортировка/поиск моделей (localStorage) уже переживают F5. Legacy-страницы
  имеют `window.UIState` с тем же префиксом `ollamalegion.ui.v1.`: вкладка,
  поиск, фильтр задач и черновик HF-поиска Image-моделей, секции «Настроек»,
  свёрнутые блоки диагностики, вкладка/фильтры/поиск GGUF, вкладка и фильтры
  логов, черновики hot-settings, Reference, backend-merge, virtual-models,
  training, лимитов бэкендов и AutoTune. Черновик формы Image-теста
  (`imageTest.formDraft`), черновик мастера per-model профиля
  (`cppWorker.profileWizardDraft.<model|__new__>`), черновик редактора
  image-профиля (`imageProfile.draft.<name>` / `.new.<name|__new__>`), черновик
  формы image-бэкенда (`imageBackends.editorDraft.<id|__new__>`), черновик
  политики image-ресурсов (`imagePolicy.formDraft`), черновик формы Media
  (`media.formDraft`, включая backend/model/format), черновик формы GGUF
  re-export (`gguf.reexportDraft`), а также сортировка и фильтр таблицы
  бэкендов Monitor (`monitor.backendsSort`, `monitor.backendsFilter`), выбор
  целей/overwrite в «Поделиться моделью» (`modelShare.formDraft.<backendId|model>`)
  выбранный бэкенд/фильтры истории «Тестов» (`tests.selectedBackend`,
  `tests.historyProblems`, `tests.historySession`), а также выборы backend/
  model/asset страницы «Анимация» (`unimate.selectedBackend`,
  `unimate.selectedModel`, `unimate.selectedAsset`) также хранятся в UIState.
  Основная форма «Настроек» использует стабильные поля и `settings.formDraft`;
  известные вкладки, фильтры и черновики форм теперь в этом слое.
- Живые метрики обновляют ячейки, не меняя порядок; сортировка по метрике —
  только по явному выбору оператора, с гистерезисом.
- Зависимость корректности от `RefreshGuard`, `FormDirty`, `SafeForm` снята:
  модули удалены, поля основной формы «Настроек» и `settings-ui` используют
  `settings-form-drafts.js` + стабильные id, keyed-острова владеют строками.

### Этап 5 — query-инвалидация и серверные версии

- WebSocket/SSE-события инвалидируют ключи Query, polling — fallback.
  Backend-события (`backend_add`, `status_change`, `limits_change`,
  `reconfigure_request`, AutoTune reload) инвалидируют
  `agents`/`queue`/`sessions` с дебаунсом. Legacy-страницы backends/models
  получают refresh по WebSocket (`scheduleLegacyPageRefresh`), логи идут
  потоком `/ws/logs`; polling остаётся fallback при недоступном WebSocket.
- Backend `/api/v1/cluster` возвращает монотонный `snapshotRevision`,
  выдаваемый вместе с чтением снимка; WebUI отбрасывает более старые ответы
  до и после обогащения, включая устаревшие ошибки. Ответ также несёт content
  `ETag` (ревизия и верхний timestamp исключены); `Api.cluster()` кэширует
  тело, шлёт `If-None-Match`, а 304 возвращает закэшированное тело и при этом
  продолжает обновлять конфигурацию из `/api/v1/backends`.
- Один запрос на ресурс; при необходимости — объединённый snapshot для
  дашборда.

## Критерии приёмки

- Открытая строка/секция остаётся открытой после 3–5 циклов опроса;
  раскрытый лог и его scroll сохраняются.
- Ввод в поле, фокус и каретка не теряются; сервер обновляет остальные поля.
- При смене порядка источников DOM-строки сохраняют идентичность; порядок
  меняется только по правилам UI.
- Устаревший ответ не откатывает более свежие данные.
- В одном тике нет нескольких полных перерисовок одной страницы.
- `go test -tags llama_stub ./...` и `npm run test:webui` зелёные.

## Файлы

- `webui/src/modern/` — исходники рантайма и пилота.
- `scripts/build-webui-modern.js` — сборка бандла.
- `webui/tests/modern-runtime-r909.test.js` — контракт рантайма.
- `scripts/verify-modern-ui-r909.js` — browser-smoke (очередь, агенты, сессии, модели, бэкенды, логи).
- `webui/src/modern/README.md` — краткая инструкция и правила для новых страниц.
