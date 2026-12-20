# UniMate: сервис 3D-анимаций (`unimateworker` + `unimate-engine` + WebUI)

> **Версия:** 1.1 (2026-12-19, R911) · **Статус:** контракт, воркер, движок-мост,
> мок, WebUI и compose готовы; без GPU проверено на встроенной синтетике и
> Python-моке. 2026-12-19 локально подняты `unimateworker` и `unimate-engine`,
> реальный `preprocess` и GPU-прогон на RTX 3070 (8 ГБ) проверены на примере
> `Eagle.glb` из UniMate; межстендовая приёмка остаётся отдельной.
>
> **Связанные документы:** [план ТЗ](../plans/archive/2026-12-16-unimate-animation-service.ru.md),
> [media-engines.ru.md](media-engines.ru.md) (протокол `http_json`),
> [backend-type-isolation.ru.md](../architecture/backend-type-isolation.ru.md),
> [trainer-engines.ru.md](trainer-engines.ru.md) (очередь воркера).

## 1. Что это

```
клиент ──► балансер ──► unimateworker ──HTTP(http_json)──► unimate-engine ──► UniMate
 /v1/unimate/*            очередь, риги,                   /preprocess        rig_preprocess
 /api/v1/unimate/*        прогресс, отмена,                /generate          unimate.inference.sample
 (WebUI)                  артефакты                        /cancel            data_process.mesh_animation
                                                           /load /unload      .animate_motion
```

- **`unimateworker`** (`cmd/unimateworker`) - лёгкий Go-бинарник без cgo/GPU.
  Держит каталог движков, каталог ригов (активов), очередь заданий, прогресс,
  отмену, артефакты и саморегистрируется в балансере как `backendType: "unimate"`.
- **`unimate-engine`** - тяжёлый Python-образ (torch CUDA 12.4, bpy 4.0, UniMate).
  Работает по протоколу `http_json`. Образ и веса - отдельно от проекта стенда.
- **WebUI** - пункт меню «Анимация» (`#unimate`), страница
  `webui/js/modules/unimate-page.js`: выбор воркера/модели, загрузка и разметка
  рига, форма генерации с пресетами, задания с прогрессом/отменой/артефактами.

**Лицензия.** Код UniMate - MIT, чекпойнты `Linzhan/UniMate` - **CC BY-NC 4.0**
(некоммерческое использование). Это написано на странице WebUI и продублировано
в каталоге (`notices`, поле `license` моделей). Для коммерческого продукта
чекпойнты UniMate класть нельзя.

## 2. Проверенные факты UniMate

- Репозиторий https://github.com/Friedrich-M/UniMate, код MIT.
- Чекпойнты HuggingFace `Linzhan/UniMate`:
  - `unimate_uniml3d_f60_v3` - рекомендованный, любые скелеты, чекпойнт
    `checkpoints/checkpoint_step_150000.pt` (1.19 ГБ);
  - `unimate_mixamo_f60_v2` - гуманоиды, `checkpoint_step_120000.pt` (0.77 ГБ);
  - `unimate_truebones_f60_v2` - животные, `checkpoint_step_80000.pt` (0.77 ГБ).
- Текст-энкодер `google/flan-t5-base` скачивается HuggingFace при первом запуске.
- Окружение: Python 3.10, `torch==2.5.1+cu124`, `torchvision==0.20.1+cu124`,
  `transformers==5.16.1`, `numpy`, `einops`, `torchdiffeq`, `torch-geometric`,
  `accelerate`, `spacy`, `num2words`, `huggingface_hub`, `tyro`, `rich`,
  `loguru`, `imageio`, `imageio-ffmpeg`, `openai`, `google-genai`,
  `Motion` (git), `clip` (git), **`bpy==4.0.0`** (индекс Blender).
- Команды (из корня репозитория UniMate):
  - `python -m data_process.rig_preprocess run --input RIG --output_dir ASSET --no_review`;
  - `python -m unimate.inference.sample --exp_dir RUN --asset ASSET --prompt "..." --num_repetitions N --output_dir SAMPLES --batch_size 1 [--seed S] [--cfg_scale F]`;
  - `python -m data_process.mesh_animation.animate_motion --dataset_type general --anim_path MOTION.npy --char_path ASSET/<name>.glb --cond_path ASSET/cond.npy --output_dir OUT`.

## 3. Порты и поверхности

