#pragma once

#include "ol/worker_runtime/process_supervisor.hpp"

#include <cstdint>
#include <memory>
#include <mutex>
#include <string>
#include <vector>

namespace ol::adapters::sdworker {

// Opt-in managed sd-server process. Disabled by default and has no
// executable/argument defaults: the composition root supplies the complete
// command line. The process config carries no host/port/model values; it
// coexists with SdImageJobConfig::engine and the readiness probe.
struct SdEngineProcessConfig {
    bool enabled = false;
    std::string executable;
    std::vector<std::string> arguments;
    std::string working_directory;
};

// Live process state. The PID is zero whenever the child is not running.
struct SdEngineProcessSnapshot {
    bool enabled = false;
    bool running = false;
    std::uint64_t pid = 0;
    std::string engine_error;
};

// Owns one common ProcessSupervisor. start() is synchronous process creation
// (not readiness); snapshot() performs a non-blocking liveness check and clears
// a stale PID/records an unexpected exit. stop() force-stops the child.
class EngineProcess {
public:
    explicit EngineProcess(SdEngineProcessConfig config = {});
    ~EngineProcess();

    EngineProcess(const EngineProcess&) = delete;
    EngineProcess& operator=(const EngineProcess&) = delete;

    void start();
    void stop() noexcept;
    SdEngineProcessSnapshot snapshot();

    const SdEngineProcessConfig& config() const noexcept;

private:
    SdEngineProcessConfig config_;
    std::mutex mutex_;
    std::unique_ptr<ol::worker_runtime::ProcessSupervisor> process_;
    bool start_attempted_ = false;
    std::string error_;
};

} // namespace ol::adapters::sdworker
