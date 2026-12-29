#include "llama_engine.hpp"

#include "llama.h"
#include "special_token_filter.hpp"
#include "ggml.h"
#include "ggml-backend.h"
#include "ggml-cpu.h"
#include "chat.h"
#include "json-schema-to-grammar.h"
#include "mtp_helper.h"
#include "reasoning_budget.h"

#include <algorithm>
#include <array>
#include <cctype>
#include <chrono>
#include <cmath>
#include <cstdio>
#include <cstdlib>
#include <cstdint>
#include <exception>
#include <limits>
#include <map>
#include <memory>
#include <mutex>
#include <string>
#include <utility>
#include <vector>

namespace ol::adapters::cppworker {

struct LlamaModelLease {
    llama_model* model = nullptr;
    ~LlamaModelLease() {
        if (model != nullptr) llama_model_free(model);
    }
};

namespace {

std::mutex g_shared_model_mutex;
std::map<std::string, std::weak_ptr<LlamaModelLease>> g_shared_models;

std::string shared_model_key(const LlamaEngineConfig& config) {
    std::string key = config.model_path;
    const auto append = [&key](const std::string& value) {
        key.push_back('\x1f');
        key += value;
    };
    append(std::to_string(config.n_gpu_layers));
    append(std::to_string(static_cast<int>(config.load_mode)));
    append(config.use_mmap.has_value() ? (*config.use_mmap ? "1" : "0") : "-");
    append(config.check_tensors ? "1" : "0");
    append(std::to_string(config.split_mode));
    append(std::to_string(config.n_cpu_moe));
    append(config.mtp_enabled ? "1" : "0");
    append(config.mtp_auto ? "1" : "0");
    append(std::to_string(config.n_seq_max));
    for (const float value : config.tensor_split) {
        append(std::to_string(value));
    }
    for (const auto& server : config.rpc_servers) append(server);
    return key;
}

std::uint32_t native_prefill_chunk_cap() {
    const char* raw = std::getenv("CPPWORKER_BATCHED_PREFILL_CHUNK");
    if (raw == nullptr || raw[0] == '\0') return 128;
    try {
        const long value = std::strtol(raw, nullptr, 10);
        if (value < 0 || value > 8192) return 128;
        return value == 0 ? 0 : static_cast<std::uint32_t>(value);
    } catch (...) {
        return 128;
    }
}

static_assert(static_cast<std::int32_t>(LlamaModelLoadMode::auto_detect) ==
                  static_cast<std::int32_t>(LLAMA_LOAD_MODE_AUTO),
              "LlamaModelLoadMode::auto_detect must match llama_load_mode");
static_assert(static_cast<std::int32_t>(LlamaModelLoadMode::none) ==
                  static_cast<std::int32_t>(LLAMA_LOAD_MODE_NONE),
              "LlamaModelLoadMode::none must match llama_load_mode");
static_assert(static_cast<std::int32_t>(LlamaModelLoadMode::mmap) ==
                  static_cast<std::int32_t>(LLAMA_LOAD_MODE_MMAP),
              "LlamaModelLoadMode::mmap must match llama_load_mode");
static_assert(static_cast<std::int32_t>(LlamaModelLoadMode::mlock) ==
                  static_cast<std::int32_t>(LLAMA_LOAD_MODE_MLOCK),
              "LlamaModelLoadMode::mlock must match llama_load_mode");
static_assert(static_cast<std::int32_t>(LlamaModelLoadMode::mmap_mlock) ==
                  static_cast<std::int32_t>(LLAMA_LOAD_MODE_MMAP_MLOCK),
              "LlamaModelLoadMode::mmap_mlock must match llama_load_mode");
static_assert(static_cast<std::int32_t>(LlamaModelLoadMode::direct_io) ==
                  static_cast<std::int32_t>(LLAMA_LOAD_MODE_DIRECT_IO),
              "LlamaModelLoadMode::direct_io must match llama_load_mode");

struct LoadProgressState {
    std::chrono::steady_clock::time_point started;
    std::uint32_t timeout_ms = 0;
    bool timed_out = false;
    std::shared_ptr<std::atomic<bool>> cancel;
    std::shared_ptr<std::atomic<int>> progress_pct;
    bool cancelled = false;
};

bool load_progress_callback(float progress, void* user_data) {
    auto* state = static_cast<LoadProgressState*>(user_data);
    if (state == nullptr) return true;
    if (state->progress_pct) {
        const int pct = static_cast<int>(progress * 100.0f);
        state->progress_pct->store(pct < 0 ? 0 : (pct > 100 ? 100 : pct),
                                   std::memory_order_relaxed);
    }
    if (state->cancel && state->cancel->load(std::memory_order_relaxed)) {
        state->cancelled = true;
        return false;
    }
    if (state->timeout_ms == 0) return true;
    if (std::chrono::steady_clock::now() - state->started >=
        std::chrono::milliseconds(state->timeout_ms)) {
        state->timed_out = true;
        return false;
    }
    return true;
}

using BatchPtr = std::unique_ptr<llama_batch_ext, void (*)(llama_batch_ext*)>;

BatchPtr make_batch(llama_context* context) {
    return BatchPtr(llama_batch_ext_init(context), &llama_batch_ext_free);
}

bool token_piece(const llama_vocab* vocab,
                 llama_token token,
                 std::string& output,
                 std::string& error) {
    char buffer[64];
    int32_t length =
        llama_token_to_piece(vocab, token, buffer, sizeof(buffer), 0, false);
    if (length >= 0) {
        output.assign(buffer, static_cast<std::size_t>(length));
        return true;
    }

    if (length == std::numeric_limits<int32_t>::min()) {
        error = "llama_token_to_piece returned an invalid required length";
        return false;
    }
    const std::size_t required = static_cast<std::size_t>(-length);
    std::string piece(required, '\0');
    length = llama_token_to_piece(
        vocab, token, piece.data(), static_cast<int32_t>(piece.size()), 0, false);
    if (length < 0) {
        error = "failed to convert a generated token to text";
        return false;
    }
    piece.resize(static_cast<std::size_t>(length));
    output = std::move(piece);
    return true;
}

bool parse_kv_cache_type(const std::string& value, ggml_type& out) {
    if (value.empty()) return false;
    const std::string lowered = [&value]() {
        std::string text = value;
        std::transform(text.begin(), text.end(), text.begin(),
                       [](unsigned char c) {
                           return static_cast<char>(std::tolower(c));
                       });
        return text;
    }();
    static const ggml_type types[] = {
        GGML_TYPE_F32,   GGML_TYPE_F16,   GGML_TYPE_BF16,
        GGML_TYPE_F8_E4M3, GGML_TYPE_Q8_0, GGML_TYPE_Q4_0,
        GGML_TYPE_Q4_1,  GGML_TYPE_IQ4_NL, GGML_TYPE_Q5_0,
        GGML_TYPE_Q5_1,
    };
    for (const ggml_type type : types) {
        if (lowered == ggml_type_name(type)) {
            out = type;
            return true;
        }
    }
    return false;
}

struct SamplerDeleter {
    void operator()(llama_sampler* sampler) const {
        if (sampler != nullptr) llama_sampler_free(sampler);
    }
};

using SamplerPtr = std::unique_ptr<llama_sampler, SamplerDeleter>;

llama_token greedy_token(const float* logits, std::int32_t n_vocab) {
    std::int32_t best = 0;
    float best_value = logits[0];
    for (std::int32_t i = 1; i < n_vocab; ++i) {
        if (logits[i] > best_value) {
            best = i;
            best_value = logits[i];
        }
    }
    return best;
}

bool token_logprob(const llama_vocab* vocab, const float* logits,
                   std::int32_t n_vocab, llama_token chosen, int top_n,
                   LlamaTokenLogprob& out, std::string& error) {
    if (logits == nullptr || n_vocab <= 0 || chosen < 0 || chosen >= n_vocab) {
        error = "logprobs: invalid logits or chosen token";
        return false;
    }
    float max_logit = logits[0];
    for (std::int32_t i = 1; i < n_vocab; ++i) {
        if (logits[i] > max_logit) max_logit = logits[i];
    }
    double sum = 0.0;
    for (std::int32_t i = 0; i < n_vocab; ++i) {
        sum += std::exp(static_cast<double>(logits[i] - max_logit));
    }
    if (!(sum > 0.0) || !std::isfinite(sum)) {
        error = "logprobs: invalid normalizer";
        return false;
    }
    const double log_norm = static_cast<double>(max_logit) + std::log(sum);
    out = LlamaTokenLogprob{};
    out.token = chosen;
    out.logprob = static_cast<double>(logits[chosen]) - log_norm;
    if (top_n > 0) {
        std::vector<std::pair<float, std::int32_t>> ranked;
        ranked.reserve(static_cast<std::size_t>(n_vocab));
        for (std::int32_t i = 0; i < n_vocab; ++i) {
            ranked.emplace_back(logits[i], i);
        }
        const int limit = std::min(top_n, static_cast<int>(ranked.size()));
        std::partial_sort(
            ranked.begin(), ranked.begin() + limit, ranked.end(),
            [](const auto& lhs, const auto& rhs) { return lhs.first > rhs.first; });
        out.top_logprobs.reserve(static_cast<std::size_t>(limit));
        for (int i = 0; i < limit; ++i) {
            std::string text;
            std::string piece_error;
            if (!token_piece(vocab, ranked[static_cast<std::size_t>(i)].second,
                             text, piece_error)) {
                error = piece_error;
                return false;
            }
            out.top_logprobs.emplace_back(
                std::move(text),
                static_cast<double>(ranked[static_cast<std::size_t>(i)].first) -
                    log_norm);
        }
    }
    return true;
}

struct EngineReasoningTagPair {
    std::string_view open;
    std::string_view close;
};

const std::array<EngineReasoningTagPair, 14>& engine_reasoning_tag_pairs() {
    static const std::array<EngineReasoningTagPair, 14> pairs = {{
        {"<think>", "</think>"},
        {"<thought>", "</thought>"},
        {"<|begin_of_thought|>", "<|end_of_thought|>"},
        {"<|thought|>", "<|/thought|>"},
        {"<thinking>", "</thinking>"},
        {"<reasoning>", "</reasoning>"},
        {"<analysis>", "</analysis>"},
        {"<|channel>thought\n", "\n<channel|>"},
        {"<|channel>thought", "<channel|>"},
        {"<|channel>analysis\n", "\n<channel|>"},
        {"<|channel>analysis", "<channel|>"},
        {"<|think>", "<think|>"},
        {"<|channel>", "<channel|>"},
        {"<|content_thinking|>\n", "<|end_message|>"},
    }};
    return pairs;
}

bool engine_prompt_opens_reasoning(std::string_view prompt) {
    if (prompt.empty()) return false;
    std::size_t last_open_end = 0;
    std::size_t last_close_end = 0;
    for (const auto& pair : engine_reasoning_tag_pairs()) {
        const std::size_t open_pos = prompt.rfind(pair.open);
        if (open_pos != std::string_view::npos) {
            last_open_end = std::max(last_open_end,
                                     open_pos + pair.open.size());
        }
        const std::size_t close_pos = prompt.rfind(pair.close);
        if (close_pos != std::string_view::npos) {
            last_close_end = std::max(last_close_end,
                                      close_pos + pair.close.size());
        }
    }
    return last_open_end > last_close_end;
}

bool engine_reasoning_open_pair(std::string_view text, std::string& open,
                                std::string& close) {
    if (text.empty()) return false;
    std::size_t best_open = std::string_view::npos;
    std::size_t best_open_end = 0;
    std::size_t best_close_end = 0;
    const EngineReasoningTagPair* best = nullptr;
    for (const auto& pair : engine_reasoning_tag_pairs()) {
        const std::size_t open_pos = text.rfind(pair.open);
        if (open_pos == std::string_view::npos) continue;
        const std::size_t open_end = open_pos + pair.open.size();
        if (best == nullptr || open_pos > best_open) {
            best_open = open_pos;
            best_open_end = open_end;
            best_close_end = 0;
            const std::size_t close_pos = text.rfind(pair.close);
            if (close_pos != std::string_view::npos) {
                best_close_end = close_pos + pair.close.size();
            }
            best = &pair;
        }
    }
    if (best == nullptr || best_close_end > best_open_end) return false;
    open = std::string(best->open);
    close = std::string(best->close);
    return true;
}

bool collect_rpc_devices(const std::vector<std::string>& servers,
                         std::vector<ggml_backend_dev_t>& devices,
                         std::string& error) {
    if (servers.empty()) return true;
    ggml_backend_load_all();
    ggml_backend_reg_t rpc_reg = ggml_backend_reg_by_name("RPC");
    if (rpc_reg == nullptr) {
        error = "RPC backend is not built in this native engine "
                "(GGML_RPC=OFF)";
        return false;
    }
    typedef ggml_backend_reg_t (*rpc_add_server_fn)(const char*);
    auto add_server = reinterpret_cast<rpc_add_server_fn>(
        ggml_backend_reg_get_proc_address(rpc_reg,
                                          "ggml_backend_rpc_add_server"));
    if (add_server == nullptr) {
        error = "RPC backend has no ggml_backend_rpc_add_server entry";
        return false;
    }
    // Local non-CPU devices first: main_gpu/tensor_split indices and the
    // master placement rely on local accelerators preceding remote ones.
    for (std::size_t index = 0; index < ggml_backend_dev_count(); ++index) {
        ggml_backend_dev_t device = ggml_backend_dev_get(index);
        if (device == nullptr) continue;
        if (ggml_backend_dev_type(device) == GGML_BACKEND_DEVICE_TYPE_CPU) {
            continue;
        }
        devices.push_back(device);
    }
    std::size_t connected = 0;
    for (const auto& endpoint : servers) {
        if (endpoint.empty()) continue;
        ggml_backend_reg_t server_reg = add_server(endpoint.c_str());
        if (server_reg == nullptr) {
            error = "RPC server unavailable: " + endpoint;
            return false;
        }
        const std::size_t device_count =
            ggml_backend_reg_dev_count(server_reg);
        for (std::size_t index = 0; index < device_count; ++index) {
            ggml_backend_dev_t device =
                ggml_backend_reg_dev_get(server_reg, index);
            if (device != nullptr) devices.push_back(device);
        }
        ++connected;
        std::fprintf(stderr,
                     "[native-rpc] connected %s (%zu devices)\n",
                     endpoint.c_str(), device_count);
    }
    if (connected == 0) {
        error = "no RPC server was connected";
        return false;
    }
    devices.push_back(nullptr);
    return true;
}

bool engine_mtp_gate_enabled() {
    const char* env = std::getenv("CPPWORKER_ENABLE_MTP");
    if (env == nullptr) return false;
    std::string value = env;
    std::transform(value.begin(), value.end(), value.begin(),
                   [](unsigned char ch) {
                       return static_cast<char>(std::tolower(ch));
                   });
    return value == "1" || value == "true";
}

std::string engine_reasoning_budget_message() {
    const char* raw = std::getenv("CPPWORKER_REASONING_BUDGET_MESSAGE");
    const std::string value = raw != nullptr ? raw : "";
    auto trimmed = [](std::string text) {
        const auto first = text.find_first_not_of(" \t\r\n");
        if (first == std::string::npos) return std::string{};
        const auto last = text.find_last_not_of(" \t\r\n");
        return text.substr(first, last - first + 1);
    };
    const std::string compact = trimmed(value);
    if (compact.empty()) {
        return "\n\nEnough analysis. Stop planning and give the final answer "
               "now, briefly.\n";
    }
    std::string lowered = compact;
    std::transform(lowered.begin(), lowered.end(), lowered.begin(),
                   [](unsigned char ch) {
                       return static_cast<char>(std::tolower(ch));
                   });
    if (lowered == "none" || lowered == "off" || lowered == "0" ||
        lowered == "false") {
        return {};
    }
    return value;
}

struct MtpStreamContext {
    const LlamaTokenCallback* on_token = nullptr;
    const LlamaGenerationOptions* options = nullptr;
    bool callback_failed = false;
    std::string error;
};

int mtp_stream_callback(const char* text, int text_len, void* user_data) {
    auto* context = static_cast<MtpStreamContext*>(user_data);
    if (context == nullptr) return 0;
    if (context->options->should_cancel &&
        context->options->should_cancel()) {
        return 0;
    }
    if (context->on_token != nullptr && *context->on_token && text_len > 0) {
        try {
            (*context->on_token)(
                std::string_view(text, static_cast<std::size_t>(text_len)));
        } catch (const std::exception& error) {
            context->callback_failed = true;
            context->error =
                std::string("generated-token callback failed: ") +
                error.what();
            return 0;
        } catch (...) {
            context->callback_failed = true;
            context->error = "generated-token callback failed";
            return 0;
        }
    }
    return 1;
}

// Uses explicit positions and the current llama_batch_ext API. Prompt tokens
// are chunked by n_batch; only the last token of the final chunk requests
// logits, which are then read with llama_get_logits_ith(ctx, -1).
bool decode_prompt(llama_context* context,
                   const std::vector<std::int32_t>& tokens,
                   std::uint32_t n_batch,
                   std::string& error,
                   bool all_outputs = false,
                   std::uint32_t start_position = 0,
                   const std::function<bool()>* should_cancel = nullptr,
                   std::uint32_t chunk_cap = 0) {
    if (n_batch == 0) {
        error = "context batch size is zero";
        return false;
    }

    std::size_t offset = 0;
    std::uint32_t position = start_position;
    while (offset < tokens.size()) {
        if (should_cancel != nullptr && *should_cancel && (*should_cancel)()) {
            error = "generation cancelled";
            return false;
        }
        std::size_t chunk = std::min<std::size_t>(
            static_cast<std::size_t>(n_batch), tokens.size() - offset);
        if (chunk_cap > 0) {
            chunk = std::min<std::size_t>(chunk, chunk_cap);
        }
        BatchPtr batch = make_batch(context);
        if (!batch) {
            error = "llama_batch_ext_init failed";
            return false;
        }

        for (std::size_t i = 0; i < chunk; ++i) {
            const std::int32_t index = llama_batch_ext_add_token(
                batch.get(), 0, tokens[offset + i]);
            if (index < 0) {
                error = "llama_batch_ext_add_token failed while decoding the prompt";
                return false;
            }
            llama_pos token_position =
                static_cast<llama_pos>(position + static_cast<std::uint32_t>(i));
            if (!llama_batch_ext_set_pos(batch.get(), index, &token_position)) {
                error = "llama_batch_ext_set_pos failed while decoding the prompt";
                return false;
            }
            if ((all_outputs || offset + i + 1 == tokens.size()) &&
                !llama_batch_ext_set_output_logits(batch.get(), index, true)) {
                error = "llama_batch_ext_set_output_logits failed";
                return false;
            }
        }

        const std::int32_t result =
            llama_process(context, LLAMA_PROCESS_TYPE_DECODE, batch.get());
        if (result != 0) {
            error = "llama_process failed while decoding the prompt (code " +
                    std::to_string(result) + ")";
            return false;
        }

        offset += chunk;
        position += static_cast<std::uint32_t>(chunk);
    }
    return true;
}

bool decode_token(llama_context* context,
                  llama_token token,
                  llama_pos position,
                  std::string& error) {
    BatchPtr batch = make_batch(context);
    if (!batch) {
        error = "llama_batch_ext_init failed";
        return false;
    }

    const std::int32_t index =
        llama_batch_ext_add_token(batch.get(), 0, token);
    if (index < 0) {
        error = "llama_batch_ext_add_token failed while decoding generated text";
        return false;
    }
    if (!llama_batch_ext_set_pos(batch.get(), index, &position)) {
        error = "llama_batch_ext_set_pos failed while decoding generated text";
        return false;
    }
    if (!llama_batch_ext_set_output_logits(batch.get(), index, true)) {
        error = "llama_batch_ext_set_output_logits failed";
        return false;
    }

    const std::int32_t result =
        llama_process(context, LLAMA_PROCESS_TYPE_DECODE, batch.get());
    if (result != 0) {
        error = "llama_process failed while decoding generated text (code " +
                std::to_string(result) + ")";
        return false;
    }
    return true;
}

bool reserved_special_token(const llama_vocab* vocab, llama_token token) {
    const llama_token_attr attr = llama_vocab_get_attr(vocab, token);
    if ((attr & (LLAMA_TOKEN_ATTR_UNKNOWN | LLAMA_TOKEN_ATTR_UNUSED |
                 LLAMA_TOKEN_ATTR_CONTROL |
                 LLAMA_TOKEN_ATTR_USER_DEFINED)) != 0) {
        return true;
    }
    return llama_vocab_is_eog(vocab, token);
}

std::vector<std::string> build_special_drop_tokens(
    const llama_vocab* vocab, const std::string& tmpl) {
    std::vector<std::string> special_tokens;
    const std::int32_t n = llama_vocab_n_tokens(vocab);
    for (std::int32_t id = 0; id < n; ++id) {
        if (!reserved_special_token(vocab, static_cast<llama_token>(id))) {
            continue;
        }
        const char* text =
            llama_vocab_get_text(vocab, static_cast<llama_token>(id));
        if (text == nullptr || text[0] == '\0') continue;
        special_tokens.emplace_back(text);
    }
    std::vector<std::string> allowed;
    for (const auto& token : special_tokens) {
        if (tmpl.find(token) != std::string::npos) {
            allowed.push_back(token);
        }
    }
    std::vector<std::string> drop;
    for (const auto& token : special_tokens) {
        if (tmpl.find(token) != std::string::npos) continue;
        bool inner = false;
        for (const auto& allow : allowed) {
            if (allow.find(token) != std::string::npos) {
                inner = true;
                break;
            }
        }
        if (inner) continue;
        if (std::find(drop.begin(), drop.end(), token) == drop.end()) {
            drop.push_back(token);
        }
    }
    std::sort(drop.begin(), drop.end(),
              [](const std::string& lhs, const std::string& rhs) {
                  if (lhs.size() != rhs.size()) return lhs.size() > rhs.size();
                  return lhs < rhs;
              });
    return drop;
}

}  // namespace

bool llama_json_schema_grammar(const std::string& schema,
                               std::string& grammar) {
    try {
        grammar = json_schema_to_grammar(common_json::parse(schema));
        return !grammar.empty();
    } catch (...) {
        grammar.clear();
        return false;
    }
}

std::string llama_engine_version() {
    const char* version = llama_version();
    return version != nullptr ? std::string(version) : std::string{};
}

LlamaEngine::LlamaEngine(LlamaEngineConfig config)
    : config_(std::move(config)) {}

LlamaEngine::~LlamaEngine() {
    unload();
}

bool LlamaEngine::load(std::string& error) {
    error.clear();
    if (model_ != nullptr || context_ != nullptr || vocab_ != nullptr) {
        error = "engine is already loaded";
        return false;
    }
    if (config_.model_path.empty()) {
        error = "model_path is empty";
        return false;
    }
    if (config_.n_batch == 0) {
        error = "n_batch must be greater than zero";
        return false;
    }
    if (config_.n_ubatch == 0) {
        error = "n_ubatch must be greater than zero";
        return false;
    }
    if (config_.n_ubatch > config_.n_batch) {
        error = "n_ubatch must not exceed n_batch";
        return false;
    }
    if (config_.n_seq_max == 0) {
        error = "n_seq_max must be greater than zero";
        return false;
    }
    if (config_.n_threads < 0 || config_.n_threads_batch < 0) {
        error = "thread counts must not be negative";
        return false;
    }
    const auto load_mode = static_cast<std::int32_t>(config_.load_mode);
    if (load_mode < static_cast<std::int32_t>(LLAMA_LOAD_MODE_AUTO) ||
        load_mode > static_cast<std::int32_t>(LLAMA_LOAD_MODE_DIRECT_IO)) {
        error = "invalid model load mode";
        return false;
    }
    if (config_.flash_attn_type.has_value() &&
        (*config_.flash_attn_type < -1 || *config_.flash_attn_type > 1)) {
        error = "flashAttn must be -1 (auto), 0 (disabled), or 1 (enabled)";
        return false;
    }
    if (config_.n_cpu_moe < 0) {
        error = "nCpuMoe must not be negative";
        return false;
    }
    if (config_.moe_cache_cpu_share < 0.0f ||
        config_.moe_cache_cpu_share > 1.0f) {
        error = "moeCacheCpuShare must be between 0 and 1";
        return false;
    }
    ggml_type kv_cache_type = GGML_TYPE_F16;
    const bool has_kv_cache_type = !config_.kv_cache_type.empty();
    if (has_kv_cache_type &&
        !parse_kv_cache_type(config_.kv_cache_type, kv_cache_type)) {
        error = "unsupported kvCacheType: " + config_.kv_cache_type;
        return false;
    }

    if (config_.numa) {
        llama_numa_init(*config_.numa ? GGML_NUMA_STRATEGY_DISTRIBUTE
                                      : GGML_NUMA_STRATEGY_DISABLED);
    }
    const bool auto_mtp = config_.mtp_auto && !config_.mtp_enabled &&
                          config_.n_seq_max == 1 && engine_mtp_gate_enabled();
    llama_model_params model_params = llama_model_default_params();
    model_params.n_gpu_layers = config_.n_gpu_layers;
    model_params.load_mtp = config_.mtp_enabled || auto_mtp;
    model_params.load_mode =
        static_cast<llama_load_mode>(config_.load_mode);
    if (config_.use_mmap.has_value()) {
        model_params.load_mode = *config_.use_mmap ? LLAMA_LOAD_MODE_MMAP
                                                   : LLAMA_LOAD_MODE_NONE;
    }
    model_params.check_tensors = config_.check_tensors;
    if (!config_.tensor_split.empty()) {
        model_params.tensor_split = config_.tensor_split.data();
    }
    if (config_.split_mode >= 0) {
        if (config_.split_mode > 3) {
            error = "splitMode must be -1, 0, 1, 2 or 3";
            return false;
        }
        model_params.split_mode =
            static_cast<llama_split_mode>(config_.split_mode);
    }
    LoadProgressState load_progress{std::chrono::steady_clock::now(),
                                    config_.load_timeout_ms, false,
                                    config_.load_cancel,
                                    config_.load_progress_pct, false};
    if (config_.load_timeout_ms > 0 || config_.load_cancel ||
        config_.load_progress_pct) {
        model_params.progress_callback = &load_progress_callback;
        model_params.progress_callback_user_data = &load_progress;
    }

    std::vector<std::string> moe_override_patterns;
    std::vector<llama_model_tensor_buft_override> moe_overrides;
    if (config_.n_cpu_moe > 0) {
        moe_override_patterns.reserve(
            static_cast<std::size_t>(config_.n_cpu_moe));
        for (std::int32_t i = 0; i < config_.n_cpu_moe; ++i) {
            moe_override_patterns.push_back(
                "blk\\." + std::to_string(i) +
                "\\.ffn_(up|down|gate|gate_up)_(ch|)exps");
        }
        moe_overrides.reserve(moe_override_patterns.size() + 1);
        for (const auto& pattern : moe_override_patterns) {
            moe_overrides.push_back(
                {pattern.c_str(), ggml_backend_cpu_buffer_type()});
        }
        moe_overrides.push_back({nullptr, nullptr});
        model_params.tensor_buft_overrides = moe_overrides.data();
    }

    llama_context_params context_params = llama_context_default_params();
    // The same context serves both generation and embeddings; generation
    // disables embedding mode at entry and embed() enables it again.
    context_params.embeddings = true;
    context_params.n_ctx = config_.n_ctx;
    context_params.n_batch = config_.n_batch;
    context_params.n_ubatch = config_.n_ubatch;
    context_params.n_seq_max = config_.n_seq_max;
    context_params.moe_cache_size = config_.moe_cache_size_bytes;
    context_params.moe_cache_cpu_share = config_.moe_cache_cpu_share;
    if (config_.n_threads > 0) {
        context_params.n_threads = config_.n_threads;
    }
    if (config_.n_threads_batch > 0) {
        context_params.n_threads_batch = config_.n_threads_batch;
    }
    if (config_.flash_attn_type.has_value()) {
        context_params.flash_attn_type =
            static_cast<llama_flash_attn_type>(*config_.flash_attn_type);
    }
    if (has_kv_cache_type) {
        context_params.type_k = kv_cache_type;
        context_params.type_v = kv_cache_type;
    }

    // Loads the CPU backend registry and initializes global llama.cpp state.
    // Backend registration is process-wide; unload() intentionally does not
    // call llama_backend_free(), so other engines/tests are unaffected.
    llama_backend_init();
    std::vector<ggml_backend_dev_t> rpc_devices;
    if (!collect_rpc_devices(config_.rpc_servers, rpc_devices, error)) {
        return false;
    }
    if (!rpc_devices.empty()) {
        model_params.devices = rpc_devices.data();
    }

    std::shared_ptr<LlamaModelLease> model_lease;
    const std::string model_key = shared_model_key(config_);
    {
        std::lock_guard<std::mutex> lock(g_shared_model_mutex);
        const auto found = g_shared_models.find(model_key);
        if (found != g_shared_models.end()) {
            model_lease = found->second.lock();
        }
    }
    llama_model* model = nullptr;
    if (model_lease) {
        model = model_lease->model;
    } else {
        model = llama_model_load_from_file(config_.model_path.c_str(),
                                           model_params);
        if (model == nullptr) {
            if (load_progress.cancelled ||
                (config_.load_cancel &&
                 config_.load_cancel->load(std::memory_order_relaxed))) {
                error = "model load cancelled";
            } else {
                error = load_progress.timed_out
                            ? "model load timed out after " +
                                  std::to_string(config_.load_timeout_ms) + " ms"
                            : "failed to load model from '" + config_.model_path + "'";
            }
            return false;
        }
        if ((load_progress.cancelled ||
             (config_.load_cancel &&
              config_.load_cancel->load(std::memory_order_relaxed)))) {
            llama_model_free(model);
            error = "model load cancelled";
            return false;
        }
        if (config_.load_timeout_ms > 0 &&
            std::chrono::steady_clock::now() - load_progress.started >=
                std::chrono::milliseconds(config_.load_timeout_ms)) {
            llama_model_free(model);
            error = "model load timed out after " +
                    std::to_string(config_.load_timeout_ms) + " ms";
            return false;
        }
        model_lease = std::make_shared<LlamaModelLease>();
        model_lease->model = model;
        std::lock_guard<std::mutex> lock(g_shared_model_mutex);
        g_shared_models[model_key] = model_lease;
    }

    const bool mtp_active =
        config_.mtp_enabled ||
        (auto_mtp && llama_model_n_layer_nextn(model) > 0);
    if (mtp_active) {
        const std::int32_t draft =
            config_.mtp_max_draft > 0 ? config_.mtp_max_draft : 3;
        context_params.n_outputs_max =
            std::max(context_params.n_outputs_max, context_params.n_batch);
        context_params.n_outputs_max_per_seq =
            std::max(context_params.n_outputs_max_per_seq,
                     static_cast<std::uint32_t>(draft + 1));
        context_params.n_rs_seq =
            std::max(context_params.n_rs_seq,
                     static_cast<std::uint32_t>(draft));
    }
    llama_context* context = llama_init_from_model(model, context_params);
    if (context == nullptr) {
        model_lease.reset();
        error = "failed to create llama context for '" + config_.model_path + "'";
        return false;
    }

    const llama_vocab* vocab = llama_model_get_vocab(model);
    if (vocab == nullptr) {
        llama_free(context);
        model_lease.reset();
        error = "model has no vocabulary";
        return false;
    }

    const std::int32_t n_vocab = llama_vocab_n_tokens(vocab);
    const std::int32_t n_ctx_train = llama_model_n_ctx_train(model);
    const std::int32_t n_embd = llama_model_n_embd(model);
    const std::int32_t n_layer = llama_model_n_layer(model);
    const std::uint32_t n_ctx = llama_n_ctx(context);
    const std::uint32_t n_batch = llama_n_batch(context);
    const std::uint32_t n_ubatch = llama_n_ubatch(context);
    const std::uint32_t n_seq_max = llama_n_seq_max(context);
    if (n_vocab <= 0 || n_ctx == 0 || n_batch == 0 || n_ubatch == 0) {
        llama_free(context);
        model_lease.reset();
        error = "loaded model/context has invalid metadata";
        return false;
    }

    LlamaEngineMetadata metadata;
    metadata.n_vocab = static_cast<std::uint32_t>(n_vocab);
    metadata.n_ctx_train =
        n_ctx_train > 0 ? static_cast<std::uint32_t>(n_ctx_train) : 0;
    metadata.n_embd =
        n_embd > 0 ? static_cast<std::uint32_t>(n_embd) : 0;
    metadata.n_layer =
        n_layer > 0 ? static_cast<std::uint32_t>(n_layer) : 0;
    metadata.n_ctx = n_ctx;
    metadata.n_batch = n_batch;
    metadata.n_ubatch = n_ubatch;
    metadata.n_seq_max = n_seq_max;

    char architecture[128] = {};
    const std::int32_t architecture_size = llama_model_meta_val_str(
        model, "general.architecture", architecture, sizeof(architecture));
    if (architecture_size > 0) {
        metadata.architecture = architecture;
    }

    char description[512] = {};
    const std::int32_t desc_size =
        llama_model_desc(model, description, sizeof(description));
    if (desc_size > 0) {
        metadata.model_description = description;
    }

    if (mtp_active) {
        const std::int32_t draft =
            config_.mtp_max_draft > 0 ? config_.mtp_max_draft : 3;
        char* mtp_error = nullptr;
        const int mtp_sequences =
            config_.mtp_enabled && config_.n_seq_max > 1
                ? static_cast<int>(config_.n_seq_max)
                : 1;
        mtp_ = bridge_mtp_create_nseq(model, context, draft, mtp_sequences,
                                      &mtp_error);
        if (mtp_ == nullptr) {
            error = mtp_error != nullptr
                        ? mtp_error
                        : "MTP helper initialization failed";
            std::free(mtp_error);
            llama_free(context);
            model_lease.reset();
            return false;
        }
        std::free(mtp_error);
    }
    model_ = model;
    model_lease_ = std::move(model_lease);
    context_ = context;
    vocab_ = vocab;
    metadata_ = std::move(metadata);
    special_template_.clear();
    special_drop_tokens_.clear();
    if (const char* tmpl = llama_model_chat_template(model_, nullptr);
        tmpl != nullptr && tmpl[0] != '\0') {
        special_template_ = tmpl;
        special_drop_tokens_ = build_special_drop_tokens(vocab_, special_template_);
    }
    return true;
}

void LlamaEngine::unload() noexcept {
    if (mtp_ != nullptr) {
        bridge_mtp_destroy(mtp_);
        mtp_ = nullptr;
    }
    if (context_ != nullptr) {
        llama_free(context_);
        context_ = nullptr;
    }
    model_lease_.reset();
    model_ = nullptr;
    vocab_ = nullptr;
    metadata_ = {};
}

bool LlamaEngine::is_loaded() const noexcept {
    return model_ != nullptr && context_ != nullptr && vocab_ != nullptr;
}

const LlamaEngineConfig& LlamaEngine::config() const noexcept {
    return config_;
}

LlamaEngineMetadata LlamaEngine::metadata() const {
    return metadata_;
}

LlamaMtpStats LlamaEngine::mtp_stats() const {
    LlamaMtpStats stats;
    if (mtp_ == nullptr) return stats;
    stats.active = true;
    bridge_mtp_get_stats(mtp_, &stats.requests, &stats.drafted,
                         &stats.accepted, &stats.generated);
    return stats;
}

namespace {

// Go cmd/cppworker thinking_lang.go: language-specific soft prompt for fallback
// chat templates (models without an embedded Jinja template).
std::string fallback_thinking_instruction(
    const std::vector<LlamaChatMessage>& messages) {
    int cyrillic = 0;
    int latin = 0;
    int scanned = 0;
    for (auto it = messages.rbegin(); it != messages.rend() && scanned < 4;
         ++it) {
        if (it->role != "user" && it->role != "assistant") continue;
        ++scanned;
        const std::string& content = it->content;
        for (std::size_t i = 0; i < content.size();) {
            const unsigned char c = static_cast<unsigned char>(content[i]);
            if (c < 0x80) {
                if ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) ++latin;
                ++i;
                continue;
            }
            std::size_t width = 1;
            if ((c & 0xE0) == 0xC0) width = 2;
            else if ((c & 0xF0) == 0xE0) width = 3;
            else if ((c & 0xF8) == 0xF0) width = 4;
            if (width == 2 && (c == 0xD0 || c == 0xD1 || c == 0xD2 || c == 0xD3)) {
                ++cyrillic;
            }
            i += std::min(width, content.size() - i);
        }
    }
    const int total = cyrillic + latin;
    if (total >= 10 && cyrillic > latin * 2) {
        return R"CPPWORKER_THINK(Перед ответом подумай пошагово. Тщательно разбери задачу, рассмотри разные варианты, покажи ход рассуждения, затем дай чёткий финальный ответ. Финальный ответ должен содержать ТОЛЬКО ответ, без хода рассуждения. Отвечай на русском языке. ПРАВИЛА ДЛЯ КОДА: Весь многострочный код (HTML, CSS, JavaScript, Python и т.д.) ОБЯЗАТЕЛЬНО оборачивай в fenced code blocks с указанием языка: ```html
[код]
``` или ```css
[код]
```. ЗАПРЕЩЕНО использовать inline backticks (`code`) для многострочного кода. ЗАПРЕЩЕНО смешивать explanations с кодом внутри code block — explanations ВСЕГДА снаружи, code ВСЕГДА внутри ```.)CPPWORKER_THINK";
    }
    if (total < 10 || latin > 0) {
        return R"CPPWORKER_THINK(Before answering, think step by step. Reason about the problem carefully, consider different angles, show your work, then provide a clear final answer. The final answer must contain ONLY the answer, not the step-by-step reasoning. CODE RULES: ALL multi-line code (HTML, CSS, JavaScript, Python, etc.) MUST be wrapped in fenced code blocks with the language specified: ```html
[code]
``` or ```css
[code]
```. NEVER use inline backticks (`code`) for multi-line code. NEVER mix explanations with code inside a code block — explanations ALWAYS outside, code ALWAYS inside ```.)CPPWORKER_THINK";
    }
    return R"CPPWORKER_THINK(Think step by step before answering; the final answer must contain only the answer, not the reasoning. CODE RULES: All multi-line code MUST be in fenced blocks (```lang