| Порт | Сервис | Примечание |
|---|---|---|
| 18080 / 18081 | балансер (клиентский / админ) | `LB_PORT`, `LB_ADMIN_PORT` |
| 18100 | `unimateworker` | `UnimatePort` / `DefaultUnimateWorkerPort` |
| 18101 | `unimate-engine` | адрес движка в каталоге, не бэкенд балансера |

Балансер:

- `/v1/unimate/*` - клиентская поверхность (переписывается в `/api/unimate/*`);
- `/api/unimate/*` - нативный контракт воркера;
- `/api/v1/unimate/*` - админ-поверхность WebUI (сессия/токен балансера,
  выбирает бэкенд по `?backend=` и подставляет токен воркера).

Тип `unimate` - ортогональный класс: не входит в `ModeBackendTypes` как
текстовый, не выбирается для `/api/generate` и `/v1/chat/*`, исключён из
default allowed types и VRAM-пулов текста. Health-check балансера - `GET /health`
воркера (без токена). VRAM-гейт балансера (`balancing.unimate`) читает
`limits.vramEstimateMb` из `capabilities`, свободную VRAM - из общих метрик
(imageResources/пула) и держит лок карты; при нехватке VRAM - `503` с числами,
при занятой карте - `409 unimate_gpu_busy`. Гейт не применяется к загрузке
рига, разметке, статусу, отмене и артефактам.

### 3.1 Машиночитаемый контракт (`GET /api/v1/unimate/contract`)

Для внешних агентов балансер публикует самодостаточный контракт на
админ-поверхности (та же аутентификация, что у остальных `/api/v1/*`). В нём
три поверхности (`/v1/unimate`, `/api/unimate`, `/api/v1/unimate`) с
фактическими base URL и портами, правила auth (`X-API-Token` на клиентских
вызовах при включённом auth; админ-токен/сессия на `/api/v1/*`; токен воркера
подставляет балансер), JSON-Schema инструментов `list_animation_rigs`,
`generate_animation` и `get_animation_job`, лимиты (prompt до 300 символов,
repetitions 1–4, seed по умолчанию 0, cfgScale 1–10 с дефолтом 3, форматы
`glb` и `glb+fbx`, один риг), коды ошибок и curl-примеры полного цикла.

Артефакты остаются аутентифицированными: внешний агент скачивает их через
`/v1/unimate/artifacts/{job}/{name}` с тем же клиентским токеном. Публичные
подписанные ссылки пока не реализованы; это открытое решение.

### 3.2 Инструменты для моделей балансера (вариант B, R953–R954)

Балансер сам объявляет и исполняет `list_animation_rigs`, `generate_animation`
и `get_animation_job` в чате — и на `/v1/chat/completions`, и на `/api/chat`
(включая generic-путь при включённом `LB_ONE_INFERENCE`). Инструменты
добавляются только при здоровом unimate-бэкенде, готовом движке/модели и
хотя бы одном размеченном риге. `LB_UNIMATE_TOOL_INJECT=auto` (по умолчанию)
объявляет их только клиентам, приславшим `tools[]`; `always` — всем; `off` —
никому. Если клиент уже объявил инструмент с тем же именем, балансер отступает.

`generate_animation` возвращает `jobId` сразу (асинхронный job), `get_animation_job`
читает статус/прогресс/артефакты. Токен воркера остаётся в заголовке запроса
балансера и не попадает в tool-результат. На втором ходе модели серверные
инструменты убираются, чтобы модель не зацикливалась на каталоге. Живой
live smoke на реальном воркере — отдельный следующий шаг.

## 4. Контракт воркера (`/api/unimate/*`)

Все ручки, кроме `/health`, требуют `X-API-Token` (пустой токен - dev-режим).
Ошибки: `{"error":{"code","message","hint"?}}`. Воркер переиспользует
`internal/genapi` и `internal/genjob`, добавляя форму карточки unimate
(`JobView`/`JobFilter`).

### 4.1 `GET /api/unimate/capabilities`

```json
{
  "source": "catalog:config/unimate-catalog.json",
  "surface": "/api/unimate",
  "kind": "unimate",
  "formats": {"motion": ["glb", "fbx", "png"]},
  "limits": {
    "maxActive": 4, "vramEstimateMb": 6000, "maxPromptChars": 300,
    "maxAssetMb": 150, "maxRepetitions": 4, "maxJointCount": 70
  },
  "engines": [{
    "id": "unimate-uniml3d", "kind": "motion", "protocol": "http_json",
    "status": "ready", "cancelGenerating": true, "lifecycle": false,
    "models": [{
      "id": "unimate_uniml3d_f60_v3", "formats": ["glb", "fbx", "png"],
      "vramEstimateMb": 6000, "maxFrames": 60, "frames": 60, "fps": 30,
      "license": "CC BY-NC 4.0", "default": true,
      "install": {"ready": false, "reason": "модель не установлена", "dir": "..."}
    }]
  }]
}
```

