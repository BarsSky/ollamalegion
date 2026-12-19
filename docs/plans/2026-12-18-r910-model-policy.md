# R910: параметры моделей, владение чатами и ёмкость (2026-12-18)

Статус: ядро R910 поставлено; локальный closeout продолжается в цели
`goal-9d0a48fe-a1f7-4499-83d9-f009a9f1f420`.

## 1. Поставленное ядро

- Auto-load по запросу: единый `ResolvedLoadSpec` и `LoadSources`, приоритет
  `request → pinned/default profile → built-in defaults`; клиентская автозагрузка
  с `parallel=1`, явным batched и окном на клиента.
- Встроенные дефолты балансера для `batchSize`, `gpuLayers`, `flashAttn`,
  `useMmap`, `kvCacheType`; автозагрузка больше не зависит от этих env-дефолтов.
- Per-chat владение: устойчивый `ChatKey`, claim после успешной загрузки,
  owner-only reasoning, owner-shape с reload и защитой от reload-loop, lease и
  `model-owners.json` (атомарная запись, lease не чаще раза в минуту, shutdown).
- Ручное управление владельцем: API `POST /api/v1/model-ownership`
  (`assign|release|shape`), Monitor-бейдж/кнопки/форма shape.
- Ёмкость: свободная подходящая копия первой, очередь к занятой, idle-reclaim с
  защитой активного lease, owner-gated window reload, структурированные
  `blocking[]` с `param/requested/available/preferred`.
- R71/R501 сохраняют операторские лимиты; R901 передаёт batched явно; R909-
  исправление `maxModels` не даёт heartbeat-эху вернуть старый лимит.
- Диагностика decision/owner/chat/load provenance, Monitor с раскрываемыми
  чатами; документация и схема model-policy.
- R628: `internal/balancer/proxy.go` (1469), `llamacpp_backend_helpers.go`
  (1465), `webui/js/modules/reference-page.js` (1412),
  `gguf-detail-settings.js` (1499) — ниже порога 1500 непустых строк; вынесены
  `proxy_interceptors.go`, `llamacpp_backend_helpers_autoload.go` и общие
  render-helper'ы `reference-page-helpers.js` (коммит `7df3061a`).
  R909 follow-up: после loaded-панели `gguf-renderer-detail-render.js` вырос до
  1695 строк, и полный Go-набор поймал новый giant-файл; отрисовка
  loading/loaded-карточек перенесена в фабрику `gguf-detail-models.js`.
  Сейчас 1485/1343 непустых строк соответственно; R628-страж снова зелёный.
  Черновик формы re-export вынесен в `gguf-reexport-draft.js`, чтобы
  `gguf-reexport.js` остался на 1497 непустых строках (подключён до основного
  модуля).
- Qwen/Cline: PEG-парсер переведён на text-mode без special-маркеров, batched-
  декодирование сохраняет special-токены; крэш-регрессия в C++. Образ
  `cppworker:gpu-r910.7`.

## 2. Локальный closeout (текущая цель)

- [x] R628: разложить четыре файла и вернуть зелёный Go-набор (`7df3061a`).
- [x] R910: добавить раздел в `CHANGELOG.md` и этот план (`b02a28ef`).
- [x] Собрать и выкатить локальный стек `balancer:r910.13` /
  `webui:r910.13` + `cppworker:gpu-r910.7`; Monitor/root открываются в Edge,
  shape-модалка содержит 6 полей, live-check `model-owners.json` на `r910.13`
  загружает и снимает владельца.
- [x] Финальный локальный выкат R909-follow-up: `balancer:r910.14` /
  `webui:r910.14` (commit `f3c7f454`), контейнеры пересозданы и healthy;
  Playwright smoke 12/12, Monitor/root browser-check без pageErrors, shape-API
  400/409 на новом образе.
- [x] Финальный выкат после удаления snapshot-модуля: `webui:r910.15`
  (commit `cd6c9938`), `ol-stack-webui` healthy, balancer остаётся `r910.14`;
  новый `/js/modules/gguf-form-drafts.js` — 200, старый form-state — 404;
  live Playwright smoke 12/12.
- [x] Выкат после удаления guard-era status: `webui:r910.16` (commit `07b36593`);
  старый `/js/modules/gguf-refresh-status.js` — 404, `ol-stack-webui` healthy,
  live smoke 12/12.
