#pragma once

#include <chrono>
#include <cstdint>
#include <mutex>
#include <string>
#include <vector>

namespace ol::worker_runtime {

struct ProcessSpec {
    // Executable path (UTF-8 on Windows). Empty is invalid.
    std::string executable;
    // Arguments after argv[0]. The executable is passed separately as argv[0].
    std::vector<std::string> arguments;
    // Optional child working directory.
    std::string working_directory;
};

// Minimal child-process lifecycle for native workers (for example an
// externally-installed engine binary). It can start, observe, wait for and
// forcefully stop one child process. It does not parse output or load models.
class ProcessSupervisor {
public:
    explicit ProcessSupervisor(ProcessSpec spec);
    ~ProcessSupervisor();

    ProcessSupervisor(const ProcessSupervisor&) = delete;
    ProcessSupervisor& operator=(const ProcessSupervisor&) = delete;

    // Starts the child. Returns false and fills error if it cannot start.
    bool start(std::string& error);

    // True while the child is alive. Reaps a naturally exited child.
    bool running();

    // Waits up to timeout for natural exit. Returns true when exited.
    bool wait_for(std::chrono::milliseconds timeout, std::string& error);

    // Terminates the child if it is still running, waits briefly and releases
    // OS handles. Idempotent and noexcept.
    void stop() noexcept;

    bool started() const noexcept;
    int exit_code() const noexcept;
    std::uint64_t pid() const noexcept;
    const ProcessSpec& spec() const noexcept;

private:
    bool observe_locked(std::string* error);
    void close_handles_locked() noexcept;

    ProcessSpec spec_;
    mutable std::mutex mutex_;
#ifdef _WIN32
    void* process_handle_ = nullptr;
#else
    long long pid_ = -1;
#endif
    std::uint64_t pid_value_ = 0;
    bool started_ = false;
    bool exited_ = false;
    bool stopped_ = false;
    int exit_code_ = -1;
};

} // namespace ol::worker_runtime