`status: disabled` означает движок, объявленный в каталоге, но выключенный
(`enabled` не раскрылся в true). `limits.vramEstimateMb` - максимум по
включённым моделям; его читает VRAM-гейт балансера. `maxFrames`/`frames` -
потолок 60 кадров UniMate, `fps` - 30.

### 4.2 Риги-активы

| Метод | Путь | Что делает |
|---|---|---|
| GET | `/api/unimate/assets` | список карточек, свежие первыми |
| POST | `/api/unimate/assets` | multipart `file=<rig>` (.glb/.gltf/.fbx), лимит `UNIMATE_ASSETS_MAX_MB`, число активов `UNIMATE_MAX_ASSETS` |
| GET | `/api/unimate/assets/{id}` | карточка |
| DELETE | `/api/unimate/assets/{id}` | удалить (409 `asset_in_use`, если на актив ссылается queued/running задание) |
| POST | `/api/unimate/assets/{id}/preprocess` | синхронная разметка; тело JSON (все поля необязательны): `annotation`, `faceR`, `faceL`, `noReview`, `engine` |
| GET | `/api/unimate/assets/{id}/files/{name}` | только `preview.png` и `summary.json`, с Range |

Карточка:

```json
{
  "id": "humanoid-3f2a", "name": "humanoid", "format": "glb",
  "status": "preprocessed", "joints": 20, "facePair": "Left/Right Thigh",
  "createdAt": "...", "updatedAt": "...", "bytes": 4828, "uploadName": "humanoid.glb",
  "rigName": "humanoid",
  "files": {"preview": "preview.png", "summary": "summary.json"},
  "summary": {"n_joints_export": 20, "n_joints": 20, "face_pair": {...}},
  "error": null
}
```

Статусы: `uploaded` → `preprocessing` → `preprocessed` | `failed`. При
`failed` карточка содержит `error: {code, message}`; HTTP-ответ разметки - 200
с этой карточкой, чтобы страница показала причину без второго запроса.
Неверный запрос (конфликт `annotation` с `faceR/faceL`, не парные `faceR/faceL`)
- 400. Неизвестный актив - 404. Идущая разметка - 409 `asset_busy`.

**Где выполняется `rig_preprocess`.** Воркер не содержит bpy, поэтому разметка
делегируется движку расширением протокола `http_json`: `POST /preprocess`.
Встроенная синтетика делает mock-разметку сама. Для реального движка это
единственный способ сохранить воркер лёгким и при этом получить настоящий
`cond.npy`/канонический GLB.

Каталог актива: `<assetsDir>/<id>/asset.json`, `upload.<ext>`, `cond.npy`,
`<name>.glb`, `preview.png`, `summary.json`, при необходимости `annotation.json`.
`cond.npy` и канонический GLB клиенту не отдаются; `preview.png` и
`summary.json` - отдаются (через админ-поверхность балансера - `/api/v1/unimate/...`).

**Предупреждение >70 суставов.** `UniMate` обучен на ограниченном числе
суставов (предел cond - 71, рекомендация - ≤70). Страница показывает
предупреждение `unimate.asset.jointWarning`; воркер не блокирует разметку, но
движок может отказать на инференсе - риг нужно упрощать.

### 4.3 Задания

`POST /api/unimate/jobs`:

```json
{
  "assetId": "humanoid-3f2a",
  "prompt": "An object walks forward.",
  "model": "unimate-uniml3d/unimate_uniml3d_f60_v3",
  "format": "glb+fbx",
  "numRepetitions": 1,
  "seed": 42,
  "cfgScale": 3.0,
  "autoPreprocess": false,
  "params": {}
}
```

- `prompt` обязателен, ≤300 символов после trim; **не логируется** (R761).
- `model` - пусто (первая включённая модель), `engine/model`, голое id модели
  или id движка. По умолчанию - первая включённая модель.
- `format`: `glb` (по умолчанию) или `glb+fbx`; превью PNG создаётся всегда.
  Неизвестный формат - 400 `bad_format`.
- `numRepetitions` 1..4, `seed` целое, `cfgScale` 1..10; иначе 400.
- `assetId` обязателен. Если актив не размечен - 409 `asset_not_preprocessed`
  (или `asset_busy`); с `autoPreprocess: true` воркер сам вызовет разметку
  перед инференсом. Неизвестный актив - 400 `asset_not_found` со списком
  доступных id.