- [x] Финальный выкат после удаления legacy guard-модулей: `webui:r910.17`
  (commit `3a4de431`), `ol-stack-webui` healthy, balancer `r910.14`;
  `settings-form-drafts.js` — 200, `safe-form.js`/`form-dirty.js`/
  `refresh-guard.js` — 404; live smoke 12/12, settings live-check 10/10.
- [x] Локальный Docker Desktop после рестарта: direct-host порты 18079–18081
  восстановлены, `:18092` восстановлен рестартом cppworker; WebUI `:18083` и
  reverse-proxy API работают. Live Playwright smoke через Edge — 12/12 шагов
  (в консоли остаются pre-login 401 `/api/v1/i18n` и 405
  `/api/v1/media/jobs?backend=mediaworker` — вне R910).
- [x] R909 UI: вкладка Image-моделей и HF-поиск переведены в UIState
  (`d1a70e0e`), HF-фильтр задачи — `caef02c9`; секции «Настроек» и свёрнутые
  блоки диагностики — `d00376ef`. GGUF detail shell (`gguf-detail-shell.jsx` +
  `gguf-detail-store.js`) постоянно владеет панелью; перенесены About,
  Downloads, HF, Re-export, Models, Loaded и Settings (keyed-карточки; live-
  блоки параметров обновляются без подмены input-узлов; settings-загрузчики
  стартуют один раз на новый DOM), refresh-кнопка делегирована; добавлен
  UIState-черновик формы Image-теста, черновик мастера per-model профиля
  (`cppWorker.profileWizardDraft.*`, включая advanced-поля), черновик
  редактора image-профиля (`imageProfile.draft.*`), черновик формы
  image-бэкенда (`imageBackends.editorDraft.*`), черновик политики
  image-ресурсов (`imagePolicy.formDraft`), черновик формы Media
  (`media.formDraft`), черновик формы GGUF re-export
  (`gguf.reexportDraft`, слой `gguf-reexport-draft.js`), сортировка и фильтр
  таблицы бэкендов Monitor (`monitor.backendsSort`, `monitor.backendsFilter`;
  фильтр реально подключён в `init.js`), черновик «Поделиться моделью»
  (`modelShare.formDraft.*`) и снят focus-заслон `RefreshGuard` для keyed-
  страницы `gguf` в `refreshPage` (на тот момент; затем общие guard-модули
  удалены полностью), выбранный бэкенд и фильтры истории «Тестов»
  (`tests.selectedBackend`, `tests.historyProblems`, `tests.historySession`),
  а также выборы backend/model/asset «Анимации»
  (`unimate.selectedBackend`, `unimate.selectedModel`, `unimate.selectedAsset`).
  Special snapshot/restore-модуль GGUF (R688/R689), guard-era
  `gguf-refresh-status.js`, строка `#ggufAutoStatus` и мёртвые ключи
  `gguf.auto.*` удалены. Удалены и общие `safe-form.js`, `form-dirty.js`,
  `refresh-guard.js` вместе с подключением в `index.html`: поля основной формы
  «Настроек» владеют значением через `settings-form-drafts.js` +
  `settings.formDraft`, legacy-таблицы перешли на прямой/keyed-рендер, а
  страничных focus/dirty-заслонов в `app-data.js` больше нет. Для глобального
  тумблера AutoTune добавлен `autotune.globalDraft`. Устаревшие guard-тесты
  заменены `settings-form-drafts-r909.test.js`; полный WebUI — 211/211.
- [x] Оставшиеся эффективные модель-зависимые env-дефолты клиентской
  автозагрузки вынесены во встроенные значения: `placementPolicy=auto`,
  `offload_kqv=true`, `rope_scaling_type=none`, YaRN `1/1/32/1`; warmup-payload
  получает те же значения. Hardware/runtime env оставлен, граница описана в §8.
  Pre-existing gap C-моста (`rope_freq_base/scale`, `rope_scaling_factor`,
  `rms_norm_eps` не прокидываются) зафиксирован отдельно и в этот шаг не входит.
- [x] Финальные полные ворота, сборка, схема/документация после удаления
  legacy guard-модулей. На коде `3a4de431` WebUI `r910.17`: полный Go-набор,
  211 WebUI-наборов, `run-checks.ps1` (6 Go-пакетов, 103 JS-набора, CUDA
  self-test, 3 ворот), static-ворота, live-smoke 12/12 и settings live-check
  10/10 — зелёные.

