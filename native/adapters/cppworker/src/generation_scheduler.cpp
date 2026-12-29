#include "generation_scheduler.hpp"

#include <boost/beast/http.hpp>

#include <algorithm>
#include <nlohmann/json.hpp>

#include <cstddef>
#include <exception>
#include <limits>
#include <string>
#include <utility>

namespace ol::adapters::cppworker {

namespace {

using json = nlohmann::json;
using ol::worker_runtime::Response;
using ol::worker_runtime::ResponseCompletion;
using ol::worker_runtime::StreamWriter;
namespace http = boost::beast::http;

Response json_error(http::status status, const std::string& message) {
    Response response{status, 11};
    response.set(http::field::content_type, "application/json");
    response.body() = json{{"error", message}}.dump();
    return response;
}

std::string ndjson_error(const std::string& message) {
    return json{{"error", message}}.dump() + "\n";
}

void finish_stream_with_error(StreamSink sink, const std::string& message) noexcept {
    try {
        sink.write(ndjson_error(message));
    } catch (...) {
    }
    sink.finish();
}

#if defined(OL_CPPWORKER_TEST_HOOKS)
std::mutex& hook_mutex() {
    static std::mutex mutex;
    return mutex;
}

GenerationTestHooks& hook_state() {
    static GenerationTestHooks hooks;
    return hooks;
}

GenerationTestHooks snapshot_hooks() {
    std::lock_guard<std::mutex> lock(hook_mutex());
    return hook_state();
}

void invoke_hook(const std::function<void()>& hook) noexcept {
    if (!hook) {
        return;
    }
    try {
        hook();
    } catch (...) {
        // Test hooks must not take down the generation worker.
    }
}
#endif

void notify_enqueued_hook() {
#if defined(OL_CPPWORKER_TEST_HOOKS)
    if (const GenerationTestHooks hooks = snapshot_hooks(); hooks.on_enqueued) {
        invoke_hook(hooks.on_enqueued);
    }
#endif
}

}  // namespace

#if defined(OL_CPPWORKER_TEST_HOOKS)
void set_generation_test_hooks(GenerationTestHooks hooks) {
    std::lock_guard<std::mutex> lock(hook_mutex());
    hook_state() = std::move(hooks);
}
#endif

StreamSink::StreamSink(StreamWriter writer)
    : writer_(std::move(writer)),
      finished_(std::make_shared<std::atomic<bool>>(false)) {}

StreamSink::operator bool() const noexcept {
    return static_cast<bool>(writer_) && finished_ && !finished_->load();
}

void StreamSink::write(std::string chunk) {
    if (!finished_ || finished_->load() || !writer_) {
        return;
    }
    writer_.write(std::move(chunk));
}

bool StreamSink::closed() const {
    return writer_.closed();
}

void StreamSink::finish() noexcept {
    if (!finished_ || finished_->exchange(true)) {
        return;
    }
    if (!writer_) {
        return;
    }
    try {
        writer_.finish();
    } catch (...) {
    }
}

GenerationScheduler::GenerationScheduler(std::uint32_t queue_limit,
                                         GenerateFunction generate,
                                         StreamFunction stream,
                                         std::uint32_t queue_timeout_ms,
                                         std::size_t max_active_slots)
    : generate_(std::move(generate)),
      stream_(std::move(stream)),
      max_active_slots_(std::max<std::size_t>(1, max_active_slots)),
      queue_limit_(queue_limit),
      queue_timeout_ms_(queue_timeout_ms) {
    max_outstanding_ =
        static_cast<std::size_t>(queue_limit) + max_active_slots_;
    if (max_outstanding_ == 0) {
        max_outstanding_ = std::numeric_limits<std::size_t>::max();
    }
    active_cancel_.resize(max_active_slots_);
    active_model_.resize(max_active_slots_);
    active_request_id_.resize(max_active_slots_);
    active_user_id_.resize(max_active_slots_);
    active_started_at_.resize(max_active_slots_);
    workers_.reserve(max_active_slots_);
    for (std::size_t slot = 0; slot < max_active_slots_; ++slot) {
        workers_.emplace_back([this, slot] { run(slot); });
    }
    if (queue_timeout_ms_ > 0) {
        timeout_worker_ = std::thread([this] { run_timeouts(); });
    }
}

GenerationScheduler::~GenerationScheduler() {
    stop();
}

GenerationSubmitStatus GenerationScheduler::submit(
    EngineGenerateRequest request, ResponseCompletion& done) {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (stopping_) {
            return GenerationSubmitStatus::stopping;
        }
        if (admin_busy_) {
            return GenerationSubmitStatus::admin_busy;
        }
        if (outstanding_ + reserved_ >= max_outstanding_) {
            return GenerationSubmitStatus::queue_full;
        }
        Job job;
        job.kind = JobKind::response;
        job.request = std::move(request);
        if (!job.request.cancelled) {
            job.request.cancelled =
                std::make_shared<std::atomic<bool>>(false);
        }
        job.done = std::move(done);
        job.enqueued_at = std::chrono::steady_clock::now();
        queue_.push_back(std::move(job));
        ++outstanding_;
    }
    cv_.notify_all();
    notify_enqueued_hook();
    return GenerationSubmitStatus::accepted;
}

