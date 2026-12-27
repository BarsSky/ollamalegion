//go:build !llama_stub

// ============================================================
// bridge.c — C-обёртка над llama.cpp для Go-вызова (CGo)
// Версия: 0.2.0 — реальный инференс через llama.cpp
// ============================================================

// При сборке с тегом llama_stub (флаг -DGO_BRIDGE_LLAMA_STUB,
// который выставляется cgo-директивой в c/bridge/bridge_stub.go) весь
// c-код в этом файле вырезается. Это позволяет собирать cppworker (и
// любой пакет, импортирующий ollama-loadbalancer/c/bridge) как stub
// без реального llama.cpp и без CGO-блокера "C source files not
// allowed when not using cgo or SWIG". Символы для Go предоставляет
// c/bridge/bridge_stub.go (с тегом //go:build llama_stub).
#ifndef GO_BRIDGE_LLAMA_STUB

#include "bridge.h"
#include "bridge_internal.h"
// R248/B2: extern "C" граница к libmtmd (mmproj passthrough).
#include "csrc/vision_mtmd.h"
#include "csrc/model_hparams.h" // R705: реальная ширина головы K/V из llama_hparams
#include "head_dim.h"           // R705: решение «GGUF или формула» (чистая логика)
#include "prefix_cache.h" // R493: кэш префилла (см. prefix_cache.h)
#include "window_fit.h"   // R493: окно СЛОТА и текст отказа декода (см. window_fit.h)
#include "kv_budget.h"    // R590: KV на токен и потолок n_ctx по VRAM (см. kv_budget.h)
#include "reasoning_budget.h" // R784: бюджет размышлений с принудительным закрытием блока
#include "mtp_helper.h" // R1142: draft/MTP context + common_speculative
#include "llama.h"
#include "kv_budget_ggml.h" // R590: адаптер GGML_TYPE_* → kv_budget_type (нужен llama.h)
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <math.h>
#include <stdatomic.h>  // Round 31 #6 (2026-08-09): atomic_int abort_requested
#include <time.h>  // для time() — time-based RNG seed (для seed=0)
// R218: сокеты нужны для быстрой TCP-проверки узлов раскладки до llama.cpp
// (там connect блокирующий, а неудачное подключение раньше GGML_ABORT'ило процесс).
#ifdef _WIN32
#  include <winsock2.h>
#  include <ws2tcpip.h>
#else
#  include <sys/socket.h>
#  include <sys/select.h>
#  include <netinet/in.h>
#  include <netdb.h>
#  include <unistd.h>
#  include <fcntl.h>
#  include <errno.h>
#endif

// Отключаем буферизацию stdout для Docker-логов — все printf выводятся немедленно.
// Без этого [bridge] сообщения могут не появляться в `docker compose logs`
// из-за line-buffering в контейнере.
__attribute__((constructor)) static void disable_stdout_buffering(void) {
    setbuf(stdout, NULL);
    setbuf(stderr, NULL);
}

// ============================================================
// R118.16 (2026-10-14): перехват лог-строк llama.cpp
// ============================================================

// Раскладку слоёв по устройствам знает только llama.cpp — он печатает её при
// загрузке (`load_tensors: layer N assigned to device X`). Здесь строки
// перехватываются и уходят в Go (см. c/bridge/layers_plan.go), а вывод в stderr
// сохраняется через колбэк, который стоял до нас.
// R901: endpoint по имени RPC-устройства (RPC0/RPC1/...). Раньше Go-сторона
// узнавала адрес только из строки `load_tensors: RPC0[addr] ...`; llama.cpp
// печатает такую строку не для каждого удалённого устройства, и RPC1/RPC2
// оставались без Node — R885/R882 считали доноров незанятыми/мёртвыми.
// Запоминаем соответствие при подключении серверов, это точные имена устройств.
#define BRIDGE_RPC_MAP_MAX 32
static char g_rpc_map_names[BRIDGE_RPC_MAP_MAX][64];
static char g_rpc_map_endpoints[BRIDGE_RPC_MAP_MAX][128];
static int g_rpc_map_count = 0;

static void bridge_rpc_map_reset(void) {
    g_rpc_map_count = 0;
    memset(g_rpc_map_names, 0, sizeof(g_rpc_map_names));
    memset(g_rpc_map_endpoints, 0, sizeof(g_rpc_map_endpoints));
}

static void bridge_rpc_map_record(const char * name, const char * endpoint) {
    if (name == NULL || endpoint == NULL || name[0] == '\0' || endpoint[0] == '\0') return;
    for (int i = 0; i < g_rpc_map_count; ++i) {
        if (strcmp(g_rpc_map_names[i], name) == 0) {
            snprintf(g_rpc_map_endpoints[i], sizeof(g_rpc_map_endpoints[i]), "%s", endpoint);
            return;
        }
    }
    if (g_rpc_map_count >= BRIDGE_RPC_MAP_MAX) return;
    snprintf(g_rpc_map_names[g_rpc_map_count], sizeof(g_rpc_map_names[g_rpc_map_count]), "%s", name);
    snprintf(g_rpc_map_endpoints[g_rpc_map_count], sizeof(g_rpc_map_endpoints[g_rpc_map_count]), "%s", endpoint);
    g_rpc_map_count++;
}

const char * bridge_rpc_endpoint_for_device(const char * name) {
    if (name == NULL) return "";
    for (int i = 0; i < g_rpc_map_count; ++i) {
        if (strcmp(g_rpc_map_names[i], name) == 0) return g_rpc_map_endpoints[i];
    }
    return "";
}

static BridgeLogLineFn g_log_line_fn = NULL;
static ggml_log_callback g_log_prev_cb = NULL;
static void* g_log_prev_ud = NULL;

// bridge_log_capture — режем текст на строки: llama.cpp зовёт колбэк с куском
// вывода, внутри которого может быть несколько строк, и без завершающего \n.
static void bridge_log_capture(enum ggml_log_level level, const char* text, void* user_data) {
    if (text != NULL && g_log_line_fn != NULL) {
        const char* p = text;
        while (*p != '\0') {
            const char* nl = strchr(p, '\n');
            size_t len = (nl != NULL) ? (size_t) (nl - p) : strlen(p);
            if (len > 0) {
                g_log_line_fn((char*) p, (int) len);
            }
            if (nl == NULL) {
                break;
            }
            p = nl + 1;
        }
    }
    if (g_log_prev_cb != NULL) {
        g_log_prev_cb(level, text, user_data);
    }
}

void bridge_install_log_capture(BridgeLogLineFn fn) {
    if (fn == NULL || g_log_line_fn != NULL) {
        return;
    }
    g_log_line_fn = fn;
    // llama_log_get отдаёт колбэк ggml-логгера (llama_log_set делегирует ему) —
    // это и есть печать в stderr по умолчанию.
    llama_log_get(&g_log_prev_cb, &g_log_prev_ud);
    // llama_log_set ставит колбэк и llama-, и ggml-логгеру: строки load_tensors
    // приходят от llama (LLAMA_LOG_DEBUG), сообщения бэкендов — от ggml.
    // llama.cpp зовёт колбэк на любом уровне, без фильтра, — поэтому DEBUG-строки
    // раскладки доходят до нас так же, как доходят до stderr контейнера.
    llama_log_set(bridge_log_capture, NULL);
}

// ============================================================
// Внутренние структуры
// ============================================================

// R493 (2026-11-16): мьютекс кэша префилла. Та же платформенная развилка, что
// у err_mutex ниже по файлу: в Windows — CRITICAL_SECTION (MinGW без pthread.h),
// иначе — pthread_mutex_t. winsock2.h уже включён выше, поэтому windows.h здесь
// безопасен (порядок winsock2 → windows соблюдён).
#ifdef _WIN32
#  include <windows.h>
typedef CRITICAL_SECTION pc_mutex_t;
#  define pc_mu_init(m)    (InitializeCriticalSection(m))
#  define pc_mu_lock(m)    (EnterCriticalSection(m))
#  define pc_mu_unlock(m)  (LeaveCriticalSection(m))
#  define pc_mu_destroy(m) (DeleteCriticalSection(m))
#else
#  include <pthread.h>
typedef pthread_mutex_t pc_mutex_t;
#  define pc_mu_init(m)    (void)pthread_mutex_init((m), NULL)
#  define pc_mu_lock(m)    (void)pthread_mutex_lock(m)
#  define pc_mu_unlock(m)  (void)pthread_mutex_unlock(m)
#  define pc_mu_destroy(m) (void)pthread_mutex_destroy(m)
#endif

// R860 (2026-12-05): счётчики полного снимка состояния. Атомарные: /metrics
// читает их из другого потока, запись идёт из потока инференса.
static _Atomic uint64_t g_pc_state_saves;
static _Atomic uint64_t g_pc_state_save_skips;
static _Atomic uint64_t g_pc_state_save_errors;
static _Atomic uint64_t g_pc_state_bytes;
static _Atomic uint64_t g_pc_state_restores;
static _Atomic uint64_t g_pc_state_restore_hits;
static _Atomic uint64_t g_pc_state_restore_misses;
static _Atomic uint64_t g_pc_state_restore_errors;
static _Atomic uint64_t g_pc_state_reused_tokens;
static _Atomic uint64_t g_pc_state_save_us;
static _Atomic uint64_t g_pc_state_restore_us;

static void pc_stat_add(_Atomic uint64_t* p, uint64_t v) {
    (void)atomic_fetch_add_explicit(p, v, memory_order_relaxed);
}

static uint64_t pc_stat_get(const _Atomic uint64_t* p) {
    return atomic_load_explicit(p, memory_order_relaxed);
}

// pc_now_us — монотонное время для метрик save/restore. QueryPerformanceCounter
// на Windows и CLOCK_MONOTONIC на остальных: wall-clock здесь не нужен.
static int64_t pc_now_us(void) {
#ifdef _WIN32
    LARGE_INTEGER freq;
    LARGE_INTEGER now;
    QueryPerformanceFrequency(&freq);
    QueryPerformanceCounter(&now);
    return (int64_t)((now.QuadPart * 1000000) / freq.QuadPart);
#else
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * 1000000 + (int64_t)(ts.tv_nsec / 1000);
#endif
}

// bridge_prefix_state_stats — R860: снимок счётчиков для /api/infer/metrics.
void bridge_prefix_state_stats(BridgePrefixStateStats* out) {
    if (out == NULL) {
        return;
    }
    memset(out, 0, sizeof(*out));
    out->enabled        = (bridge_prefix_cache_enabled() && bridge_prefix_state_enabled()) ? 1 : 0;
    out->saves          = pc_stat_get(&g_pc_state_saves);
    out->save_skips     = pc_stat_get(&g_pc_state_save_skips);
    out->save_errors    = pc_stat_get(&g_pc_state_save_errors);
    out->bytes          = pc_stat_get(&g_pc_state_bytes);
    out->restores       = pc_stat_get(&g_pc_state_restores);
    out->restore_hits   = pc_stat_get(&g_pc_state_restore_hits);
    out->restore_misses = pc_stat_get(&g_pc_state_restore_misses);
    out->restore_errors = pc_stat_get(&g_pc_state_restore_errors);
    out->reused_tokens  = pc_stat_get(&g_pc_state_reused_tokens);
    out->save_ms        = pc_stat_get(&g_pc_state_save_us) / 1000;
    out->restore_ms     = pc_stat_get(&g_pc_state_restore_us) / 1000;
}

// InternalModel — внутреннее представление загруженной модели.
// ctx_n_ctx хранит размер контекста, с которым модель фактически загружена.
// Это нужно для pre-flight проверки ёмкости перед llama_decode, чтобы
// вернуть внятную ошибку «prompt too long» вместо загадочного
// «llama_decode failed for prompt batch».
typedef struct {
    struct llama_model *model;
    struct llama_context *context;
    // NOTE: sampler больше НЕ хранится в InternalModel. С Round 15.2d sampler
    // chain пересоздаётся per-request в bridge_infer / bridge_infer_stream
    // через build_sampler_chain_from_params(params). Хранение default sampler
    // здесь было dead code (создавался при load, reset перед каждым запросом,
    // free при unload, но НИКОГДА не использовался для sampling).
    struct llama_vocab *vocab;
    uint32_t ctx_n_ctx;       // n_ctx, с которым создан context (из llama_context_params)
    uint32_t ctx_n_batch;     // n_batch, с которым создан context
    // Round 31 #6 (2026-08-09): soft-cancel flag. atomic_int — thread-safe
    // set из Go cgo thread (bridge_request_abort) и read из C thread
    // (bridge_infer_stream). Memory ordering: relaxed (default для
    // atomic_store/load без явного параметра в C11).
    // 0 = not aborted (или abort отменён / infer завершён нормально),
    // 1 = abort запрошен, infer должен выйти на ближайшей check point.
    atomic_int abort_requested;
    // R60.57 (2026-09-13): load-cancel flag. Семантика идентична abort_requested,
    // но checkpoints находятся в bridge_load_model (после llama_model_load_from_file,
    // после llama_init_from_model, после population InternalModel). Go-сторона
    // вызывает bridge_request_load_abort из ctx.Done watcher (Phase 3-4).
    // После завершения load флаг остаётся в InternalModel; моdel уже не
    // находится в load-фазе, поэтому flag остаётся no-op (idempotent —
    // повторный RequestLoadAbort на loaded model безвреден).
    atomic_int load_abort_requested;
    // R215 (2026-10-21): прогресс чтения весов (0..100). Пишет progress-callback
    // llama.cpp из потока загрузки, читает Go-сторона (bridge_get_load_progress).
    atomic_int load_progress_pct;
    // R215: последний напечатанный шаг прогресса (кратно 10) - чтобы лог не
    // заполнялся строкой на каждый тензор.
    int load_progress_logged;
    // R215: слот в реестре прогресса (см. bridge_load_progress_cb); -1 = нет.
    int progress_slot;
    // Round 39 (2026-08-18): embeddings mode for cparams.embeddings toggle.
    //   0 = chat (cparams.embeddings=false, no per-decode override warning)
    //   1 = embedding (cparams.embeddings=true, llama_get_embeddings works)
    // Initialized to 1 in bridge_load_model (matches ctx_params.embeddings=true at load).
    // Setter: bridge_set_embeddings_mode(). Cheap (single bool write in cparams).
    int embeddings_mode;
    // R493 (2026-11-16): кэш префилла. Токены последнего запроса (промпт +
    // сгенерированное) — по ним следующий запрос находит общий префикс и
    // декодирует только хвост. pc_valid=0 означает «KV-кэш и pc_tokens не
    // согласованы», тогда reset_inference_state как раньше.
    int32_t* pc_tokens;
    int pc_count;
    int pc_cap;
    llama_seq_id pc_seq;
    int pc_valid;
    // R839 (2026-12-03): наблюдения за переиспользованием префикса. По ним
    // воркер решает, компактить ли историю (CPPWORKER_HISTORY_COMPACT=auto):
    // гибридная память не умеет частичный откат, и первый же запрос с общим
    // префиксом ставит pc_reuse_failed; на обычной attention ставится
    // pc_reuse_ok. Значения — «уже наблюдали», а не «поддерживается вообще».
    int pc_reuse_failed;
    int pc_reuse_ok;
    // R1142/R1143: opaque MTP draft/spec helper. NULL = MTP не запрошен/не создан.
    // При load_mtp helper создаёт draft-контекст и spec; генерация идёт через
    // bridge_mtp_generate (streaming/nonstream), reasoning budget — fallback.
    struct bridge_mtp_handle* mtp;
    // R860 (2026-12-05): полный снимок состояния последовательности.
    //
    // Для гибридной памяти (Qwen4/Qwen3.8) частичный seq_rm не работает:
    // recurrent-состояние нельзя обрезать до середины. Но llama.cpp умеет
    // сериализовать ВЕСЬ state (attention KV + recurrent state) и восстановить
    // его. Снимок делается в конце хода; следующий промпт, который начинается
    // ровно с pc_tokens[0..pc_state_count), восстанавливается и досчитывается
    // только хвостом. Это не частичный откат: снимок либо подходит целиком,
    // либо не используется.
    uint8_t* pc_state;
    size_t pc_state_size;
    int32_t* pc_state_tokens;   // точная копия префикса, к которому относится снимок
    int pc_state_token_cap;
    int pc_state_count;
    llama_seq_id pc_state_seq;
    int pc_state_valid;
    // Наблюдение «снимок уже реально спасал ход». По нему R839 понимает, что
    // эффективное переиспользование есть, и не включает сжатие истории.
    int pc_state_reuse_ok;
    pc_mutex_t pc_mu;

    // R248/B2 (2026-10-27): mmproj-проектор (opaque mtmd_context*), привязанный
    // к model. NULL = модель текстовая. Загружается bridge_load_mmproj,
    // освобождается в bridge_free_model ПОСЛЕ llama_free контекста и ДО
    // llama_model_free (mtmd ссылается на модель, но не владеет ею).
    void* mmproj_ctx;
} InternalModel;

// ============================================================
// Внутреннее состояние
// ============================================================

static char last_error[1024] = {0};
static int initialized = 0;

// ============================================================
// Вспомогательные функции
// ============================================================

static void set_error(const char* msg) {
    strncpy(last_error, msg, sizeof(last_error) - 1);
    last_error[sizeof(last_error) - 1] = '\0';
}

// reset_inference_state — сбрасывает KV-cache и состояние сэмплера перед новым
// инференсом. Без этого prompt-токены и сгенерированные токены предыдущего
// запроса остаются в KV-cache, и через 1-2 запроса контекст переполняется
// с ошибкой "failed to find a memory slot". Также сбрасываем сэмплер, чтобы
// repetition_penalty / top_p / т.п. начинались с чистого состояния.
//
// Round 13 (2026-07-28): seq_id — параметр, определяющий область очистки.
//   seq_id == 0  — legacy single-slot: clear ВСЕ KV-cache (llama_memory_clear).
//                  Используется когда n_parallel=1 (default).
//   seq_id >  0  — multi-slot: clear только регион этого seq_id
//                  (llama_memory_seq_rm(mem, seq_id, -1, -1)).
//                  Другие concurrent calls на других seq_ids не затрагиваются.
//
// Примечание: в актуальной llama.cpp (b4500+, коммит 4414c04b9) функция
// llama_kv_self_clear УДАЛЕНА. Правильный путь: получить llama_memory_t
// через llama_get_memory() и вызвать llama_memory_clear(mem, data=true).
// Это эквивалентно «очистить все кэшированные KV» независимо от backend
// (Recurrent / AttentionBased).
static void reset_inference_state(InternalModel *im, llama_seq_id seq_id) {
    if (im == NULL) return;
    if (im->context != NULL) {
        llama_memory_t mem = llama_get_memory(im->context);
        if (mem != NULL) {
            if (seq_id == 0) {
                // Legacy single-slot: clear all KV-cache.
                llama_memory_clear(mem, true);
            } else {
                // Multi-slot: clear only this slot's KV-cache region.
                // Другие concurrent calls (другие seq_id) не затрагиваются.
                llama_memory_seq_rm(mem, seq_id, -1, -1);
            }
        }
    }
    // Sampler reset больше не нужен — sampler chain per-request (Round 15.2d).
}

// ── R493 (2026-11-16): переиспользование KV-кэша префилла ────────────────────
//
// ЖИВОЙ ФАКТ. До этой правки каждый запрос начинал с reset_inference_state и
// заново считал весь промпт. На втором стенде (Qwen3.8-27B на A10) это дало
// медиану 213 с на ход агента при 260 сгенерированных токенах: декод там же
// 23-33 ток/с, то есть ~200 с из хода — повторный префилл 80-90 тыс. токенов.
//
// КАК. pc_prepare ищет самый длинный общий префикс новых токенов с
// pc_tokens, обрезает KV до него (llama_memory_seq_rm) и возвращает длину
// префилла — с этой позиции начинается prefill. pc_begin запоминает промпт
// сразу после успешного префилла, pc_append дописывает сгенерированные токены
// после их llama_decode. Инвариант: pc_tokens ВСЕГДА равно содержимому KV-кэша
// (пока pc_valid=1), поэтому после обрыва/ошибки кэш не «врёт».
static void pc_init(InternalModel* im) {
    if (im == NULL) return;
    im->pc_tokens = NULL;
    im->pc_count = 0;
    im->pc_cap = 0;
    im->pc_seq = 0;
    im->pc_valid = 0;
    im->pc_state = NULL;
    im->pc_state_size = 0;
    im->pc_state_tokens = NULL;
    im->pc_state_token_cap = 0;
    im->pc_state_count = 0;
    im->pc_state_seq = 0;
    im->pc_state_valid = 0;
    im->pc_state_reuse_ok = 0;
    pc_mu_init(&im->pc_mu);
}

static void pc_destroy(InternalModel* im) {
    if (im == NULL) return;
    pc_mu_lock(&im->pc_mu);
    free(im->pc_tokens);
    im->pc_tokens = NULL;
    im->pc_count = 0;
    im->pc_cap = 0;
    im->pc_valid = 0;
    free(im->pc_state);
    im->pc_state = NULL;
    im->pc_state_size = 0;
    free(im->pc_state_tokens);
    im->pc_state_tokens = NULL;
    im->pc_state_token_cap = 0;
    im->pc_state_count = 0;
    im->pc_state_valid = 0;
    pc_mu_unlock(&im->pc_mu);
    pc_mu_destroy(&im->pc_mu);
}

// pc_invalidate — KV-кэш и pc_tokens больше не согласованы (reset, ошибка
// декода, смена режима). Буфер не освобождаем: он переиспользуется ростом.
static void pc_invalidate(InternalModel* im) {
    if (im == NULL) return;
    pc_mu_lock(&im->pc_mu);
    im->pc_valid = 0;
    pc_mu_unlock(&im->pc_mu);
}

// pc_state_invalidate — снимок больше нельзя восстанавливать (ошибка
// восстановления, смена модели/окна). Буфер не освобождаем: он
// переиспользуется.
static void pc_state_invalidate(InternalModel* im) {
    if (im == NULL) return;
    pc_mu_lock(&im->pc_mu);
    im->pc_state_valid = 0;
    im->pc_state_count = 0;
    pc_mu_unlock(&im->pc_mu);
}

// pc_reserve_locked — место под n токенов (вызывать под pc_mu).
static int pc_reserve_locked(InternalModel* im, int n) {
    if (n <= im->pc_cap) return 1;
    int cap = im->pc_cap > 0 ? im->pc_cap : 1024;
    while (cap < n) cap *= 2;
    int32_t* buf = (int32_t*)realloc(im->pc_tokens, (size_t)cap * sizeof(int32_t));
    if (buf == NULL) return 0;
    im->pc_tokens = buf;
    im->pc_cap = cap;
    return 1;
}

// pc_prepare — сколько токенов промпта уже лежит в KV-кэше.
//
// Возвращает 0, если переиспользовать нечего (вызывающий обязан сделать
// reset_inference_state). При 0 кэш помечается невалидным: KV будет очищен, и
// старые pc_tokens перестанут соответствовать содержимому KV.
static int pc_prepare(InternalModel* im, const llama_token* tokens, int n_tokens, llama_seq_id seq_id) {
    if (im == NULL || im->context == NULL || tokens == NULL || n_tokens <= 0) return 0;

    pc_mu_lock(&im->pc_mu);
    if (!im->pc_valid || im->pc_seq != seq_id || im->pc_count <= 0) {
        pc_mu_unlock(&im->pc_mu);
        return 0;
    }
    int common = bridge_prefix_common_len(tokens, n_tokens, im->pc_tokens, im->pc_count);
    // Хотя бы один токен обязан уйти в llama_decode: без него нет logits для
    // сэмплинга. Поэтому «весь промпт из кэша» — это n_tokens-1.
    if (common > n_tokens - 1) common = n_tokens - 1;
    if (common < bridge_prefix_cache_min_reuse()) {
        im->pc_valid = 0;
        pc_mu_unlock(&im->pc_mu);
        return 0;
    }
    llama_memory_t mem = llama_get_memory(im->context);
    if (mem == NULL) {
        im->pc_valid = 0;
        pc_mu_unlock(&im->pc_mu);
        return 0;
    }
    // Обрезаем KV до общего префикса: всё, что дальше (хвост прошлого ответа),
    // не совпадает с новым промптом и должно быть пересчитано.
    //
    // R658 (2026-11-20): ОБРЕЗКА МОЖЕТ НЕ УДАСТЬСЯ — и это не редкий случай.
    //
    // ЖИВОЙ ОТКАЗ (воспроизведён на стенде, Qwen3.8-9B `qwen35` — гибридная
    // память attention+recurrent; окно 16384, VRAM 6.9/8.2 ГБ, промпт 380
    // токенов, память и окно заведомо свободны):
    //   [bridge] prefix cache: reused 625 of 631 tokens (cached 655, recompute 6)
    //   decode: failed to initialize batch
    //   llama_decode: failed to decode, ret = -1
    // То есть ВТОРОЙ и КАЖДЫЙ следующий запрос с общим префиксом (обычный ход
    // агента: тот же system+tools, растущая история) падал с «llama_decode
    // failed for prompt batch», хотя памяти было втрое больше нужного.
    //
    // ПРИЧИНА. У гибридной памяти `llama_memory_hybrid::seq_rm` сначала идёт в
    // recurrent-кэш; частичный откат там возможен только в пределах снапшотов
    // последнего ubatch (llama-memory-recurrent.cpp: «models like Mamba or RWKV
    // can't have a state partially erased at the end of the sequence»), иначе
    // возвращается false, НЕ ТРОГАЯ НИ ОДНОГО КЭША — ни recurrent, ни attention
    // (hybrid возвращает false до вызова mem_attn->seq_rm). Раньше результат
    // игнорировался, и декод начинался с позиции `common`, пока в памяти лежал
    // прошлый промпт (до 655): batch init падал на первой же порции.
    //
    // ПРАВИЛО: результат обрезки — часть контракта. Не удалось — переиспользовать
    // нечего: помечаем кэш невалидным, вызывающий сделает reset и полный префилл.
    bool trimmed = llama_memory_seq_rm(mem, seq_id, (llama_pos)common, -1);
    if (!trimmed) {
        im->pc_valid = 0;
        // R839 (2026-12-03): запоминаем, что частичный откат здесь невозможен.
        // По этому признаку воркер включает сжатие истории
        // (CPPWORKER_HISTORY_COMPACT=auto): на гибридной памяти префикс между
        // ходами не переиспользуется, и цена хода = размер истории.
        im->pc_reuse_failed = 1;
        pc_mu_unlock(&im->pc_mu);
        fprintf(stderr, "[bridge] prefix cache: partial rollback unsupported (recurrent/hybrid memory) — full prefill, no reuse\n");
        return 0;
    }
    int cached = im->pc_count;
    // R839: переиспользование удалось — модель умеет откат префикса, сжатие
    // истории ей не нужно и только рвало бы кэш.
    im->pc_reuse_ok = 1;
    pc_mu_unlock(&im->pc_mu);

    fprintf(stderr, "[bridge] prefix cache: reused %d of %d tokens (cached %d, recompute %d)\n", common, n_tokens, cached, n_tokens - common);
    return common;
}

// pc_begin — после успешного префилла: KV содержит ровно эти токены.
static void pc_begin(InternalModel* im, const llama_token* tokens, int n_tokens, llama_seq_id seq_id) {
    if (im == NULL || tokens == NULL || n_tokens <= 0) return;
    if (im->ctx_n_ctx > 0 && n_tokens > (int)im->ctx_n_ctx) {
        pc_invalidate(im);
        pc_state_invalidate(im);
        return;
    }
    pc_mu_lock(&im->pc_mu);
    if (!pc_reserve_locked(im, n_tokens)) {
        im->pc_valid = 0;
        pc_mu_unlock(&im->pc_mu);
        return;
    }
    memcpy(im->pc_tokens, tokens, (size_t)n_tokens * sizeof(int32_t));
    im->pc_count = n_tokens;
    im->pc_seq = seq_id;
    im->pc_valid = 1;
    pc_mu_unlock(&im->pc_mu);
}

// pc_append — сгенерированный токен УЖЕ декодирован в KV: дописываем его в
// кэш, чтобы следующий промпт (он содержит этот ответ) совпал по префиксу.
static void pc_append(InternalModel* im, llama_token token) {
    if (im == NULL) return;
    pc_mu_lock(&im->pc_mu);
    if (im->pc_valid) {
        if (im->ctx_n_ctx > 0 && im->pc_count >= (int)im->ctx_n_ctx) {
            im->pc_valid = 0;
        } else if (!pc_reserve_locked(im, im->pc_count + 1)) {
            im->pc_valid = 0;
        } else {
            im->pc_tokens[im->pc_count++] = (int32_t)token;
        }
    }
    pc_mu_unlock(&im->pc_mu);
}

// pc_state_should_save — когда вообще делать полный снимок.
//
// AUTO: только после того, как частичный seq_rm уже не удался (гибридная
// память), либо после успешного восстановления снимка. На обычной attention
// это не нужно: там R493 обходится дешевле, без копирования гигабайтов.
// FORCE (CPPWORKER_PREFIX_STATE=1): с первого хода — для Qwen4, где первый ход
// ещё не знает, что seq_rm не умеет частичный откат.
static int pc_state_should_save(InternalModel* im) {
    if (im == NULL || !bridge_prefix_cache_enabled() || !bridge_prefix_state_enabled()) {
        return 0;
    }
    if (bridge_prefix_state_force()) {
        return 1;
    }
    return im->pc_reuse_failed || im->pc_state_reuse_ok;
}

