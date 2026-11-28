# Движки медиа-генерации: каталог и протокол `http_json`

> **Версия:** 1.1 (2026-11-27) · **Статус:** слой движков собран (каталог,
> адаптер, фейковый движок, ACE-Step-совместимый python-мок, служебная
> поверхность); настоящие движки выключены в каталоге до сборки их образов
> **Связанные документы:** [`media-generation.ru.md`](media-generation.ru.md) (бэкенд
> `media_gen`: контракт заданий, профиль compose), [`2026-11-25-finetune-and-media-backends.md`](../plans/2026-11-25-finetune-and-media-backends.md)
> §3.4 и §4.3 (план и матрица движков), [`image-generation.ru.md`](image-generation.ru.md)
> (шаблон каталога моделей)

## 1. Зачем отдельный слой

Медиа-воркер (`cmd/mediaworker`) не умеет считать диффузию и не должен: ACE-Step
и Hunyuan3D тянут `torch`, `CUDA` и 10–20 ГБ зависимостей, у каждого движка свои
конфликтующие требования (план §4.4). Поэтому движок — **отдельный образ**, а
воркер знает только протокол:

```
клиент ──► балансер ──► mediaworker ──HTTP──► движок (ACE-Step / Hunyuan3D / fake)
                          очередь,                    диффузия,
                          прогресс,                   веса,
                          артефакты                   VRAM
```

Следствия, ради которых это разделение сделано:

- образ воркера остаётся ~30 МБ и собирается без GPU;
- движок можно пересобрать, поднять на другой машине или заменить, не трогая
  контракт задания и WebUI;
- второй движок — правка каталога, а не кода воркера (фазы B2/C2 плана);
- контракт проверяется без GPU: встроенная синтетика и
  [`cmd/mediaengine-fake`](../../cmd/mediaengine-fake/main.go) пишут настоящие
  WAV/GLB.

## 2. Где что лежит

| Файл | Что делает |
|---|---|
| `config/media-engine-catalog.json` | каталог движков: кто, какого вида, по какому адресу, какие модели и сколько VRAM |
| `internal/mediaengine/catalog.go` | разбор и валидация каталога (`${VAR:-default}`, BOM, запрет неизвестных полей) |
| `internal/mediaengine/engine.go` | интерфейс движка, реестр, выбор движка под задание, `capabilities` |
| `internal/mediaengine/mock.go` | встроенная синтетика (wav/glb без GPU) |
| `internal/mediaengine/http_json.go` | адаптер внешнего движка по протоколу §4 |
| `internal/mediaengine/admin.go` | `GET /api/media/engines`, `POST /api/media/engines/{id}/load|unload` |
| `cmd/mediaengine-fake` | эталонный движок для проверок: реализует протокол, пишет WAV/GLB |
| `tools/mock-media-engine` | ACE-Step-совместимый мок на python3 (стандартная библиотека): отвечает одним JSON-объектом, `501` на `/load`, `404` на `/cancel`; рабочий образец для адаптера настоящего движка |
| `tools/ace-step-bridge` | мост «наш `http_json` ↔ REST API ACE-Step 1.5»: `/generate` → `/release_task` + `/query_result`, файл — скачивается по ссылке `/v1/audio` и кладётся в каталог задания (§7.1) |
| `tools/mock-ace-step-api` | фейковый REST API ACE-Step (их контракт: конверт `{data,code,error}`, статусы 0/1/2, `/last_request` для проверки перевода полей) — мост проверяется без GPU и весов |
| `docker/ace-step-bridge/Dockerfile`, `deployments/docker-compose.ace-step.yml` | образ моста (python3-slim, секунды) и отдельный compose-проект: движок тяжёлый, в проект стенда он не входит |
| `internal/genartifact` | писатели артефактов (WAV/GLB/JSON), общие для воркера и фейкового движка |

