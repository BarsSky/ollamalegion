#pragma once

#include <atomic>
#include <cstdint>
#include <functional>
#include <memory>
#include <optional>
#include <string>
#include <string_view>
#include <vector>

struct llama_context;
struct llama_model;
struct llama_vocab;
struct bridge_mtp_handle;

namespace ol::adapters::cppworker {

struct LlamaModelLease;

// Maps to llama_load_mode in llama.h. Values are kept in sync by a
// static_assert in llama_engine.cpp.
enum class LlamaModelLoadMode : std::int32_t {
    auto_detect = -1,
    none = 0,
    mmap = 1,
    mlock = 2,
    mmap_mlock = 3,
    direct_io = 4,
};

struct LlamaEngineConfig {
    // Explicit local model path. Required; never populated by production code.
    std::string model_path;

    // Model parameters. n_gpu_layers == 0 keeps the model on CPU; negative
    // means all layers and a positive value offloads that many layers.
    std::int32_t n_gpu_layers = 0;
    LlamaModelLoadMode load_mode = LlamaModelLoadMode::auto_detect;
    // Per-load overrides: useMmap overrides load_mode; flash_attn_type is
    // -1 auto / 0 disabled / 1 enabled; kv_cache_type is an empty or ggml type
    // name such as f16/q8_0/q4_0.
    std::optional<bool> use_mmap;
    std::optional<bool> numa;
    std::optional<std::int32_t> flash_attn_type;
    std::string kv_cache_type;
    bool check_tensors = false;

    // Operator-only MoE policy (R1115): keep expert tensors of the first
    // n_cpu_moe blocks in CPU memory and optionally cache host experts on GPU.
    std::int32_t n_cpu_moe = 0;
    std::uint64_t moe_cache_size_bytes = 0;
    float moe_cache_cpu_share = 0.0f;
    std::uint32_t load_timeout_ms = 0;
    std::shared_ptr<std::atomic<bool>> load_cancel;
    std::shared_ptr<std::atomic<int>> load_progress_pct;
    std::vector<float> tensor_split;
    std::int32_t split_mode = -1;
    std::vector<std::string> rpc_servers;
    bool mtp_enabled = false;
    bool mtp_auto = true;
    std::int32_t mtp_max_draft = 3;