- Если у модели объявлен `source` и веса не готовы по манифесту hfpull -
  503 `model_not_installed` до постановки в очередь.
- Очередь заполнена - **409** `queue_full` (`QueueFullStatus=409`), а не 429
  как у media/train.
- Неизвестная модель - 400 `model_unknown`; модель без нужного формата - 400
  `unsupported_format`.

Карточка задания (единая для POST/GET/списка/DELETE):

```json
{
  "id": "job-...", "status": "done", "stage": "animating", "progress": 100,
  "assetId": "humanoid-3f2a", "assetName": "humanoid",
  "model": "unimate_uniml3d_f60_v3", "engine": "unimate-uniml3d",
  "prompt": "...",
  "params": {"numRepetitions": 1, "seed": 42, "cfgScale": 3, "format": "glb+fbx"},
  "createdAt": "...", "startedAt": "...", "finishedAt": "...", "durationMs": 1234,
  "error": null,
  "artifacts": [{"name": "humanoid-walks-forward.glb", "format": "glb", "bytes": 5268}]
}
```

Статусы отображаются как `queued | running | done | failed | cancelled`
(внутренние состояния genjob остаются `completed/canceled`; преобразование -
`unimate.StatusName`/`JobView`). Стадии - `preprocess | sampling | animating`;
после завершения стадия показывается как `animating`. Ошибка - объект
`{code, message}` (код из `Error.Code()`/`EngineError`, например
`artifact_contract_violation`, `cuda_oom`, `preprocess_failed`).

Маршруты:

- `GET /api/unimate/jobs?status=<статус>` - список (до 100, свежие первыми);
  фильтр по отображаемому статусу (`done`, `cancelled`, ...);
- `GET /api/unimate/jobs/{id}` - карточка;
- `DELETE /api/unimate/jobs/{id}` - отмена: queued → cancelled; running →
  `canceling` + закрытие HTTP-соединения движка + вежливый `POST /cancel`;
- `GET /api/unimate/artifacts/{job}/{name}` - файл с Range.

Перед возвратом `done` воркер:

1. пересчитывает размеры артефактов с диска (а не верит числам движка);
2. проверяет, что пути артефактов лежат в каталоге задания;
3. требует обязательные форматы (glb; fbx при `glb+fbx`) и PNG-превью;
4. прогоняет `validate_glb` по каждому GLB: ровно один skin, анимация есть,
   все сэмплеры `LINEAR` (пустое значение = LINEAR), нет morph targets,
   есть POSITION и индексы, ссылки на accessors корректны.

Имя артефакта: `<assetName>-<slug-промпта>[-repN].<ext>`, где slug - первые
до 4 английских слов промпта, ведущие «An object» отбрасываются; при
`numRepetitions > 1` добавляется `-rep1`, `-rep2`, ... Тот же алгоритм в
`internal/unimate/names.go`, `tools/mock-unimate-engine/server.py` и
`tools/unimate-bridge/server.py`.

### 4.4 Служебные ручки

- `GET /api/unimate/engines` - движки, живая health-проба (2 с, параллельно),
  endpoint, `lifecycle`, счётчики прогонов `stats` (`runs/failed/avgMs/
  lastErrorCode`), `healthError` для недоступных.
- `POST /api/unimate/engines/{id}/load|unload` - `{model}` (пусто = модель по
  умолчанию); 501 `lifecycle_unsupported`, если движок грузит чекпойнт лениво.
- `GET /api/unimate/models` - плоский список моделей (включая выключенные
  движки) с состоянием весов.
- `GET /health` - без токена, для балансера/Docker HEALTHCHECK.
- `GET /api/version` - из genapi.

## 5. Протокол `unimate-engine` (`http_json`)

Каталог `config/unimate-catalog.json` объявляет движки. Для внешнего движка:
`endpoint`, `tokenEnv` (`X-API-Token`), `outputDirEnv` (путь вывода с точки
зрения движка, если том смонтирован иначе) и модели. Каталог строгий: BOM
допускается, неизвестные поля, дубли id моделей, `vramMb <= 0`, неизвестный
формат, `http_json` без endpoint, все выключенные движки - ошибка старта (все
замечания собираются сразу). `enabled` может быть `true/false` или строкой
`${VAR:-default}` - так движок включается без пересборки образа.

Протокол:

