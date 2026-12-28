# API Документация Ollama Load Balancer

Полная документация по REST API и WebSocket endpoints.

## Содержание

1. [Обзор API](#обзор-api)
2. [Аутентификация](#аутентификация)
3. [REST API Endpoints](#rest-api-endpoints)
4. [WebSocket API](#websocket-api)
5. [Примеры запросов](#примеры-запросов)
6. [OpenAPI спецификация](#openapi-спецификация)

---

## Обзор API

Балансировщик предоставляет REST API для управления кластером и получения метрик.

### Базовый URL

```
# Management API (управление кластером, метрики, сессии)
http://localhost:18081

# HTTPS (если `tls.enabled=true` в config.json)
# Порт задаётся полем `loadBalancer.tlsPort` (HTTPS proxy) и `tlsPort+1`
# (HTTPS management API). Дефолт в config.example.json не задан — выставьте
# явно, иначе сервер может стартовать на случайном порту.
https://localhost:<loadBalancer.tlsPort>      # proxy (Ollama API)
https://localhost:<loadBalancer.tlsPort + 1>  # management API
```

См. также: `internal/api/tls.go` (`GenerateSelfSignedCert`, `HTTPSRedirectMiddleware`)
и `cmd/balancer/main.go:291-356` (запуск HTTPS-серверов).

### CppWorker (llama.cpp) API

CppWorker предоставляет следующие API помимо проксируемых Ollama эндпоинтов:

| Endpoint | Метод | Описание | Совместимость |
|----------|-------|----------|---------------|
| `/api/generate` | `POST` | Генерация текста (NDJSON) | Ollama-совместимый |
| `/api/chat` | `POST` | Чат (NDJSON, streaming) | Ollama-совместимый |
| `/api/embeddings` | `POST` | Эмбеддинги | Ollama-совместимый |
| `/api/tags` | `GET` | Список моделей (GGUF) | Ollama-совместимый |
| `/api/ollama/generate` | `POST` | Генерация с options | Ollama-совместимый |
| `/api/ollama/tags` | `GET` | Список моделей | Ollama-совместимый |
| `/v1/chat/completions` | `POST` | Chat completions (SSE) | **OpenAI-совместимый** |
| `/v1/completions` | `POST` | Text completions (SSE) | **OpenAI-совместимый** |
| `/v1/embeddings` | `POST` | Embeddings | **OpenAI-совместимый** |
| `/v1/models` | `GET` | Список моделей | **OpenAI-совместимый** |
| `/health` | `GET` | Health check | |
| `/api/models/load` | `POST` | Загрузка GGUF (защита от двойной загрузки) | |
| `/api/models/unload` | `POST` | Выгрузка модели | |
| `/api/models/reload` | `POST` | Unload + load с новыми параметрами (n_ctx, batchSize, numGpuLayers) | |
| `/api/hf/*` | `GET/POST` | HuggingFace интеграция | |

### CppWorker: Ollama-совместимые поля `/api/generate` и `/api/ollama/generate`

Полный маппинг `options.*` на параметры llama.cpp (через `bridge.GenerationParams`):

| Поле запроса | Параметр llama.cpp | Примечание |
|--------------|--------------------|------------|
| `options.temperature` | `Temperature` | |
| `options.top_p` | `TopP` | |
| `options.top_k` | `TopK` | |
| `options.min_p` | `MinP` | |
| `options.typical_p` | `TypicalP` | |
| `options.tfs_z` | `TfsZ` | |
| `options.num_predict` | `NPredict` | |
| `options.num_keep` | `NKeep` | |
| `options.repeat_penalty` | `RepeatPenalty` | |
| `options.frequency_penalty` | `FrequencyPenalty` | |
| `options.presence_penalty` | `PresencePenalty` | |
| `options.repeat_last_n` | `RepeatLastN` | |
| `options.mirostat` | `Mirostat` | |
| `options.mirostat_tau` | `MirostatTau` | |
| `options.mirostat_eta` | `MirostatEta` | |
| `options.seed` | `Seed` | `0` — валидное значение |
| `options.num_ctx` | `NCtxOverride` | per-request n_ctx |
| `options.stop` | `Antiprompts` | string или []string |

Топ-уровневые алиасы: `temperature`, `topP`, `topK`, `minP`, `typicalP`, `tfsZ`, `maxTokens`, `repeatPenalty`, `frequencyPenalty`, `presencePenalty`, `seed`, `numCtx`.

Дополнительные поля: `system` (подставляется перед prompt, если `raw != true`), `template`, `raw`, `format` (принимается для совместимости), `keep_alive` (принимается, unload-таймер не реализован), `context` (принимается, KV-cache follow-up не реализован), `images` (не поддерживается, принимается для совместимости).

### CppWorker: статистика `/api/generate`

Ответ содержит реальные метрики:

- `load_duration` — время с момента загрузки модели до начала генерации (μs).
- `prompt_eval_count` — число токенов prompt, подсчитанное через tokenizer модели (`bridge_count_tokens` / `Backend.CountTokens`).
- `eval_count` — число токенов в ответе.
- `total_duration`, `prompt_eval_duration`, `eval_duration` — длительность в μs.

Если модель вернула пустой `response: ""`, CppWorker возвращает HTTP 500 с полем `error`.

### CppWorker: `/api/chat`

- Поддерживает `messages` с ролями `system`, `user`, `assistant`.
- Для формирования prompt используется `backend.ApplyChatTemplate` (chat template из GGUF); при отсутствии template — fallback на naive формат (`<|user|>` / `<start_of_turn>user`).
- Поддерживает `stream`, `temperature`, `max_tokens`, `num_ctx`, `options.stop`.
- Возвращает `message.role="assistant"`, `done=true` в финальном чанке.

### CppWorker: защита от повторной загрузки

`POST /api/models/load` проверяет `backend.GetModel(name)` перед вызовом `LoadModelWithOpts`:

- Если модель уже загружена с тем же путём и параметрами (`ContextSize`, `BatchSize`, `GPULayers`, `FlashAttnType`, `NUMA`, `UseMmap`, `TensorSplit`) — возвращает `status: "already_loaded"` и не трогает VRAM.
- Если путь или параметры отличаются — сначала вызывается `UnloadModel`, затем `LoadModelWithOpts` (reload-in-place).
- Две одновременные загрузки одной модели сериализуются через `IsModelLoading`: вторая получает 503 с `loading: true`.

### CppWorker: Tool Calling (Function Calling)

CppWorker поддерживает function calling в форматах, совместимых с OpenAI/Ollama:

- `/api/chat` (Ollama NDJSON) с полем `tools: [...]` в запросе.
- `/v1/chat/completions` (OpenAI SSE) с полем `tools: [...]` в запросе.

Поведение:

1. При наличии `tools` в запросе cppworker расширяет system prompt описаниями доступных функций (`buildToolsSystemPrompt` в `cmd/cppworker/tool_calls.go`).
2. После генерации cppworker пытается распарсить tool_calls из plain-text выхода модели через `parseToolCallsFromOutput`.
3. Если распознано — возвращает `finish_reason: "tool_calls"` и `message.tool_calls`.
4. Если НЕ распознано — возвращает обычный текстовый ответ `finish_reason: "stop"`.

#### Поддерживаемые форматы tool_call от моделей

cppworker (`parseToolCallsFromOutput`) и балансер (`detectAndExtractToolCallsFromContent`) распознают следующие форматы:

| # | Формат | Пример | Модели |
|---|--------|--------|--------|
| 1 | Ollama/JSON-массив | `[{"id":"call_x","type":"function","function":{"name":"search","arguments":"..."}}]` | Gemma-4, llama.cpp chat template |
| 2 | Hermes / Qwen 2.5 (XML) | `<tool_call>{"name":"search","arguments":{...}}</tool_call>` | NousResearch Hermes, Qwen 2.5 |
| 3 | Llama-3.x python_tag | `<\|python_tag\|>{"name":"search","parameters":{...}}<\|eom_id\|>` | Llama-3.1+, Meta Llama-3 instruct |
| 4 | Mistral Nemo | `[TOOL_CALLS][{"name":"search","arguments":{...}}]` | Mistral Nemo, Mistral-7B-instruct |
| 5 | JSON внутри markdown | ``` ```json [...] ``` ``` | Универсальный |
| 6 | Single-object JSON | `{"name":"search","arguments":{...}}` | Кастомные модели |
| 7 | JSON с префиксом | `Reasoning... [{"id":"call_x",...}]` | Модели с chain-of-thought |

Распознавание выполняется по приоритету: сначала Hermes, затем Llama-3, затем Mistral, затем стандартный JSON-массив, затем single-object.

#### Поля `tools` (OpenAI/Ollama)

```json
{
  "model": "my-model",
  "messages": [{"role": "user", "content": "What is the weather?"}],
  "tools": [
    {
      "type": "function",
      "function": {
        "name": "search",
        "description": "Search the web",
        "parameters": {
          "type": "object",
          "properties": {
            "q": {"type": "string", "description": "Search query"}
          },
          "required": ["q"]
        }
      }
    }
  ]
}
```

Поддерживается также `tool_choice`:
- `"auto"` (по умолчанию) — модель сама решает, вызывать ли инструмент.
- `"none"` — модель не должна вызывать инструменты.
- `{"type": "function", "function": {"name": "search"}}` — форсированный вызов.

#### Follow-up сообщения от tool результатов

OpenWebUI и другие клиенты отправляют результат вызова инструмента как сообщение с `role: "tool"`:

```json
{
  "role": "tool",
  "tool_call_id": "call_search",
  "name": "search",
  "content": "Result of the search..."
}
```

cppworker сериализует tool-сообщения в prompt модели через `buildChatPrompt` (формат `tool_call_result(<name>): <content>`).

#### Streaming с tools

Для streaming (`stream: true`) при наличии `tools` (Ollama-формат `/api/chat`):

- cppworker стримит токены как обычно через `generateStreamWithRamFallback` (real-time feedback).
- Параллельно накапливает полный output в буфер.
- После завершения генерации проверяет `tool_calls` через `parseToolCallsFromOutput`.
- Если `tool_calls` обнаружены — очищает `content` и эмитит финальный NDJSON chunk с `done: true`, `done_reason: "tool_calls"`, `message.tool_calls`.
- Если НЕ обнаружены — эмитит обычный chunk с `done_reason: "stop"`.

> **Примечание:** До этого cppworker при `stream=true && tools!=[]` отдавал non-streaming JSON через `writeJSON`, что ломало OpenWebUI (он ожидал NDJSON чанки и интерпретировал ответ как "источник использован" без видимого ответа). Теперь исправлено через `writeChatStreamResponseWithTools` в `cmd/cppworker/handlers_chat.go`.

Для OpenAI-формата `/v1/chat/completions` streaming с tools использует `writeToolCallsStream` или `writeStaticTextStream` (SSE).

Балансер (`internal/balancer/llamacpp_translate_resp.go`) дополнительно пытается распарсить tool_calls из content SSE chunk'ов через `detectAndExtractToolCallsFromContent`, чтобы восстановить структурированные tool_calls даже если cppworker их не распознал.

#### Известные ограничения

- Ollama Modelfile templates (`template`, `system` в `.gguf.json`) не применяются — cppworker использует chat template из GGUF или naive fallback.
- Ollama registry (`ollama pull llama3`) не поддерживается; для загрузки моделей используй `hf:<repo>/<file.gguf>` через `/api/pull` или `/api/hf/download`.
- Vision/мультимодальные tools (image inputs) не поддерживаются — модель получит только текстовую часть.

### CppWorker: per-model profiles (управление n_ctx)

**Полная документация:** [cppworker-model-params.md](../features/cppworker-model-params.ru.md).

Эти endpoint'ы позволяют задать `n_ctx` и другие параметры инференса для конкретной модели на cppworker. Используется для решения проблемы `n_ctx overflow` в Cline/OpenWebUI.

| Endpoint | Метод | Описание | Auth |
|----------|-------|----------|------|
| `/api/v1/cppworker/model-profiles` | `GET` | Список всех per-model профилей | ✅ |
| `/api/v1/cppworker/model-profiles/{name}` | `GET` | Получить профиль для модели | ✅ |
| `/api/v1/cppworker/model-profiles/{name}` | `PUT` | Создать/обновить профиль + save в config.json | ✅ |
| `/api/v1/cppworker/model-profiles/{name}` | `DELETE` | Удалить профиль | ✅ |
| `/api/v1/cppworker/model-profiles/{name}/apply` | `POST` | Save + reload модели на всех llama_cpp бэкендах | ✅ |

**Почему окно меньше, чем модель умеет (R267 + R319).** Оба `GET`-ответа несут рядом с
профилем вычисленную причину ограничения окна — чтобы не искать её в compose-файле:

```json
{
  "models": { "gemma-4-E4B-it-Q4_K_M": { "contextLength": 32768, ... } },
  "effectiveContext": {
    "gemma-4-E4B-it-Q4_K_M": {
      "effectiveContextLength": 32768,
      "limitedBy": "env",
      "limitReason": "окно модели задано 16384, но LB_NCTX_RELOAD_MAX_N_CTX=32768 разрешает авто-рост только до него",
      "envCeiling": 32768
    }
  },
  "nctxCeiling": {
    "envCeiling": 32768,
    "limitedBy": "env",
    "reason": "потолок авто-роста окна LB_NCTX_RELOAD_MAX_N_CTX=32768; заявленное в профиле модели окно может быть выше — тогда режет профиль, а не env"
  }
}
```

`effectiveContext` строится только по СУЩЕСТВУЮЩИМ профилям; `nctxCeiling` — кластерное
значение и присутствует всегда (в том числе когда профилей нет). `envCeiling: 0` означает
«потолок авто-роста не задан»: окно режет только физика (`feasible_max_context` / `gguf_max_context`),
проверяемая на загрузке.

**3-tier resolver (приоритет при прокидывании n_ctx в cppworker):**

1. `body.options.num_ctx` (Ollama) / `body.num_ctx` (OpenAI) — **всегда побеждает** (Tier 1)
2. `config.LlamaCppModelProfiles[modelName].ContextLength` — Tier 2
3. `state.Backend.CppWorkerConfig.ContextLength` (per-backend default) — Tier 3

Резолв передаётся в cppworker через HTTP-header `X-Cpp-Ctx: <value>`.

**Пример (создать профиль с n_ctx=32768 для gemma-4):**

```bash
curl -X PUT http://localhost:18081/api/v1/cppworker/model-profiles/gemma-4-E4B-it-Q4_K_M \
  -H "Content-Type: application/json" \
  -H "X-API-Token: your-token" \
  -d '{
    "contextLength": 32768,
    "batchSize": 1024,
    "numGpuLayers": -1,
    "flashAttn": true,
    "placementPolicy": "auto",
    "notes": "Cline + long system prompt"
  }'
```

**Пример (применить — save + reload на всех бэкендах):**

```bash
curl -X POST http://localhost:18081/api/v1/cppworker/model-profiles/gemma-4-E4B-it-Q4_K_M/apply \
  -H "Content-Type: application/json" \
  -H "X-API-Token: your-token" \
  -d '{ "contextLength": 65536 }'
```

Неудачный результат по бэкенду содержит и человекочитаемое `message`, и
стабильный `errorCode`: например `operator_gate_disabled` при выключенном
MoE/MTP-preflight-гейте воркера, `cppworker_unreachable` при транспортной
ошибке и `apply_timeout` при таймауте ожидания in-flight в async-пути.

**Валидация профиля:** `contextLength` ∈ `[256, 262144]` (256K — нативный max для gemma-4), `batchSize >= 1`, `numGpuLayers >= -2` (`-2` = auto по memfit, `-1` = все слои). `placementPolicy` — `auto` (по умолчанию), `require_full_vram` или `allow_partial_offload`; неизвестное значение — `400`. `require_full_vram` требует, чтобы веса и KV целиком помещались в VRAM: при нехватке загрузка отклоняется с требуемым и доступным объёмом, без RAM и partial offload. Политика доезжает до загрузки, reload и lazy-load.

### CppWorker: Admin / Diagnostics API

Эти endpoint'ы живут **на самом cppworker** (порт 18092), а не на балансере.
Предназначены для диагностики и runtime-управления — обычно используются
WebUI-страницей GGUF или админскими скриптами, не публичными клиентами.

| Endpoint | Метод | Описание | Auth |
|----------|-------|----------|------|
| `/health` | `GET` | Health check (Liveness probe) | ❌ |
| `/api/health` | `GET` | Алиас `/health` | ❌ |
| `/info` | `GET` | Версия, env, build-info | ❌ |
| `/api/info` | `GET` | Алиас `/info` | ❌ |
| `/api/gpu` | `GET` | GPU info (NVML) | ❌ |
| `/api/models` | `GET` | Список загруженных моделей (`{count, models:[...]}`) | ❌ |
| `/api/model` | `GET` | Получить инфо по конкретной модели (по `?name=`) | ❌ |
| `/api/models/files` | `GET` | Список `.gguf` в `modelsDir` + живой инвентарь: `scannedAt`, `changedAt`, `added`, `removed`, `resized`, `dirError`, `rescanTtlSec`, `scans`, `changes`. Пересканирует каталог по TTL (`CPPWORKER_MODELS_RESCAN_SEC`, default 30 с); `?refresh=1` — принудительно. Недоступный каталог даёт `count=0` + `dirError` (а не старый кэш) | ❌ |
| `/api/models/refresh` | `POST` | Принудительная проверка каталога моделей на диске (тот же ответ, что `/api/models/files`). Используется кнопкой «Проверить наличие» в WebUI и принудительным обновлением каталога балансером | ❌ |
| `/api/models/load` | `POST` | Загрузить модель | ❌ |
| `/api/models/load/progress` | `GET` | Прогресс загрузки (polling) | ❌ |
| `/load` | `POST` | Alias для `/api/models/load` (используется balancer warmup) | ❌ |
| `/api/models/unload` | `POST` | Выгрузить модель | ❌ |
| `/api/models/reload` | `POST` | Unload + load с новыми параметрами | ✅ API_TOKEN |
| `/api/models/delete` | `POST` | Удалить GGUF-файл с диска | ❌ |
| `/api/delete` | `POST` | Ollama-совместимый alias для `delete` | ❌ |
| `/api/v1/cppworker/config` | `GET` | Текущий config (env+defaults merged); R1126 также возвращает `rpcServerSummary.state` (busy/idle/unavailable/down/restarting/disabled/unknown) из worker RPC-лога для WebUI | ❌ |
| `/api/v1/cppworker/config/update` | `POST` | Apply override-параметров | ✅ API_TOKEN |
| `/api/v1/cppworker/config/reload` | `POST` | Reload конфига | ✅ API_TOKEN |
| `/api/v1/cppworker/config/runtime` | `GET` | Runtime-параметры загруженных моделей (n_ctx, gpu_layers, `default_num_predict`, `output_budget_ceiling`) | ❌ |
| `/api/tokenize` | `POST` | R467: точный подсчёт токенов токенизатором модели. Тело `{"model":"…","text":"…"}` либо `{"model":"…","messages":[{"role":"user","content":"…"}]}`. Ответ: `tokens`, `source` (`tokenizer` — модель загружена; `estimate` — эвристика, модели нет), `model_loaded`, `notice` (одна строка: chat template и `tools[]` НЕ применяются + причина, если число — оценка). Нужен потому, что решения про окно на стороне балансера опираются на эвристику, завышающую в 2–3 раза | ✅ API_TOKEN |
| `/api/v1/diag/summary` | `GET` | R476: сводка стенда для разбора одним ответом — `version` (сборка), `flags` (`set`/`unset` по белому списку), `nctx_reload`, `nctx_ceiling`, `model_profiles` (профиль + действующее окно), `cluster` (бэкенды, модели, очередь), `queue_stats`. Секретов не содержит | ✅ Admin/сессия |
| `/api/v1/diag/bundle` | `GET` | R476: zip-архив для передачи разработчику — `summary.json`, `balancer-logs.txt` (кольцевой буфер), `flags.txt`, `measurements.json` (R1250), `backends/<id>.bundle.zip` (диагностика воркера), `backends/<id>.info.json`, `README.txt`. Токены и пароли не попадают | ✅ Admin/сессия |
| `/api/v1/cppworker/debug/bundle` | `GET` | R476/R909 (воркер): zip-архив воркера — `info.json`, `logs.txt` (кольцевой буфер, `CPPWORKER_LOG_BUFFER_ENTRIES`), `last-prompt.json`, `last-stream.json`, `prompt-last.txt`, `request-last.json`, `unparsed-tool-calls.jsonl`, `unparsed-ring.json`, `env.json` (белый список), `rpc-server-log.json` (R1124: RPC-лог до 2000 строк с `logLines`/`logDropped`/`lastExit`; R1125 добавляет `summary.state` busy/idle/unavailable/down/restarting и счётчики accepted/closed/open), `crash-evidence-current.json`, `crash-evidence-previous.json`, `README.txt` | ✅ `X-API-Token` |
| `/api/v1/cppworker/crash-evidence` | `GET` | R909 (воркер): `current`/`previous` снимки последнего состояния — хвост llama.cpp, статус/лог RPC-узла, последние ошибки загрузки и хвост Go-логов. Предыдущий запуск сохраняется после перезапуска в `/app/config/cppworker-crash-evidence.json.previous` | ✅ `X-API-Token` |
| `/api/v1/cppworker/reset-reload-counter` | `POST` | Сброс `ramFallbackAttempts` (cycle counter) | ✅ API_TOKEN |
| `/api/v1/cppworker/health` | `GET` | Health check (v1 namespace) | ❌ |
| `/api/v1/cppworker/metrics` | `GET` | Метрики (Prometheus-совместимые) | ❌ |
| `/api/v1/cppworker/debug/last-prompt` | `GET` | Последний prompt, вызвавший 413 | ✅ API_TOKEN |
| `/api/v1/cppworker/debug/last-stream` | `GET` | Snapshot последнего стрима (для диагностики disconnect) | ✅ API_TOKEN |
| `/api/v1/cppworker/debug/last-stream/clear` | `POST` | Очистить snapshot | ✅ API_TOKEN |
| `/api/diagnostics` | `GET` | Полный диагностический JSON | ❌ |
| `/api/diagnostics/models` | `GET` | Диагностика по моделям | ❌ |
| `/api/diagnostics/load` | `GET` | Диагностика последней загрузки | ❌ |
| `/api/diagnostics/clear` | `POST` | Очистить диагностику | ❌ |

См. `cmd/cppworker/router.go` для регистрации всех маршрутов.

**Факты раскладки в ответах о загруженных моделях (R933).** `/api/models` и
`/api/v1/cppworker/config/runtime` включают `split_mode`, `main_gpu` и
`use_mlock`; runtime-ответы уже включают `tensor_split`. Это итоговые значения
после автоматического планирования tensor split, поэтому `main_gpu: 0` —
реальное значение, а не «не задано». Старые воркеры могут не отдавать новые
поля; клиент обязан отличать отсутствие от нуля. Карточка загруженной модели
GGUF показывает их чипами `split_mode`, `main_gpu`, `mlock`, `tensor_split`.

**Расширенные параметры (`advanced`).** `/api/models` отдаёт `advanced` как
**запрошенный** план загрузки, а не как read-back из llama.cpp. WebUI
подписывает эти строки «запрошено»; пока отдельного `AdvancedEffective` нет,
клиент не должен считать этот объект доказательством того, что движок применил
каждое значение.

#### `/api/info`: идентичность сборки (R448/R486/R862)

`/api/info` (алиас `/info`) — снимок узла без токена. Идентичность llama.cpp с
R862 берётся ТОЛЬКО из образа (build-аргументы `LLAMA_BUILD` / `LLAMA_BUILD_DATE` /
`RPC_PROTO` → `ENV CPPWORKER_LLAMA_BUILD_BAKED` + ldflags `-X pkg/version.LlamaCommit`):

| Поле | Значение |
|---|---|
| `build_commit`, `build_commit_full`, `build_date`, `build_version`, `build_author`, `build_image_tag`, `build_service` | штамп сборки сервиса (`pkg/version`) |
| `llama_commit`, `llama_date` | коммит и дата llama.cpp, запечённые в образ |
| `llama_build`, `llama_build_date` | то же «одной строкой» для панелей: `коммит [дата]` |
| `llama_build_source` | откуда взята идентичность: `ldflags` (штамп в бинарь — норма), `env_baked_legacy` (старый образ с env-значением), `none` (не запечена) |
| `llama_build_env` | рантайм-значение `CPPWORKER_LLAMA_BUILD`, если задано: только диагностика |
| `llama_build_env_ignored` | `true`, если рантайм-переменная задана: она ИГНОРИРУЕТСЯ, версия остаётся запечённой |
| `llama_build_mismatch` | `true`, только если запечённая идентичность противоречит бинарю; при `ldflags` всегда `false`. Расхождение env ↔ образ здесь НЕ отражается |
| `rpc_proto` | версия протокола RPC из `ggml-rpc.h`; её же сравнивает гейт раскладки R115 |
| `cuda_arch_built`, `cuda_arch_ok`, `cuda_arch_warning` | архитектуры, запечённые в образ, против фактической карты |
| `max_n_ctx` | потолок окна из `CPPWORKER_MAX_N_CTX` (`0` — не задан) |
| `net` | факты о сети узла (интерфейс, MTU, скорость линка) — это не замер канала |

Проверка одной строкой:

```bash
curl -s http://localhost:18092/api/info \
  | jq '{llama_build, llama_build_date, llama_build_source, llama_build_env, llama_build_env_ignored, llama_build_mismatch, rpc_proto}'
```

Если в `deployments/.env` остались `CPPWORKER_LLAMA_BUILD`/`_DATE`, воркер пишет
WARN «заданы, но ИГНОРИРУЮТСЯ», а `scripts/check-image-tags.ps1` падает: версия
меняется только пересборкой образа.

## Anthropic Messages API (через балансер)

R247 (2026-10-26): Anthropic-native клиенты (Claude Code, `anthropic` SDK) обслуживает балансер. Обработчик транслирует запрос во внутреннюю OpenAI-поверхность и ответ обратно, поэтому инструменты, strict-схемы, tool-история, повторы и правила admission работают так же, как на `/v1/chat/completions`.

| Эндпоинт | Метод | Описание |
|---|---|---|
| `/v1/messages` | `POST` | Anthropic Messages API (поток и не-поток) |
| `/v1/messages/count_tokens` | `POST` | Консервативная оценка токенов (`X-Token-Count-Estimate: chars/3`) |

**Что транслируется:** `system` (строка или текстовые блоки), блоки `messages[].content`
(`text`, `image`, `tool_use`, `tool_result`), `tools[].input_schema` → `parameters`,
`tool_choice` (`auto` → `auto`, `any` → `required`, `tool{name}` → вынужденная функция),
`max_tokens`, `stop_sequences`, `temperature`, `top_p`.

**Ответ:** блоки `content[]` — `text` / `tool_use` (`input` всегда объект),
`stop_reason` (`end_turn` / `tool_use` / `max_tokens`), `usage`
(`input_tokens` / `output_tokens`).

**События потока (порядок Anthropic):** `message_start`, `content_block_start`
(`text` или `tool_use`), `content_block_delta` (`text_delta` / `input_json_delta`),
`content_block_stop`, `message_delta` (`stop_reason` + `output_tokens`), `message_stop`.

**Ошибки:** `{"type":"error","error":{"type":...,"message":...}}` с типами
`invalid_request_error`, `request_too_large`, `overload_error`, `api_error`.

**Не транслируется (осознанно):** `thinking`-блоки с `signature`, `cache_control`;
`input_tokens` в `message_start` отправляется как `0` (usage приезжает позже в
`message_delta`). Живой контракт: `scripts/webui-e2e/client-expectations-r247.js`,
профили `anthropic-sdk` и `anthropic-error-shape`.

## OpenAI Responses API (через балансер)

R247 (2026-10-26): Codex-style клиенты, которые ходят только в `/v1/responses`, обслуживает балансер. Подход тот же, что у Anthropic-поверхности: трансляция во внутреннюю `/v1/chat/completions` и обратно, поэтому инструменты, strict-схемы, tool-история, повторы и admission работают так же, как на chat-поверхности.

| Эндпоинт | Метод | Описание |
|---|---|---|
| `/v1/responses` | `POST` | OpenAI Responses API (поток и не-поток) |

**Отображение запроса:** `instructions` → системное сообщение; `input` строкой или
items (`message`, `function_call` → assistant `tool_calls`, `function_call_output` →
`role:"tool"`); `tools[]` плоской формы (`{type:"function", name, description, parameters, strict}`)
→ `tools[].function`; `tool_choice` (`auto`/`none`/`required` или
`{type:"function", name}` → вынужденная функция); `max_output_tokens` → `max_tokens`;
`temperature`, `top_p`, `stream`.

**Ответ:** `{id: "resp_…", object: "response", status: "completed", output[], output_text, usage}`,
где `output[]` — items `message` с `content[] = [{type:"output_text", text, annotations}]`
и items `function_call` (`call_id`, `name`, `arguments` — **строка**).

**События потока:** `response.created`, `response.output_item.added`,
`response.content_part.added`, `response.output_text.delta` / `.done`,
`response.content_part.done`, `response.function_call_arguments.delta` / `.done`,
`response.output_item.done`, `response.completed` — с монотонным `sequence_number`.

**Ошибки:** `{"error":{"message","type","param","code"}}` с `type = invalid_request_error`
или `api_error`.

**Не поддерживается (честный отказ):** `previous_response_id` возвращает HTTP 400 с
объяснением — состояние диалога не хранится, присылайте полную историю в `input`.
Живой контракт: `scripts/webui-e2e/client-expectations-r247.js`, профили
`codex-responses` и `responses-error-shape`.

## GGUF Backend Proxy API (через балансер)

Белансировщик предоставляет **универсальный proxy** для всех эндпоинтов CppWorker, чтобы WebUI и внешние клиенты могли общаться с CppWorker **через балансер**, не делая прямые HTTP-запросы (которые ломаются в Docker-окружении из-за CORS и недоступности `host.docker.internal` в браузере).

**Формат URL:**

```
/api/v1/gguf/backends/{backendId}/proxy/<cppworker-path>
```

**Примеры:**

| Запрос | Backend `llama_gpu` | CppWorker |
|---|---|---|
| `GET /api/v1/gguf/backends/llama_gpu/proxy/info` | llama_gpu | `GET /info` |
| `GET /api/v1/gguf/backends/llama_gpu/proxy/api/gpu` | llama_gpu | `GET /api/gpu` |
| `GET /api/v1/gguf/backends/llama_gpu/proxy/api/models` | llama_gpu | `GET /api/models` |
| `GET /api/v1/gguf/backends/llama_gpu/proxy/api/models/files` | llama_gpu | `GET /api/models/files` |
| `GET /api/v1/gguf/backends/llama_gpu/proxy/api/hf/search?query=...` | llama_gpu | `GET /api/hf/search?query=...` |
| `GET /api/v1/gguf/backends/llama_gpu/proxy/api/hf/files?modelId=...` | llama_gpu | `GET /api/hf/files?modelId=...` |
| `POST /api/v1/gguf/backends/llama_gpu/proxy/api/hf/download` | llama_gpu | `POST /api/hf/download` |
| `GET /api/v1/gguf/backends/llama_gpu/proxy/api/hf/progress?modelId=...&filename=...` | llama_gpu | `GET /api/hf/progress?modelId=...&filename=...` |
| `GET /api/v1/gguf/backends/llama_gpu/proxy/api/hf/downloads` | llama_gpu | `GET /api/hf/downloads` |
| `POST /api/v1/gguf/backends/llama_gpu/proxy/api/hf/cancel` | llama_gpu | `POST /api/hf/cancel` |
| `POST /api/v1/gguf/backends/llama_gpu/proxy/api/models/load` | llama_gpu | `POST /api/models/load` |
| `POST /api/v1/gguf/backends/llama_gpu/proxy/api/models/unload` | llama_gpu | `POST /api/models/unload` |
| `POST /api/v1/gguf/backends/llama_gpu/proxy/api/models/delete` | llama_gpu | `POST /api/models/delete` |

### Особенности

- **Проксирование прозрачно**: HTTP-метод, headers (включая `X-HF-Token`), query string и JSON body передаются в CppWorker без изменений.
- **Хост автоматически резолвится**: если бэкенд зарегистрирован с `host=host.docker.internal`, прокси заменяет его на `localhost` (в браузере `host.docker.internal` не резолвится).
- **Таймаут**: 90 секунд (HF search/download могут занимать до 60-90s, особенно search с параллельной загрузкой файлов).
- **Понятные сообщения об ошибках**: при сетевых проблемах возвращается `502 Bad Gateway` / `504 Gateway Timeout` с указанием адреса CppWorker.

### Примеры curl

```bash
# Получить версию CppWorker
curl http://localhost:18081/api/v1/gguf/backends/llama_gpu/proxy/info

# Скачать модель с HuggingFace (с HF token для gated репозиториев)
curl -X POST http://localhost:18081/api/v1/gguf/backends/llama_gpu/proxy/api/hf/download \
  -H 'Content-Type: application/json' \
  -H 'X-HF-Token: hf_xxxxxxxxxxxx' \
  -d '{"modelId":"TheBloke/Llama-2-7B-GGUF","filename":"llama-2-7b.Q4_K_M.gguf","revision":"main"}'

# Получить список активных загрузок
curl http://localhost:18081/api/v1/gguf/backends/llama_gpu/proxy/api/hf/downloads

# Удалить модель
curl -X POST http://localhost:18081/api/v1/gguf/backends/llama_gpu/proxy/api/models/delete \
  -H 'Content-Type: application/json' \
  -d '{"name":"llama-3-8b-q4_K_M.gguf"}'
```

### Коды ответов

| Код | Причина |
|---|---|
| 200 / 202 | Успешный ответ от CppWorker (статус и тело копируются дословно) |
| 400 | Невалидный URL (не указана секция `proxy/`) |
| 404 | Бэкенд с указанным ID не найден или имеет тип не `llama_cpp` |
| 502 | CppWorker недоступен (connection refused, host unresolvable) |
| 504 | CppWorker не отвечает (timeout) |
| Метод != GET/POST/DELETE/PUT | 405 Method Not Allowed |

> **Форматы стриминга:**
> - `/api/generate`, `/api/chat`, `/api/ollama/generate` → **NDJSON** (`application/x-ndjson`)
> - `/v1/chat/completions`, `/v1/completions` → **SSE** (`text/event-stream`) с финальным `[DONE]`

### Проксирование Ollama API

Балансировщик проксирует стандартные Ollama API endpoint'ы на порту `18080`. Все запросы к Ollama проходят через балансировщик с session stickiness, model affinity, queue management и retry/failover.

**Базовый URL:**
```
http://localhost:18080
```

| Endpoint | Метод | Описание | Особенности проксирования |
|----------|-------|----------|--------------------------|
| `/api/generate` | `POST` | Генерация текста | Session stickiness, streaming/SSE, retry до 3 попыток |
| `/api/chat` | `POST` | Чат | Session stickiness, streaming/SSE, retry до 3 попыток |
| `/api/embed` | `POST` | Эмбеддинги | Session stickiness, retry до 3 попыток |
| `/api/embeddings` | `POST` | Эмбеддинги (legacy) | Session stickiness, retry до 3 попыток |
| `/api/tags` | `GET` | Список моделей | **Агрегация** со всех бэкендов, дедупликация |
| `/api/version` | `GET` | Версия Ollama | Возвращает версию балансировщика |
| `/api/ps` | `GET` | Статус загруженных моделей | **Агрегация** со всех бэкендов |
| `/api/show` | `POST` | Информация о модели | Роутинг на бэкенд с загруженной моделью |
| `/api/create` | `POST` | Создание модели | Роутинг на бэкенд с макс. свободными ресурсами |
| `/api/pull` | `POST` | Загрузка модели | Роутинг на бэкенд с макс. свободными ресурсами |
| `/api/delete` | `DELETE` | Удаление модели | **Broadcast** на все бэкенды с моделью |
| `/api/copy` | `POST` | Копирование модели | Роутинг на бэкенд с исходной моделью |
| `/api/push` | `POST` | Публикация модели | Роутинг на бэкенд с моделью |

**Заголовки для управления сессиями:**
- `X-Client-ID` — приоритетный стабильный идентификатор экземпляра клиента (рекомендуется)
- `X-Tab-ID` — дополнительный идентификатор вкладки/задачи внутри одного `X-Client-ID`
- `X-Session-ID` — альтернативный идентификатор сессии; это не служебный
  `X-Session-ID`, который балансер выдаёт воркеру и в ответе
- `X-Client-Name` — имя клиента (Cline, OpenWebUI, etc.) для мониторинга
- `X-OllamaLegion-Parent-Session` (или `X-Parent-Session-ID`) — явный id родительской сессии для мониторинга; по текстам запросов не угадывается

> **Примечание:** `X-Client-ID` без эфемерного порта гарантирует стабильность сессии при NAT. Если заголовки не переданы, используется IP без порта.
>
> **Два Cline на одной машине (R1218).** Один IP/User-Agent/`client_key` не
> различает два экземпляра Cline. Различать их по conversation fingerprint
> можно только как fallback: при compaction, одинаковом старте проекта или
> повторной отправке служебного `X-Session-ID` это не изоляция. Для каждого
> экземпляра задайте уникальный `X-Client-ID` (и при необходимости
> `X-Tab-ID`) через адаптер/локальный прокси; если заголовки задать нельзя,
> используйте разные `Authorization`-токены на экземпляр (они входят в
> клиентский fingerprint). Не передавайте служебный `X-Session-ID` из ответа
> обратно как клиентский: это внутренний routing ID. Диагностика показывает
> `identity.resolved_session_id`; очередь/монитор должны использовать его, а
> не `session_key`. Если один fingerprint встречается в нескольких беседах без
> явного клиентского заголовка, диагностика добавляет предупреждение в
> `identity_collision_warnings`.

### Детальное описание Ollama endpoint'ов

#### GET /api/tags

Агрегация списка локальных моделей со всех доступных бэкендов (включая `healthy` и `degraded`). Модели дедуплицируются по полю `name` — если одна и та же модель присутствует на нескольких бэкендах, в итоговом списке она появляется один раз. Результат сортируется по имени для детерминированного порядка.

**Особенности проксирования:**
- Параллельные запросы ко всем бэкендам (timeout 5 секунд на каждый)
- Дедупликация по полю `name`
- Включаются `healthy` и `degraded` бэкенды

**Пример ответа:**

```json
{
  "models": [
    {
      "name": "llama3.1:8b",
      "model": "llama3.1:8b",
      "modified_at": "2024-06-15T10:30:00Z",
      "size": 4928300000,
      "digest": "sha256:abc123...",
      "details": {
        "family": "llama",
        "parameter_size": "8B",
        "quantization_level": "Q4_0"
      }
    },
    {
      "name": "qwen2.5:14b",
      "model": "qwen2.5:14b",
      "modified_at": "2024-06-15T11:00:00Z",
      "size": 8965234567,
      "digest": "sha256:def456...",
      "details": {
        "family": "qwen",
        "parameter_size": "14B",
        "quantization_level": "Q4_K_M"
      }
    }
  ]
}
```

#### GET /api/ps

Агрегация списка запущенных моделей со всех бэкендов. Показывает модели, которые в данный момент загружены в VRAM.

**Пример ответа:**

```json
{
  "models": [
    {
      "name": "llama3.1:8b",
      "size": 4928300000,
      "digest": "sha256:abc123...",
      "expires_at": "2024-06-15T11:00:00Z",
      "size_vram": 6000000000
    }
  ]
}
```

#### GET /api/version

Возвращает версию балансировщика + версии всех доступных бэкендов.

**Пример ответа:**

```json
{
  "version": "ollamalegion-1.0.0",
  "ollamaVersions": {
    "backend-1": "0.3.0",
    "backend-2": "0.3.0"
  }
}
```

#### POST /api/show

Информация о модели. Запрос маршрутизируется на бэкенд, где модель уже загружена (RunningModels). Если модель не найдена — fallback на любой healthy бэкенд.

**Запрос:**

```json
{
  "name": "llama3.1:8b"
}
```

**Особенности проксирования:**
- Роутинг через `findBackendWithModel()` → `RunningModels`
- Fallback на `selectAnyHealthy()` если модель не загружена

#### POST /api/create

Создание модели. Запрос маршрутизируется на бэкенд с максимальными свободными ресурсами.

**Запрос:**

```json
{
  "name": "custom-model",
  "modelfile": "FROM llama3.1:8b\nPARAMETER temperature 0.7"
}
```

**Особенности проксирования:**
- Роутинг через `selectBackendByResources()`
- SSE streaming ответ с прогрессом создания

#### POST /api/pull

Загрузка модели. Запрос маршрутизируется на бэкенд с максимальными свободными ресурсами.

**Запрос:**

```json
{
  "name": "llama3.1:8b"
}
```

**Особенности проксирования:**
- Роутинг через `selectBackendByResources()`
- SSE streaming ответ с прогрессом загрузки (status + completed/total)

#### DELETE /api/delete

Удаление модели со всех бэкендов, где она присутствует.

**Запрос:**

```json
{
  "name": "llama3.1:8b"
}
```

**Особенности проксирования:**
- **Broadcast** на все бэкенды с моделью (`findBackendsWithModel`)
- Параллельные запросы, возвращается первый успешный ответ
- Body закрывается для всех ненужных ответов (защита от утечки соединений)

#### POST /api/copy

Копирование модели. Запрос маршрутизируется на бэкенд с исходной моделью.

**Запрос:**

```json
{
  "source": "llama3.1:8b",
  "destination": "llama3.1:8b-custom"
}
```

**Особенности проксирования:**
- Роутинг через `findBackendWithModel(req.Source)`
- Body восстанавливается для проксирования (`readBody` + `io.NopCloser`)

#### POST /api/push

Публикация модели. Запрос маршрутизируется на бэкенд с моделью.

**Запрос:**

```json
{
  "name": "llama3.1:8b"
}
```

**Особенности проксирования:**
- Роутинг через `findBackendWithModel()`
- SSE streaming ответ с прогрессом публикации

### Формат данных

- **Request**: JSON
- **Response**: JSON
- **Content-Type**: `application/json`

### Коды ответов

| Код | Описание |
|-----|----------|
| `200` | Успешный запрос |
| `201` | Ресурс создан |
| `400` | Неверный запрос |
| `401` | Неавторизовано |
| `403` | Доступ запрещен |
| `404` | Ресурс не найден |
| `409` | Конфликт (ресурс уже существует) |
| `500` | Внутренняя ошибка сервера |
| `503` | Сервис недоступен |

---

## Аутентификация

API использует токен-аутентификацию на основе заголовка `X-API-Token`. Аутентификацию можно **включить или отключить** в конфигурации балансера (`config.json` → `auth.enabled`).

| Состояние auth | Поведение |
|----------------|-----------|
| `enabled: false` | Все endpoint'ы публичные, токен не требуется |
| `enabled: true` | Защищённые endpoint'ы требуют валидный токен в заголовке |

### Включение/отключение аутентификации

В `config.json`:

```json
{
  "auth": {
    "enabled": true,
    "tokens": ["your-master-token"],
    "headerName": "X-API-Token"
  }
}
```

- `enabled: false` — публичный доступ ко всем endpoint'ам (удобно для разработки и внутренних сетей)
- `tokens` — список валидных токенов; **первый токен** = master (используется для генерации новых токенов)
- `headerName` — имя HTTP-заголовка (по умолчанию `X-API-Token`)

### Матрица endpoint'ов и аутентификации

| Endpoint | Метод | Auth требуется | Примечание |
|----------|-------|----------------|------------|
| `GET /api/v1/health` | — | ❌ Нет | Публичный, используется WebUI для определения настроек |
| `GET /api/v1/ratelimit/status` | — | ❌ Нет | Публичный |
| `GET /api/v1/auth/status` | — | ✅ Да | Требует токен |
| `POST /api/v1/auth/token` | — | ✅ Master only | Генерация нового токена |
| `GET /api/v1/cluster` | — | ✅ Да | |
| `GET /api/v1/backends` | — | ✅ Да | |
| `POST /api/v1/backends` | — | ✅ Да | |
| `/api/v1/backends/{id}/assistant-policy` | GET/PUT/POST | ✅ Да | Legacy strict policy: режим `off|strict`; сохраняет `toolLoopGuard`/`clientGuidance` |
| `/api/v1/backends/{id}/runtime-policy` | GET/PUT/POST/DELETE | ✅ Да | Единая policy: `assistantPolicy`, `toolLoopGuard`, `clientGuidance`; sidecar `assistant-policy.json` |
| `GET /api/v1/metrics` | — | ✅ Да | |
| `GET /api/v1/models` | — | ✅ Да | |
| `GET /api/v1/sessions` | — | ✅ Да | |
| `GET /api/v1/agents/stats` | — | ✅ Да | |
| `GET /api/v1/queue/stats` | — | ✅ Да | Статистика очереди запросов |
| `GET /api/v1/models/catalog` | — | ✅ Да | Каталог моделей **на диске** по llama.cpp-бэкендам: `files`, `fetchedAt`, `ageSec`, `changedAt`, `added`, `removed`, `dirError`, `known`, `refreshIntervalSec`. `?refresh=true` — перечитать листинги у воркеров немедленно (независимо от `LB_MODEL_CATALOG_REFRESH_SEC`, в т.ч. когда фоновое обновление выключено). Пустой `files` при `known=true` = «моделей на диске нет»; `dirError` = «каталог воркера недоступен» |
| `WebSocket /ws/metrics` | — | ✅ Если auth enabled | Токен передаётся через query parameter |

### Передача токена в HTTP

```bash
# cURL
curl -X GET http://localhost:18081/api/v1/cluster \
  -H "X-API-Token: your-api-token"

# Python requests
import requests
headers = {"X-API-Token": "your-api-token"}
response = requests.get("http://localhost:18081/api/v1/cluster", headers=headers)

# JavaScript fetch
fetch('http://localhost:18081/api/v1/cluster', {
  headers: {'X-API-Token': 'your-api-token'}
})
```

### Передача токена в WebSocket

Браузер **не поддерживает** установку произвольных HTTP-заголовков при создании WebSocket. Поэтому токен передаётся через **query parameter**:

```javascript
// Правильный способ
const ws = new WebSocket('ws://localhost:18081/ws/metrics?token=your-api-token');

// Неправильный — заголовки игнорируются браузером
const ws = new WebSocket('ws://...'); // new WebSocket(url, protocols) не поддерживает headers
```

На стороне сервера (`wsMetricsHandler`):
- Если `auth.enabled: false` → WebSocket upgrade выполняется без проверки токена
- Если `auth.enabled: true` → требуется непустой `?token=...`; токен валидируется через `Authenticate()`

---

## REST API Endpoints

### Health

#### GET /api/v1/health

Проверка здоровья API. **Не требует аутентификации** — используется WebUI и внешними health check'ами для определения состояния системы.

В ответе передаются метаданные, необходимые клиенту для корректного подключения:

| Поле | Тип | Описание |
|------|-----|----------|
| `status` | string | Состояние API: `"healthy"` |
| `timestamp` | string | ISO 8601 время на сервере |
| `version` | string | Версия API |
| `authEnabled` | boolean | `true` — аутентификация включена, `false` — отключена |
| `authHeader` | string | Имя заголовка для токена (по умолчанию `"X-API-Token"`) |
| `wsEndpoint` | string | Путь WebSocket endpoint'а (по умолчанию `"/ws/metrics"`) |

**Пример ответа при auth отключена:**

```json
{
  "status": "healthy",
  "timestamp": "2024-01-15T10:30:00Z",
  "version": "1.0.0",
  "authEnabled": false,
  "authHeader": "X-API-Token",
  "wsEndpoint": "/ws/metrics"
}
```

**Пример ответа при auth включена:**

```json
{
  "status": "healthy",
  "timestamp": "2024-01-15T10:30:00Z",
  "version": "1.0.0",
  "authEnabled": true,
  "authHeader": "X-API-Token",
  "wsEndpoint": "/ws/metrics"
}
```

> **💡 Принцип работы WebUI:** При загрузке dashboard сначала вызывается `GET /api/v1/health` **без токена**. Если `authEnabled: false` — приложение стартует сразу. Если `authEnabled: true` — показывается модальное окно для ввода токена.

---

### Cluster

#### GET /api/v1/cluster

Получение информации о состоянии кластера.

**Ответ:**

```json
{
  "timestamp": "2024-01-15T10:30:00Z",
  "totalBackends": 2,
  "healthyBackends": 2,
  "totalRequests": 1500,
  "activeRequests": 5,
  "queuedRequests": 0,
  "backends": [
    {
      "id": "gpu-1",
      "timestamp": "2024-01-15T10:30:00Z",
      "status": "healthy",
      "gpu": {
        "usagePercent": 45.5,
        "memoryTotal": 24576,
        "memoryUsed": 12000,
        "temperature": 65,
        "powerUsage": 250,
        "powerLimit": 450
      },
      "system": {
        "cpuUsagePercent": 30.2,
        "memoryTotal": 65536,
        "memoryUsed": 20000
      },
      "ollama": {
        "runningModels": [
          {"name": "llama3.1:70b", "vramUsage": 18000}
        ],
        "activeRequests": 3,
        "requestsPerSecond": 12.5
      }
    }
  ]
}
```

R883: у каждого бэкенда также есть `rpcRemoteLastKnown`
(`freeMb`, `totalMb`, `nodes`, `ageSec`, `known`) и `donorServes`
(`totalLayers`, `models[] {model, backend, layers}`, `known`). Это **только
показ**: живые `llamaCpp.vramRemote*` не подменяются снимком и остаются
единственным источником для решений загрузки/раскладки. `known=false` означает
«снимка/метрик нет», а не «память донора 0»; `ageSec` — возраст снимка,
пересчитанный на чтении (возраст от воркера + давность последнего опроса).

R1123: для контроля вызовов и затрат `GET /api/v1/cluster` также возвращает
`activeRequestList` (активные запросы с `path`, `parentSessionId`, `slot`,
`promptTokens`/`completionTokens`, `promptTokensSource`),
`recentCalls` (последние 128 завершённых вызовов, только память),
`usageByClient` и `usageBySession` (накопленные с момента старта балансера
токены и число вызовов; текст запросов/ответов не хранится). `slot` — это
назначенный слот плана (`class`, `slot`, `ctx`), а не фактическое потребление;
фактическое/оценочное потребление — в токенных полях. `promptTokensSource`:
`estimate`, `tokenizer` или `worker` (`≈` в Monitor — оценка).
`parentSessionId` заполняется только из явного заголовка
`X-OllamaLegion-Parent-Session`/`X-Parent-Session-ID`: по тексту он не
угадывается. Текущий DSH не шлёт session-заголовок; spawn-подагенты видны как
отдельные сессии, fork-подагент разделяет `sessionId` с родителем. Неуспешные
вызовы (413/4xx/5xx) видны в `recentCalls`, но их токены не входят в
накопленные cost-суммы.

---

### Metrics

#### GET /api/v1/metrics

Получение метрик всех бэкендов кластера.

**Ответ:**

```json
{
  "timestamp": "2024-01-15T10:30:00Z",
  "totalBackends": 2,
  "healthyBackends": 2,
  "backends": [
    {
      "id": "gpu-1",
      "timestamp": "2024-01-15T10:30:00Z",
      "gpu": {...},
      "system": {...},
      "ollama": {...}
    }
  ]
}
```

#### GET /api/v1/metrics/{backend_id}

Получение метрик конкретного бэкенда.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `backend_id` | path | ID бэкенда |

**Ответ:**

```json
{
  "id": "gpu-1",
  "timestamp": "2024-01-15T10:30:00Z",
  "gpu": {
    "usagePercent": 45.5,
    "memoryTotal": 24576,
    "memoryUsed": 12000,
    "memoryFree": 12576,
    "temperature": 65,
    "powerUsage": 250,
    "powerLimit": 450,
    "gpuClock": 1800,
    "memClock": 10000
  },
  "system": {
    "cpuUsagePercent": 30.2,
    "memoryTotal": 65536,
    "memoryUsed": 20000,
    "memoryFree": 45536,
    "diskTotal": 1000000,
    "diskUsed": 500000,
    "diskFree": 500000,
    "networkRX": 1048576,
    "networkTX": 524288
  },
  "ollama": {
    "runningModels": [
      {
        "name": "llama3.1:70b",
        "size": 70000000000,
        "vramUsage": 18000,
        "expiresAt": "2024-01-15T11:00:00Z",
        "digest": "sha256:..."
      }
    ],
    "activeRequests": 3,
    "totalRequests": 1500,
    "avgResponseTime": 250.5,
    "requestsPerSecond": 12.5
  }
}
```

---

### Backends

#### GET /api/v1/backends

Получение списка всех бэкендов.

**Ответ:**

```json
{
  "backends": [
    {
      "id": "gpu-1",
      "name": "GPU Server 1",
      "host": "192.0.2.66",
      "ollamaPort": 11434,
      "agentPort": 18032,
      "weight": 1,
      "maxConcurrentRequests": 10,
      "labels": ["nvidia", "rtx4090"],
      "status": "healthy",
      "lastHealthCheck": "2024-01-15T10:30:00Z",
      "consecutiveFailures": 0,
      "activeRequests": 3
    }
  ],
  "total": 2
}
```

#### POST /api/v1/backends

Добавление нового бэкенда.

**Тело запроса:**

```json
{
  "id": "gpu-3",
  "name": "GPU Server 3",
  "host": "192.0.2.80",
  "ollamaPort": 11434,
  "agentPort": 18032,
  "weight": 1,
  "maxConcurrentRequests": 10,
  "labels": ["nvidia", "a100"]
}
```

**Ответ:**

```json
{
  "success": true,
  "backend": {...},
  "message": "Backend added successfully. Health check will run automatically."
}
```

#### GET /api/v1/backends/{backend_id}

Получение информации о бэкенде.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `backend_id` | path | ID бэкенда |

#### PUT /api/v1/backends/{backend_id}

Обновление параметров бэкенда.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `backend_id` | path | ID бэкенда |

**Тело запроса:**

```json
{
  "name": "GPU Server 1 (Updated)",
  "weight": 2,
  "maxConcurrentRequests": 20,
  "labels": ["nvidia", "rtx4090"]
}
```

**Ответ:**

```json
{
  "success": true,
  "backend": {...},
  "message": "Backend updated successfully"
}
```

#### POST /api/v1/backends/{backend_id}/reconfigure

Переформирование бэкенда с новыми переменными окружения (envVars). Требует `force: true` для подтверждения.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `backend_id` | path | ID бэкенда |

**Тело запроса:**

```json
{
  "envVars": {
    "OLLAMA_NUM_PARALLEL": "4",
    "OLLAMA_MAX_LOADED_MODELS": "2"
  },
  "force": true
}
```

**Ответ:**

```json
{
  "success": true,
  "message": "Reconfiguration initiated"
}
```

#### GET /api/v1/backends/{backend_id}/launch-config

Получение конфигурации запуска Ollama для бэкенда (runtime flags, env vars).

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `backend_id` | path | ID бэкенда |

**Ответ:**

```json
{
  "backend_id": "gpu-1",
  "launch_config": {
    "numGpuLayers": -1,
    "contextLength": 4096,
    "numParallel": 4,
    "numThreads": 8,
    "batchSize": 512,
    "cpuOnly": false,
    "flashAttention": false,
    "kvSize": 512,
    "tensorSplit": null,
    "mainGpu": 0
  },
  "env_vars": {
    "OLLAMA_NUM_PARALLEL": "4",
    "OLLAMA_MAX_LOADED_MODELS": "2"
  }
}
```

#### GET/PUT/POST/DELETE /api/v1/backends/{backend_id}/runtime-policy

Единая per-backend policy (R1061): `assistantPolicy` (`off|strict`),
`toolLoopGuard` (`mode: on|shadow|off`, `limit: 1..50`) и `clientGuidance`
(`on|off`). Балансер сохраняет policy в sidecar `assistant-policy.json` и
передаёт её воркеру заголовком `X-OllamaLegion-Runtime-Policy`.

**Ответ GET:**

```json
{
  "backend": "gpu-1",
  "runtimePolicy": {"policy": {"version": 1, "assistantPolicy": "strict",
    "toolLoopGuard": {"mode": "shadow", "limit": 3}, "clientGuidance": "on"}},
  "assistant": {"policy": "strict"}
}
```

**Тело PUT/POST:** `{"assistantPolicy":"off|strict","toolLoopGuard":{"mode":"on|shadow|off","limit":3},"clientGuidance":"on|off"}`;
неизвестные значения — HTTP 400. DELETE сбрасывает policy в `off`/пусто. Ответ
успеха содержит `persisted` и `warning` (если sidecar недоступен).

#### GET/PUT/POST /api/v1/backends/{backend_id}/assistant-policy

Legacy-ручка R1049: GET возвращает `assistant`; PUT/POST принимает
`{"mode":"off|strict"}` и сохраняет остальные поля runtime policy
(`toolLoopGuard`, `clientGuidance`). Предпочтительна `/runtime-policy`.

#### GET /api/v1/backends/{backend_id}/models

Получение списка моделей на конкретном бэкенде (RunningModels).

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `backend_id` | path | ID бэкенда |

**Ответ:**

```json
{
  "backend_id": "gpu-1",
  "models": [
    {
      "name": "llama3.1:8b",
      "digest": "sha256:abc123...",
      "size": 4928300000,
      "vram_usage": 6000000000,
      "expires_at": "2024-06-15T11:00:00Z"
    }
  ]
}
```

#### DELETE /api/v1/backends/{backend_id}

Удаление бэкенда.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `backend_id` | path | ID бэкенда |

**Ответ:**

```json
{
  "success": true,
  "id": "gpu-1",
  "message": "Backend removed successfully"
}
```

#### GET /api/v1/backends/bindings

R862: сохранённые **явные связки «мастер → доноры»** и статусы узлов, из которых
панель «Бэкенды» строит карточку связки. Авторизация — как у остальных ручек
`/api/v1/backends` (сессия WebUI/Admin, `X-API-Token`).

**Ответ:**

```json
{
  "bindings": {
    "cppworker-gpu-bundled-agent": ["legion2-donor"]
  },
  "nodes": [
    {
      "id": "cppworker-gpu-bundled-agent",
      "name": "cppworker-gpu",
      "host": "192.0.2.10",
      "type": "llama_cpp",
      "role": "main",
      "status": "healthy",
      "rpcNode": {"known": true, "enabled": true, "running": true,
                   "listening": true, "reachable": true, "port": 50052},
      "llamaBuild": "74e7f44650 2026-12-03",
      "workerVersion": "0.7.621",
      "rpcProto": "11.0.0",
      "activeStreams": 0
    }
  ],
  "masters": [ ... ],
  "donors": [ ... ],
  "layout": { "cppworker-gpu-bundled-agent": { "...": "состояние гарда раскладки" } },
  "generatedAt": "2026-12-08T10:11:12Z"
}
```

| Поле | Смысл |
|---|---|
| `bindings` | сохранённая карта `masterId → [donorId…]`; пустая карта = «связок нет, состав выводится из ролей» |
| `nodes` | все узлы типа `llama_cpp` (сортировка по `id`) |
| `masters` / `donors` | те же узлы, отфильтрованные по ТЕКУЩЕЙ роли |
| `rpcNode` | собственный узел раскладки узла: `known` (узел отчитался), `enabled`, `running`, `listening`, `reachable`, `port` |
| `llamaBuild`, `workerVersion`, `rpcProto` | сборка llama.cpp, версия воркера и протокол RPC — то, что сравнивается при связывании |
| `activeStreams` | идёт ли генерация: смена роли будет отложена (R770) |
| `layout` | состояние гарда раскладки по мастерам |
| `generatedAt` | момент снимка (UTC, RFC3339) |

#### POST /api/v1/backends/bindings

R862: **проверка (`dryRun`) или применение** явных связок. `dryRun` не меняет
ничего — ни роли, ни диск, ни раскладку: это подтверждение перед применением.
Реальное применение выставляет роли (`main` мастеру, `donor` донорам, занятый
узел откладывается по R770), пишет sidecar `backend-bindings.json`, поднимает
`rpc-server` доноров и прогоняет гард раскладки.

**Тело запроса:**

```json
{
  "bindings": {
    "cppworker-gpu-bundled-agent": ["legion2-donor"]
  },
  "dryRun": true
}
```

Пустой объект `"bindings": {}` снимает все связки (возврат к выводу состава из
ролей). Поле `bindings` обязательно; `dryRun` по умолчанию `false`.

**Ответ (статусы `dry_run` | `rejected` | `applied`):**

```json
{
  "status": "dry_run",
  "dryRun": true,
  "bindings": {"cppworker-gpu-bundled-agent": ["legion2-donor"]},
  "plans": [
    {
      "masterId": "cppworker-gpu-bundled-agent",
      "masterHost": "192.0.2.10",
      "donorIds": ["legion2-donor"],
      "donors": [ ...статус каждого донора, как в GET... ],
      "servers": ["192.168.13.34:50052"],
      "excluded": [],
      "warnings": [],
      "nodeUp": true
    }
  ],
  "roleChanges": [
    {"backendId": "legion2-donor", "from": "standalone", "to": "donor"}
  ],
  "rejected": [],
  "warnings": [],
  "deferred": []
}
```

| Поле | Смысл |
|---|---|
| `plans` | по каждому мастеру: перечисленные доноры, их статусы, **предварительный** список адресов `servers` (тот же фильтр готовности, что и при применении) |
| `excluded` | доноры, чей узел не готов и в раскладку не попадёт — видно ДО применения |
| `roleChanges` | какие роли будут изменены (`from` → `to`) |
| `rejected` | структурные отказы: связка НЕ применяется целиком |
| `warnings` | предупреждения (в т.ч. «узел ещё не отчитался»), применению не мешают |
| `deferred` | смены ролей, отложенные из-за идущей генерации (`"reason": "busy"`, `activeStreams`) |

При применении (`status: "applied"`) добавляются:

```json
{
  "applied": [
    {"masterId": "cppworker-gpu-bundled-agent", "degraded": false,
     "servers": ["192.168.13.34:50052"], "reason": "…при degraded=true…"}
  ],
  "deferred": [],
  "persistWarning": "…если связку не удалось записать на диск…"
}
```

**Структурные отказы (`rejected`, связка не применяется вообще):**

| Причина (`error`) | Когда |
|---|---|
| `мастер не найден` / `донор не найден` | в `id` нет такого бэкенда |
| `узел не llama_cpp: …` | мастер или донор другого типа (image/media/trainer) |
| `узел не может быть донором сам себе` | один и тот же `id` в мастере и списке доноров |
| `узел назначен мастером — сначала снимите с него роль main` | донор уже `main` |
| `донор уже привязан к мастеру X в этом же запросе` | один донор в двух записях одного запроса |
| `сборки llama.cpp не совпадают с мастером (у мастера «…», у донора «…»)` | расхождение коммита llama.cpp или протокола RPC |

**Предупреждения (`warnings`, применению не мешают):** `rpc-server` не запущен /
не слушает порт / не отвечает с балансера, статус узла не `healthy`, сборка
llama.cpp не сообщается («совместимость не подтверждена» — «не отчитался» это не
отказ). Смена роли занятого генерацией узла попадает в `deferred`, а не в отказ
(R770). **Граница:** связка задаёт только адресата донора; сколько слоёв уедет и
влезет ли модель — по-прежнему решают llama.cpp и свободная VRAM, а нехватка
видна в `applied[].degraded`/`reason`.

---

### Sessions

#### GET /api/v1/sessions

Получение списка активных сессий.

**Ответ:**

```json
{
  "sessions": [],
  "total": 0
}
```

#### DELETE /api/v1/sessions

Очистка всех сессий.

**Ответ:**

```json
{
  "success": true,
  "message": "All sessions cleared"
}
```

#### DELETE /api/v1/sessions/{session_id}

Удаление конкретной сессии.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `session_id` | path | ID сессии |

---

### Models

#### GET /api/v1/models

Получение списка запущенных моделей на всех бэкендах.

**Ответ:**

```json
{
  "models": {
    "gpu-1": ["llama3.1:70b", "mistral:7b"],
    "gpu-2": ["llama3.1:8b"]
  }
}
```

#### GET /api/v1/models/operations

Получение активных операций с моделями (pull, create, delete, load, unload) и
ограниченной истории завершённых операций. `operations` сохраняет контракт
«только активные»; `recent` идёт от новых к старым и содержит финальный
статус, ошибку, requested-параметры, длительность и статус воркера.

**Ответ:**

```json
{
  "success": true,
  "operations": [
    {
      "operation": "load",
      "modelName": "qwen4",
      "backendId": "cppworker-gpu",
      "startedAt": "2024-01-15T10:30:00Z",
      "duration": "5s",
      "status": "running"
    }
  ],
  "recent": [
    {
      "id": "op-42",
      "operation": "load",
      "modelName": "qwen4",
      "backendId": "cppworker-gpu",
      "status": "error",
      "error": "operator load: nCpuMoe feature is disabled",
      "startedAt": "2024-01-15T10:25:00Z",
      "finishedAt": "2024-01-15T10:25:01Z",
      "durationMs": 1000,
      "requested": {"contextSize": 80000, "parallel": 2}
    }
  ]
}
```

#### GET / POST /api/v1/tests/results

R1250: ограниченная история замеров, запущенных из вкладки «Тесты» WebUI.
Браузер выполняет замер через публичную inference-поверхность и POST-ит
терминальный результат. Хранение наблюдательное: POST доступен только admin,
результаты попадают в `/api/v1/diag/summary` (`measurements_recent`) и в ZIP
диагностики (`measurements.json`). Произвольные shell-команды через HTTP не
запускаются; определения замеров лежат в
`webui/js/modules/measurements-pool.js`.

`POST` принимает `kind` (`[a-z0-9_-]{1,64}`), `status` (`ok|warn|error`) и
необязательные `title`, `pass`, `startedAt`, `finishedAt`, `durationMs`,
`summary`, `parameters`, `metrics`, `checks[]`, `details`. Сервер назначает
`id` (`m-<seq>`), ограничивает тело 256 KiB и хранит последние 100 результатов.
`GET` по умолчанию отдаёт последние 20, `?all=1` — весь буфер.

---

### Proxy Logs

#### GET /api/v1/proxy/logs

Получение логов проксированных запросов (HTTP access log).

**Ответ:**

```json
{
  "logs": [
    {
      "timestamp": "2024-01-15T10:30:00Z",
      "method": "POST",
      "path": "/api/generate",
      "model": "llama3.1:8b",
      "backend_id": "gpu-1",
      "status_code": 200,
      "duration_ms": 250,
      "client_ip": "192.0.2.100"
    }
  ],
  "total": 1500
}
```

---

### Candidates

#### GET /api/v1/candidates

Получение групп бэкендов-кандидатов по приоритетам для всех моделей. Используется в мониторе для отображения секции "Candidate Backends".

**Ответ:**

```json
{
  "models": {
    "llama3.1:8b": {
      "P1_loaded": ["gpu-1", "gpu-2"],
      "P2_warming": [],
      "P3_free": ["gpu-3"],
      "P4_fallback": ["gpu-4"]
    }
  }
}
```

| Приоритет | Описание |
|-----------|----------|
| `P1_loaded` | Бэкенды с уже загруженной моделью |
| `P2_warming` | Бэкенды, где модель подгружается |
| `P3_free` | Бэкенды со свободными ресурсами (можно загрузить) |
| `P4_fallback` | Все healthy бэкенды (resource-based scoring) |

---

### Agents

#### GET /api/v1/agents/stats

Получение статистики всех зарегистрированных агентов.

**Ответ:**

```json
{
  "totalAgents": 2,
  "healthyAgents": 2,
  "agents": [
    {
      "id": "gpu-1",
      "hostname": "gpu-server-1",
      "status": "healthy",
      "lastHeartbeat": "2024-01-15T10:30:00Z"
    }
  ]
}
```

#### GET /api/v1/agents/{agent_id}

Получение информации о конкретном агенте.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `agent_id` | path | ID агента |

---

### Agents (Registration & Metrics)

#### POST /api/v1/agents/register

Регистрация агента в системе балансировки. Агент отправляет этот запрос при запуске для автоматической регистрации в кластере.

**Аутентификация:** Требуется (API Token)

**Request Body:**
```json
{
  "agentId": "gpu-1",
  "hostname": "gpu-server-1",
  "host": "192.0.2.100",
  "ollamaPort": 11434,
  "agentPort": 18032,
  "gpuCount": 1,
  "name": "GPU Server 1",
  "labels": ["nvidia", "rtx4090"]
}
```

**Параметры запроса:**

| Параметр | Тип | Обязательный | Описание |
|----------|-----|--------------|----------|
| `agentId` | string | Да | Уникальный идентификатор агента |
| `hostname` | string | Нет | Имя хоста агента |
| `host` | string | Нет | IP-адрес агента (если не указан, используется hostname или RemoteAddr) |
| `ollamaPort` | int | Нет | Порт Ollama API (по умолчанию: 11434) |
| `agentPort` | int | Нет | Порт агента (по умолчанию: 18032) |
| `gpuCount` | int | Нет | Количество GPU |
| `name` | string | Нет | Отображаемое имя агента |
| `labels` | string[] | Нет | Метки для классификации агента |

**Response:** 201 Created (новый агент) или 200 OK (обновление существующего)
```json
{
  "success": true,
  "action": "created",
  "agentId": "gpu-1",
  "backend": {
    "id": "gpu-1",
    "name": "GPU Server 1",
    "host": "192.0.2.100",
    "ollamaPort": 11434,
    "agentPort": 18032,
    "weight": 1,
    "maxConcurrentRequests": 10,
    "labels": ["nvidia", "rtx4090"],
    "status": "starting"
  },
  "message": "Agent registered successfully. Backend added to the pool."
}
```

**Пример запроса (cURL):**
```bash
curl -X POST http://localhost:18081/api/v1/agents/register \
  -H "Content-Type: application/json" \
  -H "X-API-Token: your-api-token" \
  -d '{
    "agentId": "gpu-1",
    "host": "192.0.2.100",
    "ollamaPort": 11434,
    "agentPort": 18032,
    "name": "GPU Server 1",
    "labels": ["nvidia", "rtx4090"]
  }'
```

---

#### POST /api/v1/agents/metrics

Отправка метрик от агента балансировщику. Агент должен периодически отправлять метрики для мониторинга состояния.

**Аутентификация:** Требуется (API Token)

**Headers:**

| Header | Значение | Описание |
|--------|----------|----------|
| `X-Agent-ID` | string | ID агента (обязательно) |

**Request Body — Полная структура метрик от агента:**

> **Важно:** Поля `activeRequests`, `totalRequests`, `avgResponseTime`, `requestsPerSecond` в секции `ollama` возвращаются агентом как `0` и **переопределяются балансером** на основе внутреннего proxy-счётчика.

```json
{
  "id": "gpu-1",
  "timestamp": "2024-01-15T10:30:00Z",
  "gpu": {
    "usagePercent": 45.5,
    "memoryTotal": 24576,
    "memoryUsed": 12000,
    "memoryFree": 12576,
    "temperature": 65,
    "powerUsage": 250,
    "powerLimit": 450,
    "gpuClock": 1800,
    "memClock": 10000
  },
  "system": {
    "cpuUsagePercent": 30.2,
    "memoryTotal": 65536,
    "memoryUsed": 20000,
    "memoryFree": 45536,
    "diskTotal": 1000000,
    "diskUsed": 500000,
    "diskFree": 500000,
    "networkRX": 1048576,
    "networkTX": 524288
  },
  "ollama": {
    "runningModels": [
      {
        "name": "llama3.1:70b",
        "size": 70000000000,
        "vramUsage": 18000,
        "expiresAt": "2024-01-15T11:00:00Z",
        "digest": "sha256:...",
        "family": "llama",
        "parameterSize": "70B",
        "quantization": "Q4_0"
      }
    ],
    "availableModels": [
      {
        "name": "mistral:7b",
        "size": 4000000000,
        "family": "mistral",
        "parameterSize": "7B",
        "quantization": "Q4_0"
      }
    ],
    "activeRequests": 0,
    "totalRequests": 0,
    "avgResponseTime": 0,
    "requestsPerSecond": 0,
    "maxModels": -1,
    "maxConcurrentRequests": -1,
    "freeSlots": 0
  }
}
```

**Response:** 200 OK
```json
{
  "status": "received"
}
```

**Пример запроса (cURL):**
```bash
curl -X POST http://localhost:18081/api/v1/agents/metrics \
  -H "Content-Type: application/json" \
  -H "X-API-Token: your-api-token" \
  -H "X-Agent-ID: gpu-1" \
  -d '{
    "id": "gpu-1",
    "timestamp": "2024-01-15T10:30:00Z",
    "gpu": {
      "usagePercent": 45.5,
      "memoryTotal": 24576,
      "memoryUsed": 12000
    },
    "system": {...},
    "ollama": {...}
  }'
```

---

### Predictions (Прогнозирование)

Балансер автоматически рассчитывает прогнозы критических состояний для каждого бэкенда на основе истории метрик (до 120 точек, окно 2 минуты).

#### GET /api/v1/predictions

Получение прогнозов для всех бэкендов.

**Ответ:**
```json
{
  "gpu-1": {
    "backendId": "gpu-1",
    "secondsToCritical": 300,
    "criticalReason": "vram",
    "gpuUsageTrend": 0.5,
    "vramUsageTrend": 2.1,
    "ramUsageTrend": 0.3,
    "freeSlotsTrend": -0.8,
    "requestCapacity": 65.5
  }
}
```

| Поле | Тип | Описание |
|------|-----|----------|
| `secondsToCritical` | float | Секунд до критического состояния. `-1` = нет угрозы |
| `criticalReason` | string | Причина: `gpu_usage`, `vram`, `ram`, `concurrent_requests`, `models_capacity`, `none` |
| `gpuUsageTrend` | float | Тренд загрузки GPU (%/мин) |
| `vramUsageTrend` | float | Тренд использования VRAM (%/мин) |
| `ramUsageTrend` | float | Тренд использования RAM (%/мин) |
| `freeSlotsTrend` | float | Тренд свободных слотов (штук/мин) |
| `requestCapacity` | float | Текущая загрузка бэкенда (0-100%) |

---

#### POST /api/v1/agents/heartbeat

Отправка heartbeat сигнала от агента для подтверждения активности.

**Аутентификация:** Требуется (API Token)

**Headers:**

| Header | Значение | Описание |
|--------|----------|----------|
| `X-Agent-ID` | string | ID агента (обязательно) |

**Request Body:** Не требуется (может быть пустым)

**Response:** 200 OK
```json
{
  "status": "ok"
}
```

**Пример запроса (cURL):**
```bash
curl -X POST http://localhost:18081/api/v1/agents/heartbeat \
  -H "X-API-Token: your-api-token" \
  -H "X-Agent-ID: gpu-1"
```

---

### Auth

#### GET /api/v1/auth/status

Получение статуса системы аутентификации.

**Ответ:**

```json
{
  "enabled": true,
  "headerName": "X-API-Token",
  "tokenCount": 3
}
```

#### POST /api/v1/auth/token

Создание нового API токена. Требует master token.

**Ответ:**

```json
{
  "success": true,
  "token": "newly-generated-token-here",
  "message": "Token generated successfully"
}
```

#### DELETE /api/v1/auth/token

Отзыв (удаление) API токена. Требует master token.

**Параметры:**

| Параметр | Тип | Описание |
|----------|-----|----------|
| `token` | query/body | Токен для отзыва |

**Ответ:**

```json
{
  "success": true,
  "message": "Token revoked successfully"
}
```

---

### Queue

#### GET /api/v1/queue/stats

Статистика очереди запросов и dispatch-метрики балансировщика.

**Ответ:**

```json
{
  "current_size": 0,
  "max_size": 100,
  "processed_total": 15420,
  "avg_wait_time_ms": 12,
  "workers": 4,
  "timeout_sec": 30,
  "dispatch_by_affinity": 8750,
  "dispatch_by_load": 4520,
  "dispatch_by_config": 2150
}
```

| Поле | Тип | Описание |
|------|-----|----------|
| `current_size` | int | Текущее количество запросов в очереди |
| `max_size` | int | Максимальный размер очереди |
| `processed_total` | int64 | Всего обработано запросов |
| `avg_wait_time_ms` | int64 | Среднее время ожидания в очереди (мс) |
| `workers` | int | Количество worker-ов |
| `timeout_sec` | int | Таймаут ожидания бэкенда |
| `dispatch_by_affinity` | int64 | Запросов, направленных через **Model Affinity** (модель уже загружена на бэкенде) |
| `dispatch_by_load` | int64 | Запросов, направленных через **Resource-Aware** выбор (свободные ресурсы) |
| `dispatch_by_config` | int64 | Запросов, направленных по **весам/конфигурации** (fallback) |

##### Блок `image` (R98 / S8 плана 2026-10-07)

Появляется, когда на стенде есть image-бэкенды (`image_cpp`) или был image-трафик.
На чисто текстовом стенде ключа нет: нулевой image-блок выглядел бы как
«image-путь задействован».

```json
{
  "image": {
    "in_flight": 1,
    "total": 12,
    "ok": 10,
    "failed": 1,
    "rejected": 0,
    "accepted": 1,
    "finished": 11,
    "rps": 0.05,
    "avg_duration_ms": 4800,
    "backends": ["img-1", "img-2"],
    "backends_in_flight": { "img-1": 1 },
    "recent": [
      { "id": "img-7", "backendId": "img-1", "model": "sd:flux", "path": "/v1/images/generations",
        "batch": 1, "status": "accepted", "width": 1024, "height": 1024, "steps": 20 }
    ]
  }
}
```

| Поле | Смысл |
|---|---|
| `in_flight` | Сколько генераций идёт прямо сейчас (**int**, не int64 — как в `/api/v1/metrics`) |
| `total` / `ok` / `failed` / `rejected` | Стартовало / успешно / с ошибкой / отклонено гейтом VRAM (складывать нельзя: `accepted` и `finished` — подмножества) |
| `rps` | Запросов в секунду по скользящему окну 60 с |
| `avg_duration_ms` | Средняя длительность завершённых запросов, мс |
| `backends` | id зарегистрированных image-бэкендов (детерминированный порядок) |
| `backends_in_flight` | По какому узлу сколько генераций: без этого видно только суммарное «в полёте», и непонятно, кого ждать |
| `recent` | Лента последних запросов (id, модель, размеры, шаги, статус) — запись появляется сразу на старте, а не только на финише: долгая генерация иначе выглядела бы как тишина |

Те же ключи отдаются в `/api/v1/metrics` в блоке `image` (общий источник —
`imageRequestStore`), плюс там есть разбивка по каждому бэкенду целиком.

##### Пачка изображений: `n > 1` раскладывается по узлам (R99 / S8 плана 2026-10-07)

sd.cpp не умеет делить ОДНУ генерацию по GPU, но `n` изображений — это `n`
**независимых** задач: балансер считает их параллельно на разных image-бэкендах и
склеивает ответ. Это единственное настоящее ускорение imageworker'а без форка
движка.

| Поверхность | Число картинок | Раскладывается |
|---|---|---|
| `POST /v1/images/generations` | `n` | да |
| `POST /sdapi/v1/txt2img` | `batch_size` × `n_iter` | да |
| `POST /api/image/generate` | `batch_count` | **нет** — это постановка асинхронной джобы (202 + job id), у неё нет «общего ответа» из картинок |
| `POST /v1/images/edits`, `/variations` | — | **нет** — multipart-форма и иная семантика `n` |

Условия раскладки: картинок больше одной, узлов `image_cpp` не меньше двух, и
**VRAM-гейт с локом берутся на каждый узел** (`beforeGeneration`). Узел, чей гейт
отказал (занят, не хватает VRAM), в раскладке не участвует; если готовых узлов
меньше двух — работает обычный одиночный путь, поведение не меняется.

Ответ — обычный ответ поверхности, склеенный из ответов задач (у OpenAI
объединяется `data[]`, у A1111 — `images[]`; `parameters`/`info` берутся от первой
задачи, потому что описывают запрос, а не картинку). Порядок картинок = порядок
задач. Дополнительные заголовки:

| Заголовок | Смысл |
|---|---|
| `X-LB-Image-Batch` | `2 backends / 4 images` — раскладка состоялась |
| `X-LB-Image-Batch-Parts` | `img-a=2,img-b=2` — кто сколько считал |
| `X-LB-Image-Batch-Failed-Backend` | узел, из-за которого пачка упала |

**Отказ честный, а не частичный:** если хотя бы одна задача упала, клиент получает
ошибку с указанием узла (и исходный текст движка), а не «3 картинки вместо 4».
Каждая задача пишется в статистику отдельно — видно в `/api/v1/queue/stats` и
`/api/v1/metrics` (блок `image`), поэтому на живом стенде можно убедиться, что
пачка действительно разошлась.

> **💡 Как работает dispatch:**
> 1. **Model Affinity** — запрос идёт на бэкенд, где модель уже загружена (этапы 1–3 в `selectBackend`)
> 2. **Resource-Aware** — выбор по свободным ресурсам (GPU, VRAM, CPU) с prediction bonus
> 3. **Config/Weight** — fallback-выбор по весам бэкенда (когда `UseEnhancedScoring=false`)

---

### Replication (Model Replication Groups API)

Управление группами репликации моделей (Variant A). Позволяет настроить автоматическое масштабирование реплик моделей на бэкендах.

#### GET /api/v1/replication/groups

Получение списка всех групп репликации.

**Аутентификация:** Требуется (API Token)

**Ответ:**
```json
{
  "groups": [
    {
      "modelName": "llama3.1:70b",
      "minReplicas": 2,
      "maxReplicas": 4,
      "targetBackends": ["gpu-1", "gpu-2"]
    }
  ]
}
```

#### POST /api/v1/replication/groups

Создание новой группы репликации.

**Тело запроса:**
```json
{
  "modelName": "llama3.1:70b",
  "minReplicas": 2,
  "maxReplicas": 4,
  "targetBackends": ["gpu-1", "gpu-2"]
}
```

**Ответ:** 201 Created
```json
{
  "message": "group created",
  "group": { "...config..." }
}
```

#### GET /api/v1/replication/groups/{modelName}

Получение детальной информации о группе репликации для указанной модели.

**Ответ:**
```json
{
  "config": { "...group config..." },
  "states": [ "...instance states..." ],
  "stats": { "...group statistics..." }
}
```

#### PUT /api/v1/replication/groups/{modelName}

Обновление конфигурации группы репликации.

#### DELETE /api/v1/replication/groups/{modelName}

Удаление группы репликации.

**Ответ:**
```json
{
  "message": "group 'llama3.1:70b' deleted"
}
```

#### GET /api/v1/replication/stats

Получение расширенной статистики репликации.

**Ответ:**
```json
{
  "enabled": true,
  "groupCount": 2,
  "stats": [ "...group stats..." ],
  "autoReconcile": true
}
```

#### POST /api/v1/replication/reconcile

Принудительный запуск reconcile для всех групп репликации.

**Ответ:**
```json
{
  "message": "reconciliation triggered"
}
```

---

### Backend Groups (логические бэкенды, R92 / S2 плана 2026-10-07)

Логический бэкенд — группа физических узлов, между которыми разрезана **одна**
модель (мастер + воркеры RPC). Для балансера такая группа — ОДИН бэкенд: один
health, один слот в очереди, один `X-Backend-ID`. Это не репликация: копия
требует, чтобы модель целиком влезла в каждый узел, а группа существует ровно
потому, что целиком она не влезает ни в один.

Конфигурация — `balancing.backendGroups[]`:

```json
{
  "balancing": {
    "backendGroups": [
      {
        "id": "g1",
        "model": "qwen3-14b*",
        "strategy": "layer",
        "reason": "14B не влезает в 8 ГБ одной карты",
        "members": [
          { "backendId": "cppworker-a", "role": "master" },
          { "backendId": "cppworker-b", "role": "worker", "rpcEndpoint": "192.0.2.11:50052" }
        ]
      }
    ],
    "placement": {
      "enabled": true,
      "models": [{ "model": "qwen3-14b*", "strategy": "sharded" }]
    }
  }
}
```

Правила валидации (`types.ValidateBackendGroups`, видны в предупреждениях при
загрузке и в `GET /api/v1/placement`): уникальный `id`, непустая маска `model`,
`strategy` ∈ `layer|row`, ровно один `master`, минимум два участника, у каждого
воркера обязателен `rpcEndpoint`.

#### `GET /api/v1/placement` — блок `groups`

Состояние каждой группы: состав с ролями, health каждого узла, причина
деградации, суммарный свободный VRAM и слоты.

```json
{
  "groups": [
    {
      "id": "g1",
      "model": "qwen3-14b*",
      "strategy": "layer",
      "masterBackendId": "cppworker-a",
      "members": [
        { "backendId": "cppworker-a", "role": "master", "registered": true, "healthy": true,
          "vramFreeMB": 3000, "vramTotalMB": 8192, "vramKnown": true },
        { "backendId": "cppworker-b", "role": "worker", "rpcEndpoint": "192.0.2.11:50052",
          "registered": true, "healthy": true, "vramFreeMB": 5000, "vramTotalMB": 8192, "vramKnown": true }
      ],
      "vramFreeMB": 8000,
      "vramTotalMB": 16384,
      "vramKnownMembers": 2,
      "slots": 1,
      "loadedModels": ["gemma-3-4b", "qwen3-14b"],
      "healthy": true,
      "degraded": false,
      "usable": true
    }
  ],
  "backendGroupWarnings": [],
  "placement": { "enabled": true, "fallback": "error", "models": [] },
  "backendGroups": []
}
```

С `R102` GET дополнительно отдаёт **сырые** `placement` и `backendGroups` (то, что
принимает `PUT`), а с `R104` — `loadedModels` в состоянии группы и её узлов: при
«Разъединить» эти модели будут выгружены, и окно объединения показывает список ДО
подтверждения, а не оставляет оператора узнавать об этом по таймауту следующего
запроса.

Семантика полей:

| Поле | Смысл |
|---|---|
| `healthy` | Жив ли **мастер** — «группа жива, пока жив мастер» |
| `degraded` | Раскладка исполнима не полностью: выпал мастер ИЛИ хотя бы один воркер |
| `usable` | `healthy && !degraded` — только такая группа маршрутизирует запросы |
| `vramFreeMB` / `vramTotalMB` | **Сумма** по узлам: при layer/row split слои лежат на разных картах |
| `vramKnownMembers` | Сколько узлов отдали метрики VRAM (числа не выдумываются) |
| `slots` | Слоты **мастера**, а не сумма по узлам (иначе очередь переоценит вместимость) |
| `loadedModels` | Что загружено на узлах группы (R104): при «Разъединить» это и будет выгружено. Есть и у каждого `members[]` |

Решение политики для модели дополнительно содержит `groupId` и `groupMembers`.
Если группа не готова, решение помечается `degraded: true` с числами в `reason`
(сколько нужно и сколько доступно по узлам), и дальше работает общий механизм §6:
`fallback=error` → HTTP 503 с блоком `placement`, `fallback=single` → обслуживание
одним бэкендом с заголовком `X-LB-Placement-Fallback: sharded`.

#### `GET /api/v1/backends` — ключ `groups`

Тот же список состояний групп (при наличии хотя бы одной группы). Отдельным
ключом, чтобы не менять формат массива `backends`: физические узлы группы там
остаются обычными записями.

#### `PUT /api/v1/placement` — применить политику и логические бэкенды (R100 / S5-S6)

«Запись `balancing.placement`»: до R100 сервер умел только предлагать (см. `plan`
и `validate` ниже), а применить результат было нечем — мастер настройки и окно
объединения упирались в ручную правку `config.json`.

```json
{
  "placement": {
    "enabled": true, "fallback": "error",
    "models": [{ "model": "qwen3-14b*", "strategy": "sharded", "reason": "раскладка на две машины" }]
  },
  "backendGroups": [{
    "id": "g1", "model": "qwen3-14b*", "strategy": "layer",
    "members": [
      { "backendId": "cppworker-a", "role": "master" },
      { "backendId": "cppworker-b", "role": "worker", "rpcEndpoint": "192.0.2.11:50052" }
    ]
  }],
  "dryRun": false,
  "allowWarnings": false
}
```

Поведение:

| Аспект | Как есть |
|---|---|
| **Полная замена, не merge** | Присланные `placement` и `backendGroups` заменяют секции целиком — иначе нельзя выразить удаление (снятие правила, «Разъединить» группу) |
| Валидация до применения | Те же проверки, что у конфига при загрузке (`PlacementSettings.Validate` + `ValidateBackendGroups`). Ошибка → HTTP 400, `applied: false`, **ничего не меняется** |
| `allowWarnings: true` | Применить, несмотря на предупреждения (например legacy-стратегию `rpc`). Замечания всё равно перечисляются в ответе |
| `dryRun: true` | Только проверить: `valid`, `warnings`, `applied: false`, конфиг не сохраняется |
| Применение | Сразу к живому балансеру (политика + реестр групп), затем запись файла — как у остальных админ-операций |
| `persisted` / `persistError` | В bundled-стеке `config.json` смонтирован только для чтения: политика **действует**, но `persisted: false` и причина в `persistError`. После рестарта стенд вернётся к файлу — ответ об этом говорит прямо |

Ответ (200):

```json
{
  "success": true, "applied": true, "persisted": true,
  "warnings": [],
  "placement": { "enabled": true, "fallback": "error", "models": ["…"] },
  "groups": [ { "id": "g1", "usable": false,
                "degradeReason": "узел cppworker-b (worker) не зарегистрирован в балансере" } ],
  "persistError": "",
  "hint": "политика применена к живому балансеру; при persisted=false после рестарта стенд вернётся к конфиг-файлу"
}
```

Состояние групп возвращается **после** применения — по нему видно, собралась ли
раскладка на самом деле, а не только записалась ли она в файл.

`GET /api/v1/placement` — состояние, `PUT` — применение; остальные методы → 405.

С `R102` GET отдаёт ещё и **сырые секции** — `placement` (правила `models[]`/`classes[]`
как они записаны) и `backendGroups` (конфиг групп). Это нужно редактирующему UI: PUT
заменяет секции целиком, поэтому окно объединения обязано перенести чужие правила и
группы как есть. В `decisions` для этого данных нет — там РЕЗУЛЬТАТ резолва, по которому
нельзя восстановить, что написал оператор. Круг «GET → дописать своё → PUT» проверен
тестом `TestPlacementEndpoint_RawConfigForEditing_R102`.

#### `POST /api/v1/placement/validate` — сухой прогон композиции (R95 / S4)

Проверяет ПРЕДЛАГАЕМЫЙ состав кластера **до сохранения** и ничего не меняет
(правило стенда: WebUI только предлагает). Проверки — §7 плана
2026-10-07: доступность узлов и RPC-портов, совместимость версий llama.cpp,
сумма свободного VRAM узлов против весов с запасом 25 %, память под KV при
заданном `nCtx`, оценка трафика раскладки по §3, подсказка «достаточно single»,
совместимость типов бэкендов, однородность GPU.

Тело запроса:

```json
{
  "group": {
    "id": "g1", "model": "qwen3-14b", "strategy": "layer",
    "members": [
      { "backendId": "cppworker-a", "role": "master" },
      { "backendId": "cppworker-b", "role": "worker", "rpcEndpoint": "192.0.2.11:50052" }
    ]
  },
  "model": {
    "name": "qwen3-14b", "backendType": "llama_cpp",
    "sizeBytes": 8589934592, "hiddenSize": 4096, "layers": 32,
    "nCtx": 65536, "kvLayers": 32, "kvHeads": 8, "kvHeadDim": 128
  },
  "lang": "ru",
  "bandwidthMBps": 112,
  "prefillTokens": 512,
  "tokensPerSecond": 30,
  "requireHomogeneous": true,
  "skipProbes": false
}
```

Чего нет в запросе — берётся из живого состояния балансера: health, VRAM и RAM
узлов (метрики), тип бэкенда, «личность» GPU (метки `gpu:*`/`sm_*`), размер модели
(профиль/метрики). `bandwidthMBps` по умолчанию 112 МБ/с (1 Гбит/с по §3).

Ответ:

```json
{
  "success": true,
  "dryRun": true,
  "lang": "ru",
  "groupId": "g1",
  "model": "qwen3-14b",
  "hasErrors": true,
  "errors": [
    {
      "check": "vram_sum_insufficient",
      "level": "error",
      "target": "g1",
      "text": "нужно ≈10.0 ГБ (веса 8.0 ГБ + запас 25%), доступно 4.0 ГБ по 2 узл(ам) (максимум на одном узле 2.0 ГБ)",
      "params": { "needMB": 10240, "availableMB": 4096, "maxNodeMB": 2048, "nodeCount": 2, "safety": 1.25 }
    }
  ],
  "warnings": [],
  "hints": [],
  "issues": [],
  "configWarnings": [],
  "checks": ["node_unreachable", "rpc_unreachable", "version_mismatch", "version_unknown",
             "vram_sum_insufficient", "kv_ram_insufficient", "kv_unknown", "traffic_row_high",
             "fits_single", "backend_type_mismatch", "homogeneous"],
  "hint": "сухой прогон: ничего не сохранено и не изменено — примените настройку отдельной операцией конфига"
}
```

Поля замечания:

| Поле | Смысл |
|---|---|
| `check` | Стабильный идентификатор проверки (`CheckID`) — UI рисует свои подписи по нему + `params` |
| `level` | `error` (собирать нельзя) \| `warning` (можно, но осознанно) \| `hint` (подсказка) |
| `target` | К чему относится: id узла или id группы |
| `text` | Готовый текст на языке `lang` (ru/en) — для логов, CLI и API-ответа «как есть» |
| `params` | ЧИСЛА (МБ, байты, проценты, nCtx) для машинной обработки |

Что валидатор **не** выдумывает:

- **Версия llama.cpp.** Узел её сегодня не сообщает (её нет ни в heartbeat агента,
  ни в метриках cppworker), поэтому вместо ложной ошибки отдаётся `warning`
  `version_unknown` — «совместимость протокола RPC не подтверждена». Само поле
  появится вместе с реальным транспортом (S1).
- **KV.** Без `kvLayers`/`kvHeads`/`kvHeadDim` проверка `nCtx` помечается
  `hint`-ом `kv_unknown`, а не считается пройденной.
- **Трафик.** Без измеренной `bandwidthMBps`/`tokensPerSecond` абсолютная задержка
  считается, а доля времени токена — нет (`-1` в оценке).

`configWarnings` — структурные ошибки самой группы (нет мастера, воркер без
`rpcEndpoint`, один узел). Они приходят строками русского конфиг-валидатора
(`types.ValidateBackendGroups`); сведение их в тот же локализованный каталог —
работа S5, где UI начнёт рисовать подписи по `check`.

---

#### `POST /api/v1/placement/plan` — предлагаемый план размещения (R96 / S5)

Серверная часть шага «состав кластера вместо выбора режима»: мастер показывает,
какая модель на что ложится, **с числами**, и получает готовый фрагмент конфига.
Ничего не применяет (правило стенда: WebUI только предлагает).

Тело запроса (все поля кроме `models[].name` необязательны):

```json
{
  "models": [
    { "name": "qwen3-14b", "sizeBytes": 8589934592, "hiddenSize": 4096, "layers": 32, "nCtx": 32768 }
  ],
  "lang": "ru",
  "bandwidthMBps": 112,
  "prefillTokens": 512,
  "tokensPerSecond": 30,
  "requireHomogeneous": false,
  "allowDegraded": false,
  "singleOnly": false
}
```

`models` пустой означает «планировать все известные стенду модели» (профили
`llamaCppModelProfiles` + каталог GGUF-файлов на узлах, R91); их число приходит в
`discoveredModels`. Размер модели, не заданный в запросе, берётся из профиля или
из метрик загруженной модели.

Как выбирается стратегия (матрица §8 плана):

| Условие | Предложение |
|---|---|
| размер модели неизвестен | `single` + `degraded` + подсказка «нет профиля/метрик» |
| влезает в ≥2 узла (и `singleOnly=false`) | `replicated`: копии дают кратную пропускную способность |
| влезает ровно в один узел | `single` |
| не влезает ни в один, но влезает в **сумму** ≥2 узлов | `sharded` + предложенная группа (мастер — узел с большим свободным VRAM) |
| не влезает никуда | `single` + `degraded` + числа (нужно / максимум / суммарно) |

Ответ:

```json
{
  "success": true,
  "dryRun": true,
  "lang": "ru",
  "discoveredModels": 2,
  "plans": [
    {
      "model": "qwen3-14b", "strategy": "sharded", "source": "proposal",
      "reason": "ни один узел не вмещает модель (нужно 10.0 ГБ, максимум свободно 6.0 ГБ), а сумма по 2 узлам (12.0 ГБ) — вмещает: раскладка слоями",
      "groupId": "group-qwen3-14b",
      "backendGroup": {
        "id": "group-qwen3-14b", "model": "qwen3-14b", "strategy": "layer",
        "members": [
          { "backendId": "cppworker-a", "role": "master" },
          { "backendId": "cppworker-b", "role": "worker", "rpcEndpoint": "192.0.2.11:50052" }
        ]
      },
      "traffic": {
        "layer": { "bytesPerToken": 8192, "tokenOverheadMs": 0.073, "tokenOverheadPercent": 0.22, "prefillMs": 37.4, "known": true },
        "row":   { "bytesPerToken": 262144, "tokenOverheadMs": 2.34, "tokenOverheadPercent": 7.03, "prefillMs": 1198, "known": true }
      },
      "issues": [],
      "notes": ["порт RPC воркеров предложен по умолчанию (50052) — проверьте его в валидаторе"],
      "rule": { "model": "qwen3-14b", "strategy": "auto",
                "auto": { "prefer": ["sharded", "single"], "allowDegraded": false } },
      "sizeGB": 8.0, "needGB": 10.0, "maxNodeGB": 6.0, "sumFreeGB": 12.0,
      "knownSize": true, "degraded": false
    }
  ],
  "placement": { "enabled": true, "fallback": "error", "models": ["…rule…"] },
  "backendGroups": ["…backendGroup…"],
  "warnings": [],
  "hint": "Это предложение, а не применение: политика записывается отдельной операцией конфига после подтверждения."
}
```

Что важно в семантике:

- **`rule.strategy = "auto"`, а не «застывшая» стратегия.** Состав кластера и
  свободный VRAM меняются, поэтому в политику пишется `auto` с
  `prefer: [<предложенная>, "single"]`: сегодня он выберет ровно то, что оператор
  увидел в плане, а завтра — то, что соответствует стенду.
- **`traffic` считается только для `sharded`** (у `single`/`replicated`
  межсетевого обмена между узлами нет) и сразу для обеих стратегий — оператор
  выбирает между `layer` и `row` по числам, а не «на глаз».
- **`issues`** — тот же валидатор §7 (`POST /api/v1/placement/validate`),
  приложенный к предложенной раскладке.
- **Занятые GPU не переиспользуются**: узлы, уже отданные воркерами
  существующих групп, и image-бэкенды в предложение не попадают.
- **`warnings`** — структурные ошибки предложенных групп (например, отсутствующий
  `rpcEndpoint`, если у узла неизвестен host).
- **Порт RPC воркера угадывается** (`host:50052`) и помечается в `notes`:
  реальный порт знает только оператор, а проверит его валидатор.

---

### Virtual Models (Virtual Model API)

Управление виртуальными моделями (Variant C) — разбиение модели на срезы (slices) и распределённый инференс.

#### GET /api/v1/virtualmodels

Получение списка всех виртуальных моделей.

**Аутентификация:** Требуется (API Token)

**Ответ:**
```json
{
  "enabled": true,
  "count": 2,
  "models": [ "...virtual model objects..." ]
}
```

#### GET /api/v1/virtualmodels/{name}

Получение статуса конкретной виртуальной модели.

**Ответ:**
```json
{
  "name": "gpt-large",
  "enabled": true,
  "slices": [...],
  "activeJobs": 3,
  "throughputPerSlice": 12.5
}
```

---

### Autopull (Automatic Model Pull)

Управление автоматической загрузкой моделей на бэкенды.

#### GET /api/v1/autopull

Получение конфигурации и статуса автопулла.

**Аутентификация:** Требуется (API Token)

**Ответ:**
```json
{
  "enabled": true,
  "maxConcurrent": 2,
  "pullTimeout": "10m",
  "retryCount": 3,
  "activePulls": [...]
}
```

#### PUT /api/v1/autopull

Обновление конфигурации автопулла.

**Тело запроса:**
```json
{
  "enabled": true,
  "maxConcurrent": 2,
  "pullTimeout": "10m",
  "retryCount": 3
}
```

**Ответ:**
```json
{
  "success": true,
  "config": {},
  "message": "Auto-pull configuration updated successfully"
}
```

#### GET /api/v1/autopull/status

Получение статуса активных и завершённых загрузок моделей.

**Ответ:**
```json
{
  "enabled": true,
  "activePulls": [],
  "totalActive": 0
}
```

---

### CORS (Cross-Origin Resource Sharing)

API поддерживает CORS для всех origin'ов. Дополнительно, WebSocket использует whitelist допустимых origin'ов:

| Origin | Разрешён |
|--------|----------|
| `http://localhost:3000` | ✅ |
| `http://localhost:8080` | ✅ |
| `http://localhost:18030` | ✅ |
| `http://localhost:18081` | ✅ |
| `http://127.0.0.1:18030` | ✅ |
| `http://127.0.0.1:18081` | ✅ |
| `same-origin` | ✅ |

**WebSocket `CheckOrigin`:** При подключении через браузер, origin проверяется по whitelist. Если origin не в whitelist'е — соединение отклоняется.

**HTTP CORS-заголовки (от `ServeHTTP`):**
```
Access-Control-Allow-Origin: *
Access-Control-Allow-Methods: GET, POST, PUT, DELETE, OPTIONS
Access-Control-Allow-Headers: Content-Type, Authorization, X-Agent-ID, X-API-Token
```

### Rate Limit

#### GET /api/v1/ratelimit/status

Получение статуса rate limiter. Не требует аутентификации.

**Ответ:**

```json
{
  "tokens": 100.0,
  "max_tokens": 100,
  "refill_rate": 10.0
}
```

---

## Cluster AutoDistribute API (R59 — R59.2, 2026-09-03)

Автоматическое распределение моделей между бэкендами на основе текущей
утилизации (`busyScore = ActiveRequests/MaxConcurrentReqs`,
`modelCountScore = loaded/MaxModels`). Suggestion = пара (overloaded,
underloaded) одного типа, max 3 на source.

Спека: `docs/archive/superpowers/specs/2026-09-03-cluster-autodistribute.md`,
`docs/archive/superpowers/specs/2026-09-03-cluster-autosuggest-apply.md`.

### GET /api/v1/admin/cluster/autosuggest

Получить suggestions (read-only, без side effects).

**Ответ 200 OK:**

```json
{
  "timestamp": "2026-09-03T16:30:00Z",
  "backends": [
    {"id": "b1", "host": "...", "port": 18092, "type": "llama_cpp",
     "status": "healthy", "activeRequests": 3, "maxConcurrentRequests": 4,
     "loadedModelCount": 3, "maxModels": 3, "busyScore": 0.75, "modelCountScore": 1.0,
     "isOverloaded": false, "isUnderloaded": false},
    ...
  ],
  "suggestions": [
    {"id": "sug-1", "type": "move", "fromBackend": "b1", "toBackend": "b2",
     "model": "gemma-4-9b", "priority": 1,
     "reason": "b1 overloaded (busy=0.85), b2 underloaded (busy=0.10)"}
  ],
  "summary": {"totalBackends": 3, "overloadedCount": 1, "underloadedCount": 1, "suggestionCount": 1}
}
```

### POST /api/v1/admin/cluster/autosuggest/apply

Применить suggestions (operator-confirmed). R59.2 — реальный wire с
`unload` на source + `load` на destination + rollback reload при failure.

**Request:**

```json
{
  "suggestion_ids": ["sug-1", "sug-3"]
}
```

**Ответ 200 OK:**

```json
{
  "applied": 2,
  "failed": 0,
  "details": [
    {"id": "sug-1", "status": "ok", "movedModel": "gemma-4-9b",
     "fromBackend": "b1", "toBackend": "b2"},
    ...
  ],
  "errors": []
}
```

Errors:
- `404 Not Found` — suggestion_id не существует или уже применён.
- `409 Conflict` — source/dest backend стал unhealthy между suggest и apply.
- `503 Service Unavailable` — load/unload операция не удалась, rollback применён.

### Live test

`scripts/test_autosuggest_endpoints.sh` — bash smoke test (R59.2):
```bash
bash scripts/test_autosuggest_endpoints.sh
# → GET /api/v1/admin/cluster/autosuggest → 200 OK with valid JSON
# → POST /api/v1/admin/cluster/autosuggest/apply → 200 OK
```

---

## AutoTune API (R54.1 — R55.2, 2026-08-24)

AutoTune — автономный механизм оптимизации параметров загруженных моделей:
  - Детектит sub-optimal состояния (n_ctx over-allocation, q4_0 KV cache
    при достаточном VRAM, num_gpu_layers mismatch).
  - Вычисляет optimal params с учётом workload (R54.9, p95 num_ctx).
  - Auto-применяет через async reload (R54.4) если AutoTune enabled
    (R54.2 global + per-model override).
  - Защищён circuit breaker (R54.4: 60s cool-down / 300s stable).
  - Live updates через WebSocket (R54.8) + history log для replay (R55.2).

### `GET /api/v1/admin/autotune` — global state

Возвращает AutoTune state для всех бэкендов: sub-optimal models, circuit
state, recent history (R55.2). Требует аутентификации.

**Query params:** нет.

**Ответ (фрагмент):**

```json
{
  "backends": [
    {
      "id": "cppworker-gpu-bundled-agent",
      "plan": {
        "modelName": "Qwen3-Instruct-2507-q4km",
        "contextSize": 46592,
        "kvCacheType": "f16",
        "numGpuLayers": -1,
        "reason": "R54.4: n_ctx 131072 → 46592 (over-allocation fix)"
      },
      "circuits": {
        "Qwen3-Instruct-2507-q4km": {
          "lastAttempt": "2026-08-24T22:00:00Z",
          "lastSuccess": "2026-08-24T22:00:30Z",
          "canReload": true
        }
      },
      "workloads": {
        "Qwen3-Instruct-2507-q4km": {
          "sampleCount": 23,
          "avgNumCtx": 1850,
          "p95NumCtx": 4096,
          "maxNumCtx": 8192
        }
      },
      "recentHistory": [
        {
          "timestamp": "2026-08-24T22:00:30Z",
          "type": "autotune_reload_succeeded",
          "backendId": "cppworker-gpu-bundled-agent",
          "model": "Qwen3-Instruct-2507-q4km",
          "severity": "info",
          "message": "AutoTune reload succeeded: n_ctx 131072 → 46592",
          "data": {"contextSize": 46592, "kvCacheType": "f16"}
        }
      ]
    }
  ]
}
```

### `POST /api/v1/admin/autotune/{backendID}/apply` — manual apply

Применяет AutoTune recommendations для конкретного бэкенда. Async — 202
accepted, реальный reload происходит в фоне. Требует аутентификации.

**Body:**

```json
{
  "modelName": "Qwen3-Instruct-2507-q4km",
  "forceApply": false
}
```

**Ответ (200/202):**

```json
{
  "backendId": "cppworker-gpu-bundled-agent",
  "result": {
    "triggered": true,
    "skippedReason": "",
    "circuitState": {"canReload": true}
  },
  "message": "AutoTune apply scheduled for Qwen3-Instruct-2507-q4km"
}
```

### `GET /api/v1/admin/autotune/history` — event log (R55.2)

Ring buffer последних 500 AutoTune событий (triggered / succeeded /
failed / circuit_open). Newest first. Используется WebUI для
timeline visualization — "что AutoTune делал за последние N часов".
Требует аутентификации.

**Query params:**
  - `limit=N` — max entries (default 100, max 500)
  - `since=<RFC3339>` — только entries с timestamp > since
  - `backend=<id>` — filter по backendId

**Пример:**

```bash
curl -H "X-API-Token: changeme-bundled-with-agent-token" \
  "http://localhost:18081/api/v1/admin/autotune/history?limit=10&backend=cppworker-gpu-bundled-agent"
```

**Ответ:**

```json
{
  "entries": [
    {
      "timestamp": "2026-08-24T22:00:30Z",
      "type": "autotune_reload_succeeded",
      "backendId": "cppworker-gpu-bundled-agent",
      "model": "Qwen3-Instruct-2507-q4km",
      "severity": "info",
      "reason": "autotune",
      "message": "AutoTune reload succeeded: n_ctx 131072 → 46592",
      "data": {"contextSize": 46592, "kvCacheType": "f16", "numGpuLayers": -1}
    }
  ],
  "stats": {"size": 1, "maxSize": 500, "droppedCount": 0}
}
```

### `GET /api/v1/admin/autotune/config` — config (R54.7)

Возвращает текущее состояние AutoTune: global switch + per-model
overrides. Используется Settings page.

### `PUT /api/v1/admin/autotune/config` — update config

Обновляет AutoTune config. Body:

```json
{
  "globalEnabled": true,
  "perModel": { "qwen3-4b": false }
}
```

---

## WebSocket API

### GET /ws/metrics

WebSocket подключение для получения метрик в реальном времени.

**Протокол:** WebSocket
**Формат сообщений:** JSON
**Аутентификация:** Требуется токен в query параметре `?token=xxx`

### Аутентификация

Токен должен быть передан в query параметре URL. Это необходимо для защиты от DoS-атак, так как проверка аутентификации выполняется ДО WebSocket upgrade.

**Важно:** При отсутствии или невалидности токена сервер вернет HTTP 401 ошибку до установления WebSocket соединения.

### Подключение

```javascript
// Передача токена через query параметр
const ws = new WebSocket('ws://localhost:18081/ws/metrics?token=your-api-token');

ws.onopen = () => {
  console.log('Connected to metrics stream');
};

ws.onmessage = (event) => {
  const metrics = JSON.parse(event.data);
  console.log('Received metrics:', metrics);
  
  // metrics содержит:
  // - id: идентификатор бэкенда
  // - timestamp: время сбора метрик
  // - gpu: метрики GPU (usagePercent, memoryTotal, memoryUsed, temperature, etc.)
  // - system: системные метрики (cpuUsagePercent, memoryTotal, memoryUsed, etc.)
  // - ollama: метрики Ollama (runningModels, activeRequests, requestsPerSecond, etc.)
};

ws.onerror = (error) => {
  console.error('WebSocket error:', error);
};

ws.onclose = () => {
  console.log('Connection closed');
};
```

### Примеры подключения

```javascript
// Browser JavaScript
const token = 'your-api-token';
const ws = new WebSocket(`ws://localhost:18081/ws/metrics?token=${token}`);

// Node.js с библиотекой ws
const WebSocket = require('ws');
const token = 'your-api-token';
const ws = new WebSocket(`ws://localhost:18081/ws/metrics?token=${token}`);

// Secure WebSocket (если включен TLS)
const wss = new WebSocket(`wss://localhost:8443/ws/metrics?token=${token}`);
```

### Пример ответа WebSocket

```json
{
  "id": "gpu-1",
  "timestamp": "2024-01-15T10:30:00Z",
  "gpu": {
    "usagePercent": 45.5,
    "memoryTotal": 24576,
    "memoryUsed": 12000,
    "memoryFree": 12576,
    "temperature": 65,
    "powerUsage": 250,
    "powerLimit": 450,
    "gpuClock": 1800,
    "memClock": 10000
  },
  "system": {
    "cpuUsagePercent": 30.2,
    "memoryTotal": 65536,
    "memoryUsed": 20000,
    "memoryFree": 45536,
    "diskTotal": 1000000,
    "diskUsed": 500000,
    "diskFree": 500000,
    "networkRX": 1048576,
    "networkTX": 524288
  },
  "ollama": {
    "runningModels": [
      {
        "name": "llama3.1:70b",
        "size": 70000000000,
        "vramUsage": 18000
      }
    ],
    "activeRequests": 3,
    "totalRequests": 1500,
    "avgResponseTime": 250.5,
    "requestsPerSecond": 12.5
  }
}
```

---

## Примеры запросов

### cURL

```bash
# Health check
curl http://localhost:18081/api/v1/health

# Cluster status
curl -X GET http://localhost:18081/api/v1/cluster \
  -H "X-API-Token: your-token"

# List backends
curl -X GET http://localhost:18081/api/v1/backends \
  -H "X-API-Token: your-token"

# Add backend
curl -X POST http://localhost:18081/api/v1/backends \
  -H "Content-Type: application/json" \
  -H "X-API-Token: your-token" \
  -d '{
    "id": "gpu-3",
    "name": "GPU Server 3",
    "host": "192.0.2.80",
    "ollamaPort": 11434,
    "agentPort": 18032,
    "weight": 1,
    "maxConcurrentRequests": 10
  }'

# Delete backend
curl -X DELETE http://localhost:18081/api/v1/backends/gpu-1 \
  -H "X-API-Token: your-token"

# Generate new token (requires master token)
curl -X POST http://localhost:18081/api/v1/auth/token \
  -H "X-API-Token: your-master-token"

# Revoke token
curl -X DELETE "http://localhost:18081/api/v1/auth/token?token=token-to-revoke" \
  -H "X-API-Token: your-master-token"
```

### Python

```python
import requests

# Настройка сессии с токеном
session = requests.Session()
session.headers.update({'X-API-Token': 'your-api-token'})

# Health check (без токена)
response = requests.get('http://localhost:18081/api/v1/health')
print(response.json())

# Cluster status
response = session.get('http://localhost:18081/api/v1/cluster')
print(response.json())

# List backends
response = session.get('http://localhost:18081/api/v1/backends')
print(response.json())

# Add backend
new_backend = {
    'id': 'gpu-3',
    'name': 'GPU Server 3',
    'host': '192.0.2.80',
    'ollamaPort': 11434,
    'agentPort': 18032,
    'weight': 1,
    'maxConcurrentRequests': 10
}
response = session.post('http://localhost:18081/api/v1/backends', json=new_backend)
print(response.json())

# Delete backend
response = session.delete('http://localhost:18081/api/v1/backends/gpu-1')
print(response.json())

# Generate token
response = session.post('http://localhost:18081/api/v1/auth/token')
print(response.json())
```

### JavaScript/Node.js

```javascript
const axios = require('axios');

const API_BASE = 'http://localhost:18081';
const TOKEN = 'your-api-token';

const api = axios.create({
  baseURL: API_BASE,
  headers: {
    'X-API-Token': TOKEN
  }
});

// Health check
async function healthCheck() {
  const response = await axios.get(`${API_BASE}/api/v1/health`);
  console.log(response.data);
}

// Cluster status
async function getClusterStatus() {
  const response = await api.get('/api/v1/cluster');
  console.log(response.data);
}

// List backends
async function listBackends() {
  const response = await api.get('/api/v1/backends');
  console.log(response.data);
}

// Add backend
async function addBackend(backend) {
  const response = await api.post('/api/v1/backends', backend);
  console.log(response.data);
}

// Delete backend
async function deleteBackend(id) {
  const response = await api.delete(`/api/v1/backends/${id}`);
  console.log(response.data);
}

// WebSocket connection (token required in query parameter)
const WebSocket = require('ws');
const TOKEN = 'your-api-token';
const ws = new WebSocket(`ws://${API_BASE}/ws/metrics?token=${TOKEN}`);

ws.on('message', (data) => {
  const metrics = JSON.parse(data);
  console.log('Received metrics:', metrics);
});
```

---

## OpenAPI спецификация

Полная OpenAPI 3.0.3 спецификация доступна в файле [`openapi.yaml`](../openapi.yaml).

### Просмотр через Swagger UI

```bash
# Запуск Swagger UI через Docker
docker run -d -p 8080:8080 -e SWAGGER_JSON=/api/swagger.json \
  -v $(pwd)/docs:/api swaggerapi/swagger-ui

# Затем откройте http://localhost:8080
```

### Использование Swagger UI

1. Откройте https://editor.swagger.io
2. Загрузите файл `openapi.yaml`
3. Просматривайте и тестируйте API

---

## Сводная таблица endpoints

| Метод | Endpoint | Описание | Аутентификация |
|-------|----------|----------|----------------|
| `GET` | `/api/v1/health` | Health check | ❌ |
| `GET` | `/api/v1/cluster` | Статус кластера | ✅ |
| `GET` | `/api/v1/metrics` | Метрики всех бэкендов | ✅ |
| `GET` | `/api/v1/metrics/{id}` | Метрики бэкенда | ✅ |
| `GET` | `/api/v1/backends` | Список бэкендов | ✅ |
| `POST` | `/api/v1/backends` | Добавить бэкенд | ✅ |
| `GET` | `/api/v1/backends/{id}` | Информация о бэкенде | ✅ |
| `PUT` | `/api/v1/backends/{id}` | Обновить бэкенд | ✅ |
| `POST` | `/api/v1/backends/{id}/reconfigure` | Переформировать бэкенд | ✅ |
| `GET` | `/api/v1/backends/{id}/launch-config` | Конфиг запуска бэкенда | ✅ |
| `GET` | `/api/v1/backends/{id}/models` | Модели на бэкенде | ✅ |
| `DELETE` | `/api/v1/backends/{id}` | Удалить бэкенд | ✅ |
| `GET` | `/api/v1/sessions` | Список сессий | ✅ |
| `DELETE` | `/api/v1/sessions` | Очистить сессии | ✅ |
| `DELETE` | `/api/v1/sessions/{id}` | Удалить сессию | ✅ |
| `GET` | `/api/v1/models` | Запущенные модели | ✅ |
| `GET` | `/api/v1/models/operations` | Активные и недавние завершённые операции с моделями | ✅ |
| `GET` | `/api/v1/tests/results` | Последние замеры из WebUI Tests | ✅ |
| `POST` | `/api/v1/tests/results` | Сохранить завершённый результат замера | ✅ Admin |
| `POST` | `/api/v1/agents/register` | Регистрация агента | ✅ |
| `POST` | `/api/v1/agents/metrics` | Отправка метрик от агента | ✅ |
| `POST` | `/api/v1/agents/heartbeat` | Heartbeat сигнал агента | ✅ |
| `GET` | `/api/v1/agents/stats` | Статистика агентов | ✅ |
| `GET` | `/api/v1/agents/{id}` | Информация об агенте | ✅ |
| `GET` | `/api/v1/auth/status` | Статус аутентификации | ✅ |
| `POST` | `/api/v1/auth/token` | Создать токен | ✅ (master) |
| `DELETE` | `/api/v1/auth/token` | Отозвать токен | ✅ (master) |
| `GET` | `/api/v1/queue/stats` | Статистика очереди | ✅ |
| `GET` | `/api/v1/queue/details` | Детали очереди (pending+processing) | ✅ |
| `GET` | `/api/v1/queue/history` | История выполненных запросов | ✅ |
| `GET` | `/api/v1/predictions` | Прогнозы для всех бэкендов | ✅ |
| `GET` | `/api/v1/predictions/{id}` | Прогноз для бэкенда | ✅ |
| `GET` | `/api/v1/models/capacity` | Глобальная ёмкость моделей | ✅ |
| `GET` | `/api/v1/backends/{id}/capacity` | Ёмкость бэкенда | ✅ |
| `PUT` | `/api/v1/backends/{id}/limits` | Обновить runtime-лимиты бэкенда | ✅ |
| `GET` | `/api/v1/cluster/config` | Текущая конфигурация кластера | ✅ |
| `PUT` | `/api/v1/cluster/config` | Сменить алгоритм/настройки кластера | ✅ |
| `POST` | `/api/v1/admin/restart` | Перезапуск балансировщика | ✅ |
| `GET` | `/api/v1/proxy/logs` | Логи проксированных запросов | ✅ |
| `GET` | `/api/v1/candidates` | Группы кандидатов по моделям | ✅ |
| `GET` | `/monitor` | HTML-страница монитора (канонический `webui/monitor.html`; статика `/js`, `/css`, `/img` отдаётся тем же сервером). Данные требуют токена: `?token=<API_TOKEN>`. Основной путь для оператора — WebUI `/monitor.html` | ✅ |
| `GET` | `/api/v1/ratelimit/status` | Статус rate limiter | ❌ |
| `GET` | `/api/v1/replication/groups` | Список групп репликации | ✅ |
| `POST` | `/api/v1/replication/groups` | Создать группу репликации | ✅ |
| `GET` | `/api/v1/replication/groups/{modelName}` | Детали группы репликации | ✅ |
| `PUT` | `/api/v1/replication/groups/{modelName}` | Обновить группу репликации | ✅ |
| `DELETE` | `/api/v1/replication/groups/{modelName}` | Удалить группу репликации | ✅ |
| `GET` | `/api/v1/replication/stats` | Статистика репликации | ✅ |
| `POST` | `/api/v1/replication/reconcile` | Принудительный reconcile | ✅ |
| `GET` | `/api/v1/virtualmodels` | Список виртуальных моделей | ✅ |
| `GET` | `/api/v1/virtualmodels/{name}` | Статус виртуальной модели | ✅ |
| `GET` | `/api/v1/autopull` | Конфигурация автопулла | ✅ |
| `PUT` | `/api/v1/autopull` | Обновить конфигурацию автопулла | ✅ |
| `GET` | `/api/v1/autopull/status` | Статус загрузок автопулла | ✅ |
| `GET` | `/ws/metrics?token=xxx` | WebSocket метрики | ✅ (token в query) |

---

## Per-Backend API Style (R50 + R51.2)

**Концепция:** При добавлении бэкенда в `config.json` (или через `/api/v1/backends` POST) пользователь выбирает, в каком API-стиле бэкенд будет работать с балансером:

```json
{
  "id": "cppworker-gpu-bundled",
  "type": "llama_cpp",              // engine type
  "apiStyle": "ollama-native",      // ← R51.2 explicit (JSON-тег camelCase), R50 inferred from type
  "host": "cppworker-gpu",
  "cppWorkerPort": 18092
}
```

**Допустимые значения `apiStyle`:**

| Значение | Бэкенд общается через | Клиент может подключаться через | Translation |
|----------|------------------------|----------------------------------|-------------|
| `ollama-native` | `/api/*` (Ollama API) | `/api/*` (Ollama) — passthrough | Нет |
| `ollama-native` | `/api/*` (Ollama API) | `/v1/*` (OpenAI) — request/response | ДА — OpenAI↔Ollama конверсия |
| `openai-compatible` | `/v1/*` (OpenAI) | `/v1/*` (OpenAI) — passthrough | Нет |
| `openai-compatible` | `/v1/*` (OpenAI) | `/api/*` (Ollama) — request/response | ДА — Ollama↔OpenAI конверсия |

**Поведение по умолчанию (R51.2):**

- `apiStyle` не задан, `type: "llama_cpp"` → `EffectiveAPIStyle() = openai-compatible` (R50 поведение, маршрут через `llamacpp_router.go`)
- `apiStyle` не задан, `type: "ollama"` → `EffectiveAPIStyle() = ollama-native` (R50 поведение, маршрут через `ollama_router.go`)
- `apiStyle: "..."` (любой валидный) → `EffectiveAPIStyle() = apiStyle` (явный override)
- `apiStyle` содержит невалидное значение → HTTP 400 от `/api/v1/backends` POST/PUT. Внутренний helper `EffectiveAPIStyle()` падает обратно на inference (для state.json resilience)

**API contract (R51.2):**

- `POST /api/v1/backends` принимает `apiStyle` в JSON-теле (camelCase, `omitempty`)
- `PUT /api/v1/backends/{id}` принимает `apiStyle` (пустая строка = preserve existing)
- `GET /api/v1/backends` возвращает оба: `apiStyle` (raw, оператор-установленный) и `effectiveApiStyle` (resolved)

**Code locations:**

- Type + constants: `pkg/types/backend_type.go:14-44`
- Method: `(*Backend).EffectiveAPIStyle()` — `pkg/types/backend_type.go:69-87`
- Field: `Backend.ApiStyle` — `pkg/types/backend.go:53-58`
- Handlers: `internal/api/handlers_backends.go` — `addBackend`, `updateBackend`, `listBackends`
- Tests: `pkg/types/backend_type_test.go` — 21 unit test cases
- Example: `config/backends.example.json`

**R51.3+ план:** миграция routing layer (`proxy_request.go:isLlamaCppBackend`) на `EffectiveAPIStyle()`. Добавляет Ollama-client → OpenAI-backend path (R52+).

**Дизайн-документ:** [docs/archive/superpowers/specs/2026-08-19-balancer-api-routing-design.md](../archive/superpowers/specs/2026-08-19-balancer-api-routing-design.md)

---

## Внешний контракт UniMate

UniMate публикует машиночитаемый контракт по `GET /api/v1/unimate/contract`
(админ-аутентификация, как у остальных `/api/v1/*`). Он описывает клиентскую,
нативную и админ-поверхности, правила auth, JSON-Schema инструментов, лимиты и
curl-примеры. Подробности — в [документации UniMate](../features/unimate.ru.md).

## Следующие шаги

- [Troubleshooting](../operations/troubleshooting.ru.md) — Решение проблем
- [Конфигурация](../getting-started/configuration.ru.md) — Настройка аутентификации и TLS
- [Развертывание](../getting-started/deployment.ru.md) — Production deployment
