# R1061 — per-backend runtime policy из WebUI

**Статус:** этап 1 выполнен и раскатан. Цель — управлять не только
`assistantPolicy` (R1049), но и явными настройками бэкенда, которые сейчас
живут только в env воркера: предохранители/подсказки не должны требовать
пересоздания контейнера.

## 1. Что входит в этап 1

- единый `RuntimePolicy`:
  - `assistantPolicy`: `off|strict`;
  - `toolLoopGuard`: `mode` (`on|shadow|off`) + `limit` (1..50);
  - `clientGuidance`: `on|off`; пусто = env default;
- sidecar `runtime-overrides/assistant-policy.json`: формат расширен
  обратносовместимо; старые записи `{mode}` читаются как раньше;
- API `GET/PUT/POST/DELETE /api/v1/backends/{id}/runtime-policy`;
- WebUI: существующая карточка помощника дополнена контролами R776 и
  client guidance;
- заголовок `X-OllamaLegion-Runtime-Policy` (base64url JSON) из балансера
  в воркер; worker применяет override к конкретному запросу, env остаётся
  fallback;
- входящий клиентский заголовок policy вырезается балансером.

## 2. Границы

- R776 `shadow` — только логирование/трасса, вызовы не блокируются.
- R776 `off` отключает предохранитель; это операторское решение, не root fix.
- R887 и R898 в этап 1 не входят; R887 будет отдельным этапом.
- R1049 остаётся совместимым: старый `/assistant-policy` и UI-кнопка работают,
  новые поля при этом не теряются.
- Никаких Cline-специфичных правил в core не добавляется.

## 3. Чек-лист

- [x] Shared-типы `RuntimePolicy`, header encode/decode, нормализация значений.
- [x] Расширен sidecar-загрузчик; старые записи читаются без миграции файла.
- [x] `Proxy` storage и зеркалирование `AssistantPolicy`; API использует
  `runtimePolicy` и сохраняет его.
- [x] API `GET/PUT/POST/DELETE /runtime-policy` + валидация.
- [x] Заголовок policy на пути балансер→воркер; клиентский заголовок
  вырезается.
- [x] Worker: per-request R776 mode/limit и clientGuidance override с env
  fallback.
- [x] WebUI: поля R776 mode/limit, clientGuidance, save/reset.
- [x] Unit/API/UI tests для новых полей.
- [x] Полные тесты и docs gates.
  `go test -tags llama_stub ./pkg/types ./internal/runtimeoverrides
  ./internal/balancer ./internal/api ./cmd/cppworker -count=1` — OK;
  `node scripts/run-webui-tests.js --quiet` — OK; docs pairs/complete/claims — 0.
- [x] Раскатка balancer/webui/worker и live-проверка из WebUI/API.
  Раскатаны `balancer:r1061`, `webui:r1061`,
  `cppworker:gpu-muse15-cd2112-r1061` — healthy. Live: POST runtime-policy
  установил `shadow/limit=1 + clientGuidance=off`; worker залогировал
  `R1061: R776 tool-loop guard would trip (shadow)` и не заблокировал вызов;
  policy восстановлена в `strict`; `/api/v1/backends` отдаёт `runtimePolicy`.
- [x] CHANGELOG/README обновлены, коммит этапа.

## 4. Проверка

Ожидаемые тесты:

- `go test -tags llama_stub ./pkg/types ./internal/runtimeoverrides ./internal/balancer ./internal/api ./cmd/cppworker`
- `node scripts/run-webui-tests.js --quiet`
- docs gates: `verify-doc-pairs.py`, `verify-docs-complete.py`, `check_docs_claims.py`
- live: изменить policy в WebUI/API, выполнить запрос к бэкенду, проверить в
  логе/prompt, что R776 и guidance применились без рестарта worker.

## 5. Ссылки

- [AGENTS.md](../../AGENTS.md)
- [Agent Tool Contract (RU)](../architecture/agent-protocol-contract.ru.md)
- [Feature switches](../architecture/feature-switches.ru.md)
- [Предыдущий план R1052](2026-12-21-agent-protocol-rules.ru.md)