    // Context parameters. n_ctx == 0 uses the model's training context.
    // llama.cpp may round the effective context/batch values; metadata()
    // reports the actual values after context creation.
    // n_threads / n_threads_batch == 0 leaves the llama.cpp defaults in place.
    std::uint32_t n_ctx = 512;
    std::uint32_t n_batch = 2048;
    std::uint32_t n_ubatch = 512;
    std::uint32_t n_seq_max = 1;
    std::int32_t n_threads = 0;
    std::int32_t n_threads_batch = 0;
};

// Version string reported by the linked llama.cpp library.
std::string llama_engine_version();

// Converts a JSON schema string into a GBNF grammar for structured output.
bool llama_json_schema_grammar(const std::string& schema,
                               std::string& grammar);

struct LlamaEngineMetadata {
    std::uint32_t n_vocab = 0;
    std::uint32_t n_ctx_train = 0;
    std::uint32_t n_embd = 0;
    std::uint32_t n_layer = 0;
    std::uint32_t n_ctx = 0;
    std::uint32_t n_batch = 0;
    std::uint32_t n_ubatch = 0;
    std::uint32_t n_seq_max = 0;
    std::string architecture;
    std::string model_description;
};

struct LlamaChatToolCall {
    std::string id;
    std::string name;
    std::string arguments;
};

struct LlamaChatMessage {
    std::string role;
    std::string content;
    std::vector<LlamaChatToolCall> tool_calls;
    std::string tool_name;
    std::string tool_call_id;
};

struct LlamaChatTool {
    std::string name;
    std::string description;
    std::string parameters;
};

struct LlamaChatPromptResult {
    bool ok = false;
    bool used_template = false;
    std::string prompt;
    std::vector<std::string> stop_strings;
    // Optional GBNF grammar requested through response_format.
    std::string grammar;
    std::string error;
};

struct LlamaChatParseResult {
    bool ok = false;
    std::string content;
    std::string reasoning;
    std::vector<LlamaChatToolCall> tool_calls;
    std::string error;
};

struct LlamaMtpStats {
    bool active = false;
    std::uint64_t requests = 0;
    std::uint64_t drafted = 0;
    std::uint64_t accepted = 0;
    std::uint64_t generated = 0;
};

struct LlamaTokenLogprob {
    std::int32_t token = 0;
    std::string text;
    double logprob = 0.0;
    std::vector<std::pair<std::string, double>> top_logprobs;
};

struct LlamaTokenizeOptions {
    bool add_special = true;
    bool parse_special = false;
};

enum class LlamaStopReason {
    none,
    eos,
    max_tokens,
    context_limit,
    cancelled,
};

struct LlamaGenerationOptions {
    // Number of generated tokens requested, excluding the prompt tokens.
    std::uint32_t max_tokens = 16;
    bool add_special = true;
    bool parse_special = false;
    // Optional number of top logprobs to record per generated token.
    int logprobs_top = 0;
    // Optional callback invoked for each generated token's logprob entry.
    std::function<void(const LlamaTokenLogprob&)> logprob_callback;
    // Optional prefix token ids (Ollama context continuation) evaluated before
    // the newly tokenized prompt.
    std::vector<std::int32_t> prompt_prefix_tokens;
    // Optional cooperative cancellation probe; checked before each generated
    // token. The worker owns the flag and may flip it from another thread.
    std::function<bool()> should_cancel;
    // Template/message delimiters that end generation. An exact single-token
    // match is dropped without being emitted or counted.
    std::vector<std::string> stop_strings;
    // Optional sampling chain. With no positive temperature the engine keeps
    // deterministic greedy selection. top_k applies inside the chain; top_p is
    // a nucleus cutoff; seed is used by the dist sampler (LLAMA_DEFAULT_SEED
    // means random when omitted).
    std::optional<double> temperature;
    std::int32_t top_k = 0;
    std::optional<double> top_p;
    std::optional<std::uint32_t> seed;
    // Optional GBNF grammar for structured output.
    std::string grammar;
    // Optional token-id logit biases (token, bias).
    std::vector<std::pair<std::int32_t, double>> logit_bias;
    // Optional llama.cpp penalty sampler values.
    std::optional<double> repeat_penalty;
    std::optional<double> frequency_penalty;
    std::optional<double> presence_penalty;
    std::optional<std::int32_t> repeat_last_n;
    std::optional<double> min_p;
    std::optional<double> typical_p;
    std::optional<std::int32_t> mirostat;
    std::optional<double> mirostat_tau;
    std::optional<double> mirostat_eta;
    std::optional<std::int32_t> min_keep;
    std::optional<double> top_n_sigma;
    std::optional<double> xtc_probability;
    std::optional<double> xtc_threshold;
    std::optional<double> dry_multiplier;
    std::optional<double> dry_base;
    std::optional<std::int32_t> dry_allowed_length;
    std::optional<std::int32_t> dry_penalty_last_n;
    std::optional<std::vector<std::string>> dry_sequence_breakers;
    // R784: reasoning token budget (-1 = disabled, 0 = close immediately).
    int reasoning_budget = -1;
};

// Synchronous callback for each generated non-EOG text piece. The view is
// valid only for the duration of the call; callers that retain the text must
// copy it. The complete generated text is still accumulated in
// LlamaGenerationResult::text.
using LlamaTokenCallback = std::function<void(std::string_view)>;

struct LlamaEmbeddingResult {
    bool ok = false;
    std::string error;
    std::vector<float> embedding;
    std::uint32_t token_count = 0;
};

struct LlamaBatchedSequence {
    std::int32_t seq_id = 0;
    std::vector<std::int32_t> tokens;
    std::int32_t start_pos = 0;
};

struct LlamaBatchedDecodeResult {
    bool ok = false;
    std::string error;
    // One row per input sequence, containing the last token's logits.
    std::vector<std::vector<float>> logits;
};

struct LlamaBatchedGenerationRequest {
    std::vector<std::int32_t> tokens;
    std::uint32_t max_tokens = 1;
};

struct LlamaBatchedGenerationResult {
    bool ok = false;
    std::string error;
    // Generated tokens per request (greedy argmax, EOG stops that sequence).
    std::vector<std::vector<std::int32_t>> tokens;
};

struct LlamaGenerationResult {
    bool ok = false;
    std::string error;
    std::string text;
    std::vector<std::int32_t> prompt_tokens;
    std::vector<std::int32_t> generated_tokens;
    LlamaStopReason stop_reason = LlamaStopReason::none;
    std::uint32_t prompt_token_count = 0;
    std::uint32_t generated_token_count = 0;
    // Number of prompt tokens reused from the previous generation's KV state.
    std::uint32_t prompt_tokens_reused = 0;
    std::vector<LlamaTokenLogprob> logprobs;
};

// Single-owner RAII wrapper around one llama.cpp model and context.
//
// Thread safety: an instance is not thread-safe. load(), unload(), tokenize()
// and generate() access or mutate engine-owned llama.cpp state and must be
// serialized by the caller; they must not run concurrently or reentrantly.
// config(), is_loaded() and metadata() are read-only accessors but must not
// race with load()/unload() either. A future scheduler is expected to own one
// engine per serialized worker thread; this class adds no locking.
class LlamaEngine {
public:
    explicit LlamaEngine(LlamaEngineConfig config);
    ~LlamaEngine();

