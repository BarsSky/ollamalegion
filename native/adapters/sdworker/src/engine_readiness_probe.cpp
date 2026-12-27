#include "ol/adapters/sdworker/engine_readiness_probe.hpp"

#include <cctype>
#include <string_view>
#include <utility>

namespace ol::adapters::sdworker {

namespace {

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

} // namespace

EngineReadinessProbe::EngineReadinessProbe(SdEngineClientConfig engine,
                                           SdEngineProbeConfig config)
    : config_(std::move(config)),
      client_(std::move(engine)) {
    if (config_.interval.count() <= 0) {
        config_.interval = std::chrono::milliseconds{5000};
    }
}

EngineReadinessProbe::~EngineReadinessProbe() {
    stop();
}

void EngineReadinessProbe::start() {
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (!config_.enabled || started_.load() || stopped_.load()) {
        return;
    }
    started_.store(true);
    stopping_.store(false);
    thread_ = std::thread([this] { run(); });
}

void EngineReadinessProbe::stop() noexcept {
    // Hold the lifecycle lock through join so a concurrent stop/destructor
    // cannot destroy the probe while its thread is still running.
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (stopped_.load()) {
        return;
    }
    stopped_.store(true);
    stopping_.store(true);
    wait_cv_.notify_all();
    if (thread_.joinable()) {
        thread_.join();
    }
}

SdEngineProbeSnapshot EngineReadinessProbe::snapshot() const {
    std::lock_guard<std::mutex> lock(snapshot_mutex_);
    return snapshot_;
}

const SdEngineProbeConfig& EngineReadinessProbe::config() const noexcept {
    return config_;
}

void EngineReadinessProbe::run() {
    while (!stopping_.load()) {
        probe_once();
        if (stopping_.load()) {
            break;
        }
        if (interruptible_sleep(config_.interval)) {
            break;
        }
    }
}

void EngineReadinessProbe::probe_once() {
    const SdEngineProbeResult result = client_.probe_capabilities();
    std::lock_guard<std::mutex> lock(snapshot_mutex_);
    if (!result.ok) {
        snapshot_.state = kStateError;
        snapshot_.model_loaded = false;
        snapshot_.model.clear();
        snapshot_.engine_error = result.error.message.empty()
                                     ? "engine probe failed"
                                     : result.error.message;
        snapshot_.has_capabilities = false;
        snapshot_.capabilities = SdEngineCapabilities{};
        return;
    }

    const bool loaded =
        !trim_copy(result.capabilities.model.name).empty();
    snapshot_.state = loaded ? kStateLoaded : kStateNotLoaded;
    snapshot_.model_loaded = loaded;
    snapshot_.model = loaded ? result.capabilities.model.name : std::string{};
    snapshot_.engine_error.clear();
    snapshot_.has_capabilities = true;
    snapshot_.capabilities = result.capabilities;
}

bool EngineReadinessProbe::interruptible_sleep(
    std::chrono::milliseconds duration) {
    std::unique_lock<std::mutex> lock(wait_mutex_);
    return wait_cv_.wait_for(lock, duration, [this] {
        return stopping_.load();
    });
}

} // namespace ol::adapters::sdworker