GenerationScheduler::StreamReservationResult
GenerationScheduler::reserve_stream() {
    StreamReservationResult result;
    std::shared_ptr<StreamReservation> reservation;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (stopping_) {
            result.status = GenerationSubmitStatus::stopping;
            return result;
        }
        if (admin_busy_) {
            result.status = GenerationSubmitStatus::admin_busy;
            return result;
        }
        if (outstanding_ + reserved_ >= max_outstanding_) {
            result.status = GenerationSubmitStatus::queue_full;
            return result;
        }
        const std::weak_ptr<GenerationScheduler> self = weak_from_this();
        if (self.expired()) {
            result.status = GenerationSubmitStatus::stopping;
            return result;
        }
        ++reserved_;
        try {
            reservation = std::shared_ptr<StreamReservation>(
                new StreamReservation(self));
        } catch (...) {
            --reserved_;
            throw;
        }
    }
    result.status = GenerationSubmitStatus::accepted;
    result.reservation = std::move(reservation);
    return result;
}

GenerationScheduler::StreamReservation::StreamReservation(
    std::weak_ptr<GenerationScheduler> scheduler)
    : scheduler_(std::move(scheduler)) {}

GenerationScheduler::StreamReservation::~StreamReservation() {
    if (const std::shared_ptr<GenerationScheduler> scheduler = scheduler_.lock()) {
        scheduler->release_reservation(*this);
    }
}

GenerationSubmitStatus GenerationScheduler::StreamReservation::enqueue(
    EngineGenerateRequest request, StreamWriter writer) {
    const std::shared_ptr<GenerationScheduler> scheduler = scheduler_.lock();
    if (!scheduler) {
        finish_stream_with_error(StreamSink(std::move(writer)),
                                 "generation worker is unavailable");
        return GenerationSubmitStatus::stopping;
    }
    return scheduler->enqueue_reserved_stream(*this, std::move(request),
                                               std::move(writer));
}

GenerationSubmitStatus GenerationScheduler::enqueue_reserved_stream(
    StreamReservation& reservation, EngineGenerateRequest request,
    StreamWriter writer) {
    GenerationSubmitStatus status = GenerationSubmitStatus::stopping;
    bool accepted = false;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (reservation.committed_) {
            status = GenerationSubmitStatus::stopping;
        } else if (stopping_) {
            status = GenerationSubmitStatus::stopping;
        } else if (admin_busy_) {
            status = GenerationSubmitStatus::admin_busy;
        } else {
            reservation.committed_ = true;
            if (reserved_ > 0) {
                --reserved_;
            }
            Job job;
            job.kind = JobKind::stream;
            job.request = std::move(request);
            if (!job.request.cancelled) {
                job.request.cancelled =
                    std::make_shared<std::atomic<bool>>(false);
            }
            job.sink = StreamSink(std::move(writer));
            job.enqueued_at = std::chrono::steady_clock::now();
            queue_.push_back(std::move(job));
            ++outstanding_;
            accepted = true;
            status = GenerationSubmitStatus::accepted;
        }
    }
    if (!accepted) {
        const char* message =
            status == GenerationSubmitStatus::admin_busy
                ? "engine is busy with a model operation; stream was not started"
                : "worker is stopping; stream was not started";
        finish_stream_with_error(StreamSink(std::move(writer)), message);
        return status;
    }
    cv_.notify_all();
    notify_enqueued_hook();
    return status;
}