- `GET /health` - 2xx.
- `POST /preprocess` (расширение для UniMate, синхронно):
  `{jobId?, assetDir, assetName, inputPath?, annotation?, faceR?, faceL?, noReview}`.
  2xx означает, что файлы `cond.npy`, `<name>.glb`, `preview.png`, `summary.json`
  лежат в `assetDir`. Ошибка - не 2xx с `{"error":{"code","message"}}`.
- `POST /generate`:
  `{jobId, model, assetId?, assetDir, assetName, prompt, outputDir, format, seed,
  cfgScale, numRepetitions, params:{...}}`. Ответ - NDJSON (или один JSON-объект):
  `{"event":"progress","stage":"preprocess|sampling|animating","percent":N}`,
  `{"event":"done","artifacts":[{"name","format","bytes?}]}`,
  `{"event":"error","code","message"}`. Файлы ищутся в `outputDir`.
- `POST /cancel` `{jobId}` - вежливая отмена (настоящая - закрытие соединения).
- `POST /load|unload` `{model}` - 2xx или 501 `lifecycle_unsupported`.

`timeoutSec` из каталога - общий предел прогона и разметки. `outputDirEnv`
позволяет передать движку другой абсолютный путь того же тома (в compose пути
специально совпадают, `outputDirEnv=/app/data/unimate`).

Встроенная синтетика (`builtin_mock`) поддерживает те же ручки на уровне
воркера, пишет валидный анимированный GLB (1 skin, LINEAR, 60 ключей),
PNG-превью и FBX-заглушку; она нужна для проверок контракта без GPU. Модели
`builtin_mock` могут объявлять только `glb/fbx/png`.

## 6. WebUI: страница «Анимация»

Файлы: `webui/js/modules/unimate-page.js`, `webui/css/unimate.css`, секция
`#unimate-page` в `index.html`, ключи `unimate.*`/`nav.unimate`/`header.unimate`
в `ru.js` и `en.js`, маршрут `#unimate` в `app.js`.

Пункт меню и страница видны только при наличии бэкенда типа `unimate`
(`GET /api/v1/unimate/backends`); проверка - при клике, смене hash/popstate и
раз в 15 с. Если активная страница пропала вместе с последним бэкендом -
переход на дашборд с уведомлением. Все запросы идут на `/api/v1/unimate/*`,
токен воркера в браузере отсутствует (балансер подставляет серверный).

Возможности:

- сворачиваемая подробная справка `#unimateHelp` «Как задавать параметры»
  (`unimate.help.*`, ru/en): порядок работы, риг, промпт, модели, формат,
  репликации, seed, CFG scale, лимиты/VRAM, `autoPreprocess` и типовые ошибки
  400/409/503;
- выбор unimateworker-а (несколько воркеров), статусы, источник каталога;
- таблица движков: статус живой пробы, endpoint, модели, статистика прогонов,
  кнопки load/unload только для движков с `lifecycle`;
- таблица моделей: VRAM, кадры/fps, форматы, лицензия (CC BY-NC 4.0
  подсвечивается), наличие весов;
- риги: multipart-загрузка `.glb/.gltf/.fbx`, карточки с превью, суставами,
  `facePair`, статусом, ошибкой, кнопками «Разметить»/«Удалить»; предупреждение
  >70 суставов;
- генерация: выбор размеченного рига, модели, формата (`glb` / `glb+fbx`),
  промпт (счётчик символов, лимит из capabilities, пресеты), репликации, seed,
  cfgScale; ошибки 400/409/503 показываются текстом с кодом и hint;
- задания: автообновление раз в 2.5 с, пока есть активные; общая кнопка
  «Обновить» в шапке через провайдер `DataRefresh('unimate')` (своей кнопки у
  страницы нет - инвариант R493); статус/стадия/прогресс/длительность, ошибка,
  ссылки «Скачать GLB/FBX/превью PNG», встроенное статичное PNG-превью, отмена
  активных заданий; у завершённых заданий с GLB — кнопка «Просмотр» с локальным
  Three.js-плеером (выбор репликации/клипа, play/pause, seek, скорость,
  OrbitControls; GLB грузится через `/api/v1/unimate/artifacts/...`).

Авторизация страницы - общая сессия WebUI/`Api.getAuthHeaders`; на
`/api/v1/unimate/*` действуют `AuthMiddleware` и rate limit, как у media/train.

**Маршрутизация превью (R912, WebUI r912.1).** Статический regex nginx
перехватывал `/api/v1/unimate/.../preview.png` и возвращал 404. Локация
`location ^~ /api/v1/unimate/` проксирует всю admin-поверхность раньше
статических типов и покрывает превью ригов и PNG-артефакты. Проверка -
`webui/tests/unimate-nginx-preview.test.js`.

