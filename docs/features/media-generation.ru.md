# Медиа-генерация (музыка/3D): медиа-бэкенд `media_gen`

> **Версия:** 1.2 (2026-11-27) · **Статус:** бэкенд интегрирован (тип,
> маршрутизация, саморегистрация, профиль compose `media`, гейт VRAM, страница
> WebUI, счётчики в метриках и Monitor); слой движков собран — каталог,
> HTTP-адаптер, фейковый движок и ACE-Step-совместимый python-мок, сами движки
> ACE-Step/Hunyuan3D выключены до сборки их образов
> **Связанные документы:** [`media-engines.ru.md`](media-engines.ru.md) (каталог
> движков и протокол `http_json`), [`2026-11-25-finetune-and-media-backends.md`](../plans/2026-11-25-finetune-and-media-backends.md) (план и экономика), [`image-generation.ru.md`](image-generation.ru.md) (шаблон класса бэкендов), [`backend-type-isolation.ru.md`](../architecture/backend-type-isolation.ru.md) (правило «явный признак запроса»), [`gguf-reexport.ru.md`](../operations/gguf-reexport.ru.md) (прецедент опционального профиля)

## 1. Что это

`media_gen` — отдельный класс бэкендов для генерации **музыки и 3D**. Он не имеет
ничего общего с текстовым пулом: свой порт (18096), свой каталог моделей, свой
async-контракт. Текст и картинки на него не попадают, и наоборот — маршрутизация
только по явному признаку пути.

Внутри воркера два слоя: **контракт задания** (очередь, прогресс, отмена,
артефакты — этот документ) и **слой движков** (какой движок считает и как он общается
с воркером — [`media-engines.ru.md`](media-engines.ru.md)). Второй слой добавлен,
чтобы движок можно было заменить правкой каталога, а не кода воркера.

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
| `GET /api/media/engines` | движки с живой health-пробой (диагностика) |
| `POST /api/media/engines/{id}/load\|unload` | загрузка/выгрузка модели (501, если движок не управляет) |

Поле `model` понимает четыре записи — `движок/модель`, id модели, id движка или
пусто (модель по умолчанию). Неизвестная модель — `400` с перечнем доступного, без
молчаливой подмены. Подробности и протокол общения с движком —
[`media-engines.ru.md`](media-engines.ru.md) §3–§4.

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
| `GET /api/v1/media/backends` | список бэкендов `media_gen` (id, host, mediaPort, status) **и `requests`** — счётчики пула |
| `GET /api/v1/media/capabilities?backend=` | движки/лимиты выбранного бэкенда |
| `GET /api/v1/media/engines?backend=` | диагностика движков: живая health-проба (`ready`/`unreachable`/`disabled` + текст ошибки). Синхронная (2 с на движок), поэтому её дёргает страница, а не каждый тик |
| `POST /api/v1/media/jobs?backend=` | постановка задания → `202` |
| `GET /api/v1/media/jobs/{id}?backend=` | статус, прогресс, артефакты |
| `DELETE /api/v1/media/jobs/{id}?backend=` | отмена |
| `GET /api/v1/media/artifacts/{job}/{name}?backend=` | файл результата (Range) |

Без `?backend=` берётся первый здоровый `media_gen`; явный id проверяется на тип
(опечатка не отправит медиа-запрос в текстовый воркер). Эти ручки под
`AuthMiddleware` + `RateLimitMiddleware`, как image-поверхность.

Поле `requests` в ответе `GET /api/v1/media/backends` — те же счётчики, что
отдаёт `GET /api/v1/metrics` → `media.requests` и `GET /api/v1/cluster` →
`media.requests`: это ОДИН снимок (`balancer.MediaStatsSnapshot`), а не три копии.
Страница «Медиа» и Monitor читают его и подписывают одной строкой (см. §5).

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
| `MEDIA_ENGINE_CATALOG` | `config/media-engine-catalog.json` в образе | путь к каталогу движков; без каталога воркер поднимается на встроенной синтетике (`source: builtin`) |
| `MEDIA_ACE_STEP_TOKEN`, `MEDIA_HUNYUAN3D_TOKEN` | пусто | токены движков; имена переменных объявлены в каталоге полем `tokenEnv` |

