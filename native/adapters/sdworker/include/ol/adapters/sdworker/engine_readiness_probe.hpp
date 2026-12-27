#pragma once

#include "ol/adapters/sdworker/sd_engine_client.hpp"
#include "ol/adapters/sdworker/sd_worker_state.hpp"

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <mutex>
#include <string>
#include <thread>

namespace ol::adapters::sdworker {

// Opt-in background readiness probe. It reuses SdImageJobConfig::engine for the
// endpoint/timeout, so there is only one engine URL in the adapter config.
struct SdEngineProbeConfig {
    bool enabled = false;
    // Delay between capability probes after the initial immediate probe.
    std::chrono::milliseconds interval{5000};
};

// Latest readiness snapshot. Defaults describe an unprobed, unloaded worker.
struct SdEngineProbeSnapshot {
    std::string state = kStateNotLoaded;
    bool model_loaded = false;
    std::string model;
    std::string engine_error;
    bool has_capabilities = false;
    SdEngineCapabilities capabilities;
};

// Background GET /sdcpp/v1/capabilities poller. It never spawns or supervises
// sd-server and never touches model files; it only observes engine readiness.
class EngineReadinessProbe {
public:
    EngineReadinessProbe(SdEngineClientConfig engine,
                         SdEngineProbeConfig config = {});
    ~EngineReadinessProbe();

    EngineReadinessProbe(const EngineReadinessProbe&) = delete;
    EngineReadinessProbe& operator=(const EngineReadinessProbe&) = delete;

    void start();
    void stop() noexcept;

    SdEngineProbeSnapshot snapshot() const;
    const SdEngineProbeConfig& config() const noexcept;

private:
    void run();
    void probe_once();
    bool interruptible_sleep(std::chrono::milliseconds duration);

    SdEngineProbeConfig config_;
    SdEngineClient client_;
    std::thread thread_;
    std::atomic<bool> started_{false};
    std::atomic<bool> stopping_{false};
    std::atomic<bool> stopped_{false};
    std::mutex lifecycle_mutex_;

    mutable std::mutex snapshot_mutex_;
    SdEngineProbeSnapshot snapshot_;

    std::mutex wait_mutex_;
    std::condition_variable wait_cv_;
};

} // namespace ol::adapters::sdworker
