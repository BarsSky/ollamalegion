// mtp_helper.h — R1142/R1143: изолированный C++ helper MTP.
//
// Helper создаёт draft/MTP-контекст и common_speculative и выполняет
// draft -> verify -> accept/rollback для одного sequence. C-мост получает
// opaque handle и не зависит от C++ типов llama.cpp. Полный streaming/nonstream
// output подключается через bridge_mtp_generate; reasoning budget пока
// fallback на обычный decode-путь (см. bridge.c).
#ifndef OLLAMALEGION_MTP_HELPER_H
#define OLLAMALEGION_MTP_HELPER_H

#include "bridge.h"

#ifdef __cplusplus
extern "C" {
#endif

// R1143: callback and product API. Callback returns non-zero on success
// (same contract as StreamCallback in bridge.c); zero means "stop".
typedef int (*bridge_mtp_stream_cb)(const char* text, int text_len, void* user_data);

struct bridge_mtp_handle;

// Создать MTP draft-контекст для target model/context и инициализировать
// common_speculative. model/ctx_tgt — непрозрачные llama_model*/llama_context*.
// При ошибке возвращает NULL и заполняет *error_msg (malloc, caller free).
// max_draft <= 0 → 3.
// R1167: P1 per-seq helper creation. n_seq=1 is the current product path;
// n_seq>1 is the foundation for BatchedScheduler MTP.
struct bridge_mtp_handle* bridge_mtp_create_nseq(
        void* model,
        void* ctx_tgt,
        int max_draft,
        int n_seq,
        char** error_msg);

// R1168: P2 per-seq primitives for BatchedScheduler MTP. The caller decodes
// target tokens with its own batch, then calls process_batch with the same
// grouped tokens. seq_id is bounded by helper n_seq.
int bridge_mtp_seq_begin(struct bridge_mtp_handle* handle, int seq_id,
                         const int32_t* tokens, int n_tokens);
int bridge_mtp_seq_process_batch(struct bridge_mtp_handle* handle,
                                 const int32_t* tokens, const int32_t* seq_ids,
                                 const int32_t* positions, int n_tokens);
int bridge_mtp_seq_draft(struct bridge_mtp_handle* handle, int seq_id,
                         int pos0, int32_t id_last, int n_max,
                         int32_t* out_tokens, int out_cap);
int bridge_mtp_seq_accept(struct bridge_mtp_handle* handle, int seq_id,
                          int n_accepted);
int bridge_mtp_seq_reset(struct bridge_mtp_handle* handle, int seq_id);
void bridge_mtp_seq_generated(struct bridge_mtp_handle* handle, int n_generated);

// R1171: per-seq checkpoint save/restore for partial draft acceptance.
int bridge_mtp_seq_ckpt_save(struct bridge_mtp_handle* handle, int seq_id,
                             int64_t n_tokens);
int bridge_mtp_seq_ckpt_restore_tgt(struct bridge_mtp_handle* handle, int seq_id);
int bridge_mtp_seq_ckpt_restore_dft(struct bridge_mtp_handle* handle, int seq_id);

struct bridge_mtp_handle* bridge_mtp_create(
    void* model,
    void* ctx_tgt,
    int max_draft,
    char** error_msg
);

void bridge_mtp_destroy(struct bridge_mtp_handle* handle);

// R1154: cumulative MTP acceptance counters. NULL handle → zeros.
void bridge_mtp_get_stats(
    const struct bridge_mtp_handle* handle,
    uint64_t* requests,
    uint64_t* drafted,
    uint64_t* accepted,
    uint64_t* generated
);

// R1143 (draft/probe): один запрос MTP-генерации с greedy sampling.
// Только для проверки helper'а на реальной MTP-модели; продуктовый путь
// использует C-мост и его sampling/output-обработку. output — malloc-строка.
int bridge_mtp_generate_greedy(
    struct bridge_mtp_handle* handle,
    const char* prompt,
    int n_predict,
    char** output,
    char** error_msg
);

// R1143: MTP generation с параметрами запроса. Это MVP для одного sequence:
// поддерживаются sampling/grammar/logit_bias/antiprompts; reasoning budget
// пока должен обрабатываться fallback-веткой (C-мост выбирает обычный путь).
// callback — streaming; output — malloc-строка с полным видимым ответом.
int bridge_mtp_generate(
    struct bridge_mtp_handle* handle,
    const char* prompt,
    const GenerationParams* params,
    bridge_mtp_stream_cb callback,
    void* user_data,
    int32_t* abort_flag,
    char** output,
    int* output_len,
    int* n_generated,
    char** error_msg
);

#ifdef __cplusplus
}
#endif

#endif // OLLAMALEGION_MTP_HELPER_H