// pc_state_save — сохранить полный state последовательности после хода.
//
// Инвариант: снимок соответствует pc_tokens[0..pc_count). Поэтому сохраняем
// только при pc_valid=1 и не сохраняем, если pc_count уже сдвинулся после
// неудачного/оборванного хода.
static void pc_state_save(InternalModel* im) {
    if (im == NULL || im->context == NULL) {
        return;
    }
    if (!pc_state_should_save(im)) {
        pc_stat_add(&g_pc_state_save_skips, 1);
        return;
    }
    pc_mu_lock(&im->pc_mu);
    if (!im->pc_valid || im->pc_count <= 0) {
        pc_stat_add(&g_pc_state_save_skips, 1);
        pc_mu_unlock(&im->pc_mu);
        return;
    }
    if (im->pc_state_valid && im->pc_state_count == im->pc_count &&
        im->pc_state_seq == im->pc_seq) {
        pc_stat_add(&g_pc_state_save_skips, 1);
        pc_mu_unlock(&im->pc_mu);
        return;
    }
    const size_t need = llama_state_seq_get_size(im->context, im->pc_seq);
    const size_t limit = bridge_prefix_state_max_bytes();
    if (need == 0 || limit == 0 || need > limit) {
        pc_stat_add(&g_pc_state_save_skips, 1);
        pc_mu_unlock(&im->pc_mu);
        if (need == 0) {
            printf("[bridge] prefix state: save skipped (size=0, state unavailable)\n");
        } else {
            printf("[bridge] prefix state: save skipped (size=%llu MB > limit=%llu MB)\n",
                   (unsigned long long)(need / (1024 * 1024)),
                   (unsigned long long)(limit / (1024 * 1024)));
        }
        return;
    }
    uint8_t* buf = (uint8_t*)realloc(im->pc_state, need);
    if (buf == NULL) {
        pc_stat_add(&g_pc_state_save_errors, 1);
        pc_mu_unlock(&im->pc_mu);
        printf("[bridge] prefix state: save failed (out of memory, %llu bytes)\n",
               (unsigned long long)need);
        return;
    }
    im->pc_state = buf;
    int32_t* tokens_copy = (int32_t*)malloc((size_t)im->pc_count * sizeof(int32_t));
    if (tokens_copy == NULL) {
        pc_stat_add(&g_pc_state_save_errors, 1);
        pc_mu_unlock(&im->pc_mu);
        printf("[bridge] prefix state: save failed (out of memory for %d tokens)\n",
               im->pc_count);
        return;
    }
    memcpy(tokens_copy, im->pc_tokens, (size_t)im->pc_count * sizeof(int32_t));
    const int64_t t0 = pc_now_us();
    const size_t got = llama_state_seq_get_data(im->context, im->pc_state, need, im->pc_seq);
    const int64_t elapsed = pc_now_us() - t0;
    if (got != need) {
        free(tokens_copy);
        pc_stat_add(&g_pc_state_save_errors, 1);
        pc_stat_add(&g_pc_state_save_us, (uint64_t)elapsed);
        im->pc_state_valid = 0;
        pc_mu_unlock(&im->pc_mu);
        printf("[bridge] prefix state: save failed (got=%llu want=%llu)\n",
               (unsigned long long)got, (unsigned long long)need);
        return;
    }
    free(im->pc_state_tokens);
    im->pc_state_tokens = tokens_copy;
    im->pc_state_token_cap = im->pc_count;
    im->pc_state_size = need;
    im->pc_state_count = im->pc_count;
    im->pc_state_seq = im->pc_seq;
    im->pc_state_valid = 1;
    const int saved_tokens = im->pc_count;
    pc_mu_unlock(&im->pc_mu);
    pc_stat_add(&g_pc_state_saves, 1);
    pc_stat_add(&g_pc_state_save_us, (uint64_t)elapsed);
    atomic_store_explicit(&g_pc_state_bytes, (uint64_t)need, memory_order_relaxed);
    printf("[bridge] prefix state: saved %d tokens (%llu bytes) in %.1f ms\n",
           saved_tokens, (unsigned long long)need, (double)elapsed / 1000.0);
}

// pc_state_try_restore — попытаться восстановить полный снимок.
//
// Возвращает:
//   > 0 — снимок восстановлен, столько токенов уже в KV (prefix length);
//     0 — снимка нет / префикс не совпал, можно идти старым путём (seq_rm);
//    -1 — попытка была и провалилась; вызывающий обязан сделать полный сброс.
//
// Почему нельзя частично: recurrent-состояние GDN не имеет per-token снимков.
// Поэтому требование жёсткое: новый промпт должен НАЧИНАТЬСЯ ровно с
// pc_tokens[0..pc_state_count), и в нём должен быть хотя бы один новый токен
// (иначе нечем получить logits).
static int pc_state_try_restore(InternalModel* im, const llama_token* tokens, int n_tokens, llama_seq_id seq_id) {
    if (im == NULL || im->context == NULL || tokens == NULL || n_tokens <= 0) {
        return 0;
    }
    if (!bridge_prefix_state_enabled()) {
        return 0;
    }
    pc_mu_lock(&im->pc_mu);
    if (!im->pc_state_valid || im->pc_state == NULL || im->pc_state_size == 0 ||
        im->pc_state_tokens == NULL ||
        im->pc_state_seq != seq_id || im->pc_state_count <= 0) {
        // Снимка нет — это не miss, а обычный первый/полный ход.
        pc_mu_unlock(&im->pc_mu);
        return 0;
    }
    if (im->pc_state_count >= n_tokens) {
        // Снимок покрывает весь промпт: без нового токена нет logits.
        pc_stat_add(&g_pc_state_restore_misses, 1);
        const int cached = im->pc_state_count;
        pc_mu_unlock(&im->pc_mu);
        printf("[bridge] prefix state: miss (cached %d >= prompt %d, no new token)\n",
               cached, n_tokens);
        return 0;
    }
    const int state_count = im->pc_state_count;
    // Сравниваем с копией префикса, а не с pc_tokens: pc_tokens переписывается
    // каждым новым промптом, а снимок остаётся от старого. Иначе после
    // расхождения можно восстановить state под не тот префикс.
    const int common = bridge_prefix_common_len(tokens, n_tokens, im->pc_state_tokens, state_count);
    if (common != state_count) {
        pc_stat_add(&g_pc_state_restore_misses, 1);
        pc_mu_unlock(&im->pc_mu);
        printf("[bridge] prefix state: miss (common prefix %d of cached %d)\n",
               common, state_count);
        return 0;
    }
    uint8_t* state = im->pc_state;
    const size_t state_size = im->pc_state_size;
    pc_mu_unlock(&im->pc_mu);
    llama_memory_t mem = llama_get_memory(im->context);
    if (mem == NULL) {
        pc_stat_add(&g_pc_state_restore_errors, 1);
        return -1;
    }
    // Восстанавливать можно только в пустую последовательность. Полное
    // удаление (p0<0, p1<0) recurrent-память поддерживает.
    bool cleared = llama_memory_seq_rm(mem, seq_id, -1, -1);
    if (!cleared && seq_id == 0) {
        llama_memory_clear(mem, false);
        cleared = true;
    }
    if (!cleared) {
        pc_stat_add(&g_pc_state_restore_errors, 1);
        printf("[bridge] prefix state: restore failed (cannot clear seq=%d)\n", (int)seq_id);
        return -1;
    }
    pc_stat_add(&g_pc_state_restores, 1);
    const int64_t t0 = pc_now_us();
    const size_t got = llama_state_seq_set_data(im->context, state, state_size, seq_id);
    const int64_t elapsed = pc_now_us() - t0;
    if (got != state_size) {
        pc_stat_add(&g_pc_state_restore_errors, 1);
        pc_stat_add(&g_pc_state_restore_us, (uint64_t)elapsed);
        pc_state_invalidate(im);
        pc_invalidate(im);
        printf("[bridge] prefix state: restore failed (got=%llu want=%llu)\n",
               (unsigned long long)got, (unsigned long long)state_size);
        return -1;
    }
    pc_mu_lock(&im->pc_mu);
    im->pc_count = state_count;
    im->pc_seq = seq_id;
    im->pc_valid = 1;
    im->pc_state_reuse_ok = 1;
    im->pc_reuse_ok = 1;
    pc_mu_unlock(&im->pc_mu);
    pc_stat_add(&g_pc_state_restore_hits, 1);
    pc_stat_add(&g_pc_state_reused_tokens, (uint64_t)state_count);
    pc_stat_add(&g_pc_state_restore_us, (uint64_t)elapsed);
    printf("[bridge] prefix state: restored %d tokens (%llu bytes) in %.1f ms\n",
           state_count, (unsigned long long)state_size, (double)elapsed / 1000.0);
    return state_count;
}

// build_batch_with_seq — создаёт llama_batch с явным seq_id для каждого токена.
// Round 13: заменяет llama_batch_get_one в bridge_infer / bridge_infer_stream
// чтобы корректно работать с multi-slot KV-cache.
//
// Использует llama_batch_init(n_tokens, 0, 1) — каждый токен может быть
// назначен максимум 1 sequence id (соответствует common_batch_add из
// examples/parallel/parallel.cpp, line 254).
//
// Caller ОБЯЗАН вызвать llama_batch_free(batch) после использования.
//
// Параметры:
//   tokens    — массив токенов (входной, не копируется)
//   n_tokens  — число токенов (>= 1)
//   seq_id    — llama_seq_id, который назначается каждому токену
//   start_pos — начальная позиция (для prompt: 0; для gen step i: prompt_len + i)
//
// В batch последний токен получает logits=1 (для sampling в следующей итерации),
// остальные logits=0 (промежуточные токены).
//
// NOTE: функция объявлена в bridge_internal.h (НЕ в bridge.h) только для
// regression-тестов. Это не часть стабильного API — может быть переименована
// или рефакторнута без обратной совместимости. Внутри bridge.c она
// объявлена через bridge_internal.h (см. #include ниже).
struct llama_batch build_batch_with_seq(
    llama_token* tokens, int32_t n_tokens, llama_seq_id seq_id, llama_pos start_pos
) {
    // GGML_ASSERT в llama_batch_init требует n_tokens > 0.
    if (n_tokens <= 0) {
        // Возвращаем пустой batch (n_tokens=0). Безопасно для llama_decode (no-op).
        return llama_batch_init(1, 0, 1);
    }
    struct llama_batch batch = llama_batch_init(n_tokens, 0, 1);
    for (int32_t i = 0; i < n_tokens; i++) {
        batch.token[i]    = tokens[i];
        batch.pos[i]      = (llama_pos)(start_pos + i);
        batch.n_seq_id[i] = 1;
        // batch.seq_id[i] — массив llama_seq_id размера 1, pre-allocated by llama_batch_init
        batch.seq_id[i][0] = seq_id;
        // Last token in batch has logits=1 (нужно для llama_sampler_sample).
        batch.logits[i]   = (i == n_tokens - 1) ? 1 : 0;
    }
    // CRITICAL FIX (2026-07-29): llama_batch_init() инициализирует batch.n_tokens = 0
    // (см. c/llama.cpp/src/llama-batch.cpp:879). Без явного n_tokens=... здесь
    // llama_decode() видит пустой batch и возвращает -1 с "decode: n_tokens == 0".
    // БАГ введён в Round 13 (v0.4.11) при замене llama_batch_get_one на batch_init
    // для multi-slot support. Round 9-10 inference работал потому что
    // llama_batch_get_one сама ставила n_tokens = n_tokens.
    batch.n_tokens = n_tokens;
    return batch;
}

// build_batched_batch — Round 15.1 (2026-07-29): multi-sequence batch для
// true batched parallel inference.
//
// R909: legacy-хелпер, оставлен для C-тестов и внешних вызывающих. Штатный
// bridge_batched_decode использует официальный llama_batch_ext +
// llama_process; новый код не должен добавлять вызовы этого deprecated
// llama_batch-билдера.
//
// Создаёт ОДИН llama_batch, содержащий токены от N sequences. Каждый токен
// получает seq_id своей sequence (через batch.seq_id[i][0]), что позволяет
// llama_decode выполнить forward pass для всех sequences параллельно в
// одной CUDA-операции (1 graph build + 1 graph launch вместо N).
//
// Архитектурный reference: c/llama.cpp/examples/parallel/parallel.cpp:254-490
// (common_batch_add с явным seq_id для каждого токена; примерно
// идентично нашему коду, но мы формируем batch целиком за один call).
//
// Caller обязан вызвать llama_batch_free(batch) после использования.
//
// Контракт: см. декларацию в bridge.h:CBridgeBatchedSeq + build_batched_batch.
struct llama_batch build_batched_batch(
    const struct CBridgeBatchedSeq* sequences, int32_t n_sequences
) {
    // Early return для пустого batch (n_sequences=0) — no-op для llama_decode.
    // Возвращаем batch с n_tokens=0 (безопасно — llama_decode игнорирует).
    if (n_sequences <= 0) {
        return llama_batch_init(1, 0, 1);
    }

    // Шаг 1: вычисляем общий n_tokens (sum всех sequences[i].n_tokens).
    // Проверяем что все sequences[i].n_tokens > 0 (caller bug если 0).
    int32_t total_tokens = 0;
    for (int32_t i = 0; i < n_sequences; i++) {
        if (sequences[i].n_tokens <= 0) {
            // Смешанный batch (с и без токенов) — пропускаем пустые sequences
            // (не добавляем их токены). Caller может сам фильтровать
            // неактивные slots перед вызовом.
            continue;
        }
        total_tokens += sequences[i].n_tokens;
    }

    // Если все sequences пустые — return no-op batch.
    if (total_tokens == 0) {
        return llama_batch_init(1, 0, 1);
    }

    // Шаг 2: аллоцируем batch через llama_batch_init(total_tokens, 0, 1).
    // Параметры (n_tokens, embd=0, n_seq_max=1): каждый токен может
    // принадлежать максимум 1 sequence. Соответствует паттерну из
    // examples/parallel/parallel.cpp:254.
    struct llama_batch batch = llama_batch_init(total_tokens, 0, 1);

    // Шаг 3: populate — копируем tokens, pos, seq_id, logits.
    int32_t offset = 0;
    for (int32_t s = 0; s < n_sequences; s++) {
        int32_t n = sequences[s].n_tokens;
        if (n <= 0) {
            continue;  // skip empty sequences
        }
        for (int32_t j = 0; j < n; j++) {
            int32_t i = offset + j;
            // sequences[s].* поля — int32_t (см. CBridgeBatchedSeq в bridge.h),
            // batch.* поля — llama_token/llama_pos/llama_seq_id (все int32_t).
            // Используем explicit cast для ясности + подавления потенциальных warnings.
            batch.token[i]    = (llama_token)sequences[s].tokens[j];
            batch.pos[i]      = (llama_pos)(sequences[s].start_pos + j);
            batch.n_seq_id[i] = 1;
            batch.seq_id[i][0] = (llama_seq_id)sequences[s].seq_id;
            // Last token в этой sequence получает logits=1 (для sampling
            // в следующей llama_decode). Промежуточные — logits=0.
            batch.logits[i]   = (j == n - 1) ? 1 : 0;
        }
        offset += n;
    }

    // CRITICAL FIX: llama_batch_init() инициализирует batch.n_tokens = 0
    // (см. c/llama.cpp/src/llama-batch.cpp:879). Без явного n_tokens=...
    // llama_decode() видит пустой batch и возвращает -1 с "decode: n_tokens == 0".
    // Тот же bug что и в build_batch_with_seq (Round 13), теперь исправлен
    // превентивно в build_batched_batch чтобы не повторить regression.
    batch.n_tokens = total_tokens;

    return batch;
}

// bridge_clear_sequence — очистить KV-регион одной sequence перед повторным
// использованием seq_id в batched-режиме. В отличие от reset_inference_state,
// seq_id=0 здесь не означает «очистить весь кэш».
int bridge_clear_sequence(void* model, int32_t seq_id) {
    if (model == NULL) {
        set_error("bridge_clear_sequence: model is NULL");
        return -1;
    }
    if (seq_id < 0) {
        set_error("bridge_clear_sequence: negative seq_id");
        return -2;
    }
    InternalModel* im = (InternalModel*)model;
    if (im->context == NULL) {
        set_error("bridge_clear_sequence: context is NULL");
        return -1;
    }
    llama_memory_t mem = llama_get_memory(im->context);
    if (mem == NULL) {
        return 0;
    }
    if (!llama_memory_seq_rm(mem, (llama_seq_id)seq_id, -1, -1)) {
        char err_buf[128];
        snprintf(err_buf, sizeof(err_buf),
            "bridge_clear_sequence: llama_memory_seq_rm failed (seq_id=%d)", (int)seq_id);
        set_error(err_buf);
        return -1;
    }
    return 0;
}

// bridge_get_n_vocab — возвращает vocab size модели (для аллокации logits буфера
// в bridge_batched_decode). Простая обёртка над llama_vocab_n_tokens.
//
// Используем новый API: llama_model_get_vocab + llama_vocab_n_tokens
// (старый llama_n_vocab DEPRECATED в текущей llama.cpp).
int32_t bridge_get_n_vocab(void* model) {
    if (model == NULL) {
        return -1;
    }
    InternalModel* im = (InternalModel*)model;
    const struct llama_vocab* vocab = llama_model_get_vocab(im->model);
    if (vocab == NULL) {
        return -1;
    }
    return (int32_t)llama_vocab_n_tokens(vocab);
}

// bridge_get_vocab — R862: словарь модели для грамматики (llama_sampler_init_grammar).
//
// Грамматике нужен именно `const struct llama_vocab*`, а не число токенов,
// поэтому отдельная обёртка. NULL = модель не загружена: грамматика
// пропускается, остальные сэмплеры работают как раньше.
const struct llama_vocab* bridge_get_vocab(void* model) {
    if (model == NULL) {
        return NULL;
    }
    InternalModel* im = (InternalModel*)model;
    return llama_model_get_vocab(im->model);
}

// bridge_get_context_sizes — R83-fix (2026-09-30): РЕАЛЬНЫЙ n_ctx контекста и
// окно одного слота (n_ctx_seq), как их видит llama.cpp.
//
// Зачем отдельная функция, если im->ctx_n_ctx уже есть: llama.cpp при
// kv_unified=false выравнивает значения (n_ctx_seq = GGML_PAD(n_ctx / n_seq_max),
// n_ctx = n_ctx_seq * n_seq_max), поэтому запрошенное при загрузке, хранимое в
// Go и фактическое у llama.cpp могли расходиться на сотни токенов. Балансер,
// зная «31974», отправлял запрос с n_ctx_override=32768 → cppworker отвечал
// code=2 «exceeds model's effective n_ctx» → auto-reload → 413 клиенту.
//
// Возвращает 0 при успехе, -1 при ошибке (handle == NULL).
int32_t bridge_get_context_sizes(void* model, int32_t* out_n_ctx, int32_t* out_n_ctx_seq) {
    if (model == NULL) {
        return -1;
    }
    InternalModel* im = (InternalModel*)model;
    if (im->context == NULL) {
        return -1;
    }
    if (out_n_ctx) {
        *out_n_ctx = (int32_t)llama_n_ctx(im->context);
    }
    if (out_n_ctx_seq) {
        *out_n_ctx_seq = (int32_t)llama_n_ctx_seq(im->context);
    }
    return 0;
}

// bridge_prefix_reuse_status — R839 (2026-12-03): умеет ли ЭТА модель
// переиспользовать префикс-KV между запросами.
//
//   1  — переиспользование уже удавалось (в т.ч. после частичного отката);
//   0  — откат уже НЕ удавался (гибридная/recurrent память: qwen35 и подобные);
//  -1  — наблюдений ещё нет (модель только загружена).
//
// Значения — результат НАБЛЮДЕНИЯ в pc_prepare, а не статическое свойство:
// воркер по ним решает, сжимать ли историю (CPPWORKER_HISTORY_COMPACT=auto).
int32_t bridge_prefix_reuse_status(void* model) {
    if (model == NULL) {
        return -1;
    }
    InternalModel* im = (InternalModel*)model;
    // R860: для гибридной памяти частичный seq_rm всё ещё не работает, но
    // полный снимок состояния — работает. Для воркера это то же самое
    // «эффективное переиспользование есть»: сжимать историю не нужно, иначе
    // она сломает префикс, на который рассчитан снимок.
    if (im->pc_state_reuse_ok || im->pc_reuse_ok) {
        return 1;
    }
    if (im->pc_reuse_failed) {
        return 0;
    }
    return -1;
}

// bridge_set_embeddings_mode — Round 39 (2026-08-18): dynamic embeddings toggle.
//
// Реализация: один вызов llama_set_embeddings() + обновление im->embeddings_mode
// для observability. Потокобезопасно под instance.mu (который C-bridge уже держит
// во время Infer/InferStream/Embeddings).
//
//   mode == BRIDGE_MODE_EMBEDDING (1) → cparams.embeddings = true
//                                         (для /v1/embeddings, llama_get_embeddings работает)
//   mode == BRIDGE_MODE_CHAT (0)      → cparams.embeddings = false
//                                         (для /v1/chat/completions, нет override warning)
//
// Любое другое значение mode трактуется как BRIDGE_MODE_CHAT (defensive).
int bridge_set_embeddings_mode(ModelHandle model, int mode) {
    if (model == NULL) {
        set_error("bridge_set_embeddings_mode: NULL model handle");
        return -1;
    }
    InternalModel* im = (InternalModel*)model;
    if (im->context == NULL) {
        set_error("bridge_set_embeddings_mode: NULL context (model not loaded?)");
        return -1;
    }
    bool emb_on = (mode == BRIDGE_MODE_EMBEDDING);
    llama_set_embeddings(im->context, emb_on);
    im->embeddings_mode = emb_on ? BRIDGE_MODE_EMBEDDING : BRIDGE_MODE_CHAT;
    return 0;
}

// bridge_sample_token — Round 15.2 (2026-07-30): temperature sampling.
//
// Реализация:
//   temperature <= 0  → greedy argmax (быстро, deterministic)
//   temperature > 0   → softmax с temperature, потом C-совместимый LCG
//                        multinomial sample (Round 15.2: НЕ std::mt19937 —
//                        bridge.c компилируется как C через CGO, std недоступен)
//
// Численная стабильность: вычитаем max перед exp() чтобы избежать overflow
// (классический log-sum-exp trick).
//
// Determinism: при seed=0 используем time-based seed (через time());
// при seed!=0 — фиксированный seed для reproducible tests.
//
// LCG: x_{n+1} = (a*x_n + c) mod 2^32, a=1664525, c=1013904223
// (Numerical Recipes constants). Достаточно для multinomial sampling
// (нам не нужен криптостойкий RNG).
static uint32_t lcg_state = 0;

static void lcg_seed(uint32_t seed) {
    lcg_state = seed ? seed : (uint32_t)time(NULL);
}

static uint32_t lcg_next(void) {
    // unsigned overflow в C — defined behavior (modulo 2^32).
    lcg_state = 1664525U * lcg_state + 1013904223U;
    return lcg_state;
}

static float lcg_random_float(void) {
    // [0.0, 1.0). Конвертируем uint32 → [0, 1) путём деления на 2^32.
    // Используем double для точности (float round-off может давать
    // значение 1.0 на крае, что сломает cumulative sum check).
    return (float)((double)lcg_next() / (double)4294967296.0);
}

int32_t bridge_sample_token(
    const float* logits,
    int32_t n_vocab,
    float temperature,
    uint32_t seed
) {
    if (logits == NULL || n_vocab <= 0) {
        return -1;
    }

    // Шаг 1: greedy argmax baseline.
    // Также находим max для log-sum-exp.
    int32_t best_idx = 0;
    float best_val = logits[0];
    float max_val = logits[0];
    for (int32_t i = 1; i < n_vocab; i++) {
        if (logits[i] > best_val) {
            best_val = logits[i];
            best_idx = i;
        }
        if (logits[i] > max_val) {
            max_val = logits[i];
        }
    }

    // Если temperature <= 0 — возвращаем argmax (deterministic).
    if (temperature <= 0.0f) {
        return best_idx;
    }

    // Шаг 2: temperature scaling + softmax.
    // probs[i] = exp((logits[i] - max) / temperature)
    // sum = sum(probs)
    // normalized[i] = probs[i] / sum
    const float inv_t = 1.0f / temperature;
    double sum_exp = 0.0;
    // Аллоцируем probs на стеке (для n_vocab=150K = 600KB — слишком много для стека,
    // делаем через malloc).
    float* probs = (float*)malloc((size_t)n_vocab * sizeof(float));
    if (probs == NULL) {
        // Fallback на greedy при OOM.
        return best_idx;
    }
    for (int32_t i = 0; i < n_vocab; i++) {
        probs[i] = expf((float)((logits[i] - max_val) * (double)inv_t));
        sum_exp += (double)probs[i];
    }
    if (sum_exp <= 0.0 || !isfinite(sum_exp)) {
        // Defensive: если все probs = 0 (крайне маловероятно) — fallback на greedy.
        free(probs);
        return best_idx;
    }
    const float inv_sum = (float)(1.0 / sum_exp);
    for (int32_t i = 0; i < n_vocab; i++) {
        probs[i] *= inv_sum;
    }

    // Шаг 3: multinomial sampling.
    // Round 15.2: C-совместимый LCG (см. helpers выше). bridge.c
    // компилируется как C через CGO — std::mt19937/random_device
    // недоступны. LCG даёт reproducible multinomial sampling.
    lcg_seed(seed);
    float r = lcg_random_float();

    // Cumulative distribution — sample по кумулятивной сумме.
    float cumsum = 0.0f;
    int32_t sampled = n_vocab - 1; // fallback на last token
    for (int32_t i = 0; i < n_vocab; i++) {
        cumsum += probs[i];
        if (r < cumsum) {
            sampled = i;
            break;
        }
    }

    free(probs);
    return sampled;
}

// bridge_token_is_eog — Round 15.2 (2026-07-30): correct EOG detection.
//
// Заменяет heuristic isEOGToken(t) := t==1 || t==2 (Round 15.1) на
// llama_vocab_is_eog (правильная проверка EOS/EOT/etc для текущей модели).
// Round 15.1 heuristic работал для Qwen3/Llama где EOG tokens = 1 или 2,
// но не для моделей с другим vocab (gemma-4, mistral, и т.п.).
//
// Использует правильную vocab-aware проверку через llama_vocab_is_eog.
int32_t bridge_token_is_eog(ModelHandle model, int32_t token) {
    if (model == NULL) {
        return -1;
    }
    InternalModel* im = (InternalModel*)model;
    const struct llama_vocab* vocab = llama_model_get_vocab(im->model);
    if (vocab == NULL) {
        return -1;
    }
    // llama_vocab_is_eog возвращает true для EOS, EOT, и любых других
    // токенов которые модель обучена считать "end of generation".
    // Также учитывает EOG sequence (multitoken EOG для некоторых моделей).
    if (llama_vocab_is_eog(vocab, (llama_token)token)) {
        return 1;
    }
    return 0;
}