Артефакты лежат в named volume `ol-media-artifacts` (`/app/data/media` в
контейнере): переживают пересоздание и не раздувают слой образа.

## 5. Ограничения текущей фазы

- **Настоящих движков нет.** Работает синтетический движок (валидные WAV/GLB):
  он доказывает контракт, очередь, отмену, артефакты и весь путь через слой
  движков. ACE-Step 1.5 (музыка) и Hunyuan3D (3D) объявлены в каталоге
  (`config/media-engine-catalog.json`) и **выключены** до сборки их образов
  (фазы B0/C0); включение — `enabled: true` и поднятый движок, без правок кода.
- **VRAM-гейт есть.** `balancing.media` + `types.DecideMediaVRAM`: балансер берёт
  оценку из `limits.vramEstimateMb` в `capabilities` воркера и отказывает до
  запуска прогона (`503` с `required_mb/free_mb/headroom_mb`), а занятую карту
  придерживает локом (`429 media_gpu_busy`). На одной карте медиа-воркер и
  текстовый инференс одновременно не уживаются — это по-прежнему надо разносить
  профилями.
  **Свободная VRAM: живой дефект и фикс (2026-11-28).** Гейт искал свободную
  память по `host` медиа-бэкенда, а в контейнерном стенде host'ы разные
  (`cppworker-gpu`, `imageworker`, `mediaworker`) при одной карте — сосед не
  находился, VRAM была «неизвестна», и гейт молча пропускал всё. Добавлен
  fallback одного устройства (`imageResources.poolFreeVRAM`): если все свежие
  метрики называют ОДИН GPU UUID — берётся минимум свободного по ним, источник
  `gpu:<uuid>`; два и более UUID — «не знаем» (мягкий гейт). Проверено живьём на
  стенде: оценка 8000 МБ при 6.8 ГБ свободных → `503 insufficient_vram`
  (`free_source: gpu:GPU-6f8d…`), оценка 4000 МБ → `202` + задание `completed`.
  Для ACE-Step `vramMb` теперь **факт замера самого движка** — **6500 МБ**
  (пик по карте 7347 на 8 ГБ минус фон рабочего стола ~900; см.
  `media-engines.ru.md` §7.1, B1): фон гейт уже вычитает из свободной VRAM, и
  складывать его в потребность значило бы считать дважды — живой прогон получал
  `503` при реально работающей конфигурации. С запасом 512 (`balancing.media`
  в конфиге стенда) на свободной карте гейт пропускает; с дефолтным 1024 —
  отклоняет, и это арифметика запаса, а не дефект.
- **Страница WebUI есть** («Медиа», RU/EN, гейт по наличию `media_gen`):
  список бэкендов, строка счётчиков (§5 ниже), форма задания, статус, результат.
  Аудио (wav/flac/mp3) **слушается в браузере** плеером, 3D отдаётся ссылкой;
  имя файла берётся из карточки задания (`artifacts[].name`), а не угадывается по
  формату — движок вправе назвать его иначе (для форматов ACE-Step догадка
  `output.wav` давала 404 на готовый результат). **Выбор движка и модели есть**
  (`webui/js/modules/media-page.js`):
  список строится из `GET /api/v1/media/capabilities`, сгруппирован по движкам,
  выключенные движки видны как `disabled` с пометкой (их модели выбрать нельзя —
  но видно, что они объявлены). Выбор уходит в задание как `движок/модель`, а
  форматы в форме ограничены тем, что умеет выбранная модель (ACE-Step:
  wav/flac/mp3, mesh-движок: glb) — иначе запрос формата, которого у модели нет,
  возвращал бы `400` уже после отправки. **Видно и живое состояние движка**: форма
  читает `GET /api/v1/media/engines` (админ-прокси, токен воркера подставляет
  сервер) и помечает движок «не отвечает» с текстом ошибки пробы — это третье
  состояние, которого нет в `capabilities` («объявлен/выключен»). Имя артефакта
  считается по формату
  (`output.flac`, `output.mp3`): до этой правки страница всегда открывала
  `output.wav` и показывала 404 на готовый результат ACE-Step.
