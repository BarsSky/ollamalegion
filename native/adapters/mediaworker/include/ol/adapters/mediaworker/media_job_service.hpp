#pragma once

#include "ol/adapters/mediaworker/media_builtin_engines.hpp"
#include "ol/worker_runtime/job_store.hpp"

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstddef>
#include <deque>
#include <memory>
#include <mutex>
#include <optional>
#include <string>
#include <thread>
#include <vector>

namespace ol::adapters::mediaworker {

// Configuration of the built-in synthetic job service. Defaults mirror
// cmd/mediaworker and internal/mediaengine.LoadRegistry:
//   - max_active = 8 (MEDIA_MAX_JOBS default);
//   - artifacts_dir = ./data/media;
//   - mock_steps = 4, mock_delay = 40 ms (the Go built-in mock defaults).
struct MediaJobConfig {
    std::size_t max_active = 8;
    std::string artifacts_dir = "./data/media";
    int mock_steps = 4;
    std::chrono::milliseconds mock_delay{40};
    // Number of worker threads executing jobs. 0 (default) means one per
    // active slot (max_active), matching Go's up-to-max_active concurrency.
    // A lower value leaves jobs queued and is useful for deterministic queue
    // and cancellation behavior. Values above max_active are capped.
    std::size_t worker_threads = 0;
};

enum class MediaJobSubmitError {
    none,
    bad_json,
    bad_request,
    queue_full,
    internal,
};

struct MediaJobSubmitResult {
    MediaJobSubmitError error = MediaJobSubmitError::none;
    // Copy of the job card as created (state "queued"). Filled only on success.
    ol::worker_runtime::Job job;
    std::string message;
};

struct MediaArtifactLookup {
    enum class Status {
        found,
        job_not_found,
        not_found,
    };

    Status status = Status::not_found;
    ol::worker_runtime::Artifact artifact;
};

// Adapter-owned job service for the built-in synthetic media engines. It uses
// the common JobStore for state/limits/artifacts and a bounded worker queue
// whose size is bounded by JobStore's active limit (queued+running <=
// max_active). External engine catalogs, HF store, engine admin and network
// engines are intentionally absent.
class MediaJobService {
public:
    explicit MediaJobService(MediaJobConfig config = {});
    ~MediaJobService();

    MediaJobService(const MediaJobService&) = delete;
    MediaJobService& operator=(const MediaJobService&) = delete;

    void start();
    void stop() noexcept;

    // Validates the request body, resolves a built-in engine/model/format,
    // creates the JobStore entry and enqueues it. Normal client errors are
    // returned in the result instead of throwing.
    MediaJobSubmitResult submit(const std::string& body_text);

    std::optional<ol::worker_runtime::Job> get(const std::string& id) const;
    std::vector<ol::worker_runtime::Job> list() const;
    ol::worker_runtime::JobStats stats() const;
    std::size_t active() const;
    ol::worker_runtime::CancelResult cancel(const std::string& id);
    MediaArtifactLookup lookup_artifact(const std::string& job_id,
                                        const std::string& name) const;

    const MediaJobConfig& config() const noexcept;
    std::size_t max_active() const noexcept;
    std::size_t worker_threads() const noexcept;
    int mock_steps() const noexcept;
    std::chrono::milliseconds mock_delay() const noexcept;
    const std::string& artifacts_dir() const noexcept;

private:
    struct PendingJob {
        std::string id;
        MediaResolvedJob resolved;
        int steps = 0;
    };

    void start_locked();
    void worker_loop();
    void run_job(PendingJob pending,
                 std::shared_ptr<std::atomic<bool>> cancel);
    bool wait_for_step(const std::shared_ptr<std::atomic<bool>>& cancel,
                       std::chrono::milliseconds duration) const;

    MediaJobConfig config_;
    std::size_t max_active_ = 8;
    std::size_t worker_threads_ = 8;
    int mock_steps_ = 4;
    std::chrono::milliseconds mock_delay_{40};
    std::string artifacts_dir_ = "./data/media";
    ol::worker_runtime::JobStore store_;

    mutable std::mutex lifecycle_mutex_;
    bool started_ = false;
    bool stopped_ = false;
    std::vector<std::thread> workers_;

    mutable std::mutex queue_mutex_;
    std::condition_variable queue_cv_;
    std::deque<PendingJob> pending_;
    std::atomic<bool> stopping_{false};
};

} // namespace ol::adapters::mediaworker