// bridge_batched_decode — Round 15.1: один decode для N sequences.
//
// R909: не собираем deprecated llama_batch вручную. Используем официальный
// C API llama_batch_ext + llama_process (см. c/llama.cpp/include/llama.h).
// llama.cpp НЕ разбивает большой llama_batch сам: llama_context::decode()
// содержит GGML_ASSERT(n_tokens_all <= cparams.n_batch)
// (c/llama.cpp/src/llama-context.cpp). В C++ common-библиотеке есть
// common_batch::get_sub_batch (c/llama.cpp/common/common.h), но это только
// контейнер для нарезки одного caller-owned batch; планирование между
// сессиями (кому сколько токенов, generation-first) остаётся в Go
// BatchedScheduler. Сюда Go присылает уже готовый чанк <= n_batch, а
// llama_batch_ext дополнительно сам контролирует вместимость: add_token
// возвращает -1 при переполнении.
//
// Поток:
//  1. Validate args (model, sequences, logits_out, n_vocab).
//  2. Посчитать total_tokens и проверить n_batch guard.
//  3. Построить llama_batch_ext: tokens, pos, seq_id, output_logits.
//  4. llama_process(ctx, LLAMA_PROCESS_TYPE_DECODE, batch) — один forward pass.
//  5. Скопировать logits последнего токена каждой sequence.
//  6. llama_batch_ext_free(batch) — cleanup.
//
// Шаг 5 важен: llama.cpp экспортирует logits через llama_get_logits_ith(ctx, i),
// где i — индекс в batch (только для token с output logits). Наш batch
// выставляет output logits на ПОСЛЕДНЕМ токене каждой sequence.
static int bridge_batched_decode_impl(
    void* model,
    const struct CBridgeBatchedSeq* sequences,
    int32_t n_sequences,
    int32_t n_vocab,
    float* logits_out,
    int32_t output_all
) {
    // Validate args.
    if (model == NULL) {
        set_error("bridge_batched_decode: model is NULL");
        return -1;
    }
    if (sequences == NULL || n_sequences <= 0) {
        set_error("bridge_batched_decode: invalid sequences (NULL or n_sequences<=0)");
        return -2;
    }
    if (logits_out == NULL || n_vocab <= 0) {
        set_error("bridge_batched_decode: invalid logits_out (NULL or n_vocab<=0)");
        return -2;
    }
    InternalModel* im = (InternalModel*)model;

    // Шаг 1: validate sequences — n_tokens должен быть >= 0 (n=0 = skip).
    // Round 15.2 (2026-07-30): поддерживаем multi-token (batched prefill).
    int32_t total_tokens = 0;
    for (int32_t s = 0; s < n_sequences; s++) {
        if (sequences[s].n_tokens < 0) {
            char err_buf[256];
            snprintf(err_buf, sizeof(err_buf),
                "bridge_batched_decode: sequences[%d].n_tokens=%d (negative, invalid)",
                s, sequences[s].n_tokens);
            set_error(err_buf);
            return -2;
        }
        if (sequences[s].n_tokens > 0 && sequences[s].tokens == NULL) {
            char err_buf[192];
            snprintf(err_buf, sizeof(err_buf),
                "bridge_batched_decode: sequences[%d].tokens is NULL with n_tokens=%d",
                s, sequences[s].n_tokens);
            set_error(err_buf);
            return -2;
        }
        total_tokens += sequences[s].n_tokens;
    }

    if (total_tokens == 0) {
        // Все sequences пустые — нет чего декодить. Возвращаем success с
        // logits_out заполненным нулями (caller всё равно ничего не использует).
        memset(logits_out, 0, (size_t)n_sequences * n_vocab * sizeof(float));
        return 0;
    }

    // R909: защита от процесса-убийцы. llama.cpp делает
    // GGML_ASSERT(n_tokens_all <= cparams.n_batch) внутри llama_context::decode:
    // превышение лимита — это SIGABRT и перезапуск воркера, а не код ошибки.
    // BatchedScheduler режет prefill на чанки, но C-граница должна возвращать
    // понятную ошибку, даже если Go-планировщик когда-нибудь ошибётся или
    // появится новый вызывающий.
    if (im->ctx_n_batch > 0 && (uint32_t)total_tokens > im->ctx_n_batch) {
        char err_buf[192];
        snprintf(err_buf, sizeof(err_buf),
            "bridge_batched_decode: total_tokens=%d exceeds n_batch=%u; "
            "caller must split the prompt into chunks",
            (int)total_tokens, (unsigned)im->ctx_n_batch);
        set_error(err_buf);
        return -1;
    }

    // Шаг 2: официальный C API батча. llama_batch_ext привязан к контексту:
    // его n_tokens_max = llama_n_batch(ctx), поэтому переполнение невозможно
    // незаметно — add_token вернёт ошибку. Позиции/seq_id задаём явно.
    struct llama_batch_ext* batch = llama_batch_ext_init(im->context);
    if (batch == NULL) {
        set_error("bridge_batched_decode: llama_batch_ext_init failed");
        return -1;
    }
    for (int32_t s = 0; s < n_sequences; s++) {
        int32_t n = sequences[s].n_tokens;
        if (n <= 0) {
            continue;
        }
        for (int32_t j = 0; j < n; j++) {
            int32_t idx = llama_batch_ext_add_token(
                batch,
                (llama_seq_id)sequences[s].seq_id,
                (llama_token)sequences[s].tokens[j]
            );
            if (idx < 0) {
                char err_buf[192];
                snprintf(err_buf, sizeof(err_buf),
                    "bridge_batched_decode: llama_batch_ext_add_token failed "
                    "(seq=%d idx=%d rc=%d n_tokens=%d n_batch=%u)",
                    s, j, (int)idx, (int)total_tokens, (unsigned)im->ctx_n_batch);
                set_error(err_buf);
                llama_batch_ext_free(batch);
                return -1;
            }
            llama_pos pos = (llama_pos)(sequences[s].start_pos + j);
            if (!llama_batch_ext_set_pos(batch, idx, &pos)) {
                set_error("bridge_batched_decode: llama_batch_ext_set_pos failed");
                llama_batch_ext_free(batch);
                return -1;
            }
            if ((j == n - 1 || output_all) && !llama_batch_ext_set_output_logits(batch, idx, true)) {
                set_error("bridge_batched_decode: llama_batch_ext_set_output_logits failed");
                llama_batch_ext_free(batch);
                return -1;
            }
        }
    }

    // Шаг 3: ОДИН decode. Locking — на стороне вызывающего (Go BatchedScheduler
    // держит instance.mu, как Round 8 сделал для bridge_infer_stream).
    // Round 31 #6: abort check в batched path. Закрывает G2 — multi-slot
    // сценарий (n_parallel > 1) не имел cancel-хука до этого.
    if (atomic_load(&im->abort_requested)) {
        set_error("batched decode aborted by user");
        llama_batch_ext_free(batch);
        return BRIDGE_ERR_ABORTED;
    }
    // Round 39: ensure chat mode (cparams.embeddings=false) so llama.cpp
    // doesn't override logits on last-token-only chat batches. Free op
    // (single bool write in cparams). Idempotent — chat path always
    // sets this before decode, so even after a prior embedding call the
    // mode is back to chat.
    llama_set_embeddings(im->context, false);
    im->embeddings_mode = BRIDGE_MODE_CHAT;
    int decode_rc = llama_process(im->context, LLAMA_PROCESS_TYPE_DECODE, batch);
    if (decode_rc != 0) {
        char err_buf[160];
        snprintf(err_buf, sizeof(err_buf),
            "llama_process(DECODE) failed in bridge_batched_decode (rc=%d, n_tokens=%d)",
            decode_rc, (int)total_tokens);
        set_error(err_buf);
        llama_batch_ext_free(batch);
        return -1;
    }

    // Шаг 4: копируем logits последнего токена каждой sequence в logits_out.
    // Позиция last token sequences[s] = offset + n - 1; output logits там
    // выставлен выше. При n_tokens=1 это просто offset.
    int32_t offset = 0;
    for (int32_t s = 0; s < n_sequences; s++) {
        int32_t n = sequences[s].n_tokens;
        if (n <= 0) {
            continue;
        }
        for (int32_t j = 0; j < n; j++) {
            const int32_t logits_index = output_all ? (offset + j) : (offset + n - 1);
            const int32_t out_index = output_all ? (offset + j) : s;
            const float* src_logits = llama_get_logits_ith(im->context, logits_index);
            if (src_logits == NULL) {
                // Это не должно происходить при корректном batch, но defensive.
                memset(logits_out + out_index * n_vocab, 0, n_vocab * sizeof(float));
            } else {
                memcpy(logits_out + out_index * n_vocab, src_logits, n_vocab * sizeof(float));
            }
        }
        offset += n;
    }

    // Шаг 5: cleanup.
    llama_batch_ext_free(batch);
    return 0;
}

// Existing API: one logits row per sequence (last token only).
int bridge_batched_decode(
    void* model,
    const struct CBridgeBatchedSeq* sequences,
    int32_t n_sequences,
    int32_t n_vocab,
    float* logits_out
) {
    return bridge_batched_decode_impl(model, sequences, n_sequences, n_vocab, logits_out, 0);
}

// R1169: verify-oriented API: one logits row per batch token in batch order
// (sequences order, within sequence tokens order). Caller allocates
// sum(n_tokens) * n_vocab floats. Used by BatchedScheduler MTP to verify
// multiple draft positions.
int bridge_batched_decode_all(
    void* model,
    const struct CBridgeBatchedSeq* sequences,
    int32_t n_sequences,
    int32_t n_vocab,
    float* logits_out
) {
    return bridge_batched_decode_impl(model, sequences, n_sequences, n_vocab, logits_out, 1);
}

// ============================================================
// Структурированная ошибка (last_error_info) + мьютекс
// ============================================================
//
// last_error_info обновляется атомарно в каждой точке, где раньше просто
// вызывался set_error(). В Go-стороне её можно забрать через
// bridge_get_last_error_info() сразу после того, как bridge_infer/
// bridge_infer_stream вернул ненулевой код. Мьютекс защищает и чтение,
// и запись, потому что несколько goroutine могут одновременно дёргать
// bridge (C-функции реентрантны только если это явно поддерживается
// на уровне llama.cpp — мы исходим из сериализации).
//
// Кросс-платформенный мьютекс:
//   - Windows  → CRITICAL_SECTION (из <windows.h>)
//   - Linux/macOS/BSD → pthread_mutex_t
// В Windows мы НЕ используем pthread (MinGW не имеет pthread.h из коробки),
// в Linux/Docker — НЕ используем CRITICAL_SECTION (нет <windows.h>).
#ifdef _WIN32
#include <windows.h>
static CRITICAL_SECTION g_err_mutex;
static int g_err_mutex_initialized = 0;
static void err_mutex_lock(void) {
    if (!g_err_mutex_initialized) {
        InitializeCriticalSection(&g_err_mutex);
        g_err_mutex_initialized = 1;
    }
    EnterCriticalSection(&g_err_mutex);
}
static void err_mutex_unlock(void) {
    LeaveCriticalSection(&g_err_mutex);
}
#else
#include <pthread.h>
static pthread_mutex_t g_err_mutex = PTHREAD_MUTEX_INITIALIZER;
static void err_mutex_lock(void)   { pthread_mutex_lock(&g_err_mutex);   }
static void err_mutex_unlock(void) { pthread_mutex_unlock(&g_err_mutex); }
#endif
static BridgeErrorInfo g_last_error_info = {
    .code = BRIDGE_OK,
    .message = ""
};
// Оценочный максимум n_ctx, доступный текущей VRAM. Заполняется из bridge_load_model,
// читается bridge_check_ctx_capacity для поля max_vram_n_ctx. 0 = unknown.
static int g_max_vram_n_ctx = 0;
// R593 (2026-11-19): ВТОРОЕ число того же потолка — после вычета резерва под
// compute-buffer/graph/фрагментацию (CPPWORKER_VRAM_OVERHEAD_MB, дефолт 2048).
//
// ЗАЧЕМ. Решение владельца (2026-11-19): резерв сначала ПОКАЗАТЬ, а не применять.
// g_max_vram_n_ctx (выше) остаётся тем, что применялось и раньше — «вся свободная
// VRAM / KV на токен»; это число — «сколько осталось бы, если оставить буферам
// резерв». Живой факт, ради которого это появилось (27B/A10, 2026-11-19): мост
// сообщил max_vram_n_ctx=251254, окно подняли до 201216, после загрузки свободно
// 414 MB из 22 502, и декод промпта 33 812 токенов упал с `code 1` при измеренном
// `CUDA0 compute buffer = 316.75 MiB`.
static int g_max_vram_n_ctx_reserved = 0;
// Резерв, который был вычтен при расчёте g_max_vram_n_ctx_reserved (MB).
static int g_max_vram_n_ctx_reserve_mb = 0;
// R83 §3.2 (2026-09-26): сколько слоёв РЕАЛЬНО ушло на GPU в последнем
// bridge_load_model (= model_params.n_gpu_layers после возможного клампа
// из-за VRAM). -1 = неизвестно (load ещё не выполнялся / CUDA отсутствует).
// Читается bridge_get_last_gpu_layers — Go-сторона делает по этому числу
// emit warning о расхождении с запрошенным планом.
static int g_last_loaded_gpu_layers = -1;

static void set_error_info(int code, const char* msg,
                           int current_n_ctx, int required_n_ctx,
                           int actual_tokens, int n_predict,
                           int n_ctx_override, int max_vram_n_ctx) {
    err_mutex_lock();
    g_last_error_info.code = code;
    g_last_error_info.current_n_ctx = current_n_ctx;
    g_last_error_info.required_n_ctx = required_n_ctx;
    g_last_error_info.actual_tokens = actual_tokens;
    g_last_error_info.n_predict = n_predict;
    g_last_error_info.n_ctx_override = n_ctx_override;
    g_last_error_info.max_vram_n_ctx = max_vram_n_ctx;
    // R593: справочная пара (потолок с резервом и размер резерва) берётся из
    // глобалов, которые заполняет bridge_load_model. Отдельным параметром её не
    // передаём намеренно: у set_error_info шесть вызовов, и любой забытый аргумент
    // молча обнулил бы числа в тексте отказа (этот класс уже стоил оператору
    // «current_n_ctx=0» в ошибке — см. formatBridgeNumbers в bridge.go).
    g_last_error_info.max_vram_n_ctx_reserved = g_max_vram_n_ctx_reserved;
    g_last_error_info.max_vram_n_ctx_reserve_mb = g_max_vram_n_ctx_reserve_mb;
    if (msg != NULL) {
        strncpy(g_last_error_info.message, msg, sizeof(g_last_error_info.message) - 1);
        g_last_error_info.message[sizeof(g_last_error_info.message) - 1] = '\0';
    } else {
        g_last_error_info.message[0] = '\0';
    }
    // Параллельно обновляем legacy last_error, чтобы старый API работал
    if (msg != NULL) {
        strncpy(last_error, msg, sizeof(last_error) - 1);
        last_error[sizeof(last_error) - 1] = '\0';
    }
    err_mutex_unlock();
}

static void set_error_info_generic(const char* msg) {
    set_error_info(BRIDGE_ERR_GENERIC, msg, 0, 0, 0, 0, 0, g_max_vram_n_ctx);
}

static void clear_error_info(void) {
    err_mutex_lock();
    g_last_error_info.code = BRIDGE_OK;
    g_last_error_info.current_n_ctx = 0;
    g_last_error_info.required_n_ctx = 0;
    g_last_error_info.actual_tokens = 0;
    g_last_error_info.n_predict = 0;
    g_last_error_info.n_ctx_override = 0;
    g_last_error_info.max_vram_n_ctx = g_max_vram_n_ctx;
    g_last_error_info.message[0] = '\0';
    last_error[0] = '\0';
    err_mutex_unlock();
}

const BridgeErrorInfo* bridge_get_last_error_info(void) {
    return &g_last_error_info;
}

// check_antiprompts — проверяет накопленный output против списка antiprompts.
// Возвращает индекс совпавшего antiprompt в params->antiprompts или -1.
// Сравнение по суффиксу: если декодированная выдача заканчивается на
// antiprompt-строку, считаем что модель сгенерировала стоп-маркер
// (например, <end_of_turn> для gemma) и нужно прекращать генерацию.
static int check_antiprompts(const char* output, size_t output_len, const GenerationParams* params) {
    if (params == NULL || params->antiprompts == NULL || params->n_antiprompts <= 0 || output == NULL) {
        return -1;
    }
    for (int i = 0; i < params->n_antiprompts; i++) {
        const char* ap = params->antiprompts[i];
        if (ap == NULL) continue;
        size_t ap_len = strlen(ap);
        if (ap_len == 0 || ap_len > output_len) continue;
        if (strncmp(output + output_len - ap_len, ap, ap_len) == 0) {
            // R248 (2026-10-27): совпадение antiprompt больше не молчит.
            //
            // Живой симптом: у клиента ответ обрывается посреди фразы, а модель
            // «как будто продолжала работать» — снаружи не видно, что генерацию
            // остановила стоп-строка, встретившаяся ВНУТРИ текста (модель
            // цитирует стоп-токен, обсуждая код). Ровно этот класс дефекта был
            // у gemma-4 с "<end_of_turn>" (Round 32 #27). Теперь в лог уходит
            // какой именно литерал совпал, на какой длине и под каким индексом.
            fprintf(stderr,
                    "[bridge] antiprompt matched: ap[%d]=\"%.64s\" output_len=%zu\n",
                    i, ap, output_len);
            fflush(stderr);
            return i;
        }
    }
    return -1;
}

// find_antiprompt_anywhere — ищет ЛЮБОЙ antiprompt в буфере и возвращает позицию
// самого раннего совпадения (или -1).
//
// Отличие от check_antiprompts (проверка суффикса): маркер нового хода может
// прийти не в конце буфера, а внутри токена вместе с последующим текстом
// («<start_of_turn>model и ещё слова»). Проверка по суффиксу такой маркер не
// видит, и он уходит клиенту как часть ответа.
//
// *out_len — длина найденного маркера (нужна, чтобы отрезать его целиком).
static int find_antiprompt_anywhere(const char* buf, size_t buf_len,
                                    const GenerationParams* params,
                                    size_t* out_pos, size_t* out_len) {
    if (buf == NULL || params == NULL || params->antiprompts == NULL) {
        return -1;
    }
    size_t best = (size_t)-1;
    size_t best_len = 0;
    for (int i = 0; i < params->n_antiprompts; i++) {
        const char* ap = params->antiprompts[i];
        if (ap == NULL) continue;
        size_t ap_len = strlen(ap);
        if (ap_len == 0 || ap_len > buf_len) continue;
        for (size_t p = 0; p + ap_len <= buf_len; p++) {
            if (memcmp(buf + p, ap, ap_len) == 0) {
                if (p < best) {
                    best = p;
                    best_len = ap_len;
                }
                break;
            }
        }
    }
    if (best == (size_t)-1) {
        return -1;
    }
    if (out_pos != NULL) *out_pos = best;
    if (out_len != NULL) *out_len = best_len;
    return (int)best;
}

// trim_antiprompt_suffix — обрезает с конца output хвостовой antiprompt,
// чтобы пользователь его не увидел. Возвращает новую длину output.
static size_t trim_antiprompt_suffix(char* output, size_t output_len, int ap_index, const GenerationParams* params) {
    if (params == NULL || params->antiprompts == NULL || ap_index < 0 || ap_index >= params->n_antiprompts) {
        return output_len;
    }
    const char* ap = params->antiprompts[ap_index];
    if (ap == NULL) return output_len;
    size_t ap_len = strlen(ap);
    if (ap_len == 0 || ap_len > output_len) return output_len;
    output[output_len - ap_len] = '\0';
    return output_len - ap_len;
}

// bridge_check_ctx_capacity — pre-flight проверка, что prompt + n_predict
// помещаются в загруженный контекст (im->ctx_n_ctx). Без неё клиент получал
// загадочную ошибку «llama_decode failed for prompt batch» с неясным
// диагнозом. Теперь возвращаем внятное сообщение с указанием лимита,
// текущих значений и рекомендациями (reduce prompt, increase n_ctx, reduce
// n_predict). Учитывает n_ctx_override из params (если > 0):
//   - n_ctx_override <= im->ctx_n_ctx  → ёмкость = n_ctx_override
//   - n_ctx_override >  im->ctx_n_ctx  → код BRIDGE_ERR_N_CTX_NEEDS_RELOAD
//                                        (бэкенд может auto-reload с большим n_ctx)
//   - prompt+n_predict > n_ctx_override → код BRIDGE_ERR_PROMPT_TOO_LONG (hard error)
// Возвращает BRIDGE_OK (0) если ОК, иначе один из BRIDGE_ERR_* кодов.
static int bridge_check_ctx_capacity(InternalModel *im, const GenerationParams* params, int actual_tokens, int n_predict) {
    if (im == NULL || im->ctx_n_ctx == 0) return BRIDGE_OK;
    int n_ctx_override = (params != NULL ? params->n_ctx_override : 0);
    // R493 (2026-11-17): сверяемся с окном СЛОТА (llama_n_ctx_seq), а не только с
    // суммарным. Живой факт второго стенда: prompt 80878 при суммарном 131072 и
    // двух слотах (окно слота 65536) проходил проверку и падал уже в
    // llama_decode — generic-кодом, без чисел, без перезагрузки.
    int n_ctx_seq = 0;
    if (im->context != NULL) {
        n_ctx_seq = (int)llama_n_ctx_seq(im->context);
    }
    int per_seq = bridge_window_effective_seq((int)im->ctx_n_ctx, n_ctx_seq);
    int slot_cap = (params != NULL ? params->n_ctx_slot_cap : 0);
    int fit = bridge_window_fit_kind_with_slot_cap(actual_tokens, n_predict,
                                                   (int)im->ctx_n_ctx, n_ctx_seq,
                                                   n_ctx_override, slot_cap);
    if (fit == BRIDGE_WINDOW_FIT_RELOAD) {
        // Клиент запрашивает окно больше, чем даёт СЛОТ — нужен reload.
        int required = n_ctx_override;
        char buf[640];
        snprintf(buf, sizeof(buf),
            "requested n_ctx=%d exceeds the per-slot window=%d (n_ctx=%u, slots derived from it). "
            "Auto-reload may be possible if VRAM allows (max_vram_n_ctx=%d). "
            "Otherwise save a model profile with n_ctx=%d and reload the model "
            "(or send a smaller n_ctx in options.num_ctx)",
            n_ctx_override, per_seq, im->ctx_n_ctx, g_max_vram_n_ctx, n_ctx_override);
        set_error_info(BRIDGE_ERR_N_CTX_NEEDS_RELOAD, buf,
                       per_seq, required,
                       actual_tokens, n_predict, n_ctx_override, g_max_vram_n_ctx);
        return BRIDGE_ERR_N_CTX_NEEDS_RELOAD;
    }
    if (fit == BRIDGE_WINDOW_FIT_TOO_LONG) {
        int required = actual_tokens + n_predict + 1;
        long long total = (long long)actual_tokens + (long long)n_predict + 1;
        int effective_limit = per_seq;
        if (slot_cap > 0 && slot_cap < effective_limit) {
            effective_limit = slot_cap;
        }
        char buf[640];
        snprintf(buf, sizeof(buf),
            "prompt too long for the per-slot window: prompt_tokens=%d + n_predict=%d + 1 = %lld > "
            "limit=%d (per-slot n_ctx=%d, total n_ctx=%u, request asked for n_ctx=%d). "
            "Reduce prompt, set smaller max_tokens, or save a model profile with bigger n_ctx "
            "and reload the model",
            actual_tokens, n_predict, total, effective_limit, per_seq, im->ctx_n_ctx, n_ctx_override);
        set_error_info(BRIDGE_ERR_PROMPT_TOO_LONG, buf,
                       effective_limit, required,
                       actual_tokens, n_predict, n_ctx_override, g_max_vram_n_ctx);
        return BRIDGE_ERR_PROMPT_TOO_LONG;
    }
    return BRIDGE_OK;
}

// ============================================================
// Инициализация
// ============================================================

void bridge_init(void) {
    initialized = 1;
    printf("[bridge] initialized (v0.2.0 — real llama.cpp)\n");
}

// ============================================================
// GPU Discovery — через CUDA Runtime API
// ============================================================

#ifdef GGML_USE_CUDA
#include <cuda_runtime.h>
#include <cuda.h>
#endif

// R83 §3.2: сколько слоёв фактически ушло на GPU в последнем
// bridge_load_model. -1 = неизвестно (load не выполнялся).
int bridge_get_last_gpu_layers(void) {
    return g_last_loaded_gpu_layers;
}

int bridge_get_gpu_count(void) {
#ifdef GGML_USE_CUDA
    int count = 0;
    cudaError_t err = cudaGetDeviceCount(&count);
    if (err != cudaSuccess) {
        char buf[256];
        snprintf(buf, sizeof(buf), "cudaGetDeviceCount failed: %s", cudaGetErrorString(err));
        set_error(buf);
        return 0;
    }
    return count;
#else
    return 0;
#endif
}

int bridge_get_gpu_info(int gpu_index, GPUDeviceInfo* info) {
    if (info == NULL) return -1;
    memset(info, 0, sizeof(GPUDeviceInfo));
    info->index = gpu_index;
#ifdef GGML_USE_CUDA
    struct cudaDeviceProp prop;
    cudaError_t err = cudaGetDeviceProperties(&prop, gpu_index);
    if (err != cudaSuccess) {
        char buf[256];
        snprintf(buf, sizeof(buf), "cudaGetDeviceProperties for GPU %d failed: %s", gpu_index, cudaGetErrorString(err));
        set_error(buf);
        return -1;
    }
    strncpy(info->name, prop.name, sizeof(info->name) - 1);
    info->name[sizeof(info->name) - 1] = '\0';
    info->vram_total_mb = (uint64_t)(prop.totalGlobalMem / (1024 * 1024));

    // R83 (2026-09-29): честная свободная VRAM.
    //
    // БЫЛО: cuMemGetInfo (driver API) и, при ошибке, `vram_free_mb = vram_total_mb`.
    // Подвох в fallback: cuMemGetInfo требует ИНИЦИАЛИЗИРОВАННОГО primary-контекста.
    // Если контекста ещё нет (сразу после старта cppworker, до первой загрузки
    // модели), вызов возвращает ошибку — и мы объявляли свободным ВЕСЬ объём.
    //
    // Живой симптом (RTX 3070 8 GB, 2026-09-29): nvidia-smi показывал
    // used=1582 MiB / free=6436 MiB, а /api/gpu отдавал vramUsedMB=0,
    // vramFreeMB=8191. Планировщик (memfit) считал, что доступно 8 ГБ, и загрузка
    // падала с "cudaMalloc failed: out of memory" — оператор видел «VRAM занята,
    // но ни WebUI, ни балансер не понимают кем».
    //
    // ТЕПЕРЬ: сначала runtime API cudaMemGetInfo — он сам поднимает контекст и
    // учитывает память, занятую другими процессами на устройстве. Если и он
    // недоступен, сообщаем 0 («неизвестно»), а НЕ весь объём: завышенная оценка
    // опаснее неизвестной — она приводит к попытке загрузки, которая гарантированно
    // упадёт по OOM. Ноль трактуется выше как VRAMKnown=false (консервативный путь).
    size_t free_mem = 0, total_mem = 0;
    cudaError_t rt_err = cudaMemGetInfo(&free_mem, &total_mem);
    if (rt_err == cudaSuccess && total_mem > 0) {
        info->vram_free_mb = (uint64_t)(free_mem / (1024 * 1024));
        info->vram_free_source = 0; // runtime API
    } else {
        // Fallback на driver API — работает, если контекст уже создан llama.cpp
        // (то есть при повторном опросе после загрузки модели).
        size_t drv_free = 0, drv_total = 0;
        CUresult cu_err = cuMemGetInfo(&drv_free, &drv_total);
        if (cu_err == CUDA_SUCCESS) {
            info->vram_free_mb = (uint64_t)(drv_free / (1024 * 1024));
            info->vram_free_source = 1; // driver API
        } else {
            // Обе оценки недоступны — честно сообщаем 0, не выдаём total за free.
            info->vram_free_mb = 0;
            info->vram_free_source = 2; // неизвестно
            char buf[256];
            snprintf(buf, sizeof(buf),
                     "free VRAM unknown: cudaMemGetInfo failed (%s), cuMemGetInfo failed; "
                     "reporting 0 instead of total to avoid over-commit",
                     cudaGetErrorString(rt_err));
            set_error(buf);
        }
    }
    info->compute_capability_major = prop.major;
    info->compute_capability_minor = prop.minor;
    return 0;
#else
    set_error("GPU discovery requires CUDA build (GGML_USE_CUDA not defined)");
    return -1;
#endif
}

// ============================================================
// Загрузка модели — РЕАЛЬНАЯ через llama.cpp
// ============================================================


// Round 7: resolve_buft_by_name — resolves a buft name ("CPU" / "CUDA0" / "CUDA1" / ...)
// to a ggml_backend_buffer_type_t handle. Returns NULL for unknown names.
// The handle is cached per-name; entries with NULL handle are skipped at override-build time.

struct ggml_backend_buffer_type * resolve_buft_by_name(const char *name) {
    if (name == NULL || name[0] == 0) return NULL;
    if (strcmp(name, "CPU") == 0) {
        return ggml_backend_cpu_buffer_type();
    }
    if (strncmp(name, "CUDA", 4) == 0) {
        int idx = 0;
        if (name[4] >= '0' && name[4] <= '9') idx = atoi(name + 4);
        if (idx >= 0 && idx < (int)ggml_backend_dev_count()) {
            return ggml_backend_dev_buffer_type(ggml_backend_dev_get(idx));
        }
    }
    for (size_t i = 0; i < ggml_backend_dev_count(); ++i) {
        ggml_backend_dev_t dev = ggml_backend_dev_get(i);
        ggml_backend_buffer_type_t buft = ggml_backend_dev_buffer_type(dev);
        if (buft != NULL && ggml_backend_buft_name(buft) != NULL &&
            strcmp(ggml_backend_buft_name(buft), name) == 0) {
            return buft;
        }
    }
    return NULL;
}

// ============================================================
// S1 (2026-10-11): RPC-узлы раскладки слоями между машинами
// ============================================================
//
// ЗАЧЕМ. `split_mode=layer` распределяет слои между устройствами, которые
// llama.cpp видит в МОМЕНТ СОЗДАНИЯ модели. Удалённые GPU появляются в списке
// устройств только после регистрации rpc-сервера, поэтому регистрация обязана
// произойти до `llama_model_load_from_file`. Иначе раскладка молча посчитается
// локально: оператор уверен, что распределил, а вторая машина простаивает —
// исход хуже честной ошибки, потому что выглядит как успех.
//
// ПОЧЕМУ через реестр, а не прямым вызовом `ggml_backend_rpc_add_server`:
// прямой вызов — это символ, которого НЕТ в сборке llama.cpp без
// `-DGGML_RPC=ON`, и мост перестал бы линковаться вовсе (в т.ч. в сборке под
// CPU). Через реестр отсутствие RPC обнаруживается в рантайме и превращается в
// понятное сообщение, а не в ошибку линковки.
typedef ggml_backend_reg_t (* bridge_rpc_add_server_fn)(const char * endpoint);

// bridge_collect_device_list — общая часть: зарегистрировать RPC-узлы и собрать
// массив устройств раскладки (локальные не-CPU первыми, затем удалённые).
//
// out_devices  — malloc'ed NULL-terminated массив (как требует
//                llama_model_params.devices); caller освобождает через free().
// out_remote   — malloc'ed массив флагов «устройство удалённое», той же длины
//                (может быть NULL, если вызывающему флаги не нужны).

// R218: быстрый TCP-тест узла раскладки (без отправики данных).
//
// Возвращает 1 — порт принимает соединения, 0 — нет/ошибка/таймаут.
// Нужен ДО ggml_backend_rpc_add_server: connect внутри llama.cpp блокирующий и
// без таймаута, а на недоступном хосте это десятки секунд ожидания (и GGML_ABORT
// в llama.cpp, если узел пропал между проверкой и подключением).
static int bridge_rpc_tcp_probe(const char * endpoint, int timeout_ms) {
    if (endpoint == NULL || endpoint[0] == '\0') return 0;
    char host[256];
    char port[16];
    const char * colon = strrchr(endpoint, ':');
    if (colon == NULL || colon == endpoint) return 0;
    size_t host_len = (size_t)(colon - endpoint);
    if (host_len >= sizeof(host)) return 0;
    memcpy(host, endpoint, host_len);
    host[host_len] = '\0';
    snprintf(port, sizeof(port), "%s", colon + 1);

    struct addrinfo hints;
    memset(&hints, 0, sizeof(hints));
    hints.ai_family = AF_INET;
    hints.ai_socktype = SOCK_STREAM;
    struct addrinfo * res = NULL;
    if (getaddrinfo(host, port, &hints, &res) != 0 || res == NULL) {
        return 0;
    }
    int ok = 0;
    for (struct addrinfo * ai = res; ai != NULL && !ok; ai = ai->ai_next) {
        int fd = socket(ai->ai_family, ai->ai_socktype, ai->ai_protocol);
        if (fd < 0) continue;
#ifdef _WIN32
        u_long nonblock = 1;
        ioctlsocket(fd, FIONBIO, &nonblock);
#else
        int flags = fcntl(fd, F_GETFL, 0);
        fcntl(fd, F_SETFL, flags | O_NONBLOCK);
#endif
        int rc = connect(fd, ai->ai_addr, (int) ai->ai_addrlen);
        if (rc == 0) {
            ok = 1;
        } else {
#ifdef _WIN32
            int err = WSAGetLastError();
            int in_progress = (err == WSAEWOULDBLOCK);
#else
            int err = errno;
            int in_progress = (err == EINPROGRESS);
#endif
            if (in_progress) {
                fd_set wset;
                FD_ZERO(&wset);
                FD_SET(fd, &wset);
                struct timeval tv;
                tv.tv_sec = timeout_ms / 1000;
                tv.tv_usec = (timeout_ms % 1000) * 1000;
#ifdef _WIN32
                int sel = select(0, NULL, &wset, NULL, &tv);
#else
                int sel = select(fd + 1, NULL, &wset, NULL, &tv);
#endif
                if (sel > 0) {
                    int so_err = 0;
#ifdef _WIN32
                    int so_len = (int) sizeof(so_err);
#else
                    socklen_t so_len = sizeof(so_err);
#endif
                    if (getsockopt(fd, SOL_SOCKET, SO_ERROR, (char *) &so_err, &so_len) == 0 && so_err == 0) {
                        ok = 1;
                    }
                }
            }
        }
        // R862: RST-закрытие (SO_LINGER=0). Занятый rpc-server не вызывает
        // accept, поэтому запись пробы навсегда занимала бы его accept-очередь
        // (backlog = 1), и следующие connect висели до таймаута — живой узел
        // выглядел мёртвым (живой прогон: 503 rpc_node_unreachable при здоровой
        // раскладке). RST убирает запись из очереди.
        {
            struct linger lg;
            lg.l_onoff = 1;
            lg.l_linger = 0;
            setsockopt(fd, SOL_SOCKET, SO_LINGER, (const char *) &lg, (socklen_t) sizeof(lg));
        }
#ifdef _WIN32
        closesocket(fd);
#else
        close(fd);
#endif
    }
    freeaddrinfo(res);
    return ok;
}