- **Метрики видны в трёх местах, источник один.** Счётчики медиа-запросов
  (`total/ok/failed/rejected`) отдаются в `GET /api/v1/media/backends`
  (`requests`), в `GET /api/v1/metrics` (`media.requests` + `media.gate` —
  политика гейта и число удерживаемых локов карт) и в `GET /api/v1/cluster`
  (`media.requests`; Monitor берёт числа из этого ответа, без второго запроса).
  Страница «Медиа» рисует строку «Запросы: всего · успешно · ошибок ·
  отклонено» под списком бэкендов, Monitor — панель «🎵 Запросы медиа-бэкендов»,
  которая появляется только при наличии `media_gen`.
  `rejected` растёт по **обеим** веткам гейта: занятая карта (`429
  media_gpu_busy`) и нехватка VRAM (`503`). До этой правки вторая ветка не
  считалась — самый частый на 8 ГБ отказ не попадал в числа.
  Метрик по движкам в метриках пула нет; они есть у самих движков —
  `GET /api/media/engines` (и админ-прокси `/api/v1/media/engines`): `runs`,
  `failed`, `avgMs`, `lastErrorCode`. Счётчик пула и счётчик движка — разные
  вопросы: первый «сколько запросов прошло», второй «какой движок и по какому
  коду падает» (`media-engines.ru.md` §10).
- **Отмена в полёте зависит от движка.** Для синтетики отмена работает; движок
  объявляет `cancelGenerating`, и если он не умеет прерывать расчёт, клиенту это
  видно в `capabilities` (подробности — `media-engines.ru.md` §4.3).

## 6. Диагностика

```bash
# здоровье и версия воркера
curl -s http://localhost:18096/health
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/version

# что умеет: движки, модели, лимиты. Поле source говорит, на чём воркер
# поднялся: builtin (синтетика) или catalog:<путь>
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/media/capabilities | jq .

# движки и их живая health-проба (ready | unreachable | disabled)
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/media/engines | jq .

# запись бэкенда и её статус
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/backends \
  | jq '.backends[] | select(.type=="media_gen")'
```

Живые проверки без Docker и без GPU:

```powershell
# контракт воркера на синтетике (10 проверок)
powershell -ExecutionPolicy Bypass -File scripts\media-e2e-smoke.ps1
# сквозная интеграция: воркер → балансер → /v1/media/*, счётчики в метриках (16 проверок)
powershell -ExecutionPolicy Bypass -File scripts\media-balancer-e2e-smoke.ps1
# слой движков: воркер → внешний HTTP-движок (14 проверок)
powershell -ExecutionPolicy Bypass -File scripts\media-engines-e2e-smoke.ps1
# контракт движка на PYTHON-моке без GPU (11 проверок): не-потоковый ответ,
# done без артефактов, 501 на /load, отмена в полёте
powershell -ExecutionPolicy Bypass -File scripts\media-engines-mock-e2e-smoke.ps1
# МОСТ к настоящему ACE-Step 1.5 (13 проверок, без GPU и весов)
powershell -ExecutionPolicy Bypass -File scripts\media-engines-ace-step-e2e-smoke.ps1

# страница «Медиа»: список движков/моделей, форматы выбора, имя артефакта (8 проверок)
node webui/tests/media-page-models.test.js
```

## 7. Дальше (фазы B1/C1)

1. Замер ACE-Step 1.5 на карте (фаза B0): мост к их REST API уже собран и
   проверен без GPU (`tools/ace-step-bridge`, `media-engines.ru.md` §7.1);
   осталось поднять настоящий движок, сверить `vramMb` с `nvidia-smi` и включить
   `enabled: true` в каталоге. Код воркера при этом не меняется.
2. Метрики по движкам: счётчики прогонов уже есть (§5, `media-engines.ru.md`
   §10); осталось гистограмма по кодам за период, разрез по моделям и RPS.
3. Живой статус движка в форме уже есть (§5); осталось показывать в очереди
   заданий, каким движком/моделью оно считалось (сейчас — только `model` в
   карточке задания, без явной колонки).
4. 3D: образ Hunyuan3D, включение каталогом, превью через `<model-viewer>`.
   Внимание: у Hunyuan3D-2.1 нет REST API (только Gradio + Python-API внутри
   репозитория), а shape-модель требует ≥10 ГБ VRAM — на 8 ГБ стенда нужен
   меньший вариант или offload, это открытый вопрос плана §8.
