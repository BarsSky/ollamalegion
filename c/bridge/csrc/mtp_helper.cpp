// mtp_helper.cpp — R1142: draft/MTP-контекст и common_speculative.
//
// Это первый этап изолированного MTP-helper'а. Здесь нет inference loop:
// target/draft контексты и spec-объект создаются при загрузке модели и
// освобождаются при unload. Следующий этап добавит draft/verify/streaming;
// до него operatorLoad.mtp остаётся запрещённым, чтобы не выпустить
// «MTP-кнопку» без рабочего механизма.
#include "mtp_helper.h"

#include "llama.h"
#include "common.h"
#include "speculative.h"

#include <algorithm>
#include <cstring>
#include <cstdio>
#include <cstdint>
#include <new>

struct bridge_mtp_handle {
    llama_model*   model   = nullptr;
    llama_context* ctx_tgt = nullptr;
    llama_context* ctx_dft = nullptr;
    common_speculative* spec = nullptr;
    int max_draft = 3;
};

static void mtp_set_error(char** error_msg, const char* msg) {
    if (error_msg != nullptr) {
        *error_msg = strdup(msg != nullptr ? msg : "MTP helper error");
    }
}

extern "C" struct bridge_mtp_handle* bridge_mtp_create(
        void* model_v,
        void* ctx_tgt_v,
        int max_draft,
        char** error_msg) {
    if (error_msg != nullptr) *error_msg = nullptr;
    auto* model   = static_cast<llama_model*>(model_v);
    auto* ctx_tgt = static_cast<llama_context*>(ctx_tgt_v);
    if (model == nullptr || ctx_tgt == nullptr) {
        mtp_set_error(error_msg, "MTP helper: target model/context is NULL");
        return nullptr;
    }
    if (max_draft <= 0) max_draft = 3;
    if (llama_model_n_layer_nextn(model) <= 0) {
        mtp_set_error(error_msg, "MTP helper: target model has no MTP/NextN layer");
        return nullptr;
    }

    // Draft-контекст использует тот же target model и target context как
    // ctx_other; ctx_type=MTP — обязателен. Target context был создан с
    // n_outputs_max/n_outputs_max_per_seq и n_rs_seq в bridge_load_model.
    llama_context_params cp = llama_context_default_params();
    cp.ctx_type            = LLAMA_CONTEXT_TYPE_MTP;
    cp.ctx_other          = ctx_tgt;
    cp.n_ctx              = llama_n_ctx(ctx_tgt);
    cp.n_batch            = llama_n_batch(ctx_tgt);
    cp.n_ubatch           = llama_n_ubatch(ctx_tgt);
    cp.n_threads          = llama_n_threads(ctx_tgt);
    cp.n_threads_batch    = llama_n_threads_batch(ctx_tgt);
    cp.n_seq_max          = 1;
    cp.n_rs_seq           = 0;
    cp.n_outputs_max      = std::max<uint32_t>(1, llama_n_batch(ctx_tgt));
    cp.n_outputs_max_per_seq = (uint32_t) (max_draft + 1);

    llama_context* ctx_dft = llama_init_from_model(model, cp);
    if (ctx_dft == nullptr) {
        mtp_set_error(error_msg, "MTP helper: failed to create draft/MTP context");
        return nullptr;
    }

    common_params_speculative sp;
    sp.types = { COMMON_SPECULATIVE_TYPE_DRAFT_MTP };
    sp.draft.ctx_tgt = ctx_tgt;
    sp.draft.ctx_dft = ctx_dft;
    sp.draft.n_max   = max_draft;
    sp.draft.n_min   = 0;
    // Keep backend_sampling default (true): MTP draft sampler is tiny top-k.
    // Context is paired through ctx_other; do not set ctx_paired (we created
    // the context directly and did not plan shared compute buffers).

    common_speculative* spec = nullptr;
    try {
        spec = common_speculative_init(sp, 1);
    } catch (const std::exception& e) {
        mtp_set_error(error_msg, e.what());
        spec = nullptr;
    }
    if (spec == nullptr) {
        llama_free(ctx_dft);
        if (error_msg != nullptr && *error_msg == nullptr) {
            mtp_set_error(error_msg, "MTP helper: common_speculative_init failed");
        }
        return nullptr;
    }

    auto* h = new (std::nothrow) bridge_mtp_handle();
    if (h == nullptr) {
        common_speculative_free(spec);
        llama_free(ctx_dft);
        mtp_set_error(error_msg, "MTP helper: out of memory");
        return nullptr;
    }
    h->model     = model;
    h->ctx_tgt   = ctx_tgt;
    h->ctx_dft   = ctx_dft;
    h->spec      = spec;
    h->max_draft = max_draft;
    return h;
}

extern "C" void bridge_mtp_destroy(struct bridge_mtp_handle* handle) {
    if (handle == nullptr) return;
    if (handle->spec != nullptr) {
        common_speculative_free(handle->spec);
        handle->spec = nullptr;
    }
    if (handle->ctx_dft != nullptr) {
        llama_free(handle->ctx_dft);
        handle->ctx_dft = nullptr;
    }
    delete handle;
}
