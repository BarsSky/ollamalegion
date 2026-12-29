#pragma once

#include "ol/adapters/cppworker/engine_config.hpp"
#include "ol/worker_runtime/api_auth.hpp"
#include "ol/worker_runtime/registration_session.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <atomic>
#include <chrono>
#include <cstddef>
#include <functional>
#include <thread>
#include <cstdint>
#include <map>
#include <memory>
#include <deque>
#include <mutex>
#include <optional>
#include <string>
#include <vector>

namespace ol::adapters::cppworker {

class EngineService;
class GenerationScheduler;
class HfDownloadManager;
class RpcServerChild;
struct EngineGenerateRequest;
struct EngineGenerateResult;
struct EngineLoadOptions;

inline constexpr char kAdapterName[] = "cppworker";

// Go handleHealth reports this while no backend exists; it is also the
// fallback when a composition root leaves CppWorkerState::bridge_version empty.
inline constexpr char kInitializingVersion[] = "initializing";

// Build-level identity mirroring pkg/version.About (R486). Fields are mapped
// to the /api/version keys exactly as About.Fields() does; values that are
// empty, whitespace-only or the literal "unknown" are omitted instead of being
// reported as facts. No host, GPU, model or other machine-specific values
// belong here.
struct CppWorkerBuildIdentity {
    std::string service;       // build_service
    std::string version;       // build_version (distribution version)
    std::string image_tag;     // build_image_tag
    std::string commit;        // build_commit
    std::string commit_full;   // build_commit_full
    std::string commit_date;   // build_commit_date
    std::string build_date;    // build_date
    std::string author;        // build_author
    std::string llama_commit;  // llama_commit
    std::string llama_date;    // llama_date
    std::string rpc_proto;     // rpc_proto
    std::string identity_digest;  // build_identity_digest (R1234)
};

// R1234: load the Go `/app/identity.json` manifest and compute its SHA-256
// digest over the raw file bytes. Returns false with a stable error for a
// missing/invalid file; the composition root decides whether that is fatal.
bool load_build_identity_file(const std::string& path,
                              CppWorkerBuildIdentity& identity,
                              std::string* error = nullptr);

// Outbound balancer self-registration, mirroring
// cmd/cppworker/balancer_register.go. Disabled by default and has no host or
// backend-id defaults: a session starts only when enabled is true and
// balancer_url, backend_id, advertise_host and advertise_port are all set.
// Both token fields are outbound-only and are never serialized into worker
// HTTP responses. There are no host/GPU/model-derived payload defaults: the
// composition root supplies capacity and identity explicitly.
struct CppWorkerRegistrationConfig {
    bool enabled = false;
    std::string balancer_url;
    // Balancer admin token sent as X-API-Token on POST, optional GET
    // heartbeat and DELETE.
    std::string api_token;
    // Go cppworker's HTTP client timeout is 10 s.
    std::chrono::milliseconds timeout{10000};
    std::string backend_id;
    std::string advertise_host;
    // Explicit cppWorkerPort advertised to the balancer. The WorkerRuntime
    // listener may still bind port 0; the ephemeral listener port is never
    // advertised. Zero disables registration.
    std::uint16_t advertise_port = 0;
    // Go cppworker defaults for the registration payload.
    std::string gpu_mode = "auto";
    int weight = 100;
    // Go reports effectiveNParallel(); with no batched scheduler configured it
    // falls back to 1. Stage 2a's single worker also has one active generation.
    // This remains a protocol default, not derived from the host, GPU or model;
    // a later multi-slot scheduler supplies the real capacity.
    int max_concurrent_requests = 1;
    int max_models = 4;
    std::vector<std::string> labels{"cppworker", "auto-registered"};
    // llama.cpp build identity (Go llamaBuildInfoR101). Falls back to
    // CppWorkerConfig::build_identity.llama_commit when empty.
    std::string build_info;
    // Release identity from pkg/version.About (Go version.Get()). Each field
    // falls back to the matching CppWorkerConfig::build_identity value when
    // empty. Empty/"unknown" values are omitted from the payload.
    std::string worker_version;
    std::string worker_commit;
    std::string worker_build_date;
    std::string worker_rpc_proto;
    // R1234: registration workerIdentityDigest; falls back to
    // build_identity.identity_digest when empty.
    std::string worker_identity_digest;
    // Worker API token advertised as cppWorkerApiToken for balancer admin
    // calls (Go apiTokenForCppWorker := resolveAPIToken()). Falls back to
    // CppWorkerConfig::api_token when empty. This is not the outbound balancer
    // credential; that is api_token above.
    std::string cppworker_api_token;
    // Go cppworker retries every 30 s without an attempt cap (0 = unlimited).
    std::chrono::milliseconds retry_interval{30000};
    std::size_t max_attempts = 0;
    // Go's heartbeat is a local /health sanity probe, not a balancer GET. The
    // common RegistrationSession heartbeat is GET /api/v1/backends/{id}, so it
    // stays disabled by default and is opt-in.
    std::chrono::milliseconds heartbeat_interval{0};
};

// Adapter input supplied by the composition root: build identity, inbound auth
// token, optional outbound registration and optional engine/model config.
// Registration carries the explicit advertise host/port; engine config carries
// the explicit model catalog/paths. Nothing is derived from the local machine,
// GPU or model.
struct CppWorkerConfig {
    // Mirrors pkg/version.About. Empty by default: this increment has no
    // build stamp/identity loader and does not invent one. A composition root
    // fills the real values from its build metadata.
    CppWorkerBuildIdentity build_identity;

