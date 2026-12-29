#pragma once

#include "ol/adapters/cppworker/engine_config.hpp"

#include <atomic>
#include <cstdint>
#include <functional>
#include <memory>
#include <optional>
#include <string>
#include <string_view>
#include <vector>

namespace ol::adapters::cppworker {

enum class EngineServiceStatus {
    ok,
    unavailable,
    invalid_argument,
    not_found,
    conflict,
    failed,
};

struct EngineServiceHealth {
    bool available = false;
    bool loaded = false;
    // "unavailable", "unloaded", "loaded" or "unloading".
    std::string state = "unavailable";
    // llama.cpp version when the service is available; empty otherwise.
    std::string version;
    std::string loaded_model;
    // Internal reason used for 503 responses; not serialized by /health.
    std::string error;
};

struct EngineModelInfo {
    std::string name;
    std::string path;
    bool loaded = false;
    bool unloading = false;
    bool is_default = false;
    bool has_size = false;
    std::uint64_t size_bytes = 0;
    // Unix seconds of the last successful load; 0 when not loaded.
    std::uint64_t loaded_at_unix = 0;
};

struct EngineModelListResult {
    EngineServiceStatus status = EngineServiceStatus::failed;
    std::string error;
    std::vector<EngineModelInfo> models;
};

struct EngineAliasInfo {
    std::string name;
    std::string source;
    std::string source_path;
};

struct EngineLoadProgress {
    bool found = false;
    std::string name;
    std::string state;
    int progress_pct = 0;
    std::uint64_t loading_size_bytes = 0;
    std::string error;
    std::uint64_t started_at_unix = 0;
    std::uint64_t finished_at_unix = 0;
};

struct EngineModelMetadata {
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

struct EngineShowResult {
    EngineServiceStatus status = EngineServiceStatus::failed;
    std::string error;
    std::string name;
    bool loaded = false;
    bool unloading = false;
    bool is_default = false;
    bool has_size = false;
    std::uint64_t size_bytes = 0;
    bool has_metadata = false;
    EngineModelMetadata metadata;
};

struct EngineOperatorLoadOptions {
    std::optional<std::int32_t> n_cpu_moe;
    std::optional<std::uint64_t> moe_cache_mib;
    std::optional<double> moe_cache_cpu_share;
    std::optional<bool> mtp;
    std::optional<std::int32_t> mtp_max_draft;  // R1219: 1..16, mtp=true only
};

struct EngineSlotPlanClass {
    std::string name;
    std::uint32_t count = 0;
    std::uint32_t ctx = 0;
};

struct EngineSlotPlan {
    std::uint32_t version = 0;
    std::uint32_t total_ctx = 0;
    std::uint32_t reserve = 0;
    std::string policy;
    std::vector<EngineSlotPlanClass> classes;
};

struct EngineLoadOptions {
    std::optional<std::int32_t> n_gpu_layers;
    std::optional<std::uint32_t> n_ctx;
    std::optional<std::uint32_t> n_batch;
    std::optional<std::uint32_t> n_ubatch;
    std::optional<std::uint32_t> n_seq_max;
    std::optional<std::int32_t> n_threads;
    std::optional<std::int32_t> n_threads_batch;
    std::optional<bool> use_mmap;
    std::optional<bool> numa;
    std::optional<bool> enable_reasoning;
    std::optional<std::int32_t> flash_attn_type;
    std::optional<std::string> kv_cache_type;
    std::optional<std::vector<float>> tensor_split;
    std::optional<std::int32_t> split_mode;
    std::optional<EngineOperatorLoadOptions> operator_load;
    std::optional<EngineSlotPlan> slot_plan;
};

struct EngineTokenizeResult {
    EngineServiceStatus status = EngineServiceStatus::failed;
    std::string error;
    std::string model;
    std::uint32_t token_count = 0;
};

struct EngineEmbeddingResult {
    EngineServiceStatus status = EngineServiceStatus::failed;
    std::string error;
    std::string model;
    std::vector<std::vector<float>> embeddings;
    std::uint32_t prompt_token_count = 0;
};

struct EngineModelMetrics {
    std::string name;
    std::uint64_t requests = 0;
    std::uint64_t errors = 0;
    std::uint64_t cancelled = 0;
    std::uint64_t tokens = 0;
    std::uint64_t prompt_tokens_reused = 0;
    std::uint64_t total_duration_ms = 0;
    std::uint64_t last_used_at_unix = 0;
    std::vector<std::uint64_t> duration_samples_ms;
};

struct EngineMetricsSnapshot {
    std::uint64_t total_requests = 0;
    std::uint64_t total_errors = 0;
    std::uint64_t total_tokens = 0;
    std::uint64_t total_prompt_tokens_reused = 0;
    std::uint64_t total_cancelled = 0;
    std::uint64_t models_loaded_total = 0;
    std::uint64_t models_unloaded_total = 0;
    std::vector<EngineModelMetrics> models;
};

struct EngineMtpStats {
    bool active = false;
    std::uint64_t requests = 0;
    std::uint64_t drafted = 0;
    std::uint64_t accepted = 0;
    std::uint64_t generated = 0;
};

struct EngineOperationResult {
    EngineServiceStatus status = EngineServiceStatus::failed;
    std::string error;
    std::string name;
    bool already_loaded = false;
};

struct EngineToolCall {
    std::string id;
    std::string name;
    std::string arguments;
};

struct EngineChatMessage {
    std::string role;
    std::string content;
    std::vector<EngineToolCall> tool_calls;
    std::string tool_name;
    std::string tool_call_id;
};

struct EngineChatTool {
    std::string name;
    std::string description;
    std::string parameters;
};

enum class EngineResponseKind {
    generate,
    chat,
    openai_chat,
    openai_completions,
    embedding_ollama,
    embedding_legacy,
    embedding_openai,
};

struct EngineTokenLogprob {
    std::int32_t token = 0;
    std::string text;
    double logprob = 0.0;
    std::vector<std::pair<std::string, double>> top_logprobs;
};

struct EngineGenerateRequest {
    // Empty uses CppWorkerEngineConfig::default_model.
    std::string model;
    // Scheduler-assigned logical slot for multi-slot generation. Single-slot
    // callers leave the default 0.
    std::uint32_t slot_id = 0;
    std::string prompt;
    // Non-empty selects the chat prompt formatter instead of prompt. The
    // formatter runs on the serialized generation worker while the engine is
    // locked; messages are validated again there.
    std::vector<EngineChatMessage> chat_messages;
    // Non-empty selects the embedding surfaces instead of prompt/chat.
    std::vector<std::string> embedding_inputs;
    std::vector<EngineChatTool> tools;
    int tool_choice_mode = 0;  // 0 auto, 1 required, 2 none
    std::string tool_choice_name;
    bool parallel_tool_calls = false;
    std::optional<double> temperature;
    std::int32_t top_k = 0;
    std::optional<double> top_p;
    std::optional<std::uint32_t> seed;
    std::optional<std::uint32_t> max_tokens;
    EngineResponseKind response_kind = EngineResponseKind::generate;
    // Optional cancellation flag set by the active scheduler job.
    std::shared_ptr<std::atomic<bool>> cancelled;
    // When false, reasoning fields are hidden from the response. This is an
    // output policy; llama_chat_apply_template has no enable_thinking kwarg.
    bool include_reasoning = false;
    // Faithful R784/R1132 reasoning budget (nullopt = use env/default;
    // -1 = explicitly disabled, 0 = close immediately).
    std::optional<int> reasoning_budget;
    // Request identity for active-only /api/cancel by id/user (X-Request-Id and
    // X-User-Id headers, matching the Go tracker's inputs).
    std::string request_id;
    std::string user_id;
    std::string session_id;
    // OpenAI stream_options.include_usage; Go defaults to true when the option
    // is absent or null.
    bool include_usage = true;
    // Client-supplied stop strings (Ollama options.stop / OpenAI stop).
    std::vector<std::string> stop_strings;
    // JSON schema for OpenAI response_format; empty means no grammar.
    std::string response_schema;
    // Explicit GBNF grammar (Ollama surfaces); overrides template grammar.
    std::string grammar;
    // `/api/generate` system/raw controls; raw bypasses template and system.
    std::string generate_system;
    bool generate_raw = false;
    // OpenAI `/v1/completions` echo: include the raw prompt in the text.
    bool echo = false;
    // OpenAI legacy completions logprobs: number of top alternatives per token.
    int logprobs_top = 0;
    // Optional streaming callback for per-token logprob entries.
    std::function<void(const EngineTokenLogprob&)> logprob_callback;
    // Optional Ollama context continuation tokens from a previous generate
    // response. The prefix is evaluated before the newly tokenized prompt.
    std::vector<std::int32_t> context_tokens;
    // Optional explicit chat-template override (Ollama `template` field).
    std::string chat_template;
    // Optional token-id logit biases.
    std::vector<std::pair<std::int32_t, double>> logit_bias;
    // Optional sampling penalties.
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
    // Filled by generate() after the chat template is applied; streaming
    // response paths read it before feeding the reasoning parser.
    std::shared_ptr<std::atomic<bool>> prompt_opens_reasoning;
};

// Optional synchronous token sink for streaming generation. The view is valid
// only during the callback and is forwarded from LlamaEngine.
using EngineTokenCallback = std::function<void(std::string_view)>;

struct EngineGenerateResult {
    EngineServiceStatus status = EngineServiceStatus::failed;
    std::string error;
    std::string model;
    std::string text;
    std::string done_reason;
    bool prompt_opens_reasoning = false;
    bool parsed_chat = false;
    std::string reasoning;
    std::vector<EngineToolCall> tool_calls;
    std::uint32_t prompt_token_count = 0;
    std::uint32_t generated_token_count = 0;
    std::uint32_t prompt_tokens_reused = 0;
    std::vector<EngineTokenLogprob> logprobs;
    std::vector<std::int32_t> prompt_tokens;
    std::vector<std::int32_t> generated_tokens;
};

// Module-owned single-model engine service. At most one model is loaded.
// Engine operations are serialized with one operation mutex; a small state
// mutex lets /health and the read-only model surfaces observe loaded state
// without waiting for a long generation. Loads are explicit; there is no lazy
// load and no automatic model replacement. shutdown() unloads the current
// model. The adapter's GenerationScheduler runs generate() on one worker thread
// and rejects load/unload while generation work is outstanding; generate() is
// still the synchronous engine call and must not be invoked on the HTTP
// io_context thread.
class EngineService {
public:
    explicit EngineService(CppWorkerEngineConfig config);
    ~EngineService();