Каталог ищется так: `--catalog` (его значение по умолчанию — переменная
`MEDIA_ENGINE_CATALOG`), затем `config/media-engine-catalog.json` относительно
рабочего каталога, затем тот же путь рядом с исполняемым файлом. **Если каталога
нет вовсе**, воркер поднимается на встроенной синтетике, пишет об этом в журнал и
честно сообщает в `capabilities`: `"source": "builtin"`. Если каталог **указан,
но невалиден** — воркер не стартует (см. §8, ловушка 1).

## 3. Как выбирается движок

Формат задаёт вид, вид отбирает движки; текст промпта на выбор не влияет
(правило «явный признак запроса» — [`backend-type-isolation.ru.md`](../architecture/backend-type-isolation.ru.md)).

| `format` | вид | форматы артефакта |
|---|---|---|
| `wav` (по умолчанию), `audio`, `flac`, `mp3` | `audio` | `wav`, `flac`, `mp3` |
| `glb`, `mesh`, `3d`, `obj`, `stl` | `mesh` | `glb`, `obj`, `stl` |

Поле `model` в теле задания понимает четыре записи:

| Запись | Пример | Смысл |
|---|---|---|
| пусто | — | модель по умолчанию первого подходящего движка |
| `движок/модель` | `ace-step-1.5/acestep-v15-turbo` | явная связка |
| id модели | `acestep-v15-turbo` | ищется среди движков нужного вида |
| id движка | `ace-step-1.5` | его модель по умолчанию |

Расшифрованная связка пишется обратно в карточку задания (`model`, `engine`) —
чтобы «взялось по умолчанию» было видно, а не выяснялось по звуку. Неизвестная
модель, чужой вид или формат, которого у модели нет, — **HTTP 400** с перечнем
доступного. Молчаливой подмены нет: именно она в image-пути однажды привела к
«неизвестный тип уехал в ollama» (план §5.4, ловушка 1).

## 4. Протокол `http_json`

Движок обязан реализовать пять вещей. Эталон — `cmd/mediaengine-fake`.

### 4.1 `GET /health` (или `healthPath` из каталога)

`2xx` — жив. Проба короткая (2 с) и делается только по запросу оператора
(`GET /api/media/engines`), а не на каждый `capabilities`: иначе VRAM-гейт
балансера платил бы секунды за чужую диагностику.

### 4.2 `POST /generate`

Тело:

```json
{
  "jobId": "job-1a2b3c4d5e6f",
  "model": "acestep-v15-turbo",
  "format": "wav",
  "steps": 30,
  "seed": 0,
  "prompt": "lo-fi beat, 120 bpm",
  "lyrics": "",
  "durationSec": 30,
  "outputDir": "/engine/out/job-1a2b3c4d5e6f",
  "params": { "format": "wav", "steps": 30, "model": "ace-step-1.5/acestep-v15-turbo" }
}
```

- `outputDir` — **куда положить файлы**. Движок в другом контейнере видит общий
  том под своим путём; тогда в каталоге объявляется `outputDirEnv`, и воркер
  присылает путь движка (`<root>/<jobId>`), а не свой (§7, ловушка 3).
- `params` — исходное тело запроса: движок вправе понять свои поля
  (`cfgScale`, `textureResolution`), которых воркер не знает.
- `prompt` и `lyrics` уходят движку как есть; воркер их никуда не журналирует
  (R761: текст клиента не попадает в журналы и диагностику). В карточке задания
  они остаются такими, какими их прислал клиент: это ответ тому же клиенту, а не
  запись в лог.

Ответ — поток JSON-объектов (**NDJSON**) или **один** JSON-объект (движку на
FastAPI/Gradio не нужно уметь поток):

```json
{"event":"progress","percent":40,"stage":"diffusion"}
{"event":"progress","percent":90,"stage":"vae"}
{"event":"done","artifacts":[{"name":"output.wav","format":"wav","bytes":5284432}]}
```

Ошибка:

```json
{"event":"error","code":"cuda_oom","message":"CUDA out of memory"}
```

Правила разбора:

