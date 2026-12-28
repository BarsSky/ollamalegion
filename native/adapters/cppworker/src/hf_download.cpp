#include "hf_download.hpp"

#include "hf_client.hpp"

#include <algorithm>
#include <chrono>
#include <ctime>
#include <filesystem>
#include <iomanip>
#include <sstream>
#include <string>
#include <utility>

namespace ol::adapters::cppworker {

namespace {

std::string utc_now() {
    const std::time_t now = std::time(nullptr);
    std::tm utc{};
#if defined(_WIN32)
    gmtime_s(&utc, &now);
#else
    gmtime_r(&now, &utc);
#endif
    char buffer[32] = {};
    std::strftime(buffer, sizeof(buffer), "%Y-%m-%dT%H:%M:%SZ", &utc);
    return buffer;
}

std::string hf_url_path(const std::string& value) {
    std::string encoded = hf_url_encode(value);
    std::size_t position = 0;
    while ((position = encoded.find("%2F", position)) != std::string::npos) {
        encoded.replace(position, 3, "/");
        ++position;
    }
    return encoded;
}

std::string hf_progress_key(const std::string& model_id,
                            const std::string& filename) {
    return model_id + "|" + filename;
}

} // namespace

HfDownloadManager::HfDownloadManager(std::string models_dir,
                                     std::function<void()> on_complete)
    : models_dir_(std::move(models_dir)),
      on_complete_(std::move(on_complete)) {}

HfDownloadManager::~HfDownloadManager() {
    stopping_.store(true);
    std::vector<std::shared_ptr<Task>> tasks;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        tasks.reserve(tasks_.size());
        for (auto& [key, task] : tasks_) {
            task->cancel.store(true);
            tasks.push_back(task);
        }
    }
    for (auto& task : tasks) {
        if (task->thread.joinable()) task->thread.join();
    }
}

std::string HfDownloadManager::key_for(const std::string& model_id,
                                       const std::string& filename) {
    return hf_progress_key(model_id, filename);
}

bool HfDownloadManager::start(const HfDownloadRequest& request,
                              HfDownloadProgress& progress,
                              std::string& error) {
    if (request.model_id.empty()) {
        error = "modelId is required";
        return false;
    }
    if (models_dir_.empty()) {
        error = "models_dir is not configured";
        return false;
    }
    const std::string filename =
        std::filesystem::path(request.filename).filename().string();
    if (filename.empty() || filename == "." || filename == "..") {
        error = "filename is required";
        return false;
    }
    const std::string revision =
        request.revision.empty() ? std::string("main") : request.revision;
    const std::string final_path =
        (std::filesystem::path(models_dir_) / filename).string();
    std::error_code exists_error;
    if (std::filesystem::exists(final_path, exists_error)) {
        error = "model file already exists: " + final_path;
        return false;
    }
    const std::string temp_path = final_path + ".download";
    std::int64_t resume_from = 0;
    std::error_code size_error;
    if (std::filesystem::exists(temp_path, size_error)) {
        const auto size = std::filesystem::file_size(temp_path, size_error);
        if (!size_error) resume_from = static_cast<std::int64_t>(size);
    }

    const std::string key = key_for(request.model_id, filename);
    std::shared_ptr<Task> task;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        auto existing = tasks_.find(key);
        if (existing != tasks_.end()) {
            if (existing->second->progress.status == "downloading") {
                progress = existing->second->progress;
                error.clear();
                return true;
            }
            if (std::filesystem::exists(final_path, exists_error)) {
                error = "model file already exists: " + final_path;
                return false;
            }
            if (existing->second->thread.joinable()) {
                existing->second->thread.join();
            }
            tasks_.erase(existing);
        }

        task = std::make_shared<Task>();
        task->request = request;
        task->request.filename = filename;
        task->request.revision = revision;
        task->key = key;
        task->started_steady = std::chrono::steady_clock::now();
        task->progress.model_id = request.model_id;
        task->progress.filename = filename;
        task->progress.status = "downloading";
        task->progress.started_at = utc_now();
        task->progress.temp_path = temp_path;
        task->progress.final_path = final_path;
        task->progress.resumed_from = resume_from;
        task->progress.downloaded = resume_from;
        task->progress.total_bytes =
            request.expected_size > 0 ? request.expected_size : 0;
        task->progress.resumable = resume_from > 0;
        if (task->progress.total_bytes > 0) {
            task->progress.progress_pct =
                static_cast<double>(task->progress.downloaded) * 100.0 /
                static_cast<double>(task->progress.total_bytes);
        }
        tasks_.emplace(key, task);
        try {
            task->thread =
                std::thread(&HfDownloadManager::run, this, task);
        } catch (const std::exception& thread_error) {
            tasks_.erase(key);
            error =
                std::string("failed to start download thread: ") +
                thread_error.what();
            return false;
        }
        progress = task->progress;
    }
    error.clear();
    return true;
}

