#pragma once

#include "engine_service.hpp"
#include "ol/worker_runtime/http_server.hpp"

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstddef>
#include <cstdint>
#include <deque>
#include <functional>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

namespace ol::adapters::cppworker {

enum class GenerationSubmitStatus {
    accepted,
    stopping,
    admin_busy,
    queue_full,
};

enum class GenerationAdminStatus {
    acquired,
    busy,
    stopping,
};

// Finish-once wrapper around the common StreamWriter. Copies share the finish
// state, so the adapter worker and the scheduler's failure/stop paths can all
// request completion without double-finishing the transport stream.
class StreamSink {
public:
    StreamSink() = default;
    explicit StreamSink(ol::worker_runtime::StreamWriter writer);

    StreamSink(const StreamSink&) = default;
    StreamSink(StreamSink&&) noexcept = default;
    StreamSink& operator=(const StreamSink&) = default;
    StreamSink& operator=(StreamSink&&) noexcept = default;

    explicit operator bool() const noexcept;

    // No-op after finish(). May throw only if the transport write function
    // throws; the adapter's token callback converts that into generation error.
    void write(std::string chunk);
    // Idempotent and noexcept at the sink level.
    void finish() noexcept;
    // True when the underlying HTTP stream has closed (client disconnect).
    bool closed() const;

private:
    ol::worker_runtime::StreamWriter writer_;
    std::shared_ptr<std::atomic<bool>> finished_;
};

// Worker pool owns engine generation. The queue is bounded by the configured
// waiting limit plus max_active_slots; each active job receives a scheduler
// slot_id (the single-slot path remains max_active_slots=1). Load/unload model
// operations and generation are mutually exclusive: the handlers use
// try_begin_admin(), and submissions are rejected with admin_busy while an
// admin operation is in progress.
//
// Streaming admission reserves a bounded queue slot before HTTP headers are
// sent; StreamReservation::enqueue() commits the actual stream job when the
// transport supplies its StreamWriter. A reservation that is never started
// releases its slot when its StreamResponse/start closure is destroyed.
class GenerationScheduler : public std::enable_shared_from_this<GenerationScheduler> {
public:
    using GenerateFunction = std::function<ol::worker_runtime::Response(
        const EngineGenerateRequest&)>;
    using StreamFunction = std::function<void(const EngineGenerateRequest&,
                                              StreamSink)>;

    class StreamReservation {
    public:
        ~StreamReservation();

        StreamReservation(const StreamReservation&) = delete;
        StreamReservation& operator=(const StreamReservation&) = delete;

        // Called from StreamResponse::start. On rejection the writer is
        // finished with an explicit NDJSON error frame; on success the job is
        // enqueued on the reserved slot.
        GenerationSubmitStatus enqueue(
            EngineGenerateRequest request,
            ol::worker_runtime::StreamWriter writer);

    private:
        friend class GenerationScheduler;
        explicit StreamReservation(
            std::weak_ptr<GenerationScheduler> scheduler);
        std::weak_ptr<GenerationScheduler> scheduler_;
        bool committed_ = false;
    };

    struct StreamReservationResult {
        GenerationSubmitStatus status = GenerationSubmitStatus::stopping;
        std::shared_ptr<StreamReservation> reservation;
    };

    GenerationScheduler(std::uint32_t queue_limit, GenerateFunction generate,
                        StreamFunction stream,
                        std::uint32_t queue_timeout_ms = 0,
                        std::size_t max_active_slots = 1);
    ~GenerationScheduler();

    GenerationScheduler(const GenerationScheduler&) = delete;
    GenerationScheduler& operator=(const GenerationScheduler&) = delete;
    GenerationScheduler(GenerationScheduler&&) = delete;
    GenerationScheduler& operator=(GenerationScheduler&&) = delete;

    // Accepts the job and takes ownership of done only on accepted. For a
    // rejection the caller still owns done and must complete the AsyncResponse.
    GenerationSubmitStatus submit(
        EngineGenerateRequest request,
        ol::worker_runtime::ResponseCompletion& done);

