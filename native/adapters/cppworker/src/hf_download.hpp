#pragma once

#include <atomic>
#include <chrono>
#include <cstdint>
#include <functional>
#include <map>
#include <memory>
#include <mutex>
#include <optional>
#include <string>
#include <thread>
#include <vector>

namespace ol::adapters::cppworker {

struct HfDownloadRequest {
    std::string model_id;
    std::string filename;
    std::string revision = "main";
    std::string token;
    std::int64_t expected_size = 0;
};

struct HfDownloadProgress {
    std::string model_id;
    std::string filename;
    std::string status;
    std::string error_message;
    std::string started_at;
    std::string completed_at;
    std::string temp_path;
    std::string final_path;
    std::int64_t total_bytes = 0;
    std::int64_t downloaded = 0;
    std::int64_t speed_bps = 0;
    std::int64_t resumed_from = 0;
    double progress_pct = 0.0;
    bool resumable = false;
};

struct HfOrphanFile {
    std::string path;
    std::string filename;
    std::int64_t size = 0;
    std::int64_t modified = 0;
};

struct HfCleanupResult {
    std::string model_id;
    std::string filename;
    bool temp_deleted = false;
    bool final_deleted = false;
    std::int64_t bytes_freed = 0;
};

class HfDownloadManager {
public:
    explicit HfDownloadManager(std::string models_dir,
                               std::function<void()> on_complete = {});
    ~HfDownloadManager();

    HfDownloadManager(const HfDownloadManager&) = delete;
    HfDownloadManager& operator=(const HfDownloadManager&) = delete;

    // Starts an asynchronous download, or returns the active task's snapshot.
    bool start(const HfDownloadRequest& request, HfDownloadProgress& progress,
               std::string& error);
    std::optional<HfDownloadProgress> lookup(const std::string& model_id,
                                             const std::string& filename) const;
    bool cancel(const std::string& model_id, const std::string& filename,
                std::string& error);
    std::vector<HfDownloadProgress> active() const;
    std::vector<HfDownloadProgress> history() const;
    std::vector<HfOrphanFile> orphans() const;
    bool cleanup(const std::string& model_id, const std::string& filename,
                 HfCleanupResult& result, std::string& error);

private:
    struct Task {
        HfDownloadRequest request;
        std::string key;
        HfDownloadProgress progress;
        std::chrono::steady_clock::time_point started_steady;
        std::atomic<bool> cancel{false};
        std::thread thread;
    };

    static std::string key_for(const std::string& model_id,
                               const std::string& filename);
    void run(std::shared_ptr<Task> task);

    std::string models_dir_;
    std::function<void()> on_complete_;
    mutable std::mutex mutex_;
    std::map<std::string, std::shared_ptr<Task>> tasks_;
    std::atomic<bool> stopping_{false};
};

} // namespace ol::adapters::cppworker
