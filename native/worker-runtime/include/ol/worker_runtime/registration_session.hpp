#pragma once

#include "ol/worker_runtime/registration.hpp"

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstddef>
#include <mutex>
#include <string>
#include <thread>

namespace ol::worker_runtime {

struct RegistrationSchedule {
    // Delay between failed registration attempts. Zero disables waiting.
    std::chrono::milliseconds retry_interval{5000};
    // 0 means unlimited attempts.
    std::size_t max_attempts = 0;
    // 0 disables the backend GET liveness heartbeat.
    std::chrono::milliseconds heartbeat_interval{0};
};

struct RegistrationSessionConfig {
    RegistrationEndpoint endpoint;
    BackendRegistration registration;
    RegistrationSchedule schedule;
    // mediaworker/unimateworker treat 409 as an idempotent success; sdworker
    // treats 409 as a non-auto-registered ID conflict and must not retry or
    // delete the operator-owned record.
    bool treat_conflict_as_done = true;
    // mediaworker/unimateworker never remove their backend on shutdown;
    // sdworker/cppworker perform a best-effort DELETE.
    bool unregister_on_stop = true;
};

// Background registration lifecycle shared by workers:
//   POST /api/v1/backends with retries -> optional GET heartbeat ->
//   best-effort DELETE on stop.
// The session never throws from its background thread; failures are exposed
// through attempts()/last_error().
class RegistrationSession {
public:
    explicit RegistrationSession(RegistrationSessionConfig config);
    ~RegistrationSession();

    RegistrationSession(const RegistrationSession&) = delete;
    RegistrationSession& operator=(const RegistrationSession&) = delete;

    void start();
    void stop() noexcept;

    bool registered() const noexcept;
    std::size_t attempts() const noexcept;
    std::string last_error() const;

private:
    void run();
    bool pause(std::chrono::milliseconds duration);
    void heartbeat_once();
    void unregister_once() noexcept;
    std::string backend_url() const;
    static std::string encode_path_segment(const std::string& value);

    RegistrationSessionConfig config_;
    std::thread thread_;
    mutable std::mutex mutex_;
    std::condition_variable wakeup_;
    std::atomic<bool> stopping_{false};
    std::atomic<bool> started_{false};
    std::atomic<bool> registered_{false};
    std::atomic<std::size_t> attempts_{0};
    mutable std::mutex status_mutex_;
    std::string last_error_;
};

} // namespace ol::worker_runtime