| Что пришло | Что делает воркер |
|---|---|
| `progress` | обновляет процент и стадию задания (`job.progress`, `job.stage`) |
| `done` + артефакты | проверяет, что каждый файл **есть** в `outputDir`, берёт размер с диска |
| `error` | задание → `failed`, текст и код движка попадают в `job.error` |
| неизвестное событие | игнорируется (вперёд-совместимость: метрики нового движка) |
| поток закрылся без `done` | `failed`: «закрыл поток без события done» |
| `done` без артефактов / файла нет | `failed`: «не создал артефакт» |

Размер берётся с диска, а не из ответа: расхождение «движок сказал 5 МБ, файла
нет» иначе всплывало бы у клиента, скачавшего пустоту.

### 4.3 `POST /cancel`

```json
{"jobId": "job-1a2b3c4d5e6f"}
```

Настоящая отмена — это **закрытое соединение**: воркер обрывает запрос, и движок
видит уход клиента. `/cancel` — вежливая просьба для движков, которые считают в
отдельном процессе и умеют прервать его сами. Ответ не важен (2 секунды, без
повторов).

Честность: если движок не умеет отменять в полёте, он объявляет
`"cancelGenerating": false` в каталоге — это видно в `capabilities`, и клиенту
не обещают мгновенную остановку (план §5.4, ловушка 6). Отмена в очереди
(`queued`) не зависит от движка и работает всегда.

### 4.4 `POST /load` и `POST /unload`

Тело `{"model":"..."}`, ответ `2xx` — получилось. `501` или `404` означают
«движок не управляет жизненным циклом» (грузит модель лениво сам) — воркер
отвечает на свою ручку `501 lifecycle_unsupported`, а не врёт «загружено».
Смена модели на ходу не обещается: у большинства медиа-движков одна модель на
процесс (план §5.4, ловушка 5).

### 4.5 Авторизация

Каталог объявляет `tokenEnv` — **имя** переменной с токеном, а не сам токен.
Воркер отправляет его в `X-API-Token`. Пустая переменная — запрос без токена
(движок на loopback).

## 5. Каталог: поля

```json
{
  "id": "ace-step-1.5",
  "kind": "audio",
  "protocol": "http_json",
  "endpoint": "${MEDIA_ACE_STEP_URL:-http://127.0.0.1:18098}",
  "tokenEnv": "MEDIA_ACE_STEP_TOKEN",
  "outputDirEnv": "MEDIA_ACE_STEP_OUTPUT_DIR",
  "enabled": false,
  "cancelGenerating": false,
  "timeoutSec": 900,
  "healthPath": "/health",
  "models": [
    { "id": "acestep-v15-turbo", "vramMb": 4000, "maxDurationSec": 600,
      "formats": ["wav", "flac", "mp3"], "default": true, "steps": 30 }
  ]
}
```

| Поле | Обяз. | Смысл |
|---|---|---|
| `id` | да | имя движка, уникальное в каталоге |
| `kind` | да | `audio` или `mesh` |
| `protocol` | да | `builtin_mock` (встроенная синтетика) или `http_json` |
| `endpoint` | для `http_json` | базовый URL; поддерживает `${VAR}` и `${VAR:-default}` |
| `tokenEnv` | нет | имя переменной с токеном движка |
| `outputDirEnv` | нет | имя переменной с корнем вывода **на стороне движка** |
| `enabled` | нет | отсутствует = включён; `false` = объявлен, но не используется |
| `cancelGenerating` | нет | умеет ли движок отменять в полёте (у синтетики всегда `true`) |
| `timeoutSec` | нет | потолок одного прогона; истёк — `failed` с текстом про `timeoutSec` |
| `healthPath` | нет | путь пробы (по умолчанию `/health`) |
| `models[].id` | да | имя модели; уникально **во всём каталоге** (иначе голое имя двусмысленно) |
| `models[].vramMb` | да | **оценка пика** VRAM для гейта, а не размер файла |
| `models[].formats` | да | форматы этой модели; проверяются на соответствие `kind` |
| `models[].maxDurationSec` | нет | потолок длительности (музыка) |
| `models[].default` | нет | модель по умолчанию (иначе первая) |
| `models[].steps` | нет | сколько шагов просить по умолчанию |

