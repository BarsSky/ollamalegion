#include "ol/adapters/mediaworker/media_job_service.hpp"

#include "ol/adapters/mediaworker/media_artifact.hpp"

#include <algorithm>
#include <cctype>
#include <cerrno>
#include <climits>
#include <cstdlib>
#include <filesystem>
#include <stdexcept>
#include <string_view>
#include <utility>

namespace ol::adapters::mediaworker {

namespace {

namespace fs = std::filesystem;

std::string trim_ascii(std::string_view text) {
    std::size_t begin = 0;
    while (begin < text.size() &&
           std::isspace(static_cast<unsigned char>(text[begin])) != 0) {
        ++begin;
    }
    std::size_t end = text.size();
    while (end > begin &&
           std::isspace(static_cast<unsigned char>(text[end - 1])) != 0) {
        --end;
    }
    return std::string{text.substr(begin, end - begin)};
}

std::string string_field(const nlohmann::json& body, const char* key) {
    if (!body.is_object()) {
        return {};
    }
    const auto it = body.find(key);
    if (it == body.end() || !it->is_string()) {
        return {};
    }
    return trim_ascii(it->get<std::string>());
}

int int_field(const nlohmann::json& body, const char* key, int fallback) {
    if (!body.is_object()) {
        return fallback;
    }
    const auto it = body.find(key);
    if (it == body.end()) {
        return fallback;
    }
    if (it->is_number_unsigned()) {
        const auto value = it->get<unsigned long long>();
        return value <= static_cast<unsigned long long>(INT_MAX)
                   ? static_cast<int>(value)
                   : fallback;
    }
    if (it->is_number_integer()) {
        const auto value = it->get<long long>();
        return value >= INT_MIN && value <= INT_MAX
                   ? static_cast<int>(value)
                   : fallback;
    }
    if (it->is_string()) {
        const std::string text = trim_ascii(it->get<std::string>());
        if (text.empty()) {
            return fallback;
        }
        errno = 0;
        char* end = nullptr;
        const long value = std::strtol(text.c_str(), &end, 10);
        if (end != text.c_str() && errno == 0 &&
            value >= INT_MIN && value <= INT_MAX) {
            return static_cast<int>(value);
        }
    }
    return fallback;
}

std::size_t effective_worker_threads(std::size_t requested,
                                     std::size_t max_active) {
    if (requested == 0) {
        return max_active;
    }
    return std::min(requested, max_active);
}

} // namespace

MediaJobService::MediaJobService(MediaJobConfig config)
    : config_(std::move(config)),
      max_active_(config_.max_active == 0 ? 32 : config_.max_active),
      worker_threads_(
          effective_worker_threads(config_.worker_threads, max_active_)),
      mock_steps_(config_.mock_steps > 0 ? config_.mock_steps : 4),
      mock_delay_(config_.mock_delay.count() > 0
                      ? config_.mock_delay
                      : std::chrono::milliseconds{40}),
      artifacts_dir_(config_.artifacts_dir.empty()
                         ? std::string{"./data/media"}
                         : config_.artifacts_dir),
      store_(max_active_) {}

MediaJobService::~MediaJobService() {
    stop();
}

void MediaJobService::start() {
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (started_ || stopped_) {
        return;
    }
    start_locked();
}

void MediaJobService::start_locked() {
    workers_.reserve(worker_threads_);
    try {
        for (std::size_t i = 0; i < worker_threads_; ++i) {
            workers_.emplace_back([this] { worker_loop(); });
        }
    } catch (...) {
        // Roll back workers created before the failure. Workers only inspect
        // stopping_ and the queue, so notify_all wakes any that are waiting.
        stopping_.store(true);
        queue_cv_.notify_all();
        for (auto& worker : workers_) {
            if (worker.joinable()) {
                worker.join();
            }
        }
        workers_.clear();
        stopping_.store(false);
        throw;
    }
    started_ = true;
}

void MediaJobService::stop() noexcept {
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (stopped_) {
        return;
    }
    stopped_ = true;
    stopping_.store(true);
    queue_cv_.notify_all();

    // Cancel every queued/running job so workers stop at the next checkpoint.
    // Queued jobs become canceled immediately; running jobs become canceled when
    // their worker returns from the mock loop (mirrors genjob's cancel request).
    try {
        for (const auto& job : store_.list()) {
            if (job.state == ol::worker_runtime::JobState::queued ||
                job.state == ol::worker_runtime::JobState::running) {
                (void)store_.cancel(job.id);
            }
        }
    } catch (...) {
        // stop() is noexcept: keep shutting down workers even if listing failed.
    }

    for (auto& worker : workers_) {
        if (worker.joinable()) {
            worker.join();
        }
    }
    workers_.clear();
    {
        std::lock_guard<std::mutex> queue_lock(queue_mutex_);
        pending_.clear();
    }
}

MediaJobSubmitResult MediaJobService::submit(const std::string& body_text) {
    MediaJobSubmitResult result;

    nlohmann::json body;
    try {
        body = nlohmann::json::parse(body_text);
    } catch (const std::exception& error) {
        result.error = MediaJobSubmitError::bad_json;
        result.message = "body must be a JSON object: " + std::string(error.what());
        return result;
    }
    if (!body.is_object()) {
        result.error = MediaJobSubmitError::bad_json;
        result.message = "body must be a JSON object";
        return result;
    }

    const std::string format = string_field(body, "format");
    const std::string model = string_field(body, "model");
    std::string resolve_error;
    const auto resolved = resolve_builtin_media_job(format, model, resolve_error);
    if (!resolved) {
        result.error = MediaJobSubmitError::bad_request;
        result.message = resolve_error;
        return result;
    }

    int steps = int_field(body, "steps", resolved->default_steps);
    if (steps <= 0) {
        steps = mock_steps_;
    }

    // mediaengine.Registry.Factory writes the resolved reference back into the
    // request body so the job card shows what was really selected. Format and
    // steps are not rewritten (they are execution inputs, not card fields).
    body["model"] = resolved->model_ref();
    body["engine"] = resolved->engine_id;

    std::lock_guard<std::mutex> lifecycle_lock(lifecycle_mutex_);
    if (stopped_) {
        result.error = MediaJobSubmitError::internal;
        result.message = "job service is stopped";
        return result;
    }
    if (!started_) {
        try {
            start_locked();
        } catch (const std::exception& error) {
            result.error = MediaJobSubmitError::internal;
            result.message = "failed to start job workers: " + std::string(error.what());
            return result;
        }
    }

    std::string job_id;
    std::optional<ol::worker_runtime::Job> created;
    try {
        job_id = store_.create("media", resolved->model_ref(), body);
        created = store_.get(job_id);
    } catch (const ol::worker_runtime::JobError& error) {
        if (error.code() == ol::worker_runtime::JobErrorCode::queue_full) {
            result.error = MediaJobSubmitError::queue_full;
            result.message = "job queue is full, retry later";
        } else {
            result.error = MediaJobSubmitError::internal;
            result.message = "failed to create job: " + std::string(error.what());
        }
        return result;
    } catch (const std::exception& error) {
        result.error = MediaJobSubmitError::internal;
        result.message = "failed to create job: " + std::string(error.what());
        return result;
    }
    if (!created) {
        if (!job_id.empty()) {
            try {
                (void)store_.cancel(job_id);
            } catch (...) {
            }
        }
        result.error = MediaJobSubmitError::internal;
        result.message = "job was not found after creation";
        return result;
    }

    {
        std::lock_guard<std::mutex> queue_lock(queue_mutex_);
        try {
            pending_.push_back(PendingJob{job_id, *resolved, steps});
        } catch (const std::exception& error) {
            result.error = MediaJobSubmitError::internal;
            result.message = "failed to queue job: " + std::string(error.what());
            (void)store_.cancel(job_id);
            return result;
        }
    }
    queue_cv_.notify_one();

    result.error = MediaJobSubmitError::none;
    result.job = *created;
    return result;
}

std::optional<ol::worker_runtime::Job> MediaJobService::get(
    const std::string& id) const {
    return store_.get(id);
}

std::vector<ol::worker_runtime::Job> MediaJobService::list() const {
    return store_.list();
}

ol::worker_runtime::JobStats MediaJobService::stats() const {
    return store_.stats();
}

std::size_t MediaJobService::active() const {
    return store_.active();
}

ol::worker_runtime::CancelResult MediaJobService::cancel(const std::string& id) {
    const auto result = store_.cancel(id);
    if (result == ol::worker_runtime::CancelResult::canceled) {
        // A queued job is already terminal in the JobStore. Drop its pending
        // entry as well so create/cancel bursts cannot grow the worker queue
        // past the active-job bound while a long job is running.
        std::lock_guard<std::mutex> lock(queue_mutex_);
        pending_.erase(
            std::remove_if(pending_.begin(), pending_.end(),
                           [&id](const PendingJob& pending) {
                               return pending.id == id;
                           }),
            pending_.end());
    }
    return result;
}

MediaArtifactLookup MediaJobService::lookup_artifact(
    const std::string& job_id,
    const std::string& name) const {
    MediaArtifactLookup result;
    const auto job = store_.get(job_id);
    if (!job) {
        result.status = MediaArtifactLookup::Status::job_not_found;
        return result;
    }
    for (const auto& artifact : job->artifacts) {
        if (artifact.name == name && !artifact.path.empty()) {
            result.status = MediaArtifactLookup::Status::found;
            result.artifact = artifact;
            return result;
        }
    }
    result.status = MediaArtifactLookup::Status::not_found;
    return result;
}

const MediaJobConfig& MediaJobService::config() const noexcept {
    return config_;
}

std::size_t MediaJobService::max_active() const noexcept {
    return max_active_;
}

std::size_t MediaJobService::worker_threads() const noexcept {
    return worker_threads_;
}

int MediaJobService::mock_steps() const noexcept {
    return mock_steps_;
}

std::chrono::milliseconds MediaJobService::mock_delay() const noexcept {
    return mock_delay_;
}

const std::string& MediaJobService::artifacts_dir() const noexcept {
    return artifacts_dir_;
}

void MediaJobService::worker_loop() {
    for (;;) {
        PendingJob pending;
        {
            std::unique_lock<std::mutex> lock(queue_mutex_);
            queue_cv_.wait(lock, [this] {
                return stopping_.load() || !pending_.empty();
            });
            if (stopping_.load()) {
                return;
            }
            pending = std::move(pending_.front());
            pending_.pop_front();
        }

        const auto job = store_.get(pending.id);
        if (!job || job->state != ol::worker_runtime::JobState::queued) {
            // Canceled while queued: Cancel() already made it terminal.
            continue;
        }
        if (!store_.mark_running(pending.id)) {
            continue;
        }
        auto cancel = store_.cancellation_flag(pending.id);
        run_job(std::move(pending), std::move(cancel));
        if (stopping_.load()) {
            return;
        }
    }
}

bool MediaJobService::wait_for_step(
    const std::shared_ptr<std::atomic<bool>>& cancel,
    std::chrono::milliseconds duration) const {
    if (duration.count() <= 0) {
        return !(stopping_.load() || (cancel && cancel->load()));
    }
    const auto deadline = std::chrono::steady_clock::now() + duration;
    for (;;) {
        if (stopping_.load() || (cancel && cancel->load())) {
            return false;
        }
        const auto now = std::chrono::steady_clock::now();
        if (now >= deadline) {
            return true;
        }
        const auto remaining = deadline - now;
        const auto slice = std::min(
            remaining,
            std::chrono::duration_cast<std::chrono::steady_clock::duration>(
                std::chrono::milliseconds{5}));
        std::this_thread::sleep_for(slice);
    }
}

void MediaJobService::run_job(PendingJob pending,
                              std::shared_ptr<std::atomic<bool>> cancel) {
    static const std::vector<std::string> audio_stages = {
        "rendering", "finalizing"};
    static const std::vector<std::string> mesh_stages = {
        "shaping", "texturing", "finalizing"};

    const auto is_cancelled = [this, &cancel] {
        return stopping_.load() || (cancel && cancel->load());
    };

    const bool mesh = pending.resolved.kind == kMeshKind;
    const auto& stages = mesh ? mesh_stages : audio_stages;
    const int steps = pending.steps > 0 ? pending.steps : mock_steps_;

    for (int step = 1; step <= steps; ++step) {
        if (!wait_for_step(cancel, mock_delay_)) {
            (void)store_.mark_canceled(pending.id);
            return;
        }
        const std::string& stage =
            step == steps ? stages.back() : stages.front();
        store_.set_progress(pending.id, step * 100 / steps, stage);
    }

    if (is_cancelled()) {
        (void)store_.mark_canceled(pending.id);
        return;
    }

    std::error_code error_code;
    const fs::path output_dir = fs::path(artifacts_dir_) / pending.id;
    fs::create_directories(output_dir, error_code);
    if (error_code) {
        (void)store_.fail(pending.id,
                          "failed to create artifacts directory: " +
                              error_code.message());
        return;
    }

    MediaArtifactResult artifact;
    if (pending.resolved.format == kGlbFormat) {
        artifact = write_media_glb(output_dir.string(), "output.glb");
    } else if (pending.resolved.format == kWavFormat) {
        artifact = write_media_wav(output_dir.string(), "output.wav");
    } else {
        (void)store_.fail(pending.id,
                          "synthetic engine does not write format \"" +
                              pending.resolved.format + "\"");
        return;
    }
    if (!artifact.ok) {
        (void)store_.fail(pending.id, artifact.error);
        return;
    }

    if (is_cancelled()) {
        (void)store_.mark_canceled(pending.id);
        return;
    }
    if (!store_.complete(pending.id, {artifact.artifact})) {
        const auto current = store_.get(pending.id);
        if (current &&
            current->state == ol::worker_runtime::JobState::running) {
            (void)store_.mark_canceled(pending.id);
        }
    }
}

} // namespace ol::adapters::mediaworker
