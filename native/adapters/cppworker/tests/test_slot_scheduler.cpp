#include "generation_scheduler.hpp"

#include <boost/beast/http.hpp>

#include <algorithm>
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstdlib>
#include <iostream>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

namespace {
using ol::adapters::cppworker::EngineGenerateRequest;
using ol::adapters::cppworker::GenerationScheduler;
using ol::worker_runtime::Response;
using ol::worker_runtime::ResponseCompletion;
namespace http = boost::beast::http;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) fail(why);
}
}  // namespace

int main() {
    std::mutex mutex;
    std::condition_variable cv;
    int active = 0;
    int peak = 0;
    int entered = 0;
    bool barrier_timed_out = false;
    std::vector<std::uint32_t> slots;

    GenerationScheduler::GenerateFunction generate =
        [&](const EngineGenerateRequest& request) {
            {
                std::unique_lock<std::mutex> lock(mutex);
                ++active;
                ++entered;
                peak = std::max(peak, active);
                slots.push_back(request.slot_id);
                cv.notify_all();
                if (!cv.wait_for(lock, std::chrono::seconds(3),
                                 [&] { return entered >= 2; })) {
                    barrier_timed_out = true;
                }
            }
            {
                std::lock_guard<std::mutex> lock(mutex);
                --active;
            }
            Response response{http::status::ok, 11};
            response.body() = "ok";
            return response;
        };

    GenerationScheduler scheduler(8, generate,
                                  GenerationScheduler::StreamFunction{}, 0, 1);
    check(scheduler.try_begin_admin() ==
              ol::adapters::cppworker::GenerationAdminStatus::acquired,
          "acquire admin gate for scheduler resize");
    check(scheduler.set_max_active_slots(2),
          "resize idle scheduler to two active slots");
    scheduler.end_admin();
    std::atomic<int> completed{0};
    ResponseCompletion done1 = [&](Response) { ++completed; };
    ResponseCompletion done2 = [&](Response) { ++completed; };
    EngineGenerateRequest first;
    first.model = "slot-test";
    first.request_id = "slot-request-1";
    EngineGenerateRequest second = first;
    second.request_id = "slot-request-2";
    check(scheduler.submit(std::move(first), done1) ==
              ol::adapters::cppworker::GenerationSubmitStatus::accepted,
          "first multi-slot submit");
    check(scheduler.submit(std::move(second), done2) ==
              ol::adapters::cppworker::GenerationSubmitStatus::accepted,
          "second multi-slot submit");

    const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(8);
    while (completed.load() < 2 && std::chrono::steady_clock::now() < deadline) {
        std::this_thread::sleep_for(std::chrono::milliseconds(10));
    }
    check(completed.load() == 2, "both multi-slot jobs completed");
    check(peak >= 2, "multi-slot jobs must overlap in active generation");
    check(!barrier_timed_out, "multi-slot barrier must be reached");
    scheduler.stop();
    std::sort(slots.begin(), slots.end());
    check(slots.size() == 2 && slots[0] == 0 && slots[1] == 1,
          "scheduler must assign distinct slot ids");
    std::cout << "slot scheduler tests passed\n";
    return 0;
}