## 7. Docker и веса

- `docker/unimateworker/Dockerfile` - Go-бинарник без cgo, каталог в образе,
  HEALTHCHECK.
- `docker/unimate-engine/Dockerfile` - CUDA 12.4 runtime, Python 3.10, UniMate
  из git, torch 2.5.1+cu124, `bpy==4.0.0`, мост. Образ ~8-10 ГБ, не входит в
  стенд.
- `deployments/docker-compose.unimate.yml` - отдельный проект
  `name: ollama-legion-unimate`, сеть стенда `ol-net` (external), тома
  `unimate_data`, `unimate_weights`, `unimate_hf_cache`. Профиль `engine`
  поднимает движок; без него работает синтетика. `runtime: nvidia` и
  `NVIDIA_VISIBLE_DEVICES` - для GPU. Нужен для изолированной разработки и
  отдельного GPU-хоста.
- `deployments/docker-compose.stack.yml` - те же сервисы добавлены в основной
  стек как **явные профили**:
  - `--profile unimate` - только `unimateworker` (лёгкий, без GPU; по умолчанию
    встроенная синтетика);
  - `--profile unimate-engine` - `unimate-engine` (тяжёлый GPU-образ, том
    `ol-unimate-weights`); для реального прогона поднимайте оба профиля:
    `--profile full --profile unimate --profile unimate-engine`.
  - Ни `full`, ни `worker`, ни `all` UniMate не включают. Имена контейнеров
    `ol-stack-unimateworker` / `ol-stack-unimate-engine`, имена томов совпадают
    с отдельным проектом (`ol-unimate-data`, `ol-unimate-weights`,
    `ol-unimate-hf-cache`), поэтому воркер из стека и движок из отдельного
    проекта видят одни данные. Не запускайте два воркера/движка с одним GPU и
    одним `UNIMATE_BACKEND_ID`.
- `deployments/.env.example` - блок `UniMate (R903)` (UNIMATE_TAG, токены,
  переключатели движка, порты, лимиты); `deployments/.env.unimate.example` -
  пример для отдельного проекта. В основном compose образы можно развести:
  `UNIMATE_WORKER_TAG` и `UNIMATE_ENGINE_TAG`, общий `UNIMATE_TAG` остаётся
  fallback для обоих.
- `scripts/setup_unimate_engine.ps1|sh` - скачивание выбранных чекпойнтов в том
  весов в раскладку hfpull (`hf-manifest.json`) через `install_weights.py` в
  образе движка.

Раскладка весов (важно - её проверяет гейт воркера):

```
ol-unimate-weights/
  Linzhan/UniMate/main/
    hf-manifest.json
    unimate_uniml3d_f60_v3/config.json
    unimate_uniml3d_f60_v3/dataset_stats.npy
    unimate_uniml3d_f60_v3/checkpoints/checkpoint_step_150000.pt
    ...
```

`unimateworker` видит том как `/app/data/unimate-hf` (`UNIMATE_HF_ROOT`),
`unimate-engine` - как `/weights`, а `UNIMATE_RUNS_DIR` указывает на
`/weights/Linzhan/UniMate/main`. Тот же том позволяет воркеру честно ответить
«веса не установлены» до запуска движка.

Порядок включения настоящего движка:

1. собрать образ `ollama-legion/unimate-engine:dev`;
2. установить веса в `ol-unimate-weights` (скрипт выше);
3. задать `UNIMATE_ENGINE_ENABLED=true`, `UNIMATE_MOCK_ENABLED=false`,
   `UNIMATE_ENGINE_TOKEN` в окружении;
4. поднять движок: либо `docker compose -f deployments/docker-compose.stack.yml
   --profile full --profile unimate --profile unimate-engine up -d --build`, либо
   отдельным проектом `docker compose -f deployments/docker-compose.unimate.yml
   --profile engine up -d --build` (воркер при этом может быть из стека);
5. убедиться, что `GET /api/v1/unimate/capabilities` показывает модель
   `ready`, `install.ready=true`, а `GET /api/v1/unimate/engines` - движок
   `ready`.

## 8. Ловушки и решения

- **bpy только в движке.** Воркер не тащит bpy; разметка - `POST /preprocess`
  движка. Встроенный мок размечает сам (для контракта).
- **Промпт не логируется.** Ни воркер, ни мок/мост не печатают prompt; мост
  вырезает его из хвостов ошибок. В имени артефакта остаются только первые
  слова (slug) - это результат, а не лог.