    // Reserves a bounded queue slot for a streaming response before headers.
    // The returned reservation must be attached to StreamResponse::start; if
    // that start closure is destroyed without enqueueing, the reservation is
    // released automatically.
    StreamReservationResult reserve_stream();

    // Succeeds only when no generation is active, queued or reserved. The
    // caller must call end_admin() for an acquired result.
    GenerationAdminStatus try_begin_admin();
    // Waits up to timeout for an idle scheduler before taking the admin gate.
    GenerationAdminStatus begin_admin_wait(
        std::chrono::milliseconds timeout);
    void end_admin() noexcept;

    std::size_t max_active_slots() const noexcept { return max_active_slots_; }
    // Resize the idle worker pool while an admin operation is held (load,
    // unload, reload). No queued/active work may exist.
    bool set_max_active_slots(std::size_t slots);

    // Request cooperative cancellation of the active generation. Empty model
    // requests cancel whichever request is active; a non-empty model only
    // cancels when the active request names that model. Returns true when a
    // live active job was signalled.
    bool cancel_active(const std::string& model);

    struct Activity {
        std::string request_id;
        std::string user_id;
        std::string model;
        bool active = false;
        double age_sec = 0.0;
    };
    // Copy of the active request and queued jobs for inference observability.
    std::vector<Activity> activity_snapshot();

    // Cancellation by X-Request-Id or X-User-Id (optionally with a model
    // filter). The active generation and matching queued jobs are signalled.
    // Returns the number of matched generations.
    std::size_t cancel_by_id(const std::string& request_id);
    std::size_t cancel_by_user(const std::string& user_id,
                               const std::string& model);
    std::size_t cancel_scope(const std::string& user_id,
                             const std::string& model);

    // Stop accepting work, cancel queued jobs (finishing streams honestly),
    // wait for the running job, and join the worker thread. Idempotent.
    void stop() noexcept;

private:
    enum class JobKind {
        response,
        stream,
    };

    struct Job {
        JobKind kind = JobKind::response;
        EngineGenerateRequest request;
        ol::worker_runtime::ResponseCompletion done;
        StreamSink sink;
        std::chrono::steady_clock::time_point enqueued_at{};
    };

    GenerationSubmitStatus enqueue_reserved_stream(
        StreamReservation& reservation, EngineGenerateRequest request,
        ol::worker_runtime::StreamWriter writer);
    void release_reservation(StreamReservation& reservation) noexcept;
    void run(std::size_t slot_id);
    void run_timeouts();

    GenerateFunction generate_;
    StreamFunction stream_;
    std::size_t max_outstanding_ = 1;
    std::size_t max_active_slots_ = 1;
    std::uint32_t queue_limit_ = 0;
    std::uint32_t queue_timeout_ms_ = 0;
    bool worker_stop_ = false;
    std::vector<std::thread> workers_;
    std::thread timeout_worker_;
    std::mutex mutex_;
    std::condition_variable cv_;
    std::condition_variable stop_cv_;
    std::deque<Job> queue_;
    std::size_t outstanding_ = 0;
    std::size_t reserved_ = 0;
    std::vector<std::shared_ptr<std::atomic<bool>>> active_cancel_;
    std::vector<std::string> active_model_;
    std::vector<std::string> active_request_id_;
    std::vector<std::string> active_user_id_;
    std::vector<std::chrono::steady_clock::time_point> active_started_at_;
    bool stopping_ = false;
    bool admin_busy_ = false;
    bool stop_started_ = false;
    bool stop_finished_ = false;
};

#if defined(OL_CPPWORKER_TEST_HOOKS)
// Test-only deterministic hooks, compiled only for the opt-in adapter test
// build. before_generate runs on the generation worker; on_enqueued runs after
// a job has been accepted. Production and non-test builds do not contain them.
struct GenerationTestHooks {
    std::function<void()> before_generate;
    std::function<void()> on_enqueued;
};

void set_generation_test_hooks(GenerationTestHooks hooks);
#endif

}  // namespace ol::adapters::cppworker
