# WebUI modern runtime (R909)

Целевая архитектура WebUI — **Preact + TanStack Query** с ключевым рендером по
стабильным ID и разделением серверного и UI-состояния. Старый vanilla-слой пока
остаётся для неперенесённых страниц.

## Сборка

Исходники лежат здесь, а готовый classic-IIFE бандл —
`webui/js/modules/modern-ui.js`. Docker-образ WebUI остаётся offline: он
копирует готовый `webui/js`, а не запускает npm.

```bash
npm install                  # devDependencies: preact, @tanstack/preact-query, esbuild
npm run build:webui          # собрать webui/js/modules/modern-ui.js
npm run verify:webui-modern  # опциональный browser-smoke (нужен Edge/Chromium)
npm run verify:webui-detail  # опциональный browser-check keyed About/Downloads/HF-панелей
```

`modern-ui.js` коммитится вместе с исходниками. После правок в `src/modern/*`
бандл нужно пересобрать.

## Что уже перенесено

- `queue` — пилот: один Query-слой вместо нескольких `refreshPage('queue')`,
  стабильные ключи строк, отсутствие page-wide `innerHTML` на каждом опросе.
- **Агенты** — Query-страница: каркас (metric-card + table) остаётся legacy,
  Preact владеет `#agentsTableBody` и числами карточек; единственный источник
  данных — `['agents','stats']`, legacy `fetchAgents()` для этой страницы
  отключён. Строки keyed по `agent.id`, заголовок таблицы не менялся.
- **Бэкенды** — keyed-таблица: `backendsPage()` передаёт уже
  отфильтрованный список в store, строки идентифицируются по `backend.id`,
  раскрытые `data-expand`-детали хранятся в UI-состоянии компонента.
  Содержимое ячеек по-прежнему строит `Renderers.backendsRow`; страница больше
  не пересобирает `tbody.innerHTML` на каждом опросе.
- **Модели** — keyed-карточки: `modelsPage()` передаёт снимок
  `{models, backendMap}` в `models-store`, карточки ключуются по
  `backend + model`, содержимое строит `Renderers.modelCardData`. После каждого
  commit компонент заново применяет текущие сортировку, поиск и bulk-тулбар из
  legacy-слоя; выбор и DOM-узел карточки переживают опрос.
- **Сессии** — Query-страница: `['sessions','list']` — источник строк и
  dashboard-счётчиков; legacy `fetchSessions()` отключён только на открытой
  странице сессий. Preact владеет `#sessionsTableBody`, строки keyed по
  `session.id`; поиск остаётся legacy DOM-фильтром и повторно применяется
  после каждого commit компонента.
- **GGUF detail shell** — постоянный keyed-остров (`gguf-detail-shell.jsx` +
  `gguf-detail-store.js`) владеет `#ggufDetailPanel`; уже перенесены панели
  `about` (keyed-секции), `downloads` (keyed active/history/orphans), `hf`
  (search-инпут в Preact, keyed results/files), `reexport` (keyed-хост
  опционального модуля), `models` (keyed-карточки диска + стабильный host
  редактора параметров, `gguf.modelCardsOpen`), `loaded` (keyed-карточки
  загруженных моделей; live-блоки «Действующие значения» обновляются без замены
  input-узлов) и `settings` (keyed-каркас; форма/профили инициализируются
  `afterModernSettingsMountR910` один раз на новый DOM). header/tabs и
  содержимое обновляются через store, DOM keyed-секций переживает
  авто-обновление, а legacy-состояния снимают остров до legacy-рендера.
- **Системные логи** — Preact-остров внутри legacy-страницы: `renderLogs()`
  больше не пересобирает `#logsContainer`, а кладёт снимок в logs-store;
  строки keyed по содержимому, раскрытое сообщение и открытый блок «поля»
  переживают новые записи и смену фильтра. Вкладки/экспорт/фильтры пока
  остаются у legacy-слоя.
- **UI-state store** — раскрытые строки бэкендов и раскрытые сообщения/поля
  логов хранятся в `createPersistentSet()` (sessionStorage, fallback в памяти)
  и переживают не только опрос, но и F5 в той же вкладке. Выбор моделей
  (`bulkModels._selected`) сохраняется в sessionStorage, сортировка и поиск —
  в localStorage; это отдельный слой от Query/стор-снимков. Вкладка, HF-поиск
  и фильтр задачи Image-моделей, секции «Настроек» и свёрнутые блоки
  диагностики legacy-страниц перенесены в общий `window.UIState`
  (sessionStorage, префикс `ollamalegion.ui.v1.`) с миграцией старых
  localStorage-ключей.
- Legacy shell сообщает `ollama:page-change` / `ollama:app-ready`;
  `window.ModernUI.ownsPage(page)` не даёт старому рендереру перерисовать
  перенесённую страницу.
- Кнопка «Обновить» для modern-страницы инвалидирует её Query-ключ.
- Глобальный auto-refresh/пауза и скрытая вкладка управляют `refetchInterval`;
  истёкшая сессия (`DataRefresh.setAuthExpired` → `ollama:auth-change`)
  выключает `enabled`/интервал Query-страниц и возобновляет опрос после входа.
- `ws-message` backend-события (`backend_add/remove`, `status_change`,
  `limits_change`, `reconfigure_request`, AutoTune reload) инвалидируют
  активные Query `['agents']` и `['queue']` (с дебаунсом); polling остаётся
  fallback. Snake_case и camelCase нормализуются.
- `/api/v1/cluster`, `/api/v1/agents/stats`, `/api/v1/sessions` отдают
  детерминированный порядок по ID.

## Что дальше (этапы)

1. **GGUF / settings** — закрыто: все GGUF detail panes, включая `settings`,
   в keyed shell; special snapshot/restore-модуль и guard-era status удалены,
   GGUF не зависит от legacy-заслонов. Основная форма «Настроек» использует
   стабильные поля + `settings-form-drafts.js`.
2. **UI-state store (расширение)** — раскрытые логи/бэкенды, выбор моделей,
   сортировка и поиск уже переживают F5. Вкладки/фильтры/черновики форм и
   `settings.formDraft` перенесены в UIState.
3. **Query invalidation** — закрыто: backend-WS события инвалидируют
   `agents`/`queue`/`sessions`, legacy backends/models получают WS-refresh, логи
   идут потоком; `/api/v1/cluster` несёт `snapshotRevision` и `ETag`, polling —
   fallback.
4. **Legacy-заслоны** `RefreshGuard`/`FormDirty`/`SafeForm` удалены; страничных
   focus/dirty-заслонов в `app-data.js` больше нет.

## Правила для новых страниц

- Не использовать индекс массива как identity строки/карточки.
- Серверные REST-данные — в Query-кэше, UI-состояние — отдельно. Потоковые
  данные (логи WebSocket) идут через внешний store без повторного опроса.
- Фоновое обновление не должно показывать «Загрузка…» поверх уже показанных
  данных.
- Поля формы: значение сервера применяется только к незатронутому полю; dirty
  черновик переживает опрос.
- После перевода страницы — удалить её ветку из старых `renderers-*`, а не
  оставлять два рендерера рядом.