    EngineService(const EngineService&) = delete;
    EngineService& operator=(const EngineService&) = delete;
    EngineService(EngineService&&) = delete;
    EngineService& operator=(EngineService&&) = delete;

    EngineServiceHealth health() const;
    // Number of loaded generation contexts (slotPlan classes expand to one
    // context per slot; 1 for the ordinary single-context load).
    std::size_t slot_count() const;
    bool is_unloading() const;
    EngineModelListResult list_models() const;
    std::vector<EngineAliasInfo> aliases() const;
    // Rescan sidecar aliases and append newly discovered ones. Returns the
    // number of aliases added; existing entries and the loaded model are kept.
    std::size_t refresh_aliases();
    // Rescan models_dir for new single/split GGUF files and add them to the
    // live catalog without removing or reloading existing models.
    std::size_t refresh_models_from_dir();
    // R1118 local import: register/update one imported model file in the live
    // catalog without disturbing the loaded model. No disk scan is implied.
    bool add_model_file(const std::string& name, const std::string& path);
    bool forget_model_file(const std::string& name);
    // Removes one configured model and aliases pointing at it from the live
    // catalog. The caller has already checked that it is unloaded.
    bool remove_model(const std::string& name);
    // Removes one known alias from the in-memory catalog (the caller removes
    // the sidecar file first). Returns false when the alias is unknown.
    bool remove_alias(const std::string& name);
    EngineShowResult show(const std::string& requested_name) const;
    EngineOperationResult load(
        const std::string& requested_name,
        const std::string& requested_path,
        const EngineLoadOptions& options = {});
    // Effective options of the currently loaded model (all fields populated);
    // empty when no model is loaded.
    EngineLoadOptions loaded_load_options() const;
    EngineMtpStats mtp_stats() const;
    // Updates the RPC client configuration for future model loads (existing
    // loaded model is unchanged).
    void set_rpc_config(bool enabled, std::vector<std::string> servers);
    // Applies the same RPC build/proto gate used before model load.
    bool rpc_server_admitted(const std::string& endpoint,
                             std::string& reason) const;
    EngineOperationResult unload(const std::string& requested_name);
    // Requests cooperative cancellation of the currently running model load.
    // Returns false when no load is active.
    bool cancel_load();
    EngineLoadProgress load_progress() const;
    // Records a failed async load operation (for example validation or conflict
    // errors that happen before EngineService::load starts).
    void record_load_failure(const std::string& name,
                             const std::string& error);
    EngineTokenizeResult tokenize(const std::string& requested_model,
                                  const std::string& text);
    EngineEmbeddingResult embed(const std::string& requested_model,
                                const std::vector<std::string>& inputs);
    EngineMetricsSnapshot metrics_snapshot() const;
    // Nonblocking preflight used by the async route before enqueueing. It
    // mirrors generate()'s availability/prompt/model/max-token/loaded-state
    // checks but does not take the operation mutex or run the engine.
    EngineGenerateResult validate_generate(
        const EngineGenerateRequest& request) const;
    EngineGenerateResult generate(const EngineGenerateRequest& request);
    EngineGenerateResult generate(const EngineGenerateRequest& request,
                                  const EngineTokenCallback& on_token);
    EngineGenerateResult last_generate_result() const;
    void shutdown() noexcept;

private:
    EngineGenerateResult generate_impl(
        const EngineGenerateRequest& request,
        const EngineTokenCallback& on_token);
    struct Impl;
    std::unique_ptr<Impl> impl_;
};

}  // namespace ol::adapters::cppworker
