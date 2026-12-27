#include "ol/adapters/sdworker/sdworker_adapter.hpp"

#include <nlohmann/json.hpp>

#include <algorithm>
#include <cctype>
#include <string_view>
#include <utility>

namespace ol::adapters::sdworker {

namespace {

using json = nlohmann::json;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
namespace http = boost::beast::http;

Response ok_json(const json& body) {
    Response response{http::status::ok, 11};
    response.set(http::field::content_type, "application/json");
    response.body() = body.dump();
    return response;
}

// Bounds applied by the Go image worker normalization layer
// (internal/sdbackend/normalize.go and service.BuildLimits). The capabilities
// descriptor keeps static queue/job/artifact zeros; live job counters are
// exposed by /health and the native job routes instead.
json limits_json() {
    return {
        {"min_width", 64},
        {"max_width", 4096},
        {"min_height", 64},
        {"max_height", 4096},
        {"size_multiple", 64},
        {"max_batch_count", 8},
        {"min_steps", 1},
        {"max_steps", 100},
        {"max_cfg_scale", 30.0},
        {"queue_size", 0},
        {"queue_in_flight", 0},
        {"queue_waiting", 0},
        {"completed_job_ttl_seconds", 0},
        {"generation_timeout_seconds", 0},
        {"seed_always_positive", true},
        {"supports_response_format_url", false},
        {"cancel_queued_only", true},
    };
}

void merge_engine_limits(json& limits, const SdEngineLimits& engine_limits) {
    if (engine_limits.min_width > 0 || engine_limits.max_width > 0) {
        const int min_width = std::max(
            limits.at("min_width").get<int>(),
            engine_limits.min_width > 0 ? engine_limits.min_width : 0);
        const int max_width =
            engine_limits.max_width > 0
                ? std::min(limits.at("max_width").get<int>(),
                           engine_limits.max_width)
                : limits.at("max_width").get<int>();
        if (min_width <= max_width) {
            limits["min_width"] = min_width;
            limits["max_width"] = max_width;
        }
    }
    if (engine_limits.min_height > 0 || engine_limits.max_height > 0) {
        const int min_height = std::max(
            limits.at("min_height").get<int>(),
            engine_limits.min_height > 0 ? engine_limits.min_height : 0);
        const int max_height =
            engine_limits.max_height > 0
                ? std::min(limits.at("max_height").get<int>(),
                           engine_limits.max_height)
                : limits.at("max_height").get<int>();
        if (min_height <= max_height) {
            limits["min_height"] = min_height;
            limits["max_height"] = max_height;
        }
    }
    if (engine_limits.max_batch_count > 0) {
        const int max_batch = std::min(limits.at("max_batch_count").get<int>(),
                                       engine_limits.max_batch_count);
        if (max_batch >= 1) {
            limits["max_batch_count"] = max_batch;
        }
    }
    // queue_size/queue_in_flight/queue_waiting and max_queue_size are not
    // merged here: native queue counters stay on the JobStore/health side.
}

struct EngineView {
    std::string state;
    bool model_loaded = false;
    std::string model;
    std::string engine_error;
    std::uint64_t pid = 0;
    bool has_capabilities = false;
    SdEngineCapabilities capabilities;
};

EngineView make_engine_view(const SdWorkerConfig& config,
                            const SdWorkerState& worker_state,
                            const SdEngineProbeSnapshot& probe_snapshot,
                            const SdEngineProcessSnapshot& process_snapshot) {
    EngineView view;
    view.state = worker_state.state;
    view.model_loaded = worker_state.model_loaded;
    view.model = worker_state.model;
    view.engine_error = worker_state.engine_error;
    if (worker_state.sd_server_pid > 0) {
        view.pid = static_cast<std::uint64_t>(worker_state.sd_server_pid);
    }

    if (config.engine_probe.enabled) {
        view.state = probe_snapshot.state;
        view.model_loaded = probe_snapshot.model_loaded;
        view.model = probe_snapshot.model;
        view.engine_error = probe_snapshot.engine_error;
        view.has_capabilities = probe_snapshot.has_capabilities;
        view.capabilities = probe_snapshot.capabilities;
    }

    if (config.engine_process.enabled) {
        if (!process_snapshot.running) {
            // A configured managed engine that is not actually running is an
            // error even if a previous probe snapshot still looked healthy.
            view.state = kStateError;
            view.model_loaded = false;
            view.model.clear();
            view.engine_error = process_snapshot.engine_error.empty()
                                    ? "engine process is not running"
                                    : process_snapshot.engine_error;
            view.pid = 0;
            view.has_capabilities = false;
            view.capabilities = SdEngineCapabilities{};
        } else {
            view.pid = process_snapshot.pid;
        }
    }
    return view;
}

std::string trim_copy(std::string_view text) {
    std::size_t begin = 0;
    while (begin < text.size() &&
           std::isspace(static_cast<unsigned char>(text[begin])) != 0) {
        ++begin;
    }
    std::size_t end = text.size();
    while (end > begin &&
           std::isspace(static_cast<unsigned char>(text[end - 1])) != 0) {
        --end;
    }
    return std::string{text.substr(begin, end - begin)};
}

std::unique_ptr<ol::worker_runtime::RegistrationSession>
make_registration_session(const SdWorkerConfig& config) {
    const SdRegistrationConfig& reg = config.registration;
    const std::string base_url = trim_copy(reg.balancer_url);
    const std::string backend_id = trim_copy(reg.backend_id);
    const std::string advertise_host = trim_copy(reg.advertise_host);
    if (!reg.enabled || base_url.empty() || backend_id.empty() ||
        advertise_host.empty() || reg.advertise_port == 0) {
        return nullptr;
    }

    ol::worker_runtime::RegistrationSessionConfig session;
    session.endpoint.base_url = base_url;
    session.endpoint.api_token = reg.api_token;
    session.endpoint.timeout = reg.timeout;

    session.registration.id = backend_id;
    session.registration.name = backend_id;
    session.registration.host = advertise_host;
    session.registration.port = reg.advertise_port;
    session.registration.port_field = "imagePort";
    session.registration.backend_type = "image_cpp";
    // The Go sdworker payload has no apiStyle field; the balancer derives the
    // effective style from backendType=image_cpp.
    session.registration.api_style.clear();
    session.registration.labels = reg.labels;

    json extra = reg.extra.is_object() ? reg.extra : json::object();
    std::string gpu_mode = trim_copy(reg.gpu_mode);
    if (gpu_mode.empty()) {
        gpu_mode = "auto";
    }
    extra["gpuMode"] = gpu_mode;
    extra["weight"] = reg.weight;

    int max_concurrent = reg.max_concurrent_requests;
    if (max_concurrent <= 0) {
        max_concurrent = static_cast<int>(
            config.jobs.max_active_jobs > 0 ? config.jobs.max_active_jobs : 32);
    }
    if (max_concurrent < 1) {
        max_concurrent = 1;
    }
    extra["maxConcurrentRequests"] = max_concurrent;
    extra["maxModels"] = reg.max_models;

    const std::string version = trim_copy(reg.worker_version).empty()
                                    ? trim_copy(config.version)
                                    : trim_copy(reg.worker_version);
    if (!version.empty()) {
        extra["workerVersion"] = version;
    }
    if (!trim_copy(reg.worker_commit).empty()) {
        extra["workerCommit"] = trim_copy(reg.worker_commit);
    }
    if (!trim_copy(reg.worker_build_date).empty()) {
        extra["workerBuildDate"] = trim_copy(reg.worker_build_date);
    }
    if (!trim_copy(reg.worker_rpc_proto).empty()) {
        extra["workerRpcProto"] = trim_copy(reg.worker_rpc_proto);
    }
    if (!trim_copy(reg.worker_identity_source).empty()) {
        extra["workerIdentitySource"] = trim_copy(reg.worker_identity_source);
    }
    session.registration.extra = std::move(extra);

    session.schedule.retry_interval = reg.retry_interval;
    session.schedule.heartbeat_interval = reg.heartbeat_interval;
    session.schedule.max_attempts = reg.max_attempts;

    // Go sdworker policy: a 409 is an operator-owned ID conflict, not success;
    // a registered worker removes its own backend on shutdown.
    session.treat_conflict_as_done = false;
    session.unregister_on_stop = true;
    return std::make_unique<ol::worker_runtime::RegistrationSession>(
        std::move(session));
}

} // namespace

SdWorkerAdapter::SdWorkerAdapter(SdWorkerConfig config, SdWorkerState state)
    : config_(std::move(config)),
      process_(config_.engine_process),
      jobs_(config_.jobs),
      probe_(config_.jobs.engine, config_.engine_probe),
      state_(std::move(state)),
      started_at_(std::chrono::steady_clock::now()) {
    registration_ = make_registration_session(config_);
}

std::string SdWorkerAdapter::name() const {
    return "sdworker";
}

void SdWorkerAdapter::register_routes(ol::worker_runtime::Router& router,
                                      const ol::worker_runtime::ApiAuth& auth) {
    // The Go sdworker has no inbound token middleware: /health,
    // /api/image/capabilities and the native job routes are public. Its
    // X-API-Token is used only when registering with the balancer.
    (void)auth;
    router.get("/health", [this](const Request& request) {
        return handle_health(request);
    });
    router.get("/api/image/capabilities", [this](const Request& request) {
        return handle_capabilities(request);
    });
    jobs_.register_routes(router, auth);
}

void SdWorkerAdapter::start() {
    process_.start();
    jobs_.start();
    probe_.start();
    if (registration_) {
        registration_->start();
    }
}

void SdWorkerAdapter::stop() noexcept {
    if (registration_) {
        registration_->stop();
    }
    probe_.stop();
    jobs_.stop();
    process_.stop();
}

const SdWorkerConfig& SdWorkerAdapter::config() const noexcept {
    return config_;
}

SdWorkerState SdWorkerAdapter::snapshot() const {
    std::lock_guard<std::mutex> lock(state_mutex_);
    return state_;
}

Response SdWorkerAdapter::handle_health(const Request&) {
    const SdWorkerState worker_state = snapshot();
    const auto uptime = std::chrono::duration_cast<std::chrono::seconds>(
        std::chrono::steady_clock::now() - started_at_);
    const auto job_stats = jobs_.stats();
    const SdEngineProbeSnapshot probe_snapshot = probe_.snapshot();
    const SdEngineProcessSnapshot process_snapshot = process_.snapshot();
    const EngineView engine_view = make_engine_view(
        config_, worker_state, probe_snapshot, process_snapshot);

    json body{
        {"status", "ok"},
        {"version", config_.version},
        {"uptime_seconds", uptime.count()},
        {"state", engine_view.state},
        {"model_loaded", engine_view.model_loaded},
        {"model", engine_view.model},
        {"sd_server_pid", static_cast<std::int64_t>(engine_view.pid)},
        // JobStore-backed counters.
        {"queue_in_flight", static_cast<std::int64_t>(job_stats.running)},
        {"queue_size", static_cast<std::int64_t>(job_stats.queued)},
        {"models_known", worker_state.models_known},
    };
    if (!engine_view.engine_error.empty()) {
        body["engine_error"] = engine_view.engine_error;
    }
    return ok_json(body);
}

Response SdWorkerAdapter::handle_capabilities(const Request&) {
    const SdWorkerState worker_state = snapshot();
    const SdEngineProbeSnapshot probe_snapshot = probe_.snapshot();
    const SdEngineProcessSnapshot process_snapshot = process_.snapshot();
    const EngineView engine_view = make_engine_view(
        config_, worker_state, probe_snapshot, process_snapshot);

    json limits = limits_json();
    const auto job_stats = jobs_.stats();
    limits["queue_in_flight"] = static_cast<std::int64_t>(job_stats.running);
    limits["queue_waiting"] = static_cast<std::int64_t>(job_stats.queued);
    if (engine_view.has_capabilities) {
        merge_engine_limits(limits, engine_view.capabilities.limits);
    }

    const bool ready =
        engine_view.state == kStateLoaded && engine_view.model_loaded;
    json body{
        {"ready", ready},
        {"state", engine_view.state},
        {"models", json::array()},
        {"limits", std::move(limits)},
        {"pinned_sd_server_revision", config_.pinned_sd_server_revision},
    };
    if (!engine_view.model.empty()) {
        body["model"] = engine_view.model;
    }
    if (engine_view.pid != 0) {
        body["pid"] = static_cast<std::int64_t>(engine_view.pid);
    }
    if (engine_view.has_capabilities) {
        body["engine"] = engine_view.capabilities.raw;
    }
    if (!engine_view.engine_error.empty()) {
        body["engine_error"] = engine_view.engine_error;
    }
    // "warnings" is omitted while there is no model registry.
    // "vram" is omitted: no GPU probe is performed.
    return ok_json(body);
}

} // namespace ol::adapters::sdworker