static ggml_backend_dev_t * bridge_collect_device_list(
    const ModelConfig * config, int * out_len, int ** out_remote
) {
    if (out_len != NULL) *out_len = 0;
    if (out_remote != NULL) *out_remote = NULL;
    if (config == NULL || config->rpc_endpoints_len <= 0) return NULL;

    ggml_backend_reg_t rpc_reg = ggml_backend_reg_by_name("RPC");
    if (rpc_reg == NULL) {
        fprintf(stderr,
            "[bridge] RPC: запрошено узлов %d, но бэкенд RPC не собран в этой сборке "
            "llama.cpp (нужен -DGGML_RPC=ON) — раскладка по сети невозможна\n",
            config->rpc_endpoints_len);
        return NULL;
    }
    bridge_rpc_add_server_fn add_server = (bridge_rpc_add_server_fn)
        ggml_backend_reg_get_proc_address(rpc_reg, "ggml_backend_rpc_add_server");
    if (add_server == NULL) {
        fprintf(stderr,
            "[bridge] RPC: реестр RPC есть, но ggml_backend_rpc_add_server в нём недоступен\n");
        return NULL;
    }

    // Локальные не-CPU устройства идут ПЕРВЫМИ: main_gpu и tensor_split
    // считаются по порядку этого массива, и мастер обязан остаться нулевым —
    // иначе «мастер» окажется на удалённой машине.
    size_t cap = ggml_backend_dev_count() + (size_t) config->rpc_endpoints_len * 4 + 1;
    ggml_backend_dev_t * devices = (ggml_backend_dev_t *) malloc(cap * sizeof(ggml_backend_dev_t));
    int * remote = NULL;
    if (out_remote != NULL) {
        remote = (int *) malloc(cap * sizeof(int));
    }
    if (devices == NULL || (out_remote != NULL && remote == NULL)) {
        fprintf(stderr, "[bridge] RPC: не удалось выделить массив устройств\n");
        free(devices);
        free(remote);
        return NULL;
    }
    size_t n = 0;
    for (size_t i = 0; i < ggml_backend_dev_count() && n < cap - 1; ++i) {
        ggml_backend_dev_t dev = ggml_backend_dev_get(i);
        if (dev == NULL) continue;
        if (ggml_backend_dev_type(dev) == GGML_BACKEND_DEVICE_TYPE_CPU) continue;
        devices[n] = dev;
        if (remote != NULL) remote[n] = 0;
        ++n;
    }

    int connected = 0;
    for (int i = 0; i < config->rpc_endpoints_len; ++i) {
        const char * endpoint = config->rpc_endpoints[i];
        if (endpoint == NULL || endpoint[0] == '\0') continue;
        // R218: недоступный узел не отдаём в llama.cpp — там connect блокирующий,
        // а ошибка подключения в старых сборках вообще GGML_ABORT'ит процесс.
        if (!bridge_rpc_tcp_probe(endpoint, 700)) {
            fprintf(stderr, "[bridge] RPC: узел %s недоступен (TCP), пропускаем\n", endpoint);
            continue;
        }
        ggml_backend_reg_t reg = add_server(endpoint);
        if (reg == NULL) {
            fprintf(stderr, "[bridge] RPC: узел %s НЕ подключён\n", endpoint);
            continue;
        }
        size_t dev_count = ggml_backend_reg_dev_count(reg);
        for (size_t d = 0; d < dev_count && n < cap - 1; ++d) {
            devices[n] = ggml_backend_reg_dev_get(reg, d);
            if (devices[n] != NULL) {
                bridge_rpc_map_record(ggml_backend_dev_name(devices[n]), endpoint);
            }
            if (remote != NULL) remote[n] = 1;
            ++n;
        }
        ++connected;
        fprintf(stderr, "[bridge] RPC: узел %s подключён, его устройств: %zu\n", endpoint, dev_count);
        // R369 (2026-11-01): ЧТО ИМЕННО отдал удалённый узел.
        //
        // ЖИВОЙ ВОПРОС (двухузловой стенд). Раскладка «легла» — в логе
        // `layer N assigned to device RPC0` и `RPC0[...] model buffer size =
        // 1251 MiB`, — но VRAM донора не менялась (1090 MiB и до, и во время
        // генерации), а скорость падала с 31–36 до 3.2 tok/s. Причина не в
        // балансере и не в раскладке, а в ТИПЕ удалённого устройства: если
        // rpc-server поднят без CUDA, он регистрирует CPU-устройство, и «слои на
        // RPC0» считаются на процессоре донора, хотя со стороны это выглядит как
        // GPU (`using device RPC0 ... 7033 MiB free` — это свободная RAM, а не
        // VRAM).
        //
        // Раньше в логе был только счётчик устройств, поэтому отличить «донор
        // отдал GPU» от «донор отдал CPU» было нельзя — и выводы о причине
        // медленности делались по догадкам. Печатаем имя, тип и память каждого
        // удалённого устройства: строка type=CPU/GPU и есть ответ.
        for (size_t d = 0; d < dev_count; ++d) {
            ggml_backend_dev_t dv = ggml_backend_reg_dev_get(reg, d);
            if (dv == NULL) {
                continue;
            }
            struct ggml_backend_dev_props props;
            memset(&props, 0, sizeof(props));
            ggml_backend_dev_get_props(dv, &props);
            const char * kind = "unknown";
            switch (props.type) {
                case GGML_BACKEND_DEVICE_TYPE_CPU:   kind = "CPU";   break;
                case GGML_BACKEND_DEVICE_TYPE_GPU:   kind = "GPU";   break;
                case GGML_BACKEND_DEVICE_TYPE_IGPU:  kind = "IGPU";  break;
                case GGML_BACKEND_DEVICE_TYPE_ACCEL: kind = "ACCEL"; break;
                case GGML_BACKEND_DEVICE_TYPE_META:  kind = "META";  break;
            }
            const char * dev_name = (props.name != NULL && props.name[0] != '\0') ? props.name : "?";
            fprintf(stderr,
                    "[bridge] RPC: %s устройство %zu: name='%s' type=%s free=%zu MiB total=%zu MiB\n",
                    endpoint, d, dev_name, kind,
                    props.memory_free / (1024 * 1024),
                    props.memory_total / (1024 * 1024));
        }
    }

    if (connected == 0) {
        fprintf(stderr,
            "[bridge] RPC: ни один из %d узлов не подключился — грузим только на локальные устройства\n",
            config->rpc_endpoints_len);
        free(devices);
        free(remote);
        return NULL;
    }
    devices[n] = NULL;  // контракт llama_model_params.devices
    if (out_len != NULL) *out_len = (int) n;
    if (out_remote != NULL) *out_remote = remote;
    fprintf(stderr, "[bridge] RPC: устройств в раскладке %zu (локальные + удалённые)\n", n);
    return devices;
}

// bridge_collect_rpc_devices — массив устройств для llama_model_load_from_file.
static ggml_backend_dev_t * bridge_collect_rpc_devices(
    const ModelConfig * config, int * out_len
) {
    // R901: новый load — новая карта RPC-устройство → endpoint.
    bridge_rpc_map_reset();
    return bridge_collect_device_list(config, out_len, NULL);
}

// bridge_collect_devices — список устройств раскладки для планировщика (Go).
//
// Отдельная точка входа нужна потому, что планировщик принимает решение о числе
// слоёв (memfit) и пропорциях tensor_split ДО загрузки модели: он обязан видеть
// свободную память удалённых узлов, иначе считает ёмкость только по локальной
// карте и урезает план так, что удалённый узел простаивает.
// bridge_collect_local_gpu_names — R901: имена локальных GPU для rpc-server -d.
// Не зависит от RPC-конфига: донору нужен собственный GPU + CPU для раздачи
// RAM. Формат — по одной строке на устройство, только не-CPU типы.
int bridge_collect_local_gpu_names(char * out, int out_stride, int max) {
    if (out == NULL || out_stride <= 0 || max <= 0) return 0;
    // До backend.NewBackend реестр устройств может быть ещё не загружен;
    // llama_backend_init делает это же перед перечислением.
    if (ggml_backend_reg_count() == 0) {
        ggml_backend_load_all();
    }
    int written = 0;
    size_t n = ggml_backend_dev_count();
    for (size_t i = 0; i < n && written < max; ++i) {
        ggml_backend_dev_t dev = ggml_backend_dev_get(i);
        if (dev == NULL) continue;
        if (ggml_backend_dev_type(dev) == GGML_BACKEND_DEVICE_TYPE_CPU) continue;
        const char * name = ggml_backend_dev_name(dev);
        if (name == NULL || name[0] == '\0') continue;
        snprintf(out + (size_t) written * (size_t) out_stride, (size_t) out_stride, "%s", name);
        ++written;
    }
    return written;
}

int bridge_collect_devices(const ModelConfig * config, BridgeDeviceInfo * out, int max) {
    if (out == NULL || max <= 0) return 0;
    int n = 0;
    int * remote = NULL;
    ggml_backend_dev_t * devices = bridge_collect_device_list(config, &n, &remote);
    if (devices == NULL) return 0;

    int written = 0;
    for (int i = 0; i < n && written < max; ++i) {
        ggml_backend_dev_t dev = devices[i];
        if (dev == NULL) continue;
        BridgeDeviceInfo * info = &out[written];
        memset(info, 0, sizeof(*info));
        const char * name = ggml_backend_dev_name(dev);
        if (name != NULL) {
            snprintf(info->name, sizeof(info->name), "%s", name);
        }
        info->dev_type = (int) ggml_backend_dev_type(dev);
        info->is_remote = (remote != NULL) ? remote[i] : 0;
        size_t free_bytes = 0;
        size_t total_bytes = 0;
        ggml_backend_dev_memory(dev, &free_bytes, &total_bytes);
        info->memory_free = free_bytes;
        info->memory_total = total_bytes;
        ++written;
    }
    free(devices);
    free(remote);
    return written;
}


// ============================================================
// R83 §3.2 (2026-09-26): C-сторона не отдаёт в llama.cpp план,
// который заведомо не помещается
// ============================================================
//
// ЗАЧЕМ. До R83 bridge_load_model отвечал на «VRAM кончилась» только
// предупреждением в лог ([bridge] WARNING: VRAM insufficient ...) — план
// всё равно уходил в llama.cpp, и веса + KV-cache аллоцировались в
// переподписке. Наблюдённый исход: `malloc(): unaligned tcache chunk
// detected` → glibc abort() → SIGABRT → рестарт контейнера
// (OOMKilled=false, см. docs/plans/archive/2026-09-25-handoff-r83-next-session.md §1).
//
// ПРИНЦИП (страховка, а не замена планировщика):
//   * раскладку слоёв планирует Go-сторона (internal/memfit);
//   * C-сторона проверяет ФАКТЫ и только там, где они уже известны:
//     после llama_model_load_from_file и ДО llama_init_from_model (именно там
//     аллоцируется KV-cache). Если в свободной VRAM не помещается даже один
//     токен KV — загрузка отклоняется (BRIDGE_ERR_GPU_OOM) с числами, модель
//     освобождается, аллокации в переподписке не происходит;
//   * числа KV берутся от планировщика (config->kv_layers / kv_head_dim) —
//     рекуррентные слои KV не хранят, head_dim KV = attention.key_length;
//   * пред-загрузочного клампа gpu_layers здесь СОЗНАТЕЛЬНО нет: до загрузки
//     известен только размер файла, а не per-tensor размеры, поэтому эвристика
//     «влезает доля free/файл» резала бы корректный partial offload (16.4 GB
//     модель на 8 GB карте — норма). Это зафиксировано живым замером: см.
//     CHANGELOG 0.5.43.

// R83 §3.2: получить свободную VRAM текущего CUDA-устройства в байтах.
// Возвращает false, если CUDA недоступна или запрос не удался.
static bool r83_cuda_free_vram_bytes(unsigned long long* out_free) {
#ifdef GGML_USE_CUDA
    size_t free_bytes = 0, total_bytes = 0;
    if (cuMemGetInfo(&free_bytes, &total_bytes) != CUDA_SUCCESS) {
        return false;
    }
    if (out_free != NULL) *out_free = (unsigned long long)free_bytes;
    return true;
#else
    (void)out_free;
    return false;
#endif
}

// 

// R215 (2026-10-21): реестр прогресса загрузок - путь модели -> процент весов.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ РЕЕСТР, А НЕ handle. Go-сторона читает прогресс из другой
// горутины, пока загрузка идёт. На пути ошибки мост освобождает InternalModel
// (и ранний handle становится невалидным), поэтому чтение прогресса по
// указателю было бы use-after-free. Здесь живёт только строка пути и атомарный
// процент: читатель приходит со строкой и никогда не трогает память инстанса.
#define BRIDGE_LOAD_PROGRESS_SLOTS 4

typedef struct {
    int        active;
    char       path[512];
    atomic_int pct;
} bridge_load_progress_slot;

static bridge_load_progress_slot g_load_progress[BRIDGE_LOAD_PROGRESS_SLOTS];

// Тот же приём, что у g_err_mutex: mutex нужен только для поиска/занятия слота
// и для записи пути, процент пишется атомарно без него.
static void progress_registry_lock(void)   { err_mutex_lock(); }
static void progress_registry_unlock(void) { err_mutex_unlock(); }

static int load_progress_register(const char* path) {
    int idx = -1;
    progress_registry_lock();
    for (int i = 0; i < BRIDGE_LOAD_PROGRESS_SLOTS; ++i) {
        if (!g_load_progress[i].active) {
            idx = i;
            break;
        }
    }
    if (idx < 0) {
        // Все слоты заняты: значит Go-сторона не сняла прошлые загрузки. Берём
        // нулевой и говорим об этом - прогресс важнее, чем аккуратность реестра.
        idx = 0;
        fprintf(stderr, "[bridge] load progress registry full, reusing slot 0\n");
    }
    g_load_progress[idx].active = 1;
    snprintf(g_load_progress[idx].path, sizeof(g_load_progress[idx].path), "%s", path ? path : "");
    atomic_store(&g_load_progress[idx].pct, 0);
    progress_registry_unlock();
    return idx;
}

static int load_progress_find(const char* path) {
    int idx = -1;
    if (path == NULL || path[0] == '\0') return -1;
    progress_registry_lock();
    for (int i = 0; i < BRIDGE_LOAD_PROGRESS_SLOTS; ++i) {
        if (g_load_progress[i].active && strcmp(g_load_progress[i].path, path) == 0) {
            idx = i;
            break;
        }
    }
    progress_registry_unlock();
    return idx;
}

static void load_progress_unregister(const char* path) {
    if (path == NULL || path[0] == '\0') return;
    progress_registry_lock();
    for (int i = 0; i < BRIDGE_LOAD_PROGRESS_SLOTS; ++i) {
        if (g_load_progress[i].active && strcmp(g_load_progress[i].path, path) == 0) {
            g_load_progress[i].active = 0;
            break;
        }
    }
    progress_registry_unlock();
}

// R215 (2026-10-21): ОТМЕНА ЗАГРУЗКИ НА ЛЕТУ.
//
// llama.cpp умеет прерывать llama_model_load_from_file: если progress_callback
// вернул false, чтение весов останавливается (llama-model-loader.cpp), а
// load_from_file_impl САМ освобождает частично загруженную модель (включая
// буферы на узлах раскладки) и возвращает NULL. До R215 мост callback не
// передавал, поэтому отмена (unload force, обрыв клиента, таймаут) отрабатывала
// только ПОСЛЕ возврата загрузки: веса уже лежали на GPU мастера и узлов и
// держали VRAM всё время чтения файла.
//
// Callback также отдаёт реальный прогресс: Go-сторона показывает его оператору
// (вместо «грузится, сколько - неизвестно»), а мост печатает шаг кратно 10%,
// чтобы по логу было видно, на чём загрузка остановилась.
static bool bridge_load_progress_cb(float progress, void* user_data) {
    InternalModel* im = (InternalModel*) user_data;
    if (im == NULL) {
        return true;
    }
    int pct = (int) (progress * 100.0f);
    if (pct < 0) pct = 0;
    if (pct > 100) pct = 100;
    atomic_store(&im->load_progress_pct, pct);
    if (im->progress_slot >= 0 && im->progress_slot < BRIDGE_LOAD_PROGRESS_SLOTS) {
        atomic_store(&g_load_progress[im->progress_slot].pct, pct);
    }
    if (pct >= im->load_progress_logged + 10) {
        im->load_progress_logged = pct - (pct % 10);
        fprintf(stderr, "[bridge] load progress %d%%\n", im->load_progress_logged);
    }
    if (atomic_load(&im->load_abort_requested)) {
        fprintf(stderr, "[bridge] load cancelled at %d%% (progress callback)\n", pct);
        return false;
    }
    return true;
}

