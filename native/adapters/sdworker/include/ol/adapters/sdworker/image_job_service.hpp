#pragma once

#include "ol/adapters/sdworker/sd_engine_client.hpp"
#include "ol/worker_runtime/api_auth.hpp"
#include "ol/worker_runtime/job_store.hpp"
#include "ol/worker_runtime/router.hpp"

#include <nlohmann/json.hpp>

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstddef>
#include <deque>
#include <mutex>
#include <string>
#include <thread>
#include <unordered_map>
#include <vector>

namespace ol::adapters::sdworker {

// Adapter-owned image job service configuration. No host/GPU/model values
// live here; tests override the engine endpoint and artifacts directory.
struct SdImageJobConfig {
    SdEngineClientConfig engine;
    // Directory for decoded completed images. Relative paths resolve from the
    // process working directory, matching the Go worker's ./data/images default.
    std::string artifacts_dir = "./data/images";
    // Engine job-status polling interval after submission.
    std::chrono::milliseconds poll_interval{500};
    // Maximum queued+running jobs accepted by the common JobStore.
    std::size_t max_active_jobs = 32;
};

// Native /api/image job service:
//   POST /api/image/generate
//   GET  /api/image/jobs
//   GET  /api/image/jobs/{id}
//   POST /api/image/jobs/{id}/cancel
//
// Jobs are persisted only in the in-memory common JobStore. One executor
// thread runs queued jobs serially: it submits through SdEngineClient, polls
// engine status and stores decoded image files. Queued jobs have not reached
// the engine yet, so cancelling a queued job is local; running jobs call the
// engine cancel endpoint.
class ImageJobService {
public:
    explicit ImageJobService(SdImageJobConfig config = {});
    ~ImageJobService();

    ImageJobService(const ImageJobService&) = delete;
    ImageJobService& operator=(const ImageJobService&) = delete;

    void start();
    void stop() noexcept;

    // Registers the public job routes. The Go sdworker has no inbound token
    // middleware, so these routes are intentionally not wrapped with ApiAuth.
    void register_routes(ol::worker_runtime::Router& router,
                         const ol::worker_runtime::ApiAuth& auth);

    ol::worker_runtime::JobStats stats() const;
    const SdImageJobConfig& config() const noexcept;

private:
    struct PendingJob {
        std::string job_id;
        SdImgGenRequest engine_request;
    };

    struct RuntimeInfo {
        std::string engine_job_id;
        std::string engine_status;
    };

    ol::worker_runtime::Response handle_generate(
        const ol::worker_runtime::Request& request);
    ol::worker_runtime::Response handle_list_jobs(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_get_job(
        const ol::worker_runtime::Request& request) const;
    ol::worker_runtime::Response handle_cancel_job(
        const ol::worker_runtime::Request& request);

    void worker_loop();
    void run_job(PendingJob pending);
    bool enqueue(PendingJob pending);
    bool interruptible_sleep(std::chrono::milliseconds duration);

    void set_engine_job_id(const std::string& job_id, std::string engine_job_id);
    void set_engine_status(const std::string& job_id, std::string engine_status);
    RuntimeInfo runtime_info(const std::string& job_id) const;

    nlohmann::json job_json(const ol::worker_runtime::Job& job) const;

    bool prepare_artifacts_dir(std::string& error);
    bool extract_artifacts(
        const std::string& worker_job_id,
        const SdEngineJobResult& result,
        const std::string& requested_format,
        std::vector<ol::worker_runtime::Artifact>& artifacts,
        std::string& error,
        std::string& error_code);

    SdImageJobConfig config_;
    ol::worker_runtime::JobStore store_;
    SdEngineClient engine_;

    std::thread worker_thread_;
    std::atomic<bool> stopping_{false};
    std::atomic<bool> started_{false};
    std::atomic<bool> stopped_{false};
    std::mutex lifecycle_mutex_;

    std::mutex queue_mutex_;
    std::condition_variable queue_cv_;
    std::deque<PendingJob> queue_;

    std::mutex interrupt_mutex_;
    std::condition_variable interrupt_cv_;

    mutable std::mutex runtime_mutex_;
    std::unordered_map<std::string, RuntimeInfo> runtime_;

    std::mutex artifacts_mutex_;
    bool artifacts_prepared_ = false;
    std::string artifacts_error_;
};

} // namespace ol::adapters::sdworker
