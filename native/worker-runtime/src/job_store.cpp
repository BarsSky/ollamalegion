#include "ol/worker_runtime/job_store.hpp"

#include <algorithm>
#include <cstdio>
#include <ctime>
#include <iomanip>
#include <random>
#include <sstream>
#include <utility>

namespace ol::worker_runtime {

namespace {

std::string format_time(std::chrono::system_clock::time_point point) {
    const std::time_t time = std::chrono::system_clock::to_time_t(point);
    std::tm tm{};
#ifdef _WIN32
    gmtime_s(&tm, &time);
#else
    gmtime_r(&time, &tm);
#endif
    char buffer[32] = {};
    std::strftime(buffer, sizeof(buffer), "%Y-%m-%dT%H:%M:%SZ", &tm);
    return buffer;
}

nlohmann::json artifact_to_json(const Artifact& artifact) {
    return {
        {"name", artifact.name},
        {"format", artifact.format},
        {"size", artifact.size},
    };
}

} // namespace

std::string to_string(JobState state) {
    switch (state) {
        case JobState::queued: return "queued";
        case JobState::running: return "running";
        case JobState::completed: return "completed";
        case JobState::failed: return "failed";
        case JobState::canceled: return "canceled";
    }
    return "unknown";
}

JobError::JobError(JobErrorCode code, const std::string& message)
    : std::runtime_error(message), code_(code) {}

JobErrorCode JobError::code() const noexcept {
    return code_;
}

nlohmann::json job_to_json(const Job& job) {
    nlohmann::json out{
        {"id", job.id},
        {"kind", job.kind},
        {"model", job.model},
        {"state", to_string(job.state)},
        {"stage", job.stage},
        {"progress", job.progress},
        {"createdAt", format_time(job.created_at)},
    };
    if (!job.params.empty()) {
        out["params"] = job.params;
    }
    if (!job.artifacts.empty()) {
        nlohmann::json artifacts = nlohmann::json::array();
        for (const auto& artifact : job.artifacts) {
            artifacts.push_back(artifact_to_json(artifact));
        }
        out["artifacts"] = std::move(artifacts);
    }
    if (!job.error.empty()) {
        out["error"] = job.error;
    }
    if (!job.error_code.empty()) {
        out["errorCode"] = job.error_code;
    }
    if (job.started_at) {
        out["startedAt"] = format_time(*job.started_at);
    }
    if (job.finished_at) {
        out["finishedAt"] = format_time(*job.finished_at);
    }
    return out;
}

JobStore::JobStore(std::size_t active_limit)
    : active_limit_(active_limit == 0 ? 32 : active_limit) {}

std::string JobStore::make_id() {
    static std::mutex random_mutex;
    static std::mt19937_64 random(std::random_device{}());
    std::lock_guard<std::mutex> lock(random_mutex);
    const auto value = random();
    char buffer[32] = {};
    std::snprintf(buffer, sizeof(buffer), "job-%016llx",
                  static_cast<unsigned long long>(value));
    return buffer;
}

std::string JobStore::create(std::string kind,
                             std::string model,
                             nlohmann::json params) {
    std::lock_guard<std::mutex> lock(mutex_);
    std::size_t active_jobs = 0;
    for (const auto& item : jobs_) {
        if (item.second.state == JobState::queued ||
            item.second.state == JobState::running) {
            ++active_jobs;
        }
    }
    if (active_jobs >= active_limit_) {
        throw JobError(JobErrorCode::queue_full, "job queue is full");
    }

    Job job;
    do {
        job.id = make_id();
    } while (jobs_.count(job.id) != 0);
    job.kind = std::move(kind);
    job.model = std::move(model);
    job.params = std::move(params);
    job.created_at = std::chrono::system_clock::now();
    const std::string id = job.id;
    jobs_.emplace(id, std::move(job));
    order_.push_back(id);
    cancel_flags_.emplace(id, std::make_shared<std::atomic<bool>>(false));
    return id;
}

std::optional<Job> JobStore::get(const std::string& id) const {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = jobs_.find(id);
    if (it == jobs_.end()) {
        return std::nullopt;
    }
    return it->second;
}

std::vector<Job> JobStore::list() const {
    std::lock_guard<std::mutex> lock(mutex_);
    std::vector<Job> result;
    result.reserve(order_.size());
    for (auto it = order_.rbegin(); it != order_.rend(); ++it) {
        const auto job = jobs_.find(*it);
        if (job != jobs_.end()) {
            result.push_back(job->second);
        }
    }
    return result;
}

JobStats JobStore::stats() const {
    std::lock_guard<std::mutex> lock(mutex_);
    JobStats stats;
    stats.total = jobs_.size();
    for (const auto& item : jobs_) {
        switch (item.second.state) {
            case JobState::queued: ++stats.queued; break;
            case JobState::running: ++stats.running; break;
            case JobState::completed: ++stats.completed; break;
            case JobState::failed: ++stats.failed; break;
            case JobState::canceled: ++stats.canceled; break;
        }
    }
    return stats;
}

std::size_t JobStore::active() const {
    std::lock_guard<std::mutex> lock(mutex_);
    std::size_t count = 0;
    for (const auto& item : jobs_) {
        if (item.second.state == JobState::queued ||
            item.second.state == JobState::running) {
            ++count;
        }
    }
    return count;
}

bool JobStore::mark_running(const std::string& id) {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = jobs_.find(id);
    if (it == jobs_.end() || it->second.state != JobState::queued) {
        return false;
    }
    it->second.state = JobState::running;
    it->second.stage = "running";
    it->second.started_at = std::chrono::system_clock::now();
    return true;
}

bool JobStore::set_progress(const std::string& id, int percent, std::string stage) {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = jobs_.find(id);
    if (it == jobs_.end() || it->second.state != JobState::running) {
        return false;
    }
    it->second.progress = std::clamp(percent, 0, 100);
    if (!stage.empty()) {
        it->second.stage = std::move(stage);
    }
    return true;
}

bool JobStore::complete(const std::string& id, std::vector<Artifact> artifacts) {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = jobs_.find(id);
    if (it == jobs_.end() || it->second.state != JobState::running) {
        return false;
    }
    it->second.state = JobState::completed;
    it->second.stage = "completed";
    it->second.progress = 100;
    it->second.artifacts = std::move(artifacts);
    it->second.finished_at = std::chrono::system_clock::now();
    return true;
}

bool JobStore::fail(const std::string& id,
                    std::string error,
                    std::string error_code) {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = jobs_.find(id);
    if (it == jobs_.end() || it->second.state != JobState::running) {
        return false;
    }
    it->second.state = JobState::failed;
    it->second.stage = "failed";
    it->second.error = std::move(error);
    it->second.error_code = std::move(error_code);
    it->second.finished_at = std::chrono::system_clock::now();
    return true;
}

bool JobStore::mark_canceled(const std::string& id) {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = jobs_.find(id);
    if (it == jobs_.end()) {
        return false;
    }
    if (it->second.state != JobState::running) {
        return it->second.state == JobState::canceled;
    }
    it->second.state = JobState::canceled;
    it->second.stage = "canceled";
    it->second.finished_at = std::chrono::system_clock::now();
    return true;
}

CancelResult JobStore::cancel(const std::string& id) {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = jobs_.find(id);
    if (it == jobs_.end()) {
        return CancelResult::not_found;
    }
    Job& job = it->second;
    switch (job.state) {
        case JobState::queued:
            job.state = JobState::canceled;
            job.stage = "canceled";
            job.finished_at = std::chrono::system_clock::now();
            return CancelResult::canceled;
        case JobState::running: {
            const auto flag = cancel_flags_.find(id);
            if (flag != cancel_flags_.end()) {
                flag->second->store(true);
            }
            job.stage = "canceling";
            return CancelResult::cancel_requested;
        }
        case JobState::completed:
        case JobState::failed:
        case JobState::canceled:
            return CancelResult::already_finished;
    }
    return CancelResult::already_finished;
}

bool JobStore::cancellation_requested(const std::string& id) const {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = cancel_flags_.find(id);
    return it != cancel_flags_.end() && it->second->load();
}

std::shared_ptr<std::atomic<bool>> JobStore::cancellation_flag(
    const std::string& id) const {
    std::lock_guard<std::mutex> lock(mutex_);
    const auto it = cancel_flags_.find(id);
    return it == cancel_flags_.end() ? nullptr : it->second;
}

std::size_t JobStore::purge_finished_before(
    std::chrono::system_clock::time_point before) {
    std::lock_guard<std::mutex> lock(mutex_);
    std::size_t removed = 0;
    std::vector<std::string> kept;
    kept.reserve(order_.size());
    for (const auto& id : order_) {
        const auto it = jobs_.find(id);
        if (it == jobs_.end()) {
            continue;
        }
        const Job& job = it->second;
        const bool finished = job.state == JobState::completed ||
                              job.state == JobState::failed ||
                              job.state == JobState::canceled;
        const auto stamp = job.finished_at.value_or(job.created_at);
        if (finished && stamp < before) {
            jobs_.erase(it);
            cancel_flags_.erase(id);
            ++removed;
            continue;
        }
        kept.push_back(id);
    }
    order_ = std::move(kept);
    return removed;
}

} // namespace ol::worker_runtime
