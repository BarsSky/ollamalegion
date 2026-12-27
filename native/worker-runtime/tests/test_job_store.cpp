#include "ol/worker_runtime/job_store.hpp"

#include <cstdlib>
#include <iostream>
#include <string>

namespace {

using ol::worker_runtime::Artifact;
using ol::worker_runtime::CancelResult;
using ol::worker_runtime::Job;
using ol::worker_runtime::JobError;
using ol::worker_runtime::JobErrorCode;
using ol::worker_runtime::JobState;
using ol::worker_runtime::JobStore;
using ol::worker_runtime::job_to_json;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

void test_queued_and_limit() {
    JobStore store(1);
    const std::string id = store.create("image", "model-a", {{"prompt", "cat"}});
    const auto job = store.get(id);
    check(job.has_value(), "created job must be readable");
    check(job->state == JobState::queued, "new job must be queued");
    check(job->stage == "queued", "new job stage must be queued");
    check(store.active() == 1, "active count must be 1");

    bool queue_full = false;
    try {
        store.create("image", "model-b");
    } catch (const JobError& error) {
        queue_full = error.code() == JobErrorCode::queue_full;
    }
    check(queue_full, "second active job must hit queue_full");

    check(store.cancel(id) == CancelResult::canceled, "queued job must cancel immediately");
    const auto canceled = store.get(id);
    check(canceled && canceled->state == JobState::canceled, "job must be canceled");
    check(store.active() == 0, "canceled job must not count as active");
    check(!store.mark_running(id), "canceled job must not start");
    check(store.cancel(id) == CancelResult::already_finished,
          "second cancel must report already_finished");
    check(store.cancel("missing") == CancelResult::not_found,
          "unknown job must report not_found");

    const std::string next = store.create("image", "model-b");
    check(store.active() == 1, "a slot must be free after cancellation");
    check(next != id, "job ids must differ");
}

void test_running_cancel_and_progress() {
    JobStore store(4);
    const std::string id = store.create("image", "model-a");
    check(store.mark_running(id), "queued job must start");
    check(!store.mark_running(id), "running job must not start twice");
    check(store.set_progress(id, 150, "sampling"), "running job must accept progress");
    const auto progress = store.get(id);
    check(progress && progress->progress == 100, "progress must clamp to 100");
    check(progress && progress->stage == "sampling", "stage must update");

    check(store.cancel(id) == CancelResult::cancel_requested,
          "running job cancel must be a request");
    const auto canceling = store.get(id);
    check(canceling && canceling->state == JobState::running,
          "running job must stay running until work returns");
    check(canceling && canceling->stage == "canceling",
          "running job stage must be canceling");
    check(store.cancellation_requested(id), "cancellation flag must be set");
    const auto flag = store.cancellation_flag(id);
    check(flag && flag->load(), "cancellation token must report requested");

    check(store.mark_canceled(id), "running job must be able to finish canceled");
    const auto canceled = store.get(id);
    check(canceled && canceled->state == JobState::canceled,
          "job must finish canceled");
    check(!store.set_progress(id, 50), "finished job must reject progress");
    check(store.cancel(id) == CancelResult::already_finished,
          "finished running job must not cancel again");
}

void test_complete_fail_and_json() {
    JobStore store;
    const std::string completed_id = store.create(
        "image", "model-a", {{"prompt", "cat"}, {"steps", 8}});
    check(store.mark_running(completed_id), "job must start");
    Artifact artifact;
    artifact.name = "image.png";
    artifact.format = "png";
    artifact.size = 1234;
    artifact.path = "C:/secret/artifacts/image.png";
    check(store.complete(completed_id, {artifact}), "running job must complete");
    const auto completed = store.get(completed_id);
    check(completed && completed->state == JobState::completed,
          "job must be completed");
    check(completed && completed->progress == 100, "completed progress must be 100");
    check(completed && completed->finished_at.has_value(),
          "completed job must have finishedAt");

    const auto json = job_to_json(*completed);
    check(json.at("id") == completed_id, "JSON id is wrong");
    check(json.at("state") == "completed", "JSON state is wrong");
    check(json.at("progress") == 100, "JSON progress is wrong");
    check(json.at("params").at("prompt") == "cat", "JSON params are wrong");
    check(json.at("artifacts").at(0).at("name") == "image.png",
          "JSON artifact is wrong");
    check(!json.at("artifacts").at(0).contains("path"),
          "artifact path must not be serialized");
    check(json.contains("createdAt") && json.contains("startedAt") &&
              json.contains("finishedAt"),
          "JSON timestamps are missing");

    const std::string failed_id = store.create("image", "model-b");
    check(store.mark_running(failed_id), "job must start for failure test");
    check(store.fail(failed_id, "cuda out of memory", "cuda_oom"),
          "running job must fail");
    const auto failed = store.get(failed_id);
    check(failed && failed->state == JobState::failed, "job must be failed");
    const auto failed_json = job_to_json(*failed);
    check(failed_json.at("error") == "cuda out of memory", "JSON error is wrong");
    check(failed_json.at("errorCode") == "cuda_oom", "JSON errorCode is wrong");

    check(!store.complete(failed_id), "failed job must not complete");
    check(!store.fail(completed_id, "late"), "completed job must not fail");
}

void test_list_stats_and_purge() {
    JobStore store;
    const std::string first = store.create("image", "model-a");
    const std::string second = store.create("image", "model-b");
    const auto list = store.list();
    check(list.size() == 2 && list[0].id == second && list[1].id == first,
          "list must be newest-first");

    const auto stats = store.stats();
    check(stats.total == 2 && stats.queued == 2 && stats.running == 0,
          "initial stats are wrong");

    check(store.cancel(first) == CancelResult::canceled, "first job must cancel");
    check(store.mark_running(second), "second job must start");
    check(store.complete(second), "second job must complete");
    const auto finished = store.stats();
    check(finished.total == 2 && finished.canceled == 1 && finished.completed == 1,
          "finished stats are wrong");

    const auto removed = store.purge_finished_before(
        std::chrono::system_clock::now() + std::chrono::seconds(1));
    check(removed == 2, "all finished jobs must be purged");
    check(store.list().empty() && store.active() == 0,
          "store must be empty after purge");
}

} // namespace

int main() {
    test_queued_and_limit();
    test_running_cancel_and_progress();
    test_complete_fail_and_json();
    test_list_stats_and_purge();
    std::cout << "PASS: job store transitions/limits/JSON\n";
    return 0;
}
