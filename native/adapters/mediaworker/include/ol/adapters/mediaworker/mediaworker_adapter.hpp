#pragma once

#include "ol/adapters/mediaworker/media_job_service.hpp"
#include "ol/worker_runtime/api_auth.hpp"
#include "ol/worker_runtime/registration_session.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <chrono>
#include <cstddef>
#include <cstdint>
#include <memory>
#include <string>
#include <vector>

namespace ol::adapters::mediaworker {

// Generic media surface constants mirrored from cmd/mediaworker:
// genapi.Config{Prefix: "/api/media", Kind: "media"}.
inline constexpr char kSurface[] = "/api/media";
inline constexpr char kKind[] = "media";

// Outbound balancer self-registration, mirroring cmd/mediaworker/registration.go.
// Disabled by default and has no host/id defaults: a session is created only
// when enabled is true and balancer_url, backend_id, advertise_host and
// advertise_port are all set. api_token is outbound-only (X-API-Token) and is
// never serialized into worker responses.
struct MediaWorkerRegistrationConfig {
    bool enabled = false;
    std::string balancer_url;
    std::string api_token;
    // Client deadline for connect/write/read; Go uses 5 s.
    std::chrono::milliseconds timeout{5000};
    std::string backend_id;
    std::string advertise_host;
    // Advertised /api/media port (payload "mediaPort"). The WorkerRuntime
    // listener may still bind port 0; that ephemeral port is never advertised.
    std::uint16_t advertise_port = 0;
    // Go mediaworker labels are ["auto-registered"].
    std::vector<std::string> labels{"auto-registered"};
    // Extra metadata merged into the payload before the known media fields are
    // applied.
    nlohmann::json extra = nlohmann::json::object();
    // Go mediaworker makes up to 12 attempts with a 5 s pause between failures.
    // max_attempts == 0 keeps the common session's unlimited semantics.
    std::chrono::milliseconds retry_interval{5000};
    std::size_t max_attempts = 12;
    // Optional GET /api/v1/backends/{id} liveness heartbeat; disabled by default.
    // The Go media worker has no heartbeat and relies on the balancer's /health
    // check, so this stays opt-in.
    std::chrono::milliseconds heartbeat_interval{0};
};

// Build-level identity, inbound auth input and built-in job configuration.
// Contains no host, GPU or model-specific values; a real composition root
// supplies its own.
struct MediaWorkerConfig {
    // pkg/version.About.Service. GET /api/version emits it as both "service"
    // (the generic genapi handler adds it) and "build_service" (About.Fields).
    std::string service = "mediaworker";
    // pkg/version.About.Version. Emitted as "build_version" and "build".
    std::string version = "0.1.0-native-skeleton";
    // Inbound API token. Enforcement and the empty-token dev-mode rule belong
    // to the common ol::worker_runtime::ApiAuth; pass this token to ApiAuth or
    // use make_api_auth(). The adapter never stores it in state, logs it or
    // emits it in a response.
    std::string api_token;
    // Built-in synthetic job service defaults (max_active, artifacts dir,
    // mock steps/delay, worker threads).
    MediaJobConfig jobs;
    // Optional outbound balancer self-registration.
    MediaWorkerRegistrationConfig registration;
};

// Capabilities data reported by GET /api/media/capabilities. The shape mirrors
// the Go mediaworker capabilities combined surface (genapi generic fields +
// registry.Capabilities + limits), but the engine table is the built-in
// synthetic one only. `engines` and `format_table` are typed JSON because they
// are structural Go-shaped lists.
struct MediaWorkerCapabilities {
    std::string surface = kSurface;
    std::string kind = kKind;
    std::string version;
    std::string source = "builtin";
    std::string cancel = "queued+running";
    std::size_t max_active = 0;
    // limits.formats: formats actually offered by enabled built-in engines
    // (wav, glb).
    std::vector<std::string> formats;
    int vram_estimate_mb = 0;
    // Registry.Capabilities().engines: built-in engines/models only.
    nlohmann::json engines = nlohmann::json::array();
    // Registry.Capabilities().formats: the Go kindFormats table
    // (audio: wav/flac/mp3, mesh: glb/obj/stl). The enabled synthetic engines
    // still advertise only wav/glb via limits.formats and their model entries.
    nlohmann::json format_table = nlohmann::json::object();
};

// Snapshot of the live job store. The active count always comes from the
// common JobStore owned by MediaJobService.
struct MediaWorkerState {
    std::int64_t active_jobs = 0;
};

// Builds the common ApiAuth from the same config object used by the adapter,
// so the token has one source at the composition root. An empty token enables
// the common runtime's dev mode (all requests allowed), matching genapi.
inline ol::worker_runtime::ApiAuth make_api_auth(const MediaWorkerConfig& config) {
    // genapi checks X-API-Token first, authenticates before routing and uses
    // the nested error envelope. Keep those rules at the composition boundary.
    return ol::worker_runtime::ApiAuth(
        config.api_token,
        ol::worker_runtime::ApiAuthOrder::x_api_token_first,
        true,
        ol::worker_runtime::UnauthorizedFormat::genapi);
}

// Native mediaworker adapter: health, version, capabilities, built-in synthetic
// media jobs/artifacts and opt-in balancer self-registration. The external
// engine catalog, HTTP engines, HF store, engine admin and registration
// status/observability remain out of scope.
class MediaWorkerAdapter final : public ol::worker_runtime::WorkerAdapter {
public:
    explicit MediaWorkerAdapter(MediaWorkerConfig config = {});

    std::string name() const override;

    // GET /health is public (the balancer probes it without a secret).
    // /api/version, /api/media/capabilities, /api/media/jobs and
    // /api/media/artifacts are wrapped with the common ApiAuth, which allows
    // everything when the configured token is empty (dev mode), like genapi.
    void register_routes(ol::worker_runtime::Router& router,
                         const ol::worker_runtime::ApiAuth& auth) override;

    // Starts/stops the built-in job workers and the optional balancer
    // registration session. Stopping cancels queued/running built-in jobs.
    void start() override;
    void stop() noexcept override;

    const MediaWorkerConfig& config() const noexcept;
    MediaWorkerState snapshot() const;
    MediaWorkerCapabilities capabilities() const;

private:
    ol::worker_runtime::Response handle_health(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_version(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_capabilities(
        const ol::worker_runtime::Request& request) const;

    ol::worker_runtime::Response handle_create_job(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_list_jobs(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_get_job(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_cancel_job(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_artifact(
        const ol::worker_runtime::Request& request) const;

    MediaWorkerConfig config_;
    std::unique_ptr<MediaJobService> jobs_;
    std::unique_ptr<ol::worker_runtime::RegistrationSession> registration_;
};

} // namespace ol::adapters::mediaworker