GenerationAdminStatus GenerationScheduler::try_begin_admin() {
    std::lock_guard<std::mutex> lock(mutex_);
    if (stopping_) {
        return GenerationAdminStatus::stopping;
    }
    if (admin_busy_ || outstanding_ != 0 || reserved_ != 0) {
        return GenerationAdminStatus::busy;
    }
    admin_busy_ = true;
    return GenerationAdminStatus::acquired;
}

GenerationAdminStatus GenerationScheduler::begin_admin_wait(
    std::chrono::milliseconds timeout) {
    std::unique_lock<std::mutex> lock(mutex_);
    if (stopping_) return GenerationAdminStatus::stopping;
    const auto idle = [this]() {
        return stopping_ ||
               (!admin_busy_ && outstanding_ == 0 && reserved_ == 0);
    };
    if (!idle() && !cv_.wait_for(lock, timeout, idle)) {
        return GenerationAdminStatus::busy;
    }
    if (stopping_) return GenerationAdminStatus::stopping;
    if (admin_busy_ || outstanding_ != 0 || reserved_ != 0) {
        return GenerationAdminStatus::busy;
    }
    admin_busy_ = true;
    return GenerationAdminStatus::acquired;
}

void GenerationScheduler::end_admin() noexcept {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        admin_busy_ = false;
    }
    cv_.notify_all();
}

bool GenerationScheduler::set_max_active_slots(std::size_t slots) {
    if (slots < 1) slots = 1;
    std::unique_lock<std::mutex> lock(mutex_);
    if (stopping_ || worker_stop_ || !admin_busy_ ||
        outstanding_ != 0 || reserved_ != 0) {
        return false;
    }
    if (slots == max_active_slots_ && workers_.size() == slots) {
        return true;
    }
    worker_stop_ = true;
    cv_.notify_all();
    lock.unlock();
    for (std::thread& worker : workers_) {
        if (worker.joinable()) worker.join();
    }
    workers_.clear();
    lock.lock();
    worker_stop_ = false;
    max_active_slots_ = slots;
    max_outstanding_ =
        static_cast<std::size_t>(queue_limit_) + max_active_slots_;
    if (max_outstanding_ == 0) {
        max_outstanding_ = std::numeric_limits<std::size_t>::max();
    }
    active_cancel_.assign(slots, {});
    active_model_.assign(slots, {});
    active_request_id_.assign(slots, {});
    active_user_id_.assign(slots, {});
    active_started_at_.assign(slots, {});
    workers_.reserve(slots);
    for (std::size_t slot = 0; slot < slots; ++slot) {
        workers_.emplace_back([this, slot] { run(slot); });
    }
    cv_.notify_all();
    return true;
}

std::vector<GenerationScheduler::Activity>
GenerationScheduler::activity_snapshot() {
    std::lock_guard<std::mutex> lock(mutex_);
    std::vector<Activity> result;
    std::size_t active_count = 0;
    for (const auto& active : active_cancel_) {
        if (active) ++active_count;
    }
    result.reserve(active_count + queue_.size());
    const auto now = std::chrono::steady_clock::now();
    for (std::size_t slot = 0; slot < active_cancel_.size(); ++slot) {
        if (!active_cancel_[slot]) continue;
        const double age =
            active_started_at_[slot] == std::chrono::steady_clock::time_point{}
                ? 0.0
                : std::chrono::duration<double>(now - active_started_at_[slot]).count();
        result.push_back(Activity{active_request_id_[slot],
                                  active_user_id_[slot], active_model_[slot],
                                  true, age});
    }
    for (const auto& job : queue_) {
        const double age =
            std::chrono::duration<double>(now - job.enqueued_at).count();
        result.push_back(Activity{job.request.request_id,
                                  job.request.user_id, job.request.model,
                                  false, age});
    }
    return result;
}

bool GenerationScheduler::cancel_active(const std::string& model) {
    return cancel_scope("", model) > 0;
}

