# Медиа-генерация (музыка/3D): медиа-бэкенд `media_gen`

> **Версия:** 1.0 (2026-11-25) · **Статус:** костяк интегрирован (тип, маршрутизация,
> саморегистрация, профиль compose `media`); движки подключаются на фазах B1/C1
> **Связанные документы:** [`2026-11-25-finetune-and-media-backends.md`](../plans/2026-11-25-finetune-and-media-backends.md) (план и экономика), [`image-generation.ru.md`](image-generation.ru.md) (шаблон класса бэкендов), [`backend-type-isolation.ru.md`](../architecture/backend-type-isolation.ru.md) (правило «явный признак запроса»), [`gguf-reexport.ru.md`](../operations/gguf-reexport.ru.md) (прецедент опционального профиля)

## 1. Что это

`media_gen` — отдельный класс бэкендов для генерации **музыки и 3D**. Он не имеет
ничего общего с текстовым пулом: свой порт (18096), свой каталог моделей, свой
async-контракт. Текст и картинки на него не попадают, и наоборот — маршрутизация
только по явному признаку пути.

| Поверхность | Порт | Пути | Кто ходит |
|---|---|---|---|
| Клиентская | 18080 (универсальный прокси) | `/v1/media/*` | скрипты, агенты, будущий WebUI |
| Нативная | 18096 (воркер) | `/api/media/*` | балансер, диагностика |
| Админ | 18081 | `/api/v1/backends` | регистрация и список бэкендов |

`/v1/media/X` на балансере переписывается в `/api/media/X` на воркере — у воркера
**одна** поверхность, а не две.

## 2. Регистрация бэкенда

Воркер регистрируется сам (как `sdworker`/`cppworker`): `POST /api/v1/backends` с
`backendType=media_gen`, `mediaPort=18096`, меткой `auto-registered`. Живость
дальше проверяет health-check балансера по `GET /health` на этом порту.

Ручная регистрация (если автозапуск выключен):

```bash
curl -X POST http://localhost:18081/api/v1/backends \
  -H "Content-Type: application/json" -H "X-API-Token: $TOKEN" \
  -d '{"id":"media-1","name":"media worker","host":"192.0.2.30","mediaPort":18096,"backendType":"media_gen"}'
```

Проверка:

```bash
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/backends \
  | jq '.backends[] | select(.type=="media_gen") | {id,status,mediaPort,media}'
```

## 3. Контракт заданий

| Метод и путь | Что делает |
|---|---|
| `POST /v1/media/jobs` (или `/api/media/jobs`) | поставить задание: `{"model":"...","format":"wav|glb","steps":N}` → `202 {id,state}` |
| `GET /v1/media/jobs/{id}` | статус, прогресс, артефакты |
| `DELETE /v1/media/jobs/{id}` | отмена: `queued` мгновенно, `running` — по контексту задания |
| `GET /v1/media/artifacts/{id}/{name}` | файл (WAV/GLB/JSON), Range поддерживается |
| `GET /v1/media/capabilities` | движки, модели, лимиты, форматы |

Пример сквозного прогона через балансер:

```bash
TOKEN=...; LB=http://localhost:18080
JOB=$(curl -s -X POST "$LB/v1/media/jobs" -H "X-API-Token: $TOKEN" \
  -H 'Content-Type: application/json' -d '{"format":"wav","steps":3}' | jq -r .id)
curl -s -H "X-API-Token: $TOKEN" "$LB/v1/media/jobs/$JOB" | jq '{state,progress}'
curl -s -H "X-API-Token: $TOKEN" -o out.wav "$LB/v1/media/artifacts/$JOB/output.wav"
```

Ошибки — в конверте `{"error":{"code","message"}}`: `media_backend_unavailable`
(нет здорового media_gen), `queue_full` (429), `job_finished` (409 при отмене
завершённого), `unauthorized` (401 без токена).

### 3.1 Админ-поверхность для WebUI

Браузер ходит **сессией** WebUI, а токена воркера в нём нет (R222). Поэтому у
страницы есть отдельная серверная поверхность: балансер принимает сессию и сам
подставляет токен воркера.

| Метод и путь | Что делает |
|---|---|
| `GET /api/v1/media/backends` | список бэкендов `media_gen` (id, host, mediaPort, status) |
| `GET /api/v1/media/capabilities?backend=` | движки/лимиты выбранного бэкенда |
| `POST /api/v1/media/jobs?backend=` | постановка задания → `202` |
| `GET /api/v1/media/jobs/{id}?backend=` | статус, прогресс, артефакты |
| `DELETE /api/v1/media/jobs/{id}?backend=` | отмена |
| `GET /api/v1/media/artifacts/{job}/{name}?backend=` | файл результата (Range) |