    // Inbound API token for authMiddleware-equivalent routes and the worker API
    // token that Go advertises to the balancer as cppWorkerApiToken. The public
    // health/version/model-list/show/generate routes stay public; POST
    // /api/models/load and POST /api/models/unload are wrapped with
    // make_api_auth(). This token is also the fallback for
    // CppWorkerRegistrationConfig::cppworker_api_token. It is never copied into
    // adapter state, logged or emitted in any worker HTTP response
    // (registration sends it outbound only). Empty means the common runtime's
    // dev mode, matching Go's absent-token behaviour.
    std::string api_token;

    // Optional outbound balancer self-registration.
    CppWorkerRegistrationConfig registration;

    // Optional .env file for POST /api/v1/cppworker/config/reload (runtime
    // CPPWORKER_* gates). Empty means the endpoint reports 404.
    std::string env_file;

    // Optional direct llama.cpp engine/model service. Disabled by default and
    // empty by default. When disabled, or when this module was built without
    // OL_CPPWORKER_ENABLE_LLAMA, the engine routes return service-unavailable
    // (503) rather than inventing success.
    CppWorkerEngineConfig engine;
};

// Runtime state used as the /api/version bridge version and as the /health
// version fallback when no engine is available. When a real engine is enabled
// and available, /health reports that engine's version instead.
struct CppWorkerState {
    // Equivalent of Go's backend.Version() (the C bridge's bridge.Version()).
    // Go's handleHealth uses "initializing" while backend == nil; this default
    // preserves that contract until a backend exists.
    std::string bridge_version = kInitializingVersion;
};

// Common ApiAuth policy for cppworker's authMiddleware-equivalent routes:
// Authorization: Bearer first, X-API-Token fallback, per-route enforcement
// (not before routing), compact generic 401 body. The Go worker wraps only
// protected handlers, so unknown paths and public routes are not gated; keep
// before_routing=false to match. An empty token is the common runtime's dev
// mode/pass-through, like authMiddleware when no API_TOKEN env is configured.
inline ol::worker_runtime::ApiAuth make_api_auth(const CppWorkerConfig& config) {
    return ol::worker_runtime::ApiAuth(
        config.api_token,
        ol::worker_runtime::ApiAuthOrder::bearer_first,
        false,
        ol::worker_runtime::UnauthorizedFormat::generic);
}

// Native cppworker adapter: public health aliases, the public version/identity
// route, opt-in outbound balancer self-registration, and the Stage 1b minimal
// model/engine surfaces. The engine service is owned by the adapter; model
// load/unload is explicit and at most one model is loaded. Stage 2a adds a
// single-worker bounded generation queue and Stage 2b adds NDJSON streaming on
// that same worker: when the engine is available, POST /api/generate returns
// AsyncResponse for stream=false or StreamResponse for stream=true. There is
// no multi-slot scheduler, RPC, OpenAI/Ollama chat or full Go parity.
class CppWorkerAdapter final : public ol::worker_runtime::WorkerAdapter {
public:
    explicit CppWorkerAdapter(CppWorkerConfig config = {},
                              CppWorkerState state = {});
    ~CppWorkerAdapter() override;

