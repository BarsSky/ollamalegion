#pragma once

#include "ol/adapters/unimateworker/asset_store.hpp"
#include "ol/worker_runtime/job_store.hpp"

#include <nlohmann/json.hpp>

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstddef>
#include <cstdint>
#include <deque>
#include <memory>
#include <mutex>
#include <optional>
#include <string>
#include <thread>
#include <vector>

namespace ol::adapters::unimateworker {

// Go defaults from internal/unimate/catalog.go and cmd/unimateworker/main.go:
//   DefaultMaxActiveJobs = 4, artifacts dir "./data/unimate",
//   DefaultMockSteps = 4, mock delay 40 ms,
//   DefaultMaxPromptChars = 300, DefaultMaxRepetitions = 4,
//   DefaultMaxJointCount = 70.
inline constexpr char kUnimateJobKind[] = "unimate";
inline constexpr char kDefaultUnimateArtifactsDir[] = "./data/unimate";
inline constexpr std::size_t kDefaultUnimateMaxActiveJobs = 4;
inline constexpr std::size_t kUnimateJobListLimit = 100;
inline constexpr int kDefaultUnimateMockSteps = 4;
inline constexpr int kDefaultUnimateMaxPromptChars = 300;
inline constexpr int kDefaultUnimateMaxRepetitions = 4;
inline constexpr int kDefaultUnimateMaxJointCount = 70;

struct UnimateJobConfig {
    std::size_t max_active = kDefaultUnimateMaxActiveJobs;
    std::string artifacts_dir = kDefaultUnimateArtifactsDir;
    int mock_steps = kDefaultUnimateMockSteps;
    std::chrono::milliseconds mock_delay{40};
    // Worker threads. 0 means one per active slot (max_active), matching Go's
    // up-to-max_active concurrency. A smaller value leaves jobs queued.
    std::size_t worker_threads = 0;
    int max_prompt_chars = kDefaultUnimateMaxPromptChars;
    int max_repetitions = kDefaultUnimateMaxRepetitions;
    int max_joint_count = kDefaultUnimateMaxJointCount;
};

// Successful submissions return the created queued JobStore copy. Failures
// carry the Go refusal shape (status/code/message/hint/fields).
struct UnimateJobSubmitResult {
    bool ok = false;
    ol::worker_runtime::Job job;
    int status = 200;
    std::string code;
    std::string message;
    std::string hint;
    nlohmann::json fields = nlohmann::json::object();
};

// Go unimate StatusName mapping: completed -> done, canceled -> cancelled.
std::string unimate_job_status_name(ol::worker_runtime::JobState state);
bool unimate_job_matches_status(const ol::worker_runtime::Job& job,
                                const std::string& status);

// Go unimate JobView: stable unimate card shape (status/stage/progress,
// assetId/assetName, model/engine, prompt/params, timestamps, duration, error
// object and artifacts with bytes). All keys are present, with null where Go
// uses a nil value.
nlohmann::json unimate_job_view(const ol::worker_runtime::Job& job);

// Explicit content type for /api/unimate/artifacts downloads.
std::string unimate_artifact_content_type(const std::string& format);

// Adapter-owned built-in synthetic UniMate job service. Uses the common
// JobStore for state/limits/artifacts and a bounded worker queue; only the
// built-in mock engine/model is available in this increment.
class UnimateJobService {
public:
    UnimateJobService(UnimateJobConfig config, UnimateAssetStore& assets);
    ~UnimateJobService();

    UnimateJobService(const UnimateJobService&) = delete;
    UnimateJobService& operator=(const UnimateJobService&) = delete;

    void start();
    void stop() noexcept;

    // Parses and validates a POST /api/unimate/jobs body, resolves the built-in
    // model/format, checks the asset and enqueues the JobStore entry. Normal
    // client errors are returned in the result instead of throwing.
    UnimateJobSubmitResult submit(const std::string& body_text);

    std::optional<ol::worker_runtime::Job> get(const std::string& id) const;
    std::vector<ol::worker_runtime::Job> list() const;
    ol::worker_runtime::JobStats stats() const;
    std::size_t active() const;
    ol::worker_runtime::CancelResult cancel(const std::string& id);

    const UnimateJobConfig& config() const noexcept;
    std::size_t max_active() const noexcept;
    std::size_t worker_threads() const noexcept;
    int mock_steps() const noexcept;
    std::chrono::milliseconds mock_delay() const noexcept;
    const std::string& artifacts_dir() const noexcept;
    int max_prompt_chars() const noexcept;
    int max_repetitions() const noexcept;
    int max_joint_count() const noexcept;

private:
    struct UnimateJobPlan {
        std::string asset_id;
        std::string prompt;
        std::string format;
        std::vector<std::string> needed_formats;
        std::string engine_id;
        std::string model_id;
        std::int64_t seed = 0;
        double cfg_scale = 3.0;
        int num_repetitions = 1;
        bool auto_preprocess = false;
    };

    struct PendingJob {
        std::string id;
        UnimateJobPlan plan;
    };

    void start_locked();
    void worker_loop();
    void run_job(PendingJob pending,
                 std::shared_ptr<std::atomic<bool>> cancel);
    bool wait_for_step(const std::shared_ptr<std::atomic<bool>>& cancel,
                       std::chrono::milliseconds duration) const;

    UnimateJobConfig config_;
    std::size_t max_active_ = kDefaultUnimateMaxActiveJobs;
    std::size_t worker_threads_ = kDefaultUnimateMaxActiveJobs;
    int mock_steps_ = kDefaultUnimateMockSteps;
    std::chrono::milliseconds mock_delay_{40};
    std::string artifacts_dir_ = kDefaultUnimateArtifactsDir;
    int max_prompt_chars_ = kDefaultUnimateMaxPromptChars;
    int max_repetitions_ = kDefaultUnimateMaxRepetitions;
    int max_joint_count_ = kDefaultUnimateMaxJointCount;
    UnimateAssetStore& assets_;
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

} // namespace ol::adapters::unimateworker