- **Статусы `done/cancelled`** не меняют genjob (media/trainer не затронуты):
  их отдаёт `JobView`, фильтр `?status=` работает по отображаемому статусу.
- **Ошибки с кодом**: `genjob` сохраняет `errorCode`, если ошибка реализует
  `Code() string`; карточка unimate отдаёт `error: {code,message}`.
- **Очередь 409**, а не 429 - по ТЗ unimate; настраивается `QueueFullStatus`.
- **PNG-превью обязательно** для успешного задания; движок, не создавший
  превью, получает `failed artifact_contract_violation`.
- **FBX** запрашивается форматом `glb+fbx`; при `glb` движок может создать FBX
  во временном каталоге, но воркер его не публикует (в артефакты попадает
  только запрошенное). Реальный мост копирует FBX только при `glb+fbx`.
- **Кадровый потолок** 60 кадров/клип: длинные/циклические движения - несколько
  репликаций или промпты цикла; `motion_expand` в этот срез не входит.
- **Не-гуманоидные риги** - только `unimate_uniml3d_f60_v3` (Mixamo-чекпойнт
  гуманоидный). Качество зависит от промпта и рига.
- **VRAM**: UniMate ~6 ГБ пика + запас гейта (1024 МБ по умолчанию). На 8 ГБ
  карте не поднимать вместе с `full`-профилем/media; при нехватке VRAM гейт
  отвечает 503, лок карты - 409. `vramMb` в каталоге - оценка, после первого
  GPU-прогона её надо сверить с `nvidia-smi`.
- **Веса**: без манифеста hfpull гейт не пускает модель; скрипт
  `setup_unimate_engine` пишет манифест атомарно последним. Проверяются размеры
  файлов и покрытие шаблонов source.
- **Сборка образа движка**: `transformers==5.16.1` требует torch ≥2.6 по
  утверждению из эксперимента, поэтому пин 5.16.1 и torch 2.5.1 проверялся
  отдельно; при обновлении окружения перепроверять импорт. `imageio-ffmpeg`
  нужен для рендера/визуализации; `uv pip install` на колесе torch может
  зависать - использовать pip, как в Dockerfile.
- **Пути на томе**: `outputDirEnv`/`assetDir` должны указывать на один и тот же
  том. В compose пути совпадают; при разносе воркера/движка на разные машины
  нужен общий том с одинаковыми путями либо доработка отдельного env для
  assets (в этом срезе не делалась).
- **HY-Motion 1.0** в каталог не включён: 24-26 ГБ VRAM (даже Lite) и только
  гуманоиды.

## 9. Карта файлов

Новое:

- `pkg/types/unimate_backend_test.go`; изменения `backend_type.go`, `backend.go`,
  `balancing.go`.
- `internal/unimate/`: `catalog.go`, `engine.go`, `http_json.go`, `mock.go`,
  `assets.go`, `assets_http.go`, `admin.go`, `job.go`, `validate_glb.go`,
  `names.go`, `errors.go`, `stats.go`, `install.go`, `mockdata/mock-animation.glb`,
  тесты.
- `cmd/unimateworker/`: `main.go`, `registration.go`, `registration_test.go`.
- `internal/api/handlers_unimate.go`, `handlers_unimate_test.go`; регистрация
  маршрутов и поля порта в существующих файлах API.
- `internal/balancer/unimate_router.go`, `unimate_gate.go`, тесты; порт,
  health, state, тип/селектор/диспатчер.
- `config/unimate-catalog.json`.
- `tools/unimate-bridge/` (`server.py`, `install_weights.py`,
  `requirements-unimate.txt`), `tools/mock-unimate-engine/` (`server.py`,
  `mock-animation.glb`), `tools/unimate-fixtures/` (`humanoid.glb`,
  `mock-animation.glb`, `make_fixtures.py`).
- `docker/unimateworker/Dockerfile`, `docker/unimate-engine/Dockerfile`,
  `deployments/docker-compose.unimate.yml`, `deployments/.env.unimate.example`,
  `scripts/setup_unimate_engine.ps1|sh`.
- `webui/js/modules/unimate-page.js`, `webui/js/modules/unimate-page.test.js`,
  `webui/css/unimate.css`, `webui/tests/unimate-page-contract.test.js`.
- `docs/features/unimate.ru.md`.

Изменённое: `internal/genapi/handlers.go` (JobView/JobFilter/JobListLimit/
QueueFullStatus), `internal/genjob/store.go` (`ErrorCode` + разбор `Code()`),
`internal/genartifact/artifact.go` (PNG/FBX/NPY), типы/API/балансер/README/
CHANGELOG/i18n/index.html.