    std::string name() const override;

    // Registers:
    //   GET  /health, /api/health, /api/v1/cppworker/health, /api/version
    //   GET  /api/tags, GET/POST /api/show, GET /api/models, GET /api/ps,
    //   GET /api/info, GET /v1/models, POST /api/generate, POST /api/chat
    //   POST /api/models/load, POST /api/models/unload (auth.wrap)
    // POST /api/generate is a dispatch route: stream=false uses AsyncResponse,
    // stream=true uses StreamResponse/NDJSON on the same worker. When the engine
    // is unavailable there is no worker/queue and the route returns an explicit
    // 503 Response. Like Go cppworker, only the load/unload admin handlers use
    // authMiddleware; the public list/show/generate routes are not wrapped.
    // With OL_CPPWORKER_ENABLE_LLAMA=OFF (or engine disabled) the engine routes
    // return 503.
    void register_routes(ol::worker_runtime::Router& router,
                         const ol::worker_runtime::ApiAuth& auth) override;

    // Starts/stops the optional balancer registration session. stop() drains
    // the generation worker (cancels queued jobs, waits for the active one),
    // then unloads any engine model through the owned service. Registration
    // never alters route auth policy.
    void start() override;
    void stop() noexcept override;

    const CppWorkerConfig& config() const noexcept;
    CppWorkerState snapshot() const;

private:
    ol::worker_runtime::Response handle_health(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_version(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_tags(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_show(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_create_alias(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_load_progress(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_rpc_peers(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_rpc_server_log(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_rpc_devices(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_hf_search(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_hf_files(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_hf_download(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_hf_progress(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_hf_downloads(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_hf_cancel(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_hf_cleanup(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_crash_evidence(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_reset_reload_counter(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_pull(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_unsupported_pull(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_unsupported_push(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_capacity_plan(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_link_bench(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_last_prompt(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_debug_bundle(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_export_manifest(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_import_model(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::StreamResponse handle_export_model(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_export_head(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_delete_model(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_copy_model(
        const ol::worker_runtime::Request& request);
    void ensure_profiles();
    bool apply_profile_defaults(const std::string& name,
                                EngineLoadOptions& options,
                                int& status_code,
                                std::string& error);
    bool check_mtp_draft_reserve(const std::string& name,
                                 const std::string& path,
                                 const EngineLoadOptions& options,
                                 std::string& error) const;
    bool consume_capacity_plan(const std::string& plan_id,
                               const std::string& model,
                               int& status_code,
                               std::string& error);
    ol::worker_runtime::StreamResponse handle_load_progress_stream(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_models(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_model(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_model_effective(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_v1_models(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_ps(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_info(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_gpu_info(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_models_files(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::DispatchResult handle_embeddings_request(
        const ol::worker_runtime::Request& request, int surface);
    ol::worker_runtime::Response make_embeddings_response(
        const EngineGenerateRequest& request);
    ol::worker_runtime::Response handle_infer_active(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_infer_users(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_infer_metrics(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_rpc_link_probe(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_operator_load_advice(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_runtime_config(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_runtime_config_update(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_runtime_config_reload(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_flags(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_runtime_config_loaded(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_prometheus_metrics(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_active_queries(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_load_model(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_unload_model(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_load_with_params(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_reload_model(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_tokenize(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_cancel(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::DispatchResult handle_generate_dispatch(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::DispatchResult handle_chat_dispatch(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::DispatchResult handle_openai_chat_dispatch(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::DispatchResult handle_openai_completions_dispatch(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response make_generate_response(
        const EngineGenerateRequest& request);
    ol::worker_runtime::Response make_chat_response(
        const EngineGenerateRequest& request);
    ol::worker_runtime::Response make_openai_chat_response(
        const EngineGenerateRequest& request);
    ol::worker_runtime::Response make_openai_completions_response(
        const EngineGenerateRequest& request);
    bool ensure_model_loaded_for_generation(std::string& model, int& http_status,
                                            std::string& error);
    void sync_generation_slots();
    void record_last_prompt(const EngineGenerateRequest& request,
                            const EngineGenerateResult& result,
                            const char* endpoint);
    void record_debug_log(const std::string& line) const;
    std::string debug_log_text() const;
    ol::worker_runtime::AsyncResponse make_async_model_operation(
        ol::worker_runtime::Request request,
        std::function<ol::worker_runtime::Response(
            const ol::worker_runtime::Request&)> operation);
    std::string reported_version() const;

    CppWorkerConfig config_;
    CppWorkerState state_;
    mutable std::mutex state_mutex_;
    std::chrono::steady_clock::time_point started_at_;
    std::unique_ptr<ol::worker_runtime::RegistrationSession> registration_;
    std::unique_ptr<EngineService> engine_service_;
    std::shared_ptr<GenerationScheduler> generation_scheduler_;
    std::unique_ptr<HfDownloadManager> hf_downloads_;
    std::unique_ptr<RpcServerChild> rpc_server_;
    nlohmann::json rpc_server_status_json() const;
    struct ModelProfile {
        int context_length = 0;
        int batch_size = 0;
        int num_gpu_layers = 0;
        std::optional<bool> flash_attn;
        std::optional<bool> use_mmap;
        std::optional<bool> numa;
        std::optional<bool> enable_reasoning;
        std::string kv_cache_type;
        int parallel = 0;
        bool disabled = false;
        bool ignore_defaults = false;
        bool has_operator_load = false;
        std::optional<std::int32_t> operator_n_cpu_moe;
        std::optional<std::uint64_t> operator_moe_cache_mib;
        std::optional<double> operator_moe_cache_cpu_share;
        std::optional<bool> operator_mtp;
        std::optional<std::uint32_t> slot_plan_ctx;
        nlohmann::json slot_plan_json;
    };
    mutable std::mutex profiles_mutex_;
    mutable std::map<std::string, ModelProfile> profiles_;
    bool profiles_fetched_ = false;
    std::chrono::steady_clock::time_point profiles_fetched_at_;
    std::optional<ModelProfile> find_profile(const std::string& name) const;
    struct CapacityLease {
        std::string model;
        std::chrono::steady_clock::time_point expires;
    };
    std::mutex capacity_mutex_;
    std::map<std::string, CapacityLease> capacity_leases_;
    std::uint64_t capacity_plan_seq_ = 0;
    struct LastPrompt {
        bool present = false;
        std::string model;
        std::string endpoint;
        std::size_t prompt_chars = 0;
        std::uint32_t prompt_tokens = 0;
        std::uint32_t generated_tokens = 0;
        std::uint32_t prompt_tokens_reused = 0;
        std::uint32_t n_ctx_loaded = 0;
        std::string request_id;
        bool has_tools = false;
        std::string status;
        std::string error;
        std::string timestamp;
    };
    mutable std::mutex last_prompt_mutex_;
    LastPrompt last_prompt_;
    mutable std::mutex debug_log_mutex_;
    mutable std::deque<std::string> debug_log_;

    std::mutex load_threads_mutex_;
    std::vector<std::thread> load_threads_;
    std::atomic<bool> stopping_{false};
};

} // namespace ol::adapters::cppworker
