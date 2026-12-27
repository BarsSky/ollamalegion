#pragma once

#include "ol/adapters/unimateworker/asset_store.hpp"
#include "ol/adapters/unimateworker/unimate_job_service.hpp"
#include "ol/worker_runtime/registration_session.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <chrono>
#include <cstddef>
#include <cstdint>
#include <memory>
#include <string>
#include <utility>
#include <vector>

namespace ol::adapters::unimateworker {

// Generic genapi surface values fixed by cmd/unimateworker/main.go.
inline constexpr char kSurface[] = "/api/unimate";
inline constexpr char kKind[] = "unimate";
inline constexpr char kWorkerName[] = "unimateworker";
inline constexpr char kSkeletonVersion[] = "0.1.0-native-skeleton";

// Build-level identity mirrored from Go pkg/version.About. Field names,
// omissions and the "unknown"/empty normalization follow pkg/version.Fields()
// and genapi's handleVersion; nothing here is host-, GPU- or model-specific.
struct UnimateWorkerVersion {
    // Go pkg/version.Service; genapi also publishes it as "service".
    std::string service = "unimateworker";
    // Go pkg/version.Version, published as "build_version".
    std::string version = kSkeletonVersion;
    std::string image_tag;
    std::string commit;
    std::string commit_full;
    std::string commit_date;
    std::string build_date;
    std::string author;
    std::string llama_commit;
    std::string llama_date;
    std::string rpc_proto;

    // Mirrors Go About.String(): "version (commit X, date)" or "unknown".
    // Go main.go uses it for the capabilities "version" field.
    std::string build() const;

    // Mirrors genapi GET /api/version: About.Fields() plus "service" when the
    // service name is non-empty. Empty and "unknown" values are omitted.
    nlohmann::json fields() const;
};

// Capability descriptor. Go's genapi handler always adds "surface" and "kind";
// cmd/unimateworker plus the built-in registry add "version", "source",
// "engines", "formats", "cancel" and job/asset limits. Only the built-in
// synthetic engine/model is reported in this increment.
struct UnimateWorkerCapabilities {
    std::string surface = kSurface;
    std::string kind = kKind;
    std::string version;
    std::string source = "builtin";
    std::string cancel = "queued+running";
    std::int64_t assets_count = 0;
    std::size_t max_assets = 0;
    std::int64_t max_asset_mb = 0;
    std::size_t max_active = 0;
    int vram_estimate_mb = 0;
    int max_prompt_chars = 0;
    int max_repetitions = 0;
    int max_joint_count = 0;
    nlohmann::json engines = nlohmann::json::array();
    nlohmann::json formats = nlohmann::json::object();
};

// Outbound self-registration with the balancer, mirroring
// cmd/unimateworker/registration.go. Disabled by default and has no host or
// backend-id defaults: registration starts only when enabled is true and
// balancer_url, backend_id, advertise_host and advertise_port are all set.
// api_token is outbound-only (X-API-Token) and is never serialized into worker
// responses.
struct UnimateWorkerRegistrationConfig {
    bool enabled = false;
    std::string balancer_url;
    std::string api_token;
    // Go unimateworker uses a 5 s HTTP client timeout.
    std::chrono::milliseconds timeout{5000};
    std::string backend_id;
    std::string advertise_host;
    // Explicit unimatePort advertised to the balancer. The WorkerRuntime
    // listener may still bind port 0. Zero means registration is disabled.
    std::uint16_t advertise_port = 0;
    // Go unimateworker labels: ["auto-registered"].
    std::vector<std::string> labels{"auto-registered"};
    // Extra metadata merged into the payload before the known fields are
    // applied.
    nlohmann::json extra = nlohmann::json::object();
    // Go unimateworker retries every 5 s for at most 12 attempts.
    std::chrono::milliseconds retry_interval{5000};
    // 0 means unlimited attempts in the common RegistrationSchedule.
    std::size_t max_attempts = 12;
    // 0 disables the optional GET /api/v1/backends/{id} heartbeat.
    std::chrono::milliseconds heartbeat_interval{0};
};

struct UnimateWorkerConfig {
    UnimateWorkerVersion version;
    // Defaults mirror cmd/unimateworker/main.go. They remain configurable so
    // the adapter and its route contract are testable without a binary.
    std::string surface = kSurface;
    std::string kind = kKind;
    // Optional outbound balancer self-registration.
    UnimateWorkerRegistrationConfig registration;
    // Rig asset store: default ./data/unimate-assets, 150 MiB per file and 32
    // assets, matching internal/unimate/catalog.go. The store has no host, GPU
    // or model defaults.
    UnimateAssetStoreConfig assets;
    // Built-in synthetic job service: default max_active 4, artifacts dir
    // ./data/unimate, mock steps 4 and mock delay 40 ms (Go defaults).
    UnimateJobConfig jobs;

    // The inbound API token is deliberately not stored here: WorkerRuntime
    // injects the common ApiAuth into register_routes(), and that object is the
    // single source of truth. An empty ApiAuth token is the Go genapi dev mode.
};

// Snapshot of the live common JobStore. GET /health reports this active count;
// the legacy constructor overload below accepts this type for source
// compatibility but ignores its input.
struct UnimateWorkerState {
    std::int64_t active_jobs = 0;
};

// genapi auth policy for this worker family: X-API-Token first, auth before
// routing (except /health), nested 401 envelope. An empty token is dev mode.
inline ol::worker_runtime::ApiAuth make_api_auth(std::string token) {
    return ol::worker_runtime::ApiAuth(
        std::move(token),
        ol::worker_runtime::ApiAuthOrder::x_api_token_first,
        true,
        ol::worker_runtime::UnauthorizedFormat::genapi);
}

// Native unimateworker adapter: health, version, capabilities, the rig asset
// store with the built-in mock preprocess, the built-in synthetic job service
// and opt-in balancer self-registration. External engine catalogs/HTTP engines,
// the unimate-engine client, model/HF store, admin routes and a standalone
// executable remain later increments.
class UnimateWorkerAdapter final : public ol::worker_runtime::WorkerAdapter {
public:
    explicit UnimateWorkerAdapter(UnimateWorkerConfig config = {});
    // Source-compatibility overload for the pre-JobStore skeleton. The supplied
    // state is ignored: /health reads the live JobStore active count.
    UnimateWorkerAdapter(UnimateWorkerConfig config, UnimateWorkerState state);

    std::string name() const override;

    // Registers GET /health (public), the common-ApiAuth-protected
    // /api/version, capabilities, asset, job and artifact routes.
    void register_routes(ol::worker_runtime::Router& router,
                         const ol::worker_runtime::ApiAuth& auth) override;

    // Opens the asset store, starts job workers and the optional registration
    // session.
    void start() override;
    // Stops registration, cancels/joins job workers and stops the asset store.
    // unimateworker never deletes its balancer backend.
    void stop() noexcept override;

    const UnimateWorkerConfig& config() const noexcept;
    UnimateWorkerCapabilities capabilities() const;
    UnimateWorkerState snapshot() const;

private:
    ol::worker_runtime::Response handle_health(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_version(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_capabilities(
        const ol::worker_runtime::Request& request) const;

    UnimateWorkerConfig config_;
    UnimateAssetStore assets_;
    std::unique_ptr<UnimateJobService> jobs_;
    std::unique_ptr<ol::worker_runtime::RegistrationSession> registration_;
};

} // namespace ol::adapters::unimateworker
