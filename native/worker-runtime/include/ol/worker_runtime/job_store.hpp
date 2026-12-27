#pragma once

#include <nlohmann/json.hpp>

#include <atomic>
#include <chrono>
#include <cstddef>
#include <cstdint>
#include <memory>
#include <mutex>
#include <optional>
#include <stdexcept>
#include <string>
#include <unordered_map>
#include <vector>

namespace ol::worker_runtime {

enum class JobState {
    queued,
    running,
    completed,
    failed,
    canceled,
};

std::string to_string(JobState state);

enum class JobErrorCode {
    not_found,
    queue_full,
    invalid_state,
    already_finished,
};

class JobError : public std::runtime_error {
public:
    JobError(JobErrorCode code, const std::string& message);
    JobErrorCode code() const noexcept;

private:
    JobErrorCode code_;
};

enum class CancelResult {
    canceled,
    cancel_requested,
    not_found,
    already_finished,
};

struct Artifact {
    std::string name;
    std::string format;
    std::int64_t size = 0;
    // Local filesystem path. Never serialized into public JSON.
    std::string path;
};

struct Job {
    std::string id;
    std::string kind;
    std::string model;
    JobState state = JobState::queued;
    std::string stage = "queued";
    int progress = 0;
    nlohmann::json params = nlohmann::json::object();
    std::vector<Artifact> artifacts;
    std::string error;
    std::string error_code;
    std::chrono::system_clock::time_point created_at;
    std::optional<std::chrono::system_clock::time_point> started_at;
    std::optional<std::chrono::system_clock::time_point> finished_at;
};

struct JobStats {
    std::size_t total = 0;
    std::size_t queued = 0;
    std::size_t running = 0;
    std::size_t completed = 0;
    std::size_t failed = 0;
    std::size_t canceled = 0;
};

nlohmann::json job_to_json(const Job& job);

// Thread-safe queue/state store for job-shaped workers (image/media/unimate).
// Engine execution stays in adapters; this class owns transitions, active-job
// limits, cancellation requests and artifacts.
class JobStore {
public:
    explicit JobStore(std::size_t active_limit = 32);

    // Throws JobError(queue_full) when queued+running >= active_limit.
    std::string create(std::string kind,
                       std::string model,
                       nlohmann::json params = nlohmann::json::object());

    std::optional<Job> get(const std::string& id) const;
    std::vector<Job> list() const;
    JobStats stats() const;
    std::size_t active() const;

    bool mark_running(const std::string& id);
    bool set_progress(const std::string& id, int percent, std::string stage = {});
    bool complete(const std::string& id, std::vector<Artifact> artifacts = {});
    bool fail(const std::string& id, std::string error, std::string error_code = {});
    bool mark_canceled(const std::string& id);

    CancelResult cancel(const std::string& id);
    bool cancellation_requested(const std::string& id) const;
    std::shared_ptr<std::atomic<bool>> cancellation_flag(const std::string& id) const;

    std::size_t purge_finished_before(std::chrono::system_clock::time_point before);

private:
    static std::string make_id();

    mutable std::unordered_map<std::string, Job> jobs_;
    std::vector<std::string> order_;
    std::unordered_map<std::string, std::shared_ptr<std::atomic<bool>>> cancel_flags_;
    std::size_t active_limit_;
    mutable std::mutex mutex_;
};

} // namespace ol::worker_runtime