Валидация строгая и собирает **все** замечания сразу: неизвестное поле
(`vramEstimateMb` вместо `vramMb`), повтор `id`, формат не того вида,
`http_json` без `endpoint`, `vramMb <= 0`, синтетика с `flac`, «все движки
выключены». Опечатка в каталоге — ошибка старта, а не «движок без VRAM».

## 6. Что видит клиент

`GET /api/media/capabilities` (её же читает VRAM-гейт балансера):

```json
{
  "source": "catalog:config/media-engine-catalog.json",
  "surface": "/api/media",
  "engines": [
    { "id": "mock-audio", "kind": "audio", "protocol": "builtin_mock",
      "status": "ready", "cancelGenerating": true,
      "models": [{ "id": "mock-tone", "formats": ["wav"], "vramEstimateMb": 512,
                   "steps": 4, "default": true }] },
    { "id": "ace-step-1.5", "kind": "audio", "protocol": "http_json",
      "status": "disabled", "cancelGenerating": false, "timeoutSec": 900,
      "models": [{ "id": "acestep-v15-turbo", "formats": ["wav","flac","mp3"],
                   "vramEstimateMb": 4000, "maxDurationSec": 600, "default": true }] }
  ],
  "formats": { "audio": ["wav","flac","mp3"], "mesh": ["glb","obj","stl"] },
  "limits": { "maxActive": 8, "formats": ["wav","glb"], "vramEstimateMb": 512 }
}
```

- `status`: `ready` (включён) или `disabled` (объявлен, но выключен). Модель
  отдаётся **одной формой** в обоих случаях — клиенту не нужно угадывать имя
  поля.
- `limits.vramEstimateMb` — максимум по **включённым** моделям: это число читает
  VRAM-гейт балансера (`internal/balancer/media_gate.go`). Переименование поля
  сломает гейт молча.
- `limits.formats` — только то, что реально умеют включённые движки.

`GET /api/media/engines` — диагностика: живая health-проба (2 с, параллельно),
`endpoint`, `status: ready|unreachable|disabled`, текст ошибки пробы и счётчики
прогонов `stats` (`runs`/`failed`/`avgMs`/`lastErrorCode`/`lastAt` — статистика
движка, а не пула: счётчики балансера не различают движки).
`POST /api/media/engines/{id}/load|unload` — загрузка/выгрузка модели (без тела
берётся модель по умолчанию). Обе ручки — под `X-API-Token`, как и весь
`/api/media/*`.

## 7. Подключить настоящий движок (порядок)

1. **Образ движка.** Python-сервис, реализующий §4. Обязательные вещи: писать
   артефакты в `outputDir`, отдавать `progress`, честно объявлять
   `cancelGenerating`. Образец — `cmd/mediaengine-fake`.
2. **Compose.** Отдельный файл с зафиксированным `name:` (правило изоляции
   параллельной разработки, план §7.1) или отдельный сервис с профилем — но не в
   профиле `full`, чтобы включение оставалось явным.
3. **Общий том.** Движок и воркер должны видеть один каталог артефактов. Если
   пути разные, задай `outputDirEnv` движка (например
   `MEDIA_ACE_STEP_OUTPUT_DIR=/engine/out`) — воркер пришлёт путь движка.
4. **Адрес.** `MEDIA_ACE_STEP_URL=http://ace-step:18098` (имя контейнера) или
   loopback при одной машине. Каталог при этом не меняется.
5. **Включение.** `"enabled": true` в каталоге. Воркер перезапускается — код не
   менялся.
6. **Калибровка VRAM.** `vramMb` — оценка пика; после первого прогона сверь с
   `nvidia-smi` и поправь. Гейт `balancing.media` берёт число оттуда.
7. **Проверка.** `/api/media/capabilities` → `status: ready`;
   `/api/media/engines` → `ready`; задание через `/v1/media/jobs` даёт файл
   нужного формата.