void HfDownloadManager::run(std::shared_ptr<Task> task) {
    std::string url = hf_endpoint() + "/" +
                      hf_url_path(task->request.model_id) + "/resolve/" +
                      hf_url_path(task->request.revision) + "/" +
                      hf_url_path(task->request.filename);
    const std::int64_t resume_from = task->progress.resumed_from;
    const HfDownloadProgressCallback callback =
        [this, task, resume_from](std::int64_t downloaded,
                                  std::int64_t total) {
            std::lock_guard<std::mutex> lock(mutex_);
            task->progress.downloaded = downloaded;
            if (total > 0) {
                task->progress.total_bytes = total;
            } else if (task->progress.total_bytes <= 0) {
                task->progress.total_bytes = downloaded;
            }
            if (task->progress.total_bytes > 0) {
                task->progress.progress_pct =
                    static_cast<double>(downloaded) * 100.0 /
                    static_cast<double>(task->progress.total_bytes);
            }
            const auto elapsed = std::chrono::duration_cast<std::chrono::milliseconds>(
                                     std::chrono::steady_clock::now() -
                                     task->started_steady)
                                     .count();
            if (elapsed > 0) {
                task->progress.speed_bps = static_cast<std::int64_t>(
                    static_cast<double>(downloaded - resume_from) * 1000.0 /
                    static_cast<double>(elapsed));
            }
            return !task->cancel.load() && !stopping_.load();
        };

    HfDownloadResult result;
    try {
        result = hf_http_download(url, task->request.token,
                                  task->progress.temp_path, resume_from,
                                  callback);
    } catch (const std::exception& error) {
        result.ok = false;
        result.error = error.what();
    } catch (...) {
        result.ok = false;
        result.error = "download failed";
    }

    bool completed = false;
    {
    std::lock_guard<std::mutex> lock(mutex_);
    task->progress.downloaded = result.downloaded_bytes;
    if (result.total_bytes > 0) {
        task->progress.total_bytes = result.total_bytes;
    }
    if (task->progress.total_bytes > 0) {
        task->progress.progress_pct =
            std::min(100.0,
                     static_cast<double>(task->progress.downloaded) * 100.0 /
                         static_cast<double>(task->progress.total_bytes));
    }
    if (result.cancelled || task->cancel.load()) {
        task->progress.status = "cancelled";
        task->progress.error_message.clear();
        task->progress.resumable = false;
        std::error_code remove_error;
        std::filesystem::remove(task->progress.temp_path, remove_error);
    } else if (result.interrupted) {
        task->progress.status = "interrupted";
        task->progress.error_message = result.error;
        task->progress.resumable = true;
    } else if (!result.ok) {
        task->progress.status = "failed";
        task->progress.error_message = result.error;
    } else {
        std::error_code rename_error;
        std::filesystem::rename(task->progress.temp_path,
                                task->progress.final_path, rename_error);
        if (rename_error) {
            task->progress.status = "failed";
            task->progress.error_message =
                "failed to finalize download: " + rename_error.message();
        } else {
            std::error_code final_size_error;
            const auto final_size = std::filesystem::file_size(
                task->progress.final_path, final_size_error);
            if (!final_size_error) {
                task->progress.downloaded =
                    static_cast<std::int64_t>(final_size);
                task->progress.total_bytes = task->progress.downloaded;
            }
            task->progress.status = "completed";
            task->progress.progress_pct = 100.0;
            task->progress.error_message.clear();
            task->progress.resumable = false;
        }
    }
    if (task->progress.status == "completed" ||
        task->progress.status == "failed") {
        task->progress.completed_at = utc_now();
    } else {
        task->progress.completed_at.clear();
    }
    completed = task->progress.status == "completed";
    }
    if (completed && on_complete_) {
        try {
            on_complete_();
        } catch (...) {
        }
    }
}

std::optional<HfDownloadProgress> HfDownloadManager::lookup(
    const std::string& model_id, const std::string& filename) const {
    std::lock_guard<std::mutex> lock(mutex_);
    if (filename.empty()) return std::nullopt;
    const auto found = tasks_.find(key_for(model_id, filename));
    if (found != tasks_.end()) return found->second->progress;
    return std::nullopt;
}

bool HfDownloadManager::cancel(const std::string& model_id,
                               const std::string& filename,
                               std::string& error) {
    std::shared_ptr<Task> task;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (!filename.empty()) {
            const auto found = tasks_.find(key_for(model_id, filename));
            if (found != tasks_.end() &&
                found->second->progress.status == "downloading") {
                task = found->second;
            }
        }
    }
    if (!task) {
        error = "no active download for " + model_id +
                (filename.empty() ? "" : "/" + filename);
        return false;
    }
    task->cancel.store(true);
    if (task->thread.joinable()) task->thread.join();
    error.clear();
    return true;
}