## 10. Проверки

Без GPU (выполнено на стенде разработки):

```powershell
go test -tags llama_stub ./internal/unimate ./cmd/unimateworker ./internal/genapi ./internal/genjob ./pkg/types ./internal/balancer ./internal/api
node webui/js/modules/unimate-page.test.js
node webui/tests/unimate-page-contract.test.js
node scripts/run-webui-tests.js --filter=unimate
python scripts/check_webui_i18n_keys.py
```

Примечание о базовой линии на 2026-12-16: в HEAD до R903 уже были красными
(не из-за UniMate) два WebUI-теста - `no-dead-refresh-buttons` (страничная
кнопка `testsRefresh`) и `providers-callable` (тестовое окружение без
`window.addEventListener`), а также i18n-линт (`gguf.caps_*`/`gguf.mp_*` без
переводов) и em-dash в `pages.css`. Они попутно сняты в R903: кнопка
`testsRefresh` убрана (провайдер `DataRefresh('tests')`), слушатели
диагностики защищены проверкой, шесть ключей `gguf.*` добавлены в ru/en,
комментарии в CSS переведены на дефис. Полные прогоны: 194/194 WebUI-наборов,
`go test -tags llama_stub ./internal/api` - зелёный. Сквозной mock-E2E - 31/31.
Полный прогон `go test -tags llama_stub ./...` на этом HEAD, кроме того, падает
на предсуществующих стражей пакета `tests`, не связанных с UniMate:
`TestR506_NoRoundNamedProdFiles` (29 файлов с `_rNNN`), `TestR761_NoClientTextInLogs`
(`diag_response_*`) и `TestR628_NoNewGiantFiles` (`handlers_chat.go` и `proxy.go`
уже были >=1500 непустых строк до R903). На машине, где параллельно работает
второй стенд (порт 18092), полный прогон `internal/balancer` может дать два
тайминг-флейка `TestPlacementPlanR96_SingleWhenOnlyOneNode*` (поллер метрик не
успевает остановиться за 10 с); изолированно они проходят. Наши новые стражи не
нарушены: дубль `firstNonEmpty` из `internal/unimate/assets.go` убран в пользу
`strutil.FirstNonEmptyTrimmed`.

Сквозной сценарий без GPU: `scripts/unimate-mock-e2e-smoke.ps1` (воркер +
Python-мок через балансер, self-registration, загрузка/разметка рига,
`glb+fbx`, 2 репликации, Range-артефакт, отмена, ошибки 400/409/503, gate).

Реальный GPU (проверено локально 2026-12-19 на RTX 3070 8 ГБ):
`unimate-engine:r911.1` поднят с CUDA 12.4 runtime, `unimateworker:r911.2` -
с включённым движком и выключенным mock. Синтетический `humanoid.glb` (20 костей)
**не годится** для настоящего `rig_preprocess` (UniMate отбрасывает клипы:
`2 joints outside [4, 180]`); это фикстура для mock. Реальный пример
`assets/examples/eagle/Eagle.glb` размечен (51 сустав, asset `eagle-f58a`),
задание `unimate_uniml3d_f60_v3` завершено за 155 с (включая первичную загрузку
`flan-t5-base`), получены GLB 1.42 МБ и PNG; оба артефакта скачаны через
балансер с HTTP 200, WebUI показывает задание и риг без pageerror.
Первый реальный `preprocess` выявил несовместимость: `rig_preprocess` не пишет
в каталог с `upload.glb`; воркер теперь передаёт чистый временный output-dir и
переносит результаты в каталог актива (`316c43e1`). Реальная отмена GPU-задания
проверена: задание с 2 репликациями отменено через `DELETE` (HTTP 200, статус
`cancelled` за 7.1 с, артефактов нет). Для приёмки на втором стенде
загрузить полноценный риг и 2+ промпта; на 8 ГБ при нехватке VRAM уменьшать
запас/выгружать соседние модели, а не отключать проверку.

## 11. Открытые вопросы

- Отдельный env для пути активов, если воркер и движок на разных машинах с
  разными путями монтирования (сейчас общий путь тома).
- Онлайн-загрузка весов из WebUI (сейчас `scripts/setup_unimate_engine`).
- Метрики unimate-пула в `/api/v1/metrics` и мониторе (счётчики гейта пока
  только в логах/ответах; VRAM-гейт и лок работают).
- Длинные/циклические движения: `motion_expand`, несколько клипов на файл.
