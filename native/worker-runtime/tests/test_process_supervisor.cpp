#include "ol/worker_runtime/process_supervisor.hpp"

#include <chrono>
#include <cstdlib>
#include <filesystem>
#include <iostream>
#include <string>
#include <system_error>
#include <thread>

namespace {

using ol::worker_runtime::ProcessSpec;
using ol::worker_runtime::ProcessSupervisor;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

bool wait_for_marker(const std::filesystem::path& marker,
                     std::chrono::milliseconds timeout) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    while (std::chrono::steady_clock::now() < deadline) {
        std::error_code ec;
        if (std::filesystem::exists(marker, ec) &&
            std::filesystem::file_size(marker, ec) > 0) {
            return true;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{10});
    }
    return false;
}

} // namespace

int main(int argc, char** argv) {
    if (argc < 2) {
        fail("missing helper executable path");
    }
    const std::filesystem::path helper = argv[1];
    const auto stamp =
        std::chrono::steady_clock::now().time_since_epoch().count();
    const std::filesystem::path marker =
        std::filesystem::temp_directory_path() /
        ("ol_process_marker_" + std::to_string(stamp) + ".txt");
    std::error_code ec;
    std::filesystem::remove(marker, ec);

    ProcessSpec spec;
    spec.executable = helper.string();
    spec.arguments = {marker.string()};
    ProcessSupervisor process(spec);
    std::string error;
    if (!process.start(error)) {
        fail("start failed: " + error);
    }
    if (process.pid() == 0) {
        fail("started process has pid 0");
    }
    if (process.start(error)) {
        fail("second start on the same supervisor must fail");
    }
    if (!wait_for_marker(marker, std::chrono::milliseconds{5000})) {
        fail("helper did not write its startup marker");
    }
    if (!process.running()) {
        fail("helper is not running after marker");
    }
    process.stop();
    if (process.running()) {
        fail("process still running after stop");
    }
    std::filesystem::remove(marker, ec);

    spec.arguments = {marker.string(), "exit-now"};
    ProcessSupervisor quick(spec);
    if (!quick.start(error)) {
        fail("quick start failed: " + error);
    }
    if (!quick.wait_for(std::chrono::milliseconds{2000}, error)) {
        fail("quick child did not exit: " + error);
    }
    if (quick.exit_code() != 7) {
        fail("quick child exit code was not 7");
    }

    spec.arguments = {marker.string()};
    ProcessSupervisor slow(spec);
    if (!slow.start(error)) {
        fail("slow start failed: " + error);
    }
    if (slow.wait_for(std::chrono::milliseconds{50}, error)) {
        fail("long-running child reported exited during timeout window");
    }
    if (!slow.running()) {
        fail("long-running child is not running after wait timeout");
    }
    slow.stop();

    ProcessSpec missing = spec;
    missing.executable = helper.string() + ".definitely-missing";
    ProcessSupervisor missing_process(missing);
    error.clear();
    if (missing_process.start(error)) {
        fail("missing executable started successfully");
    }
    if (error.empty()) {
        fail("missing executable did not report an error");
    }

    spec.arguments = {marker.string()};
    ProcessSupervisor never_started(spec);
    error.clear();
    if (never_started.wait_for(std::chrono::milliseconds{10}, error)) {
        fail("wait_for on an unstarted supervisor must not succeed");
    }

    std::filesystem::remove(marker, ec);
    std::cout << "PASS: process supervisor start/stop/wait/error\n";
    return 0;
}