std::vector<HfDownloadProgress> HfDownloadManager::active() const {
    std::lock_guard<std::mutex> lock(mutex_);
    std::vector<HfDownloadProgress> result;
    for (const auto& [key, task] : tasks_) {
        if (task->progress.status == "downloading") {
            result.push_back(task->progress);
        }
    }
    return result;
}

std::vector<HfDownloadProgress> HfDownloadManager::history() const {
    std::lock_guard<std::mutex> lock(mutex_);
    std::vector<HfDownloadProgress> result;
    for (const auto& [key, task] : tasks_) {
        if (task->progress.status != "downloading") {
            result.push_back(task->progress);
        }
    }
    return result;
}

bool HfDownloadManager::cleanup(const std::string& model_id,
                                const std::string& filename,
                                HfCleanupResult& result,
                                std::string& error) {
    result = HfCleanupResult{};
    result.model_id = model_id;
    if (models_dir_.empty()) {
        error = "models_dir is not configured";
        return false;
    }
    const std::string clean_name =
        std::filesystem::path(filename).filename().string();
    if (clean_name.empty() || clean_name == "." || clean_name == "..") {
        error = "filename is required";
        return false;
    }
    result.filename = clean_name;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        const auto found = tasks_.find(key_for(model_id, clean_name));
        if (found != tasks_.end() &&
            found->second->progress.status == "downloading") {
            error = "download is active: " + model_id + "/" + clean_name;
            return false;
        }
    }
    const std::string temp_path =
        (std::filesystem::path(models_dir_) / (clean_name + ".download"))
            .string();
    const std::string final_path =
        (std::filesystem::path(models_dir_) / clean_name).string();
    const auto remove_file = [&](const std::string& path, bool& deleted) {
        std::error_code exists_error;
        if (!std::filesystem::exists(path, exists_error)) return true;
        std::error_code size_error;
        const auto size = std::filesystem::file_size(path, size_error);
        std::error_code remove_error;
        if (!std::filesystem::remove(path, remove_error)) {
            error = "failed to remove " + path + ": " +
                    (remove_error ? remove_error.message() : "unknown error");
            return false;
        }
        deleted = true;
        if (!size_error) {
            result.bytes_freed += static_cast<std::int64_t>(size);
        }
        return true;
    };
    if (!remove_file(temp_path, result.temp_deleted) ||
        !remove_file(final_path, result.final_deleted)) {
        return false;
    }
    if (!result.temp_deleted && !result.final_deleted) {
        error = "no file found for " + model_id + "/" + clean_name;
        return false;
    }
    {
        std::lock_guard<std::mutex> lock(mutex_);
        const auto found = tasks_.find(key_for(model_id, clean_name));
        if (found != tasks_.end()) {
            found->second->progress.resumable = false;
            found->second->progress.temp_path.clear();
            found->second->progress.final_path.clear();
            found->second->progress.error_message = "deleted by user";
        }
    }
    error.clear();
    return true;
}

std::vector<HfOrphanFile> HfDownloadManager::orphans() const {
    std::vector<HfOrphanFile> result;
    if (models_dir_.empty()) return result;
    std::vector<std::string> active_paths;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        for (const auto& [key, task] : tasks_) {
            if (task->progress.status == "downloading") {
                active_paths.push_back(task->progress.temp_path);
            }
        }
    }
    std::error_code iterator_error;
    for (const auto& entry :
         std::filesystem::directory_iterator(models_dir_, iterator_error)) {
        if (iterator_error) break;
        if (!entry.is_regular_file()) continue;
        const std::string path = entry.path().string();
        if (entry.path().extension() != ".download") continue;
        if (std::find(active_paths.begin(), active_paths.end(), path) !=
            active_paths.end()) {
            continue;
        }
        HfOrphanFile orphan;
        orphan.path = path;
        orphan.filename = entry.path().stem().string();
        std::error_code size_error;
        orphan.size =
            static_cast<std::int64_t>(entry.file_size(size_error));
        if (size_error) orphan.size = 0;
        std::error_code time_error;
        const auto modified = entry.last_write_time(time_error);
        if (!time_error) {
            const auto system_time =
                std::chrono::time_point_cast<std::chrono::system_clock::duration>(
                    modified - std::filesystem::file_time_type::clock::now() +
                    std::chrono::system_clock::now());
            orphan.modified =
                static_cast<std::int64_t>(std::chrono::system_clock::to_time_t(
                    system_time));
        }
        result.push_back(std::move(orphan));
    }
    return result;
}

} // namespace ol::adapters::cppworker
