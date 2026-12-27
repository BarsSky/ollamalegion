#include "ol/adapters/sdworker/engine_process.hpp"

#include <utility>

namespace ol::adapters::sdworker {

EngineProcess::EngineProcess(SdEngineProcessConfig config)
    : config_(std::move(config)) {}

EngineProcess::~EngineProcess() {
    stop();
}

void EngineProcess::start() {
    std::lock_guard<std::mutex> lock(mutex_);
    if (!config_.enabled || start_attempted_) {
        return;
    }
    start_attempted_ = true;
    error_.clear();

    ol::worker_runtime::ProcessSpec spec;
    spec.executable = config_.executable;
    spec.arguments = config_.arguments;
    spec.working_directory = config_.working_directory;
    process_ = std::make_unique<ol::worker_runtime::ProcessSupervisor>(
        std::move(spec));

    std::string start_error;
    if (!process_->start(start_error)) {
        error_ = start_error.empty() ? "engine process failed to start" : start_error;
        process_.reset();
    }
}

void EngineProcess::stop() noexcept {
    std::lock_guard<std::mutex> lock(mutex_);
    if (process_) {
        process_->stop();
        process_.reset();
    }
    error_.clear();
}

SdEngineProcessSnapshot EngineProcess::snapshot() {
    std::lock_guard<std::mutex> lock(mutex_);
    SdEngineProcessSnapshot out;
    out.enabled = config_.enabled;
    if (!process_) {
        out.running = false;
        out.pid = 0;
        out.engine_error = error_;
        return out;
    }
    if (process_->running()) {
        out.running = true;
        out.pid = process_->pid();
        return out;
    }

    out.running = false;
    out.pid = 0;
    if (error_.empty()) {
        const int code = process_->exit_code();
        if (code >= 0) {
            error_ = "engine process exited with code " + std::to_string(code);
        } else {
            error_ = "engine process is not running";
        }
    }
    out.engine_error = error_;
    return out;
}

const SdEngineProcessConfig& EngineProcess::config() const noexcept {
    return config_;
}

} // namespace ol::adapters::sdworker