ModelHandle bridge_load_model(const ModelConfig* config, char** error_msg, ModelHandle* out_handle) {
    if (!initialized) {
        set_error("bridge not initialized");
        if (error_msg) *error_msg = strdup(last_error);
        if (out_handle) *out_handle = NULL;  // R60.57 follow-up: safety, не оставляем stale
        return NULL;
    }

    if (config == NULL || config->model_path == NULL) {
        set_error("model_path is required");
        if (error_msg) *error_msg = strdup(last_error);
        if (out_handle) *out_handle = NULL;
        return NULL;
    }

    // R1143: MTP MVP is single-sequence. R1177 keeps the hard guard unless the
    // operator explicitly enabled the BatchedScheduler parallel-MTP gate; in
    // that case the helper is created with n_seq=n_parallel and the Go
    // scheduler owns draft/verify/accept.
    if (config->load_mtp != 0 && config->n_parallel > 1 && config->mtp_parallel == 0) {
        set_error("MTP requires n_parallel<=1 unless CPPWORKER_ENABLE_MTP_PARALLEL is enabled");
        if (error_msg) *error_msg = strdup(last_error);
        if (out_handle) *out_handle = NULL;
        return NULL;
    }

    printf("[bridge] loading model: %s (ctx=%d, batch=%d, threads=%d, gpu_layers=%d)\n",
           config->model_path, config->n_ctx, config->n_batch,
           config->n_threads, config->n_gpu_layers);

    // R60.57 (2026-09-13): allocate InternalModel EARLY so its load_abort_requested
    // atomic flag is reachable via bridge_request_load_abort throughout the entire
    // load. Без ранней аллокации checkpoints могут проверять флаг только ПОСЛЕ
    // populate im — а это уже после VRAM estimation (то есть не отменяет
    // зависший llama_model_load_from_file).
    //
    // malloc + memset вместо calloc — чтобы atomic_init был вызван на
    // формально-uninitialized atomic (C11: "atomic_init ... shall not be applied
    // to an atomic object initialized other than by means of the atomic_init").
    // calloc заполняет нулями, но это не эквивалентно C11-init для atomic типов.
    InternalModel *im = (InternalModel *)malloc(sizeof(InternalModel));
    if (im == NULL) {
        set_error("out of memory (InternalModel)");
        if (error_msg) *error_msg = strdup(last_error);
        if (out_handle) *out_handle = NULL;
        return NULL;
    }
    memset(im, 0, sizeof(InternalModel));
    // R215: memset обнуляет progress_slot, а "нет слота" - это -1.
    im->progress_slot = -1;
    // R60.57: init atomic flags. 0 = "не aborted" по дефолту. atomic_init —
    // единственная функция, которую можно вызывать на uninitialized atomic
    // (до этого любое обращение — UB). Должна быть вызвана ровно один раз
    // перед первым atomic_load/atomic_store.
    atomic_init(&im->abort_requested, 0);
    atomic_init(&im->load_abort_requested, 0);
    atomic_init(&im->load_progress_pct, 0);

    // R60.57 follow-up (2026-09-13): expose early-allocated handle to caller
    // BEFORE any blocking C call. Это критично для Go-side watcher pattern:
    // cppworker spawn goroutine которая на ctx.Done() вызывает
    // bridge_request_load_abort(handle). Без early expose handle доступен
    // Go только ПОСЛЕ возврата bridge_load_model — что делает abort
    // фактически no-op во время load.
    //
    // Семантика:
    //   - out_handle != NULL: *out_handle = (ModelHandle)im сразу после init
    //   - out_handle == NULL: legacy behaviour (handle доступен после return)
    //
    // В error paths где im освобождается — *out_handle сбрасывается в NULL
    // ПЕРЕД free(), чтобы watcher не держал dangling pointer.
    if (out_handle != NULL) {
        *out_handle = (ModelHandle)im;
    }

    // Параметры загрузки модели
    struct llama_model_params model_params = llama_model_default_params();
    model_params.n_gpu_layers = config->n_gpu_layers;
    // R1142: MTP-слои загружаются только по явному запросу operator'а.
    if (config->load_mtp != 0) {
        model_params.load_mtp = true;
    }
    if (config->main_gpu >= 0) {
        model_params.main_gpu = config->main_gpu;
    }
    // R861: load_mode — способ загрузки весов (auto/none/mmap/mlock/
    // mmap_mlock/direct_io). -1 = «не задано»: оставляем default_params
    // (AUTO, которую llama.cpp выбирает по возможностям устройства).
    if (config->load_mode >= 0) {
        model_params.load_mode = (enum llama_load_mode)config->load_mode;
        printf("[bridge] load_mode: %s\n", llama_load_mode_name(model_params.load_mode));
    }
    // Round 35d (2026-08-13): upstream llama.cpp УДАЛИЛ use_mmap/use_mlock
    // из struct llama_model_params. Теперь mmap/mlock — runtime auto-detected
    // через llama_supports_mmap() / llama_supports_mlock(). Configurable
    // через load_mode (LLAMA_LOAD_MODE_USE_MMAP) или env vars.
    // Для backward-compat: config->use_mmap/use_mlock сохранены в Config
    // (см. cppworker-defaults.json), но здесь НЕ применяются к struct.
    // To force mmap OFF вручную: use load_mode=LLAMA_LOAD_MODE_LOW или
    // установить LLAMA_LOAD_MODE в env (см. upstream llama.h).
    // (config->use_mmap / use_mlock ignored — см. comment)

    // Phase 8 P.4 (2026-07-11): multi-GPU tensor_split wiring.
    //
    // config->tensor_split (if non-NULL) — массив float[tensor_split_len] с
    // пропорциями распределения model по GPU (e.g. [0.5, 0.5] для 2 GPU).
    // Используется llama.cpp при n_gpu_layers > 0 И multi-GPU: layer split
    // mode распределяет слои между GPU пропорционально значениям массива.
    //
    // Default mode (split_mode=LLAMA_SPLIT_MODE_LAYER, value=1) — стабильный
    // pipeline parallelism. Layer split — production-ready.
    // Tensor split (LLAMA_SPLIT_MODE_TENSOR, value=3) — experimental, requires
    // NCCL + Flash Attn + dense model (NE MoE). Post-1.0.
    //
    // Если split_mode не задан в config → используем default (LAYER).
    if (config->split_mode >= 0 && config->split_mode <= 3) {
        model_params.split_mode = (enum llama_split_mode)config->split_mode;
    }
    if (config->tensor_split != NULL && config->tensor_split_len > 0) {
        model_params.tensor_split = config->tensor_split;
        fprintf(stderr,
            "[bridge] multi-GPU tensor_split: applied %d proportions [",
            config->tensor_split_len);
        for (int i = 0; i < config->tensor_split_len; i++) {
            fprintf(stderr, "%.2f%s",
                config->tensor_split[i],
                (i < config->tensor_split_len - 1) ? ", " : "");
        }
        fprintf(stderr, "], split_mode=%d\n", (int)model_params.split_mode);
    }

    // Round 7: override-tensors. If override_tensor_count > 0 we build
    // a NULL-terminated array of llama_model_tensor_buft_override and
    // attach it to model_params.tensor_buft_overrides (read by
    // llama_model_load_from_file internally).
    static struct llama_model_tensor_buft_override *buft_overrides = NULL;
    static int buft_overrides_count = 0;
    if (config->override_tensor_count > 0 &&
        config->override_tensor_patterns != NULL &&
        config->override_tensor_buft_names != NULL) {
        int n = config->override_tensor_count;
        // +1 for NULL-terminator (llama.cpp API requires).
        buft_overrides = calloc((size_t)(n + 1),
            sizeof(struct llama_model_tensor_buft_override));
        if (buft_overrides != NULL) {
            int valid = 0;
            for (int i = 0; i < n; i++) {
                const char *pat = config->override_tensor_patterns[i];
                const char *buft_name = config->override_tensor_buft_names[i];
                if (pat == NULL || pat[0] == 0) continue;
                ggml_backend_buffer_type_t buft = resolve_buft_by_name(buft_name);
                if (buft == NULL) continue;
                buft_overrides[valid].pattern = pat;
                buft_overrides[valid].buft = buft;
                ++valid;
            }
            if (valid > 0) {
                buft_overrides[valid].pattern = NULL;
                buft_overrides[valid].buft = NULL;
                model_params.tensor_buft_overrides = buft_overrides;
                buft_overrides_count = valid;
                fprintf(stderr,
                    "[bridge] override-tensors: applied %d entries\n",
                    valid);
            } else {
                free(buft_overrides);
                buft_overrides = NULL;
            }
        }
    }


    // R83 §3.2 (2026-09-26): пред-загрузочного клампа gpu_layers здесь НЕТ —
    // и это осознанно. Эвристика «влезает доля free_vram/размер_файла» режет
    // корректно спланированный memfit'ом partial offload (16.4 GB модель на
    // 8 GB карте — это норма, а не ошибка), а точных per-tensor размеров до
    // llama_model_load_from_file не существует. Решение о раскладке принимает
    // memfit (Go), а C-сторона отказывает только там, где уже знает факты:
    // после загрузки модели, до создания контекста (см. блок KV ниже).

    // S1: RPC-узлы раскладки. Регистрация обязана быть ДО создания модели —
    // см. комментарий у bridge_collect_rpc_devices: после загрузки список
    // устройств уже не изменить, и раскладка осталась бы локальной.
    int rpc_devices_len = 0;
    ggml_backend_dev_t * rpc_devices = bridge_collect_rpc_devices(config, &rpc_devices_len);
    if (rpc_devices != NULL) {
        model_params.devices = rpc_devices;
        fprintf(stderr,
            "[bridge] RPC: список устройств передан в llama_model_load_from_file (устройств %d)\n",
            rpc_devices_len);
    }

    // R215: отмена и прогресс - прямо в процессе чтения весов, а не после него.
    model_params.progress_callback = bridge_load_progress_cb;
    model_params.progress_callback_user_data = im;
    im->progress_slot = load_progress_register(config->model_path);

    // Загружаем модель
    struct llama_model *model = llama_model_load_from_file(config->model_path, model_params);
    // Массив устройств был нужен только на время загрузки: модель держит ссылки
    // на сами устройства (они глобальные), а не на массив. Освобождаем сразу
    // после вызова, чтобы покрыть free() и путь ошибки, и путь отмены.
    free(rpc_devices);
    rpc_devices = NULL;
    if (model == NULL) {
        char buf[512];
        // R215: отмена во время чтения весов - отдельный текст. llama.cpp уже
        // освободил частично загруженную модель (включая буферы на узлах
        // раскладки), поэтому «failed to load» здесь врал бы: загрузка не
        // сломалась, её остановили.
        if (atomic_load(&im->load_abort_requested)) {
            snprintf(buf, sizeof(buf),
                "model load cancelled by user (stopped at %d%% of weights)",
                atomic_load(&im->load_progress_pct));
        } else {
            snprintf(buf, sizeof(buf), "failed to load model from %s", config->model_path);
        }
        set_error(buf);
        if (error_msg) *error_msg = strdup(buf);
        // R60.57 follow-up: clear *out_handle ПЕРЕД free, чтобы watcher
        // не держал dangling pointer.
        if (out_handle) *out_handle = NULL;
        // R60.57: free early-allocated InternalModel (load failed before model).
        free(im);
        return NULL;
    }

    // R83 §3.2: запоминаем фактически применённый GPU-offload (после
    // возможного клампа выше). Go-сторона читает его через
    // bridge_get_last_gpu_layers() и логирует расхождение с запрошенным.
    g_last_loaded_gpu_layers = model_params.n_gpu_layers;
    if (g_last_loaded_gpu_layers < 0) g_last_loaded_gpu_layers = 0;

    // R60.57: CHECKPOINT A — model loaded into memory, но context ещё не создан.
    // Самое ценное место для отмены: после того как тензоры и метаданные
    // уже загружены (большая часть времени load), но до выделения KV-cache
    // и рабочих буферов контекста.
    //
    // Free partial state: llama_model_free (освобождает тензоры + vocab +
    // buft_overrides которые llama.cpp забрал через model_params.tensor_buft_overrides),
    // плюс наш im. Atomic flag остаётся в im до free — но im больше не валиден
    // после free, поэтому Go-сторона должна прекратить вызывать RequestLoadAbort
    // на этом handle (в Phase 3-4 — после bridge_load_model return NULL).
    if (atomic_load(&im->load_abort_requested)) {
        // R60.57 follow-up: clear *out_handle ПЕРЕД free.
        if (out_handle) *out_handle = NULL;
        llama_model_free(model);
        free(im);
        set_error("model load aborted by user (R60.57 checkpoint A: after llama_model_load_from_file)");
        if (error_msg) *error_msg = strdup(last_error);
        return NULL;
    }

    // Параметры контекста
    struct llama_context_params ctx_params = llama_context_default_params();
    ctx_params.n_ctx = config->n_ctx > 0 ? (uint32_t)config->n_ctx : 4096;
    ctx_params.n_batch = config->n_batch > 0 ? (uint32_t)config->n_batch : 512;
    ctx_params.n_threads = config->n_threads > 0 ? config->n_threads : 0;
    ctx_params.n_threads_batch = config->n_threads_batch > 0 ? config->n_threads_batch : 0;
// В актуальной llama.cpp (коммит 4414c04b9) llama_context_params хранит
// `flash_attn_type` (enum llama_flash_attn_type: AUTO=-1, DISABLED=0, ENABLED=1),
// а не `flash_attn` (bool). Ранний «D.6 фикс» основывался на ещё более новой
// версии, где bool появится, но в b4500+ enum сохраняется. Прямо пробрасываем
// значение: config->flash_attn_type: -1=auto (default), 0=disabled, 1=enabled.
// llama_context_default_params() уже инициализирует flash_attn_type в AUTO;
// правим только если клиент задал явно (0 или 1).
    if (config->flash_attn_type == 0) {
        ctx_params.flash_attn_type = LLAMA_FLASH_ATTN_TYPE_DISABLED;
    } else if (config->flash_attn_type > 0) {
        ctx_params.flash_attn_type = LLAMA_FLASH_ATTN_TYPE_ENABLED;
    } // else (== -1) — оставляем AUTO из default_params
    ctx_params.rope_freq_base = config->rope_freq_base > 0 ? config->rope_freq_base : 0.0f;
    ctx_params.rope_freq_scale = config->rope_freq_scale > 0 ? config->rope_freq_scale : 0.0f;

    // ============================================================
    // R861 (2026-12-07): расширенные context/model-параметры llama.cpp.
    //
    // ЗАЧЕМ. Прежний curated-набор (n_ctx/n_batch/слои/flash-attn/KV) не
    // покрывал n_ubatch, load_mode, offload_kqv, op_offload, kv_unified,
    // swa_full, no_perf, n_rs_seq, ctx_type, pooling_type и RoPE/YaRN — их
    // можно было задать только пересборкой образа. Теперь значения приходят из
    // профиля модели/WebUI (types.LlamaAdvanced → bridge.ModelConfig).
    //
    // Семантика «не задано»: int-переключатели = -1 (default_params решает
    // сам), n_ubatch/n_rs_seq/yarn_orig_ctx = 0. Ноль у n_ubatch в llama.cpp
    // означает «как n_batch», поэтому 0 честно пропускаем.
    // ============================================================
    if (config->n_ubatch > 0) {
        ctx_params.n_ubatch = (uint32_t)config->n_ubatch;
        printf("[bridge] n_ubatch: %u\n", ctx_params.n_ubatch);
    }
    if (config->ctx_type >= 0) {
        ctx_params.ctx_type = (enum llama_context_type)config->ctx_type;
    }
    if (config->pooling_type >= 0) {
        ctx_params.pooling_type = (enum llama_pooling_type)config->pooling_type;
    }
    if (config->n_rs_seq > 0) {
        ctx_params.n_rs_seq = (uint32_t)config->n_rs_seq;
        printf("[bridge] n_rs_seq: %u\n", ctx_params.n_rs_seq);
    }
    // R1142: MTP нуждается в нескольких target outputs (verify draft+1), в
    // recurrent-state слотах для отката и в n_rs_seq. Эти параметры влияют
    // только при явном load_mtp; обычная загрузка не меняется.
    if (config->load_mtp != 0) {
        int mtp_md = config->mtp_max_draft > 0 ? config->mtp_max_draft : 3;
        if (ctx_params.n_outputs_max < ctx_params.n_batch) {
            ctx_params.n_outputs_max = ctx_params.n_batch;
        }
        if (ctx_params.n_outputs_max_per_seq < (uint32_t)(mtp_md + 1)) {
            ctx_params.n_outputs_max_per_seq = (uint32_t)(mtp_md + 1);
        }
        if (ctx_params.n_rs_seq < (uint32_t)mtp_md) {
            ctx_params.n_rs_seq = (uint32_t)mtp_md;
        }
        printf("[bridge] MTP: outputs_max=%u per_seq=%u n_rs_seq=%u draft=%d\n",
               ctx_params.n_outputs_max, ctx_params.n_outputs_max_per_seq,
               ctx_params.n_rs_seq, mtp_md);
    }
    if (config->offload_kqv >= 0) {
        ctx_params.offload_kqv = config->offload_kqv != 0;
    }
    if (config->op_offload >= 0) {
        ctx_params.op_offload = config->op_offload != 0;
    }
    if (config->kv_unified >= 0) {
        ctx_params.kv_unified = config->kv_unified != 0;
    }
    if (config->swa_full >= 0) {
        ctx_params.swa_full = config->swa_full != 0;
    }
    if (config->no_perf >= 0) {
        ctx_params.no_perf = config->no_perf != 0;
    }
    // RoPE scaling: -1 = не задано (оставляем UNSPECIFIED, llama.cpp возьмёт
    // из модели). Явные 0..3 — как в enum llama_rope_scaling_type.
    if (config->rope_scaling_type >= 0) {
        ctx_params.rope_scaling_type = (enum llama_rope_scaling_type)config->rope_scaling_type;
    }
    // YaRN: llama.cpp трактует отрицательный yarn_ext_factor как «из модели»,
    // поэтому 0/дефолт не перетираем — применяем только заданные значения.
    if (config->yarn_ext_factor != 0.0f) {
        ctx_params.yarn_ext_factor = config->yarn_ext_factor;
    }
    if (config->yarn_attn_factor != 0.0f) {
        ctx_params.yarn_attn_factor = config->yarn_attn_factor;
    }
    if (config->yarn_beta_fast != 0.0f) {
        ctx_params.yarn_beta_fast = config->yarn_beta_fast;
    }
    if (config->yarn_beta_slow != 0.0f) {
        ctx_params.yarn_beta_slow = config->yarn_beta_slow;
    }
    if (config->yarn_orig_ctx > 0) {
        ctx_params.yarn_orig_ctx = (uint32_t)config->yarn_orig_ctx;
    }
    // R1115 A+: MoE expert cache is a context parameter; 0 keeps llama.cpp default.
    if (config->moe_cache_size > 0) {
        ctx_params.moe_cache_size = (size_t)config->moe_cache_size;
        ctx_params.moe_cache_cpu_share = config->moe_cache_cpu_share;
        printf("[bridge] moe_cache_size=%zu cpu_share=%.2f\n",
               (size_t)ctx_params.moe_cache_size, (double)ctx_params.moe_cache_cpu_share);
    }

    // ============================================================
    // Session 16 (2026-06-27): Parallel + KVCacheType.
    //
    // В актуальной llama.cpp (b4500+) llama_context_params::n_parallel нет;
    // есть n_seq_max (max number of sequences). Это и есть parallel slot
    // count. 0 (default в llama_context_default_params) означает 1.
    //
    // Применяем только если явно > 0 — иначе оставляем default (= 1).
    // Значения > 1 нужны для multi-slot batched generation
    // (например, OpenWebUI / Cline параллельные запросы к одной модели).
    // VRAM растёт линейно: KV-cache × n_seq_max.
    if (config->n_parallel > 0) {
        ctx_params.n_seq_max = (uint32_t)config->n_parallel;
        printf("[bridge] parallel sequences (n_seq_max): %d\n", ctx_params.n_seq_max);
    }

    // R909: планировщик обязан отправить хотя бы по одному токену на активную
    // сессию за один decode. Если оператор задал n_batch меньше n_seq_max,
    // поднимаем n_batch контекста до числа слотов — иначе очередь не сможет
    // обслужить все сессии, а guard ниже отвергнет любой корректный batched-
    // step. Обычно n_batch (512/1024) уже больше n_parallel (2..8).
    if (ctx_params.n_batch < ctx_params.n_seq_max) {
        printf("[bridge] n_batch raised to n_seq_max: requested=%u n_seq_max=%u\n",
               (unsigned)ctx_params.n_batch, (unsigned)ctx_params.n_seq_max);
        ctx_params.n_batch = ctx_params.n_seq_max;
    }

    // kv_cache_type — управление квантизацией KV-cache через (type_k, type_v).
    // Маппинг из Go (kvCacheTypeToBridgeInt):
    //   0 = default (наследуем из llama_context_default_params → F16/F16)
    //   1 = Q8_0 (-50% VRAM, минимальная потеря)
    //   2 = Q4_0 (-75% VRAM, заметная потеря на длинных контекстах)
    // [EXPERIMENTAL] в llama.cpp — может не работать на всех бэкендах.
    switch (config->kv_cache_type) {
        case 1:
            ctx_params.type_k = GGML_TYPE_Q8_0;
            ctx_params.type_v = GGML_TYPE_Q8_0;
            printf("[bridge] KV cache type: Q8_0 (-50%% VRAM)\n");
            break;
        case 2:
            ctx_params.type_k = GGML_TYPE_Q4_0;
            ctx_params.type_v = GGML_TYPE_Q4_0;
            printf("[bridge] KV cache type: Q4_0 (-75%% VRAM)\n");
            break;
        case 0:
        default:
            // default — F16/F16 из llama_context_default_params()
            break;
    }

    // Включаем поддержку эмбеддингов — без этого llama_get_embeddings() всегда
    // возвращает NULL, и bridge_get_embeddings падает с ошибкой.
    // Флаг embeddings включает запись логов в KV-cache для всех токенов prompt.
    ctx_params.embeddings = true;

    // ============================================================
    // R83 §3.2 (2026-09-26): проверка KV-cache ДО создания контекста
    // ============================================================
    // Раньше этот расчёт выполнялся ПОСЛЕ llama_init_from_model и только
    // логировал предупреждение. Проблема: KV-cache аллоцируется внутри
    // llama_init_from_model, то есть «модель не влезает» обнаруживалось
    // уже после того, как память выделена в переподписке — наблюдаемый
    // исход `malloc(): unaligned tcache chunk detected` → SIGABRT (§1).
    //
    // Теперь считаем ДО создания контекста и, если в свободной VRAM не
    // помещается даже один токен KV, отказываем: освобождаем уже
    // загруженную модель и возвращаем ошибку. Go-сторона получит
    // структурированный отказ вместо аллокации в переподписке; в
    // BridgeErrorInfo попадает max_vram_n_ctx=0.
    //
    // ВАЖНО: если KV помещается — решение не трогаем. Кламп gpu_layers
    // уже сделан memfit'ом на Go-стороне, а его оценка точнее C-оценки.
    //
    // Формула (GQA): per_token = n_kv_layers * (row_K + row_V),
    //   row = n_kv_heads * head_dim * (байт в блоке / элементов в блоке).
    //   head_dim = n_embd / n_heads  (для Qwen3.8/KV256 это attention.key_length,
    //   которое llama_model_n_embd/n_head не воспроизводит — см. R83 §1 хендоффа)
    // Считает её kv_budget.c (R590), с тестом и с типами K/V РАЗДЕЛЬНО.
    // Если данных нет (CPU-only, не CUDA) — оставляем 0 (unknown).
    // ============================================================
#ifdef GGML_USE_CUDA
    {
        size_t free_bytes = 0, total_bytes = 0;
        CUresult cu_err = cuMemGetInfo(&free_bytes, &total_bytes);
        if (cu_err == CUDA_SUCCESS) {
            int n_layers      = (int)llama_model_n_layer(model);
            int n_embd        = (int)llama_model_n_embd(model);
            int n_heads       = (int)llama_model_n_head(model);
            int n_kv_heads    = (int)llama_model_n_head_kv(model);
            uint64_t model_size_bytes = llama_model_size(model);
            int gpu_layers = model_params.n_gpu_layers;
            if (gpu_layers < 0 || gpu_layers > n_layers) gpu_layers = n_layers;

            // После загрузки модели free_bytes (cuMemGetInfo) УЖЕ отражает
            // свободную VRAM за вычетом потребления модели и начального KV-cache.
            // НЕ вычитаем модель повторно — это double-counting, который даёт
            // free_for_kv ≈ 0 на A10 (24GB) с Qwen 35B Q4_K_M (~24GB).
            int64_t free_for_kv = (int64_t)free_bytes;
            if (free_for_kv < 0) free_for_kv = 0;

            // R115 (2026-10-13): ЭКСПЕРИМЕНТ R114g УДАЛЁН — решение о памяти
            // принимается ДО вызова моста, в Go (memfit_gate.go + memory_breakdown).
            //
            // ПОЧЕМУ УДАЛЁН, А НЕ ОСТАВЛЕН. Блок расширял бюджет KV до
            // «локальная карта + свободная память RPC-узлов» и ни разу не был
            // подтверждён на живом стенде: в обоих прогонах (r114f — пропуск
            // гейта, r114g — расширенный бюджет) процесс падал в abort РАНЬШЕ
            // этой проверки, на загрузке весов, поэтому строка «R114g: бюджет KV»
            // в логе так и не появилась. Непроверенная ветка в последней линии
            // защиты опаснее её отсутствия: она либо пропускает загрузку, которая
            // упадёт в llama.cpp (r114f дал SIGABRT), либо отклоняет ту, которую
            // Go уже признал выполнимой — и тогда отказ противоречит вердикту.
            //
            // ЧТО ВМЕСТО. Бюджет с учётом RPC-узлов уже считает
            // internal/cppbackend.MemfitBudget (локальная VRAM + свободная память
            // узлов, недоступные узлы исключаются), и вердикт с раскладкой
            // уходит клиенту как 422 n_ctx_infeasible + memory_breakdown. Гейт
            // ниже остаётся тем, чем и должен быть: последней проверкой по
            // локальной карте для случая, когда вердикт уже выдан.
            //
            // ШАГ 3 (не в этом выпуске): передать в ModelConfig решение memfit
            // (usable_vram_mb), чтобы гейт сравнивал ровно то же число. Это
            // правка bridge.h + bridge.go + этой проверки и пересборка CUDA-образа,
            // поэтому делается отдельно и с проверкой на двух машинах.

            int head_dim = (n_heads > 0) ? (n_embd / n_heads) : n_embd;
            if (n_kv_heads <= 0) {
                n_kv_heads = n_heads; // fallback для MHA
            }
            if (head_dim <= 0) head_dim = 1;

            // R83 §3.2/§3.4: числа KV-кэша берём у планировщика (memfit), если он
            // их прислал. Рекуррентные (SSM) слои KV не хранят, MTP-слой в кэш не
            // входит, а head_dim KV = attention.key_length (у Qwen3.8 — 256), тогда
            // как n_embd/n_heads = 213. Наивные значения завышали KV почти в 10 раз
            // (17 673 «влезающих» токена против реальных ~175 000).
            int kv_layers = n_layers;
            if (config->kv_layers > 0) {
                if (config->kv_layers < kv_layers) kv_layers = config->kv_layers;
                if (kv_layers <= 0) kv_layers = 1;
            }
            int kv_head_dim = head_dim;
            if (config->kv_head_dim > 0 && config->kv_head_dim != kv_head_dim) {
                printf("[bridge] R83: KV head_dim из планировщика = %d "
                       "(n_embd/n_heads = %d), n_layers=%d, kv_layers=%d\n",
                       config->kv_head_dim, head_dim, n_layers, kv_layers);
                kv_head_dim = config->kv_head_dim;
            }

            // R590 (2026-11-19): арифметика KV вынесена в kv_budget.c — она
            // считается ПО ТИПАМ K и V раздельно и проверяется standalone-тестом
            // (c/bridge/tests/test_kv_budget.c), а не только на живой карте.
            //
            // ЧТО БЫЛО СЛОМАНО ЗДЕСЬ. Для f16 (дефолт, когда оператор не задал
            // kvCacheType) формула брала «32 байта на элемент» вместо «2 байта на
            // элемент» и делила на блок из 1 элемента, то есть давала row_bytes в
            // 16 раз больше. Живое подтверждение (2026-11-19, RTX 3070, 4B, KV
            // f16): мост печатал kv_per_token=2359296, а llama.cpp на той же
            // загрузке выделял 4608 MiB на 32768 ячеек = 147456 B/токен.
            // Следствие: max_vram_n_ctx для f16-моделей занижался в 16 раз, и
            // балансер видел «физический потолок» в 16 раз меньше настоящего.
            // Подробный разбор — kv_budget.h.
            kv_budget_type kv_type_k = kv_budget_type_from_ggml(ctx_params.type_k);
            kv_budget_type kv_type_v = kv_budget_type_from_ggml(ctx_params.type_v);
            kv_budget_shape kv_shape;
            kv_shape.n_kv_heads = n_kv_heads;
            kv_shape.kv_head_dim = kv_head_dim;
            kv_shape.kv_layers = kv_layers;
            int64_t kv_per_token = kv_budget_per_token(&kv_shape, kv_type_k, kv_type_v);

            // estimated_max — оценка БЕЗ clamp'а. 0 если
            // free_for_kv < kv_per_token (модель не влезает в VRAM).
            int estimated_max = 0;
            if (kv_per_token > 0) {
                estimated_max = (int)kv_budget_max_n_ctx(free_for_kv, kv_per_token);
            }
            // Верхний предел (8M токенов) для защиты от вырожденных
            // случаев (e.g. модель 1B на H100 80GB).
            if (estimated_max > 8388608) estimated_max = 8388608;

            // R593: ВТОРОЕ число — тот же потолок, но с резервом под
            // compute-buffer/graph/фрагментацию. Резерв читается из того же
            // CPPWORKER_VRAM_OVERHEAD_MB, что и Go-сторона (дефолт 2048 MB):
            // одно число, один источник, один смысл. Решение по окну это НЕ
            // меняет (решение владельца 2026-11-19: сначала «тень»), число нужно
            // оператору и в тексте ошибки, чтобы было видно, из-за чего декод
            // упёрся в память.
            int reserve_mb = kv_budget_reserve_mb(getenv("CPPWORKER_VRAM_OVERHEAD_MB"));
            long long reserve_bytes = (long long)reserve_mb * 1024LL * 1024LL;
            int estimated_max_reserved = 0;
            if (kv_per_token > 0) {
                estimated_max_reserved = (int)kv_budget_max_n_ctx_reserved(free_for_kv, reserve_bytes, kv_per_token);
            }
            if (estimated_max_reserved > 8388608) estimated_max_reserved = 8388608;

            err_mutex_lock();
            g_max_vram_n_ctx = estimated_max;
            g_last_error_info.max_vram_n_ctx = estimated_max;
            g_max_vram_n_ctx_reserved = estimated_max_reserved;
            g_last_error_info.max_vram_n_ctx_reserved = estimated_max_reserved;
            g_max_vram_n_ctx_reserve_mb = reserve_mb;
            g_last_error_info.max_vram_n_ctx_reserve_mb = reserve_mb;
            err_mutex_unlock();

            // R115 (2026-10-13): условия с rpc_endpoints_len убраны вместе с
            // экспериментами r114f/r114g — от них остались только мёртвые ветки
            // и комментарии, противоречившие коду (`rpc_endpoints_len >= 0`
            // истинно всегда, то есть «гейт только без узлов» никогда не был
            // правдой). Гейт применяется по факту нехватки локальной VRAM — это
            // проверенное на живом стенде поведение r114e.
            if (estimated_max == 0 && gpu_layers > 0) {
                // Свободной VRAM не хватает даже на один токен KV-cache.
                // R83 §3.2: НЕ отдаём план в llama_init_from_model — иначе
                // аллокация уходит в переподписку (SIGABRT, §1).
                // gpu_layers == 0 означает CPU-only раскладку: KV-cache тоже
                // на CPU, дефицита VRAM здесь нет и отказывать не за что.
                //
                // R115: это ПОСЛЕДНЯЯ линия защиты по ЛОКАЛЬНОЙ карте
                // (cuMemGetInfo). Бюджет с учётом RPC-узлов считает Go
                // (internal/cppbackend.MemfitBudget) и отказывает РАНЬШЕ — до
                // вызова моста, ответом 422 n_ctx_infeasible с раскладкой
                // memory_breakdown. Здесь остаётся случай, когда вердикт уже
                // выдан, а локальная аллокация всё равно не проходит.
                char buf[512];
                snprintf(buf, sizeof(buf),
                         "memory breakdown (local GPU only): VRAM insufficient for "
                         "KV-cache: requested n_ctx=%u with gpu_layers=%d does not fit "
                         "in %.0f MB free VRAM (gpu_model=%llu MB, kv_per_token=%lld "
                         "bytes) — RAM and per-node VRAM are in the pre-flight verdict "
                         "(code n_ctx_infeasible, field memory_breakdown); reduce "
                         "n_gpu_layers or n_ctx",
                         ctx_params.n_ctx, gpu_layers,
                         (double)free_bytes / (1024.0 * 1024.0),
                         (unsigned long long)(model_size_bytes / (1024 * 1024)),
                         (long long)kv_per_token);
                printf("[bridge] R83 §3.2 (pre-init): %s\n", buf);
                set_error_info(BRIDGE_ERR_GPU_OOM, buf, (int)ctx_params.n_ctx, 0,
                               0, 0, 0, 0);
                if (out_handle) *out_handle = NULL;
                llama_model_free(model);
                free(im);
                if (error_msg) *error_msg = strdup(buf);
                return NULL;
            }

            printf("[bridge] VRAM-estimated max n_ctx = %d "
                   "(free=%lld MB, gpu_model=%llu MB, "
                   "n_layers=%d n_embd=%d n_heads=%d n_kv_heads=%d "
                   "kv_layers=%d kv_head_dim=%d kv_type_k=%s kv_type_v=%s "
                   "kv_per_token=%lld bytes, "
                   "requested n_ctx=%u)\n",
                   estimated_max,
                   (long long)(free_bytes / (1024 * 1024)),
                   (unsigned long long)(model_size_bytes / (1024 * 1024)),
                   n_layers, n_embd, n_heads, n_kv_heads,
                   kv_layers, kv_head_dim,
                   kv_budget_type_name(kv_type_k), kv_budget_type_name(kv_type_v),
                   (long long)kv_per_token,
                   ctx_params.n_ctx);
            // R593: оба потолка рядом, чтобы разницу можно было прочитать в логе
            // без калькулятора. Решение НЕ меняется — печатаем справочное число.
            printf("[bridge] R593: max n_ctx с резервом VRAM = %d "
                   "(резерв=%d MB, без резерва=%d)\n",
                   estimated_max_reserved, reserve_mb, estimated_max);
        } else {
            printf("[bridge] cuMemGetInfo failed — cannot estimate VRAM-based n_ctx\n");
        }
    }
#else
    printf("[bridge] GGML_USE_CUDA not defined — VRAM estimation skipped, max_vram_n_ctx=0\n");
#endif

    // Создаём контекст. В новой llama.cpp `llama_new_context_with_model` deprecated;
    // используем `llama_init_from_model`.
    struct llama_context *context = llama_init_from_model(model, ctx_params);
    if (context == NULL) {
        char buf[512];
        snprintf(buf, sizeof(buf), "failed to create context for %s", config->model_path);
        set_error(buf);
        // R60.57 follow-up: clear *out_handle ПЕРЕД free.
        if (out_handle) *out_handle = NULL;
        llama_model_free(model);
        // R60.57: free early-allocated InternalModel (context creation failed).
        free(im);
        if (error_msg) *error_msg = strdup(buf);
        return NULL;
    }

    // R60.57: CHECKPOINT B — context создан (KV-cache аллоцирован внутри llama.cpp),
    // но InternalModel ещё не populated. Отмена здесь освобождает context + model
    // через их собственные free-функции (порядок важен: context ДО model, иначе
    // context_free может обращаться к уже-освобождённому model state).
    //
    // Cancel latency от Checkpoint A до Checkpoint B = время llama_init_from_model
    // (в основном KV-cache alloc + scratch buffers, ~100-500ms на RTX 3070).
    if (atomic_load(&im->load_abort_requested)) {
        // R60.57 follow-up: clear *out_handle ПЕРЕД free.
        if (out_handle) *out_handle = NULL;
        llama_free(context);
        llama_model_free(model);
        free(im);
        set_error("model load aborted by user (R60.57 checkpoint B: after llama_init_from_model)");
        if (error_msg) *error_msg = strdup(last_error);
        return NULL;
    }

    // Получаем vocabulary
    const struct llama_vocab *vocab = llama_model_get_vocab(model);

    // Sampler НЕ создаётся здесь. С Round 15.2d sampler chain пересоздаётся
    // per-request в bridge_infer / bridge_infer_stream через
    // build_sampler_chain_from_params(params) — учитывает temperature, top_p,
    // top_k, seed, penalties. Default sampler на уровне модели был бы либо
    // всегда-greedy (старый баг), либо просто проигнорирован бы.

    // R60.57: im уже allocated в начале bridge_load_model (нужно для
    // load_abort_requested atomic flag доступного во время всего load).
    // populate fields (abort_requested уже init в начале).
    im->model = model;
    im->context = context;
    im->vocab = (struct llama_vocab *)vocab;
    im->mtp = NULL;
    // Сохраняем фактические параметры контекста — они нужны для pre-flight
    // проверки ёмкости (prompt + n_predict <= n_ctx) перед llama_decode.
    // Без этого клиент получал загадочную ошибку «llama_decode failed» без
    // указания на реальную причину (переполнение контекста).
    //
    // R83-fix (2026-09-30): берём РЕАЛЬНЫЙ n_ctx у llama.cpp, а не запрошенный.
    //
    // ЗАЧЕМ. llama.cpp выравнивает n_ctx: при kv_unified=false он считает
    // n_ctx_seq = GGML_PAD(n_ctx / n_seq_max, 256) и ПЕРЕЗАПИСЫВАЕТ n_ctx как
    // n_ctx_seq * n_seq_max (см. src/llama-context.cpp). Живой пример на стенде:
    // запросили 31841 → llama.cpp получил 32256 (n_ctx_seq=16128 × 2 слота), а
    // cppworker продолжал сообщать 31841. Балансер, зная «31841», считал
    // потолком profile.contextLengthMax=32768 и отправлял n_ctx_override=32768
    // — БОЛЬШЕ, чем у модели есть → cppworker отвечал 400 code=2
    // «requested n_ctx=32768 exceeds model's effective n_ctx=...» → балансер
    // запускал auto-reload → 413 клиенту, хотя клиент просил 8192.
    // Теперь все три числа (запрошено / сообщено / у llama.cpp) совпадают.
    im->ctx_n_ctx = llama_n_ctx(context);
    if (im->ctx_n_ctx == 0) {
        // Страховка для сборок/бэкендов, где llama_n_ctx вернул 0.
        im->ctx_n_ctx = ctx_params.n_ctx;
    }
    printf("[bridge] context n_ctx: requested=%u actual=%u (n_seq_max=%u, n_ctx_seq=%u)\n",
           ctx_params.n_ctx, im->ctx_n_ctx,
           ctx_params.n_seq_max, llama_n_ctx_seq(context));
    im->ctx_n_batch = ctx_params.n_batch;
    // Round 39: start in embedding mode (matches ctx_params.embeddings=true).
    // The C-bridge switches to chat mode (0) before each chat decode call.
    im->embeddings_mode = 1;
    // R493: кэш префилла пуст у новой модели/контекста.
    pc_init(im);

    // R60.57: CHECKPOINT C — InternalModel полностью populated, im->model и
    // im->context валидны. Отмена здесь использует bridge_free_model-equivalent
    // cleanup (context free ПЕРЕД model free). Cancel latency от Checkpoint B
    // до Checkpoint C = sub-millisecond (просто populate struct fields).
    if (atomic_load(&im->load_abort_requested)) {
        // R60.57 follow-up: clear *out_handle ПЕРЕД free.
        if (out_handle) *out_handle = NULL;
        llama_free(im->context);
        llama_model_free(im->model);
        free(im);
        set_error("model load aborted by user (R60.57 checkpoint C: post-init)");
        if (error_msg) *error_msg = strdup(last_error);
        return NULL;
    }

    // R1142/R1143: MTP helper создаёт draft/MTP-контекст и common_speculative.
    // load_mtp приходит только из явного operatorLoad.mtp (+ feature gate).
    if (config->load_mtp != 0) {
        int mtp_md = config->mtp_max_draft > 0 ? config->mtp_max_draft : 3;
        char* mtp_err = NULL;
        int mtp_nseq = 1;
        if (config->mtp_parallel != 0 && config->n_parallel > 1) {
            mtp_nseq = config->n_parallel;
        }
        im->mtp = bridge_mtp_create_nseq(model, context, mtp_md, mtp_nseq, &mtp_err);
        if (im->mtp == NULL) {
            set_error(mtp_err != NULL ? mtp_err : "MTP helper initialization failed");
            if (mtp_err != NULL) free(mtp_err);
            llama_free(context);
            llama_model_free(model);
            free(im);
            if (error_msg) *error_msg = strdup(last_error);
            return NULL;
        }
        printf("[bridge] MTP helper initialized: draft=%d\n", mtp_md);
    }

    printf("[bridge] model loaded successfully: %s (effective n_ctx=%u, n_batch=%u)\n",
           config->model_path, im->ctx_n_ctx, im->ctx_n_batch);
    return (ModelHandle)im;
}

// ============================================================
// Chat template — применение GGUF tokenizer.chat_template
// ============================================================

