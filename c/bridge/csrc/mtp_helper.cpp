// mtp_helper.cpp — R1142: draft/MTP-контекст и common_speculative.
//
// R1143: helper содержит draft/verify loop, MTP-контексты и spec-объект.
// R1142 — создание контекстов при загрузке; R1143 — генерация и streaming
// через bridge_mtp_generate; R1142-greedy-probe оставлен как diagnostic.
// Reasoning budget и multi-sequence пока обрабатываются fallback-путём.
#include "mtp_helper.h"

#include "llama.h"
#include "common.h"
#include "sampling.h"
#include "speculative.h"

#include <algorithm>
#include <atomic>
#include <cstring>
#include <cstdio>
#include <cstdint>
#include <new>
#include <memory>
#include <string>
#include <vector>
#include <cstdlib>

struct bridge_mtp_handle {
    llama_model*   model   = nullptr;
    llama_context* ctx_tgt = nullptr;
    llama_context* ctx_dft = nullptr;
    common_speculative* spec = nullptr;
    int max_draft = 3;
    // P1 (R1167): number of sequences this helper is allowed to draft for.
    // The current product path creates n_seq=1; BatchedScheduler MTP will use
    // n_seq>1 together with per-seq draft/accept calls.
    int n_seq = 1;
    // P2 (R1168): per-seq prompt/draft scratch for BatchedScheduler MTP.
    std::vector<llama_tokens> prompts;
    std::vector<llama_tokens> draft_results;
    // P3 (R1171): per-seq target/draft checkpoints for partial-accept rollback.
    // Hybrid/recurrent contexts (Qwen4/Qwen3.8) cannot remove a rejected suffix
    // with seq_rm alone.
    std::vector<common_prompt_checkpoint> checkpoints;
    // R1154: acceptance observability. Atomics: /api/models may read stats
    // while a generation is still running.
    std::atomic<uint64_t> stat_requests{0};
    std::atomic<uint64_t> stat_drafted{0};
    std::atomic<uint64_t> stat_accepted{0};
    std::atomic<uint64_t> stat_generated{0};
};

static int32_t mtp_abort_flag_load(const int32_t* flag) {
#if defined(_MSC_VER)
    return *reinterpret_cast<const volatile int32_t*>(flag);
#else
    return __atomic_load_n(flag, __ATOMIC_RELAXED);
#endif
}

static void mtp_set_error(char** error_msg, const char* msg) {
    if (error_msg != nullptr) {
        *error_msg = strdup(msg != nullptr ? msg : "MTP helper error");
    }
}