Синтетику (`mock-*`) из каталога не убирай: на ней держатся smoke-проверки без
GPU, и она доказывает, что «движка нет» отличается от «воркер сломан».

### 7.1 ACE-Step 1.5: мост к настоящему движку

ACE-Step 1.5 уже отдаёт свой HTTP-API — `uv run acestep-api`, порт 8001
([контракт](https://github.com/ACE-Step/ACE-Step-1.5/blob/main/docs/en/API.md),
[модель](https://huggingface.co/ACE-Step/Ace-Step1.5), MIT). Но контракт у него
**другой**, и подключить его «каталогом» нельзя:

| Наш `http_json` (§4) | ACE-Step REST |
|---|---|
| `POST /generate` → поток `progress/done/error` | `POST /release_task` → `{task_id}`; `POST /query_result` → `status` 0/1/2; прогресса нет |
| артефакт лежит в `outputDir` | файл отдаётся ссылкой `GET /v1/audio?path=…` |
| `POST /load` / `POST /unload` | `POST /v1/init`; выгрузки модели нет (`unload` → `501`) |
| отмена — закрытое соединение + `/cancel` | отмены задачи нет: `cancelGenerating: false` |

Поэтому между воркером и движком стоит **мост** — `tools/ace-step-bridge`
(python3, стандартная библиотека, ни torch, ни весов). Он переводит поля
(`format` → `audio_format`, `steps` → `inference_steps`, `durationSec` →
`audio_duration` в границах 10–600 с, `seed` → `use_random_seed=false` + `seed`,
`params.*` — в поля апстрима), опрашивает задачу, скачивает файл по ссылке и
кладёт его в каталог задания.

```
клиент → балансер → mediaworker ──http_json──► мост ──REST──► ACE-Step API
                                        (ol-ace-step-bridge)    (uv run acestep-api)
```

**Честность вместо обещаний.** У ACE-Step нет события прогресса: мост берёт
`avg_job_seconds` из `/v1/stats` и показывает оценку с потолком 90 %, а 100 %
приходит только с реальным `done`. Отмена в полёте невозможна — в `capabilities`
движка стоит `cancelGenerating: false`, отмена в очереди остаётся за воркером,
а запущенная задача на карте довершится (это же написано в §4.3 и в §8, ловушка 5).

**Запуск** (движок — их установщиком, мост — нашим compose-файлом):

```powershell
# 1) настоящий движок (их официальный путь; нужны GPU, ~6-10 ГБ весов и место)
git clone https://github.com/ACE-Step/ACE-Step-1.5; cd ACE-Step-1.5; uv sync
uv run acestep-api                       # http://127.0.0.1:8001, docs/en/API.md

# 2) мост — отдельный compose-проект, профиль media
docker volume create ol-media-artifacts  # если стенд ещё не поднимали
docker compose -f deployments/docker-compose.ace-step.yml --profile media up -d --build

# 3) медиа-воркер стенда (мост публикуется на 127.0.0.1:18098 — это адрес по
#    умолчанию у движка ace-step-1.5 в каталоге)
docker compose -f deployments/docker-compose.stack.yml --profile media up -d

# 4) включить движок: "enabled": true в config/media-engine-catalog.json,
#    перезапустить mediaworker. Код воркера не меняется.
```

| Переменная (`deployments/.env` и compose) | По умолчанию | Смысл |
|---|---|---|
| `ACESTEP_API_URL` | `http://host.docker.internal:8001` | адрес настоящего ACE-Step API (движок на хосте или на другой машине) |
| `ACESTEP_API_KEY` | пусто | ключ апстрима (`ACESTEP_API_KEY` у их сервера) → `Authorization: Bearer` |
| `ACESTEP_BRIDGE_TOKEN` | пусто | наш `X-API-Token`; должен совпасть с `MEDIA_ACE_STEP_TOKEN` у воркера |
| `ACESTEP_BRIDGE_PORT_HOST` | 18098 | внешний порт моста (внутри всегда 18098, loopback) |
| `ACESTEP_THINKING` | true | LM-планирование у ACE-Step: лучше качество, больше VRAM |
| `ACESTEP_TIMEOUT_SEC` | 900 | потолок прогона (у апстрима нет прогресса — «завис» отличается от «долго» только им) |

**VRAM.** Их матрица (docs/en/INSTALL.md): ≤6 ГБ — 2B turbo + INT8 + полный
offload; 6–8 ГБ — 2B turbo + LM `acestep-5Hz-lm-0.6B`; 8–16 ГБ — то же, backend
`vllm`. В каталоге `vramMb: 4000` — оценка пика 2B-турбо; после первого прогона её
надо сверить с `nvidia-smi` (§7, шаг 6): на 8 ГБ «текст + движок» одновременно не
уживаются, профиль `media` для этого и отдельный.

**Что проверено, а что нет.** Проверено без GPU и весов: перевод полей, скачивание
артефакта по ссылке, отказ апстрима (`status=2` → `acestep_failed`), `load` →
`/v1/init`, `unload` → `501`, отмена в полёте — `scripts/media-engines-ace-step-e2e-smoke.ps1`
(12 проверок) на фейковом API (`tools/mock-ace-step-api`). Образ моста собирается
и стартует (проверено против фейкового апстрима на хосте через
`host.docker.internal`). **Не проверено:** сам ACE-Step на карте — качество, время,
фактический пик VRAM (фаза B0 плана). До этого замера `enabled` остаётся `false`.

## 8. Ловушки

1. **Синтетика вместо движка.** Воркер без каталога работает на синтетике и
   выглядит исправным. Поэтому в образ каталог кладётся явным `COPY`
   (`docker/mediaworker/Dockerfile`), а явно указанный несуществующий каталог —
   ошибка старта. В `capabilities` всегда есть `source` — по нему видно, чем
   воркер реально поднялся.
2. **BOM в JSON.** PowerShell 5.1 (`Set-Content -Encoding UTF8`) и часть
   редакторов пишут UTF-8 с BOM, а `json`-декодер на нём падает. Каталог BOM
   терпит (есть тест), но если правку делаешь скриптом — пиши без BOM.
3. **Разные пути к общему тому.** Движок в контейнере видит `/engine/out`, воркер
   — `/app/data/media`. Без `outputDirEnv` движок запишет файл «к себе», а воркер
   вернёт «не создал артефакт». Ошибка честная, но причину видно не сразу.
4. **`vramMb` — оценка.** У диффузионных движков пик ≠ размер весов (активации,
   VAE, пиксельные буферы). Небольшой запас в каталоге лучше OOM в прогоне.
5. **Отмена в полёте.** `DELETE /api/media/jobs/{id}` у движка без отмены
   вернёт 200 (задание станет `canceled`, когда движок отпустит соединение), но
   вычисление на карте может довершиться. Обещать мгновенную остановку нельзя.
6. **Два движка на одной карте.** 8 ГБ не хватает на «9B-текст + движок»
   одновременно; каталог этого не проверяет — за это отвечает гейт
   `balancing.media` и профиль compose.
7. **`model` стал строгим.** Раньше синтетика игнорировала это поле; теперь
   неизвестная модель — 400. Если внешний скрипт слал произвольную строку, он
   получит внятную ошибку и список доступного.

## 9. Проверки

```powershell
# юнит-тесты слоя (без GPU и Docker)
go test -race ./internal/mediaengine/ ./internal/genartifact/ ./internal/genapi/

# сквозная проверка слоя движков: воркер → HTTP-движок, эталон на Go (14 проверок)
powershell -ExecutionPolicy Bypass -File scripts\media-engines-e2e-smoke.ps1

# контракт на ACE-Step-совместимом python-моке (11 проверок): один JSON-объект,
# `done` без артефактов, 501 на /load, отмена в полёте при потоковом ответе
powershell -ExecutionPolicy Bypass -File scripts\media-engines-mock-e2e-smoke.ps1

# МОСТ к настоящему ACE-Step (12 проверок): перевод полей, скачивание артефакта
# по ссылке /v1/audio, отказ апстрима, load→/v1/init, unload→501, отмена в полёте
powershell -ExecutionPolicy Bypass -File scripts\media-engines-ace-step-e2e-smoke.ps1

# контракт воркера на синтетике (10 проверок) и через балансер (16)
powershell -ExecutionPolicy Bypass -File scripts\media-e2e-smoke.ps1
powershell -ExecutionPolicy Bypass -File scripts\media-balancer-e2e-smoke.ps1
```

`media-engines-e2e-smoke.ps1` (эталон на Go) проверяет: `source` из каталога,
выключенный движок как `disabled`, живую пробу `/api/media/engines`, 401 без
токена, задание через внешний движок (WAV/GLB с магией файла), 400 на неизвестную
модель, отказ движка (`failed` с кодом), отмену в полёте (`canceled`), `load` →
200 и `vramEstimateMb` по включённым моделям.

`media-engines-mock-e2e-smoke.ps1` (python-мок) проверяет ровно те ветки §4,
которых Go-эталон не касается: ответ **одним** JSON-объектом вместо NDJSON,
`done` с пустым списком артефактов → `failed` (а не пустая ссылка у клиента),
`501 lifecycle_unsupported` на `/load`, пустой `404`-ответ на `/cancel` (отмена —
закрытое соединение) и отмену в полёте при потоковом ответе python-движка.
Две реализации одного протокола ловят расхождение «воркер случайно понимает
только свой Go-эталон».

## 10. Чего ещё нет

- **Замера ACE-Step на карте** — фаза B0 плана: качество, время генерации и
  фактический пик VRAM. Мост (`tools/ace-step-bridge`) и фейковый апстрим готовы,
  но сам движок в карту ещё не поднимался, поэтому `enabled: false` в каталоге.
  Hunyuan3D 3D-движка нет вовсе; протокол для него уже проверен двумя
  независимыми реализациями (`cmd/mediaengine-fake` и `tools/mock-media-engine`),
  поэтому риск адаптера сводится к самому движку, а не к воркеру.
- **Выбор движка и модели в форме «Медиа» сделан** (`webui/js/modules/media-page.js`):
  список из `GET /api/v1/media/capabilities`, значения — `движок/модель`,
  выключенные движки показаны как `disabled` с пометкой, форматы ограничены
  форматами выбранной модели. Живая проба тоже в форме: страница читает
  `GET /api/v1/media/engines` (админ-прокси с токеном воркера — в браузере токена
  нет, R222) и различает «выключен в каталоге» и «включён, но не отвечает»
  (`ready`/`unreachable`/`disabled` + текст ошибки пробы).
- **Счётчики прогонов по движкам сделаны** (`internal/mediaengine/stats.go`):
  `GET /api/media/engines` отдаёт у каждого движка `stats`
  (`runs`/`failed`/`totalMs`/`avgMs`/`lastMs`/`lastErrorCode`/`lastAt`). Считается
  ровно в одном месте — вокруг `engine.Generate` в `Factory.Work`, поэтому
  «забыли учесть» невозможно. Отмена по контексту (`canceled`) и таймаут
  (`timeout`) НЕ смешиваются с отказом движка (`cuda_oom`, `http_502`): в одной
  колонке они показали бы виноватым движок, которого никто не ронял.
  Чего ещё нет: гистограммы по кодам за период, разреза по моделям, RPS
  (счётчик пула у балансера — не то же самое, что прогоны движка).
- **Перевод сообщений на i18n-каталог.** Ошибки этого слоя — русские литералы
  (`fmt.Errorf`/`errors.New`), поэтому `scripts/i18n-scan.py` их считает. Так же
  написан весь медиа-воркер; перенос в `internal/i18n` (образец —
  `messages_sdworker.go`) — отдельная задача.
- **ComfyUI как альтернативный транспорт** — открытый вопрос плана §8.8.
