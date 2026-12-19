# ТЗ: сервис анимации UniMate — `unimateworker` + `unimate-engine` + страница «Анимация» в WebUI

**Дата:** 2026-12-16 · **Статус:** реализовано в R903 (W1–W4: контракт, воркер, мост, мок, WebUI, compose, docs); `npm run test:webui` (194/194), `go test -tags llama_stub ./internal/api` и целевые Go-пакеты зелёные. На HEAD остаются предсуществующие красные стражи в пакете `tests` (R506 — 29 файлов с `_rNNN`, R761 — логи `diag_response_*`, R628 — гиганты `handlers_chat.go`/`proxy.go`, уже бывшие >=1500 строк) и два тайминг-флейка `TestPlacementPlanR96_*` на машине с параллельно работающим вторым стендом (изолированно проходят); к UniMate они не относятся, см. `docs/features/unimate.ru.md` §10. W5 — реальный GPU-прогон на RTX 3070 остаётся открытым.
**Аналоги в кодовой базе:** `media_gen` (`cmd/mediaworker`, `internal/mediaengine`, `internal/mediahf`, `webui/js/modules/media-page.js`), `image_cpp` (`cmd/sdworker`, `webui/js/modules/image-*.js`), `trainer` (`cmd/trainer`, `internal/trainrun`, `internal/api/handlers_train.go`, `webui/js/modules/training-page.js`)
**Связанные документы:** `docs/features/media-engines.ru.md` (протокол движка `http_json`, каталог), `docs/features/trainer-engines.ru.md` (контракт воркера-очереди), `docs/architecture/backend-type-isolation.ru.md` (изоляция типов бэкендов), `.clinerules` (§3 «Как добавлять endpoint'ы», §6 «Изоляция типов»)

---

## 1. Цель и результат

Добавить в OllamaLegion **новый сервис генерации 3D-анимаций**: текстовый промпт + загруженный риг (GLB/glTF/FBX) → анимированный **GLB (и FBX)** с проверенным соответствием контракту движка pk_display (`LINEAR`-клипы, один скин, без morph targets).

Сервис состоит из трёх частей и повторяет разделение, уже принятое для медиа-генерации:

```
клиент ──► балансер ──► unimateworker ──HTTP(http_json)──► unimate-engine ──► UniMate (Python, torch/CUDA)
 /api/v1/unimate/*        очередь заданий,                  (модели, риги,       rig_preprocess
                          активы-риги,                      веса, инференс)      uniMate.inference.sample
                          прогресс, отмена,                                       data_process.mesh_animation
                          артефакты (GLB/FBX)                                     .animate_motion
```

- **`unimateworker`** — Go-бинарник (~30 МБ, без GPU, без cgo) — новая точка входа `cmd/unimateworker`. Он не умеет считать инференс: он держит каталог движков/чекпойнтов, каталог ригов (активов), очередь заданий, прогресс/стадию, отмену, отдаёт артефакты и собственный `capabilities`. Регистрируется в балансере как `backendType: "unimate"`.
- **`unimate-engine`** — тяжёлый образ Python (torch CUDA 12.4, UniMate, `bpy==4.0.0`, веса на томе) по протоколу `http_json`, как ACE-Step/Hunyuan3D в `docs/features/media-engines.ru.md` §4. Отдельный образ — чтобы воркер оставался лёгким, а движок можно было заменить/поднять на другой машине, не трогая контракт заданий и WebUI.
- **Страница «Анимация»** в WebUI (`#unimate`, `webui/js/modules/unimate-page.js`) — выбор бэкенда/модели, загрузка рига и его разметка, форма генерации с пресетами промптов, список заданий с прогрессом, отменой и ссылками на артефакты.

**Результат для пользователя:** в WebUI появится пункт меню «Анимация», на странице можно загрузить свой риг, нажать «Разметить», выбрать промпт («An object walks forward.»), получить через несколько секунд/минут готовый анимированный GLB, скачать его и увидеть превью.

---

## 2. Проверенные факты о UniMate (эксперимент 2026-12-15)

Эксперимент прошёл на этой машине (RTX 3070, 8 ГБ VRAM, Windows), итог: **инференс работает end-to-end**, получены 3 анимированных GLB для тестового гуманоида. Факты обязательны к учёту:

- **Репозиторий:** https://github.com/Friedrich-M/UniMate (код — MIT). Чекпойнты на HuggingFace `Linzhan/UniMate` — **лицензия CC BY-NC 4.0** (некоммерческая!). Это должно быть написано на странице WebUI (см. §9) и в документации.
- **Чекпойнты:** `unimate_uniml3d_f60_v3` (рекомендованный, 1.19 ГБ, любые скелеты), `unimate_mixamo_f60_v2` (0.77 ГБ, гуманоиды), `unimate_truebones_f60_v2` (0.77 ГБ, животные). Плюс `config.json`, `dataset_stats.npy`; текст-энкодер `google/flan-t5-base` скачивается с HF при первом запуске.
- **Окружение движка:** Python 3.10, `torch==2.5.1+cu124`, `torchvision==0.20.1+cu124`, **`transformers==5.16.1`** (более новые требуют torch ≥ 2.6 и отключают torch), `numpy`, `einops`, `torchdiffeq`, `torch-geometric`, `accelerate`, `sentencepiece`, `spacy` 3.8 + `en_core_web_sm-3.8.0`, `num2words`, `huggingface_hub`, `tyro`, `rich`, `loguru`, `tqdm`, `matplotlib`, `imageio`, `imageio-ffmpeg`, `pillow`, `openai`, `google-genai`, `clip` (git), `Motion` (git, даёт `Quaternions`), **`bpy==4.0.0`** (нужен для `rig_preprocess` и `animate_motion`).
- **Грабли окружения (проверено):**
  - `uv pip install` зависает на загрузке колеса torch (2.5 ГБ) — качать колесо торч `curl`/`wget` и ставить локальным файлом;
  - `pip install` без `--no-build-isolation` на `Motion` падает из-за `pkg_resources` — держать `setuptools<81`;
  - `bpy==4.0.0` ставится только из индекса Blender: `--extra-index-url https://download.blender.org/pypi/`;
  - в движке без `imageio-ffmpeg` падает визуализация результата (`ValueError: Could not find a backend ... mp4`) — ставить сразу;
  - предупреждения Draco (`extern_draco.dll` не найден) и `Not freed memory blocks` от bpy безвредны — это не ошибки.
- **Команды пайплайна:**
  1. `rig_preprocess` (CPU, секунды): `python -m data_process.rig_preprocess run --input <rig.glb|glb|gltf|fbx> --output_dir <assetDir> --no_review` (без LLM-ключа автоматически берётся rule-аннотатор; для ревью — `REVIEW.md` + `--annotation annotation.json`, либо `--face_r/--face_l` вручную). На выходе `cond.npy`, `<name>.glb` (канонический), `preview.png`, `summary.json` (`n_joints_export`, `face_pair`).
  2. Инференс: `python -m unimate.inference.sample --exp_dir <run> --asset <assetDir> --prompt "An object walks forward." --num_repetitions N --output_dir <samplesDir> --batch_size 1 [--seed S] [--cfg_scale K]`. Пишет `motions/*.npy`, `manifest.json`, `animations/*.mp4`.
  3. Экспорт GLB/FBX: `python -m data_process.mesh_animation.animate_motion --dataset_type general --anim_path <motion.npy> --char_path <assetDir>/<name>.glb --cond_path <assetDir>/cond.npy --output_dir <outDir>`.
- **Формат результата:** GLB — 1 скин, 20 суставов, 1 клип (`Reconstructed_Action`), интерполяция **LINEAR**, каналы `translation`+`rotation`, 60 ключей при 30 fps (~2 с), без morph targets, 1 материал — **проходит наш контракт движка as is**.
- **VRAM:** RTX 3070 8 ГБ хватает (v3-чекпойнт ~6 ГБ пика на инференсе). **HY-Motion 1.0 не подходит:** требует 24–26 ГБ VRAM (даже Lite) и только гуманоиды — в каталог не включать, упомянуть в документации как отклонённую альтернативу.
- **Ограничения UniMate:** клип 60 кадров; промпты в стиле «An object <действие>.»; список поддерживаемых суставов — до 70 (71 со слотом аугментации); кости свыше лимита надо упрощать до заведения; «run» может уезжать далеко от origin (корень движется) — это нормально, страница показывает превью, а не гарантирует in-place.

---

## 3. Реестр бэкендов и типы

По аналогии с `media_gen` и `trainer` (`pkg/types/backend_type.go`):

```go
BackendTypeUnimate BackendType = "unimate"
EngineUnimate      BackendEngine = "unimate"
const DefaultUnimateWorkerPort = 18100   // 18096 media, 18097 trainer, 18098 ACE-Step bridge, 18099 Hunyuan3D — заняты
const DefaultUnimateEnginePort = 18101   // порт unimate-engine по умолчанию
```

- Поле порта в записи бэкенда: `unimatePort` (`json:"unimatePort,omitempty"`), `EffectiveUnimatePort()` с фолбэком `DefaultUnimateWorkerPort`.
- **Изоляция типов (обязательно, см. `docs/architecture/backend-type-isolation.ru.md`):**
  - текстовый селектор бэкендов (`selectBackend`) `unimate` **не выбирает** — это контроль-плоскость/дженератор, не узел инференса;
  - маршрутизация — **только по явному пути**: `/api/v1/unimate/*`, `/v1/unimate/*`, `/api/unimate/*`; текст на него не попадает ни при каких условиях;
  - в текстовые/медиа VRAM-пулы он не входит; у него свой гейт (см. §8);
  - несколько `unimateworker`-ов допустимы: выбор `?backend=<id>` или первый здоровый — как у `media_gen`/`trainer`.
- **Файлы, которые нужно дополнить перечислением типа** (найти по `media_gen` как образцу):
  - `pkg/types/backend.go`, `pkg/types/backend_type.go`, `pkg/types/cluster_state.go`
  - `internal/api/backend_type_handlers.go`, `internal/api/handlers_backends_list.go`, `internal/api/handlers_backends_mutate.go`
  - `internal/balancer/backend_selector.go`, `internal/balancer/health.go` (health-проба: `GET http://<host>:<unimatePort>/api/unimate/capabilities`), `internal/balancer/proxy.go`, `internal/balancer/request_surface.go`
  - WebUI: `webui/js/modules/backend-type-filter.js`, `webui/js/monitor/ui-renderer*.js` — ярлык типа «Анимация»/`unimate` (проверить тесты фильтра типов).

---

## 4. Контракт воркера `unimateworker` (`/api/unimate/*`)

Воркер переиспользует `internal/genapi` (Prefix `"/api/unimate"`, Kind `"unimate"`) и `internal/genjob.Store`, как это делает `cmd/mediaworker` (`cmd/mediaworker/main.go`: `genapi.NewHandler(genapi.Config{Prefix: "/api/media", ...})`). Поверх — свой слой `internal/unimate` (каталог, движки, риги-активы, оркестрация препроцессинга).

### 4.1 Ручки

| Метод и путь | Назначение |
|---|---|
| `GET /health` | живость воркера (используется балансером и `--healthcheck`) |
| `GET /api/unimate/capabilities` | движки, модели, лимиты, `surface`; её читает VRAM-гейт балансера |
| `GET /api/unimate/engines` | диагностика движков: живая health-проба (2 с), `status: ready\|unreachable\|disabled`, `endpoint`, `stats` |
| `POST /api/unimate/engines/{id}/load` \| `unload` | загрузка/выгрузка чекпойнта в движке; `501 lifecycle_unsupported`, если движок не управляет жизненным циклом |
| `GET /api/unimate/assets` | список ригов: `id`, `name`, `format`, `status`, `joints`, `facePair`, `createdAt` |
| `POST /api/unimate/assets` | загрузка рига (multipart `file`), лимит размера/расширения (§11) → `201` карточка актива |
| `GET /api/unimate/assets/{id}` | карточка актива: `summary` (суставы, facing pair, `n_joints_export`), статус, ссылки на файлы |
| `POST /api/unimate/assets/{id}/preprocess` | запуск/повтор `rig_preprocess`: тело `{ "annotation": {...}?, "faceR": "...", "faceL": "...", "noReview": true }`; синхронно или как микро-задание — но результат `status: preprocessed\|failed` и `error` видны в карточке |
| `DELETE /api/unimate/assets/{id}` | удалить актив (и его файлы) |
| `GET /api/unimate/assets/{id}/files/{name}` | отдача файлов актива (`preview.png`, `cond.npy` — только `summary.json`/`preview.png` клиенту, npy не нужен) |
| `POST /api/unimate/jobs` | постановка задания (`202`), тело см. §4.2 |
| `GET /api/unimate/jobs` | список заданий (последние N, фильтры `?status=`) |
| `GET /api/unimate/jobs/{id}` | статус/прогресс/стадия/артефакты/ошибка |
| `DELETE /api/unimate/jobs/{id}` | отмена: `queued` → `cancelled` всегда; `running` — закрытие соединения с движком + `POST /cancel` |
| `GET /api/unimate/artifacts/{jobId}/{name}` | отдача артефакта (`Range` поддержать); только из каталога задания |
| `GET /api/unimate/hf/...` (опционально, фаза W4) | источники весов по образцу `internal/mediahf`: `status/files/search/pull/progress/status/cancel/cleanup` |

Все ручки, кроме `/health`, — под `X-API-Token` воркера (как `/api/media/*`).

### 4.2 Запрос генерации

```json
{
  "assetId": "humanoid-3f2a",
  "model": "unimate_uniml3d_f60_v3",
  "prompt": "An object walks forward.",
  "seed": 42,
  "cfgScale": 3.0,
  "numRepetitions": 1,
  "params": { "numRepetitions": 1, "seed": 42, "cfgScale": 3.0 }
}
```

| Поле | Обяз. | Правила |
|---|---|---|
| `assetId` | да | существует и `status == preprocessed`; иначе `400` с перечнем активов (если актив только загружен — `409 asset_not_preprocessed` или автоматический `preprocess` по флагу `autoPreprocess: true` — решить на этапе W1, зафиксировать в docs) |
| `model` | нет | пусто = модель по умолчанию первого включённого движка; `движок/модель`, id модели, id движка — как в `docs/features/media-engines.ru.md` §3; неизвестная — `400` |
| `prompt` | да | непустой, ≤ 300 символов (после trim); **не логируется** (правило R761) |
| `seed`, `cfgScale`, `numRepetitions` | нет | дефолты модели; `numRepetitions` 1…4, `cfgScale` 1…10 |
| `params` | нет | исходное тело запроса — пробрасывается движку (он вправе понять свои поля) |

**Карточка задания** (как `genjob` для media):

```json
{
  "id": "ujob-1a2b3c4d5e6f",
  "status": "running",
  "stage": "sampling",
  "progress": 35,
  "assetId": "humanoid-3f2a",
  "assetName": "humanoid",
  "model": "unimate_uniml3d_f60_v3",
  "engine": "unimate-uniml3d",
  "prompt": "An object walks forward.",
  "params": { "numRepetitions": 1, "seed": 42, "cfgScale": 3.0 },
  "createdAt": "2026-12-15T22:00:00Z",
  "startedAt": "2026-12-15T22:00:01Z",
  "finishedAt": null,
  "durationMs": null,
  "error": null,
  "artifacts": []
}
```

Статусы: `queued | running | done | failed | cancelled`. Стадии: `preprocess | sampling | animating`. Готовое задание добавляет `artifacts`: `[{"name":"humanoid-walks.glb","format":"glb","bytes":72692},{"name":"humanoid-walks.fbx","format":"fbx","bytes":195644},{"name":"humanoid-walks.png","format":"png","bytes":...}]` — размер берётся **с диска**, а не из ответа движка (как в media, §4.2). `format` в запросе (опционально): `glb` (дефолт), `glb+fbx` + превью PNG.

Ошибки: `400` (неизвестная модель/формат/актив), `409` (очередь заполнена / актив не размечен), `503` (нет готового движка), `501 lifecycle_unsupported`; ошибка движка сохраняется в `job.error = {code, message}` (например `cuda_oom`).

### 4.3 Лимиты и env воркера

| Флаг / env | Дефолт | Смысл |
|---|---|---|
| `--port` / `UNIMATE_PORT` | `18100` | порт HTTP |
| `--artifacts-dir` / `UNIMATE_ARTIFACTS_DIR` | `./data/unimate` | каталог заданий/артефактов |
| `--assets-dir` / `UNIMATE_ASSETS_DIR` | `./data/unimate-assets` | каталог ригов (активов) |
| `--catalog` / `UNIMATE_CATALOG` | `config/unimate-catalog.json` | каталог движков/чекпойнтов |
| `--max-active` / `UNIMATE_MAX_JOBS` | `4` | максимум активных заданий (очередь) |
| `--mock-steps`, `--mock-delay-ms` | как у mediaworker | синтетика для проверок без GPU |
| `--hf-root` / `UNIMATE_HF_ROOT` | `./data/unimate-hf` | том весов (если делать pull) |
| `--healthcheck` | — | one-shot проба `/health` для docker HEALTHCHECK |
| `UNIMATE_ASSETS_MAX_MB` | `150` | лимит одного файла рига |
| `UNIMATE_PROMPT_MAX` | `300` | лимит длины промпта |

Каталог ищется как у mediaworker: `--catalog` → env → `config/unimate-catalog.json` относительно cwd → рядом с бинарником; **нет каталога** → воркер поднимается на встроенной синтетике (`capabilities.source = "builtin"`); **каталог невалиден** → старт с ошибкой (строгая валидация, см. media-engines §5).

---

## 5. Каталог движков и моделей — `config/unimate-catalog.json`

Схема — по образцу `config/media-engine-catalog.json` + поля анимации:

```json
{
  "engines": [
    {
      "id": "mock-unimate",
      "kind": "motion",
      "protocol": "builtin_mock",
      "enabled": true,
      "models": [
        { "id": "mock-walk", "vramMb": 256, "formats": ["glb"], "default": true,
          "frames": 60, "fps": 30 }
      ]
    },
    {
      "id": "unimate-uniml3d",
      "kind": "motion",
      "protocol": "http_json",
      "endpoint": "${UNIMATE_ENGINE_URL:-http://127.0.0.1:18101}",
      "tokenEnv": "UNIMATE_ENGINE_TOKEN",
      "outputDirEnv": "UNIMATE_ENGINE_OUTPUT_DIR",
      "enabled": false,
      "cancelGenerating": false,
      "timeoutSec": 600,
      "healthPath": "/health",
      "models": [
        { "id": "unimate_uniml3d_f60_v3", "vramMb": 6000,
          "formats": ["glb", "fbx", "png"], "maxFrames": 60, "fps": 30, "default": true,
          "source": { "repo": "Linzhan/UniMate", "revision": "main",
                      "files": ["unimate_uniml3d_f60_v3/config.json",
                                "unimate_uniml3d_f60_v3/dataset_stats.npy",
                                "unimate_uniml3d_f60_v3/checkpoints/checkpoint_step_150000.pt"] } },
        { "id": "unimate_mixamo_f60_v2", "vramMb": 5000,
          "formats": ["glb", "fbx", "png"], "maxFrames": 60, "fps": 30,
          "source": { "repo": "Linzhan/UniMate", "revision": "main",
                      "files": ["unimate_mixamo_f60_v2/config.json",
                                "unimate_mixamo_f60_v2/dataset_stats.npy",
                                "unimate_mixamo_f60_v2/checkpoints/checkpoint_step_120000.pt"] } }
      ]
    }
  ]
}
```

Правила (как media-engines §5): `kind` — `motion` (проверять, что `formats` ⊆ `["glb","fbx","obj","png","mp4"]`); `http_json` без `endpoint` — ошибка; `vramMb > 0`; уникальность `id` движков и моделей во всём каталоге; `enabled: false` — объявлен, но не используется. Синтетика `mock-*` обязательна — на ней держатся smoke-проверки без GPU.

`capabilities` воркера (её читает гейт и страница):

```json
{
  "source": "catalog:config/unimate-catalog.json",
  "surface": "/api/unimate",
  "engines": [
    { "id": "unimate-uniml3d", "kind": "motion", "protocol": "http_json",
      "status": "ready", "cancelGenerating": false, "timeoutSec": 600,
      "models": [{ "id": "unimate_uniml3d_f60_v3", "formats": ["glb","fbx","png"],
                   "vramEstimateMb": 6000, "maxFrames": 60, "fps": 30, "default": true,
                   "license": "CC BY-NC 4.0" }] }
  ],
  "formats": { "motion": ["glb", "fbx", "png"] },
  "limits": { "maxActive": 4, "vramEstimateMb": 6000, "maxPromptChars": 300,
              "maxAssetMb": 150, "maxRepetitions": 4, "maxJointCount": 70 }
}
```

`limits.vramEstimateMb` — максимум по **включённым** моделям (его читает VRAM-гейт); переименование поля молча сломает гейт.

---

## 6. Движок `unimate-engine` и протокол `http_json`

Реализация — **`tools/unimate-bridge/`** (Python, stdlib + subprocess; по образцу `tools/ace-step-bridge`): тонкий HTTP-сервер, который принимает задания воркера и запускает три шага UniMate в окружении движка. Плюс **`tools/mock-unimate-engine/`** — мок без GPU (по образцу `tools/mock-media-engine`), пишущий в `outputDir` валидный GLB-заглушку (1 клип, LINEAR) и PNG-превью.

Протокол — `docs/features/media-engines.ru.md` §4:

| Ручка | Поведение |
|---|---|
| `GET /health` | `2xx` — жив |
| `POST /generate` | тело: `{jobId, model, assetDir, assetName, prompt, outputDir, params:{numRepetitions, seed, cfgScale, format}}`; ответ — **NDJSON** событий progress/done/error |
| `POST /cancel` | `{jobId}`; закрытое соединение — настоящая отмена; `cancelGenerating` в каталоге — честно |
| `POST /load` / `POST /unload` | `{model}`; `501` если движок грузит модель лениво |

События progress по стадиям (стадия `stage` + `percent`):

```json
{"event":"progress","stage":"preprocess","percent":10}
{"event":"progress","stage":"sampling","percent":45}
{"event":"progress","stage":"animating","percent":85}
{"event":"done","artifacts":[{"name":"humanoid-walks.glb","format":"glb"},{"name":"humanoid-walks.fbx","format":"fbx"},{"name":"humanoid-walks.png","format":"png"}]}
```

Что делает мост по шагам (команды — §2):
1. если `assetDir/cond.npy` нет — `python -m data_process.rig_preprocess run --input <rig> --output_dir <assetDir> --no_review` (обычно актив уже размечен воркером заранее; шаг препроцесса на всякий случай идемпотентен);
2. `python -m unimate.inference.sample --exp_dir <run> --asset <assetDir> --prompt "<prompt>" --num_repetitions <n> --output_dir <work>/samples --batch_size 1 [--seed ...] [--cfg_scale ...]`; прогресс — по числу появившихся файлов/реплик (у UniMate нет пофреймового прогресса — честно писать `sampling: 30→70%`, без фальшивых промежуточных процентов);
3. для каждого `.npy` в `samples/motions/` — `python -m data_process.mesh_animation.animate_motion --dataset_type general --anim_path <npy> --char_path <assetDir>/<assetName>.glb --cond_path <assetDir>/cond.npy --output_dir <outputDir>`; собрать GLB/FBX, переименовать артефакты `<assetName>-<slug-промпта>[-repN]`, положить превью PNG (рендер/`preview.png` или кадр из `*_fk.mp4`);
4. `{"event":"done", ...}`; при ошибке `{"event":"error","code":"cuda_oom|preprocess_failed|sampling_failed|export_failed","message":"..."}`.

**Модель на процесс:** движок держит один загруженный чекпойнт; `POST /load {model}` переключает, `POST /unload` выгружает и освобождает VRAM. Это отражается в каталоге `enabled: false` → `enabled: true` после готовности движка и в `capabilities`.

**Docker:** `docker/unimate-engine/Dockerfile` — базовые cu12.4 runtime + Python 3.10 (или выбранный образ с torch), установка `requirements-unimate.txt` (с пинами из §2), копирование репозитория UniMate + `tools/unimate-bridge`, точка входа — мост; веса монтируются томом (`UNIMATE_RUNS_DIR`). Образ тяжёлый (~8–10 ГБ) — **в проект стенда не входит**, поднимается отдельным compose-проектом (§10).

---

## 7. Воркер `cmd/unimateworker`

- Файлы: `cmd/unimateworker/main.go`, `cmd/unimateworker/registration.go` (копия подхода `cmd/mediaworker/registration.go`: `POST /api/v1/backends` с `backendType: "unimate"`, `unimatePort`, `labels: ["auto-registered"]`, повторы до готовности; env `UNIMATE_BALANCER_URL`, `UNIMATE_API_TOKEN`, `UNIMATE_ADVERTISE_HOST`, `UNIMATE_REGISTER_DISABLE`, `UNIMATE_BACKEND_ID`).
- Пакеты: `internal/unimate` (catalog.go, engine.go, http_json.go, mock.go, assets.go, preprocess.go, validate_glb.go), переиспользование `internal/genapi`, `internal/genjob`, `internal/workersrv`, `internal/genartifact` (добавить форматы `fbx`, `mp4`, `png`, `npy`), опционально `internal/hfpull` + `internal/mediahf` (W4).
- Встроенная синтетика (`builtin_mock`): без движка создаёт валидный GLB-заглушку (скин 1, один LINEAR-клип, 60 ключей) за ~секунды и превью; это доказывает, что «движка нет» отличается от «воркер сломан».
- `validate_glb.go`: встроенная проверка артефакта после `done` — 1 скин, клипы только `LINEAR`, нет morph targets, есть позиционные/индексные аксессоры; при нарушении задание → `failed` с кодом `artifact_contract_violation` (наш движок молча пропускает STEP-треки, поэтому проверка обязательна).
- Гейт «весов нет на диске» (как media): при включённой модели с `source` и отсутствии весов в томе задание → `failed` до запуска движка, с внятным текстом «веса модели X не установлены».

---

## 8. Балансер

- `internal/api/handlers_unimate.go` — админ-поверхность `/api/v1/unimate/*` (прокси на выбранный воркер; выбор `?backend=` или первый здоровый; токен воркера подставляет сервер — в браузере его нет):
  - `GET  /api/v1/unimate/backends` — список `unimate`-бэкендов (id, host, port, health, models?)
  - `GET  /api/v1/unimate/capabilities?backend=`
  - `GET  /api/v1/unimate/engines?backend=`
  - `POST /api/v1/unimate/engines/{id}/load|unload?backend=`
  - `GET  /api/v1/unimate/models?backend=` (сводка чекпойнтов/статусов)
  - `GET  /api/v1/unimate/assets?backend=`, `POST /api/v1/unimate/assets?backend=` (multipart), `GET|DELETE /api/v1/unimate/assets/{id}?backend=`, `POST /api/v1/unimate/assets/{id}/preprocess?backend=`, `GET /api/v1/unimate/assets/{id}/files/{name}?backend=`
  - `POST /api/v1/unimate/jobs?backend=`, `GET /api/v1/unimate/jobs?backend=`, `GET|DELETE /api/v1/unimate/jobs/{id}?backend=`
  - `GET  /api/v1/unimate/artifacts/{job}/{name}?backend=`
  - `GET  /api/v1/unimate/hf/*` (W4)
- `internal/balancer/unimate_router.go` — `Route()`: явные пути `/v1/unimate/*` и `/api/unimate/*` → на воркер; `/v1/unimate/X` переписывается в `/api/unimate/X` (как `media_router.go`). Текст не маршрутизируется.
- `internal/balancer/unimate_gate.go` — VRAM-гейт по `limits.vramEstimateMb` (по образцу `internal/balancer/media_gate.go`): при нехватке VRAM/занятом GPU задание получает `409`/`503` с объяснением; `vram-estimate` попадает в монитор/метрики.
- `internal/api/routes.go` — регистрация всех путей с `AuthMiddleware` + `RateLimitMiddleware`, как у media/train; **обновить `internal/api/routes_auth_matrix_r339_test.go`** (матрица auth по маршрутам) и прочие тесты, перечисляющие маршруты.
- Метрики/монитор: по аналогии с `internal/balancer/media_stats.go` (`pkg/types/media_metrics.go`) добавить счётчики `unimate.*` (jobs posted/done/failed/running, queue) в `/api/v1/metrics` и при желании панель в Monitor (фаза W4/опция).

---

## 9. Страница WebUI «Анимация»

### 9.1 Точка входа и гейт видимости

- `webui/index.html`:
  - пункт меню рядом с «Медиа»/«Обучение»: `<a href="#unimate" class="nav-item" data-page="unimate">` с иконкой (`fa-person-running` или `fa-film`), подпись `<span data-i18n="nav.unimate">Анимация</span>`;
  - контейнер `<div class="page" id="unimate-page">` в конце списка страниц (как `#media-page`, `#training-page`);
  - подключение стилей `<link rel="stylesheet" href="css/unimate.css?v=R...">` и скрипта `<script defer src="js/modules/unimate-page.js?v=R..."></script>` в конце блока скриптов (рядом с `media-page.js`).
- **Гейт** (как у `media-page.js`): пункт меню и страница видны только когда в кластере есть хотя бы один бэкенд типа `unimate`. Проверка — при загрузке и при смене hash, повтор раз в 15 с; если бэкенд появился/пропал без перезагрузки — меню обновляется. При активном hash `#unimate` и пропавшем бэкенде — переход на `#dashboard` с уведомлением.

### 9.2 Состав страницы (карточки, сверху вниз)

1. **Бэкенд и движок** — выбор `unimateworker`-а (если их несколько), статус health, `capabilities.source`, таблица движков из `/api/v1/unimate/engines`: `id`, `endpoint`, `status (ready/unreachable/disabled)`, текст ошибки пробы, счётчики `stats` (runs/failed/avgMs/lastErrorCode), кнопки «Загрузить модель» / «Выгрузить» (для движков с `lifecycle`).
2. **Модели** — из `capabilities`: `id`, `vramEstimateMb`, `frames`/`fps`, форматы, бейдж лицензии (для чекпойнтов UniMate — **«CC BY-NC 4.0: некоммерческое использование»**), признак наличия весов.
3. **Риги** — список активов (`GET /api/v1/unimate/assets`): имя, формат, суставы, `facePair` (Left/Right), статус (`uploaded / preprocessed / failed`), превью `preview.png`. Форма загрузки (`<input type="file" accept=".glb,.gltf,.fbx">` + кнопка «Загрузить риг», multipart на `POST /api/v1/unimate/assets`); кнопка «Разметить» (`POST .../preprocess`) с индикацией; блок предупреждения при `joints > 70` («UniMate обучен на ≤70 суставах; упростите риг»); кнопка «Удалить».
4. **Генерация** — выбор рига (только `preprocessed`), выбор модели, `textarea` промпта с подсказкой стиля («An object walks forward.» — короткое описание одного действия, по-английски), **чипсы-пресеты** (клик подставляет текст): «walks forward», «runs forward», «stands still, shifting weight», «waves with the right arm», «works with both hands» и т.п.; поля `numRepetitions` (1–4), `seed`, `cfgScale` (1–10); кнопка **«Запустить анимацию»** (`POST /api/v1/unimate/jobs`), валидация до отправки, сообщение об ошибках сервера (400/409/503) в заметной области.
5. **Задания** — таблица/список (`GET /api/v1/unimate/jobs`): id (сокращённый), риг, модель, промпт (обрезка), статус (цветовые бейджи queued/running/done/failed/cancelled), прогресс-бар + `stage` («preprocess → sampling → animating»), длительность, ошибка (`error.code/message`), ссылки «Скачать GLB / FBX / превью» (`<a href="/api/v1/unimate/artifacts/{job}/{name}" download>`), кнопка «Отменить» для активных. Автообновление списка раз в 2–3 с, пока есть активные задания; ручная кнопка «Обновить»; пустое состояние с подсказкой, что делать.

### 9.3 Технические требования к модулю

- `webui/js/modules/unimate-page.js` — IIFE `'use strict'`, по образцу `media-page.js`: `fetchJSON(url, opts)` с `window.Api.getAuthHeaders()` и `credentials: 'same-origin'`; все вызовы — только на `/api/v1/unimate/*` (админ-поверхность балансера; токен воркера в браузере не фигурирует); `window.UnimatePage = { gate, refreshJobs, refreshAssets, refreshCapabilities, modelOptions, assetOptions, promptPresets, jobArtifactName, statusClass, isActiveStatus, formatBytes, ... }` — чистые помощники наружу для node-тестов без DOM.
- **i18n:** все статические строки — через `data-i18n`, динамические — через существующий механизм `I18N`/`window.I18N_RU/EN` (см. `webui/js/i18n/index.js`). Ключи завести **в обоих файлах** `webui/js/i18n/ru.js` и `en.js` синхронно (линт `internal/api/i18n_keys_lint_test.go`): `nav.unimate`, `unimate.title`, `unimate.hint`, `unimate.backends`, `unimate.backend.select`, `unimate.engines.title`, `unimate.engine.status.ready/unreachable/disabled`, `unimate.engine.load/unload`, `unimate.models.title`, `unimate.model.vram`, `unimate.model.license`, `unimate.assets.title`, `unimate.asset.upload`, `unimate.asset.preprocess`, `unimate.asset.delete`, `unimate.asset.joints`, `unimate.asset.facePair`, `unimate.asset.status.uploaded/preprocessed/failed`, `unimate.asset.jointWarning`, `unimate.generate.title`, `unimate.prompt.label`, `unimate.prompt.placeholder`, `unimate.prompt.presets`, `unimate.repetitions`, `unimate.seed`, `unimate.cfgScale`, `unimate.generate.start`, `unimate.jobs.title`, `unimate.jobs.empty`, `unimate.job.status.queued/running/done/failed/cancelled`, `unimate.job.cancel`, `unimate.job.artifacts`, `unimate.artifact.preview`, `unimate.license.note`, `unimate.error.uploadFailed`, `unimate.error.jobFailed` и т.д.
- **CSS:** `webui/css/unimate.css` — только то, чего нет в общих классах (бейджи статусов, чипсы пресетов, превью-карточки), остальное — существующие `card`, `form-row`, `form-control`, `btn`; тёмная/светлая тема через переменные.
- **Доступность:** подписи `label for`, фокус, кнопки — `<button type="button">`, уведомления через существующий `notice-bar`/`notifications.js`.
- **Производительность:** не опрашивать capabilities/engines на каждый тик, только при входе на страницу, по кнопке и при смене бэкенда; задания — опрос 2–3 с только при наличии активных.

---

## 10. Хранение, Docker и compose

- **Данные воркера:** `./data/unimate/<jobId>/` — артефакты, `manifest.json`; `./data/unimate-assets/<assetId>/` — `upload.<ext>`, `cond.npy`, `<name>.glb`, `preview.png`, `summary.json`, `annotation.json`. Всё вне git (`.gitignore`).
- **`docker/unimateworker/Dockerfile`** — multi-stage Go → маленький образ (как `docker/mediaworker/Dockerfile`), копия `config/unimate-catalog.json` рядом с бинарником, `HEALTHCHECK` через `unimateworker --healthcheck`.
- **`docker/unimate-engine/Dockerfile`** — отдельный тяжёлый образ (см. §6).
- **`deployments/docker-compose.unimate.yml`** — отдельный compose-проект с фиксированным `name:` (правило изоляции параллельной разработки, как `docker-compose.ace-step.yml`), сервисы `unimateworker` (порт 18100) и `unimate-engine` (порт 18101, профиль `engine`/`gpu`), общий том `unimate-data` (воркер и движок видят один каталог; для движка `UNIMATE_ENGINE_OUTPUT_DIR` — его путь); `UNIMATE_ENGINE_URL=http://unimate-engine:18101`; воркер саморегистрируется в балансере (`UNIMATE_BALANCER_URL=http://balancer:18080`, токен). Пример env — `deployments/.env.unimate.example`; **в профиль `full` не включать** — включение явное (как у media/train).
- **Включение:** поднять compose → воркер зарегистрировался → в WebUI появился пункт «Анимация» → `enabled: true` у движка в каталоге (или сразу, если движок поднят) → генерация.

---

## 11. Безопасность

- **Загрузка ригов:** только `.glb`, `.gltf`, `.fbx` (проверка расширения + магических байтов glTF/FBX), `multipart` с лимитом `UNIMATE_ASSETS_MAX_MB` (150 МБ) и общим лимитом тела запроса; имя файла санитизируется (basename, `[A-Za-z0-9._-]`), каталог актива — только `<assetsDir>/<id>/`, никаких `..`; лимит числа активов (например 32).
- **Промпт** клиента не попадает в логи/диагностику/метрики (R761); в карточке задания отдаётся только тому же клиенту.
- **Артефакты** — только из каталога задания; имя проверяется на path-safety; `Range` поддержать.
- **Auth:** все `/api/v1/unimate/*` — `AuthMiddleware` + rate limit, как у `/api/v1/media/*` и `/api/v1/train/*`; токен воркера/движка живёт на сервере; наружу — только сессия/`X-API-Token` клиента.
- **Изоляция типов:** `unimate` не выбирается текстовым роутингом и не участвует в текстовых пулах (иначе запрос к чату мог бы уйти в генератор анимаций — та самая ловушка «неизвестный тип уехал в ollama»).

---

## 12. Тесты и проверки (обязательный минимум)

**Go (без GPU):**
- `internal/unimate/catalog_test.go` — валидация каталога (все замечания сразу: неизвестное поле, дубль id, `http_json` без endpoint, `vramMb <= 0`, формат не того вида, все движки выключены).
- `internal/unimate/engine_test.go` — выбор движка/модели по формату и `model` (4 формы записи), `400` на неизвестную, `capabilities` (vram — максимум включённых).
- `internal/unimate/http_json_test.go` — адаптер на `httptest`: NDJSON `progress→done`, одиночный JSON-объект, `error`, закрытие потока без `done`, `done` без артефакта/файла нет, размер с диска, отсутствие `..`.
- `internal/unimate/assets_test.go` — загрузка/валидация расширений, лимиты, path-safety, статусы preprocess, mock-`rig_preprocess`-хук.
- `internal/unimate/validate_glb_test.go` — валидный GLB (1 skin, LINEAR) проходит; GLB с `STEP`/без скина/morph targets — `failed`.
- `cmd/unimateworker/registration_test.go` — payload саморегистрации: `backendType: "unimate"`, `unimatePort`, `labels: ["auto-registered"]`, идемпотентность.
- `internal/api/handlers_unimate_test.go` — прокси-ручки на фейковый воркер (`httptest`): 202/400/404/409/503, multipart upload, Range артефакта, выбор `?backend=`.
- `internal/balancer/unimate_router_test.go` — `/v1/unimate/*` и `/api/unimate/*` уходят в `unimate`-бэкенд, текст — нет; `unimate_gate` (нехватка VRAM → 409/503, объяснение).
- `internal/api/routes_auth_matrix_r339_test.go`, `internal/api/i18n_keys_lint_test.go` и любые тесты, перечисляющие типы бэкендов/маршруты, — обновить и убедиться, что `go test ./...` зелёный.
- **E2E без GPU:** `unimateworker` с `mock-*` каталогом + `tools/mock-unimate-engine` → через балансер `POST /api/v1/unimate/jobs` → опрос до `done` → скачивание артефакта → `validate_glb` PASS.

**WebUI:**
- `webui/js/modules/unimate-page.test.js` — чистые помощники (`gate`, `modelOptions`, `assetOptions`, `promptPresets`, `jobArtifactName`, `statusClass`, `isActiveStatus`, `formatBytes`), включая статусы `queued/running/done/failed/cancelled`.
- `webui/tests/unimate-page-contract.test.js` — статический контракт: в `index.html` есть nav-пункт `data-page="unimate"` и `#unimate-page`, подключены `unimate-page.js` и `unimate.css`; все `data-i18n` ключи страницы есть в `ru.js` и `en.js`; страница не использует токен воркера и ходит только на `/api/v1/unimate/*`.
- Прогон: `npm run test:webui` (все node-тесты, включая новый). Playwright-визуал — если у проекта есть снепшоты страниц (см. `playwright.config.js`), добавить `#unimate` (опционально, фаза W2).

**E2E на реальном GPU (приёмка):**
- запуск `unimate-engine` + `unimateworker` (каталог с `enabled: true`), RTX 3070 8 ГБ;
- в WebUI: загрузить тестовый риг `tools/unimate-fixtures/humanoid.glb` (20 костей `Bip01 …`) → «Разметить» (ожидается `joints=20`, `facePair: Left/Right Thigh`, `preview.png`) → промпты «An object walks forward.» и «An object runs forward.» → 2 задания `done` → скачать GLB → проверка: 1 skin, LINEAR-only, translation+rotation, 60 ключей, без morph targets;
- повторная проверка, что `media_gen` и `trainer` не сломаны (`go test ./internal/api/... ./internal/balancer/...`, запуск media-страницы).

---

## 13. Этапы работ

| Этап | Содержание | Выход |
|---|---|---|
| **W1. Контракт без GPU** | типы (`pkg/types`), `internal/unimate` (каталог, движок, mock, http_json, активы, validate_glb), `cmd/unimateworker` + саморегистрация, `internal/api/handlers_unimate.go` + routes, `internal/balancer/unimate_router.go` + gate, `config/unimate-catalog.json`, `tools/mock-unimate-engine`; go-тесты | `go test ./...` зелёный; `unimateworker` на синтетике отдаёт задание и валидный GLB |
| **W2. WebUI** | `index.html` (nav+page+css/js), `unimate-page.js`, `unimate.css`, i18n ru/en, node/DOM-тесты, гейт видимости | страница видна при наличии бэкенда, полный цикл на mock-движке через браузер |
| **W3. Движок и GPU** | `tools/unimate-bridge/`, `docker/unimate-engine/Dockerfile`, `docker/unimateworker/Dockerfile`, `deployments/docker-compose.unimate.yml`, `.env.unimate.example`, скрипт установки весов/окружения (`scripts/`), реальный e2e на RTX 3070 | задание на реальном UniMate → GLB/FBX/PNG, `validate_glb` PASS |
| **W4. Документация и отделка** | `docs/features/unimate.ru.md` (архитектура, контракт, как подключить движок, ловушки, проверки), `CHANGELOG.md` запись раунда, обновление `.clinerules`/`README` (список сервисов), `deployments/docker-compose.stack.yml` (если нужно — только профиль), опционально `hf`-pull весов и счётчики в Monitor | документация и changelog |
| **W5. Приёмка** | чек-лист §14 + прогон всех тестов + ручной сценарий WebUI | отчёт/скриншоты |

---

## 14. Критерии приёмки (Definition of Done)

- [ ] В `pkg/types` есть `BackendTypeUnimate = "unimate"`, `EngineUnimate`, `UnimatePort` (`unimatePort`), `DefaultUnimateWorkerPort = 18100`; `unimate` не выбирается текстовым селектором и не входит в текстовые VRAM-пулы.
- [ ] `cmd/unimateworker`: `/health`, `/api/unimate/capabilities|engines|assets|jobs|artifacts/...` по §4; саморегистрация с `backendType: "unimate"` работает и идемпотентна; каталог ищется по правилам mediaworker (нет каталога → синтетика с `source: builtin`, невалидный → ошибка старта).
- [ ] Воркер без GPU: на `mock-*` проходит полный цикл задание → `done` → валидный GLB (проверка `validate_glb`: 1 skin, LINEAR, без morph targets).
- [ ] `internal/unimate` + `http_json`-адаптер: прогресс/стадия, `cancelled`, `cuda_oom`/ошибки движка в `job.error`, отсутствие файла → `failed`, path-safety, размеры с диска.
- [ ] Балансер: `/api/v1/unimate/*` и `/v1/unimate/*` проксируются на воркер; `?backend=` и выбор по умолчанию; всех ручек есть в auth-матрице; VRAM-гейт работает (`limits.vramEstimateMb`).
- [ ] WebUI: пункт меню «Анимация» и страница видны **только** при наличии `unimate`-бэкенда; на странице: бэкенды/движок, модели с лицензией, риги (загрузка/разметка/превью/удаление/предупреждение >70 суставов), генерация с пресетами, задания с прогрессом/стадией/отменой/ссылками на артефакты; всё через `/api/v1/unimate/*`; ключи i18n есть в ru и en; `npm run test:webui` зелёный.
- [ ] Реальный GPU-прогон на RTX 3070 (8 ГБ): тестовый риг (20 костей) → 2+ промпта → GLB скачивается и проходит `validate_glb`; `unimate-engine` и `unimateworker` поднимаются compose-файлом с фиксированным `name:`; веса на общем томе.
- [ ] Документация: `docs/features/unimate.ru.md` (или `docs/architecture/…`) с контрактом, картой файлов, ловушками (§2) и проверками; запись в `CHANGELOG.md`; `.clinerules`/README — по необходимости.
- [ ] `go test ./...` и `npm run test:webui` зелёные; `media_gen`/`trainer` не затронуты (их тесты проходят без изменений).

---

## 15. Риски, ограничения и открытые вопросы

1. **Лицензия чекпойнтов UniMate — CC BY-NC 4.0** (код — MIT). Если проект/продукт коммерческий — чекпойнты UniMate в продукт класть нельзя; для некоммерческого использования ок. На странице — явный бейдж и в docs. Альтернатива на будущее — своя тренировка или другой чекпойнт с разрешительной лицензией.
2. **VRAM и сосуществование с инференсом.** 8 ГБ карта: UniMate ~6 ГБ пика. Если на той же карте работает cppworker/media — нужен гейт `unimate_gate` (по образцу media), и явное правило: `unimate-engine` не поднимать вместе с `full`-профилем на одной карте. `vramMb` в каталоге — оценка, после первого прогона сверить с `nvidia-smi`.
3. **Потолок 60 кадров/клипа** и один клип на файл; для длинных/циклических движений — несколько семплов или `motion_expand` (не входит в W1–W3, можно фазой позже).
4. **Не-гуманоидные риги** (животные/птицы) поддерживаются моделью `unimate_uniml3d_f60_v3`, но качество зависит от промпта и рига; в `unimate_mixamo_f60_v2` — только гуманоиды. На странице — подсказка о стиле промптов и выборе модели.
5. **`rig_preprocess` требует `bpy==4.0.0`** в образе движка (Blender как модуль) — вес образа растёт; при желании воркер может вызывать препроцесс отдельным вызовом движка, а не тащить bpy к себе (воркер без bpy).
6. **`run`/длинные переходы** могут уводить корень далеко — превью показывает результат, для in-place нужны отдельные промпты/правка; это свойство модели, не баг сервиса.
7. **Вес образа движка** (torch cu124 + bpy + UniMate + веса на томе) — ~8–10 ГБ образа + 1.2 ГБ весов на чекпойнт. В проект стенда не включать; отдельный compose-проект.
8. **Английский промпт** обязателен для качества (обучено на англ. captions), стиль «An object <действие>.»; в UI — подсказка и пресеты, валидация длины.
9. **Имена/порт** могут быть изменены по решению владельца: предлагаемые — `unimate` (backendType), `unimateworker`, `unimate-engine`, 18100/18101, `#unimate`, `unimate-page.js` — все встречаются в одном месте (константы/файлы), чтобы переименование было дешёвым.

---

## Приложение А. Карта файлов (что создать / что изменить)

**Новые файлы**
- `pkg/types/unimate_metrics.go` (по аналогии `media_metrics.go`), `pkg/types/unimate_backend.go` (если порт/поля выносятся отдельно)
- `internal/unimate/{catalog.go, engine.go, http_json.go, mock.go, assets.go, preprocess.go, validate_glb.go, *_test.go}`
- `cmd/unimateworker/{main.go, registration.go, registration_test.go}`
- `internal/api/{handlers_unimate.go, handlers_unimate_test.go}`
- `internal/balancer/{unimate_router.go, unimate_router_test.go, unimate_gate.go, unimate_gate_test.go}`
- `config/unimate-catalog.json`
- `tools/unimate-bridge/{server.py, requirements-unimate.txt, README.md}`
- `tools/mock-unimate-engine/{server.py, README.md}`
- `tools/unimate-fixtures/humanoid.glb` (тестовый риг 20 костей, ~28 КБ — из эксперимента; либо генерировать скриптом `tools/unimate-fixtures/make_rig.py`)
- `docker/unimateworker/Dockerfile`, `docker/unimate-engine/Dockerfile`
- `deployments/docker-compose.unimate.yml`, `deployments/.env.unimate.example`
- `scripts/setup_unimate_engine.ps1|sh` (установка окружения/весов — по желанию)
- `webui/js/modules/unimate-page.js`, `webui/js/modules/unimate-page.test.js`, `webui/css/unimate.css`, `webui/tests/unimate-page-contract.test.js`
- `docs/features/unimate.ru.md` (и английская версия — по принятой в проекте практике)

**Изменяемые файлы**
- `pkg/types/backend_type.go`, `backend.go`, `cluster_state.go`
- `internal/api/routes.go`, `backend_type_handlers.go`, `handlers_backends_list.go`, `handlers_backends_mutate.go`, `routes_auth_matrix_r339_test.go`
- `internal/balancer/health.go`, `backend_selector.go`, `proxy.go`, `request_surface.go`
- `webui/index.html`, `webui/js/i18n/ru.js`, `webui/js/i18n/en.js`, `webui/js/modules/backend-type-filter.js` (ярлык типа), при желании `webui/js/monitor/ui-renderer*.js`
- `.clinerules` (список сервисов/портов — по необходимости), `README.md`/`README.ru.md` (таблица сервисов), `CHANGELOG.md` (раунд), `docs/INDEX`-подобные перечни

## Приложение Б. Порты (занятые и предлагаемые)

| Порт | Сервис |
|---|---|
| 18080 / 18081 | балансер (клиентский / админ) |
| 18091 / 18092 | cppworker (CPU/GPU) |
| 18093 | image-воркер |
| 18094 | sd-server |
| 18095 | gguf-reexport |
| 18096 | mediaworker |
| 18097 | trainer |
| 18098 | ACE-Step bridge |
| 18099 | Hunyuan3D (в каталоге media) |
| **18100** | **unimateworker (предлагается)** |
| **18101** | **unimate-engine (предлагается)** |