// bridge_apply_chat_template — применяет chat template к списку сообщений.
// Достаёт tokenizer.chat_template из метаданных GGUF и вызывает llama_chat_apply_template.
//
// R246: раньше сообщения разбивались на два массива (user[], assistant[]) и
// теряли порядок ходов: два user подряд и все assistant в конце. На tool-истории
// (tool call -> результат -> продолжение) это давало промпт, где ответ модели
// стоит ПОСЛЕ ответа инструмента. Теперь роли и содержимое идут парами в
// исходном порядке; role="tool" caller маппит в "user" сам (низкоуровневый
// llama_chat_apply_template не знает про tool-результаты).
// Возвращает количество записанных байт (без \0), или -1 при ошибке.
// Если template в GGUF отсутствует, возвращает -2.
int32_t bridge_apply_chat_template(
    ModelHandle model,
    const char* system,            // может быть NULL
    const char** roles,            // роли сообщений в порядке диалога
    const char** contents,         // содержимое тех же сообщений
    int32_t n_messages,
    bool add_ass,                  // добавить токены начала assistant turn в конец
    char* out_buf,
    int32_t out_buf_size
) {
    if (model == NULL || roles == NULL || contents == NULL || n_messages <= 0 || out_buf == NULL || out_buf_size <= 0) {
        return -1;
    }
    InternalModel *im = (InternalModel *)model;
    if (im->model == NULL) {
        return -1;
    }

    // Достаём chat template из метаданных GGUF (tokenizer.chat_template)
    // Типичные размеры template: 200-2000 байт (для gemma: ~600, для llama3: ~300)
    char tmpl_buf[8192];
    int32_t tmpl_len = llama_model_meta_val_str(
        im->model,
        "tokenizer.chat_template",
        tmpl_buf,
        sizeof(tmpl_buf) - 1
    );
    if (tmpl_len <= 0) {
        // Fallback: попробуем chat_template (без tokenizer.)
        tmpl_len = llama_model_meta_val_str(
            im->model, "chat_template", tmpl_buf, sizeof(tmpl_buf) - 1);
    }
    if (tmpl_len <= 0) {
        return -2; // template не найден в GGUF
    }
    tmpl_buf[tmpl_len] = '\0';

    // Собираем массив llama_chat_message в ИСХОДНОМ порядке диалога.
    int32_t total = n_messages + (system != NULL ? 1 : 0);
    if (total > 64) {
        return -1; // слишком много сообщений
    }
    struct llama_chat_message msgs[64];
    int32_t idx = 0;
    if (system != NULL) {
        msgs[idx].role = "system";
        msgs[idx].content = system;
        idx++;
    }
    for (int32_t i = 0; i < n_messages; i++) {
        msgs[idx].role = roles[i] != NULL ? roles[i] : "user";
        msgs[idx].content = contents[i] != NULL ? contents[i] : "";
        idx++;
    }

    int32_t written = llama_chat_apply_template(
        tmpl_buf,
        msgs, (size_t)idx,
        add_ass,
        out_buf, out_buf_size
    );
    return written;
}

// bridge_get_chat_template — возвращает raw chat template из GGUF.
// out_buf заполняется template-ом (null-terminated), возвращает длину или -1.
int32_t bridge_get_chat_template(
    ModelHandle model,
    char* out_buf,
    int32_t out_buf_size
) {
    if (model == NULL || out_buf == NULL || out_buf_size <= 0) {
        return -1;
    }
    InternalModel *im = (InternalModel *)model;
    if (im->model == NULL) {
        return -1;
    }
    int32_t tmpl_len = llama_model_meta_val_str(
        im->model, "tokenizer.chat_template", out_buf, (size_t)(out_buf_size - 1));
    if (tmpl_len <= 0) {
        tmpl_len = llama_model_meta_val_str(
            im->model, "chat_template", out_buf, (size_t)(out_buf_size - 1));
    }
    if (tmpl_len <= 0) {
        return -2;
    }
    out_buf[tmpl_len] = '\0';
    return tmpl_len;
}

void bridge_free_model(ModelHandle model) {
    if (model == NULL) return;
    InternalModel *im = (InternalModel *)model;

    // R248/B2: проектор освобождаем ДО модели (mtmd лишь ссылается на неё).
    if (im->mmproj_ctx) {
        bridge_mtmd_free(im->mmproj_ctx);
        im->mmproj_ctx = NULL;
    }
    // R1142: MTP helper владеет draft-контекстом; освобождаем до target
    // context/model, иначе draft-контекст останется с висячим ctx_other.
    if (im->mtp) {
        bridge_mtp_destroy(im->mtp);
        im->mtp = NULL;
    }
    // Sampler больше не хранится в InternalModel (per-request с Round 15.2d).
    // R493: сначала освобождаем кэш префилла (не зависит от llama, но должен
    // уйти до контекста, чтобы не осталось ссылок на освобождённые токены).
    pc_destroy(im);
    if (im->context) {
        llama_free(im->context);
        im->context = NULL;
    }
    if (im->model) {
        llama_model_free(im->model);
        im->model = NULL;
    }

    free(im);
    printf("[bridge] model freed\n");
}

// R248/B2: mmproj passthrough. Подробности контракта — bridge.h.
// Ошибка не роняет модель: текстовая часть остаётся рабочей, vision
// остаётся выключенным (честная деградация, а не частичный загрузчик).
int bridge_load_mmproj(ModelHandle model, const char* mmproj_path) {
    if (model == NULL) {
        set_error("mmproj: model handle is null");
        return -1;
    }
    InternalModel *im = (InternalModel *)model;
    if (im->model == NULL) {
        set_error("mmproj: text model is not loaded");
        return -1;
    }

    char err[512] = {0};
    void *ctx = NULL;
    if (bridge_mtmd_load(im->model, mmproj_path, &ctx, err, (int) sizeof(err)) != 0) {
        set_error(err[0] ? err : "mmproj: load failed");
        printf("[bridge] mmproj load failed: %s\n", last_error);
        return -1;
    }

    // Повторная загрузка: старый проектор освобождаем (не утечка).
    if (im->mmproj_ctx) {
        bridge_mtmd_free(im->mmproj_ctx);
    }
    im->mmproj_ctx = ctx;
    printf("[bridge] mmproj loaded: vision=%d\n", bridge_mtmd_vision_supported(ctx));
    return 0;
}

int bridge_mmproj_loaded(ModelHandle model) {
    if (model == NULL) return 0;
    InternalModel *im = (InternalModel *)model;
    if (im->mmproj_ctx == NULL) return 0;
    return bridge_mtmd_vision_supported(im->mmproj_ctx);
}

// ============================================================
// Инференс — РЕАЛЬНАЯ через llama_decode()
// ============================================================

// Forward declaration для build_sampler_chain_from_params (определена ниже,
// но используется в bridge_infer И bridge_infer_stream — оба используют
// per-request sampler chain). C требует forward declaration до первого
// использования.
struct llama_sampler* build_sampler_chain_from_params(const GenerationParams* params, const struct llama_vocab* vocab);

// ============================================================
// R784 (2026-11-27): БЮДЖЕТ РАЗМЫШЛЕНИЙ — подготовка контроллера
// ============================================================
//
// ЗАЧЕМ. Размышления тратят тот же n_predict и идут первыми: клиентский
// «короткий» бюджет при включённых размышлениях даёт не короткий ответ, а
// пустой (живой замер: think:true + num_predict=400 → 1752 символа размышлений,
// 0 видимого ответа). По исчерпании бюджета цикл генерации выдаёт маркер
// закрытия блока ПРИНУДИТЕЛЬНО, и остаток бюджета достаётся видимому ответу —
// так же, как это делает llama.cpp флагом --reasoning-budget.
//
// Маркеры приходят ТЕКСТОМ из Go (он знает, какой шаблон/теги у модели) и
// токенизируются словарём ЗАГРУЖЕННОЙ модели: только так `</think>` совпадёт с
// тем, что модель реально эмитит (в разных шаблонах это 1–4 токена, иногда
// составной `<channel|>`). Токенизация идёт один раз на запрос, не на токен.

// rb_tokenize_seq_r784 — текст маркера → последовательность токенов.
//
// Возвращает 0, если маркера нет, токенизация не удалась или последовательность
// длиннее BRIDGE_RB_MAX_SEQ (обрезанная последовательность совпала бы не там,
// где надо — лучше не форсировать вовсе).
static int rb_tokenize_seq_r784(const struct llama_vocab* vocab, const char* text,
                                int32_t* out, int max) {
    if (vocab == NULL || text == NULL || text[0] == '\0' || out == NULL || max <= 0) {
        return 0;
    }
    int len = (int)strlen(text);
    // Сначала узнаём длину (add_special=false: маркеры — обычный текст, BOS/EOS
    // здесь не нужны и сломали бы совпадение).
    int need = -llama_tokenize(vocab, text, len, NULL, 0, false, true);
    if (need <= 0 || need > max) {
        return 0;
    }
    int real = llama_tokenize(vocab, text, len, (llama_token*)out, need, false, true);
    if (real <= 0) {
        return 0;
    }
    return real;
}

// rb_setup_r784 — собрать контроллер из параметров запроса.
//
// При reasoning_budget < 0 (значение по умолчанию) контроллер остаётся в
// состоянии DONE: ни счётчиков, ни окна, ни влияния на генерацию.
static void rb_setup_r784(bridge_reasoning_budget* rb, const GenerationParams* params,
                          const struct llama_vocab* vocab) {
    int32_t start[BRIDGE_RB_MAX_SEQ];
    int32_t end[BRIDGE_RB_MAX_SEQ];
    int32_t force[BRIDGE_RB_MAX_SEQ];
    int n_start = 0, n_end = 0, n_force = 0;
    int budget = -1;
    int starts_inside = 0;

    if (params != NULL && params->reasoning_budget >= 0 && params->reasoning_force_text != NULL) {
        budget = params->reasoning_budget;
        starts_inside = params->reasoning_starts_inside ? 1 : 0;
        n_start = rb_tokenize_seq_r784(vocab, params->reasoning_start_text, start, BRIDGE_RB_MAX_SEQ);
        n_end = rb_tokenize_seq_r784(vocab, params->reasoning_end_text, end, BRIDGE_RB_MAX_SEQ);
        n_force = rb_tokenize_seq_r784(vocab, params->reasoning_force_text, force, BRIDGE_RB_MAX_SEQ);
    }
    bridge_reasoning_budget_init(rb, budget, starts_inside,
                                 start, n_start, end, n_end, force, n_force);
}

InferenceResult bridge_infer(
    ModelHandle model,
    const char* prompt,
    const GenerationParams* params,
    void** out_abort_flag  // R63: per-infer atomic flag (optional)
) {
    InferenceResult result = {0};

    if (model == NULL || prompt == NULL) {
        result.status = 1;
        result.error_msg = strdup("model or prompt is NULL");
        return result;
    }

    InternalModel *im = (InternalModel *)model;

    // R63 (2026-09-15): per-inference abort flag вместо per-model.
    // Локальный atomic_int на стеке — каждый bridge_infer call имеет свой
    // НЕЗАВИСИМЫЙ abort flag. bridge_set_infer_abort(flag, 1) от Go-side
    // cancel-watcher отменяет ТОЛЬКО этот конкретный infer, не все
    // параллельные infers для той же модели (R60.58 per-model race bug).
    atomic_int local_abort;
    atomic_init(&local_abort, 0);
    if (out_abort_flag) *out_abort_flag = (void*)&local_abort;

    // R1143: MTP draft/verify path. Reasoning-budget and multi-slot requests
    // stay on the normal path until the helper supports them; this preserves
    // exact behavior instead of silently dropping those features.
    if (im->mtp != NULL && params != NULL && params->reasoning_budget < 0 &&
        params->seq_id <= 0 && llama_n_seq_max(im->context) <= 1) {
        char* mtp_err = NULL;
        int rc = bridge_mtp_generate(im->mtp, prompt, params, NULL, NULL,
                                     (int32_t*)&local_abort, &result.output,
                                     &result.output_len, NULL, &mtp_err);
        if (rc == BRIDGE_ERR_ABORTED) {
            result.status = BRIDGE_ERR_ABORTED;
            result.error_msg = strdup(mtp_err != NULL ? mtp_err : "aborted");
            if (mtp_err) free(mtp_err);
            return result;
        }
        if (rc != BRIDGE_OK) {
            result.status = rc;
            result.error_msg = mtp_err != NULL ? mtp_err : strdup("MTP inference failed");
            return result;
        }
        if (mtp_err) free(mtp_err);
        return result;
    }

    // Round 13 (2026-07-28): извлекаем seq_id для multi-slot support.
    // seq_id=0 — legacy single-slot (clear all), seq_id>0 — multi-slot
    // (clear only this slot's region).
    llama_seq_id seq_id = (llama_seq_id)(params->seq_id > 0 ? params->seq_id : 0);

    // R493: сброс KV перенесён ПОСЛЕ токенизации и проверки ёмкости ниже — до
    // этого момента мы не знаем токены, а значит не можем решить, можно ли
    // переиспользовать префикс. Сам сброс там же, где решается переиспользование.

    // Токенизируем prompt
    int n_tokens = -llama_tokenize(im->vocab, prompt, (int)strlen(prompt), NULL, 0, true, true);
    if (n_tokens <= 0) {
        result.status = 1;
        result.error_msg = strdup("tokenization failed");
        return result;
    }

    llama_token *tokens = (llama_token *)malloc((size_t)(n_tokens + 1) * sizeof(llama_token));
    if (tokens == NULL) {
        result.status = 1;
        result.error_msg = strdup("out of memory");
        return result;
    }

    int actual_tokens = llama_tokenize(im->vocab, prompt, (int)strlen(prompt), tokens, n_tokens, true, true);
    if (actual_tokens < 0) {
        free(tokens);
        result.status = 1;
        result.error_msg = strdup("tokenization failed");
        return result;
    }

    // Количество для генерации
    int n_predict = params->n_predict > 0 ? params->n_predict : 512;
    int total_capacity = n_tokens + n_predict + 1;

// Если в bridge_check_ctx_capacity проставлен структурированный код
// (например, BRIDGE_ERR_N_CTX_NEEDS_RELOAD = 2 или BRIDGE_ERR_PROMPT_TOO_LONG = 3),
// result.status мапится на этот код. Иначе status=1 (generic).
// Это позволяет Go-стороне через bridge_get_last_error_info() и сам result.status
// понять причину и решить: дёргать auto-reload на бэкенде, либо возвращать
// клиенту 400/413 с понятным JSON-описанием.
    if (bridge_check_ctx_capacity(im, params, actual_tokens, n_predict) != 0) {
        free(tokens);
        err_mutex_lock();
        int code = g_last_error_info.code;
        err_mutex_unlock();
        result.status = (code != BRIDGE_OK) ? code : 1;
        result.error_msg = strdup(last_error);
        return result;
    }

    // R493: переиспользование KV-кэша префилла. Если общий префикс найден —
    // KV обрезан до него, prefill начнётся с этой позиции; иначе полный сброс.
    int pc_reuse = 0;
    if (bridge_prefix_cache_enabled()) {
        // R860: сначала пробуем полный снимок состояния. Для гибридной памяти
        // это единственный путь переиспользовать префикс; старый seq_rm ниже
        // остаётся для обычной attention.
        pc_reuse = pc_state_try_restore(im, tokens, actual_tokens, seq_id);
        if (pc_reuse < 0) {
            reset_inference_state(im, seq_id);
            pc_invalidate(im);
            pc_reuse = 0;
        } else if (pc_reuse == 0) {
            pc_reuse = pc_prepare(im, tokens, actual_tokens, seq_id);
        }
    }
    if (pc_reuse <= 0) {
        reset_inference_state(im, seq_id);
        pc_invalidate(im);
        pc_reuse = 0;
    }

    // Подготавливаем output buffer
    size_t output_capacity = 8192 * 16; // 128 KB initial
    char *output = (char *)malloc(output_capacity);
    if (output == NULL) {
        free(tokens);
        result.status = 1;
        result.error_msg = strdup("out of memory");
        return result;
    }
    output[0] = '\0';
    size_t output_len = 0;

    // Round 15.2d: per-request sampler chain (было im->sampler = greedy).
    // Round 35d (2026-08-13): передаём n_vocab для новой сигнатуры
    // llama_sampler_init_penalties.
    int32_t sampler_n_vocab = bridge_get_n_vocab(model);
    struct llama_sampler* sampler = build_sampler_chain_from_params(params, bridge_get_vocab(model));
    if (sampler == NULL) {
        free(output);
        result.status = 1;
        result.error_msg = strdup("failed to build sampler chain");
        return result;
    }

    // Процессим токены промпта через llama_decode батчами.
    // Round 32 (2026-08-09): default n_batch reduced 512 → 64 для более частых
    // abort checks. С n_batch=512 prefill одного батча llama_decode занимает
    // 1-2 секунды на RTX 3070 / gemma-4, и abort может быть detected только
    // ПОСЛЕ завершения батча. С n_batch=64 abort latency в prefill падает с
    // 1-2s до 100-200ms (8x улучшение). Prefill total time практически
    // не меняется: CUDA kernel launch overhead амортизируется, и для типичных
    // prompts (200-2000 tokens) overhead маленький vs общий GPU time.
    int n_batch = params->n_batch > 0 ? params->n_batch : 64;
    // R493 (2026-11-17): тот же предохранитель, что и в стриминге — батч не может
    // быть больше окна слота (см. window_fit.c).
    {
        int ctx_total = (int)llama_n_ctx(im->context);
        int ctx_seq = (int)llama_n_ctx_seq(im->context);
        int clamped = bridge_window_suggest_batch(n_batch, ctx_total, ctx_seq);
        if (clamped != n_batch) {
            printf("[bridge] prefill: n_batch clamped to slot window: requested=%d clamped=%d n_ctx=%d per_slot=%d\n",
                   n_batch, clamped, ctx_total, bridge_window_effective_seq(ctx_total, ctx_seq));
            n_batch = clamped;
        }
    }
    // R493: prefill начинается с уже посчитанного префилла (0 = как раньше).
    int n_processed = pc_reuse;
    // R658 (2026-11-20): один повтор полного префилла, если декод упал сразу
    // после частичного переиспользования (страховка поверх проверки результата
    // seq_rm в pc_prepare — память может принять обрезку и всё равно оказаться
    // несовместимой).
    bool pc_retried = false;

    while (n_processed < actual_tokens) {
        int batch_size = (actual_tokens - n_processed) > n_batch ? n_batch : (actual_tokens - n_processed);

        // Round 13: build batch with explicit seq_id (multi-slot support).
        // start_pos = n_processed — позиции в prompt последовательны с 0.
        struct llama_batch batch = build_batch_with_seq(
            tokens + n_processed, batch_size, seq_id, (llama_pos)n_processed
        );

        // Round 31 #6 + R63: abort check в prompt phase (sync bridge_infer).
        // R63: per-infer flag (local_abort) вместо per-model — fixes race
        // where concurrent stream cancel breaks unrelated infers.
        if (atomic_load(&local_abort)) {
            free(tokens);
            free(output);
            result.error_msg = strdup("generation aborted by user (bridge_infer, prompt phase)");
            result.status = BRIDGE_ERR_ABORTED;
            llama_batch_free(batch);
            return result;
        }
        // Round 39: chat mode for prompt decode (last-token-only logits).
        llama_set_embeddings(im->context, false);
        im->embeddings_mode = BRIDGE_MODE_CHAT;
        if (llama_decode(im->context, batch) != 0) {
            // R658: сбой сразу после переиспользования префикса — это несовместимая
            // память (recurrent/hybrid), а не VRAM. Один раз считаем промпт целиком.
            if (pc_reuse > 0 && !pc_retried) {
                pc_retried = true;
                llama_batch_free(batch);
                reset_inference_state(im, seq_id);
                pc_invalidate(im);
                pc_state_invalidate(im);
                pc_reuse = 0;
                n_processed = 0;
                fprintf(stderr, "[bridge] prefix cache: decode failed after reuse — retrying full prefill\n");
                continue;
            }
            free(tokens);
            free(output);
            // R493 (2026-11-17): те же факты, что и в стриминге (см. window_fit.c),
            // и заполненные числа для Go-стороны.
            int ctx_total = (int)llama_n_ctx(im->context);
            int ctx_seq = (int)llama_n_ctx_seq(im->context);
            char dbuf[768];
            bridge_decode_failure_message(dbuf, sizeof(dbuf), actual_tokens, n_predict,
                                          n_batch, ctx_total, ctx_seq);
            int n_ctx_override = (params != NULL ? params->n_ctx_override : 0);
            set_error_info(BRIDGE_ERR_GENERIC, dbuf,
                           bridge_window_effective_seq(ctx_total, ctx_seq), 0,
                           actual_tokens, n_predict, n_ctx_override, g_max_vram_n_ctx);
            result.error_msg = strdup(dbuf);
            result.status = 1;
            llama_batch_free(batch);
            return result;
        }

        llama_batch_free(batch);
        n_processed += batch_size;
    }

    // R493: KV содержит ровно промпт — это и есть кэшируемый префилл.
    pc_begin(im, tokens, actual_tokens, seq_id);

    // R862: снимок состояния на ГРАНИЦЕ ПРОМПТА, а не после генерации.
    //
    // Почему: следующий ход начинается с этого же промпта (плюс ответ и новый
    // вопрос), то есть префикс гарантированно совпадает. Снимок после
    // генерации включал ответ, а шаблон следующего хода вставляет разделитель
    // между ответом и новым сообщением — один токен не совпадал, и hit
    // пропадал (живой лог: `common prefix 855 of cached 856`). Цена — хвост
    // ответа не переиспользуется; выигрыш — предсказуемый hit.
    pc_state_save(im);

    free(tokens);

    // R784: бюджет размышлений. Контроллер настраивается один раз на запрос;
    // при выключенном бюджете (по умолчанию) он в состоянии DONE и в горячем
    // цикле не влияет ни на что.
    bridge_reasoning_budget rb;
    rb_setup_r784(&rb, params, im->vocab);
    const int rb_extra = bridge_reasoning_budget_force_len(&rb);

    // Генерируем новые токены
    // R784: цикл может выйти за n_predict ровно на длину маркера закрытия —
    // иначе бюджет сработал бы, а `</think>` не долетел до клиента и ход
    // выглядел бы оборванным.
    for (int i = 0; i < n_predict || bridge_reasoning_budget_forcing(&rb); i++) {
        if (i >= n_predict + rb_extra) {
            break;
        }
        // Сэмплируем следующий токен
        llama_token new_token = llama_sampler_sample(sampler, im->context, -1);

        // R784: бюджет размышлений исчерпан — подменяем сэмплированный токен
        // следующим токеном закрывающего маркера. EOG в этом состоянии
        // игнорируем: маркер обязан дойти до клиента.
        int32_t rb_forced_token = 0;
        if (bridge_reasoning_budget_should_force(&rb, &rb_forced_token)) {
            new_token = (llama_token)rb_forced_token;
        } else if (llama_vocab_is_eog(im->vocab, new_token)) {
            // Проверяем конец генерации
            break;
        }
        bridge_reasoning_budget_on_token(&rb, (int32_t)new_token);

        // Преобразуем токен в текст
        char token_text[256];
        int token_len = llama_token_to_piece(im->vocab, new_token, token_text, sizeof(token_text) - 1, 0, true);
        if (token_len < 0) {
            continue;
        }
        token_text[token_len] = '\0';

        // Добавляем в output
        size_t needed = output_len + (size_t)token_len + 1;
        if (needed > output_capacity) {
            output_capacity = needed * 2;
            char *new_output = (char *)realloc(output, output_capacity);
            if (new_output == NULL) {
                free(output);
                result.status = 1;
                result.error_msg = strdup("out of memory");
                llama_sampler_free(sampler);
                return result;
            }
            output = new_output;
        }
        strcpy(output + output_len, token_text);
        output_len += token_len;

        // Проверяем antiprompts ПОСЛЕ добавления токена: если хвост output
        // совпадает с одним из antiprompts — обрезаем хвост и выходим.
        int ap_idx = check_antiprompts(output, output_len, params);
        if (ap_idx >= 0) {
            output_len = trim_antiprompt_suffix(output, output_len, ap_idx, params);
            break;
        }

        // Декодируем следующий шаг
        // Round 13: build batch with seq_id, pos = n_processed + i (absolute position).
        struct llama_batch gen_batch = build_batch_with_seq(
            &new_token, 1, seq_id, (llama_pos)(n_processed + i)
        );
        // Round 31 #6 + R63: abort check в gen phase (sync bridge_infer).
        // R63: per-infer flag (local_abort).
        if (atomic_load(&local_abort)) {
            free(output);
            result.status = BRIDGE_ERR_ABORTED;
            result.error_msg = strdup("generation aborted by user (bridge_infer, gen phase)");
            llama_batch_free(gen_batch);
            llama_sampler_free(sampler);
            return result;
        }
        // Round 39: chat mode for gen-step decode.
        llama_set_embeddings(im->context, false);
        im->embeddings_mode = BRIDGE_MODE_CHAT;
        if (llama_decode(im->context, gen_batch) != 0) {
            free(output);
            result.status = 1;
            result.error_msg = strdup("llama_decode failed during generation");
            pc_invalidate(im);
            llama_batch_free(gen_batch);
            llama_sampler_free(sampler);
            return result;
        }
        llama_batch_free(gen_batch);
        // R493: токен уже в KV — дописываем в кэш префилла.
        pc_append(im, new_token);
    }

    // Сэмплер per-request — освобождаем.
    llama_sampler_free(sampler);

    // R784: факты о бюджете размышлений наружу (см. InferenceResult).
    result.reasoning_tokens = rb.counted;
    result.reasoning_forced = rb.forced_used;

    result.output = output;
    result.output_len = (int)output_len;
    result.status = 0;

    return result;
}

// ============================================================
// R248/B3 (2026-10-27): bridge_infer_images — инференс с изображениями.
//
// Префилл делает libmtmd (mtmd_tokenize + mtmd_helper_eval_chunks через
// csrc/vision_mtmd.cpp): текст и image-эмбеддинги едут в llama_decode как
// один поток чанков, промпт приходит с медиа-маркером от
// bridge_mmproj_marker(). Генерация после префилла — ТОТ ЖЕ алгоритм, что в
// bridge_infer (sampler chain из params, antiprompts, abort), поэтому здесь
// он повторён локально: рефакторинг проверенного текстового цикла ради
// переиспользования дал бы риск регрессии во ВСЕХ текстовых запросах.
//
// Границы:
//   - синхронный (не streaming) путь — vision-запросы буферизуются;
//   - abort_flag — per-infer, как в bridge_infer (R63);
//   - ошибки префилла отдаются как есть (image_decode_failed и т.д.).
// ============================================================
InferenceResult bridge_infer_images(
    ModelHandle model,
    const char* prompt,
    const unsigned char* const* images,
    const size_t* image_lens,
    int n_images,
    const GenerationParams* params,
    void** out_abort_flag
) {
    InferenceResult result = {0};

    if (model == NULL || prompt == NULL || params == NULL) {
        result.status = 1;
        result.error_msg = strdup("model, prompt or params is NULL");
        return result;
    }

    InternalModel *im = (InternalModel *)model;
    if (im->mmproj_ctx == NULL) {
        // Модель загружена без проектора: картинки обработать нечем.
        // Это не «внутренняя ошибка», а честный отказ по возможностям.
        result.status = BRIDGE_ERR_VISION_UNSUPPORTED;
        result.error_msg = strdup("vision_not_supported");
        return result;
    }

    atomic_int local_abort;
    atomic_init(&local_abort, 0);
    if (out_abort_flag) *out_abort_flag = (void*)&local_abort;

    llama_seq_id seq_id = (llama_seq_id)(params->seq_id > 0 ? params->seq_id : 0);
    reset_inference_state(im, seq_id);
    // R493: vision-префилл идёт своим путём (mtmd), поэтому текстовый кэш
    // префилла к содержимому KV больше не относится.
    pc_invalidate(im);

    int n_batch = params->n_batch > 0 ? params->n_batch : 64;

    // Префилл: текст + картинки. n_past — сколько позиций занято.
    char prefill_err[512] = {0};
    int32_t n_past = 0;
    if (bridge_mtmd_prefill(im->mmproj_ctx, im->context, prompt,
                            images, image_lens, n_images,
                            n_batch, (int)seq_id,
                            prefill_err, (int)sizeof(prefill_err), &n_past) != 0) {
        result.status = BRIDGE_ERR_VISION_UNSUPPORTED;
        result.error_msg = strdup(prefill_err[0] ? prefill_err : "image_prefill_failed");
        return result;
    }

    int n_predict = params->n_predict > 0 ? params->n_predict : 512;
    // R248/B3 диагностика: сколько позиций занял префилл и сколько картинок
    // получили image-эмбеддинги. Если n_past ≈ числу ТЕКСТОВЫХ токенов, значит
    // медиа-маркер не распознан (mtmd не увидел его в промпте), и модель
    // отвечает по тексту, а не по изображению.
    // ВАЖНО: stderr + fflush — stdout в контейнере буферизуется блоками, и
    // одиночная строка могла не долетать до `docker logs` (проверено живьём).
    fprintf(stderr, "[bridge] image prefill: n_past=%d images=%d\n", (int)n_past, n_images);
    fflush(stderr);
    if (bridge_check_ctx_capacity(im, params, (int)n_past, n_predict) != 0) {
        err_mutex_lock();
        int code = g_last_error_info.code;
        err_mutex_unlock();
        result.status = (code != BRIDGE_OK) ? code : 1;
        result.error_msg = strdup(last_error);
        return result;
    }

    size_t output_capacity = 8192 * 16;
    char *output = (char *)malloc(output_capacity);
    if (output == NULL) {
        result.status = 1;
        result.error_msg = strdup("out of memory");
        return result;
    }
    output[0] = '\0';
    size_t output_len = 0;

    struct llama_sampler* sampler = build_sampler_chain_from_params(
        params, bridge_get_vocab(model));
    if (sampler == NULL) {
        free(output);
        result.status = 1;
        result.error_msg = strdup("failed to build sampler chain");
        return result;
    }

    // R784: бюджет размышлений (см. reasoning_budget.h). Включается только
    // явной настройкой запроса/окружения; по умолчанию контроллер DONE.
    bridge_reasoning_budget rb;
    rb_setup_r784(&rb, params, im->vocab);
    const int rb_extra = bridge_reasoning_budget_force_len(&rb);

    for (int i = 0; i < n_predict || bridge_reasoning_budget_forcing(&rb); i++) {
        if (i >= n_predict + rb_extra) {
            break;
        }
        llama_token new_token = llama_sampler_sample(sampler, im->context, -1);
        int32_t rb_forced_token = 0;
        if (bridge_reasoning_budget_should_force(&rb, &rb_forced_token)) {
            new_token = (llama_token)rb_forced_token;
        } else if (llama_vocab_is_eog(im->vocab, new_token)) {
            break;
        }
        bridge_reasoning_budget_on_token(&rb, (int32_t)new_token);

        char token_text[256];
        int token_len = llama_token_to_piece(im->vocab, new_token, token_text,
                                             (int)sizeof(token_text) - 1, 0, true);
        if (token_len < 0) {
            continue;
        }
        token_text[token_len] = '\0';

        size_t needed = output_len + (size_t)token_len + 1;
        if (needed > output_capacity) {
            output_capacity = needed * 2;
            char *new_output = (char *)realloc(output, output_capacity);
            if (new_output == NULL) {
                free(output);
                result.status = 1;
                result.error_msg = strdup("out of memory");
                llama_sampler_free(sampler);
                return result;
            }
            output = new_output;
        }
        strcpy(output + output_len, token_text);
        output_len += (size_t)token_len;

        int ap_idx = check_antiprompts(output, output_len, params);
        if (ap_idx >= 0) {
            output_len = trim_antiprompt_suffix(output, output_len, ap_idx, params);
            break;
        }

        struct llama_batch gen_batch = build_batch_with_seq(
            &new_token, 1, seq_id, (llama_pos)(n_past + i));

        if (atomic_load(&local_abort)) {
            free(output);
            result.status = BRIDGE_ERR_ABORTED;
            result.error_msg = strdup("generation aborted by user (bridge_infer_images, gen phase)");
            llama_batch_free(gen_batch);
            llama_sampler_free(sampler);
            return result;
        }
        llama_set_embeddings(im->context, false);
        im->embeddings_mode = BRIDGE_MODE_CHAT;
        if (llama_decode(im->context, gen_batch) != 0) {
            free(output);
            result.status = 1;
            result.error_msg = strdup("llama_decode failed during generation (images)");
            llama_batch_free(gen_batch);
            llama_sampler_free(sampler);
            return result;
        }
        llama_batch_free(gen_batch);
    }

    llama_sampler_free(sampler);

    // R784: факты о бюджете размышлений наружу (vision-путь).
    result.reasoning_tokens = rb.counted;
    result.reasoning_forced = rb.forced_used;

    result.output = output;
    result.output_len = (int)output_len;
    result.status = 0;
    return result;
}

