#ifndef OLLAMALEGION_BRIDGE_H
#define OLLAMALEGION_BRIDGE_H

#include <stdint.h>
#include <stdbool.h>
#include <stddef.h>  // size_t: заголовок включают и C++ файлы (csrc/*.cpp), где
                     // без него `size_t` не виден (BridgeDeviceInfo)

#ifdef __cplusplus
extern "C" {
#endif

// ============================================================
// Типы данных для передачи между Go и C
// ============================================================

// ModelHandle — opaque указатель на загруженную модель
typedef void* ModelHandle;

// GPUDeviceInfo — информация о GPU устройстве
typedef struct {
    int index;
    uint64_t vram_total_mb;
    uint64_t vram_free_mb;
    char name[256];
    int compute_capability_major;
    int compute_capability_minor;
    // R83 (2026-09-29): чем измерена свободная VRAM.
    //   0 = cudaMemGetInfo (runtime, точно, учитывает другие процессы)
    //   1 = cuMemGetInfo   (driver API, контекст уже был)
    //   2 = НЕ измерена — vram_free_mb=0, значение неизвестно
    // Нужно, чтобы отличить «реально 0 свободно» от «не смогли спросить» и не
    // выдавать total за free (см. инцидент с OOM на 8 ГБ карте).
    int vram_free_source;
} GPUDeviceInfo;

// InferenceResult — результат инференса
typedef struct {
    char* output;        // аллоцированная C строка (будет освобождена bridge_free_string)
    int output_len;
    int status;          // 0 = успех, 1 = ошибка
    char* error_msg;     // сообщение об ошибке (если status != 0)
    // R784 (2026-11-27): диагностика бюджета размышлений (см. reasoning_budget.h).
    // reasoning_tokens — сколько токенов модель потратила ВНУТРИ блока
    // размышлений; reasoning_forced — 1, если бюджет сработал и маркер закрытия
    // был выдан принудительно. Без этих чисел «модель не думала» и «модель
    // думала, но бюджет кончился» снаружи выглядят одинаково.
    int reasoning_tokens;
    int reasoning_forced;
} InferenceResult;

// GenerationParams — параметры генерации.
//
// ПРИМЕЧАНИЕ: n_ctx_override — это per-request переопределение n_ctx,
// которое используется для pre-flight проверки. Реальный n_ctx контекста
// устанавливается при LoadModel (immutable в llama.cpp). Если n_ctx_override
// > текущего im->ctx_n_ctx, клиенту возвращается informative ошибка с
// предложением перезагрузить модель с большим n_ctx.
typedef struct {
    int n_predict;          // max tokens to generate (-1 = no limit)
    int n_keep;             // number of tokens to keep from initial prompt
    int n_draft;            // number of tokens to draft for speculative decoding
    int n_batch;            // batch size
    float temperature;
    float top_p;
    float top_k;
    // R861: sampling knobs that cppworker already accepts from Ollama/OpenAI
    // clients. Without these fields the values reached bridge.GenerationParams
    // and were dropped at the cgo boundary.
    float min_p;
    float typical_p;
    // tfs_z is accepted by the public request schema, but llama.cpp b12969 no
    // longer exposes a tail-free sampler; it stays in the Go layer as a
    // compatibility field and is not applied here.
    float tfs_z;
    int repeat_last_n;
    int mirostat;           // 0 = off, 1 = Mirostat, 2 = Mirostat v2
    float mirostat_tau;
    float mirostat_eta;
    float repeat_penalty;
    float frequency_penalty;
    float presence_penalty;
    int seed;               // -1 = random seed
    int token_timings;      // 0/1 — включить замер времени токенов
    // Antiprompts (стоп-последовательности) — набор C-строк, при появлении
    // которых в декодированной выдаче стрим завершается, и сами токены
    // не отправляются клиенту. Используется для gemma (<end_of_turn>,
    // <start_of_turn>user) и других chat-моделей, чьи внутренние EOS
    // токены llama_vocab_is_eog могут не срабатывать при naive-prompt.
    const char** antiprompts;     // массив C-строк (NULL-оконченный)
    int n_antiprompts;            // количество элементов (>= 0; 0 = выключено)
    // R862 (2026-12-07): GBNF-грамматика структурированного вывода.
    //
    // ЗАЧЕМ. До R862 поле grammar принималось HTTP-слоем (и его присылают
    // агенты для tool-call JSON), но в мост не доходило: модель отвечала
    // свободным текстом, а клиент не мог разобрать вызов инструмента. В
    // llama.cpp b12969 есть llama_sampler_init_grammar, поэтому грамматика
    // применяется как первый фильтр цепочки сэмплеров.
    //
    // NULL/"" = без грамматики. Строка GBNF, корневой символ — "root".
    const char* grammar;
    // R862: logit_bias — смещения логитов для конкретных токенов (OpenAI
    // `logit_bias`: {"<token_id>": bias}). Два параллельных массива: токены и
    // значения; n_logit_bias = 0 выключает смещения.
    //
    // ЗАЧЕМ. Клиенты (Cline, OpenAI SDK) присылают logit_bias, но мост его не
    // знал: поле принималось HTTP-слоем и терялось, ограничить вывод
    // (например, запретить токен) было нельзя. В b12969 есть
    // llama_sampler_init_logit_bias, поэтому смещения реально применяются.
    const int32_t* logit_bias_tokens;
    const float*   logit_bias_values;
    int n_logit_bias;
    // Per-request requested n_ctx (0 = use effective n_ctx from loaded model).
    // Если > per-slot n_ctx — возвращается код reload; проверка ёмкости
    // prompt+n_predict идёт по n_ctx_slot_cap (если задан) или по окну слота.
    int n_ctx_override;
    // R1101: логический предел одного слота плана (0 = не задан). Нужен при
    // kv_unified=true, где n_ctx_seq равен всему пулу и не ограничивает малый
    // класс; в отличие от n_ctx_override не участвует в reload-классификации.
    int n_ctx_slot_cap;
    // Round 13 (2026-07-28): sequence id for multi-slot batched inference.
    // 0 = single-slot legacy (KV-cache cleared on every call via
    //     llama_memory_clear; all tokens use seq_id 0).
    // > 0 = use slot seq_id in llama_batch_get_one; clear only this slot's
    //       KV-cache via llama_memory_seq_rm(mem, seq_id, -1, -1).
    // Caller (Go slot manager) is responsible for assigning unique seq_ids
    // per concurrent slot (slot = 0..n_parallel-1).
    // В Round 13 НЕ активирует настоящий параллельный инференс (forward pass
    // всё равно сериализуется через inst.mu), но даёт state isolation
    // между concurrent calls без необходимости reset_inference_state.
    int seq_id;

    // R784 (2026-11-27): БЮДЖЕТ РАЗМЫШЛЕНИЙ (см. reasoning_budget.h).
    //
    // Размышления тратят тот же n_predict и пишутся первыми, поэтому маленький
    // бюджет клиента при включённых размышлениях даёт ПУСТОЙ ответ. Здесь —
    // «сколько токенов модель имеет права думать»: по исчерпании цикла генерации
    // выдаёт маркер закрытия блока принудительно, и остаток бюджета уходит на
    // видимый ответ. Один проход, без повторной генерации.
    //
    //   reasoning_budget        -1 = выключено (поведение до R784),
    //                            0 = закрыть блок немедленно,
    //                            N > 0 = токенов на размышления
    //   reasoning_starts_inside 1 = промпт уже открыл блок (шаблон дописал
    //                            `<think>`/`<|channel>thought` в конец), значит
    //                            вывод начинается ВНУТРИ размышлений
    //   *_text                  текстовые маркеры; bridge.c токенизирует их
    //                            словарём загруженной модели. Пустой
    //                            reasoning_force_text = бюджет не применяется
    //                            (нечем закрыть блок — лучше не трогать).
    int reasoning_budget;
    int reasoning_starts_inside;
    const char* reasoning_start_text;
    const char* reasoning_end_text;
    const char* reasoning_force_text;
} GenerationParams;

// GpuSplitConfig — конфигурация распределения по GPU
typedef struct {
    int num_gpus;
    float* tensor_split;    // массив float[num_gpus] с пропорциями
    int main_gpu;           // индекс главного GPU
    int n_gpu_layers;       // количество слоёв на GPU (-1 = все)
} GpuSplitConfig;

// ModelConfig — конфигурация загрузки модели
typedef struct {
    const char* model_path;        // путь к GGUF файлу
    int n_ctx;                      // размер контекста (default: 4096)
    int n_batch;                    // размер батча (default: 512)
    int n_threads;                  // количество потоков CPU (default: кол-во ядер)
    int n_threads_batch;            // количество потоков для батча
    int n_ubatch;                   // размер микро-батча
    // R861: advanced llama.cpp context/model knobs. Negative ints mean
    // "use llama.cpp default" so the bridge can distinguish unset from 0.
    int load_mode;                  // enum llama_load_mode; -1 = default
    int offload_kqv;                // -1 = default, 0/1 = explicit
    int op_offload;                 // -1 = default, 0/1 = explicit
    int kv_unified;                 // -1 = default, 0/1 = explicit
    int swa_full;                   // -1 = default, 0/1 = explicit
    int no_perf;                    // -1 = default, 0/1 = explicit
    int n_rs_seq;                   // recurrent-state snapshots; 0 = default
    int ctx_type;                   // enum llama_context_type; -1 = default
    int pooling_type;               // enum llama_pooling_type; -1 = default
    float yarn_ext_factor;
    float yarn_attn_factor;
    float yarn_beta_fast;
    float yarn_beta_slow;
    int yarn_orig_ctx;
    int n_gpu_layers;               // количество слоёв на GPU (-1 = все)
    int main_gpu;                   // индекс главного GPU
    int flash_attn_type;            // llama_flash_attn_type: -1=auto, 0=disabled, 1=enabled
    int numa;                       // 0/1 — NUMA оптимизация
    float* tensor_split;            // пропорции для multi-GPU (NULL если авто)
    int tensor_split_len;           // длина массива tensor_split
    // Phase 8 P.4 (2026-07-11): split_mode enum from llama.h.
    //   0=LLAMA_SPLIT_MODE_NONE (single GPU)
    //   1=LLAMA_SPLIT_MODE_LAYER (default, pipeline parallel, stable)
    //   2=LLAMA_SPLIT_MODE_ROW (deprecated row split)
    //   3=LLAMA_SPLIT_MODE_TENSOR (experimental, requires NCCL + Flash Attn + dense model)
    // -1 = use llama.cpp default (LAYER).
    int split_mode;                 // -1 (default) / 0 / 1 / 2 / 3
    // S1 (2026-10-11): RPC-узлы раскладки слоями между машинами.
    //
    // Массив строк "host:port" (NULL если RPC не настроен). Мост регистрирует
    // каждый узел как ggml-устройство ДО создания модели и передаёт устройства
    // в llama_model_params.devices: иначе llama.cpp их не увидит, и
    // split_mode=LAYER молча посчитает модель локально — оператор будет уверен,
    // что распределил, а вторая машина останется простаивать. Требуется сборка
    // llama.cpp с -DGGML_RPC=ON; без неё мост честно сообщает об этом в stderr.
    const char** rpc_endpoints;     // массив строк "host:port" (NULL если нет)
    int rpc_endpoints_len;          // длина массива rpc_endpoints
    int vocab_only;                 // 0/1 — загрузить только словарь
    int use_mmap;                   // 0/1 — использовать mmap
    int use_mlock;                  // 0/1 — заблокировать память
    int rope_scaling_type;          // тип RoPE scaling (0=unspecified, 1=linear...)
    float rope_freq_base;           // базовая частота RoPE (default: 10000.0)
    float rope_freq_scale;          // масштаб частоты RoPE (default: 1.0)
    // Session 16 (2026-06-27): Parallel + KVCacheType.
    //
    // В актуальной llama.cpp (b4500+) поля n_parallel нет. Используем
    // llama_context_params::n_seq_max (uint32_t) — max number of sequences
    // (i.e. distinct states). 0 = дефолт (= 1, single-slot).
    // > 0 = multi-slot batched generation; требует больше VRAM
    // (KV-cache × parallel).
    int n_parallel;
    //
    // kv_cache_type в Go API: "f16" | "q8_0" | "q4_0" | "" (inherit default).
    // В C-bridge маппим в пару (type_k, type_v) = enum ggml_type из ggml.h:
    //   "f16"  → GGML_TYPE_F16  (1) — полная точность, ~2×VRAM vs Q8_0
    //   "q8_0" → GGML_TYPE_Q8_0 (8) — -50% VRAM, минимальная потеря качества
    //   "q4_0" → GGML_TYPE_Q4_0 (2) — -75% VRAM, заметная потеря на длинных контекстах
    // 0 = наследовать дефолт cppworker (F16).
    int kv_cache_type;
    // Round 7: override-tensors (per-tensor GPU/CPU redirection).
    //
    // Is used for MoE: keep attention on GPU, expert tensors in RAM.
    // Each entry = (regex-pattern, buft-name).
    // buft names resolved via ggml_backend_buft_name:
    //   "CPU"  -> ggml_backend_cpu_buffer_type()
    //   "CUDA0" / "CUDA1" -> ggml_backend_dev_buffer_type(dev_get(i))
    // --ot-style parsing (pattern=CPU) NOT done here.
    // Caller passes already-split arrays. NULL/0 = no override.
    const char** override_tensor_patterns;
    const char** override_tensor_buft_names;
    int         override_tensor_count;
    // R83 §3.2/§3.4 (2026-09-26): параметры KV-кэша, УЖЕ посчитанные
    // планировщиком (internal/memfit на Go-стороне, kv_layers.go).
    //
    // Зачем в C: оценка «сколько n_ctx влезает в свободную VRAM» и проверка
    // «помещается ли KV для запрошенного n_ctx» должны считать ТЕ ЖЕ слои и тот
    // же head_dim, что и план загрузки. Рекуррентные (SSM) слои KV не хранят,
    // MTP-слой в кэш не входит, а KV head_dim у Qwen3.8 = attention.key_length
    // (256), тогда как n_embd/n_heads = 213. Наивные значения давали завышение
    // KV почти в 10 раз: на живом замере R83 §3.2 «вмещалось» 17 673 токена
    // при реальном потолке ~175 000 (llama_kv_cache: 16 layers, K/V head_dim
    // 256, q4_0 → 18 432 Б/токен).
    //
    // 0 = «неизвестно» → C-bridge использует консервативный верх (все слои,
    // n_embd/n_heads). Значения не влияют на саму загрузку — только на оценки.
    int kv_layers;
    int kv_head_dim;
    // R1115 A+: MoE expert cache in VRAM (bytes) and CPU miss share.
    uint64_t moe_cache_size;
    float moe_cache_cpu_share;
    // R1142: MTP draft/MTP context. load_mtp=1 загружает MTP-слои и создаёт
    // draft-контекст; inference-интеграция добавляется следующим этапом.
    int load_mtp;
    int mtp_max_draft;
    // R1177: allow MTP helper n_seq=n_parallel for the BatchedScheduler path.
    int mtp_parallel;
} ModelConfig;

// ============================================================
// Функции bridge
// ============================================================

// Инициализация backend
void bridge_init(void);

// Получение количества GPU
int bridge_get_gpu_count(void);

// Получение информации о GPU
int bridge_get_gpu_info(int gpu_index, GPUDeviceInfo* info);

// Загрузка GGUF модели.
//
// R60.57 follow-up (2026-09-13): параметр out_handle — optional output
// pointer, который (если non-NULL) заполняется Early-allocated InternalModel*
// pointer'ом СРАЗУ после malloc+atomic_init, ДО любого blocking C call
// (llama_model_load_from_file / llama_init_from_model). Это позволяет
// Go-side watcher goroutine вызвать bridge_request_load_abort(handle)
// во время load — handle уже валиден с момента вызова bridge_load_model.
//
// Контракт out_handle:
//   - NULL = legacy behaviour, handle доступен только после возврата функции
//   - non-NULL = *out_handle устанавливается в (ModelHandle)im ДО первого
//     blocking call. В error paths, где im освобождается, *out_handle
//     сбрасывается в NULL ПЕРЕД free() — чтобы dangling pointer не
//     привёл к UB если watcher читает handle во время teardown.
//
// Семантика thread-safety: out_handle — это pointer на caller-owned memory.
// Go-binding использует runtime.Pinner чтобы предотвратить GC relocation.
// C writes to *out_handle в одном thread (C bridge caller thread); reads
// от watcher goroutine — естественно atomic для pointer-sized writes на
// платформах Go (x86-64, ARM64). На других платформах Go не работает.
ModelHandle bridge_load_model(const ModelConfig* config, char** error_msg, ModelHandle* out_handle);

// R83 §3.2 (2026-09-26): сколько слоёв фактически ушло на GPU в последнем
// успешном bridge_load_model — то есть model_params.n_gpu_layers ПОСЛЕ
// клампа по свободной VRAM (см. bridge.c: r83_cuda_free_vram_bytes).
//
// Возвращает -1, если загрузки ещё не было (или сборка без CUDA).
// Go-сторона сравнивает с запрошенным планом и логирует расхождение:
// молчаливое понижение gpu_layers скрывало бы деградацию до CPU-only.
int bridge_get_last_gpu_layers(void);

// BridgeDeviceInfo — устройство, которое реально участвует в раскладке слоёв:
// локальные не-CPU устройства (CUDA) плюс устройства подключённых RPC-узлов.
//
// Зачем отдельная структура, а не GPUDeviceInfo: GPUDeviceInfo описывает
// ЛОКАЛЬНУЮ карту по данным CUDA/NVML, а планировщику в Go (memfit, tensor
// split) нужен тот же список, который уйдёт в llama_model_params.devices —
// вместе со свободной памятью удалённых узлов. Без неё планировщик считает
// ёмкость только по своей карте и урезает число слоёв так, что удалённый узел
// простаивает (живая проба S1 2026-10-13).
typedef struct {
    char   name[128];     // имя устройства (CUDA0, RPC0, ...)
    int    dev_type;      // ggml_backend_dev_type: 0=CPU, 1=GPU, 2=IGPU, 3=ACCEL
    int    is_remote;     // 1 = устройство RPC-узла (другая машина)
    size_t memory_free;   // свободно байт (для RPC — с удалённого узла)
    size_t memory_total;  // всего байт
} BridgeDeviceInfo;

// bridge_collect_devices — список устройств раскладки БЕЗ загрузки модели.
//
// Нужен планировщику ДО загрузки: он обязан видеть свободную память удалённых
// узлов, иначе урежет число слоёв по локальной карте. Порядок элементов тот же,
// что у массива для llama_model_params.devices (локальные первыми), поэтому по
// нему можно строить tensor_split: позиция i = устройство i.
//
// Идемпотентна: ggml_backend_rpc_add_server кэширует реестр по endpoint'у, так
// что повторный вызов не создаёт дубликатов устройств.
//
// Возвращает число записанных устройств (0, если RPC не настроен или ни один
// узел не подключился — тогда раскладка локальная, как было).
int bridge_collect_devices(const ModelConfig* config, BridgeDeviceInfo* out, int max);

// R901: endpoint RPC-узла по имени удалённого устройства (RPC0/RPC1/...).
// Возвращает "" для локальных/неизвестных устройств. Строка живёт до
// следующей загрузки модели.
const char* bridge_rpc_endpoint_for_device(const char* name);

// R901: имена локальных GPU (не-CPU), для rpc-server -d. Возвращает число
// записанных строк (каждая NUL-terminated в пределах out_stride).
int bridge_collect_local_gpu_names(char* out, int out_stride, int max);

// Выгрузка модели
void bridge_free_model(ModelHandle model);

// R248/B2 (2026-10-27): mmproj passthrough — загрузка vision-проектора
// (mmproj GGUF) рядом с уже загруженной текстовой моделью.
//
// Контракт:
//   - вызывается ПОСЛЕ bridge_load_model (проектор привязывается к llama_model);
//   - 0 = проектор загружен и mtmd_support_vision() подтвердил vision;
//   - -1 = ошибка, текст — bridge_get_last_error();
//   - повторная загрузка перезаписывает предыдущий проектор (старый освобождается).
// Наличие mmproj НЕ означает, что все запросы модели — vision: capability
// публикуется отдельно (bridge_mmproj_loaded → cppworker /v1/models).
int bridge_load_mmproj(ModelHandle model, const char* mmproj_path);

// R248/B2: 1 — для модели загружен mmproj с vision, 0 — иначе.
int bridge_mmproj_loaded(ModelHandle model);

// R248/B3: медиа-маркер загруженного проектора — строка, которую Go-сторона
// ставит в промпт на место каждой картинки (порядок маркеров = порядок images).
// NULL, если проектор не загружен (тогда vision-запрос отбивается заранее).
const char* bridge_mmproj_marker(ModelHandle model);

// R248/B3: синхронный инференс с изображениями.
//
// images/image_lens — БАЙТЫ ФАЙЛОВ (png/jpg), декодирование делает libmtmd
// (stb_image): Go-стороне не нужно разбирать картинки. prompt обязан содержать
// bridge_mmproj_marker() на месте каждой картинки, в том же порядке.
//
// Возвращает InferenceResult как bridge_infer. status:
//   0                            — успех
//   BRIDGE_ERR_VISION_UNSUPPORTED — нет проектора/битая картинка/маркер не совпал
//   BRIDGE_ERR_PROMPT_TOO_LONG и др. — как в текстовом пути
// error_msg при ошибке описывает причину (image_decode_failed, image_tokenize_failed, ...).
InferenceResult bridge_infer_images(
    ModelHandle model,
    const char* prompt,
    const unsigned char* const* images,
    const size_t* image_lens,
    int n_images,
    const GenerationParams* params,
    void** out_abort_flag
);

// Инференс (синхронный)
//
// R63 (2026-09-15): параметр out_abort_flag (optional) — указатель на
// per-inference atomic int, который C-bridge создаёт на стеке внутри вызова.
// Go-side получает unsafe.Pointer(flag) и может делать atomic.StoreInt32(flag, 1)
// чтобы отменить ТОЛЬКО этот infer (не per-model — что ломало параллельные
// streaming-запросы под R60.58 per-model race).
//
// До R63 был только per-model abort flag (im->abort_requested), и любая отмена
// одной горутины сбрасывала ВСЕ активные infers для той же модели.
InferenceResult bridge_infer(
    ModelHandle model,
    const char* prompt,
    const GenerationParams* params,
    void** out_abort_flag   // R63: optional out-param. Caller passes unsafe.Pointer*; C stores &local_atomic_flag here.
);

// Стриминг инференс (через callback)
typedef int (*StreamCallback)(const char* token, int token_len, void* user_data);

// R118.16 (2026-10-14): перехват лог-строк llama.cpp для ТОЧНОЙ раскладки слоёв.
//
// llama.cpp печатает раскладку сам (`load_tensors: layer N assigned to device X`),
// но ни в один API её не отдаёт. Мост ставит свой llama/ggml лог-колбэк, режет
// поток на строки и передаёт их Go-стороне (bridge.go: goBridgeLogLine), сохраняя
// вывод в stderr через ранее установленный колбэк.
typedef void (*BridgeLogLineFn)(char* line, int len);

// bridge_install_log_capture — поставить колбэк. Идемпотентно (повторный вызов
// ничего не меняет), вызывается перед загрузкой модели.
void bridge_install_log_capture(BridgeLogLineFn fn);

// R83 (2026-09-29): abort_flag — ЗАРАНЕЕ созданный флаг (bridge_infer_abort_create).
//
// Если передан, используется он, а не стековый. Это единственный способ отменить
// генерацию ПОСРЕДИ работы: раньше адрес стекового флага возвращался через
// out_abort_flag только при входе, а Go получал его уже после возврата из
// блокирующего вызова — то есть когда генерация закончилась. AbortWatcher
// создавался в streamWithAbort ПОСЛЕ GenerateStream и не успевал ни на что
// повлиять: клиентский Cancel не останавливал модель (она считала до n_predict).
int bridge_infer_stream(
    ModelHandle model,
    const char* prompt,
    const GenerationParams* params,
    StreamCallback callback,
    void* user_data,
    void** out_abort_flag,  // R63: optional out-param (legacy). C stores the flag actually used.
    int32_t* abort_flag     // R83: optional pre-created flag; NULL → стековый (legacy).
);

// R83 (2026-09-29): создать per-inference abort flag ДО старта генерации.
// Возвращает NULL при ошибке (детали — bridge_get_last_error).
int32_t* bridge_infer_abort_create(void);

// R83: сбросить флаг в 0 (для повторной попытки той же генерации).
void bridge_infer_abort_reset(int32_t* abort_flag);

// R63: установить abort flag для конкретного infer.
// Go-side вызывает из cancel-watcher goroutine при r.Context().Done().
// Безопасно вызывать после того как infer завершился — atomic store на int32
// безопасен даже после free (не деферenced).
void bridge_set_infer_abort(int32_t* abort_flag, int32_t value);

// R63: прочитать текущее значение abort flag (для диагностики / тестов).
int32_t bridge_get_infer_abort(int32_t* abort_flag);

// Получение эмбеддингов
InferenceResult bridge_get_embeddings(
    ModelHandle model,
    const char* text
);

// R705 (2026-11-24): ОТКУДА взялась опубликованная ширина головы K/V.
//
// Зачем признак источника. Число head_dim_k уезжает в /api/models, оттуда — в
// балансер (KV/токен, «сколько окна влезет», AutoTune). Когда оно посчитано
// формулой n_embd/n_heads, это видно в API и в логе, а не выглядит измеренным.
//   GGUF      — <arch>.attention.key_length/value_length (то, что llama.cpp
//               положил в llama_hparams при загрузке) — реальная ширина модели;
//   COMPUTED  — прежняя формула n_embd/n_heads (нет ключа в файле, нестандартная
//               архитектура или старый мост);
//   UNKNOWN   — не сообщено (старый мост/бинарь).
#define BRIDGE_HEAD_DIM_SOURCE_UNKNOWN  0
#define BRIDGE_HEAD_DIM_SOURCE_GGUF     1
#define BRIDGE_HEAD_DIM_SOURCE_COMPUTED 2

// Получение метаданных модели
typedef struct {
    char* description;      // GGUF metadata (general.description)
    char* architecture;     // model architecture name
    int context_length;
    int n_layers;
    int n_heads;
    int n_head_kv;        // GQA kv heads (public API in llama.h)
    int n_embd_head_k;    // K head dim: llama_hparams.n_embd_head_k_full (R705)
    int n_embd_head_v;    // V head dim: llama_hparams.n_embd_head_v_full (R705)
    int n_embd;
    int n_vocab;
    uint64_t size_total;    // размер файла в байтах
    // R705: откуда n_embd_head_k/v (BRIDGE_HEAD_DIM_SOURCE_*). 0 у старого моста —
    // Go-сторона обязана прочитать это как «число посчитано формулой».
    int head_dim_source;
} ModelMetadata;
ModelMetadata bridge_get_model_metadata(ModelHandle model);

// R1154: MTP acceptance counters for a loaded model. active=1 only when the
// helper exists; counters are cumulative since load and are reset on reload.
typedef struct {
    int      active;
    uint64_t requests;
    uint64_t drafted;
    uint64_t accepted;
    uint64_t generated;
} BridgeMTPStats;
void bridge_get_mtp_stats(ModelHandle model, BridgeMTPStats* out);

// R1170: per-seq MTP primitives for the future BatchedScheduler MTP path.
int bridge_model_mtp_seq_begin(ModelHandle model, int seq_id,
                               const int32_t* tokens, int n_tokens);
int bridge_model_mtp_seq_process_batch(ModelHandle model,
                                       const int32_t* tokens,
                                       const int32_t* seq_ids,
                                       const int32_t* positions,
                                       int n_tokens);
int bridge_model_mtp_seq_draft(ModelHandle model, int seq_id, int pos0,
                               int32_t id_last, int n_max,
                               int32_t* out_tokens, int out_cap);
int bridge_model_mtp_seq_accept(ModelHandle model, int seq_id, int n_accepted);
int bridge_model_mtp_seq_reset(ModelHandle model, int seq_id);
void bridge_model_mtp_seq_generated(ModelHandle model, int n_generated);
int bridge_model_mtp_seq_ckpt_save(ModelHandle model, int seq_id, int64_t n_tokens);
int bridge_model_mtp_seq_ckpt_restore_tgt(ModelHandle model, int seq_id);
int bridge_model_mtp_seq_ckpt_restore_dft(ModelHandle model, int seq_id);

// Освобождение результата инференса
void bridge_free_inference_result(InferenceResult* result);

// Освобождение метаданных
void bridge_free_model_metadata(ModelMetadata* metadata);

// Освобождение строки (для error_msg и т.д.)
void bridge_free_string(char* str);

// ============================================================
// Round 31 #6 (2026-08-09): Abort API
// ============================================================

// bridge_request_abort — пометить текущий/следующий infer для данной модели
// как aborted. Проверяется между llama_decode батчами в bridge_infer /
// bridge_infer_stream / bridge_batched_decode. Модель остаётся загруженной
// и пригодна для повторного использования. Thread-safe (atomic_store).
// Возвращает 0 при успехе, -1 если model == NULL.
int bridge_request_abort(ModelHandle model);

// bridge_request_abort_all — DECISION Q1: no-op в C (см. plans/cppworker-abort-api/PLAN.md §2.8).
// cppworker shutdown итерирует свой Go-side registry моделей (Backend.models)
// и вызывает bridge_request_abort на каждую. C-функция оставлена для API
// completeness.
void bridge_request_abort_all(void);

// bridge_is_aborted — диагностика (для тестов и логов).
// Возвращает true если был подан abort request, false иначе.
bool bridge_is_aborted(ModelHandle model);

// ============================================================
// R60.57 (2026-09-13): Load-cancel API
// ============================================================
//
// Зеркало inference abort API для фазы model load. bridge_request_load_abort
// устанавливает atomic flag в InternalModel; bridge_load_model проверяет его
// в 3 checkpoints (после llama_model_load_from_file, после llama_init_from_model,
// после population InternalModel) и освобождает partial state + возвращает
// NULL с informative error_msg.
//
// При срабатывании Go-binding маппит NULL → error с errors.Is(err, ErrAborted).
//
// Контракт (mirror bridge_request_abort):
//   - Thread-safe (atomic_store, relaxed memory ordering)
//   - Idempotent
//   - Из любой горутины (включая cgo thread от Go watcher goroutine)
//   - Возвращает 0 при успехе, -1 если model == NULL
//
// Phase 3-4 (Go-side integration, см. plans/cppworker-cancellable-load/PLAN.md):
// backend.LoadModelWithOpts принимает context.Context, spawn watcher goroutine
// которая вызывает bridge.RequestLoadAbort(model) на ctx.Done().

// bridge_request_load_abort — пометить in-progress model load как aborted.
// Проверяется C-bridge в checkpoints внутри bridge_load_model. При abort
// load освобождает partial state (model/context) и возвращает NULL.
// Thread-safe. Idempotent. Возвращает 0 при успехе, -1 если model == NULL.
int bridge_request_load_abort(ModelHandle model);

// bridge_request_load_abort_all — DECISION Q1: no-op в C (mirror
// bridge_request_abort_all). cppworker shutdown итерирует свой Go-side
// registry моделей (Backend.models) и вызывает bridge_request_load_abort
// на каждую in-progress загрузку. C-функция оставлена для API completeness.
void bridge_request_load_abort_all(void);

// bridge_is_load_aborted — диагностика (для тестов и логов).
// Возвращает true если для данной модели был подан load abort request.
// После успешного завершения load флаг остаётся в InternalModel (не
// сбрасывается автоматически — load уже completed, проверки не релевантны).
bool bridge_is_load_aborted(ModelHandle model);

// bridge_get_load_progress — R215 (2026-10-21): прогресс чтения весов, 0..100.
//
// Заполняется progress-callback llama.cpp (bridge_load_progress_cb) и потому
// обновляется ВО ВРЕМЯ загрузки, а не после неё: этим пользуются /api/models и
// /api/models/load/progress, чтобы оператор видел, сколько осталось, и мог
// отменить загрузку осмысленно. Возвращает -1 для NULL handle и 100 после
// успешной загрузки.
int bridge_get_load_progress(ModelHandle model);

// bridge_load_progress_by_path — тот же прогресс, но по ПУТИ модели (-1 = этот
// путь сейчас не загружается). Нужен потому, что Go-сторона читает прогресс из
// другой горутины: на пути ошибки InternalModel освобождается, и разыменование
// handle было бы use-after-free.
int bridge_load_progress_by_path(const char * path);

// bridge_clear_load_progress — снять запись реестра после завершения загрузки.
void bridge_clear_load_progress(const char * path);

// Получение последней ошибки (legacy: только текст, не различает причины)
const char* bridge_last_error(void);

// ============================================================
// Коды ошибок (структурированный error-info API)
// ============================================================
// Возвращаются из bridge_infer / bridge_infer_stream и параллельно
// доступны через bridge_get_last_error_info().
#define BRIDGE_OK                       0
#define BRIDGE_ERR_GENERIC              1  // неструктурированная ошибка (см. last_error)
#define BRIDGE_ERR_N_CTX_NEEDS_RELOAD   2  // n_ctx_override > текущего n_ctx модели; возможен auto-reload бэкенда с большим n_ctx
#define BRIDGE_ERR_PROMPT_TOO_LONG      3  // prompt_tokens + n_predict > n_ctx, и n_ctx_override не помогает (hard error)
#define BRIDGE_ERR_GPU_OOM              4  // нехватка VRAM при попытке аллокации слоёв модели
#define BRIDGE_ERR_BAD_REQUEST          5  // некорректные параметры (например, n_ctx <= 0 в override)
// R248/B3 (2026-10-27): запрос с изображениями, а модель/проектор их не
// обрабатывает (mmproj не загружен, битая картинка, маркер не совпал и т.п.).
// Текст причины — в result.error_msg / bridge_get_last_error(); отдельный код,
// чтобы cppworker отдавал 415/400, а не общий 500.
// ВАЖНО: 6 занят на Go-стороне (ErrCodeInsufficientResources, cppworker),
// поэтому vision-код = 7.
#define BRIDGE_ERR_VISION_UNSUPPORTED   7
// Round 31 #6 (2026-08-09): soft cancel от Go-стороны (ctx.Done, user Stop,
// RequestAbort от balancer). ОТРИЦАТЕЛЬНОЕ значение специально — чтобы легко
// отличить от positive int (token count) и от других BRIDGE_ERR_* (1..5).
// Используется для type switch и metrics: cancelled_count telemetry в
// cppworker / balancer.
#define BRIDGE_ERR_ABORTED              (-100)

// Структурированное описание последней ошибки. Заполняется C-кодом
// при любом не-OK-возврате из bridge_infer / bridge_infer_stream.
// Числовые поля (current_n_ctx, required_n_ctx, actual_tokens, n_predict,
// n_ctx_override, max_vram_n_ctx) заполняются для кодов 2 и 3; для
// остальных кодов они равны 0, а message содержит человекочитаемое описание.
typedef struct {
    int  code;                  // один из BRIDGE_ERR_* (см. выше)
    int  current_n_ctx;         // фактический n_ctx загруженной модели
    int  required_n_ctx;        // минимальный n_ctx, который нужен для запроса
    int  actual_tokens;         // размер prompt в токенах
    int  n_predict;             // запрошенное число генерируемых токенов
    int  n_ctx_override;        // значение n_ctx_override из params (0 если не задан)
    int  max_vram_n_ctx;        // оценочный максимум n_ctx для текущей VRAM (0 если неизвестно)
    // R593 (2026-11-19): тот же потолок, но ПОСЛЕ вычета резерва под compute-buffer
    // (CPPWORKER_VRAM_OVERHEAD_MB). Решение по окну принимается по полю выше —
    // это справочное число («тень»), чтобы оператор видел, почему декод упёрся в
    // память: на 27B/A10 окно 201216 при безрезервном потолке 251254 съело всю
    // карту (свободно 414 MB из 22 502) и декод упал с `code 1`.
    int  max_vram_n_ctx_reserved;
    int  max_vram_n_ctx_reserve_mb; // сколько MB резерва было вычтено
    char message[768];          // человекочитаемое описание ошибки
} BridgeErrorInfo;

// Возвращает указатель на статический потокобезопасный BridgeErrorInfo.
// Память не аллоцируется, копировать не нужно. Действительно до следующего
// вызова bridge_infer / bridge_infer_stream / bridge_load_model.
const BridgeErrorInfo* bridge_get_last_error_info(void);

// Версия llama.cpp
const char* bridge_version(void);

// ============================================================
// ============================================================
// Tokenization utilities
// ============================================================

// bridge_count_tokens
// Токенизирует строку с помощью загруженной модели и возвращает число токенов.
// Если токенизация не удалась — возвращает -1.
int32_t bridge_count_tokens(
    ModelHandle model,
    const char* text
);

// bridge_tokenize
// Round 15.1: токенизирует строку в int32 массив. Нужно для batched
// parallel path (BatchedScheduler.RegisterSession принимает []int32
// промпт — caller должен сначала токенизировать).
//
// Параметры:
//   model     — загруженная модель
//   text      — UTF-8 строка
//   out_buf   — caller-allocated буфер int32 (out_buf_size элементов)
//   out_buf_size — размер out_buf в int32 элементах
//
// Возвращает:
//   >= 0  — число токенов, записанных в out_buf (= bridge_count_tokens())
//           Caller может использовать возвращённое значение для проверки
//           переполнения: если == out_buf_size, нужно retry с большим буфером.
//   -1    — bridge internal error (last_error установлен)
//   -2    — invalid args
//
// Семантика: add_special=true, parse_special=true (как в bridge_infer).
// BOS токен НЕ добавляется автоматически (add_special=true для chat template
// не добавляет BOS; BOS обычно добавляется в chat template строку).
int32_t bridge_tokenize(
    ModelHandle model,
    const char* text,
    int32_t* out_buf,
    int32_t out_buf_size
);

// bridge_token_to_piece
// Round 15.1: конвертирует один токен (int32) в текстовый фрагмент (UTF-8
// bytes) через llama_token_to_piece(). Нужно для batched_infer_stream
// (BatchedScheduler отдаёт int32 токены; Go-код на стороне Backend должен
// конвертировать каждый в текст для SSE-стрима клиенту).
//
// Параметры:
//   model     — загруженная модель (ModelHandle из bridge_load_model)
//   token     — int32 token ID
//   out_buf   — caller-allocated буфер для UTF-8 байт
//   buf_size  — размер out_buf в байтах
//
// Возвращает:
//   >= 0  — число байт, записанных в out_buf (НЕ включая '\0'; null-terminated
//           для удобства caller'а, если хватает места)
//   -1    — bridge internal error (last_error установлен)
//   -2    — invalid args (model==NULL, out_buf==NULL, buf_size<=0)
//
// Специальный флаг lstrip=0 (default) — сохраняет ведущий space для
// первого токена в "свежем" слове, что соответствует поведению
// bridge_infer_stream. Если нужно aggressive lstrip — caller может сам
// пропустить первый пробел.
//
// R867-fix (2026-12-18): special tokens декодируются как текст — иначе
// batched-путь терял <think>/</think>/<tool_call>. EOG возвращает 0 и пустую
// строку (legacy bridge_infer_stream тоже останавливается до EOG).
int32_t bridge_token_to_piece(
    ModelHandle model,
    int32_t token,
    char* out_buf,
    int32_t buf_size
);

// R1126: enumerate control/user-defined/unknown/EOG token texts of the loaded
// vocab. The worker uses this data-driven set (minus tokens referenced by the
// active chat template) to drop reserved special tokens that must not reach
// content/reasoning/tool parsing. This avoids hardcoded token families.
//
// bridge_get_special_token_count returns the number of token texts (>=0) or
// -1 (model/vocab unavailable). bridge_get_special_token_text writes the
// ordinal-th text and returns its full byte length; if the caller buffer is
// too small it returns the required length without writing a partial token.
int32_t bridge_get_special_token_count(void* model);
int32_t bridge_get_special_token_text(
    void* model,
    int32_t ordinal,
    char* out_buf,
    int32_t out_buf_size
);

// ============================================================
// Chat template — применяет tokenizer.chat_template из GGUF
// ============================================================

// bridge_apply_chat_template
// Достаёт tokenizer.chat_template из метаданных GGUF и применяет
// его к переданным сообщениям через llama_chat_apply_template().
//   system               — системный промпт (или NULL)
//   roles                — роли сообщений в порядке диалога (R246)
//   contents             — содержимое тех же сообщений
//   n_messages           — количество сообщений
//   add_ass              — добавить ли токены начала assistant turn в конец
//   out_buf              — выходной буфер (заполняется null-terminated строкой)
//   out_buf_size         — размер выходного буфера
// Возвращает количество записанных байт (без \0), или -1 при ошибке,
// -2 если template в GGUF отсутствует.
int32_t bridge_apply_chat_template(
    ModelHandle model,
    const char* system,
    const char** roles,
    const char** contents,
    int32_t n_messages,
    bool add_ass,
    char* out_buf,
    int32_t out_buf_size
);

// bridge_get_chat_template
// Возвращает raw chat template (tokenizer.chat_template или chat_template) из GGUF.
// out_buf заполняется null-terminated строкой, возвращает длину или -1.
int32_t bridge_get_chat_template(
    ModelHandle model,
    char* out_buf,
    int32_t out_buf_size
);

// ============================================================
// Round 14a (2026-07-28): native enable_thinking via common::chat
// ============================================================
//
// C-обёртка над common_chat_templates_apply (c/llama.cpp/common/chat.h:230),
// которая добавляет native enable_thinking параметр (отсутствует в
// low-level llama_chat_apply_template API, см. llama.h:1162).
//
// Round 11 (v0.4.9) использовал soft prompt injection для instruction-tuned
// моделей типа gemma-4-it. Round 14a добавляет NATIVE путь для моделей,
// которые в своём chat template поддерживают enable_thinking Jinja variable
// (Qwen3-thinking, DeepSeek-R1, GLM-Z1 и др.).
//
// C-структура для одного сообщения. Caller владеет массивом.
//
// R246: одной пары role+content НЕ хватает для tool-истории. Шаблон gemma-4
// рисует вызовы инструментов ТОЛЬКО из структурных полей
// (message.get('tool_calls')), а сообщения role="tool" пропускает в основном
// цикле и подставляет их лишь из tool_calls предыдущего model-сообщения.
// На паре role+content вызов уезжал JSON-текстом в content, а результат
// инструмента терялся целиком: модель его не видела и просила "подождать".
//
// tool_call_id / tool_calls_json относятся только к tool-истории и могут быть
// NULL. tool_calls_json - JSON-массив формы OpenAI:
//   [{"id":"call_1","function":{"name":"read","arguments":"{\"file_path\":\"x\"}"}}]
struct CBridgeChatMessage {
    const char* role;
    const char* content;
    const char* tool_call_id;
    const char* tool_calls_json;
};
// CGo требует typedef для прямого доступа как `C.CBridgeChatMessage` в Go.
// Без typedef пришлось бы использовать `C.struct_CBridgeChatMessage` (verbose).
typedef struct CBridgeChatMessage CBridgeChatMessage;

// bridge_chat_templates_apply_with_thinking — C-обёртка над native API.
//
// Параметры:
//   model                    — загруженная модель (ModelHandle из bridge_load_model)
//   messages                 — массив {role, content} пар
//   n_messages               — количество сообщений
//   enable_thinking          — true = native thinking mode
//   add_generation_prompt    — true = добавить assistant turn tokens в конец
//   out_buf                  — выходной буфер (null-terminated)
//   out_buf_size             — размер выходного буфера
//   out_supports_thinking    — [OUT] true если template поддерживает thinking
//
// Возвращает:
//   >= 0  количество записанных байт (без \0)
//   -1    invalid args (model/messages/out_buf NULL, n_messages <= 0)
//   -2    (legacy: template not found, but common_chat_templates_init returns -3 now)
//   -3    common_chat_templates_init failed (no template in GGUF, invalid override)
//   -4    output buffer too small (caller может retry с большим out_buf)
int32_t bridge_chat_templates_apply_with_thinking(
    void* model,
    const struct CBridgeChatMessage* messages,
    int32_t n_messages,
    bool enable_thinking,
    bool add_generation_prompt,
    char* out_buf,
    int32_t out_buf_size,
    bool* out_supports_thinking
);

// bridge_chat_templates_apply_with_tools — R434 (2026-11-05): рендер шаблона
// ВМЕСТЕ с инструментами запроса.
//
// ЗАЧЕМ. Раньше tools[] никогда не попадали в common_chat_templates_apply
// (inputs.tools оставался пустым), поэтому модель не видела нативную секцию
// инструментов своего шаблона, и формат вызова задавала наша текстовая
// преамбула. Живой дефект: gemma-4 копировала придуманный формат и теряла
// name/arguments → Cline закрывал ход как «COMPLETED» без созданного файла.
//
// Параметры — те же, что у bridge_chat_templates_apply_with_thinking, плюс:
//   tools_json          — OpenAI-массив tools[]; NULL или "" = без инструментов
//   out_tools_rendered  — [OUT] true, если шаблон нарисовал секцию инструментов
//                         (определяется сравнением рендеров с tools и без).
//                         false → вызывающий обязан включить текстовую
//                         преамбулу как fallback.
//   out_format          — [OUT] common_chat_format (0 = CONTENT_ONLY): каким
//                         парсером llama.cpp видит вызовы этой модели.
//
// Возвращает те же коды, что ..._with_thinking: >=0 длина prompt, -1 неверные
// аргументы, -3 init шаблона, -4 буфер мал.
int32_t bridge_chat_templates_apply_with_tools(
    void* model,
    const char* tools_json,
    const struct CBridgeChatMessage* messages,
    int32_t n_messages,
    bool enable_thinking,
    bool add_generation_prompt,
    char* out_buf,
    int32_t out_buf_size,
    bool* out_supports_thinking,
    bool* out_tools_rendered,
    int32_t* out_format
);

// ============================================================
// Round 15.1 (2026-07-29): true batched parallel inference
// ============================================================
//
// Round 13 (v0.4.11) добавил per-seq_id support в llama_batch, но actual
// parallel inference всё равно сериализовался через inst.mu на Go-стороне
// (один forward pass за раз → batch содержит токены одной sequence).
//
// Round 15.1 (по дизайн-доку docs/plans/round-15-batched-parallel.md):
// 1. C-bridge `build_batched_batch` (этот шаг) — собирает ОДИН llama_batch
//    из N sequences (каждая со своим tokens, n_tokens, seq_id, start_pos).
//    Все sequences обрабатываются в ОДНОМ llama_decode call → real parallel.
// 2. Go BatchedScheduler (шаг 3.2) — собирает токены от N горутин,
//    флашит в один batch при заполнении/таймауте.
// 3. WebUI toggle + cppworker integration (шаг 3.3) — opt-in через config.
//
// Шаг 3.1 (C-bridge only) не меняет behavior существующих вызовов
// bridge_infer / bridge_infer_stream — это НОВЫЙ API для batched path.
// Round 13 multi-slot (inst.mu + per-seq_id) остаётся default, opt-in
// через `EnableBatchedParallel` в cppworker-defaults.json.

// CBridgeBatchedSeq — описание одной sequence для batched parallel inference.
// Caller владеет массивом tokens (НЕ копируется — только borrows).
// Аналогично build_batch_with_seq, но для N sequences в одном batch.
//
// ПРИМЕЧАНИЕ: используем plain int32_t вместо llama_token/llama_seq_id/llama_pos
// чтобы bridge.h не зависел от llama.h. В llama.h:
//   llama_token  == int32_t
//   llama_seq_id == int32_t
//   llama_pos    == int32_t
// C-bridge (bridge.c) делает cast int32_t → llama_token/seq_id/pos внутри.
struct CBridgeBatchedSeq {
    const int32_t* tokens;   // массив llama_token (входной, не копируется)
    int32_t n_tokens;         // число токенов в этой sequence (>= 0)
    int32_t seq_id;           // llama_seq_id — уникальный для этой sequence
    int32_t start_pos;        // llama_pos — начальная позиция (для prompt = 0)
};
// CGo требует typedef для доступа как C.CBridgeBatchedSeq в Go.
typedef struct CBridgeBatchedSeq CBridgeBatchedSeq;

// build_batched_batch — создаёт ОДИН llama_batch для N sequences.
//
// R909 (2026-12-17): legacy-хелпер, оставлен для C-тестов
// (c/bridge/tests/test_batched_batch.c) и внешних C-потребителей. Штатный
// bridge_batched_decode больше его не вызывает: там используется официальный
// llama_batch_ext + llama_process из текущего llama.cpp. Новый код должен
// идти через llama_batch_ext, а не через этот deprecated llama_batch.
//
// Каждый токен получает seq_id своей sequence (для KV-cache routing).
// В каждой sequence последний токен получает logits=1 (для sampling
// в следующей итерации), промежуточные — logits=0.
//
// Параметры:
//   sequences   — массив структур CBridgeBatchedSeq (входной, не копируется)
//   n_sequences — число sequences (>= 0; 0 = no-op batch)
//
// Возвращаемый batch должен быть освобождён через llama_batch_free().
//
// Контракт (n_sequences > 0, все sequences[i].n_tokens > 0):
//   - batch.n_tokens == sum(sequences[i].n_tokens)
//   - batch.token[offset + j] == sequences[i].tokens[j] для j ∈ [0, sequences[i].n_tokens)
//   - batch.seq_id[offset + j][0] == sequences[i].seq_id
//   - batch.pos[offset + j] == sequences[i].start_pos + j
//   - batch.logits[offset + sequences[i].n_tokens - 1] == 1
//   - batch.logits[другие] == 0
//
// Ограничения:
//   - Все sequences должны иметь разные seq_id (caller отвечает).
//   - n_sequences * n_seq_max не должно превышать n_seq_max контекста.
//
// Это аналог llama-cli's examples/parallel/parallel.cpp:254-490
// (common_batch_add с явным seq_id для каждого токена).
struct llama_batch build_batched_batch(
    const struct CBridgeBatchedSeq* sequences, int32_t n_sequences
);

// bridge_batched_decode — Round 15.1: один decode-call для N sequences.
// Round 15.2 (2026-07-30): теперь поддерживает multi-token sequences для
// batched prefill (все prompt токены за один call вместо N).
//
// R909 (2026-12-17): использует официальный C API llama_batch_ext +
// llama_process (LLAMA_PROCESS_TYPE_DECODE). Caller (Go BatchedScheduler)
// обязан присылать чанк суммарно не больше n_batch: llama.cpp НЕ умеет сам
// дробить входной batch по n_batch, внутри llama_context::decode стоит
// GGML_ASSERT(n_tokens_all <= cparams.n_batch). Готовый к нарезке C++
// common_batch::get_sub_batch умеет только резать один caller-owned batch;
// межсессионное планирование (generation-first, кому сколько prompt-токенов)
// остаётся задачей Go-планировщика.
//
// После успешного llama_process, logits для ПОСЛЕДНЕГО токена каждой sequence
// (тот где выставляется output_logits) копируются в logits_out.
// Caller (Go BatchedScheduler) делает per-seq sampling используя свой Sampler
// на своих logits (sampler state — per-session, не общий).
//
// Locking: lock-семантика полностью на стороне вызывающего (Go BatchedScheduler
// держит instance.mu на время вызова — как Round 8 сделал для bridge_infer).
// Здесь НЕ берём никаких блокировок.
//
// Параметры:
//   model          — загруженная модель (ModelHandle из bridge_load_model)
//   sequences      — массив CBridgeBatchedSeq (не копируется).
//                    n_tokens:
//                      0  — empty sequence, skip (нет logits для неё)
//                      1  — single-step generation (1 token в batch, logits=1)
//                      N>1— multi-token prefill (N tokens, последний = logits=1)
//                    Logits копируются в logits_out[seq_idx * n_vocab : ...] для
//                    КАЖДОЙ sequence с n_tokens >= 1 (i_batch = sum(prev) + n - 1).
//   n_sequences    — число sequences (>= 1; 0 — no-op, не вызывайте)
//   n_vocab        — vocab size (для индексации logits_out)
//   logits_out     — [OUT] caller-allocated буфер размера n_sequences * n_vocab.
//                    После успеха: logits_out[seq_idx * n_vocab + token_id] = logit.
//
// Возвращает:
//   0  — успех, logits_out заполнен
//   -1 — bridge internal error (last_error установлен)
//   -2 — invalid args (sequences==NULL или n_sequences<=0 или logits_out==NULL
//        или n_vocab<=0 или sequences[i].n_tokens < 0)
//
// Сложность: O(n_sequences * n_vocab) на копирование logits — это доминирующий
// overhead относительно одного decode-call. Для n_vocab=150K и 4 sequences
// это ~600K float = 2.4 MB memcpy — negligible vs GPU compute time.
int bridge_batched_decode(
    void* model,
    const struct CBridgeBatchedSeq* sequences,
    int32_t n_sequences,
    int32_t n_vocab,
    float* logits_out
);

// R1169: verify-oriented variant. Produces one logits row for every batch
// token, in batch order (sequence order, then token order). Caller allocates
// sum(n_tokens) * n_vocab floats. Needed by BatchedScheduler MTP to inspect
// multiple draft positions in one decode.
int bridge_batched_decode_all(
    void* model,
    const struct CBridgeBatchedSeq* sequences,
    int32_t n_sequences,
    int32_t n_vocab,
    float* logits_out
);

// bridge_clear_sequence — очистить KV-регион одной sequence (slot) перед
// повторным использованием seq_id в batched-режиме. В отличие от
// reset_inference_state, seq_id=0 здесь НЕ означает «очистить весь кэш»:
// batched-слоты нумеруются с нуля, и seq_id=0 — обычная последовательность.
// Возвращает 0 при успехе, -1 при ошибке (last_error установлен).
int bridge_clear_sequence(void* model, int32_t seq_id);

// bridge_get_n_vocab — возвращает vocab size модели. Нужен для аллокации
// logits_out в bridge_batched_decode (size = n_sequences * n_vocab).
// Возвращает -1 при ошибке.
int32_t bridge_get_n_vocab(void* model);

// bridge_get_context_sizes — R83-fix (2026-09-30): реальные размеры контекста
// у llama.cpp: *out_n_ctx — суммарное окно, *out_n_ctx_seq — окно ОДНОГО слота
// (то, что реально получит один клиент при parallel > 1).
//
// Нужны потому, что llama.cpp выравнивает n_ctx (n_ctx_seq = PAD(n_ctx /
// n_seq_max, 256), затем n_ctx = n_ctx_seq * n_seq_max), и без этого геттера
// cppworker/балансер работали с «запрошенным» значением, отличающимся от
// фактического: на стенде 31974 (запрошено) против 32256 (реально), из-за чего
// балансер отправлял n_ctx_override=32768 и получал code=2 → 413 клиенту.
// Возвращает 0 при успехе, -1 при ошибке.
int32_t bridge_get_context_sizes(void* model, int32_t* out_n_ctx, int32_t* out_n_ctx_seq);

// bridge_prefix_reuse_status — R839 (2026-12-03): умеет ли модель переиспользовать
// префикс-KV между запросами.
//
// ЗАЧЕМ. На гибридной памяти (qwen35: attention + recurrent) частичный откат KV
// невозможен за пределами снапшотов последнего ubatch, поэтому каждый ход заново
// префиллит всю историю. Воркер по этому признаку решает, КОМПАКТИТЬ ли историю
// (CPPWORKER_HISTORY_COMPACT=auto): сжатие тел файлов помогает только там, где
// переиспользования нет, и вредит там, где оно есть (меняет старую часть
// промпта → пересчёт префикса с места изменения).
//
// Возвращает: 1 — эффективное переиспользование уже удавалось (частичный
//                 откат ИЛИ полный снимок состояния),
//             0 — откат уже НЕ удавался (гибрид/recurrent),
//            -1 — наблюдений ещё нет (модель только загружена).
int32_t bridge_prefix_reuse_status(void* model);

// BridgePrefixStateStats — R860 (2026-12-05): счётчики полного снимка
// состояния последовательности (Qwen4/Qwen3.8 и другие гибридные модели).
//
// Зачем отдельно от логов: без чисел нельзя отличить «снимок не сохранился»,
// «снимок не подошёл по префиксу» и «восстановление упало». Первые два — это
// ожидаемые misses, третье — дефект, который обязан быть виден на /metrics.
typedef struct BridgePrefixStateStats {
    uint64_t enabled;          // 1 = механизм включён
    uint64_t saves;            // успешных сохранений
    uint64_t save_skips;       // пропусков (auto-режим/лимит/нечего сохранять)
    uint64_t save_errors;      // ошибок llama_state_seq_get_*
    uint64_t bytes;            // размер последнего сохранённого снимка
    uint64_t restores;         // попыток восстановления
    uint64_t restore_hits;     // восстановление удалось
    uint64_t restore_misses;   // снимка нет / префикс не совпал
    uint64_t restore_errors;   // llama_state_seq_set_* вернул ошибку
    uint64_t reused_tokens;    // суммарно токенов, не пошедших в префилл
    uint64_t save_ms;          // суммарное время сохранения
    uint64_t restore_ms;       // суммарное время восстановления
} BridgePrefixStateStats;

// bridge_prefix_state_stats — снимок счётчиков. NULL допустим.
void bridge_prefix_state_stats(BridgePrefixStateStats* out);

// Round 39 (2026-08-18): embeddings mode constants for bridge_set_embeddings_mode.
//   BRIDGE_MODE_CHAT      = 0 — chat path (cparams.embeddings=false)
//   BRIDGE_MODE_EMBEDDING = 1 — embedding path (cparams.embeddings=true)
#define BRIDGE_MODE_CHAT      0
#define BRIDGE_MODE_EMBEDDING 1

// bridge_set_embeddings_mode — Round 39: dynamic embeddings mode toggle.
//
// Used by C-bridge chat and embedding paths to flip cparams.embeddings
// per-request, eliminating the "embeddings required but some input tokens
// were not marked as outputs -> overriding" warning that fires per
// llama_decode() when cparams.embeddings=true and chat batch has logits=1
// only on last token.
//
// Cost: O(1) — just flips ctx->cparams.embeddings bool (verified in
// c/llama.cpp/src/llama-context.cpp:1153-1160, "set_embeddings" body is
// "cparams.embeddings = value;"). No memory ops, no KV cache impact,
// safe per-request under model mutex (which the C-bridge already holds
// during Infer/Embeddings calls).
//
// Parameters:
//   model — loaded ModelHandle
//   mode  — BRIDGE_MODE_CHAT (0) or BRIDGE_MODE_EMBEDDING (1)
//
// Returns 0 on success, -1 if handle is NULL or context is NULL.
int bridge_set_embeddings_mode(ModelHandle model, int mode);

// bridge_sample_token — Round 15.2 (2026-07-30): temperature sampling.
//
// Простой single-token sampler для batched path (используется после
// bridge_batched_decode чтобы сэмплировать из logits последнего токена).
// Реализует:
//   - greedy argmax при temperature <= 0 (default behavior для chain-of-thought)
//   - temperature scaling + softmax + multinomial sampling при temperature > 0
//
// НЕ поддерживает (Round 15.3+ TODO):
//   - top_p (nucleus sampling)
//   - top_k
//   - min_p / typical_p / tfs_z
//   - repetition_penalty (требует per-session state, см. BatchedScheduler)
//   - grammar-based sampling
//
// Эти features в Round 15.2 не критичны — пользователь может использовать
// greedy (temperature=0) или базовое temperature scaling. Round 15.3+ заменит
// на полный llama.cpp common_sampler с per-session state.
//
// Параметры:
//   logits       — массив float размера n_vocab (raw logits из bridge_batched_decode)
//   n_vocab      — размер logits
//   temperature  — sampling temperature. 0 или отрицательная = greedy argmax.
//                  1.0 = native distribution. > 1.0 = более flat. < 1.0 = более sharp.
//   seed         — RNG seed для reproducibility. 0 = use time-based seed.
//
// Возвращает:
//   >= 0 — sampled token id
//   -1   — bridge internal error (invalid args)
int32_t bridge_sample_token(
    const float* logits,
    int32_t n_vocab,
    float temperature,
    uint32_t seed
);

// bridge_token_is_eog — Round 15.2 (2026-07-30): correct EOG detection.
//
// Заменяет heuristic isEOGToken(t) := t==1 || t==2 (Round 15.1) на
// llama_vocab_is_eog (правильная проверка EOS/EOT/etc для текущей модели).
// Round 15.1 heuristic работал для Qwen3/Llama где EOG tokens = 1 или 2,
// но не для моделей с другим vocab (gemma-4, mistral, и т.п.).
//
// Параметры:
//   model  — загруженная модель (ModelHandle)
//   token  — int32 token id
//
// Возвращает:
//   1  — token is EOG (should stop generation)
//   0  — token is NOT EOG
//   -1 — bridge internal error (model==NULL)
int32_t bridge_token_is_eog(ModelHandle model, int32_t token);

// ============================================================
// R867 (2026-12-09): структурный разбор ответа llama.cpp.
// ============================================================
//
// ЗАЧЕМ. Воркер больше не ищет текстовые маркеры размышлений: chat-шаблон
// модели через auto-parser (common/chat-auto-parser) строит PEG-парсер ответа,
// а common_chat_session отдаёт content, reasoning_content и tool_calls как
// поля. Удержание вывода и contentSealed в воркере после этого не нужны.
//
// bridge_chat_parse_session_create — открыть сессию разбора.
//   model, tools_json, messages, n_messages,
//   enable_thinking, add_generation_prompt — те же входы, что у рендера prompt;
//   out_format — [OUT] common_chat_format (0 = CONTENT_ONLY).
// Возвращает opaque handle или NULL (нет шаблона/неверные аргументы).
void* bridge_chat_parse_session_create(
    void* model,
    const char* tools_json,
    const struct CBridgeChatMessage* messages,
    int32_t n_messages,
    bool enable_thinking,
    bool add_generation_prompt,
    int32_t* out_format
);

// bridge_chat_parse_session_info — метаданные для воркера/сэмплера:
// generation_prompt (префикс шаблона), grammar (GBNF вызовов), thinking_start,
// thinking_ends_json (JSON-массив закрывающих маркеров), has_template,
// supports_tool_calls (шаблон описывает структурные вызовы), reasoning_modeled
// (шаблон описывает блок размышлений - иначе auto-parser не извлекает
// reasoning_content, и воркер обязан идти прежним текстовым путём).
// Любой буфер может быть NULL. Возвращает длину последнего записанного поля
// или -4 (буфер мал), -1 (нет сессии).
int32_t bridge_chat_parse_session_info(
    void* handle,
    char* out_generation_prompt,
    int32_t gp_size,
    char* out_grammar,
    int32_t grammar_size,
    char* out_thinking_start,
    int32_t ts_size,
    char* out_thinking_ends_json,
    int32_t te_size,
    bool* out_has_template,
    bool* out_supports_tool_calls,
    bool* out_reasoning_modeled
);

// bridge_chat_parse_session_feed — скормить кусок текста.
// is_final=true — конец хода (finish). out_json — см. chat_parse.cpp:
// {content, reasoning_content, content_delta, reasoning_content_delta,
//  tool_calls[], tool_call_delta, done}.
// Возвращает длину JSON, -1 неверные аргументы, -4 буфер мал, -5 сессия закрыта.
int32_t bridge_chat_parse_session_feed(
    void* handle,
    const char* chunk,
    int32_t chunk_len,
    bool is_final,
    char* out_json,
    int32_t out_size
);

// bridge_chat_parse_session_free — освободить сессию.
void bridge_chat_parse_session_free(void* handle);

#ifdef __cplusplus
}
#endif

#endif // OLLAMALEGION_BRIDGE_H