    LlamaEngine(const LlamaEngine&) = delete;
    LlamaEngine& operator=(const LlamaEngine&) = delete;
    LlamaEngine(LlamaEngine&&) = delete;
    LlamaEngine& operator=(LlamaEngine&&) = delete;

    // Loads the model and creates the context. On failure the engine remains
    // unloaded, error is set, and load() may be retried with a new engine.
    bool load(std::string& error);

    // Frees the context and model. Safe to call when unloaded or after a
    // partially failed load.
    void unload() noexcept;

    bool is_loaded() const noexcept;

    const LlamaEngineConfig& config() const noexcept;

    // Snapshot of the loaded model/context facts. Returns zeroed fields when
    // the engine is not loaded.
    LlamaEngineMetadata metadata() const;
    LlamaMtpStats mtp_stats() const;

    // R1168/R1171 per-sequence MTP primitives. Available when the engine was
    // loaded with explicit MTP and n_seq_max > 1. The caller must decode the
    // target tokens with decode_batch/decode_batch_all first and keep batches
    // grouped by sequence id.
    bool mtp_batch_available() const noexcept;
    int mtp_seq_begin(int seq_id, const std::vector<std::int32_t>& prompt);
    int mtp_seq_process_batch(const std::vector<std::int32_t>& tokens,
                              const std::vector<std::int32_t>& seq_ids,
                              const std::vector<std::int32_t>& positions);
    int mtp_seq_draft(int seq_id, int pos0, std::int32_t id_last, int n_max,
                      std::vector<std::int32_t>& out_tokens);
    int mtp_seq_accept(int seq_id, int n_accepted);
    int mtp_seq_reset(int seq_id);
    int mtp_seq_checkpoint_save(int seq_id, std::int64_t n_tokens);
    int mtp_seq_checkpoint_restore_tgt(int seq_id);
    int mtp_seq_checkpoint_restore_draft(int seq_id);
    void mtp_seq_generated(int n_generated);

    // Formats chat messages using the model's embedded chat template when
    // llama.cpp supports it; otherwise uses the Go-compatible manual fallback.
    // The caller must hold engine serialization.
    // True when the loaded model embeds a non-empty chat template.
    bool has_chat_template() const;

    LlamaChatPromptResult format_chat(
        const std::vector<LlamaChatMessage>& messages,
        bool add_assistant = true, bool enable_thinking = true,
        const std::vector<LlamaChatTool>& tools = {},
        int tool_choice_mode = 0,
        const std::string& tool_choice_name = "",
        bool parallel_tool_calls = false,
        const std::string& json_schema = "",
        const std::string& chat_template = "") const;