Без `?backend=` берётся первый здоровый `media_gen`; явный id проверяется на тип
(опечатка не отправит медиа-запрос в текстовый воркер). Эти ручки под
`AuthMiddleware` + `RateLimitMiddleware`, как image-поверхность.

## 4. Профиль compose `media`

Сервис `mediaworker` объявлен в `deployments/docker-compose.stack.yml` с профилем
`media` — **и ни одним другим**. Профиль `full` не меняется: включение только
явное.

```bash
# стенд + медиа-модуль
docker compose -f deployments/docker-compose.stack.yml --profile full --profile media up -d
# только модуль
docker compose -f deployments/docker-compose.stack.yml --profile media up -d
# выключить (том с артефактами сохраняется)
docker compose -f deployments/docker-compose.stack.yml --profile media down
```

| Переменная (`deployments/.env`) | По умолчанию | Смысл |
|---|---|---|
| `MEDIA_WORKER_TAG` | `dev` | тег образа; выпуск пишет `release-all.ps1` |
| `MEDIA_PORT_HOST` | 18096 | внешний порт воркера (внутри всегда 18096, loopback) |
| `MEDIA_ADVERTISE_HOST` | `BACKEND_HOST` → `mediaworker` | адрес, под которым воркер виден балансеру |
| `MEDIA_BACKEND_ID` | `mediaworker` | id записи в балансере |
| `MEDIA_MAX_JOBS` | 8 | максимум одновременных заданий |
| `MEDIA_BALANCER_TOKEN` | токен стека | токен для регистрации/вызовов |
| `MEDIA_REGISTER_DISABLE` | false | выключить саморегистрацию |

Артефакты лежат в named volume `ol-media-artifacts` (`/app/data/media` в
контейнере): переживают пересоздание и не раздувают слой образа.

## 5. Ограничения текущей фазы

- **Движков нет.** Работает синтетический генератор (валидные WAV/GLB) — он
  доказывает контракт, очередь, отмену и артефакты. ACE-Step 1.5 (музыка) и
  Hunyuan3D (3D) подключаются отдельными образами на фазах B1/C1 и не меняют
  контракт.
- **Нет VRAM-гейта и сосуществования с текстом.** На одной карте запускать
  медиа-воркер и текстовый инференс одновременно нельзя — 8 ГБ не хватит на
  «9B Q4 + движок». Гейт `balancing.media` — фаза B1.
- **Нет страницы WebUI.** Управление — через API (`/api/v1/backends`) и curl;
  страница и пункт меню появятся после стабилизации параллельной разработки
  (правка `webui/index.html`, i18n и visual-базлайнов).
- **Нет метрик в Monitor.** Счётчики медиа-запросов — фаза B1 вместе с гейтом.
- **Отмена в полёте** зависит от движка: пока задание синтетическое, отмена
  работает; у реального движка (ACE-Step) она может быть недоступна — честно
  сообщать `cancel_generating: false` в capabilities.

## 6. Диагностика

```bash
# здоровье и версия воркера
curl -s http://localhost:18096/health
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/version

# что умеет и какие лимиты
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/media/capabilities | jq .

# запись бэкенда и её статус
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/backends \
  | jq '.backends[] | select(.type=="media_gen")'
```

Живые проверки без Docker и без GPU:

```powershell
# контракт воркера (10 проверок)
powershell -ExecutionPolicy Bypass -File scripts\media-e2e-smoke.ps1
# сквозная интеграция: воркер → балансер → /v1/media/* (9 проверок)
powershell -ExecutionPolicy Bypass -File scripts\media-balancer-e2e-smoke.ps1
```

## 7. Дальше (фазы B1/C1)

1. Адаптер ACE-Step 1.5: питон-движок в отдельном образе, воркер зовёт его по HTTP;
   каталог движков JSON, чтобы второй движок был правкой каталога.
2. Гейт VRAM/сосуществования (`balancing.media`, копия `image_policy`) и метрики
   в Monitor.
3. Страница WebUI «Медиа-модели»: очередь, плеер, превью GLB — по образцу
   `image-page.js`, гейт по наличию `media_gen`.
4. 3D: Hunyuan3D-адаптер и превью через `<model-viewer>`.