## 3. Проверено

- `go test -tags llama_stub ./...` — зелёный после R628 и переноса loaded-
  панели, включая `./tests` (R628-страж, R222-страж admin-кнопок).
- `scripts/run-checks.ps1` — 6 Go-пакетов, 103 JS-набора, CUDA-арки self-test,
  i18n-scan / verify-doc-pairs / verify-docs-complete — зелёные. Static-ворота:
  IIFE-export (225 файлов), assets (171), WebUI i18n keys, docs claims,
  ctx-contract — зелёные; i18n-scan 469/471 (бюджет).
- `node scripts/run-webui-tests.js --quiet` — 211/211 (guard-тесты заменены
  `settings-form-drafts-r909.test.js`).
- `i18n-scan`: 469/471 (бюджет); `verify-doc-pairs` / `verify-docs-complete` —
  без новых проблем (известные baseline-долги отфильтрованы); assets,
  WebUI i18n keys, docs claims и IIFE-export guard — зелёные.
- `node scripts/build-webui-modern.js` — бандл пересобран; `verify:webui-modern`
  и `verify:webui-detail` — зелёные. `go build -tags llama_stub ./...` — OK
  (нативная сборка C-моста без llama.h в окружении не запускалась).
- Живые R910-проверки: shape-API (400/409), `model-owners.json` (загрузка и
  release в контейнере `r910.13`); Edge browser-check Monitor/root без
  pageErrors, shape-модалка содержит 6 полей; `verify:webui-modern` зелёный.
- Финальный локальный выкат R909-follow-up: `webui:r910.14` /
  `balancer:r910.14` (identity `f3c7f454`), direct-host smoke 12/12; live-код
  содержит новые UIState-модули, shape-API на новом образе — 400/409.
- После удаления snapshot-модуля: `webui:r910.15` (identity `cd6c9938`);
  `ol-stack-webui` healthy, `gguf-form-drafts.js` 200 / старый form-state 404;
  live smoke 12/12.
- После удаления guard-era status: `webui:r910.16` (identity `07b36593`);
  `gguf-refresh-status.js` 404, live smoke 12/12.
- После удаления legacy guard-модулей: `webui:r910.17` (identity `3a4de431`);
  `settings-form-drafts.js` 200, `safe-form.js`/`form-dirty.js`/
  `refresh-guard.js` 404; live smoke 12/12; settings live-check 10/10.
  Полный Go-набор — зелёный; WebUI — 211/211; `run-checks.ps1` — зелёный;
  static-ворота (IIFE 223, assets 169, i18n keys, docs claims, ctx-contract) —
  зелёные; i18n-scan 469/471; i18n-dead-keys 0 из 3035.
- Образы `balancer:r910.13`, `webui:r910.13`, `cppworker:gpu-r910.7` собраны
  и выкачены в локальный стек; direct-host API-порты после Docker Desktop
  restart требуют отдельной проверки (reverse-proxy WebUI работает).

## 4. Вне объёма

- Второй стенд и реальная приёмка Qwen4/Cline/OpenWebUI.
- R908 `on`-калибровка (пока `soft`; нужны независимые данные).
- Owner `num_ctx`/`parallel`, автоматический подбор параметров под свободную
  копию, ручной выбор слоёв по донорам, lease-приоритет и авто-владелец
  предзагруженной копии, функциональная переработка «Обдува по хостам».
- Прежний отложенный долг не считается выполненным, если он не закрыт выше.

## 5. R909 item 4 — закрыт

- GGUF special snapshot/restore-модуль (`gguf-detail-form-state.js`) и guard-era
  `gguf-refresh-status.js` удалены; GGUF больше не зависит от общих заслонов.
- Общие `safe-form.js`, `form-dirty.js`, `refresh-guard.js` удалены. Поля
  основной формы «Настроек» владеют значением через `settings-form-drafts.js`
  (`settings.formDraft`); страничные заслоны в `app-data.js` и `app.js`
  удалены; fallback-таблицы `app-models`/`settings-registry`/`autotune`
  переведены на прямой/keyed рендер. `config-io` пишет поля напрямую.
- Устаревшие guard-тесты заменены `settings-form-drafts-r909.test.js`;
  `autotune.globalDraft` покрывает глобальный тумблер, не входящий в saveSettings.