// R248/B3: медиа-маркер проектора (что вставлять в промпт на месте картинки).
// NULL, если проектор не загружен.
const char* bridge_mmproj_marker(ModelHandle model) {
    if (model == NULL) return NULL;
    InternalModel *im = (InternalModel *)model;
    if (im->mmproj_ctx == NULL) return NULL;
    return bridge_mtmd_marker(im->mmproj_ctx);
}

// ============================================================
// build_sampler_chain_from_params — Round 15.2d (2026-07-30):
// Per-request sampler chain на основе GenerationParams.
//
// ДО ЭТОГО ФИКСА: im->sampler создавался ОДИН раз при bridge_load_model
// с ТОЛЬКО greedy sampler (`llama_sampler_init_greedy()`). Это значило
// что params->temperature / top_p / top_k / seed ИГНОРИРОВАЛИСЬ полностью
// на legacy path (bridge_infer / bridge_infer_stream). Видимый симптом:
// temp=0 и temp=2.0 давали IDENTICAL output.
//
// ФИКС: пересоздаём sampler chain на каждый запрос на основе params.
// Стоимость: ~микросекунды (sampler init — это просто аллокации структур).
// Преимущество: temp/top_p/top_k/seed реально влияют на выход, что
// позволяет Cline/Roo/etc использовать творческие сценарии.
//
// Цепочка (порядок важен для llama.cpp sampler chain):
//   1. penalties (repeat/frequency/presence) — обновляет логиты с учётом истории
//   2. top_k (если top_k > 0)
//   3. top_p (если top_p < 1.0)
//   4. temperature (если temperature != 1.0)
//   5. dist (всегда — финальный сэмплер)
//   6. seed (для RNG, если задан)
//
// Round 15.2d: реализовано top_k, top_p, temperature, seed, penalties.
// Round 15.3+ TODO: grammar sampling, mirostat, typical_p.
//
// Создаёт НОВЫЙ sampler chain. Caller ответственен за llama_sampler_free.
// Если params NULL или все параметры дефолтные — возвращает обычный greedy.
// Round 35d (2026-08-13): upstream llama_sampler_init_penalties теперь требует
// n_vocab первым аргументом. Достаём vocab size из model через
// llama_model_get_vocab + llama_vocab_n_tokens.
//
// use_mmap/use_mlock удалены из llama_model_params (см. выше) — управление
// mmap/mlock теперь через llama_supports_*() runtime checks или
// LLAMA_LOAD_MODE env var.
//
// Forward declaration: n_vocab передаётся из caller (bridge_infer/stream)
// который имеет доступ к im (InternalModel*).
struct llama_sampler* build_sampler_chain_from_params(const GenerationParams* params, const struct llama_vocab* vocab) {
    struct llama_sampler_chain_params chain_params = llama_sampler_chain_default_params();
    struct llama_sampler* sampler = llama_sampler_chain_init(chain_params);
    if (sampler == NULL) {
        return NULL;
    }
    int32_t n_vocab = 0;
    if (vocab != NULL) {
        n_vocab = (int32_t)llama_vocab_n_tokens(vocab);
    }
    if (n_vocab <= 0) {
        // Defensive: если vocab не передан (legacy caller), используем 0 —
        // sampler penalties (если есть) skip'нутся, остальное работает.
        n_vocab = 0;
    }

    // Если params NULL — fallback на greedy (для случаев когда params не заданы).
    if (params == NULL) {
        llama_sampler_chain_add(sampler, llama_sampler_init_greedy());
        return sampler;
    }

    // R862: logit_bias — смещения логитов для конкретных токенов (OpenAI
    // `logit_bias`). Ставится ПЕРВЫМ: penalties/top_k/top_p/temp далее работают
    // уже с поправленными логитами, поэтому «запретить токен» (bias -100)
    // действительно исключает его из выбора. Сэмплер копирует массив в свой
    // vector (llama-sampler.cpp:4054), временный буфер освобождаем сразу.
    if (params->n_logit_bias > 0 && n_vocab > 0 &&
        params->logit_bias_tokens != NULL && params->logit_bias_values != NULL) {
        llama_logit_bias* lb = (llama_logit_bias*)malloc(
            (size_t)params->n_logit_bias * sizeof(llama_logit_bias));
        if (lb != NULL) {
            for (int i = 0; i < params->n_logit_bias; i++) {
                lb[i].token = (llama_token)params->logit_bias_tokens[i];
                lb[i].bias = params->logit_bias_values[i];
            }
            struct llama_sampler* bs = llama_sampler_init_logit_bias(
                n_vocab, params->n_logit_bias, lb);
            if (bs != NULL) {
                llama_sampler_chain_add(sampler, bs);
            }
            free(lb);
        }
    }

    // Penalty sampler (если любой из penalty > 0) — обновляет логиты
    // с учётом сгенерированных токенов. Применяется ПЕРВЫМ, до фильтров.
    if (params->repeat_penalty > 1.0f ||
        params->frequency_penalty != 0.0f ||
        params->presence_penalty != 0.0f) {
        // R861: клиентский repeat_last_n больше не теряется: 0/пусто — прежний
        // дефолт 64, явное значение уходит в llama.cpp как есть.
        int last_n = params->repeat_last_n > 0 ? params->repeat_last_n : 64;
        struct llama_sampler* penalties = llama_sampler_init_penalties(
            n_vocab,
            last_n,
            params->repeat_penalty,
            params->frequency_penalty,
            params->presence_penalty
        );
        if (penalties != NULL) {
            llama_sampler_chain_add(sampler, penalties);
        }
    }

    // R862: GBNF-грамматика структурированного вывода. Ставится до top_k/top_p/
    // temp, чтобы маска грамматики применялась к «сырым» логитам: иначе фильтры
    // успели бы повысить вероятность запрещённых грамматикой токенов.
    // Пустая строка/NULL = без грамматики; без словаря модели грамматику
    // построить нельзя (llama_sampler_init_grammar требует vocab).
    if (params->grammar != NULL && params->grammar[0] != '\0' && vocab != NULL) {
        struct llama_sampler* gs = llama_sampler_init_grammar(vocab, params->grammar, "root");
        if (gs != NULL) {
            llama_sampler_chain_add(sampler, gs);
        }
    }

    // Top-K (если > 0): обрезает до top_k токенов с наибольшими вероятностями.
    if (params->top_k > 0.0f) {
        llama_sampler_chain_add(sampler, llama_sampler_init_top_k((int)params->top_k));
    }

    // Top-P (nucleus sampling, если < 1.0): обрезает до cumulative prob = top_p.
    if (params->top_p > 0.0f && params->top_p < 1.0f) {
        llama_sampler_chain_add(sampler, llama_sampler_init_top_p(params->top_p, 1));
    }

    // R861: min_p / typical_p. Раньше cppworker принимал их из Ollama options,
    // но C-структура их не знала — значения молча терялись.
    if (params->min_p > 0.0f) {
        llama_sampler_chain_add(sampler, llama_sampler_init_min_p(params->min_p, 1));
    }
    if (params->typical_p > 0.0f && params->typical_p < 1.0f) {
        llama_sampler_chain_add(sampler, llama_sampler_init_typical(params->typical_p, 1));
    }

    // Temperature (если != 1.0): масштабирует логиты перед softmax.
    if (params->temperature != 1.0f) {
        llama_sampler_chain_add(sampler, llama_sampler_init_temp(params->temperature));
    }

    // R861: Mirostat заменяет dist-сэмплер: он сам выбирает токен из
    // распределения. v1 использует n_vocab и фиксированное m=100, v2 — только
    // seed/tau/eta. При mirostat=0 остаётся обычный dist/greedy.
    if (params->mirostat == 1) {
        struct llama_sampler *m = llama_sampler_init_mirostat(
            n_vocab, (uint32_t)params->seed, params->mirostat_tau,
            params->mirostat_eta, 100);
        if (m != NULL) {
            llama_sampler_chain_add(sampler, m);
        }
    } else if (params->mirostat == 2) {
        struct llama_sampler *m = llama_sampler_init_mirostat_v2(
            (uint32_t)params->seed, params->mirostat_tau, params->mirostat_eta);
        if (m != NULL) {
            llama_sampler_chain_add(sampler, m);
        }
    }

    // Если все фильтры пустые (defaults: temp=1.0, top_p=1.0, top_k=0) —
    // добавляем greedy чтобы sampler chain был непустой.
    // llama_sampler_chain_apply должен получить хотя бы один sampler.
    if (params->temperature == 1.0f &&
        (params->top_p <= 0.0f || params->top_p >= 1.0f) &&
        params->top_k <= 0.0f &&
        params->min_p <= 0.0f &&
        (params->typical_p <= 0.0f || params->typical_p >= 1.0f) &&
        params->repeat_penalty <= 1.0f &&
        params->frequency_penalty == 0.0f &&
        params->presence_penalty == 0.0f &&
        params->mirostat == 0) {
        llama_sampler_chain_add(sampler, llama_sampler_init_greedy());
    } else if (params->mirostat == 0) {
        // Dist sampler: финальный сэмплер, возвращает token по распределению.
        llama_sampler_chain_add(sampler, llama_sampler_init_dist(params->seed));
    }

    return sampler;
}

// ============================================================
// Стриминг инференс — РЕАЛЬНАЯ через llama_decode() + callback
// ============================================================

int bridge_infer_stream(
    ModelHandle model,
    const char* prompt,
    const GenerationParams* params,
    StreamCallback callback,
    void* user_data,
    void** out_abort_flag,  // R63: per-infer atomic flag (optional, legacy out-param)
    int32_t* abort_flag     // R83 (2026-09-29): заранее созданный флаг (optional).
                            // Если задан — используется ОН, а не стековый: это
                            // позволяет Go вооружить AbortWatcher ДО генерации.
) {
    if (model == NULL || prompt == NULL || callback == NULL) {
        set_error("invalid arguments to bridge_infer_stream (model/prompt/callback is NULL)");
        return 1;
    }

    InternalModel *im = (InternalModel *)model;

    // R63 (2026-09-15): per-inference abort flag вместо per-model.
    // Локальный atomic_int на стеке — каждый bridge_infer_stream call имеет
    // свой НЕЗАВИСИМЫЙ abort flag. bridge_set_infer_abort(flag, 1) от Go-side
    // cancel-watcher отменяет ТОЛЬКО этот конкретный stream, не все
    // параллельные streams для той же модели.
    //
    // Round 31 #6 per-model abort (atomic_store(&im->abort_requested, 0))
    // был RACE CONDITION: любая горутина, делающая bridge_request_abort,
    // отменяла ВСЕ активные infers для модели — что ломало OpenWebUI
    // streaming при многопользовательской нагрузке.
    //
    // R83 (2026-09-29): если caller передал свой флаг — работаем с ним. Стековый
    // оставлен для обратной совместимости (caller без предварительного создания).
    atomic_int local_abort;
    atomic_init(&local_abort, 0);
    atomic_int* abort = (abort_flag != NULL) ? (atomic_int*)abort_flag : &local_abort;
    if (out_abort_flag) *out_abort_flag = (void*)abort;

    // R1143: MTP draft/verify path (single sequence, no reasoning budget).
    if (im->mtp != NULL && params != NULL && params->reasoning_budget < 0 &&
        params->seq_id <= 0 && llama_n_seq_max(im->context) <= 1) {
        char* mtp_err = NULL;
        int rc = bridge_mtp_generate(im->mtp, prompt, params, callback, user_data,
                                     (int32_t*)abort, NULL, NULL, NULL, &mtp_err);
        if (rc != BRIDGE_OK) {
            set_error(mtp_err != NULL ? mtp_err : "MTP inference failed");
        }
        if (mtp_err) free(mtp_err);
        return rc;
    }

    // Round 13 (2026-07-28): extract seq_id for multi-slot support.
    llama_seq_id seq_id = (llama_seq_id)(params->seq_id > 0 ? params->seq_id : 0);

    // R493: сброс KV перенесён ниже — после токенизации и проверки ёмкости,
    // чтобы можно было переиспользовать общий префикс прошлого запроса.

    // Токенизируем prompt
    int n_tokens = -llama_tokenize(im->vocab, prompt, (int)strlen(prompt), NULL, 0, true, true);
    if (n_tokens <= 0) {
        set_error("llama_tokenize returned non-positive token count (prompt may be empty or contain only BOS/EOS)");
        return 1;
    }

    llama_token *tokens = (llama_token *)malloc((size_t)(n_tokens + 1) * sizeof(llama_token));
    if (tokens == NULL) {
        set_error("out of memory: failed to allocate token buffer");
        return 1;
    }

    int actual_tokens = llama_tokenize(im->vocab, prompt, (int)strlen(prompt), tokens, n_tokens, true, true);
    if (actual_tokens < 0) {
        free(tokens);
        set_error("llama_tokenize failed for prompt (invalid UTF-8 or unsupported characters)");
        return 1;
    }

    // Количество для генерации
    int n_predict = params->n_predict > 0 ? params->n_predict : 512;
    // Round 32 (2026-08-09): n_batch default 512 → 64 для frequent abort checks в prefill.
    // См. bridge_infer для подробного обоснования.
    int n_batch = params->n_batch > 0 ? params->n_batch : 64;
    // R493 (2026-11-17): батч больше окна слота обработать невозможно —
    // урезаем ДО декода («n_batch > n_ctx» — одна из трёх причин, названных в
    // старой ошибке; теперь она просто не наступает).
    {
        int ctx_total = (int)llama_n_ctx(im->context);
        int ctx_seq = (int)llama_n_ctx_seq(im->context);
        int clamped = bridge_window_suggest_batch(n_batch, ctx_total, ctx_seq);
        if (clamped != n_batch) {
            printf("[bridge] prefill: n_batch clamped to slot window: requested=%d clamped=%d n_ctx=%d per_slot=%d\n",
                   n_batch, clamped, ctx_total, bridge_window_effective_seq(ctx_total, ctx_seq));
            n_batch = clamped;
        }
    }

// bridge_infer_stream тоже пробрасывает структурированный код ошибки из
// bridge_check_ctx_capacity. Раньше всегда возвращал 1, что не позволяло
// Go-стороне отличить BRIDGE_ERR_N_CTX_NEEDS_RELOAD (=2) от generic
// ошибки. Теперь возвращаем код напрямую; Go-маппер обработает и прокинет
// 413/503 клиенту.
    if (bridge_check_ctx_capacity(im, params, actual_tokens, n_predict) != 0) {
        free(tokens);
        err_mutex_lock();
        int code = g_last_error_info.code;
        err_mutex_unlock();
        return (code != BRIDGE_OK) ? code : 1;
    }

    // R493: переиспользование KV-кэша префилла (см. pc_prepare).
    int pc_reuse = 0;
    if (bridge_prefix_cache_enabled()) {
        // R860: сначала пробуем полный снимок состояния. Для гибридной памяти
        // это единственный путь переиспользовать префикс; старый seq_rm ниже
        // остаётся для обычной attention.
        pc_reuse = pc_state_try_restore(im, tokens, actual_tokens, seq_id);
        if (pc_reuse < 0) {
            reset_inference_state(im, seq_id);
            pc_invalidate(im);
            pc_reuse = 0;
        } else if (pc_reuse == 0) {
            pc_reuse = pc_prepare(im, tokens, actual_tokens, seq_id);
        }
    }
    if (pc_reuse <= 0) {
        reset_inference_state(im, seq_id);
        pc_invalidate(im);
        pc_reuse = 0;
    }

    // Round 15.2d: per-request sampler chain (было im->sampler = greedy).
    // Round 35d (2026-08-13): передаём n_vocab для новой сигнатуры
    // llama_sampler_init_penalties.
    int32_t sampler_n_vocab = bridge_get_n_vocab(model);
    struct llama_sampler* sampler = build_sampler_chain_from_params(params, bridge_get_vocab(model));
    if (sampler == NULL) {
        free(tokens);
        set_error("failed to build sampler chain");
        return 1;
    }

    // Процессим токены промпта (R493: с уже посчитанного префилла)
    int n_processed = pc_reuse;
    // R658 (2026-11-20): один повтор полного префилла, если декод упал сразу
    // после частичного переиспользования (страховка поверх проверки результата
    // seq_rm в pc_prepare).
    bool pc_retried = false;
    while (n_processed < actual_tokens) {
        int batch_size = (actual_tokens - n_processed) > n_batch ? n_batch : (actual_tokens - n_processed);

        // Round 13: build batch with explicit seq_id (multi-slot support).
        // start_pos = n_processed — позиции в prompt последовательны с 0.
        struct llama_batch batch = build_batch_with_seq(
            tokens + n_processed, batch_size, seq_id, (llama_pos)n_processed
        );

        // Round 31 #6 + R63: abort check в prompt phase (stream).
        // R63: per-infer flag (local_abort) вместо per-model.
        if (atomic_load(abort)) {
            free(tokens);
            set_error("generation aborted by user (bridge_infer_stream, prompt phase)");
            llama_batch_free(batch);
            return BRIDGE_ERR_ABORTED;
        }
        // Round 39: chat mode for stream prompt decode.
        llama_set_embeddings(im->context, false);
        im->embeddings_mode = BRIDGE_MODE_CHAT;
        if (llama_decode(im->context, batch) != 0) {
            // R658: сбой сразу после переиспользования префикса — это несовместимая
            // память (recurrent/hybrid), а не VRAM. Один раз считаем промпт целиком.
            if (pc_reuse > 0 && !pc_retried) {
                pc_retried = true;
                llama_batch_free(batch);
                reset_inference_state(im, seq_id);
                pc_invalidate(im);
                pc_state_invalidate(im);
                pc_reuse = 0;
                n_processed = 0;
                fprintf(stderr, "[bridge] prefix cache: decode failed after reuse — retrying full prefill\n");
                continue;
            }
            free(tokens);
            // R493 (2026-11-17): называем ФАКТЫ, а не догадки, и заполняем числа
            // (раньше в текст уходили нули «current_n_ctx=0, required_n_ctx=0»,
            // а max_vram брался от прошлой ошибки). Текст строит pure-функция
            // window_fit.c — она же проверяется ctest-ом.
            int ctx_total = (int)llama_n_ctx(im->context);
            int ctx_seq = (int)llama_n_ctx_seq(im->context);
            char dbuf[768];
            bridge_decode_failure_message(dbuf, sizeof(dbuf), actual_tokens, n_predict,
                                          n_batch, ctx_total, ctx_seq);
            int n_ctx_override = (params != NULL ? params->n_ctx_override : 0);
            set_error_info(BRIDGE_ERR_GENERIC, dbuf,
                           bridge_window_effective_seq(ctx_total, ctx_seq), 0,
                           actual_tokens, n_predict, n_ctx_override, g_max_vram_n_ctx);
            llama_batch_free(batch);
            return 1;
        }

        llama_batch_free(batch);
        n_processed += batch_size;
    }

    // R493: KV содержит ровно промпт — это и есть кэшируемый префилл.
    pc_begin(im, tokens, actual_tokens, seq_id);

    // R862: снимок состояния на границе промпта (см. bridge_infer —
    // почему не после генерации: шаблон следующего хода вставляет разделитель,
    // и снимок, включающий ответ, терял один токен → промах через ход).
    pc_state_save(im);

    free(tokens);

    // Генерируем токены и отправляем через callback
    //
    // R83 (2026-10-01): HOLD-BACK вместо повторной отправки накопленного буфера.
    //
    // БЫЛО. Буфер streamed_acc (до 1024 Б) накапливал все токены, каждый токен
    // уходил в callback сразу, а при совпадении antiprompt клиенту повторно
    // отправлялся ВЕСЬ буфер минус маркер. То есть уже отправленный текст
    // приезжал дважды: дублирование хвоста ответа до ~1 КБ (в живом ответе
    // видно как повтор последнего абзаца).
    //
    // СТАЛО. Держим неотправленным ровно хвост длиной max(len(antiprompt)) - 1:
    // этого достаточно, чтобы поймать многочастный маркер («<start_of_turn>model»
    // приходит 2-3 токенами) раньше, чем его часть уйдёт клиенту. Каждый токен
    // отправляется РОВНО ОДИН РАЗ, а хвост сбрасывается по концу генерации.
    size_t hold = 0;
    if (params != NULL && params->antiprompts != NULL) {
        for (int i = 0; i < params->n_antiprompts; i++) {
            const char* ap = params->antiprompts[i];
            if (ap == NULL) continue;
            size_t l = strlen(ap);
            if (l > hold) hold = l;
        }
    }
    if (hold > 0) hold -= 1;

    char pending[1024];
    size_t pending_len = 0;
    int antiprompt_hit = 0;

    // R784: бюджет размышлений — тот же контроллер, что и в нестриминговом
    // пути. Стриминг важен: клиент должен увидеть `</think>` в потоке, а не
    // только в финальном кадре.
    bridge_reasoning_budget rb;
    rb_setup_r784(&rb, params, im->vocab);
    const int rb_extra = bridge_reasoning_budget_force_len(&rb);

    for (int i = 0; i < n_predict || bridge_reasoning_budget_forcing(&rb); i++) {
        if (i >= n_predict + rb_extra) {
            break;
        }
        llama_token new_token = llama_sampler_sample(sampler, im->context, -1);
        int32_t rb_forced_token = 0;
        if (bridge_reasoning_budget_should_force(&rb, &rb_forced_token)) {
            new_token = (llama_token)rb_forced_token;
        } else if (llama_vocab_is_eog(im->vocab, new_token)) {
            break;
        }
        bridge_reasoning_budget_on_token(&rb, (int32_t)new_token);

        char token_text[256];
        int token_len = llama_token_to_piece(im->vocab, new_token, token_text, sizeof(token_text) - 1, 0, true);
        if (token_len < 0) {
            continue;
        }
        token_text[token_len] = '\0';

        if ((size_t)token_len >= sizeof(pending)) {
            continue; // аномальный токен: один токен длиннее буфера
        }
        if (pending_len + (size_t)token_len >= sizeof(pending)) {
            // Не должно случаться: pending ограничен hold + один токен.
            // Страховка от потери текста — отправляем накопленное как есть.
            if (callback(pending, (int)pending_len, user_data) == 0) {
                llama_sampler_free(sampler);
                return BRIDGE_ERR_ABORTED;
            }
            pending_len = 0;
        }
        memcpy(pending + pending_len, token_text, (size_t)token_len);
        pending_len += (size_t)token_len;
        pending[pending_len] = '\0';

        // Ищем ЛЮБОЙ antiprompt в накопленном (не только в хвосте): маркер
        // нового хода может прийти внутри токена, и тогда проверка по суффиксу
        // его не увидит, а текст маркера уйдёт клиенту.
        size_t ap_pos = 0, ap_len = 0;
        if (find_antiprompt_anywhere(pending, pending_len, params, &ap_pos, &ap_len) >= 0) {
            // Отправляем только то, что стоит ПЕРЕД маркером, и завершаем стрим.
            if (ap_pos > 0 && callback(pending, (int)ap_pos, user_data) == 0) {
                llama_sampler_free(sampler);
                return 0;
            }
            antiprompt_hit = 1;
            break; // antiprompt сработал, стрим завершён
        }

        // Отправляем всё, кроме удерживаемого хвоста.
        //
        // ВАЖНО: токен обязан уйти в llama_decode НИЖЕ, даже если сейчас мы
        // ничего не отправляем (send == 0). Пропуск шага декодирования
        // рассинхронизирует KV-кэш и позиции: следующая итерация сэмплирует
        // токен из состояния без предыдущего, и llama_decode падает с
        // «llama_decode failed during generation step».
        if (pending_len > hold) {
            size_t send = pending_len - hold;
            // Граница отправки не должна разрезать UTF-8: если байт под срезом —
            // продолжение последовательности (10xxxxxx), сдвигаем границу влево.
            // Без этого клиент получал битый символ (U+FFFD).
            while (send > 0 && ((unsigned char)pending[send] & 0xC0) == 0x80) {
                send--;
            }
            if (send > 0) {
                if (callback(pending, (int)send, user_data) == 0) {
                    llama_sampler_free(sampler);
                    return BRIDGE_ERR_ABORTED; // CHANGED: 0 → BRIDGE_ERR_ABORTED
                }
                memmove(pending, pending + send, pending_len - send);
                pending_len -= send;
            }
        }

        // Декодируем следующий шаг
        // Round 13: build batch with seq_id, pos = n_processed + i (absolute position).
        struct llama_batch gen_batch = build_batch_with_seq(
            &new_token, 1, seq_id, (llama_pos)(n_processed + i)
        );
        // Round 31 #6: abort check в gen phase (stream). Дополняет callback check —
        // Round 31 #6 + R63: abort check в gen phase (stream).
        // R63: per-infer flag (local_abort) вместо per-model.
        // Если токен долго декодируется (large model, large batch), abort даёт
        // exit point между декодированием. Cancel latency = single batch time.
        if (atomic_load(abort)) {
            llama_batch_free(gen_batch);
            llama_sampler_free(sampler);
            return BRIDGE_ERR_ABORTED;
        }
        // Round 39: chat mode for stream gen-step decode.
        llama_set_embeddings(im->context, false);
        im->embeddings_mode = BRIDGE_MODE_CHAT;
        if (llama_decode(im->context, gen_batch) != 0) {
            // Обычно это переполнение KV-cache при длинной выдаче
            // (n_predict > n_ctx - prompt_len), либо OOM на GPU.
            set_error("llama_decode failed during generation step (likely KV-cache overflow: n_predict + prompt_len > n_ctx, or GPU OOM)");
            pc_invalidate(im);
            llama_batch_free(gen_batch);
            llama_sampler_free(sampler);
            return 1;
        }
        llama_batch_free(gen_batch);
        // R493: токен уже в KV — дописываем в кэш префилла.
        pc_append(im, new_token);
    }

    // Сбрасываем удержанный хвост: без этого последние hold байт ответа
    // (включая последнее слово) не дойдут до клиента. При срабатывании
    // antiprompt хвост уже обработан выше — маркер отправлять нельзя.
    if (!antiprompt_hit && pending_len > 0) {
        if (callback(pending, (int)pending_len, user_data) == 0) {
            llama_sampler_free(sampler);
            return BRIDGE_ERR_ABORTED;
        }
    }

    // R784: факты о бюджете размышлений. У стримингового пути нет
    // InferenceResult, поэтому пишем в stderr (docker logs): «модель не думала»
    // и «бюджет сработал» снаружи неотличимы без этих чисел.
    if (rb.budget >= 0) {
        fprintf(stderr, "[bridge] reasoning budget: budget=%d counted=%d forced=%d\n",
                rb.budget, rb.counted, rb.forced_used);
        fflush(stderr);
    }

    llama_sampler_free(sampler);
    return 0;
}

// ============================================================
// Эмбеддинги — РЕАЛЬНАЯ через llama_get_embeddings()
// ============================================================