    // Re-applies the model chat template (including tools) and parses the
    // generated assistant text into content/reasoning/tool_calls.
    LlamaChatParseResult parse_chat(
        const std::vector<LlamaChatMessage>& messages,
        std::string_view generated_text,
        bool enable_thinking = true,
        const std::vector<LlamaChatTool>& tools = {},
        int tool_choice_mode = 0,
        const std::string& tool_choice_name = "",
        bool parallel_tool_calls = false) const;

    // Tokenizes text into the model vocabulary. Returns false and sets error
    // on failure; tokens is cleared first.
    bool tokenize(std::string_view text,
                  std::vector<std::int32_t>& tokens,
                  std::string& error,
                  LlamaTokenizeOptions options = {}) const;

    // Tokenizes text with add_special/parse_special and returns its pooled
    // embedding (the same first n_embd vector as Go bridge_get_embeddings).
    LlamaEmbeddingResult embed(std::string_view text);

    // Tokenizes prompt, decodes it, and greedily samples at most max_tokens
    // tokens. Stops on end-of-generation, max_tokens, or context capacity.
    // The context KV cache is cleared at the start of each call, so repeated
    // calls with the same prompt and options are deterministic for a given
    // model/backend.
    LlamaGenerationResult generate(
        std::string_view prompt,
        const LlamaGenerationOptions& options = {});

    // Native batched decode primitive: one llama_process(DECODE) for all
    // sequences in the batch. This is the direct-engine equivalent of the
    // C bridge batched decode contract. Caller must serialize access and
    // clear/reuse seq ids explicitly via clear_sequence().
    LlamaBatchedDecodeResult decode_batch(
        const std::vector<LlamaBatchedSequence>& sequences);

    // Verify-oriented variant: returns one logits row per batch token in
    // sequence/token order (sum(n_tokens) rows), matching
    // bridge_batched_decode_all. Used by batched MTP verification.
    LlamaBatchedDecodeResult decode_batch_all(
        const std::vector<LlamaBatchedSequence>& sequences);

    // Removes the KV state for one sequence id. Returns false when the
    // engine is not loaded or seq_id is out of range.
    bool clear_sequence(std::int32_t seq_id);

    // Batched greedy generation primitive: prefills all sequences, then
    // decodes one token per active sequence per step via decode_batch().
    // Intended as the engine foundation for the future batched scheduler;
    // sampling options/reasoning/tools remain in EngineService.
    LlamaBatchedGenerationResult generate_batch(
        const std::vector<LlamaBatchedGenerationRequest>& requests);

    // Streaming variant: on_token is called synchronously for every generated
    // non-EOG piece while the complete result (including result.text and token
    // counts) is still assembled. If on_token throws, generation stops and the
    // failure is reported through result.error. Passing an empty callback is
    // equivalent to the non-stream overload.
    LlamaGenerationResult generate(
        std::string_view prompt,
        const LlamaGenerationOptions& options,
        const LlamaTokenCallback& on_token);

private:
    LlamaBatchedDecodeResult decode_batch_impl(
        const std::vector<LlamaBatchedSequence>& sequences,
        bool all_logits);

    LlamaEngineConfig config_;
    llama_model* model_ = nullptr;
    std::shared_ptr<LlamaModelLease> model_lease_;
    llama_context* context_ = nullptr;
    const llama_vocab* vocab_ = nullptr;
    bridge_mtp_handle* mtp_ = nullptr;
    LlamaEngineMetadata metadata_;
    // R1124/R1126: active template text and reserved special-token texts not
    // referenced by it (the template/stop-string policy is applied per request).
    std::string special_template_;
    std::vector<std::string> special_drop_tokens_;
    // Token ids currently resident in sequence 0 of the KV memory. Used to
    // reuse a common prompt prefix when the next request keeps it.
    std::vector<std::int32_t> cached_tokens_;
};

}  // namespace ol::adapters::cppworker
