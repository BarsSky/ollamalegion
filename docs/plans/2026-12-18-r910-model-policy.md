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
- Qwen/Cline: PEG-парсер переведён на text-mode без special-маркеров, batched-
  декодирование сохраняет special-токены; крэш-регрессия в C++. Образ
  `cppworker:gpu-r910.7`.

## 2. Локальный closeout (текущая цель)

- [x] R628: разложить четыре файла и вернуть зелёный Go-набор.
- [x] R910: добавить раздел в `CHANGELOG.md` и этот план.
- [ ] Локальный стек: выкатить `balancer:r910.12`/`webui:r910.12` +
  `cppworker:gpu-r910.7`, выполнить browser-smoke и живые проверки shape/
  ownership/persistence/Monitor.
- [ ] R909 UI: остальные GGUF detail panes, формы параметров модели, оставшиеся
  вкладки/фильтры/черновики в UI-state, special snapshot/restore-модули,
  legacy-заслоны.
- [ ] Оставшиеся модель-зависимые env-дефолты auto-load: вынести во встроенные
  значения/профили с тестами; hardware/runtime env оставить и документировать
  границу.
- [ ] Финальные полные ворота, сборка, схема/документация.

## 3. Проверено

- `go test -tags llama_stub ./...` — зелёный после R628 (`7df3061a`), включая
  `./tests`.
- `node scripts/run-webui-tests.js --quiet` — 212/212.
- `i18n-scan`: 469/471 (бюджет); `verify-doc-pairs` / `verify-docs-complete` —
  без новых проблем (известные baseline-долги отфильтрованы); assets,
  WebUI i18n keys и docs claims — зелёные.
- Живые R910-проверки: shape-API (400/409), `model-owners.json` (загрузка и
  release в контейнере); образы `balancer:r910.12`, `webui:r910.12`,
  `cppworker:gpu-r910.7` собраны.

## 4. Вне объёма

- Второй стенд и реальная приёмка Qwen4/Cline/OpenWebUI.
- R908 `on`-калибровка (пока `soft`; нужны независимые данные).
- Owner `num_ctx`/`parallel`, автоматический подбор параметров под свободную
  копию, ручной выбор слоёв по донорам, lease-приоритет и авто-владелец
  предзагруженной копии, функциональная переработка «Обдува по хостам».
- Прежний отложенный долг не считается выполненным, если он не закрыт выше.