std::size_t GenerationScheduler::cancel_by_id(
    const std::string& request_id) {
    std::lock_guard<std::mutex> lock(mutex_);
    if (request_id.empty()) return 0;
    std::size_t matched = 0;
    for (std::size_t slot = 0; slot < active_cancel_.size(); ++slot) {
        if (active_cancel_[slot] && active_request_id_[slot] == request_id) {
            active_cancel_[slot]->store(true, std::memory_order_relaxed);
            ++matched;
        }
    }
    for (auto& job : queue_) {
        if (job.request.request_id != request_id ||
            !job.request.cancelled) {
            continue;
        }
        job.request.cancelled->store(true, std::memory_order_relaxed);
        ++matched;
    }
    return matched;
}

std::size_t GenerationScheduler::cancel_by_user(
    const std::string& user_id, const std::string& model) {
    std::lock_guard<std::mutex> lock(mutex_);
    std::size_t matched = 0;
    for (std::size_t slot = 0; slot < active_cancel_.size(); ++slot) {
        if (!active_cancel_[slot]) continue;
        const bool user_matches =
            user_id.empty() || active_user_id_[slot] == user_id;
        const bool model_matches =
            model.empty() || active_model_[slot] == model;
        if (user_matches && model_matches) {
            active_cancel_[slot]->store(true, std::memory_order_relaxed);
            ++matched;
        }
    }
    for (auto& job : queue_) {
        if (!job.request.cancelled) continue;
        const bool user_matches =
            user_id.empty() || job.request.user_id == user_id;
        const bool model_matches =
            model.empty() || job.request.model == model;
        if (user_matches && model_matches) {
            job.request.cancelled->store(true, std::memory_order_relaxed);
            ++matched;
        }
    }
    return matched;
}

std::size_t GenerationScheduler::cancel_scope(
    const std::string& user_id, const std::string& model) {
    return cancel_by_user(user_id, model);
}

void GenerationScheduler::release_reservation(
    StreamReservation& reservation) noexcept {
    std::lock_guard<std::mutex> lock(mutex_);
    if (!reservation.committed_) {
        reservation.committed_ = true;
        if (reserved_ > 0) {
            --reserved_;
        }
    }
}

void GenerationScheduler::run(std::size_t slot_id) {
    for (;;) {
        Job job;
        {
            std::unique_lock<std::mutex> lock(mutex_);
            cv_.wait(lock, [this] {
                return stopping_ || worker_stop_ || !queue_.empty();
            });
            if (stopping_ || worker_stop_) {
                break;
            }
            job = std::move(queue_.front());
            queue_.pop_front();
        }

        std::shared_ptr<std::atomic<bool>> active_cancel =
            job.request.cancelled;
        if (!active_cancel) {
            active_cancel = std::make_shared<std::atomic<bool>>(false);
        }
        job.request.cancelled = active_cancel;
        job.request.slot_id = static_cast<std::uint32_t>(slot_id);
        {
            std::lock_guard<std::mutex> lock(mutex_);
            active_cancel_[slot_id] = active_cancel;
            active_model_[slot_id] = job.request.model;
            active_request_id_[slot_id] = job.request.request_id;
            active_user_id_[slot_id] = job.request.user_id;
            active_started_at_[slot_id] = std::chrono::steady_clock::now();
        }

#if defined(OL_CPPWORKER_TEST_HOOKS)
        if (const GenerationTestHooks hooks = snapshot_hooks();
            hooks.before_generate) {
            invoke_hook(hooks.before_generate);
        }
#endif

        if (job.kind == JobKind::stream) {
            StreamSink sink = job.sink;
            try {
                if (stream_) {
                    stream_(job.request, std::move(job.sink));
                } else {
                    finish_stream_with_error(sink, "streaming is not configured");
                }
            } catch (const std::exception& error) {
                finish_stream_with_error(
                    sink, std::string("stream generation failed: ") +
                              error.what());
            } catch (...) {
                finish_stream_with_error(sink, "stream generation failed");
            }
            // The adapter's stream function normally finishes itself. This
            // finish-once guard also covers an early return or exception.
            sink.finish();
            {
                std::lock_guard<std::mutex> lock(mutex_);
                if (active_cancel_[slot_id] == active_cancel) {
                    active_cancel_[slot_id].reset();
                    active_model_[slot_id].clear();
                    active_request_id_[slot_id].clear();
                    active_user_id_[slot_id].clear();
                    active_started_at_[slot_id] = {};
                }
            }
        } else {
            Response response;
            try {
                if (generate_) {
                    response = generate_(job.request);
                } else {
                    response = json_error(http::status::internal_server_error,
                                          "generation is not configured");
                }
            } catch (const std::exception&) {
                response = json_error(http::status::internal_server_error,
                                      "generation failed");
            } catch (...) {
                response = json_error(http::status::internal_server_error,
                                      "generation failed");
            }

            {
                std::lock_guard<std::mutex> lock(mutex_);
                if (active_cancel_[slot_id] == active_cancel) {
                    active_cancel_[slot_id].reset();
                    active_model_[slot_id].clear();
                    active_request_id_[slot_id].clear();
                    active_user_id_[slot_id].clear();
                    active_started_at_[slot_id] = {};
                }
            }
            // The engine work is complete before the HTTP completion callback
            // runs. Release the worker slot before posting that completion:
            // otherwise a client that immediately issues the next request can
            // observe outstanding_=1 and get a spurious 429 queue-full even
            // though engine generation already returned. The callback only
            // transports the already-built response and does not use the engine.
            {
                std::lock_guard<std::mutex> lock(mutex_);
                --outstanding_;
            }
            cv_.notify_all();
            try {
                if (job.done) {
                    job.done(std::move(response));
                }
            } catch (...) {
                // A completion callback must not terminate the worker.
            }
            continue;
        }

        {
            std::lock_guard<std::mutex> lock(mutex_);
            --outstanding_;
        }
        cv_.notify_all();
    }
}