code
```). NEVER use inline backticks for multi-line code. Explanations outside, code inside. Respond in the same language as the user's question.)CPPWORKER_THINK";
}

void inject_fallback_thinking(std::vector<LlamaChatMessage>& messages) {
    const std::string instruction = fallback_thinking_instruction(messages);
    for (auto& message : messages) {
        if (message.role == "system") {
            message.content = instruction + "\n\n" + message.content;
            return;
        }
    }
    LlamaChatMessage system;
    system.role = "system";
    system.content = instruction;
    messages.insert(messages.begin(), std::move(system));
}

void fill_common_chat_inputs(
    common_chat_templates_inputs& inputs,
    const std::vector<LlamaChatMessage>& messages, bool add_assistant,
    bool enable_thinking, const std::vector<LlamaChatTool>& tools,
    int tool_choice_mode, const std::string& tool_choice_name,
    bool parallel_tool_calls) {
    for (const auto& message : messages) {
        common_chat_msg chat_message;
        chat_message.role = message.role;
        chat_message.content = message.content;
        chat_message.tool_name = message.tool_name;
        chat_message.tool_call_id = message.tool_call_id;
        for (const auto& call : message.tool_calls) {
            common_chat_tool_call tool_call;
            tool_call.id = call.id;
            tool_call.name = call.name;
            tool_call.arguments = call.arguments;
            chat_message.tool_calls.push_back(std::move(tool_call));
        }
        inputs.messages.push_back(std::move(chat_message));
    }
    inputs.add_generation_prompt = add_assistant;
    inputs.use_jinja = true;
    inputs.enable_thinking = enable_thinking;
    inputs.parallel_tool_calls = parallel_tool_calls;
    for (const auto& tool : tools) {
        common_chat_tool common_tool;
        common_tool.name = tool.name;
        common_tool.description = tool.description;
        common_tool.parameters = tool.parameters;
        inputs.tools.push_back(std::move(common_tool));
    }
    if (tool_choice_mode == 1) {
        inputs.tool_choice = common_chat_tool_choice(
            COMMON_CHAT_TOOL_CHOICE_REQUIRED);
    } else if (tool_choice_mode == 2) {
        inputs.tool_choice = common_chat_tool_choice(
            COMMON_CHAT_TOOL_CHOICE_NONE);
    } else {
        inputs.tool_choice =
            common_chat_tool_choice(COMMON_CHAT_TOOL_CHOICE_AUTO);
    }
    if (!tool_choice_name.empty()) {
        inputs.tool_choice.allowed.push_back(tool_choice_name);
    }
}

}  // namespace

bool LlamaEngine::mtp_batch_available() const noexcept {
    return mtp_ != nullptr && metadata_.n_seq_max > 1;
}

int LlamaEngine::mtp_seq_begin(
    int seq_id, const std::vector<std::int32_t>& prompt) {
    if (mtp_ == nullptr) return -1;
    return bridge_mtp_seq_begin(mtp_, seq_id, prompt.data(),
                               static_cast<int>(prompt.size()));
}

int LlamaEngine::mtp_seq_process_batch(
    const std::vector<std::int32_t>& tokens,
    const std::vector<std::int32_t>& seq_ids,
    const std::vector<std::int32_t>& positions) {
    if (mtp_ == nullptr || tokens.size() != seq_ids.size() ||
        tokens.size() != positions.size()) {
        return -1;
    }
    return bridge_mtp_seq_process_batch(
        mtp_, tokens.data(), seq_ids.data(), positions.data(),
        static_cast<int>(tokens.size()));
}

int LlamaEngine::mtp_seq_draft(int seq_id, int pos0, std::int32_t id_last,
                               int n_max,
                               std::vector<std::int32_t>& out_tokens) {
    if (mtp_ == nullptr || n_max <= 0) return -1;
    out_tokens.assign(static_cast<std::size_t>(n_max), 0);
    return bridge_mtp_seq_draft(mtp_, seq_id, pos0, id_last, n_max,
                                out_tokens.data(), n_max);
}

int LlamaEngine::mtp_seq_accept(int seq_id, int n_accepted) {
    if (mtp_ == nullptr) return -1;
    return bridge_mtp_seq_accept(mtp_, seq_id, n_accepted);
}

int LlamaEngine::mtp_seq_reset(int seq_id) {
    if (mtp_ == nullptr) return -1;
    return bridge_mtp_seq_reset(mtp_, seq_id);
}

int LlamaEngine::mtp_seq_checkpoint_save(int seq_id, std::int64_t n_tokens) {
    if (mtp_ == nullptr) return -1;
    return bridge_mtp_seq_ckpt_save(mtp_, seq_id, n_tokens);
}

int LlamaEngine::mtp_seq_checkpoint_restore_tgt(int seq_id) {
    if (mtp_ == nullptr) return -1;
    return bridge_mtp_seq_ckpt_restore_tgt(mtp_, seq_id);
}

int LlamaEngine::mtp_seq_checkpoint_restore_draft(int seq_id) {
    if (mtp_ == nullptr) return -1;
    return bridge_mtp_seq_ckpt_restore_dft(mtp_, seq_id);
}

void LlamaEngine::mtp_seq_generated(int n_generated) {
    if (mtp_ != nullptr) bridge_mtp_seq_generated(mtp_, n_generated);
}

bool LlamaEngine::has_chat_template() const {
    if (!is_loaded()) return false;
    const char* tmpl = llama_model_chat_template(model_, nullptr);
    return tmpl != nullptr && tmpl[0] != '\0';
}

LlamaChatPromptResult LlamaEngine::format_chat(
    const std::vector<LlamaChatMessage>& messages,
    bool add_assistant, bool enable_thinking,
    const std::vector<LlamaChatTool>& tools,
    int tool_choice_mode, const std::string& tool_choice_name,
    bool parallel_tool_calls, const std::string& json_schema,
    const std::string& chat_template) const {
    LlamaChatPromptResult result;
    if (!is_loaded()) {
        result.error = "engine is not loaded";
        return result;
    }
    if (messages.empty()) {
        result.error = "chat messages must not be empty";
        return result;
    }

    const char* tmpl = llama_model_chat_template(model_, nullptr);
    // Prefer llama.cpp's Jinja/common chat templates when the model embeds a
    // template: this carries enable_thinking and is the same path used by the
    // Go worker. Models without a template (and the tiny test fixture) keep the
    // direct llama_chat_apply_template/manual fallback below.
    if (!chat_template.empty() ||
        (tmpl != nullptr && tmpl[0] != '\0')) {
        try {
            common_chat_templates_ptr templates =
                common_chat_templates_init(model_, chat_template, "", "");
            if (templates) {
                common_chat_templates_inputs inputs;
                fill_common_chat_inputs(inputs, messages, add_assistant,
                                        enable_thinking, tools,
                                        tool_choice_mode, tool_choice_name,
                                        parallel_tool_calls);
                inputs.json_schema = json_schema;
                const common_chat_params params =
                    common_chat_templates_apply(templates.get(), inputs);
                const std::string prompt = params.prompt.str();
                if (!prompt.empty()) {
                    for (const auto& stop : params.additional_stops) {
                        if (!stop.empty() &&
                            std::find(result.stop_strings.begin(),
                                      result.stop_strings.end(),
                                      stop) == result.stop_strings.end()) {
                            result.stop_strings.push_back(stop);
                        }
                    }
                    for (const auto& delimiter :
                         params.message_delimiters.delimiters) {
                        if (!delimiter.delimiter.empty() &&
                            std::find(result.stop_strings.begin(),
                                      result.stop_strings.end(),
                                      delimiter.delimiter) ==
                                result.stop_strings.end()) {
                            result.stop_strings.push_back(delimiter.delimiter);
                        }
                    }
                    result.ok = true;
                    result.used_template = true;
                    result.prompt = prompt;
                    result.grammar = params.grammar;
                    return result;
                }
            }
        } catch (const std::exception&) {
            // Fall through to llama_chat_apply_template and the manual fallback.
        } catch (...) {
        }
    }
    std::vector<LlamaChatMessage> fallback_messages = messages;
    // The Go soft prompt is large; do not risk overflowing small-context
    // fallback fixtures. 1024 tokens leaves room for the instruction and the
    // user message while remaining well below normal production contexts.
    if (enable_thinking && llama_n_ctx(context_) >= 1024) {
        inject_fallback_thinking(fallback_messages);
    }
    if (!tools.empty()) {
        result.error =
            "tool calling requires an embedded model chat template";
        return result;
    }
    const auto apply_schema_grammar = [&]() -> bool {
        if (json_schema.empty()) return true;
        try {
            result.grammar =
                json_schema_to_grammar(common_json::parse(json_schema));
            return !result.grammar.empty();
        } catch (const std::exception&) {
            result.error = "failed to build response_format grammar";
            return false;
        } catch (...) {
            result.error = "failed to build response_format grammar";
            return false;
        }
    };

    const bool gemma =
        metadata_.architecture.rfind("gemma", 0) == 0;
    if (tmpl != nullptr && tmpl[0] != '\0') {
        std::vector<llama_chat_message> chat;
        chat.reserve(fallback_messages.size());
        for (const auto& message : fallback_messages) {
            chat.push_back(llama_chat_message{message.role.c_str(),
                                              message.content.c_str()});
        }
        std::size_t total = 1;
        for (const auto& message : fallback_messages) {
            total += message.role.size() + message.content.size() + 2;
        }
        std::size_t capacity = total * 2 + 256;
        for (int attempt = 0; attempt < 4; ++attempt) {
            std::string buffer(capacity, '\0');
            const int32_t written = llama_chat_apply_template(
                tmpl, chat.data(), chat.size(), add_assistant,
                buffer.empty() ? nullptr : buffer.data(),
                static_cast<int32_t>(buffer.size()));
            if (written < 0) break;
            if (static_cast<std::size_t>(written) >= capacity) {
                capacity = static_cast<std::size_t>(written) + 1;
                continue;
            }
            buffer.resize(static_cast<std::size_t>(written));
            if (!apply_schema_grammar()) return result;
            result.ok = true;
            result.used_template = true;
            result.prompt = std::move(buffer);
            return result;
        }
    }

    // Manual fallback mirrors cmd/cppworker's buildChatPromptFromMessages for
    // models without a usable llama.cpp template. Role markers are protocol
    // tokens, not client-specific text.
    const auto role_prefix = [gemma](const std::string& role,
                                     std::string& prefix,
                                     std::string& suffix) -> bool {
        if (gemma) {
            if (role == "system") {
                prefix = "<start_of_turn>system\n";
            } else if (role == "user") {
                prefix = "<start_of_turn>user\n";
            } else if (role == "assistant") {
                prefix = "<start_of_turn>model\n";
            } else if (role == "tool") {
                prefix = "<start_of_turn>tool\n";
            } else {
                return false;
            }
            suffix = "<end_of_turn>\n";
            return true;
        }
        if (role == "system" || role == "user" || role == "assistant" ||
            role == "tool") {
            prefix = "<|" + role + "|>\n";
            suffix = "<|end|>\n";
            return true;
        }
        return false;
    };
    std::string prompt;
    for (const auto& message : fallback_messages) {
        std::string prefix;
        std::string suffix;
        if (!role_prefix(message.role, prefix, suffix)) {
            result.error = "unsupported chat role: " + message.role;
            return result;
        }
        prompt += prefix;
        prompt += message.content;
        prompt += suffix;
    }
    prompt += gemma ? "<start_of_turn>model\n" : "<|assistant|>\n";
    if (!apply_schema_grammar()) return result;
    result.ok = true;
    result.used_template = false;
    result.prompt = std::move(prompt);
    return result;
}

LlamaChatParseResult LlamaEngine::parse_chat(
    const std::vector<LlamaChatMessage>& messages,
    std::string_view generated_text, bool enable_thinking,
    const std::vector<LlamaChatTool>& tools, int tool_choice_mode,
    const std::string& tool_choice_name, bool parallel_tool_calls) const {
    LlamaChatParseResult result;
    if (!is_loaded()) {
        result.error = "engine is not loaded";
        return result;
    }
    if (messages.empty()) {
        result.error = "chat messages must not be empty";
        return result;
    }
    const char* tmpl = llama_model_chat_template(model_, nullptr);
    if (tmpl == nullptr || tmpl[0] == '\0') {
        result.error = "tool calling requires an embedded model chat template";
        return result;
    }
    try {
        common_chat_templates_ptr templates =
            common_chat_templates_init(model_, "", "", "");
        if (!templates) {
            result.error = "failed to initialize chat templates";
            return result;
        }
        common_chat_templates_inputs inputs;
        fill_common_chat_inputs(inputs, messages, true, enable_thinking,
                                tools, tool_choice_mode, tool_choice_name,
                                parallel_tool_calls);
        const common_chat_params params =
            common_chat_templates_apply(templates.get(), inputs);
        const common_chat_parser_params parser_params(params);
        const common_chat_msg message = common_chat_parse(
            common_chat_input(std::string(generated_text)), false,
            parser_params);
        result.ok = true;
        result.content = message.content;
        result.reasoning = message.reasoning_content;
        for (const auto& call : message.tool_calls) {
            result.tool_calls.push_back(
                LlamaChatToolCall{call.id, call.name, call.arguments});
        }
        return result;
    } catch (const std::exception& error) {
        result.error = std::string("failed to parse chat output: ") +
                       error.what();
    } catch (...) {
        result.error = "failed to parse chat output";
    }
    return result;
}

LlamaEmbeddingResult LlamaEngine::embed(std::string_view text) {
    LlamaEmbeddingResult result;
    if (!is_loaded()) {
        result.error = "engine is not loaded";
        return result;
    }
    if (text.empty()) {
        result.error = "embedding text must not be empty";
        return result;
    }
    std::vector<std::int32_t> tokens;
    std::string error;
    if (!tokenize(text, tokens, error,
                  LlamaTokenizeOptions{/*add_special=*/true,
                                        /*parse_special=*/true})) {
        result.error = error.empty() ? "tokenization failed" : error;
        return result;
    }
    if (tokens.empty()) {
        result.error = "embedding text produced no tokens";
        return result;
    }
    if (tokens.size() > metadata_.n_batch) {
        result.error = "embedding input exceeds n_batch";
        return result;
    }
    llama_set_embeddings(context_, true);
    llama_memory_clear(llama_get_memory(context_), true);
    cached_tokens_.clear();
    if (!decode_prompt(context_, tokens, metadata_.n_batch, error, true)) {
        llama_set_embeddings(context_, false);
        result.error = error.empty() ? "embedding decode failed" : error;
        return result;
    }
    const float* embedding = llama_get_embeddings(context_);
    if (embedding == nullptr) {
        llama_set_embeddings(context_, false);
        result.error = "llama_get_embeddings returned null";
        return result;
    }
    result.embedding.assign(embedding,
                            embedding + static_cast<std::size_t>(metadata_.n_embd));
    result.token_count = static_cast<std::uint32_t>(tokens.size());
    llama_set_embeddings(context_, false);
    result.ok = true;
    return result;
}

bool LlamaEngine::tokenize(std::string_view text,
                           std::vector<std::int32_t>& tokens,
                           std::string& error,
                           LlamaTokenizeOptions options) const {
    error.clear();
    tokens.clear();
    if (!is_loaded()) {
        error = "engine is not loaded";
        return false;
    }
    if (text.size() > static_cast<std::size_t>(
                          std::numeric_limits<std::int32_t>::max())) {
        error = "prompt is too large to tokenize";
        return false;
    }

    const int32_t text_length = static_cast<int32_t>(text.size());
    const int32_t probe = llama_tokenize(
        vocab_, text.data(), text_length, nullptr, 0, options.add_special,
        options.parse_special);
    if (probe == 0) {
        return true;
    }
    if (probe == std::numeric_limits<std::int32_t>::min()) {
        error = "prompt tokenization result is too large";
        return false;
    }
    // With no output buffer, llama_tokenize returns the negated required
    // token count. A positive value (if ever returned) is already the count.
    const int32_t required = probe < 0 ? -probe : probe;

    std::vector<llama_token> buffer(static_cast<std::size_t>(required));
    const int32_t count = llama_tokenize(
        vocab_, text.data(), text_length, buffer.data(), required,
        options.add_special, options.parse_special);
    if (count < 0) {
        error = "failed to tokenize prompt";
        return false;
    }
    tokens.assign(buffer.begin(), buffer.begin() + count);
    return true;
}

bool LlamaEngine::clear_sequence(std::int32_t seq_id) {
    if (!is_loaded() || seq_id < 0 ||
        static_cast<std::uint32_t>(seq_id) >= metadata_.n_seq_max) {
        return false;
    }
    llama_memory_t memory = llama_get_memory(context_);
    if (memory == nullptr) return false;
    return llama_memory_seq_rm(memory, seq_id, -1, -1);
}

LlamaBatchedDecodeResult LlamaEngine::decode_batch(
    const std::vector<LlamaBatchedSequence>& sequences) {
    return decode_batch_impl(sequences, false);
}

LlamaBatchedDecodeResult LlamaEngine::decode_batch_all(
    const std::vector<LlamaBatchedSequence>& sequences) {
    return decode_batch_impl(sequences, true);
}

LlamaBatchedDecodeResult LlamaEngine::decode_batch_impl(
    const std::vector<LlamaBatchedSequence>& sequences,
    bool all_logits) {
    LlamaBatchedDecodeResult result;
    if (!is_loaded()) {
        result.error = "engine is not loaded";
        return result;
    }
    if (sequences.empty()) {
        result.error = "batched decode requires at least one sequence";
        return result;
    }
    std::int32_t total_tokens = 0;
    for (const auto& sequence : sequences) {
        if (sequence.seq_id < 0 ||
            static_cast<std::uint32_t>(sequence.seq_id) >= metadata_.n_seq_max) {
            result.error = "batched decode seq_id is out of range";
            return result;
        }
        if (sequence.tokens.empty()) continue;
        if (sequence.tokens.size() >
            static_cast<std::size_t>(std::numeric_limits<std::int32_t>::max() -
                                     sequence.start_pos)) {
            result.error = "batched decode position overflow";
            return result;
        }
        total_tokens += static_cast<std::int32_t>(sequence.tokens.size());
        if (total_tokens > static_cast<std::int32_t>(llama_n_batch(context_))) {
            result.error = "batched decode exceeds n_batch";
            return result;
        }
    }
    if (total_tokens == 0) {
        result.error = "batched decode requires at least one token";
        return result;
    }
    BatchPtr batch = make_batch(context_);
    if (!batch) {
        result.error = "llama_batch_ext_init failed";
        return result;
    }
    for (const auto& sequence : sequences) {
        const std::int32_t count =
            static_cast<std::int32_t>(sequence.tokens.size());
        for (std::int32_t index = 0; index < count; ++index) {
            const std::int32_t batch_index = llama_batch_ext_add_token(
                batch.get(), static_cast<llama_seq_id>(sequence.seq_id),
                static_cast<llama_token>(sequence.tokens[index]));
            if (batch_index < 0) {
                result.error = "llama_batch_ext_add_token failed";
                return result;
            }
            llama_pos position =
                static_cast<llama_pos>(sequence.start_pos + index);
            if (!llama_batch_ext_set_pos(batch.get(), batch_index, &position)) {
                result.error = "llama_batch_ext_set_pos failed";
                return result;
            }
            if ((all_logits || index + 1 == count) &&
                !llama_batch_ext_set_output_logits(batch.get(), batch_index,
                                                    true)) {
                result.error = "llama_batch_ext_set_output_logits failed";
                return result;
            }
        }
    }
    const int rc = llama_process(context_, LLAMA_PROCESS_TYPE_DECODE,
                                 batch.get());
    if (rc != 0) {
        result.error = "llama_process decode failed (code " +
                       std::to_string(rc) + ")";
        return result;
    }
    const std::uint32_t n_vocab = metadata_.n_vocab;
    if (all_logits) {
        std::size_t total = 0;
        for (const auto& sequence : sequences) {
            total += sequence.tokens.size();
        }
        result.logits.reserve(total);
    } else {
        result.logits.reserve(sequences.size());
    }
    std::int32_t output_index = 0;
    for (const auto& sequence : sequences) {
        const std::int32_t count =
            static_cast<std::int32_t>(sequence.tokens.size());
        if (count == 0) {
            if (!all_logits) result.logits.emplace_back();
            continue;
        }
        auto append_row = [&](std::int32_t logits_index) {
            const float* row = llama_get_logits_ith(context_, logits_index);
            if (row == nullptr) return false;
            result.logits.emplace_back(row, row + n_vocab);
            return true;
        };
        if (all_logits) {
            for (std::int32_t index = 0; index < count; ++index) {
                if (!append_row(output_index + index)) {
                    result.error = "llama_get_logits_ith failed";
                    return result;
                }
            }
        } else if (!append_row(output_index + count - 1)) {
            result.error = "llama_get_logits_ith failed";
            return result;
        }
        output_index += count;
    }
    result.ok = true;
    return result;
}

LlamaBatchedGenerationResult LlamaEngine::generate_batch(
    const std::vector<LlamaBatchedGenerationRequest>& requests) {
    LlamaBatchedGenerationResult result;
    if (!is_loaded()) {
        result.error = "engine is not loaded";
        return result;
    }
    if (requests.empty()) {
        result.error = "batched generation requires at least one request";
        return result;
    }
    if (requests.size() > metadata_.n_seq_max) {
        result.error = "batched generation exceeds n_seq_max";
        return result;
    }
    for (std::size_t index = 0; index < requests.size(); ++index) {
        clear_sequence(static_cast<std::int32_t>(index));
    }
    std::int32_t total_prompt_tokens = 0;
    std::vector<LlamaBatchedSequence> prefill;
    prefill.reserve(requests.size());
    for (std::size_t index = 0; index < requests.size(); ++index) {
        const auto& request = requests[index];
        if (request.tokens.empty()) {
            result.error = "batched generation request has no prompt tokens";
            return result;
        }
        if (request.tokens.size() >
            static_cast<std::size_t>(std::numeric_limits<std::int32_t>::max())) {
            result.error = "batched generation prompt is too long";
            return result;
        }
        total_prompt_tokens += static_cast<std::int32_t>(request.tokens.size());
        if (total_prompt_tokens >
            static_cast<std::int32_t>(llama_n_batch(context_))) {
            result.error = "batched prefill exceeds n_batch";
            return result;
        }
        if (request.tokens.size() + request.max_tokens > metadata_.n_ctx) {
            result.error = "batched generation exceeds n_ctx";
            return result;
        }
        LlamaBatchedSequence sequence;
        sequence.seq_id = static_cast<std::int32_t>(index);
        sequence.tokens = request.tokens;
        sequence.start_pos = 0;
        prefill.push_back(std::move(sequence));
    }
    LlamaBatchedDecodeResult prefill_result = decode_batch(prefill);
    if (!prefill_result.ok) {
        result.error = prefill_result.error;
        return result;
    }
    result.tokens.assign(requests.size(), {});
    if (mtp_batch_available()) {
        // MTP greedy path: mirror the Go batched scheduler's verify/replay
        // contract. The first token is sampled from the prompt logits, then
        // each sequence drafts at the next position; verify decodes all
        // [next_token, draft...] tokens in one batch and partial accepts are
        // rolled back and replayed.
        std::vector<std::int32_t> prompt_tokens;
        std::vector<std::int32_t> prompt_seqs;
        std::vector<std::int32_t> prompt_positions;
        for (std::size_t index = 0; index < requests.size(); ++index) {
            for (std::size_t pos = 0; pos < requests[index].tokens.size();
                 ++pos) {
                prompt_tokens.push_back(requests[index].tokens[pos]);
                prompt_seqs.push_back(static_cast<std::int32_t>(index));
                prompt_positions.push_back(static_cast<std::int32_t>(pos));
            }
        }
        if (mtp_seq_process_batch(prompt_tokens, prompt_seqs,
                                  prompt_positions) != 0) {
            result.error = "MTP prompt process batch failed";
            return result;
        }
        const auto sample_argmax = [&](const std::vector<float>& row) {
            std::int32_t best = 0;
            float best_logit = row.empty() ? 0.0f : row[0];
            for (std::uint32_t vocab = 1; vocab < row.size(); ++vocab) {
                if (row[vocab] > best_logit) {
                    best_logit = row[vocab];
                    best = static_cast<std::int32_t>(vocab);
                }
            }
            return best;
        };
        std::vector<bool> active(requests.size(), false);
        std::vector<std::uint32_t> generated(requests.size(), 0);
        std::vector<std::int32_t> next_token(requests.size(), 0);
        std::vector<std::int32_t> next_pos(requests.size(), 0);
        for (std::size_t index = 0; index < requests.size(); ++index) {
            next_pos[index] =
                static_cast<std::int32_t>(requests[index].tokens.size());
            if (requests[index].max_tokens == 0) continue;
            if (prefill_result.logits[index].size() != metadata_.n_vocab) {
                result.error = "MTP prompt logits row is invalid";
                return result;
            }
            const std::int32_t token =
                sample_argmax(prefill_result.logits[index]);
            if (llama_vocab_is_eog(vocab_, token)) continue;
            result.tokens[index].push_back(token);
            generated[index] = 1;
            next_token[index] = token;
            if (generated[index] >= requests[index].max_tokens) continue;
            if (mtp_seq_begin(static_cast<int>(index),
                              requests[index].tokens) != 0) {
                result.error = "MTP per-seq begin failed";
                return result;
            }
            active[index] = true;
        }
        const int max_draft = config_.mtp_max_draft > 0
                                  ? config_.mtp_max_draft
                                  : 3;
        while (true) {
            struct MtpWork {
                std::size_t index = 0;
                std::int32_t start_pos = 0;
                std::int32_t old_next = 0;
                std::vector<std::int32_t> drafts;
                std::size_t row_offset = 0;
            };
            std::vector<MtpWork> works;
            std::vector<LlamaBatchedSequence> verify_sequences;
            std::vector<std::int32_t> verify_tokens;
            std::vector<std::int32_t> verify_seqs;
            std::vector<std::int32_t> verify_positions;
            for (std::size_t index = 0; index < requests.size(); ++index) {
                if (!active[index]) continue;
                MtpWork work;
                work.index = index;
                work.start_pos = next_pos[index];
                work.old_next = next_token[index];
                if (mtp_seq_checkpoint_save(static_cast<int>(index),
                                            work.start_pos) != 0) {
                    result.error = "MTP checkpoint save failed";
                    return result;
                }
                const std::uint32_t remaining =
                    requests[index].max_tokens - generated[index];
                const int n_max =
                    remaining > 1
                        ? std::min<int>(max_draft,
                                        static_cast<int>(remaining - 1))
                        : 0;
                if (n_max > 0) {
                    const int drafted = mtp_seq_draft(
                        static_cast<int>(index), work.start_pos,
                        work.old_next, n_max, work.drafts);
                    if (drafted < 0) {
                        result.error = "MTP draft failed";
                        return result;
                    }
                    work.drafts.resize(static_cast<std::size_t>(drafted));
                    if (mtp_seq_checkpoint_restore_draft(
                            static_cast<int>(index)) != 0) {
                        result.error = "MTP draft checkpoint restore failed";
                        return result;
                    }
                } else {
                    work.drafts.clear();
                }
                LlamaBatchedSequence sequence;
                sequence.seq_id = static_cast<std::int32_t>(index);
                sequence.start_pos = work.start_pos;
                sequence.tokens.push_back(work.old_next);
                sequence.tokens.insert(sequence.tokens.end(),
                                       work.drafts.begin(), work.drafts.end());
                work.row_offset = verify_tokens.size();
                for (std::size_t offset = 0; offset < sequence.tokens.size();
                     ++offset) {
                    verify_tokens.push_back(sequence.tokens[offset]);
                    verify_seqs.push_back(static_cast<std::int32_t>(index));
                    verify_positions.push_back(work.start_pos +
                                               static_cast<std::int32_t>(offset));
                }
                verify_sequences.push_back(std::move(sequence));
                works.push_back(std::move(work));
            }
            if (works.empty()) break;
            LlamaBatchedDecodeResult verify = decode_batch_all(verify_sequences);
            if (!verify.ok) {
                result.error = "MTP verify decode failed: " + verify.error;
                return result;
            }
            if (mtp_seq_process_batch(verify_tokens, verify_seqs,
                                      verify_positions) != 0) {
                result.error = "MTP verify process failed";
                return result;
            }
            for (const MtpWork& work : works) {
                const std::size_t token_count =
                    1 + work.drafts.size();
                std::vector<std::int32_t> samples;
                samples.reserve(token_count);
                for (std::size_t row = 0; row < token_count; ++row) {
                    if (work.row_offset + row >= verify.logits.size() ||
                        verify.logits[work.row_offset + row].size() !=
                            metadata_.n_vocab) {
                        result.error = "MTP verify logits row is invalid";
                        return result;
                    }
                    samples.push_back(
                        sample_argmax(verify.logits[work.row_offset + row]));
                }
                std::size_t accepted = 0;
                while (accepted < work.drafts.size() &&
                       accepted < samples.size() &&
                       samples[accepted] == work.drafts[accepted]) {
                    ++accepted;
                }
                std::int32_t next = 0;
                if (accepted < work.drafts.size() &&
                    accepted < samples.size()) {
                    next = samples[accepted];
                } else if (samples.size() > work.drafts.size()) {
                    next = samples[work.drafts.size()];
                } else if (!samples.empty()) {
                    next = samples.back();
                }
                std::vector<std::int32_t> emitted(
                    work.drafts.begin(),
                    work.drafts.begin() +
                        static_cast<std::ptrdiff_t>(accepted));
                emitted.push_back(next);
                if (accepted == work.drafts.size()) {
                    if (mtp_seq_accept(static_cast<int>(work.index),
                                       static_cast<int>(accepted)) != 0) {
                        result.error = "MTP accept failed";
                        return result;
                    }
                } else {
                    if (mtp_seq_checkpoint_restore_tgt(
                            static_cast<int>(work.index)) != 0 ||
                        mtp_seq_checkpoint_restore_draft(
                            static_cast<int>(work.index)) != 0) {
                        result.error = "MTP rollback restore failed";
                        return result;
                    }
                    LlamaBatchedSequence replay;
                    replay.seq_id = static_cast<std::int32_t>(work.index);
                    replay.start_pos = work.start_pos;
                    replay.tokens.push_back(work.old_next);
                    replay.tokens.insert(
                        replay.tokens.end(), work.drafts.begin(),
                        work.drafts.begin() +
                            static_cast<std::ptrdiff_t>(accepted));
                    LlamaBatchedDecodeResult replayed =
                        decode_batch({replay});
                    if (!replayed.ok) {
                        result.error =
                            "MTP replay decode failed: " + replayed.error;
                        return result;
                    }
                    std::vector<std::int32_t> replay_seqs(
                        replay.tokens.size(),
                        static_cast<std::int32_t>(work.index));
                    std::vector<std::int32_t> replay_positions;
                    for (std::size_t offset = 0; offset < replay.tokens.size();
                         ++offset) {
                        replay_positions.push_back(
                            work.start_pos + static_cast<std::int32_t>(offset));
                    }
                    if (mtp_seq_process_batch(replay.tokens, replay_seqs,
                                              replay_positions) != 0) {
                        result.error = "MTP replay process failed";
                        return result;
                    }
                }
                int emitted_count = 0;
                bool stop = false;
                for (const std::int32_t token : emitted) {
                    if (generated[work.index] >=
                        requests[work.index].max_tokens) {
                        stop = true;
                        break;
                    }
                    if (llama_vocab_is_eog(vocab_, token)) {
                        stop = true;
                        break;
                    }
                    result.tokens[work.index].push_back(token);
                    ++generated[work.index];
                    ++emitted_count;
                }
                mtp_seq_generated(emitted_count);
                if (stop || generated[work.index] >=
                                requests[work.index].max_tokens) {
                    active[work.index] = false;
                    continue;
                }
                next_token[work.index] = next;
                next_pos[work.index] =
                    work.start_pos + static_cast<std::int32_t>(accepted) + 1;
            }
        }
        result.ok = true;
        return result;
    }
    std::vector<std::vector<float>> logits = std::move(prefill_result.logits);
    std::vector<bool> active(requests.size(), true);
    std::vector<std::uint32_t> generated(requests.size(), 0);
    for (std::size_t index = 0; index < requests.size(); ++index) {
        if (requests[index].max_tokens == 0) active[index] = false;
    }
    while (true) {
        std::vector<LlamaBatchedSequence> next_sequences;
        std::vector<std::size_t> next_indices;
        for (std::size_t index = 0; index < requests.size(); ++index) {
            if (!active[index]) continue;
            if (logits[index].size() != metadata_.n_vocab ||
                logits[index].empty()) {
                result.error = "batched generation missing logits row";
                return result;
            }
            std::int32_t best_token = 0;
            float best_logit = logits[index][0];
            for (std::uint32_t vocab = 1; vocab < metadata_.n_vocab; ++vocab) {
                if (logits[index][vocab] > best_logit) {
                    best_logit = logits[index][vocab];
                    best_token = static_cast<std::int32_t>(vocab);
                }
            }
            if (llama_vocab_is_eog(vocab_, best_token)) {
                active[index] = false;
                continue;
            }
            result.tokens[index].push_back(best_token);
            ++generated[index];
            if (generated[index] >= requests[index].max_tokens) {
                active[index] = false;
                continue;
            }
            LlamaBatchedSequence sequence;
            sequence.seq_id = static_cast<std::int32_t>(index);
            sequence.tokens = {best_token};
            sequence.start_pos = static_cast<std::int32_t>(
                requests[index].tokens.size() + generated[index] - 1);
            next_sequences.push_back(std::move(sequence));
            next_indices.push_back(index);
        }
        if (next_sequences.empty()) break;
        LlamaBatchedDecodeResult next = decode_batch(next_sequences);
        if (!next.ok) {
            result.error = next.error;
            return result;
        }
        for (std::size_t row = 0; row < next_indices.size(); ++row) {
            logits[next_indices[row]] = std::move(next.logits[row]);
        }
    }
    result.ok = true;
    return result;
}

LlamaGenerationResult LlamaEngine::generate(
    std::string_view prompt,
    const LlamaGenerationOptions& options) {
    return generate(prompt, options, LlamaTokenCallback{});
}

LlamaGenerationResult LlamaEngine::generate(
    std::string_view prompt,
    const LlamaGenerationOptions& options,
    const LlamaTokenCallback& on_token) {
    LlamaGenerationResult result;

    if (!is_loaded()) {
        result.error = "engine is not loaded";
        return result;
    }

    const bool mtp_eligible =
        mtp_ != nullptr && options.prompt_prefix_tokens.empty() &&
        options.logprobs_top == 0 && options.add_special &&
        options.parse_special && options.max_tokens > 0 &&
        options.reasoning_budget < 0 &&
        !options.top_n_sigma.has_value() && !options.min_keep.has_value() &&
        !options.xtc_probability.has_value() &&
        !options.xtc_threshold.has_value() &&
        !options.dry_multiplier.has_value() && !options.dry_base.has_value() &&
        !options.dry_allowed_length.has_value() &&
        !options.dry_penalty_last_n.has_value() &&
        !options.dry_sequence_breakers.has_value();
    if (mtp_eligible) {
        const std::string prompt_text(prompt);
        std::vector<std::int32_t> prompt_tokens;
        std::string mtp_tokenize_error;
        if (tokenize(prompt, prompt_tokens, mtp_tokenize_error,
                     LlamaTokenizeOptions{options.add_special,
                                          options.parse_special}) &&
            prompt_tokens.size() >= 2) {
            GenerationParams params{};
            params.n_predict = static_cast<int>(
                std::min<std::uint32_t>(
                    options.max_tokens,
                    static_cast<std::uint32_t>(
                        std::numeric_limits<int>::max())));
            params.n_keep = 0;
            params.n_draft = config_.mtp_max_draft;
            params.n_batch = static_cast<int>(metadata_.n_batch);
            params.temperature =
                options.temperature ? static_cast<float>(*options.temperature)
                                    : 0.0f;
            params.top_p =
                options.top_p ? static_cast<float>(*options.top_p) : 1.0f;
            params.top_k = options.top_k;
            params.min_p =
                options.min_p ? static_cast<float>(*options.min_p) : 0.0f;
            params.typical_p = options.typical_p
                                   ? static_cast<float>(*options.typical_p)
                                   : 1.0f;
            params.repeat_last_n = options.repeat_last_n.value_or(0);
            params.mirostat = options.mirostat.value_or(0);
            params.mirostat_tau =
                options.mirostat_tau ? static_cast<float>(*options.mirostat_tau)
                                     : 5.0f;
            params.mirostat_eta =
                options.mirostat_eta ? static_cast<float>(*options.mirostat_eta)
                                     : 0.1f;
            params.repeat_penalty =
                options.repeat_penalty
                    ? static_cast<float>(*options.repeat_penalty)
                    : 1.0f;
            params.frequency_penalty =
                options.frequency_penalty
                    ? static_cast<float>(*options.frequency_penalty)
                    : 0.0f;
            params.presence_penalty =
                options.presence_penalty
                    ? static_cast<float>(*options.presence_penalty)
                    : 0.0f;
            params.seed = options.seed
                              ? static_cast<int>(*options.seed)
                              : -1;
            params.token_timings = 0;
            params.grammar =
                options.grammar.empty() ? nullptr : options.grammar.c_str();
            params.n_ctx_override = 0;
            params.n_ctx_slot_cap = 0;
            params.seq_id = 0;
            params.reasoning_budget = -1;
            params.reasoning_starts_inside = 0;
            params.reasoning_start_text = nullptr;
            params.reasoning_end_text = nullptr;
            params.reasoning_force_text = nullptr;
            std::vector<const char*> antiprompts;
            antiprompts.reserve(options.stop_strings.size());
            for (const auto& stop : options.stop_strings) {
                antiprompts.push_back(stop.c_str());
            }
            params.antiprompts =
                antiprompts.empty() ? nullptr : antiprompts.data();
            params.n_antiprompts = static_cast<int>(antiprompts.size());
            std::vector<std::int32_t> bias_tokens;
            std::vector<float> bias_values;
            bias_tokens.reserve(options.logit_bias.size());
            bias_values.reserve(options.logit_bias.size());
            for (const auto& [token, bias] : options.logit_bias) {
                bias_tokens.push_back(token);
                bias_values.push_back(static_cast<float>(bias));
            }
            params.logit_bias_tokens =
                bias_tokens.empty() ? nullptr : bias_tokens.data();
            params.logit_bias_values =
                bias_values.empty() ? nullptr : bias_values.data();
            params.n_logit_bias = static_cast<int>(bias_tokens.size());
            MtpStreamContext context;
            context.on_token = &on_token;
            context.options = &options;
            char* output = nullptr;
            char* mtp_error = nullptr;
            int n_generated = 0;
            const int rc = bridge_mtp_generate(
                mtp_, prompt_text.c_str(), &params, mtp_stream_callback,
                &context, nullptr, &output, nullptr, &n_generated, &mtp_error);
            LlamaGenerationResult mtp_result;
            mtp_result.prompt_tokens = std::move(prompt_tokens);
            mtp_result.prompt_token_count =
                static_cast<std::uint32_t>(mtp_result.prompt_tokens.size());
            if (output != nullptr) {
                mtp_result.text = output;
                std::free(output);
            }
            const std::string mtp_error_text =
                mtp_error != nullptr ? mtp_error : "";
            std::free(mtp_error);
            if (context.callback_failed) {
                mtp_result.error = context.error;
                return mtp_result;
            }
            if (rc == BRIDGE_ERR_ABORTED &&
                options.should_cancel && options.should_cancel()) {
                mtp_result.ok = true;
                mtp_result.stop_reason = LlamaStopReason::cancelled;
            } else if (rc != BRIDGE_OK) {
                mtp_result.error = !mtp_error_text.empty()
                                       ? mtp_error_text
                                       : "MTP generation failed";
                return mtp_result;
            } else {
                mtp_result.ok = true;
                mtp_result.stop_reason =
                    (n_generated >= options.max_tokens)
                        ? LlamaStopReason::max_tokens
                        : LlamaStopReason::eos;
            }
            mtp_result.generated_token_count =
                static_cast<std::uint32_t>(std::max(0, n_generated));
            std::string output_tokenize_error;
            tokenize(mtp_result.text, mtp_result.generated_tokens,
                     output_tokenize_error,
                     LlamaTokenizeOptions{false, true});
            cached_tokens_.clear();
            return mtp_result;
        }
    }

    std::string tokenize_error;
    std::vector<std::int32_t> tokenized_prompt;
    if (!tokenize(prompt, tokenized_prompt, tokenize_error,
                  LlamaTokenizeOptions{options.add_special,
                                       options.parse_special})) {
        result.error = tokenize_error;
        return result;
    }
    if (options.prompt_prefix_tokens.empty()) {
        result.prompt_tokens = std::move(tokenized_prompt);
    } else {
        for (const std::int32_t token : options.prompt_prefix_tokens) {
            if (token < 0 ||
                token >= static_cast<std::int32_t>(metadata_.n_vocab)) {
                result.error = "context contains an invalid token id";
                return result;
            }
        }
        result.prompt_tokens = options.prompt_prefix_tokens;
        result.prompt_tokens.insert(result.prompt_tokens.end(),
                                    tokenized_prompt.begin(),
                                    tokenized_prompt.end());
    }
    result.prompt_token_count =
        static_cast<std::uint32_t>(result.prompt_tokens.size());
    if (result.prompt_tokens.empty()) {
        result.error = "prompt tokenized to zero tokens";
        return result;
    }

    const std::uint32_t n_ctx = metadata_.n_ctx;
    if (n_ctx == 0) {
        result.error = "context has zero size";
        return result;
    }
    if (result.prompt_tokens.size() > static_cast<std::size_t>(n_ctx)) {
        result.error = "prompt exceeds the configured context size";
        return result;
    }
    if (options.max_tokens == 0) {
        result.ok = true;
        result.stop_reason = LlamaStopReason::max_tokens;
        return result;
    }
    if (result.prompt_tokens.size() == static_cast<std::size_t>(n_ctx)) {
        result.ok = true;
        result.stop_reason = LlamaStopReason::context_limit;
        return result;
    }

    const std::uint32_t available =
        n_ctx - static_cast<std::uint32_t>(result.prompt_tokens.size());
    const std::uint32_t generation_limit =
        std::min(options.max_tokens, available);

    bridge_reasoning_budget reasoning_budget{};
    bool reasoning_budget_active = false;
    if (options.reasoning_budget >= 0) {
        std::string open = "<think>";
        std::string close = "</think>";
        engine_reasoning_open_pair(prompt, open, close);
        const bool starts_inside = engine_prompt_opens_reasoning(prompt);
        const std::string force =
            engine_reasoning_budget_message() + close + "\n\n";
        std::vector<std::int32_t> start_tokens;
        std::vector<std::int32_t> end_tokens;
        std::vector<std::int32_t> force_tokens;
        std::string budget_error;
        const LlamaTokenizeOptions marker_options{false, true};
        if (tokenize(open, start_tokens, budget_error, marker_options) &&
            tokenize(close, end_tokens, budget_error, marker_options) &&
            tokenize(force, force_tokens, budget_error, marker_options) &&
            !force_tokens.empty() &&
            force_tokens.size() <= BRIDGE_RB_MAX_SEQ) {
            bridge_reasoning_budget_init(
                &reasoning_budget, options.reasoning_budget,
                starts_inside ? 1 : 0, start_tokens.data(),
                static_cast<int>(start_tokens.size()), end_tokens.data(),
                static_cast<int>(end_tokens.size()), force_tokens.data(),
                static_cast<int>(force_tokens.size()));
            reasoning_budget_active = true;
        }
    }

    llama_memory_t memory = llama_get_memory(context_);
    if (memory == nullptr) {
        result.error = "llama context has no memory";
        return result;
    }
    llama_set_embeddings(context_, false);
    std::size_t common = 0;
    while (common < cached_tokens_.size() &&
           common < result.prompt_tokens.size() &&
           cached_tokens_[common] == result.prompt_tokens[common]) {
        ++common;
    }
    // We need logits for the final prompt token, so always re-decode at least
    // that one token. This also avoids relying on stale logits after trimming.
    if (common == result.prompt_tokens.size()) {
        common = result.prompt_tokens.empty() ? 0 : common - 1;
    }
    bool reuse = common > 0;
    if (reuse && common < cached_tokens_.size()) {
        if (!llama_memory_seq_rm(memory, 0, static_cast<llama_pos>(common), -1)) {
            reuse = false;
            common = 0;
        }
    }
    if (!reuse) {
        common = 0;
        cached_tokens_.clear();
        llama_memory_clear(memory, true);
    }
    const std::vector<std::int32_t> prompt_suffix(
        result.prompt_tokens.begin() + static_cast<std::ptrdiff_t>(common),
        result.prompt_tokens.end());
    std::string decode_error;
    if (!decode_prompt(context_, prompt_suffix, metadata_.n_batch,
                       decode_error, false, static_cast<std::uint32_t>(common),
                       &options.should_cancel, native_prefill_chunk_cap())) {
        cached_tokens_.clear();
        if (decode_error == "generation cancelled" && options.should_cancel &&
            options.should_cancel()) {
            result.ok = true;
            result.stop_reason = LlamaStopReason::cancelled;
            return result;
        }
        result.error = decode_error;
        return result;
    }
    result.prompt_tokens_reused = static_cast<std::uint32_t>(common);
    std::vector<std::int32_t> decoded_tokens = result.prompt_tokens;

    SamplerPtr sampler;
    const bool has_penalties =
        (options.repeat_penalty.has_value() &&
         *options.repeat_penalty != 1.0) ||
        (options.frequency_penalty.has_value() &&
         *options.frequency_penalty != 0.0) ||
        (options.presence_penalty.has_value() &&
         *options.presence_penalty != 0.0);
    const bool has_dry =
        options.dry_multiplier.has_value() && *options.dry_multiplier > 0.0;
    const bool has_distribution_filters =
        (options.min_p.has_value() && *options.min_p > 0.0) ||
        (options.typical_p.has_value() && *options.typical_p > 0.0);
    const bool use_mirostat =
        options.mirostat.has_value() && *options.mirostat > 0;
    const bool use_policy_sampler =
        (options.temperature.has_value() && *options.temperature > 0.0) ||
        use_mirostat || !options.grammar.empty() ||
        !options.logit_bias.empty() || has_penalties ||
        has_distribution_filters;
    if (use_policy_sampler) {
        llama_sampler* chain = llama_sampler_chain_init(
            llama_sampler_chain_default_params());
        if (chain == nullptr) {
            result.error = "failed to initialize sampler chain";
            return result;
        }
        sampler.reset(chain);
        if (!options.logit_bias.empty()) {
            std::vector<llama_logit_bias> biases;
            biases.reserve(options.logit_bias.size());
            for (const auto& [token, bias] : options.logit_bias) {
                if (token < 0 ||
                    static_cast<std::uint32_t>(token) >= metadata_.n_vocab) {
                    continue;
                }
                biases.push_back(
                    {static_cast<llama_token>(token),
                     static_cast<float>(bias)});
            }
            if (!biases.empty()) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_logit_bias(
                        static_cast<std::int32_t>(metadata_.n_vocab),
                        static_cast<std::int32_t>(biases.size()),
                        biases.data()));
            }
        }
        if (has_penalties) {
            std::int32_t last_n = options.repeat_last_n.value_or(64);
            if (last_n < 0) last_n = 0;
            double repeat = options.repeat_penalty.value_or(1.0);
            if (repeat <= 0.0) repeat = 1.0;
            const double frequency = options.frequency_penalty.value_or(0.0);
            const double presence = options.presence_penalty.value_or(0.0);
            llama_sampler_chain_add(
                sampler.get(),
                llama_sampler_init_penalties(
                    static_cast<std::int32_t>(metadata_.n_vocab), last_n,
                    static_cast<float>(repeat),
                    static_cast<float>(frequency),
                    static_cast<float>(presence)));
        }
        if (has_dry) {
            const std::vector<std::string> breakers =
                options.dry_sequence_breakers.value_or(
                    std::vector<std::string>{"\n", ":", "\"", "*"});
            std::vector<const char*> breaker_ptrs;
            breaker_ptrs.reserve(breakers.size());
            for (const auto& breaker : breakers) {
                breaker_ptrs.push_back(breaker.c_str());
            }
            llama_sampler* dry = llama_sampler_init_dry(
                vocab_, static_cast<float>(*options.dry_multiplier),
                static_cast<float>(options.dry_base.value_or(1.75)),
                options.dry_allowed_length.value_or(2),
                options.dry_penalty_last_n.value_or(64),
                breaker_ptrs.empty() ? nullptr : breaker_ptrs.data(),
                breaker_ptrs.size());
            if (dry == nullptr) {
                result.error = "failed to initialize dry sampler";
                return result;
            }
            llama_sampler_chain_add(sampler.get(), dry);
        }
        if (!options.grammar.empty()) {
            llama_sampler* grammar = llama_sampler_init_grammar(
                vocab_, options.grammar.c_str(), "root");
            if (grammar == nullptr) {
                result.error = "failed to initialize response_format grammar";
                return result;
            }
            llama_sampler_chain_add(sampler.get(), grammar);
        }
        const double temperature = options.temperature.value_or(
            use_mirostat ? 0.8 : 0.0);
        if (use_mirostat) {
            if (temperature > 0.0) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_temp(
                        static_cast<float>(temperature)));
            }
            const std::uint32_t seed =
                options.seed.value_or(LLAMA_DEFAULT_SEED);
            const float tau = static_cast<float>(
                options.mirostat_tau.value_or(5.0));
            const float eta = static_cast<float>(
                options.mirostat_eta.value_or(0.1));
            llama_sampler* mirostat = nullptr;
            if (*options.mirostat == 1) {
                mirostat = llama_sampler_init_mirostat(
                    static_cast<std::int32_t>(metadata_.n_vocab), seed,
                    tau, eta, 100);
            } else {
                mirostat = llama_sampler_init_mirostat_v2(seed, tau, eta);
            }
            if (mirostat == nullptr) {
                result.error = "failed to initialize mirostat sampler";
                return result;
            }
            llama_sampler_chain_add(sampler.get(), mirostat);
        } else {
            const std::size_t min_keep = static_cast<std::size_t>(
                std::max<std::int32_t>(1, options.min_keep.value_or(1)));
            if (options.top_k > 0) {
                llama_sampler_chain_add(
                    sampler.get(), llama_sampler_init_top_k(options.top_k));
            }
            if (options.typical_p.has_value() && *options.typical_p > 0.0) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_typical(
                        static_cast<float>(*options.typical_p), min_keep));
            }
            if (options.top_p.has_value()) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_top_p(
                        static_cast<float>(*options.top_p), min_keep));
            }
            if (options.top_n_sigma.has_value() &&
                *options.top_n_sigma > 0.0) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_top_n_sigma(
                        static_cast<float>(*options.top_n_sigma)));
            }
            if (options.min_p.has_value() && *options.min_p > 0.0) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_min_p(
                        static_cast<float>(*options.min_p), min_keep));
            }
            if (options.xtc_probability.has_value() &&
                *options.xtc_probability > 0.0) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_xtc(
                        static_cast<float>(*options.xtc_probability),
                        static_cast<float>(
                            options.xtc_threshold.value_or(0.1)),
                        min_keep,
                        options.seed.value_or(LLAMA_DEFAULT_SEED)));
            }
            if (temperature > 0.0) {
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_temp(
                        static_cast<float>(temperature)));
                llama_sampler_chain_add(
                    sampler.get(),
                    llama_sampler_init_dist(
                        options.seed.value_or(LLAMA_DEFAULT_SEED)));
            } else {
                llama_sampler_chain_add(sampler.get(),
                                        llama_sampler_init_greedy());
            }
        }
    }

    std::size_t max_stop_len = 0;
    for (const auto& stop : options.stop_strings) {
        max_stop_len = std::max(max_stop_len, stop.size());
    }
    std::vector<std::string> drop_tokens;
    for (const auto& token : special_drop_tokens_) {
        bool conflicts_with_stop = false;
        for (const auto& stop : options.stop_strings) {
            if (!stop.empty() &&
                (stop.find(token) != std::string::npos ||
                 token.find(stop) != std::string::npos)) {
                conflicts_with_stop = true;
                break;
            }
        }
        if (!conflicts_with_stop) drop_tokens.push_back(token);
    }
    SpecialMarkerFilter special_filter(special_template_,
                                         std::move(drop_tokens));
    const std::size_t holdback = max_stop_len > 0 ? max_stop_len - 1 : 0;
    std::size_t emitted = 0;
    bool stopped_by_string = false;
    const auto emit_text = [&](std::string_view text) {
        if (text.empty() || !on_token) return true;
        try {
            on_token(text);
            return true;
        } catch (const std::exception& error) {
            result.error =
                std::string("generated-token callback failed: ") +
                error.what();
            return false;
        } catch (...) {
            result.error = "generated-token callback failed";
            return false;
        }
    };

    std::uint32_t generated = 0;
    std::vector<LlamaTokenLogprob> token_logprobs;
    llama_pos position =
        static_cast<llama_pos>(result.prompt_tokens.size());
    while (generated < available &&
           (generated < generation_limit ||
            (reasoning_budget_active &&
             bridge_reasoning_budget_forcing(&reasoning_budget)))) {
        if (options.should_cancel && options.should_cancel()) {
            result.stop_reason = LlamaStopReason::cancelled;
            break;
        }
        const float* logits = llama_get_logits_ith(context_, -1);
        if (logits == nullptr) {
            result.error = "llama_get_logits_ith returned null";
            break;
        }

        llama_token next = 0;
        bool forced_token = false;
        if (reasoning_budget_active) {
            std::int32_t forced = 0;
            if (bridge_reasoning_budget_should_force(&reasoning_budget,
                                                      &forced)) {
                next = forced;
                forced_token = true;
            }
        }
        if (!forced_token) {
            next = sampler
                       ? llama_sampler_sample(sampler.get(), context_, -1)
                       : greedy_token(logits, static_cast<std::int32_t>(
                                                  metadata_.n_vocab));
        }
        if (llama_vocab_is_eog(vocab_, next)) {
            result.stop_reason = LlamaStopReason::eos;
            break;
        }
        if (reasoning_budget_active) {
            bridge_reasoning_budget_on_token(&reasoning_budget, next);
        }

        std::string piece;
        std::string piece_error;
        if (!token_piece(vocab_, next, piece, piece_error)) {
            result.error = piece_error;
            break;
        }
        if (options.logprobs_top > 0) {
            LlamaTokenLogprob entry;
            std::string logprob_error;
            if (!token_logprob(vocab_, logits,
                               static_cast<std::int32_t>(metadata_.n_vocab),
                               next, options.logprobs_top, entry,
                               logprob_error)) {
                result.error = logprob_error;
                break;
            }
            entry.text = piece;
            if (options.logprob_callback) {
                try {
                    options.logprob_callback(entry);
                } catch (const std::exception& callback_error) {
                    result.error =
                        std::string("logprob callback failed: ") +
                        callback_error.what();
                    break;
                } catch (...) {
                    result.error = "logprob callback failed";
                    break;
                }
            }
            token_logprobs.push_back(std::move(entry));
        }
        result.text += special_filter.feed(piece);
        result.generated_tokens.push_back(static_cast<std::int32_t>(next));
        ++generated;

        std::size_t stop_pos = std::string::npos;
        for (const auto& stop : options.stop_strings) {
            if (stop.empty()) continue;
            const std::size_t pos = result.text.find(stop, emitted);
            if (pos != std::string::npos &&
                (stop_pos == std::string::npos || pos < stop_pos)) {
                stop_pos = pos;
            }
        }
        if (stop_pos != std::string::npos) {
            if (stop_pos > emitted &&
                !emit_text(std::string_view(result.text)
                               .substr(emitted, stop_pos - emitted))) {
                break;
            }
            result.text.resize(stop_pos);
            result.stop_reason = LlamaStopReason::eos;
            stopped_by_string = true;
            break;
        }

        const std::size_t safe =
            result.text.size() > holdback ? result.text.size() - holdback : 0;
        if (safe > emitted) {
            if (!emit_text(std::string_view(result.text)
                               .substr(emitted, safe - emitted))) {
                break;
            }
            emitted = safe;
        }

        if (generated >= options.max_tokens &&
            !(reasoning_budget_active &&
              bridge_reasoning_budget_forcing(&reasoning_budget))) {
            result.stop_reason = LlamaStopReason::max_tokens;
            break;
        }
        if (generated >= available) {
            result.stop_reason = LlamaStopReason::context_limit;
            break;
        }
        if (!decode_token(context_, next, position, decode_error)) {
            cached_tokens_.clear();
            result.error = decode_error;
            break;
        }
        decoded_tokens.push_back(static_cast<std::int32_t>(next));
        ++position;
    }

    if (!stopped_by_string && result.error.empty()) {
        const std::string special_tail = special_filter.flush();
        if (!special_tail.empty()) result.text += special_tail;
        // At a token-bound stop, do not leak a trailing partial stop marker
        // (for example "<|im" from "<|im_end|>"). The suffix is still held;
        // drop it from the final text and never emit it.
        std::size_t keep = result.text.size();
        for (const auto& stop : options.stop_strings) {
            for (std::size_t n = 1; n < stop.size() && n <= result.text.size();
                 ++n) {
                if (result.text.compare(result.text.size() - n, n, stop, 0,
                                        n) == 0) {
                    keep = std::min(keep, result.text.size() - n);
                }
            }
        }
        if (keep < emitted) keep = emitted;
        result.text.resize(keep);
        if (result.text.size() > emitted) {
            emit_text(std::string_view(result.text).substr(emitted));
        }
    }

    result.generated_token_count = generated;
    result.logprobs = std::move(token_logprobs);
    result.prompt_token_count =
        static_cast<std::uint32_t>(result.prompt_tokens.size());
    if (result.error.empty()) {
        result.ok = true;
        cached_tokens_ = std::move(decoded_tokens);
    } else {
        cached_tokens_.clear();
    }
    return result;
}

}  // namespace ol::adapters::cppworker
