#pragma once

#include "ol/adapters/sdworker/engine_process.hpp"
#include "ol/adapters/sdworker/engine_readiness_probe.hpp"
#include "ol/adapters/sdworker/image_job_service.hpp"
#include "ol/adapters/sdworker/sd_worker_state.hpp"
#include "ol/worker_runtime/registration_session.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <chrono>
#include <cstddef>
#include <cstdint>
#include <memory>
#include <mutex>
#include <string>
#include <vector>

namespace ol::adapters::sdworker {

// Outbound self-registration with the balancer. Disabled by default and has no
// host/id defaults: registration starts only when enabled is true and
// balancer_url, backend_id, advertise_host and advertise_port are all set.
// api_token is outbound-only (X-API-Token) and is never serialized into worker
// responses.
struct SdRegistrationConfig {
    bool enabled = false;
    std::string balancer_url;
    std::string api_token;
    std::chrono::milliseconds timeout{10000};
    std::string backend_id;
    std::string advertise_host;
    std::uint16_t advertise_port = 0;
    // Go sdworker labels are ["sdworker", "auto-registered", "image"].
    std::vector<std::string> labels{"sdworker", "auto-registered", "image"};
    // Extra metadata merged into the registration payload before the known
    // image fields below are applied.
    nlohmann::json extra = nlohmann::json::object();
    std::string gpu_mode = "auto";
    int weight = 100;
    // 0 derives from SdImageJobConfig::max_active_jobs.
    int max_concurrent_requests = 0;
    int max_models = 1;
    // Release identity. worker_version falls back to SdWorkerConfig::version.
    std::string worker_version;
    std::string worker_commit;
    std::string worker_build_date;
    std::string worker_rpc_proto;
    std::string worker_identity_source;
    std::chrono::milliseconds retry_interval{30000};
    std::chrono::milliseconds heartbeat_interval{60000};
    std::size_t max_attempts = 0;
};

// Build-level identity. Contains no host/GPU/model-specific values.
struct SdWorkerConfig {
    // Reported by GET /health. A real binary should supply its own version.
    std::string version = "0.1.0-native-skeleton";
    // GET /api/image/capabilities field mirrored from the Go contract. The
    // engine capabilities route has no revision field; this remains static
    // contract metadata and is not inferred from a probe.
    std::string pinned_sd_server_revision = "master-929-3f8527a";
    // Adapter-owned image job service (native /api/image/* job surface).
    SdImageJobConfig jobs;
    // Optional outbound balancer self-registration.
    SdRegistrationConfig registration;
    // Opt-in engine readiness probe. Uses jobs.engine for endpoint/timeout.
    SdEngineProbeConfig engine_probe;
    // Opt-in managed engine process. Command line only; no host/port/model
    // defaults and no separate engine URL.
    SdEngineProcessConfig engine_process;
};

// Honest snapshot of the worker's current state. Defaults describe an
// unloaded worker; when engine_probe is enabled, health/capabilities overlay
// the probe snapshot instead of claiming readiness from configuration.
struct SdWorkerState {
    std::string state = kStateNotLoaded;
    bool model_loaded = false;
    std::string model;
    std::int64_t sd_server_pid = 0;
    std::int64_t queue_in_flight = 0;
    std::int64_t queue_size = 0;
    std::int64_t models_known = 0;
    // Health exposes engine_error only when non-empty, matching Go omitempty.
    std::string engine_error;
};

// Native sdworker adapter: health/capabilities plus the native image job
// surface. Process supervision, model load/unload/registry and HF remain later
// increments.
class SdWorkerAdapter final : public ol::worker_runtime::WorkerAdapter {
public:
    explicit SdWorkerAdapter(SdWorkerConfig config = {},
                             SdWorkerState state = {});

    std::string name() const override;

    // Registers GET /health and GET /api/image/capabilities. Both stay public:
    // the Go sdworker does not protect its HTTP routes; its API token is used
    // only for outbound balancer registration.
    void register_routes(ol::worker_runtime::Router& router,
                         const ol::worker_runtime::ApiAuth& auth) override;

    // Starts/stops the readiness probe, job executor and registration session.
    void start() override;
    void stop() noexcept override;

    const SdWorkerConfig& config() const noexcept;
    SdWorkerState snapshot() const;

private:
    ol::worker_runtime::Response handle_health(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_capabilities(
        const ol::worker_runtime::Request& request);

    SdWorkerConfig config_;
    EngineProcess process_;
    ImageJobService jobs_;
    EngineReadinessProbe probe_;
    std::unique_ptr<ol::worker_runtime::RegistrationSession> registration_;
    SdWorkerState state_;
    mutable std::mutex state_mutex_;
    std::chrono::steady_clock::time_point started_at_;
};

} // namespace ol::adapters::sdworker