void GenerationScheduler::run_timeouts() {
    for (;;) {
        std::vector<Job> expired;
        {
            std::unique_lock<std::mutex> lock(mutex_);
            if (stopping_) return;
            const auto now = std::chrono::steady_clock::now();
            for (auto it = queue_.begin(); it != queue_.end();) {
                if (now - it->enqueued_at >=
                    std::chrono::milliseconds(queue_timeout_ms_)) {
                    expired.push_back(std::move(*it));
                    it = queue_.erase(it);
                    if (outstanding_ > 0) --outstanding_;
                } else {
                    ++it;
                }
            }
            if (expired.empty()) {
                if (queue_.empty()) {
                    cv_.wait(lock);
                } else {
                    auto next = queue_.front().enqueued_at +
                                std::chrono::milliseconds(queue_timeout_ms_);
                    for (const auto& job : queue_) {
                        next = std::min(
                            next, job.enqueued_at +
                                      std::chrono::milliseconds(
                                          queue_timeout_ms_));
                    }
                    cv_.wait_until(lock, next);
                }
                continue;
            }
            cv_.notify_all();
        }
        for (auto& job : expired) {
            if (job.kind == JobKind::stream) {
                finish_stream_with_error(
                    std::move(job.sink),
                    "generation queue timeout: request waited too long");
            } else {
                try {
                    if (job.done) {
                        job.done(json_error(
                            http::status::gateway_timeout,
                            "generation queue timeout: request waited too long"));
                    }
                } catch (...) {
                }
            }
        }
    }
}

void GenerationScheduler::stop() noexcept {
    {
        std::unique_lock<std::mutex> lock(mutex_);
        if (stop_started_) {
            stop_cv_.wait(lock, [this] { return stop_finished_; });
            return;
        }
        stop_started_ = true;
        stopping_ = true;
    }

    std::deque<Job> canceled;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        canceled.swap(queue_);
        outstanding_ -= canceled.size();
    }
    cv_.notify_all();

    for (auto& job : canceled) {
        if (job.kind == JobKind::stream) {
            finish_stream_with_error(
                job.sink,
                "worker is stopping; queued generation was not started");
        } else {
            try {
                if (job.done) {
                    job.done(json_error(
                        http::status::service_unavailable,
                        "worker is stopping; queued generation was not started"));
                }
            } catch (...) {
                // Continue resolving every accepted response.
            }
        }
    }

    {
        std::unique_lock<std::mutex> lock(mutex_);
        cv_.wait(lock, [this] {
            return outstanding_ == 0 && !admin_busy_;
        });
    }

    for (std::thread& worker : workers_) {
        if (worker.joinable()) {
            worker.join();
        }
    }
    if (timeout_worker_.joinable()) {
        timeout_worker_.join();
    }

    {
        std::lock_guard<std::mutex> lock(mutex_);
        stop_finished_ = true;
    }
    stop_cv_.notify_all();
}

}  // namespace ol::adapters::cppworker