extern "C" struct bridge_mtp_handle* bridge_mtp_create_nseq(
        void* model_v,
        void* ctx_tgt_v,
        int max_draft,
        int n_seq,
        char** error_msg) {
    if (error_msg != nullptr) *error_msg = nullptr;
    auto* model   = static_cast<llama_model*>(model_v);
    auto* ctx_tgt = static_cast<llama_context*>(ctx_tgt_v);
    if (model == nullptr || ctx_tgt == nullptr) {
        mtp_set_error(error_msg, "MTP helper: target model/context is NULL");
        return nullptr;
    }
    if (max_draft <= 0) max_draft = 3;
    if (n_seq <= 0) n_seq = 1;
    if (n_seq > 256) {
        mtp_set_error(error_msg, "MTP helper: n_seq exceeds engine limit 256");
        return nullptr;
    }
    if (llama_model_n_layer_nextn(model) <= 0) {
        // no MTP layer — helper cannot be created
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
    cp.n_seq_max          = (uint32_t) n_seq;
    cp.n_rs_seq           = 0;
    cp.n_outputs_max      = std::max<uint32_t>((uint32_t) n_seq, llama_n_batch(ctx_tgt));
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
        spec = common_speculative_init(sp, (uint32_t) n_seq);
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
    h->n_seq     = n_seq;
    h->prompts.resize((size_t) n_seq);
    h->draft_results.resize((size_t) n_seq);
    h->checkpoints.resize((size_t) n_seq);
    return h;
}

extern "C" struct bridge_mtp_handle* bridge_mtp_create(
        void* model_v,
        void* ctx_tgt_v,
        int max_draft,
        char** error_msg) {
    return bridge_mtp_create_nseq(model_v, ctx_tgt_v, max_draft, 1, error_msg);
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

// P2 (R1168): per-sequence primitives for BatchedScheduler. The target
// context is decoded by the caller; this API only advances the speculative
// state, drafts for one sequence, and records acceptance. Every seq_id is
// bounded by n_seq. These functions are not used by the single-sequence
// bridge_mtp_generate path yet.
extern "C" int bridge_mtp_seq_begin(
        struct bridge_mtp_handle* handle,
        int seq_id,
        const int32_t* tokens,
        int n_tokens) {
    if (handle == nullptr || handle->spec == nullptr || seq_id < 0 || seq_id >= handle->n_seq) {
        return -1;
    }
    if (n_tokens < 0 || (n_tokens > 0 && tokens == nullptr)) {
        return -1;
    }
    auto & prompt = handle->prompts[(size_t) seq_id];
    prompt.assign(tokens, tokens + n_tokens);
    common_speculative_begin(handle->spec, (llama_seq_id) seq_id, prompt);
    handle->stat_requests.fetch_add(1, std::memory_order_relaxed);
    return 0;
}

// Process target tokens that were already decoded by the caller. Tokens must
// be grouped by sequence (the MTP implementation relies on contiguous seq
// runs). positions[i] is the target position of tokens[i].
extern "C" int bridge_mtp_seq_process_batch(
        struct bridge_mtp_handle* handle,
        const int32_t* tokens,
        const int32_t* seq_ids,
        const int32_t* positions,
        int n_tokens) {
    if (handle == nullptr || handle->spec == nullptr || n_tokens < 0) {
        return -1;
    }
    if (n_tokens > 0 && (tokens == nullptr || seq_ids == nullptr || positions == nullptr)) {
        return -1;
    }
    for (int i = 0; i < n_tokens; ++i) {
        if (seq_ids[i] < 0 || seq_ids[i] >= handle->n_seq) {
            return -1;
        }
        if (i > 0 && seq_ids[i] < seq_ids[i - 1]) {
            return -1;
        }
    }
    common_batch batch(handle->ctx_tgt);
    for (int i = 0; i < n_tokens; ++i) {
        batch.add((llama_token) tokens[i], (llama_pos) positions[i], (llama_seq_id) seq_ids[i], false);
    }
    return common_speculative_process(handle->spec, batch) ? 0 : -1;
}

// Draft for one sequence. Returns the number of draft tokens copied into
// out_tokens, or -1 on error / out capacity too small.
extern "C" int bridge_mtp_seq_draft(
        struct bridge_mtp_handle* handle,
        int seq_id,
        int pos0,
        int32_t id_last,
        int n_max,
        int32_t* out_tokens,
        int out_cap) {
    if (handle == nullptr || handle->spec == nullptr || seq_id < 0 || seq_id >= handle->n_seq) {
        return -1;
    }
    if (out_cap < 0 || (out_cap > 0 && out_tokens == nullptr)) {
        return -1;
    }
    if (n_max <= 0) {
        n_max = handle->max_draft;
    }
    auto & dp = common_speculative_get_draft_params(handle->spec, (llama_seq_id) seq_id);
    auto & result = handle->draft_results[(size_t) seq_id];
    result.clear();
    dp.drafting = true;
    dp.n_max = n_max;
    dp.pos0 = (llama_pos) pos0;
    dp.id_last = (llama_token) id_last;
    dp.prompt = &handle->prompts[(size_t) seq_id];
    dp.result = &result;
    common_speculative_draft(handle->spec);
    if ((int) result.size() > out_cap) {
        return -1;
    }
    for (size_t i = 0; i < result.size(); ++i) {
        out_tokens[i] = (int32_t) result[i];
    }
    handle->stat_drafted.fetch_add(result.size(), std::memory_order_relaxed);
    return (int) result.size();
}

extern "C" void bridge_mtp_seq_generated(
        struct bridge_mtp_handle* handle,
        int n_generated) {
    if (handle != nullptr && n_generated > 0) {
        handle->stat_generated.fetch_add((uint64_t) n_generated, std::memory_order_relaxed);
    }
}

// R1182: clear per-seq speculative state when BatchedScheduler reuses a
// seq_id for a new request. Target KV is cleared by ClearSequence; the draft
// context is owned by the helper and kept old prompt/draft positions.
extern "C" int bridge_mtp_seq_reset(
        struct bridge_mtp_handle* handle,
        int seq_id) {
    if (handle == nullptr || seq_id < 0 || seq_id >= handle->n_seq) {
        return -1;
    }
    llama_memory_seq_rm(llama_get_memory(handle->ctx_dft), (llama_seq_id) seq_id, -1, -1);
    if (seq_id < (int) handle->prompts.size()) {
        handle->prompts[(size_t) seq_id].clear();
    }
    if (seq_id < (int) handle->draft_results.size()) {
        handle->draft_results[(size_t) seq_id].clear();
    }
    return 0;
}

extern "C" int bridge_mtp_seq_accept(
        struct bridge_mtp_handle* handle,
        int seq_id,
        int n_accepted) {
    if (handle == nullptr || handle->spec == nullptr || seq_id < 0 || seq_id >= handle->n_seq || n_accepted < 0) {
        return -1;
    }
    common_speculative_accept(handle->spec, (llama_seq_id) seq_id, (uint16_t) n_accepted);
    handle->stat_accepted.fetch_add((uint64_t) n_accepted, std::memory_order_relaxed);
    return 0;
}

// P3 (R1171): save target/draft checkpoint for one sequence before a verify
// batch. The caller passes the number of tokens already in the target context.
// Restore functions put the context back to the checkpoint and remove the
// suffix past pos_max, matching the single-sequence MTP loop.
extern "C" int bridge_mtp_seq_ckpt_save(
        struct bridge_mtp_handle* handle,
        int seq_id,
        int64_t n_tokens) {
    if (handle == nullptr || seq_id < 0 || seq_id >= handle->n_seq) {
        return -1;
    }
    auto & ck = handle->checkpoints[(size_t) seq_id];
    llama_memory_t mem = llama_get_memory(handle->ctx_tgt);
    ck.update_pos(
        n_tokens,
        llama_memory_seq_pos_min(mem, (llama_seq_id) seq_id),
        llama_memory_seq_pos_max(mem, (llama_seq_id) seq_id));
    // RS (n_rs_seq>0, Qwen3.8/Qwen4 hybrid) supports bounded partial removal
    // diagnostics, but plain seq_rm did not actually drop the verify suffix in
    // the live probe; checkpoint the full sequence state for FULL *and* RS.
    const bool tgt_ckpt = common_context_can_seq_rm(handle->ctx_tgt) == COMMON_CONTEXT_SEQ_RM_TYPE_FULL ||
                          common_context_can_seq_rm(handle->ctx_tgt) == COMMON_CONTEXT_SEQ_RM_TYPE_RS;
    const bool dft_ckpt = common_context_can_seq_rm(handle->ctx_dft) == COMMON_CONTEXT_SEQ_RM_TYPE_FULL ||
                          common_context_can_seq_rm(handle->ctx_dft) == COMMON_CONTEXT_SEQ_RM_TYPE_RS;
    if (tgt_ckpt) {
        ck.update_tgt(handle->ctx_tgt, (llama_seq_id) seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY);
    }
    if (dft_ckpt) {
        ck.update_dft(handle->ctx_dft, (llama_seq_id) seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY);
    }
    return 0;
}

extern "C" int bridge_mtp_seq_ckpt_restore_tgt(
        struct bridge_mtp_handle* handle,
        int seq_id) {
    if (handle == nullptr || seq_id < 0 || seq_id >= handle->n_seq) {
        return -1;
    }
    auto & ck = handle->checkpoints[(size_t) seq_id];
    const auto tgt_rm = common_context_can_seq_rm(handle->ctx_tgt);
    if (tgt_rm == COMMON_CONTEXT_SEQ_RM_TYPE_FULL || tgt_rm == COMMON_CONTEXT_SEQ_RM_TYPE_RS) {
        if (!ck.load_tgt(handle->ctx_tgt, (llama_seq_id) seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
            return -1;
        }
    }
    // Remove the verify suffix in both modes. For FULL contexts the state was
    // restored first; for ordinary attention this is the seq_rm that the
    // single-sequence loop performs after sampling.
    llama_memory_t mem = llama_get_memory(handle->ctx_tgt);
    llama_memory_seq_rm(mem, (llama_seq_id) seq_id, ck.pos_max + 1, -1);
    return 0;
}

extern "C" int bridge_mtp_seq_ckpt_restore_dft(
        struct bridge_mtp_handle* handle,
        int seq_id) {
    if (handle == nullptr || seq_id < 0 || seq_id >= handle->n_seq) {
        return -1;
    }
    auto & ck = handle->checkpoints[(size_t) seq_id];
    const auto dft_rm = common_context_can_seq_rm(handle->ctx_dft);
    if (dft_rm == COMMON_CONTEXT_SEQ_RM_TYPE_FULL || dft_rm == COMMON_CONTEXT_SEQ_RM_TYPE_RS) {
        if (!ck.load_dft(handle->ctx_dft, (llama_seq_id) seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
            return -1;
        }
    }
    llama_memory_seq_rm(llama_get_memory(handle->ctx_dft), (llama_seq_id) seq_id, ck.pos_max + 1, -1);
    return 0;
}

// R1154: acceptance counters for /api/models and diagnostics. Counters are
// cumulative for the loaded helper and reset on reload.
extern "C" void bridge_mtp_get_stats(
        const struct bridge_mtp_handle* handle,
        uint64_t* requests,
        uint64_t* drafted,
        uint64_t* accepted,
        uint64_t* generated) {
    if (requests != nullptr) {
        *requests = handle != nullptr ? handle->stat_requests.load(std::memory_order_relaxed) : 0;
    }
    if (drafted != nullptr) {
        *drafted = handle != nullptr ? handle->stat_drafted.load(std::memory_order_relaxed) : 0;
    }
    if (accepted != nullptr) {
        *accepted = handle != nullptr ? handle->stat_accepted.load(std::memory_order_relaxed) : 0;
    }
    if (generated != nullptr) {
        *generated = handle != nullptr ? handle->stat_generated.load(std::memory_order_relaxed) : 0;
    }
}

// R1143: проверочный MTP-цикл (greedy) для live-валидации helper'а.
//
// Это ещё НЕ продуктовый путь: он не обрабатывает XML/reasoning/antiprompts
// и не маппит полный GenerationParams. Зато он использует те же
// target/draft/context/spec, что и будущий streaming helper, и позволяет
// проверить draft -> verify -> accept/rollback на реальном MTP GGUF.
extern "C" int bridge_mtp_generate_greedy(
        struct bridge_mtp_handle* handle,
        const char* prompt,
        int n_predict,
        char** output,
        char** error_msg) {
    if (output != nullptr) *output = nullptr;
    if (error_msg != nullptr) *error_msg = nullptr;
    if (handle == nullptr || prompt == nullptr) {
        mtp_set_error(error_msg, "MTP generate: NULL handle/prompt");
        return 1;
    }
    if (n_predict <= 0) n_predict = 32;

    llama_model*   model   = handle->model;
    llama_context* ctx_tgt = handle->ctx_tgt;
    llama_context* ctx_dft = handle->ctx_dft;
    if (model == nullptr || ctx_tgt == nullptr || ctx_dft == nullptr || handle->spec == nullptr) {
        mtp_set_error(error_msg, "MTP generate: helper is not initialized");
        return 1;
    }
    if (handle->n_seq != 1) {
        mtp_set_error(error_msg, "MTP generate: single-sequence path called with n_seq>1");
        return 1;
    }
    handle->stat_requests.fetch_add(1, std::memory_order_relaxed);

    const llama_vocab* vocab = llama_model_get_vocab(model);
    const llama_seq_id seq_id = 0;

    // common_context_can_seq_rm() may return early for RS contexts without
    // clearing; clear both memories explicitly between requests. Without this,
    // Qwen3.8 M-RoPE rejects a new prompt at position 0 (last position = 14).
    llama_memory_clear(llama_get_memory(ctx_tgt), true);
    llama_memory_clear(llama_get_memory(ctx_dft), true);

    // Our target context has n_rs_seq>0, so partial removal is normally available.
    const common_context_seq_rm_type tgt_rm = common_context_can_seq_rm(ctx_tgt);
    const common_context_seq_rm_type dft_rm = common_context_can_seq_rm(ctx_dft);
    const bool use_ckpt_tgt = tgt_rm == COMMON_CONTEXT_SEQ_RM_TYPE_FULL;
    const bool use_ckpt_dft = dft_rm == COMMON_CONTEXT_SEQ_RM_TYPE_FULL;

    llama_set_embeddings(ctx_tgt, false);

    std::vector<llama_token> inp = common_tokenize(ctx_tgt, prompt, true, true);
    if (inp.size() < 2) {
        mtp_set_error(error_msg, "MTP generate: prompt must contain at least 2 tokens");
        return 1;
    }
    if (inp.size() > (size_t) llama_n_ctx(ctx_tgt)) {
        mtp_set_error(error_msg, "MTP generate: prompt exceeds context");
        return 1;
    }
    if (inp.size() > (size_t) llama_n_batch(ctx_tgt)) {
        mtp_set_error(error_msg, "MTP generate: prompt exceeds batch size");
        return 1;
    }

    // Same greedy setup as the bridge probe (no grammar/penalties/reasoning).
    common_params_sampling sp;
    sp.temp = 0.0f;
    sp.top_k = 1;
    sp.top_p = 1.0f;
    sp.min_p = 0.0f;
    sp.typ_p = 1.0f;
    sp.penalty_last_n = 0;
    sp.n_prev = 0;

    common_sampler_ptr smpl;
    try {
        smpl.reset(common_sampler_init(model, sp));
    } catch (const std::exception& e) {
        mtp_set_error(error_msg, e.what());
        return 1;
    }
    if (!smpl) {
        mtp_set_error(error_msg, "MTP generate: common_sampler_init failed");
        return 1;
    }

    // Prefill all prompt tokens except the last; the last is evaluated together
    // with the first draft batch.
    {
        common_batch batch_prompt(ctx_tgt);
        for (size_t i = 0; i + 1 < inp.size(); ++i) {
            batch_prompt.add(inp[i], (llama_pos) i, seq_id, false);
        }
        if (batch_prompt.size() > 0) {
            if (llama_process(ctx_tgt, LLAMA_PROCESS_TYPE_DECODE, batch_prompt.get()) != 0) {
                mtp_set_error(error_msg, "MTP generate: prompt decode failed");
                return 1;
            }
            if (!common_speculative_process(handle->spec, batch_prompt)) {
                mtp_set_error(error_msg, "MTP generate: speculative prompt process failed");
                return 1;
            }
        }
    }

    llama_token id_last = inp.back();
    llama_tokens prompt_tgt(inp.begin(), inp.end() - 1);
    prompt_tgt.reserve(llama_n_ctx(ctx_tgt));

    int n_past = (int) inp.size() - 1;
    common_speculative_begin(handle->spec, seq_id, prompt_tgt);

    common_batch batch_tgt(ctx_tgt);
    llama_tokens draft;
    common_prompt_checkpoint ckpt;

    std::string out;
    out.reserve((size_t) n_predict * 4);
    int n_generated = 0;
    bool has_eos = false;

    while (!has_eos && n_generated < n_predict) {
        if (draft.empty()) {
            ckpt.update_pos(
                    prompt_tgt.size(),
                    llama_memory_seq_pos_min(llama_get_memory(ctx_tgt), seq_id),
                    llama_memory_seq_pos_max(llama_get_memory(ctx_tgt), seq_id));
            if (use_ckpt_dft) {
                ckpt.update_dft(ctx_dft, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY);
            }

            int n_draft_max = (int) llama_n_ctx(ctx_tgt) - n_past - 2;
            n_draft_max = std::min(n_draft_max, n_predict - n_generated - 1);
            n_draft_max = std::max(n_draft_max, 0);

            common_speculative_get_draft_params(handle->spec, seq_id) = {
                true, n_draft_max, n_past, id_last, &prompt_tgt, &draft
            };
            common_speculative_draft(handle->spec);
            handle->stat_drafted.fetch_add(draft.size(), std::memory_order_relaxed);

            if (!draft.empty() && use_ckpt_tgt) {
                ckpt.update_tgt(ctx_tgt, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY);
            }
            if (use_ckpt_dft) {
                if (!ckpt.load_dft(ctx_dft, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
                    mtp_set_error(error_msg, "MTP generate: draft checkpoint restore failed");
                    return 1;
                }
            }
            llama_memory_seq_rm(llama_get_memory(ctx_dft), seq_id, ckpt.pos_max + 1, -1);
        } else if (use_ckpt_tgt && ckpt.empty()) {
            mtp_set_error(error_msg, "MTP generate: missing target checkpoint");
            return 1;
        }

        batch_tgt.clear();
        batch_tgt.add(id_last, n_past++, seq_id, true);
        for (size_t i = 0; i < draft.size(); ++i) {
            batch_tgt.add(draft[i], n_past + i, seq_id, true);
        }
        if (llama_process(ctx_tgt, LLAMA_PROCESS_TYPE_DECODE, batch_tgt.get()) != 0) {
            mtp_set_error(error_msg, "MTP generate: verification decode failed");
            return 1;
        }
        if (!common_speculative_process(handle->spec, batch_tgt)) {
            mtp_set_error(error_msg, "MTP generate: speculative verification process failed");
            return 1;
        }

        common_sampler_ptr smpl_save;
        if (use_ckpt_tgt) {
            smpl_save.reset(common_sampler_clone(smpl.get()));
        }
        const size_t n_draft = draft.size();
        llama_tokens ids = common_sampler_sample_and_accept_n(smpl.get(), ctx_tgt, draft);
        if (ids.empty()) {
            mtp_set_error(error_msg, "MTP generate: target sampler returned no tokens");
            return 1;
        }

        if (use_ckpt_tgt && ids.size() - 1 < n_draft) {
            draft = ids;
            if (!ckpt.load_tgt(ctx_tgt, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
                mtp_set_error(error_msg, "MTP generate: target checkpoint restore failed");
                return 1;
            }
            llama_memory_seq_rm(llama_get_memory(ctx_tgt), seq_id, ckpt.pos_max + 1, -1);
            if (use_ckpt_dft) {
                if (!ckpt.load_dft(ctx_dft, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
                    mtp_set_error(error_msg, "MTP generate: draft checkpoint restore failed");
                    return 1;
                }
            }
            llama_memory_seq_rm(llama_get_memory(ctx_dft), seq_id, ckpt.pos_max + 1, -1);
            prompt_tgt.resize(ckpt.n_tokens);
            smpl = std::move(smpl_save);
            n_past = (int) prompt_tgt.size();
            continue;
        }

        common_speculative_accept(handle->spec, seq_id, ids.size() - 1);
        handle->stat_accepted.fetch_add(ids.size() - 1, std::memory_order_relaxed);
        n_past += (int) ids.size() - 1;

        for (size_t i = 0; i < ids.size(); ++i) {
            prompt_tgt.push_back(id_last);
            id_last = ids[i];
            if (llama_vocab_is_eog(vocab, id_last)) {
                has_eos = true;
                break;
            }
            if (n_generated >= n_predict) break;
            out += common_token_to_piece(ctx_tgt, id_last);
            ++n_generated;
            if (n_generated >= n_predict) break;
        }

        draft.clear();
        llama_memory_seq_rm(llama_get_memory(ctx_tgt), seq_id, n_past, -1);
        llama_memory_seq_rm(llama_get_memory(ctx_dft), seq_id, n_past, -1);
    }

    if (output != nullptr) *output = strdup(out.c_str());
    handle->stat_generated.fetch_add(n_generated, std::memory_order_relaxed);
    return 0;
}

// R1143: потоковый output-фильтр для антипромптов. Как и C-мост, держим
// хвост длиной max_stop-1, чтобы маркер нового хода не ушёл клиенту.
struct mtp_output_filter {
    std::string pending;
    std::string emitted;
    std::vector<std::string> stops;
    size_t hold = 0;
    bridge_mtp_stream_cb callback = nullptr;
    void* user_data = nullptr;
    bool stopped = false;
    bool aborted = false;

    explicit mtp_output_filter(const GenerationParams* params,
                               bridge_mtp_stream_cb cb, void* ud)
        : callback(cb), user_data(ud) {
        if (params != nullptr && params->antiprompts != nullptr) {
            for (int i = 0; i < params->n_antiprompts; ++i) {
                const char* s = params->antiprompts[i];
                if (s != nullptr && s[0] != '\0') {
                    stops.emplace_back(s);
                    hold = std::max(hold, std::strlen(s));
                }
            }
            if (hold > 0) --hold;
        }
    }

    bool emit(std::string s) {
        if (s.empty()) return true;
        if (callback != nullptr &&
            callback(s.data(), (int) s.size(), user_data) == 0) {
            aborted = true;
            return false;
        }
        emitted += s;
        return true;
    }

    bool feed(const std::string& piece) {
        if (stopped || aborted) return !aborted;
        pending += piece;

        // Сначала ищем любой маркер целиком. Маркер может прийти внутри
        // токена/через границу токенов; отправляем только префикс до него.
        for (;;) {
            size_t best = std::string::npos;
            for (const auto& s : stops) {
                size_t p = pending.find(s);
                if (p != std::string::npos && (best == std::string::npos || p < best)) {
                    best = p;
                }
            }
            if (best != std::string::npos) {
                if (best > 0 && !emit(pending.substr(0, best))) return false;
                pending.clear();
                stopped = true;
                return true;
            }

            if (pending.size() <= hold) break;
            size_t send = pending.size() - hold;
            while (send > 0 && ((unsigned char) pending[send] & 0xC0) == 0x80) {
                --send;
            }
            if (send == 0) break;
            if (!emit(pending.substr(0, send))) return false;
            pending.erase(0, send);
        }
        return true;
    }

    bool flush() {
        if (stopped || aborted) return !aborted;
        if (!pending.empty()) {
            if (!emit(pending)) return false;
            pending.clear();
        }
        return true;
    }
};

extern "C" int bridge_mtp_generate(
        struct bridge_mtp_handle* handle,
        const char* prompt,
        const GenerationParams* params,
        bridge_mtp_stream_cb callback,
        void* user_data,
        int32_t* abort_flag,
        char** output,
        int* output_len,
        int* n_generated,
        char** error_msg) {
    if (output != nullptr) *output = nullptr;
    if (output_len != nullptr) *output_len = 0;
    if (n_generated != nullptr) *n_generated = 0;
    if (error_msg != nullptr) *error_msg = nullptr;
    if (handle == nullptr || prompt == nullptr || params == nullptr) {
        mtp_set_error(error_msg, "MTP generate: NULL handle/prompt/params");
        return BRIDGE_ERR_GENERIC;
    }
    if (params->reasoning_budget >= 0) {
        mtp_set_error(error_msg,
                      "MTP generate: reasoning budget is not implemented; use normal path");
        return BRIDGE_ERR_GENERIC;
    }
    if (params->seq_id > 0) {
        mtp_set_error(error_msg, "MTP generate: only seq_id=0 is supported");
        return BRIDGE_ERR_GENERIC;
    }
    if (llama_n_seq_max(handle->ctx_tgt) > 1) {
        mtp_set_error(error_msg, "MTP generate: parallel target contexts are not supported");
        return BRIDGE_ERR_GENERIC;
    }
    if (handle->model == nullptr || handle->ctx_tgt == nullptr ||
        handle->ctx_dft == nullptr || handle->spec == nullptr) {
        mtp_set_error(error_msg, "MTP generate: helper is not initialized");
        return BRIDGE_ERR_GENERIC;
    }
    handle->stat_requests.fetch_add(1, std::memory_order_relaxed);

    llama_model* model = handle->model;
    llama_context* ctx_tgt = handle->ctx_tgt;
    llama_context* ctx_dft = handle->ctx_dft;
    const llama_vocab* vocab = llama_model_get_vocab(model);
    const llama_seq_id seq_id = 0;

    int n_predict = params->n_predict > 0 ? params->n_predict : 512;
    const int ctx_size = (int) llama_n_ctx(ctx_tgt);
    const int batch_size = (int) llama_n_batch(ctx_tgt);

    llama_memory_clear(llama_get_memory(ctx_tgt), true);
    llama_memory_clear(llama_get_memory(ctx_dft), true);

    const common_context_seq_rm_type tgt_rm = common_context_can_seq_rm(ctx_tgt);
    const common_context_seq_rm_type dft_rm = common_context_can_seq_rm(ctx_dft);
    const bool use_ckpt_tgt = tgt_rm == COMMON_CONTEXT_SEQ_RM_TYPE_FULL;
    const bool use_ckpt_dft = dft_rm == COMMON_CONTEXT_SEQ_RM_TYPE_FULL;

    llama_set_embeddings(ctx_tgt, false);

    std::vector<llama_token> inp = common_tokenize(ctx_tgt, prompt, true, true);
    if (inp.size() < 2) {
        mtp_set_error(error_msg, "MTP generate: prompt must contain at least 2 tokens");
        return BRIDGE_ERR_GENERIC;
    }
    if ((int) inp.size() >= ctx_size) {
        mtp_set_error(error_msg, "MTP generate: prompt exhausted context");
        return BRIDGE_ERR_GENERIC;
    }
    if (inp.size() + (size_t) n_predict > (size_t) ctx_size) {
        mtp_set_error(error_msg, "MTP generate: prompt + n_predict exceeds context");
        return BRIDGE_ERR_GENERIC;
    }

    common_params_sampling sp;
    sp.seed = params->seed < 0 ? LLAMA_DEFAULT_SEED : (uint32_t) params->seed;
    sp.temp = params->temperature;
    sp.top_k = (int32_t) params->top_k;
    sp.top_p = params->top_p;
    sp.min_p = params->min_p;
    sp.typ_p = params->typical_p;
    sp.penalty_last_n = params->repeat_last_n > 0 ? params->repeat_last_n : 64;
    sp.n_prev = std::max(0, sp.penalty_last_n);
    sp.penalty_repeat = params->repeat_penalty > 0.0f ? params->repeat_penalty : 1.0f;
    sp.penalty_freq = params->frequency_penalty;
    sp.penalty_present = params->presence_penalty;
    sp.mirostat = params->mirostat;
    sp.mirostat_tau = params->mirostat_tau;
    sp.mirostat_eta = params->mirostat_eta;
    sp.no_perf = true;
    if (params->grammar != nullptr && params->grammar[0] != '\0') {
        sp.grammar = common_grammar(COMMON_GRAMMAR_TYPE_USER, params->grammar);
    }
    if (params->n_logit_bias > 0 && params->logit_bias_tokens != nullptr &&
        params->logit_bias_values != nullptr) {
        sp.logit_bias.reserve((size_t) params->n_logit_bias);
        for (int i = 0; i < params->n_logit_bias; ++i) {
            sp.logit_bias.push_back({
                (llama_token) params->logit_bias_tokens[i],
                params->logit_bias_values[i]
            });
        }
    }

    common_sampler_ptr smpl;
    try {
        smpl.reset(common_sampler_init(model, sp));
    } catch (const std::exception& e) {
        mtp_set_error(error_msg, e.what());
        return BRIDGE_ERR_GENERIC;
    }
    if (!smpl) {
        mtp_set_error(error_msg, "MTP generate: common_sampler_init failed");
        return BRIDGE_ERR_GENERIC;
    }

    // Chunked prompt prefill. The final prompt token stays for the first
    // verification batch; MTP needs target nextn embeddings for all others.
    const size_t n_prompt_all = inp.size();
    for (size_t off = 0; off + 1 < n_prompt_all; ) {
        if (abort_flag != nullptr && mtp_abort_flag_load(abort_flag) != 0) {
            mtp_set_error(error_msg, "aborted");
            return BRIDGE_ERR_ABORTED;
        }
        size_t n = std::min((size_t) batch_size, n_prompt_all - 1 - off);
        if (n == 0) break;
        common_batch batch_prompt(ctx_tgt);
        for (size_t i = 0; i < n; ++i) {
            batch_prompt.add(inp[off + i], (llama_pos) (off + i), seq_id, false);
        }
        if (llama_process(ctx_tgt, LLAMA_PROCESS_TYPE_DECODE, batch_prompt.get()) != 0) {
            mtp_set_error(error_msg, "MTP generate: prompt decode failed");
            return BRIDGE_ERR_GENERIC;
        }
        if (!common_speculative_process(handle->spec, batch_prompt)) {
            mtp_set_error(error_msg, "MTP generate: speculative prompt process failed");
            return BRIDGE_ERR_GENERIC;
        }
        off += n;
    }

    llama_token id_last = inp.back();
    llama_tokens prompt_tgt(inp.begin(), inp.end() - 1);
    prompt_tgt.reserve((size_t) ctx_size);
    int n_past = (int) n_prompt_all - 1;
    common_speculative_begin(handle->spec, seq_id, prompt_tgt);

    common_batch batch_tgt(ctx_tgt);
    llama_tokens draft;
    common_prompt_checkpoint ckpt;
    mtp_output_filter out(params, callback, user_data);
    bool has_eos = false;
    int generated = 0;
    int rc = BRIDGE_OK;

    while (!has_eos && !out.stopped && generated < n_predict && rc == BRIDGE_OK) {
        if (abort_flag != nullptr && mtp_abort_flag_load(abort_flag) != 0) {
            mtp_set_error(error_msg, "aborted");
            rc = BRIDGE_ERR_ABORTED;
            break;
        }
        if (draft.empty()) {
            ckpt.update_pos(
                    prompt_tgt.size(),
                    llama_memory_seq_pos_min(llama_get_memory(ctx_tgt), seq_id),
                    llama_memory_seq_pos_max(llama_get_memory(ctx_tgt), seq_id));
            if (use_ckpt_dft) {
                ckpt.update_dft(ctx_dft, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY);
            }
            int n_draft_max = ctx_size - n_past - 2;
            n_draft_max = std::min(n_draft_max, n_predict - generated - 1);
            n_draft_max = std::max(n_draft_max, 0);
            common_speculative_get_draft_params(handle->spec, seq_id) = {
                true, n_draft_max, n_past, id_last, &prompt_tgt, &draft
            };
            common_speculative_draft(handle->spec);
            handle->stat_drafted.fetch_add(draft.size(), std::memory_order_relaxed);
            if (!draft.empty() && use_ckpt_tgt) {
                ckpt.update_tgt(ctx_tgt, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY);
            }
            if (use_ckpt_dft) {
                if (!ckpt.load_dft(ctx_dft, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
                    mtp_set_error(error_msg, "MTP generate: draft checkpoint restore failed");
                    rc = BRIDGE_ERR_GENERIC;
                    break;
                }
            }
            llama_memory_seq_rm(llama_get_memory(ctx_dft), seq_id, ckpt.pos_max + 1, -1);
        }

        batch_tgt.clear();
        batch_tgt.add(id_last, n_past++, seq_id, true);
        for (size_t i = 0; i < draft.size(); ++i) {
            batch_tgt.add(draft[i], n_past + i, seq_id, true);
        }
        if (llama_process(ctx_tgt, LLAMA_PROCESS_TYPE_DECODE, batch_tgt.get()) != 0) {
            mtp_set_error(error_msg, "MTP generate: verification decode failed");
            rc = BRIDGE_ERR_GENERIC;
            break;
        }
        if (!common_speculative_process(handle->spec, batch_tgt)) {
            mtp_set_error(error_msg, "MTP generate: speculative verification process failed");
            rc = BRIDGE_ERR_GENERIC;
            break;
        }

        common_sampler_ptr smpl_save;
        if (use_ckpt_tgt) {
            smpl_save.reset(common_sampler_clone(smpl.get()));
        }
        const size_t n_draft = draft.size();
        llama_tokens ids = common_sampler_sample_and_accept_n(smpl.get(), ctx_tgt, draft);
        if (ids.empty()) {
            mtp_set_error(error_msg, "MTP generate: target sampler returned no tokens");
            rc = BRIDGE_ERR_GENERIC;
            break;
        }

        if (use_ckpt_tgt && ids.size() - 1 < n_draft) {
            draft = ids;
            if (!ckpt.load_tgt(ctx_tgt, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
                mtp_set_error(error_msg, "MTP generate: target checkpoint restore failed");
                rc = BRIDGE_ERR_GENERIC;
                break;
            }
            llama_memory_seq_rm(llama_get_memory(ctx_tgt), seq_id, ckpt.pos_max + 1, -1);
            if (use_ckpt_dft) {
                if (!ckpt.load_dft(ctx_dft, seq_id, LLAMA_STATE_SEQ_FLAGS_PARTIAL_ONLY)) {
                    mtp_set_error(error_msg, "MTP generate: draft checkpoint restore failed");
                    rc = BRIDGE_ERR_GENERIC;
                    break;
                }
            }
            llama_memory_seq_rm(llama_get_memory(ctx_dft), seq_id, ckpt.pos_max + 1, -1);
            prompt_tgt.resize(ckpt.n_tokens);
            smpl = std::move(smpl_save);
            n_past = (int) prompt_tgt.size();
            continue;
        }

        common_speculative_accept(handle->spec, seq_id, ids.size() - 1);
        handle->stat_accepted.fetch_add(ids.size() - 1, std::memory_order_relaxed);
        n_past += (int) ids.size() - 1;

        bool stop_for_budget = false;
        for (size_t i = 0; i < ids.size(); ++i) {
            prompt_tgt.push_back(id_last);
            id_last = ids[i];
            if (llama_vocab_is_eog(vocab, id_last)) {
                has_eos = true;
                break;
            }
            if (generated >= n_predict) {
                stop_for_budget = true;
                break;
            }
            std::string piece = common_token_to_piece(ctx_tgt, id_last);
            if (!out.feed(piece)) {
                rc = out.aborted ? BRIDGE_ERR_ABORTED : BRIDGE_ERR_GENERIC;
                break;
            }
            if (out.stopped) {
                stop_for_budget = true;
                break;
            }
            ++generated;
            if (generated >= n_predict) {
                stop_for_budget = true;
                break;
            }
        }
        if (rc != BRIDGE_OK) break;
        (void) stop_for_budget;

        draft.clear();
        llama_memory_seq_rm(llama_get_memory(ctx_tgt), seq_id, n_past, -1);
        llama_memory_seq_rm(llama_get_memory(ctx_dft), seq_id, n_past, -1);
    }

    if (rc == BRIDGE_OK && !out.flush()) {
        rc = out.aborted ? BRIDGE_ERR_ABORTED : BRIDGE_ERR_GENERIC;
    }
    if (output != nullptr) {
        *output = strdup(out.emitted.c_str());
    }
    if (output_len != nullptr) {
        *output_len = (int) out.emitted.size();
    }
    if (n_generated != nullptr) {
        *n_generated = generated;
    }
    handle->stat_generated.fetch_add(generated, std::memory_order_relaxed);
    return rc;
}