InferenceResult bridge_get_embeddings(
    ModelHandle model,
    const char* text
) {
    InferenceResult result = {0};

    if (model == NULL || text == NULL) {
        result.status = 1;
        result.error_msg = strdup("model or text is NULL");
        return result;
    }

    InternalModel *im = (InternalModel *)model;

    // Round 39: ensure embedding mode (cparams.embeddings=true) so
    // llama_get_embeddings() returns non-NULL after this decode. The
    // chat path may have flipped the mode to false since load, so we
    // re-enable here. Idempotent and safe.
    llama_set_embeddings(im->context, true);
    im->embeddings_mode = BRIDGE_MODE_EMBEDDING;
    // R493: режим эмбеддингов переписывает KV своим промптом — текстовый кэш
    // префилла больше не соответствует содержимому KV.
    pc_invalidate(im);

    // Токенизируем текст
    int n_tokens = -llama_tokenize(im->vocab, text, (int)strlen(text), NULL, 0, true, true);
    if (n_tokens <= 0) {
        result.status = 1;
        result.error_msg = strdup("tokenization failed");
        return result;
    }

    llama_token *tokens = (llama_token *)malloc((size_t)(n_tokens + 1) * sizeof(llama_token));
    if (tokens == NULL) {
        result.status = 1;
        result.error_msg = strdup("out of memory");
        return result;
    }

    int actual_tokens = llama_tokenize(im->vocab, text, (int)strlen(text), tokens, n_tokens, true, true);
    if (actual_tokens < 0) {
        free(tokens);
        result.status = 1;
        result.error_msg = strdup("tokenization failed");
        return result;
    }

    // Создаём батч с запросом эмбеддингов
    struct llama_batch batch = llama_batch_get_one(tokens, actual_tokens);
    // Устанавливаем логиты для всех токенов чтобы получить эмбеддинги
    batch.logits = (int8_t *)malloc((size_t)actual_tokens);
    if (batch.logits) {
        for (int i = 0; i < actual_tokens; i++) {
            batch.logits[i] = 1;
        }
    }

    if (llama_decode(im->context, batch) != 0) {
        free(batch.logits);
        free(tokens);
        result.status = 1;
        result.error_msg = strdup("llama_decode failed for embeddings");
        return result;
    }

    free(batch.logits);
    free(tokens);

    // Получаем эмбеддинги (усреднённые по всем токенам)
    const float *embeddings = llama_get_embeddings(im->context);
    if (embeddings == NULL) {
        result.status = 1;
        result.error_msg = strdup("failed to get embeddings");
        return result;
    }

    int n_embd = llama_model_n_embd(im->model);

    // Сериализуем эмбеддинги как JSON-массив float'ов
    // Формат: [0.123,-0.456,...]
    size_t buf_size = (size_t)n_embd * 32 + 32; // запас на числа + скобки + запятые
    char *json_buf = (char *)malloc(buf_size);
    if (json_buf == NULL) {
        result.status = 1;
        result.error_msg = strdup("out of memory");
        return result;
    }

    int offset = snprintf(json_buf, buf_size, "[");
    for (int i = 0; i < n_embd && offset < (int)buf_size - 16; i++) {
        offset += snprintf(json_buf + offset, buf_size - offset, "%s%f",
                          i > 0 ? "," : "",
                          embeddings[i]);
    }
    snprintf(json_buf + offset, buf_size - offset, "]");

    result.output = json_buf;
    result.output_len = (int)strlen(json_buf);
    result.status = 0;

    return result;
}

// ============================================================
// Метаданные модели — РЕАЛЬНАЯ через llama_model_*()
// ============================================================

// bridge_model_meta_int — целое значение из GGUF-метаданных загруженной модели.
//
// R705 (2026-11-24): используется, чтобы отличить РЕАЛЬНУЮ ширину головы
// (<arch>.attention.key_length) от формулы n_embd/n_heads. Публичный
// llama_model_meta_val_str отдаёт любое скалярное значение строкой
// (src/llama-model.cpp:4004-4012, gguf_kv заполняется gguf_kv_to_str на :1509-1511).
// Возвращает 0, если ключа нет или значение не число.
static int bridge_model_meta_int(const struct llama_model * model, const char * key) {
    char buf[64];
    if (model == NULL || key == NULL) return 0;
    if (llama_model_meta_val_str(model, key, buf, sizeof(buf) - 1) <= 0) return 0;
    return atoi(buf);
}

void bridge_get_mtp_stats(ModelHandle model, BridgeMTPStats* out) {
    if (out == NULL) return;
    memset(out, 0, sizeof(*out));
    if (model == NULL) return;
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) return;
    out->active = 1;
    bridge_mtp_get_stats(im->mtp, &out->requests, &out->drafted, &out->accepted, &out->generated);
}

// R1170: ModelHandle wrappers for P2 per-seq MTP primitives. The Go
// BatchedScheduler will call these once MTP is enabled there. They keep the
// helper opaque and preserve the existing single-sequence paths.
int bridge_model_mtp_seq_begin(ModelHandle model, int seq_id,
                               const int32_t* tokens, int n_tokens) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_begin: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_begin: MTP helper is not active"); return -1; }
    if (bridge_mtp_seq_begin(im->mtp, seq_id, tokens, n_tokens) != 0) {
        set_error("bridge_model_mtp_seq_begin: helper rejected sequence begin");
        return -1;
    }
    return 0;
}

int bridge_model_mtp_seq_process_batch(ModelHandle model,
                                       const int32_t* tokens,
                                       const int32_t* seq_ids,
                                       const int32_t* positions,
                                       int n_tokens) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_process_batch: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_process_batch: MTP helper is not active"); return -1; }
    if (bridge_mtp_seq_process_batch(im->mtp, tokens, seq_ids, positions, n_tokens) != 0) {
        set_error("bridge_model_mtp_seq_process_batch: helper rejected verify batch");
        return -1;
    }
    return 0;
}

int bridge_model_mtp_seq_draft(ModelHandle model, int seq_id, int pos0,
                               int32_t id_last, int n_max,
                               int32_t* out_tokens, int out_cap) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_draft: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_draft: MTP helper is not active"); return -1; }
    int n = bridge_mtp_seq_draft(im->mtp, seq_id, pos0, id_last, n_max, out_tokens, out_cap);
    if (n < 0) { set_error("bridge_model_mtp_seq_draft: helper draft failed"); }
    return n;
}

void bridge_model_mtp_seq_generated(ModelHandle model, int n_generated) {
    if (model == NULL) return;
    InternalModel* im = (InternalModel*)model;
    if (im->mtp != NULL) {
        bridge_mtp_seq_generated(im->mtp, n_generated);
    }
}

int bridge_model_mtp_seq_reset(ModelHandle model, int seq_id) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_reset: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_reset: MTP helper is not active"); return -1; }
    if (bridge_mtp_seq_reset(im->mtp, seq_id) != 0) {
        set_error("bridge_model_mtp_seq_reset: helper rejected reset");
        return -1;
    }
    return 0;
}

int bridge_model_mtp_seq_accept(ModelHandle model, int seq_id, int n_accepted) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_accept: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_accept: MTP helper is not active"); return -1; }
    if (bridge_mtp_seq_accept(im->mtp, seq_id, n_accepted) != 0) {
        set_error("bridge_model_mtp_seq_accept: helper rejected accept");
        return -1;
    }
    return 0;
}

int bridge_model_mtp_seq_ckpt_save(ModelHandle model, int seq_id, int64_t n_tokens) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_ckpt_save: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_ckpt_save: MTP helper is not active"); return -1; }
    if (bridge_mtp_seq_ckpt_save(im->mtp, seq_id, n_tokens) != 0) {
        set_error("bridge_model_mtp_seq_ckpt_save: helper rejected checkpoint");
        return -1;
    }
    return 0;
}

int bridge_model_mtp_seq_ckpt_restore_tgt(ModelHandle model, int seq_id) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_ckpt_restore_tgt: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_ckpt_restore_tgt: MTP helper is not active"); return -1; }
    if (bridge_mtp_seq_ckpt_restore_tgt(im->mtp, seq_id) != 0) {
        set_error("bridge_model_mtp_seq_ckpt_restore_tgt: helper rejected target restore");
        return -1;
    }
    return 0;
}

int bridge_model_mtp_seq_ckpt_restore_dft(ModelHandle model, int seq_id) {
    if (model == NULL) { set_error("bridge_model_mtp_seq_ckpt_restore_dft: model is NULL"); return -1; }
    InternalModel* im = (InternalModel*)model;
    if (im->mtp == NULL) { set_error("bridge_model_mtp_seq_ckpt_restore_dft: MTP helper is not active"); return -1; }
    if (bridge_mtp_seq_ckpt_restore_dft(im->mtp, seq_id) != 0) {
        set_error("bridge_model_mtp_seq_ckpt_restore_dft: helper rejected draft restore");
        return -1;
    }
    return 0;
}

ModelMetadata bridge_get_model_metadata(ModelHandle model) {
    ModelMetadata metadata = {0};

    if (model == NULL) return metadata;

    InternalModel *im = (InternalModel *)model;

    // Получаем название архитектуры из метаданных
    char arch_buffer[256];
    int arch_len = llama_model_meta_val_str(im->model, "general.architecture", arch_buffer, sizeof(arch_buffer) - 1);
    if (arch_len > 0) {
        metadata.architecture = strdup(arch_buffer);
    } else {
        metadata.architecture = strdup("unknown");
    }

    // Получаем описание
    char desc_buffer[512];
    int desc_len = llama_model_meta_val_str(im->model, "general.description", desc_buffer, sizeof(desc_buffer) - 1);
    if (desc_len > 0) {
        metadata.description = strdup(desc_buffer);
    } else {
        metadata.description = strdup("");
    }

    // Параметры модели
    metadata.context_length = (int)llama_model_n_ctx_train(im->model);
    metadata.n_layers = (int)llama_model_n_layer(im->model);
    metadata.n_heads = (int)llama_model_n_head(im->model);
    metadata.n_head_kv = (int)llama_model_n_head_kv(im->model);  // public API

    int _n_embd = (int)llama_model_n_embd(im->model); int _n_heads = (int)llama_model_n_head(im->model);
    metadata.n_embd = _n_embd;
    metadata.n_vocab = (int)llama_vocab_n_tokens(im->vocab);
    metadata.size_total = 0; // будет заполнено из Go-уровня через stat()

    // R705 (2026-11-24): ШИРИНА ГОЛОВЫ K/V — РЕАЛЬНАЯ, а не n_embd/n_heads.
    //
    // ЧТО БЫЛО НЕ ТАК. Здесь стояло `n_embd / n_heads` с комментарием «n_embd_head_k/v
    // are NOT in public llama.h header». Для Qwen3-4B это 2560/32 = 80 при реальных
    // 128 (тензоры blk.*.attn_q = 32×128, attn_k = 8×128), для gemma-4-E4B —
    // 320 при 512 (ключ gemma4.attention.key_length), для Inkling-2-Mini —
    // 96 при 128. Число публиковалось в /api/models (head_dim_k) и уезжало в
    // балансер: KV/токен занижался (Qwen3-4B — на 60 %), «сколько окна влезет»
    // завышалось, R659 мог поднять окно, которое физически не помещается.
    //
    // ЧТО ТЕПЕРЬ. Число берётся из llama.cpp — из тех же полей, которые движок
    // использует для KV-cache:
    //   * src/llama-model.cpp:1659-1663 — hparams.n_embd_head_k_full := n_embd/n_head,
    //     затем ПЕРЕОПРЕДЕЛЯЕТСЯ ключом LLM_KV_ATTENTION_KEY_LENGTH
    //     (<arch>.attention.key_length); аналогично value_length;
    //   * src/llama-hparams.h:92-95 — сами поля n_embd_head_k_full/v_full;
    //   * src/llama-model.h:812-818 — struct llama_model с полем llama_hparams hparams.
    // Читает их extern "C"-фасад csrc/model_hparams.cpp (в публичном llama.h
    // b12642 доступа к hparams нет — только n_embd/n_head/n_head_kv).
    //
    // Само решение «что публиковать и как это назвать» вынесено в чистую функцию
    // bridge_head_dim_resolve (c/bridge/head_dim.c): её проверяет standalone-тест
    // c/bridge/tests/test_head_dim.c. Источник (GGUF/COMPUTED) едет в API полем
    // head_dim_source, чтобы занижение больше не выглядело измерением.
    {
        char key_k[256];
        char key_v[256];
        snprintf(key_k, sizeof(key_k), "%s.attention.key_length", metadata.architecture);
        snprintf(key_v, sizeof(key_v), "%s.attention.value_length", metadata.architecture);
        const int meta_k = bridge_model_meta_int(im->model, key_k);
        const int meta_v = bridge_model_meta_int(im->model, key_v);

        const bridge_head_dim hd = bridge_head_dim_resolve(
            _n_embd, _n_heads,
            ollamalegion_model_head_dim_k_full(im->model),
            ollamalegion_model_head_dim_v_full(im->model),
            meta_k, meta_v);

        metadata.n_embd_head_k = hd.head_dim_k;
        metadata.n_embd_head_v = hd.head_dim_v;
        metadata.head_dim_source = hd.source;

        // Громко о расхождении с прежней формулой: именно это число теперь
        // меняет KV/токен и решения балансера, и оно обязано быть в логе загрузки.
        if (_n_heads > 0 && hd.head_dim_k > 0 && hd.head_dim_k != _n_embd / _n_heads) {
            printf("[bridge] R705: head_dim K/V из модели = %d/%d (формула n_embd/n_heads = %d, n_embd=%d n_heads=%d); источник: %s\n",
                   hd.head_dim_k, hd.head_dim_v, _n_embd / _n_heads, _n_embd, _n_heads,
                   hd.source == BRIDGE_HEAD_DIM_SOURCE_GGUF ? "attention.key_length" : "n_embd/n_heads");
        }
    }

    return metadata;
}

// ============================================================
// Освобождение памяти
// ============================================================

void bridge_free_inference_result(InferenceResult* result) {
    if (result == NULL) return;
    if (result->output) free(result->output);
    if (result->error_msg) free(result->error_msg);
    memset(result, 0, sizeof(InferenceResult));
}

void bridge_free_model_metadata(ModelMetadata* metadata) {
    if (metadata == NULL) return;
    if (metadata->description) free(metadata->description);
    if (metadata->architecture) free(metadata->architecture);
    memset(metadata, 0, sizeof(ModelMetadata));
}

void bridge_free_string(char* str) {
    if (str) free(str);
}

const char* bridge_last_error(void) {
    return last_error;
}

// ============================================================
// Tokenization utilities — реальный подсчёт токенов
// ============================================================

int32_t bridge_count_tokens(ModelHandle model, const char* text) {
    if (model == NULL || text == NULL) return -1;

    InternalModel *im = (InternalModel *)model;
    if (im->vocab == NULL) return -1;

    int n_tokens = -llama_tokenize(im->vocab, text, (int)strlen(text), NULL, 0, true, true);
    if (n_tokens < 0) return -1;
    return n_tokens;
}

// bridge_tokenize — Round 15.1: токенизация в int32 массив для batched path.
int32_t bridge_tokenize(ModelHandle model, const char* text, int32_t* out_buf, int32_t out_buf_size) {
    if (model == NULL || text == NULL || out_buf == NULL || out_buf_size <= 0) {
        set_error("bridge_tokenize: invalid args");
        return -2;
    }

    InternalModel *im = (InternalModel *)model;
    if (im->vocab == NULL) {
        set_error("bridge_tokenize: model vocab is NULL");
        return -1;
    }

    int text_len = (int)strlen(text);

    // Первый вызов: узнаём сколько токенов нужно.
    int n_tokens = -llama_tokenize(im->vocab, text, text_len, NULL, 0, true, true);
    if (n_tokens < 0) {
        set_error("bridge_tokenize: llama_tokenize returned negative");
        return -1;
    }

    if (n_tokens > out_buf_size) {
        set_error("bridge_tokenize: out_buf too small");
        return -1;
    }

    // Второй вызов: пишем токены в out_buf.
    int actual = llama_tokenize(im->vocab, text, text_len, out_buf, n_tokens, true, true);
    if (actual < 0) {
        set_error("bridge_tokenize: second llama_tokenize pass failed");
        return -1;
    }
    return (int32_t)actual;
}

// bridge_token_to_piece — Round 15.1: конвертирует int32 токен в UTF-8 bytes.
// Нужно для batched_infer_stream (BatchedScheduler возвращает int32 токены;
// Go-код в Backend.GenerateBatchedStream конвертит каждый через эту функцию
// для SSE-стрима клиенту).
//
// Семантика lstrip=0 (default) — сохраняет ведущий space для первого токена
// в "свежем" слове, что соответствует поведению bridge_infer_stream.
//
// R867-fix (2026-12-18): special=true, как в legacy bridge_infer_stream.
// Иначе batched-путь терял <think>/</think>/<tool_call> (это special tokens),
// и структурный PEG-парсер воркера получал текст без границ каналов/вызовов
// (Qwen4/Cline: пустой разбор -> R909-восстановление и цикл вызовов).
// EOG не отдаём: legacy-путь останавливается до него.
//
// Контракт возврата:
//   >= 0 — bytes written в out_buf (НЕ включая '\0'; null-terminated если
//          хватает места)
//   -1   — bridge internal error
//   -2   — invalid args
int32_t bridge_token_to_piece(ModelHandle model, int32_t token, char* out_buf, int32_t buf_size) {
    if (model == NULL || out_buf == NULL || buf_size <= 0) {
        set_error("bridge_token_to_piece: invalid args (model/out_buf NULL or buf_size <= 0)");
        return -2;
    }

    InternalModel *im = (InternalModel *)model;
    if (im->vocab == NULL) {
        set_error("bridge_token_to_piece: model vocab is NULL");
        return -1;
    }

    if (llama_vocab_is_eog(im->vocab, (llama_token)token)) {
        out_buf[0] = '\0';
        return 0;
    }

    // llama_token_to_piece возвращает число байт (без '\0'). Если >= buf_size —
    // текст обрезан. Caller может retry с большим буфером.
    int n = llama_token_to_piece(im->vocab, (llama_token)token, out_buf, (int)buf_size - 1, 0, true);
    if (n < 0) {
        set_error("bridge_token_to_piece: llama_token_to_piece returned negative");
        return -1;
    }
    // Null-terminate если есть место (для удобства Go-caller'а).
    if (n < buf_size) {
        out_buf[n] = '\0';
    } else {
        out_buf[buf_size - 1] = '\0';
    }
    return (int32_t)n;
}

// R1126: Data-driven list of reserved/special token texts. A chat template that
// references a token makes it part of the protocol and it stays visible; every
// other control/user-defined/unknown/EOG/placeholder token is suppressed by the
// worker before content/reasoning/tool parsing. No token-family names are
// hardcoded here.
static bool bridge_is_reserved_special_token_r1126(
    const struct llama_vocab* vocab,
    llama_token token
) {
    if (vocab == NULL) {
        return false;
    }
    const enum llama_token_attr attr = llama_vocab_get_attr(vocab, token);
    if ((attr & (LLAMA_TOKEN_ATTR_CONTROL | LLAMA_TOKEN_ATTR_USER_DEFINED |
                 LLAMA_TOKEN_ATTR_UNKNOWN | LLAMA_TOKEN_ATTR_UNUSED)) != 0) {
        return true;
    }
    return llama_vocab_is_eog(vocab, token);
}

static int32_t bridge_count_special_tokens_r1126(const struct llama_vocab* vocab) {
    if (vocab == NULL) {
        return -1;
    }
    const int32_t n = (int32_t)llama_vocab_n_tokens(vocab);
    int32_t count = 0;
    for (int32_t id = 0; id < n; id++) {
        if (!bridge_is_reserved_special_token_r1126(vocab, (llama_token)id)) {
            continue;
        }
        const char* text = llama_vocab_get_text(vocab, (llama_token)id);
        if (text == NULL || text[0] == '\0') {
            continue;
        }
        count++;
    }
    return count;
}

int32_t bridge_get_special_token_count(void* model) {
    if (model == NULL) {
        return -1;
    }
    InternalModel* im = (InternalModel*)model;
    if (im->vocab == NULL) {
        return -1;
    }
    return bridge_count_special_tokens_r1126(im->vocab);
}

int32_t bridge_get_special_token_text(
    void* model,
    int32_t ordinal,
    char* out_buf,
    int32_t out_buf_size
) {
    if (model == NULL || ordinal < 0) {
        set_error("bridge_get_special_token_text: invalid args");
        return -2;
    }
    InternalModel* im = (InternalModel*)model;
    if (im->vocab == NULL) {
        set_error("bridge_get_special_token_text: model vocab is NULL");
        return -1;
    }
    const int32_t n = (int32_t)llama_vocab_n_tokens(im->vocab);
    int32_t seen = 0;
    for (int32_t id = 0; id < n; id++) {
        if (!bridge_is_reserved_special_token_r1126(im->vocab, (llama_token)id)) {
            continue;
        }
        const char* text = llama_vocab_get_text(im->vocab, (llama_token)id);
        if (text == NULL || text[0] == '\0') {
            continue;
        }
        if (seen != ordinal) {
            seen++;
            continue;
        }
        const size_t len = strlen(text);
        if (out_buf == NULL || out_buf_size <= 0 || (size_t)out_buf_size <= len) {
            return (int32_t)len;
        }
        memcpy(out_buf, text, len + 1);
        return (int32_t)len;
    }
    set_error("bridge_get_special_token_text: ordinal out of range");
    return -2;
}

const char* bridge_version(void) {
    return "0.2.0 (real llama.cpp linked)";
}

// ============================================================
// Round 31 #6 (2026-08-09): Abort API implementation
// ============================================================

// bridge_request_abort — пометить текущий/следующий infer для данной модели
// как aborted. Проверяется C-bridge между llama_decode батчами (atomic_load).
// Модель остаётся загруженной; abort НЕ вызывает UnloadModel.
//
// SAFETY: thread-safe. atomic_store с relaxed memory ordering (default).
// Можно вызывать из любой горутины, включая cgo thread из Go.
//
// Возвращает 0 при успехе, -1 если model == NULL.
int bridge_request_abort(ModelHandle model) {
    if (model == NULL) return -1;
    InternalModel *im = (InternalModel *)model;
    atomic_store(&im->abort_requested, 1);
    return 0;
}

// R83 (2026-09-29): bridge_infer_abort_create — per-inference abort flag,
// создаваемый ДО старта генерации.
//
// ЗАЧЕМ. До этой правки флаг был atomic_int на СТЕКЕ внутри bridge_infer /
// bridge_infer_stream, и его адрес уходил в out_abort_flag только при входе —
// то есть Go узнавал флаг лишь ПОСЛЕ возврата из блокирующего C-вызова, когда
// генерация уже закончилась. Go-side AbortWatcher (abort_watcher.go) создавался
// в streamWithAbort уже после GenerateStream, поэтому ctx.Done() от оборванного
// клиента физически не мог поставить флаг: генерация продолжалась до n_predict.
// Живой симптом: клиент нажал Cancel (Cline/WebUI), соединение закрыто, а
// модель продолжает считать токены — по логам cppworker видно активные генерации.
//
// Теперь флаг создаётся Go-стороной ЗАРАНЕЕ, передаётся в C как параметр, и
// AbortWatcher вооружается до запуска генерации. Флаг можно переиспользовать
// для повторной попытки (bridge_infer_abort_reset).
int32_t* bridge_infer_abort_create(void) {
    atomic_int* flag = (atomic_int*)malloc(sizeof(atomic_int));
    if (flag == NULL) {
        set_error("out of memory: failed to allocate abort flag");
        return NULL;
    }
    atomic_init(flag, 0);
    return (int32_t*)flag;
}

void bridge_infer_abort_reset(int32_t* abort_flag) {
    if (abort_flag == NULL) return;
    atomic_store((atomic_int*)abort_flag, 0);
}

// R63 (2026-09-15): bridge_set_infer_abort — установить per-inference abort flag.
//
// Эта функция заменяет bridge_request_abort(model) для streaming cancel.
// Per-model abort (atomic_store(&im->abort_requested, 1)) отменял ВСЕ активные
// infers для модели — что ломало OpenWebUI streaming при многопользовательской
// нагрузке (race condition R60.58).
//
// Per-infer flag — atomic_int на стеке внутри bridge_infer / bridge_infer_stream.
// Указатель на этот flag возвращается через out_abort_flag параметр.
// Go-side получает unsafe.Pointer и использует sync/atomic для store/load.
//
// SAFETY:
//   - thread-safe (atomic_store с relaxed memory ordering)
//   - safe to call with NULL flag (no-op)
//   - safe to call AFTER infer завершился — atomic store на int32 безопасен
//     даже после выхода из scope (не деферenced C, просто значение в стеке
//     вызывающего thread'а уже неактуально, но store не UB)
//   - safe to call из любой горутины (включая ctx.Done watcher)
void bridge_set_infer_abort(int32_t* abort_flag, int32_t value) {
    if (abort_flag == NULL) return;
    atomic_store((atomic_int*)abort_flag, value);
}

// R63 (2026-09-15): bridge_get_infer_abort — прочитать текущее значение
// per-inference abort flag. Используется для диагностики и тестов.
// thread-safe (atomic_load с relaxed memory ordering).
int32_t bridge_get_infer_abort(int32_t* abort_flag) {
    if (abort_flag == NULL) return 0;
    return atomic_load((atomic_int*)abort_flag);
}

// bridge_request_abort_all — DECISION Q1 (см. plans/cppworker-abort-api/PLAN.md §2.8):
// no-op в C. cppworker shutdown итерирует свой Go-side registry моделей
// (Backend.models в internal/cppbackend/backend.go) и вызывает
// bridge_request_abort на каждую. C-функция оставлена для API completeness
// и для будущего использования если добавим g_models_list в C.
void bridge_request_abort_all(void) {
    // No-op by design. См. DECISION Q1 в PLAN.md.
}

// bridge_is_aborted — диагностика (для тестов и логов).
// Возвращает true если для данной модели был подан abort request.
bool bridge_is_aborted(ModelHandle model) {
    if (model == NULL) return false;
    InternalModel *im = (InternalModel *)model;
    return atomic_load(&im->abort_requested) == 1;
}

// ============================================================
// R60.57 (2026-09-13): Load-cancel API
// ============================================================
//
// Зеркало Round 31 #6 inference abort API, но для фазы model load.
// bridge_request_load_abort устанавливает atomic flag в InternalModel.
// bridge_load_model проверяет его в 3 checkpoints (после llama_model_load_from_file,
// после llama_init_from_model, после population InternalModel) и освобождает
// partial state + возвращает NULL с BRIDGE_ERR_ABORTED-style ошибкой.
//
// Контракт (как у bridge_request_abort):
//   - Thread-safe (atomic_store с relaxed memory ordering)
//   - Idempotent: повторные вызовы безопасны (atomic flag уже = 1)
//   - Можно вызывать из любой горутины (включая cgo thread из Go watcher)
//   - Если model == NULL — return -1
//
// Отличия от inference abort:
//   - Handle выдаётся Go-стороне ДО возврата из bridge_load_model
//     (Phase 3-4 — отдельный plumbing, см. plans/cppworker-cancellable-load/PLAN.md).
//     В Phase 1 Go-binding просто предоставляет примитивы; интеграция с
//     ctx.Done watcher — Phase 3.
//   - При срабатывании bridge_load_model возвращает NULL (не BRIDGE_ERR_ABORTED
//     через int — тип возврата ModelHandle уже NULL). Go-binding маппит
//     NULL → error с errors.Is(err, ErrAborted) == true.

// bridge_request_load_abort — пометить in-progress model load как aborted.
// Проверяется C-bridge в checkpoints внутри bridge_load_model (atomic_load).
// Если abort сработал — bridge_load_model освобождает partial state и
// возвращает NULL с informative error_msg. Если abort приходит после
// завершения load — flag остаётся в im, но никаких checkpoints не осталось
// (load уже finished), поэтому effect = no-op. Idempotent.
//
// SAFETY: thread-safe. atomic_store с relaxed memory ordering (default).
// Можно вызывать из любой горутины, включая cgo thread из Go-стороны.
//
// Возвращает 0 при успехе, -1 если model == NULL.
int bridge_request_load_abort(ModelHandle model) {
    if (model == NULL) return -1;
    InternalModel *im = (InternalModel *)model;
    atomic_store(&im->load_abort_requested, 1);
    return 0;
}

// bridge_request_load_abort_all — DECISION Q1 (mirror bridge_request_abort_all):
// no-op в C. cppworker shutdown итерирует свой Go-side registry моделей
// (Backend.models в internal/cppbackend/backend.go) и вызывает
// bridge_request_load_abort на каждую in-progress загрузку. C-функция
// оставлена для API completeness и для будущего использования если
// добавим g_models_list в C.
void bridge_request_load_abort_all(void) {
    // No-op by design. См. DECISION Q1 в plans/cppworker-abort-api/PLAN.md.
}

// bridge_is_load_aborted — диагностика (для тестов и логов).
// Возвращает true если для данной модели был подан load abort request.
// В отличие от bridge_is_aborted, после успешного завершения load флаг
// НЕ сбрасывается автоматически (нет post-load resetter). Это OK —
// load завершился, дальнейшие проверки флага не релевантны (checkpoints
// в bridge_load_model уже отработали).
bool bridge_is_load_aborted(ModelHandle model) {
    if (model == NULL) return false;
    InternalModel *im = (InternalModel *)model;
    return atomic_load(&im->load_abort_requested) == 1;
}

// R215: прогресс чтения весов (0..100). -1 = handle невалиден.
int bridge_get_load_progress(ModelHandle model) {
    if (model == NULL) return -1;
    InternalModel *im = (InternalModel *)model;
    int pct = atomic_load(&im->load_progress_pct);
    if (pct < 0) return 0;
    if (pct > 100) return 100;
    return pct;
}

// R215: прогресс загрузки по пути модели. -1 = путь не загружается сейчас.
//
// Читать по строке, а не по handle, обязательно: пока загрузка идёт, её
// InternalModel может быть освобождён на пути ошибки (см. реестр выше).
int bridge_load_progress_by_path(const char * path) {
    int idx = load_progress_find(path);
    if (idx < 0) return -1;
    int pct = atomic_load(&g_load_progress[idx].pct);
    if (pct < 0) return 0;
    if (pct > 100) return 100;
    return pct;
}

// R215: снять запись реестра после завершения загрузки (успех или ошибка).
// Зовётся Go-стороной в defer — без этого слоты кончились бы после четырёх
// разных загрузок.
void bridge_clear_load_progress(const char * path) {
    load_progress_unregister(path);
}

#endif // GO_BRIDGE_LLAMA_STUB guard

